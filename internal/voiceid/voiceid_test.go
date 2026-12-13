package voiceid

import (
	"math"
	"math/rand"
	"testing"
)

// harmonic speech-like test tone: F0 with harmonics, the fundamental
// removed (as the radio's 300 Hz high-pass nearly does)
func harmonics(f0, secs float64) []float32 {
	n := int(secs * Rate)
	x := make([]float32, n)
	for i := range x {
		t := float64(i) / Rate
		var s float64
		for h := 3; h*int(f0) < 3000; h++ {
			s += math.Sin(2*math.Pi*f0*float64(h)*t) / float64(h)
		}
		x[i] = float32(0.3 * s)
	}
	return x
}

func TestYINMissingFundamental(t *testing.T) {
	for _, f0 := range []float64{95, 120, 210} {
		x := half(harmonics(f0, 0.2))
		T, ap := yin(x, 100)
		got := float64(yinRate) / T
		if math.Abs(got-f0) > 2 || ap > 0.15 {
			t.Errorf("F0 %v: got %.1f Hz (aperiodicity %.2f)", f0, got, ap)
		}
	}
}

func TestBurgFormants(t *testing.T) {
	// all-pole process with resonances at 500, 1500 and 2500 Hz
	rng := rand.New(rand.NewSource(1))
	var poles []complex128
	for _, f := range []float64{500, 1500, 2500} {
		r, w := 0.97, 2*math.Pi*f/yinRate
		poles = append(poles, complex(r*math.Cos(w), r*math.Sin(w)))
	}
	// A(z) = Π (1 − p z⁻¹)(1 − p* z⁻¹)
	a := []float64{1}
	for _, p := range poles {
		c := []float64{1, -2 * real(p), real(p)*real(p) + imag(p)*imag(p)}
		na := make([]float64, len(a)+2)
		for i := range a {
			for j := range c {
				na[i+j] += a[i] * c[j]
			}
		}
		a = na
	}
	x := make([]float64, 400)
	for n := range x {
		v := rng.NormFloat64()
		for k := 1; k < len(a) && n-k >= 0; k++ {
			v -= a[k] * x[n-k]
		}
		x[n] = v
	}
	fm := formants(burg(x[200:], 6))
	for i, want := range []float64{500, 1500, 2500} {
		if math.Abs(fm[i]-want) > 60 {
			t.Errorf("F%d = %.0f Hz, want %.0f", i+1, fm[i], want)
		}
	}
}

func gaussFrames(rng *rand.Rand, n int, mu, sd float64, corr float64) [][]float32 {
	out := make([][]float32, n)
	for t := range out {
		v := make([]float32, Dim)
		c := rng.NormFloat64()
		for d := range v {
			v[d] = float32(mu + sd*(rng.NormFloat64()+corr*c*float64(d%3)))
		}
		out[t] = v
	}
	return out
}

func TestUBMAndLLR(t *testing.T) {
	// six "sounds" everyone makes, and six speakers who each say all of
	// them a little differently (a fixed offset on every sound, as a
	// longer or shorter vocal tract shifts every vowel). A model adapted
	// on speaker 0 should prefer new speaker-0 frames over speaker 1's.
	rng := rand.New(rand.NewSource(2))
	sounds := make([][]float64, 6)
	for i := range sounds {
		sounds[i] = make([]float64, Dim)
		for d := range sounds[i] {
			sounds[i][d] = rng.NormFloat64() * 2
		}
	}
	spk := func(s, n int) [][]float32 {
		off := rand.New(rand.NewSource(int64(100 + s)))
		sh := make([]float64, Dim)
		for d := range sh {
			sh[d] = off.NormFloat64() * 0.4
		}
		out := make([][]float32, n)
		for i := range out {
			c := sounds[rng.Intn(len(sounds))]
			v := make([]float32, Dim)
			for d := range v {
				v[d] = float32(c[d] + sh[d] + 0.6*rng.NormFloat64())
			}
			out[i] = v
		}
		return out
	}
	var all [][]float32
	for s := 0; s < 6; s++ {
		all = append(all, spk(s, 1000)...)
	}
	g := TrainUBM(all, 8, 8)
	mu := g.Adapt(g.Stats(spk(0, 300)))
	la, lb := g.LLR(spk(0, 300), mu), g.LLR(spk(1, 300), mu)
	if la <= 0.1 || lb >= la-0.2 {
		t.Errorf("LLR same %.2f (want > 0.1), other %.2f (want well below)", la, lb)
	}
}

func TestBICChange(t *testing.T) {
	rng := rand.New(rand.NewSource(3))
	one := append(gaussFrames(rng, 300, 0, 1, 0), gaussFrames(rng, 300, 0, 1, 0)...)
	if c := Changes(one); len(c) != 0 {
		t.Errorf("one speaker: changes at %v", c)
	}
	two := append(gaussFrames(rng, 300, 0, 1, 0), gaussFrames(rng, 300, 0, 1, 1.5)...)
	c := Changes(two)
	if len(c) != 1 || c[0] < 270 || c[0] > 330 {
		t.Errorf("two speakers split at 300: changes %v", c)
	}
	items := []Gauss{GaussOf(two[:150]), GaussOf(two[150:300]), GaussOf(two[300:450]), GaussOf(two[450:])}
	lab := Cluster(items, nil, nil, 0)
	if lab[0] != lab[1] || lab[2] != lab[3] || lab[0] == lab[2] {
		t.Errorf("clusters %v, want [0 0 1 1]", lab)
	}
	// a cannot-link keeps two same-sounding turns apart
	lab = Cluster(items, nil, func(i, j int) bool { return i+j == 1 }, 0)
	if lab[0] == lab[1] {
		t.Errorf("cannot-link ignored: %v", lab)
	}
}

func TestCalib(t *testing.T) {
	same := []float64{2, 3, 2.5, 4, 3.2, 1.8}
	diff := []float64{-1, 0, 0.5, -0.3, 0.2, 1}
	c := FitCalib(same, diff, DefaultCalib)
	if c.A <= 0 || c.Prob(3) < 0.8 || c.Prob(-0.5) > 0.2 {
		t.Errorf("calib %+v: p(3)=%.2f p(-0.5)=%.2f", c, c.Prob(3), c.Prob(-0.5))
	}
	if e, _ := EER(same, diff); e > 0.2 {
		t.Errorf("EER %.2f", e)
	}
}

func TestExtractShape(t *testing.T) {
	// 1 s of a voiced tone at 140 Hz with a 1 s gap of quiet noise
	rng := rand.New(rand.NewSource(4))
	x := harmonics(140, 2)
	for i := Rate; i < 2*Rate; i++ {
		x[i] = float32(0.001 * rng.NormFloat64())
	}
	f := Extract(x)
	if len(f.Frames) < MinFrames || len(f.Frames) > 120 {
		t.Fatalf("%d speech frames of %d, want about 100", len(f.Frames), f.All)
	}
	if math.Abs(f.Pros.F0Med-140) > 4 {
		t.Errorf("F0 %.0f, want 140", f.Pros.F0Med)
	}
	for _, v := range f.Frames {
		if len(v) != Dim {
			t.Fatal("frame size")
		}
	}
}

func TestEncodeRoundTrip(t *testing.T) {
	rng := rand.New(rand.NewSource(5))
	fr := gaussFrames(rng, 50, 0, 2, 0)
	got, err := Decode(Encode(fr))
	if err != nil || len(got) != len(fr) {
		t.Fatal(err, len(got))
	}
	var worst float64
	for i := range fr {
		for d := range fr[i] {
			worst = math.Max(worst, math.Abs(float64(fr[i][d]-got[i][d])))
		}
	}
	if worst > 0.05 { // max |x| ≈ 7, step 7/127
		t.Errorf("round trip error %.3f", worst)
	}
}
