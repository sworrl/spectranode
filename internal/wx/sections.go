package wx

// A broadcast cycle, as one transcript (a "take") hears it: a run of
// products read one after another. Sections splits a take into them by the
// fixed phrases the NWR voice opens each with, so a new take only changes
// the sections it actually contains, and each one can be fingerprinted and
// compared with what was already heard.

import (
	"crypto/sha1"
	"encoding/hex"
	"regexp"
	"sort"
	"strings"
)

// Products a section can be.
const (
	ProdStation   = "station"   // station identification, time
	ProdObs       = "obs"       // the hourly report for the home town
	ProdRoundup   = "roundup"   // regional weather roundup, and the "once again" recap
	ProdSynopsis  = "synopsis"  // the synopsis
	ProdHWO       = "hwo"       // hazardous weather outlook (today and tonight, extended)
	ProdSpotter   = "spotter"   // spotter information statement
	ProdZFP       = "zfp"       // a zone forecast, headed by its counties or towns
	ProdClimate   = "climate"   // daily climate summary
	ProdRiver     = "river"     // river report, gauge readings
	ProdSun       = "sun"       // sunrise and sunset
	ProdStatement = "statement" // special weather statement, watch, warning, advisory
	ProdUnknown   = "unknown"   // the scrap before the first heading of a take, not recognised
)

// ProductNames are the products as people say them.
var ProductNames = map[string]string{ProdStation: "Station identification", ProdObs: "Current conditions", ProdRoundup: "Regional roundup",
	ProdSynopsis: "Synopsis", ProdHWO: "Hazardous weather outlook", ProdSpotter: "Spotter statement", ProdZFP: "Zone forecast",
	ProdClimate: "Climate summary", ProdRiver: "River report", ProdSun: "Sunrise and sunset", ProdStatement: "Special statement", ProdUnknown: "Other"}

// Section is one product as read in one take.
type Section struct {
	Product  string `json:"product"`
	Header   string `json:"header,omitempty"` // the heading words ("For the following counties, Garrett, ...")
	Text     string `json:"text"`             // normalized words of the whole section, heading included
	Start    int    `json:"-"`
	End      int    `json:"-"`
	Opened   bool   `json:"opened"`             // its heading is in the take
	Closed   bool   `json:"closed"`             // the next heading follows in the take: nothing cut off at the end
	Inferred bool   `json:"inferred,omitempty"` // a scrap before any heading, product guessed from what it says
}

// Complete is a section heard from its heading to the next one.
func (s Section) Complete() bool { return s.Opened && s.Closed }

type anchor struct {
	prod string
	re   *regexp.Regexp
}

// anchors open sections. Order matters only for ties at the same offset.
var anchors = []anchor{
	{ProdStation, regexp.MustCompile(`(?i)\bThis is (?:the )?NOAA weather radio\b`)},
	{ProdObs, regexp.MustCompile(`(?i)\bAt (?:noon|midnight|\d{1,2}(?::\d\d)? [ap]m),? (?:at |in )?[A-Z][A-Za-z.']+(?: [A-Z][A-Za-z.']+)?,? it was\b`)},
	{ProdRoundup, regexp.MustCompile(`(?i)\bConditions around\b`)},
	{ProdSynopsis, regexp.MustCompile(`(?i)\b(?:(?:and )?now (?:this|the) synopsis|this synopsis)\b`)},
	{ProdHWO, regexp.MustCompile(`(?i)\b(?:(?:now )?here is |and now )?the hazardous weather outlook for\b`)},
	{ProdSpotter, regexp.MustCompile(`(?i)\b(?:spotter|another) information statement\b`)},
	{ProdZFP, reZoneHead},
	{ProdClimate, regexp.MustCompile(`(?i)\bThe [A-Z][A-Za-z ]{2,40}? climate summary\b|\bclimate summary for (?:yesterday|this evening|today)\b`)},
	{ProdRiver, regexp.MustCompile(`(?i)\bHere is the river report\b|\bHere are the [A-Za-z ]{0,30}gauge readings\b`)},
	{ProdSun, regexp.MustCompile(`(?i)\bSunrise today is\b`)},
	{ProdStatement, regexp.MustCompile(`(?i)\b(?:the National Weather Service (?:in [A-Z][a-z]+ )?has issued|special weather statement)\b`)},
}

// reZoneHead finds a zone forecast heading: "For the following counties,
// Garrett, Tucker and Preston, including the communities of Kingwood,
// Parsons... and surrounding areas." or "For Morgantown, Fairmont and
// surrounding communities."
var reZoneHead = regexp.MustCompile(`(?i)\bFor the following (?:counties|areas|zones)\b[^.]{0,220}?(?:surrounding (?:areas|communities)|\.|$)|\bFor [A-Z][^.]{2,120}?,? and (?:the )?surrounding (?:communities|areas)`)

var reRecap = regexp.MustCompile(`(?i)\bOnce again,? (?:at|in)\b`)

// Sections splits a normalized transcript (Normalize) into products.
func Sections(text string) []Section {
	type hit struct {
		at, end int
		prod    string
	}
	var hs []hit
	for _, a := range anchors {
		for _, m := range a.re.FindAllStringIndex(text, -1) {
			hs = append(hs, hit{m[0], m[1], a.prod})
		}
	}
	// the "once again" recap belongs to the roundup it follows
	sort.SliceStable(hs, func(i, j int) bool { return hs[i].at < hs[j].at })
	// drop anchors inside another's heading (a zone header containing "For")
	var keep []hit
	for _, x := range hs {
		if len(keep) > 0 && x.at < keep[len(keep)-1].end {
			continue
		}
		// consecutive same-product anchors (the HWO's two parts, two
		// climate phrasings) stay one section
		if len(keep) > 0 && keep[len(keep)-1].prod == x.prod && x.prod != ProdObs && x.prod != ProdZFP {
			continue
		}
		keep = append(keep, x)
	}
	var out []Section
	if len(keep) == 0 || keep[0].at > 0 {
		end := len(text)
		if len(keep) > 0 {
			end = keep[0].at
		}
		if s := strings.TrimSpace(text[:end]); len(s) > 0 {
			out = append(out, Section{Product: inferProduct(s), Text: s, Start: 0, End: end, Closed: len(keep) > 0, Inferred: true})
		}
	}
	for i, x := range keep {
		end := len(text)
		if i+1 < len(keep) {
			end = keep[i+1].at
		}
		s := Section{Product: x.prod, Text: strings.TrimSpace(text[x.at:end]), Start: x.at, End: end, Opened: true, Closed: i+1 < len(keep)}
		if x.prod == ProdZFP {
			s.Header = strings.TrimSpace(text[x.at:x.end])
		}
		out = append(out, s)
	}
	return out
}

var (
	reInferZFP   = regexp.MustCompile(`(?i)\b(?:for|and for) (?:tonight|today|this afternoon|overnight|rest of tonight|(?:monday|tuesday|wednesday|thursday|friday|saturday|sunday)(?: night)?)[,.]|\b(?:highs|lows) (?:in the|around|near)\b|extended forecast`)
	reInferRound = regexp.MustCompile(`(?:[A-Z][a-z]+,? (?i:sunny|clear|cloudy|partly sunny|mostly cloudy|fair|fog|rain) -?\d{1,3}\b.*){2,}`)
	reInferRiver = regexp.MustCompile(`(?i)\b\d{1,2}(?:\.\d)? feet\b`)
	reInferHWO   = regexp.MustCompile(`(?i)no hazardous weather is expected|spotter activation`)
	reInferClim  = regexp.MustCompile(`(?i)high temperature was|normal (?:high|low)|record (?:high|low)|precipitation fell`)
	reInferStn   = regexp.MustCompile(`(?i)transmitter is located|broadcast originates|current time is|power output`)
	reInferSyn   = regexp.MustCompile(`(?i)\b(?:continues?|conditions|high pressure|cold front|warm front|low pressure)\b.*\b(?:week|weekend|through|into)\b`)
)

// inferProduct guesses what a take's opening scrap belongs to.
func inferProduct(s string) string {
	switch {
	case reInferRound.MatchString(s) || reRecap.MatchString(s):
		return ProdRoundup
	case reInferZFP.MatchString(s):
		return ProdZFP
	case reInferClim.MatchString(s):
		return ProdClimate
	case reInferHWO.MatchString(s):
		return ProdHWO
	case reInferStn.MatchString(s):
		return ProdStation
	case reInferRiver.MatchString(s):
		return ProdRiver
	case reInferSyn.MatchString(s):
		return ProdSynopsis
	}
	return ProdUnknown
}

// ZoneHeader is what a zone forecast's heading names.
type ZoneHeader struct {
	Counties []string `json:"counties,omitempty"`
	Towns    []string `json:"towns,omitempty"`
	Areas    []string `json:"areas,omitempty"` // "the mountains", "the ridges" and the like
}

var (
	reHeadCounties = regexp.MustCompile(`(?i)following (?:counties|areas|zones),?\s*(.+?)(?:,?\s*including\b|,?\s*and surrounding|\.|$)`)
	reHeadIncl     = regexp.MustCompile(`(?i)including the (?:communities|cities|towns) of\s*(.+?)(?:,?\s*and surrounding|\.|$)`)
	reHeadTowns    = regexp.MustCompile(`(?i)^For (.+?),? and (?:the )?surrounding`)
	reListSplit    = regexp.MustCompile(`(?i)\s*(?:,\s*(?:and\s+)?|\s+and\s+|\s+in\s+)\s*`)
)

// ParseZoneHeader reads the counties and towns of a zone heading.
func ParseZoneHeader(h string) ZoneHeader {
	var z ZoneHeader
	list := func(s string) []string {
		var out []string
		for _, p := range reListSplit.Split(s, -1) {
			p = strings.Trim(strings.TrimSpace(p), ".,")
			p = strings.TrimPrefix(strings.TrimPrefix(p, "the "), "The ")
			if len(p) < 3 || len(p) > 40 {
				continue
			}
			if strings.HasPrefix(strings.ToLower(p), "the ") {
				z.Areas = append(z.Areas, p)
				continue
			}
			out = append(out, titleCase(strings.ToLower(p)))
		}
		return out
	}
	if m := reHeadCounties.FindStringSubmatch(h); m != nil {
		z.Counties = list(m[1])
		if m := reHeadIncl.FindStringSubmatch(h); m != nil {
			z.Towns = list(m[1])
		}
		return z
	}
	if m := reHeadTowns.FindStringSubmatch(h); m != nil {
		for _, p := range list(m[1]) {
			if strings.EqualFold(p, "Mountains") || strings.EqualFold(p, "Ridges") || strings.HasPrefix(strings.ToLower(p), "the ") {
				z.Areas = append(z.Areas, p)
			} else {
				z.Towns = append(z.Towns, p)
			}
		}
	}
	return z
}

// fingerprint is a short stable hash.
func fingerprint(parts ...string) string {
	h := sha1.Sum([]byte(strings.Join(parts, "\x1f")))
	return hex.EncodeToString(h[:6])
}

// textPrint is a fingerprint of free text that whisper's variations do not
// move: the sorted set of its content words.
func textPrint(s string) string {
	ws := words(s)
	var ks []string
	for w := range ws {
		if len(w) > 3 && !stopWord[w] {
			ks = append(ks, w)
		}
	}
	sort.Strings(ks)
	return fingerprint(ks...)
}

var stopWord = map[string]bool{"this": true, "that": true, "with": true, "will": true, "from": true, "into": true, "then": true,
	"there": true, "here": true, "they": true, "have": true, "been": true, "were": true, "what": true, "when": true, "much": true}
