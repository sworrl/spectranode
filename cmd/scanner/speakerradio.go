package main

// Radio fingerprint: the transmitter rather than the voice. Every handheld
// is a little off frequency (its crystal), sets its own FM deviation (how
// hard the voice swings the carrier), carries the tone or code its owner
// programmed, ends a transmission its own way (a CTCSS reverse burst, or
// the carrier just dropping), and colours the audio with its microphone
// and pre-emphasis. None of that depends on who is talking, so it is a
// second, independent clue: "same voice, different radio" and "same radio,
// different person" both say something.
//
// Each measurement is compared as a likelihood ratio between "same radio"
// (a tight spread, from how much one radio wanders) and "different radio"
// (the spread across radios), and the log ratios add:
//
//	log LR = Σ_i [log N(d_i; 0, σ_same,i) − log N(d_i; 0, σ_diff,i)]
//
// The spreads are set from what this station measured on the owner's T801
// and Baofeng (scope stats on the hits) and the radio specs (FRS radios
// are ±2.5 ppm), not learned; they are coarse on purpose.

import (
	"math"
	"strings"

	"github.com/sworrl/spectranode/internal/dsp"
	"github.com/sworrl/spectranode/internal/voiceid"
)

// radioPrint is one transmission's transmitter measurements.
type radioPrint struct {
	PPM     *float64 `json:"ppm,omitempty"`        // carrier offset after our dongle's own correction
	DevRMS  *float64 `json:"dev_rms_hz,omitempty"` // FM deviation, rms
	DevPk   *float64 `json:"dev_pk_hz,omitempty"`  // and 99th percentile
	Tone    string   `json:"tone,omitempty"`       // "PL 110.9" or "D654N"
	EndBy   string   `json:"end_by,omitempty"`     // how the transmission ended
	TailMs  float64  `json:"tail_ms,omitempty"`    // squelch tail cut off the end
	KeyUpDB float64  `json:"keyup_db"`             // first 50 ms against the speech level
	TiltDB  float64  `json:"tilt_db_oct"`          // audio response slope, dB per octave
	HumDB   float64  `json:"hum_db"`               // strongest 60/120/180 Hz line over its neighbours
}

func radioPrintOf(h Hit, x []float32, f voiceid.Features) radioPrint {
	var r radioPrint
	if h.Scope != nil {
		r.PPM, r.DevRMS, r.DevPk = h.Scope.OffsetPPM, h.Scope.DevRMSHz, h.Scope.DevPkHz
	}
	switch {
	case h.DCS != "": // ctcss_hz and dcs come from the whole-clip analysis once it has run (tones.go)
		r.Tone = h.DCS
	case h.CTCSSHz > 0:
		r.Tone = sprintf("PL %.1f", h.CTCSSHz)
	case h.Tones != nil && h.Tones.CTCSS != nil && h.Tones.CTCSS.NonStandard:
		r.Tone = h.Tones.Label
	}
	if h.VAD != nil {
		r.EndBy, r.TailMs = h.VAD.EndBy, h.VAD.TrimmedMs
	}
	if t := h.Tail; t != "" && t != "reverse burst (seen live)" && t != "carrier dropped with the tone on" && t != "carrier dropped" {
		r.EndBy = t // the whole-clip look at the unkey (tones.go): reverse burst, DCS turn-off, tone first
	}
	r.TiltDB = f.TiltDB
	r.KeyUpDB = keyUp(x)
	r.HumDB = hum(x)
	return r
}

// keyUp compares the first 50 ms (the key-up transient: a click, a data
// burst, or nothing) with the median 50 ms block.
func keyUp(x []float32) float64 {
	const n = audioRate / 20
	if len(x) < 4*n {
		return 0
	}
	var es []float64
	for i := 0; i+n <= len(x); i += n {
		var e float64
		for _, v := range x[i : i+n] {
			e += float64(v) * float64(v)
		}
		es = append(es, e/n)
	}
	return math.Round(10*(dsp.DB(es[0])-dsp.DB(dsp.Median(es)))) / 10
}

// hum looks for mains hum (a radio on a charger or a car adapter): each
// of 60, 120 and 180 Hz against the bins 8 Hz either side, Goertzel on up
// to 4 s.
func hum(x []float32) float64 {
	if len(x) > 4*audioRate {
		x = x[:4*audioRate]
	}
	if len(x) < audioRate/2 {
		return 0
	}
	best := 0.0
	for _, f := range []float64{60, 120, 180} {
		p := dsp.Goertzel(x, f, audioRate)
		side := 0.5 * (dsp.Goertzel(x, f-8, audioRate) + dsp.Goertzel(x, f+8, audioRate))
		if side > 0 {
			best = math.Max(best, dsp.DB(p)-dsp.DB(side))
		}
	}
	return math.Round(best*10) / 10
}

// halfNormalLLR is log N(d; 0, σs) − log N(d; 0, σd), clamped so one
// wild measurement can't decide.
func halfNormalLLR(d, sSame, sDiff, lo, hi float64) float64 {
	v := math.Log(sDiff/sSame) - d*d/(2*sSame*sSame) + d*d/(2*sDiff*sDiff)
	return math.Max(lo, math.Min(hi, v))
}

// radioLLR is the log likelihood ratio that a and b came from one radio,
// and the terms it added up (for the "why" line in the console).
func radioLLR(a, b radioPrint) (float64, map[string]float64) {
	terms := map[string]float64{}
	if a.Tone != "" && b.Tone != "" {
		if a.Tone == b.Tone {
			terms["tone"] = 1.5
		} else {
			terms["tone"] = -1.5
		}
	}
	if a.PPM != nil && b.PPM != nil {
		// one radio wanders about ±0.7 ppm with temperature (and our
		// dongle's residual error rides on both); radios differ by ±4
		terms["ppm"] = halfNormalLLR(*a.PPM-*b.PPM, 0.7, 4, -4, 1.7)
	}
	if a.DevRMS != nil && b.DevRMS != nil && *a.DevRMS > 50 && *b.DevRMS > 50 {
		// deviation depends on how loud the person talks too: 1.5 dB within
		// a radio, 4 dB between radios
		terms["deviation"] = halfNormalLLR(dsp.DB(*a.DevRMS**a.DevRMS)-dsp.DB(*b.DevRMS**b.DevRMS), 1.5, 4, -3, 1)
	}
	if a.TiltDB != 0 && b.TiltDB != 0 {
		terms["tilt"] = halfNormalLLR(a.TiltDB-b.TiltDB, 1.5, 4, -2, 1)
	}
	if a.HumDB > 6 && b.HumDB > 6 {
		terms["hum"] = 0.5
	}
	if rev := func(e string) bool { return strings.Contains(e, "reverse burst") }; a.EndBy != "" && b.EndBy != "" && rev(a.EndBy) != rev(b.EndBy) {
		terms["tail"] = -0.5
	}
	var s float64
	for _, v := range terms {
		s += v
	}
	return math.Max(-6, math.Min(4, s)), terms
}
