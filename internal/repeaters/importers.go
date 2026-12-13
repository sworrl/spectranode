package repeaters

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// ---------------------------------------------------------------- HearHam

// HearHamURL is HearHam's whole repeater list as JSON (~9.5 MB, worldwide).
const HearHamURL = "https://hearham.com/api/repeaters/v1"

// HearHamInfo: hearham.com/repeaters says "Free to use and free to use in
// your application. (JSON API is available to download or use in your
// offline/online application!)" and that "All repeaters have an
// approximate lat/lon location". The site terms (hearham.com/terms) add
// only conduct rules (no reverse engineering of closed components, follow
// FCC rules) and a no-reliance disclaimer. No formal data licence is
// stated, so we use it in-app, credit HearHam, and do not re-publish it in
// bulk.
var HearHamInfo = SourceInfo{URL: HearHamURL, Licence: "none stated; permission by statement",
	Terms:       `hearham.com/repeaters: "Free to use and free to use in your application. (JSON API is available to download or use in your offline/online application!)". Positions are approximate. No formal licence: use in-app with credit, do not re-publish in bulk.`,
	Attribution: "Repeater data: HearHam.com (community repeater list)", Redistribute: false}

type hearHamRow struct {
	ID           int64   `json:"id"`
	Callsign     string  `json:"callsign"`
	Latitude     float64 `json:"latitude"`
	Longitude    float64 `json:"longitude"`
	City         string  `json:"city"`
	Group        string  `json:"group"`
	InternetNode string  `json:"internet_node"`
	Mode         string  `json:"mode"`
	Encode       string  `json:"encode"`
	Decode       string  `json:"decode"`
	Frequency    int64   `json:"frequency"`
	Offset       int64   `json:"offset"`
	Description  string  `json:"description"`
	Power        string  `json:"power"` // the power SOURCE (grid, battery), not watts
	Operational  int     `json:"operational"`
	Restriction  string  `json:"restriction"`
}

// HearHam imports the HearHam list (US rows: the trip planner is US-only,
// and the city text is how HearHam says where a row is).
func (f Fetcher) HearHam(ctx context.Context) ([]Repeater, SourceInfo, error) {
	info := HearHamInfo
	path := filepath.Join(f.CacheDir, "hearham", "repeaters_v1.json")
	if err := f.get(ctx, HearHamURL, path, nil, ""); err != nil {
		return nil, info, err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, info, err
	}
	var rows []hearHamRow
	if err := json.Unmarshal(b, &rows); err != nil {
		return nil, info, fmt.Errorf("hearham: %w", err)
	}
	info.Fetched = modTime(path)
	var out []Repeater
	for _, h := range rows {
		if r, ok := hearHamRepeater(h, info.Fetched); ok {
			out = append(out, r)
		}
	}
	return out, info, nil
}

var (
	trailingState = regexp.MustCompile(`,\s*([A-Za-z][A-Za-z .]+?)\s*(?:,?\s*(?:USA|US|United States))?\s*$`)
	trailingAbbr  = regexp.MustCompile(`\s([A-Z]{2})(?:\s+(?:USA|US))?\s*$`)
)

// hearHamState finds the US state in HearHam's free-text city ("Charleston,
// WV USA", "Fresno, California", "Spokane, WA", and without the comma
// "Mount Davis PA").
func hearHamState(city string) (place, state string) {
	if m := trailingState.FindStringSubmatchIndex(city); m != nil {
		if st := StateAbbr(city[m[2]:m[3]]); st != "" {
			return strings.TrimSpace(city[:m[0]]), st
		}
	}
	if m := trailingAbbr.FindStringSubmatchIndex(city); m != nil {
		if st := StateAbbr(city[m[2]:m[3]]); st != "" {
			return strings.TrimSpace(city[:m[0]]), st
		}
	}
	return city, ""
}

func hearHamRepeater(h hearHamRow, fetched time.Time) (Repeater, bool) {
	place, st := hearHamState(h.City)
	if st == "" || h.Frequency <= 0 || !AmateurBand(h.Frequency) {
		return Repeater{}, false
	}
	r := Repeater{OutputHz: h.Frequency, InputHz: h.Frequency + h.Offset, Call: strings.ToUpper(strings.TrimSpace(h.Callsign)),
		City: place, State: st, Country: "US", Status: "on-air", Use: "open", LocPrecision: "approx"}
	r.ID = SrcHearHam + ":" + strconv.FormatInt(h.ID, 10)
	r.Sources = []SourceRef{{Source: SrcHearHam, ID: strconv.FormatInt(h.ID, 10), Fetched: fetched,
		URL: "https://hearham.com/repeaters/" + strconv.FormatInt(h.ID, 10)}}
	if h.Latitude != 0 || h.Longitude != 0 {
		r.Lat, r.Lon, r.HasLoc = h.Latitude, h.Longitude, true
	} else {
		r.LocPrecision = "none"
	}
	if h.Operational == 0 {
		r.Status = "off-air"
	}
	switch rs := strings.ToLower(strings.TrimSpace(h.Restriction)); {
	case rs == "":
	case strings.Contains(rs, "closed"):
		r.Use = "closed"
	case strings.Contains(rs, "private"):
		r.Use = "private"
	default:
		r.Use = "open"
		r.Notes = "restriction: " + h.Restriction
	}
	r.Modes, r.Analog, r.Narrow = ParseModes(h.Mode)
	var notes []string
	if t, ok := ParseTone(h.Encode); ok {
		r.ToneEncode = t
	} else {
		notes = append(notes, "encode as listed: "+strings.TrimSpace(h.Encode))
	}
	if t, ok := ParseTone(h.Decode); ok {
		r.ToneDecode = t
	} else {
		notes = append(notes, "decode as listed: "+strings.TrimSpace(h.Decode))
	}
	if g := strings.TrimSpace(h.Group); g != "" {
		l := g
		if n := strings.TrimSpace(h.InternetNode); n != "" {
			l += " " + n
		}
		r.Linked = []string{l}
	}
	if p := strings.TrimSpace(h.Power); p != "" && p != "unknown" {
		notes = append(notes, "power source: "+p)
	}
	if d := strings.TrimSpace(h.Description); d != "" {
		notes = append(notes, strings.Join(strings.Fields(d), " "))
	}
	if r.Notes != "" {
		notes = append([]string{r.Notes}, notes...)
	}
	r.Notes = strings.Join(notes, "; ")
	return r, true
}

// ---------------------------------------------------------------- OpenStreetMap

// OverpassURL is the public Overpass API instance.
const OverpassURL = "https://overpass-api.de/api/interpreter"

// OSMInfo: OpenStreetMap data is © OpenStreetMap contributors under the
// ODbL 1.0: free to use with attribution; a database derived from it that
// is shared publicly must be offered under the ODbL too.
var OSMInfo = SourceInfo{URL: "https://www.openstreetmap.org/copyright", Licence: "ODbL 1.0",
	Terms:       "© OpenStreetMap contributors, Open Database Licence 1.0: attribution required; a publicly shared derived database must also be ODbL (share-alike).",
	Attribution: "© OpenStreetMap contributors", Redistribute: true}

// osmQuery finds amateur repeaters mapped in the US: nodes, ways and
// relations tagged as repeaters, or as amateur radio sites carrying
// repeater frequency tags.
const osmQuery = `[out:json][timeout:180];
area["ISO3166-1"="US"][admin_level=2]->.us;
(
  nwr["communication:amateur_radio:repeater"](area.us);
  nwr["communication:amateur_radio:repeater:frequency_out"](area.us);
);
out center tags;`

type osmElem struct {
	Type   string                      `json:"type"`
	ID     int64                       `json:"id"`
	Lat    float64                     `json:"lat"`
	Lon    float64                     `json:"lon"`
	Center *struct{ Lat, Lon float64 } `json:"center"`
	Tags   map[string]string           `json:"tags"`
}

// OSM imports repeaters from OpenStreetMap through Overpass.
func (f Fetcher) OSM(ctx context.Context) ([]Repeater, SourceInfo, error) {
	info := OSMInfo
	path := filepath.Join(f.CacheDir, "osm", "us_repeaters.json")
	if err := f.get(ctx, OverpassURL, path, nil, "data="+url.QueryEscape(osmQuery)); err != nil {
		return nil, info, err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, info, err
	}
	var res struct {
		Elements []osmElem `json:"elements"`
	}
	if err := json.Unmarshal(b, &res); err != nil {
		return nil, info, fmt.Errorf("overpass: %w", err)
	}
	info.Fetched = modTime(path)
	var out []Repeater
	for _, e := range res.Elements {
		if r, ok := osmRepeater(e, info.Fetched); ok {
			out = append(out, r)
		}
	}
	return out, info, nil
}

// osmFreq reads a frequency tag in Hz or MHz ("145350000", "146.685",
// "146.685 MHz"); only values inside an amateur band count.
func osmFreq(s string) int64 {
	s = strings.TrimSpace(strings.TrimSuffix(strings.TrimSuffix(strings.ToLower(strings.TrimSpace(s)), "mhz"), "hz"))
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || v <= 0 {
		return 0
	}
	hz := int64(math.Round(v))
	if v < 10_000 { // MHz
		hz = int64(math.Round(v*1e4)) * 100
	}
	if !AmateurBand(hz) {
		return 0
	}
	return hz
}

// osmShift reads a shift in Hz or MHz ("-600000", "-0.6", "+5 MHz").
func osmShift(s string) (int64, bool) {
	s = strings.TrimSpace(strings.TrimSuffix(strings.ToLower(strings.TrimSpace(s)), "mhz"))
	v, err := strconv.ParseFloat(strings.ReplaceAll(s, " ", ""), 64)
	if err != nil {
		return 0, false
	}
	if math.Abs(v) < 100 { // MHz
		return int64(math.Round(v*1e4)) * 100, true
	}
	return int64(math.Round(v)), true
}

func osmRepeater(e osmElem, fetched time.Time) (Repeater, bool) {
	t := e.Tags
	const p = "communication:amateur_radio:repeater:"
	out := osmFreq(t[p+"frequency_out"])
	if out == 0 {
		return Repeater{}, false
	}
	r := Repeater{OutputHz: out, InputHz: out, Call: strings.ToUpper(strings.TrimSpace(t["communication:amateur_radio:callsign"])),
		City: t["addr:city"], State: StateAbbr(t["addr:state"]), Country: "US", Site: t["name"],
		Status: "unknown", Use: "unknown", LocPrecision: "site", HasLoc: true}
	if in := osmFreq(t[p+"frequency_in"]); in > 0 {
		r.InputHz = in
	} else if sh, ok := osmShift(t[p+"shift"]); ok {
		r.InputHz = out + sh
	}
	r.Lat, r.Lon = e.Lat, e.Lon
	if e.Center != nil {
		r.Lat, r.Lon = e.Center.Lat, e.Center.Lon
	}
	id := e.Type + "/" + strconv.FormatInt(e.ID, 10)
	r.ID = SrcOSM + ":" + id
	r.Sources = []SourceRef{{Source: SrcOSM, ID: id, Fetched: fetched, URL: "https://www.openstreetmap.org/" + id}}
	var notes []string
	for _, k := range []string{"ctcss", "toneburst"} {
		if v := t[p+k]; v != "" && r.ToneEncode == nil {
			if tn, ok := ParseTone(v); ok {
				r.ToneEncode = tn
			} else {
				notes = append(notes, k+" as tagged: "+v)
			}
		}
	}
	if v := t[p+"dcs"]; v != "" && r.ToneEncode == nil {
		if tn, ok := ParseTone("D" + strings.TrimPrefix(strings.ToUpper(v), "D")); ok {
			r.ToneEncode = tn
		}
	}
	// Modulation is free text or an ITU emission designator: 16K0F3E /
	// 20K0F3E are wide FM voice, 11K0F3E narrow.
	mod := strings.ToUpper(t[p+"modulation"])
	switch {
	case strings.HasSuffix(mod, "F3E"):
		r.Modes, r.Analog = []string{ModeFM}, true
		if bw, err := strconv.ParseFloat(strings.Split(mod, "K")[0], 64); err == nil && bw < 14 {
			r.Narrow = true
		}
	case mod != "":
		r.Modes, r.Analog, r.Narrow = ParseModes(mod)
	default:
		notes = append(notes, "mode not tagged")
	}
	if h, err := strconv.ParseFloat(strings.TrimSuffix(strings.TrimSpace(t["height"]), " m"), 64); err == nil && h > 0 && h < 700 {
		r.AntennaAGLm = h // the structure's height: the antenna is at or below it
		notes = append(notes, fmt.Sprintf("structure %.0f m tall", h))
	}
	if pw := t[p+"power"]; pw != "" {
		if w, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimSuffix(strings.ToUpper(pw), "W")), 64); err == nil && w > 0 {
			notes = append(notes, fmt.Sprintf("transmitter %g W", w))
		}
	}
	if op := t[p+"operator"]; op != "" {
		notes = append(notes, "operator "+op)
	} else if op := t["operator"]; op != "" {
		notes = append(notes, "site operator "+op)
	}
	r.Notes = strings.Join(notes, "; ")
	return r, true
}

// ---------------------------------------------------------------- coordinator CSV

// Coordinator is a frequency coordinator's published list in the ARRL
// field layout (BAND, OUTPUT, INPUT, STATE, LOCATION, CALLSIGN, …, as the
// Utah VHF Society documents at utahvhfs.org/raw_dat.html).
type Coordinator struct {
	Name  string // short id, the source becomes "coordinator:<name>"
	URL   string
	Info  SourceInfo
	State string // two-letter, for rows that omit it
}

// Coordinators that publish an open list. Only Utah was found: SERA (WV,
// VA, KY, TN, the Carolinas, Georgia…) keeps its database behind the UCS
// coordinator login, and TMARC (MD/DC/northern VA) publishes none.
var Coordinators = []Coordinator{{
	Name: "uvhfs", URL: "https://utahvhfs.org/rptrraw.txt", State: "UT",
	Info: SourceInfo{URL: "https://utahvhfs.org/raw_dat.html", Licence: "public listing (no licence stated)",
		Terms:       `Utah VHF Society raw data: "contains all information that is considered to be public"; every row is marked for public availability. UVHFS recommends showing only rows Active = Y as on the air. No licence stated: use with credit.`,
		Attribution: "Utah VHF Society (frequency coordinator for Utah)", Redistribute: false},
}}

// Coordinator imports one coordinator's CSV.
func (f Fetcher) Coordinator(ctx context.Context, c Coordinator) ([]Repeater, SourceInfo, error) {
	info := c.Info
	src := SrcCoordinator + ":" + c.Name
	path := filepath.Join(f.CacheDir, "coordinator", c.Name+".csv")
	if err := f.get(ctx, c.URL, path, nil, ""); err != nil {
		return nil, info, err
	}
	fh, err := os.Open(path)
	if err != nil {
		return nil, info, err
	}
	defer fh.Close()
	info.Fetched = modTime(path)
	rows, err := parseARRLCSV(fh, src, c.State, info.Fetched)
	return rows, info, err
}

// ARRL layout field names (UVHFS spells a few differently; both are read).
var arrlFields = strings.Split("BAND,OUTPUT,INPUT,STATE,LOCATION,CALL,SPONSOR,SOURCE,GEOG_AREA,COORDINATED,OPEN,CLOSED,BILINGUAL,EXPERIMENTAL,LITZ,TONE,CTCSS_IN,CTCSS_OUT,DCS,DCS_CODE,DTMF,REMOTE_BASE,SNP,AUTOPATCH,PATCH_SEQ,CLOSED_PATCH,EMERG_POWER,EMERG_SUN,EMERG_WIND,LINKED,LINKED_FREQ,PORTABLE,RACES,ARES,WIDE_AREA,LAW,LAW_DTMF,WEATHER,WEATHER_DTMF,LATITUDE,LONGITUDE", ",")

func parseARRLCSV(r io.Reader, src, defState string, fetched time.Time) ([]Repeater, error) {
	cr := csv.NewReader(r)
	cr.FieldsPerRecord = -1
	cr.LazyQuotes = true
	head, err := cr.Read()
	if err != nil {
		return nil, err
	}
	col := map[string]int{}
	if strings.EqualFold(strings.TrimSpace(head[0]), "BAND") {
		for i, h := range head {
			col[strings.ToUpper(strings.TrimSpace(h))] = i
		}
	} else { // headerless: the documented order
		for i, h := range arrlFields {
			col[h] = i
		}
	}
	get := func(rec []string, names ...string) string {
		for _, n := range names {
			if i, ok := col[n]; ok && i < len(rec) {
				// UVHFS is Latin-1; only ASCII matters in these fields.
				return strings.TrimSpace(strings.ToValidUTF8(rec[i], ""))
			}
		}
		return ""
	}
	var out []Repeater
	ids := map[string]int{}
	for {
		rec, err := cr.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return out, err
		}
		o, in := hzFromMHz(get(rec, "OUTPUT")), hzFromMHz(get(rec, "INPUT"))
		if o == 0 || in == 0 || o == in || !AmateurBand(o) {
			continue // beacons, simplex and packet rows: not repeaters
		}
		call := strings.ToUpper(get(rec, "CALLSIGN", "CALL"))
		st := StateAbbr(get(rec, "STATE"))
		if st == "" {
			st = defState
		}
		// Stable across refreshes (a row number is not): call and output,
		// with a counter only for a true duplicate.
		id := call + "-" + fmtMHz(o)
		if ids[id]++; ids[id] > 1 {
			id += fmt.Sprintf("-%d", ids[id])
		}
		r := Repeater{ID: src + ":" + id, OutputHz: o, InputHz: in, Call: call, City: get(rec, "LOCATION"), State: st, Country: "US",
			Site: get(rec, "SITE NAME", "SITE_NAME"), Modes: []string{ModeFM}, Analog: true, Status: "unknown", Use: "unknown", LocPrecision: "none"}
		upd := parseDate(get(rec, "UPDATE"))
		r.Sources = []SourceRef{{Source: src, ID: id, Updated: upd, Fetched: fetched}}
		lat, e1 := strconv.ParseFloat(get(rec, "LATITUDE"), 64)
		lon, e2 := strconv.ParseFloat(get(rec, "LONGITUDE"), 64)
		if e1 == nil && e2 == nil && lat != 0 && lon != 0 {
			if lon > 0 { // some lists write west longitude positive
				lon = -lon
			}
			r.Lat, r.Lon, r.HasLoc, r.LocPrecision = lat, lon, true, "site"
		}
		var notes []string
		if v := get(rec, "CTCSS_IN"); v != "" {
			if t, ok := ParseTone(v); ok {
				r.ToneEncode = t
			} else {
				notes = append(notes, "CTCSS in as listed: "+v)
			}
		}
		if v := get(rec, "CTCSS_OUT"); v != "" {
			if t, ok := ParseTone(v); ok {
				r.ToneDecode = t
			}
		}
		if strings.EqualFold(get(rec, "DCS"), "Y") {
			if t, ok := ParseTone("D" + get(rec, "DCS_CODE")); ok {
				r.ToneEncode, r.ToneDecode = t, t
			} else {
				notes = append(notes, "DCS code as listed: "+get(rec, "DCS_CODE"))
			}
		}
		switch {
		case strings.EqualFold(get(rec, "CLOSED"), "Y"):
			r.Use = "closed"
		case strings.EqualFold(get(rec, "OPEN"), "Y"):
			r.Use = "open"
		}
		// UVHFS Active: Y on the air; P proposed (coordinated, not built);
		// T temporarily off; N not on the air.
		switch strings.ToUpper(get(rec, "ACTIVE")) {
		case "Y":
			r.Status = "on-air"
		case "T", "N":
			r.Status = "off-air"
		case "P":
			r.Status = "off-air"
			notes = append(notes, "proposed (coordinated, not yet on the air)")
		}
		if ft, err := strconv.ParseFloat(get(rec, "AMSL_FEET"), 64); err == nil && ft > 0 {
			r.AntennaAMSLm = math.Round(ft*0.3048*10) / 10
		}
		if erp, err := strconv.ParseFloat(get(rec, "ERP"), 64); err == nil && erp > 0 {
			r.ERPW = erp
		}
		if w, err := strconv.ParseFloat(get(rec, "TX_POWER"), 64); err == nil && w > 0 {
			notes = append(notes, fmt.Sprintf("transmitter %g W", w))
		}
		if strings.EqualFold(get(rec, "LINKED"), "Y") {
			l := "linked"
			if v := get(rec, "LINK_FREQ", "LINKED_FREQ"); v != "" {
				l = "linked: " + v
			}
			r.Linked = append(r.Linked, l)
		}
		if v := get(rec, "INTERNET_LINK"); v != "" {
			r.Linked = append(r.Linked, v)
		}
		if v := get(rec, "NOTES"); v != "" {
			notes = append(notes, v)
		}
		if v := get(rec, "SPONSOR"); v != "" {
			notes = append(notes, "sponsor "+v)
		}
		r.Notes = strings.Join(notes, "; ")
		out = append(out, r)
	}
	return out, nil
}

func parseDate(s string) time.Time {
	for _, l := range []string{"1/2/2006", "01/02/2006", "2006-01-02", "2006-01-02 15:04:05"} {
		if t, err := time.Parse(l, strings.TrimSpace(s)); err == nil {
			return t
		}
	}
	return time.Time{}
}

// ---------------------------------------------------------------- RepeaterBook

// RepeaterBook's export API (repeaterbook.com/wiki/doku.php?id=api,
// checked 2026-10-24): approved, token-based access only — an app token in
// X-RB-App-Token and an identifying User-Agent "name/version (+url; email)"
// registered with the token; US queries by state_id (two-digit FIPS);
// replies capped at 3500 rows; HTTP 429 with Retry-After means stop.
//
// Their terms: data "limited to personal or otherwise expressly approved
// use"; programming clients "may cache only the minimum data reasonably
// needed for the approved workflow" and may not redistribute it "as a
// standalone feed, bulk export, public API, or reusable database"; bulk
// extraction, mirroring and offline bundling need written permission;
// public-facing use must credit and link RepeaterBook.com.
var RepeaterBookInfo = SourceInfo{URL: "https://www.repeaterbook.com/wiki/doku.php?id=api", Licence: "proprietary; approved token required",
	Terms:       "RepeaterBook export API: approved app token (X-RB-App-Token) and registered User-Agent with contact email required. Personal/approved use only; cache only what the approved workflow needs; no redistribution, mirroring, bulk extraction or offline bundling without written permission. Credit and link RepeaterBook.com.",
	Attribution: "Data courtesy of RepeaterBook.com", Redistribute: false}

// ErrNoToken means RepeaterBook was not configured.
var ErrNoToken = errors.New("not configured: needs a RepeaterBook app token (apply at repeaterbook.com/api/token_request.php)")

// RepeaterBook is a client for the export API.
type RepeaterBook struct {
	Token     string
	UserAgent string // must be the one registered with the token, with a contact email
	Fetcher
}

// RepeaterBookUA builds the User-Agent RepeaterBook asks for.
func RepeaterBookUA(contact string) string {
	return "SpectraNode/1.0 (+https://github.com/sworrl/spectranode; " + contact + ")"
}

// StateRows fetches (or reads the cached) export for one US state, as raw
// rows, and when they were fetched.
func (rb RepeaterBook) StateRows(ctx context.Context, state string) ([]map[string]any, time.Time, error) {
	if rb.Token == "" {
		return nil, time.Time{}, ErrNoToken
	}
	if !strings.Contains(rb.UserAgent, "@") {
		return nil, time.Time{}, errors.New("repeaterbook: the User-Agent must carry a contact email (their API policy)")
	}
	fips := StateFIPS(state)
	if fips == "" {
		return nil, time.Time{}, fmt.Errorf("repeaterbook: unknown US state %q", state)
	}
	q := url.Values{"state_id": {fips}}
	path := filepath.Join(rb.CacheDir, "repeaterbook", StateAbbr(state)+".json")
	f := rb.Fetcher
	f.UserAgent = rb.UserAgent
	err := f.get(ctx, "https://www.repeaterbook.com/api/export.php?"+q.Encode(), path, map[string]string{"X-RB-App-Token": rb.Token}, "")
	var he *HTTPError
	if errors.As(err, &he) && he.Status == 429 {
		return nil, time.Time{}, fmt.Errorf("repeaterbook: rate limited (Retry-After %q); stopping as their policy requires", he.RetryAfter)
	}
	if err != nil {
		return nil, time.Time{}, err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, time.Time{}, err
	}
	var res struct {
		Count   int              `json:"count"`
		Results []map[string]any `json:"results"`
	}
	if err := json.Unmarshal(b, &res); err != nil {
		os.Remove(path) // an error page cached as data would stick for MaxAge
		return nil, time.Time{}, fmt.Errorf("repeaterbook %s: %w", state, err)
	}
	if res.Count >= 3500 {
		f.logf("repeaterbook %s: %d rows, at the API's 3500 cap; the list may be cut short", state, res.Count)
	}
	return res.Results, modTime(path), nil
}

// States imports the given states. It stops at the first error (a 429
// especially) and returns what it has.
func (rb RepeaterBook) States(ctx context.Context, states []string) ([]Repeater, SourceInfo, error) {
	info := RepeaterBookInfo
	var out []Repeater
	for i, s := range states {
		rows, fetched, err := rb.StateRows(ctx, s)
		if err != nil {
			return out, info, err
		}
		if fetched.After(info.Fetched) {
			info.Fetched = fetched
		}
		for _, row := range rows {
			if r, ok := RepeaterBookRow(row, fetched); ok {
				out = append(out, r)
			}
		}
		if i < len(states)-1 {
			time.Sleep(2 * time.Second) // unpublished limits: be slow
		}
	}
	return out, info, nil
}

// Str reads a RepeaterBook field that may be a string or a number.
func Str(m map[string]any, k string) string {
	switch v := m[k].(type) {
	case string:
		return strings.TrimSpace(v)
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case bool:
		if v {
			return "1"
		}
		return "0"
	}
	return ""
}

func yes(m map[string]any, k string) bool {
	v := strings.ToLower(Str(m, k))
	return v == "yes" || v == "1" || v == "true"
}

// RepeaterBookRow converts one export row (field names as their API
// returns them: "State ID", "Rptr ID", "Frequency", "Input Freq", "PL",
// "TSQ", "Lat", "Long", "Precise", "Use", "Operational Status",
// "FM Analog", "FM Bandwidth", "Last Update", …).
func RepeaterBookRow(m map[string]any, fetched time.Time) (Repeater, bool) {
	out, in := hzFromMHz(Str(m, "Frequency")), hzFromMHz(Str(m, "Input Freq"))
	if out == 0 {
		return Repeater{}, false
	}
	if in == 0 {
		in = out
	}
	id := Str(m, "State ID") + "-" + Str(m, "Rptr ID")
	r := Repeater{ID: SrcRepeaterBook + ":" + id, OutputHz: out, InputHz: in, Call: strings.ToUpper(Str(m, "Callsign")),
		City: Str(m, "Nearest City"), State: StateAbbr(Str(m, "State")), Country: Str(m, "Country"), Site: Str(m, "Landmark"),
		Status: "unknown", Use: "unknown", LocPrecision: "none"}
	r.Sources = []SourceRef{{Source: SrcRepeaterBook, ID: id, Updated: parseDate(Str(m, "Last Update")), Fetched: fetched,
		URL: "https://www.repeaterbook.com/repeaters/details.php?state_id=" + Str(m, "State ID") + "&ID=" + Str(m, "Rptr ID")}}
	lat, e1 := strconv.ParseFloat(Str(m, "Lat"), 64)
	lon, e2 := strconv.ParseFloat(Str(m, "Long"), 64)
	if e1 == nil && e2 == nil && (lat != 0 || lon != 0) {
		r.Lat, r.Lon, r.HasLoc, r.LocPrecision = lat, lon, true, "approx"
		if yes(m, "Precise") {
			r.LocPrecision = "site"
		}
	}
	var notes []string
	if t, ok := ParseTone(Str(m, "PL")); ok {
		r.ToneEncode = t
	} else {
		notes = append(notes, "PL as listed: "+Str(m, "PL"))
	}
	if t, ok := ParseTone(Str(m, "TSQ")); ok {
		r.ToneDecode = t
	}
	switch strings.ToLower(Str(m, "Operational Status")) {
	case "on-air":
		r.Status = "on-air"
	case "off-air":
		r.Status = "off-air"
	case "testing reduced":
		r.Status = "testing"
	}
	switch strings.ToUpper(Str(m, "Use")) {
	case "OPEN":
		r.Use = "open"
	case "CLOSED":
		r.Use = "closed"
	case "PRIVATE":
		r.Use = "private"
	}
	if yes(m, "FM Analog") {
		r.Modes, r.Analog = append(r.Modes, ModeFM), true
		if bw, err := strconv.ParseFloat(strings.TrimSuffix(Str(m, "FM Bandwidth"), " kHz"), 64); err == nil && bw > 0 && bw <= 12.5 {
			r.Narrow = true
		}
	}
	for k, mode := range map[string]string{"DMR": ModeDMR, "D-Star": ModeDSTAR, "System Fusion": ModeFusion, "APCO P-25": ModeP25, "NXDN": ModeNXDN, "M17": ModeM17, "Tetra": ModeTETRA} {
		if yes(m, k) {
			r.Modes = append(r.Modes, mode)
		}
	}
	sortStrings(r.Modes)
	for _, k := range []string{"AllStar Node", "EchoLink Node", "IRLP Node", "Wires Node"} {
		if v := Str(m, k); v != "" && v != "0" {
			r.Linked = append(r.Linked, strings.TrimSuffix(k, " Node")+" "+v)
		}
	}
	if v := Str(m, "Notes"); v != "" {
		notes = append(notes, v)
	}
	r.Notes = strings.Join(notes, "; ")
	return r, true
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}
