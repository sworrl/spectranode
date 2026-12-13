package dsp

import (
	"math"
	"math/rand"
	"testing"
)

func audioTones(n int, fs float64, parts ...[2]float64) []float32 {
	x := make([]float32, n)
	for i := range x {
		var v float64
		for _, p := range parts {
			v += p[1] * math.Sin(2*math.Pi*p[0]*float64(i)/fs)
		}
		x[i] = float32(v)
	}
	return x
}

func TestGoertzelLevel(t *testing.T) {
	x := audioTones(16000, 16000, [2]float64{1000, 1})
	if p := Goertzel(x, 1000, 16000); math.Abs(p-0.25) > 0.01 {
		t.Fatalf("p %v", p)
	}
}

func TestCTCSSUnderVoice(t *testing.T) {
	r := rand.New(rand.NewSource(10))
	fs := 16000.0
	x := audioTones(32000, fs, [2]float64{100.0, 0.1}, [2]float64{450, 0.5}, [2]float64{1200, 0.3})
	for i := range x {
		x[i] += float32(r.NormFloat64() * 0.2)
	}
	hz, snr := CTCSS(x, fs)
	if hz != 100.0 {
		t.Fatalf("got %v (%.1f dB)", hz, snr)
	}
	// 103.5 Hz is the neighbour; it must not be confused
	x = audioTones(32000, fs, [2]float64{103.5, 0.1}, [2]float64{700, 0.5})
	if hz, _ = CTCSS(x, fs); hz != 103.5 {
		t.Fatalf("got %v", hz)
	}
	n := make([]float32, 32000)
	for i := range n {
		n[i] = float32(r.NormFloat64() * 0.3)
	}
	if hz, _ = CTCSS(n, fs); hz != 0 {
		t.Fatalf("noise gave %v", hz)
	}
}

func TestDTMFDigits(t *testing.T) {
	fs := 16000.0
	var x []float32
	gap := make([]float32, 1600)
	for _, k := range []struct{ r, c float64 }{{697, 1209}, {770, 1336}, {941, 1477}, {852, 1633}} {
		x = append(x, audioTones(1600, fs, [2]float64{k.r, 0.3}, [2]float64{k.c, 0.3})...)
		x = append(x, gap...)
	}
	if got := DTMF(x, fs); got != "15#C" {
		t.Fatalf("got %q", got)
	}
}
