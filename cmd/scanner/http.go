package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/sworrl/spectranode/internal/freqdb"
	"github.com/sworrl/spectranode/internal/lossless"
	"github.com/sworrl/spectranode/internal/sdrpool"
)

func (s *service) recoverMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				s.log.Error("http handler panic", "method", r.Method, "path", r.URL.Path, "panic", rec, "stack", string(debug.Stack()))
				httpErr(w, http.StatusInternalServerError, fmt.Errorf("internal server error"))
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func sprintf(f string, a ...any) string { return fmt.Sprintf(f, a...) }

func atoi(s string) (int, error) { return strconv.Atoi(strings.TrimSpace(s)) }

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(v)
}

func httpErr(w http.ResponseWriter, code int, err error) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
}

func (s *service) serveHTTP(ctx context.Context) error {
	mux := http.NewServeMux()
	s.wx.routes(mux)
	s.alerts.routes(mux) // /api/weather/alerts (wxalert.go)
	s.ladder.routes(mux) // /api/sdr/ladder (ladder.go)
	s.sensors.routes(mux)
	s.clean.routes(mux) // /api/scanner/cleanup (cleanup.go)
	s.registerLiveClean(mux) // /api/scanner/liveclean (livecleanup.go)
	s.sensors.locateRoutes(mux) // sensorlocate.go
	mux.HandleFunc("GET /api/audio/live", s.live.serve)
	mux.HandleFunc("GET /api/sdr/assign", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, s.tasks.list()) })
	mux.HandleFunc("PUT /api/sdr/assign/{device}", func(w http.ResponseWriter, r *http.Request) {
		var a Assignment
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&a); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		a.Device = r.PathValue("device")
		out, err := s.tasks.set(a)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, out)
	})
	mux.HandleFunc("GET /api/sdr/timeline", func(w http.ResponseWriter, r *http.Request) {
		hours, err := strconv.ParseFloat(r.URL.Query().Get("hours"), 64)
		if err != nil || hours <= 0 || hours > 48 {
			hours = 6
		}
		writeJSON(w, s.tasks.timeline(time.Now().Add(-time.Duration(hours*float64(time.Hour)))))
	})
	// The pass recorder asks which dongle it records on.
	mux.HandleFunc("GET /api/sdr/role/passes", func(w http.ResponseWriter, _ *http.Request) {
		dev := s.tasks.passesDevice()
		out := map[string]any{"device": dev}
		if d, ok := s.pool.Find(dev); ok {
			if a := s.tasks.get(d); a.PPM != nil {
				out["ppm"] = *a.PPM
			}
		}
		writeJSON(w, out)
	})
	mux.HandleFunc("GET /api/audio/now", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, s.live.playing()) })
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok\n")) })

	// ---- scanner
	s.tests.routes(mux)
	s.registerFFT(mux)     // spectrum snapshots, peeks and FFT stats (fftstats.go)
	s.registerDigital(mux) // digital / coded transmissions (digital.go)
	s.registerIQSnap(mux)  // raw IQ snapshots through the lease system (iqsnap.go)
	s.registerTones(mux)   // tones and signalling after each clip, backfill (tones.go)
	s.vehicles.routes(mux)
	s.usb.routes(mux) // USB recovery state and actions (usbrecover.go)
	if s.diag != nil {
		s.diag.routes(mux) // radio & antenna diagnostics (diag.go)
	}

	s.registerSpeakers(mux) // speakers, LAN only (speakerhttp.go)
	s.retentionRoutes(mux)  // clip retention and the keep star (retention.go)
	s.fm.routes(mux)        // FM listen, stations, song ID (fmhttp.go)
	mux.HandleFunc("GET /api/scanner/state", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, s.scan.state()) })
	mux.HandleFunc("POST /api/scanner/control", func(w http.ResponseWriter, r *http.Request) {
		var c control
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&c); err != nil {
			httpErr(w, http.StatusBadRequest, err)
			return
		}
		if err := s.scan.control(c); err != nil {
			httpErr(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, s.scan.state())
	})
	mux.HandleFunc("GET /api/scanner/channels", func(w http.ResponseWriter, _ *http.Request) {
		s.scan.mu.Lock()
		out := struct {
			Channels []channel `json:"channels"`
			Windows  []window  `json:"windows"`
		}{s.scan.channels, s.scan.windows}
		s.scan.mu.Unlock()
		if out.Channels == nil {
			out.Channels, out.Windows = []channel{}, []window{}
		}
		writeJSON(w, out)
	})
	mux.HandleFunc("GET /api/scanner/hits", func(w http.ResponseWriter, r *http.Request) {
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		if limit <= 0 || limit > 1000 {
			limit = 100
		}
		var since time.Time
		if v := r.URL.Query().Get("since"); v != "" {
			since, _ = time.Parse(time.RFC3339, v)
		}
		writeJSON(w, s.hits.list(limit, since))
	})
	// Clips as stored (lossless.go): FLAC as audio/flac, .wav.zst decoded
	// on the fly with Range. A .wav name finds the compressed file.
	mux.HandleFunc("GET /api/scanner/audio/{file}", func(w http.ResponseWriter, r *http.Request) {
		if !storedClipRe.MatchString(r.PathValue("file")) {
			http.NotFound(w, r)
			return
		}
		p, ok := lossless.FindAudio(filepath.Join(s.cfg.DataDir, "scanner", "audio"), r.PathValue("file"))
		if !ok {
			http.NotFound(w, r)
			return
		}
		lossless.ServeAudio(w, r, p)
	})
	mux.HandleFunc("GET /api/lossless", func(w http.ResponseWriter, r *http.Request) {
		if clipStore == nil {
			http.Error(w, "starting", http.StatusServiceUnavailable)
			return
		}
		clipStore.ServeHTTP(w, r)
	})
	mux.HandleFunc("GET /api/sdr", func(w http.ResponseWriter, _ *http.Request) {
		gs, up := s.guard.Status()
		st := s.scan.state()
		type dongle struct {
			sdrpool.DevState
			Duty   string       `json:"duty"`
			Reason string       `json:"reason"`
			Since  time.Time    `json:"duty_since"`
			Worker *workerState `json:"worker,omitempty"`
			Assign Assignment   `json:"assign"`
			Task   *TaskStats   `json:"task,omitempty"`
		}
		var out []dongle
		for _, d := range st.Dongles {
			dg := dongle{DevState: d, Duty: "idle", Reason: "not used by the scanner (SCANNER_SDRS) or the duty cycle is off",
				Assign: s.tasks.get(d.Device), Task: s.tasks.statsFor(d.ID)}
			for i := range st.Workers {
				if st.Workers[i].Device == d.ID {
					wk := st.Workers[i]
					dg.Duty, dg.Reason, dg.Since, dg.Worker = wk.Duty, wk.Reason, wk.Since, &wk
				}
			}
			if !d.ReservedUntil.IsZero() {
				dg.Duty, dg.Reason = "pass", d.ReservedFor
			}
			out = append(out, dg)
		}
		if out == nil {
			out = []dongle{}
		}
		writeJSON(w, map[string]any{"dongles": out, "guard": gs, "guard_windows": up, "duty_cycle": st.DutyOn, "duty_weights": st.Weights})
	})

	// ---- mapping (duty cycle)
	mux.HandleFunc("GET /api/mapping/rows", func(w http.ResponseWriter, r *http.Request) {
		to := time.Now()
		from := to.Add(-24 * time.Hour)
		if v, err := time.Parse(time.RFC3339, r.URL.Query().Get("from")); err == nil {
			from = v
		}
		if v, err := time.Parse(time.RFC3339, r.URL.Query().Get("to")); err == nil {
			to = v
		}
		rows, err := s.scan.maps.rows(from, to, int64(qf(r, "start_hz", 0)), int64(qf(r, "stop_hz", 0)), int(qf(r, "bins", 2048)), int(qf(r, "limit", 2000)))
		if err != nil {
			httpErr(w, http.StatusInternalServerError, err)
			return
		}
		if rows == nil {
			rows = []mapRow{}
		}
		writeJSON(w, rows)
	})
	mux.HandleFunc("GET /api/mapping/occupancy", func(w http.ResponseWriter, _ *http.Request) {
		o := s.scan.maps.occupancy()
		if o == nil {
			writeJSON(w, map[string]any{"buckets": 0})
			return
		}
		writeJSON(w, o)
	})
	s.registerMapChanges(mux) // mapchange.go
	mux.HandleFunc("GET /api/mapping/coverage", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, s.scan.heard.coverage(r.URL.Query().Get("signal_id"), int64(qf(r, "freq_hz", 0)), int(qf(r, "limit", 5000))))
	})
	mux.HandleFunc("GET /api/freqdb/heard", func(w http.ResponseWriter, r *http.Request) {
		list := s.scan.heard.list()
		if n := int(qf(r, "limit", 500)); n > 0 && len(list) > n {
			list = list[:n]
		}
		writeJSON(w, list)
	})
	mux.HandleFunc("GET /api/freqdb/discovered", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, s.scan.heard.discoveries()) })

	// ---- frequency database
	mux.HandleFunc("GET /api/freqdb/search", func(w http.ResponseWriter, r *http.Request) {
		q, err := parseQuery(r, s)
		if err != nil {
			httpErr(w, http.StatusBadRequest, err)
			return
		}
		hits := s.db.Search(q)
		type annotated struct {
			freqdb.Hit
			Heard *heardInfo `json:"heard,omitempty"`
		}
		out := make([]annotated, 0, len(hits))
		for _, h := range hits {
			a := annotated{Hit: h}
			if hi, ok := s.scan.heard.get(h.ID); ok {
				a.Heard = &hi
			}
			out = append(out, a)
		}
		writeJSON(w, out)
	})
	mux.HandleFunc("GET /api/freqdb/lookup", func(w http.ResponseWriter, r *http.Request) {
		f, err := strconv.ParseFloat(r.URL.Query().Get("freq_hz"), 64)
		if err != nil {
			httpErr(w, http.StatusBadRequest, errors.New("freq_hz required"))
			return
		}
		tol := int64(qf(r, "tol_hz", 5_000))
		lat, lon := s.position()
		h, ok := s.db.Nearest(int64(f), tol, lat, lon)
		if !ok {
			http.NotFound(w, r)
			return
		}
		writeJSON(w, h)
	})
	mux.HandleFunc("GET /api/freqdb/signal", func(w http.ResponseWriter, r *http.Request) {
		sig, ok := s.db.Get(r.URL.Query().Get("id"))
		if !ok {
			http.NotFound(w, r)
			return
		}
		writeJSON(w, sig)
	})
	mux.HandleFunc("GET /api/freqdb/stats", func(w http.ResponseWriter, _ *http.Request) {
		s.dbMu.Lock()
		building, berr := s.building, s.buildErr
		s.dbMu.Unlock()
		writeJSON(w, map[string]any{"stats": s.db.Stats(freqdb.R820T), "building": building, "last_errors": berr})
	})
	mux.HandleFunc("POST /api/freqdb/rebuild", func(w http.ResponseWriter, _ *http.Request) {
		go s.rebuildDB(ctx)
		w.WriteHeader(http.StatusAccepted)
		writeJSON(w, map[string]string{"status": "rebuilding"})
	})

	// ---- spectrum
	mux.HandleFunc("GET /api/spectrum/state", func(w http.ResponseWriter, _ *http.Request) {
		set, st, e, clients := s.spec.settings()
		s.spec.mu.Lock()
		var meta *specMeta
		if s.spec.frame != nil {
			m := s.spec.frame.meta
			meta = &m
		}
		s.spec.mu.Unlock()
		writeJSON(w, map[string]any{"settings": set, "status": st, "error": e, "clients": clients, "current": meta})
	})
	mux.HandleFunc("POST /api/spectrum/tune", func(w http.ResponseWriter, r *http.Request) {
		set, _, _, _ := s.spec.settings()
		q := r.URL.Query()
		i64 := func(k string, p *int64) {
			if v, err := strconv.ParseFloat(q.Get(k), 64); err == nil {
				*p = int64(v)
			}
		}
		if v := q.Get("mode"); v != "" {
			set.Mode = v
		} else if q.Get("center_hz") != "" {
			set.Mode = "live"
		}
		if q.Has("device") {
			set.Device = q.Get("device")
		}
		i64("center_hz", &set.CenterHz)
		i64("span_hz", &set.SpanHz)
		i64("start_hz", &set.StartHz)
		i64("stop_hz", &set.StopHz)
		i64("bin_hz", &set.BinHz)
		if v, err := strconv.Atoi(q.Get("fft")); err == nil {
			set.FFT = v
		}
		if v, err := strconv.Atoi(q.Get("avg")); err == nil {
			set.Avg = v
		}
		if v := q.Get("window"); v != "" {
			set.Window = v
		}
		if v := q.Get("gain"); v == "auto" {
			set.Gain = -1
		} else if g, err := strconv.ParseFloat(v, 64); err == nil {
			set.Gain = int(g*10 + 0.5)
		}
		if v, err := strconv.ParseFloat(q.Get("interval"), 64); err == nil {
			set.Interval = v
		}
		if set.Mode != "stop" && set.Device != "" {
			if err := s.mayBorrow(set.Device, "", "the live spectrum"); err != nil {
				httpErr(w, http.StatusConflict, err)
				return
			}
		}
		if err := s.spec.tune(set); err != nil {
			httpErr(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, set)
	})
	mux.HandleFunc("GET /api/spectrum/stream", s.spec.serveWS)

	srv := &http.Server{Addr: s.cfg.HTTPAddr, Handler: s.recoverMiddleware(mux), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute}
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

// parseQuery: lat lon radius_km min_hz max_hz (or min_mhz/max_mhz) cat (comma
// list) q receivable=1 local=1 sort=distance limit. Without lat/lon the
// station's position is used.
func parseQuery(r *http.Request, s *service) (freqdb.Query, error) {
	v := r.URL.Query()
	lat, lon := s.position()
	q := freqdb.Query{Lat: qf(r, "lat", lat), Lon: qf(r, "lon", lon), RadiusKm: qf(r, "radius_km", 0),
		Text: v.Get("q"), SortBy: v.Get("sort"), Limit: int(qf(r, "limit", 500)), LocalOnly: v.Get("local") == "1"}
	q.MinHz, q.MaxHz = int64(qf(r, "min_hz", qf(r, "min_mhz", 0)*1e6)), int64(qf(r, "max_hz", qf(r, "max_mhz", 0)*1e6))
	if c := v.Get("cat"); c != "" {
		q.Categories = strings.Split(c, ",")
	}
	if v.Get("receivable") == "1" {
		hw := freqdb.R820T
		q.Receivable = &hw
	}
	if q.Limit <= 0 || q.Limit > 20000 {
		return q, errors.New("limit 1–20000")
	}
	return q, nil
}
