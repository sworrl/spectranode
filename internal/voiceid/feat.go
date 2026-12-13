// Package voiceid tells voices apart with classic signal processing and
// statistics, no neural nets: cepstral features of the voiced frames, a
// universal background model (a Gaussian mixture of "everyone we've
// heard"), per-speaker models adapted from it, likelihood-ratio scores,
// BIC for speaker changes and clustering, and the pitch, formant and
// long-term spectrum measurements shown on a speaker's page.
//
// Everything runs on 16 kHz mono audio, band-limited to the 300–3000 Hz
// that narrowband FM carries. Light enough for a Pi 4: a 3 s clip costs a
// few tens of ms of one core.
package voiceid

import (
	"math"
	"sort"

	"github.com/sworrl/spectranode/internal/dsp"
)

// Frame layout and the feature vector.
const (
	Rate     = 16000
	FrameLen = 400 // 25 ms
	Hop      = 160 // 10 ms
	NFFT     = 512
	LoHz     = 300.0
	HiHz     = 3000.0
	NMel     = 20 // triangular filters on the mel scale, 300–3000 Hz
	NCep     = 12 // c1…c12 (c0, the loudness, is left out)
	Dim      = 2 * NCep
	PreEmph  = 0.97
)

// Features is what one stretch of speech boils down to.
type Features struct {
	// Frames are the speech frames' MFCCs and deltas after cepstral mean
	// subtraction; Scale is the per-dimension standard deviation that was
	// left in (divide by it for variance normalization).
	Frames [][]float32
	Times  []float32 // seconds into the clip, one per frame
	Scale  [Dim]float32
	All    int // frames in the clip before speech selection
	Pros   Prosody
	LTAS   []float64 // long-term average spectrum, dB, LTASBins bands 300–3000 Hz, mean 0
	TiltDB float64   // LTAS slope, dB per octave
}

// Prosody are the pitch and resonance measurements.
type Prosody struct {
	F0Med    float64         `json:"f0_hz"`       // median pitch of the voiced frames
	F0IQR    float64         `json:"f0_iqr_hz"`   // its spread (interquartile range)
	F0Hist   [F0Bins]float64 `json:"f0_hist"`     // share of voiced frames per bin (F0Edges)
	Jitter   float64         `json:"jitter_pct"`  // frame-to-frame period change, %
	Shimmer  float64         `json:"shimmer_db"`  // frame-to-frame level change, dB
	Formants [3]float64      `json:"formants_hz"` // F1–F3 medians
	Voiced   float64         `json:"voiced_s"`    // seconds with a pitch
	Speech   float64         `json:"speech_s"`    // seconds kept as speech
}

// F0 histogram: log-spaced bins 60–400 Hz.
const F0Bins = 24

// F0Edges returns the F0Bins+1 bin edges in Hz.
func F0Edges() []float64 {
	e := make([]float64, F0Bins+1)
	for i := range e {
		e[i] = 60 * math.Pow(400.0/60, float64(i)/F0Bins)
	}
	return e
}

// LTASBins are the bands of the long-term spectrum.
const LTASBins = 27 // 100 Hz each, 300–3000 Hz

// mel scale
func hz2mel(f float64) float64 { return 2595 * math.Log10(1+f/700) }
func mel2hz(m float64) float64 { return 700 * (math.Pow(10, m/2595) - 1) }

// frontEnd holds the fixed tables.
type frontEnd struct {
	fft  *dsp.FFT
	win  []float64
	bank [][2]int    // first/last bin of each filter
	wts  [][]float64 // weights over those bins
	dct  [NCep][NMel]float64
	buf  []complex128
	k0   int
	k1   int
}

var fe = newFrontEnd()

func newFrontEnd() *frontEnd {
	f := &frontEnd{fft: dsp.NewFFT(NFFT), win: make([]float64, FrameLen), buf: make([]complex128, NFFT)}
	for i := range f.win { // Hamming
		f.win[i] = 0.54 - 0.46*math.Cos(2*math.Pi*float64(i)/float64(FrameLen-1))
	}
	binHz := float64(Rate) / NFFT
	f.k0, f.k1 = int(math.Ceil(LoHz/binHz)), int(HiHz/binHz)
	m0, m1 := hz2mel(LoHz), hz2mel(HiHz)
	pts := make([]float64, NMel+2)
	for i := range pts {
		pts[i] = mel2hz(m0 + (m1-m0)*float64(i)/float64(NMel+1))
	}
	for j := 0; j < NMel; j++ {
		lo, c, hi := pts[j], pts[j+1], pts[j+2]
		a, b := int(math.Ceil(lo/binHz)), int(hi/binHz)
		w := make([]float64, 0, b-a+1)
		for k := a; k <= b; k++ {
			fk := float64(k) * binHz
			v := 0.0
			if fk <= c {
				v = (fk - lo) / (c - lo)
			} else {
				v = (hi - fk) / (hi - c)
			}
			w = append(w, math.Max(0, v))
		}
		f.bank = append(f.bank, [2]int{a, b})
		f.wts = append(f.wts, w)
	}
	// orthonormal DCT-II rows 1…NCep
	for i := 0; i < NCep; i++ {
		for j := 0; j < NMel; j++ {
			f.dct[i][j] = math.Sqrt(2.0/NMel) * math.Cos(math.Pi*float64(i+1)*(float64(j)+0.5)/NMel)
		}
	}
	return f
}

// Extract computes the features of one clip (16 kHz). Speech frames are
// picked by the station's statistical VAD (dsp.SohnVAD, the likelihood
// ratio detector) and an energy floor; with fewer than minFrames of them
// the result has no Frames.
func Extract(x []float32) Features {
	var out Features
	n := (len(x) - FrameLen) / Hop
	if n <= 0 {
		return out
	}
	out.All = n
	// Band-limit and pre-emphasize: high-pass at 300 Hz first, so a CTCSS
	// tone (67–254 Hz) or the DCS bit stream doesn't become "pitch" or
	// dominate the low filters, then y[n] = x[n] − 0.97·x[n−1].
	hp := append([]float32(nil), x...)
	for _, f := range []*dsp.Biquad{dsp.NewHighPass2(LoHz, Rate), dsp.NewHighPass2(LoHz, Rate)} {
		f.Process(hp)
	}
	src := hp
	if Denoise {
		src = dsp.DefaultLogMMSE().Process(hp)
	}
	pe := make([]float64, len(src))
	for i := range src {
		prev := 0.0
		if i > 0 {
			prev = float64(src[i-1])
		}
		pe[i] = float64(src[i]) - PreEmph*prev
	}
	ceps := make([][NCep]float64, n)
	logE := make([]float64, n)
	pow := make([][]float64, n)
	for t := 0; t < n; t++ {
		for i := range fe.buf {
			fe.buf[i] = 0
		}
		for i := 0; i < FrameLen; i++ {
			fe.buf[i] = complex(pe[t*Hop+i]*fe.win[i], 0)
		}
		fe.fft.Transform(fe.buf)
		p := make([]float64, fe.k1-fe.k0+1)
		var e float64
		for k := fe.k0; k <= fe.k1; k++ {
			v := real(fe.buf[k])*real(fe.buf[k]) + imag(fe.buf[k])*imag(fe.buf[k])
			p[k-fe.k0] = v
			e += v
		}
		pow[t] = p
		logE[t] = 10 * math.Log10(e+1e-12)
		var mel [NMel]float64
		for j, b := range fe.bank {
			var s float64
			for k := b[0]; k <= b[1]; k++ {
				if k >= fe.k0 && k <= fe.k1 {
					s += fe.wts[j][k-b[0]] * pow[t][k-fe.k0]
				}
			}
			mel[j] = math.Log(s + 1e-10)
		}
		for i := 0; i < NCep; i++ {
			var s float64
			for j := 0; j < NMel; j++ {
				s += fe.dct[i][j] * mel[j]
			}
			ceps[t][i] = s
		}
	}
	// deltas: d_t = Σ_{k=1..2} k·(c_{t+k} − c_{t−k}) / (2·Σ k²)
	delta := make([][NCep]float64, n)
	for t := 0; t < n; t++ {
		for i := 0; i < NCep; i++ {
			var s float64
			for k := 1; k <= 2; k++ {
				a, b := min(n-1, t+k), max(0, t-k)
				s += float64(k) * (ceps[a][i] - ceps[b][i])
			}
			delta[t][i] = s / 10
		}
	}
	keep := speechFrames(x, hp, logE)
	if len(keep) < MinFrames {
		out.Pros = prosody(hp, keep)
		return out
	}
	// cepstral mean subtraction over the speech frames
	var mean, sq [Dim]float64
	for _, t := range keep {
		for i := 0; i < NCep; i++ {
			mean[i] += ceps[t][i]
			mean[NCep+i] += delta[t][i]
		}
	}
	for i := range mean {
		mean[i] /= float64(len(keep))
	}
	out.Frames = make([][]float32, 0, len(keep))
	for _, t := range keep {
		v := make([]float32, Dim)
		for i := 0; i < NCep; i++ {
			v[i] = float32(ceps[t][i] - mean[i])
			v[NCep+i] = float32(delta[t][i] - mean[NCep+i])
		}
		for i := range v {
			sq[i] += float64(v[i]) * float64(v[i])
		}
		out.Frames = append(out.Frames, v)
		out.Times = append(out.Times, float32(float64(t*Hop+FrameLen/2)/Rate))
	}
	for i := range sq {
		out.Scale[i] = float32(math.Sqrt(sq[i]/float64(len(keep))) + 1e-6)
	}
	out.Pros = prosody(hp, keep)
	out.LTAS, out.TiltDB = ltas(pow, keep)
	return out
}

// Denoise runs the station's log-MMSE enhancer (dsp.LogMMSE) on the
// feature path before the cepstra, so a weak, noisy transmission and a
// clean one of the same voice look more alike. The speech detector still
// sees the raw audio. Set from the measurement in the research note.
var Denoise = false

// MinFrames is the least speech (in 10 ms frames) worth modelling: 0.6 s.
const MinFrames = 60

// speechFrames picks the frames to model: the likelihood-ratio VAD
// (dsp.SohnVAD) says there's signal, the band energy is at least 3 dB over
// the clip's quiet frames, and the frame is within 200 ms of a voiced one
// (YIN finds a pitch). The VAD detects "something over the noise", not
// "voice": the voicing gate keeps a carrier's hum, a data burst or the
// squelch tail out, while the consonants next to vowels stay in.
//
// Loudness can't lead on FM: when the carrier fades or drops, the
// discriminator puts out noise far louder than the speech was (the old
// hop-scanner clips end in up to 2 s of it). That noise has no pitch, so
// the voicing gate is what keeps it out. A clip opened by squelch often
// has speech from its first frame, so the VAD (which takes its first
// quarter second as noise) is backed up by the voicing rule alone when it
// finds little.
func speechFrames(x, hp []float32, logE []float64) []int {
	n := len(logE)
	v := dsp.NewSohnVAD(Rate, Hop)
	fr := v.Process(x)
	sorted := append([]float64(nil), logE...)
	sort.Float64s(sorted)
	thr := sorted[n/10] + 3
	x8 := half(hp)
	voiced := make([]bool, n)
	for t := 0; t < n; t++ {
		if logE[t] >= thr {
			if T, ap := yin(x8, t*Hop/2); T > 0 && ap < 0.35 {
				voiced[t] = true
			}
		}
	}
	near := make([]bool, n)
	const reach = 20
	last := -1 << 30
	for t := 0; t < n; t++ { // forward: within reach after a voiced frame
		if voiced[t] {
			last = t
		}
		near[t] = t-last <= reach
	}
	last = 1 << 30
	for t := n - 1; t >= 0; t-- { // and before one
		if voiced[t] {
			last = t
		}
		near[t] = near[t] || last-t <= reach
	}
	var keep, energy []int
	for t := 0; t < n; t++ {
		if logE[t] < thr || !near[t] {
			continue
		}
		energy = append(energy, t)
		// SohnVAD frame j covers samples [j·hop, j·hop+512)
		if t < len(fr) && fr[t].LogL > dsp.SohnThreshold {
			keep = append(keep, t)
		}
	}
	if len(keep) < len(energy)/3 {
		return energy
	}
	return keep
}

// Normalize returns the frames with variance normalization applied
// (CMVN: mean already removed, now divided by the clip's own spread).
func (f Features) Normalize() [][]float32 {
	out := make([][]float32, len(f.Frames))
	for t, v := range f.Frames {
		w := make([]float32, Dim)
		for i := range v {
			w[i] = v[i] / f.Scale[i]
		}
		out[t] = w
	}
	return out
}

// ltas averages the power spectrum of the speech frames into 100 Hz
// bands (dB, mean removed) and fits the slope in dB per octave.
func ltas(pow [][]float64, keep []int) ([]float64, float64) {
	binHz := float64(Rate) / NFFT
	acc := make([]float64, LTASBins)
	cnt := make([]float64, LTASBins)
	for _, t := range keep {
		for j, p := range pow[t] {
			f := float64(fe.k0+j) * binHz
			b := int((f - LoHz) / 100)
			if b >= 0 && b < LTASBins {
				acc[b] += p
				cnt[b]++
			}
		}
	}
	out := make([]float64, LTASBins)
	var m float64
	for b := range acc {
		out[b] = 10 * math.Log10(acc[b]/math.Max(cnt[b], 1)+1e-12)
		m += out[b]
	}
	m /= LTASBins
	var sx, sy, sxx, sxy float64
	for b := range out {
		out[b] = math.Round((out[b]-m)*10) / 10
		x := math.Log2(LoHz + 100*(float64(b)+0.5))
		sx += x
		sy += out[b]
		sxx += x * x
		sxy += x * out[b]
	}
	k := float64(LTASBins)
	slope := (k*sxy - sx*sy) / (k*sxx - sx*sx)
	return out, math.Round(slope*10) / 10
}
