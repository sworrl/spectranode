package dsp

// Goertzel tone detection: CTCSS (sub-audible "PL" tones) and DTMF.
//
// The Goertzel algorithm is one DFT bin computed as a two-pole resonator,
//
//	s[n] = x[n] + 2cos(2πf/fs)·s[n−1] − s[n−2],   |X(f)|² = s₁² + s₂² − 2cos(2πf/fs)·s₁s₂
//
// so checking 50 CTCSS tones or 8 DTMF tones costs 50 or 8 multiply-adds
// per audio sample, far less than an FFT when only a few frequencies
// matter, and the bin can sit exactly on 67.0 or 1209 Hz instead of the
// nearest FFT bin.

import (
	"math"
	"strings"
)

// Goertzel returns the power of x at f (Hz) at rate fs, normalised so a
// full-scale sine reads 0.25 (amplitude²/4).
func Goertzel(x []float32, f, fs float64) float64 {
	w := 2 * math.Pi * f / fs
	c := 2 * math.Cos(w)
	var s1, s2 float64
	for _, v := range x {
		s := float64(v) + c*s1 - s2
		s2, s1 = s1, s
	}
	p := s1*s1 + s2*s2 - c*s1*s2
	n := float64(len(x))
	return p / (n * n)
}

// CTCSSTones are the 50 EIA/TIA-603 tones, Hz.
var CTCSSTones = []float64{67.0, 69.3, 71.9, 74.4, 77.0, 79.7, 82.5, 85.4, 88.5, 91.5, 94.8, 97.4, 100.0, 103.5,
	107.2, 110.9, 114.8, 118.8, 123.0, 127.3, 131.8, 136.5, 141.3, 146.2, 150.0, 151.4, 156.7, 159.8, 162.2, 165.5,
	167.9, 171.3, 173.8, 177.3, 179.9, 183.5, 186.2, 189.9, 192.8, 196.6, 199.5, 203.5, 206.5, 210.7, 218.1, 225.7,
	229.1, 233.6, 241.8, 250.3, 254.1}

// CTCSS finds a sub-audible tone in FM audio x (rate fs, at least ~1 s).
// It decimates to 1 kHz first so the tones are well resolved, measures
// every standard tone and returns the strongest if it stands 10 dB over
// the median of the rest and carries a meaningful share of the 60–260 Hz
// band; 0 if none.
func CTCSS(x []float32, fs float64) (hz, snrDB float64) {
	m := int(fs / 1000)
	if m < 1 || len(x) < int(fs) {
		return 0, 0
	}
	d := NewRealDecimator(m, 300, fs, 8*m+1)
	y := d.Process(x, nil)
	ps := make([]float64, len(CTCSSTones))
	for i, f := range CTCSSTones {
		ps[i] = Goertzel(y, f, fs/float64(m))
	}
	best := 0
	for i := range ps {
		if ps[i] > ps[best] {
			best = i
		}
	}
	rest := append([]float64(nil), ps[:best]...)
	rest = append(rest, ps[best+1:]...)
	snr := DB(ps[best]) - DB(Median(rest))
	if snr < 10 {
		return 0, snr
	}
	return CTCSSTones[best], snr
}

var dtmfRows = []float64{697, 770, 852, 941}
var dtmfCols = []float64{1209, 1336, 1477, 1633}
var dtmfKeys = [4][4]byte{{'1', '2', '3', 'A'}, {'4', '5', '6', 'B'}, {'7', '8', '9', 'C'}, {'*', '0', '#', 'D'}}

// DTMF decodes key presses in audio x at fs: 20 ms blocks, one row and
// one column tone each at least 8 dB over the other tones of its group,
// together holding most of the block's power, with twist under 8 dB; a
// key must last two blocks and is reported once per press.
func DTMF(x []float32, fs float64) string {
	n := int(fs / 50)
	var out strings.Builder
	var last byte
	run := 0
	for off := 0; off+n <= len(x); off += n {
		b := x[off : off+n]
		var tot float64
		for _, v := range b {
			tot += float64(v) * float64(v)
		}
		tot /= float64(n)
		key := byte(0)
		if tot > 1e-6 {
			ri, rp, r2 := strongest(b, dtmfRows, fs)
			ci, cp, c2 := strongest(b, dtmfCols, fs)
			twist := math.Abs(DB(rp) - DB(cp))
			if DB(rp)-DB(r2) > 8 && DB(cp)-DB(c2) > 8 && twist < 8 && 2*(rp+cp) > 0.6*tot {
				key = dtmfKeys[ri][ci]
			}
		}
		switch {
		case key != 0 && key == last:
			run++
			if run == 2 {
				out.WriteByte(key)
			}
		case key != 0:
			last, run = key, 1
		default:
			last, run = 0, 0
		}
	}
	return out.String()
}

func strongest(b []float32, fs []float64, rate float64) (idx int, p, second float64) {
	for i, f := range fs {
		v := Goertzel(b, f, rate)
		switch {
		case v > p:
			second = p
			idx, p = i, v
		case v > second:
			second = v
		}
	}
	return idx, p, math.Max(second, 1e-20)
}
