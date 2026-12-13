package dsp

// DCS (Digital-Coded Squelch, "DPL"): instead of a CTCSS tone, the radio
// sends a 23-bit Golay codeword over and over at 134.4 bit/s below 300 Hz:
// 12 data bits (a 3-digit octal code and the fixed bits 100) and 11 parity
// bits. Decoding is slicing the sub-audible signal into bits at 134.4 bit/s
// and finding a window that is a valid codeword for one of the standard
// codes. A codeword's cyclic shifts are also codewords, so some codes read
// as others (D023 is also D340 and D766); all matches are reported.
//
// The bit order and generator convention differ between write-ups, so the
// table holds each code in both generator forms and both bit orders, and
// the received stream is matched in both polarities (DxxxN / DxxxI).

import (
	"fmt"
	"math"
	"sort"
	"sync"
)

// DCSCodes are the 104 standard codes (octal).
var DCSCodes = []int{0o23, 0o25, 0o26, 0o31, 0o32, 0o36, 0o43, 0o47, 0o51, 0o53, 0o54, 0o65, 0o71, 0o72, 0o73, 0o74,
	0o114, 0o115, 0o116, 0o122, 0o125, 0o131, 0o132, 0o134, 0o143, 0o145, 0o152, 0o155, 0o156, 0o162, 0o165, 0o172, 0o174,
	0o205, 0o212, 0o223, 0o225, 0o226, 0o243, 0o244, 0o245, 0o246, 0o251, 0o252, 0o255, 0o261, 0o263, 0o265, 0o266, 0o271, 0o274,
	0o306, 0o311, 0o315, 0o325, 0o331, 0o332, 0o343, 0o346, 0o351, 0o356, 0o364, 0o365, 0o371,
	0o411, 0o412, 0o413, 0o423, 0o431, 0o432, 0o445, 0o446, 0o452, 0o454, 0o455, 0o462, 0o464, 0o465, 0o466,
	0o503, 0o506, 0o516, 0o523, 0o526, 0o532, 0o546, 0o565, 0o606, 0o612, 0o624, 0o627, 0o631, 0o632, 0o654, 0o662, 0o664,
	0o703, 0o712, 0o723, 0o731, 0o732, 0o734, 0o743, 0o754}

const dcsBaud = 134.4

// golayParity is the 11 parity bits of 12 info bits for generator g
// (degree 11): the remainder of info·x¹¹ divided by g.
func golayParity(info uint32, g uint32) uint32 {
	r := info << 11
	for b := 22; b >= 11; b-- {
		if r&(1<<b) != 0 {
			r ^= g << (b - 11)
		}
	}
	return r & 0x7FF
}

func rev23(v uint32) uint32 {
	var o uint32
	for i := 0; i < 23; i++ {
		if v&(1<<i) != 0 {
			o |= 1 << (22 - i)
		}
	}
	return o
}

// DCSCodeword is the 23-bit word for code c, info bits = code (9 bits,
// low) + 100 (bits 9–11), parity above, generator 0xC75 (x¹¹+x¹⁰+x⁶+x⁵+x⁴+x²+1).
func DCSCodeword(c int) uint32 {
	info := uint32(c)&0x1FF | 0b100<<9
	return info | golayParity(info, 0xC75)<<12
}

var dcsTable struct {
	once sync.Once
	m    map[uint32]int // word → code (all variants)
}

func dcsLookup() map[uint32]int {
	dcsTable.once.Do(func() {
		m := map[uint32]int{}
		for _, c := range DCSCodes {
			info := uint32(c)&0x1FF | 0b100<<9
			for _, g := range []uint32{0xC75, 0xAE3} {
				w := info | golayParity(info, g)<<12
				m[w] = c
				m[rev23(w)] = c
			}
		}
		dcsTable.m = m
	})
	return dcsTable.m
}

// DCSResult is a decoded code.
type DCSResult struct {
	Code     int  // octal value, e.g. 0o23
	Inverted bool // received with inverted polarity (DxxxI)
	Hits     int  // matching windows
	Also     []int
}

// String is "D023N" / "D023I".
func (r DCSResult) String() string {
	pol := "N"
	if r.Inverted {
		pol = "I"
	}
	return fmt.Sprintf("D%03o%s", r.Code, pol)
}

// DCS decodes a code from sub-audible audio x at fs (≈1 kHz, low-passed
// below 300 Hz, at least 1 s: 134 bits, about 6 codewords). ok is false if
// no code repeats at least 3 times.
func DCS(x []float32, fs float64) (DCSResult, bool) {
	if float64(len(x)) < fs {
		return DCSResult{}, false
	}
	var m float64
	for _, v := range x {
		m += float64(v)
	}
	m /= float64(len(x))
	tab := dcsLookup()
	sps := fs / dcsBaud
	type key struct {
		code int
		inv  bool
	}
	best := map[key]int{}
	for ph := 0.0; ph < sps; ph += sps / 8 {
		var bits []uint8
		for t := ph + sps/2; int(t) < len(x); t += sps {
			b := uint8(0)
			if float64(x[int(t)]) > m {
				b = 1
			}
			bits = append(bits, b)
		}
		if len(bits) < 23*3 {
			continue
		}
		counts := map[key]int{}
		var w uint32
		for i, b := range bits {
			w = (w>>1 | uint32(b)<<22) & 0x7FFFFF
			if i < 22 {
				continue
			}
			if c, ok := tab[w]; ok {
				counts[key{c, false}]++
			}
			if c, ok := tab[^w&0x7FFFFF]; ok {
				counts[key{c, true}]++
			}
		}
		for k, n := range counts {
			if n > best[k] {
				best[k] = n
			}
		}
	}
	var ks []key
	for k, n := range best {
		if n >= 3 {
			ks = append(ks, k)
		}
	}
	if len(ks) == 0 {
		return DCSResult{}, false
	}
	sort.Slice(ks, func(i, j int) bool {
		if best[ks[i]] != best[ks[j]] {
			return best[ks[i]] > best[ks[j]]
		}
		return ks[i].code < ks[j].code
	})
	r := DCSResult{Code: ks[0].code, Inverted: ks[0].inv, Hits: best[ks[0]]}
	for _, k := range ks[1:] {
		if k.inv == r.Inverted && best[k] >= r.Hits/2 {
			r.Also = append(r.Also, k.code)
		}
	}
	return r, true
}

// DCSWave synthesizes a DCS bit stream for tests: the codeword for c sent
// repeatedly LSB first at 134.4 bit/s, filtered like a radio's.
func DCSWave(c int, inverted bool, seconds, fs, amp float64) []float32 {
	w := DCSCodeword(c)
	n := int(seconds * fs)
	raw := make([]float32, n)
	for i := range raw {
		bit := int(float64(i)/fs*dcsBaud) % 23
		v := float64(w >> uint(bit) & 1)
		if inverted {
			v = 1 - v
		}
		raw[i] = float32(amp * (2*v - 1))
	}
	k := int(fs / 600) // a little rounding, like the radio's low-pass
	out := make([]float32, n)
	for i := range raw {
		var s float32
		for j := -k; j <= k; j++ {
			s += raw[min(max(i+j, 0), n-1)]
		}
		out[i] = s / float32(2*k+1)
	}
	_ = math.Pi
	return out
}
