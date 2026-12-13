package dsp

// Voice squelch and voice activity detection for NFM.
//
// Noise squelch. With no carrier, an FM discriminator outputs pure noise,
// spread evenly up to half the sample rate. Any carrier "quiets" it: the
// discriminator follows the carrier's phase instead, and the noise above
// the voice band drops by roughly the carrier-to-noise ratio. Measuring
// the discriminator's power in 4–6 kHz (above speech, inside the channel)
// against what pure noise gives there is how a real FM radio squelches.
// A burst of interference doesn't quiet anything, so it doesn't open.
//
// Voice activity. Speech is periodic while voiced (the vocal folds: a
// pitch of 80–400 Hz, so a strong normalized autocorrelation peak at a lag
// of 2.5–12.5 ms), has a sloped, peaky spectrum (low spectral flatness,
// where hiss and data are flat), and comes in syllables (its loudness
// envelope swings 2–8 times a second). Tones and carriers have the first
// two but not the third; data and noise have none of them.

import (
	"math"
	"math/cmplx"
)

// FIR is a real FIR filter (no decimation) with history.
type FIR struct {
	h    []float32
	hist []float32
}

// NewBandPass designs a windowed-sinc band-pass lo..hi Hz at fs.
func NewBandPass(lo, hi, fs float64, taps int) *FIR {
	a, b := LowPass(hi, fs, taps), LowPass(lo, fs, taps)
	h := make([]float32, len(a))
	for i := range h {
		h[i] = a[i] - b[i]
	}
	return &FIR{h: h, hist: make([]float32, len(h)-1)}
}

// Process filters in into out (appended).
func (f *FIR) Process(in, out []float32) []float32 {
	buf := append(f.hist, in...)
	n := len(f.h)
	for i := 0; i+n <= len(buf); i++ {
		var acc float32
		for k, c := range f.h {
			acc += buf[i+k] * c
		}
		out = append(out, acc)
	}
	f.hist = append(f.hist[:0], buf[len(buf)-(n-1):]...)
	return out
}

// NoiseSquelch measures discriminator quieting in a band above voice.
type NoiseSquelch struct {
	bp  *FIR
	tmp []float32
	// Ref is the band power with no carrier, in the discriminator's
	// units. It starts at the theoretical value and follows the measured
	// idle level (a slow peak-tracker), because the channel filter shapes
	// the noise the discriminator sees.
	Ref float64
}

// NewNoiseSquelch for a discriminator at fs whose output is scaled so
// 1.0 = devHz, measuring lo..hi Hz.
func NewNoiseSquelch(fs, devHz, lo, hi float64) *NoiseSquelch {
	// No carrier: phase steps are uniform on (−π, π], so the output is
	// white with variance (fs/2π)²·π²/3 = fs²/12 Hz², over 0..fs/2.
	// After a ±8 kHz channel filter the discriminator noise is no longer
	// white; in 4–6 kHz it measured 4.3 dB under that (vad_test.go), which
	// is the starting point before the idle tracker takes over.
	v := fs * fs / 12 / (devHz * devHz)
	return &NoiseSquelch{bp: NewBandPass(lo, hi, fs, 63), Ref: v * (hi - lo) / (fs / 2) * math.Pow(10, -0.43)}
}

// Block returns the quieting (dB below the no-carrier level) of one block
// of discriminator output, and updates the reference when idle says this
// block is known to be carrier-free.
func (n *NoiseSquelch) Block(disc []float32, idle bool) float64 {
	n.tmp = n.bp.Process(disc, n.tmp[:0])
	var p float64
	for _, v := range n.tmp {
		p += float64(v) * float64(v)
	}
	if len(n.tmp) == 0 {
		return 0
	}
	p /= float64(len(n.tmp))
	if idle && p > 0 {
		// follow the idle level slowly; never let one quiet block pull it down far
		n.Ref += (p - n.Ref) * 0.05 // ~20 blocks (0.4 s at 20 ms)
	}
	return DB(n.Ref) - DB(p)
}

// VoiceFrame are the per-frame voice features.
type VoiceFrame struct {
	Energy   float64 // mean square
	Harmonic float64 // best normalized autocorrelation at 80–400 Hz pitch lags
	PitchHz  float64
	Flatness float64 // spectral flatness 300–3400 Hz (0 tonal … 1 white)
}

// VoiceFeatures computes VoiceFrame on audio at fs (16 kHz), using the
// last 40 ms it has seen for the autocorrelation.
type VoiceFeatures struct {
	fs   float64
	hist []float32
	fft  *FFT
	buf  []complex128
	win  []float64
}

// NewVoiceFeatures for audio at fs.
func NewVoiceFeatures(fs float64) *VoiceFeatures {
	return &VoiceFeatures{fs: fs, fft: NewFFT(512), buf: make([]complex128, 512), win: MakeWindow(Hann, 512)}
}

// Frame analyses one block (any length; 20 ms = 320 samples at 16 kHz).
func (v *VoiceFeatures) Frame(a []float32) VoiceFrame {
	var fr VoiceFrame
	v.hist = append(v.hist, a...)
	need := int(0.040 * v.fs)
	if len(v.hist) > need {
		v.hist = v.hist[len(v.hist)-need:]
	}
	x := v.hist
	for _, s := range a {
		fr.Energy += float64(s) * float64(s)
	}
	if len(a) > 0 {
		fr.Energy /= float64(len(a))
	}
	// normalized autocorrelation over pitch lags
	lo, hi := int(v.fs/400), int(v.fs/80)
	if len(x) > hi+lo {
		best, bl := 0.0, 0
		for tau := lo; tau <= hi; tau++ {
			var s, e0, e1 float64
			for n := 0; n+tau < len(x); n++ {
				a, b := float64(x[n]), float64(x[n+tau])
				s += a * b
				e0 += a * a
				e1 += b * b
			}
			if e0 > 0 && e1 > 0 {
				if r := s / math.Sqrt(e0*e1); r > best {
					best, bl = r, tau
				}
			}
		}
		fr.Harmonic = best
		if bl > 0 {
			fr.PitchHz = v.fs / float64(bl)
		}
	}
	// spectral flatness of the newest 512 samples (zero-padded)
	n := len(v.fft.rev)
	for i := range v.buf {
		v.buf[i] = 0
	}
	off := max(0, len(x)-n)
	for i, s := range x[off:] {
		v.buf[i] = complex(float64(s)*v.win[i], 0)
	}
	v.fft.Transform(v.buf)
	k0, k1 := int(300/v.fs*float64(n)), int(3400/v.fs*float64(n))
	var lg, ar float64
	for k := k0; k <= k1; k++ {
		p := real(v.buf[k])*real(v.buf[k]) + imag(v.buf[k])*imag(v.buf[k]) + 1e-20
		lg += math.Log(p)
		ar += p
	}
	m := float64(k1 - k0 + 1)
	if ar > 0 {
		fr.Flatness = math.Exp(lg/m) / (ar / m)
	}
	return fr
}

// SyllabicShare is the share of a loudness envelope's modulation (frames
// at frameHz, at least ~1 s) that sits at 2–8 Hz, the syllable rate.
func SyllabicShare(env []float64, frameHz float64) float64 {
	if float64(len(env)) < frameHz {
		return 0
	}
	y := make([]float64, len(env))
	for i, e := range env {
		y[i] = math.Sqrt(e)
	}
	spec, bin := RealPeriodogram(y, frameHz)
	var mod, tot float64
	for k := 1; k < len(spec); k++ {
		f := float64(k) * bin
		if f < 0.5 || f > 20 {
			continue
		}
		tot += spec[k]
		if f >= 2 && f <= 8 {
			mod += spec[k]
		}
	}
	if tot == 0 {
		return 0
	}
	return mod / tot
}

// SubTone looks for a CTCSS tone in sub-audible audio x sampled at fs
// (≈1 kHz). It needs at least 1 s: standard tones sit 2.3–2.6 Hz apart at
// the bottom (67.0, 69.3, 71.9), and a Hann-windowed 1 s look has a ±2 Hz
// main lobe, so anything shorter blurs them (it read Motorola's 67.0 as
// 69.3, which Motorola radios don't even have). It returns the strongest
// standard tone if it stands 12 dB over the tones at least 8 Hz away and
// holds at least 40% of the 60–260 Hz band (so a DCS bit stream, which
// spreads over that band, isn't read as a tone).
func SubTone(x []float32, fs float64) (hz, snrDB float64) {
	if float64(len(x)) < fs {
		return 0, 0
	}
	w := make([]float32, len(x))
	for i, v := range x {
		w[i] = v * float32(0.5-0.5*math.Cos(2*math.Pi*float64(i)/float64(len(x)-1)))
	}
	ps := make([]float64, len(CTCSSTones))
	best := 0
	for i, f := range CTCSSTones {
		ps[i] = Goertzel(w, f, fs)
		if ps[i] > ps[best] {
			best = i
		}
	}
	var rest []float64
	for i, f := range CTCSSTones {
		if math.Abs(f-CTCSSTones[best]) >= 8 {
			rest = append(rest, ps[i])
		}
	}
	snr := DB(ps[best]) - DB(Median(rest))
	// purity: the tone's power against the whole 60–260 Hz band (Hann
	// window power gain 3/8; Goertzel reads amplitude²/4 for a sine)
	var band float64
	spec, bin := RealPeriodogram(f32to64(x), fs)
	for k := range spec {
		if f := float64(k) * bin; f >= 60 && f <= 260 {
			band += spec[k]
		}
	}
	var tone float64
	for k := range spec {
		if f := float64(k) * bin; math.Abs(f-CTCSSTones[best]) <= 2 {
			tone += spec[k]
		}
	}
	if snr < 12 || band == 0 || tone/band < 0.4 {
		return 0, snr
	}
	return CTCSSTones[best], snr
}

func f32to64(x []float32) []float64 {
	y := make([]float64, len(x))
	for i, v := range x {
		y[i] = float64(v)
	}
	return y
}

// ToneTracker follows one tone's phase block by block, to catch the
// 120–180° phase reversal ("reverse burst") a CTCSS radio sends at unkey
// so the receiver can shut its squelch before the noise tail. The phase
// is measured over the last 100 ms (a 10 Hz wide look, so voice above
// 300 Hz doesn't disturb it), against a steady tone at the nominal
// frequency.
type ToneTracker struct {
	f, fs  float64
	n      int64 // samples seen
	win    []float32
	phase  float64
	have   bool
	Jumped bool
}

// NewToneTracker for a tone at f in audio at fs.
func NewToneTracker(f, fs float64) *ToneTracker { return &ToneTracker{f: f, fs: fs} }

// Block takes one block and returns the phase change (degrees) since the
// previous block relative to a steady tone, and the tone's amplitude.
func (t *ToneTracker) Block(x []float32) (jumpDeg, amp float64) {
	t.win = append(t.win, x...)
	t.n += int64(len(x))
	keep := int(0.1 * t.fs)
	if len(t.win) > keep {
		t.win = t.win[len(t.win)-keep:]
	}
	if len(t.win) < keep {
		return 0, 0
	}
	start := t.n - int64(len(t.win))
	var acc complex128
	var ws float64
	for i, v := range t.win {
		// Hann: sidelobes −31 dB, so voice pitch 30 Hz away doesn't
		// swing the tone's phase
		w := 0.5 - 0.5*math.Cos(2*math.Pi*float64(i)/float64(len(t.win)-1))
		ws += w
		ph := -2 * math.Pi * t.f * float64(start+int64(i)) / t.fs
		acc += complex(float64(v)*w, 0) * cmplx.Exp(complex(0, ph))
	}
	amp = 2 * cmplx.Abs(acc) / ws
	p := cmplx.Phase(acc)
	if t.have {
		d := p - t.phase
		for d > math.Pi {
			d -= 2 * math.Pi
		}
		for d < -math.Pi {
			d += 2 * math.Pi
		}
		jumpDeg = math.Abs(d) * 180 / math.Pi
	}
	t.phase, t.have = p, true
	return jumpDeg, amp
}

// Reversed reports a reverse burst: the phase has moved at least 150°
// within the last few blocks (radios shift 180° or 240°; a 100 ms window
// spreads that over five 20 ms blocks).
func (t *ToneTracker) Reversed(jumps []float64) bool {
	var sum float64
	for _, j := range jumps {
		sum += j
	}
	return sum >= 150
}
