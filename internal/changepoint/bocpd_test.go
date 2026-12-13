package changepoint

import (
	"math"
	"math/rand"
	"testing"
)

var testParams = Params{Lambda: 100, Prior: Prior{Mu: 0, Kappa: 0.1, Alpha: 2, Beta: 2}, MaxRun: 300, Delay: 3, MinP: 0.5}

func TestStep(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	x := make([]float64, 120)
	for i := range x {
		x[i] = rng.NormFloat64()
		if i >= 50 {
			x[i] += 10
		}
	}
	x[70] = math.NaN() // a missed sweep
	ch, _ := Detect(x, testParams)
	if len(ch) != 1 || ch[0].Index < 49 || ch[0].Index > 51 {
		t.Fatalf("changes %+v, want one at 50", ch)
	}
	if ch[0].After-ch[0].Before < 9 {
		t.Errorf("step %.1f, want ≈10", ch[0].After-ch[0].Before)
	}
}

func TestNoChange(t *testing.T) {
	rng := rand.New(rand.NewSource(2))
	false_ := 0
	for trial := 0; trial < 20; trial++ {
		x := make([]float64, 150)
		for i := range x {
			x[i] = 3 + 1.5*rng.NormFloat64()
		}
		ch, _ := Detect(x, testParams)
		false_ += len(ch)
	}
	if false_ > 2 {
		t.Errorf("%d false changes in 20×150 stationary samples", false_)
	}
}

func TestLogPred(t *testing.T) {
	// a Student-t density integrates to 1
	s := stat{mu: 1, kappa: 2, alpha: 3, beta: 4}
	var sum float64
	for x := -60.0; x < 60; x += 0.01 {
		sum += math.Exp(s.logPred(x)) * 0.01
	}
	if math.Abs(sum-1) > 1e-3 {
		t.Errorf("∫ predictive = %.4f", sum)
	}
}
