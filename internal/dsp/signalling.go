package dsp

// In-band signalling on analog FM, from the clip's audio (16 kHz):
//
//   - single tones, found by a short-time spectrum (16 ms Hann windows
//     every 4 ms, one peak holding ≥ 80% of the 250–3500 Hz power), merged
//     into steady segments, then read as
//   - a 1750 Hz tone burst (European repeater access), ≥ 200 ms;
//   - a 2-tone sequential page (Motorola Quik-Call and the like): tone A
//     0.25–1.6 s straight into a different tone B 0.5–8 s;
//   - 5/6-tone selcall: 4–8 back-to-back tones of 33–100 ms that all fall
//     on one standard's table (ZVEI 70 ms, CCIR 100 ms, EEA 40 ms, EIA
//     33 ms; "E" repeats the previous digit);
//   - the NOAA 1050 Hz warning alarm tone;
//   - MDC-1200: Motorola's 1200 bit/s MSK burst (1200 Hz for a bit that
//     repeats the last one, 1800 Hz for one that changes it, so the bit is
//     the sign of the waveform at a fixed point in each bit), the 40-bit
//     sync 07 09 2A 44 6F, then 112 bits interleaved 16×7 carrying op,
//     argument, unit ID and a CRC-16 (CCITT polynomial, bits reflected,
//     inverted), with a rate-½ convolutional parity half used to fix a
//     single bad bit; the frame layout follows Matthew Kaufman's
//     mdc-encode-decode, written afresh here;
//   - any other 1200/1800 Hz FFSK burst (FleetSync and other 1200 baud
//     formats): reported as such, not decoded.
//
// DTMF stays with DTMF() in goertzel.go.

import (
	"fmt"
	"math"
	"math/bits"
	"sort"
	"strings"
)

// SigEvent is one piece of signalling heard.
type SigEvent struct {
	Kind   string    `json:"kind"`  // dtmf tone_1750 two_tone long_tone selcall noaa_1050 mdc1200 ffsk
	Label  string    `json:"label"` // what to show: "MDC-1200 ID 1234 (PTT ID, at key-up)"
	Value  string    `json:"value,omitempty"`
	AtS    float64   `json:"at_s"`
	DurS   float64   `json:"dur_s,omitempty"`
	Hz     []float64 `json:"hz,omitempty"`
	Detail string    `json:"detail,omitempty"`
}

// ToneSeg is one steady single tone.
type ToneSeg struct {
	Hz     float64
	StartS float64
	EndS   float64
	Purity float64
}

func (t ToneSeg) dur() float64 { return t.EndS - t.StartS }

const (
	sgWin = 256
	sgHop = 64
	sgFFT = 1024
)

// ToneSegments finds the steady single tones in audio x at fs.
func ToneSegments(x []float32, fs float64) []ToneSeg {
	if len(x) < sgWin {
		return nil
	}
	fft := NewFFT(sgFFT)
	win := make([]float64, sgWin)
	for i := range win {
		win[i] = 0.5 - 0.5*math.Cos(2*math.Pi*float64(i)/float64(sgWin-1))
	}
	bin := fs / sgFFT
	lo, hi := int(250/bin), int(3500/bin)
	lobe := int(math.Ceil(2*fs/sgWin/bin)) + 1 // Hann main lobe half-width in padded bins
	buf := make([]complex128, sgFFT)
	p := make([]float64, sgFFT/2)
	type frame struct {
		hz, pur float64
	}
	var frames []frame
	for off := 0; off+sgWin <= len(x); off += sgHop {
		for i := range buf {
			buf[i] = 0
		}
		for i := 0; i < sgWin; i++ {
			buf[i] = complex(float64(x[off+i])*win[i], 0)
		}
		fft.Transform(buf)
		var tot float64
		km := lo
		for k := lo; k <= hi; k++ {
			p[k] = real(buf[k])*real(buf[k]) + imag(buf[k])*imag(buf[k])
			tot += p[k]
			if p[k] > p[km] {
				km = k
			}
		}
		if tot < 1e-9 || km <= lo || km >= hi {
			frames = append(frames, frame{})
			continue
		}
		var pk float64
		for k := max(lo, km-lobe); k <= min(hi, km+lobe); k++ {
			pk += p[k]
		}
		pur := pk / tot
		if pur < 0.8 {
			frames = append(frames, frame{})
			continue
		}
		y0, y1, y2 := DB(p[km-1]), DB(p[km]), DB(p[km+1])
		d := 0.0
		if den := y0 - 2*y1 + y2; den < 0 {
			d = 0.5 * (y0 - y2) / den
		}
		frames = append(frames, frame{hz: (float64(km) + d) * bin, pur: pur})
	}
	// merge frames on one frequency (within 1%, ≥ 10 Hz) into segments,
	// bridging a single odd frame
	var segs []ToneSeg
	var cur []frame
	curStart := 0
	flush := func(endIdx int) {
		if len(cur) >= 3 {
			hs := make([]float64, len(cur))
			var pu float64
			for i, f := range cur {
				hs[i] = f.hz
				pu += f.pur
			}
			t0 := float64(curStart*sgHop) / fs
			t1 := float64(endIdx*sgHop+sgWin) / fs
			segs = append(segs, ToneSeg{Hz: math.Round(Median(hs)*10) / 10, StartS: t0, EndS: t1, Purity: pu / float64(len(cur))})
		}
		cur = nil
	}
	lastIdx, miss := -1, 0
	for i, f := range frames {
		if f.hz == 0 {
			if len(cur) > 0 {
				miss++
				if miss > 1 {
					flush(lastIdx)
					miss = 0
				}
			}
			continue
		}
		if len(cur) > 0 {
			ref := cur[len(cur)/2].hz
			if math.Abs(f.hz-ref) > math.Max(10, 0.01*ref) {
				flush(lastIdx)
			}
		}
		if len(cur) == 0 {
			curStart = i
		}
		cur = append(cur, f)
		lastIdx, miss = i, 0
	}
	flush(lastIdx)
	return segs
}

type selcallStd struct {
	name  string
	ms    float64
	tones [15]float64 // 0–9, A–D, E (repeat)
}

var selcallStds = []selcallStd{
	{"CCIR", 100, [15]float64{1981, 1124, 1197, 1275, 1358, 1446, 1540, 1640, 1747, 1860, 2400, 930, 2247, 991, 2110}},
	{"ZVEI", 70, [15]float64{2400, 1060, 1160, 1270, 1400, 1530, 1670, 1830, 2000, 2200, 2800, 810, 970, 886, 2600}},
	{"EEA", 40, [15]float64{1981, 1124, 1197, 1275, 1358, 1446, 1540, 1640, 1747, 1860, 1055, 930, 2247, 991, 2110}},
	{"EIA", 33, [15]float64{600, 741, 882, 1023, 1164, 1305, 1446, 1587, 1728, 1869, 2151, 2435, 2010, 2295, 459}},
}

const selDigits = "0123456789ABCDE"

func (s selcallStd) digit(hz float64) int {
	best, bd := -1, 0.015
	for i, t := range s.tones {
		if d := math.Abs(hz-t) / t; d < bd {
			best, bd = i, d
		}
	}
	return best
}

// Signalling reads the tone-based signalling in audio x (fs) from its
// tone segments, and MDC-1200 and FFSK from the waveform.
func Signalling(x []float32, fs float64, category string) []SigEvent {
	var out []SigEvent
	segs := ToneSegments(x, fs)
	used := make([]bool, len(segs))
	// selcall: runs of short back-to-back tones
	for i := 0; i < len(segs); {
		j := i
		for j+1 < len(segs) && segs[j+1].StartS-segs[j].EndS < 0.03 && segs[j].dur() < 0.14 && segs[j+1].dur() < 0.14 {
			j++
		}
		n := j - i + 1
		if n >= 4 && n <= 8 && segs[i].dur() < 0.14 {
			if ev, ok := readSelcall(segs[i : j+1]); ok {
				out = append(out, ev)
				for k := i; k <= j; k++ {
					used[k] = true
				}
			}
		}
		i = j + 1
	}
	for i, s := range segs {
		if used[i] {
			continue
		}
		d := s.dur()
		switch {
		case math.Abs(s.Hz-1750) <= 25 && d >= 0.2:
			out = append(out, SigEvent{Kind: "tone_1750", Label: fmt.Sprintf("1750 Hz tone burst (%.1f s)", d), AtS: round2(s.StartS), DurS: round2(d), Hz: []float64{s.Hz},
				Detail: "the European repeater access tone"})
			used[i] = true
		case math.Abs(s.Hz-1050) <= 12 && d >= 2 && (category == "nwr" || category == ""):
			out = append(out, SigEvent{Kind: "noaa_1050", Label: fmt.Sprintf("1050 Hz warning alarm tone (%.0f s)", d), AtS: round2(s.StartS), DurS: round2(d), Hz: []float64{s.Hz},
				Detail: "NOAA Weather Radio's alarm tone before a warning"})
			used[i] = true
		case i+1 < len(segs) && !used[i+1] && d >= 0.25 && d <= 1.6 && segs[i+1].StartS-s.EndS < 0.15 &&
			segs[i+1].dur() >= 0.5 && segs[i+1].dur() <= 8.5 && math.Abs(segs[i+1].Hz-s.Hz) > 0.02*s.Hz &&
			s.Hz >= 280 && s.Hz <= 3100 && segs[i+1].Hz >= 280 && segs[i+1].Hz <= 3100:
			b := segs[i+1]
			out = append(out, SigEvent{Kind: "two_tone", Label: fmt.Sprintf("2-tone page %.1f / %.1f Hz", s.Hz, b.Hz), Value: fmt.Sprintf("%.1f/%.1f", s.Hz, b.Hz),
				AtS: round2(s.StartS), DurS: round2(b.EndS - s.StartS), Hz: []float64{s.Hz, b.Hz},
				Detail: fmt.Sprintf("Quik-Call style sequential tones: A %.1f s, B %.1f s", d, b.dur())})
			used[i], used[i+1] = true, true
		case d >= 3 && s.Hz >= 280 && s.Hz <= 3100 && math.Abs(s.Hz-1000) > 5:
			out = append(out, SigEvent{Kind: "long_tone", Label: fmt.Sprintf("long tone %.1f Hz (%.1f s)", s.Hz, d), AtS: round2(s.StartS), DurS: round2(d), Hz: []float64{s.Hz},
				Detail: "a single steady tone: a long-tone page, a test tone or a stuck tone"})
			used[i] = true
		}
	}
	mdc := MDC1200(x, fs)
	for _, p := range mdc {
		out = append(out, p.Event())
	}
	for _, b := range FFSKBursts(x, fs) {
		dup := false
		for _, p := range mdc {
			if p.AtS >= b[0]-0.2 && p.AtS <= b[1]+0.2 {
				dup = true
			}
		}
		if !dup {
			out = append(out, SigEvent{Kind: "ffsk", Label: "1200 baud data burst (not decoded)", AtS: round2(b[0]), DurS: round2(b[1] - b[0]), Hz: []float64{1200, 1800},
				Detail: "1200/1800 Hz FFSK without an MDC-1200 frame: FleetSync or another 1200 baud format, or an MDC burst too weak to check"})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].AtS < out[j].AtS })
	return out
}

func readSelcall(segs []ToneSeg) (SigEvent, bool) {
	for _, st := range selcallStds {
		var sb strings.Builder
		ok := true
		prev := byte(0)
		var durs []float64
		for _, s := range segs {
			d := st.digit(s.Hz)
			if d < 0 {
				ok = false
				break
			}
			c := selDigits[d]
			if c == 'E' && prev != 0 {
				c = prev
			}
			sb.WriteByte(c)
			prev = c
			durs = append(durs, s.dur()*1000)
		}
		if !ok {
			continue
		}
		md := Median(durs)
		if math.Abs(md-st.ms) > 0.45*st.ms {
			continue
		}
		hz := make([]float64, len(segs))
		for i, s := range segs {
			hz[i] = s.Hz
		}
		v := sb.String()
		return SigEvent{Kind: "selcall", Label: fmt.Sprintf("Selcall %s %s", st.name, v), Value: v, AtS: round2(segs[0].StartS),
			DurS: round2(segs[len(segs)-1].EndS - segs[0].StartS), Hz: hz, Detail: fmt.Sprintf("%d tones of about %.0f ms", len(segs), md)}, true
	}
	return SigEvent{}, false
}

// ---------------------------------------------------------------- MDC-1200

// MDCPacket is one decoded MDC-1200 frame.
type MDCPacket struct {
	Op, Arg byte
	Unit    uint16
	Extra   []byte // the second block of a double packet
	AtS     float64
	Fixed   bool // the parity half corrected a bit
}

var mdcOps = map[byte]string{
	0x00: "emergency", 0x01: "PTT ID", 0x20: "emergency acknowledged", 0x63: "radio check", 0x03: "radio check acknowledged",
	0x07: "message", 0x47: "message", 0x23: "acknowledgement", 0x22: "status request", 0x06: "status", 0x11: "remote monitor",
	0x2B: "radio inhibit", 0x0B: "radio inhibit acknowledged", 0x46: "status", 0x35: "call alert", 0x55: "double packet",
	0x81: "call alert", 0x83: "call alert", 0xA0: "call alert acknowledged", 0x80: "selective call", 0x82: "selective call",
}

// Event is the packet as signalling.
func (p MDCPacket) Event() SigEvent {
	what := mdcOps[p.Op]
	if what == "" {
		what = fmt.Sprintf("op %02X", p.Op)
	}
	if p.Op == 0x01 {
		if p.Arg&0x80 != 0 {
			what += ", at key-up"
		} else {
			what += ", at unkey"
		}
	}
	id := fmt.Sprintf("%04X", p.Unit)
	d := fmt.Sprintf("op %02X arg %02X unit %s", p.Op, p.Arg, id)
	if len(p.Extra) > 0 {
		d += fmt.Sprintf(" extra % X", p.Extra)
	}
	if p.Fixed {
		d += "; one bit corrected by the parity"
	}
	return SigEvent{Kind: "mdc1200", Label: fmt.Sprintf("MDC-1200 ID %s (%s)", id, what), Value: id, AtS: round2(p.AtS), Detail: d}
}

// mdcCRC is MDC's CRC-16: CCITT polynomial, each byte bit-reversed in,
// the result bit-reversed and inverted.
func mdcCRC(p []byte) uint16 {
	var crc uint16
	for _, b := range p {
		c := bits.Reverse8(b)
		for j := byte(0x80); j != 0; j >>= 1 {
			bit := crc & 0x8000
			crc <<= 1
			if c&j != 0 {
				bit ^= 0x8000
			}
			if bit != 0 {
				crc ^= 0x1021
			}
		}
	}
	return ^bits.Reverse16(crc)
}

// mdcParity fills data[7:14] from data[0:7] (rate-½ convolutional code,
// taps 0, 2, 5, 6).
func mdcParity(d []byte) [7]byte {
	var csr [7]int
	var out [7]byte
	for i := 0; i < 7; i++ {
		for j := 0; j < 8; j++ {
			copy(csr[1:], csr[:6])
			csr[0] = int(d[i]>>j) & 1
			b := (csr[0] + csr[2] + csr[5] + csr[6]) & 1
			out[i] |= byte(b) << j
		}
	}
	return out
}

// mdcBlock turns 112 received bits into the 14 data bytes (undoing the
// 16×7 interleave) and checks them; with one wrong bit in the first 48 it
// tries each flip that makes the parity agree.
func mdcBlock(b []byte) ([14]byte, bool, bool) {
	var d [14]byte
	n := 0
	for i := 0; i < 16; i++ {
		for j := 0; j < 7; j++ {
			k := j*16 + i
			if b[k] != 0 {
				d[n/8] |= 1 << (n % 8)
			}
			n++
		}
	}
	ok := func(d [14]byte) bool {
		c := mdcCRC(d[:4])
		return c == uint16(d[5])<<8|uint16(d[4])
	}
	if ok(d) {
		return d, true, false
	}
	par := mdcParity(d[:7])
	bad := 0
	for i := 0; i < 7; i++ {
		bad += bits.OnesCount8(par[i] ^ d[7+i])
	}
	if bad == 0 || bad > 4 {
		return d, false, false
	}
	for i := 0; i < 48; i++ {
		e := d
		e[i/8] ^= 1 << (i % 8)
		p2 := mdcParity(e[:7])
		bad2 := 0
		for k := 0; k < 7; k++ {
			bad2 += bits.OnesCount8(p2[k] ^ e[7+k])
		}
		if bad2 == 0 && ok(e) {
			return e, true, true
		}
	}
	return d, false, false
}

// MDCEncode makes the 112 bits for op/arg/unit (tests and the reverse
// check of the decoder): data, CRC, parity, interleave.
func MDCEncode(op, arg byte, unit uint16) []byte {
	var d [14]byte
	d[0], d[1], d[2], d[3] = op, arg, byte(unit>>8), byte(unit)
	c := mdcCRC(d[:4])
	d[4], d[5] = byte(c), byte(c>>8)
	par := mdcParity(d[:7])
	copy(d[7:], par[:])
	out := make([]byte, 112)
	n := 0
	for i := 0; i < 16; i++ {
		for j := 0; j < 7; j++ {
			out[j*16+i] = (d[n/8] >> (n % 8)) & 1
			n++
		}
	}
	return out
}

var mdcSync = []byte{0x07, 0x09, 0x2A, 0x44, 0x6F}

// MDCWave synthesises a burst at fs: preamble, sync, then the blocks'
// bits, 1200 Hz to repeat a bit and 1800 Hz to change it (tests).
func MDCWave(blocks [][]byte, fs, amp float64) []float32 {
	var bitsOut []byte
	for i := 0; i < 7; i++ {
		for j := 7; j >= 0; j-- {
			bitsOut = append(bitsOut, (0x55>>j)&1)
		}
	}
	for _, b := range mdcSync {
		for j := 7; j >= 0; j-- {
			bitsOut = append(bitsOut, (b>>j)&1)
		}
	}
	for _, bl := range blocks {
		bitsOut = append(bitsOut, bl...)
	}
	sp := fs / 1200
	var out []float32
	ph := 0.0
	last := byte(0)
	t := 0.0
	for _, b := range bitsOut {
		f := 1200.0
		if b != last {
			f = 1800
		}
		last = b
		for ; t < sp; t++ {
			out = append(out, float32(amp*math.Sin(ph)))
			ph += 2 * math.Pi * f / fs
		}
		t -= sp
	}
	return out
}

// MDC1200 finds MDC-1200 frames in audio x at fs.
func MDC1200(x []float32, fs float64) []MDCPacket {
	if len(x) < int(0.06*fs) {
		return nil
	}
	// the burst sits in 1–2 kHz: a band-pass keeps voice lows and hiss out
	y := NewBandPass(900, 2100, fs, 63).Process(x, nil)
	sp := fs / 1200
	var out []MDCPacket
	syncN := uint64(0x07092A446F)
	const mask40 = (uint64(1) << 40) - 1
	for ph := 0; ph < 8; ph++ {
		var reg uint64
		t0 := float64(ph) * sp / 8
		nb := int((float64(len(y)) - t0) / sp)
		sample := func(k int) byte {
			i := int(t0 + float64(k)*sp)
			if i < len(y) && y[i] > 0 {
				return 1
			}
			return 0
		}
		for k := 0; k < nb; k++ {
			reg = (reg<<1 | uint64(sample(k))) & mask40
			if k < 39 {
				continue
			}
			e := bits.OnesCount64(reg ^ syncN)
			inv := byte(0)
			switch {
			case e <= 4:
			case e >= 36:
				inv = 1
			default:
				continue
			}
			if k+112 >= nb {
				break
			}
			blk := make([]byte, 112)
			for m := range blk {
				blk[m] = sample(k+1+m) ^ inv
			}
			d, ok, fixed := mdcBlock(blk)
			if !ok {
				continue
			}
			p := MDCPacket{Op: d[0], Arg: d[1], Unit: uint16(d[2])<<8 | uint16(d[3]), AtS: (t0 + float64(k-39)*sp) / fs, Fixed: fixed}
			if (d[0] == 0x35 || d[0] == 0x55) && k+224 < nb {
				for m := range blk {
					blk[m] = sample(k+113+m) ^ inv
				}
				if d2, ok2, _ := mdcBlock(blk); ok2 {
					p.Extra = []byte{d2[0], d2[1], d2[2], d2[3]}
				}
			}
			dup := false
			for _, q := range out {
				if q.Op == p.Op && q.Arg == p.Arg && q.Unit == p.Unit && math.Abs(q.AtS-p.AtS) < 0.2 {
					dup = true
				}
			}
			if !dup {
				out = append(out, p)
			}
			k += 112
			reg = 0
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].AtS < out[j].AtS })
	return out
}

// FFSKBursts are stretches where 1200 and 1800 Hz together carry most of
// the audio and both are present: [start, end] seconds, ≥ 60 ms.
func FFSKBursts(x []float32, fs float64) [][2]float64 {
	n := int(0.01 * fs) // 10 ms
	if len(x) < 8*n {
		return nil
	}
	var out [][2]float64
	run, start := 0, 0
	for off := 0; off+2*n <= len(x); off += n {
		b := x[off : off+2*n]
		var tot float64
		for _, v := range b {
			tot += float64(v) * float64(v)
		}
		tot /= float64(len(b))
		g12, g18 := 0.0, 0.0
		for _, df := range []float64{-40, 0, 40} {
			g12 = math.Max(g12, Goertzel(b, 1200+df, fs))
			g18 = math.Max(g18, Goertzel(b, 1800+df, fs))
		}
		// a sine reads A²/4 in Goertzel and A²/2 in power; MSK spreads
		// each tone over ±300 Hz, so ask for a little less
		f12, f18 := 2*g12/math.Max(tot, 1e-12), 2*g18/math.Max(tot, 1e-12)
		if tot > 1e-7 && f12+f18 >= 0.5 && f12 >= 0.1 && f18 >= 0.1 {
			if run == 0 {
				start = off
			}
			run++
			continue
		}
		if run >= 6 {
			out = append(out, [2]float64{float64(start) / fs, float64(off+n) / fs})
		}
		run = 0
	}
	if run >= 6 {
		out = append(out, [2]float64{float64(start) / fs, float64(len(x)) / fs})
	}
	return out
}
