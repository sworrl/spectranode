package dsp

import (
	"math"
	"math/rand"
	"testing"
)

func TestE1(t *testing.T) {
	// Abramowitz & Stegun table 5.1
	for _, c := range []struct{ x, want float64 }{{0.1, 1.822923958}, {0.5, 0.5597735948}, {1, 0.2193839344}, {2, 0.04890051071}, {5, 0.001148295591}} {
		if got := E1(c.x); math.Abs(got-c.want) > 1e-8*math.Max(1, c.want) {
			t.Errorf("E1(%g) = %.10f, want %.10f", c.x, got, c.want)
		}
	}
}

// A syllable-gated vowel-like harmonic signal in white noise: log-MMSE
// should raise the SNR and pull noise-only stretches well down.
func TestLogMMSE(t *testing.T) {
	const fs = 16000
	rng := rand.New(rand.NewSource(3))
	n := fs * 4
	clean := make([]float64, n)
	for i := range clean {
		tt := float64(i) / fs
		gate := 0.0
		if math.Mod(tt, 0.5) < 0.25 && tt > 0.5 { // 4 Hz syllables, first 0.5 s silent
			gate = 1
		}
		for h := 1; h <= 8; h++ {
			clean[i] += gate * math.Sin(2*math.Pi*150*float64(h)*tt) / float64(h)
		}
	}
	var ps float64
	for _, v := range clean {
		ps += v * v
	}
	ps /= float64(n)
	sigma := math.Sqrt(ps / math.Pow(10, 5.0/10)) // 5 dB SNR overall
	noisy := make([]float32, n)
	for i := range noisy {
		noisy[i] = float32(clean[i] + sigma*rng.NormFloat64())
	}
	p := DefaultLogMMSE()
	p.Observation = 0
	out := p.Process(noisy)
	snr := func(y []float32) float64 {
		var s, e float64
		for i := fs / 2; i < n-fs/2; i++ {
			s += clean[i] * clean[i]
			d := float64(y[i]) - clean[i]
			e += d * d
		}
		return 10 * math.Log10(s/e)
	}
	in, got := snr(noisy), snr(out)
	t.Logf("SNR %.1f dB → %.1f dB", in, got)
	if got < in+4 {
		t.Errorf("log-MMSE gained %.1f dB, want ≥ 4", got-in)
	}
	// silence at the start: noise power drops
	var a, b float64
	for i := 600; i < fs/2-600; i++ {
		a += float64(noisy[i]) * float64(noisy[i])
		b += float64(out[i]) * float64(out[i])
	}
	if d := 10 * math.Log10(a/b); d < 10 {
		t.Errorf("noise-only stretch down %.1f dB, want ≥ 10", d)
	} else {
		t.Logf("noise-only stretch down %.1f dB", d)
	}
}

func TestHighPass2(t *testing.T) {
	const fs = 16000
	resp := func(f float64) float64 {
		b := NewHighPass2(250, fs)
		x := make([]float32, fs)
		for i := range x {
			x[i] = float32(math.Sin(2 * math.Pi * f * float64(i) / fs))
		}
		b.Process(x)
		var p float64
		for _, v := range x[fs/2:] {
			p += float64(v) * float64(v)
		}
		return 10 * math.Log10(p/float64(fs/2)/0.5)
	}
	if g := resp(250); math.Abs(g+3) > 0.3 {
		t.Errorf("250 Hz: %.2f dB, want −3", g)
	}
	if g := resp(100); g > -15 {
		t.Errorf("100 Hz (CTCSS): %.1f dB, want < −15", g)
	}
	if g := resp(1000); math.Abs(g) > 0.3 {
		t.Errorf("1 kHz: %.2f dB, want 0", g)
	}
}

// one minute of 16 kHz audio
func BenchmarkLogMMSEMinute(b *testing.B) {
	rng := rand.New(rand.NewSource(1))
	x := make([]float32, 16000*60)
	for i := range x {
		x[i] = float32(0.1 * rng.NormFloat64())
	}
	p := DefaultLogMMSE()
	for i := 0; i < b.N; i++ {
		p.Process(x)
	}
}
