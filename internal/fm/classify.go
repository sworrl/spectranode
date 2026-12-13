package fm

// A cheap music/speech classifier, so whisper is only asked about talk.
//
// Per 20 ms frame of 16 kHz audio: RMS energy, zero-crossing rate and
// spectral flux (a 512-point FFT). Over a 2 s window those give the
// features that separate the two classically (Scheirer & Slaney 1997;
// Lu, Zhang & Jiang 2002):
//
//   - low-energy ratio: the share of frames well under the window's mean
//     energy. Speech stops between syllables and words; music rarely does.
//   - high-ZCR ratio: frames whose crossing rate is far above the mean.
//     Fricatives (s, sh, f) make speech jump; sustained music does not.
//   - flux variation: speech changes spectrum syllable by syllable, a few
//     times a second; music changes less or more regularly.
//   - 4 Hz modulation: the syllable rate shows up in the energy envelope.
//
// The weights were set on real broadcast audio received at the station
// (talk, music, ads, station IDs; see docs/research/fm-from-hione.md) and
// are a ranking with a threshold, not a trained model. Broadcast audio is
// heavily compressed, which flattens the low-energy ratio, so it carries
// less weight than in the papers.

import (
	"math"

	"github.com/sworrl/spectranode/internal/dsp"
)

const (
	clsRate   = MonoRate
	clsFrame  = 320 // 20 ms
	clsWindow = 100 // frames: 2 s
	clsFFT    = 512
)

// Class is one verdict.
type Class struct {
	Class     string  `json:"class"`      // music, speech, mixed, silence
	MusicProb float64 `json:"music_prob"` // 0..1, smoothed
	LER       float64 `json:"ler"`        // low-energy ratio
	HZCRR     float64 `json:"hzcrr"`      // high-ZCR ratio
	FluxCV    float64 `json:"flux_cv"`    // flux std/mean
	Mod4Hz    float64 `json:"mod4hz"`     // share of envelope modulation energy at 2.5–6 Hz
	RMSdB     float64 `json:"rms_db"`
}

// Classifier consumes MonoRate audio.
type Classifier struct {
	buf    []float32
	fft    *dsp.FFT
	win    []float64
	spec   []complex128
	prev   []float64
	rms    []float64
	zcr    []float64
	flux   []float64
	last   Class
	prob   float64
	ready  bool
	frames int // frames ever seen: a verdict every 50 (one second)
}

// NewClassifier makes one.
func NewClassifier() *Classifier {
	return &Classifier{fft: dsp.NewFFT(clsFFT), win: dsp.MakeWindow(dsp.Hann, clsFFT),
		spec: make([]complex128, clsFFT), prev: make([]float64, clsFFT/2), prob: 0.5}
}

// Reset forgets the window (a retune).
func (c *Classifier) Reset() { *c = *NewClassifier() }

// Last is the latest verdict (Class "" until the first full window).
func (c *Classifier) Last() Class { return c.last }

// Add feeds audio. It returns true when a new verdict was made (every
// second, over the last two).
func (c *Classifier) Add(x []float32) bool {
	c.buf = append(c.buf, x...)
	made := false
	for len(c.buf) >= clsFrame {
		c.frame(c.buf[:clsFrame])
		c.buf = c.buf[clsFrame:]
		c.frames++
		if len(c.rms) >= clsWindow && c.frames%(clsWindow/2) == 0 {
			c.decide()
			made = true
		}
		if len(c.rms) > clsWindow {
			c.rms, c.zcr, c.flux = c.rms[1:], c.zcr[1:], c.flux[1:]
		}
	}
	if len(c.buf) == 0 {
		c.buf = c.buf[:0:0]
	}
	return made
}

func (c *Classifier) frame(f []float32) {
	var e float64
	z := 0
	for i, v := range f {
		e += float64(v) * float64(v)
		if i > 0 && (v >= 0) != (f[i-1] >= 0) {
			z++
		}
	}
	c.rms = append(c.rms, math.Sqrt(e/float64(len(f))))
	c.zcr = append(c.zcr, float64(z)/float64(len(f)))
	// Spectral flux on a 512-point window centred on the frame.
	for i := range c.spec {
		v := 0.0
		if j := i - (clsFFT-clsFrame)/2; j >= 0 && j < len(f) {
			v = float64(f[j])
		}
		c.spec[i] = complex(v*c.win[i], 0)
	}
	c.fft.Transform(c.spec)
	var fl, tot float64
	for k := 1; k < clsFFT/2; k++ {
		m := math.Log1p(1000 * math.Hypot(real(c.spec[k]), imag(c.spec[k])))
		d := m - c.prev[k]
		if d > 0 {
			fl += d
		}
		tot += m
		c.prev[k] = m
	}
	if tot > 0 {
		fl /= tot
	}
	c.flux = append(c.flux, fl)
}

func meanStd(x []float64) (float64, float64) {
	var s, sq float64
	for _, v := range x {
		s += v
		sq += v * v
	}
	n := float64(len(x))
	m := s / n
	return m, math.Sqrt(math.Max(0, sq/n-m*m))
}

func (c *Classifier) decide() {
	rms := c.rms[len(c.rms)-clsWindow:]
	zcr := c.zcr[len(c.zcr)-clsWindow:]
	flux := c.flux[len(c.flux)-clsWindow:]
	mr, _ := meanStd(rms)
	mz, _ := meanStd(zcr)
	mf, sf := meanStd(flux)
	k := Class{RMSdB: math.Round(20*math.Log10(mr+1e-9)*10) / 10}
	low, high := 0, 0
	for i := range rms {
		if rms[i] < 0.5*mr {
			low++
		}
		if zcr[i] > 1.5*mz {
			high++
		}
	}
	k.LER = float64(low) / clsWindow
	k.HZCRR = float64(high) / clsWindow
	if mf > 0 {
		k.FluxCV = sf / mf
	}
	k.Mod4Hz = mod4(rms)
	if k.RMSdB < -50 {
		k.Class = "silence"
		k.MusicProb = math.Round(c.prob*100) / 100
		c.last = k
		return
	}
	// Positive leans speech.
	s := 4.0*(k.LER-0.15) + 5.0*(k.HZCRR-0.08) + 1.5*(k.FluxCV-0.9) + 3.0*(k.Mod4Hz-0.30)
	p := 1 / (1 + math.Exp(3*s)) // music probability for this window
	c.prob = c.prob*0.5 + p*0.5
	k.MusicProb = math.Round(c.prob*100) / 100
	switch {
	case c.prob > 0.65:
		k.Class = "music"
	case c.prob < 0.35:
		k.Class = "speech"
	default:
		k.Class = "mixed"
	}
	for _, f := range []*float64{&k.LER, &k.HZCRR, &k.FluxCV, &k.Mod4Hz} {
		*f = math.Round(*f*1000) / 1000
	}
	c.last = k
	c.ready = true
}

// mod4 is the share of the energy envelope's modulation (50 frames a
// second) between 2.5 and 6 Hz: the syllable rate.
func mod4(rms []float64) float64 {
	n := len(rms)
	m, _ := meanStd(rms)
	var in, all float64
	for f := 1.0; f <= 12; f += 0.5 {
		var re, im float64
		for i, v := range rms {
			a := 2 * math.Pi * f * float64(i) / 50
			re += (v - m) * math.Cos(a)
			im += (v - m) * math.Sin(a)
		}
		p := (re*re + im*im) / float64(n)
		all += p
		if f >= 2.5 && f <= 6 {
			in += p
		}
	}
	if all == 0 {
		return 0
	}
	return in / all
}
