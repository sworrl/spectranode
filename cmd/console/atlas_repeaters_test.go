package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func fakeRepeaterConsole(n int, reachCalls *atomic.Int64) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/repeaters/near", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("reach") == "1" {
			http.Error(w, "push must not ask for bulk reach", 400)
			return
		}
		var rows []map[string]any
		for i := 0; i < n; i++ {
			lat, lon := 39.7+float64(i)*0.01, -80.0
			rows = append(rows, map[string]any{"id": fmt.Sprintf("r%d", i), "output_hz": 146.94e6, "input_hz": 146.34e6,
				"call": "W3X", "lat": lat, "lon": lon, "has_loc": true})
		}
		json.NewEncoder(w).Encode(map[string]any{"results": rows})
	})
	mux.HandleFunc("GET /api/repeaters/id/{id}", func(w http.ResponseWriter, r *http.Request) {
		reachCalls.Add(1)
		json.NewEncoder(w).Encode(map[string]any{"reach": map[string]any{"verdict": "ok", "hear": "yes", "talk": "yes"}})
	})
	return mux
}

func TestRepeaterReachIsRateLimitedAndCached(t *testing.T) {
	var calls atomic.Int64
	h := fakeRepeaterConsole(20, &calls)
	path := filepath.Join(t.TempDir(), "reach.json")
	rr := newRepeaterReach(h, 40.44, -80.00, path)
	feats, err := rr.build()
	if err != nil {
		t.Fatal(err)
	}
	if len(feats) != 20 {
		t.Fatalf("want 20 features, got %d", len(feats))
	}
	if c := calls.Load(); c > reachPerMinute {
		t.Fatalf("first build computed %d paths, cap is %d", c, reachPerMinute)
	}
	pending := 0
	for _, f := range feats {
		if f.Properties["verdict"] == "pending" {
			pending++
		}
	}
	if pending != 20-int(calls.Load()) {
		t.Fatalf("pending %d, computed %d", pending, calls.Load())
	}
	// an immediate rebuild (e.g. after a failed push) computes nothing new
	before := calls.Load()
	rr.build()
	if calls.Load() != before {
		t.Fatalf("immediate rebuild computed %d more paths", calls.Load()-before)
	}
	// a restart reuses the on-disk cache
	rr.mu.Lock()
	rr.lastSave = rr.lastSave.AddDate(-1, 0, 0)
	rr.mu.Unlock()
	rr.budgetAt = rr.budgetAt.AddDate(0, 0, -1) // refill
	rr.build()                                  // computes up to 4 more and saves
	saved := calls.Load()
	rr2 := newRepeaterReach(h, 40.44, -80.00, path)
	f2, _ := rr2.build()
	got := 0
	for _, f := range f2 {
		if !strings.Contains(fmt.Sprint(f.Properties["verdict"]), "pending") {
			got++
		}
	}
	if got < int(saved) {
		t.Fatalf("restart lost cached verdicts: %d < %d", got, saved)
	}
}
