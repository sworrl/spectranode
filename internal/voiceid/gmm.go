package voiceid

import (
	"math"
	"sort"
)

// The voice model is the classic GMM-UBM (Reynolds, Quatieri & Dunn 2000,
// "Speaker verification using adapted Gaussian mixture models", Digital
// Signal Processing 10(1–3), doi:10.1006/dspr.1999.0361).
//
// A universal background model (UBM) is a mixture of K Gaussians, each
// with a diagonal covariance, fitted by expectation–maximization to every
// voice the station has heard. Each Gaussian ends up standing for a kind of
// sound (an "ee", an "s", the start of an "o"), averaged over everyone.
//
// A speaker's model is the UBM with the means nudged toward that speaker's
// frames (maximum a posteriori adaptation, relevance factor r):
//
//	n_k = Σ_t γ_tk,  F_k = Σ_t γ_tk·x_t,   μ'_k = (F_k + r·μ_k) / (n_k + r)
//
// A sound the speaker used a lot (n_k ≫ r) moves to where they say it; a
// sound they never used stays at the average, so a 3 s clip can still be
// modelled. The score of a clip X against a speaker is the average
// log-likelihood ratio per frame,
//
//	LLR = (1/T)·Σ_t [log p(x_t | speaker) − log p(x_t | UBM)],
//
// how much better "this speaker" explains the frames than "anyone".

// GMM is a diagonal-covariance Gaussian mixture.
type GMM struct {
	W   []float64   `json:"w"`
	Mu  [][]float64 `json:"mu"`
	Var [][]float64 `json:"var"`

	lnorm []float64   // log w_k − ½·Σ_d log(2π·σ²_kd)
	inv   [][]float64 // 1/σ²
}

// K is the number of components.
func (g *GMM) K() int { return len(g.W) }

// Prepare caches the per-component constants; call after changing W/Mu/Var.
func (g *GMM) Prepare() {
	g.lnorm = make([]float64, len(g.W))
	g.inv = make([][]float64, len(g.W))
	for k := range g.W {
		s := math.Log(g.W[k] + 1e-300)
		g.inv[k] = make([]float64, len(g.Var[k]))
		for d, v := range g.Var[k] {
			s -= 0.5 * math.Log(2*math.Pi*v)
			g.inv[k][d] = 1 / v
		}
		g.lnorm[k] = s
	}
}

// compLL fills out[k] = log(w_k·N(x | μ_k, σ²_k)) with the given means.
func (g *GMM) compLL(x []float32, mu [][]float64, out []float64) {
	for k := range g.W {
		s := 0.0
		m, iv := mu[k], g.inv[k]
		for d, v := range x {
			e := float64(v) - m[d]
			s += e * e * iv[d]
		}
		out[k] = g.lnorm[k] - 0.5*s
	}
}

func logSumExp(v []float64) float64 {
	m := math.Inf(-1)
	for _, x := range v {
		m = math.Max(m, x)
	}
	if math.IsInf(m, -1) {
		return m
	}
	var s float64
	for _, x := range v {
		s += math.Exp(x - m)
	}
	return m + math.Log(s)
}

// Stats are the zeroth- and first-order Baum–Welch statistics of some
// frames against a UBM: n_k and F_k above. They add, so a speaker's stats
// are the sum of their turns'.
type Stats struct {
	N []float64
	F [][]float64
	T int // frames
}

// NewStats returns empty stats for a K×D model.
func NewStats(k, d int) Stats {
	s := Stats{N: make([]float64, k), F: make([][]float64, k)}
	for i := range s.F {
		s.F[i] = make([]float64, d)
	}
	return s
}

// Add accumulates o into s.
func (s *Stats) Add(o Stats) {
	for k := range o.N {
		s.N[k] += o.N[k]
		for d := range o.F[k] {
			s.F[k][d] += o.F[k][d]
		}
	}
	s.T += o.T
}

// Sub removes o from s (a turn taken away from a speaker).
func (s *Stats) Sub(o Stats) {
	for k := range o.N {
		s.N[k] = math.Max(0, s.N[k]-o.N[k])
		for d := range o.F[k] {
			s.F[k][d] -= o.F[k][d]
		}
	}
	s.T -= o.T
}

// Stats computes the statistics of frames against g.
func (g *GMM) Stats(frames [][]float32) Stats {
	K := g.K()
	st := NewStats(K, len(g.Mu[0]))
	ll := make([]float64, K)
	for _, x := range frames {
		g.compLL(x, g.Mu, ll)
		z := logSumExp(ll)
		for k := range ll {
			p := math.Exp(ll[k] - z)
			if p < 1e-5 {
				continue
			}
			st.N[k] += p
			for d, v := range x {
				st.F[k][d] += p * float64(v)
			}
		}
	}
	st.T = len(frames)
	return st
}

// Relevance is the MAP relevance factor r. Reynolds uses 16 for long
// telephone calls; on 2–5 s radio turns 6 separated better (the means
// have to move on little data), see the research note.
var Relevance = 6.0

// Adapt returns the MAP-adapted means for stats s.
func (g *GMM) Adapt(s Stats) [][]float64 {
	mu := make([][]float64, g.K())
	for k := range mu {
		mu[k] = make([]float64, len(g.Mu[k]))
		for d := range mu[k] {
			mu[k][d] = (s.F[k][d] + Relevance*g.Mu[k][d]) / (s.N[k] + Relevance)
		}
	}
	return mu
}

// TopC is how many UBM components score each frame: the rest contribute
// next to nothing, and this is 6× faster at K = 32.
const TopC = 5

// LLR scores frames against adapted means: the mean per-frame
// log-likelihood ratio of the speaker model over the UBM.
func (g *GMM) LLR(frames [][]float32, mu [][]float64) float64 {
	if len(frames) == 0 {
		return 0
	}
	K := g.K()
	ub := make([]float64, K)
	idx := make([]int, K)
	top := make([]float64, 0, TopC)
	sp := make([]float64, 0, TopC)
	var sum float64
	for _, x := range frames {
		g.compLL(x, g.Mu, ub)
		zu := logSumExp(ub)
		for k := range idx {
			idx[k] = k
		}
		sort.Slice(idx, func(i, j int) bool { return ub[idx[i]] > ub[idx[j]] })
		top, sp = top[:0], sp[:0]
		for _, k := range idx[:min(TopC, K)] {
			top = append(top, ub[k])
			s := g.lnorm[k]
			m, iv := mu[k], g.inv[k]
			var q float64
			for d, v := range x {
				e := float64(v) - m[d]
				q += e * e * iv[d]
			}
			sp = append(sp, s-0.5*q)
		}
		sum += logSumExp(sp) - zu
	}
	return sum / float64(len(frames))
}

// Supervector is how far each component moved, in units of its spread:
// (μ'_k − μ_k)/σ_k, scaled by √w_k. Shown on a speaker's page, and its
// cosine is a second similarity (the one clustering by eye uses).
func (g *GMM) Supervector(mu [][]float64) []float64 {
	var out []float64
	for k := range mu {
		sw := math.Sqrt(g.W[k])
		for d := range mu[k] {
			out = append(out, sw*(mu[k][d]-g.Mu[k][d])*math.Sqrt(g.inv[k][d]))
		}
	}
	return out
}

// Cosine similarity.
func Cosine(a, b []float64) float64 {
	var ab, aa, bb float64
	for i := range a {
		ab += a[i] * b[i]
		aa += a[i] * a[i]
		bb += b[i] * b[i]
	}
	if aa == 0 || bb == 0 {
		return 0
	}
	return ab / math.Sqrt(aa*bb)
}

// TrainUBM fits a K-component mixture to frames by expectation–
// maximization, grown by binary splitting (LBG): start from one Gaussian,
// split every component in two along its spread, re-fit, repeat until K.
// That starts each EM run near a good answer and makes the result the
// same every time for the same data.
//
//	E-step: γ_tk = w_k·N(x_t|k) / Σ_j w_j·N(x_t|j)
//	M-step: w_k = Σ_t γ_tk / T,  μ_k = Σ_t γ_tk·x_t / Σ_t γ_tk,
//	        σ²_k = Σ_t γ_tk·x_t² / Σ_t γ_tk − μ_k²   (floored)
func TrainUBM(frames [][]float32, K, iters int) *GMM {
	D := len(frames[0])
	g := &GMM{W: []float64{1}, Mu: [][]float64{make([]float64, D)}, Var: [][]float64{make([]float64, D)}}
	for _, x := range frames {
		for d, v := range x {
			g.Mu[0][d] += float64(v)
		}
	}
	for d := range g.Mu[0] {
		g.Mu[0][d] /= float64(len(frames))
	}
	for _, x := range frames {
		for d, v := range x {
			e := float64(v) - g.Mu[0][d]
			g.Var[0][d] += e * e
		}
	}
	floor := make([]float64, D)
	for d := range g.Var[0] {
		g.Var[0][d] /= float64(len(frames))
		floor[d] = 0.02 * g.Var[0][d]
	}
	for g.K() < K {
		var w []float64
		var mu, va [][]float64
		for k := range g.W {
			for _, sgn := range []float64{-1, 1} {
				m := make([]float64, D)
				for d := range m {
					m[d] = g.Mu[k][d] + sgn*0.2*math.Sqrt(g.Var[k][d])
				}
				w = append(w, g.W[k]/2)
				mu = append(mu, m)
				va = append(va, append([]float64(nil), g.Var[k]...))
			}
		}
		g.W, g.Mu, g.Var = w, mu, va
		n := 4
		if g.K() >= K {
			n = iters
		}
		for i := 0; i < n; i++ {
			g.em(frames, floor)
		}
	}
	g.Prepare()
	return g
}

func (g *GMM) em(frames [][]float32, floor []float64) {
	g.Prepare()
	K, D := g.K(), len(g.Mu[0])
	n := make([]float64, K)
	s1 := make([][]float64, K)
	s2 := make([][]float64, K)
	for k := range s1 {
		s1[k], s2[k] = make([]float64, D), make([]float64, D)
	}
	ll := make([]float64, K)
	for _, x := range frames {
		g.compLL(x, g.Mu, ll)
		z := logSumExp(ll)
		for k := range ll {
			p := math.Exp(ll[k] - z)
			if p < 1e-6 {
				continue
			}
			n[k] += p
			for d, v := range x {
				fv := float64(v)
				s1[k][d] += p * fv
				s2[k][d] += p * fv * fv
			}
		}
	}
	T := float64(len(frames))
	for k := range g.W {
		if n[k] < 1e-3 { // a dead component: leave it, with a tiny weight
			g.W[k] = 1e-6
			continue
		}
		g.W[k] = n[k] / T
		for d := 0; d < D; d++ {
			m := s1[k][d] / n[k]
			g.Mu[k][d] = m
			g.Var[k][d] = math.Max(floor[d], s2[k][d]/n[k]-m*m)
		}
	}
}

// AvgLL is the mean per-frame log-likelihood of frames under g.
func (g *GMM) AvgLL(frames [][]float32) float64 {
	ll := make([]float64, g.K())
	var s float64
	for _, x := range frames {
		g.compLL(x, g.Mu, ll)
		s += logSumExp(ll)
	}
	return s / float64(max(1, len(frames)))
}
