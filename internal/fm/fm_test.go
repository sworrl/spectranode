package fm

import (
	"math"
	"strings"
	"testing"
	"time"
)

// A synthetic station, built the way a broadcast exciter builds one, run
// through the whole receiver: stereo with the left channel only, a 9%
// pilot, and RDS at 4% carrying PS, RadioText, RT+ and the clock.

type rdsGroup [4]uint16

func groupsFor(pi uint16, ps, rt string, ct time.Time) []rdsGroup {
	var out []rdsGroup
	pty := uint16(10) // Country
	b0 := func(typ, ver uint16) uint16 { return typ<<12 | ver<<11 | 0<<10 | pty<<5 }
	for seg := 0; seg < 4; seg++ {
		out = append(out, rdsGroup{pi, b0(0, 0) | 0x08 | uint16(seg), 0xE0<<8 | 0xCD, uint16(ps[seg*2])<<8 | uint16(ps[seg*2+1])})
	}
	text := rt + "\r"
	for len(text)%4 != 0 {
		text += " "
	}
	for seg := 0; seg*4 < len(text); seg++ {
		c := uint16(text[seg*4])<<8 | uint16(text[seg*4+1])
		d := uint16(text[seg*4+2])<<8 | uint16(text[seg*4+3])
		out = append(out, rdsGroup{pi, b0(2, 0) | uint16(seg), c, d})
	}
	// 3A: RT+ (AID 4BD7) is carried in group 11A (code 22).
	out = append(out, rdsGroup{pi, b0(3, 0) | 22, 0x0000, 0x4BD7})
	// RT+ in 11A: title = "Title" at 9 (len 5 → marker 4), artist = "Band" at 0 (marker 3).
	// "Band One - Title"  0123456789...
	ct1, st1, ln1 := 1, 11, 4 // ITEM.TITLE "Title"
	ct2, st2, ln2 := 4, 0, 7  // ITEM.ARTIST "Band One"
	b := b0(11, 0) | 0<<4 | 1<<3 | uint16(ct1>>3)
	c := uint16(ct1&7)<<13 | uint16(st1)<<7 | uint16(ln1)<<1 | uint16(ct2>>5)
	d := uint16(ct2&0x1F)<<11 | uint16(st2)<<5 | uint16(ln2)
	out = append(out, rdsGroup{pi, b, c, d})
	// 4A clock.
	ctu := ct.UTC()
	mjd := int(ctu.Sub(time.Date(1858, 11, 17, 0, 0, 0, 0, time.UTC)).Hours() / 24)
	bct := b0(4, 0) | uint16(mjd>>15)&3
	cct := uint16(mjd&0x7FFF)<<1 | uint16(ctu.Hour()>>4)
	dct := uint16(ctu.Hour()&15)<<12 | uint16(ctu.Minute())<<6 | 1<<5 | 8 // UTC−4:00
	out = append(out, rdsGroup{pi, bct, cct, dct})
	return out
}

func rdsBits(groups []rdsGroup, n int) []int {
	var bits []int
	for len(bits) < n {
		for _, g := range groups {
			for i, w := range g {
				which := i
				if i == 3 {
					which = 4
				}
				blk := EncodeBlock(w, which)
				for k := 25; k >= 0; k-- {
					bits = append(bits, int(blk>>k)&1)
				}
			}
		}
	}
	return bits[:n]
}

// synth makes IQ at IQRate, the station at +Offset.
func synth(seconds float64, left, right func(t float64) float64, groups []rdsGroup, rdsLevel float64) []complex64 {
	n := int(seconds * IQRate)
	bits := rdsBits(groups, int(seconds*1187.5)+2)
	// differential coding
	enc := make([]int, len(bits))
	prev := 0
	for i, b := range bits {
		prev ^= b
		enc[i] = prev
	}
	iq := make([]complex64, n)
	var phase float64
	for i := 0; i < n; i++ {
		t := float64(i) / IQRate
		l, r := left(t), right(t)
		wp := 2 * math.Pi * PilotHz * t
		m := 0.9*((l+r)/2+(l-r)/2*math.Sin(2*wp)) + 0.09*math.Sin(wp)
		if rdsLevel > 0 {
			sym := int(t * 2375)
			bit := enc[sym/2]
			v := 1.0
			if bit == 0 {
				v = -1
			}
			if sym%2 == 1 {
				v = -v
			}
			m += rdsLevel * v * math.Sin(3*wp)
		}
		phase += 2 * math.Pi * (Offset + Deviation*m) / IQRate
		s, c := math.Sincos(phase)
		iq[i] = complex(float32(c*0.5), float32(s*0.5))
	}
	return iq
}

func tonePower(x []float32, step int, off int, hz, rate float64) float64 {
	var re, im float64
	n := 0
	for i := off; i < len(x); i += step {
		a := 2 * math.Pi * hz * float64(n) / rate
		re += float64(x[i]) * math.Cos(a)
		im += float64(x[i]) * math.Sin(a)
		n++
	}
	return (re*re + im*im) / float64(n*n)
}

func run(t *testing.T, iq []complex64) (*Receiver, []float32, []float32) {
	t.Helper()
	r := NewReceiver()
	var st, mono []float32
	for i := 0; i+16384 <= len(iq); i += 16384 {
		blk := append([]complex64(nil), iq[i:i+16384]...)
		out := r.Process(blk)
		st = append(st, out.Stereo...)
		mono = append(mono, out.Mono...)
	}
	return r, st, mono
}

func TestStereoAndRDS(t *testing.T) {
	ct := time.Date(2026, 10, 24, 23, 41, 0, 0, time.UTC)
	groups := groupsFor(0x54A8, "TESTFM  ", "Band One - Title", ct)
	left := func(t float64) float64 { return 0.5 * math.Sin(2*math.Pi*1000*t) }
	right := func(float64) float64 { return 0 }
	iq := synth(4, left, right, groups, 0.04)
	r, st, mono := run(t, iq)

	sig := r.Signal()
	if !sig.Stereo {
		t.Fatalf("stereo not detected: %+v", sig)
	}
	if sig.PilotPct < 7 || sig.PilotPct > 11 {
		t.Errorf("pilot %.1f%%, want about 9", sig.PilotPct)
	}
	// Skip the first second (filters, PLL lock, stereo blend).
	skip := AudioRate * 2 * 2
	l := tonePower(st[skip:], 2, 0, 1000, AudioRate)
	rr := tonePower(st[skip:], 2, 1, 1000, AudioRate)
	sep := 10 * math.Log10(l/rr)
	t.Logf("left %.1f dB, right %.1f dB, separation %.1f dB", 10*math.Log10(l), 10*math.Log10(rr), sep)
	if sep < 20 {
		t.Errorf("stereo separation %.1f dB, want at least 20", sep)
	}
	// The 1 kHz tone at 0.5 in L only: L+R = 0.5 → mono (L+R)/2... the
	// receiver's mono is (L+R)/2 scaled to 0.5 on one channel → amplitude
	// 0.25. De-emphasis takes about 0.2 dB off at 1 kHz.
	mp := tonePower(mono[MonoRate*2:], 1, 0, 1000, MonoRate)
	amp := 2 * math.Sqrt(mp)
	if amp < 0.2 || amp > 0.3 {
		t.Errorf("mono 1 kHz amplitude %.3f, want about 0.25", amp)
	}

	s := r.RDS().State()
	t.Logf("rds: %+v", s)
	if s.PI != "54A8" {
		t.Errorf("PI %q", s.PI)
	}
	if s.PS != "TESTFM  " {
		t.Errorf("PS %q", s.PS)
	}
	if s.RT != "Band One - Title" {
		t.Errorf("RT %q", s.RT)
	}
	if s.PTYName != "Country" {
		t.Errorf("PTY %d %q", s.PTY, s.PTYName)
	}
	if s.RTPlus == nil || s.RTPlus.Title != "Title" || s.RTPlus.Artist != "Band One" {
		t.Errorf("RT+ %+v", s.RTPlus)
	}
	if s.CT == nil || !s.CT.Equal(ct) || s.CTOffset != "-04:00" {
		t.Errorf("CT %v %q", s.CT, s.CTOffset)
	}
	if len(s.AF) != 0 {
		// 0xE0 = "no AFs follow" count code, 0xCD = filler
		t.Errorf("AF %v", s.AF)
	}
	if s.OKPct < 99 {
		t.Errorf("block success %.1f%%", s.OKPct)
	}
}

func TestMonoNoPilot(t *testing.T) {
	tone := func(t float64) float64 { return 0.5 * math.Sin(2*math.Pi*400*t) }
	n := int(2.0 * IQRate)
	iq := make([]complex64, n)
	var phase float64
	for i := range iq {
		tt := float64(i) / IQRate
		phase += 2 * math.Pi * (Offset + Deviation*0.9*tone(tt)) / IQRate
		s, c := math.Sincos(phase)
		iq[i] = complex(float32(c*0.5), float32(s*0.5))
	}
	r, st, _ := run(t, iq)
	if r.Signal().Stereo {
		t.Errorf("stereo without a pilot")
	}
	l := tonePower(st[AudioRate*2:], 2, 0, 400, AudioRate)
	rr := tonePower(st[AudioRate*2:], 2, 1, 400, AudioRate)
	if d := math.Abs(10 * math.Log10(l/rr)); d > 0.5 {
		t.Errorf("mono channels differ by %.2f dB", d)
	}
	if s := r.RDS().State(); s.Synced || s.PI != "" {
		t.Errorf("RDS from nothing: %+v", s)
	}
}

func TestBlockCode(t *testing.T) {
	for _, w := range []uint16{0, 0x54A8, 0xFFFF, 0x1234} {
		for which := 0; which < 5; which++ {
			b := EncodeBlock(w, which)
			if got := offsetIndex(syndromeOf(b)); got != which {
				t.Fatalf("block %04X/%d read as %d", w, which, got)
			}
			// every one- and two-bit burst is corrected
			for s := 0; s < 25; s++ {
				bad := b ^ (3 << s)
				e, ok := burstFix[syndromeOf(bad)^offsetWords[which]]
				if !ok || bad^e != b {
					t.Fatalf("burst at %d not corrected", s)
				}
			}
		}
	}
}

func TestMJD(t *testing.T) {
	// IEC 62106 example: MJD 45218 = 1982-09-06.
	tm, ok := mjdTime(45218, 12, 30)
	if !ok || tm.Format("2006-01-02 15:04") != "1982-09-06 12:30" {
		t.Fatalf("got %v", tm)
	}
}

func TestClassifierSeparates(t *testing.T) {
	// Not a substitute for the live calibration: a sustained chord against
	// syllable-like bursts of noise with pauses.
	rate := float64(MonoRate)
	music := make([]float32, MonoRate*6)
	for i := range music {
		tt := float64(i) / rate
		music[i] = float32(0.2*math.Sin(2*math.Pi*220*tt) + 0.15*math.Sin(2*math.Pi*277*tt) + 0.1*math.Sin(2*math.Pi*330*tt) +
			0.05*math.Sin(2*math.Pi*55*tt)*math.Sin(2*math.Pi*2*tt))
	}
	speech := make([]float32, MonoRate*6)
	seed := uint32(1)
	for i := range speech {
		tt := float64(i) / rate
		syl := math.Max(0, math.Sin(2*math.Pi*4*tt)) // 4 syllables a second, silent between
		seed = seed*1664525 + 1013904223
		noise := float64(int32(seed)) / float64(1<<31) * 0.2
		voiced := 0.3 * math.Sin(2*math.Pi*140*tt) * math.Sin(2*math.Pi*700*tt)
		if int(tt*4)%3 == 0 {
			speech[i] = float32(syl * noise) // fricative
		} else {
			speech[i] = float32(syl * voiced)
		}
	}
	cm, cs := NewClassifier(), NewClassifier()
	made := 0
	for i := 0; i+1600 <= len(music); i += 1600 { // 100 ms blocks, as the receiver gives them
		if cm.Add(music[i : i+1600]) {
			made++
		}
		cs.Add(speech[i : i+1600])
	}
	// 6 s of audio: the first verdict at 2 s, then one a second.
	if made != 5 {
		t.Errorf("%d verdicts from 6 s, want 5 (one a second after the first 2 s)", made)
	}
	t.Logf("music %+v", cm.Last())
	t.Logf("speech %+v", cs.Last())
	if cm.Last().Class != "music" || cs.Last().Class != "speech" {
		t.Errorf("music read %q, speech read %q", cm.Last().Class, cs.Last().Class)
	}
}

func TestRDSTextAndNames(t *testing.T) {
	if got := rdsText([]byte("ABC\x82")); !strings.HasPrefix(got, "ABCé") {
		t.Errorf("%q", got)
	}
	if PTYName(10) != "Country" || RTPlusType(4) != "ITEM.ARTIST" || RTPlusType(1) != "ITEM.TITLE" {
		t.Error("tables")
	}
}

func BenchmarkReceiver(b *testing.B) {
	groups := groupsFor(0x54A8, "TESTFM  ", "Band One - Title", time.Now())
	iq := synth(1, func(t float64) float64 { return 0.3 * math.Sin(2*math.Pi*700*t) }, func(t float64) float64 { return 0.3 * math.Sin(2*math.Pi*1100*t) }, groups, 0.04)
	r := NewReceiver()
	blk := make([]complex64, 16384)
	b.SetBytes(16384 * 2)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		off := (i * 16384) % (len(iq) - 16384)
		copy(blk, iq[off:off+16384])
		r.Process(blk)
	}
}
