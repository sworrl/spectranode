package main

// Incremental repeater-reach for the atlas push. The repeater list is cheap
// (in-memory search); the reach verdict needs a terrain path per repeater, so
// it is computed at most reachPerMinute at a time, on a low-priority OS
// thread, and cached on disk keyed by repeater + station position + repeater
// position/frequency. A restart or a failed push never recomputes anything
// that is already cached.

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"
)

const reachPerMinute = 4

type repeaterReach struct {
	h            http.Handler
	stLat, stLon float64
	path         string

	mu       sync.Mutex
	list     []rptRow
	listAt   time.Time
	cache    map[string]map[string]any // key -> reach props
	lastSave time.Time
	budget   float64 // token bucket for reach computations
	budgetAt time.Time
}

type rptRow struct {
	ID      string   `json:"id"`
	OutHz   float64  `json:"output_hz"`
	InHz    float64  `json:"input_hz"`
	Modes   []string `json:"modes"`
	Call    string   `json:"call"`
	City    string   `json:"city"`
	State   string   `json:"state"`
	Lat     *float64 `json:"lat"`
	Lon     *float64 `json:"lon"`
	HasLoc  bool     `json:"has_loc"`
	LocPrec string   `json:"loc_precision"`
	Status  string   `json:"status"`
	Use     string   `json:"use"`
	DistKm  float64  `json:"dist_km"`
}

func newRepeaterReach(h http.Handler, lat, lon float64, path string) *repeaterReach {
	r := &repeaterReach{h: h, stLat: lat, stLon: lon, path: path, cache: map[string]map[string]any{}}
	if b, err := os.ReadFile(path); err == nil {
		json.Unmarshal(b, &r.cache)
	}
	return r
}

func (r *repeaterReach) key(x rptRow) string {
	return fmt.Sprintf("%s|%.4f,%.4f|%.5f,%.5f|%.0f", x.ID, r.stLat, r.stLon, *x.Lat, *x.Lon, x.OutHz)
}

func (r *repeaterReach) build() ([]gjFeature, error) {
	if r.stLat == 0 && r.stLon == 0 {
		return nil, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.list == nil || time.Since(r.listAt) > 6*time.Hour {
		var body struct {
			Results []rptRow `json:"results"`
		}
		// reach=0: list only (cheap); verdicts come from the cache below
		if err := localJSON(r.h, fmt.Sprintf("/api/repeaters/near?lat=%f&lon=%f&radius_km=80&limit=500", r.stLat, r.stLon), &body); err != nil {
			return nil, err
		}
		r.list, r.listAt = body.Results, time.Now()
	}
	// refill the computation budget (token bucket, burst = one minute's worth)
	now := time.Now()
	if !r.budgetAt.IsZero() {
		r.budget = math.Min(reachPerMinute, r.budget+now.Sub(r.budgetAt).Minutes()*reachPerMinute)
	} else {
		r.budget = reachPerMinute
	}
	r.budgetAt = now
	var todo []rptRow
	for _, x := range r.list {
		if x.Lat == nil || x.Lon == nil || !x.HasLoc {
			continue
		}
		if _, ok := r.cache[r.key(x)]; !ok {
			todo = append(todo, x)
		}
	}
	n := int(r.budget)
	if n > len(todo) {
		n = len(todo)
	}
	if n > 0 {
		computeLowPriority(func() {
			for _, x := range todo[:n] {
				var body struct {
					Reach *struct {
						Terrain      string  `json:"terrain"`
						Verdict      string  `json:"verdict"`
						Hear         string  `json:"hear"`
						Talk         string  `json:"talk"`
						PathLossDB   float64 `json:"path_loss_db"`
						DownMarginDB float64 `json:"down_margin_db"`
						UpMarginDB   float64 `json:"up_margin_db"`
					} `json:"reach"`
				}
				p := map[string]any{}
				if err := localJSON(r.h, fmt.Sprintf("/api/repeaters/id/%s?lat=%f&lon=%f", x.ID, r.stLat, r.stLon), &body); err == nil && body.Reach != nil {
					p = map[string]any{"verdict": body.Reach.Verdict, "hear": body.Reach.Hear, "talk": body.Reach.Talk, "terrain": body.Reach.Terrain,
						"path_loss_db": body.Reach.PathLossDB, "down_margin_db": body.Reach.DownMarginDB, "up_margin_db": body.Reach.UpMarginDB}
				}
				r.cache[r.key(x)] = p // an error caches as "no verdict"; retried only if the station moves
			}
		})
		r.budget -= float64(n)
		if time.Since(r.lastSave) > 5*time.Minute || len(todo) == n {
			if b, err := json.Marshal(r.cache); err == nil {
				os.WriteFile(r.path+".tmp", b, 0o644)
				os.Rename(r.path+".tmp", r.path)
				r.lastSave = time.Now()
			}
		}
	}
	out := make([]gjFeature, 0, len(r.list))
	for _, x := range r.list {
		if x.Lat == nil || x.Lon == nil || !x.HasLoc {
			continue
		}
		mhz := round3(x.OutHz / 1e6)
		p := map[string]any{"name": fmt.Sprintf("%s %g", x.Call, mhz), "label": fmt.Sprintf("%s %g", x.Call, mhz), "call": x.Call,
			"output_mhz": mhz, "input_mhz": round3(x.InHz / 1e6), "modes": strings.Join(x.Modes, ","), "city": x.City, "state": x.State,
			"status": x.Status, "use": x.Use, "dist_km": x.DistKm, "position": x.LocPrec}
		if rc, ok := r.cache[r.key(x)]; ok {
			for k, v := range rc {
				p[k] = v
			}
		} else {
			p["verdict"] = "pending"
		}
		out = append(out, gjPoint(x.ID, *x.Lat, *x.Lon, p))
	}
	return out, nil
}

// computeLowPriority runs f on a dedicated OS thread lowered to nice 19
// (Linux per-thread priority), so terrain maths never competes with SDR work.
func computeLowPriority(f func()) {
	ch := make(chan int, 1)
	go func() {
		runtime.LockOSThread() // thread is discarded afterwards: priority never leaks
		setThreadNice(19)
		f()
		ch <- 1
	}()
	<-ch
}
