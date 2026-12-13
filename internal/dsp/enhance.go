package dsp

// Speech enhancement for recorded clips (offline, a whole clip at a time).
//
// Log-spectral amplitude MMSE (Ephraim & Malah 1985, IEEE TASSP 33(2),
// doi:10.1109/TASSP.1985.1164550): for each STFT bin with noisy power
// |Y|², noise power λ_N and a-priori SNR ξ, the gain that minimises the
// mean-square error of the log amplitude is
//
//	G = ξ/(1+ξ) · exp(½·E1(v)),  v = ξ/(1+ξ)·γ,  γ = |Y|²/λ_N
//
// with ξ from the "decision-directed" rule (Ephraim & Malah 1984, IEEE
// TASSP 32(6), doi:10.1109/TASSP.1984.1164453):
//
//	ξ(l) = a·G(l−1)²·γ(l−1) + (1−a)·max(γ(l)−1, 0),  a = 0.98.
//
// The noise PSD comes from low quantiles of the smoothed periodogram over
// the clip (the offline cousin of Martin's minimum statistics, Martin 2001,
// IEEE TSAP 9(5), doi:10.1109/89.928915; quantile form after Stahl et al.
// 2000, ICASSP, pp. 1875–1878): speech leaves every bin
// silent part of the time, so the bin's lower quantile is its noise.
//
// Gains are floored (GainFloor) and some of the input is added back
// (Observation): enhancement artifacts hurt recognizers more than residual
// noise does (Iwamoto et al. 2022, Interspeech, arXiv:2201.06685).

import (
	"math"
	"sort"
)

// LogMMSE parameters.
type LogMMSE struct {
	N           int     // frame (power of two); 512 = 32 ms at 16 kHz
	DD          float64 // decision-directed smoothing a
	XiMin       float64 // a-priori SNR floor (linear)
	GainFloor   float64 // smallest gain (linear)
	Observation float64 // share of the unprocessed input added back (0–1)
	Quantile    float64 // noise quantile of the smoothed periodogram
	Bias        float64 // quantile → mean noise power correction
}

// DefaultLogMMSE: 32 ms frames, ξ_min −25 dB, gain floor −15 dB, 20% of
// the input added back, noise from the 10th percentile ×1.5.
func DefaultLogMMSE() LogMMSE {
	return LogMMSE{N: 512, DD: 0.98, XiMin: math.Pow(10, -2.5), GainFloor: math.Pow(10, -15.0/20), Observation: 0.2, Quantile: 0.1, Bias: 1.5}
}

// E1 is the exponential integral ∫_x^∞ e^−t/t dt, x > 0.
func E1(x float64) float64 {
	if x <= 0 {
		return math.Inf(1)
	}
	if x < 1 {
		// −γ − ln x + Σ (−1)^(k+1) x^k / (k·k!)
		sum, term := 0.0, 1.0
		for k := 1; k < 40; k++ {
			term *= -x / float64(k)
			sum -= term / float64(k)
			if math.Abs(term) < 1e-17 {
				break
			}
		}
		return -0.5772156649015329 - math.Log(x) + sum
	}
	// continued fraction (modified Lentz)
	b := x + 1
	c := 1 / 1e-300
	d := 1 / b
	h := d
	for i := 1; i < 200; i++ {
		an := -float64(i * i)
		b += 2
		d = 1 / (an*d + b)
		c = b + an/c
		del := c * d
		h *= del
		if math.Abs(del-1) < 1e-15 {
			break
		}
	}
	return h * math.Exp(-x)
}

// Process returns the enhanced clip (same length as x).
func (p LogMMSE) Process(x []float32) []float32 {
	n, hop := p.N, p.N/2
	if len(x) < n {
		return append([]float32(nil), x...)
	}
	win := make([]float64, n)
	for i := range win { // periodic Hann: 50% overlap-add sums to 1
		win[i] = 0.5 - 0.5*math.Cos(2*math.Pi*float64(i)/float64(n))
	}
	fft := NewFFT(n)
	frames := (len(x)-n)/hop + 1
	nb := n/2 + 1
	spec := make([][]complex128, frames)
	pow := make([][]float64, frames)
	for l := 0; l < frames; l++ {
		buf := make([]complex128, n)
		for i := 0; i < n; i++ {
			buf[i] = complex(float64(x[l*hop+i])*win[i], 0)
		}
		fft.Transform(buf)
		spec[l] = buf
		pw := make([]float64, nb)
		for k := 0; k < nb; k++ {
			pw[k] = real(buf[k])*real(buf[k]) + imag(buf[k])*imag(buf[k])
		}
		pow[l] = pw
	}
	noise := p.noisePSD(pow)
	out := make([]float64, len(x))
	prevG2g := make([]float64, nb) // G(l−1)²·γ(l−1)
	inv := NewFFT(n)
	for l := 0; l < frames; l++ {
		g := make([]float64, nb)
		for k := 0; k < nb; k++ {
			gam := math.Min(pow[l][k]/math.Max(noise[k], 1e-20), 1e4)
			xi := (1 - p.DD) * math.Max(gam-1, 0)
			if l > 0 {
				xi += p.DD * prevG2g[k]
			}
			xi = math.Max(xi, p.XiMin)
			v := xi / (1 + xi) * gam
			gk := xi / (1 + xi) * math.Exp(0.5*E1(math.Max(v, 1e-10)))
			gk = math.Min(gk, 1)
			prevG2g[k] = gk * gk * gam
			g[k] = math.Max(gk, p.GainFloor)
		}
		buf := spec[l]
		for k := 0; k < n; k++ {
			kk := k
			if k >= nb {
				kk = n - k
			}
			gg := (1-p.Observation)*g[kk] + p.Observation
			buf[k] *= complex(gg, 0)
		}
		// inverse FFT via conjugation
		for k := range buf {
			buf[k] = complex(real(buf[k]), -imag(buf[k]))
		}
		inv.Transform(buf)
		for i := 0; i < n; i++ {
			out[l*hop+i] += real(buf[i]) / float64(n)
		}
	}
	// the first and last half frame only had one window over them
	res := make([]float32, len(x))
	for i := range res {
		res[i] = float32(out[i])
		if i < hop || i >= (frames-1)*hop+hop {
			res[i] = x[i]
		}
	}
	return res
}

// noisePSD is the Quantile of each bin's smoothed periodogram (3-frame
// moving average) times Bias.
func (p LogMMSE) noisePSD(pow [][]float64) []float64 {
	nb := len(pow[0])
	out := make([]float64, nb)
	col := make([]float64, len(pow))
	for k := 0; k < nb; k++ {
		for l := range pow {
			s, c := 0.0, 0.0
			for j := max(0, l-1); j <= min(len(pow)-1, l+1); j++ {
				s += pow[j][k]
				c++
			}
			col[l] = s / c
		}
		out[k] = quantile(col, p.Quantile) * p.Bias
	}
	return out
}

func quantile(x []float64, q float64) float64 {
	c := append([]float64(nil), x...)
	sort.Float64s(c)
	return c[int(q*float64(len(c)-1))]
}

// Biquad is a direct-form-I second-order IIR section.
type Biquad struct {
	b0, b1, b2, a1, a2 float64
	x1, x2, y1, y2     float64
}

// NewHighPass2 is a Butterworth (Q = 1/√2) high-pass at fc (RBJ cookbook).
func NewHighPass2(fc, fs float64) *Biquad {
	w := 2 * math.Pi * fc / fs
	al := math.Sin(w) / (2 * (1 / math.Sqrt2))
	c := math.Cos(w)
	a0 := 1 + al
	return &Biquad{b0: (1 + c) / 2 / a0, b1: -(1 + c) / a0, b2: (1 + c) / 2 / a0, a1: -2 * c / a0, a2: (1 - al) / a0}
}

// NewLowPass2 is a Butterworth low-pass at fc.
func NewLowPass2(fc, fs float64) *Biquad {
	w := 2 * math.Pi * fc / fs
	al := math.Sin(w) / (2 * (1 / math.Sqrt2))
	c := math.Cos(w)
	a0 := 1 + al
	return &Biquad{b0: (1 - c) / 2 / a0, b1: (1 - c) / a0, b2: (1 - c) / 2 / a0, a1: -2 * c / a0, a2: (1 - al) / a0}
}

// Process filters in place.
func (b *Biquad) Process(x []float32) {
	for i, v := range x {
		xv := float64(v)
		y := b.b0*xv + b.b1*b.x1 + b.b2*b.x2 - b.a1*b.y1 - b.a2*b.y2
		b.x2, b.x1, b.y2, b.y1 = b.x1, xv, b.y1, y
		x[i] = float32(y)
	}
}
