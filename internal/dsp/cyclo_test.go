package dsp

import (
	"math"
	"math/rand"
	"testing"
)

// fskIQ makes a Gaussian-filtered FSK signal: random symbols from levels
// (Hz of deviation) at rs symbols/s, filtered with time-bandwidth bt,
// frequency-modulated onto a unit carrier at offHz.
func fskIQ(r *rand.Rand, n int, fs, rs float64, levels []float64, bt, offHz float64) []complex64 {
	sps := fs / rs
	freq := make([]float64, n)
	for i := range freq {
		freq[i] = levels[0]
	}
	sym := -1
	var cur float64
	for i := range freq {
		if k := int(float64(i) / sps); k != sym {
			sym = k
			cur = levels[r.Intn(len(levels))]
		}
		freq[i] = cur
	}
	sig := math.Sqrt(math.Ln2) / (2 * math.Pi * bt) * sps
	half := int(3 * sig)
	g := make([]float64, 2*half+1)
	var gs float64
	for i := range g {
		x := float64(i - half)
		g[i] = math.Exp(-x * x / (2 * sig * sig))
		gs += g[i]
	}
	x := make([]complex64, n)
	var ph float64
	for i := range x {
		var f float64
		for j, w := range g {
			k := min(max(i+j-half, 0), n-1)
			f += freq[k] * w
		}
		f = f/gs + offHz
		ph += 2 * math.Pi * f / fs
		x[i] = complex64(complex(math.Cos(ph), math.Sin(ph)))
	}
	return x
}

// addNoise adds complex noise so the in-band SNR (signal power over noise
// power in bwHz) is snrDB, for a unit-power signal sampled at fs.
func addNoise(r *rand.Rand, x []complex64, fs, bwHz, snrDB float64) {
	n0 := math.Pow(10, -snrDB/10) / bwHz // noise density
	sigma := math.Sqrt(n0 * fs / 2)
	for i := range x {
		x[i] += complex64(complex(r.NormFloat64()*sigma, r.NormFloat64()*sigma))
	}
}

func TestSymbolRateLineC4FM(t *testing.T) {
	r := rand.New(rand.NewSource(5))
	fs := 32_000.0
	x := fskIQ(r, 4*32_000, fs, 4800, []float64{-1800, -600, 600, 1800}, 0.5, 0)
	addNoise(r, x, fs, 12_500, 15)
	ls, _ := SymbolRateLines(InstFreq(x, fs), fs, 300, 10_000)
	if len(ls) == 0 || math.Abs(ls[0].Hz-4800) > 10 {
		t.Fatalf("lines %v", ls[:min(3, len(ls))])
	}
	t.Logf("C4FM 4800 at 15 dB: line %.1f Hz, %.1f dB over its neighbours", ls[0].Hz, ls[0].SNRdB)
}

func TestSymbolRateLinePOCSAG1200(t *testing.T) {
	r := rand.New(rand.NewSource(6))
	fs := 32_000.0
	x := fskIQ(r, 2*32_000, fs, 1200, []float64{-4500, 4500}, 1.0, 300)
	addNoise(r, x, fs, 12_500, 12)
	ls, _ := SymbolRateLines(InstFreq(x, fs), fs, 300, 10_000)
	if len(ls) == 0 || math.Abs(ls[0].Hz-1200) > 5 {
		t.Fatalf("lines %v", ls[:min(3, len(ls))])
	}
}

// Below the squelch: sweep the in-band SNR of a DMR-like 4FSK signal and
// find where each detector sees the 4800 Hz symbol line in 4 s of IQ. The
// channel power excess an energy squelch sees is 10·log10(1+SNR).
func TestCyclicVersusEnergySweep(t *testing.T) {
	fs := 32_000.0
	n := 4 * 32_000
	lags := []int{2, 3, 4}
	pre := func(x []complex64) []complex64 { // the signal's own bandwidth, ±5 kHz
		return NewDecimator(1, 5_000, fs, 63).Process(x, nil)
	}
	cycAt := func(x []complex64) float64 {
		s, bin := CyclicSpectrum(pre(x), fs, lags)
		ls := LineSearch(s, bin, -float64(len(s)/2)*bin, 4790, 4810, 2, 64, -99)
		if len(ls) == 0 {
			return 0
		}
		return ls[0].SNRdB
	}
	discAt := func(x []complex64) float64 {
		ls, _ := SymbolRateLines(InstFreq(pre(x), fs), fs, 4790, 4810)
		if len(ls) == 0 {
			return 0
		}
		return ls[0].SNRdB
	}
	r := rand.New(rand.NewSource(7))
	nz := make([]complex64, n)
	addNoise(r, nz, fs, 12_500, 0)
	noiseCyc, noiseDisc := cycAt(nz), discAt(nz)
	firstCyc, firstDisc := 99.0, 99.0
	for snr := 12.0; snr >= -6; snr -= 3 {
		x := fskIQ(r, n, fs, 4800, []float64{-1944, -648, 648, 1944}, 0.5, 1_000)
		addNoise(r, x, fs, 12_500, snr)
		c, d := cycAt(x), discAt(x)
		t.Logf("in-band SNR %+5.1f dB (energy excess %.1f dB): cyclic line %5.1f dB, discriminator line %5.1f dB", snr, 10*math.Log10(1+math.Pow(10, snr/10)), c, d)
		if c >= 13 {
			firstCyc = snr
		}
		if d >= 13 {
			firstDisc = snr
		}
	}
	t.Logf("noise alone: cyclic %.1f dB, discriminator %.1f dB; detected (≥13 dB) down to cyclic %.0f dB, discriminator %.0f dB", noiseCyc, noiseDisc, firstCyc, firstDisc)
	if noiseCyc >= 13 || noiseDisc >= 13 {
		t.Fatal("false line on noise")
	}
	if math.Min(firstCyc, firstDisc) > 3 {
		t.Fatalf("no detection at or below +3 dB in-band SNR (cyclic %v, disc %v)", firstCyc, firstDisc)
	}
}

// x⁴ of QPSK collapses the modulation to a line at four times the
// carrier offset; x² doesn't.
func TestPowerLineQPSK(t *testing.T) {
	r := rand.New(rand.NewSource(8))
	fs, rs, off := 32_000.0, 4_000.0, 700.0
	n := 32_000
	x := make([]complex64, n)
	sps := int(fs / rs)
	var ph float64
	var sym complex128
	for i := range x {
		if i%sps == 0 {
			sym = complex128(complex(math.Sqrt2/2*float64(2*r.Intn(2)-1), math.Sqrt2/2*float64(2*r.Intn(2)-1)))
		}
		ph += 2 * math.Pi * off / fs
		x[i] = complex64(sym * complex(math.Cos(ph), math.Sin(ph)))
	}
	addNoise(r, x, fs, rs, 10)
	l4 := PowerLine(x, fs, 4)
	l2 := PowerLine(x, fs, 2)
	if math.Abs(l4.Hz-4*off) > 5 || l4.SNRdB < 20 || l2.SNRdB > l4.SNRdB-10 {
		t.Fatalf("x⁴ %v, x² %v", l4, l2)
	}
}

func TestSpectralKurtosisFlagsImpulses(t *testing.T) {
	r := rand.New(rand.NewSource(9))
	x := make([]complex64, 64*256)
	addNoise(r, x, 1, 1, 0)
	sk := SpectralKurtosis(x, 256)
	if m := Median(sk); math.Abs(m) > 0.3 {
		t.Fatalf("noise SK %v", m)
	}
	for i := 0; i < len(x); i += 2000 { // a click every 2000 samples
		x[i] += 40
	}
	sk = SpectralKurtosis(x, 256)
	if m := Median(sk); m < 1 {
		t.Fatalf("impulsive SK %v", m)
	}
}
