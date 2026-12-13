package main

import (
	"encoding/base64"
	"math"
	"math/rand"
	"os"
	"sort"
	"testing"
	"time"
)

// synthetic rows: a flat floor, a carrier that is always on, one that
// appears at sweep 40
func synthRows(n int) []mapRow {
	rng := rand.New(rand.NewSource(5))
	t0 := time.Date(2026, 10, 20, 0, 0, 0, 0, time.UTC)
	var rows []mapRow
	for s := 0; s < n; s++ {
		row := make([]float64, 400)
		for k := range row {
			row[k] = -30 + 1.5*rng.NormFloat64()
		}
		row[100] += 25
		if s >= 40 {
			row[250] += 20
			row[251] += 18
		}
		r := mapRow{T: t0.Add(time.Duration(s) * 20 * time.Minute), StartHz: 100_000_000, StopHz: 140_000_000, BinHz: 100_000, Bins: 400, DBMin: mapDBMin - mapDBStep, DBStep: mapDBStep}
		r.Data = base64.StdEncoding.EncodeToString(quantRow(row))
		rows = append(rows, r)
	}
	return rows
}

func TestMapChanges(t *testing.T) {
	rep := mapChanges(synthRows(90), nil)
	var app []mapChange
	for _, c := range rep.Changes {
		if c.Kind == "appeared" {
			app = append(app, c)
		} else {
			t.Errorf("unexpected change %+v", c)
		}
	}
	if len(app) != 1 || math.Abs(float64(app[0].FreqHz-125_100_000)) > 200_000 {
		t.Fatalf("appeared = %+v, want one near 125.1 MHz", app)
	}
	if want := time.Date(2026, 10, 20, 0, 0, 0, 0, time.UTC).Add(40 * 20 * time.Minute); !app[0].T.Equal(want) {
		t.Errorf("appeared at %v, want %v", app[0].T, want)
	}
}

// Real sweeps, by hand: SN_MAP_EVAL=/data/mapping go test -run MapChangesReal -v
//
// No one labeled the station's emitters, so the check is the false alarm
// side: FM broadcast stations (88–108 MHz) that stand ≥ 15 dB over the
// floor in at least 90% of sweeps are on the air 24/7 and should show no
// change; and BOCPD against a plain detector (mean of the next 3 sweeps vs
// the previous 10 differing by ≥ 6 dB across the on/off levels).
func TestMapChangesReal(t *testing.T) {
	dir := os.Getenv("SN_MAP_EVAL")
	if dir == "" {
		t.Skip("set SN_MAP_EVAL to the mapping directory")
	}
	ms := &mapStore{dir: dir}
	rows, err := ms.rows(time.Now().Add(-60*24*time.Hour), time.Now(), 0, 0, 0, 0)
	if err != nil || len(rows) == 0 {
		t.Fatal(err, len(rows))
	}
	t0 := time.Now()
	rep := mapChanges(rows, nil)
	t.Logf("%d sweeps %s … %s, %d candidate bins, %d sweeps skipped as whole-band shifts, %d changes, %s",
		rep.Sweeps, rep.From.Format(time.RFC3339), rep.To.Format(time.RFC3339), rep.Candidates, len(rep.Skipped), len(rep.Changes), time.Since(t0).Round(time.Millisecond))
	kinds := map[string]int{}
	for _, c := range rep.Changes {
		kinds[c.Kind]++
	}
	t.Logf("by kind: %v; skipped sweeps %v", kinds, rep.Skipped)
	for i, c := range rep.Changes {
		if i >= 40 {
			break
		}
		t.Logf("  %-8s %9.3f MHz (%3.0f kHz) %s  %5.1f → %5.1f dB  p %.2f spur %v", c.Kind, float64(c.FreqHz)/1e6, float64(c.WidthHz)/1e3, c.T.Local().Format("01-02 15:04"), c.BeforeDB, c.AfterDB, c.P, c.Spur)
	}
	// always-on FM carriers
	ref := rows[len(rows)-1]
	var lv [][]float64
	for _, r := range rows {
		if r.Bins != ref.Bins || r.StartHz != ref.StartHz {
			continue
		}
		row := rowDB(r)
		fl := localFloor(row, 20)
		for k := range row {
			row[k] -= fl[k]
		}
		lv = append(lv, row)
	}
	var steady []int
	for k := 0; k < len(lv[0]); k++ {
		f := ref.StartHz + int64(k)*ref.BinHz
		if f < 88_000_000 || f >= 108_000_000 {
			continue
		}
		on := 0
		for t := range lv {
			if lv[t][k] >= 15 {
				on++
			}
		}
		if float64(on) >= 0.9*float64(len(lv)) {
			steady = append(steady, k)
		}
	}
	bocpdFA := 0
	for _, c := range rep.Changes {
		k := int((c.FreqHz - ref.StartHz) / ref.BinHz)
		for _, s := range steady {
			if iabs(k-s) <= int(c.WidthHz/ref.BinHz/2)+1 && (c.Kind == "gone" || c.Kind == "appeared") {
				bocpdFA++
				break
			}
		}
	}
	// plain detector on the same candidates
	naive := func(x []float64) (n int) {
		last := -100
		for t := 10; t+3 <= len(x); t++ {
			var a, b float64
			for _, v := range x[t-10 : t] {
				a += v
			}
			for _, v := range x[t : t+3] {
				b += v
			}
			a, b = a/10, b/3
			if t-last > 3 && (a < chgOffDB && b >= chgOnDB || a >= chgOnDB && b < chgOffDB) {
				n++
				last = t
			}
		}
		return n
	}
	var nvFA, nvAll int
	for k := 0; k < len(lv[0]); k++ {
		x := make([]float64, len(lv))
		c := 0
		for t := range lv {
			x[t] = lv[t][k]
			if math.IsNaN(x[t]) {
				x[t] = 0
			}
			if x[t] >= chgCandDB {
				c++
			}
		}
		if c < 2 {
			continue
		}
		n := naive(x)
		nvAll += n
		if sort.SearchInts(steady, k) < len(steady) && steady[sort.SearchInts(steady, k)] == k {
			nvFA += n
		}
	}
	t.Logf("always-on FM bins: %d; on/off changes flagged on them: BOCPD %d, plain detector %d; on/off changes anywhere: BOCPD %d, plain %d",
		len(steady), bocpdFA, nvFA, kinds["appeared"]+kinds["gone"], nvAll)
}
