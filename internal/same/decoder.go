package same

import (
	"math"
	"math/bits"
	"strings"
	"time"
)

// SAME AFSK: 520 5/6 baud, mark (1) at four times the bit rate, space (0)
// at three times; bytes go least significant bit first, no start or stop
// bits. Every burst starts with sixteen 0xAB preamble bytes, and the
// header (or "NNNN") is sent three times about a second apart.
const (
	Baud     = 520.0 + 5.0/6.0
	MarkHz   = 4 * Baud // 2083 1/3
	SpaceHz  = 3 * Baud // 1562.5
	ToneHz   = 1050.0   // Warning Alarm Tone
	preamble = 0xAB
	maxBurst = 300 // longest header is 268 characters
)

// Event is something the decoder heard.
type Event struct {
	Kind       string    `json:"kind"` // header, eom, tone
	Start      time.Time `json:"start"`
	End        time.Time `json:"end"`
	Header     *Header   `json:"header,omitempty"`
	Raw        string    `json:"raw,omitempty"`        // the voted text
	Bursts     []string  `json:"bursts,omitempty"`     // each burst as received
	Confidence string    `json:"confidence,omitempty"` // high (2 of 3 bursts identical), medium (voted or 2 agree), low (one burst)
	Corrected  int       `json:"corrected,omitempty"`  // characters the vote changed in the best single burst
	ToneS      float64   `json:"tone_s,omitempty"`     // how long the 1050 Hz tone lasted
	Err        string    `json:"error,omitempty"`      // header bursts that didn't parse
}

// Decoder runs on demodulated audio. Feed it blocks in order; it returns
// events as they complete. Not safe for concurrent use.
type Decoder struct {
	fs      float64
	n       int // correlator length: one bit
	wm, ws  complex128
	pm, ps  complex128 // oscillator phasors
	ringM   []complex128
	ringS   []complex128
	ringE   []float64
	sumM    complex128
	sumS    complex128
	sumE    float64
	pos     int
	sample  int64 // samples since the start
	since   int64 // samples since t0
	t0      time.Time
	phase   float64 // bit clock, 0..1, sample at wrap
	inc     float64
	lastD   float64
	reg     uint32
	state   int // 0 hunting, 1 preamble, 2 text
	bitN    int
	buf     []byte
	weak    int // bits in a row with no AFSK present
	bad     int // characters outside printable ASCII in this burst
	plus    int // where the '+' before the valid time is, -1 before it
	burstAt time.Time

	group     []string
	gsoft     [][]float64 // per burst: the soft value of every text bit
	soft      [8]float64  // the current byte's bits as measured
	sbuf      []float64
	groupAt   time.Time
	groupLast time.Time
	eomAt     time.Time

	tone toneDet
}

// NewDecoder makes a decoder for audio at fs samples per second (8 kHz
// or more; the scanner's audio is 16 kHz).
func NewDecoder(fs int) *Decoder {
	f := float64(fs)
	n := int(math.Round(f / Baud))
	d := &Decoder{fs: f, n: n, inc: Baud / f,
		wm: cmplxExp(-2 * math.Pi * MarkHz / f), ws: cmplxExp(-2 * math.Pi * SpaceHz / f),
		pm: 1, ps: 1, ringM: make([]complex128, n), ringS: make([]complex128, n), ringE: make([]float64, n)}
	d.tone = newToneDet(f)
	return d
}

func cmplxExp(w float64) complex128 { return complex(math.Cos(w), math.Sin(w)) }

// Busy says whether a burst group or a tone is in progress.
func (d *Decoder) Busy() bool { return len(d.group) > 0 || d.state == 2 || d.tone.on > 0 }

// ToneOn says whether the 1050 Hz tone is sounding now.
func (d *Decoder) ToneOn() bool { return d.tone.on >= d.tone.minOn }

// Feed takes the next block; t is the time of its first sample (zero:
// carry on from the previous block).
func (d *Decoder) Feed(x []float32, t time.Time) []Event {
	if !t.IsZero() {
		d.t0, d.since = t, 0
	}
	var out []Event
	for _, v := range x {
		out = d.step(float64(v), out)
	}
	return out
}

// Flush ends the stream: a burst group or tone in progress is reported now.
func (d *Decoder) Flush() []Event {
	var out []Event
	if d.state == 2 {
		out = d.endBurst(out)
	}
	out = d.closeGroup(out)
	if ev, ok := d.tone.flush(d.now()); ok {
		out = append(out, ev)
	}
	d.state, d.reg = 0, 0
	d.group, d.gsoft = nil, nil
	return out
}

func (d *Decoder) now() time.Time {
	if d.t0.IsZero() {
		return time.Time{}
	}
	return d.t0.Add(time.Duration(float64(d.since) / d.fs * float64(time.Second)))
}

func (d *Decoder) step(x float64, out []Event) []Event {
	d.sample++
	d.since++
	// correlators: one bit of mark and of space, and the total energy
	m, s := complex(x, 0)*d.pm, complex(x, 0)*d.ps
	d.pm *= d.wm
	d.ps *= d.ws
	if d.sample&1023 == 0 { // keep the phasors on the unit circle
		d.pm /= complex(cabs(d.pm), 0)
		d.ps /= complex(cabs(d.ps), 0)
	}
	d.sumM += m - d.ringM[d.pos]
	d.sumS += s - d.ringS[d.pos]
	e := x * x
	d.sumE += e - d.ringE[d.pos]
	d.ringM[d.pos], d.ringS[d.pos], d.ringE[d.pos] = m, s, e
	if d.pos++; d.pos == d.n {
		d.pos = 0
		if d.sample%(int64(d.n)*4096) < int64(d.n) { // now and then, sum afresh against drift
			d.sumM, d.sumS, d.sumE = 0, 0, 0
			for i := 0; i < d.n; i++ {
				d.sumM += d.ringM[i]
				d.sumS += d.ringS[i]
				d.sumE += d.ringE[i]
			}
		}
	}
	pm, ps := sq(d.sumM), sq(d.sumS)
	dv := (pm - ps) / (pm + ps + 1e-12)
	// share of the window's energy in the two tones: ~1 for clean AFSK
	fsk := (pm + ps) / (float64(d.n)/2*d.sumE + 1e-12)

	// bit clock: dv crosses zero mid-bit; nudge the phase so crossings
	// fall at 0.5 and bits are taken at the wrap
	if (dv > 0) != (d.lastD > 0) {
		gain := 0.05
		if d.state != 2 {
			gain = 0.2 // pull in fast on the preamble
		}
		d.phase -= gain * (d.phase - 0.5)
	}
	d.lastD = dv
	d.phase += d.inc
	if d.phase >= 1 {
		d.phase -= 1
		bit := uint32(0)
		if dv > 0 {
			bit = 1
		}
		d.soft[d.bitN&7] = dv
		out = d.bit(bit, fsk > 0.2, out)
	}

	if ev, ok := d.tone.step(x, d.now); ok {
		out = append(out, ev)
	}
	// a burst group closes 4 s after its last burst ended
	if len(d.group) > 0 && d.state != 2 && d.sample%256 == 0 && d.now().Sub(d.groupLast) > 4*time.Second {
		out = d.closeGroup(out)
	}
	return out
}

func sq(c complex128) float64   { return real(c)*real(c) + imag(c)*imag(c) }
func cabs(c complex128) float64 { return math.Sqrt(sq(c)) }

func (d *Decoder) bit(b uint32, present bool, out []Event) []Event {
	d.reg = d.reg>>1 | b<<31
	switch d.state {
	case 0:
		// four preamble bytes, two bit errors allowed: noise matches that
		// about once in four hours, and then still has to spell ZCZC
		if bits.OnesCount32(d.reg^0xABABABAB) <= 2 {
			d.state, d.bitN, d.buf, d.sbuf, d.bad, d.plus = 1, 0, d.buf[:0], nil, 0, -1
			d.burstAt = d.now().Add(-time.Duration(32 / Baud * float64(time.Second)))
		}
		return out
	}
	if !present {
		d.weak++
	} else {
		d.weak = 0
	}
	d.bitN++
	if d.bitN < 8 {
		if d.weak > 12 && d.state == 2 { // the burst faded mid-byte
			return d.endBurst(out)
		}
		return out
	}
	d.bitN = 0
	c := byte(d.reg >> 24)
	if d.state == 1 {
		if bits.OnesCount8(c^preamble) <= 1 {
			return out
		}
		if d.weak > 8 {
			d.state = 0
			return out
		}
		d.state = 2
	}
	// Keep a damaged character: the vote across the three bursts can put
	// it right. Too many of them and it's noise, not a burst.
	if c < 0x20 || c > 0x7e {
		if d.bad++; d.bad > 4 || (len(d.buf) > 0 && (d.buf[len(d.buf)-1] < 0x20 || d.buf[len(d.buf)-1] > 0x7e)) {
			return d.endBurst(out)
		}
	}
	d.buf = append(d.buf, c)
	d.sbuf = append(d.sbuf, d.soft[:]...)
	if c == '+' && d.plus < 0 && len(d.buf) > 12 {
		d.plus = len(d.buf) - 1
	}
	// after the '+', TTTT-JJJHHMM-LLLLLLLL- is 22 characters: the end
	if (d.plus >= 0 && len(d.buf) >= d.plus+1+22) || len(d.buf) >= maxBurst || d.weak > 12 || (len(d.buf) == 4 && isEOM(string(d.buf))) {
		return d.endBurst(out)
	}
	return out
}

// endBurst files the burst just read.
func (d *Decoder) endBurst(out []Event) []Event {
	b := d.buf
	for len(b) > 0 && (b[len(b)-1] < 0x20 || b[len(b)-1] > 0x7e) {
		b = b[:len(b)-1]
	}
	txt := string(b)
	soft := d.sbuf[:min(len(d.sbuf), len(b)*8)]
	d.state, d.reg, d.weak = 0, 0, 0
	d.buf = d.buf[:0]
	if len(txt) < 4 {
		return out
	}
	now := d.now()
	if isEOM(txt) {
		// the first of the three NNNN bursts is enough; ignore the others
		if d.eomAt.IsZero() || now.Sub(d.eomAt) > 10*time.Second {
			d.eomAt = now
			out = d.closeGroup(out)
			out = append(out, Event{Kind: "eom", Start: d.burstAt, End: now, Raw: "NNNN", Confidence: "high"})
		}
		return out
	}
	if !looksHeader(txt) {
		return out
	}
	if len(d.group) == 0 {
		d.groupAt = d.burstAt
	}
	d.group = append(d.group, txt)
	d.gsoft = append(d.gsoft, soft)
	d.groupLast = now
	if len(d.group) == 3 {
		out = d.closeGroup(out)
	}
	return out
}

func isEOM(s string) bool {
	if len(s) < 4 {
		return false
	}
	n := 0
	for _, c := range s[:4] {
		if c == 'N' {
			n++
		}
	}
	return n >= 3 && !strings.Contains(s[:4], "Z")
}

// looksHeader: at least two of the four ZCZC letters are where they should be.
func looksHeader(s string) bool {
	n := 0
	for i, c := range []byte("ZCZC-") {
		if i < len(s) && s[i] == c {
			n++
		}
	}
	return n >= 3
}

// closeGroup votes the bursts of a header and reports it.
func (d *Decoder) closeGroup(out []Event) []Event {
	if len(d.group) == 0 {
		return out
	}
	g, gs := d.group, d.gsoft
	d.group, d.gsoft = nil, nil
	ev := Event{Kind: "header", Start: d.groupAt, End: d.groupLast, Bursts: append([]string(nil), g...)}
	voted := VoteSoft(gs)
	if len(gs) != len(g) {
		voted = Vote(g)
	}
	heard := d.groupAt
	if h, err := Parse(voted, heard); err == nil {
		ev.Confidence = confidence(g, h.Raw)
		if err := h.Plausible(heard); err != nil && ev.Confidence != "high" {
			ev.Raw, ev.Err = h.Raw, err.Error()
			return append(out, ev)
		}
		ev.Header, ev.Raw = &h, h.Raw
		ev.Corrected = corrected(g, h.Raw)
		return append(out, ev)
	} else {
		ev.Err = err.Error()
	}
	// The vote didn't parse (two bursts that disagree): try each burst,
	// and only believe one that reads as a real alert.
	for _, b := range g {
		if h, err := Parse(b, heard); err == nil && h.Plausible(heard) == nil {
			ev.Header, ev.Raw, ev.Err = &h, h.Raw, ""
			ev.Confidence = "low"
			return append(out, ev)
		}
	}
	ev.Raw = voted
	return append(out, ev)
}

// VoteSoft combines repeated bursts bit by bit, weighing each burst's
// measurement of each bit by how sure it was (the mark/space difference
// out of the correlators, scaled to the burst's own average). With three
// bursts it is a majority vote that lets a clear bit outvote two marginal
// ones; with two it still settles every disagreement.
func VoteSoft(bursts [][]float64) string {
	n := 0
	scale := make([]float64, len(bursts))
	for k, b := range bursts {
		n = max(n, len(b))
		m := 0.0
		for _, v := range b {
			m += math.Abs(v)
		}
		if len(b) > 0 && m > 0 {
			scale[k] = float64(len(b)) / m
		}
	}
	out := make([]byte, 0, n/8)
	for i := 0; i+8 <= n; i += 8 {
		var c byte
		for j := 0; j < 8; j++ {
			sum := 0.0
			for k, b := range bursts {
				if i+j < len(b) {
					sum += b[i+j] * scale[k]
				}
			}
			if sum > 0 {
				c |= 1 << j
			}
		}
		out = append(out, c)
	}
	return string(out)
}

// Vote combines repeated bursts bit by bit: each bit is what most bursts
// had there. Two bursts that disagree keep the first one's bit.
func Vote(bursts []string) string {
	switch len(bursts) {
	case 0:
		return ""
	case 1:
		return bursts[0]
	}
	n := 0
	for _, b := range bursts {
		n = max(n, len(b))
	}
	out := make([]byte, 0, n)
	for i := 0; i < n; i++ {
		var have []byte
		for _, b := range bursts {
			if i < len(b) {
				have = append(have, b[i])
			}
		}
		if len(have) < 3 {
			out = append(out, have[0])
			continue
		}
		a, b, c := have[0], have[1], have[2]
		out = append(out, (a&b)|(a&c)|(b&c))
	}
	return string(out)
}

func confidence(g []string, raw string) string {
	same := 0
	for _, b := range g {
		if strings.HasPrefix(b, raw) {
			same++
		}
	}
	switch {
	case same >= 2:
		return "high"
	case len(g) >= 2:
		return "medium"
	}
	return "low"
}

// corrected counts characters the vote fixed in the burst closest to it.
func corrected(g []string, raw string) int {
	best := -1
	for _, b := range g {
		diff := 0
		for i := 0; i < len(raw); i++ {
			if i >= len(b) || b[i] != raw[i] {
				diff++
			}
		}
		if best < 0 || diff < best {
			best = diff
		}
	}
	return max(best, 0)
}

// ---------------------------------------------------------------- 1050 Hz

// toneDet finds the Warning Alarm Tone with a Goertzel filter over 40 ms
// blocks: the share of a block's energy at 1050 Hz is close to 1 for the
// tone and small for speech or noise. A tone counts once it has held for
// 3.5 s (NWR sends 8 to 10 s; fades and a late tune-in cut that short).
type toneDet struct {
	blk    int
	coef   float64
	s1, s2 float64
	e      float64
	i      int
	on     int // blocks in a row with the tone
	gap    int // blocks without it, inside a tone
	minOn  int
	start  time.Time
	blockS float64
}

func newToneDet(fs float64) toneDet {
	blk := int(fs * 0.040)
	k := ToneHz * float64(blk) / fs
	return toneDet{blk: blk, coef: 2 * math.Cos(2*math.Pi*k/float64(blk)), minOn: 88, blockS: float64(blk) / fs}
}

func (t *toneDet) step(x float64, now func() time.Time) (Event, bool) {
	s0 := x + t.coef*t.s1 - t.s2
	t.s2, t.s1 = t.s1, s0
	t.e += x * x
	if t.i++; t.i < t.blk {
		return Event{}, false
	}
	pw := t.s1*t.s1 + t.s2*t.s2 - t.coef*t.s1*t.s2
	share := 2 * pw / (float64(t.blk)*t.e + 1e-12)
	loud := t.e/float64(t.blk) > 1e-5
	t.s1, t.s2, t.e, t.i = 0, 0, 0, 0
	if share > 0.3 && loud {
		if t.on == 0 {
			t.start = now().Add(-time.Duration(t.blockS * float64(time.Second)))
		}
		t.on++
		t.gap = 0
		return Event{}, false
	}
	if t.on > 0 {
		if t.gap++; t.gap <= 3 { // ride out a short fade
			t.on++
			return Event{}, false
		}
		return t.end(now())
	}
	return Event{}, false
}

func (t *toneDet) end(now time.Time) (Event, bool) {
	on := t.on - t.gap
	t.on, t.gap = 0, 0
	if on < t.minOn {
		return Event{}, false
	}
	sec := float64(on) * t.blockS
	return Event{Kind: "tone", Start: t.start, End: t.start.Add(time.Duration(sec * float64(time.Second))), ToneS: math.Round(sec*10) / 10, Confidence: "medium"}, true
}

func (t *toneDet) flush(now time.Time) (Event, bool) {
	if t.on == 0 {
		return Event{}, false
	}
	return t.end(now)
}
