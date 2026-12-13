package main

// Digital and coded transmissions.
//
// Every NFM capture (hop listens and the channelized watch) keeps the
// channel's IQ at 32 kS/s while squelch is open (digiTap). When the clip
// ends, analyseTap works out what the carrier carried:
//
//   - symbol-rate lines: the cyclic autocorrelation of the IQ and the
//     spectrum of the squared discriminator derivative (internal/dsp
//     cyclo.go) show a line at the symbol rate of any digital signal and
//     nothing for voice or noise;
//   - the discriminator sampled at that rate shows 2 or 4 frequency
//     levels and their deviation (2FSK/GMSK vs 4FSK/C4FM);
//   - the power envelope shows 30 ms TDMA bursts (DMR mobiles);
//   - the audio spectrum shows AFSK pairs (APRS 1200/2200 Hz, NOAA SAME
//     2083.3/1562.5 Hz), single keyed tones (CW IDs), DTMF and CTCSS.
//
// That gives a family and a confidence. An upstream decoder (decoders.go:
// dsd-fme, multimon-ng, direwolf's atest) then confirms the mode from the
// frame sync and fills in the metadata. Encrypted traffic is reported, not
// decrypted. Display-pager content off the amateur bands is not stored.

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sworrl/spectranode/internal/dsp"
)

const (
	digiRate    = 32_000.0 // channel IQ rate kept by the tap
	digiMaxTap  = 30       // seconds of IQ kept per clip
	digiAnalyse = 8        // seconds analysed
)

// digiTap gathers a channel's IQ while squelch is open.
type digiTap struct {
	iq  []complex64
	max int
}

func newDigiTap() *digiTap { return &digiTap{max: int(digiRate * digiMaxTap)} }

func (t *digiTap) add(x []complex64) {
	if t == nil || len(t.iq) >= t.max {
		return
	}
	n := min(len(x), t.max-len(t.iq))
	t.iq = append(t.iq, x[:n]...)
}

// tapResult is everything analyseTap found.
type tapResult struct {
	dig   *Digital
	ctcss float64
	dtmf  string
}

// knownRate is a symbol rate in use on VHF/UHF land mobile, ham and paging.
type knownRate struct {
	rate float64
	what string
}

var knownRates = []knownRate{
	{512, "POCSAG 512"}, {1200, "1200 baud (POCSAG / AFSK packet)"}, {1600, "FLEX 1600"},
	{2400, "2400 (NXDN48 / dPMR / POCSAG 2400)"}, {3200, "FLEX 3200"}, {3600, "3600 (TETRA-like / ProVoice?)"},
	{4800, "4800 (DMR / P25 P1 / YSF / NXDN96 / D-STAR / M17)"}, {6000, "P25 Phase 2"}, {9600, "9600 baud packet"},
}

func snapRate(hz float64) (float64, bool) {
	for _, k := range knownRates {
		if math.Abs(hz-k.rate) <= 0.004*k.rate { // crystal clocks: 4800 ±19 Hz covers TDMA's ±16.7 Hz sidebands
			return k.rate, true
		}
	}
	return hz, false
}

// analyseTap classifies a capture's IQ (32 kS/s, channel at DC).
func analyseTap(iq []complex64, freqHz int64, category string) tapResult {
	var res tapResult
	skip := int(0.05 * digiRate)
	if len(iq) < skip+int(0.4*digiRate) {
		return res
	}
	seg := strongestWindow(iq[skip:], digiAnalyse*int(digiRate))
	y := dsp.NewDecimator(1, 6_000, digiRate, 63).Process(seg, nil)
	f := dsp.InstFreq(y, digiRate)
	// Gate: where the carrier is off (TDMA idle slots, fades, the tail)
	// the discriminator reads random ±16 kHz, which would swamp the level
	// fit and the symbol line. Keep 1 ms blocks within 13 dB of the
	// strong ones, hold the rest at the carrier frequency.
	on := envelopeMask(y, 13)
	var fm float64
	var nOn int
	for i, v := range f {
		if on[i/digiBlk] {
			fm += v
			nOn++
		}
	}
	if nOn < int(0.3*digiRate) {
		return res
	}
	fm /= float64(nOn)
	for i := range f {
		if on[i/digiBlk] {
			f[i] -= fm
		} else {
			f[i] = math.NaN()
		}
	}
	fz := make([]float64, len(f)) // gaps as 0 Hz for the spectral tools
	for i, v := range f {
		if !math.IsNaN(v) {
			fz[i] = v
		}
	}
	// FM audio at 16 kHz, 1.0 = 5 kHz deviation, for the tone detectors
	f32 := make([]float32, len(fz))
	for i, v := range fz {
		f32[i] = float32(v / 5_000)
	}
	audio := dsp.NewRealDecimator(2, 3_800, digiRate, 63).Process(f32, nil)
	res.ctcss, _ = dsp.CTCSS(audio[:min(len(audio), 4*16_000)], 16_000)
	res.dtmf = dsp.DTMF(audio, 16_000)

	var ev []string
	d := &Digital{}

	// Audio-domain tones.
	at := audioTones(audio)
	// Symbol-rate lines: cyclic autocorrelation of the IQ, and the
	// discriminator's squared derivative.
	cs, cbin := dsp.CyclicSpectrum(y, digiRate, []int{2, 3, 4, 6})
	cyc := dsp.LineSearch(cs, cbin, -float64(len(cs)/2)*cbin, 300, 10_000, 2, 64, 10)
	disc, _ := dsp.SymbolRateLines(fz, digiRate, 300, 10_000)
	tdma, tdmaSNR := tdmaLine(y)
	line, lineSrc := fundamental(cyc, disc, tdma)

	switch {
	case at.afsk > 0.65 && baudLine(fz, 1200):
		d.Family, d.Label, d.Modulation, d.SymbolRate = "afsk1200", "AFSK 1200 (APRS / AX.25 packet)", "AFSK", 1200
		d.Confidence = math.Min(0.95, 0.5+at.afsk/2)
		ev = append(ev, fmt.Sprintf("%.0f%% of the audio is the 1200/2200 Hz Bell 202 pair", 100*at.afsk))
	case at.same > 0.65 && baudLine(fz, 520.83):
		d.Family, d.Label, d.Modulation, d.SymbolRate = "eas", "NOAA SAME / EAS header", "AFSK", 520.83
		d.Confidence = math.Min(0.95, 0.5+at.same/2)
		ev = append(ev, fmt.Sprintf("%.0f%% of the audio is the 2083.3/1562.5 Hz SAME pair", 100*at.same))
	case res.dtmf != "" && len(res.dtmf) >= 2:
		d.Family, d.Label, d.Modulation = "dtmf", "DTMF", "tones"
		d.Confidence = 0.9
		d.Msgs = []DigiMsg{{Kind: "dtmf", Text: res.dtmf, Len: len(res.dtmf)}}
		ev = append(ev, "DTMF digits "+res.dtmf)
	case at.tone > 0.6 && at.keyed:
		d.Family, d.Label, d.Modulation = "cw", fmt.Sprintf("CW / MCW ID (%.0f Hz keyed tone)", at.toneHz), "OOK"
		d.Confidence = 0.7
		ev = append(ev, fmt.Sprintf("one %.0f Hz tone holds %.0f%% of the audio, keyed on and off", at.toneHz, 100*at.tone))
	case line.SNRdB >= 12 && at.tone < 0.5:
		classifyFSK(d, f, line, lineSrc, tdma, tdmaSNR, dsp.PowerLine(y, digiRate, 4).SNRdB, &ev)
	}
	if digiDebug != nil {
		digiDebug(fmt.Sprintf("cyclic %v\ndisc %v\ntones %+v\nchosen %v (%s)", cyc[:min(5, len(cyc))], disc[:min(5, len(disc))], at, line, lineSrc))
	}
	if d.Family == "" {
		return res // analog voice, a tone, or nothing
	}
	if d.Family != "cw" && d.Family != "dtmf" {
		res.ctcss = 0 // a data signal's low end isn't a sub-audible tone
	}
	if line.SNRdB > 0 && d.Family != "afsk1200" && d.Family != "eas" {
		ev = append(ev, fmt.Sprintf("symbol-rate line at %.1f Hz, %.0f dB over its neighbours (%s)", line.Hz, line.SNRdB, lineSrc))
	}
	if b := bandNote(freqHz, category); b != "" {
		ev = append(ev, b)
	}
	d.Evidence = ev
	res.dig = d
	return res
}

const digiBlk = int(digiRate / 1000) // 1 ms

// strongestWindow is the n-sample stretch of x with the most energy.
func strongestWindow(x []complex64, n int) []complex64 {
	if len(x) <= n {
		return x
	}
	p := make([]float64, len(x)/digiBlk)
	for i := range p {
		for _, v := range x[i*digiBlk : (i+1)*digiBlk] {
			p[i] += float64(real(v)*real(v) + imag(v)*imag(v))
		}
	}
	w := n / digiBlk
	var sum, best float64
	at := 0
	for i := range p {
		sum += p[i]
		if i >= w {
			sum -= p[i-w]
		}
		if i >= w-1 && sum > best {
			best, at = sum, i-w+1
		}
	}
	return x[at*digiBlk : at*digiBlk+n]
}

// envelopeMask marks 1 ms blocks whose power is within dB of the 90th
// percentile block.
func envelopeMask(y []complex64, dB float64) []bool {
	nb := len(y)/digiBlk + 1
	p := make([]float64, nb)
	for i, v := range y {
		p[i/digiBlk] += float64(real(v)*real(v) + imag(v)*imag(v))
	}
	s := append([]float64(nil), p[:max(1, nb-1)]...)
	sort.Float64s(s)
	thr := s[len(s)*9/10] * math.Pow(10, -dB/10)
	on := make([]bool, nb)
	for i, v := range p {
		on[i] = v >= thr
	}
	return on
}

var digiDebug func(string) // set by tests

// baudLine: an AFSK signal's bit rate shows as a line in the squared
// discriminator derivative (as any FSK symbol rate does). Voice hitting
// the same audio bands doesn't have one.
func baudLine(f []float64, baud float64) bool {
	ls, _ := dsp.SymbolRateLines(f, digiRate, baud*0.98, baud*1.02)
	return len(ls) > 0 && ls[0].SNRdB >= 10
}

// fundamental picks the symbol rate from both detectors' lines: the
// strongest line near a known rate (TDMA sidebands at ±16.7 Hz snap to the
// same rate), stepping down to a known sub-multiple whose line is nearly
// as strong (a 1200 baud pager also shows 2400 and 4800). Without a known rate it
// returns the strongest line, which must then clear a higher bar.
func fundamental(cyc, disc []dsp.Line, tdma bool) (dsp.Line, string) {
	type cand struct {
		l    dsp.Line
		src  string
		rate float64
		ok   bool
	}
	var cs []cand
	for _, x := range []struct {
		n  string
		ls []dsp.Line
	}{{"cyclic", cyc}, {"discriminator", disc}} {
		for _, l := range x.ls {
			r, ok := snapRate(l.Hz)
			cs = append(cs, cand{l, x.n, r, ok})
		}
	}
	if len(cs) == 0 {
		return dsp.Line{}, ""
	}
	best := -1
	for i, c := range cs {
		if c.ok && (best < 0 || c.l.SNRdB > cs[best].l.SNRdB) {
			best = i
		}
	}
	if best < 0 {
		for i, c := range cs {
			if best < 0 || c.l.SNRdB > cs[best].l.SNRdB {
				best = i
			}
		}
		return cs[best].l, cs[best].src + ", no known symbol rate"
	}
	// the lowest known rate that divides the best one and still has a line
	// within 8 dB of it is the fundamental (2FSK pagers show strong
	// harmonics at 2× and 4× their rate)
	b := cs[best]
	for _, c := range cs {
		// TDMA bursts put a comb at n × 16.67 Hz, which lands exactly on
		// 1200 and 2400: no stepping down then
		if tdma || !c.ok || c.rate >= b.rate || c.l.SNRdB < cs[best].l.SNRdB-8 {
			continue
		}
		if k := cs[best].rate / c.rate; math.Abs(k-math.Round(k)) < 1e-6 {
			b = c
		}
	}
	// the other detector agreeing on the same rate is worth reporting
	src := b.src
	for _, c := range cs {
		if c.src != b.src && c.ok && c.rate == b.rate {
			src += fmt.Sprintf(", %s %.0f dB", c.src, c.l.SNRdB)
			break
		}
	}
	return b.l, src
}

// classifyFSK names an FSK signal from its symbol rate, levels,
// deviation and burst structure.
func classifyFSK(d *Digital, f []float64, line dsp.Line, src string, tdma bool, tdmaSNR float64, qpskLine float64, ev *[]string) {
	rate, known := snapRate(line.Hz)
	d.SymbolRate = math.Round(rate*10) / 10
	levels, dev, r2, r4 := symbolLevels(f, rate)
	d.DevHz = math.Round(dev)
	d.TDMA = tdma
	strength := math.Min(1, (line.SNRdB-10)/20) // 12 dB → 0.1, 30 dB → 1
	if levels > 0 {
		*ev = append(*ev, fmt.Sprintf("%d frequency levels (fit %.0f%% for 4, %.0f%% for 2), outer deviation ±%.0f Hz", levels, 100*r4, 100*r2, dev))
	}
	if tdma {
		*ev = append(*ev, fmt.Sprintf("30 ms TDMA bursts: 16.7 Hz envelope line, %.0f dB", tdmaSNR))
	}
	d.Modulation = map[int]string{2: "2FSK", 4: "4FSK"}[levels]
	set := func(fam, label string, conf float64) {
		d.Family, d.Label, d.Confidence = fam, label, math.Round(math.Min(0.9, conf*(0.5+strength/2))*100)/100
	}
	// Mode names (DMR, P25, NXDN, YSF, D-STAR) come only from a decoder's
	// frame sync (decoders.go). The features give a family and a rate, and
	// must be physically sane: land-mobile 4FSK at 4800 sym/s has outer
	// deviation 1.8–2.4 kHz (P25 ±1.8, DMR ±1.94, NXDN96 ±2.4), at 2400
	// about ±1.05 kHz; a T801's speech read as "4 levels, ±262 Hz" and was
	// called P25 Phase 2.
	in := func(lo, hi float64) bool { return dev >= lo && dev <= hi }
	switch {
	case !known && line.SNRdB < 16:
		d.Family = "" // a weak line at an odd rate: voice pitch, a tone, not data
	case !known:
		set("data", fmt.Sprintf("Data, %.0f sym/s (unconfirmed)", rate), 0.4)
	case rate == 4800 && levels == 4 && in(1400, 3200):
		if tdma {
			set("fsk4", "4FSK 4800 with 30 ms TDMA bursts (DMR? unconfirmed)", 0.7)
		} else {
			set("fsk4", "4FSK 4800 (DMR, P25 Phase 1, NXDN96, YSF or M17; unconfirmed)", 0.6)
		}
	case rate == 4800 && levels == 2 && in(700, 2000):
		d.Modulation = "GMSK"
		set("fsk2", "GMSK 4800 (D-STAR? unconfirmed)", 0.6)
	case rate == 2400 && levels == 4 && in(700, 1600):
		set("fsk4", "4FSK 2400 (NXDN48 or dPMR; unconfirmed)", 0.6)
	case (rate == 512 || rate == 1200 || rate == 2400) && levels == 2 && in(2500, 6000):
		set("pocsag", fmt.Sprintf("POCSAG %.0f? (unconfirmed)", rate), 0.65)
	case (rate == 1600 || rate == 3200) && in(2500, 6000):
		set("flex", fmt.Sprintf("FLEX %.0f? (unconfirmed)", rate), 0.6)
	case rate == 6000 && qpskLine >= 15:
		d.Modulation = "H-DQPSK"
		set("data", "6000 sym/s QPSK-like (P25 Phase 2? unconfirmed)", 0.5)
	case rate == 9600 && levels == 2 && in(2000, 4500):
		set("data", "9600 baud FSK packet? (unconfirmed)", 0.5)
	default:
		d.Family = "" // a rate line without the deviation or levels of any real mode
	}
}

// symbolLevels samples the discriminator at the symbol centres (the
// timing phase with the most spread) and fits 2 and 4 levels; it returns
// the level count it believes, the outer deviation and the two fits (the
// share of the variance the levels explain).
func symbolLevels(f []float64, rate float64) (levels int, dev, r2, r4 float64) {
	sps := digiRate / rate
	if sps < 2 || len(f) < int(50*sps) {
		return 0, 0, 0, 0
	}
	// smooth over a third of a symbol (NaN = carrier off: skipped)
	k := max(1, int(sps/3))
	sm := make([]float64, len(f)-k)
	for i := range sm {
		var acc float64
		for _, v := range f[i : i+k] {
			acc += v
		}
		sm[i] = acc / float64(k)
	}
	sample := func(ph float64) []float64 {
		var v []float64
		for t := ph * sps; int(t)+1 < len(sm); t += sps {
			i := int(t)
			a := t - float64(i)
			if x := sm[i]*(1-a) + sm[i+1]*a; !math.IsNaN(x) {
				v = append(v, x)
			}
		}
		return v
	}
	var best []float64
	bestVar := -1.0
	for p := 0.0; p < 1; p += 0.1 {
		v := sample(p)
		var s, s2 float64
		for _, x := range v {
			s += x
			s2 += x * x
		}
		if vr := s2/float64(len(v)) - (s/float64(len(v)))*(s/float64(len(v))); vr > bestVar {
			bestVar, best = vr, v
		}
	}
	c2, r2 := kmeans1(best, 2)
	c4, r4 := kmeans1(best, 4)
	switch {
	case r4 > 0.85 && r4-r2 > 0.08:
		return 4, (math.Abs(c4[0]) + math.Abs(c4[3])) / 2, r2, r4
	case r2 > 0.8:
		return 2, (math.Abs(c2[0]) + math.Abs(c2[1])) / 2, r2, r4
	}
	// unclear: report the 99th percentile spread
	a := make([]float64, len(best))
	for i, x := range best {
		a[i] = math.Abs(x)
	}
	sort.Float64s(a)
	return 0, a[len(a)*95/100], r2, r4
}

// kmeans1 clusters x into k levels (initialised at quantiles) and returns
// the sorted centres and the share of variance explained.
func kmeans1(x []float64, k int) ([]float64, float64) {
	s := append([]float64(nil), x...)
	sort.Float64s(s)
	c := make([]float64, k)
	for i := range c {
		c[i] = s[(2*i+1)*len(s)/(2*k)]
	}
	var mean float64
	for _, v := range s {
		mean += v
	}
	mean /= float64(len(s))
	var tot float64
	for _, v := range s {
		tot += (v - mean) * (v - mean)
	}
	var within float64
	for it := 0; it < 20; it++ {
		sum := make([]float64, k)
		n := make([]int, k)
		within = 0
		for _, v := range s {
			j, bd := 0, math.Inf(1)
			for i, cc := range c {
				if dd := math.Abs(v - cc); dd < bd {
					j, bd = i, dd
				}
			}
			sum[j] += v
			n[j]++
			within += bd * bd
		}
		for i := range c {
			if n[i] > 0 {
				c[i] = sum[i] / float64(n[i])
			}
		}
	}
	sort.Float64s(c)
	if tot == 0 {
		return c, 0
	}
	return c, 1 - within/tot
}

// tdmaLine looks for the 60 ms frame of a two-slot TDMA mobile: the power
// envelope (1 ms steps) has a line at 16.67 Hz.
func tdmaLine(y []complex64) (bool, float64) {
	step := int(digiRate / 1000)
	var env []float64
	for i := 0; i+step <= len(y); i += step {
		var p float64
		for _, v := range y[i : i+step] {
			p += float64(real(v)*real(v) + imag(v)*imag(v))
		}
		env = append(env, p)
	}
	if len(env) < 600 {
		return false, 0
	}
	spec, bin := dsp.RealPeriodogram(env, 1000)
	ls := dsp.LineSearch(spec, bin, 0, 15.5, 18, 2, 40, 0)
	if len(ls) == 0 {
		return false, 0
	}
	return ls[0].SNRdB >= 10, ls[0].SNRdB
}

// toneStats describes the FM audio's spectrum.
type toneStats struct {
	afsk, same float64 // share of 300–3500 Hz power in the AFSK / SAME pairs
	tone       float64 // share in the single strongest tone
	toneHz     float64
	keyed      bool // that tone switches on and off (CW)
}

func audioTones(a []float32) toneStats {
	var st toneStats
	n := min(len(a), 4*16_000)
	if n < 4_000 {
		return st
	}
	y := make([]float64, n)
	for i := range y {
		y[i] = float64(a[i])
	}
	spec, bin := dsp.RealPeriodogram(y, 16_000)
	band := func(lo, hi float64) float64 {
		var s float64
		for k := int(lo / bin); k <= int(hi/bin) && k < len(spec); k++ {
			s += spec[k]
		}
		return s
	}
	tot := band(300, 3500)
	if tot <= 0 {
		return st
	}
	at := func(f float64) float64 { return band(f-50, f+50) }
	// FSK tones spread by about ± the baud rate / 2: 1200 baud AFSK over
	// ±300 Hz, 520.83 baud SAME over ±200 Hz; both tones must be there
	a1, a2 := band(900, 1500)/tot, band(1900, 2500)/tot
	if a1 > 0.15 && a2 > 0.15 {
		st.afsk = a1 + a2
	}
	s1, s2 := band(1362, 1762)/tot, band(1883, 2283)/tot
	if s1 > 0.15 && s2 > 0.15 {
		st.same = s1 + s2
	}
	pk := int(300 / bin)
	for k := pk; k <= int(3500/bin) && k < len(spec); k++ {
		if spec[k] > spec[pk] {
			pk = k
		}
	}
	st.toneHz = float64(pk) * bin
	st.tone = at(st.toneHz) / tot
	if st.tone > 0.6 { // keyed? 10 ms Goertzel envelope with several on/off changes
		b := 160
		var on []bool
		var mx float64
		var ps []float64
		for i := 0; i+b <= n; i += b {
			p := dsp.Goertzel(a[i:i+b], st.toneHz, 16_000)
			ps = append(ps, p)
			mx = math.Max(mx, p)
		}
		for _, p := range ps {
			on = append(on, p > mx/10)
		}
		changes, onCount := 0, 0
		for i := range on {
			if on[i] {
				onCount++
			}
			if i > 0 && on[i] != on[i-1] {
				changes++
			}
		}
		st.keyed = changes >= 6 && onCount < len(on)*9/10
	}
	return st
}

// hamBandMHz reports whether f is in a US amateur allocation (receivable
// by an R820T).
func inHamBand(f int64) bool {
	mhz := float64(f) / 1e6
	for _, b := range [][2]float64{{28, 29.7}, {50, 54}, {144, 148}, {222, 225}, {420, 450}, {902, 928}, {1240, 1300}} {
		if mhz >= b[0] && mhz <= b[1] {
			return true
		}
	}
	return false
}

func bandNote(f int64, category string) string {
	switch {
	case inHamBand(f):
		return "amateur band: must be in the clear (47 CFR 97.113(a)(4))"
	case category == "business" || (f >= 450_000_000 && f < 470_000_000) || (f >= 150_000_000 && f < 174_000_000):
		return "land mobile band (business / public safety)"
	case f >= 929_000_000 && f < 932_000_000:
		return "paging band"
	}
	return ""
}

// ---------------------------------------------------------------- decoding queue

type digiJob struct {
	id     string
	freq   int64
	family string
	rate   float64 // classifier's symbol rate estimate
	iq     []complex64
}

// dsdHint narrows dsd-fme's mode search from the classifier's call
// (NXDN, dPMR and M17 aren't in its auto mode).
func dsdHint(family string, rate float64) string {
	switch family {
	case "fsk2":
		return "4800"
	case "dmr", "m17", "dpmr":
		return family
	case "nxdn":
		if rate == 2400 {
			return "nxdn48"
		}
		return "nxdn96"
	}
	switch rate {
	case 4800:
		return "4800"
	case 2400:
		return "2400"
	}
	return ""
}

type digiHub struct {
	s    *service
	once sync.Once
	ch   chan digiJob
	mu   sync.Mutex
	last map[string]string // tool → version or error, for /api/scanner/digital/status
	done int
	busy string
}

var digi = &digiHub{last: map[string]string{}}

func (h *digiHub) enqueue(s *service, j digiJob) bool {
	h.once.Do(func() {
		h.s = s
		h.ch = make(chan digiJob, 16)
		go h.run()
	})
	select {
	case h.ch <- j:
		return true
	default:
		return false
	}
}

func (h *digiHub) run() {
	for j := range h.ch {
		h.mu.Lock()
		h.busy = j.id
		h.mu.Unlock()
		h.decode(j)
		h.mu.Lock()
		h.busy = ""
		h.done++
		h.mu.Unlock()
	}
}

// discAt48k turns the tap's 32 kS/s IQ into flat FM discriminator audio at
// 48 kHz, 1.0 = 5 kHz deviation: what the upstream decoders expect from a
// scanner's discriminator tap (no de-emphasis, no high-pass).
func discAt48k(iq []complex64) []float32 {
	rs := dsp.NewResampler(3, 2, 9_000, digiRate, 24)
	up := rs.Process(iq, nil)
	return dsp.NewFMDemod(48_000, 5_000).Process(up, nil)
}

func (h *digiHub) decode(j digiJob) {
	s := h.s
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	disc := discAt48k(j.iq)
	dir := filepath.Join(s.cfg.DataDir, "scanner", "audio")
	var calls []DigiCall
	var msgs []DigiMsg
	var mode, voice, tool, note string
	var err error
	switch j.family {
	case "afsk1200":
		msgs, tool, err = decodeAX25(ctx, disc, j.freq, dir, j.id)
		if err == nil && len(msgs) == 0 {
			msgs, tool, err = decodeMultimon(ctx, disc, j.freq, []string{"AFSK1200"})
		}
	case "pocsag", "flex":
		msgs, tool, err = decodeMultimon(ctx, disc, j.freq, []string{"POCSAG512", "POCSAG1200", "POCSAG2400", "FLEX"})
	case "eas":
		msgs, tool, err = decodeMultimon(ctx, disc, j.freq, []string{"EAS"})
	case "cw":
		msgs, tool, err = decodeMultimon(ctx, disc, j.freq, []string{"MORSE_CW"})
	case "dtmf":
		return // decoded in Go already
	default: // digital voice families and unknown data
		calls, mode, voice, tool, err = decodeVoiceDigital(ctx, disc, j.freq, dir, j.id, dsdHint(j.family, j.rate))
		if voice != "" {
			voice = filepath.Base(voice)
		}
		if err == nil && len(calls) == 0 && j.family == "data" {
			msgs, tool, err = decodeMultimon(ctx, disc, j.freq, []string{"POCSAG512", "POCSAG1200", "POCSAG2400", "FLEX", "AFSK1200"})
		}
	}
	h.mu.Lock()
	if tool != "" {
		h.last[strings.Fields(tool)[0]] = tool
	}
	h.mu.Unlock()
	switch {
	case err != nil:
		note = err.Error()
	case len(calls) == 0 && len(msgs) == 0:
		note = "decoder found no frame sync"
	}
	hit, ok := s.hits.update(j.id, func(x *Hit) {
		if x.Digital == nil {
			x.Digital = &Digital{}
		}
		d := x.Digital
		d.Decoder, d.DecodeNote = tool, note
		if len(calls) > 0 {
			d.Calls = calls
			fam, label := familyOfMode(mode)
			if fam != "" {
				d.Family, d.Label, d.Confidence = fam, label, 0.99
			}
			for _, c := range calls {
				d.Encrypted = d.Encrypted || c.Enc
			}
		}
		if len(msgs) > 0 {
			d.Msgs = append(d.Msgs, msgs...)
			d.Confidence = 0.99
			if fam := familyOfMsg(msgs[0].Kind); fam != "" && fam != d.Family {
				d.Family, d.Label = fam, labelOfMsg(msgs[0].Kind)
			}
		}
		d.VoiceAudio = voice
		if t := digitalText(d); t != "" {
			x.Transcript, x.TxStatus = t, "decoded"
		}
	})
	if ok {
		s.publish("scanner/hit", false, hit)
		s.log.Info("digital decode", "id", j.id, "family", hit.Digital.Family, "calls", len(calls), "msgs", len(msgs), "note", note)
	}
}

func familyOfMode(mode string) (string, string) {
	m := strings.ToUpper(mode)
	switch {
	case strings.HasPrefix(m, "DMR"):
		return "dmr", "DMR"
	case strings.HasPrefix(m, "P25P2"), strings.Contains(m, "PHASE 2"):
		return "p25", "P25 Phase 2"
	case strings.HasPrefix(m, "P25"):
		return "p25", "P25 Phase 1"
	case strings.HasPrefix(m, "NXDN48"):
		return "nxdn", "NXDN48"
	case strings.HasPrefix(m, "NXDN"):
		return "nxdn", "NXDN96"
	case strings.HasPrefix(m, "DPMR"):
		return "dpmr", "dPMR"
	case strings.HasPrefix(m, "YSF"):
		return "ysf", "Yaesu System Fusion"
	case strings.HasPrefix(m, "DSTAR"), strings.HasPrefix(m, "D-STAR"):
		return "dstar", "D-STAR"
	case strings.HasPrefix(m, "M17"):
		return "m17", "M17"
	case m != "":
		return "data", mode
	}
	return "", ""
}

func familyOfMsg(kind string) string {
	switch {
	case strings.HasPrefix(kind, "pocsag"):
		return "pocsag"
	case kind == "flex":
		return "flex"
	case kind == "ax25", kind == "aprs":
		return "afsk1200"
	case kind == "eas":
		return "eas"
	case kind == "cw":
		return "cw"
	case kind == "dtmf":
		return "dtmf"
	}
	return ""
}

func labelOfMsg(kind string) string {
	switch {
	case strings.HasPrefix(kind, "pocsag"):
		return strings.ToUpper(kind[:6]) + " " + kind[6:]
	case kind == "flex":
		return "FLEX"
	case kind == "aprs":
		return "APRS"
	case kind == "ax25":
		return "AX.25 packet"
	case kind == "eas":
		return "NOAA SAME / EAS"
	case kind == "cw":
		return "CW"
	}
	return kind
}

// digitalText is the searchable line a decoded hit carries as its
// "transcript": what was said in the clear, or what the metadata says.
func digitalText(d *Digital) string {
	var parts []string
	for _, c := range d.Calls {
		p := c.Mode
		if c.TG != "" {
			p += " TG " + c.TG
		}
		if c.Src != "" {
			p += " from " + c.Src
		}
		if c.Enc {
			p += " (encrypted"
			if c.AlgName != "" {
				p += ": " + c.AlgName
			} else if c.AlgID != "" {
				p += ": ALG " + c.AlgID
			}
			p += ")"
		}
		if c.Text != "" {
			p += ": " + c.Text
		}
		parts = append(parts, p)
	}
	for _, m := range d.Msgs {
		p := strings.ToUpper(m.Kind)
		if m.Addr != "" {
			p += " " + m.Addr
		}
		switch {
		case m.Text != "":
			p += ": " + m.Text
		case m.Held:
			p += fmt.Sprintf(" (%d characters, content not kept)", m.Len)
		}
		parts = append(parts, p)
	}
	if len(parts) > 12 {
		parts = append(parts[:12], fmt.Sprintf("… %d more", len(parts)-12))
	}
	return strings.Join(parts, "; ")
}

// ---------------------------------------------------------------- HTTP

// digitalHit is the compact record /api/scanner/digital serves (and the
// Ham Map plots: lat/lon is where this station heard it).
type digitalHit struct {
	ID       string   `json:"id"`
	Start    string   `json:"start"`
	Duration float64  `json:"duration_s"`
	FreqHz   int64    `json:"freq_hz"`
	Name     string   `json:"name"`
	Category string   `json:"category"`
	Device   string   `json:"device"`
	Source   string   `json:"source"`
	SNRdB    float64  `json:"peak_snr_db"`
	Lat      float64  `json:"lat"`
	Lon      float64  `json:"lon"`
	Audio    string   `json:"audio,omitempty"`
	Digital  *Digital `json:"digital"`
	// the database entry it matched (a repeater's own location, callsign)
	MatchCall string  `json:"match_callsign,omitempty"`
	MatchLat  float64 `json:"match_lat,omitempty"`
	MatchLon  float64 `json:"match_lon,omitempty"`
}

// digitalChannel aggregates one frequency's digital traffic.
type digitalChannel struct {
	FreqHz     int64    `json:"freq_hz"`
	LastID     string   `json:"last_id"` // newest hit, for /api/scanner/hits detail
	Name       string   `json:"name"`
	Category   string   `json:"category"`
	Family     string   `json:"family"`
	Label      string   `json:"label"`
	Confidence float64  `json:"confidence"`
	Hits       int      `json:"hits"`
	First      string   `json:"first"`
	Last       string   `json:"last"`
	Encrypted  int      `json:"encrypted_hits"`
	Clear      int      `json:"clear_hits"`
	Talkgroups []string `json:"talkgroups,omitempty"`
	Sources    []string `json:"sources,omitempty"` // radio ids / callsigns
	ColorCodes []int    `json:"color_codes,omitempty"`
	NACs       []string `json:"nacs,omitempty"`
	RANs       []int    `json:"rans,omitempty"`
	Algs       []string `json:"algs,omitempty"`
	MatchCall  string   `json:"match_callsign,omitempty"`
	MatchLat   float64  `json:"match_lat,omitempty"`
	MatchLon   float64  `json:"match_lon,omitempty"`
	HeardLat   float64  `json:"heard_lat"` // station position at the last hit
	HeardLon   float64  `json:"heard_lon"`
	BestSNR    float64  `json:"best_snr_db"`
}

func toDigitalHit(h Hit) digitalHit {
	d := digitalHit{ID: h.ID, Start: h.Start.UTC().Format(time.RFC3339), Duration: h.DurationS, FreqHz: h.FreqHz, Name: h.Name,
		Category: h.Category, Device: h.Device, Source: h.Source, SNRdB: h.PeakSNRdB, Lat: h.Lat, Lon: h.Lon, Audio: h.Audio, Digital: h.Digital}
	if h.Match != nil {
		d.MatchCall = h.Match.Callsign
		if h.Match.HasLoc {
			d.MatchLat, d.MatchLon = h.Match.Lat, h.Match.Lon
		}
	}
	return d
}

func addUniq[T comparable](xs []T, v T, cap int) []T {
	for _, x := range xs {
		if x == v {
			return xs
		}
	}
	if len(xs) >= cap {
		return xs
	}
	return append(xs, v)
}

func (s *service) registerDigital(mux *http.ServeMux) {
	s.registerWatch(mux) // GET /api/scanner/channelizer (chanwatch.go)
	// GET /api/scanner/digital?limit=&since=&family=&encrypted=1|0
	mux.HandleFunc("GET /api/scanner/digital", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		limit, _ := strconv.Atoi(q.Get("limit"))
		if limit <= 0 || limit > 1000 {
			limit = 200
		}
		var since time.Time
		if v := q.Get("since"); v != "" {
			since, _ = time.Parse(time.RFC3339, v)
		}
		fam, enc := q.Get("family"), q.Get("encrypted")
		out := []digitalHit{}
		for _, h := range s.hits.list(1000, since) {
			if h.Digital == nil || (fam != "" && h.Digital.Family != fam) ||
				(enc == "1" && !h.Digital.Encrypted) || (enc == "0" && h.Digital.Encrypted) {
				continue
			}
			out = append(out, toDigitalHit(h))
			if len(out) >= limit {
				break
			}
		}
		writeJSON(w, out)
	})
	// GET /api/scanner/digital/channels: one row per frequency.
	mux.HandleFunc("GET /api/scanner/digital/channels", func(w http.ResponseWriter, _ *http.Request) {
		by := map[int64]*digitalChannel{}
		for _, h := range s.hits.list(1000, time.Time{}) { // newest first
			d := h.Digital
			if d == nil {
				continue
			}
			c := by[h.FreqHz]
			if c == nil {
				c = &digitalChannel{FreqHz: h.FreqHz, LastID: h.ID, Name: h.Name, Category: h.Category, Family: d.Family, Label: d.Label,
					Confidence: d.Confidence, Last: h.Start.UTC().Format(time.RFC3339), HeardLat: h.Lat, HeardLon: h.Lon}
				if h.Match != nil {
					c.MatchCall = h.Match.Callsign
					if h.Match.HasLoc {
						c.MatchLat, c.MatchLon = h.Match.Lat, h.Match.Lon
					}
				}
				by[h.FreqHz] = c
			}
			if d.Confidence > c.Confidence { // a decoder-confirmed hit names the channel
				c.Family, c.Label, c.Confidence = d.Family, d.Label, d.Confidence
			}
			c.Hits++
			c.First = h.Start.UTC().Format(time.RFC3339)
			c.BestSNR = math.Max(c.BestSNR, h.PeakSNRdB)
			if d.Encrypted {
				c.Encrypted++
			} else {
				c.Clear++
			}
			for _, k := range d.Calls {
				if k.TG != "" {
					c.Talkgroups = addUniq(c.Talkgroups, k.TG, 50)
				}
				if k.Src != "" {
					c.Sources = addUniq(c.Sources, k.Src, 50)
				}
				if k.CC != nil {
					c.ColorCodes = addUniq(c.ColorCodes, *k.CC, 16)
				}
				if k.NAC != "" {
					c.NACs = addUniq(c.NACs, k.NAC, 16)
				}
				if k.RAN != nil {
					c.RANs = addUniq(c.RANs, *k.RAN, 64)
				}
				if k.Enc && (k.AlgName != "" || k.AlgID != "") {
					a := k.AlgName
					if a == "" {
						a = "ALG " + k.AlgID
					}
					c.Algs = addUniq(c.Algs, a, 8)
				}
			}
			for _, m := range d.Msgs {
				if m.Kind == "aprs" || m.Kind == "ax25" {
					if src, _, ok := strings.Cut(m.Addr, ">"); ok {
						c.Sources = addUniq(c.Sources, src, 50)
					}
				}
			}
		}
		out := make([]*digitalChannel, 0, len(by))
		for _, c := range by {
			out = append(out, c)
		}
		sort.Slice(out, func(i, j int) bool { return out[i].Last > out[j].Last })
		writeJSON(w, out)
	})
	mux.HandleFunc("GET /api/scanner/digital/status", func(w http.ResponseWriter, _ *http.Request) {
		digi.mu.Lock()
		defer digi.mu.Unlock()
		tools := map[string]string{}
		for k, v := range digi.last {
			tools[k] = v
		}
		for _, b := range []string{"dsd-fme", "multimon-ng", "atest"} {
			if _, ok := tools[b]; !ok {
				if p, err := exec.LookPath(b); err == nil {
					tools[b] = p
				} else {
					tools[b] = "not installed"
				}
			}
		}
		queued := 0
		if digi.ch != nil {
			queued = len(digi.ch)
		}
		writeJSON(w, map[string]any{"tools": tools, "queued": queued, "decoded": digi.done, "busy": digi.busy,
			"ambe2_audio": os.Getenv("DIGITAL_AMBE2_AUDIO") == "1"})
	})
}
