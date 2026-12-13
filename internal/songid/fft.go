package songid

import (
	"math"

	"github.com/sworrl/spectranode/internal/dsp"
)

// realFFT transforms n real samples with one n/2-point complex FFT (the
// usual even/odd packing), half the work of transforming them as complex.
type realFFT struct {
	n    int
	half *dsp.FFT
	z    []complex128
	w    []complex128 // e^(-2*pi*i*k/n), k = 0..n/2
}

func newRealFFT(n int) *realFFT {
	f := &realFFT{n: n, half: dsp.NewFFT(n / 2), z: make([]complex128, n/2), w: make([]complex128, n/2+1)}
	for k := range f.w {
		s, c := math.Sincos(-2 * math.Pi * float64(k) / float64(n))
		f.w[k] = complex(c, s)
	}
	return f
}

// power writes |X[k]|^2 for k = 0..n/2 of the real input x (len n) into
// out (len n/2+1), each rounded through float32 the way a single-precision
// FFT library hands its output back: re and im are rounded, then squared
// and summed in float32.
func (f *realFFT) power(x []float32, out []float64) {
	h := f.n / 2
	for k := 0; k < h; k++ {
		f.z[k] = complex(float64(x[2*k]), float64(x[2*k+1]))
	}
	f.half.Transform(f.z)
	for k := 0; k <= h; k++ {
		zk := f.z[k%h]
		zc := f.z[(h-k)%h]
		zc = complex(real(zc), -imag(zc))
		even := (zk + zc) / 2
		d := zk - zc
		odd := complex(imag(d)/2, -real(d)/2) // d / 2i, exactly
		v := even + f.w[k]*odd
		re, im := float32(real(v)), float32(imag(v))
		out[k] = float64(float32(re*re) + float32(im*im))
	}
}
