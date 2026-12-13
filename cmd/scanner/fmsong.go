package main

// Song ID on the FM listen, layered from free and exact to third party
// (internal/songid):
//
//  1. RDS: RT+ title/artist tags, else RadioText that reads like a song
//     ("Artist - Title") and stays put for 8 s (stations rotate slogans
//     through RadioText too). Automatic, offline; every new song goes in
//     the played-songs log.
//  2. AcoustID (open, MusicBrainz): only with a key in ACOUSTID_KEY, and
//     only when asked ("What's playing" with nothing from RDS).
//  3. Shazam: only when the listener presses its own button. Unofficial
//     third-party service; only the fingerprint is sent, never audio.
//
// The log is local (DATA_DIR/scanner/fm/songs), per station, with likes.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/sworrl/spectranode/internal/env"
	"github.com/sworrl/spectranode/internal/fm"
	"github.com/sworrl/spectranode/internal/songid"
)

const (
	fmRTSettle = 8 * time.Second
	shazamNote = "Shazam is an unofficial third-party service with no public API: it may stop working without notice. Only a fingerprint of the last 12 s is sent, never the audio. It needs the internet."
)

type fmSongResult struct {
	Phase   string        `json:"phase"` // found not_found unavailable listening idle
	Method  string        `json:"method,omitempty"`
	Match   *songid.Match `json:"match,omitempty"`
	Message string        `json:"message,omitempty"`
	At      time.Time     `json:"at"`
}

type fmSongs struct {
	x       *fmExtras
	ring    *songid.Ring
	log     *songid.Log
	logErr  error
	ac      *songid.AcoustID
	sz      *songid.ShazamClient
	mu      sync.Mutex
	freq    int64
	rtSeen  string
	rtSince time.Time
	np      *fmNowPlaying
	npID    string // its played-songs log entry
	last    fmSongResult
	busy    bool

	// automatic ID during music (musicTick)
	musicSince time.Time
	autoTries  int
	autoAt     time.Time
}

func newFMSongs(x *fmExtras) *fmSongs {
	cache := songid.NewCache(500, 30*24*time.Hour)
	f := &fmSongs{x: x, ring: songid.NewRing(),
		ac: &songid.AcoustID{Key: env.String("ACOUSTID_KEY", ""), Cache: cache},
		sz: &songid.ShazamClient{Cache: cache}, last: fmSongResult{Phase: "idle"}}
	f.log, f.logErr = songid.OpenLog(filepath.Join(x.h.s.cfg.DataDir, "scanner", "fm", "songs"), 0)
	return f
}

func (f *fmSongs) run(ctx context.Context) { <-ctx.Done() }

func (f *fmSongs) onTune(freq int64) {
	f.ring.Clear()
	f.mu.Lock()
	f.freq, f.rtSeen, f.np, f.npID = freq, "", nil, ""
	f.musicSince, f.autoTries = time.Time{}, 0
	f.mu.Unlock()
}

func (f *fmSongs) feed(m []float32) { f.ring.Offer(m, fm.MonoRate) }

// nowPlaying is called four times a second with the RDS state: it decides
// what is playing from RDS and logs each new song.
func (f *fmSongs) nowPlaying(freq int64, rs fm.RDSState) *fmNowPlaying {
	var tt, ta string
	if p := rs.RTPlus; p != nil {
		tt, ta = p.Title, p.Artist
	}
	m, ok := songid.FromRadioText(rs.RT, tt, ta)
	f.mu.Lock()
	defer f.mu.Unlock()
	if rs.RT != f.rtSeen {
		f.rtSeen, f.rtSince = rs.RT, time.Now()
	}
	if !ok || (m.Source == songid.SourceRT && time.Since(f.rtSince) < fmRTSettle) {
		return f.np
	}
	if f.np != nil && f.np.Title == m.Title && f.np.Artist == m.Artist {
		return f.np
	}
	f.np = &fmNowPlaying{Title: m.Title, Artist: m.Artist, Source: m.Source, At: time.Now()}
	f.npID = ""
	if f.log != nil {
		m.At = time.Now()
		if e, _, err := f.log.Add(freq, f.x.callFor(freq, rs.PICode), m); err == nil {
			f.npID = e.ID
		}
	}
	return f.np
}

// current is the song playing now and its log entry id.
func (f *fmSongs) current() (string, *fmNowPlaying) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.npID, f.np
}

// musicTick runs once a second with the classifier's verdict. After 20 s
// of music with nothing known about the song (RDS is checked all the
// time anyway), it asks the services the listener allowed for automatic
// use: AcoustID (with a key) for "acoustid", and Shazam after it for
// "shazam". One try per stretch of music, and one more a minute later if
// that found nothing.
func (f *fmSongs) musicTick(c fm.Class) {
	auto := f.x.h.talk.settings().SongAuto
	f.mu.Lock()
	if c.Class != "music" {
		if c.Class == "speech" {
			f.musicSince, f.autoTries = time.Time{}, 0
		}
		f.mu.Unlock()
		return
	}
	if f.musicSince.IsZero() {
		f.musicSince = time.Now()
	}
	known := f.np != nil && f.np.At.After(f.musicSince)
	due := time.Since(f.musicSince) >= 20*time.Second && !known && !f.busy &&
		(f.autoTries == 0 || f.autoTries == 1 && time.Since(f.autoAt) >= time.Minute)
	f.mu.Unlock()
	if !due || auto == "off" || auto == "" {
		return
	}
	method := ""
	switch {
	case f.ac.Enabled():
		method = "acoustid"
	case auto == "shazam":
		method = "shazam"
	default:
		return
	}
	f.mu.Lock()
	f.autoTries++
	f.autoAt = time.Now()
	f.mu.Unlock()
	go func() {
		r := f.identify(context.Background(), method)
		if r.Phase != "found" && method == "acoustid" && auto == "shazam" {
			f.identify(context.Background(), "shazam")
		}
	}()
}

// logDJ files a song a DJ named on air (whisper).
func (f *fmSongs) logDJ(seg fmTalkSeg) {
	if f.log == nil || seg.Found.Title == "" {
		return
	}
	f.log.Add(seg.FreqHz, seg.Call, songid.Match{Title: seg.Found.Title, Artist: seg.Found.Artist, Source: songid.SourceDJ, At: seg.End})
}

// identify answers a "what's playing" press.
func (f *fmSongs) identify(ctx context.Context, method string) fmSongResult {
	h := f.x.h
	st := h.state()
	if st.Status != "listening" {
		return fmSongResult{Phase: "unavailable", Method: method, Message: "Not listening to a station.", At: time.Now()}
	}
	f.mu.Lock()
	if f.busy {
		f.mu.Unlock()
		return fmSongResult{Phase: "listening", Method: method, Message: "Already identifying.", At: time.Now()}
	}
	f.busy = true
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		f.busy = false
		f.mu.Unlock()
	}()
	res := f.identifyOnce(ctx, method, st)
	f.mu.Lock()
	f.last = res
	f.mu.Unlock()
	if res.Match != nil && f.log != nil {
		pi := uint16(0)
		if st.RDS != nil {
			pi = st.RDS.PICode
		}
		e, _, err := f.log.Add(st.FreqHz, f.x.callFor(st.FreqHz, pi), *res.Match)
		f.mu.Lock()
		f.np = &fmNowPlaying{Title: res.Match.Title, Artist: res.Match.Artist, Source: res.Match.Source, At: time.Now()}
		if err == nil {
			f.npID = e.ID
		}
		f.mu.Unlock()
	}
	return res
}

func (f *fmSongs) identifyOnce(ctx context.Context, method string, st fmState) fmSongResult {
	now := time.Now()
	if method == "auto" || method == "rds" {
		if st.RDS != nil {
			var tt, ta string
			if p := st.RDS.RTPlus; p != nil {
				tt, ta = p.Title, p.Artist
			}
			if m, ok := songid.FromRadioText(st.RDS.RT, tt, ta); ok {
				m.At = now
				return fmSongResult{Phase: "found", Method: m.Source, Match: &m, At: now}
			}
		}
		if method == "rds" || !f.ac.Enabled() {
			msg := "The station is not sending the song title over RDS right now."
			if !f.ac.Enabled() {
				msg += " AcoustID is not set up (ACOUSTID_KEY); Shazam is there if you want to ask it."
			}
			return fmSongResult{Phase: "not_found", Method: "rds", Message: msg, At: now}
		}
		method = "acoustid"
	}
	// Fingerprints want at least 6 s of this station.
	deadline := time.Now().Add(12 * time.Second)
	for f.ring.Seconds() < 6 && time.Now().Before(deadline) {
		if !sleepCtx(ctx, 250*time.Millisecond) {
			return fmSongResult{Phase: "unavailable", Method: method, Message: "cancelled", At: now}
		}
	}
	pcm := f.ring.Snapshot()
	if len(pcm) < 3*fm.MonoRate {
		return fmSongResult{Phase: "unavailable", Method: method, Message: "Not enough audio yet.", At: now}
	}
	var m songid.Match
	var err error
	cctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	switch method {
	case "acoustid":
		m, err = f.ac.IdentifyPCM(cctx, pcm, fm.MonoRate)
	case "shazam":
		m, err = f.sz.Identify(cctx, pcm)
	default:
		return fmSongResult{Phase: "unavailable", Method: method, Message: "method must be auto, rds, acoustid or shazam", At: now}
	}
	switch {
	case err == nil:
		return fmSongResult{Phase: "found", Method: method, Match: &m, At: now}
	case errors.Is(err, songid.ErrNoMatch):
		return fmSongResult{Phase: "not_found", Method: method, Message: "No match. Talk, ads and station IDs never match; try during a song.", At: now}
	case errors.Is(err, songid.ErrNoKey):
		return fmSongResult{Phase: "unavailable", Method: method, Message: "AcoustID needs an application key (ACOUSTID_KEY).", At: now}
	default:
		return fmSongResult{Phase: "unavailable", Method: method, Message: "The service did not answer: " + err.Error(), At: now}
	}
}

func (f *fmSongs) routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/scanner/fm/songid/config", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"rds": true, "acoustid": f.ac.Enabled(), "shazam": true, "shazam_note": shazamNote,
			"acoustid_note": "AcoustID is an open fingerprint database (MusicBrainz). Set ACOUSTID_KEY to an application key from acoustid.org to use it."})
	})
	mux.HandleFunc("GET /api/scanner/fm/songid", func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		r := f.last
		if f.busy {
			r.Phase = "listening"
		}
		f.mu.Unlock()
		writeJSON(w, r)
	})
	mux.HandleFunc("POST /api/scanner/fm/songid", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Method string `json:"method"`
		}
		json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<12)).Decode(&req)
		if req.Method == "" {
			req.Method = "auto"
		}
		writeJSON(w, f.identify(r.Context(), req.Method))
	})
	mux.HandleFunc("GET /api/scanner/fm/songs", func(w http.ResponseWriter, r *http.Request) {
		if f.log == nil {
			httpErr(w, http.StatusServiceUnavailable, f.logErr)
			return
		}
		q := r.URL.Query()
		limit, _ := strconv.Atoi(q.Get("limit"))
		if limit <= 0 || limit > 1000 {
			limit = 100
		}
		var out []songid.Entry
		if fq, err := strconv.ParseInt(q.Get("freq_hz"), 10, 64); err == nil && fq > 0 {
			out = f.log.ListFreq(fq, limit)
		} else {
			out = f.log.List(q.Get("call"), limit)
		}
		if out == nil {
			out = []songid.Entry{}
		}
		if q.Get("liked") == "1" {
			kept := []songid.Entry{}
			for _, e := range out {
				if e.Liked {
					kept = append(kept, e)
				}
			}
			out = kept
		}
		writeJSON(w, map[string]any{"songs": out})
	})
	mux.HandleFunc("PUT /api/scanner/fm/songs/{id}/like", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Liked bool `json:"liked"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<12)).Decode(&req); err != nil {
			httpErr(w, http.StatusBadRequest, err)
			return
		}
		if f.log == nil {
			httpErr(w, http.StatusServiceUnavailable, f.logErr)
			return
		}
		e, err := f.log.SetLiked(r.PathValue("id"), req.Liked)
		if err != nil {
			httpErr(w, http.StatusNotFound, err)
			return
		}
		writeJSON(w, e)
	})
}
