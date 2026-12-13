package dsp

import (
	"math"
	"math/rand"
	"testing"
)

// harmonic "syllables" (pitch 140 Hz, harmonics to 3.4 kHz falling as
// 1/√h, 200 ms on / 300 ms off) in white noise at 5 dB SNR in 300–3400 Hz
// over the on time
func syllables(seed int64) ([]float32, []bool) {
	const fs = 16000
	rng := rand.New(rand.NewSource(seed))
	n := fs * 6
	x := make([]float32, n)
	on := make([]bool, n)
	for i := range x {
		tt := float64(i) / fs
		var s float64
		if tt > 1 && math.Mod(tt, 0.5) < 0.2 {
			on[i] = true
			for h := 3; h <= 24; h++ {
				s += 0.05 * math.Sin(2*math.Pi*140*float64(h)*tt) / math.Sqrt(float64(h))
			}
		}
		// signal power Σ 0.05²/(2h) over h = 3..24 ≈ 0.00253; noise in
		// 300–3400 Hz is σ²·3100/8000, so σ = 0.0459 gives 5 dB
		x[i] = float32(s + 0.0459*rng.NormFloat64())
	}
	return x, on
}

func TestSohnVAD(t *testing.T) {
	x, on := syllables(1)
	v := NewSohnVAD(16000, 320)
	fr := v.Process(x)
	var tp, fn, fp, tn int
	for i, f := range fr {
		c := i*320 + 256
		if c >= len(on) {
			break
		}
		// skip frames straddling an edge
		if on[max(0, c-256)] != on[min(len(on)-1, c+255)] {
			continue
		}
		sp := f.LogL > SohnThreshold
		switch {
		case on[c] && sp:
			tp++
		case on[c]:
			fn++
		case sp:
			fp++
		default:
			tn++
		}
	}
	tpr, fpr := float64(tp)/float64(tp+fn), float64(fp)/float64(fp+tn)
	t.Logf("Sohn at 5 dB in-band: TPR %.2f, FPR %.2f (hangover included)", tpr, fpr)
	if tpr < 0.75 || fpr > 0.1 {
		t.Errorf("TPR %.2f FPR %.2f", tpr, fpr)
	}
	// noise alone: almost never speech after the first second
	rng := rand.New(rand.NewSource(4))
	nz := make([]float32, 16000*5)
	for i := range nz {
		nz[i] = float32(0.07 * rng.NormFloat64())
	}
	v = NewSohnVAD(16000, 320)
	var pos, tot int
	for i, f := range v.Process(nz) {
		if i < 50 {
			continue
		}
		tot++
		if f.LogL > SohnThreshold {
			pos++
		}
	}
	if float64(pos)/float64(tot) > 0.05 {
		t.Errorf("noise alone: %d/%d frames speech", pos, tot)
	}
}

func TestLTSD(t *testing.T) {
	x, on := syllables(2)
	d := LTSD(x, 16000, 320, 6)
	var sOn, sOff []float64
	for i, v := range d {
		c := i*320 + 256
		if c >= len(on) || c < 16000*1.5 {
			continue
		}
		// LTSD spreads ±6 frames (±120 ms) on purpose; judge the middles
		near := false
		for j := -140 * 16; j <= 140*16 && !on[c]; j += 160 {
			if k := c + j; k >= 0 && k < len(on) && on[k] {
				near = true
			}
		}
		if near {
			continue
		}
		if on[c] {
			sOn = append(sOn, v)
		} else {
			sOff = append(sOff, v)
		}
	}
	if len(sOn) == 0 || len(sOff) == 0 {
		t.Fatal("no frames")
	}
	if mOn, mOff := Median(sOn), Median(sOff); mOn-mOff < 3 {
		t.Errorf("LTSD on %.1f dB vs off %.1f dB", mOn, mOff)
	} else {
		t.Logf("LTSD median on %.1f dB, off %.1f dB", mOn, mOff)
	}
}

func BenchmarkVADFrame(b *testing.B) {
	x, _ := syllables(3)
	b.Run("voiced+flatness (vad.go)", func(b *testing.B) {
		vf := NewVoiceFeatures(16000)
		for i := 0; i < b.N; i++ {
			k := (i * 320) % (len(x) - 320)
			vf.Frame(x[k : k+320])
		}
	})
	b.Run("Sohn LR + HMM", func(b *testing.B) {
		v := NewSohnVAD(16000, 320)
		for i := 0; i < b.N; i++ {
			k := (i * 320) % (len(x) - 320)
			v.Process(x[k : k+320])
		}
	})
}
