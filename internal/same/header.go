// Package same decodes the Specific Area Message Encoding that NOAA
// Weather Radio and the Emergency Alert System put in front of every alert
// (47 CFR 11.31, NWS Instruction 10-1712): the AFSK header bursts, the
// 1050 Hz Warning Alarm Tone and the "NNNN" end of message. It works on
// demodulated audio, sample by sample, so it can run on every NOAA listen
// as it happens and on recorded clips afterwards.
//
// A header reads
//
//	ZCZC-ORG-EEE-PSSCCC-PSSCCC+TTTT-JJJHHMM-LLLLLLLL-
//
// originator, event, up to 31 locations (P subdivision, SS state FIPS,
// CCC county FIPS), valid time (purge) as hhmm, issue time as Julian day
// and UTC hour and minute, and the sending station's identifier.
package same

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Header is one decoded SAME header.
type Header struct {
	Raw            string     `json:"raw"`
	Originator     string     `json:"originator"`
	OriginatorName string     `json:"originator_name"`
	Event          string     `json:"event"`
	EventName      string     `json:"event_name"`
	Level          string     `json:"level"` // warning watch statement emergency advisory test admin unknown
	Locations      []Location `json:"locations"`
	Purge          string     `json:"purge"` // hhmm as sent
	ValidFor       Dur        `json:"valid_for"`
	Issued         time.Time  `json:"issued"` // UTC
	Expires        time.Time  `json:"expires"`
	Station        string     `json:"station"` // LLLLLLLL, '/' as sent
}

// Dur is a duration that marshals as minutes.
type Dur time.Duration

func (d Dur) MarshalJSON() ([]byte, error) {
	return []byte(strconv.Itoa(int(time.Duration(d) / time.Minute))), nil
}

// Test says whether the header is a test or demonstration.
func (h Header) Test() bool { return h.Level == "test" }

// Parse reads a header. Anything after the station identifier's closing
// dash is ignored (noise decoded once the burst ended). heard places the
// Julian day in a year: the one that puts the issue time nearest heard.
func Parse(raw string, heard time.Time) (Header, error) {
	h := Header{}
	s := raw
	if i := strings.Index(s, "ZCZC-"); i >= 0 && i <= 2 {
		s = s[i:]
	} else {
		return h, errors.New("no ZCZC- start")
	}
	plus := strings.IndexByte(s, '+')
	if plus < 0 {
		return h, errors.New("no + before the valid time")
	}
	// after '+': TTTT-JJJHHMM-LLLLLLLL- is exactly 22 characters
	if len(s) < plus+1+22 {
		return h, errors.New("header cut short after the valid time")
	}
	tail := s[plus+1 : plus+1+22]
	s = s[:plus+1+22]
	h.Raw = s
	head := strings.Split(s[len("ZCZC-"):plus], "-")
	if len(head) < 3 {
		return h, errors.New("no originator, event and location")
	}
	h.Originator, h.Event = head[0], head[1]
	if !isAlpha(h.Originator, 3) {
		return h, fmt.Errorf("originator %q is not three letters", h.Originator)
	}
	if len(h.Event) != 3 || !isAlnum(h.Event) {
		return h, fmt.Errorf("event %q is not three characters", h.Event)
	}
	locs := head[2:]
	if len(locs) > 31 {
		return h, errors.New("more than 31 locations")
	}
	for _, l := range locs {
		loc, err := ParseLocation(l)
		if err != nil {
			return h, err
		}
		h.Locations = append(h.Locations, loc)
	}
	if tail[4] != '-' || tail[12] != '-' || tail[21] != '-' {
		return h, errors.New("valid time, issue time or station not where they belong")
	}
	h.Purge = tail[0:4]
	if !isDigits(h.Purge) {
		return h, fmt.Errorf("valid time %q is not four digits", h.Purge)
	}
	ph, pm := atoi(h.Purge[:2]), atoi(h.Purge[2:])
	if pm >= 60 || ph > 99 {
		return h, fmt.Errorf("valid time %q is out of range", h.Purge)
	}
	h.ValidFor = Dur(time.Duration(ph)*time.Hour + time.Duration(pm)*time.Minute)
	jt := tail[5:12]
	if !isDigits(jt) {
		return h, fmt.Errorf("issue time %q is not seven digits", jt)
	}
	jd, hh, mm := atoi(jt[:3]), atoi(jt[3:5]), atoi(jt[5:7])
	if jd < 1 || jd > 366 || hh > 23 || mm > 59 {
		return h, fmt.Errorf("issue time %q is out of range", jt)
	}
	h.Issued = julian(jd, hh, mm, heard)
	h.Expires = h.Issued.Add(time.Duration(h.ValidFor))
	h.Station = tail[13:21]
	for _, r := range h.Station {
		if r < 0x20 || r > 0x7e || r == '-' {
			return h, fmt.Errorf("station %q has a character that can't be there", h.Station)
		}
	}
	h.OriginatorName = Originators[h.Originator]
	if h.OriginatorName == "" {
		h.OriginatorName = "Unknown originator " + h.Originator
	}
	h.EventName, h.Level = EventInfo(h.Event)
	return h, nil
}

// Plausible holds a header that only one burst (or a split vote, or
// another decoder) gave to stricter rules: a known originator and event,
// real states, a station identifier of letters, digits, '/' and spaces, and an issue time within
// a day and a half of when it was heard.
func (h Header) Plausible(heard time.Time) error {
	if _, ok := Originators[h.Originator]; !ok {
		return fmt.Errorf("unknown originator %s", h.Originator)
	}
	if _, ok := events[h.Event]; !ok {
		return fmt.Errorf("unknown event %s", h.Event)
	}
	for _, l := range h.Locations {
		if !l.WholeNation && l.State == "" && !l.Marine {
			return fmt.Errorf("unknown state in %s", l.Code)
		}
	}
	for _, r := range h.Station {
		if !(r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '/' || r == ' ') {
			return fmt.Errorf("station %q has an odd character", h.Station)
		}
	}
	if !heard.IsZero() && absDur(h.Issued.Sub(heard)) > 36*time.Hour {
		return fmt.Errorf("issued %s, far from when it was heard", h.Issued.Format(time.RFC3339))
	}
	return nil
}

// julian turns day-of-year and UTC time into a time in the year nearest heard.
func julian(day, hh, mm int, heard time.Time) time.Time {
	if heard.IsZero() {
		heard = time.Now()
	}
	heard = heard.UTC()
	best := time.Time{}
	for _, y := range []int{heard.Year() - 1, heard.Year(), heard.Year() + 1} {
		t := time.Date(y, 1, 1, hh, mm, 0, 0, time.UTC).AddDate(0, 0, day-1)
		if t.YearDay() != day {
			continue // day 366 in a common year
		}
		if best.IsZero() || absDur(t.Sub(heard)) < absDur(best.Sub(heard)) {
			best = t
		}
	}
	return best
}

func absDur(d time.Duration) time.Duration {
	if d < 0 {
		return -d
	}
	return d
}

func atoi(s string) int { n, _ := strconv.Atoi(s); return n }

func isDigits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return s != ""
}

func isAlpha(s string, n int) bool {
	if len(s) != n {
		return false
	}
	for _, r := range s {
		if r < 'A' || r > 'Z' {
			return false
		}
	}
	return true
}

func isAlnum(s string) bool {
	for _, r := range s {
		if !(r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}

// Originators (47 CFR 11.31(d)).
var Originators = map[string]string{
	"EAS": "Broadcast station or cable system",
	"CIV": "Civil authorities",
	"WXR": "National Weather Service",
	"PEP": "Primary Entry Point system (national)",
	"EAN": "Emergency Action Notification network",
}

// event is a code's name and kind.
type event struct{ name, level string }

// events: every code in 47 CFR 11.31(e) and NWS Instruction 10-1712, plus
// a few retired ones so old recordings still read.
var events = map[string]event{
	// national and administrative
	"EAN": {"Emergency Action Notification", "emergency"},
	"EAT": {"Emergency Action Termination (retired)", "admin"},
	"NIC": {"National Information Center", "admin"},
	"NPT": {"National Periodic Test", "test"},
	"NAT": {"National Audible Test", "test"},
	"NST": {"National Silent Test", "test"},
	"RMT": {"Required Monthly Test", "test"},
	"RWT": {"Required Weekly Test", "test"},
	"DMO": {"Practice / Demo Warning", "test"},
	"ADR": {"Administrative Message", "admin"},
	"NMN": {"Network Message Notification", "admin"},
	// weather
	"BZW": {"Blizzard Warning", "warning"},
	"CFA": {"Coastal Flood Watch", "watch"},
	"CFW": {"Coastal Flood Warning", "warning"},
	"DSW": {"Dust Storm Warning", "warning"},
	"EWW": {"Extreme Wind Warning", "warning"},
	"FFA": {"Flash Flood Watch", "watch"},
	"FFW": {"Flash Flood Warning", "warning"},
	"FFS": {"Flash Flood Statement", "statement"},
	"FLA": {"Flood Watch", "watch"},
	"FLW": {"Flood Warning", "warning"},
	"FLS": {"Flood Statement", "statement"},
	"HWA": {"High Wind Watch", "watch"},
	"HWW": {"High Wind Warning", "warning"},
	"HUA": {"Hurricane Watch", "watch"},
	"HUW": {"Hurricane Warning", "warning"},
	"HLS": {"Hurricane Statement", "statement"},
	"SVA": {"Severe Thunderstorm Watch", "watch"},
	"SVR": {"Severe Thunderstorm Warning", "warning"},
	"SVS": {"Severe Weather Statement", "statement"},
	"SQW": {"Snow Squall Warning", "warning"},
	"SMW": {"Special Marine Warning", "warning"},
	"SPS": {"Special Weather Statement", "statement"},
	"SSA": {"Storm Surge Watch", "watch"},
	"SSW": {"Storm Surge Warning", "warning"},
	"TOA": {"Tornado Watch", "watch"},
	"TOR": {"Tornado Warning", "warning"},
	"TRA": {"Tropical Storm Watch", "watch"},
	"TRW": {"Tropical Storm Warning", "warning"},
	"TSA": {"Tsunami Watch", "watch"},
	"TSW": {"Tsunami Warning", "warning"},
	"WSA": {"Winter Storm Watch", "watch"},
	"WSW": {"Winter Storm Warning", "warning"},
	// non-weather
	"AVA": {"Avalanche Watch", "watch"},
	"AVW": {"Avalanche Warning", "warning"},
	"BLU": {"Blue Alert", "advisory"},
	"CAE": {"Child Abduction Emergency", "emergency"},
	"CDW": {"Civil Danger Warning", "warning"},
	"CEM": {"Civil Emergency Message", "emergency"},
	"EQW": {"Earthquake Warning", "warning"},
	"EVI": {"Evacuation Immediate", "emergency"},
	"FRW": {"Fire Warning", "warning"},
	"HMW": {"Hazardous Materials Warning", "warning"},
	"LAE": {"Local Area Emergency", "emergency"},
	"LEW": {"Law Enforcement Warning", "warning"},
	"MEP": {"Missing and Endangered Persons", "advisory"},
	"NUW": {"Nuclear Power Plant Warning", "warning"},
	"RHW": {"Radiological Hazard Warning", "warning"},
	"SPW": {"Shelter in Place Warning", "warning"},
	"TOE": {"911 Telephone Outage Emergency", "emergency"},
	"VOW": {"Volcano Warning", "warning"},
}

// EventInfo names an event code and says what kind it is. Codes not in
// the table are named by their last letter, as the rules define it
// (W warning, A watch, E emergency, S statement).
func EventInfo(code string) (name, level string) {
	if e, ok := events[code]; ok {
		return e.name, e.level
	}
	switch {
	case strings.HasSuffix(code, "W"):
		return "Unlisted warning (" + code + ")", "warning"
	case strings.HasSuffix(code, "A"):
		return "Unlisted watch (" + code + ")", "watch"
	case strings.HasSuffix(code, "E"):
		return "Unlisted emergency (" + code + ")", "emergency"
	case strings.HasSuffix(code, "S"):
		return "Unlisted statement (" + code + ")", "statement"
	}
	return "Unlisted event (" + code + ")", "unknown"
}

// EventCodes lists every known code.
func EventCodes() []string {
	out := make([]string, 0, len(events))
	for k := range events {
		out = append(out, k)
	}
	return out
}
