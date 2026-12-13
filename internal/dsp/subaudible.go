package dsp

// Whole-clip sub-audible analysis: CTCSS, DCS and how the transmission
// ended, worked out after a clip is saved instead of in the live loop.
//
// The live detector (vad.go SubTone, and the DCS slicer in dcs.go) has to
// decide from one second at a time, so a weak key-up (≈6 dB of quieting,
// three seconds) can carry a perfectly good 123.0 Hz tone and still never
// give it five agreeing votes. Here the whole clip is one coherent look:
//
//   - the audio is low-passed below ~300 Hz and brought down to 1 kHz;
//   - CTCSS: a Hann-windowed, zero-padded FFT of the whole clip (a 3 s
//     clip resolves 0.33 Hz, a 20 s one 0.05 Hz), the peak inside each of
//     the 50 EIA/TIA-603 tones' windows (±1 Hz, or less where two tones are
//     closer, 150.0/151.4), its frequency to a few hundredths of a hertz by
//     parabolic interpolation, its SNR against the local noise floor (the
//     median ±15 Hz around it), and a threshold set by how many places a
//     noise peak could have turned up (false alarm ≈ 1 in 1000). A listed
//     tone (a repeater's PL) is tested on its own with a lower threshold,
//     since one hypothesis can't be "lucky" fifty ways;
//   - DCS: the bit stream at 134.4 bit/s, cut into 1.2 s pieces; in each,
//     the bit timing and rate (±0.6%) that fold the soft bits most
//     coherently onto a 23-bit period, then the folded word checked against
//     the 104 codes in every rotation and both polarities. Folding averages
//     seven repetitions, so a code is read where single words are too noisy;
//   - the tail: with the tone's exact frequency known, its phase is
//     followed in 10 ms steps. A 120°/180°/240° jump that holds to the end
//     is a reverse burst; a 134.4 Hz square wave after the DCS code is the
//     DCS turn-off code; a 55 Hz tone at the end is the tail tone cheap
//     radios send instead; a tone that stops well before the carrier is
//     "tone first", and one that's still there when the carrier goes is
//     just the carrier dropping.

import (
	"math"
	"math/cmplx"
	"sort"
)

// SubRate is the rate the sub-audible analysis runs at.
const SubRate = 1000.0

// ToSubAudible low-passes audio x (rate fs, a multiple of 4 kHz) to below
// 300 Hz and returns it at 1 kHz. Two stages: to 4 kHz (flat to 600 Hz),
// then to 1 kHz with a sharp 330 Hz low-pass, so speech at 740 Hz and up,
// which would alias onto the tones, is 70 dB down.
func ToSubAudible(x []float32, fs float64) []float32 {
	m := int(math.Round(fs / 4000))
	y := x
	if m > 1 {
		y = NewRealDecimator(m, 1500, fs, 12*m+1).Process(x, nil)
	}
	return NewRealDecimator(4, 330, 4000, 121).Process(y, nil)
}

// SubOpts describe where the audio came from.
type SubOpts struct {
	Scale      float64                 // audio value of a 5 kHz deviation (1 for the discriminator, 0.6 for stored clips)
	Resp       func(f float64) float64 // magnitude response the audio already went through (nil = flat)
	On         []bool                  // carrier present, per 20 ms block (nil = throughout)
	ListedHz   float64                 // a listed CTCSS tone to test on its own
	ListedDCS  string                  // a listed DCS code, "D023" or "D023N"
	CarrierEnd bool                    // the audio runs past the end of the carrier (the tail was kept)
}

// ToneDetect is a CTCSS result.
type ToneDetect struct {
	Hz          float64 `json:"hz"`           // standard tone (0 for a non-standard one)
	MeasuredHz  float64 `json:"measured_hz"`  // where the peak actually is
	ErrHz       float64 `json:"err_hz"`       // measured − standard
	SNRdB       float64 `json:"snr_db"`       // over the local noise floor, per resolution bin
	ThresholdDB float64 `json:"threshold_db"` // what it had to beat
	Conf        float64 `json:"conf"`         // 0–1
	LevelDB     float64 `json:"level_db"`     // tone amplitude re 5 kHz deviation
	DevHz       float64 `json:"dev_hz"`       // the tone's deviation, Hz (as transmitted, our filters undone)
	NonStandard bool    `json:"nonstandard,omitempty"`
	ByListed    bool    `json:"by_listed,omitempty"` // found by testing the listed tone (lower threshold)
	Note        string  `json:"note,omitempty"`
}

// DCSDetect is a DCS result.
type DCSDetect struct {
	Code       string   `json:"code"`           // "D654N"
	Also       []string `json:"also,omitempty"` // other codes the same bit pattern reads as
	Segments   int      `json:"segments"`       // 1.2 s pieces that read this code
	Of         int      `json:"of"`             // pieces looked at
	Coherence  float64  `json:"coherence"`      // how much of the bit energy folds onto the 23-bit period (0–1)
	Conf       float64  `json:"conf"`
	BaudErrPct float64  `json:"baud_err_pct"` // bit rate off 134.4, percent
}

// SubResult is the whole sub-audible picture of one clip.
type SubResult struct {
	Seconds   float64     `json:"seconds"` // audio analysed (carrier on)
	CTCSS     *ToneDetect `json:"ctcss,omitempty"`
	DCS       *DCSDetect  `json:"dcs,omitempty"`
	Listed    *ToneDetect `json:"listed,omitempty"` // the listed tone's own measurement, found or not
	Tail      string      `json:"tail,omitempty"`   // how the transmission ended
	TailMs    float64     `json:"tail_ms,omitempty"`
	ToneOnS   float64     `json:"tone_on_s,omitempty"`
	Hum       bool        `json:"hum,omitempty"`
	DCSComb   bool        `json:"dcs_comb,omitempty"` // a DCS code's line comb, the code itself not read
	CombLines int         `json:"comb_lines,omitempty"`
	Spec      []float32   `json:"spec,omitempty"` // dB re 5 kHz deviation², 0–300 Hz
	SpecStep  float64     `json:"spec_step_hz,omitempty"`
	FloorDB   float64     `json:"floor_db,omitempty"`
	Note      string      `json:"note,omitempty"`
}

// toneTol is how far from tone i a peak may sit and still be it: 1 Hz, or
// 45% of the way to the nearest other standard tone.
func toneTol(i int) float64 {
	gap := math.Inf(1)
	if i > 0 {
		gap = CTCSSTones[i] - CTCSSTones[i-1]
	}
	if i+1 < len(CTCSSTones) {
		gap = math.Min(gap, CTCSSTones[i+1]-CTCSSTones[i])
	}
	return math.Min(0.6, 0.45*gap) // radios hold their tone to a few tenths of a hertz
}

// AnalyseSubAudible runs the whole-clip analysis on audio x at fs.
func AnalyseSubAudible(x []float32, fs float64, o SubOpts) SubResult {
	var res SubResult
	if o.Scale == 0 {
		o.Scale = 1
	}
	s := ToSubAudible(x, fs)
	if len(s) > 60*int(SubRate) {
		s = s[:60*int(SubRate)]
	}
	on := make([]bool, len(s))
	blk := int(SubRate / 50)
	nOn := 0
	for i := range s {
		v := true
		if o.On != nil {
			b := i / blk
			v = b < len(o.On) && o.On[b]
		}
		if i < 40 { // decimator start-up
			v = false
		}
		on[i] = v
		if v {
			nOn++
		}
	}
	res.Seconds = math.Round(float64(nOn)/SubRate*10) / 10
	if nOn < int(0.4*SubRate) {
		res.Note = "too short for a sub-audible look"
		return res
	}
	inv := 1 / o.Scale
	var mean float64
	for i, v := range s {
		if on[i] {
			mean += float64(v)
		}
	}
	mean /= float64(nOn)
	z := make([]float64, len(s))
	for i, v := range s {
		if on[i] {
			z[i] = (float64(v) - mean) * inv
		}
	}
	resp := o.Resp
	if resp == nil {
		resp = func(float64) float64 { return 1 }
	}

	// DCS first: its 23-bit period puts a comb of lines 5.84 Hz apart
	// across the band, and one of them can sit on a CTCSS tone.
	res.DCS = detectDCS(z, on, o.ListedDCS)

	sp := newSubSpec(z, on, resp)
	res.Spec, res.SpecStep, res.FloorDB = sp.display(300, 0.5)
	T := float64(nOn) / SubRate
	thr := math.Max(11, 10*math.Log10(math.Log(80*T*1000))+1.5)
	thrL := math.Max(8.5, 10*math.Log10(math.Log(math.Max(2, 2*T)*1000))+1.0)

	// hum: 60 and 120 Hz lines say a 180 Hz one (179.9's neighbour) is mains
	h60, h120 := sp.lineSNR(60, 0.4), sp.lineSNR(120, 0.4)
	res.Hum = h60 >= 12 || h120 >= 12
	// a DCS code repeats every 23 bits (171 ms), so it shows as a comb of
	// lines 5.84 Hz apart; where the code itself can't be read (stored
	// clips have the low end filtered away) the comb still says DCS, and
	// no line of it may be taken for a CTCSS tone
	_, combN, combSNR := sp.dcsComb()
	combish := combN >= 8 || (res.DCS != nil && res.DCS.Conf >= 0.5)

	var best *ToneDetect
	for i, t := range CTCSSTones {
		d := sp.tone(t, toneTol(i), T)
		if d == nil {
			continue
		}
		d.ThresholdDB = round1(thr)
		if best == nil || d.SNRdB > best.SNRdB {
			best = d
		}
	}
	if o.ListedHz > 0 {
		li := nearestTone(o.ListedHz)
		if d := sp.tone(CTCSSTones[li], toneTol(li), T); d != nil {
			d.ThresholdDB = round1(thrL)
			d.ByListed = true
			res.Listed = d
		} else {
			res.Listed = &ToneDetect{Hz: CTCSSTones[li], ThresholdDB: round1(thrL), Note: "peak at the edge of its window: something else nearby"}
		}
	}
	pick := func(d *ToneDetect, th float64) bool { return d != nil && d.MeasuredHz > 0 && d.SNRdB >= th }
	var tone *ToneDetect
	switch {
	case pick(best, thr):
		tone = best
	case res.Listed != nil && pick(res.Listed, thrL) && (best == nil || best.Hz == res.Listed.Hz || best.SNRdB < res.Listed.SNRdB+3):
		tone = res.Listed
	}
	// with a DCS comb on the carrier, a "tone" is only believed when it
	// towers over the comb's lines (a CTCSS radio's spurs can make a few);
	// a CTCSS tone also carries real deviation (150–750 Hz), not a few hertz
	if tone != nil && combish && tone.SNRdB < combSNR+12 {
		tone.Note = "a line among a DCS code's comb, not a tone"
		tone = nil
	}
	if tone != nil && tone.DevHz < 40 {
		tone = nil
	}
	if combish && tone == nil && res.DCS == nil {
		res.DCSComb, res.CombLines = true, combN
	}
	if tone != nil && math.Abs(tone.Hz-179.9) < 0.01 && res.Hum && math.Abs(tone.MeasuredHz-180) <= math.Abs(tone.MeasuredHz-179.9)+0.02 {
		tone.Note = "a 180 Hz line alongside 60/120 Hz hum: mains hum, not a tone"
		tone = nil
	}
	if tone != nil && res.DCS != nil && res.DCS.Conf >= 0.5 {
		// a line of the DCS code's comb (5.84 Hz apart) or its turn-off
		// square wave; radios don't send both
		tone.Note = "a line of the DCS code, not a tone"
		tone = nil
	}
	if tone == nil {
		// a strong line off the standard tones (a non-standard tone, or a
		// radio with a tone set by hand)
		if f, snr := sp.peakOff(60, 260, T); snr >= thr+3 && !combish && !nearHum(f, res.Hum) {
			if a := sp.amplitude(f); a*5000 >= 40 {
				tone = &ToneDetect{MeasuredHz: round2(f), SNRdB: round1(snr), ThresholdDB: round1(thr + 3), NonStandard: true,
					LevelDB: round1(20 * math.Log10(a+1e-12)), DevHz: math.Round(a * 5000)}
			}
		}
	}
	if tone != nil {
		th := thr
		if tone.ByListed && tone.SNRdB < thr {
			th = thrL
		}
		tol := 1.0
		if !tone.NonStandard {
			tol = toneTol(nearestTone(tone.Hz))
		}
		c := math.Max(0, math.Min(1, 0.5+(tone.SNRdB-th)/16))
		ff := 1 - 0.5*math.Pow(math.Min(1, math.Abs(tone.ErrHz)/tol), 2)
		if tone.NonStandard {
			ff = 0.8
		}
		tone.Conf = math.Round(math.Min(0.99, c*ff)*100) / 100
		res.CTCSS = tone
		res.Tail, res.TailMs, res.ToneOnS = toneTail(z, on, tone.MeasuredHz, o.CarrierEnd)
	} else if res.DCS != nil {
		res.Tail, res.TailMs = dcsTail(z, on, o.CarrierEnd)
	} else if o.CarrierEnd {
		if ok, ms := endTone(z, on, 55, 3); ok {
			res.Tail, res.TailMs = "55 Hz tail tone (squelch tail elimination)", ms
		}
	}
	return res
}

func round1(v float64) float64 { return math.Round(v*10)/10 + 0 } // + 0: no "-0"
func round2(v float64) float64 { return math.Round(v*100)/100 + 0 }

func nearestTone(hz float64) int {
	b := 0
	for i, t := range CTCSSTones {
		if math.Abs(t-hz) < math.Abs(CTCSSTones[b]-hz) {
			b = i
		}
	}
	return b
}

func nearHum(f float64, hum bool) bool {
	n := math.Round(f / 60)
	return hum && n >= 1 && math.Abs(f-60*n) < 0.5
}

// subSpec is the whole clip's spectrum at 1 kHz, in amplitude² re 5 kHz
// deviation with the earlier filters undone.
type subSpec struct {
	z    []float64
	w    []float64 // window × gate
	wsum float64
	pa   []float64
	bin  float64
	resp func(float64) float64
}

func newSubSpec(z []float64, on []bool, resp func(float64) float64) *subSpec {
	n := len(z)
	nfft := 1
	for nfft < 4*n {
		nfft <<= 1
	}
	if nfft > 1<<18 {
		nfft = 1 << 18
	}
	sp := &subSpec{z: z, w: make([]float64, n), bin: SubRate / float64(nfft), resp: resp}
	buf := make([]complex128, nfft)
	for i := range z {
		if !on[i] {
			continue
		}
		w := 0.5 - 0.5*math.Cos(2*math.Pi*float64(i)/float64(n-1))
		sp.w[i] = w
		sp.wsum += w
		buf[i] = complex(z[i]*w, 0)
	}
	NewFFT(nfft).Transform(buf)
	sp.pa = make([]float64, nfft/2)
	for k := range sp.pa {
		a := 2 * cmplx.Abs(buf[k]) / sp.wsum
		r := resp(float64(k) * sp.bin)
		if r < 1e-4 {
			r = 1e-4
		}
		a /= r
		sp.pa[k] = a * a
	}
	return sp
}

func (sp *subSpec) k(f float64) int { return int(math.Round(f / sp.bin)) }

// floor is the mean noise amplitude² per bin around f: the median over
// ±15 Hz, leaving out ±excl around f, over ln 2 (the median of an
// exponential is ln 2 of its mean).
func (sp *subSpec) floor(f, excl float64) float64 {
	a, b := sp.k(f-15), sp.k(f+15)
	var v []float64
	step := max(1, int(0.05/sp.bin)) // zero-padded bins are correlated anyway
	for k := max(1, a); k <= b && k < len(sp.pa); k += step {
		if math.Abs(float64(k)*sp.bin-f) >= excl {
			v = append(v, sp.pa[k])
		}
	}
	if len(v) == 0 {
		return 1e-20
	}
	sort.Float64s(v)
	return v[len(v)/2] / math.Ln2
}

// peakIn is the interpolated peak in [lo, hi] Hz: frequency, amplitude²,
// and whether it is inside (not on an edge, i.e. not the skirt of a line
// outside the window).
func (sp *subSpec) peakIn(lo, hi float64) (f, p float64, inside bool) {
	a, b := max(1, sp.k(lo)), min(len(sp.pa)-2, sp.k(hi))
	if b <= a {
		return 0, 0, false
	}
	km := a
	for k := a; k <= b; k++ {
		if sp.pa[k] > sp.pa[km] {
			km = k
		}
	}
	y0, y1, y2 := DB(sp.pa[km-1]), DB(sp.pa[km]), DB(sp.pa[km+1])
	d := 0.0
	if den := y0 - 2*y1 + y2; den < 0 {
		d = 0.5 * (y0 - y2) / den
	}
	return (float64(km) + d) * sp.bin, sp.pa[km], km > a && km < b
}

// amplitude measures the tone at f directly (a DFT at exactly f), filters
// undone; 1.0 = 5 kHz deviation.
func (sp *subSpec) amplitude(f float64) float64 {
	var acc complex128
	rot := cmplx.Exp(complex(0, -2*math.Pi*f/SubRate))
	ph := complex(1, 0)
	for i, v := range sp.z {
		if sp.w[i] != 0 {
			acc += complex(v*sp.w[i], 0) * ph
		}
		ph *= rot
		if i&1023 == 0 { // keep the phasor on the unit circle
			ph /= complex(cmplx.Abs(ph), 0)
		}
	}
	r := math.Max(1e-4, sp.resp(f))
	return 2 * cmplx.Abs(acc) / sp.wsum / r
}

func (sp *subSpec) tone(t, tol, T float64) *ToneDetect {
	f, p, inside := sp.peakIn(t-tol, t+tol)
	if !inside {
		return nil
	}
	fl := sp.floor(t, math.Max(1.5, 4/T))
	a := sp.amplitude(f)
	return &ToneDetect{Hz: t, MeasuredHz: round2(f), ErrHz: round2(f - t), SNRdB: round1(DB(p) - DB(fl)),
		LevelDB: round1(20 * math.Log10(a+1e-12)), DevHz: math.Round(a * 5000)}
}

// dcsComb finds the spacing (134.4/23 Hz, ±0.5% for the radio's clock)
// whose multiples between 40 and 270 Hz carry the most power, and how
// many of those lines stand 10 dB over the floor.
func (sp *subSpec) dcsComb() (float64, int, float64) {
	base := dcsBaud / 23
	best, bestS := base, -1.0
	for d := -0.005; d <= 0.005; d += 0.0005 {
		sc := base * (1 + d)
		var sum float64
		for n := math.Ceil(40 / sc); n*sc <= 270; n++ {
			if k := sp.k(n * sc); k < len(sp.pa) {
				sum += sp.pa[k]
			}
		}
		if sum > bestS {
			best, bestS = sc, sum
		}
	}
	cnt := 0
	var snrs []float64
	for n := math.Ceil(40 / best); n*best <= 270; n++ {
		v := sp.lineSNR(n*best, 0.25)
		snrs = append(snrs, v)
		if v >= 10 {
			cnt++
		}
	}
	sort.Sort(sort.Reverse(sort.Float64Slice(snrs)))
	sixth := 0.0
	if len(snrs) >= 6 {
		sixth = snrs[5]
	}
	return best, cnt, sixth
}

func (sp *subSpec) lineSNR(f, tol float64) float64 {
	_, p, inside := sp.peakIn(f-tol, f+tol)
	if !inside {
		return 0
	}
	return DB(p) - DB(sp.floor(f, 1.5))
}

// peakOff is the strongest line in [lo, hi] outside every standard tone's
// window, and its SNR.
func (sp *subSpec) peakOff(lo, hi, T float64) (float64, float64) {
	bestF, bestP := 0.0, 0.0
	for k := max(1, sp.k(lo)); k <= sp.k(hi) && k+1 < len(sp.pa); k++ {
		f := float64(k) * sp.bin
		i := nearestTone(f)
		if math.Abs(f-CTCSSTones[i]) <= toneTol(i)+0.5 {
			continue
		}
		if sp.pa[k] > bestP && sp.pa[k] >= sp.pa[k-1] && sp.pa[k] >= sp.pa[k+1] {
			bestF, bestP = f, sp.pa[k]
		}
	}
	if bestF == 0 {
		return 0, 0
	}
	f, p, _ := sp.peakIn(bestF-0.5, bestF+0.5)
	return f, DB(p) - DB(sp.floor(f, math.Max(1.5, 4/T)))
}

// display is the spectrum 0..top Hz in steps (max of the bins in each), dB.
func (sp *subSpec) display(top, step float64) ([]float32, float64, float64) {
	n := int(top / step)
	out := make([]float32, n)
	var all []float64
	for i := 0; i < n; i++ {
		m := 0.0
		for k := sp.k(float64(i) * step); k < sp.k(float64(i+1)*step) && k < len(sp.pa); k++ {
			m = math.Max(m, sp.pa[k])
		}
		out[i] = float32(math.Round(DB(m)*10) / 10)
		if f := float64(i) * step; f >= 60 && f <= 260 {
			all = append(all, m)
		}
	}
	fl := 0.0
	if len(all) > 0 {
		sort.Float64s(all)
		fl = round1(DB(all[len(all)/2]))
	}
	return out, step, fl
}

// ---------------------------------------------------------------- DCS

// dcsFoldTable holds each code's word in the 0xC75 generator form, in
// both bit orders. (dcsLookup also has the 0xAE3 form, which with
// rotations allowed makes false aliases: D654 would read as D465 and
// D703.) In this form the only pattern shared between standard codes is
// the polarity one: D023N is D047I on the air, D654N is D743I.
var dcsFoldTable = func() map[uint32]int {
	m := map[uint32]int{}
	for _, c := range DCSCodes {
		w := DCSCodeword(c)
		m[w] = c
		m[rev23(w)] = c
	}
	return m
}()

func rot23(w uint32, r int) uint32 {
	r %= 23
	return ((w >> r) | (w << (23 - r))) & 0x7FFFFF
}

type dcsKey struct {
	code int
	inv  bool
}

// detectDCS reads a DCS code from the 1 kHz sub-audible stream z.
func detectDCS(z []float64, on []bool, listed string) *DCSDetect {
	// take out what's below ~2 Hz (carrier drift) with a 500 ms moving
	// average: the code's own lowest line is 5.84 Hz
	n := len(z)
	hp := make([]float64, n)
	const half = 250
	var cs = make([]float64, n+1)
	var cn = make([]float64, n+1)
	for i, v := range z {
		cs[i+1] = cs[i] + v
		cn[i+1] = cn[i]
		if on[i] {
			cn[i+1]++
		}
	}
	for i := range z {
		if !on[i] {
			continue
		}
		a, b := max(0, i-half), min(n, i+half+1)
		if c := cn[b] - cn[a]; c > 0 {
			hp[i] = z[i] - (cs[b]-cs[a])/c
		}
	}
	// cumulative sum for fractional integrate-and-dump
	cum := make([]float64, n+1)
	for i, v := range hp {
		cum[i+1] = cum[i] + v
	}
	at := func(t float64) float64 {
		if t <= 0 {
			return 0
		}
		if t >= float64(n) {
			return cum[n]
		}
		i := int(t)
		fr := t - float64(i)
		return cum[i] + fr*(cum[i+1]-cum[i])
	}
	tab := dcsFoldTable
	const seg, hop = 1200, 600
	counts := map[dcsKey]int{}
	cohSum := map[dcsKey]float64{}
	baudSum := map[dcsKey]float64{}
	segs := 0
	for s0 := 0; s0+seg <= n; s0 += hop {
		c := cn[s0+seg] - cn[s0]
		if c < 0.9*seg {
			continue
		}
		segs++
		bestRho, bestF, bestR := 0.0, [23]float64{}, 0.0
		for kr := -3; kr <= 3; kr++ {
			rate := dcsBaud * (1 + 0.002*float64(kr))
			sps := SubRate / rate
			for q := 0; q < 8; q++ {
				t0 := float64(s0) + float64(q)*sps/8
				var F [23]float64
				var eb float64
				nb := 0
				for t := t0; t+sps <= float64(s0+seg); t += sps {
					b := at(t+sps) - at(t)
					F[nb%23] += b
					eb += b * b
					nb++
				}
				if nb < 46 || eb == 0 {
					continue
				}
				var ef float64
				for _, v := range F {
					ef += v * v
				}
				rho := ef / (eb * float64(nb) / 23)
				if rho > bestRho {
					bestRho, bestF, bestR = rho, F, rate
				}
			}
		}
		if bestRho < 0.35 {
			continue
		}
		var w uint32
		for j, v := range bestF {
			if v > 0 {
				w |= 1 << j
			}
		}
		seen := map[dcsKey]bool{}
		for r := 0; r < 23; r++ {
			x := rot23(w, r)
			if code, ok := tab[x]; ok {
				seen[dcsKey{code, false}] = true
			}
			if code, ok := tab[^x&0x7FFFFF]; ok {
				seen[dcsKey{code, true}] = true
			}
		}
		for k := range seen {
			counts[k]++
			cohSum[k] += bestRho
			baudSum[k] += bestR
		}
	}
	if segs == 0 || len(counts) == 0 {
		return nil
	}
	var ks []dcsKey
	for k := range counts {
		ks = append(ks, k)
	}
	lc, lpol := parseDCS(listed)
	sort.Slice(ks, func(i, j int) bool {
		if counts[ks[i]] != counts[ks[j]] {
			return counts[ks[i]] > counts[ks[j]]
		}
		li, lj := ks[i].code == lc && (lpol == 0 || (lpol == 2) == ks[i].inv), ks[j].code == lc && (lpol == 0 || (lpol == 2) == ks[j].inv)
		if li != lj {
			return li
		}
		if ks[i].inv != ks[j].inv {
			return !ks[i].inv // the same bit pattern: call it by its normal-polarity name
		}
		return ks[i].code < ks[j].code
	})
	top := ks[0]
	need := 3
	if lc != 0 && top.code == lc {
		need = 2
	}
	if counts[top] < need || float64(counts[top]) < 0.5*float64(segs) {
		return nil
	}
	d := &DCSDetect{Code: DCSResult{Code: top.code, Inverted: top.inv}.String(), Segments: counts[top], Of: segs}
	for _, k := range ks[1:] {
		if counts[k] == counts[top] {
			d.Also = append(d.Also, DCSResult{Code: k.code, Inverted: k.inv}.String())
		}
	}
	d.Coherence = round2(cohSum[top] / float64(counts[top]))
	d.BaudErrPct = round2((baudSum[top]/float64(counts[top])/dcsBaud - 1) * 100)
	frac := float64(counts[top]) / float64(segs)
	d.Conf = math.Round(math.Min(0.99, frac*math.Min(1, (d.Coherence-0.2)/0.5)+0.1*float64(min(counts[top], 5))/5)*100) / 100
	return d
}

// parseDCS reads "D023", "D023N", "023I": code, polarity (0 any, 1 N, 2 I).
func parseDCS(s string) (int, int) {
	if s == "" {
		return 0, 0
	}
	if s[0] == 'D' || s[0] == 'd' {
		s = s[1:]
	}
	pol := 0
	if n := len(s); n > 0 {
		switch s[n-1] {
		case 'N', 'n':
			pol, s = 1, s[:n-1]
		case 'I', 'i':
			pol, s = 2, s[:n-1]
		}
	}
	c := 0
	for _, r := range s {
		if r < '0' || r > '7' {
			return 0, 0
		}
		c = c*8 + int(r-'0')
	}
	return c, pol
}

// ---------------------------------------------------------------- the tail

// lastOn is the index after the last carrier-on sample.
func lastOn(on []bool) int {
	for i := len(on) - 1; i >= 0; i-- {
		if on[i] {
			return i + 1
		}
	}
	return 0
}

// toneTail follows the tone's phase in 10 ms steps (an 80 ms look) to
// see how the transmission ended. It returns the tail label, how long
// before the end of the carrier it began (ms) and how long the tone was up.
func toneTail(z []float64, on []bool, f float64, carrierEnd bool) (string, float64, float64) {
	const win, step = 80, 10
	end := lastOn(on)
	if end < 600 {
		return "", 0, 0
	}
	// the tone mixed to 0 Hz, and its running sum
	cm := make([]complex128, end+1)
	rot := cmplx.Exp(complex(0, -2*math.Pi*f/SubRate))
	ph := complex(1, 0)
	for i := 0; i < end; i++ {
		cm[i+1] = cm[i] + complex(z[i], 0)*ph
		ph *= rot
		if i&1023 == 0 {
			ph /= complex(cmplx.Abs(ph), 0)
		}
	}
	gaps := make([]int, end+1) // carrier-off samples so far
	for i := 0; i < end; i++ {
		gaps[i+1] = gaps[i]
		if !on[i] {
			gaps[i+1]++
		}
	}
	type fr struct {
		t   int
		p   complex128
		amp float64
	}
	var frames []fr
	for t := 0; t+win <= end; t += step {
		if gaps[t+win] == gaps[t] {
			acc := cm[t+win] - cm[t]
			frames = append(frames, fr{t: t, p: acc, amp: cmplx.Abs(acc)})
		}
	}
	if len(frames) < 20 {
		return "", 0, 0
	}
	amps := make([]float64, len(frames))
	for i, x := range frames {
		amps[i] = x.amp
	}
	ref := Median(amps)
	present := func(i int) bool { return frames[i].amp >= 0.4*ref }
	nOn := 0
	for i := range frames {
		if present(i) {
			nOn++
		}
	}
	toneS := round1(float64(nOn*step) / SubRate)
	last := -1
	for i := len(frames) - 1; i >= 0; i-- {
		if present(i) {
			last = i
			break
		}
	}
	if last < 15 {
		return "", 0, toneS
	}
	// steady phase: the circular mean of frames from 20% in to 600 ms
	// before the last one, with any leftover frequency error fitted out
	a := len(frames) / 5
	b := last - 60
	if b-a < 10 {
		a, b = 0, max(1, last-30)
	}
	var sx, sy, sxx, sxy, nn float64
	prev := 0.0
	have := false
	for i := a; i < b; i++ {
		if !present(i) {
			continue
		}
		ph := cmplx.Phase(frames[i].p)
		if have {
			for ph-prev > math.Pi {
				ph -= 2 * math.Pi
			}
			for ph-prev < -math.Pi {
				ph += 2 * math.Pi
			}
		}
		prev, have = ph, true
		x := float64(frames[i].t)
		sx += x
		sy += ph
		sxx += x * x
		sxy += x * ph
		nn++
	}
	if nn < 5 {
		return "", 0, toneS
	}
	slope := 0.0
	if den := nn*sxx - sx*sx; den != 0 {
		slope = (nn*sxy - sx*sy) / den
	}
	icpt := (sy - slope*sx) / nn
	dev := func(i int) float64 {
		d := cmplx.Phase(frames[i].p) - (icpt + slope*float64(frames[i].t))
		d = math.Mod(d, 2*math.Pi)
		if d > math.Pi {
			d -= 2 * math.Pi
		}
		if d < -math.Pi {
			d += 2 * math.Pi
		}
		return d * 180 / math.Pi
	}
	// look back from the last frame with the tone up for a run of frames
	// shifted ≥ 90° that goes right to the end of the tone
	run := 0
	var shifts []float64
	for i := last; i >= max(0, last-80); i-- {
		if !present(i) {
			break
		}
		d := dev(i)
		if math.Abs(d) >= 90 {
			run++
			shifts = append(shifts, d)
		} else {
			break
		}
	}
	endT := float64(frames[last].t + win)
	if run >= 6 && (last-run) > 30 {
		m := Median(shifts)
		ang := math.Abs(m)
		lab := "reverse burst 180°"
		switch {
		case ang < 150 && m > 0:
			lab = "reverse burst 120°"
		case ang < 150:
			lab = "reverse burst 240°"
		}
		ms := float64(end) - float64(frames[last-run+1].t+win/2)
		return lab, math.Round(ms), toneS
	}
	if !carrierEnd {
		return "", 0, toneS
	}
	if gap := float64(end) - endT; gap >= 150 {
		return "tone stopped first", math.Round(gap), toneS
	}
	return "carrier dropped with the tone on", 0, toneS
}

// endTone looks for a steady tone at f (±tol Hz) in the last 600 ms of
// the carrier, at least 100 ms of it holding most of the sub-audible
// power. It returns where it began, ms before the end.
func endTone(z []float64, on []bool, f, tol float64) (bool, float64) {
	end := lastOn(on)
	if end < 400 {
		return false, 0
	}
	const win, step = 60, 10
	run, first := 0, -1
	for t := max(0, end-600); t+win <= end; t += step {
		var tot float64
		for _, v := range z[t : t+win] {
			tot += v * v
		}
		tot /= win
		if tot == 0 {
			run = 0
			continue
		}
		best := 0.0
		for df := -tol; df <= tol; df += 1 {
			x := make([]float32, win)
			for i := range x {
				x[i] = float32(z[t+i])
			}
			best = math.Max(best, Goertzel(x, f+df, SubRate))
		}
		if 2*best/tot >= 0.5 { // a sine's power is A²/2; Goertzel reads A²/4
			if run == 0 {
				first = t
			}
			run++
		} else if run < 8 {
			run = 0
		}
	}
	if run >= 8 {
		return true, math.Round(float64(end - first))
	}
	return false, 0
}

// dcsTail: the DCS turn-off code is a 134.4 Hz square wave (alternating
// bits at 268.8 bit/s) for about 180 ms after the PTT is let go.
func dcsTail(z []float64, on []bool, carrierEnd bool) (string, float64) {
	if ok, ms := endTone(z, on, 134.4, 1.5); ok {
		return "DCS turn-off code", ms
	}
	if carrierEnd {
		return "carrier dropped", 0
	}
	return "", 0
}

// Response is the magnitude response of the filter at freq (fs the rate
// it runs at), for undoing it.
func (f *FIR) Response(freq, fs float64) float64 {
	var acc complex128
	w := -2 * math.Pi * freq / fs
	for i, h := range f.h {
		acc += complex(float64(h), 0) * cmplx.Exp(complex(0, w*float64(i)))
	}
	return cmplx.Abs(acc)
}

// DCBlockResponse is the magnitude response of NewDCBlock(fc, fs) at freq.
func DCBlockResponse(fc, fs, freq float64) float64 {
	r := 1 - 2*math.Pi*fc/fs
	z := cmplx.Exp(complex(0, -2*math.Pi*freq/fs))
	return cmplx.Abs((1 - z) / (1 - complex(r, 0)*z))
}
