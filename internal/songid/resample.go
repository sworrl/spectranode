package songid

import (
	"math"
	"sync"
)

// The fingerprinters want fixed rates (Chromaprint 11025 Hz, Shazam
// 16000 Hz) and the ring holds 16000 Hz. resampleInt16 converts a whole
// clip between any two integer rates with a rational L/M polyphase
// Kaiser-windowed sinc filter, designed here (not taken from any
// library), with the filter delay removed so output sample 0 lines up
// with input sample 0.

const (
	resampleTaps = 32  // taps per polyphase branch
	kaiserBeta   = 8.0 // about 80 dB stopband
)

type polyKey struct{ l, m int }

type polyFilter struct {
	l, m  int
	delay int       // group delay of the prototype, in upsampled samples
	h     []float32 // prototype, len l*resampleTaps, scaled by l
}

var polyCache sync.Map // polyKey -> *polyFilter

func gcd(a, b int) int {
	for b != 0 {
		a, b = b, a%b
	}
	return a
}

// besselI0 is the zeroth-order modified Bessel function of the first
// kind, by its power series (converges fast for the beta used here).
func besselI0(x float64) float64 {
	sum, term := 1.0, 1.0
	for k := 1; k < 50; k++ {
		term *= (x / (2 * float64(k))) * (x / (2 * float64(k)))
		sum += term
		if term < 1e-12*sum {
			break
		}
	}
	return sum
}

func polyFor(from, to int) *polyFilter {
	g := gcd(from, to)
	l, m := to/g, from/g
	key := polyKey{l, m}
	if f, ok := polyCache.Load(key); ok {
		return f.(*polyFilter)
	}
	n := l * resampleTaps
	// Cut off at 87% of the lower Nyquist. Chromaprint only looks below
	// 3.5 kHz and Shazam below 5.5 kHz, so the passband edge has room.
	fc := 0.87 * 0.5 * float64(min(from, to)) / float64(from*l) // cycles per upsampled sample
	h := make([]float32, n)
	mid := float64(n-1) / 2
	i0b := besselI0(kaiserBeta)
	for i := range h {
		t := float64(i) - mid
		s := 2 * fc
		if t != 0 {
			s = math.Sin(2*math.Pi*fc*t) / (math.Pi * t)
		}
		r := 2*float64(i)/float64(n-1) - 1
		w := besselI0(kaiserBeta*math.Sqrt(math.Max(0, 1-r*r))) / i0b
		h[i] = float32(s * w * float64(l))
	}
	f := &polyFilter{l: l, m: m, delay: (n - 1) / 2, h: h}
	polyCache.Store(key, f)
	return f
}

// resampleInt16 returns pcm (at rate from) converted to rate to.
func resampleInt16(pcm []int16, from, to int) []int16 {
	if from == to || len(pcm) == 0 {
		return append([]int16(nil), pcm...)
	}
	f := polyFor(from, to)
	l, m := f.l, f.m
	outN := int((int64(len(pcm))*int64(l) + int64(m) - 1) / int64(m))
	out := make([]int16, outN)
	for n := range out {
		m0 := n*m + f.delay
		j := m0 % l
		xi := m0 / l
		var acc float32
		for ; j < len(f.h); j += l {
			if xi >= 0 && xi < len(pcm) {
				acc += f.h[j] * float32(pcm[xi])
			}
			xi--
		}
		out[n] = clamp16(acc)
	}
	return out
}

// clamp16 rounds to the nearest int16, saturating.
func clamp16(v float32) int16 {
	switch {
	case v >= 32767:
		return 32767
	case v <= -32768:
		return -32768
	}
	return int16(math.RoundToEven(float64(v)))
}
