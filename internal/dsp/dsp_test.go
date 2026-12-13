package dsp

import (
	"math"
	"math/cmplx"
	"testing"
)

func TestFFTMatchesDFT(t *testing.T) {
	n := 64
	x := make([]complex128, n)
	for i := range x {
		x[i] = complex(math.Sin(float64(i)*0.3), math.Cos(float64(i*i)*0.01))
	}
	want := make([]complex128, n)
	for k := 0; k < n; k++ {
		for j := 0; j < n; j++ {
			want[k] += x[j] * cmplx.Exp(complex(0, -2*math.Pi*float64(j*k)/float64(n)))
		}
	}
	got := append([]complex128(nil), x...)
	NewFFT(n).Transform(got)
	for k := range got {
		if cmplx.Abs(got[k]-want[k]) > 1e-9 {
			t.Fatalf("bin %d: %v want %v", k, got[k], want[k])
		}
	}
}

func tone(n int, f, fs float64) []complex64 {
	x := make([]complex64, n)
	for i := range x {
		s, c := math.Sincos(2 * math.Pi * f * float64(i) / fs)
		x[i] = complex(float32(c), float32(s))
	}
	return x
}

func TestSpectrumFindsToneAt0dB(t *testing.T) {
	const n, fs = 4096, 2_400_000.0
	s := NewSpectrum(n, BlackmanHarris)
	s.Add(tone(n, 300_000, fs))
	lin := s.Linear()
	best := 0
	for i := range lin {
		if lin[i] > lin[best] {
			best = i
		}
	}
	binHz := fs / float64(n)
	wantBin := n/2 + int(math.Round(300_000/binHz))
	if best != wantBin {
		t.Errorf("peak bin %d, want %d", best, wantBin)
	}
	if db := 10 * math.Log10(lin[best]); math.Abs(db) > 1 {
		t.Errorf("full-scale tone reads %.2f dB, want ~0", db)
	}
}

func TestFMDemodRecoversDeviation(t *testing.T) {
	// A carrier 3 kHz off centre reads +3k/5k = 0.6 after a 5 kHz-deviation discriminator.
	d := NewFMDemod(32_000, 5_000)
	out := d.Process(tone(1000, 3_000, 32_000), nil)
	if v := out[500]; math.Abs(float64(v)-0.6) > 0.01 {
		t.Errorf("got %.3f, want 0.6", v)
	}
}

func TestDecimatorKeepsInBandRejectsOutOfBand(t *testing.T) {
	fs := 128_000.0
	for _, tc := range []struct {
		f    float64
		pass bool
	}{{2_000, true}, {40_000, false}} {
		d := NewDecimator(4, 6_000, fs, 65)
		out := d.Process(tone(8192, tc.f, fs), nil)
		if len(out) < 2000 {
			t.Fatalf("decimated length %d", len(out))
		}
		p := Power(out[200:])
		if tc.pass && p < 0.9 || !tc.pass && p > 1e-3 {
			t.Errorf("tone %.0f Hz: power %.4f", tc.f, p)
		}
	}
}

func TestDecimateMaxKeepsNarrowPeak(t *testing.T) {
	lin := make([]float64, 1024)
	for i := range lin {
		lin[i] = 1e-10
	}
	lin[517] = 1
	out := make([]float64, 64)
	DecimateMaxDB(lin, out)
	if out[517*64/1024] != 0 {
		t.Errorf("peak lost: %v", out[517*64/1024])
	}
}

func TestDCBlockRemovesOffset(t *testing.T) {
	x := make([]float32, 16000)
	for i := range x {
		x[i] = 0.4 + 0.1*float32(math.Sin(2*math.Pi*1000*float64(i)/16000))
	}
	NewDCBlock(120, 16000).Process(x)
	if m := Mean(x[8000:]); math.Abs(m) > 0.005 {
		t.Errorf("DC left: %.4f", m)
	}
}
