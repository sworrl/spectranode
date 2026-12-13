package dsp

import (
	"math"
	"math/rand"
	"testing"
)

// synthPass makes complex noise (unit power) plus a carrier at snrDB per
// sample whose frequency follows f(t), optionally FM-modulated by a 1 kHz
// tone at devHz.
func synthPass(rate float64, secs float64, snrDB float64, f func(float64) float64, devHz float64, seed int64) []complex64 {
	rng := rand.New(rand.NewSource(seed))
	n := int(rate * secs)
	x := make([]complex64, n)
	amp := math.Sqrt(math.Pow(10, snrDB/10))
	ph := 0.0
	for i := range x {
		t := float64(i) / rate
		inst := f(t)
		if devHz > 0 {
			inst += devHz * math.Sin(2*math.Pi*1000*t)
		}
		ph += 2 * math.Pi * inst / rate
		s, c := math.Sincos(ph)
		x[i] = complex(float32(amp*c+rng.NormFloat64()*math.Sqrt(0.5)), float32(amp*s+rng.NormFloat64()*math.Sqrt(0.5)))
	}
	return x
}

// runStack stacks the buffer k frames at a time and returns the detection
// on the last full stack, and the mean one-frame z over the same frames
// (a single FFT's view of the signal, for comparison).
func runStack(x []complex64, rate float64, track func(float64) float64, k int, searchHz, bandHz float64) (last StackDetection, singleZ float64) {
	fe := NewStackFrontEnd(rate, 2, rate/2*0.4, 1024, track)
	acc := NewStackAccum(k)
	var zs []float64
	buf := append([]complex64(nil), x...)
	fe.Process(buf, func(fr StackFrame) {
		zs = append(zs, StackDetect(fr.Power, fe.BinHz(), 1, StackSearch{BandHz: bandHz}).Z)
		avg, got := acc.Add(fr.Power)
		if got == k {
			last = StackDetect(avg, fe.BinHz(), got, StackSearch{SearchHz: searchHz, BandHz: bandHz})
		}
	})
	zs = zs[max(0, len(zs)-k):]
	for _, z := range zs {
		singleZ += z / float64(len(zs))
	}
	return last, singleZ
}

func TestDopplerTrackInterp(t *testing.T) {
	d := &DopplerTrack{Step: 1, Hz: []float64{0, 100, 300}}
	for _, c := range []struct{ t, want float64 }{{-1, 0}, {0.5, 50}, {1.5, 200}, {9, 300}} {
		if got := d.At(c.t); math.Abs(got-c.want) > 1e-9 {
			t.Errorf("At(%v) = %v, want %v", c.t, got, c.want)
		}
	}
}

// A tone 35 dB under the noise (per sample) sweeping 500 Hz/s: invisible in
// one FFT, found when frames are stacked along the predicted curve, and
// smeared away when they are stacked without it.
func TestStackFindsDopplerTone(t *testing.T) {
	const rate = 100_000.0
	curve := func(t float64) float64 { return 2_000 + 500*(t-10) } // −3 kHz → +7 kHz over 20 s
	x := synthPass(rate, 20, -35, curve, 0, 1)
	k := 400 // 8.2 s of 20.5 ms frames
	with, single := runStack(x, rate, curve, k, 3_000, 50)
	without, _ := runStack(x, rate, nil, k, 15_000, 50)
	t.Logf("one frame (mean over the stack, at the right bin): z=%.2f", single)
	t.Logf("stacked, track: z=%.1f snr=%.1f dB offset=%.0f Hz (σ %.3f dB)", with.Z, with.SNRdB, with.OffsetHz, with.SigmaDB)
	t.Logf("stacked, none:  z=%.1f snr=%.1f dB", without.Z, without.SNRdB)
	t.Logf("stacking gain over one frame: %.1f dB of z (expect 5·log10(%d) = %.1f dB)", 10*math.Log10(with.Z/math.Max(single, 1e-3)), k, 5*math.Log10(float64(k)))
	fe := NewStackFrontEnd(rate, 2, 20_000, 1024, curve)
	acc := NewStackAccum(k)
	var cf StackDetection
	fe.Process(append([]complex64(nil), x...), func(fr StackFrame) {
		if avg, got := acc.Add(fr.Power); got == k {
			cf = StackDetect(avg, fe.BinHz(), got, StackSearch{SearchHz: 3_000, BandHz: 50, RefHz: 1_000, GuardHz: 100})
		}
	})
	t.Logf("stacked, track, CFAR floor: z=%.1f snr=%.1f dB offset=%.0f Hz", cf.Z, cf.SNRdB, cf.OffsetHz)
	if cf.Z < 6 || math.Abs(cf.OffsetHz) > 100 {
		t.Errorf("CFAR missed the tone: %+v", cf)
	}
	if with.Z < 6 || math.Abs(with.OffsetHz) > 100 {
		t.Errorf("tracked stack missed the tone: %+v", with)
	}
	if without.Z > 4.5 {
		t.Errorf("untracked stack should not see it: %+v", without)
	}
	if single > 1.5 {
		t.Errorf("one frame should not see it: z %.2f", single)
	}
}

// The coherent case: a long FFT on a steady (de-Dopplered) tone puts it in
// one bin; the gain over a short FFT is 10·log10 of the length ratio.
func TestStackCoherentGain(t *testing.T) {
	const rate = 50_000.0
	curve := func(t float64) float64 { return 1_000 + 300*t }
	x := synthPass(rate, 4, -30, curve, 0, 2)
	snr := func(n int) float64 {
		fe := NewStackFrontEnd(rate, 1, 0, n, curve)
		var sum float64
		var cnt int
		buf := append([]complex64(nil), x...)
		fe.Process(buf, func(fr StackFrame) {
			d := StackDetect(fr.Power, fe.BinHz(), 1, StackSearch{BandHz: fe.BinHz()}) // the carrier's own bin
			sum += math.Pow(10, d.SNRdB/10)
			cnt++
		})
		return 10 * math.Log10(sum/float64(cnt))
	}
	a, b := snr(1024), snr(65536)
	t.Logf("tone SNR in one bin: 1024-pt %.1f dB, 65536-pt %.1f dB, gain %.1f dB (theory %.1f)", a, b, b-a, 10*math.Log10(64))
	if b-a < 15 || b-a > 21 {
		t.Errorf("coherent gain %.1f dB, want ≈18", b-a)
	}
}

// FM: the carrier's power spreads over ±3 kHz, so the detector is band
// power over ~8 kHz; still a clear detection 25 dB under the noise.
func TestStackFindsFMCarrier(t *testing.T) {
	const rate = 100_000.0
	curve := func(t float64) float64 { return -4_000 + 400*t }
	x := synthPass(rate, 20, -25, curve, 3_000, 3)
	k := 400
	with, single := runStack(x, rate, curve, k, 3_000, 8_000)
	t.Logf("FM one frame: z=%.1f; stacked on track: z=%.1f snr=%.1f dB offset=%.0f Hz width=%.0f Hz",
		single, with.Z, with.SNRdB, with.OffsetHz, with.WidthHz)
	if with.Z < 6 || math.Abs(with.OffsetHz) > 1_200 {
		t.Errorf("FM carrier missed: %+v", with)
	}
}

// Noise only: the statistic's spread matches the σ it claims.
func TestStackNoiseSigma(t *testing.T) {
	const rate = 100_000.0
	x := synthPass(rate, 10, -200, func(float64) float64 { return 0 }, 0, 4)
	fe := NewStackFrontEnd(rate, 2, 20_000, 1024, nil)
	acc := NewStackAccum(100)
	var zs, zc []float64
	fe.Process(x, func(fr StackFrame) {
		avg, got := acc.Add(fr.Power)
		if got == 100 {
			// a fixed band, not a search, so this is the plain distribution
			d := StackDetect(avg, fe.BinHz(), got, StackSearch{BandHz: 4_000})
			zs = append(zs, d.Z)
			c := StackDetect(avg, fe.BinHz(), got, StackSearch{BandHz: 4_000, RefHz: 4_000, GuardHz: 1_000})
			zc = append(zc, c.Z)
		}
	})
	for name, z := range map[string][]float64{"global floor": zs, "CFAR floor": zc} {
		var m, s float64
		for _, v := range z {
			m += v
		}
		m /= float64(len(z))
		for _, v := range z {
			s += (v - m) * (v - m)
		}
		s = math.Sqrt(s / float64(len(z)))
		t.Logf("noise-only band z, %s: mean %.2f std %.2f over %d stacks (want ~0, ~1)", name, m, s, len(z))
		if math.Abs(m) > 1.5 || s > 2 {
			t.Errorf("%s: noise statistic off: mean %.2f std %.2f", name, m, s)
		}
	}
}

// A steady ripple in the receiver's floor survives stacking and looks
// like a signal; whitening by the tuned-frame shape removes it.
func TestStackWhitenRemovesFixedPattern(t *testing.T) {
	rng := rand.New(rand.NewSource(5))
	const n, k = 1024, 2000
	ripple := make([]float64, n)
	for j := range ripple {
		ripple[j] = 1 + 0.05*math.Sin(2*math.Pi*float64(j)/300) // ±0.2 dB
	}
	frame := func() []float64 {
		f := make([]float64, n)
		for j := range f {
			f[j] = ripple[j] * rng.ExpFloat64()
		}
		return f
	}
	var raw [][]float64
	acc := NewStackAccum(k)
	var avg []float64
	for i := 0; i < k; i++ {
		f := frame()
		raw = append(raw, f)
		avg, _ = acc.Add(f)
	}
	q := StackSearch{SearchHz: 400, BandHz: 50}
	before := StackDetect(avg, 1, k, q)
	sh := StackShape(raw)
	acc2 := NewStackAccum(k)
	for i := 0; i < k; i++ {
		avg, _ = acc2.Add(StackWhiten(frame(), sh, 0))
	}
	after := StackDetect(avg, 1, k, q)
	t.Logf("fixed ±0.2 dB ripple, %d frames: z %.1f before whitening, %.1f after", k, before.Z, after.Z)
	if before.Z < 6 || after.Z > 4.5 {
		t.Errorf("whitening: before %.1f after %.1f", before.Z, after.Z)
	}
}
