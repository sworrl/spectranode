package dsp

// Thomson multitaper spectral estimation.
//
// A single windowed FFT of noise has a standard deviation equal to its
// mean (a chi-squared with 2 degrees of freedom: about ±5.6 dB of scatter
// per bin). Averaging more FFTs needs more samples. The multitaper
// estimate gets more averages out of the same samples: it multiplies the
// block by K different tapers, the discrete prolate spheroidal sequences
// (DPSS, Slepian), which are orthogonal to one another and as concentrated
// as any taper can be inside ±W of each bin, and averages the K
// periodograms. Orthogonal tapers give nearly independent estimates, so
// the variance drops by about K for the cost of K FFTs and a resolution of
// 2W = 2·NW/N cycles per sample instead of one window's main lobe.

import (
	"math"
)

// DPSS returns the first k discrete prolate spheroidal sequences of
// length n with time-bandwidth product nw, each normalised to unit energy,
// and their concentration ratios (fraction of energy inside ±nw/n).
func DPSS(n int, nw float64, k int) ([][]float64, []float64) {
	w := nw / float64(n)
	// Tridiagonal matrix whose eigenvectors are the DPSS (Percival &
	// Walden, eq. 378): d_i = ((N−1)/2 − i)² cos 2πW, e_i = i(N−i)/2.
	d := make([]float64, n)
	e := make([]float64, n) // e[i] couples i-1 and i
	c := math.Cos(2 * math.Pi * w)
	for i := 0; i < n; i++ {
		x := (float64(n-1)/2 - float64(i))
		d[i] = x * x * c
		if i > 0 {
			e[i] = float64(i) * float64(n-i) / 2
		}
	}
	tapers := make([][]float64, k)
	conc := make([]float64, k)
	for j := 0; j < k; j++ {
		lam := tridiagEig(d, e, n-1-j) // j-th largest eigenvalue
		v := inverseIter(d, e, lam, j)
		// sign convention: symmetric tapers positive mean, antisymmetric
		// positive first lobe
		var s float64
		for i, x := range v {
			if j%2 == 0 {
				s += x
			} else {
				s += x * (float64(n-1)/2 - float64(i))
			}
		}
		if s < 0 {
			for i := range v {
				v[i] = -v[i]
			}
		}
		tapers[j] = v
		conc[j] = concentration(v, w)
	}
	return tapers, conc
}

// tridiagEig finds the idx-th smallest eigenvalue (0-based) of the
// symmetric tridiagonal matrix (d, e) by Sturm-sequence bisection.
func tridiagEig(d, e []float64, idx int) float64 {
	n := len(d)
	lo, hi := math.Inf(1), math.Inf(-1)
	for i := 0; i < n; i++ { // Gershgorin bounds
		r := 0.0
		if i > 0 {
			r += math.Abs(e[i])
		}
		if i+1 < n {
			r += math.Abs(e[i+1])
		}
		lo = math.Min(lo, d[i]-r)
		hi = math.Max(hi, d[i]+r)
	}
	count := func(x float64) int { // eigenvalues below x
		k := 0
		q := d[0] - x
		if q < 0 {
			k++
		}
		for i := 1; i < n; i++ {
			if q == 0 {
				q = 1e-300
			}
			q = d[i] - x - e[i]*e[i]/q
			if q < 0 {
				k++
			}
		}
		return k
	}
	for it := 0; it < 200 && hi-lo > 1e-12*math.Max(1, math.Abs(hi)); it++ {
		mid := (lo + hi) / 2
		if count(mid) > idx {
			hi = mid
		} else {
			lo = mid
		}
	}
	return (lo + hi) / 2
}

// inverseIter solves (T − λI)v = b a few times for the eigenvector.
func inverseIter(d, e []float64, lam float64, seed int) []float64 {
	n := len(d)
	v := make([]float64, n)
	for i := range v {
		v[i] = 1 + 0.01*math.Sin(float64(i*(seed+1)))
	}
	shift := lam + 1e-10*math.Max(1, math.Abs(lam))
	cp := make([]float64, n)
	dp := make([]float64, n)
	for it := 0; it < 4; it++ {
		// Thomas algorithm on (d − shift) with off-diagonals e.
		b0 := d[0] - shift
		cp[0] = 0
		if n > 1 {
			cp[0] = e[1] / b0
		}
		dp[0] = v[0] / b0
		for i := 1; i < n; i++ {
			den := d[i] - shift - e[i]*cp[i-1]
			if den == 0 {
				den = 1e-300
			}
			if i+1 < n {
				cp[i] = e[i+1] / den
			}
			dp[i] = (v[i] - e[i]*dp[i-1]) / den
		}
		v[n-1] = dp[n-1]
		for i := n - 2; i >= 0; i-- {
			v[i] = dp[i] - cp[i]*v[i+1]
		}
		var s float64
		for _, x := range v {
			s += x * x
		}
		s = math.Sqrt(s)
		for i := range v {
			v[i] /= s
		}
	}
	return v
}

// concentration is the fraction of a unit-energy taper's energy inside
// ±w cycles/sample, from its autocorrelation: λ = Σ_τ r(τ)·sin(2πwτ)/(πτ).
func concentration(v []float64, w float64) float64 {
	n := len(v)
	lam := 0.0
	for tau := -(n - 1); tau < n; tau++ {
		var r float64
		a := tau
		if a < 0 {
			a = -a
		}
		for i := 0; i+a < n; i++ {
			r += v[i] * v[i+a]
		}
		if tau == 0 {
			lam += r * 2 * w
		} else {
			lam += r * math.Sin(2*math.Pi*w*float64(tau)) / (math.Pi * float64(tau))
		}
	}
	return lam
}

// Multitaper estimates power spectra with K DPSS tapers.
type Multitaper struct {
	N      int
	NW     float64
	tapers [][]float64
	Conc   []float64
	fft    *FFT
	buf    []complex128
	pow    []float64
	frames int
}

// NewMultitaper plans a K-taper estimator of size n (a power of two).
// K = 2·NW − 1 is the usual choice (every taper > 99% concentrated).
func NewMultitaper(n int, nw float64, k int) *Multitaper {
	t, c := DPSS(n, nw, k)
	// Scale so a full-scale complex tone reads 0 dB, like MakeWindow:
	// each taper's coherent gain differs, so match total noise power
	// instead and report tones by the same convention: Σ|v|² = 1 per
	// taper → divide by n so white noise σ² reads σ²/n per bin, as a
	// rectangular-normalised window would at unit sum.
	return &Multitaper{N: n, NW: nw, tapers: t, Conc: c, fft: NewFFT(n), buf: make([]complex128, n), pow: make([]float64, n)}
}

// K is the number of tapers.
func (m *Multitaper) K() int { return len(m.tapers) }

// Add accumulates the eigenspectra of one block of exactly N samples.
func (m *Multitaper) Add(iq []complex64) {
	n := m.N
	for _, v := range m.tapers {
		for i := 0; i < n; i++ {
			m.buf[i] = complex(float64(real(iq[i]))*v[i], float64(imag(iq[i]))*v[i])
		}
		m.fft.Transform(m.buf)
		for i := 0; i < n; i++ {
			x := m.buf[(i+n/2)%n]
			m.pow[i] += (real(x)*real(x) + imag(x)*imag(x)) / float64(n)
		}
	}
	m.frames++
}

// Linear returns the mean eigenspectrum (DC centred), in units where white
// noise of total power σ² reads σ²/N per bin. Do not modify.
func (m *Multitaper) Linear() []float64 {
	out := make([]float64, m.N)
	d := float64(m.frames * len(m.tapers))
	if d == 0 {
		return out
	}
	for i, v := range m.pow {
		out[i] = v / d
	}
	return out
}

// Reset clears the accumulator.
func (m *Multitaper) Reset() {
	for i := range m.pow {
		m.pow[i] = 0
	}
	m.frames = 0
}

// HalfBandwidthHz is the resolution W·fs: two tones closer than 2W merge.
func (m *Multitaper) HalfBandwidthHz(fs float64) float64 { return m.NW / float64(m.N) * fs }

// LoadLinear replaces a Spectrum's averaged power with lin (same size),
// rescaled to the Spectrum's own convention (window normalised to unit sum,
// so white noise of power σ² reads σ²·Σw² per bin). Peak hold follows.
func (s *Spectrum) LoadLinear(lin []float64) {
	var s2 float64
	for _, w := range s.win {
		s2 += w * w
	}
	k := s2 * float64(len(s.win)) // σ²/N → σ²·Σw²
	for i := range s.pow {
		v := lin[i] * k
		s.pow[i] = v
		if v > s.peak[i] {
			s.peak[i] = v
		}
	}
	s.frames++
}
