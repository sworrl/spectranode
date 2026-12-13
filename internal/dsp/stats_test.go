package dsp

import (
	"math"
	"math/rand"
	"testing"
)

func near(t *testing.T, what string, got, want, tol float64) {
	t.Helper()
	if math.IsNaN(got) || math.Abs(got-want) > tol {
		t.Errorf("%s = %.5g, want %.5g ± %.2g", what, got, want, tol)
	}
}

// The textbook figures (Harris 1978) for the two windows the scanner uses.
func TestWindowConstants(t *testing.T) {
	h := Window(Hann, 4096)
	near(t, "Hann ENBW", h.ENBWBins, 1.5, 0.001)
	near(t, "Hann coherent gain", h.CoherentGain, 0.5, 0.001)
	near(t, "Hann scalloping", h.ScallopDB, 1.42, 0.01)
	b := Window(BlackmanHarris, 4096)
	near(t, "BH4 ENBW", b.ENBWBins, 2.0044, 0.001)
	near(t, "BH4 coherent gain", b.CoherentGain, 0.35875, 0.001)
	near(t, "BH4 scalloping", b.ScallopDB, 0.83, 0.01)
	near(t, "processing gain 4096 complex", ProcessingGainDB(4096, true), 36.12, 0.01)
	near(t, "processing gain 4096 real", ProcessingGainDB(4096, false), 33.11, 0.01)
}

// Parseval: the FFT keeps energy, Σ|x|² = Σ|X|²/N.
func TestParseval(t *testing.T) {
	n := 1024
	r := rand.New(rand.NewSource(1))
	x := make([]complex128, n)
	var et float64
	for i := range x {
		x[i] = complex(r.NormFloat64(), r.NormFloat64())
		et += real(x[i])*real(x[i]) + imag(x[i])*imag(x[i])
	}
	NewFFT(n).Transform(x)
	var ef float64
	for _, v := range x {
		ef += real(v)*real(v) + imag(v)*imag(v)
	}
	near(t, "Σ|X|²/N ÷ Σ|x|²", ef/float64(n)/et, 1, 1e-9)
}

// A tone in noise: the right bin (to a fraction of one), its level, the
// floor and the SNR the processing gain predicts.
func TestToneBinLevelAndSNR(t *testing.T) {
	const n, fs = 4096, 1_024_000.0
	const f0 = 100_000 + 0.3*fs/n // 0.3 of a bin off centre
	amp := 0.1                    // -20 dBFS
	sigma := 0.01                 // noise per I and Q: total -37 dBFS
	r := rand.New(rand.NewSource(2))
	s := NewSpectrum(n, BlackmanHarris)
	for k := 0; k < 64; k++ {
		x := make([]complex64, n)
		for i := range x {
			ph := 2 * math.Pi * f0 * float64(k*n+i) / fs
			x[i] = complex(float32(amp*math.Cos(ph)+sigma*r.NormFloat64()), float32(amp*math.Sin(ph)+sigma*r.NormFloat64()))
		}
		s.Alpha = 1 / float64(k+1)
		s.Add(x)
	}
	lin := s.Linear()
	pos, pk := PeakInterp(lin, 0, n)
	binHz := fs / n
	near(t, "peak frequency (Hz)", (pos-n/2)*binHz, f0, 0.05*binHz)
	// Level after scalloping at 0.3 bin is within 0.4 dB of -20.
	near(t, "peak level (dBFS)", pk, -20, 0.4)
	// Floor per bin: total noise power less 10·log10(N) plus ENBW.
	noise := 2 * sigma * sigma
	wantFloor := DB(noise) - 10*math.Log10(n) + 10*math.Log10(Window(BlackmanHarris, n).ENBWBins)
	floor := Median(lin)
	// 64 averages: the median sits within a few tenths of a dB of the mean.
	near(t, "floor (dBFS/bin)", DB(floor), wantFloor, 0.3)
	near(t, "bin SNR (dB)", pk-DB(floor), -20-wantFloor, 0.6)
}

func TestOccupiedBandwidth(t *testing.T) {
	lin := make([]float64, 1000)
	for i := range lin {
		lin[i] = 1e-6
	}
	for i := 450; i < 550; i++ { // flat 100-bin signal
		lin[i] += 1
	}
	b := Band(lin, 10, 1e-6, 300, 700)
	near(t, "OBW of a 100-bin rectangle (Hz)", b.OBWHz, 990, 2)
	near(t, "centroid (Hz)", b.CentroidHz, -5, 0.5) // bins 450..549 centre on 499.5, DC is 500
	near(t, "excess (dB)", b.ExcessDB, DB(100+400e-6)-DB(400e-6), 0.01)
}

// Imbalance: generate a tone with known gain and phase errors and check the
// blind estimate and the image it predicts against the image the FFT sees.
func TestIQImbalanceAndImage(t *testing.T) {
	const n, fs = 8192, 1_024_000.0
	g, phi := 1.1, 3*math.Pi/180
	r := rand.New(rand.NewSource(3))
	x := make([]complex64, 64*n) // the blind estimate's spread is about 1/√N radians
	var acc IQAccum
	for i := range x {
		// Wideband circular noise plus a tone, then the imbalance: Q' = g(Q cos φ + I sin φ).
		ph := 2 * math.Pi * 150_000 * float64(i) / fs
		I := 0.2*math.Cos(ph) + 0.05*r.NormFloat64()
		Q := 0.2*math.Sin(ph) + 0.05*r.NormFloat64()
		x[i] = complex(float32(I), float32(g*(Q*math.Cos(phi)+I*math.Sin(phi))))
	}
	acc.AddIQ(x)
	st := acc.Stats()
	near(t, "gain imbalance (dB)", st.GainImbDB, -20*math.Log10(g), 0.05)
	near(t, "phase imbalance (deg)", st.PhaseImbDeg, 3, 0.15)
	want, _ := ImageRejection(g, phi)
	near(t, "image rejection estimate (dB)", st.ImageRejDB, want, 0.5)
	s := NewSpectrum(n, BlackmanHarris)
	for k := 0; k < 64; k++ {
		s.Alpha = 1 / float64(k+1)
		s.Add(x[k*n : (k+1)*n])
	}
	lin := s.Linear()
	k := int(math.Round(150_000 / (fs / n)))
	measured := DB(lin[n/2+k]) - DB(lin[n/2-k])
	near(t, "image the FFT sees (dB)", measured, want, 0.5)
}

func TestFreqHistOffsetAndDeviation(t *testing.T) {
	const fs = 32_000.0
	h := NewFreqHist(25, 20_000)
	// FM: carrier 1.2 kHz off, 1 kHz tone at 3 kHz peak deviation; the
	// mixer had already removed 1 kHz, so offsetHz = 1000 restores it.
	var ph float64
	x := make([]complex64, 64000)
	for i := range x {
		f := 200 + 3000*math.Sin(2*math.Pi*1000*float64(i)/fs)
		ph += 2 * math.Pi * f / fs
		x[i] = complex(float32(math.Cos(ph)), float32(math.Sin(ph)))
	}
	h.Add(x, fs, 1000)
	near(t, "carrier offset (Hz)", h.Mean(), 1200, 5)
	rms, pk := h.Deviation(0.99)
	near(t, "RMS deviation (Hz)", rms, 3000/math.Sqrt2, 30)
	near(t, "99% deviation (Hz)", pk, 3000, 40)
}

func TestQuantizeRoundTrip(t *testing.T) {
	db := []float64{-100, -73.2, -20, 5}
	b, step := Quantize(db, -100, -20)
	for i, v := range db[:3] {
		near(t, "dequantised", -100+float64(b[i])*step, v, step/2+1e-9)
	}
	if b[3] != 255 {
		t.Errorf("above range should clamp to 255, got %d", b[3])
	}
}
