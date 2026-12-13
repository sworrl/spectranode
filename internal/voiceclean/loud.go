package voiceclean

// Listening comfort: loudness and a speech-aware boost.
//
// Loudness is ITU-R BS.1770-4 integrated loudness (K-weighting, 400 ms
// blocks with 75% overlap, the −70 LUFS absolute and −10 LU relative
// gates), so every cleaned clip plays at the same level (TargetLUFS).
// The K-weighting filters are the standard's analog prototypes
// (shelf +4 dB at 1682 Hz, high-pass 38 Hz) re-derived for 16 kHz.
//
// SpeechBoost raises speech, not the noise floor: a statistical VAD (Sohn
// et al. 1999, dsp/vadstat.go, with its HMM hangover so word endings are
// kept) marks speech frames; the make-up gain is computed from the speech
// frames alone and applied to them, while pauses get the same gain less
// PauseDuckDB, with 15 ms / 250 ms gain smoothing so the change is a
// gentle swell rather than gating. Then a +3 dB presence peak at 2 kHz
// (where consonants carry intelligibility; ANSI S3.5 SII band weights
// peak at 1.6–3.2 kHz), a 2:1 compressor above −26 dBFS and BS.1770
// normalisation with a −1 dBFS peak ceiling.

import (
	"math"
	"sort"

	"github.com/sworrl/spectranode/internal/dsp"
)

// TargetLUFS is the level every cleaned clip is brought to.
const TargetLUFS = -18.0

// PauseDuckDB is how much less gain the pauses get than speech.
const PauseDuckDB = 8.0

// rbj biquads (Bristow-Johnson cookbook), designed at fs.
func rbjHighShelf(f0, gainDB, q, fs float64) *dsp.Biquad {
	A := math.Pow(10, gainDB/40)
	w := 2 * math.Pi * f0 / fs
	cw, sw := math.Cos(w), math.Sin(w)
	al := sw / (2 * q)
	b0 := A * ((A + 1) + (A-1)*cw + 2*math.Sqrt(A)*al)
	b1 := -2 * A * ((A - 1) + (A+1)*cw)
	b2 := A * ((A + 1) + (A-1)*cw - 2*math.Sqrt(A)*al)
	a0 := (A + 1) - (A-1)*cw + 2*math.Sqrt(A)*al
	a1 := 2 * ((A - 1) - (A+1)*cw)
	a2 := (A + 1) - (A-1)*cw - 2*math.Sqrt(A)*al
	return dsp.NewBiquad(b0/a0, b1/a0, b2/a0, a1/a0, a2/a0)
}

func rbjHighPass(f0, q, fs float64) *dsp.Biquad {
	w := 2 * math.Pi * f0 / fs
	cw, sw := math.Cos(w), math.Sin(w)
	al := sw / (2 * q)
	a0 := 1 + al
	return dsp.NewBiquad((1+cw)/2/a0, -(1+cw)/a0, (1+cw)/2/a0, -2*cw/a0, (1-al)/a0)
}

func rbjPeak(f0, gainDB, q, fs float64) *dsp.Biquad {
	A := math.Pow(10, gainDB/40)
	w := 2 * math.Pi * f0 / fs
	cw, sw := math.Cos(w), math.Sin(w)
	al := sw / (2 * q)
	a0 := 1 + al/A
	return dsp.NewBiquad((1+al*A)/a0, -2*cw/a0, (1-al*A)/a0, -2*cw/a0, (1-al/A)/a0)
}

// LUFS is the BS.1770-4 integrated loudness of mono audio at fs (−inf when silent).
func LUFS(x []float32, fs float64) float64 {
	y := append([]float32(nil), x...)
	rbjHighShelf(1681.974450955533, 3.999843853973347, 0.7071752369554196, fs).Process(y)
	rbjHighPass(38.13547087602444, 0.5003270373238773, fs).Process(y)
	bl, hop := int(0.4*fs), int(0.1*fs)
	var z []float64
	for s := 0; s+bl <= len(y); s += hop {
		var e float64
		for _, v := range y[s : s+bl] {
			e += float64(v) * float64(v)
		}
		z = append(z, e/float64(bl))
	}
	l := func(p float64) float64 { return -0.691 + 10*math.Log10(p+1e-30) }
	gated := func(th float64) (float64, int) {
		var s float64
		n := 0
		for _, p := range z {
			if l(p) > th {
				s += p
				n++
			}
		}
		if n == 0 {
			return 0, 0
		}
		return s / float64(n), n
	}
	p, n := gated(-70)
	if n == 0 {
		return math.Inf(-1)
	}
	p, n = gated(l(p) - 10)
	if n == 0 {
		return math.Inf(-1)
	}
	return l(p)
}

// NormalizeLUFS scales y to target LUFS, peaks held under −1 dBFS by a
// soft limiter rather than by turning the whole clip down.
func NormalizeLUFS(y []float32, fs, target float64) []float32 {
	cur := LUFS(y, fs)
	if math.IsInf(cur, -1) {
		return y
	}
	g := float32(math.Pow(10, (target-cur)/20))
	out := make([]float32, len(y))
	const ceil = 0.891 // −1 dBFS
	for i, v := range y {
		s := float64(v * g)
		if a := math.Abs(s); a > 0.7 {
			s = math.Copysign(0.7+(ceil-0.7)*math.Tanh((a-0.7)/(ceil-0.7)), s)
		}
		out[i] = float32(s)
	}
	return out
}

// SpeechBoost is the speech-aware listening boost (see the top). y is
// declicked (and usually noise-suppressed) audio; vadSrc is what the VAD
// listens to (the declicked audio before suppression is steadier).
func SpeechBoost(y, vadSrc []float32, fs float64) []float32 {
	hop := int(0.02 * fs)
	v := dsp.NewSohnVAD(fs, hop)
	fr := v.Process(vadSrc)
	// the VAD's frames lag by its 512-sample window: speech[i] for samples i*hop…
	lag := 512 / hop
	nf := (len(y) + hop - 1) / hop
	speech := make([]bool, nf)
	for i, f := range fr {
		if j := i + lag - lag/2; j >= 0 && j < nf {
			speech[j] = f.LogL > dsp.SohnThreshold
		}
	}
	// speech level from speech frames only (their median RMS)
	var lv []float64
	for i := 0; i < nf; i++ {
		if !speech[i] {
			continue
		}
		var e float64
		s, end := i*hop, min(len(y), (i+1)*hop)
		for _, x := range y[s:end] {
			e += float64(x) * float64(x)
		}
		lv = append(lv, math.Sqrt(e/float64(max(1, end-s))))
	}
	gs := 1.0
	if len(lv) > 0 {
		sort.Float64s(lv)
		gs = math.Pow(10, -20.0/20) / math.Max(lv[len(lv)/2], 1e-5)
	}
	gp := gs * math.Pow(10, -PauseDuckDB/20)
	att, rel := math.Exp(-1/(0.015*fs)), math.Exp(-1/(0.25*fs))
	out := make([]float32, len(y))
	g := gp
	for i, x := range y {
		tgt := gp
		if speech[min(nf-1, i/hop)] {
			tgt = gs
		}
		if tgt > g {
			g = att*g + (1-att)*tgt
		} else {
			g = rel*g + (1-rel)*tgt
		}
		out[i] = float32(float64(x) * g)
	}
	rbjPeak(2_000, 3, 1, fs).Process(out)
	out = compress2(out, fs)
	return NormalizeLUFS(out, fs, TargetLUFS)
}

// compress2 is a 2:1 compressor above −26 dBFS (RMS detector, 5 ms attack,
// 120 ms release), gain-smoothed.
func compress2(y []float32, fs float64) []float32 {
	att, rel := math.Exp(-1/(0.005*fs)), math.Exp(-1/(0.12*fs))
	th := math.Pow(10, -26.0/20)
	var env float64
	out := make([]float32, len(y))
	for i, v := range y {
		p := float64(v) * float64(v)
		if p > env {
			env = att*env + (1-att)*p
		} else {
			env = rel*env + (1-rel)*p
		}
		r := math.Sqrt(env)
		g := 1.0
		if r > th {
			g = math.Pow(r/th, -0.5) // 2:1
		}
		out[i] = float32(float64(v) * g)
	}
	return out
}

// PauseContrast is speech level over pause level (dB), with the VAD on vadSrc:
// how far the listening version lifts the words out of the hiss.
func PauseContrast(y, vadSrc []float32, fs float64) float64 {
	hop := int(0.02 * fs)
	fr := dsp.NewSohnVAD(fs, hop).Process(vadSrc)
	lag := 512/hop - (512/hop)/2
	var es, ep float64
	var ns, np int
	for i, f := range fr {
		j := i + lag
		s, end := j*hop, min(len(y), (j+1)*hop)
		if s >= end {
			continue
		}
		var e float64
		for _, x := range y[s:end] {
			e += float64(x) * float64(x)
		}
		if f.LogL > dsp.SohnThreshold {
			es += e
			ns += end - s
		} else if f.LogL < dsp.SohnThreshold-1 { // clearly not speech (the HMM idles near log 2 ≈ 0.7)
			ep += e
			np += end - s
		}
	}
	if ns == 0 || np == 0 {
		return math.NaN()
	}
	return 10 * math.Log10((es/float64(ns))/(ep/float64(np)+1e-20))
}
