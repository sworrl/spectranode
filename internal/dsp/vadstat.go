package dsp

// Statistical voice activity detectors, as candidates to stand beside (or
// replace) the voiced/flatness rule in vad.go. Benchmarked on the
// station's clips in vadbench_test.go; see docs/research/signal-math.md
// for the numbers and the integration note.
//
// Sohn, Kim & Sung 1999 ("A statistical model-based voice activity
// detector", IEEE Signal Processing Letters 6(1), doi:10.1109/97.736233):
// each STFT bin is complex Gaussian with variance λ_N (noise) or λ_N + λ_S
// (noise plus speech), so the per-bin likelihood ratio is
//
//	Λ_k = 1/(1+ξ_k) · exp(γ_k·ξ_k/(1+ξ_k)),  γ_k = |X_k|²/λ_N,k
//
// with the a-priori SNR ξ_k from the decision-directed rule, and the frame
// statistic is the geometric mean over bins. A two-state HMM supplies the
// hangover that keeps a word from being chopped at its weak consonants:
//
//	L_t = (a01 + a11·L_{t−1}) / (a00 + a10·L_{t−1}) · Λ_t,   speech if L_t > η.
//
// Ramírez, Segura, Benítez, de la Torre & Rubio 2004 ("Efficient voice
// activity detection algorithms using long-term speech information",
// Speech Communication 42(3–4), doi:10.1016/j.specom.2003.10.002): the
// long-term spectral envelope LTSE_N(k,l) = max_{|j|≤N} |X(k, l+j)| over
// ±N frames, and the divergence from the noise spectrum
//
//	LTSD(l) = 10·log10( (1/K)·Σ_k LTSE²(k,l) / N²(k) ).
//
// It looks N frames ahead, which costs N·hop of latency (120 ms at N = 6),
// inside the 400 ms the lock already holds back.
//
// Both need the noise spectrum. NoiseTracker is causal minimum statistics
// (Martin 2001, doi:10.1109/89.928915), simplified: a smoothed periodogram
// whose minimum over the last 2 s, times a bias factor, is the noise.
// α = 0.7, so the smoothed periodogram falls to 0.5% of a word's level
// within a 300 ms pause (at 0.85 it was still 9%, and the "noise" rode on
// the speech). Over 2 s (8 × 0.25 s) its minimum on pure noise measured
// 0.346 of the mean, hence the bias 2.9.
//
// The HMM's steady state with no evidence is L = 2 (stationary speech odds
// a01/a10 for these transition probabilities), so the decision threshold
// has to sit well above 1: SohnThreshold.

import "math"

// NoiseTracker follows the noise PSD per bin by minimum statistics.
type NoiseTracker struct {
	alpha float64
	bias  float64
	sub   int // frames per sub-window
	nsub  int
	p     []float64   // smoothed periodogram
	cur   []float64   // minimum within the current sub-window
	hist  [][]float64 // minima of the last nsub sub-windows
	count int
}

// NewNoiseTracker for nb bins, minimum over nsub×sub frames.
func NewNoiseTracker(nb, sub, nsub int) *NoiseTracker {
	return &NoiseTracker{alpha: 0.7, bias: 2.9, sub: sub, nsub: nsub, p: make([]float64, nb), cur: make([]float64, nb)}
}

// Update takes one frame's |X|² and returns the noise estimate.
func (t *NoiseTracker) Update(pw []float64) []float64 {
	// The first sub-window has no minimum yet: the plain running mean is
	// the estimate (and the starting point of the smoothing), as if the
	// first quarter second were noise.
	if t.count < t.sub {
		n := float64(t.count)
		out := make([]float64, len(pw))
		for k, v := range pw {
			t.p[k] = (t.p[k]*n + v) / (n + 1)
			t.cur[k] = t.p[k]
			out[k] = t.p[k]
		}
		t.count++
		return out
	}
	for k, v := range pw {
		t.p[k] = t.alpha*t.p[k] + (1-t.alpha)*v
		if t.p[k] < t.cur[k] {
			t.cur[k] = t.p[k]
		}
	}
	t.count++
	if t.count%t.sub == 0 {
		t.hist = append(t.hist, append([]float64(nil), t.cur...))
		if len(t.hist) > t.nsub {
			t.hist = t.hist[1:]
		}
		copy(t.cur, t.p)
	}
	out := make([]float64, len(pw))
	for k := range out {
		m := t.cur[k]
		for _, h := range t.hist {
			m = math.Min(m, h[k])
		}
		out[k] = m * t.bias
	}
	return out
}

// stft is a frame-by-frame |X|² helper: 512-point FFT of the last 512
// samples, a new frame every hop samples.
type stft struct {
	n, hop int
	buf    []float32
	fft    *FFT
	win    []float64
	work   []complex128
	k0, k1 int
}

func newSTFT(fs float64, hop int) *stft {
	n := 512
	s := &stft{n: n, hop: hop, fft: NewFFT(n), work: make([]complex128, n), win: make([]float64, n)}
	for i := range s.win {
		s.win[i] = 0.5 - 0.5*math.Cos(2*math.Pi*float64(i)/float64(n))
	}
	s.k0, s.k1 = int(300/fs*float64(n)), int(3400/fs*float64(n))
	return s
}

// frames appends audio and calls f with each new frame's power spectrum
// (300–3400 Hz bins only) and the complex bins.
func (s *stft) frames(x []float32, f func(pw []float64)) {
	s.buf = append(s.buf, x...)
	for len(s.buf) >= s.n {
		for i := 0; i < s.n; i++ {
			s.work[i] = complex(float64(s.buf[i])*s.win[i], 0)
		}
		s.fft.Transform(s.work)
		pw := make([]float64, s.k1-s.k0+1)
		for k := s.k0; k <= s.k1; k++ {
			c := s.work[k]
			pw[k-s.k0] = real(c)*real(c) + imag(c)*imag(c) + 1e-20
		}
		f(pw)
		s.buf = s.buf[s.hop:]
	}
}

// SohnVAD is the likelihood-ratio detector with HMM hangover.
type SohnVAD struct {
	st       *stft
	nt       *NoiseTracker
	prevA2   []float64 // previous frame's speech amplitude² estimate
	logL     float64   // HMM state, log L_t
	A01, A10 float64   // transition probabilities non-speech→speech, speech→non-speech
	DD       float64
}

// NewSohnVAD for audio at fs, deciding every hop samples (320 = 20 ms at 16 kHz).
func NewSohnVAD(fs float64, hop int) *SohnVAD {
	s := newSTFT(fs, hop)
	nb := s.k1 - s.k0 + 1
	per := int(0.25 * fs / float64(hop)) // 0.25 s sub-windows, 8 of them: 2 s
	return &SohnVAD{st: s, nt: NewNoiseTracker(nb, max(per, 1), 8), A01: 0.2, A10: 0.1, DD: 0.98}
}

// SohnThreshold is the default decision: log L_t above this is speech.
// Set on the station's clips (vadbench_test.go).
const SohnThreshold = 1.5

// SohnFrame is one decision.
type SohnFrame struct {
	LogLR float64 // mean per-bin log likelihood ratio, this frame
	LogL  float64 // log of the HMM-smoothed ratio
}

// Process feeds audio and returns a decision per completed frame.
func (v *SohnVAD) Process(x []float32) []SohnFrame {
	var out []SohnFrame
	v.st.frames(x, func(pw []float64) {
		noise := v.nt.Update(pw)
		if v.prevA2 == nil {
			v.prevA2 = make([]float64, len(pw))
		}
		var sum float64
		for k, p := range pw {
			g := p / noise[k]
			xi := v.DD*v.prevA2[k]/noise[k] + (1-v.DD)*math.Max(g-1, 0)
			xi = math.Max(xi, 1e-3)
			sum += g*xi/(1+xi) - math.Log1p(xi)
			wg := xi / (1 + xi) // Wiener gain for the next frame's ξ
			v.prevA2[k] = wg * wg * p
		}
		lr := sum / float64(len(pw))
		// HMM: L_t = (a01 + a11 L)/(a00 + a10 L) · Λ_t, in logs
		L := math.Exp(math.Min(v.logL, 50))
		a00, a11 := 1-v.A01, 1-v.A10
		v.logL = math.Log((v.A01+a11*L)/(a00+v.A10*L)) + lr
		v.logL = math.Max(-1e3, math.Min(1e3, v.logL)) // numerical guard only: at large L the step is log(a11/a10) + log Λ
		out = append(out, SohnFrame{LogLR: lr, LogL: v.logL})
	})
	return out
}

// LTSD returns the long-term spectral divergence (dB) of each frame of a
// whole clip: frames of 512 every hop, envelope over ±n frames, noise from
// the same minimum-statistics tracker.
func LTSD(x []float32, fs float64, hop, n int) []float64 {
	s := newSTFT(fs, hop)
	nb := s.k1 - s.k0 + 1
	per := int(0.25 * fs / float64(hop))
	nt := NewNoiseTracker(nb, max(per, 1), 8)
	var pws, noise [][]float64
	s.frames(x, func(pw []float64) {
		pws = append(pws, pw)
		noise = append(noise, nt.Update(pw))
	})
	out := make([]float64, len(pws))
	for l := range pws {
		var sum float64
		for k := 0; k < nb; k++ {
			m := 0.0
			for j := max(0, l-n); j <= min(len(pws)-1, l+n); j++ {
				m = math.Max(m, pws[j][k])
			}
			sum += m / noise[l][k]
		}
		out[l] = 10 * math.Log10(sum/float64(nb))
	}
	return out
}
