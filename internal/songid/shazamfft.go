// This file follows the radix-4 kernel and real-FFT split of chfft
// (Chalharu's Fastest Fourier Transform, by Mitsuharu Seki), translated to
// Go, and so is subject to the terms of the Mozilla Public License,
// v. 2.0. If a copy of the MPL was not distributed with this file, you
// can obtain one at https://mozilla.org/MPL/2.0/. (MPL 2.0 applies per
// file and permits combination with GPL-licensed code.)

package songid

// A single-precision real FFT for the Shazam signature whose rounding
// matches the one shazamio-core uses (the chfft crate): the n/2-point
// complex transform is a radix-4 decimation-in-time FFT after base-4
// digit reversal, with float32 twiddles from a float32 angle, followed by
// the usual even/odd split. The order of operations follows chfft
// because a float64 FFT rounded to float32 at the end moves about one
// peak in a thousand by one unit (magnitude or 1/64 bin) against the
// reference bytes. Every product is written as float32(a*b) so Go never
// fuses a multiply and add into one FMA, which Rust does not do either.

import "math"

type c32 struct{ re, im float32 }

func cmul(a, b c32) c32 {
	return c32{float32(a.re*b.re) - float32(a.im*b.im), float32(a.re*b.im) + float32(a.im*b.re)}
}

func cadd(a, b c32) c32 { return c32{a.re + b.re, a.im + b.im} }
func csub(a, b c32) c32 { return c32{a.re - b.re, a.im - b.im} }

// iturn multiplies by i.
func iturn(a c32) c32 { return c32{-a.im, a.re} }

// twiddles32 is e^(-2*pi*i*k/n) for k = 0..n-1 (n divisible by 4), with
// the first quarter computed and the rest by exact quarter rotations.
func twiddles32(n int) []c32 {
	w := make([]c32, n)
	w[0] = c32{1, 0}
	q, h := n/4, n/2
	for k := 1; k < q; k++ {
		theta := float32(-2.0*float32(math.Pi)) / float32(n) * float32(k)
		w[k] = c32{cosf32(theta), sinf32(theta)}
	}
	for k := q; k < h; k++ {
		t := w[k-q]
		w[k] = c32{t.im, -t.re}
	}
	for k := h; k < n; k++ {
		t := w[k-h]
		w[k] = c32{-t.re, -t.im}
	}
	return w
}

type fft32 struct {
	n     int   // real length
	m     int   // complex length n/2, a power of 4
	ids   []int // digit reversal: work[k] = in[ids[k]]
	omega []c32 // twiddles for the m-point transform
	coef  []c32 // (1 + i*w)/2 with w the n-point twiddles
	work  []c32
	tmp   []c32
}

func newFFT32(n int) *fft32 {
	m := n / 2
	if m < 4 || m&(m-1) != 0 || m&0x55555555 == 0 {
		panic("songid: fft32 size must be twice a power of 4")
	}
	f := &fft32{n: n, m: m, omega: twiddles32(m), work: make([]c32, m), tmp: make([]c32, m)}
	ids := []int{0}
	for l := 1; l < m; l *= 4 {
		for j := range ids {
			ids[j] *= 4
		}
		for i := 1; i < 4; i++ {
			for j := 0; j < l; j++ {
				ids = append(ids, ids[j]+i)
			}
		}
	}
	f.ids = ids
	wn := twiddles32(n)
	f.coef = make([]c32, m)
	for i := range f.coef {
		w := wn[i]
		f.coef[i] = c32{(1 - w.im) * 0.5, w.re * 0.5}
	}
	return f
}

// power writes |X[k]|^2 (float32) for k = 0..n/2 of the real input x.
func (f *fft32) power(x []float32, out []float32) {
	m := f.m
	for k := 0; k < m; k++ {
		f.tmp[k] = c32{x[2*k], x[2*k+1]}
	}
	w := f.work
	for k, id := range f.ids {
		w[k] = f.tmp[id]
	}
	po2, rad := 1, m
	for po2 < m {
		po2m := po2
		po2 <<= 2
		rad >>= 2
		for j0 := 0; j0 < po2m; j0++ {
			wp := rad * j0
			w1, w2, w3 := f.omega[wp], f.omega[2*wp], f.omega[3*wp]
			for j := j0; j < m; j += po2 {
				p1 := j + po2m
				p2 := p1 + po2m
				p3 := p2 + po2m
				a := w[j]
				c := cmul(w[p1], w1)
				b := cmul(w[p2], w2)
				d := cmul(w[p3], w3)
				ab, amb := cadd(a, b), csub(a, b)
				cd, cmd := cadd(c, d), iturn(csub(c, d))
				w[j] = cadd(ab, cd)
				w[p1] = csub(amb, cmd)
				w[p2] = csub(ab, cd)
				w[p3] = cadd(amb, cmd)
			}
		}
	}
	sq := func(v c32) float32 { return float32(v.re*v.re) + float32(v.im*v.im) }
	h, q := m, m/2 // hlen and qlen of chfft's split
	for i := 1; i < q; i++ {
		wi, wh := w[i], w[h-i]
		x := cmul(f.coef[i], c32{wi.re - wh.re, wi.im + wh.im})
		out[i] = sq(csub(wi, x))
		out[h-i] = sq(c32{wh.re + x.re, wh.im - x.im})
	}
	r0 := w[0].re + w[0].im
	out[0] = float32(r0 * r0)
	out[q] = sq(w[q])
	rn := w[0].re - w[0].im
	out[h] = float32(rn * rn)
}
