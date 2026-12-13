package dsp

import (
	"math"
	"math/rand"
	"testing"
)

// synthetic "speech": a 150 Hz harmonic series, amplitude-modulated at 4 Hz
// with random syllable gaps
func fakeSpeech(n int, fs float64, r *rand.Rand) []float32 {
	x := make([]float32, n)
	env := 0.0
	for i := range x {
		t := float64(i) / fs
		if i%int(fs/8) == 0 {
			env = r.Float64()
		}
		var v float64
		for h := 1; h <= 20; h++ {
			v += math.Sin(2*math.Pi*150*float64(h)*t) / float64(h)
		}
		x[i] = float32(0.1 * v * env * (0.5 + 0.5*math.Sin(2*math.Pi*4*t)))
	}
	return x
}

func TestSTOI(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	fs := 16000.0
	x := fakeSpeech(int(4*fs), fs, r)
	if s := STOI(x, x, fs); s < 0.999 {
		t.Fatalf("identical: %.3f", s)
	}
	prev := 1.0
	for _, snr := range []float64{20, 5, -5, -15} {
		var px float64
		for _, v := range x {
			px += float64(v) * float64(v)
		}
		px /= float64(len(x))
		sd := math.Sqrt(px / math.Pow(10, snr/10))
		y := make([]float32, len(x))
		for i := range y {
			y[i] = x[i] + float32(sd*r.NormFloat64())
		}
		s := STOI(x, y, fs)
		t.Logf("SNR %+.0f dB: STOI %.3f  segSNR %.1f", snr, s, SegSNR(x, y, fs))
		if s >= prev {
			t.Fatalf("STOI should fall with SNR: %.3f at %v dB after %.3f", s, snr, prev)
		}
		prev = s
	}
}

func TestOMLSAReducesNoise(t *testing.T) {
	r := rand.New(rand.NewSource(2))
	fs := 16000.0
	x := fakeSpeech(int(5*fs), fs, r)
	y := make([]float32, len(x))
	for i := range y {
		y[i] = x[i] + float32(0.03*r.NormFloat64())
	}
	z, st := DefaultOMLSA(fs).Process(y)
	s0, s1 := STOI(x, y, fs), STOI(x, z, fs)
	g0, g1 := SegSNR(x, y, fs), SegSNR(x, z, fs)
	t.Logf("STOI %.3f → %.3f, segSNR %.1f → %.1f dB, %d frames", s0, s1, g0, g1, len(st.SpeechProb))
	if g1 <= g0 {
		t.Fatalf("segSNR didn't improve: %.1f → %.1f", g0, g1)
	}
}
