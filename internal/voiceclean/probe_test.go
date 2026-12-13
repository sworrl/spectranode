package voiceclean

// Hand-run probes on real clips (skipped unless SN_CLEAN_DIR is set).

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"testing"

	"github.com/sworrl/spectranode/internal/dsp"
)

func TestProbeClicks(t *testing.T) {
	dir := os.Getenv("SN_CLEAN_DIR")
	if dir == "" {
		t.Skip("SN_CLEAN_DIR not set")
	}
	ct := StationClickTemplate()
	fmt.Printf("template: %d taps, centre %d, peak %.3f\n", len(ct.T), ct.Center, ct.Peak())
	for _, sub := range []string{"buried", "clean"} {
		fs, _ := filepath.Glob(filepath.Join(dir, sub, "*.wav"))
		sort.Strings(fs)
		for _, f := range fs {
			x, _, err := ReadWAV(f)
			if err != nil || len(x) < 16000 {
				continue
			}
			y, cl := dsp.RemoveClicks(x, ct, dsp.DefaultClickOpts())
			var ex, ey float64
			for i := range x {
				ex += float64(x[i]) * float64(x[i])
				ey += float64(y[i]) * float64(y[i])
			}
			amps := make([]float64, len(cl))
			pos := 0
			for i, c := range cl {
				amps[i] = math.Abs(c.Amp)
				if c.Amp > 0 {
					pos++
				}
			}
			emp := dsp.LearnTemplate(x, cl, ct, 0.7)
			corr := 0.0
			if emp != nil {
				corr = dsp.Correlation(emp, ct.T)
			}
			dur := float64(len(x)) / 16000
			fmt.Printf("%s %-36s %5.1fs clicks/s %6.1f  |amp| med %.2f  +share %.2f  energy removed %5.1f%%  empirical-vs-model r=%.3f\n",
				sub, filepath.Base(f), dur, float64(len(cl))/dur, median(amps), float64(pos)/math.Max(1, float64(len(cl))), 100*(1-ey/ex), corr)
		}
	}
}

func median(x []float64) float64 {
	if len(x) == 0 {
		return 0
	}
	c := append([]float64(nil), x...)
	sort.Float64s(c)
	return c[len(c)/2]
}
