// Portions: Copyright (c) 2024 dotX12 (shazamio-core, MIT license).
//
// Permission is hereby granted, free of charge, to any person obtaining a
// copy of this software and associated documentation files (the
// "Software"), to deal in the Software without restriction, including
// without limitation the rights to use, copy, modify, merge, publish,
// distribute, sublicense, and/or sell copies of the Software, and to
// permit persons to whom the Software is furnished to do so, subject to
// the following conditions:
//
// The above copyright notice and this permission notice shall be included
// in all copies or substantial portions of the Software.
//
// THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS
// OR IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF
// MERCHANTABILITY, FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT.
// IN NO EVENT SHALL THE AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY
// CLAIM, DAMAGES OR OTHER LIABILITY, WHETHER IN AN ACTION OF CONTRACT,
// TORT OR OTHERWISE, ARISING FROM, OUT OF OR IN CONNECTION WITH THE
// SOFTWARE OR THE USE OR OTHER DEALINGS IN THE SOFTWARE.

package songid

import (
	"encoding/binary"
	"hash/crc32"
	"math"
	"strconv"
)

// The Shazam signature, as documented by SongRec (marin-m/SongRec) and
// shazamio-core (shazamio/shazamio-core, MIT), ported from shazamio-core's
// algorithm.rs and signature_format.rs operation for operation in single
// precision, so the bytes match theirs for the same samples (see
// shazamsig_test.go):
//
//	16 kHz mono 16-bit samples, taken 128 at a time (a trailing partial
//	block is not used)
//	-> 2048-sample ring, Hann window, real FFT, |X|^2 / 2^17, floor 1e-10
//	-> "spread" copy: max over bins p..p+2, then pushed back into the
//	   frames 1, 3 and 6 blocks earlier
//	-> a bin of the frame 46 blocks back is a peak when it is at least
//	   1/64, beats its spread neighbours at bin offsets -10 -7 -4 -3 1 2 5 8
//	   49 frames back, and beats bin-1 of the spread frames at offsets
//	   -53 -45 165..200 step 7, 214..249 step 7
//	-> peak magnitude max(ln v, 1/64)*1477.3+6144, frequency refined by
//	   parabolic interpolation to 1/64 bin, kept when 250..5500 Hz
//	-> binary: 48-byte header (magic 0xcafe2580, CRC-32 of everything
//	   after byte 8, magic 0x94119c00, rate id 3<<27, samples+3840,
//	   0x7c0000), a 0x40000000 tag, then per band 0x60030040+band, length,
//	   and (pass delta, magnitude u16, bin u16) records padded to 4 bytes.

const (
	// ShazamRate is the sample rate the signature is computed at.
	ShazamRate = 16000

	shzN    = 2048
	shzHop  = 128
	shzBins = shzN/2 + 1 // 1025
	shzRing = 256
)

// shzHann is shazamio-core's HANNING_WINDOW_2048_MULTIPLIERS. That table is
// numpy.hanning(2050)[1:-1] in float32, printed to 5 significant digits
// and read back as float32; computing it the same way here reproduces all
// 2048 entries exactly (checked in shazamsig_test.go).
var shzHann = func() [shzN]float32 {
	var w [shzN]float32
	for i := range w {
		v := float32(0.5 - 0.5*math.Cos(2*math.Pi*float64(i+1)/float64(shzN+1)))
		s := strconv.FormatFloat(float64(v), 'g', 5, 64)
		f, _ := strconv.ParseFloat(s, 32)
		w[i] = float32(f)
	}
	return w
}()

type shzPeak struct {
	pass      uint32
	magnitude uint16
	bin       uint16
}

var (
	shzNeighbours  = [...]int{-10, -7, -4, -3, 1, 2, 5, 8}
	shzOtherFrames = [...]int{-53, -45, 165, 172, 179, 186, 193, 200, 214, 221, 228, 235, 242, 249}
)

// Signature returns the binary Shazam signature of mono 16-bit pcm at
// 16 kHz. Shazam expects about 12 s (3 s at the least); this does not cut
// or pad the input.
func Signature(pcm16k []int16) []byte {
	var (
		ring    [shzN]int16
		ringPos int
		frame   [shzN]float32
		ffts    = make([][shzBins]float32, shzRing)
		spread  = make([][shzBins]float32, shzRing)
		fftPos  int
		sprPos  int
		done    uint32
		bands   [4][]shzPeak
	)
	fft := newFFT32(shzN)

	for c := 0; c+shzHop <= len(pcm16k); c += shzHop {
		// do_fft
		copy(ring[ringPos:ringPos+shzHop], pcm16k[c:c+shzHop])
		ringPos = (ringPos + shzHop) & (shzN - 1)
		for i := range frame {
			frame[i] = float32(ring[(i+ringPos)&(shzN-1)]) * shzHann[i]
		}
		out := &ffts[fftPos]
		fft.power(frame[:], out[:])
		for k := range out {
			v := out[k] / float32(1<<17)
			if !(v > 1e-10) {
				v = 1e-10
			}
			out[k] = v
		}
		fftPos = (fftPos + 1) & (shzRing - 1)

		// do_peak_spreading
		sp := &spread[sprPos]
		*sp = ffts[(fftPos-1)&(shzRing-1)]
		for p := 0; p <= shzBins-3; p++ {
			sp[p] = max32(max32(sp[p], sp[p+1]), sp[p+2])
		}
		for _, back := range [...]int{1, 3, 6} {
			f := &spread[(sprPos-back)&(shzRing-1)]
			for p := range f {
				f[p] = max32(f[p], sp[p])
			}
		}
		sprPos = (sprPos + 1) & (shzRing - 1)

		done++
		if done >= 46 {
			shzRecognise(ffts, spread, fftPos, sprPos, done, &bands)
		}
	}
	return shzEncode(&bands, uint32(len(pcm16k)))
}

// max32 is Rust's f32::max for the non-NaN values seen here.
func max32(a, b float32) float32 {
	if b > a {
		return b
	}
	return a
}

// shzMag is max(ln v, 1/64) * 1477.3 + 6144 in float32. The explicit
// float32 conversion keeps the multiply and add separately rounded (Go
// may otherwise fuse them into one FMA on arm64).
func shzMag(v float32) float32 {
	l := logf32(v)
	l = max32(l, 1.0/64)
	return float32(l*1477.3) + 6144
}

// rustI32 is Rust's saturating `f32 as i32`.
func rustI32(f float32) int32 {
	switch {
	case f != f:
		return 0
	case f >= 2147483647:
		return math.MaxInt32
	case f <= -2147483648:
		return math.MinInt32
	}
	return int32(f)
}

// rustU16 is Rust's saturating `f32 as u16`.
func rustU16(f float32) uint16 {
	switch {
	case f != f || f <= 0:
		return 0
	case f >= 65535:
		return 65535
	}
	return uint16(f)
}

func shzRecognise(ffts, spread [][shzBins]float32, fftPos, sprPos int, done uint32, bands *[4][]shzPeak) {
	f46 := &ffts[(fftPos-46)&(shzRing-1)]
	s49 := &spread[(sprPos-49)&(shzRing-1)]
	for bin := 10; bin <= 1014; bin++ {
		v := f46[bin]
		if !(v >= 1.0/64 && v >= s49[bin-1]) {
			continue
		}
		var maxN float32
		for _, o := range shzNeighbours {
			maxN = max32(maxN, s49[bin+o])
		}
		if !(v > maxN) {
			continue
		}
		maxO := maxN
		for _, o := range shzOtherFrames {
			maxO = max32(maxO, spread[(sprPos+o)&(shzRing-1)][bin-1])
		}
		if !(v > maxO) {
			continue
		}
		mag := shzMag(v)
		before := shzMag(f46[bin-1])
		after := shzMag(f46[bin+1])
		v1 := mag*2 - before - after
		v2 := (after - before) * 32 / v1
		corrected := uint16(int32(bin*64) + rustI32(v2)) // Rust: wrapping add, then `as u16`
		hz := float32(corrected) * float32(16000.0/2.0/1024.0/64.0)
		var band int
		switch h := rustI32(hz); {
		case h >= 250 && h <= 519:
			band = 0
		case h >= 520 && h <= 1449:
			band = 1
		case h >= 1450 && h <= 3499:
			band = 2
		case h >= 3500 && h <= 5500:
			band = 3
		default:
			continue
		}
		bands[band] = append(bands[band], shzPeak{pass: done - 46, magnitude: rustU16(mag), bin: corrected})
	}
}

func shzEncode(bands *[4][]shzPeak, samples uint32) []byte {
	le := binary.LittleEndian
	buf := make([]byte, 56, 56+4096)
	le.PutUint32(buf[0:], 0xcafe2580)
	le.PutUint32(buf[12:], 0x94119c00)
	le.PutUint32(buf[28:], 3<<27) // 16000 Hz
	le.PutUint32(buf[40:], samples+3840)
	le.PutUint32(buf[44:], (15<<19)+0x40000)
	le.PutUint32(buf[48:], 0x40000000)
	for band, peaks := range bands {
		if len(peaks) == 0 {
			continue
		}
		var pb []byte
		var pass uint32
		for _, p := range peaks {
			if p.pass-pass >= 255 {
				pb = append(pb, 0xff)
				pb = le.AppendUint32(pb, p.pass)
				pass = p.pass
			}
			pb = append(pb, byte(p.pass-pass))
			pb = le.AppendUint16(pb, p.magnitude)
			pb = le.AppendUint16(pb, p.bin)
			pass = p.pass
		}
		buf = le.AppendUint32(buf, 0x60030040+uint32(band))
		buf = le.AppendUint32(buf, uint32(len(pb)))
		buf = append(buf, pb...)
		for i := 0; i < (4-len(pb)%4)%4; i++ {
			buf = append(buf, 0)
		}
	}
	size := uint32(len(buf) - 48)
	le.PutUint32(buf[8:], size)
	le.PutUint32(buf[52:], size)
	le.PutUint32(buf[4:], crc32.ChecksumIEEE(buf[8:]))
	return buf
}
