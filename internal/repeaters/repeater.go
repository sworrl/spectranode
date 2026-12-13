// Package repeaters is SpectraNode's amateur repeater directory: every
// open source we may use (HearHam, OpenStreetMap, coordinator files, and
// RepeaterBook with the user's own token), each row tagged with where it
// came from, merged across sources without hiding disagreements.
//
// A record carries what a radio needs to use the repeater — output, input
// or offset, the tone to send and the tone to expect (CTCSS or DCS, kept
// apart), mode — and what a person needs to judge it: who runs it, where it
// is and how precisely that is known, whether it is on the air and open,
// and when each source last touched it. Nothing is filled in that no
// source said; a missing tone is missing, not "probably 100.0".
package repeaters

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Tone is a CTCSS tone or a DCS code.
type Tone struct {
	Kind     string  `json:"kind"`               // "ctcss" or "dcs"
	Hz       float64 `json:"hz,omitempty"`       // CTCSS
	Code     string  `json:"code,omitempty"`     // DCS, three octal digits
	Polarity string  `json:"polarity,omitempty"` // DCS "N" normal or "I" inverted
}

func (t *Tone) String() string {
	if t == nil {
		return ""
	}
	if t.Kind == "dcs" {
		return "D" + t.Code + t.Polarity
	}
	return strconv.FormatFloat(t.Hz, 'f', 1, 64)
}

// Equal compares two tones (nil equals nil).
func (t *Tone) Equal(o *Tone) bool {
	if t == nil || o == nil {
		return t == nil && o == nil
	}
	return t.String() == o.String()
}

// CTCSSTones is the standard 50-tone EIA/TIA-603 set (what a UV-5R offers).
var CTCSSTones = []float64{67.0, 69.3, 71.9, 74.4, 77.0, 79.7, 82.5, 85.4, 88.5, 91.5, 94.8, 97.4, 100.0, 103.5, 107.2,
	110.9, 114.8, 118.8, 123.0, 127.3, 131.8, 136.5, 141.3, 146.2, 151.4, 156.7, 159.8, 162.2, 165.5, 167.9, 171.3, 173.8,
	177.3, 179.9, 183.5, 186.2, 189.9, 192.8, 196.6, 199.5, 203.5, 206.5, 210.7, 218.1, 225.7, 229.1, 233.6, 241.8, 250.3, 254.1}

// DCSCodes is the standard 104-code DCS set.
var DCSCodes = strings.Fields(`023 025 026 031 032 036 043 047 051 053 054 065 071 072 073 074 114 115 116 122 125 131 132
134 143 145 152 155 156 162 165 172 174 205 212 223 225 226 243 244 245 246 251 252 255 261 263 265 266 271 274 306 311
315 325 331 332 343 346 351 356 364 365 371 411 412 413 423 431 432 445 446 452 454 455 462 464 465 466 503 506 516 523
526 532 546 565 606 612 624 627 631 632 654 662 664 703 712 723 731 732 734 743 754`)

var dcsSet = func() map[string]bool {
	m := map[string]bool{}
	for _, c := range DCSCodes {
		m[c] = true
	}
	return m
}()

// ParseTone reads a tone the way the sources write them: "100.0", "100",
// "107.20", "DCS023", "DCS 411N", "D023I", "023 DCS". "", "0", "0.00",
// "CSQ", "COS", "none" mean no tone (nil, true). A CTCSS value is snapped
// to the standard tone within 0.15 Hz ("107.20" is 107.2); anything else
// (off the table, a DMR colour code, a P25 NAC) is not a tone we can
// program: nil, false, and the caller keeps the raw text in the notes.
func ParseTone(s string) (*Tone, bool) {
	s = strings.ToUpper(strings.TrimSpace(strings.Trim(strings.ReplaceAll(s, " ", " "), "*")))
	switch s {
	case "", "0", "0.0", "0.00", "CSQ", "COS", "NONE", "N/A", "NO", "OPEN", "CARRIER":
		return nil, true
	}
	if strings.Contains(s, "DCS") || strings.HasPrefix(s, "D") {
		pol := "N"
		body := strings.TrimSpace(strings.NewReplacer("DCS", "", "D", "").Replace(s))
		if strings.HasSuffix(body, "I") || strings.HasSuffix(body, "R") {
			pol, body = "I", strings.TrimSpace(body[:len(body)-1])
		} else if strings.HasSuffix(body, "N") {
			body = strings.TrimSpace(body[:len(body)-1])
		}
		if len(body) < 3 {
			body = strings.Repeat("0", 3-len(body)) + body
		}
		if dcsSet[body] {
			return &Tone{Kind: "dcs", Code: body, Polarity: pol}, true
		}
		return nil, false
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || v <= 0 {
		return nil, false
	}
	for _, t := range CTCSSTones {
		if math.Abs(v-t) <= 0.15 {
			return &Tone{Kind: "ctcss", Hz: t}, true
		}
	}
	return nil, false
}

// Modes, as this package names them. Only FM (wide or narrow) is analog
// voice a Baofeng can use; the rest are kept so the user sees them.
const (
	ModeFM     = "FM"
	ModeDMR    = "DMR"
	ModeDSTAR  = "D-STAR"
	ModeFusion = "FUSION"
	ModeP25    = "P25"
	ModeNXDN   = "NXDN"
	ModeM17    = "M17"
	ModeTETRA  = "TETRA"
	ModeAX25   = "AX25"
	ModeATV    = "ATV"
)

// ParseModes reads a free-text mode ("FM", "YSF/FM", "D-star", "DMR    ",
// "P25/FM", "NFM") into the modes it names, and whether one is analog FM
// and whether that FM is narrow.
func ParseModes(s string) (modes []string, analog, narrow bool) {
	set := map[string]bool{}
	for _, p := range strings.FieldsFunc(strings.ToUpper(s), func(r rune) bool { return r == '/' || r == ',' || r == '+' || r == ' ' || r == '&' }) {
		switch p {
		case "FM", "ANALOG", "FMN", "NFM", "WFM":
			set[ModeFM] = true
			if p == "NFM" || p == "FMN" {
				narrow = true
			}
		case "DMR", "MOTOTRBO":
			set[ModeDMR] = true
		case "D-STAR", "DSTAR", "DV":
			set[ModeDSTAR] = true
		case "YSF", "FUSION", "C4FM", "WIRES-X", "WIRESX":
			set[ModeFusion] = true
		case "P25", "P-25", "APCO":
			set[ModeP25] = true
		case "NXDN":
			set[ModeNXDN] = true
		case "M17":
			set[ModeM17] = true
		case "TETRA":
			set[ModeTETRA] = true
		case "AX25", "AX.25", "PACKET", "APRS":
			set[ModeAX25] = true
		case "ATV", "DATV":
			set[ModeATV] = true
		}
	}
	for m := range set {
		modes = append(modes, m)
	}
	sort.Strings(modes)
	return modes, set[ModeFM], narrow
}

// SourceRef says which source listed a repeater, under what id, and when.
type SourceRef struct {
	Source  string    `json:"source"`
	ID      string    `json:"id"`
	Updated time.Time `json:"updated,omitzero"` // the source's own "last updated" for this row, when it has one
	Fetched time.Time `json:"fetched"`          // when we downloaded it
	URL     string    `json:"url,omitempty"`
}

// FieldValue is one source's value for one field of a merged record.
type FieldValue struct {
	Source string `json:"source"`
	Value  string `json:"value"`
}

// Repeater is one repeater: a single source's listing, or several merged.
type Repeater struct {
	ID       string `json:"id"` // the highest-priority source's "source:id"
	OutputHz int64  `json:"output_hz"`
	InputHz  int64  `json:"input_hz"` // = OutputHz for simplex nodes
	// ToneEncode is what the radio must SEND to open the repeater (PL,
	// "CTCSS in"); ToneDecode is what the repeater sends back (TSQ, "CTCSS
	// out") for tone squelch. nil = no source lists one.
	ToneEncode *Tone    `json:"tone_encode,omitempty"`
	ToneDecode *Tone    `json:"tone_decode,omitempty"`
	Modes      []string `json:"modes"`
	Analog     bool     `json:"analog"` // analog FM voice is available
	Narrow     bool     `json:"narrow,omitempty"`

	Call    string `json:"call,omitempty"`
	City    string `json:"city,omitempty"`
	State   string `json:"state,omitempty"` // two-letter, US
	Country string `json:"country,omitempty"`
	Site    string `json:"site,omitempty"`

	Lat          float64 `json:"lat,omitempty"`
	Lon          float64 `json:"lon,omitempty"`
	HasLoc       bool    `json:"has_loc"`
	LocPrecision string  `json:"loc_precision"` // "site", "approx" (city or rounded), "none"

	AntennaAGLm  float64 `json:"antenna_agl_m,omitempty"`  // tower/antenna height above ground
	AntennaAMSLm float64 `json:"antenna_amsl_m,omitempty"` // site or antenna height above sea level
	ERPW         float64 `json:"erp_w,omitempty"`

	Status string   `json:"status"` // "on-air", "off-air", "testing", "unknown"
	Use    string   `json:"use"`    // "open", "closed", "private", "unknown"
	Linked []string `json:"linked,omitempty"`
	Notes  string   `json:"notes,omitempty"`

	Sources    []SourceRef             `json:"sources"`
	Provenance map[string][]FieldValue `json:"provenance,omitempty"` // per field, every source's value (merged records only)
	Conflicts  []string                `json:"conflicts,omitempty"`  // fields whose sources disagree
	Members    []string                `json:"members,omitempty"`    // every "source:id" merged in
}

// OffsetHz is input − output.
func (r *Repeater) OffsetHz() int64 { return r.InputHz - r.OutputHz }

// Updated is the newest date any source gives for this repeater.
func (r *Repeater) Updated() time.Time {
	var t time.Time
	for _, s := range r.Sources {
		u := s.Updated
		if u.IsZero() {
			u = s.Fetched
		}
		if u.After(t) {
			t = u
		}
	}
	return t
}

// hzFromMHz parses "146.9400" (MHz) to Hz without float drift.
func hzFromMHz(s string) int64 {
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || v <= 0 {
		return 0
	}
	return int64(math.Round(v*1e6/100)) * 100
}

// AmateurBand reports whether f is inside a US amateur allocation where
// repeaters live (10 m and up).
func AmateurBand(hz int64) bool {
	mhz := float64(hz) / 1e6
	for _, b := range [][2]float64{{28, 29.7}, {50, 54}, {144, 148}, {219, 225}, {420, 450}, {902, 928}, {1240, 1300}} {
		if mhz >= b[0] && mhz <= b[1] {
			return true
		}
	}
	return false
}

// States: two-letter code, name and FIPS code (RepeaterBook's state_id).
var States = []struct{ Abbr, Name, FIPS string }{
	{"AL", "Alabama", "01"}, {"AK", "Alaska", "02"}, {"AZ", "Arizona", "04"}, {"AR", "Arkansas", "05"}, {"CA", "California", "06"},
	{"CO", "Colorado", "08"}, {"CT", "Connecticut", "09"}, {"DE", "Delaware", "10"}, {"DC", "District of Columbia", "11"},
	{"FL", "Florida", "12"}, {"GA", "Georgia", "13"}, {"HI", "Hawaii", "15"}, {"ID", "Idaho", "16"}, {"IL", "Illinois", "17"},
	{"IN", "Indiana", "18"}, {"IA", "Iowa", "19"}, {"KS", "Kansas", "20"}, {"KY", "Kentucky", "21"}, {"LA", "Louisiana", "22"},
	{"ME", "Maine", "23"}, {"MD", "Maryland", "24"}, {"MA", "Massachusetts", "25"}, {"MI", "Michigan", "26"}, {"MN", "Minnesota", "27"},
	{"MS", "Mississippi", "28"}, {"MO", "Missouri", "29"}, {"MT", "Montana", "30"}, {"NE", "Nebraska", "31"}, {"NV", "Nevada", "32"},
	{"NH", "New Hampshire", "33"}, {"NJ", "New Jersey", "34"}, {"NM", "New Mexico", "35"}, {"NY", "New York", "36"},
	{"NC", "North Carolina", "37"}, {"ND", "North Dakota", "38"}, {"OH", "Ohio", "39"}, {"OK", "Oklahoma", "40"}, {"OR", "Oregon", "41"},
	{"PA", "Pennsylvania", "42"}, {"RI", "Rhode Island", "44"}, {"SC", "South Carolina", "45"}, {"SD", "South Dakota", "46"},
	{"TN", "Tennessee", "47"}, {"TX", "Texas", "48"}, {"UT", "Utah", "49"}, {"VT", "Vermont", "50"}, {"VA", "Virginia", "51"},
	{"WA", "Washington", "53"}, {"WV", "West Virginia", "54"}, {"WI", "Wisconsin", "55"}, {"WY", "Wyoming", "56"},
	{"PR", "Puerto Rico", "72"}, {"VI", "Virgin Islands", "78"}, {"GU", "Guam", "66"},
}

// StateAbbr turns "West Virginia", "wv" or "54" into "WV" ("" if unknown).
func StateAbbr(s string) string {
	s = strings.TrimSpace(s)
	for _, st := range States {
		if strings.EqualFold(s, st.Abbr) || strings.EqualFold(s, st.Name) || s == st.FIPS {
			return st.Abbr
		}
	}
	return ""
}

// StateFIPS returns RepeaterBook's state_id for a state.
func StateFIPS(s string) string {
	a := StateAbbr(s)
	for _, st := range States {
		if st.Abbr == a {
			return st.FIPS
		}
	}
	return ""
}

func fmtMHz(hz int64) string { return fmt.Sprintf("%.4f", float64(hz)/1e6) }
