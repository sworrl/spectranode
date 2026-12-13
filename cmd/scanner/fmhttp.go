package main

// FM listen HTTP API (see docs/research/fm-from-hione.md for the shapes).
// Everything is under /api/scanner/fm/ and /api/audio/fm, which the
// console already proxies to the node.

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
)

type fmPreset struct {
	FreqHz int64  `json:"freq_hz"`
	Label  string `json:"label,omitempty"`
}

var fmPresetMu sync.Mutex

func (h *fmHub) presetsPath() string {
	return filepath.Join(h.s.cfg.DataDir, "scanner", "fm", "presets.json")
}

func (h *fmHub) presets() []fmPreset {
	fmPresetMu.Lock()
	defer fmPresetMu.Unlock()
	out := []fmPreset{}
	if b, err := os.ReadFile(h.presetsPath()); err == nil {
		json.Unmarshal(b, &out)
	}
	return out
}

func (h *fmHub) routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/audio/fm", h.audio.serve)
	mux.HandleFunc("GET /api/scanner/fm/stream", h.rows.serve)
	mux.HandleFunc("GET /api/scanner/fm/state", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, h.state()) })
	mux.HandleFunc("POST /api/scanner/fm/tune", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			FreqHz int64  `json:"freq_hz"`
			Device string `json:"device"`
			Stereo *bool  `json:"stereo"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<12)).Decode(&req); err != nil {
			httpErr(w, http.StatusBadRequest, err)
			return
		}
		if req.Stereo != nil {
			h.mu.Lock()
			h.stereoOn = *req.Stereo
			h.mu.Unlock()
		}
		st, err := h.tune(req.FreqHz, req.Device)
		if err != nil {
			httpErr(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, st)
	})
	mux.HandleFunc("POST /api/scanner/fm/stop", func(w http.ResponseWriter, _ *http.Request) {
		h.rec.abort()
		writeJSON(w, h.stop())
	})
	mux.HandleFunc("GET /api/scanner/fm/mpx", func(w http.ResponseWriter, _ *http.Request) {
		m, _ := h.mpxView()
		if m == nil {
			httpErr(w, http.StatusNotFound, errors.New("not listening"))
			return
		}
		writeJSON(w, m)
	})
	mux.HandleFunc("GET /api/scanner/fm/rf", func(w http.ResponseWriter, _ *http.Request) {
		_, rf := h.mpxView()
		if rf == nil {
			httpErr(w, http.StatusNotFound, errors.New("not listening"))
			return
		}
		writeJSON(w, rf)
	})
	mux.HandleFunc("GET /api/scanner/fm/scan", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, h.scan.state()) })
	mux.HandleFunc("POST /api/scanner/fm/scan", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Device string `json:"device"`
		}
		json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<12)).Decode(&req)
		if err := h.scan.request(req.Device); err != nil {
			httpErr(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, h.scan.state())
	})
	mux.HandleFunc("POST /api/scanner/fm/record", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Seconds int `json:"seconds"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<12)).Decode(&req); err != nil {
			httpErr(w, http.StatusBadRequest, err)
			return
		}
		st := h.state()
		if st.Status != "listening" {
			httpErr(w, http.StatusConflict, errors.New("not listening"))
			return
		}
		call := h.extra.callFor(st.FreqHz, piCode(rdsPI(st.RDS)))
		c, err := h.rec.start(req.Seconds, st.FreqHz, call)
		if err != nil {
			httpErr(w, http.StatusConflict, err)
			return
		}
		writeJSON(w, c)
	})
	mux.HandleFunc("GET /api/scanner/fm/clips", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"clips": h.rec.list()})
	})
	mux.HandleFunc("GET /api/scanner/fm/clips/{file}", func(w http.ResponseWriter, r *http.Request) {
		p, ok := h.rec.path(r.PathValue("file"))
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "audio/wav")
		http.ServeFile(w, r, p)
	})
	mux.HandleFunc("GET /api/scanner/fm/presets", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, h.presets()) })
	mux.HandleFunc("PUT /api/scanner/fm/presets", func(w http.ResponseWriter, r *http.Request) {
		var ps []fmPreset
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&ps); err != nil {
			httpErr(w, http.StatusBadRequest, err)
			return
		}
		if len(ps) > 60 {
			httpErr(w, http.StatusBadRequest, errors.New("at most 60 presets"))
			return
		}
		for _, p := range ps {
			if p.FreqHz < fmBandLo || p.FreqHz > fmBandHi || len(p.Label) > 40 {
				httpErr(w, http.StatusBadRequest, errors.New("preset out of the FM band or label too long"))
				return
			}
		}
		b, _ := json.Marshal(ps)
		fmPresetMu.Lock()
		os.MkdirAll(filepath.Dir(h.presetsPath()), 0o755)
		err := writeFileAtomic(h.presetsPath(), b)
		fmPresetMu.Unlock()
		if err != nil {
			httpErr(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, ps)
	})
	mux.HandleFunc("GET /api/scanner/fm/talk", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		limit, _ := strconv.Atoi(q.Get("limit"))
		if limit <= 0 || limit > 500 {
			limit = 100
		}
		freq, _ := strconv.ParseInt(q.Get("freq_hz"), 10, 64)
		writeJSON(w, map[string]any{"segments": h.talk.list(q.Get("call"), q.Get("kind"), freq, limit), "enabled": h.talk.settings().Captions})
	})
	mux.HandleFunc("GET /api/scanner/fm/live", func(w http.ResponseWriter, r *http.Request) {
		since, _ := strconv.ParseInt(r.URL.Query().Get("since"), 10, 64)
		h.mu.Lock()
		freq := h.freq
		h.mu.Unlock()
		writeJSON(w, h.talk.view(since, freq))
	})
	mux.HandleFunc("PUT /api/scanner/fm/live/settings", func(w http.ResponseWriter, r *http.Request) {
		var st fmLiveSettings
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<12)).Decode(&st); err != nil {
			httpErr(w, http.StatusBadRequest, err)
			return
		}
		out, err := h.talk.setSettings(st)
		if err != nil {
			httpErr(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, out)
	})
	mux.HandleFunc("GET /api/scanner/fm/songs/{id}/lyrics", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"lyrics": h.talk.lyricsFor(r.PathValue("id")),
			"note": "machine-heard over music by whisper, low confidence; not fetched from any lyrics source"})
	})
	h.extra.routes(mux)
}

func rdsPI(r *fmRDS) string {
	if r == nil {
		return ""
	}
	return r.PI
}
