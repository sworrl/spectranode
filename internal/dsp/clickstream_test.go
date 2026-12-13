package dsp

import (
	"math"
	"math/rand"
	"testing"
)

// clicks of known size on a slow sine: the stream removes them like the
// batch fit, delayed by the template length, without allocating.
func TestClickStream(t *testing.T) {
	r := rand.New(rand.NewSource(3))
	h := make([]float64, 64)
	for i := range h { // a stand-in chain response: a windowed sinc
		d := float64(i - 20)
		h[i] = 0.4 * math.Exp(-d*d/18) * math.Cos(1.3*d)
	}
	ct := NewClickTemplate(h, 1)
	n := 16000
	x := make([]float32, n)
	clean := make([]float32, n)
	for i := range x {
		clean[i] = float32(0.05 * math.Sin(2*math.Pi*300*float64(i)/16000))
		x[i] = clean[i] + float32(0.002*r.NormFloat64())
	}
	for k := 0; k < 60; k++ {
		at := 100 + r.Intn(n-200)
		sg := float32(1)
		if r.Intn(2) == 0 {
			sg = -1
		}
		for i, v := range ct.T {
			if j := at - ct.Center + i; j >= 0 && j < n {
				x[j] += sg * float32(v)
			}
		}
	}
	s := NewClickStream(ct, DefaultClickOpts())
	var out []float32
	buf := make([]float32, 0, 320)
	for i := 0; i+320 <= n; i += 320 {
		buf = s.Process(x[i:i+320], buf[:0])
		out = append(out, buf...)
	}
	d := s.Delay()
	var e0, e1 float64
	for i := d + 200; i < len(out); i++ {
		a := float64(x[i-d] - clean[i-d])
		b := float64(out[i] - clean[i-d])
		e0 += a * a
		e1 += b * b
	}
	t.Logf("clicks %d, residual energy %.1f%% of before", s.Clicks, 100*e1/e0)
	if e1 > 0.05*e0 {
		t.Fatalf("stream left %.1f%% of the click energy", 100*e1/e0)
	}
	allocs := testing.AllocsPerRun(50, func() { buf = s.Process(x[:320], buf[:0]) })
	if allocs > 0 {
		t.Fatalf("%.1f allocations per block", allocs)
	}
}

// the streaming filters give the same output as the originals
func TestStreamFilters(t *testing.T) {
	r := rand.New(rand.NewSource(9))
	a, b := NewDecimator(1, 5_000, 32_000, 65), NewStreamDecimator(1, 5_000, 32_000, 65)
	ra, rb := NewRealDecimator(2, 3_800, 32_000, 63), NewStreamRealDecimator(2, 3_800, 32_000, 63)
	fa, fb := NewBandPass(300, 3_600, 16_000, 127), NewStreamBandPass(300, 3_600, 16_000, 127)
	var oa, ob []complex64
	var pa, pb, qa, qb []float32
	for blk := 0; blk < 7; blk++ {
		x := make([]complex64, 640+blk)
		y := make([]float32, 640+blk)
		for i := range x {
			x[i] = complex(float32(r.NormFloat64()), float32(r.NormFloat64()))
			y[i] = float32(r.NormFloat64())
		}
		oa, ob = a.Process(x, oa), b.Process(x, ob)
		pa, pb = ra.Process(y, pa), rb.Process(y, pb)
		qa, qb = fa.Process(y, qa), fb.Process(y, qb)
	}
	if len(oa) != len(ob) || len(pa) != len(pb) || len(qa) != len(qb) {
		t.Fatalf("lengths %d/%d %d/%d %d/%d", len(oa), len(ob), len(pa), len(pb), len(qa), len(qb))
	}
	for i := range oa {
		if oa[i] != ob[i] {
			t.Fatalf("complex %d", i)
		}
	}
	for i := range pa {
		if pa[i] != pb[i] {
			t.Fatalf("real %d", i)
		}
	}
	for i := range qa {
		if qa[i] != qb[i] {
			t.Fatalf("bp %d", i)
		}
	}
}
