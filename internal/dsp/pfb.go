package dsp

// Polyphase filter-bank channelizer (weighted overlap-add form).
//
// One FFT of size M per output sample splits the dongle's whole band into
// M channels spaced fs/M apart, each already mixed to DC, low-pass
// filtered by the prototype filter h and decimated by D:
//
//	y_k[n] = Σ_l h[l] · x[nD − l] · e^(−j2πk(nD − l)/M)
//
// Folding the L = P·M filter taps into M bins by (sample index mod M) and
// taking one M-point FFT computes all M of those sums at once, so watching
// every channel in the window costs about L multiply-adds plus one FFT per
// output sample instead of one mixer and one filter per channel per input
// sample. D need not divide M: indexing the fold by absolute sample number
// keeps every channel phase-continuous for any D (oversampled when D < M,
// which leaves room for a fine-tuning mixer after the bank).

import (
	"math"
)

// KaiserLowPass designs a Kaiser-windowed sinc with its passband edge at
// passHz, stopband edge at stopHz and attDB of stopband attenuation, at
// sample rate fs. Taps are normalised to unity gain at DC.
func KaiserLowPass(passHz, stopHz, fs, attDB float64) []float32 {
	dw := 2 * math.Pi * (stopHz - passHz) / fs
	n := int(math.Ceil((attDB-7.95)/(2.285*dw))) + 1
	if n%2 == 0 {
		n++
	}
	var beta float64
	switch {
	case attDB > 50:
		beta = 0.1102 * (attDB - 8.7)
	case attDB > 21:
		beta = 0.5842*math.Pow(attDB-21, 0.4) + 0.07886*(attDB-21)
	}
	fc := (passHz + stopHz) / 2 / fs // cycles per sample at the -6 dB point
	h := make([]float32, n)
	m := float64(n-1) / 2
	i0b := besselI0(beta)
	var sum float64
	for i := range h {
		x := float64(i) - m
		s := 2 * fc
		if x != 0 {
			s = math.Sin(2*math.Pi*fc*x) / (math.Pi * x)
		}
		r := x / m
		w := besselI0(beta*math.Sqrt(math.Max(0, 1-r*r))) / i0b
		h[i] = float32(s * w)
		sum += s * w
	}
	for i := range h {
		h[i] = float32(float64(h[i]) / sum)
	}
	return h
}

func besselI0(x float64) float64 {
	sum, term := 1.0, 1.0
	for k := 1; k < 64; k++ {
		term *= (x / 2) / float64(k)
		t2 := term * term
		sum += t2
		if t2 < 1e-16*sum {
			break
		}
	}
	return sum
}

// Channelizer is an M-channel analysis filter bank with output rate fs/D.
type Channelizer struct {
	M, D  int
	Fs    float64
	h     []float32
	buf   []complex64
	pos   int   // index in buf of the newest sample of the next output
	t0    int64 // absolute sample number of buf[0]
	fft   *FFT
	wr    []float32
	wi    []float32
	frame []complex128
	// ENBWHz is the prototype's noise bandwidth: white noise of density
	// N0 comes out of every channel with power N0·ENBWHz.
	ENBWHz float64
	PassHz float64
	StopHz float64
}

// NewChannelizer builds a bank of m channels (a power of two) at input
// rate fs, decimating by d, with a Kaiser prototype passing ±passHz and
// stopping beyond ±stopHz by attDB.
func NewChannelizer(fs float64, m, d int, passHz, stopHz, attDB float64) *Channelizer {
	h := KaiserLowPass(passHz, stopHz, fs, attDB)
	var s2 float64
	for _, v := range h {
		s2 += float64(v) * float64(v)
	}
	return &Channelizer{M: m, D: d, Fs: fs, h: h, pos: len(h) - 1, fft: NewFFT(m),
		wr: make([]float32, m), wi: make([]float32, m), frame: make([]complex128, m),
		ENBWHz: s2 * fs, PassHz: passHz, StopHz: stopHz}
}

// Taps is the prototype filter length.
func (c *Channelizer) Taps() int { return len(c.h) }

// OutRate is each channel's sample rate.
func (c *Channelizer) OutRate() float64 { return c.Fs / float64(c.D) }

// Spacing is the distance between channel centres.
func (c *Channelizer) Spacing() float64 { return c.Fs / float64(c.M) }

// Bin is the channel nearest offHz (from the tuned centre) and the
// residual a fine mixer must remove: off = k·spacing + resid.
func (c *Channelizer) Bin(offHz float64) (k int, residHz float64) {
	sp := c.Spacing()
	j := int(math.Round(offHz / sp))
	resid := offHz - float64(j)*sp
	return ((j % c.M) + c.M) % c.M, resid
}

// BinHz is the centre frequency of channel k relative to the tuned centre.
func (c *Channelizer) BinHz(k int) float64 {
	if k >= c.M/2 {
		k -= c.M
	}
	return float64(k) * c.Spacing()
}

// Process consumes input samples and calls emit with each output frame:
// frame[k] is channel k's next sample. The frame is reused between calls.
func (c *Channelizer) Process(in []complex64, emit func(frame []complex128)) {
	c.buf = append(c.buf, in...)
	L, M := len(c.h), c.M
	for c.pos < len(c.buf) {
		for i := range c.wr {
			c.wr[i], c.wi[i] = 0, 0
		}
		t := c.t0 + int64(c.pos)
		j := int(t % int64(M))
		x := c.buf[c.pos-L+1 : c.pos+1]
		for l := 0; l < L; l++ {
			v := x[L-1-l]
			hl := c.h[l]
			c.wr[j] += real(v) * hl
			c.wi[j] += imag(v) * hl
			if j--; j < 0 {
				j = M - 1
			}
		}
		for i := range c.frame {
			c.frame[i] = complex(float64(c.wr[i]), float64(c.wi[i]))
		}
		c.fft.Transform(c.frame)
		emit(c.frame)
		c.pos += c.D
	}
	if keep := L - 1; len(c.buf) > keep {
		drop := len(c.buf) - keep
		copy(c.buf, c.buf[drop:])
		c.buf = c.buf[:keep]
		c.t0 += int64(drop)
		c.pos -= drop
	}
}

// Reset forgets the history (after a retune).
func (c *Channelizer) Reset() {
	c.buf = c.buf[:0]
	c.t0 = 0
	c.pos = len(c.h) - 1
}

// FIRNoiseBW is fs·Σh² for taps normalised to unity DC gain: the noise
// bandwidth of a filter running at fs.
func FIRNoiseBW(h []float32, fs float64) float64 {
	var s1, s2 float64
	for _, v := range h {
		s1 += float64(v)
		s2 += float64(v) * float64(v)
	}
	return fs * s2 / (s1 * s1)
}
