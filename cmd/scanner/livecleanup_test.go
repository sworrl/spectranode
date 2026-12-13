package main

import (
	"math"
	"math/rand"
	"testing"
	"time"

	"github.com/sworrl/spectranode/internal/dsp"
	"github.com/sworrl/spectranode/internal/voiceclean"
)

// A weak FM tone at 3 dB CNR through the live cleaner: fewer clicks, a
// small cost per block, no allocation once warm.
func TestLiveClean(t *testing.T) {
	r := rand.New(rand.NewSource(5))
	n := 5 * watchOut
	f := make([]float64, n)
	for i := range f {
		f[i] = 2_500 * math.Sin(2*math.Pi*700*float64(i)/watchOut) * (0.5 + 0.5*math.Sin(2*math.Pi*3*float64(i)/watchOut))
	}
	x := dsp.FMModulate(f, watchOut)
	sig := math.Sqrt(1 / math.Pow(10, 0.3))
	for i := range x {
		x[i] += complex(float32(sig*r.NormFloat64()), float32(sig*r.NormFloat64()))
	}
	ch := dsp.NewDecimator(1, 8_000, watchOut, 65)
	fm := dsp.NewFMDemod(watchOut, 5_000)
	aud := dsp.NewRealDecimator(2, 3_800, watchOut, 63)
	dc := dsp.NewDCBlock(120, audioRate)
	bp := speechFilter()
	c := &wchan{}
	c.start = time.Now()
	c.q = 5
	var raw, cleaned []float32
	var worst time.Duration
	for s := 0; s+640 <= n; s += 640 {
		y := ch.Process(x[s:s+640], nil)
		af := aud.Process(fm.Process(y, nil), nil)
		dc.Process(af)
		af = bp.Process(af, nil)
		c.iqKeep(y)
		t0 := time.Now()
		out := c.liveAudio(af)
		worst = max(worst, time.Since(t0))
		raw = append(raw, af...)
		cleaned = append(cleaned, out...)
	}
	for i := range raw {
		raw[i] *= 0.6
		cleaned[i] *= 0.6
	}
	_, c0 := dsp.RemoveClicks(raw, voiceclean.StationClickTemplate(), dsp.DefaultClickOpts())
	_, c1 := dsp.RemoveClicks(cleaned, voiceclean.StationClickTemplate(), dsp.DefaultClickOpts())
	t.Logf("clicks left: %d raw → %d cleaned (5 s); worst block %v; mean %.0f µs", len(c0), len(c1), worst,
		float64(liveCleanStats.ns.Load())/float64(liveCleanStats.blocks.Load())/1e3)
	if len(c0) < 100 || len(c1) > len(c0)/4 {
		t.Fatalf("clicks %d → %d", len(c0), len(c1))
	}
	y := ch.Process(x[:640], nil)
	af := aud.Process(fm.Process(y, nil), nil)
	if a := testing.AllocsPerRun(20, func() { c.iqr.lastY = y; c.liveAudio(af) }); a > 0 {
		t.Fatalf("%.1f allocations per block", a)
	}
}
