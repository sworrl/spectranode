// Package dsp is the small set of signal processing the scanner and the
// spectrum view need, in pure Go: radix-2 FFT, windows, a numerically
// controlled oscillator, windowed-sinc decimation, and FM/AM demodulators.
package dsp

import (
	"math"
	"math/bits"
	"math/cmplx"
)

// FFT is a precomputed in-place radix-2 transform of a fixed size.
type FFT struct {
	n    int
	rev  []int
	twid []complex128
}

// NewFFT plans a transform; n must be a power of two.
func NewFFT(n int) *FFT {
	if n < 2 || n&(n-1) != 0 {
		panic("dsp: FFT size must be a power of two")
	}
	lg := bits.TrailingZeros(uint(n))
	f := &FFT{n: n, rev: make([]int, n), twid: make([]complex128, n/2)}
	for i := range f.rev {
		f.rev[i] = int(bits.Reverse(uint(i)) >> (bits.UintSize - lg))
	}
	for i := range f.twid {
		f.twid[i] = cmplx.Exp(complex(0, -2*math.Pi*float64(i)/float64(n)))
	}
	return f
}

// Len is the transform size.
func (f *FFT) Len() int { return f.n }

// Transform computes the forward DFT of x in place.
func (f *FFT) Transform(x []complex128) {
	n := f.n
	for i, j := range f.rev {
		if i < j {
			x[i], x[j] = x[j], x[i]
		}
	}
	for size := 2; size <= n; size <<= 1 {
		half, step := size/2, n/size
		for start := 0; start < n; start += size {
			for k := 0; k < half; k++ {
				t := f.twid[k*step] * x[start+k+half]
				u := x[start+k]
				x[start+k] = u + t
				x[start+k+half] = u - t
			}
		}
	}
}

// Window kinds.
const (
	Hann           = "hann"
	BlackmanHarris = "blackman-harris"
)

// MakeWindow returns window coefficients normalised so a full-scale complex
// tone reads 0 dB in the power spectrum.
func MakeWindow(kind string, n int) []float64 {
	w := make([]float64, n)
	var sum float64
	for i := range w {
		x := 2 * math.Pi * float64(i) / float64(n)
		switch kind {
		case Hann:
			w[i] = 0.5 - 0.5*math.Cos(x)
		default: // 4-term Blackman-Harris: -92 dB sidelobes, good for weak carriers next to strong ones
			w[i] = 0.35875 - 0.48829*math.Cos(x) + 0.14128*math.Cos(2*x) - 0.01168*math.Cos(3*x)
		}
		sum += w[i]
	}
	for i := range w {
		w[i] /= sum
	}
	return w
}

// PowerDB fills out with the power in dB of each FFT bin, DC centred
// (negative frequencies first).
func PowerDB(spec []complex128, out []float64) {
	n := len(spec)
	for i := 0; i < n; i++ {
		v := spec[(i+n/2)%n]
		p := real(v)*real(v) + imag(v)*imag(v)
		out[i] = 10 * math.Log10(p+1e-20)
	}
}

// Spectrum turns blocks of IQ into averaged power spectra.
type Spectrum struct {
	fft    *FFT
	win    []float64
	buf    []complex128
	pow    []float64 // linear power, running average
	peak   []float64 // linear, peak hold
	frames int
	Alpha  float64 // exponential average weight of a new FFT, 0..1 (1 = no averaging)
}

// NewSpectrum makes an analyser of size n with the given window.
func NewSpectrum(n int, window string) *Spectrum {
	return &Spectrum{fft: NewFFT(n), win: MakeWindow(window, n), buf: make([]complex128, n),
		pow: make([]float64, n), peak: make([]float64, n), Alpha: 0.5}
}

// Size is the FFT size.
func (s *Spectrum) Size() int { return s.fft.n }

// Add transforms one block of exactly Size() samples.
func (s *Spectrum) Add(iq []complex64) {
	n := s.fft.n
	for i := 0; i < n; i++ {
		s.buf[i] = complex(float64(real(iq[i]))*s.win[i], float64(imag(iq[i]))*s.win[i])
	}
	s.fft.Transform(s.buf)
	a := s.Alpha
	if s.frames == 0 {
		a = 1
	}
	for i := 0; i < n; i++ {
		v := s.buf[(i+n/2)%n]
		p := real(v)*real(v) + imag(v)*imag(v)
		s.pow[i] = s.pow[i]*(1-a) + p*a
		if p > s.peak[i] {
			s.peak[i] = p
		}
	}
	s.frames++
}

// Frames counts FFTs since the last Reset.
func (s *Spectrum) Frames() int { return s.frames }

// Reset clears the averages and the peak hold.
func (s *Spectrum) Reset() {
	for i := range s.pow {
		s.pow[i], s.peak[i] = 0, 0
	}
	s.frames = 0
}

// ResetPeak clears only the peak hold.
func (s *Spectrum) ResetPeak() {
	for i := range s.peak {
		s.peak[i] = 0
	}
}

// Linear returns the averaged linear power (DC centred). Do not modify.
func (s *Spectrum) Linear() []float64 { return s.pow }

// PeakLinear returns the peak-hold linear power. Do not modify.
func (s *Spectrum) PeakLinear() []float64 { return s.peak }

// DecimateMaxDB reduces linear power bins to out bins by taking the maximum
// of each group (so a narrow carrier survives) and converts to dB.
func DecimateMaxDB(lin []float64, out []float64) {
	n, m := len(lin), len(out)
	for j := 0; j < m; j++ {
		a, b := j*n/m, (j+1)*n/m
		if b <= a {
			b = a + 1
		}
		mx := 0.0
		for _, v := range lin[a:b] {
			if v > mx {
				mx = v
			}
		}
		out[j] = 10 * math.Log10(mx+1e-20)
	}
}

// ---------------------------------------------------------------- tuning and filtering

// NCO mixes a signal down by a fixed frequency offset.
type NCO struct {
	phase, step float64
}

// NewNCO shifts by -offsetHz at sample rate fs (a carrier at +offset lands on DC).
func NewNCO(offsetHz, fs float64) *NCO { return &NCO{step: -2 * math.Pi * offsetHz / fs} }

// SetShift changes the shift (-offsetHz) keeping phase continuity.
func (o *NCO) SetShift(offsetHz, fs float64) { o.step = -2 * math.Pi * offsetHz / fs }

// Mix applies the shift in place.
func (o *NCO) Mix(x []complex64) {
	for i := range x {
		s, c := math.Sincos(o.phase)
		x[i] *= complex64(complex(c, s))
		o.phase += o.step
		if o.phase > math.Pi {
			o.phase -= 2 * math.Pi
		} else if o.phase < -math.Pi {
			o.phase += 2 * math.Pi
		}
	}
}

// LowPass designs a windowed-sinc FIR with cutoff fc (Hz) at fs.
func LowPass(fc, fs float64, taps int) []float32 {
	if taps%2 == 0 {
		taps++
	}
	h := make([]float32, taps)
	m := float64(taps - 1)
	var sum float64
	for i := range h {
		x := float64(i) - m/2
		var v float64
		if x == 0 {
			v = 2 * fc / fs
		} else {
			v = math.Sin(2*math.Pi*fc/fs*x) / (math.Pi * x)
		}
		v *= 0.42 - 0.5*math.Cos(2*math.Pi*float64(i)/m) + 0.08*math.Cos(4*math.Pi*float64(i)/m) // Blackman
		h[i] = float32(v)
		sum += v
	}
	for i := range h {
		h[i] = float32(float64(h[i]) / sum)
	}
	return h
}

// Decimator low-pass filters complex samples and keeps every Mth one.
type Decimator struct {
	h     []float32
	m     int
	hist  []complex64
	phase int
}

// NewDecimator filters to cutoff fc at input rate fs and decimates by m.
func NewDecimator(m int, fc, fs float64, taps int) *Decimator {
	h := LowPass(fc, fs, taps)
	return &Decimator{h: h, m: m, hist: make([]complex64, len(h)-1)}
}

// Process appends decimated output for in to out.
func (d *Decimator) Process(in []complex64, out []complex64) []complex64 {
	buf := append(d.hist, in...)
	nt := len(d.h)
	for i := d.phase; i+nt <= len(buf); i += d.m {
		var re, im float32
		for k, c := range d.h {
			v := buf[i+k]
			re += real(v) * c
			im += imag(v) * c
		}
		out = append(out, complex(re, im))
		d.phase = i + d.m
	}
	keep := len(buf) - (nt - 1)
	d.phase -= keep
	if d.phase < 0 {
		d.phase = 0
	}
	d.hist = append(d.hist[:0], buf[keep:]...)
	return out
}

// RealDecimator does the same for real (audio) samples.
type RealDecimator struct {
	h     []float32
	m     int
	hist  []float32
	phase int
}

// NewRealDecimator filters to fc at fs and keeps every mth sample.
func NewRealDecimator(m int, fc, fs float64, taps int) *RealDecimator {
	h := LowPass(fc, fs, taps)
	return &RealDecimator{h: h, m: m, hist: make([]float32, len(h)-1)}
}

// Process appends decimated output.
func (d *RealDecimator) Process(in []float32, out []float32) []float32 {
	buf := append(d.hist, in...)
	nt := len(d.h)
	for i := d.phase; i+nt <= len(buf); i += d.m {
		var acc float32
		for k, c := range d.h {
			acc += buf[i+k] * c
		}
		out = append(out, acc)
		d.phase = i + d.m
	}
	keep := len(buf) - (nt - 1)
	d.phase -= keep
	if d.phase < 0 {
		d.phase = 0
	}
	d.hist = append(d.hist[:0], buf[keep:]...)
	return out
}

// ---------------------------------------------------------------- demodulators

// FMDemod is a quadrature (phase-difference) FM discriminator. The output
// is scaled so a deviation of dev Hz reads ±1.
type FMDemod struct {
	prev  complex64
	scale float64
}

// NewFMDemod for sample rate fs and peak deviation dev.
func NewFMDemod(fs, dev float64) *FMDemod { return &FMDemod{scale: fs / (2 * math.Pi * dev)} }

// Process appends audio for in to out.
func (d *FMDemod) Process(in []complex64, out []float32) []float32 {
	for _, v := range in {
		p := v * complex(real(d.prev), -imag(d.prev))
		out = append(out, float32(math.Atan2(float64(imag(p)), float64(real(p)))*d.scale))
		d.prev = v
	}
	return out
}

// AMDemod is an envelope detector with a slow DC (carrier) removal.
type AMDemod struct{ dc float64 }

// Process appends audio for in to out.
func (d *AMDemod) Process(in []complex64, out []float32) []float32 {
	for _, v := range in {
		m := math.Hypot(float64(real(v)), float64(imag(v)))
		d.dc += (m - d.dc) * 0.001
		g := d.dc
		if g < 1e-6 {
			g = 1e-6
		}
		out = append(out, float32((m-d.dc)/g))
	}
	return out
}

// Deemphasis is a single-pole de-emphasis filter (75 µs in the US).
type Deemphasis struct{ a, y float64 }

// NewDeemphasis for time constant tau seconds at rate fs.
func NewDeemphasis(tau, fs float64) *Deemphasis { return &Deemphasis{a: 1 - math.Exp(-1/(tau*fs))} }

// Process filters in place.
func (d *Deemphasis) Process(x []float32) {
	for i, v := range x {
		d.y += (float64(v) - d.y) * d.a
		x[i] = float32(d.y)
	}
}

// DCBlock is a one-pole high-pass that removes DC (and the tuning offset an
// FM discriminator turns into DC) from audio.
type DCBlock struct{ r, x1, y1 float64 }

// NewDCBlock with cutoff fc at fs.
func NewDCBlock(fc, fs float64) *DCBlock { return &DCBlock{r: 1 - 2*math.Pi*fc/fs} }

// Process filters in place.
func (d *DCBlock) Process(x []float32) {
	for i, v := range x {
		y := float64(v) - d.x1 + d.r*d.y1
		d.x1, d.y1 = float64(v), y
		x[i] = float32(y)
	}
}

// Mean of a block.
func Mean(x []float32) float64 {
	if len(x) == 0 {
		return 0
	}
	var s float64
	for _, v := range x {
		s += float64(v)
	}
	return s / float64(len(x))
}

// U8ToIQ converts rtl-sdr unsigned 8-bit interleaved IQ to complex samples
// in [-1, 1).
func U8ToIQ(b []byte, out []complex64) []complex64 {
	for i := 0; i+1 < len(b); i += 2 {
		out = append(out, complex((float32(b[i])-127.5)/128, (float32(b[i+1])-127.5)/128))
	}
	return out
}

// Power returns mean |x|² of a block.
func Power(x []complex64) float64 {
	var s float64
	for _, v := range x {
		s += float64(real(v)*real(v) + imag(v)*imag(v))
	}
	return s / float64(len(x))
}
