package dsp

import (
	"math"
	"math/cmplx"
	"math/rand"
	"testing"
)

func ptone(n int, f, fs, amp float64) []complex64 {
	x := make([]complex64, n)
	for i := range x {
		ph := 2 * math.Pi * f * float64(i) / fs
		x[i] = complex64(complex(amp*math.Cos(ph), amp*math.Sin(ph)))
	}
	return x
}

func pnoise(r *rand.Rand, n int, sigma float64) []complex64 {
	x := make([]complex64, n)
	s := sigma / math.Sqrt2
	for i := range x {
		x[i] = complex64(complex(r.NormFloat64()*s, r.NormFloat64()*s))
	}
	return x
}

// The bank must equal the direct mix → filter → decimate formula.
func TestChannelizerMatchesDirect(t *testing.T) {
	fs := 1_024_000.0
	c := NewChannelizer(fs, 128, 32, 12_000, 20_000, 60)
	r := rand.New(rand.NewSource(1))
	x := pnoise(r, 40_000, 1)
	var frames [][]complex128
	// feed in odd-sized pieces to exercise the buffering
	for i := 0; i < len(x); {
		j := min(len(x), i+1234)
		c.Process(x[i:j], func(f []complex128) { frames = append(frames, append([]complex128(nil), f...)) })
		i = j
	}
	L := c.Taps()
	for _, k := range []int{0, 3, 64, 127} {
		for _, n := range []int{0, 7, 500} {
			tt := L - 1 + n*c.D
			var want complex128
			for l := 0; l < L; l++ {
				ph := -2 * math.Pi * float64(k) * float64(tt-l) / float64(c.M)
				want += complex(float64(c.h[l]), 0) * complex128(x[tt-l]) * cmplx.Exp(complex(0, ph))
			}
			if d := cmplx.Abs(frames[n][k] - want); d > 1e-4*(1+cmplx.Abs(want)) {
				t.Fatalf("k=%d n=%d got %v want %v", k, n, frames[n][k], want)
			}
		}
	}
}

// A tone between bins lands in its nearest channel at the residual offset,
// at full amplitude, and its neighbours two channels away see it below the
// stopband.
func TestChannelizerToneAndRejection(t *testing.T) {
	fs := 1_024_000.0
	c := NewChannelizer(fs, 128, 32, 12_000, 20_000, 60)
	off := 5*c.Spacing() + 2_500 // channel 5, +2.5 kHz
	x := ptone(200_000, off, fs, 0.5)
	pw := make([]float64, c.M)
	n := 0
	c.Process(x, func(f []complex128) {
		n++
		if n < 50 {
			return
		}
		for k, v := range f {
			pw[k] += real(v)*real(v) + imag(v)*imag(v)
		}
	})
	for k := range pw {
		pw[k] /= float64(n - 49)
	}
	k, resid := c.Bin(off)
	if k != 5 || math.Abs(resid-2500) > 1e-6 {
		t.Fatalf("bin %d resid %v", k, resid)
	}
	if g := DB(pw[5]) - DB(0.25); math.Abs(g) > 0.1 {
		t.Fatalf("passband gain %.2f dB", g)
	}
	// 2 channels over the tone is 16 kHz − 2.5 kHz = 13.5 kHz away: in
	// the transition band. 3 channels away is 21.5 kHz: stopband.
	for _, kk := range []int{8, 2, 100} {
		if rej := DB(pw[5]) - DB(pw[kk]); rej < 58 {
			t.Fatalf("channel %d only %.1f dB down", kk, rej)
		}
	}
	t.Logf("taps %d, out rate %.0f, adjacent+3 rejection %.1f dB", c.Taps(), c.OutRate(), DB(pw[5])-DB(pw[8]))
}

// White noise comes out of every channel with power N0·ENBW.
func TestChannelizerNoiseBandwidth(t *testing.T) {
	fs := 2_400_000.0
	c := NewChannelizer(fs, 256, 75, 12_700, 19_300, 60)
	r := rand.New(rand.NewSource(2))
	x := pnoise(r, 600_000, 1) // N0 = 1/fs
	var p float64
	var n int
	c.Process(x, func(f []complex128) {
		for _, v := range f[10:20] {
			p += real(v)*real(v) + imag(v)*imag(v)
			n++
		}
	})
	p /= float64(n)
	want := c.ENBWHz / fs
	if d := DB(p) - DB(want); math.Abs(d) > 0.2 {
		t.Fatalf("noise %.3f dB off the ENBW prediction", d)
	}
	t.Logf("ENBW %.0f Hz, measured within %.3f dB, out %.0f S/s, taps %d", c.ENBWHz, DB(p)-DB(want), c.OutRate(), c.Taps())
}

func BenchmarkChannelizer1024k(b *testing.B) {
	c := NewChannelizer(1_024_000, 128, 32, 12_000, 20_000, 60)
	x := pnoise(rand.New(rand.NewSource(3)), 102_400, 1) // 100 ms
	b.SetBytes(int64(len(x)) * 2)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		c.Process(x, func([]complex128) {})
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/1e8*100, "%core")
}

func BenchmarkChannelizer2400k(b *testing.B) {
	c := NewChannelizer(2_400_000, 256, 75, 12_700, 19_300, 60)
	x := pnoise(rand.New(rand.NewSource(3)), 240_000, 1) // 100 ms
	b.SetBytes(int64(len(x)) * 2)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		c.Process(x, func([]complex128) {})
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/1e8*100, "%core")
}

// The alternative: one mixer + filter + decimator per channel.
func BenchmarkPerChannelDDC15(b *testing.B) {
	fs := 1_024_000.0
	x := pnoise(rand.New(rand.NewSource(3)), 102_400, 1)
	type ddc struct {
		nco *NCO
		d   *Decimator
	}
	var ds []ddc
	for k := 0; k < 15; k++ {
		ds = append(ds, ddc{NewNCO(float64(k)*12_500+100_000, fs), NewDecimator(32, 12_000, fs, len(KaiserLowPass(12_000, 20_000, fs, 60)))})
	}
	tmp := make([]complex64, len(x))
	var out []complex64
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, d := range ds {
			copy(tmp, x)
			d.nco.Mix(tmp)
			out = d.d.Process(tmp, out[:0])
		}
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/1e8*100, "%core")
}
