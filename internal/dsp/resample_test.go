package dsp

import (
	"math"
	"math/cmplx"
	"testing"
)

// A 300 kHz tone at 2.4 MS/s resampled by 125/144 must come out as a
// 300 kHz tone at 2.083333 MS/s, at full amplitude, in any chunking.
func TestResamplerTone(t *testing.T) {
	const fs, f0 = 2_400_000.0, 300_000.0
	in := make([]complex64, 240_000)
	for i := range in {
		in[i] = complex64(cmplx.Exp(complex(0, 2*math.Pi*f0*float64(i)/fs)))
	}
	r := NewResampler(125, 144, 1_000_000, fs, 24)
	var out []complex64
	for i := 0; i < len(in); i += 7_777 {
		out = r.Process(in[i:min(i+7_777, len(in))], out)
	}
	want := len(in) * 125 / 144
	if d := len(out) - want; d < -30 || d > 30 {
		t.Fatalf("got %d samples, want ≈%d", len(out), want)
	}
	fo := fs * 125 / 144
	var amp, phErr float64
	n := 0
	for i := 200; i < len(out)-1; i++ {
		amp += cmplx.Abs(complex128(out[i]))
		d := cmplx.Phase(complex128(out[i+1]) * cmplx.Conj(complex128(out[i])))
		phErr += math.Abs(d - 2*math.Pi*f0/fo)
		n++
	}
	if a := amp / float64(n); a < 0.97 || a > 1.03 {
		t.Errorf("amplitude %.3f", a)
	}
	if e := phErr / float64(n); e > 0.01 {
		t.Errorf("frequency error %.4f rad/sample", e)
	}
}
