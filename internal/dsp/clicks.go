package dsp

// FM click ("Rice click") removal.
//
// Below the FM threshold the receiver's noise phasor now and then swings
// round the origin, and the discriminator's phase jumps by a full ±2π in
// a fraction of a millisecond (Rice 1963, "Noise in FM receivers", in
// Time Series Analysis, ed. Rosenblatt, Wiley, ch. 25; Taub & Schilling,
// Principles of Communication Systems, 2nd ed., §10.11). What comes out
// is an impulse of area exactly one cycle: with the discriminator scaled
// so ±dev Hz reads ±1, Σ out = fs/dev per click, whatever the speech is
// doing. The click rate grows like erfc(√CNR), so 2–3 dB less carrier
// turns a crackle into the "frying" static of a weak repeater, and the
// clicks, not the Gaussian part of the noise, are most of what a listener
// hears there (the threshold knee is the clicks; Rice's spike count).
//
// Because the click's area is fixed and it is far shorter than anything
// the audio chain passes, every click comes out of the chain as the same
// waveform: the chain's own impulse response, scaled by ±fs/dev. That is
// a known template, so a click can be fitted and subtracted, leaving the
// speech underneath intact, instead of blanking and interpolating the
// audio (Vaseghi & Rayner 1990, "Detection and suppression of impulsive
// noise in speech communication systems", IEE Proc. I 137(1)) or
// demodulating again. The fit is a CLEAN-style greedy subtraction
// (Högbom 1974, A&AS 15, 417): the template and its time derivative (a
// sub-sample shift, first order) are fitted by least squares at the
// strongest matched-filter peak, kept if the amplitude is close to one
// click's and the fit explains most of the local energy, subtracted, and
// the search goes on.
//
// With channel IQ the click is seen directly as a phase step of ±2π
// against a smoothed phase track (ClicksIQ, fmthresh.go).

import (
	"math"
	"sort"
)

// ClickTemplate is the waveform one +1-cycle click leaves after an audio
// chain, with its derivative (for sub-sample shifts) and centre index.
type ClickTemplate struct {
	T, D   []float64
	Center int
	et, ed float64
}

// NewClickTemplate builds a template from an impulse response h (the
// chain's response to one discriminator-rate sample of value 1, at the
// output rate), scaled by area (fs/dev: what one click sums to).
func NewClickTemplate(h []float64, area float64) *ClickTemplate {
	// trim to the part that holds 99.9% of the energy
	var tot float64
	for _, v := range h {
		tot += v * v
	}
	lo, hi := 0, len(h)-1
	var acc float64
	for lo < hi {
		if acc+h[lo]*h[lo] > 0.0005*tot {
			break
		}
		acc += h[lo] * h[lo]
		lo++
	}
	acc = 0
	for hi > lo {
		if acc+h[hi]*h[hi] > 0.0005*tot {
			break
		}
		acc += h[hi] * h[hi]
		hi--
	}
	t := make([]float64, hi-lo+1)
	c, pk := 0, 0.0
	for i := range t {
		t[i] = h[lo+i] * area
		if math.Abs(t[i]) > pk {
			pk, c = math.Abs(t[i]), i
		}
	}
	d := make([]float64, len(t))
	for i := 1; i+1 < len(t); i++ {
		d[i] = (t[i+1] - t[i-1]) / 2
	}
	ct := &ClickTemplate{T: t, D: d, Center: c}
	var td float64
	for i := range t {
		ct.et += t[i] * t[i]
		td += t[i] * d[i]
	}
	for i := range d { // derivative orthogonal to the template
		d[i] -= td / ct.et * t[i]
		ct.ed += d[i] * d[i]
	}
	return ct
}

// Peak is the template's largest absolute sample.
func (ct *ClickTemplate) Peak() float64 { return math.Abs(ct.T[ct.Center]) }

// Click is one removed click.
type Click struct {
	At  int     // sample index of its centre
	Amp float64 // fitted amplitude, in clicks (+1 / −1 for a full one)
	Fit float64 // share of the local energy the fit explained
}

// ClickOpts tune RemoveClicks.
type ClickOpts struct {
	MinAmp, MaxAmp float64 // accepted |amplitude| in clicks
	MinFit         float64 // share of the local energy the template must explain
	Passes         int
}

// DefaultClickOpts: amplitude 0.45–1.7 clicks (a click riding on the
// filter's edge or on a fast speech slope comes out a little smaller or
// larger), the template must explain 40% of the energy in its span.
func DefaultClickOpts() ClickOpts {
	return ClickOpts{MinAmp: 0.45, MaxAmp: 1.7, MinFit: 0.4, Passes: 3}
}

// RemoveClicks subtracts the clicks it finds in x and lists them.
func RemoveClicks(x []float32, ct *ClickTemplate, o ClickOpts) ([]float32, []Click) {
	y := make([]float64, len(x))
	for i, v := range x {
		y[i] = float64(v)
	}
	L, c := len(ct.T), ct.Center
	var out []Click
	fitAt := func(n int) (a, b, fit float64, ok bool) {
		s := n - c
		if s < 0 || s+L > len(y) {
			return 0, 0, 0, false
		}
		var xt, xd, xx float64
		for k := 0; k < L; k++ {
			v := y[s+k]
			xt += v * ct.T[k]
			xd += v * ct.D[k]
			xx += v * v
		}
		a, b = xt/ct.et, xd/math.Max(ct.ed, 1e-12)
		if xx <= 0 {
			return 0, 0, 0, false
		}
		fit = (a*a*ct.et + b*b*ct.ed) / xx
		return a, b, fit, true
	}
	for pass := 0; pass < max(1, o.Passes); pass++ {
		// matched filter, amplitude units
		m := make([]float64, len(y))
		for n := c; n+L-c <= len(y); n++ {
			s := n - c
			var acc float64
			for k := 0; k < L; k++ {
				acc += y[s+k] * ct.T[k]
			}
			m[n] = acc / ct.et
		}
		type cand struct {
			n int
			a float64
		}
		var cs []cand
		for n := 1; n+1 < len(m); n++ {
			a := math.Abs(m[n])
			if a >= o.MinAmp && a >= math.Abs(m[n-1]) && a >= math.Abs(m[n+1]) {
				cs = append(cs, cand{n, a})
			}
		}
		sort.Slice(cs, func(i, j int) bool { return cs[i].a > cs[j].a })
		found := 0
		for _, cd := range cs {
			best := -1
			var ba, bb, bf float64
			for _, n := range []int{cd.n - 1, cd.n, cd.n + 1} { // the peak may have moved with earlier fits
				a, b, fit, ok := fitAt(n)
				if ok && (best < 0 || math.Abs(a) > math.Abs(ba)) {
					best, ba, bb, bf = n, a, b, fit
				}
			}
			if best < 0 || math.Abs(ba) < o.MinAmp || math.Abs(ba) > o.MaxAmp || bf < o.MinFit {
				continue
			}
			s := best - c
			for k := 0; k < L; k++ {
				y[s+k] -= ba*ct.T[k] + bb*ct.D[k]
			}
			out = append(out, Click{At: best, Amp: ba, Fit: bf})
			found++
		}
		if found == 0 {
			break
		}
	}
	res := make([]float32, len(y))
	for i, v := range y {
		res[i] = float32(v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].At < out[j].At })
	return res, out
}

// LearnTemplate averages the waveforms around the given clicks (sign
// normalised) in the original audio: the empirical click, to check the
// model against (and to use if the chain is not the one assumed).
func LearnTemplate(x []float32, clicks []Click, ct *ClickTemplate, minFit float64) []float64 {
	L, c := len(ct.T), ct.Center
	avg := make([]float64, L)
	n := 0
	for _, k := range clicks {
		s := k.At - c
		if k.Fit < minFit || s < 0 || s+L > len(x) {
			continue
		}
		sg := 1.0
		if k.Amp < 0 {
			sg = -1
		}
		for i := 0; i < L; i++ {
			avg[i] += sg * float64(x[s+i])
		}
		n++
	}
	if n == 0 {
		return nil
	}
	for i := range avg {
		avg[i] /= float64(n)
	}
	return avg
}

// Correlation is the normalised correlation of two equal-length vectors.
func Correlation(a, b []float64) float64 {
	var ab, aa, bb float64
	for i := range a {
		ab += a[i] * b[i]
		aa += a[i] * a[i]
		bb += b[i] * b[i]
	}
	if aa == 0 || bb == 0 {
		return 0
	}
	return ab / math.Sqrt(aa*bb)
}
