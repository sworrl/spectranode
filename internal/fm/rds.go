package fm

// RDS (Europe) / RBDS (North America): 1187.5 bit/s, differentially coded,
// biphase (Manchester) symbols, BPSK on a suppressed 57 kHz subcarrier.
// The bitstream is 26-bit blocks (16 data bits and a 10-bit checkword with
// an offset word added that says which of the four blocks it is), four
// blocks to a group. Reference: IEC 62106 / NRSC-4-B.
//
// Demodulation here: mix 57 kHz to DC, low-pass and decimate to 16 kS/s,
// resample to 19 kS/s (16 samples a bit, since the bit clock is the pilot
// divided by 16), a Costas loop for the carrier phase, a biphase
// correlator whose strongest of 16 phases is the bit clock, then
// differential decoding. The π ambiguity of BPSK cancels in the
// differential decode, so no polarity search is needed.

import (
	"math"
	"strings"
	"sync"
	"time"

	"github.com/sworrl/spectranode/internal/dsp"
)

// Offset words added to the checkword, by block: A, B, C, C', D.
var offsetWords = [5]uint32{0x0FC, 0x198, 0x168, 0x350, 0x1B4}

// The block code's generator, x^10+x^8+x^7+x^5+x^4+x^3+1.
const rdsPoly = 0x5B9

// checkword is the 10-bit CRC of 16 data bits (before the offset word).
func checkword(data uint32) uint32 {
	reg := data << 10
	for bit := 25; bit >= 10; bit-- {
		if reg&(1<<bit) != 0 {
			reg ^= rdsPoly << (bit - 10)
		}
	}
	return reg & 0x3FF
}

// EncodeBlock makes a 26-bit block (data and checkword with the offset
// for block index 0–4: A, B, C, C', D). Used by the tests' encoder.
func EncodeBlock(data uint16, which int) uint32 {
	return uint32(data)<<10 | (checkword(uint32(data)) ^ offsetWords[which])
}

// syndromeOf is the received checkword minus the expected one: equal to
// the offset word when the block is intact.
func syndromeOf(block uint32) uint32 { return checkword(block>>10) ^ (block & 0x3FF) }

// burstFix maps the syndrome change of each error burst of one or two
// bits to the bits to flip. The code corrects bursts up to five bits; we
// only take the short ones, because a longer correction on a noisy block
// is as likely to make a wrong group as a right one.
var burstFix = func() map[uint32]uint32 {
	m := map[uint32]uint32{}
	bad := map[uint32]bool{}
	for _, pat := range []uint32{1, 3} {
		for s := 0; s < 26; s++ {
			e := (pat << s) & 0x3FFFFFF
			if e == 0 || (pat == 3 && s == 25) {
				continue
			}
			d := syndromeOf(e)
			if _, dup := m[d]; dup {
				bad[d] = true
			}
			m[d] = e
		}
	}
	for d := range bad {
		delete(m, d)
	}
	return m
}()

// RTPlusItem is one RadioText Plus tag resolved against the RadioText.
type RTPlusItem struct {
	Type string `json:"type"` // ITEM.TITLE, ITEM.ARTIST, ...
	Code int    `json:"code"`
	Text string `json:"text"`
}

// RTPlus is what RT+ says about the current RadioText.
type RTPlus struct {
	Title   string       `json:"title,omitempty"`
	Artist  string       `json:"artist,omitempty"`
	Album   string       `json:"album,omitempty"`
	Running bool         `json:"running"` // the item (song) is playing now
	Items   []RTPlusItem `json:"items"`
	At      time.Time    `json:"at"`
}

// RDSState is everything decoded so far for the station.
type RDSState struct {
	Synced   bool              `json:"synced"`
	PI       string            `json:"pi,omitempty"` // hex, "54A8"
	PICode   uint16            `json:"-"`
	PS       string            `json:"ps,omitempty"`
	PSRecent []string          `json:"ps_recent,omitempty"` // distinct PS texts, newest last (US stations often scroll song titles through PS)
	PTY      int               `json:"pty"`
	PTYName  string            `json:"pty_name,omitempty"`
	PTYN     string            `json:"ptyn,omitempty"`
	TP       bool              `json:"tp"`
	TA       bool              `json:"ta"`
	MS       string            `json:"ms,omitempty"` // music or speech, as the station flags it
	RT       string            `json:"rt,omitempty"`
	RTAt     time.Time         `json:"rt_at,omitempty"`
	RTPlus   *RTPlus           `json:"rt_plus,omitempty"`
	CT       *time.Time        `json:"ct,omitempty"`        // the station's clock (UTC)
	CTOffset string            `json:"ct_offset,omitempty"` // its stated local offset, "-04:00"
	CTAt     time.Time         `json:"ct_at,omitempty"`     // when we received it
	AF       []int64           `json:"af,omitempty"`        // alternative frequencies, Hz
	Groups   map[string]int    `json:"groups"`
	OKPct    float64           `json:"ok_pct"` // intact blocks over the last 100, %
	Blocks   int64             `json:"blocks"`
	ODA      map[string]string `json:"oda,omitempty"` // group type → application id (hex)
	Updated  time.Time         `json:"updated"`
}

// RDS decodes RDS from MPX samples. ProcessMPX runs on the receiver's
// goroutine; State may be called from anywhere.
type RDS struct {
	nco  phasor
	cbuf []complex64
	dec  *dsp.Decimator
	rs   *dsp.Resampler
	d16  []complex64
	d19  []complex64

	// carrier and timing
	phase, freq float64
	agc         float64
	hist        [16]float64
	hpos        int
	energy      [16]float64
	best        int
	sampleN     int
	lastSym     int

	// block sync
	reg       uint32
	bits      int64
	synced    bool
	lastOff   int
	lastPos   int64
	blockBits int
	idx       int // index (0–3) of the block just completed
	group     [4]uint16
	valid     [4]bool
	okRing    [100]bool
	okPos     int
	okN       int
	badRun    int

	// group state
	mu        sync.Mutex
	st        RDSState
	piSeen    uint16
	piCount   int
	ps        [8]byte
	psSeg     uint8
	rt        [64]byte
	rtSeg     uint32
	rtAB      int
	rtLen     int
	ptyn      [8]byte
	ptynSeg   uint8
	rtpGroup  int // group type code carrying RT+ (from 3A), -1 unknown
	rtpToggle int
	rtpTags   [2][3]int // code, start, length
	afSet     map[int64]bool
}

// NewRDS makes a decoder for MPX at fs (256 kS/s).
func NewRDS(fs float64) *RDS {
	return &RDS{
		nco: newPhasor(57_000, fs),
		// 57 kHz ± 2.4 kHz is the RDS signal; stop what would fold at 16 k.
		dec:       dsp.NewDecimator(16, 3_500, fs, 129),
		rs:        dsp.NewResampler(19, 16, 3_000, 16_000, 12),
		agc:       1e-3,
		lastOff:   -1,
		rtAB:      -1,
		rtpGroup:  -1,
		rtpToggle: -1,
		st:        RDSState{Groups: map[string]int{}},
		afSet:     map[int64]bool{},
	}
}

// Reset forgets the station (call on a retune).
func (d *RDS) Reset() { *d = *NewRDS(MPXRate) }

// ProcessMPX takes MPX samples (normalised, at 256 kS/s).
func (d *RDS) ProcessMPX(mpx []float32) {
	if cap(d.cbuf) < len(mpx) {
		d.cbuf = make([]complex64, len(mpx))
	}
	d.cbuf = d.cbuf[:len(mpx)]
	for i, v := range mpx {
		d.cbuf[i] = complex(v, 0)
	}
	d.nco.mix(d.cbuf)
	d.d16 = d.dec.Process(d.cbuf, d.d16[:0])
	d.d19 = d.rs.Process(d.d16, d.d19[:0])
	for _, v := range d.d19 {
		d.sample(v)
	}
}

// sample: one 19 kS/s baseband sample through carrier recovery and the
// bit clock.
func (d *RDS) sample(v complex64) {
	s, c := math.Sincos(-d.phase)
	re := float64(real(v))*c - float64(imag(v))*s
	im := float64(real(v))*s + float64(imag(v))*c
	p := re*re + im*im
	d.agc += (p - d.agc) * 0.002
	g := 1 / math.Sqrt(d.agc+1e-12)
	re, im = re*g, im*g
	// Costas loop for BPSK: the error is I·Q; about 25 Hz of loop bandwidth.
	e := math.Max(-1, math.Min(1, re*im))
	d.freq += 0.0004 * e
	d.freq = math.Max(-0.01, math.Min(0.01, d.freq)) // ±30 Hz
	d.phase += d.freq + 0.03*e
	if d.phase > math.Pi {
		d.phase -= 2 * math.Pi
	} else if d.phase < -math.Pi {
		d.phase += 2 * math.Pi
	}

	// Biphase correlator over the last 16 samples: first half minus second.
	d.hist[d.hpos] = re
	d.hpos = (d.hpos + 1) % 16
	var corr float64
	for k := 0; k < 16; k++ {
		x := d.hist[(d.hpos+k)%16]
		if k < 8 {
			corr += x
		} else {
			corr -= x
		}
	}
	ph := d.sampleN % 16
	d.energy[ph] = d.energy[ph]*0.995 + math.Abs(corr)
	d.sampleN++
	if ph == 15 {
		// The clock is the phase with the most biphase energy. Only move it
		// for a clear winner, so noise does not make it jitter.
		bi := d.best
		for k := range d.energy {
			if d.energy[k] > d.energy[bi]*1.08 {
				bi = k
			}
		}
		d.best = bi
	}
	if ph == d.best {
		sym := 0
		if corr > 0 {
			sym = 1
		}
		d.bit(sym ^ d.lastSym)
		d.lastSym = sym
	}
}

// offsetIndex says which block an intact 26-bit word is (0 A, 1 B, 2 C,
// 3 C', 4 D), or -1.
func offsetIndex(syn uint32) int {
	for i, o := range offsetWords {
		if syn == o {
			return i
		}
	}
	return -1
}

// position maps an offset index to the block position 0–3 (C' is C's).
func position(off int) int {
	switch off {
	case 3:
		return 2
	case 4:
		return 3
	}
	return off
}

func (d *RDS) bit(b int) {
	d.reg = (d.reg<<1 | uint32(b)) & 0x3FFFFFF
	d.bits++
	if !d.synced {
		off := offsetIndex(syndromeOf(d.reg))
		if off < 0 {
			return
		}
		pos := position(off)
		if d.lastOff >= 0 {
			dist := d.bits - d.lastPos
			if dist%26 == 0 && dist <= 26*6 && (position(d.lastOff)+int(dist/26))%4 == pos {
				d.synced = true
				d.blockBits = 0
				d.idx = pos
				d.badRun = 0
				d.store(pos, uint16(d.reg>>10), true, off)
				return
			}
		}
		d.lastOff, d.lastPos = off, d.bits
		return
	}
	d.blockBits++
	if d.blockBits < 26 {
		return
	}
	d.blockBits = 0
	pos := (d.idx + 1) % 4
	d.idx = pos
	syn := syndromeOf(d.reg)
	want := []int{pos}
	if pos == 2 {
		want = []int{2, 3}
	} else if pos == 3 {
		want = []int{4}
	}
	ok, used, word := false, -1, d.reg
	for _, w := range want {
		if syn == offsetWords[w] {
			ok, used = true, w
			break
		}
	}
	if !ok {
		for _, w := range want {
			if e, hit := burstFix[syn^offsetWords[w]]; hit {
				ok, used, word = true, w, d.reg^e
				break
			}
		}
	}
	d.store(pos, uint16(word>>10), ok, used)
}

// store records one block and, after block D, decodes the group.
func (d *RDS) store(pos int, data uint16, ok bool, off int) {
	d.okRing[d.okPos] = ok
	d.okPos = (d.okPos + 1) % len(d.okRing)
	if d.okN < len(d.okRing) {
		d.okN++
	}
	if ok {
		d.badRun = 0
	} else {
		d.badRun++
		// Lost: well over the standard's 45 bad blocks in 50.
		if d.badRun >= 20 {
			d.synced, d.lastOff = false, -1
		}
	}
	if pos == 0 {
		d.valid = [4]bool{}
	}
	d.group[pos], d.valid[pos] = data, ok
	if pos == 2 && ok && off == 3 { // C' carries the PI again
		d.valid[2] = true
	}
	if pos == 3 {
		d.decodeGroup(off)
		d.valid = [4]bool{}
	}
	n := 0
	for i := 0; i < d.okN; i++ {
		if d.okRing[i] {
			n++
		}
	}
	d.mu.Lock()
	d.st.Synced = d.synced
	d.st.Blocks++
	if d.okN > 0 {
		d.st.OKPct = math.Round(float64(n)/float64(d.okN)*1000) / 10
	}
	d.mu.Unlock()
}

func (d *RDS) decodeGroup(_ int) {
	g, v := d.group, d.valid
	if !v[1] {
		return
	}
	piOK := v[0]
	pi := g[0]
	if !piOK && v[2] && g[1]&0x0800 != 0 { // version B: C' repeats the PI
		pi, piOK = g[2], true
	}
	typ := int(g[1] >> 12)
	verB := g[1]&0x0800 != 0
	name := string(rune('0' + typ%10))
	if typ >= 10 {
		name = "1" + string(rune('0'+typ-10))
	}
	if verB {
		name += "B"
	} else {
		name += "A"
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	now := time.Now()
	d.st.Updated = now
	d.st.Groups[name]++
	if piOK {
		// A PI is believed after two groups agree.
		if pi == d.piSeen {
			d.piCount++
		} else {
			d.piSeen, d.piCount = pi, 1
		}
		if d.piCount >= 2 && pi != d.st.PICode {
			if d.st.PICode != 0 {
				d.resetStationLocked()
			}
			d.st.PICode = pi
			d.st.PI = hex4(pi)
		}
	}
	d.st.TP = g[1]&0x0400 != 0
	d.st.PTY = int(g[1]>>5) & 0x1F
	d.st.PTYName = PTYName(d.st.PTY)
	b, c, dd := g[1], g[2], g[3]
	switch {
	case typ == 0: // basic tuning: PS, TA, MS, AF
		d.st.TA = b&0x10 != 0
		if b&0x08 != 0 {
			d.st.MS = "music"
		} else {
			d.st.MS = "speech"
		}
		if !v[3] {
			return
		}
		seg := int(b & 3)
		d.ps[seg*2], d.ps[seg*2+1] = byte(dd>>8), byte(dd)
		d.psSeg |= 1 << seg
		if d.psSeg == 0xF {
			ps := rdsText(d.ps[:])
			d.st.PS = ps
			if t := strings.TrimSpace(ps); t != "" && (len(d.st.PSRecent) == 0 || d.st.PSRecent[len(d.st.PSRecent)-1] != ps) {
				d.st.PSRecent = append(d.st.PSRecent, ps)
				if len(d.st.PSRecent) > 24 {
					d.st.PSRecent = d.st.PSRecent[1:]
				}
			}
			if seg == 3 {
				d.psSeg = 0
			}
		}
		if !verB && v[2] {
			d.addAF(int(c >> 8))
			d.addAF(int(c & 0xFF))
		}
	case typ == 2: // RadioText
		ab := int(b>>4) & 1
		if d.rtAB >= 0 && ab != d.rtAB {
			d.rt, d.rtSeg, d.rtLen = [64]byte{}, 0, 0
		}
		d.rtAB = ab
		seg := int(b & 0xF)
		if !verB {
			if !v[2] || !v[3] {
				return
			}
			d.rt[seg*4], d.rt[seg*4+1], d.rt[seg*4+2], d.rt[seg*4+3] = byte(c>>8), byte(c), byte(dd>>8), byte(dd)
			d.rtLen = 64
		} else {
			if !v[3] || seg*2+1 >= 32 {
				return
			}
			d.rt[seg*2], d.rt[seg*2+1] = byte(dd>>8), byte(dd)
			d.rtLen = 32
		}
		d.rtSeg |= 1 << seg
		d.finishRTLocked(now)
	case typ == 3 && !verB: // open data application announcement
		if !v[3] {
			return
		}
		app := int(b & 0x1F) // group type code (type<<1 | version)
		aid := dd
		if d.st.ODA == nil {
			d.st.ODA = map[string]string{}
		}
		gname := groupName(app)
		d.st.ODA[gname] = hex4(aid)
		if aid == 0x4BD7 || aid == 0x4BD8 { // RT+ (and eRT+)
			d.rtpGroup = app
		}
	case typ == 4 && !verB: // clock time
		if !v[2] || !v[3] {
			return
		}
		mjd := int(b&3)<<15 | int(c>>1)
		hour := int(c&1)<<4 | int(dd>>12)
		minute := int(dd>>6) & 0x3F
		offHalf := int(dd & 0x1F)
		if dd&0x20 != 0 {
			offHalf = -offHalf
		}
		if t, ok := mjdTime(mjd, hour, minute); ok {
			d.st.CT = &t
			d.st.CTAt = now
			sign := "+"
			if offHalf < 0 {
				sign, offHalf = "-", -offHalf
			}
			d.st.CTOffset = sign + two(offHalf/2) + ":" + two(offHalf%2*30)
		}
	case typ == 10 && !verB: // programme type name
		if !v[2] || !v[3] {
			return
		}
		seg := int(b & 1)
		d.ptyn[seg*4], d.ptyn[seg*4+1], d.ptyn[seg*4+2], d.ptyn[seg*4+3] = byte(c>>8), byte(c), byte(dd>>8), byte(dd)
		d.ptynSeg |= 1 << seg
		if d.ptynSeg == 3 {
			d.st.PTYN = strings.TrimSpace(rdsText(d.ptyn[:]))
		}
	}
	if code := typ<<1 | map[bool]int{false: 0, true: 1}[verB]; code == d.rtpGroup && d.rtpGroup >= 0 && v[2] && v[3] {
		d.rtPlusLocked(b, c, dd, now)
	}
}

// finishRTLocked publishes the RadioText once it is whole: every segment
// up to the carriage return (or all of them) received.
func (d *RDS) finishRTLocked(now time.Time) {
	end := d.rtLen
	for i := 0; i < d.rtLen; i++ {
		if d.rt[i] == 0x0D {
			end = i
			break
		}
	}
	per := 4
	if d.rtLen == 32 {
		per = 2
	}
	need := (end + per - 1) / per
	if end == d.rtLen {
		need = d.rtLen / per
	}
	for s := 0; s < need; s++ {
		if d.rtSeg&(1<<s) == 0 {
			return
		}
	}
	rt := strings.TrimRight(rdsText(d.rt[:end]), " ")
	if rt != d.st.RT {
		d.st.RT, d.st.RTAt = rt, now
		d.resolveRTPlusLocked(now)
	}
}

// rtPlusLocked reads an RT+ group: two tags, each a content type, a start
// and a length (in characters of the RadioText, length+1 chars).
func (d *RDS) rtPlusLocked(b, c, dd uint16, now time.Time) {
	toggle := int(b>>4) & 1
	running := b&0x08 != 0
	ct1 := int(b&7)<<3 | int(c>>13)
	st1 := int(c>>7) & 0x3F
	ln1 := int(c>>1) & 0x3F
	ct2 := int(c&1)<<5 | int(dd>>11)
	st2 := int(dd>>5) & 0x3F
	ln2 := int(dd & 0x1F)
	if toggle != d.rtpToggle {
		d.rtpToggle = toggle
		d.st.RTPlus = nil
	}
	d.rtpTags = [2][3]int{{ct1, st1, ln1}, {ct2, st2, ln2}}
	if d.st.RTPlus == nil {
		d.st.RTPlus = &RTPlus{}
	}
	d.st.RTPlus.Running = running
	d.resolveRTPlusLocked(now)
}

func (d *RDS) resolveRTPlusLocked(now time.Time) {
	p := d.st.RTPlus
	if p == nil || d.st.RT == "" {
		return
	}
	rt := []rune(d.st.RT)
	items := p.Items[:0:0]
	for _, t := range d.rtpTags {
		code, start, ln := t[0], t[1], t[2]
		if code == 0 || start >= len(rt) {
			continue
		}
		end := min(len(rt), start+ln+1)
		text := strings.TrimSpace(string(rt[start:end]))
		if text == "" {
			continue
		}
		items = append(items, RTPlusItem{Type: RTPlusType(code), Code: code, Text: text})
		switch code {
		case 1:
			p.Title = text
		case 4, 9:
			p.Artist = text
		case 2:
			p.Album = text
		}
	}
	if len(items) > 0 {
		p.Items, p.At = items, now
	}
}

func (d *RDS) addAF(code int) {
	if code >= 1 && code <= 204 {
		hz := int64(87_500_000 + code*100_000)
		if !d.afSet[hz] && len(d.afSet) < 25 {
			d.afSet[hz] = true
			d.st.AF = append(d.st.AF, hz)
		}
	}
}

// resetStationLocked: the PI changed, so this is a different station (a
// retune the caller did not tell us about, or co-channel takeover).
func (d *RDS) resetStationLocked() {
	groups := d.st.Groups
	for k := range groups {
		delete(groups, k)
	}
	d.st = RDSState{Groups: groups, Synced: d.st.Synced, OKPct: d.st.OKPct, Blocks: d.st.Blocks}
	d.ps, d.psSeg, d.rt, d.rtSeg, d.rtAB, d.ptyn, d.ptynSeg = [8]byte{}, 0, [64]byte{}, 0, -1, [8]byte{}, 0
	d.rtpGroup, d.rtpToggle, d.afSet = -1, -1, map[int64]bool{}
}

// State returns a copy of what has been decoded.
func (d *RDS) State() RDSState {
	d.mu.Lock()
	defer d.mu.Unlock()
	s := d.st
	s.Groups = make(map[string]int, len(d.st.Groups))
	for k, v := range d.st.Groups {
		s.Groups[k] = v
	}
	s.PSRecent = append([]string(nil), d.st.PSRecent...)
	s.AF = append([]int64(nil), d.st.AF...)
	if d.st.RTPlus != nil {
		p := *d.st.RTPlus
		p.Items = append([]RTPlusItem(nil), p.Items...)
		s.RTPlus = &p
	}
	if d.st.ODA != nil {
		s.ODA = map[string]string{}
		for k, v := range d.st.ODA {
			s.ODA[k] = v
		}
	}
	return s
}

// ---------------------------------------------------------------- helpers

func hex4(v uint16) string {
	const h = "0123456789ABCDEF"
	return string([]byte{h[v>>12], h[v>>8&15], h[v>>4&15], h[v&15]})
}

func two(n int) string { return string([]byte{byte('0' + n/10%10), byte('0' + n%10)}) }

func groupName(code int) string {
	t := code >> 1
	s := ""
	if t >= 10 {
		s = "1" + string(rune('0'+t-10))
	} else {
		s = string(rune('0' + t))
	}
	if code&1 != 0 {
		return s + "B"
	}
	return s + "A"
}

// mjdTime converts the RDS Modified Julian Day and UTC hour/minute.
func mjdTime(mjd, hour, minute int) (time.Time, bool) {
	if mjd < 40000 || hour > 23 || minute > 59 {
		return time.Time{}, false
	}
	yp := int((float64(mjd) - 15078.2) / 365.25)
	mp := int((float64(mjd) - 14956.1 - float64(int(float64(yp)*365.25))) / 30.6001)
	day := mjd - 14956 - int(float64(yp)*365.25) - int(float64(mp)*30.6001)
	k := 0
	if mp == 14 || mp == 15 {
		k = 1
	}
	year := yp + k + 1900
	month := mp - 1 - k*12
	if month < 1 || month > 12 || day < 1 || day > 31 {
		return time.Time{}, false
	}
	return time.Date(year, time.Month(month), day, hour, minute, 0, 0, time.UTC), true
}

// rdsText turns RDS characters into a string. 0x20–0x7E are as ASCII (the
// RDS table differs only in rarely used signs there); the 0x80–0x9F row of
// the RDS basic table holds the common accented letters.
func rdsText(b []byte) string {
	const row8 = "áàéèíìóòúùÑÇŞß¡Ĳâäêëîïôöûüñçşğıĳ"
	r8 := []rune(row8)
	var sb strings.Builder
	for _, c := range b {
		switch {
		case c >= 0x20 && c <= 0x7E:
			sb.WriteByte(c)
		case c >= 0x80 && c <= 0x9F:
			sb.WriteRune(r8[c-0x80])
		case c == 0:
			sb.WriteByte(' ')
		default:
			sb.WriteByte(' ')
		}
	}
	return sb.String()
}

// PTYName is the RBDS (North American) programme type.
func PTYName(p int) string {
	names := [32]string{"None", "News", "Information", "Sports", "Talk", "Rock", "Classic Rock", "Adult Hits",
		"Soft Rock", "Top 40", "Country", "Oldies", "Soft", "Nostalgia", "Jazz", "Classical",
		"Rhythm and Blues", "Soft Rhythm and Blues", "Language", "Religious Music", "Religious Talk", "Personality", "Public", "College",
		"Spanish Talk", "Spanish Music", "Hip Hop", "", "", "Weather", "Emergency Test", "Emergency"}
	if p < 0 || p > 31 {
		return ""
	}
	return names[p]
}

// RTPlusType names an RT+ content type (ETSI TS 102 980 annex A).
func RTPlusType(code int) string {
	names := []string{"DUMMY_CLASS", "ITEM.TITLE", "ITEM.ALBUM", "ITEM.TRACKNUMBER", "ITEM.ARTIST", "ITEM.COMPOSITION",
		"ITEM.MOVEMENT", "ITEM.CONDUCTOR", "ITEM.COMPOSER", "ITEM.BAND", "ITEM.COMMENT", "ITEM.GENRE",
		"INFO.NEWS", "INFO.NEWS.LOCAL", "INFO.STOCKMARKET", "INFO.SPORT", "INFO.LOTTERY", "INFO.HOROSCOPE",
		"INFO.DAILY_DIVERSION", "INFO.HEALTH", "INFO.EVENT", "INFO.SCENE", "INFO.CINEMA", "INFO.STUPIDITY_MACHINE",
		"INFO.DATE_TIME", "INFO.WEATHER", "INFO.TRAFFIC", "INFO.ALARM", "INFO.ADVERTISEMENT", "INFO.URL",
		"INFO.OTHER", "STATIONNAME.SHORT", "STATIONNAME.LONG", "PROGRAMME.NOW", "PROGRAMME.NEXT", "PROGRAMME.PART",
		"PROGRAMME.HOST", "PROGRAMME.EDITORIAL_STAFF", "PROGRAMME.FREQUENCY", "PROGRAMME.HOMEPAGE", "PROGRAMME.SUBCHANNEL",
		"PHONE.HOTLINE", "PHONE.STUDIO", "PHONE.OTHER", "SMS.STUDIO", "SMS.OTHER", "EMAIL.HOTLINE", "EMAIL.STUDIO",
		"EMAIL.OTHER", "MMS.OTHER", "CHAT", "CHAT.CENTRE", "VOTE.QUESTION", "VOTE.CENTRE", "RFU", "RFU",
		"PRIVATE", "PRIVATE", "PRIVATE", "PLACE", "APPOINTMENT", "IDENTIFIER", "PURCHASE", "GET_DATA"}
	if code < 0 || code >= len(names) {
		return ""
	}
	return names[code]
}
