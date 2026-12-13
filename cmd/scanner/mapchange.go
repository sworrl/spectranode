package main

// Change points on the mapping sweeps: per 100 kHz bin, when did the level
// above the local floor change for good? Bayesian online change-point
// detection (internal/changepoint, Adams & MacKay 2007) on each bin that
// ever stood out, then neighbouring bins that changed in the same sweep
// are merged into one emitter. The hour-of-day occupancy says how busy a
// slice is on average; this says "this carrier wasn't here before
// Tuesday" or "it went quiet at 03:10".
//
//	GET /api/mapping/changes?days=7

import (
	"encoding/base64"
	"math"
	"net/http"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/sworrl/spectranode/internal/changepoint"
)

// Bins the detector looks at: at least this far over the local floor in
// at least two sweeps. Kinds are judged against the on / off levels.
const (
	chgCandDB = 10.0
	chgOnDB   = 10.0
	chgOffDB  = 5.0
	chgStepDB = 6.0
)

var chgParams = changepoint.Params{
	Lambda: 1000, // a bin changes for good rarely: about once per 1000 sweeps (two weeks at 72 a day)
	Prior:  changepoint.Prior{Mu: 0, Kappa: 0.01, Alpha: 1, Beta: 4},
	MaxRun: 600, Delay: 3, MinP: 0.6,
}

type mapChange struct {
	FreqHz   int64     `json:"freq_hz"`
	WidthHz  int64     `json:"width_hz"`
	T        time.Time `json:"t"`         // first sweep of the new level
	Prev     time.Time `json:"prev"`      // last sweep at the old level
	Kind     string    `json:"kind"`      // appeared | gone | stronger | weaker
	BeforeDB float64   `json:"before_db"` // mean level over the local floor, before
	AfterDB  float64   `json:"after_db"`  // and after
	P        float64   `json:"p"`         // posterior of a change there, 3 sweeps later
	Name     string    `json:"name,omitempty"`
	Spur     bool      `json:"spur_suspect,omitempty"`
}

type changeReport struct {
	Computed   time.Time   `json:"computed"`
	Sweeps     int         `json:"sweeps"`
	From       time.Time   `json:"from"`
	To         time.Time   `json:"to"`
	Candidates int         `json:"candidate_bins"`
	Skipped    []time.Time `json:"skipped_sweeps,omitempty"` // whole-band level shifts, left out
	Changes    []mapChange `json:"changes"`
	Note       string      `json:"note"`
}

// rowDB turns a stored row back into dB (NaN for missing bins).
func rowDB(r mapRow) []float64 {
	raw, err := base64.StdEncoding.DecodeString(r.Data)
	if err != nil {
		return nil
	}
	out := make([]float64, len(raw))
	for i, b := range raw {
		if b == 0 {
			out[i] = math.NaN()
			continue
		}
		out[i] = r.DBMin + float64(b)*r.DBStep
	}
	return out
}

// mapChanges runs the detector over full-resolution rows (oldest first).
func mapChanges(rows []mapRow, name func(f int64) string) changeReport {
	rep := changeReport{Computed: time.Now(), Sweeps: len(rows),
		Note: "Per 100 kHz bin, the level over the local floor (running median of ±2 MHz) in each sweep, fed to Bayesian online change-point detection (constant hazard 1/1000, Normal–Gamma stretches). A change is reported when, three sweeps later, the posterior that a new stretch began there is over 0.6. Sweeps where most standing-out bins moved together (gain or antenna change) are left out."}
	if len(rows) < 8 {
		return rep
	}
	rep.From, rep.To = rows[0].T, rows[len(rows)-1].T
	// keep only rows with the same layout as the newest
	ref := rows[len(rows)-1]
	var lv [][]float64
	var ts []time.Time
	for _, r := range rows {
		if r.StartHz != ref.StartHz || r.BinHz != ref.BinHz || r.Bins != ref.Bins {
			continue
		}
		row := rowDB(r)
		if row == nil {
			continue
		}
		fl := localFloor(row, 20)
		for k := range row {
			row[k] -= fl[k]
		}
		lv, ts = append(lv, row), append(ts, r.T)
	}
	if len(lv) < 8 {
		return rep
	}
	nb := len(lv[0])
	var cand []int
	for k := 0; k < nb; k++ {
		n := 0
		for t := range lv {
			if v := lv[t][k]; !math.IsNaN(v) && v >= chgCandDB {
				n++
			}
		}
		if n >= 2 {
			cand = append(cand, k)
		}
	}
	rep.Candidates = len(cand)
	// Whole-band shifts: a sweep where most candidates sit ≥ 6 dB off their
	// own median moved because of the receiver, not the emitters.
	med := make([]float64, len(cand))
	for i, k := range cand {
		col := make([]float64, 0, len(lv))
		for t := range lv {
			if !math.IsNaN(lv[t][k]) {
				col = append(col, lv[t][k])
			}
		}
		sort.Float64s(col)
		if len(col) > 0 {
			med[i] = col[len(col)/2]
		}
	}
	skip := make([]bool, len(lv))
	for t := range lv {
		off := 0
		for i, k := range cand {
			if v := lv[t][k]; !math.IsNaN(v) && math.Abs(v-med[i]) >= chgStepDB {
				off++
			}
		}
		if len(cand) >= 20 && float64(off) > 0.5*float64(len(cand)) {
			skip[t] = true
			rep.Skipped = append(rep.Skipped, ts[t])
		}
	}
	type ev struct {
		k, t    int
		b, a, p float64
		kind    string
		prevT   int
	}
	var evs []ev
	x := make([]float64, len(lv))
	for _, k := range cand {
		for t := range lv {
			x[t] = lv[t][k]
			if skip[t] {
				x[t] = math.NaN()
			}
		}
		ch, _ := changepoint.Detect(x, chgParams)
		for _, c := range ch {
			kind := ""
			switch {
			case c.Before < chgOffDB && c.After >= chgOnDB:
				kind = "appeared"
			case c.Before >= chgOnDB && c.After < chgOffDB:
				kind = "gone"
			case c.After-c.Before >= chgStepDB:
				kind = "stronger"
			case c.Before-c.After >= chgStepDB:
				kind = "weaker"
			}
			if kind == "" {
				continue
			}
			prev := c.Index - 1
			for prev > 0 && math.IsNaN(x[prev]) {
				prev--
			}
			evs = append(evs, ev{k, c.Index, c.Before, c.After, c.P, kind, max(prev, 0)})
		}
	}
	// merge neighbouring bins that changed the same way within a sweep
	sort.Slice(evs, func(i, j int) bool {
		if evs[i].kind != evs[j].kind {
			return evs[i].kind < evs[j].kind
		}
		if evs[i].t != evs[j].t {
			return evs[i].t < evs[j].t
		}
		return evs[i].k < evs[j].k
	})
	used := make([]bool, len(evs))
	for i := range evs {
		if used[i] {
			continue
		}
		g := []int{i}
		used[i] = true
		for j := i + 1; j < len(evs); j++ {
			if used[j] || evs[j].kind != evs[i].kind || iabs(evs[j].t-evs[i].t) > 1 {
				continue
			}
			last := evs[g[len(g)-1]]
			if evs[j].k-last.k <= 2 && evs[j].k > last.k {
				g = append(g, j)
				used[j] = true
			}
		}
		lo, hi := evs[g[0]].k, evs[g[len(g)-1]].k
		best := g[0]
		for _, j := range g {
			if math.Abs(evs[j].a-evs[j].b) > math.Abs(evs[best].a-evs[best].b) {
				best = j
			}
		}
		e := evs[best]
		f := ref.StartHz + int64((lo+hi)/2)*ref.BinHz + ref.BinHz/2
		mc := mapChange{FreqHz: f, WidthHz: int64(hi-lo+1) * ref.BinHz, T: ts[e.t], Prev: ts[e.prevT], Kind: e.kind,
			BeforeDB: math.Round(e.b*10) / 10, AfterDB: math.Round(e.a*10) / 10, P: e.p, Spur: spurSuspect(f)}
		if name != nil {
			mc.Name = name(f)
		}
		rep.Changes = append(rep.Changes, mc)
	}
	sort.Slice(rep.Changes, func(i, j int) bool { return rep.Changes[i].T.After(rep.Changes[j].T) })
	return rep
}

func iabs(a int) int {
	if a < 0 {
		return -a
	}
	return a
}

// changeCache recomputes when a new sweep has been stored.
type changeCache struct {
	mu   sync.Mutex
	last time.Time
	days int
	rep  changeReport
}

var mapChangeCache changeCache

func (s *service) registerMapChanges(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/mapping/changes", func(w http.ResponseWriter, r *http.Request) {
		days := 7
		if d, err := strconv.Atoi(r.URL.Query().Get("days")); err == nil && d > 0 && d <= 60 {
			days = d
		}
		to := time.Now()
		rows, err := s.scan.maps.rows(to.Add(-time.Duration(days)*24*time.Hour), to, 0, 0, 0, 0)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		var newest time.Time
		if len(rows) > 0 {
			newest = rows[len(rows)-1].T
		}
		c := &mapChangeCache
		c.mu.Lock()
		defer c.mu.Unlock()
		if !newest.Equal(c.last) || c.days != days || c.rep.Computed.IsZero() {
			lat, lon := s.position()
			c.rep = mapChanges(rows, func(f int64) string {
				if m, ok := s.db.Nearest(f, 100_000, lat, lon); ok {
					return m.Name
				}
				return ""
			})
			c.last, c.days = newest, days
		}
		writeJSON(w, c.rep)
	})
}
