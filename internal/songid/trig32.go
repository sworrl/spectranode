// Portions: origin FreeBSD /usr/src/lib/msun/src/k_cosf.c and k_sinf.c,
// as in musl's __cosdf.c and __sindf.c. Conversion to float by Ian Lance
// Taylor, Cygnus Support. Debugged and optimized by Bruce D. Evans.
//
// Copyright (C) 1993 by Sun Microsystems, Inc. All rights reserved.
//
// Developed at SunPro, a Sun Microsystems, Inc. business.
// Permission to use, copy, modify, and distribute this
// software is freely granted, provided that this notice
// is preserved.

package songid

import "math"

// Single-precision cos and sin as musl computes them (FreeBSD's
// k_cosf.c/k_sinf.c kernels, Copyright (C) 1993 Sun Microsystems, freely
// distributable; musl MIT), for |x| <= 5*pi/4, which covers every FFT
// twiddle angle. The reference signature generator gets its twiddles
// from the platform cosf/sinf; Go's math.Cos rounded to float32 differs
// from musl's in 2 of the 766 twiddles used here and glibc's differs in
// about 30. Matching musl makes the signature byte-identical to the
// reference built against musl. Products are written as float64(a*b) so
// Go never fuses them into FMAs.

const (
	kcC0 = -0x1ffffffd0c5e81p-54
	kcC1 = 0x155553e1053a42p-57
	kcC2 = -0x16c087e80f1e27p-62
	kcC3 = 0x199342e0ee5069p-68

	ksS1 = -0x15555554cbac77p-55
	ksS2 = 0x111110896efbb2p-59
	ksS3 = -0x1a00f9e2cae774p-65
	ksS4 = 0x16cd878c3b46a7p-71

	pio2x1 = 1 * math.Pi / 2
	pio2x2 = 2 * math.Pi / 2
)

func kcosf(x float64) float32 {
	z := x * x
	w := z * z
	r := kcC2 + float64(z*kcC3)
	return float32(((1.0 + float64(z*kcC0)) + float64(w*kcC1)) + float64(float64(w*z)*r))
}

func ksinf(x float64) float32 {
	z := x * x
	w := z * z
	r := ksS3 + float64(z*ksS4)
	s := z * x
	return float32((x + float64(s*(ksS1+float64(z*ksS2)))) + float64(float64(s*w)*r))
}

func cosf32(x float32) float32 {
	ix := math.Float32bits(x)
	sign := ix>>31 != 0
	ix &= 0x7fffffff
	xd := float64(x)
	switch {
	case ix <= 0x3f490fda: // |x| <= pi/4
		if ix < 0x39800000 {
			return 1
		}
		return kcosf(xd)
	case ix <= 0x407b53d1: // |x| <= 5pi/4
		if ix > 0x4016cbe3 { // |x| > 3pi/4
			if sign {
				return -kcosf(xd + pio2x2)
			}
			return -kcosf(xd - pio2x2)
		}
		if sign {
			return ksinf(xd + pio2x1)
		}
		return ksinf(pio2x1 - xd)
	}
	return float32(math.Cos(xd))
}

func sinf32(x float32) float32 {
	ix := math.Float32bits(x)
	sign := ix>>31 != 0
	ix &= 0x7fffffff
	xd := float64(x)
	switch {
	case ix <= 0x3f490fda:
		if ix < 0x39800000 {
			return x
		}
		return ksinf(xd)
	case ix <= 0x407b53d1:
		if ix <= 0x4016cbe3 {
			if sign {
				return -kcosf(xd + pio2x1)
			}
			return kcosf(xd - pio2x1)
		}
		if sign {
			return ksinf(-(xd + pio2x2))
		}
		return ksinf(-(xd - pio2x2))
	}
	return float32(math.Sin(xd))
}
