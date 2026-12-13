package fm

import (
	"math"
	"testing"
)

func TestVocalLift(t *testing.T) {
	n := AudioRate * 3
	st := make([]float32, 0, 2*n)
	for i := 0; i < n; i++ {
		tt := float64(i) / AudioRate
		c := 0.3 * math.Sin(2*math.Pi*1000*tt) // centre: the "voice"
		p := 0.3 * math.Sin(2*math.Pi*2000*tt) // hard-panned opposite: an instrument in the side
		st = append(st, float32(c+p), float32(c-p))
	}
	v := NewVocalLift()
	var out []float32
	for i := 0; i < len(st); i += 1024 {
		out = append(out, v.Process(st[i:min(i+1024, len(st))])...)
	}
	out = out[MonoRate/2:]
	c := 2 * math.Sqrt(tonePower(out, 1, 0, 1000, MonoRate))
	p := 2 * math.Sqrt(tonePower(out, 1, 0, 2000, MonoRate))
	t.Logf("centre 1 kHz %.3f, side 2 kHz %.3f (in: 0.3 each)", c, p)
	if c < 0.25 || c > 0.35 {
		t.Errorf("centre amplitude %.3f, want about 0.3", c)
	}
	if p > c/5 {
		t.Errorf("side tone %.3f not pushed down against %.3f", p, c)
	}
}
