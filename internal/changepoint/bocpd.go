// Package changepoint is Bayesian online change-point detection (Adams &
// MacKay 2007, arXiv:0710.3742) for a stream of real values, used on the
// mapping sweeps to say when a frequency's level changed for good (an
// emitter appeared or went away), as opposed to how busy it is on average.
//
// The run length r_t is how many observations ago the current stretch
// began. With a constant hazard H = 1/λ (a change is equally likely any
// sweep, on average every λ sweeps), the posterior over r_t follows
//
//	P(r_t = r+1, x_1..t) = P(r_{t−1} = r, x_1..t−1) · π(x_t | stretch) · (1 − H)
//	P(r_t = 0,   x_1..t) = Σ_r P(r_{t−1} = r, x_1..t−1) · π₀(x_t) · H
//
// (π₀ is the prior predictive: this sweep is the first of a new stretch)
// where π is the predictive of a Normal with unknown mean and variance
// (Normal–Gamma prior: a Student-t), updated in closed form per stretch.
package changepoint

import (
	"math"
)

// Prior is the Normal–Gamma prior on a stretch's mean and precision.
type Prior struct {
	Mu, Kappa, Alpha, Beta float64
}

// Params sets the detector.
type Params struct {
	Lambda float64 // expected sweeps between changes (hazard 1/λ)
	Prior  Prior
	MaxRun int     // run lengths kept (older mass is folded into the longest)
	Delay  int     // sweeps after a change before it is judged
	MinP   float64 // posterior a change needs, Delay sweeps later
}

// Change is one detected change.
type Change struct {
	Index  int     `json:"index"`  // first observation of the new stretch
	P      float64 `json:"p"`      // posterior that a stretch began here, Delay later
	Before float64 `json:"before"` // mean of the stretch before
	After  float64 `json:"after"`  // mean of the stretch after
}

type stat struct{ mu, kappa, alpha, beta float64 }

func (s stat) update(x float64) stat {
	return stat{
		mu:    (s.kappa*s.mu + x) / (s.kappa + 1),
		kappa: s.kappa + 1,
		alpha: s.alpha + 0.5,
		beta:  s.beta + s.kappa*(x-s.mu)*(x-s.mu)/(2*(s.kappa+1)),
	}
}

// logPred is the Student-t log density of x under s.
func (s stat) logPred(x float64) float64 {
	nu := 2 * s.alpha
	sc2 := s.beta * (s.kappa + 1) / (s.alpha * s.kappa)
	z := (x - s.mu) * (x - s.mu) / (nu * sc2)
	la, _ := math.Lgamma((nu + 1) / 2)
	lb, _ := math.Lgamma(nu / 2)
	return la - lb - 0.5*math.Log(nu*math.Pi*sc2) - (nu+1)/2*math.Log1p(z)
}

func logSumExp(a, b float64) float64 {
	if math.IsInf(a, -1) {
		return b
	}
	if math.IsInf(b, -1) {
		return a
	}
	if a > b {
		return a + math.Log1p(math.Exp(b-a))
	}
	return b + math.Log1p(math.Exp(a-b))
}

// Detect runs BOCPD over x (NaN = missing sweep, skipped) and returns the
// changes whose posterior Delay sweeps later is at least MinP, and the
// per-index change posterior.
func Detect(x []float64, p Params) ([]Change, []float64) {
	logH, log1H := math.Log(1/p.Lambda), math.Log(1-1/p.Lambda)
	prior := stat{p.Prior.Mu, p.Prior.Kappa, p.Prior.Alpha, p.Prior.Beta}
	logR := []float64{0} // run length 0 before any data
	st := []stat{prior}
	cpP := make([]float64, len(x))
	var idx []int // index in x of each valid observation
	for t, v := range x {
		if math.IsNaN(v) {
			continue
		}
		idx = append(idx, t)
		n := len(logR)
		next := make([]float64, n+1)
		for r := 0; r < n; r++ {
			next[r+1] = logR[r] + st[r].logPred(v) + log1H
		}
		// a new stretch starting with this sweep: its predictive is the
		// prior's (logR sums to 1)
		next[0] = logH + prior.logPred(v)
		ns := make([]stat, n+1)
		ns[0] = prior.update(v)
		for r := 0; r < n; r++ {
			ns[r+1] = st[r].update(v)
		}
		// normalise
		tot := math.Inf(-1)
		for _, l := range next {
			tot = logSumExp(tot, l)
		}
		for r := range next {
			next[r] -= tot
		}
		if p.MaxRun > 0 && len(next) > p.MaxRun {
			next[p.MaxRun-1] = logSumExp(next[p.MaxRun-1], next[p.MaxRun])
			next, ns = next[:p.MaxRun], ns[:p.MaxRun]
		}
		logR, st = next, ns
		// run length Delay (±1) now means a stretch began Delay sweeps ago
		k := len(idx) - 1
		if d := p.Delay; k-d >= 1 {
			var s float64
			for r := max(0, d-1); r <= d+1 && r < len(logR); r++ {
				s += math.Exp(logR[r])
			}
			cpP[idx[k-d]] = s
		}
	}
	// local maxima over MinP, at least Delay+1 apart
	var out []Change
	for i := range cpP {
		if cpP[i] < p.MinP {
			continue
		}
		if i > 0 && cpP[i-1] > cpP[i] || i+1 < len(cpP) && cpP[i+1] >= cpP[i] {
			continue
		}
		if len(out) > 0 && i-out[len(out)-1].Index <= p.Delay {
			continue
		}
		out = append(out, Change{Index: i, P: math.Round(cpP[i]*1000) / 1000})
	}
	// segment means
	bounds := []int{0}
	for _, c := range out {
		bounds = append(bounds, c.Index)
	}
	bounds = append(bounds, len(x))
	mean := func(a, b int) float64 {
		var s float64
		var n int
		for _, v := range x[a:b] {
			if !math.IsNaN(v) {
				s += v
				n++
			}
		}
		if n == 0 {
			return math.NaN()
		}
		return s / float64(n)
	}
	for i := range out {
		out[i].Before = mean(bounds[i], bounds[i+1])
		out[i].After = mean(bounds[i+1], bounds[i+2])
	}
	return out, cpP
}
