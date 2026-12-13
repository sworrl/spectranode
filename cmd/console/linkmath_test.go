package main

import (
	"math"
	"testing"
	"time"

	"github.com/sworrl/spectranode/internal/rfpath"
)

func TestPct(t *testing.T) {
	xs := []float64{5, 1, 3, 2, 4}
	if median(xs) != 3 || pct(xs, 0) != 1 || pct(xs, 100) != 5 || pct(xs, 25) != 2 {
		t.Errorf("percentiles of 1..5: %v %v %v %v", median(xs), pct(xs, 0), pct(xs, 100), pct(xs, 25))
	}
	if !math.IsNaN(median(nil)) {
		t.Error("median of nothing must be NaN")
	}
}

func TestHAATAbove(t *testing.T) {
	// Station at 0 km, transmitter at 20 km on 400 m ground; the ground
	// 3–16 km from the transmitter (4–17 km from the station) averages 250 m.
	p := rfpath.Profile{}
	for d := 0.0; d <= 20; d++ {
		e := 250.0
		if d >= 19 {
			e = 400
		}
		p.DistKm, p.ElevM = append(p.DistKm, d), append(p.ElevM, e)
	}
	v, _ := haatAbove(150)(p)
	if v != 410 { // 250 + 150 = 400 is below the 400 m site + 10 m
		t.Errorf("HAAT 150 m over 250 m mean, site 400 m: %.0f, want 410", v)
	}
	v, _ = haatAbove(300)(p)
	if v != 550 {
		t.Errorf("HAAT 300 m: %.0f, want 550", v)
	}
}

func TestLevelAt(t *testing.T) {
	sv := surveyData{}
	for f := int64(161_000_000); f <= 164_000_000; f += 5000 {
		sv.Freqs, sv.Mean = append(sv.Freqs, f), append(sv.Mean, -40)
	}
	for i, f := range sv.Freqs {
		if f == 162_475_000 {
			sv.Mean[i] = -10
		}
	}
	lvl, snr, ok := sv.levelAt(162_475_000, 6_000, 15_000)
	if !ok || lvl != -10 || snr != 30 {
		t.Errorf("NOAA carrier 30 dB over a flat floor: %v %v %v", lvl, snr, ok)
	}
}

// A pass rising behind a 6° skyline: clear only once el passes 6°, the
// crossing interpolated between samples.
func TestSkyPathTerrainAOS(t *testing.T) {
	var hz rfpath.Horizon
	for i := range hz.ElDeg {
		hz.ElDeg[i], hz.DistKm[i] = 6, 2
	}
	st := &linkStation{Horizon: &hz, EyeAMSL: 300}
	t0 := time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)
	p := &tpPass{NORAD: 25544}
	p.Pass.AOS, p.Pass.LOS = t0, t0.Add(80*time.Second)
	for i, el := range []float64{0, 4, 8, 12, 8, 4, 0, -1, -2} {
		p.Samples = append(p.Samples, tpSample{T: t0.Add(time.Duration(i*10) * time.Second), Az: 180, El: el, RangeKm: 2000})
	}
	s := &linkSvc{nf: 6, pol: 3}
	m, known := modelFor(25544, 437_550_000)
	smp, sum := s.skyPath(st, p, m, known)
	if !known || sum.TerrainAOS == nil || sum.TerrainLOS == nil {
		t.Fatalf("summary %+v", sum)
	}
	// el 4 → 8 between 10 s and 20 s crosses 6° at 15 s; 8 → 4 at 45 s.
	if got := sum.TerrainAOS.Sub(t0); got != 15*time.Second {
		t.Errorf("terrain AOS +%v, want +15s", got)
	}
	if got := sum.TerrainLOS.Sub(t0); got != 45*time.Second {
		t.Errorf("terrain LOS +%v, want +45s", got)
	}
	if math.Abs(sum.ClearMin-0.5) > 0.051 {
		t.Errorf("clear %.2f min, want 0.5", sum.ClearMin)
	}
	if smp[0].TerrainDB < 10 || smp[3].TerrainDB != 0 {
		t.Errorf("terrain loss below / above the ridge: %.1f / %.1f", smp[0].TerrainDB, smp[3].TerrainDB)
	}
	// 10 W, FSPL at 2000 km, whip at 12°, 3 dB polarization; noise in 16 kHz with NF 6.
	want := 40 - rfpath.FSPL(437.55e6, 2000) + whipGain(12) - 3 - (-174 + 10*math.Log10(16000) + 6)
	if math.Abs(*smp[3].CN-want) > 0.11 {
		t.Errorf("C/N at 12° %.1f, want %.1f", *smp[3].CN, want)
	}
	if _, ok := modelFor(43678, 145_900_000); ok {
		t.Error("PO-101 has no published power; must be relative only")
	}
}
