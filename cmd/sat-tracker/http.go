package main

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/sworrl/spectranode/internal/orbit"
)

// LiveDownlink is a downlink with the Doppler-corrected frequency now.
type LiveDownlink struct {
	Downlink
	NowHz int64 `json:"now_hz,omitempty"`
}

// Now is where a satellite is at one instant.
type Now struct {
	orbit.Look
	RangeRate   float64 `json:"range_rate_kms"`
	FootprintKm float64 `json:"footprint_km"`
	Visible     bool    `json:"visible"`
}

// SatView is one satellite for /api/sats.
type SatView struct {
	NORAD     int            `json:"norad"`
	Name      string         `json:"name"`
	Category  string         `json:"category"`
	Note      string         `json:"note,omitempty"`
	Downlinks []LiveDownlink `json:"downlinks"`
	TLEEpoch  time.Time      `json:"tle_epoch"`
	Now       *Now           `json:"now,omitempty"`
	NextPass  *orbit.Pass    `json:"next_pass,omitempty"`
}

func (s *service) snapshot() []*sat {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sats
}

func (s *service) find(id int) *sat {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.byID[id]
}

func (st *sat) now(t time.Time) *Now {
	l, err := st.pred.LookAt(t)
	if err != nil {
		return nil
	}
	rr, _ := st.pred.RangeRate(t)
	return &Now{Look: round(l), RangeRate: math.Round(rr*1000) / 1000, FootprintKm: math.Round(orbit.FootprintKm(l.AltKm)), Visible: l.ElDeg > 0}
}

func liveDownlinks(dl []Downlink, rr float64, ok bool) []LiveDownlink {
	out := make([]LiveDownlink, 0, len(dl))
	for _, d := range dl {
		v := LiveDownlink{Downlink: d}
		if ok {
			v.NowHz = int64(math.Round(orbit.Doppler(float64(d.Hz), rr)))
		}
		out = append(out, v)
	}
	return out
}

func (s *service) views(t time.Time, withPass bool) []SatView {
	sats := s.snapshot()
	out := make([]SatView, 0, len(sats))
	for _, st := range sats {
		v := SatView{NORAD: st.NORAD, Name: st.Name, Category: st.Category, Note: st.Note, TLEEpoch: st.tle.Epoch, Now: st.now(t)}
		rr := 0.0
		if v.Now != nil {
			rr = v.Now.RangeRate
		}
		v.Downlinks = liveDownlinks(st.Downlinks, rr, v.Now != nil)
		if withPass {
			s.mu.Lock()
			for _, p := range st.passes {
				if p.LOS.After(t) {
					p := p
					v.NextPass = &p
					break
				}
			}
			s.mu.Unlock()
		}
		out = append(out, v)
	}
	return out
}

func round(l orbit.Look) orbit.Look {
	r := func(v, k float64) float64 { return math.Round(v*k) / k }
	l.AzDeg, l.ElDeg, l.RangeKm = r(l.AzDeg, 10), r(l.ElDeg, 10), r(l.RangeKm, 1)
	l.SubLat, l.SubLon, l.AltKm = r(l.SubLat, 1e4), r(l.SubLon, 1e4), r(l.AltKm, 10)
	return l
}

// periodMin is the orbital period from the mean motion in line 2.
func periodMin(t orbit.TLE) float64 {
	mm, err := strconv.ParseFloat(t.Line2[52:63], 64)
	if err != nil || mm <= 0 {
		return 95
	}
	return 1440 / mm
}

func (s *service) serveHTTP(ctx context.Context) error {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok\n")) })

	mux.HandleFunc("GET /api/observer", func(w http.ResponseWriter, _ *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		writeJSON(w, map[string]any{
			"observer": s.obs, "source": s.obsSrc,
			"tle_sets": len(s.tles), "tle_loaded": s.loadedAt, "tle_error": s.tleErr, "groups": s.cfg.TLEGroups, "feeds": s.cfg.TLEURLs, "missing": s.missing,
			"tracked": len(s.sats), "passes_computed": s.passTime, "pass_hours": s.cfg.PassHours,
		})
	})

	// Where to point an antenna at a satellite right now: look angles, how
	// fast they change (for smooth interpolation between polls), live
	// Doppler of each downlink, and the current or next pass.
	mux.HandleFunc("GET /api/sats/{norad}/aim", func(w http.ResponseWriter, r *http.Request) {
		st := s.lookup(w, r)
		if st == nil {
			return
		}
		now := time.Now()
		l0, err0 := st.pred.LookAt(now)
		l1, err1 := st.pred.LookAt(now.Add(time.Second))
		if err0 != nil || err1 != nil {
			http.Error(w, "no look angle", http.StatusServiceUnavailable)
			return
		}
		daz := l1.AzDeg - l0.AzDeg
		if daz > 180 {
			daz -= 360
		} else if daz < -180 {
			daz += 360
		}
		rr, _ := st.pred.RangeRate(now)
		var pass *orbit.Pass
		s.mu.Lock()
		for i := range st.passes {
			if st.passes[i].LOS.After(now) {
				p := st.passes[i]
				pass = &p
				break
			}
		}
		s.mu.Unlock()
		writeJSON(w, map[string]any{"kind": "sat", "norad": st.NORAD, "name": st.Name, "time": now.UTC(),
			"az_deg": math.Round(l0.AzDeg*100) / 100, "el_deg": math.Round(l0.ElDeg*100) / 100,
			"az_rate": math.Round(daz*1000) / 1000, "el_rate": math.Round((l1.ElDeg-l0.ElDeg)*1000) / 1000,
			"range_km": math.Round(l0.RangeKm), "range_rate": math.Round(rr*1000) / 1000,
			"downlinks": liveDownlinks(st.Downlinks, rr, true), "pass": pass})
	})

	mux.HandleFunc("GET /api/sats", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, s.views(time.Now(), true))
	})

	// Compact positions for every tracked satellite: cheap to poll.
	mux.HandleFunc("GET /api/sats/positions", func(w http.ResponseWriter, _ *http.Request) {
		type pos struct {
			N   int     `json:"n"`
			Lat float64 `json:"lat"`
			Lon float64 `json:"lon"`
			Alt float64 `json:"alt"`
			Az  float64 `json:"az"`
			El  float64 `json:"el"`
			RR  float64 `json:"rr"`
		}
		now := time.Now()
		var out []pos
		for _, st := range s.snapshot() {
			if n := st.now(now); n != nil {
				out = append(out, pos{st.NORAD, n.SubLat, n.SubLon, n.AltKm, n.AzDeg, n.ElDeg, n.RangeRate})
			}
		}
		writeJSON(w, map[string]any{"time": now.UTC(), "sats": out})
	})

	// Ground track: ?minutes= ahead (default one orbit), ?past= behind
	// (default a third of an orbit), ?step= (default 30s).
	mux.HandleFunc("GET /api/sats/{norad}/track", func(w http.ResponseWriter, r *http.Request) {
		st := s.lookup(w, r)
		if st == nil {
			return
		}
		per := periodMin(st.tle)
		ahead := queryFloat(r, "minutes", per, 1, 24*60)
		past := queryFloat(r, "past", per/3, 0, 24*60)
		step, err := time.ParseDuration(r.URL.Query().Get("step"))
		if err != nil || step < 5*time.Second {
			step = 30 * time.Second
		}
		type pt struct {
			T   time.Time `json:"t"`
			Lat float64   `json:"lat"`
			Lon float64   `json:"lon"`
		}
		now := time.Now().Truncate(time.Second)
		var out []pt
		for t := now.Add(-time.Duration(past * float64(time.Minute))); !t.After(now.Add(time.Duration(ahead * float64(time.Minute)))); t = t.Add(step) {
			if l, err := st.pred.LookAt(t); err == nil {
				l = round(l)
				out = append(out, pt{t.UTC(), l.SubLat, l.SubLon})
			}
		}
		writeJSON(w, map[string]any{"norad": st.NORAD, "period_min": math.Round(per*10) / 10, "now": now.UTC(), "points": out})
	})

	mux.HandleFunc("GET /api/sats/{norad}/passes", func(w http.ResponseWriter, r *http.Request) {
		st := s.lookup(w, r)
		if st == nil {
			return
		}
		hours := queryFloat(r, "hours", s.cfg.PassHours, 1, 168)
		now := time.Now()
		var out []orbit.Pass
		if hours <= s.cfg.PassHours {
			s.mu.Lock()
			for _, p := range st.passes {
				if p.LOS.After(now) && p.AOS.Before(now.Add(time.Duration(hours*float64(time.Hour)))) {
					out = append(out, p)
				}
			}
			s.mu.Unlock()
		} else {
			out = st.pred.Passes(now.Truncate(time.Second), time.Duration(hours*float64(time.Hour)), s.cfg.MinEl)
		}
		if out == nil {
			out = []orbit.Pass{}
		}
		writeJSON(w, out)
	})

	// One pass in detail: ?aos=RFC3339 (default: the next pass), ?step=10s.
	mux.HandleFunc("GET /api/sats/{norad}/pass", func(w http.ResponseWriter, r *http.Request) {
		st := s.lookup(w, r)
		if st == nil {
			return
		}
		ps, ok := s.passNear(st, r.URL.Query().Get("aos"))
		if !ok {
			http.Error(w, "no such pass", http.StatusNotFound)
			return
		}
		step, err := time.ParseDuration(r.URL.Query().Get("step"))
		if err != nil || step < 2*time.Second {
			step = 10 * time.Second
		}
		type sample struct {
			T         time.Time `json:"t"`
			Az        float64   `json:"az"`
			El        float64   `json:"el"`
			RangeKm   float64   `json:"range_km"`
			RangeRate float64   `json:"range_rate_kms"`
			Hz        []int64   `json:"hz"` // per downlink, Doppler-corrected
		}
		var out []sample
		for t := ps.AOS; !t.After(ps.LOS); t = t.Add(step) {
			l, err := st.pred.LookAt(t)
			if err != nil {
				continue
			}
			rr, _ := st.pred.RangeRate(t)
			sm := sample{T: t.UTC(), Az: math.Round(l.AzDeg*10) / 10, El: math.Round(l.ElDeg*10) / 10, RangeKm: math.Round(l.RangeKm), RangeRate: math.Round(rr*1000) / 1000}
			for _, d := range st.Downlinks {
				sm.Hz = append(sm.Hz, int64(math.Round(orbit.Doppler(float64(d.Hz), rr))))
			}
			out = append(out, sm)
		}
		writeJSON(w, map[string]any{"norad": st.NORAD, "name": st.Name, "pass": ps, "downlinks": st.Downlinks, "samples": out})
	})

	mux.HandleFunc("GET /api/passes", func(w http.ResponseWriter, r *http.Request) {
		hours := queryFloat(r, "hours", 24, 1, s.cfg.PassHours)
		minEl := queryFloat(r, "min_el", 0, 0, 90)
		out := s.timeline(time.Now(), time.Duration(hours*float64(time.Hour)), minEl)
		if out == nil {
			out = []TimedPass{}
		}
		writeJSON(w, out)
	})

	srv := &http.Server{Addr: s.cfg.HTTPAddr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(sctx)
	}()
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func (s *service) lookup(w http.ResponseWriter, r *http.Request) *sat {
	id, err := strconv.Atoi(r.PathValue("norad"))
	if err != nil {
		http.Error(w, "bad catalogue number", http.StatusBadRequest)
		return nil
	}
	st := s.find(id)
	if st == nil {
		http.Error(w, "satellite not tracked", http.StatusNotFound)
	}
	return st
}

// passNear finds the cached pass whose AOS is within 2 minutes of aos, or
// the next pass when aos is empty; otherwise it predicts around aos.
func (s *service) passNear(st *sat, aos string) (orbit.Pass, bool) {
	now := time.Now()
	s.mu.Lock()
	passes := st.passes
	s.mu.Unlock()
	if aos == "" {
		for _, p := range passes {
			if p.LOS.After(now) {
				return p, true
			}
		}
		return orbit.Pass{}, false
	}
	t, err := time.Parse(time.RFC3339, aos)
	if err != nil {
		return orbit.Pass{}, false
	}
	near := func(ps []orbit.Pass) (orbit.Pass, bool) {
		for _, p := range ps {
			if d := p.AOS.Sub(t); d > -2*time.Minute && d < 2*time.Minute {
				return p, true
			}
		}
		return orbit.Pass{}, false
	}
	if p, ok := near(passes); ok {
		return p, true
	}
	return near(st.pred.Passes(t.Add(-5*time.Minute), 30*time.Minute, s.cfg.MinEl))
}

func queryFloat(r *http.Request, key string, def, lo, hi float64) float64 {
	v, err := strconv.ParseFloat(r.URL.Query().Get(key), 64)
	if err != nil || math.IsNaN(v) {
		return def
	}
	return math.Max(lo, math.Min(hi, v))
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(v)
}
