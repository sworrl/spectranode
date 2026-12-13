package voiceid

import (
	"math"
	"math/cmplx"
	"sort"
)

// Pitch, jitter, shimmer and formants, on the speech frames only, at 8 kHz
// (the radio passes nothing above 3 kHz, so half the rate loses nothing and
// costs a quarter of the work).
//
// The radio high-passes its audio at about 300 Hz to keep the CTCSS tone
// clean, so a man's fundamental (85–155 Hz) is barely there. YIN still
// finds it: it looks for the lag at which the waveform repeats, and the
// harmonics at 2·F0, 3·F0… repeat at that same lag ("missing
// fundamental", which is also how a phone call still sounds like you).

const (
	yinRate = Rate / 2
	yinW    = 160 // 20 ms integration window at 8 kHz
	yinMin  = yinRate / 400
	yinMax  = yinRate / 60
	yinThr  = 0.15 // de Cheveigné & Kawahara's absolute threshold
	lpcOrd  = 10   // 8 kHz: fs/1000 + 2
)

// half decimates by two: average pairs (a two-tap low-pass with its null at
// 4 kHz; the demodulator already cut at 3.8 kHz).
func half(x []float32) []float64 {
	out := make([]float64, len(x)/2)
	for i := range out {
		out[i] = 0.5 * (float64(x[2*i]) + float64(x[2*i+1]))
	}
	return out
}

// yin returns the period in samples (fractional) and the aperiodicity
// (the cumulative-mean-normalized difference at that lag; 0 = perfectly
// periodic) of x starting at off, or 0 when there isn't room.
//
//	d(τ)  = Σ_j (x_j − x_{j+τ})²
//	d'(τ) = d(τ) / ((1/τ)·Σ_{k≤τ} d(k))
//
// The first dip of d' under the threshold is the period: the division
// stops the trivial match at τ ≈ 0 and the octave-too-low matches at 2T,
// 3T from winning.
func yin(x []float64, off int) (float64, float64) {
	if off+yinW+yinMax+1 > len(x) {
		return 0, 1
	}
	var d [yinMax + 2]float64
	for tau := 1; tau <= yinMax+1; tau++ {
		var s float64
		for j := 0; j < yinW; j++ {
			e := x[off+j] - x[off+j+tau]
			s += e * e
		}
		d[tau] = s
	}
	var dn [yinMax + 2]float64
	dn[0] = 1
	run := 0.0
	for tau := 1; tau <= yinMax+1; tau++ {
		run += d[tau]
		if run > 0 {
			dn[tau] = d[tau] * float64(tau) / run
		} else {
			dn[tau] = 1
		}
	}
	best := -1
	for tau := yinMin; tau <= yinMax; tau++ {
		if dn[tau] < yinThr {
			for tau+1 <= yinMax && dn[tau+1] < dn[tau] {
				tau++
			}
			best = tau
			break
		}
	}
	if best < 0 { // no dip under the threshold: take the deepest, flag it
		best = yinMin
		for tau := yinMin; tau <= yinMax; tau++ {
			if dn[tau] < dn[best] {
				best = tau
			}
		}
	}
	// parabolic interpolation around the minimum
	t := float64(best)
	if best > 1 && best < yinMax+1 {
		a, b, c := dn[best-1], dn[best], dn[best+1]
		if den := a - 2*b + c; den > 0 {
			t += 0.5 * (a - c) / den
		}
	}
	return t, dn[best]
}

// burg fits an all-pole (LPC) model of order p by Burg's method: each
// stage picks the reflection coefficient that minimizes forward plus
// backward prediction error together, which keeps the filter stable and
// works on frames as short as 25 ms.
//
//	k_m = −2·Σ f_i·b_{i−1} / Σ (f_i² + b_{i−1}²)
//	a ← a + k_m·reverse(a)
func burg(x []float64, p int) []float64 {
	n := len(x)
	f := append([]float64(nil), x...)
	b := append([]float64(nil), x...)
	a := []float64{1}
	for m := 0; m < p && m+1 < n; m++ {
		var num, den float64
		for i := m + 1; i < n; i++ {
			num += f[i] * b[i-1]
			den += f[i]*f[i] + b[i-1]*b[i-1]
		}
		if den <= 0 {
			break
		}
		k := -2 * num / den
		na := make([]float64, len(a)+1)
		for i := range na {
			var ai, ar float64
			if i < len(a) {
				ai = a[i]
			}
			if j := len(a) - i; j >= 0 && j < len(a) {
				ar = a[j]
			}
			na[i] = ai + k*ar
		}
		a = na
		for i := n - 1; i >= m+1; i-- {
			fi, bi := f[i], b[i-1]
			f[i] = fi + k*bi
			b[i] = bi + k*fi
		}
	}
	return a
}

// formants reads the first three peaks of the LPC envelope 1/|A(e^jω)|²
// between 200 and 3400 Hz: the vocal tract's resonances, set by the
// length and shape of the throat and mouth.
func formants(a []float64) [3]float64 {
	const npt = 256
	env := make([]float64, npt)
	for i := range env {
		w := math.Pi * float64(i) / npt
		var z complex128
		for k, ak := range a {
			z += complex(ak, 0) * cmplx.Exp(complex(0, -w*float64(k)))
		}
		env[i] = -10 * math.Log10(real(z)*real(z)+imag(z)*imag(z)+1e-12)
	}
	var out [3]float64
	n := 0
	hzPer := float64(yinRate) / 2 / npt
	for i := 1; i < npt-1 && n < 3; i++ {
		f := float64(i) * hzPer
		if f < 200 || f > 3400 {
			continue
		}
		if env[i] > env[i-1] && env[i] >= env[i+1] {
			p := float64(i)
			if den := env[i-1] - 2*env[i] + env[i+1]; den < 0 {
				p += 0.5 * (env[i-1] - env[i+1]) / den
			}
			out[n] = p * hzPer
			n++
		}
	}
	return out
}

// prosody measures pitch, jitter, shimmer and formants on the speech
// frames (keep, at 10 ms) of the high-passed clip hp.
func prosody(hp []float32, keep []int) Prosody {
	var p Prosody
	p.Speech = float64(len(keep)) * Hop / Rate
	if len(keep) == 0 {
		return p
	}
	x := half(hp)
	const hop2, len2 = Hop / 2, FrameLen / 2
	var f0s []float64
	var fs [3][]float64
	var prevT, prevA float64
	prevIdx := -2
	var jit, shim []float64
	edges := F0Edges()
	ham := make([]float64, len2)
	for i := range ham {
		ham[i] = 0.54 - 0.46*math.Cos(2*math.Pi*float64(i)/float64(len2-1))
	}
	fr := make([]float64, len2)
	for _, t := range keep {
		off := t * hop2
		T, ap := yin(x, off)
		if T <= 0 || ap > 0.3 {
			prevIdx = -2
			continue
		}
		f0 := float64(yinRate) / T
		var rms float64
		for j := 0; j < len2 && off+j < len(x); j++ {
			rms += x[off+j] * x[off+j]
		}
		rms = math.Sqrt(rms/len2) + 1e-9
		f0s = append(f0s, f0)
		for i := 0; i < F0Bins; i++ {
			if f0 >= edges[i] && f0 < edges[i+1] {
				p.F0Hist[i]++
			}
		}
		if prevIdx == t-1 {
			jit = append(jit, math.Abs(T-prevT)/(0.5*(T+prevT)))
			shim = append(shim, math.Abs(20*math.Log10(rms/prevA)))
		}
		prevIdx, prevT, prevA = t, T, rms
		// formants on voiced frames, pre-emphasized for the LPC fit
		if off+len2 > len(x) {
			continue
		}
		for j := 0; j < len2; j++ {
			prev := 0.0
			if off+j > 0 {
				prev = x[off+j-1]
			}
			fr[j] = (x[off+j] - PreEmph*prev) * ham[j]
		}
		fm := formants(burg(fr, lpcOrd))
		for i := range fm {
			if fm[i] > 0 {
				fs[i] = append(fs[i], fm[i])
			}
		}
	}
	p.Voiced = float64(len(f0s)) * Hop / Rate
	if len(f0s) == 0 {
		return p
	}
	for i := range p.F0Hist {
		p.F0Hist[i] = math.Round(p.F0Hist[i]/float64(len(f0s))*1000) / 1000
	}
	q := quantiles(f0s, 0.25, 0.5, 0.75)
	p.F0Med, p.F0IQR = math.Round(q[1]), math.Round(q[2]-q[0])
	if len(jit) > 0 {
		p.Jitter = math.Round(mean(jit)*1000) / 10
		p.Shimmer = math.Round(mean(shim)*100) / 100
	}
	for i := range fs {
		if len(fs[i]) > 0 {
			p.Formants[i] = math.Round(quantiles(fs[i], 0.5)[0])
		}
	}
	return p
}

func mean(x []float64) float64 {
	var s float64
	for _, v := range x {
		s += v
	}
	return s / float64(len(x))
}

func quantiles(x []float64, qs ...float64) []float64 {
	s := append([]float64(nil), x...)
	sort.Float64s(s)
	out := make([]float64, len(qs))
	for i, q := range qs {
		out[i] = s[min(len(s)-1, int(q*float64(len(s))))]
	}
	return out
}
