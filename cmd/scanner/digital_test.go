package main

import (
	"math"
	"math/rand"
	"testing"
)

// fmIQ frequency-modulates audio (Hz of deviation per sample) at 32 kS/s
// and adds noise for the given in-band SNR (12.5 kHz).
func fmIQ(r *rand.Rand, devHz []float64, snrDB float64) []complex64 {
	x := make([]complex64, len(devHz))
	var ph float64
	sigma := math.Sqrt(math.Pow(10, -snrDB/10) / 12_500 * digiRate / 2)
	for i, f := range devHz {
		ph += 2 * math.Pi * f / digiRate
		x[i] = complex64(complex(math.Cos(ph)+r.NormFloat64()*sigma, math.Sin(ph)+r.NormFloat64()*sigma))
	}
	return x
}

// speechLike: a voiced source with drifting pitch (90–220 Hz) and its
// harmonics through a crude formant tilt, gated into 150–400 ms syllables.
func speechLike(r *rand.Rand, n int) []float64 {
	out := make([]float64, n)
	var ph float64
	pitch := 140.0
	on := true
	left := 0
	for i := range out {
		if left <= 0 {
			on = !on || r.Float64() < 0.3
			left = int((0.15 + 0.25*r.Float64()) * digiRate)
		}
		left--
		pitch += r.NormFloat64() * 0.3
		pitch = math.Max(90, math.Min(220, pitch))
		ph += 2 * math.Pi * pitch / digiRate
		var v float64
		for h := 1; h <= 20; h++ {
			v += math.Sin(float64(h)*ph) / float64(h)
		}
		if !on {
			v *= 0.05
		}
		out[i] = 2_000 * v
	}
	return out
}

func symbols(r *rand.Rand, n int, rate float64, levels []float64) []float64 {
	out := make([]float64, n)
	sps := digiRate / rate
	cur, sym := 0.0, -1
	for i := range out {
		if k := int(float64(i) / sps); k != sym {
			sym, cur = k, levels[r.Intn(len(levels))]
		}
		out[i] = cur
	}
	// a little smoothing, like a transmitter's filter
	sm := make([]float64, n)
	k := int(sps / 4)
	for i := range sm {
		var a float64
		for j := -k; j <= k; j++ {
			a += out[min(max(i+j, 0), n-1)]
		}
		sm[i] = a / float64(2*k+1)
	}
	return sm
}

func TestClassifyVoiceIsNotDigital(t *testing.T) {
	r := rand.New(rand.NewSource(21))
	for _, snr := range []float64{30, 15} {
		res := analyseTap(fmIQ(r, speechLike(r, 6*32_000), snr), 462_562_500, "frs")
		if res.dig != nil {
			t.Fatalf("speech at %.0f dB classified as %+v", snr, *res.dig)
		}
	}
}

func TestClassifyCTCSSOnVoice(t *testing.T) {
	r := rand.New(rand.NewSource(22))
	v := speechLike(r, 4*32_000)
	for i := range v {
		v[i] += 500 * math.Sin(2*math.Pi*103.5*float64(i)/digiRate)
	}
	res := analyseTap(fmIQ(r, v, 25), 462_562_500, "frs")
	if res.dig != nil || res.ctcss != 103.5 {
		t.Fatalf("ctcss %v, digital %+v", res.ctcss, res.dig)
	}
}

func TestClassifyPOCSAG(t *testing.T) {
	r := rand.New(rand.NewSource(23))
	res := analyseTap(fmIQ(r, symbols(r, 3*32_000, 1200, []float64{-4500, 4500}), 20), 152_007_500, "business")
	if res.dig == nil || res.dig.Family != "pocsag" || res.dig.SymbolRate != 1200 {
		t.Fatalf("%+v", res.dig)
	}
}

func TestClassifyAFSK1200(t *testing.T) {
	r := rand.New(rand.NewSource(24))
	n := 3 * 32_000
	bits := symbols(r, n, 1200, []float64{1200, 2200}) // tone frequency per bit
	dev := make([]float64, n)
	var ph float64
	for i := range dev {
		ph += 2 * math.Pi * bits[i] / digiRate
		dev[i] = 3_000 * math.Sin(ph)
	}
	res := analyseTap(fmIQ(r, dev, 20), 144_390_000, "aprs")
	if res.dig == nil || res.dig.Family != "afsk1200" {
		t.Fatalf("%+v", res.dig)
	}
}

func TestClassifyDTMF(t *testing.T) {
	r := rand.New(rand.NewSource(25))
	var dev []float64
	for _, k := range [][2]float64{{697, 1209}, {770, 1336}, {852, 1477}} {
		for i := 0; i < 3_200; i++ {
			tt := float64(i) / digiRate
			dev = append(dev, 1_500*(math.Sin(2*math.Pi*k[0]*tt)+math.Sin(2*math.Pi*k[1]*tt)))
		}
		dev = append(dev, make([]float64, 3_200)...)
	}
	dev = append(dev, make([]float64, 16_000)...)
	res := analyseTap(fmIQ(r, dev, 25), 146_520_000, "ham_simplex")
	if res.dig == nil || res.dig.Family != "dtmf" || res.dtmf != "159" {
		t.Fatalf("dtmf %q, %+v", res.dtmf, res.dig)
	}
}

func TestClassifyGMSK4800(t *testing.T) {
	r := rand.New(rand.NewSource(26))
	res := analyseTap(fmIQ(r, symbols(r, 4*32_000, 4800, []float64{-1200, 1200}), 25), 145_670_000, "ham_repeater")
	if res.dig == nil || res.dig.Family != "fsk2" {
		t.Fatalf("%+v", res.dig)
	}
}
