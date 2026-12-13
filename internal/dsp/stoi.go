package dsp

// STOI, the short-time objective intelligibility measure (Taal, Hendriks,
// Heusdens & Jensen 2011, "An algorithm for intelligibility prediction of
// time–frequency weighted noisy speech", IEEE TASLP 19(7),
// doi:10.1109/TASL.2011.2114881). It compares the clean and the processed
// signal's one-third-octave envelopes over 384 ms segments, by
// correlation after normalising and clipping the processed envelope, and
// averages: about 0.45 is barely intelligible, 0.75 and up is easy.
//
// As in the paper: 10 kHz, 256-sample Hann frames, 50% overlap, a 512-point
// FFT, 15 bands from 150 Hz, N = 30 frames, β = −15 dB, and frames more
// than 40 dB below the clean signal's loudest are dropped (here frame by
// frame in the STFT domain rather than by resynthesis, a small deviation).

import "math"

// Resample10k converts audio at fs to 10 kHz (windowed-sinc, ±32 taps).
func Resample10k(x []float32, fs float64) []float64 {
	const out = 10_000.0
	if fs == out {
		y := make([]float64, len(x))
		for i, v := range x {
			y[i] = float64(v)
		}
		return y
	}
	r := fs / out
	fc := 0.45 * out / fs * 2 // cutoff, in cycles per input sample ×2 (normalised to Nyquist)
	if fs < out {
		fc = 0.9
	}
	n := int(float64(len(x)) / r)
	y := make([]float64, n)
	const half = 32
	for m := 0; m < n; m++ {
		t := float64(m) * r
		c := int(t)
		var acc, ws float64
		for k := c - half + 1; k <= c+half; k++ {
			if k < 0 || k >= len(x) {
				continue
			}
			d := t - float64(k)
			arg := math.Pi * fc * d
			s := 1.0
			if arg != 0 {
				s = math.Sin(arg) / arg
			}
			w := 0.42 + 0.5*math.Cos(math.Pi*d/half) + 0.08*math.Cos(2*math.Pi*d/half) // Blackman
			h := fc * s * w
			acc += float64(x[k]) * h
			ws += h
		}
		if ws != 0 {
			y[m] = acc
		}
	}
	return y
}

// STOI of processed y against clean x, both at fs and time-aligned.
func STOI(clean, proc []float32, fs float64) float64 {
	x, y := Resample10k(clean, fs), Resample10k(proc, fs)
	n := min(len(x), len(y))
	x, y = x[:n], y[:n]
	const (
		frame = 256
		hop   = 128
		nfft  = 512
		bands = 15
		segN  = 30
		beta  = -15.0
		dyn   = 40.0
	)
	win := make([]float64, frame)
	for i := range win {
		win[i] = 0.5 - 0.5*math.Cos(2*math.Pi*float64(i+1)/float64(frame+1))
	}
	// one-third octave bands
	type band struct{ lo, hi int }
	var bs []band
	for j := 0; j < bands; j++ {
		cf := 150 * math.Pow(2, float64(j)/3)
		lo := cf * math.Pow(2, -1.0/6)
		hi := cf * math.Pow(2, 1.0/6)
		bs = append(bs, band{int(math.Round(lo / 10_000 * nfft)), int(math.Round(hi / 10_000 * nfft))})
	}
	fft := NewFFT(nfft)
	buf := make([]complex128, nfft)
	var X, Y [][]float64
	var energy []float64
	for s := 0; s+frame <= n; s += hop {
		var e float64
		for i := 0; i < frame; i++ {
			e += (x[s+i] * win[i]) * (x[s+i] * win[i])
		}
		energy = append(energy, e)
	}
	emax := 0.0
	for _, e := range energy {
		emax = math.Max(emax, e)
	}
	tob := func(sig []float64, s int) []float64 {
		for i := range buf {
			buf[i] = 0
		}
		for i := 0; i < frame; i++ {
			buf[i] = complex(sig[s+i]*win[i], 0)
		}
		fft.Transform(buf)
		out := make([]float64, bands)
		for j, b := range bs {
			var p float64
			for k := b.lo; k < b.hi && k <= nfft/2; k++ {
				p += real(buf[k])*real(buf[k]) + imag(buf[k])*imag(buf[k])
			}
			out[j] = math.Sqrt(p)
		}
		return out
	}
	for f, s := 0, 0; s+frame <= n; f, s = f+1, s+hop {
		if 10*math.Log10(energy[f]/emax+1e-30) < -dyn {
			continue
		}
		X = append(X, tob(x, s))
		Y = append(Y, tob(y, s))
	}
	if len(X) < segN {
		return math.NaN()
	}
	clip := math.Pow(10, -beta/20)
	var sum float64
	var cnt int
	xs, ys := make([]float64, segN), make([]float64, segN)
	for m := segN; m <= len(X); m++ {
		for j := 0; j < bands; j++ {
			var nx, ny float64
			for i := 0; i < segN; i++ {
				xs[i], ys[i] = X[m-segN+i][j], Y[m-segN+i][j]
				nx += xs[i] * xs[i]
				ny += ys[i] * ys[i]
			}
			a := 0.0
			if ny > 0 {
				a = math.Sqrt(nx / ny)
			}
			for i := range ys {
				ys[i] = math.Min(ys[i]*a, xs[i]*(1+1/clip))
			}
			sum += pearson(xs, ys)
			cnt++
		}
	}
	return sum / float64(cnt)
}

func pearson(a, b []float64) float64 {
	var ma, mb float64
	for i := range a {
		ma += a[i]
		mb += b[i]
	}
	ma /= float64(len(a))
	mb /= float64(len(b))
	var ab, aa, bb float64
	for i := range a {
		ab += (a[i] - ma) * (b[i] - mb)
		aa += (a[i] - ma) * (a[i] - ma)
		bb += (b[i] - mb) * (b[i] - mb)
	}
	if aa == 0 || bb == 0 {
		return 0
	}
	return ab / math.Sqrt(aa*bb)
}

// SegSNR is the segmental SNR (dB) of y against clean x: 20 ms frames,
// each clamped to −10…35 dB, frames where x is silent (40 dB under its
// loudest) left out (Hansen & Pellom 1998, ICSLP, "An effective quality
// evaluation protocol for speech enhancement algorithms").
func SegSNR(clean, proc []float32, fs float64) float64 {
	fl := int(0.02 * fs)
	n := min(len(clean), len(proc))
	var es []float64
	emax := 0.0
	for s := 0; s+fl <= n; s += fl {
		var e float64
		for i := s; i < s+fl; i++ {
			e += float64(clean[i]) * float64(clean[i])
		}
		es = append(es, e)
		emax = math.Max(emax, e)
	}
	var sum float64
	c := 0
	for f, s := 0, 0; s+fl <= n; f, s = f+1, s+fl {
		if es[f] < emax*1e-4 {
			continue
		}
		var d float64
		for i := s; i < s+fl; i++ {
			e := float64(clean[i]) - float64(proc[i])
			d += e * e
		}
		v := 10 * math.Log10(es[f]/(d+1e-20))
		sum += math.Max(-10, math.Min(35, v))
		c++
	}
	if c == 0 {
		return math.NaN()
	}
	return sum / float64(c)
}
