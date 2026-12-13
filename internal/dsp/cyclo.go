package dsp

// Cyclostationary feature detection.
//
// Noise is stationary: its statistics don't depend on time. A digital
// signal is cyclostationary: it repeats its statistics once per symbol,
// because every symbol is the same pulse shape carrying a different value.
// Multiply the signal by a delayed copy of itself, z[n] = x[n]·x*[n−τ],
// and that periodicity turns into a spectral line at the symbol rate α:
//
//	R_x^α(τ) = ⟨ x[n]·x*[n−τ]·e^(−j2παn) ⟩
//
// is the cyclic autocorrelation. For noise it averages to zero at every
// α ≠ 0, however strong the noise, so the line stands out of a floor that
// falls as 1/N with observation length. That is why it detects a signal
// that energy detection can't: energy detection needs to know the noise
// level to a fraction of a dB, cyclic detection only needs time. The
// same trick on x² and x⁴ (squared-signal spectra) shows a line at twice
// or four times the carrier offset for BPSK and QPSK, which tells the
// families apart. FM-based digital modes (4FSK, GMSK, 2FSK) carry their
// symbols in the instantaneous frequency, so for them the line is found
// in the spectrum of the squared derivative of the discriminator output.

import (
	"math"
	"sort"
)

// Line is a spectral line found by LineSearch.
type Line struct {
	Hz    float64 `json:"hz"`
	SNRdB float64 `json:"snr_db"` // line bin over the median of its neighbourhood
}

// RealPeriodogram is the Hann-windowed power spectrum of y (mean removed),
// zero-padded to a power of two; bins 0..N/2 and the bin width.
func RealPeriodogram(y []float64, fs float64) ([]float64, float64) {
	n := 1
	for n < len(y) {
		n <<= 1
	}
	var m float64
	for _, v := range y {
		m += v
	}
	m /= float64(len(y))
	buf := make([]complex128, n)
	for i, v := range y {
		w := 0.5 - 0.5*math.Cos(2*math.Pi*float64(i)/float64(len(y)))
		buf[i] = complex((v-m)*w, 0)
	}
	NewFFT(n).Transform(buf)
	out := make([]float64, n/2+1)
	for i := range out {
		out[i] = real(buf[i])*real(buf[i]) + imag(buf[i])*imag(buf[i])
	}
	return out, fs / float64(n)
}

// ComplexPeriodogram is the Hann-windowed power spectrum of z, DC centred,
// zero-padded to a power of two, and the bin width.
func ComplexPeriodogram(z []complex128, fs float64) ([]float64, float64) {
	n := 1
	for n < len(z) {
		n <<= 1
	}
	buf := make([]complex128, n)
	for i, v := range z {
		w := 0.5 - 0.5*math.Cos(2*math.Pi*float64(i)/float64(len(z)))
		buf[i] = v * complex(w, 0)
	}
	NewFFT(n).Transform(buf)
	out := make([]float64, n)
	for i := range out {
		v := buf[(i+n/2)%n]
		out[i] = real(v)*real(v) + imag(v)*imag(v)
	}
	return out, fs / float64(n)
}

// LineSearch returns the lines in spec (bin k at k·binHz + offHz) between
// loHz and hiHz, strongest first: bins that are local maxima and stand
// minSNR dB over the median of ±win bins (excluding ±guard).
func LineSearch(spec []float64, binHz, offHz, loHz, hiHz float64, guard, win int, minSNR float64) []Line {
	var out []Line
	a := int(math.Ceil((loHz - offHz) / binHz))
	b := int(math.Floor((hiHz - offHz) / binHz))
	a, b = max(a, 1), min(b, len(spec)-2)
	nb := make([]float64, 0, 2*win)
	for k := a; k <= b; k++ {
		if spec[k] < spec[k-1] || spec[k] < spec[k+1] {
			continue
		}
		nb = nb[:0]
		for j := k - win; j <= k+win; j++ {
			if j < 0 || j >= len(spec) || (j >= k-guard && j <= k+guard) {
				continue
			}
			nb = append(nb, spec[j])
		}
		if len(nb) < 4 {
			continue
		}
		sort.Float64s(nb)
		// the median of an exponential variable is ln 2 of its mean
		floor := nb[len(nb)/2] / math.Ln2
		snr := DB(spec[k]) - DB(floor)
		if snr < minSNR {
			continue
		}
		// parabolic refinement on dB
		pos := float64(k)
		y0, y1, y2 := DB(spec[k-1]), DB(spec[k]), DB(spec[k+1])
		if den := y0 - 2*y1 + y2; den != 0 {
			pos += 0.5 * (y0 - y2) / den
		}
		out = append(out, Line{Hz: pos*binHz + offHz, SNRdB: snr})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].SNRdB > out[j].SNRdB })
	return out
}

// InstFreq is the phase-difference discriminator: instantaneous frequency
// in Hz of each sample after the first.
func InstFreq(x []complex64, fs float64) []float64 {
	if len(x) < 2 {
		return nil
	}
	out := make([]float64, len(x)-1)
	k := fs / (2 * math.Pi)
	for i := 1; i < len(x); i++ {
		p := complex128(x[i]) * complex(real(complex128(x[i-1])), -imag(complex128(x[i-1])))
		out[i-1] = math.Atan2(imag(p), real(p)) * k
	}
	return out
}

// SymbolRateLines finds symbol-rate lines of an FM-based digital signal:
// the spectrum of the squared derivative of the instantaneous frequency f
// (sampled at fs), searched between loHz and hiHz.
func SymbolRateLines(f []float64, fs, loHz, hiHz float64) ([]Line, float64) {
	if len(f) < 64 {
		return nil, 0
	}
	// light smoothing first: the discriminator's noise is white in phase
	// and so rises with frequency; a 3-tap average keeps the symbol
	// transitions and drops the worst of it
	d := make([]float64, len(f)-3)
	for i := range d {
		a := (f[i] + f[i+1]) / 2
		b := (f[i+2] + f[i+3]) / 2
		g := b - a
		d[i] = g * g
	}
	spec, bin := RealPeriodogram(d, fs)
	return LineSearch(spec, bin, 0, loHz, hiHz, 2, 64, 10), bin
}

// CyclicSpectrum is |FFT(x[n]·x*[n−τ])|² over cycle frequency α (DC
// centred), maximised over the lags given: the cyclic autocorrelation
// magnitude at every α at once.
func CyclicSpectrum(x []complex64, fs float64, lags []int) ([]float64, float64) {
	var best []float64
	var bin float64
	for _, tau := range lags {
		if tau <= 0 || tau >= len(x) {
			continue
		}
		z := make([]complex128, len(x)-tau)
		var m complex128
		for i := range z {
			a, b := complex128(x[i+tau]), complex128(x[i])
			z[i] = a * complex(real(b), -imag(b))
			m += z[i]
		}
		m /= complex(float64(len(z)), 0)
		for i := range z { // α = 0 is the ordinary autocorrelation; remove it
			z[i] -= m
		}
		s, b := ComplexPeriodogram(z, fs)
		if best == nil {
			best, bin = s, b
			continue
		}
		if len(s) == len(best) {
			for i := range best {
				best[i] = math.Max(best[i], s[i])
			}
		}
	}
	return best, bin
}

// PowerLine is the strongest line in the spectrum of x^order (order 2 for
// BPSK, 4 for QPSK): its frequency (order × carrier offset) and SNR.
func PowerLine(x []complex64, fs float64, order int) Line {
	z := make([]complex128, len(x))
	for i, v := range x {
		c := complex128(v)
		p := complex(1, 0)
		for k := 0; k < order; k++ {
			p *= c
		}
		// normalise the envelope so the strongest samples don't dominate
		if a := math.Hypot(real(c), imag(c)); a > 0 {
			p /= complex(math.Pow(a, float64(order)), 0)
		}
		z[i] = p
	}
	s, bin := ComplexPeriodogram(z, fs)
	n := len(s)
	ls := LineSearch(s, bin, -float64(n/2)*bin, -fs/2+bin, fs/2-bin, 2, 64, 0)
	if len(ls) == 0 {
		return Line{}
	}
	return ls[0]
}

// SpectralKurtosis is the excess kurtosis, per frequency bin, of the
// short-time spectrum: E|X|⁴/(E|X|²)² − 2 over frames of x. Gaussian noise
// and constant-envelope signals read ≈0 and ≈−1; impulsive interference
// (ignition, switching supplies, lightning) reads ≫ 0. Returns bins DC
// centred.
func SpectralKurtosis(x []complex64, n int) []float64 {
	f := NewFFT(n)
	win := MakeWindow(Hann, n)
	buf := make([]complex128, n)
	s2 := make([]float64, n)
	s4 := make([]float64, n)
	frames := 0
	for off := 0; off+n <= len(x); off += n / 2 {
		for i := 0; i < n; i++ {
			v := x[off+i]
			buf[i] = complex(float64(real(v))*win[i], float64(imag(v))*win[i])
		}
		f.Transform(buf)
		for i := 0; i < n; i++ {
			v := buf[(i+n/2)%n]
			p := real(v)*real(v) + imag(v)*imag(v)
			s2[i] += p
			s4[i] += p * p
		}
		frames++
	}
	out := make([]float64, n)
	if frames < 4 {
		return out
	}
	m := float64(frames)
	for i := range out {
		e2 := s2[i] / m
		if e2 <= 0 {
			continue
		}
		out[i] = (s4[i]/m)/(e2*e2) - 2
	}
	return out
}
