package dsp

import (
	"math"
	"math/rand"
	"testing"
)

const vfs = 32_000.0

// fmBlock FM-modulates audio (Hz) onto a carrier of amplitude a in
// complex noise of unit total power, discriminates it (1.0 = 5 kHz).
func fmDisc(r *rand.Rand, devHz []float64, a float64) []float32 {
	x := make([]complex64, len(devHz))
	var ph float64
	s := math.Sqrt(0.5)
	for i, f := range devHz {
		ph += 2 * math.Pi * f / vfs
		x[i] = complex64(complex(a*math.Cos(ph)+r.NormFloat64()*s, a*math.Sin(ph)+r.NormFloat64()*s))
	}
	// the ±8 kHz channel filter the watch uses before the discriminator
	y := NewDecimator(1, 8_000, vfs, 65).Process(x, nil)
	return NewFMDemod(vfs, 5_000).Process(y, nil)
}

// quieting trains the squelch's idle reference on 1 s of noise (as the
// watch does between transmissions), then reports the mean and the worst
// 2-block average of d.
func quieting(r *rand.Rand, d []float32) (mean, worst float64) {
	ns := NewNoiseSquelch(vfs, 5_000, 4_000, 6_000)
	train := fmDisc(r, make([]float64, 32_000), 0)
	for i := 0; i+640 <= len(train); i += 640 {
		ns.Block(train[i:i+640], true)
	}
	n := 0
	prev := math.NaN()
	worst = -99
	for i := 640; i+640 <= len(d); i += 640 {
		v := ns.Block(d[i:i+640], false)
		mean += v
		n++
		if !math.IsNaN(prev) {
			worst = math.Max(worst, (v+prev)/2)
		}
		prev = v
	}
	return mean / float64(n), worst
}

func TestNoiseSquelch(t *testing.T) {
	r := rand.New(rand.NewSource(31))
	n := 5 * 32_000
	silent := make([]float64, n)
	voice := make([]float64, n)
	for i := range voice {
		voice[i] = 2_500 * math.Sin(2*math.Pi*700*float64(i)/vfs)
	}
	// in-band CNR in 12.5 kHz: carrier power a², noise 12.5/32 of 1
	cnr := func(db float64) float64 { return math.Sqrt(math.Pow(10, db/10) * 12_500 / vfs) }
	q0, w0 := quieting(r, fmDisc(r, silent, 0))
	q3, _ := quieting(r, fmDisc(r, voice, cnr(3)))
	q5, _ := quieting(r, fmDisc(r, voice, cnr(5)))
	q10, _ := quieting(r, fmDisc(r, voice, cnr(10)))
	q20, _ := quieting(r, fmDisc(r, silent, cnr(20)))
	t.Logf("quieting: noise only mean %.2f dB, worst 40 ms %.2f dB; voice at CNR 3 dB %.1f; 5 dB %.1f; 10 dB %.1f; bare carrier 20 dB %.1f", q0, w0, q3, q5, q10, q20)
	if math.Abs(q0) > 0.5 || w0 > 2 || q5 < 4 || q10 < 10 || q20 < 18 {
		t.Fatal("quieting out of range")
	}
}

func TestVoiceFeatures(t *testing.T) {
	r := rand.New(rand.NewSource(32))
	fs := 16_000.0
	vf := NewVoiceFeatures(fs)
	var ph float64
	var hv, fv float64
	for b := 0; b < 25; b++ { // 0.5 s of a voiced 140 Hz "ah"
		x := make([]float32, 320)
		for i := range x {
			ph += 2 * math.Pi * 140 / fs
			var v float64
			for h := 1; h <= 20; h++ {
				v += math.Sin(float64(h)*ph) / float64(h)
			}
			x[i] = float32(0.2 * v)
		}
		f := vf.Frame(x)
		if b > 2 {
			hv += f.Harmonic / 22
			fv += f.Flatness / 22
		}
	}
	vn := NewVoiceFeatures(fs)
	var hn, fnn float64
	for b := 0; b < 25; b++ {
		x := make([]float32, 320)
		for i := range x {
			x[i] = float32(r.NormFloat64() * 0.2)
		}
		f := vn.Frame(x)
		if b > 2 {
			hn += f.Harmonic / 22
			fnn += f.Flatness / 22
		}
	}
	t.Logf("voiced: harmonicity %.2f flatness %.2f; noise: harmonicity %.2f flatness %.2f", hv, fv, hn, fnn)
	if hv < 0.8 || fv > 0.3 || hn > 0.35 || fnn < 0.4 {
		t.Fatal("features don't separate voice from noise")
	}
}

func TestSyllabicShare(t *testing.T) {
	env := make([]float64, 200) // 2 s at 100 frames/s
	steady := make([]float64, 200)
	for i := range env {
		env[i] = math.Pow(0.6+0.5*math.Sin(2*math.Pi*4*float64(i)/100), 2)
		steady[i] = 1 + 0.01*math.Sin(float64(i))
	}
	if s := SyllabicShare(env, 100); s < 0.6 {
		t.Fatalf("4 Hz syllables: %v", s)
	}
	if s := SyllabicShare(steady, 100); s > 0.3 {
		t.Fatalf("steady: %v", s)
	}
}

func TestSubToneAndReverseBurst(t *testing.T) {
	fs := 1_000.0
	x := make([]float32, 1600)
	for i := range x {
		ph := 2 * math.Pi * 100 * float64(i) / fs
		if i >= 1200 {
			ph += math.Pi // a 180° reverse burst at 0.6 s
		}
		x[i] = float32(0.1*math.Sin(ph) + 0.05*math.Sin(2*math.Pi*290*float64(i)/fs))
	}
	if hz, _ := SubTone(x[:1100], fs); hz != 100 {
		t.Fatalf("tone %v", hz)
	}
	tt := NewToneTracker(100, fs)
	var js []float64
	at := -1
	for b := 0; b+20 <= len(x); b += 20 {
		j, _ := tt.Block(x[b : b+20])
		js = append(js, j)
		if len(js) > 5 {
			js = js[1:]
		}
		if at < 0 && tt.Reversed(js) {
			at = b + 20
		}
	}
	if at < 1200 || at > 1320 {
		t.Fatalf("reverse burst seen at sample %d, want just after 1200", at)
	}
}

func TestSubToneResolvesLowTones(t *testing.T) {
	fs := 1_000.0
	for _, f0 := range []float64{67.0, 69.3, 71.9} {
		x := make([]float32, 1200)
		for i := range x {
			x[i] = float32(0.1 * math.Sin(2*math.Pi*f0*float64(i)/fs))
		}
		if hz, _ := SubTone(x, fs); hz != f0 {
			t.Fatalf("%.1f Hz read as %.1f", f0, hz)
		}
	}
	// a DCS stream is not a CTCSS tone
	if hz, snr := SubTone(DCSWave(0o23, false, 2, fs, 0.1), fs); hz != 0 {
		t.Fatalf("DCS read as CTCSS %.1f Hz (%.1f dB)", hz, snr)
	}
}

func TestDCSDecode(t *testing.T) {
	fs := 1_000.0
	r := rand.New(rand.NewSource(61))
	for _, c := range []int{0o23, 0o114, 0o754} {
		for _, inv := range []bool{false, true} {
			x := DCSWave(c, inv, 2, fs, 0.1)
			for i := range x {
				x[i] += float32(r.NormFloat64() * 0.02)
			}
			res, ok := DCS(x, fs)
			found := ok && res.Inverted == inv && (res.Code == c || containsInt(res.Also, c))
			if !found {
				t.Fatalf("D%03o inv=%v decoded as %+v ok=%v", c, inv, res, ok)
			}
		}
	}
	tone := make([]float32, 2000)
	for i := range tone {
		tone[i] = float32(0.1 * math.Sin(2*math.Pi*67*float64(i)/fs))
	}
	if res, ok := DCS(tone, fs); ok {
		t.Fatalf("67 Hz tone decoded as %v", res)
	}
}

func containsInt(xs []int, v int) bool {
	for _, x := range xs {
		if x == v {
			return true
		}
	}
	return false
}
