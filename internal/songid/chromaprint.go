// Portions: Copyright (C) 2010-2016 Lukas Lalinsky (chromaprint, MIT license;
// only chromaprint's MIT-licensed files were used, none of its LGPL
// FFmpeg resampler).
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
	"encoding/base64"
	"errors"
	"math"
)

// Chromaprint's default algorithm (TEST2, the one AcoustID indexes), from
// upstream acoustid/chromaprint (MIT-licensed core, Lukas Lalinsky):
//
//	audio at 11025 Hz mono, 16-bit
//	-> frames of 4096 samples every 1365 (2/3 overlap), Hamming window
//	-> power spectrum, bins 28..3520 Hz folded into 12 pitch classes
//	-> 5-tap chroma filter (0.25 0.75 1 0.75 0.25) over time
//	-> each 12-vector scaled to unit length (zeroed below 0.01)
//	-> a rolling integral image of those vectors
//	-> 16 Haar-like filters, each quantized to 2 bits, Gray coded
//	-> one 32-bit sub-fingerprint per frame (about 8 per second)
//
// The fingerprint string AcoustID takes is the sub-fingerprints XOR-delta
// coded, packed into 3-bit and 5-bit fields and base64url encoded without
// padding. On input already at 11025 Hz this matches fpcalc bit for bit
// (see chromaprint_test.go); other rates go through resampleInt16, which
// differs slightly from FFmpeg's resampler that fpcalc uses.

const (
	// ChromaprintRate is the rate Chromaprint works at.
	ChromaprintRate = 11025
	// ChromaprintAlgorithm is the algorithm id written into the
	// compressed fingerprint (CHROMAPRINT_ALGORITHM_TEST2 = 1).
	ChromaprintAlgorithm = 1

	cpFrame     = 4096
	cpOverlap   = cpFrame - cpFrame/3 // 2731
	cpStep      = cpFrame - cpOverlap // 1365
	cpMinFreq   = 28
	cpMaxFreq   = 3520
	cpBands     = 12
	cpMaxFilter = 16 // widest classifier filter, in frames
)

var cpChromaFilter = [5]float64{0.25, 0.75, 1.0, 0.75, 0.25}

// cpClassifier is one of the 16 classifiers: a Haar-like filter over the
// integral image and the three thresholds that quantize its output.
// Field order follows chromaprint's Filter(type, y, height, width) and
// Quantizer(t0, t1, t2); y and height run along the 12 chroma bands,
// width along time.
type cpClassifier struct {
	typ, y, height, width int
	t0, t1, t2            float64
}

// cpTest2 is kClassifiersTest2 from fingerprinter_configuration.cpp.
var cpTest2 = [16]cpClassifier{
	{0, 4, 3, 15, 1.98215, 2.35817, 2.63523},
	{4, 4, 6, 15, -1.03809, -0.651211, -0.282167},
	{1, 0, 4, 16, -0.298702, 0.119262, 0.558497},
	{3, 8, 2, 12, -0.105439, 0.0153946, 0.135898},
	{3, 4, 4, 8, -0.142891, 0.0258736, 0.200632},
	{4, 0, 3, 5, -0.826319, -0.590612, -0.368214},
	{1, 2, 2, 9, -0.557409, -0.233035, 0.0534525},
	{2, 7, 3, 4, -0.0646826, 0.00620476, 0.0784847},
	{2, 6, 2, 16, -0.192387, -0.029699, 0.215855},
	{2, 1, 3, 2, -0.0397818, -0.00568076, 0.0292026},
	{5, 10, 1, 15, -0.53823, -0.369934, -0.190235},
	{3, 6, 2, 10, -0.124877, 0.0296483, 0.139239},
	{2, 1, 1, 14, -0.101475, 0.0225617, 0.231971},
	{3, 5, 6, 4, -0.0799915, -0.00729616, 0.063262},
	{1, 9, 2, 12, -0.272556, 0.019424, 0.302559},
	{3, 4, 2, 14, -0.164292, -0.0321188, 0.0846339},
}

// cpTables holds what depends only on the frame size: the window and the
// FFT bin to pitch class map.
type cpTables struct {
	window         [cpFrame]float32
	minIdx, maxIdx int
	note           [cpFrame / 2]int8
}

var cpTab = func() *cpTables {
	t := &cpTables{}
	// PrepareHammingWindow(..., 1.0/INT16_MAX), stored as float as the
	// FFmpeg/kissfft back ends do.
	for i := range t.window {
		t.window[i] = float32((1.0 / 32767) * (0.54 - 0.46*math.Cos(float64(i)*2.0*math.Pi/float64(cpFrame-1))))
	}
	freqToIndex := func(f float64) int { return int(roundHalfAway(cpFrame * f / ChromaprintRate)) }
	t.minIdx = max(1, freqToIndex(cpMinFreq))
	t.maxIdx = min(cpFrame/2, freqToIndex(cpMaxFreq))
	for i := t.minIdx; i < t.maxIdx; i++ {
		freq := float64(i) * ChromaprintRate / cpFrame
		octave := math.Log(freq/(440.0/16.0)) / math.Log(2.0)
		t.note[i] = int8(cpBands * (octave - math.Floor(octave)))
	}
	return t
}()

func roundHalfAway(x float64) float64 {
	if x >= 0 {
		return math.Floor(x + 0.5)
	}
	return math.Ceil(x - 0.5)
}

// Chromaprint returns the raw sub-fingerprints of mono 16-bit pcm at
// rate Hz (what `fpcalc -raw` prints). Input not at 11025 Hz is resampled
// first. It needs at least about 3 s of audio (19 frames of 4096 samples
// at 11025 Hz); shorter input gives an empty result.
func Chromaprint(pcm []int16, rate int) []uint32 {
	if rate != ChromaprintRate {
		pcm = resampleInt16(pcm, rate, ChromaprintRate)
	}
	t := cpTab
	fft := newRealFFT(cpFrame)
	frame := make([]float32, cpFrame)
	spec := make([]float64, cpFrame/2+1)

	var hist [5][cpBands]float64 // chroma filter input, oldest first once full
	nHist := 0
	img := newIntegralImage(cpBands)
	var out []uint32

	for start := 0; start+cpFrame <= len(pcm); start += cpStep {
		for i := 0; i < cpFrame; i++ {
			frame[i] = float32(pcm[start+i]) * t.window[i]
		}
		fft.power(frame, spec)

		var chroma [cpBands]float64
		for i := t.minIdx; i < t.maxIdx; i++ {
			chroma[t.note[i]] += spec[i]
		}

		// Chroma filter: a 5-frame FIR, emitting once 5 frames are in.
		if nHist < 5 {
			hist[nHist] = chroma
			nHist++
			if nHist < 5 {
				continue
			}
		} else {
			copy(hist[:4], hist[1:])
			hist[4] = chroma
		}
		var filt [cpBands]float64
		for b := 0; b < cpBands; b++ {
			for j := 0; j < 5; j++ {
				filt[b] += hist[j][b] * cpChromaFilter[j]
			}
		}

		// Normalise to unit length; near-silence becomes all zero.
		var sq float64
		for _, v := range filt {
			sq += v * v
		}
		norm := 0.0
		if sq > 0 {
			norm = math.Sqrt(sq)
		}
		if norm < 0.01 {
			filt = [cpBands]float64{}
		} else {
			for b := range filt {
				filt[b] /= norm
			}
		}

		img.addRow(filt[:])
		if img.rows >= cpMaxFilter {
			out = append(out, img.subFingerprint(img.rows-cpMaxFilter))
		}
	}
	return out
}

// integralImage is chromaprint's RollingIntegralImage: cumulative sums
// over time (rows) and chroma (columns), keeping the last 256+1 rows.
type integralImage struct {
	cols, rows int
	data       []float64
}

const imgMaxRows = 256 + 1

func newIntegralImage(cols int) *integralImage {
	return &integralImage{cols: cols, data: make([]float64, imgMaxRows*cols)}
}

func (m *integralImage) row(i int) []float64 {
	i %= imgMaxRows
	return m.data[i*m.cols : (i+1)*m.cols]
}

func (m *integralImage) addRow(v []float64) {
	cur := m.row(m.rows)
	var s float64
	for c, x := range v { // std::partial_sum
		s += x
		cur[c] = s
	}
	if m.rows > 0 {
		last := m.row(m.rows - 1)
		for c := range cur {
			cur[c] = last[c] + cur[c]
		}
	}
	m.rows++
}

// area sums rows [r1, r2) and columns [c1, c2).
func (m *integralImage) area(r1, c1, r2, c2 int) float64 {
	if r1 == r2 || c1 == c2 {
		return 0
	}
	if r1 == 0 {
		row := m.row(r2 - 1)
		if c1 == 0 {
			return row[c2-1]
		}
		return row[c2-1] - row[c1-1]
	}
	row1, row2 := m.row(r1-1), m.row(r2-1)
	if c1 == 0 {
		return row2[c2-1] - row1[c2-1]
	}
	return row2[c2-1] - row1[c2-1] - row2[c1-1] + row1[c1-1]
}

func subtractLog(a, b float64) float64 { return math.Log((1.0 + a) / (1.0 + b)) }

// apply is chromaprint's Filter::Apply at time offset x.
func (c *cpClassifier) apply(m *integralImage, x int) float64 {
	y, w, h := c.y, c.width, c.height
	switch c.typ {
	case 0:
		return subtractLog(m.area(x, y, x+w, y+h), 0)
	case 1:
		h2 := h / 2
		return subtractLog(m.area(x, y+h2, x+w, y+h), m.area(x, y, x+w, y+h2))
	case 2:
		w2 := w / 2
		return subtractLog(m.area(x+w2, y, x+w, y+h), m.area(x, y, x+w2, y+h))
	case 3:
		w2, h2 := w/2, h/2
		a := m.area(x, y+h2, x+w2, y+h) + m.area(x+w2, y, x+w, y+h2)
		b := m.area(x, y, x+w2, y+h2) + m.area(x+w2, y+h2, x+w, y+h)
		return subtractLog(a, b)
	case 4:
		h3 := h / 3
		a := m.area(x, y+h3, x+w, y+2*h3)
		b := m.area(x, y, x+w, y+h3) + m.area(x, y+2*h3, x+w, y+h)
		return subtractLog(a, b)
	case 5:
		w3 := w / 3
		a := m.area(x+w3, y, x+2*w3, y+h)
		b := m.area(x, y, x+w3, y+h) + m.area(x+2*w3, y, x+w, y+h)
		return subtractLog(a, b)
	}
	return 0
}

func (c *cpClassifier) quantize(v float64) uint32 {
	if v < c.t1 {
		if v < c.t0 {
			return 0
		}
		return 1
	}
	if v < c.t2 {
		return 2
	}
	return 3
}

var grayCode = [4]uint32{0, 1, 3, 2}

func (m *integralImage) subFingerprint(offset int) uint32 {
	var bits uint32
	for i := range cpTest2 {
		c := &cpTest2[i]
		bits = bits<<2 | grayCode[c.quantize(c.apply(m, offset))]
	}
	return bits
}

// ---------------------------------------------------------------- string form

var b64url = base64.RawURLEncoding

// EncodeFingerprint compresses raw sub-fingerprints into the string form
// AcoustID and `fpcalc` use (algorithm byte, 24-bit count, 3-bit "normal"
// bit gaps, 5-bit overflow, base64url without padding).
func EncodeFingerprint(raw []uint32, algorithm int) string {
	var normal, exceptional []byte
	put := func(x uint32) {
		bit, last := 1, 0
		for x != 0 {
			if x&1 != 0 {
				v := bit - last
				if v >= 7 {
					normal = append(normal, 7)
					exceptional = append(exceptional, byte(v-7))
				} else {
					normal = append(normal, byte(v))
				}
				last = bit
			}
			x >>= 1
			bit++
		}
		normal = append(normal, 0)
	}
	for i, x := range raw {
		if i == 0 {
			put(x)
		} else {
			put(x ^ raw[i-1])
		}
	}
	n := len(raw)
	out := []byte{byte(algorithm), byte(n >> 16), byte(n >> 8), byte(n)}
	out = packBits(out, normal, 3)
	out = packBits(out, exceptional, 5)
	return b64url.EncodeToString(out)
}

// packBits appends values of width bits each, least significant bit
// first, which is what chromaprint's PackInt3Array/PackInt5Array produce.
func packBits(dst, vals []byte, width uint) []byte {
	var acc uint32
	var nbits uint
	for _, v := range vals {
		acc |= uint32(v&(1<<width-1)) << nbits
		nbits += width
		for nbits >= 8 {
			dst = append(dst, byte(acc))
			acc >>= 8
			nbits -= 8
		}
	}
	if nbits > 0 {
		dst = append(dst, byte(acc))
	}
	return dst
}

// DecodeFingerprint reverses EncodeFingerprint.
func DecodeFingerprint(s string) (raw []uint32, algorithm int, err error) {
	b, err := b64url.DecodeString(s)
	if err != nil {
		return nil, 0, err
	}
	if len(b) < 4 {
		return nil, 0, errors.New("songid: fingerprint too short")
	}
	algorithm = int(b[0])
	n := int(b[1])<<16 | int(b[2])<<8 | int(b[3])
	if n == 0 {
		return nil, algorithm, nil
	}
	body := b[4:]
	// Read 3-bit values until n zero terminators have been seen.
	var normal []byte
	pos, zeros := 0, 0
	for zeros < n {
		if pos+3 > len(body)*8 {
			return nil, 0, errors.New("songid: fingerprint truncated")
		}
		v := readBits(body, pos, 3)
		pos += 3
		normal = append(normal, v)
		if v == 0 {
			zeros++
		}
	}
	excStart := (pos + 7) / 8 * 8
	exc := excStart
	raw = make([]uint32, 0, n)
	var x uint32
	bit := 0
	for _, v := range normal {
		if v == 0 {
			if len(raw) > 0 {
				x ^= raw[len(raw)-1]
			}
			raw = append(raw, x)
			x, bit = 0, 0
			continue
		}
		gap := int(v)
		if v == 7 {
			if exc+5 > len(body)*8 {
				return nil, 0, errors.New("songid: fingerprint truncated")
			}
			gap += int(readBits(body, exc, 5))
			exc += 5
		}
		bit += gap
		if bit > 32 {
			return nil, 0, errors.New("songid: fingerprint corrupt")
		}
		x |= 1 << (bit - 1)
	}
	return raw, algorithm, nil
}

func readBits(b []byte, pos int, width int) byte {
	var v uint32
	for i := 0; i < width; i++ {
		p := pos + i
		if b[p/8]>>(p%8)&1 != 0 {
			v |= 1 << i
		}
	}
	return byte(v)
}

// HammingBER is the fraction of differing bits between two raw
// fingerprints over their common length (0 = identical, about 0.5 =
// unrelated audio).
func HammingBER(a, b []uint32) float64 {
	n := min(len(a), len(b))
	if n == 0 {
		return 1
	}
	diff := 0
	for i := 0; i < n; i++ {
		x := a[i] ^ b[i]
		for x != 0 {
			x &= x - 1
			diff++
		}
	}
	return float64(diff) / float64(32*n)
}
