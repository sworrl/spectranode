package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"time"

	"github.com/sworrl/spectranode/internal/lossless"
)

var surveyIDRe = regexp.MustCompile(`^[0-9]{8}T[0-9]{6}Z-[a-z0-9-]+$`)

//go:embed index.html
var indexHTML []byte

func (s *service) serveHTTP(ctx context.Context) error {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(indexHTML)
	})
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok\n")) })
	mux.HandleFunc("GET /api/status", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, s.status()) })
	mux.HandleFunc("GET /api/position", func(w http.ResponseWriter, _ *http.Request) {
		l, err := s.lookNow(time.Now())
		if err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		writeJSON(w, l)
	})
	// Ground track for map overlays: ?minutes=95&step=30s (defaults: one orbit).
	mux.HandleFunc("GET /api/track", func(w http.ResponseWriter, r *http.Request) {
		mins, _ := strconv.Atoi(r.URL.Query().Get("minutes"))
		if mins <= 0 || mins > 24*60 {
			mins = 95
		}
		step, err := time.ParseDuration(r.URL.Query().Get("step"))
		if err != nil || step < 5*time.Second {
			step = 30 * time.Second
		}
		tr, err := s.track(time.Now(), time.Duration(mins)*time.Minute, step)
		if err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		writeJSON(w, tr)
	})
	mux.HandleFunc("GET /api/passes", func(w http.ResponseWriter, _ *http.Request) {
		s.mu.Lock()
		p := s.passes
		s.mu.Unlock()
		writeJSON(w, p)
	})
	mux.HandleFunc("GET /api/images", func(w http.ResponseWriter, _ *http.Request) {
		imgs, err := s.images()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, imgs)
	})
	// Every receivable satellite: the plan for the next 48 h, what was
	// recorded, and what this hardware can't do.
	mux.HandleFunc("GET /api/schedule", func(w http.ResponseWriter, _ *http.Request) {
		s.mu.Lock()
		sched := append([]Planned(nil), s.schedule...)
		cur := s.current
		s.mu.Unlock()
		if cur != nil {
			for i := range sched {
				if sched[i].Key() == cur.Key() {
					sched[i].Status = "recording"
				}
			}
		}
		writeJSON(w, sched)
	})
	mux.HandleFunc("GET /api/recordings", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, s.recordings()) })
	mux.HandleFunc("GET /api/targets", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{
			"targets":        targets(s.cfg, s.isEnabled()),
			"not_receivable": notReceivable,
		})
	})
	// Pass audio as stored: FLAC as audio/flac, .wav.zst decoded on the fly
	// (Range works from its seek table). An old .wav link finds the
	// compressed file.
	mux.HandleFunc("GET /audio/{file}", func(w http.ResponseWriter, r *http.Request) {
		p, ok := lossless.FindAudio(filepath.Join(s.cfg.DataDir, "audio"), r.PathValue("file"))
		if !ok {
			if rec, gone := s.removedAudio(r.PathValue("file")); gone {
				// Retention deleted it (retention.go): say so, not 404.
				w.Header().Set("Cache-Control", "no-store")
				when := "earlier"
				if rec.RemovedAt != nil {
					when = "on " + rec.RemovedAt.Local().Format("2 Jan 15:04")
				}
				http.Error(w, fmt.Sprintf("This %s pass's audio was removed %s: %s. The pass record and its numbers are kept.",
					rec.Name, when, rec.AudioRemoved), http.StatusGone)
				return
			}
			http.NotFound(w, r)
			return
		}
		lossless.ServeAudio(w, r, p)
	})
	mux.Handle("GET /api/lossless", s.lossless)
	mux.HandleFunc("GET /api/retention", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, s.retentionStatus()) })

	// Spectrum surveys. POST /api/survey?label=window&start_mhz=24&stop_mhz=1700&step_khz=100&seconds=60&gain=40
	mux.HandleFunc("POST /api/survey", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		num := func(k string, def float64) float64 {
			if v, err := strconv.ParseFloat(q.Get(k), 64); err == nil {
				return v
			}
			return def
		}
		gain := q.Get("gain")
		if gain == "" {
			gain = s.cfg.SurveyGain
		}
		sv, err := s.startSurvey(ctx, surveyReq{
			Label:   q.Get("label"),
			StartHz: int64(num("start_mhz", 24) * 1e6),
			StopHz:  int64(num("stop_mhz", 1700) * 1e6),
			StepHz:  int64(num("step_khz", 100) * 1e3),
			Seconds: int(num("seconds", 60)),
			Gain:    gain,
		})
		if err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		writeJSON(w, sv)
	})
	mux.HandleFunc("GET /api/survey", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, s.currentSurvey()) })
	mux.HandleFunc("GET /api/surveys", func(w http.ResponseWriter, _ *http.Request) {
		list, err := s.surveys()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, list)
	})
	mux.HandleFunc("GET /api/surveys/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if !surveyIDRe.MatchString(id) {
			http.NotFound(w, r)
			return
		}
		b, err := os.ReadFile(filepath.Join(s.surveyDir(), id+".json"))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write(b)
	})

	// Products as stored (PNG or lossless WebP); a .png link to an image
	// since converted to WebP gets the WebP.
	mux.HandleFunc("GET /images/{file}", func(w http.ResponseWriter, r *http.Request) {
		p, ok := lossless.FindImage(filepath.Join(s.cfg.DataDir, "images"), r.PathValue("file"))
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "public, max-age=86400")
		lossless.ServeImage(w, r, p)
	})

	srv := &http.Server{Addr: s.cfg.HTTPAddr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(sctx)
	}()
	s.log.Info("http listening", "addr", s.cfg.HTTPAddr)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}
