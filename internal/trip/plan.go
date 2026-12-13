package trip

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/sworrl/spectranode/internal/freqdb"
	"github.com/sworrl/spectranode/internal/reach"
	"github.com/sworrl/spectranode/internal/repeaters"
	"github.com/sworrl/spectranode/internal/terrain"
)

// Prefs shapes the plan. Pointers are "default true" switches.
type Prefs struct {
	Modes          []string `json:"modes,omitempty"` // only "FM" (wide and narrow) is programmable on these radios
	IncludeSimplex *bool    `json:"include_simplex,omitempty"`
	IncludeNOAA    *bool    `json:"include_noaa,omitempty"`
	IncludeFRS     bool     `json:"include_frs,omitempty"` // receive-only: these radios are not Part 95 certified
	MaxChannels    int      `json:"max_channels,omitempty"`
	OpenOnly       *bool    `json:"open_only,omitempty"`
	IncludeOffAir  bool     `json:"include_off_air,omitempty"`
	Sort           string   `json:"sort,omitempty"`          // reach (default), distance, along_route
	FetchTerrain   bool     `json:"fetch_terrain,omitempty"` // download missing DEM tiles now (else cached only)
	EncodeOnly     bool     `json:"encode_only,omitempty"`   // never set tone squelch, only the transmit tone
}

func on(b *bool) bool { return b == nil || *b }

// Request is the body of POST /api/trip/plan.
type Request struct {
	Area  Area  `json:"area"`
	Radio Radio `json:"radio"`
	Prefs Prefs `json:"prefs"`
}

// Channel is one memory, in the vocabulary the radio programmer (and
// CHIRP) uses: Duplex "", "+", "-", "split" or "off" (transmit inhibited);
// ToneMode "", "Tone" (send CTCSS), "TSQL" (send and require CTCSS), "DTCS"
// (DCS both ways) or "Cross" with CrossMode such as "Tone->Tone".
type Channel struct {
	Slot      int     `json:"slot"`
	Name      string  `json:"name"`
	Kind      string  `json:"kind"` // repeater, simplex, noaa, frs
	RxHz      int64   `json:"rx_hz"`
	TxHz      int64   `json:"tx_hz,omitempty"` // 0 with Duplex "off"
	Duplex    string  `json:"duplex"`
	OffsetHz  int64   `json:"offset_hz,omitempty"`
	ToneMode  string  `json:"tone_mode"`
	CrossMode string  `json:"cross_mode,omitempty"`
	CTCSSTx   float64 `json:"ctcss_tx,omitempty"` // CHIRP rtone
	CTCSSRx   float64 `json:"ctcss_rx,omitempty"` // CHIRP ctone
	DCSTx     string  `json:"dcs_tx,omitempty"`
	DCSRx     string  `json:"dcs_rx,omitempty"`
	DCSPol    string  `json:"dcs_polarity,omitempty"` // CHIRP "NN", "NR", "RN", "RR" (tx, rx)
	Mode      string  `json:"mode"`                   // FM (25 kHz) or NFM (12.5 kHz)
	Power     string  `json:"power"`                  // High or Low
	Comment   string  `json:"comment,omitempty"`
	Why       Why     `json:"why"`
}

// Why explains a pick.
type Why struct {
	Summary      string                            `json:"summary"`
	RepeaterID   string                            `json:"repeater_id,omitempty"`
	Call         string                            `json:"call,omitempty"`
	Place        string                            `json:"place,omitempty"`
	DistKm       float64                           `json:"dist_km,omitempty"`
	AlongKm      *float64                          `json:"along_route_km,omitempty"`
	From         string                            `json:"reach_from,omitempty"`
	Reach        *reach.Result                     `json:"reach,omitempty"`
	Sources      []repeaters.SourceRef             `json:"sources,omitempty"`
	Updated      string                            `json:"last_updated,omitempty"` // the newest date a source gives for the listing itself
	Fetched      string                            `json:"fetched,omitempty"`      // when we last downloaded it
	Conflicts    map[string][]repeaters.FieldValue `json:"conflicts,omitempty"`
	LocPrecision string                            `json:"loc_precision,omitempty"`
	Notes        []string                          `json:"notes,omitempty"`
}

// Skip is a candidate that was not programmed.
type Skip struct {
	ID       string  `json:"id"`
	Call     string  `json:"call,omitempty"`
	OutputHz int64   `json:"output_hz"`
	DistKm   float64 `json:"dist_km"`
	Reason   string  `json:"reason"`
}

// Plan is the answer.
type Plan struct {
	Area      Area           `json:"area"`
	Radio     Radio          `json:"radio"`
	Prefs     Prefs          `json:"prefs"`
	Slots     int            `json:"slots"`
	Channels  []Channel      `json:"channels"`
	Skipped   []Skip         `json:"skipped"`
	SkipCount map[string]int `json:"skip_counts"`
	Terrain   TerrainState   `json:"terrain"`
	Budget    reach.Budget   `json:"budget"`
	Data      []DataSource   `json:"data"`
	Notes     []string       `json:"notes"`
}

// TerrainState says how much of the area's DEM was on hand.
type TerrainState struct {
	TilesHave int    `json:"tiles_have"`
	TilesNeed int    `json:"tiles_need"`
	Known     int    `json:"paths_known"`
	Unknown   int    `json:"paths_unknown"`
	Source    string `json:"source"`
}

// DataSource is one dataset behind the plan.
type DataSource struct {
	Name        string `json:"name"`
	Count       int    `json:"count"`
	Fetched     string `json:"fetched,omitempty"`
	Licence     string `json:"licence,omitempty"`
	Attribution string `json:"attribution,omitempty"`
}

// Planner holds what plans are made from.
type Planner struct {
	Repeaters   *repeaters.Store
	NWR         func() []freqdb.Signal
	DEM         *terrain.DEM // the cache; Offline is honoured unless FetchTerrain
	StateBounds func(string) ([4]float64, bool)
	Budget      reach.Budget
}

// candidates beyond this many (nearest first) are not terrain-assessed
// individually: a plan has at most a few hundred slots anyway.
const maxAssessed = 600

type cand struct {
	r      repeaters.Repeater
	dist   float64 // from the reference point / route
	along  float64
	hasRef bool
	ref    pt
	refWhy string
	res    reach.Result
	score  float64
	tier   int // 0 likely/marginal, 1 unknown, 2 unlikely
}

// Plan builds a channel plan. Deterministic for the same data and request.
func (p *Planner) Plan(ctx context.Context, req Request) (*Plan, error) {
	ar, err := req.Area.parse()
	if err != nil {
		return nil, err
	}
	radio, err := req.Radio.resolve()
	if err != nil {
		return nil, err
	}
	pr := req.Prefs
	if pr.Sort == "" {
		pr.Sort = "reach"
	}
	if pr.Sort != "reach" && pr.Sort != "distance" && pr.Sort != "along_route" {
		return nil, fmt.Errorf("prefs.sort must be reach, distance or along_route")
	}
	if pr.Sort == "along_route" && ar.kind != "route" {
		return nil, errors.New("prefs.sort along_route needs area.route")
	}
	for _, m := range pr.Modes {
		if u := strings.ToUpper(m); u != "FM" && u != "NFM" {
			return nil, fmt.Errorf("prefs.modes: %q is not programmable on %s (analog FM only)", m, radio.Model)
		}
	}
	if ar.kind == "state" {
		b, ok := [4]float64{}, false
		if p.StateBounds != nil {
			b, ok = p.StateBounds(ar.state)
		}
		if !ok {
			return nil, fmt.Errorf("no extent known for %s yet (the licence database is still loading)", ar.state)
		}
		ar.bbox = b
		ar.center = pt{(b[0] + b[2]) / 2, (b[1] + b[3]) / 2}
	}
	slots := radio.Slots
	if pr.MaxChannels > 0 && pr.MaxChannels < slots {
		slots = pr.MaxChannels
	}
	budget := p.Budget
	if budget == (reach.Budget{}) {
		budget = reach.DefaultBudget()
	}
	budget.HandheldTxDBm, budget.LowPowerDBm = dBm(radio.HighW), dBm(radio.LowW)
	budget.HandheldGainDBi, budget.HandheldSensDBm = radio.AntGainD, radio.SensDBm

	plan := &Plan{Area: req.Area, Radio: radio, Prefs: pr, Slots: slots, SkipCount: map[string]int{}, Budget: budget, Skipped: []Skip{}}
	skip := func(r repeaters.Repeater, d float64, why string) {
		plan.SkipCount[why]++
		if len(plan.Skipped) < 300 {
			plan.Skipped = append(plan.Skipped, Skip{ID: r.ID, Call: r.Call, OutputHz: r.OutputHz, DistKm: math.Round(d*10) / 10, Reason: why})
		}
	}

	// ---- candidates
	var elev terrain.Elevator
	if p.DEM != nil {
		elev = demView{p.DEM, !pr.FetchTerrain}
		have, need := p.DEM.Covered(ar.bbox[0], ar.bbox[1], ar.bbox[2], ar.bbox[3])
		plan.Terrain = TerrainState{TilesHave: have, TilesNeed: need, Source: terrain.Attribution}
	}
	hits := p.Repeaters.Search(repeaters.Query{Lat: ar.center.lat, Lon: ar.center.lon, Within: func(lat, lon float64) bool {
		return inBox(ar.grown(1), pt{lat, lon})
	}})
	var cs []cand
	for _, h := range hits {
		r := h.Repeater
		at := pt{r.Lat, r.Lon}
		if !ar.contains(at, r.State) {
			continue
		}
		c := cand{r: r}
		if q, why, ok := ar.refPoint(at); ok {
			c.ref, c.refWhy, c.hasRef = q, why, true
			c.dist = km(q, at)
		} else {
			c.dist = km(ar.center, at)
		}
		if ar.kind == "route" {
			_, _, c.along = ar.nearestOnRoute(at)
		}
		switch {
		case !r.Analog:
			skip(r, c.dist, "digital only ("+strings.Join(r.Modes, "/")+"): not programmable on "+radio.Model)
		case !radio.covers(r.OutputHz) || !radio.covers(r.InputHz):
			skip(r, c.dist, fmt.Sprintf("outside %s's bands", radio.Model))
		case r.Status == "off-air" && !pr.IncludeOffAir:
			skip(r, c.dist, "off the air (per source)")
		case on(pr.OpenOnly) && (r.Use == "closed" || r.Use == "private"):
			skip(r, c.dist, r.Use+" (open_only)")
		default:
			cs = append(cs, c)
		}
	}
	// ---- reach, nearest first so the cap drops the far ones
	sort.SliceStable(cs, func(i, j int) bool { return lessCand(cs[i], cs[j], "distance") })
	for i := range cs {
		c := &cs[i]
		switch {
		case !c.hasRef:
			c.res = reach.Unknown(c.dist, "no position to judge from: give area.from for a state-wide plan")
		case elev == nil:
			c.res = reach.Unknown(c.dist, "no terrain model configured")
		case i >= maxAssessed:
			c.res = reach.Unknown(c.dist, "beyond the nearest "+fmt.Sprint(maxAssessed)+" candidates; not assessed")
		default:
			c.res = reach.Assess(ctx, elev, c.ref.lat, c.ref.lon, stationOf(c.r), budget)
		}
		if c.res.Status == "known" {
			plan.Terrain.Known++
			c.score = math.Min(c.res.DownMarginDB, c.res.UpMarginDB)
			if c.score >= reach.MarginalDB {
				c.tier = 0
			} else {
				c.tier = 2
			}
		} else {
			plan.Terrain.Unknown++
			c.tier = 1
		}
	}
	// ---- choose: by reach (or distance), dropping duplicate settings
	pick := "reach"
	if pr.Sort == "distance" {
		pick = "distance"
	}
	sort.SliceStable(cs, func(i, j int) bool { return lessCand(cs[i], cs[j], pick) })
	extras := p.extras(ar, radio, pr)
	repSlots := slots
	if len(extras) > 0 {
		// Calling and weather channels are few and always useful: they get
		// their slots first, up to half the radio.
		repSlots = max(slots-min(len(extras), slots/2), 0)
	}
	var chosen []cand
	seen := map[string]string{}
	for _, c := range cs {
		key := settingsKey(c.r, pr.EncodeOnly)
		if prev, dup := seen[key]; dup {
			skip(c.r, c.dist, "same frequencies and tones as "+prev)
			continue
		}
		if len(chosen) >= repSlots {
			skip(c.r, c.dist, "ranked below the slot limit")
			continue
		}
		seen[key] = label(c.r)
		chosen = append(chosen, c)
	}
	if pr.Sort == "along_route" {
		sort.SliceStable(chosen, func(i, j int) bool { return lessCand(chosen[i], chosen[j], "along_route") })
	}
	// ---- memories
	names := map[string]bool{}
	for _, c := range chosen {
		ch := repeaterChannel(c, radio, pr, names, ar.kind == "route")
		plan.Channels = append(plan.Channels, ch)
	}
	for _, e := range extras {
		if len(plan.Channels) >= slots {
			plan.Notes = append(plan.Notes, "dropped "+e.Name+": no slots left")
			continue
		}
		e.Name = uniqueName(e.Name, radio.NameLen, names)
		plan.Channels = append(plan.Channels, e)
	}
	for i := range plan.Channels {
		plan.Channels[i].Slot = i
	}
	if plan.Channels == nil {
		plan.Channels = []Channel{}
	}
	plan.Data = p.dataSources()
	plan.Notes = append(plan.Notes, p.notes(ar, plan, budget, pr)...)
	return plan, nil
}

// demView reads the DEM with Offline forced per request without
// mutating the shared cache's setting.
type demView struct {
	d       *terrain.DEM
	offline bool
}

func (v demView) Elevation(ctx context.Context, lat, lon float64) (float64, error) {
	if v.offline {
		return v.d.ElevationCached(ctx, lat, lon)
	}
	return v.d.Elevation(ctx, lat, lon)
}

func lessCand(a, b cand, by string) bool {
	switch by {
	case "reach":
		if a.tier != b.tier {
			return a.tier < b.tier
		}
		if a.tier != 1 && a.score != b.score {
			return a.score > b.score
		}
	case "along_route":
		if a.along != b.along {
			return a.along < b.along
		}
	}
	if a.dist != b.dist {
		return a.dist < b.dist
	}
	if a.r.OutputHz != b.r.OutputHz {
		return a.r.OutputHz < b.r.OutputHz
	}
	return a.r.ID < b.r.ID
}

func settingsKey(r repeaters.Repeater, encodeOnly bool) string {
	dec := r.ToneDecode.String()
	if encodeOnly {
		dec = ""
	}
	return fmt.Sprintf("%d/%d/%s/%s", r.OutputHz, r.InputHz, r.ToneEncode.String(), dec)
}

func label(r repeaters.Repeater) string {
	s := r.Call
	if s == "" {
		s = r.ID
	}
	return s + " " + strings.TrimSpace(r.City+" "+r.State)
}

// toneFields maps a repeater's tones onto the memory.
func toneFields(ch *Channel, enc, dec *repeaters.Tone, encodeOnly bool) {
	if encodeOnly {
		dec = nil
	}
	pol := func(t *repeaters.Tone) string {
		if t != nil && t.Polarity == "I" {
			return "R"
		}
		return "N"
	}
	switch {
	case enc == nil && dec == nil:
		ch.ToneMode = ""
	case enc != nil && dec == nil && enc.Kind == "ctcss":
		ch.ToneMode, ch.CTCSSTx = "Tone", enc.Hz
	case enc != nil && dec != nil && enc.Equal(dec) && enc.Kind == "ctcss":
		ch.ToneMode, ch.CTCSSTx, ch.CTCSSRx = "TSQL", enc.Hz, enc.Hz
	case enc != nil && dec != nil && enc.Equal(dec) && enc.Kind == "dcs":
		ch.ToneMode, ch.DCSTx, ch.DCSRx, ch.DCSPol = "DTCS", enc.Code, enc.Code, pol(enc)+pol(dec)
	default:
		ch.ToneMode = "Cross"
		kind := func(t *repeaters.Tone) string {
			switch {
			case t == nil:
				return ""
			case t.Kind == "dcs":
				return "DTCS"
			}
			return "Tone"
		}
		ch.CrossMode = kind(enc) + "->" + kind(dec)
		if enc != nil {
			if enc.Kind == "dcs" {
				ch.DCSTx = enc.Code
			} else {
				ch.CTCSSTx = enc.Hz
			}
		}
		if dec != nil {
			if dec.Kind == "dcs" {
				ch.DCSRx = dec.Code
			} else {
				ch.CTCSSRx = dec.Hz
			}
		}
		if ch.DCSTx != "" || ch.DCSRx != "" {
			ch.DCSPol = pol(enc) + pol(dec)
		}
	}
}

func bandDigit(hz int64) string {
	switch mhz := float64(hz) / 1e6; {
	case mhz >= 144 && mhz <= 148:
		return "2"
	case mhz >= 420 && mhz <= 450:
		return "7"
	case mhz >= 219 && mhz <= 225:
		return "1"
	}
	return "X"
}

// nameChars keeps what a Baofeng display can show.
func nameChars(s string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(s) {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == ' ' || r == '-' {
			b.WriteRune(r)
		}
	}
	return strings.TrimSpace(b.String())
}

// uniqueName trims to n characters and, on a clash, ends it with B, C, …
// (then numbers), replacing the tail if it has to.
func uniqueName(base string, n int, used map[string]bool) string {
	base = nameChars(base)
	if len(base) > n {
		base = strings.TrimSpace(base[:n])
	}
	name := base
	for i := 1; used[name] && i < 1000; i++ {
		suf := fmt.Sprint(i + 1)
		if i < 26 {
			suf = string(rune('A' + i))
		}
		cut := min(len(base), n-len(suf))
		name = base[:cut] + suf
	}
	used[name] = true
	return name
}

func repeaterChannel(c cand, radio Radio, pr Prefs, names map[string]bool, onRoute bool) Channel {
	r := c.r
	ch := Channel{Kind: "repeater", RxHz: r.OutputHz, TxHz: r.InputHz, Mode: "FM", Power: "High"}
	if r.Narrow {
		ch.Mode = "NFM"
	}
	switch off := r.InputHz - r.OutputHz; {
	case off == 0:
		ch.Duplex = ""
	case radio.covers(r.InputHz) && bandDigit(r.InputHz) == bandDigit(r.OutputHz) && abs(off) < 70_000_000:
		ch.Duplex, ch.OffsetHz = "-", -off
		if off > 0 {
			ch.Duplex, ch.OffsetHz = "+", off
		}
	default:
		ch.Duplex = "split"
	}
	toneFields(&ch, r.ToneEncode, r.ToneDecode, pr.EncodeOnly)
	// Name: the call; with a second machine of the same call, its band.
	base := r.Call
	if base == "" {
		base = r.City
	}
	if names[nameChars(base)] || len(nameChars(base)) == 0 {
		base = base + bandDigit(r.OutputHz)
	}
	ch.Name = uniqueName(base, radio.NameLen, names)
	if c.res.Status == "known" && c.res.LowPowerOK {
		ch.Power = "Low"
	}
	w := Why{RepeaterID: r.ID, Call: r.Call, Place: strings.TrimSpace(strings.Trim(r.City+", "+r.State, ", ")), DistKm: math.Round(c.dist*10) / 10,
		From: c.refWhy, Sources: r.Sources, LocPrecision: r.LocPrecision}
	res := c.res
	w.Reach = &res
	if r.InputHz == r.OutputHz && inRepeaterSubband(r.OutputHz) {
		w.Notes = append(w.Notes, "listed with no offset, but this is a repeater output segment of the band plan (2 m usually ±600 kHz, 70 cm ±5 MHz): the source may be missing the offset; programmed as listed")
	}
	if r.ToneEncode == nil {
		w.Notes = append(w.Notes, "no tone in any source: programmed carrier squelch; the repeater may still need one")
	}
	if len(r.Conflicts) > 0 {
		w.Conflicts = map[string][]repeaters.FieldValue{}
		for _, f := range r.Conflicts {
			w.Conflicts[f] = r.Provenance[f]
		}
		w.Notes = append(w.Notes, "sources disagree on "+strings.Join(r.Conflicts, ", ")+": used the most trusted source's value")
	}
	if r.Status != "on-air" {
		w.Notes = append(w.Notes, "status: "+r.Status)
	}
	if len(r.Linked) > 0 {
		w.Notes = append(w.Notes, "linked: "+strings.Join(r.Linked, ", "))
	}
	var upd, got time.Time
	for _, s := range r.Sources {
		if s.Updated.After(upd) {
			upd = s.Updated
		}
		if s.Fetched.After(got) {
			got = s.Fetched
		}
	}
	if !upd.IsZero() {
		w.Updated = upd.Format("2006-01-02")
	} else {
		w.Notes = append(w.Notes, "no source dates this listing")
	}
	if !got.IsZero() {
		w.Fetched = got.Format("2006-01-02")
	}
	if onRoute {
		a := math.Round(c.along*10) / 10
		w.AlongKm = &a
	}
	switch res.Status {
	case "known":
		w.Summary = fmt.Sprintf("%s · %.1f km · %s · hear %+.0f dB, talk %+.0f dB (%s)", label(r), c.dist, res.Terrain, res.DownMarginDB, res.UpMarginDB, res.Verdict)
	default:
		w.Summary = fmt.Sprintf("%s · %.1f km · reach unknown: %s", label(r), c.dist, res.Reason)
	}
	ch.Comment = strings.TrimSpace(fmt.Sprintf("%s %s", r.Call, r.City))
	ch.Why = w
	return ch
}

// inRepeaterSubband: the ARRL band plan's repeater output segments on 2 m
// (145.1–145.5, 146.61–147.39 MHz) and 70 cm (442–445 MHz).
func inRepeaterSubband(hz int64) bool {
	m := float64(hz) / 1e6
	return (m >= 145.1 && m <= 145.5) || (m >= 146.61 && m <= 147.39) || (m >= 442 && m <= 445)
}

func abs(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

// extras are the non-repeater channels: national calling frequencies,
// the NOAA transmitters that cover the area, optionally FRS (receive).
func (p *Planner) extras(ar *area, radio Radio, pr Prefs) []Channel {
	var out []Channel
	plans := freqdb.ChannelPlans()
	if on(pr.IncludeSimplex) {
		for _, s := range plans {
			if s.Category != freqdb.CatHamSimplex || s.Mode != "NFM" || !radio.covers(s.FreqHz) {
				continue
			}
			name := "SPX " + fmt.Sprint(s.FreqHz/1_000_000)
			out = append(out, Channel{Kind: "simplex", Name: name, RxHz: s.FreqHz, TxHz: s.FreqHz, Duplex: "", ToneMode: "", Mode: "FM", Power: "High",
				Comment: s.Name, Why: Why{Summary: s.Name + " (" + s.Notes + ")", Notes: []string{"national calling frequency, ARRL band plan"}}})
		}
	}
	if on(pr.IncludeNOAA) && p.NWR != nil {
		out = append(out, p.noaa(ar, radio, plans)...)
	}
	if pr.IncludeFRS {
		for _, s := range plans {
			if (s.Category != freqdb.CatFRS && s.Category != freqdb.CatGMRS) || !radio.covers(s.FreqHz) {
				continue
			}
			n := strings.TrimPrefix(strings.TrimPrefix(s.Name, "FRS/GMRS ch "), "FRS ch ")
			out = append(out, Channel{Kind: "frs", Name: "FRS " + n, RxHz: s.FreqHz, Duplex: "off", Mode: "NFM", Power: "Low", Comment: s.Name,
				Why: Why{Summary: s.Name + ", receive only", Notes: []string{"transmit off: Baofeng handhelds are not certified for FRS/GMRS (FCC Part 95); listening is fine"}}})
		}
	}
	return out
}

// noaaReachKm is how far out a NOAA transmitter still counts as covering
// the area: NWS rates a typical 1000 W site at about 40 miles (64 km).
const noaaReachKm = 65

func (p *Planner) noaa(ar *area, radio Radio, plans []freqdb.Signal) []Channel {
	wxName := map[int64]string{}
	for _, s := range plans {
		if s.Category == freqdb.CatNWR {
			wxName[s.FreqHz] = strings.TrimPrefix(s.Name, "NOAA Weather Radio ")
		}
	}
	type tx struct {
		s    freqdb.Signal
		d    float64 // beyond the area's edge (0 inside): decides inclusion
		rank float64 // from the centre, or from the route: decides order
	}
	best := map[int64][]tx{}
	box := ar.grown(noaaReachKm)
	for _, s := range p.NWR() {
		if !s.HasLoc || !radio.covers(s.FreqHz) || !inBox(box, pt{s.Lat, s.Lon}) {
			continue
		}
		at := pt{s.Lat, s.Lon}
		var d, rank float64
		switch ar.kind {
		case "circle":
			rank = km(ar.center, at)
			d = math.Max(0, rank-ar.radiusKm)
		case "route":
			_, rank, _ = ar.nearestOnRoute(at)
			d = math.Max(0, rank-ar.corrKm)
		case "polygon":
			rank = km(ar.center, at)
			if !ar.inPolygon(at) {
				d = distToPolygon(ar.poly, at)
			}
		case "state":
			rank = km(ar.center, at)
			if !strings.EqualFold(s.State, ar.state) {
				d = noaaReachKm + 1 // only the state's own transmitters
			}
		}
		if d <= noaaReachKm && !strings.EqualFold(s.Status, "OUT OF SERVICE") {
			best[s.FreqHz] = append(best[s.FreqHz], tx{s, d, rank})
		}
	}
	freqs := make([]int64, 0, len(best))
	for f := range best {
		freqs = append(freqs, f)
	}
	nearest := func(f int64) tx {
		l := best[f]
		sort.Slice(l, func(i, j int) bool {
			if l[i].rank != l[j].rank {
				return l[i].rank < l[j].rank
			}
			return l[i].s.Callsign < l[j].s.Callsign
		})
		return l[0]
	}
	sort.Slice(freqs, func(i, j int) bool {
		a, b := nearest(freqs[i]), nearest(freqs[j])
		if a.rank != b.rank {
			return a.rank < b.rank
		}
		return freqs[i] < freqs[j]
	})
	var out []Channel
	for _, f := range freqs {
		l := best[f]
		n := nearest(f)
		var others []string
		for _, t := range l {
			others = append(others, fmt.Sprintf("%s %s %s (%.0f km)", t.s.Callsign, t.s.City, t.s.State, t.rank))
		}
		ch := wxName[f]
		if ch == "" {
			ch = "WX"
		}
		w := Why{Summary: fmt.Sprintf("NOAA Weather Radio %s %.3f MHz: %s, %s %s", ch, float64(f)/1e6, n.s.Callsign, n.s.City, n.s.State),
			Call: n.s.Callsign, Place: strings.TrimSpace(n.s.City + " " + n.s.State), DistKm: math.Round(n.rank*10) / 10,
			Notes: append([]string{"receive only; distance is from the area centre (or the route); transmitters up to 65 km beyond the area's edge count, NWS's typical coverage", "transmitters on this channel here: " + strings.Join(others, "; ")}, n.s.Notes)}
		if !n.s.Updated.IsZero() {
			w.Updated = n.s.Updated.Format("2006-01-02")
		}
		// The transmitter's call names it: "WX3 KWN" would fit both KWN35 and KWN36.
		out = append(out, Channel{Kind: "noaa", Name: n.s.Callsign, RxHz: f, Duplex: "off", Mode: "FM", Power: "Low",
			Comment: "NOAA " + n.s.Callsign, Why: w})
	}
	return out
}

func distToPolygon(poly []pt, p pt) float64 {
	d := math.Inf(1)
	for i := range poly {
		a := &area{route: []pt{poly[i], poly[(i+1)%len(poly)]}, cumKm: []float64{0, 0}}
		_, e, _ := a.nearestOnRoute(p)
		d = math.Min(d, e)
	}
	return d
}

func (p *Planner) dataSources() []DataSource {
	var out []DataSource
	src := p.Repeaters.Sources()
	names := make([]string, 0, len(src))
	for k := range src {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		s := src[k]
		d := DataSource{Name: k, Count: s.Count, Licence: s.Licence, Attribution: s.Attribution}
		if !s.Fetched.IsZero() {
			d.Fetched = s.Fetched.Format(time.RFC3339)
		}
		out = append(out, d)
	}
	if p.NWR != nil {
		n := p.NWR()
		d := DataSource{Name: "nws_nwr", Count: len(n), Licence: "US federal, public domain", Attribution: "NOAA National Weather Service"}
		if len(n) > 0 && !n[0].Updated.IsZero() {
			d.Fetched = n[0].Updated.Format(time.RFC3339)
		}
		out = append(out, d)
	}
	out = append(out, DataSource{Name: "terrain", Licence: "free with attribution", Attribution: terrain.Attribution})
	return out
}

func (p *Planner) notes(ar *area, plan *Plan, b reach.Budget, pr Prefs) []string {
	var n []string
	n = append(n, fmt.Sprintf("Reach is predicted from real terrain (4/3 earth, first Fresnel zone, one Bullington knife edge) and a link budget: repeater %.0f dBm ERP and %.0f m up unless a source says otherwise; %s at %.0f dBm, %.0f dBi, %.0f dBm sensitivity, %.1f m up. Margins are against 12 dB SINAD; ≥%.0f dB is 'likely'. Not calibrated against readings on this radio.",
		b.RepeaterERPdBm, b.RepeaterAGLm, plan.Radio.Model, b.HandheldTxDBm, b.HandheldGainDBi, b.HandheldSensDBm, b.HandheldHeightM, reach.LikelyDB))
	switch pr.Sort {
	case "reach":
		n = append(n, "Repeaters ranked by the weaker of the two margins (hear, talk); unknown reach ranks after workable ones, by distance, and predicted-unworkable ones last.")
	case "distance":
		n = append(n, "Repeaters chosen and ordered by distance.")
	case "along_route":
		n = append(n, "Repeaters chosen by reach, then ordered by where they come along the route.")
	}
	if plan.Terrain.Unknown > 0 {
		n = append(n, fmt.Sprintf("%d of %d candidate paths have no terrain answer; %d of %d DEM tiles for the area are cached. GET /api/trip/area/prefetch for this area (or prefs.fetch_terrain) fills them.",
			plan.Terrain.Unknown, plan.Terrain.Known+plan.Terrain.Unknown, plan.Terrain.TilesHave, plan.Terrain.TilesNeed))
	}
	if ar.kind == "state" && ar.from == nil {
		n = append(n, "State-wide plan with no area.from: reach cannot be judged from anywhere, so it is unknown and repeaters are ordered by distance from the state's middle.")
	}
	n = append(n, "Positions marked 'approx' are where the source puts the repeater (often the town), not the site; terrain to such a point can be pessimistic.")
	return n
}
