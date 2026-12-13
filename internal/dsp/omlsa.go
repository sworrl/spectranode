package dsp

// OM-LSA speech enhancement with IMCRA noise tracking (offline, a clip at
// a time, but causal frame by frame, so it could run live).
//
// Gain (Cohen & Berdugo 2001, "Speech enhancement for non-stationary noise
// environments", Signal Processing 81(11), doi:10.1016/S0165-1684(01)00128-1;
// Cohen 2002, "Optimal speech enhancement under signal presence uncertainty
// using log-spectral amplitude estimator", IEEE SPL 9(4),
// doi:10.1109/97.1001645): the log-spectral amplitude gain of Ephraim &
// Malah 1985 under speech presence, Gmin under absence, mixed by the
// speech presence probability p:
//
//	G = G_H1^p · Gmin^(1−p),  G_H1 = ξ/(1+ξ)·exp(½E1(v)),  v = γξ/(1+ξ)
//	p = [1 + q/(1−q)·(1+ξ)·exp(−v)]^−1
//
// with ξ by the decision-directed rule and the a-priori absence q from the
// local, global and frame averages of ξ (Cohen & Berdugo 2001 §3).
//
// Noise (Cohen 2003, "Noise spectrum estimation in adverse environments:
// improved minima controlled recursive averaging", IEEE TSAP 11(5),
// doi:10.1109/TSA.2003.811544): two rounds of smoothing and minimum
// tracking; the first finds the bins that are surely noise, the second
// smooths over only those, and the minimum of that gives an a-priori
// speech absence probability, so the noise estimate is updated quickly in
// noise and frozen under speech:
//
//	α̃_d = α_d + (1−α_d)·p,   λ̄(l+1) = α̃_d·λ̄(l) + (1−α̃_d)·|Y|²,   λ = β·λ̄
//
// Musical noise: a decision-directed a near 0.98 and a gain floor no
// lower than −15 dB keep the residual noise a smooth hiss rather than
// warbling tones (Cappé 1994, "Elimination of the musical noise
// phenomenon with the Ephraim and Malah noise suppressor", IEEE TSAP 2(2),
// doi:10.1109/89.279283).

import "math"

// OMLSA parameters.
type OMLSA struct {
	N, Hop    int     // frame and hop (512 / 128 at 16 kHz)
	Alpha     float64 // decision-directed weight
	GminDB    float64 // gain under speech absence
	XiMinDB   float64
	Fs        float64
	LoHz      float64 // bins below and above are only attenuated by Gmin
	HiHz      float64
	SPPWeight float64 // 1 = full OM-LSA; lower leans toward plain LSA
}

// DefaultOMLSA is tuned for listening to weak NFM: −15 dB floor, a = 0.98.
func DefaultOMLSA(fs float64) OMLSA {
	return OMLSA{N: 512, Hop: 128, Alpha: 0.98, GminDB: -15, XiMinDB: -18, Fs: fs, LoHz: 250, HiHz: 3600, SPPWeight: 1}
}

// OMLSAStats describe a run.
type OMLSAStats struct {
	SpeechProb []float64 // mean speech presence probability per frame, 300–3400 Hz
	NoisePSD   []float64 // final noise estimate per bin
	FrameHz    float64
}

// imcra is the noise tracker's state.
type imcra struct {
	nb                 int
	alphaS, alphaD     float64
	beta, bmin         float64
	gamma0, gamma1     float64
	zeta0              float64
	U, V               int
	S, St              []float64 // smoothed spectra, rounds 1 and 2
	Smin, Stmin        []float64
	SminSw, StminSw    []float64
	histS, histSt      [][]float64
	lambdaBar, lambdaD []float64
	j, l               int
}

func newIMCRA(nb int) *imcra {
	return &imcra{nb: nb, alphaS: 0.9, alphaD: 0.85, beta: 1.47, bmin: 1.66, gamma0: 4.6, gamma1: 3, zeta0: 1.67, U: 8, V: 15,
		S: make([]float64, nb), St: make([]float64, nb), Smin: make([]float64, nb), Stmin: make([]float64, nb),
		SminSw: make([]float64, nb), StminSw: make([]float64, nb), lambdaBar: make([]float64, nb), lambdaD: make([]float64, nb)}
}

// freqSmooth is the 3-bin Hann smoothing of IMCRA (b = [.25 .5 .25]).
func freqSmooth(x []float64, out []float64) {
	n := len(x)
	for k := 0; k < n; k++ {
		a, c := x[max(0, k-1)], x[min(n-1, k+1)]
		out[k] = 0.25*a + 0.5*x[k] + 0.25*c
	}
}

// update takes |Y|² and the gain stage's speech probability of the last
// frame and returns the noise estimate for this frame.
func (m *imcra) update(Y2 []float64, gamma, xi []float64) []float64 {
	nb := m.nb
	Sf := make([]float64, nb)
	freqSmooth(Y2, Sf)
	if m.l == 0 {
		copy(m.S, Sf)
		copy(m.St, Sf)
		copy(m.Smin, Sf)
		copy(m.SminSw, Sf)
		copy(m.Stmin, Sf)
		copy(m.StminSw, Sf)
		copy(m.lambdaBar, Y2)
		for k := range m.lambdaD {
			m.lambdaD[k] = m.beta * Y2[k]
		}
		m.l++
		return m.lambdaD
	}
	for k := 0; k < nb; k++ {
		m.S[k] = m.alphaS*m.S[k] + (1-m.alphaS)*Sf[k]
		m.Smin[k] = math.Min(m.Smin[k], m.S[k])
		m.SminSw[k] = math.Min(m.SminSw[k], m.S[k])
	}
	// rough speech absence indicator
	I := make([]float64, nb)
	for k := 0; k < nb; k++ {
		gmin := Y2[k] / (m.bmin * m.Smin[k])
		zeta := m.S[k] / (m.bmin * m.Smin[k])
		if gmin < m.gamma0 && zeta < m.zeta0 {
			I[k] = 1
		}
	}
	// second smoothing over the noise-only bins
	for k := 0; k < nb; k++ {
		var num, den float64
		for j, w := range []float64{0.25, 0.5, 0.25} {
			kk := k + j - 1
			if kk < 0 || kk >= nb {
				continue
			}
			num += w * I[kk] * Y2[kk]
			den += w * I[kk]
		}
		Sft := m.St[k]
		if den > 0 {
			Sft = num / den
		}
		m.St[k] = m.alphaS*m.St[k] + (1-m.alphaS)*Sft
		m.Stmin[k] = math.Min(m.Stmin[k], m.St[k])
		m.StminSw[k] = math.Min(m.StminSw[k], m.St[k])
	}
	// a-priori speech absence probability and the conditional presence
	for k := 0; k < nb; k++ {
		gt := Y2[k] / (m.bmin * m.Stmin[k])
		zt := m.S[k] / (m.bmin * m.Stmin[k])
		var q float64
		switch {
		case gt <= 1 && zt < m.zeta0:
			q = 1
		case gt > 1 && gt < m.gamma1 && zt < m.zeta0:
			q = (m.gamma1 - gt) / (m.gamma1 - 1)
		}
		p := 1.0
		if q > 0 {
			v := gamma[k] * xi[k] / (1 + xi[k])
			if q >= 1 {
				p = 0
			} else {
				p = 1 / (1 + q/(1-q)*(1+xi[k])*math.Exp(-math.Min(v, 50)))
			}
		}
		ad := m.alphaD + (1-m.alphaD)*p
		m.lambdaBar[k] = ad*m.lambdaBar[k] + (1-ad)*Y2[k]
		m.lambdaD[k] = m.beta * m.lambdaBar[k]
	}
	// minimum sub-windows
	m.j++
	if m.j >= m.V {
		m.j = 0
		m.histS = append(m.histS, append([]float64(nil), m.SminSw...))
		m.histSt = append(m.histSt, append([]float64(nil), m.StminSw...))
		if len(m.histS) > m.U {
			m.histS, m.histSt = m.histS[1:], m.histSt[1:]
		}
		for k := 0; k < nb; k++ {
			a, b := m.S[k], m.St[k]
			for u := range m.histS {
				a = math.Min(a, m.histS[u][k])
				b = math.Min(b, m.histSt[u][k])
			}
			m.Smin[k], m.Stmin[k] = a, b
		}
		copy(m.SminSw, m.S)
		copy(m.StminSw, m.St)
	}
	m.l++
	return m.lambdaD
}

// Process enhances x (whole clip) and returns it with per-frame stats.
func (o OMLSA) Process(x []float32) ([]float32, OMLSAStats) {
	n, hop := o.N, o.Hop
	st := OMLSAStats{FrameHz: o.Fs / float64(hop)}
	if len(x) < 2*n {
		return append([]float32(nil), x...), st
	}
	nb := n/2 + 1
	// sqrt-Hann analysis and synthesis at 75% overlap: Σ w² = 1.5
	win := make([]float64, n)
	for i := range win {
		win[i] = math.Sqrt(0.5 - 0.5*math.Cos(2*math.Pi*float64(i)/float64(n)))
	}
	norm := 0.0
	for i := 0; i < n; i += hop {
		norm += win[i] * win[i]
	}
	pad := n
	xx := make([]float64, len(x)+2*pad)
	for i, v := range x {
		xx[pad+i] = float64(v)
	}
	frames := (len(xx)-n)/hop + 1
	out := make([]float64, len(xx))
	fft := NewFFT(n)
	buf := make([]complex128, n)
	Y2 := make([]float64, nb)
	gamma := make([]float64, nb)
	xi := make([]float64, nb)
	for k := range xi {
		xi[k] = 1
		gamma[k] = 1
	}
	prevGH2 := make([]float64, nb) // G_H1(l−1)²·γ(l−1)
	zetaSm := make([]float64, nb)
	gmin := math.Pow(10, o.GminDB/20)
	xiMin := math.Pow(10, o.XiMinDB/10)
	kLo, kHi := int(o.LoHz/o.Fs*float64(n)), int(o.HiHz/o.Fs*float64(n))
	k0, k1 := int(300/o.Fs*float64(n)), int(3400/o.Fs*float64(n))
	nt := newIMCRA(nb)
	zetaFramePrev := 0.0
	G := make([]float64, nb)
	const (
		beta    = 0.7
		zetaMin = 0.1    // −10 dB
		zetaMax = 0.3162 // −5 dB
		zPmin   = 1.0    // 0 dB
		zPmax   = 31.62  // 15 dB
		qMax    = 0.95
	)
	for l := 0; l < frames; l++ {
		s := l * hop
		for i := 0; i < n; i++ {
			buf[i] = complex(xx[s+i]*win[i], 0)
		}
		fft.Transform(buf)
		for k := 0; k < nb; k++ {
			Y2[k] = real(buf[k])*real(buf[k]) + imag(buf[k])*imag(buf[k]) + 1e-20
		}
		lam := nt.update(Y2, gamma, xi)
		for k := 0; k < nb; k++ {
			gamma[k] = math.Min(Y2[k]/math.Max(lam[k], 1e-20), 1e4)
			g := (1 - o.Alpha) * math.Max(gamma[k]-1, 0)
			if l > 0 {
				g += o.Alpha * prevGH2[k]
			}
			xi[k] = math.Max(g, xiMin)
			zetaSm[k] = beta*zetaSm[k] + (1-beta)*xi[k]
		}
		// a-priori absence q (Cohen & Berdugo 2001, eqs. 25–31)
		pLocal := make([]float64, nb)
		pGlobal := make([]float64, nb)
		var zFrame float64
		for k := 0; k < nb; k++ {
			zl, zg := winMean(zetaSm, k, 1), winMean(zetaSm, k, 15)
			pLocal[k], pGlobal[k] = presenceLevel(zl, zetaMin, zetaMax), presenceLevel(zg, zetaMin, zetaMax)
			if k >= k0 && k <= k1 {
				zFrame += zetaSm[k]
			}
		}
		zFrame /= float64(k1 - k0 + 1)
		pFrame := 0.0
		if zFrame > zetaMin {
			if zFrame > zetaFramePrev {
				pFrame = 1
			} else {
				pFrame = presenceLevel(zFrame, zPmin*zetaMin, zPmax*zetaMin)
			}
		}
		zetaFramePrev = zFrame
		var pSum float64
		for k := 0; k < nb; k++ {
			q := math.Min(qMax, 1-pLocal[k]*pGlobal[k]*pFrame)
			v := gamma[k] * xi[k] / (1 + xi[k])
			p := 1 / (1 + q/(1-q)*(1+xi[k])*math.Exp(-math.Min(v, 50)))
			p = o.SPPWeight*p + (1 - o.SPPWeight)
			gh := xi[k] / (1 + xi[k]) * math.Exp(0.5*E1(math.Max(v, 1e-10)))
			gh = math.Min(gh, 1)
			prevGH2[k] = gh * gh * gamma[k]
			g := math.Pow(gh, p) * math.Pow(gmin, 1-p)
			if k < kLo || k > kHi {
				g = gmin
			}
			G[k] = g
			if k >= k0 && k <= k1 {
				pSum += p
			}
		}
		st.SpeechProb = append(st.SpeechProb, pSum/float64(k1-k0+1))
		for k := 0; k < n; k++ {
			kk := k
			if k >= nb {
				kk = n - k
			}
			buf[k] *= complex(G[kk], 0)
		}
		for k := range buf {
			buf[k] = complex(real(buf[k]), -imag(buf[k]))
		}
		fft.Transform(buf)
		for i := 0; i < n; i++ {
			out[s+i] += real(buf[i]) / float64(n) * win[i] / norm
		}
	}
	st.NoisePSD = append([]float64(nil), nt.lambdaD...)
	res := make([]float32, len(x))
	for i := range res {
		res[i] = float32(out[pad+i])
	}
	return res, st
}

func winMean(x []float64, k, w int) float64 {
	var s, c float64
	for j := max(0, k-w); j <= min(len(x)-1, k+w); j++ {
		s += x[j]
		c++
	}
	return s / c
}

// presenceLevel maps a smoothed SNR onto 0..1 on a log scale between lo and hi.
func presenceLevel(z, lo, hi float64) float64 {
	switch {
	case z <= lo:
		return 0
	case z >= hi:
		return 1
	}
	return math.Log(z/lo) / math.Log(hi/lo)
}
