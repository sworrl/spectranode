package main

import (
	"math"
	"math/rand"
	"testing"
)

// The share of bins over the squelch line, read back from the histogram,
// matches a direct count, and noise alone almost never crosses 10 dB.
func TestExcessHist(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	lin := make([]float64, 4096)
	for i := range lin {
		lin[i] = 1e-9 * r.ExpFloat64() // one FFT of noise: exponential power per bin
	}
	for i := 2000; i < 2040; i++ { // a 40-bin signal 20 dB up
		lin[i] = 1e-7
	}
	fl := noiseFloor(lin)
	h, n := excessHist(lin, fl, len(lin)/10, len(lin)-len(lin)/10)
	for _, m := range []float64{3, 6, 10, 15} {
		over := 0
		for i := len(lin) / 10; i < len(lin)-len(lin)/10; i++ {
			if lin[i] >= fl*math.Pow(10, m/10) {
				over++
			}
		}
		want := math.Round(1000*float64(over)/float64(n)) / 10
		if got := occFromHist(&h, n, m); math.Abs(got-want) > 0.3 {
			t.Errorf("margin %v dB: %v%% from the histogram, %v%% counted", m, got, want)
		}
	}
	if got := occFromHist(&h, n, 10); got < 1.2 || got > 1.6 { // 40 of 3278 bins, plus a little noise
		t.Errorf("10 dB: %v%%, want about 1.3%%", got)
	}
}
