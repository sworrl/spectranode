package voiceclean

import (
	"math"
	"math/rand"

	"github.com/sworrl/spectranode/internal/dsp"
)

// AudioChain is the voice watch's audio path from discriminator output
// (32 kHz, ±5 kHz = ±1) to WAV units at 16 kHz (chain.go).
func AudioChain(disc []float32) []float32 {
	aud := dsp.NewRealDecimator(2, 3_800, DiscRate, 63)
	dc := dsp.NewDCBlock(120, AudioRate)
	bp := dsp.NewBandPass(300, 3_600, AudioRate, 127)
	a := aud.Process(disc, nil)
	dc.Process(a)
	a = bp.Process(a, nil)
	for i := range a {
		a[i] *= clipGain
	}
	return a
}

// LiveChannel is the live ±8 kHz NFM channel filter (65 taps at 32 kS/s).
func LiveChannel(x []complex64) []complex64 {
	return dsp.NewDecimator(1, 8_000, DiscRate, 65).Process(x, nil)
}

// Upsample2 doubles the rate of 16 kHz audio (zero-stuffing and a 7.5 kHz
// low-pass), keeping the timing (group delay removed).
func Upsample2(x []float32) []float32 {
	z := make([]float32, 2*len(x))
	for i, v := range x {
		z[2*i] = 2 * v
	}
	const taps = 127
	y := dsp.NewRealDecimator(1, 7_500, DiscRate, taps).Process(z, nil)
	out := make([]float32, len(z))
	copy(out, y[min(len(y), (taps-1)/2):])
	return out
}

// SimulateIQ turns a clean voice-watch clip back into the channel IQ that
// would have produced it, at a carrier-to-noise ratio cnrDB measured in
// 16 kHz (the live channel filter's width), with complex white Gaussian
// noise. The clip's WAV units map back to deviation through the chain's
// ×0.6 and the ±5 kHz scaling. The live channel filter is NOT applied.
func SimulateIQ(clean []float32, devScale, cnrDB float64, seed int64) []complex64 {
	u := Upsample2(clean)
	f := make([]float64, len(u))
	for i, v := range u {
		f[i] = float64(v) / clipGain * DevHz * devScale
	}
	x := dsp.FMModulate(f, DiscRate)
	if math.IsInf(cnrDB, 1) {
		return x
	}
	r := rand.New(rand.NewSource(seed))
	// noise power in 16 kHz of the 32 kHz band = σ²/2 → CNR = 1/(σ²/2)
	sig := math.Sqrt(2 / math.Pow(10, cnrDB/10) / 2) // per real component
	for i := range x {
		x[i] += complex(float32(sig*r.NormFloat64()), float32(sig*r.NormFloat64()))
	}
	return x
}

// Align returns y shifted by the lag (within ±maxLag) that best matches
// x, and that lag.
func Align(x, y []float32, maxLag int) ([]float32, int) {
	best, bl := math.Inf(-1), 0
	n := min(len(x), len(y))
	for lag := -maxLag; lag <= maxLag; lag++ {
		var s float64
		for i := max(0, -lag); i < n && i+lag < n; i += 2 {
			if i+lag >= 0 {
				s += float64(x[i]) * float64(y[i+lag])
			}
		}
		if s > best {
			best, bl = s, lag
		}
	}
	out := make([]float32, len(x))
	for i := range out {
		if j := i + bl; j >= 0 && j < len(y) {
			out[i] = y[j]
		}
	}
	return out, bl
}

// GainMatch scales y to x by least squares (so level doesn't count).
func GainMatch(x, y []float32) []float32 {
	var xy, yy float64
	for i := range x {
		if i < len(y) {
			xy += float64(x[i]) * float64(y[i])
			yy += float64(y[i]) * float64(y[i])
		}
	}
	g := 0.0
	if yy > 0 {
		g = xy / yy
	}
	out := make([]float32, len(y))
	for i, v := range y {
		out[i] = float32(float64(v) * g)
	}
	return out
}
