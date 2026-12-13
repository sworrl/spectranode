package voiceid

import (
	"math"
	"sort"
)

// Raw likelihood ratios drift: a long clean clip scores higher against
// everyone than a short noisy one, and some speaker models sit "closer to
// average" than others. Symmetric score normalization (s-norm) measures
// both against a cohort of other voices and asks how unusual this score is
// for each side:
//
//	s' = ½·[(s − μ_model)/σ_model + (s − μ_test)/σ_test]
//
// μ_model, σ_model: the speaker model scored against cohort clips;
// μ_test, σ_test: the clip scored against cohort models. s' is then in
// "standard deviations above an impostor", the same scale for every pair.

// SNorm applies symmetric normalization.
func SNorm(s float64, modelCohort, testCohort []float64) float64 {
	zm, ok1 := z(s, modelCohort)
	zt, ok2 := z(s, testCohort)
	switch {
	case ok1 && ok2:
		return 0.5 * (zm + zt)
	case ok1:
		return zm
	case ok2:
		return zt
	}
	return s
}

func z(s float64, c []float64) (float64, bool) {
	if len(c) < 3 {
		return 0, false
	}
	m := mean(c)
	var v float64
	for _, x := range c {
		v += (x - m) * (x - m)
	}
	sd := math.Sqrt(v / float64(len(c)-1))
	if sd < 1e-9 {
		return 0, false
	}
	return (s - m) / sd, true
}

// Calib turns a normalized score into the log odds that it's the same
// speaker, by logistic regression: logodds = A·s + B. Fitted to scores of
// pairs known to match and pairs known not to (the owner's labels, and
// before there are any, the station's own measurements: see DefaultCalib).
type Calib struct {
	A float64 `json:"a"`
	B float64 `json:"b"`
	N int     `json:"pairs"` // how many labelled pairs it was fitted on (0: default)
}

// DefaultCalib was fitted on this station's clips (research note): the
// fused score (Scorer) of cross-clip same-voice pairs against
// different-voice pairs, both sides weighted equally, K = 8. Owner labels
// replace it once there are enough (FitCalib).
var DefaultCalib = Calib{A: 2.3, B: -2.4}

// LogOdds of same speaker.
func (c Calib) LogOdds(s float64) float64 { return c.A*s + c.B }

// Prob of same speaker (prior ½ folded into B).
func (c Calib) Prob(s float64) float64 { return 1 / (1 + math.Exp(-c.LogOdds(s))) }

// FitCalib fits A, B by Newton's method on the logistic log-likelihood,
// with a weak pull toward prior (so a handful of labels can't make it
// wild). same and diff are normalized scores of matching and non-matching
// pairs; each side is weighted to count equally.
func FitCalib(same, diff []float64, prior Calib) Calib {
	if len(same) < 3 || len(diff) < 3 {
		return prior
	}
	a, b := prior.A, prior.B
	ws, wd := 0.5/float64(len(same)), 0.5/float64(len(diff))
	const reg = 0.02
	for it := 0; it < 50; it++ {
		var ga, gb, haa, hab, hbb float64
		step := func(s, y, w float64) {
			p := 1 / (1 + math.Exp(-(a*s + b)))
			ga += w * (p - y) * s
			gb += w * (p - y)
			q := w * p * (1 - p)
			haa += q * s * s
			hab += q * s
			hbb += q
		}
		for _, s := range same {
			step(s, 1, ws)
		}
		for _, s := range diff {
			step(s, 0, wd)
		}
		ga += reg * (a - prior.A)
		gb += reg * (b - prior.B)
		haa += reg
		hbb += reg
		det := haa*hbb - hab*hab
		if det <= 1e-12 {
			break
		}
		da := (hbb*ga - hab*gb) / det
		db := (haa*gb - hab*ga) / det
		a, b = a-da, b-db
		if math.Abs(da)+math.Abs(db) < 1e-6 {
			break
		}
	}
	return Calib{A: a, B: b, N: len(same) + len(diff)}
}

// EER is the equal error rate of same/different score lists: the
// threshold where a wrong match is as likely as a missed one. Also
// returns that threshold.
func EER(same, diff []float64) (float64, float64) {
	if len(same) == 0 || len(diff) == 0 {
		return math.NaN(), math.NaN()
	}
	all := append(append([]float64(nil), same...), diff...)
	sort.Float64s(all)
	best, thr := 1.0, 0.0
	for _, t := range all {
		var miss, fa float64
		for _, s := range same {
			if s < t {
				miss++
			}
		}
		for _, s := range diff {
			if s >= t {
				fa++
			}
		}
		m, f := miss/float64(len(same)), fa/float64(len(diff))
		if e := math.Max(m, f); e < best {
			best, thr = e, t
		}
	}
	return best, thr
}
