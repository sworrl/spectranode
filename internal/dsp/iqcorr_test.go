package dsp

import (
	"math"
	"math/cmplx"
	"math/rand"
	"testing"
)

func tonePowerAtBin(spec []complex128, bin int) float64 {
	n := len(spec)
	idx := ((bin % n) + n) % n
	v := spec[idx]
	return real(v)*real(v) + imag(v)*imag(v)
}

func TestIQCorrectorRemovesDCAndImage(t *testing.T) {
	const (
		fs    = 1_024_000.0
		n     = 4096
		kTone = 800 // +200 kHz exactly on bin
	)
	gErr := 1.10 // +10% Q gain imbalance
	phi := 5.0 * math.Pi / 180.0
	dcI, dcQ := 0.05, -0.04

	// FFT before and after correction
	rawFFT := NewFFT(n)
	corFFT := NewFFT(n)
	win := MakeWindow(BlackmanHarris, n)
	var beforeDC, beforeSig, beforeImg float64
	var afterDC, afterSig, afterImg float64

	corr := NewIQCorrector()
	rng := rand.New(rand.NewSource(42))

	phase := 0.0
	dPhi := 2 * math.Pi * float64(kTone) / float64(n)
	block := make([]complex64, n)
	for blk := 0; blk < 30; blk++ {
		for i := 0; i < n; i++ {
			// Ideal complex tone at +kTone + slight circular noise
			ci := 0.25*math.Cos(phase) + rng.NormFloat64()*0.005
			cq := 0.25*math.Sin(phase) + rng.NormFloat64()*0.005
			phase += dPhi
			// Inject I/Q gain + phase error + DC offset
			bi := ci + dcI
			bq := (cq*math.Cos(phi)+ci*math.Sin(phi))*gErr + dcQ
			block[i] = complex(float32(bi), float32(bq))
		}
		if blk == 29 {
			buf := make([]complex128, n)
			for i := 0; i < n; i++ {
				buf[i] = complex(float64(real(block[i]))*win[i], float64(imag(block[i]))*win[i])
			}
			rawFFT.Transform(buf)
			beforeDC = DB(tonePowerAtBin(buf, 0))
			beforeSig = DB(tonePowerAtBin(buf, kTone))
			beforeImg = DB(tonePowerAtBin(buf, -kTone))
		}
		corr.Process(block, 0)
		if blk == 29 {
			buf := make([]complex128, n)
			for i := 0; i < n; i++ {
				buf[i] = complex(float64(real(block[i]))*win[i], float64(imag(block[i]))*win[i])
			}
			corFFT.Transform(buf)
			afterDC = DB(tonePowerAtBin(buf, 0))
			afterSig = DB(tonePowerAtBin(buf, kTone))
			afterImg = DB(tonePowerAtBin(buf, -kTone))
		}
	}

	dcDrop := beforeDC - afterDC
	imgRejBefore := beforeSig - beforeImg
	imgRejAfter := afterSig - afterImg
	imgImprove := imgRejAfter - imgRejBefore

	if dcDrop < 25 {
		t.Fatalf("expected DC spike drop >= 25 dB, got %.1f dB (before=%.1f, after=%.1f)", dcDrop, beforeDC, afterDC)
	}
	if imgImprove < 20 {
		t.Fatalf("expected image rejection improvement >= 20 dB, got %.1f dB (before=%.1f dB, after=%.1f dB)", imgImprove, imgRejBefore, imgRejAfter)
	}
	st := corr.Stats()
	if !st.Active || math.Abs(st.DCI-dcI) > 0.005 || math.Abs(st.DCQ-dcQ) > 0.005 {
		t.Fatalf("unexpected IQCorrector stats: %+v", st)
	}
}

func TestIQCorrectorGuardsClipping(t *testing.T) {
	corr := NewIQCorrector()
	block := make([]complex64, 512)
	for i := range block {
		block[i] = complex(0.9, -0.8) // constant + imbalanced if covariance updated
	}
	corr.Process(block, 0.05) // > 1% clip fraction
	st := corr.Stats()
	if st.Active {
		t.Fatalf("expected imbalance compensation inactive during clipping, got active=%v", st.Active)
	}
	var sum float64
	for _, v := range block {
		sum += cmplx.Abs(complex128(v))
	}
	if sum/float64(len(block)) > 1e-4 {
		t.Fatalf("expected DC removed even when clipping, residual mean abs=%g", sum/float64(len(block)))
	}
}

func TestNoiseBlankerSuppressesImpulsesPreservesFM(t *testing.T) {
	const (
		fs  = 32_000.0
		n   = 640
		dev = 5_000.0
	)
	iqClean := make([]complex64, n)
	ph := 0.0
	for i := 0; i < n; i++ {
		// 1 kHz FM modulation at +-3 kHz deviation
		instF := 3_000.0 * math.Sin(2*math.Pi*1000*float64(i)/fs)
		ph += 2 * math.Pi * instF / fs
		iqClean[i] = complex(float32(0.4*math.Cos(ph)), float32(0.4*math.Sin(ph)))
	}

	nb := NewNoiseBlanker(6.0)
	cleanCopy := append([]complex64(nil), iqClean...)
	if b := nb.Process(cleanCopy); b != 0 {
		t.Fatalf("expected 0 impulses blanked on clean FM carrier, got %d", b)
	}

	// Inject 5 impulse spikes at 8x amplitude
	iqNoisy := append([]complex64(nil), iqClean...)
	spikes := []int{50, 140, 260, 410, 560}
	for _, idx := range spikes {
		iqNoisy[idx] = complex(-3.2, 3.2)
	}

	fmRef := NewFMDemod(fs, dev)
	fmNoisy := NewFMDemod(fs, dev)
	fmBlanked := NewFMDemod(fs, dev)

	pcmRef := fmRef.Process(iqClean, nil)
	pcmNoisy := fmNoisy.Process(iqNoisy, nil)

	iqFixed := append([]complex64(nil), iqNoisy...)
	blanked := nb.Process(iqFixed)
	if blanked < len(spikes) {
		t.Fatalf("expected >= %d spikes blanked, got %d", len(spikes), blanked)
	}
	pcmFixed := fmBlanked.Process(iqFixed, nil)

	var mseNoisy, mseFixed float64
	for i := 1; i < len(pcmRef); i++ {
		dn := float64(pcmNoisy[i] - pcmRef[i])
		df := float64(pcmFixed[i] - pcmRef[i])
		mseNoisy += dn * dn
		mseFixed += df * df
	}
	if mseNoisy <= 0 || mseFixed <= 0 {
		t.Fatalf("unexpected zero MSE: noisy=%g fixed=%g", mseNoisy, mseFixed)
	}
	impDB := 10 * math.Log10(mseNoisy/mseFixed)
	if impDB < 15 {
		t.Fatalf("expected impulse FM error reduction >= 15 dB, got %.1f dB (mseNoisy=%g mseFixed=%g)", impDB, mseNoisy, mseFixed)
	}
}

func TestSpurTrackerDetectsBirdieIgnoresWideSignal(t *testing.T) {
	const (
		centerHz = 462_650_000
		rate     = 1_024_000.0
		bins     = 512
	)
	st := NewSpurTracker(centerHz, rate, bins)
	rng := rand.New(rand.NewSource(7))

	birdieBin := 150
	wideStart, wideEnd := 340, 348 // 8 bins wide modulated carrier

	lin := make([]float64, bins)
	for f := 0; f < 20; f++ {
		for i := range lin {
			lin[i] = 1e-4 * (0.8 + 0.4*rng.Float64())
		}
		lin[birdieBin] = 1e-4 * 31.62 // +15 dB narrowband birdie
		for k := wideStart; k < wideEnd; k++ {
			lin[k] = 1e-4 * 31.62 // +15 dB wideband carrier
		}
		st.Add(lin)
	}

	spurs := st.Spurs()
	if len(spurs) != 1 {
		t.Fatalf("expected exactly 1 narrowband spur (ignoring wideband carrier), got %+v", spurs)
	}
	binHz := rate / float64(bins)
	wantFreq := float64(centerHz) + float64(birdieBin-bins/2)*binHz
	if math.Abs(float64(spurs[0].FreqHz)-wantFreq) > binHz {
		t.Fatalf("expected spur near %.0f Hz, got %d Hz", wantFreq, spurs[0].FreqHz)
	}
	if !st.IsSpurHz(wantFreq, binHz) {
		t.Fatalf("expected IsSpurHz(%.0f) == true", wantFreq)
	}
	wideCenter := float64(centerHz) + float64((wideStart+wideEnd)/2-bins/2)*binHz
	if st.IsSpurHz(wideCenter, binHz) {
		t.Fatalf("expected wideband carrier NOT flagged as spur by IsSpurHz")
	}
}
