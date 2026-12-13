package dsp

import (
	"math"
	"math/rand"
	"testing"
)

func TestDPSSOrthonormalAndConcentrated(t *testing.T) {
	n, nw, k := 512, 3.0, 5
	v, conc := DPSS(n, nw, k)
	for i := 0; i < k; i++ {
		for j := 0; j <= i; j++ {
			var s float64
			for x := 0; x < n; x++ {
				s += v[i][x] * v[j][x]
			}
			want := 0.0
			if i == j {
				want = 1
			}
			if math.Abs(s-want) > 1e-6 {
				t.Fatalf("<v%d,v%d> = %v", i, j, s)
			}
		}
	}
	// Known (Percival & Walden): for NW=3 the first four concentrations
	// are above 0.99 and the fifth (K = 2NW−1) about 0.95, falling with order.
	for i := 0; i < k; i++ {
		lim := 0.99
		if i == 4 {
			lim = 0.93
		}
		if conc[i] < lim || (i > 0 && conc[i] > conc[i-1]+1e-9) {
			t.Fatalf("concentration %v", conc)
		}
	}
	t.Logf("NW=3 concentrations %v", conc)
}

// The multitaper estimate of white noise scatters by about 1/√K of a
// single window's scatter, and its mean is the noise level.
func TestMultitaperVariance(t *testing.T) {
	n := 1024
	r := rand.New(rand.NewSource(4))
	x := pnoise(r, n, 1)
	mt := NewMultitaper(n, 3, 5)
	mt.Add(x)
	sp := NewSpectrum(n, BlackmanHarris)
	sp.Add(x)
	mtl := mt.Linear()
	bh := make([]float64, n)
	sp2 := NewSpectrum(n, BlackmanHarris)
	sp2.LoadLinear(mtl)
	copy(bh, sp.Linear())
	sd := func(lin []float64) (mean, sdDB float64) {
		var s, s2 float64
		for _, v := range lin {
			s += v
			d := DB(v)
			s2 += d * d
		}
		var m float64
		for _, v := range lin {
			m += DB(v)
		}
		m /= float64(len(lin))
		return s / float64(len(lin)), math.Sqrt(s2/float64(len(lin)) - m*m)
	}
	mMT, sdMT := sd(mtl)
	_, sdBH := sd(bh)
	mLoaded, _ := sd(sp2.Linear())
	mBH, _ := sd(bh)
	if math.Abs(DB(mMT)-DB(1.0/float64(n))) > 0.3 {
		t.Fatalf("MT noise level %.2f dB, want %.2f", DB(mMT), DB(1.0/float64(n)))
	}
	if math.Abs(DB(mLoaded)-DB(mBH)) > 0.3 {
		t.Fatalf("LoadLinear scale off: %.2f vs %.2f dB", DB(mLoaded), DB(mBH))
	}
	if sdMT > sdBH/1.9 {
		t.Fatalf("MT scatter %.2f dB vs window %.2f dB", sdMT, sdBH)
	}
	t.Logf("one block of white noise: Blackman-Harris %.2f dB scatter, multitaper K=5 %.2f dB", sdBH, sdMT)
}
