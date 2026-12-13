package voiceid

import "math"

// Speaker changes and "how many people" by the Bayesian information
// criterion (Chen & Gopalakrishnan 1998, "Speaker, environment and channel
// change detection and clustering via the Bayesian information criterion").
//
// Model two stretches of frames either as one Gaussian (one speaker) or as
// two (two speakers). Two Gaussians always fit better, so BIC charges for
// the extra parameters:
//
//	ΔBIC = ½·[N·log|Σ| − N₁·log|Σ₁| − N₂·log|Σ₂|] − λ·½·(d + d(d+1)/2)·log N
//
// with full covariances Σ over the d = 12 static cepstra. ΔBIC > 0 means
// the split pays for itself: different speakers (or a different radio).
// λ = 1 is the textbook penalty; BICLambda is what this station's clips
// call for (see the research note).

// BICDim is how many cepstra the BIC Gaussians use (the statics).
const BICDim = NCep

// BICLambda is the penalty weight.
var BICLambda = 1.0

// Gauss are a full-covariance Gaussian's sufficient statistics.
type Gauss struct {
	N  float64
	S  [BICDim]float64
	SS [BICDim][BICDim]float64
}

// GaussOf accumulates the static cepstra of frames.
func GaussOf(frames [][]float32) Gauss {
	var g Gauss
	for _, x := range frames {
		g.add(x)
	}
	return g
}

func (g *Gauss) add(x []float32) {
	g.N++
	for i := 0; i < BICDim; i++ {
		xi := float64(x[i])
		g.S[i] += xi
		for j := 0; j <= i; j++ {
			g.SS[i][j] += xi * float64(x[j])
		}
	}
}

// Plus is the pooled statistics of g and o.
func (g Gauss) Plus(o Gauss) Gauss {
	g.N += o.N
	for i := range g.S {
		g.S[i] += o.S[i]
		for j := 0; j <= i; j++ {
			g.SS[i][j] += o.SS[i][j]
		}
	}
	return g
}

// Minus removes o from g.
func (g Gauss) Minus(o Gauss) Gauss {
	g.N -= o.N
	for i := range g.S {
		g.S[i] -= o.S[i]
		for j := 0; j <= i; j++ {
			g.SS[i][j] -= o.SS[i][j]
		}
	}
	return g
}

// LogDet is log|Σ| by Cholesky, with a small ridge for short stretches.
func (g Gauss) LogDet() float64 {
	if g.N < 2 {
		return 0
	}
	var c [BICDim][BICDim]float64
	for i := 0; i < BICDim; i++ {
		mi := g.S[i] / g.N
		for j := 0; j <= i; j++ {
			c[i][j] = g.SS[i][j]/g.N - mi*g.S[j]/g.N
		}
		c[i][i] += 1e-3
	}
	var ld float64
	for j := 0; j < BICDim; j++ {
		s := c[j][j]
		for k := 0; k < j; k++ {
			s -= c[j][k] * c[j][k]
		}
		if s <= 1e-12 {
			s = 1e-12
		}
		d := math.Sqrt(s)
		c[j][j] = d
		ld += 2 * math.Log(d)
		for i := j + 1; i < BICDim; i++ {
			t := c[i][j]
			for k := 0; k < j; k++ {
				t -= c[i][k] * c[j][k]
			}
			c[i][j] = t / d
		}
	}
	return ld
}

// DeltaBIC of modelling a and b separately rather than together.
func DeltaBIC(a, b Gauss) float64 {
	ab := a.Plus(b)
	d := float64(BICDim)
	pen := BICLambda * 0.5 * (d + d*(d+1)/2) * math.Log(ab.N)
	return 0.5*(ab.N*ab.LogDet()-a.N*a.LogDet()-b.N*b.LogDet()) - pen
}

// MinSeg is the shortest stretch (speech frames) either side of a change:
// 2 s of speech. Shorter than that and a covariance over 12 cepstra is
// mostly noise, and a single reader drifts enough over a long broadcast
// to fool it (the caller confirms each change with the speaker scores).
const MinSeg = 200

// Changes returns the frame indexes where the speaker changes inside one
// stretch of frames (in time order): the split with the largest positive
// ΔBIC, then the same on each side.
func Changes(frames [][]float32) []int {
	var out []int
	var rec func(a, b, depth int)
	rec = func(a, b, depth int) {
		if b-a < 2*MinSeg || depth > 3 {
			return
		}
		// prefix statistics so each candidate split costs O(d²)
		pre := make([]Gauss, b-a+1)
		for t := a; t < b; t++ {
			pre[t-a+1] = pre[t-a]
			pre[t-a+1].add(frames[t])
		}
		all := pre[b-a]
		best, bi := 0.0, -1
		for t := a + MinSeg; t <= b-MinSeg; t += 5 {
			l := pre[t-a]
			if v := DeltaBIC(l, all.Minus(l)); v > best {
				best, bi = v, t
			}
		}
		if bi < 0 {
			return
		}
		rec(a, bi, depth+1)
		out = append(out, bi)
		rec(bi, b, depth+1)
	}
	rec(0, len(frames), 0)
	return out
}

// Cluster groups items bottom-up: repeatedly merge the pair whose merge
// costs least (lowest ΔBIC) while that is ≤ 0, i.e. while one Gaussian
// explains both at least as well as two. must[i]==must[j] (non-empty)
// forces items together (the owner labelled them the same person);
// cannot(i, j) keeps them apart (labelled different people). The result
// is a cluster number per item.
func Cluster(items []Gauss, must []string, cannot func(i, j int) bool, thr float64) []int {
	n := len(items)
	lab := make([]int, n)
	for i := range lab {
		lab[i] = i
	}
	type cl struct {
		g       Gauss
		members []int
	}
	cs := map[int]*cl{}
	for i, g := range items {
		cs[i] = &cl{g: g, members: []int{i}}
	}
	merge := func(a, b int) {
		ca, cb := cs[a], cs[b]
		ca.g = ca.g.Plus(cb.g)
		ca.members = append(ca.members, cb.members...)
		for _, m := range cb.members {
			lab[m] = a
		}
		delete(cs, b)
	}
	// owner labels first
	for i := 0; i < n; i++ {
		for j := i + 1; j < n; j++ {
			if must != nil && must[i] != "" && must[i] == must[j] && lab[i] != lab[j] {
				merge(lab[i], lab[j])
			}
		}
	}
	blocked := func(a, b *cl) bool {
		if cannot == nil {
			return false
		}
		for _, i := range a.members {
			for _, j := range b.members {
				if cannot(i, j) {
					return true
				}
			}
		}
		return false
	}
	for len(cs) > 1 {
		best, ba, bb := math.Inf(1), -1, -1
		for a, ca := range cs {
			for b, cb := range cs {
				if a >= b || blocked(ca, cb) {
					continue
				}
				if v := DeltaBIC(ca.g, cb.g); v < best {
					best, ba, bb = v, a, b
				}
			}
		}
		if ba < 0 || best > thr {
			break
		}
		merge(ba, bb)
	}
	// renumber 0..k−1 in order of first appearance
	ren := map[int]int{}
	out := make([]int, n)
	for i, l := range lab {
		if _, ok := ren[l]; !ok {
			ren[l] = len(ren)
		}
		out[i] = ren[l]
	}
	return out
}
