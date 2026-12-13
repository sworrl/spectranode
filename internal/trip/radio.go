package trip

import (
	"fmt"
	"math"
	"strings"
)

// Radio is the set the plan is for. Unknown models need Slots and Bands.
type Radio struct {
	Family string       `json:"family,omitempty"`
	Model  string       `json:"model,omitempty"`
	Slots  int          `json:"slots,omitempty"`
	Bands  [][2]float64 `json:"bands,omitempty"` // MHz, receive and transmit
	// Filled from the model table (or the request):
	NameLen  int     `json:"name_len,omitempty"`
	HighW    float64 `json:"high_w,omitempty"`
	LowW     float64 `json:"low_w,omitempty"`
	AntGainD float64 `json:"antenna_gain_dbi,omitempty"`
	SensDBm  float64 `json:"sensitivity_dbm,omitempty"`
}

// Models we know: all on CHIRP's uv5r driver (128 memories numbered 0–127,
// seven-character names, the 50 CTCSS tones and 104 DCS codes), receiving
// and transmitting 136–174 and 400–520 MHz. Power is the published
// high/low; the UV-5R's "5 W" is what Baofeng states for high.
var models = map[string]Radio{
	"UV-5R":   {Family: "baofeng", Model: "UV-5R", Slots: 128, Bands: [][2]float64{{136, 174}, {400, 520}}, NameLen: 7, HighW: 5, LowW: 1, AntGainD: -3, SensDBm: -121},
	"BF-F8HP": {Family: "baofeng", Model: "BF-F8HP", Slots: 128, Bands: [][2]float64{{136, 174}, {400, 520}}, NameLen: 7, HighW: 8, LowW: 1, AntGainD: -3, SensDBm: -121},
	"UV-82":   {Family: "baofeng", Model: "UV-82", Slots: 128, Bands: [][2]float64{{136, 174}, {400, 520}}, NameLen: 7, HighW: 5, LowW: 1, AntGainD: -3, SensDBm: -121},
}

var aliases = map[string]string{"UV5R": "UV-5R", "UV-5RA": "UV-5R", "UV-5RE": "UV-5R", "UV-5R PLUS": "UV-5R", "UV-5RTP": "UV-5R",
	"BFF8HP": "BF-F8HP", "UV82": "UV-82"}

// Models lists the radio table, for the UI.
func Models() []Radio {
	out := make([]Radio, 0, len(models))
	for _, k := range []string{"UV-5R", "BF-F8HP", "UV-82"} {
		out = append(out, models[k])
	}
	return out
}

// resolve fills a request's radio from the table; explicit request fields
// win (a user who knows their radio does 144–148 only says so).
func (r Radio) resolve() (Radio, error) {
	m := strings.ToUpper(strings.TrimSpace(r.Model))
	if a, ok := aliases[m]; ok {
		m = a
	}
	base, known := models[m]
	if !known {
		if r.Slots <= 0 || len(r.Bands) == 0 {
			return r, fmt.Errorf("radio %q is not in the model table: give radio.slots and radio.bands", r.Model)
		}
		base = Radio{Family: r.Family, Model: r.Model, NameLen: 6, HighW: 5, LowW: 1, AntGainD: -3, SensDBm: -121}
	}
	if r.Slots > 0 {
		base.Slots = r.Slots
	}
	if len(r.Bands) > 0 {
		for _, b := range r.Bands {
			if b[0] <= 0 || b[1] <= b[0] {
				return r, fmt.Errorf("radio.bands: bad band %v (MHz)", b)
			}
		}
		base.Bands = r.Bands
	}
	if r.NameLen > 0 {
		base.NameLen = r.NameLen
	}
	if base.Slots <= 0 || base.Slots > 4000 {
		return r, fmt.Errorf("radio.slots %d out of range", base.Slots)
	}
	return base, nil
}

func (r Radio) bandsHz() [][2]int64 {
	out := make([][2]int64, len(r.Bands))
	for i, b := range r.Bands {
		out[i] = [2]int64{int64(math.Round(b[0] * 1e6)), int64(math.Round(b[1] * 1e6))}
	}
	return out
}

func (r Radio) covers(hz int64) bool {
	for _, b := range r.bandsHz() {
		if hz >= b[0] && hz <= b[1] {
			return true
		}
	}
	return false
}

func dBm(w float64) float64 { return 10 * math.Log10(w*1000) }
