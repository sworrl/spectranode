package voiceclean

import (
	"math"

	"github.com/sworrl/spectranode/internal/dsp"
)

// Options select the steps. The zero value does nothing.
type Options struct {
	Clicks   bool    // template click subtraction (audio) or ClicksIQ (IQ path)
	DeemphUS float64 // one-pole de-emphasis, µs (0 = none)
	OMLSA    bool
	GminDB   float64 // OM-LSA floor (0 = default −15 dB)
	Band     bool    // 300–3000 Hz, 4th-order each side
	Boost    bool    // AGC and compression for listening
}

// Listen is the listening chain: clicks out, OM-LSA with a −12 dB floor
// (a little steady hiss left rather than warble; STOI was the same at
// −10, −15 and −20 dB), 750 µs de-emphasis, 300–3000 Hz.
func Listen() Options {
	return Options{Clicks: true, DeemphUS: 750, OMLSA: true, GminDB: -12, Band: true}
}

// Report is what a run did.
type Report struct {
	Clicks       int       `json:"clicks"`
	ClicksPerSec float64   `json:"clicks_per_s"`
	ClickEnergy  float64   `json:"click_energy_pct"` // share of the clip's energy that was clicks
	SpeechFrames float64   `json:"speech_frames_pct"`
	Steps        []string  `json:"steps"`
	Declicked    []float32 `json:"-"` // the audio after the clicks, before the rest
}

// Clean runs the audio-only chain on a voice-watch clip (16 kHz).
func Clean(x []float32, fs float64, o Options) ([]float32, Report) {
	var r Report
	y := append([]float32(nil), x...)
	if o.Clicks {
		var cl []dsp.Click
		y, cl = dsp.RemoveClicks(y, StationClickTemplate(), dsp.DefaultClickOpts())
		r.Clicks = len(cl)
		r.ClicksPerSec = round1(float64(len(cl)) / (float64(len(x)) / fs))
		ex, ey := energy(x), energy(y)
		if ex > 0 {
			r.ClickEnergy = round1(100 * math.Max(0, 1-ey/ex))
		}
		r.Steps = append(r.Steps, "clicks")
	}
	r.Declicked = y
	y, r2 := Post(y, fs, o)
	r.SpeechFrames, r.Steps = r2.SpeechFrames, append(r.Steps, r2.Steps...)
	return y, r
}

// Post is everything after the clicks.
func Post(y []float32, fs float64, o Options) ([]float32, Report) {
	var r Report
	y = append([]float32(nil), y...)
	if o.OMLSA {
		p := dsp.DefaultOMLSA(fs)
		if o.GminDB != 0 {
			p.GminDB = o.GminDB
		}
		var st dsp.OMLSAStats
		y, st = p.Process(y)
		n := 0
		for _, v := range st.SpeechProb {
			if v > 0.5 {
				n++
			}
		}
		if len(st.SpeechProb) > 0 {
			r.SpeechFrames = round1(100 * float64(n) / float64(len(st.SpeechProb)))
		}
		r.Steps = append(r.Steps, "omlsa")
	}
	if o.DeemphUS > 0 {
		// gain-corrected so 1 kHz keeps its level
		d := dsp.NewDeemphasis(o.DeemphUS*1e-6, fs)
		d.Process(y)
		w := 2 * math.Pi * 1000 * o.DeemphUS * 1e-6
		g := float32(math.Sqrt(1 + w*w))
		for i := range y {
			y[i] *= g
		}
		r.Steps = append(r.Steps, "deemph")
	}
	if o.Band {
		for _, b := range []*dsp.Biquad{dsp.NewHighPass2(300, fs), dsp.NewHighPass2(300, fs), dsp.NewLowPass2(3000, fs), dsp.NewLowPass2(3000, fs)} {
			b.Process(y)
		}
		r.Steps = append(r.Steps, "band")
	}
	if o.Boost {
		y = Compress(y, fs)
		r.Steps = append(r.Steps, "boost")
	} else {
		y = Normalize(y, fs, -20)
	}
	return y, r
}

// Normalize sets the level of the loudest-third frames to dBFS RMS,
// peaks held under −1 dBFS.
func Normalize(y []float32, fs float64, dbfs float64) []float32 {
	fl := int(0.02 * fs)
	var es []float64
	for s := 0; s+fl <= len(y); s += fl {
		es = append(es, energy(y[s:s+fl])/float64(fl))
	}
	if len(es) == 0 {
		return y
	}
	c := append([]float64(nil), es...)
	sortF(c)
	ref := c[len(c)*2/3]
	if ref <= 0 {
		return y
	}
	g := math.Pow(10, dbfs/20) / math.Sqrt(ref)
	var pk float64
	for _, v := range y {
		pk = math.Max(pk, math.Abs(float64(v)))
	}
	if pk*g > 0.89 {
		g = 0.89 / pk
	}
	out := make([]float32, len(y))
	for i, v := range y {
		out[i] = float32(float64(v) * g)
	}
	return out
}

// Compress is a gentle listening AGC: a slow level follower (10 ms
// attack, 400 ms release) bringing speech to −18 dBFS, gain limited to
// +24 dB so pauses don't pump the noise up, a 3:1 soft knee above −24 dBFS
// and a peak limiter at −1 dBFS.
func Compress(y []float32, fs float64) []float32 {
	y = Normalize(y, fs, -24)
	att, rel := math.Exp(-1/(0.010*fs)), math.Exp(-1/(0.400*fs))
	target := math.Pow(10, -18.0/20)
	var env float64
	out := make([]float32, len(y))
	gs := 1.0
	for i, v := range y {
		a := math.Abs(float64(v))
		if a > env {
			env = att*env + (1-att)*a
		} else {
			env = rel*env + (1-rel)*a
		}
		lvl := math.Max(env*1.41, 1e-6) // ≈ RMS of a sine from its mean |x|… close enough for speech
		g := target / lvl
		g = math.Min(g, math.Pow(10, 24.0/20))
		// soft knee 3:1 above −24 dBFS
		in := 20 * math.Log10(lvl*g)
		if in > -24 {
			over := in + 24
			g *= math.Pow(10, -(over*(1-1.0/3))/20)
		}
		gs = 0.999*gs + 0.001*g // smooth the gain itself (no zipper)
		s := float64(v) * gs
		if math.Abs(s) > 0.89 {
			s = math.Copysign(0.89+0.1*math.Tanh((math.Abs(s)-0.89)/0.1), s)
		}
		out[i] = float32(s)
	}
	return out
}

func energy(x []float32) float64 {
	var e float64
	for _, v := range x {
		e += float64(v) * float64(v)
	}
	return e
}

func round1(v float64) float64 { return math.Round(v*10) / 10 }

func sortF(x []float64) {
	for i := 1; i < len(x); i++ { // insertion sort is fine for a few thousand frames
		v := x[i]
		j := i - 1
		for j >= 0 && x[j] > v {
			x[j+1] = x[j]
			j--
		}
		x[j+1] = v
	}
}
