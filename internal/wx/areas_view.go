package wx

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ---------------------------------------------------------------- schedule

// SectionPlan is one section's freshness and when it is next expected to
// change on the air.
type SectionPlan struct {
	ID          string    `json:"id"`
	Product     string    `json:"product"`
	Label       string    `json:"label"`
	LastHeard   time.Time `json:"last_heard"`
	LastChanged time.Time `json:"last_changed,omitempty"`
	Changes24h  int       `json:"changes_24h"`
	EveryMin    float64   `json:"every_min,omitempty"` // mean time between changes seen
	Expect      time.Time `json:"expect,omitempty"`    // next refresh expected on the air
	Due         bool      `json:"due"`
	Why         string    `json:"why,omitempty"`
	Confidence  float64   `json:"confidence"`
}

// Plan is when the next listen to a transmitter should be, and why.
type Plan struct {
	Tx       string        `json:"tx"`
	FreqHz   int64         `json:"freq_hz"`
	Due      bool          `json:"due"`
	Next     time.Time     `json:"next"`
	Reason   string        `json:"reason"`
	DueIDs   []string      `json:"due_sections,omitempty"`
	Sections []SectionPlan `json:"sections"`
	Learned  Learned       `json:"learned"`
}

// Learned is the broadcast rhythm worked out from what was heard.
type Learned struct {
	ObsMinute  float64             `json:"obs_minute"` // minutes past the hour a new observation is first on the air
	ObsBasis   string              `json:"obs_basis"`
	Times      map[string][]string `json:"times"` // product → local clock times it is expected to change
	TimesBasis map[string]string   `json:"times_basis"`
}

// default refresh times (local) where nothing has been learned yet: NWS
// offices issue the zone forecast around 4 am and 4 pm, the HWO early
// morning and afternoon, the climate summary after midnight and at 5 pm,
// river stages in the morning; NWR airs them minutes later.
var defaultTimes = map[string][]string{ProdZFP: {"04:45", "16:45"}, ProdSynopsis: {"04:45", "16:45"}, ProdHWO: {"06:15", "16:15"},
	"climate|yesterday": {"06:30"}, "climate|evening": {"17:45"}, ProdRiver: {"08:30"}}

func pctl(xs []float64, p float64) float64 {
	if len(xs) == 0 {
		return math.NaN()
	}
	s := append([]float64(nil), xs...)
	sort.Float64s(s)
	i := int(math.Round(p * float64(len(s)-1)))
	return s[i]
}

// obsMinute: when after the hour the new observation is on the air. First
// hearings are late when we weren't listening, so the low end of them is
// used, and never earlier than a take that still read the old report.
func (t *TxArea) obsMinute() (float64, string) {
	m, basis := 10.0, "default (nothing learned yet)"
	if len(t.ObsDelays) >= 3 {
		m = pctl(t.ObsDelays, 0.2)
		basis = fmt.Sprintf("low end of %d first hearings", len(t.ObsDelays))
	}
	if o := pctl(t.ObsOlds, 0.8); !math.IsNaN(o) && o+1 > m {
		m = o + 1
		basis += fmt.Sprintf("; the old report was still read %.0f min past the hour", o)
	}
	return math.Max(2, math.Min(45, m)), basis
}

// learnedTimes: clock times a section has been heard changing, from its
// change log (each hour of day it changed in, at the median minute).
func learnedTimes(cts []time.Time, now time.Time) []string {
	buckets := map[int][]int{}
	days := map[int]map[string]bool{}
	for _, c := range cts {
		if now.Sub(c) > 4*24*time.Hour {
			continue
		}
		buckets[c.Hour()] = append(buckets[c.Hour()], c.Minute())
		if days[c.Hour()] == nil {
			days[c.Hour()] = map[string]bool{}
		}
		days[c.Hour()][c.Format("2006-01-02")] = true
	}
	var out []string
	for h, ms := range buckets {
		if len(days[h]) < 2 {
			continue // changed in that hour on one day only: not a routine time
		}
		sort.Ints(ms)
		out = append(out, fmt.Sprintf("%02d:%02d", h, ms[len(ms)/2]))
	}
	sort.Strings(out)
	return out
}

// nextAfter: the first of the clock times after t (local), and the one
// before it.
func nextAfter(times []string, t time.Time) (next, prev time.Time) {
	for d := -1; d <= 1; d++ {
		for _, s := range times {
			hh, mm, _ := strings.Cut(s, ":")
			h, _ := strconv.Atoi(hh)
			m, _ := strconv.Atoi(mm)
			day := t.AddDate(0, 0, d)
			x := time.Date(day.Year(), day.Month(), day.Day(), h, m, 0, 0, t.Location())
			if x.After(t) && (next.IsZero() || x.Before(next)) {
				next = x
			}
			if !x.After(t) && x.After(prev) {
				prev = x
			}
		}
	}
	return next, prev
}

func union(a, b []string) []string {
	m := map[string]bool{}
	var out []string
	for _, x := range append(append([]string(nil), a...), b...) {
		if !m[x] {
			m[x] = true
			out = append(out, x)
		}
	}
	sort.Strings(out)
	return out
}

// resolved: the transmitter has a zone heading resolved to zones.
func (t *TxArea) resolved() bool {
	for _, h := range t.Heads {
		if h.Confidence >= 1 {
			return true
		}
	}
	return false
}

// takesSince counts takes heard after t.
func (t *TxArea) takesSince(at time.Time) int {
	n := 0
	for i := len(t.TakeTimes) - 1; i >= 0 && t.TakeTimes[i].After(at); i-- {
		n++
	}
	return n
}

// home is the place the transmitter's hourly report is for.
func (t *TxArea) home() string {
	best, bn := "", 0
	for id, s := range t.Sections {
		if s.Product == ProdObs && (s.Takes > bn || s.Takes == bn && id < best) {
			best, bn = id, s.Takes
		}
	}
	return best
}

// Plan works out the next listen for one transmitter.
func (a *Areas) Plan(freq int64, now time.Time) Plan {
	t := a.Tx[strconv.FormatInt(freq, 10)]
	p := Plan{FreqHz: freq, Learned: Learned{Times: map[string][]string{}, TimesBasis: map[string]string{}}}
	if t == nil {
		p.Due, p.Next, p.Reason = true, now, "nothing heard from this transmitter yet"
		return p
	}
	p.Tx = t.Station.Call
	if p.Tx == "" {
		p.Tx = t.Station.Name
	}
	om, ob := t.obsMinute()
	p.Learned.ObsMinute, p.Learned.ObsBasis = math.Round(om*10)/10, ob
	home := t.home()
	ids := make([]string, 0, len(t.Sections))
	for id := range t.Sections {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		s := t.Sections[id]
		if h := t.Heads[s.Zone]; s.Product == ProdZFP && (h == nil || h.Confidence < 1) && (s.Takes < 3 || t.resolved()) {
			continue // a garbled heading, when the real one is known
		}
		sp := SectionPlan{ID: id, Product: s.Product, Label: s.Label, LastHeard: s.LastHeard, LastChanged: s.LastChanged, Confidence: s.Confidence}
		var cs []time.Time
		for _, c := range s.ChangeTimes {
			if now.Sub(c) < 24*time.Hour {
				sp.Changes24h++
				cs = append(cs, c)
			}
		}
		if len(cs) >= 2 {
			sp.EveryMin = math.Round(cs[len(cs)-1].Sub(cs[0]).Minutes() / float64(len(cs)-1))
		}
		switch {
		case s.Product == ProdObs && id == home, s.Product == ProdRoundup:
			if t.LastObsT.IsZero() {
				break
			}
			exp := t.LastObsT.Add(time.Hour).Add(time.Duration(om * float64(time.Minute)))
			hour := t.LastObsT.Add(time.Hour)
			sp.Why = fmt.Sprintf("the %s observation is usually on the air by :%02d", hour.Format("3 pm"), int(om))
			if !t.StaleObs.IsZero() && t.StaleObs.After(exp.Add(-time.Minute)) {
				// heard after it was due and still the old one: try again soon
				exp = t.StaleObs.Add(8 * time.Minute)
				sp.Why = fmt.Sprintf("still the %s report at %s: trying again", t.LastObsT.Format("3 pm"), t.StaleObs.Format("15:04"))
				if exp.After(hour.Add(55 * time.Minute)) {
					exp = hour.Add(time.Hour).Add(time.Duration(om * float64(time.Minute)))
					sp.Why = "this hour's report never came: waiting for the next"
				}
			}
			sp.Expect = exp
			sp.Due = !now.Before(exp)
		case s.Product == ProdObs:
			// a second town's report rides on the same cycle
		default:
			key := s.Product
			if s.Product == ProdClimate {
				key = id
			}
			def, ok := defaultTimes[key]
			if !ok {
				break
			}
			lt := learnedTimes(s.ChangeTimes, now)
			times := union(def, lt)
			p.Learned.Times[key] = times
			p.Learned.TimesBasis[key] = "NWS routine"
			if len(lt) > 0 {
				p.Learned.TimesBasis[key] = fmt.Sprintf("NWS routine and %d change times heard", len(lt))
			}
			next, _ := nextAfter(times, s.LastHeard)
			sp.Why = fmt.Sprintf("usually updated around %s; last heard %s", strings.Join(times, ", "), s.LastHeard.Format("15:04"))
			// Not every product is read in every loop (the HWO only some
			// hours): once takes covering a whole loop came after it was
			// expected without it, it is not on the air now; wait for the
			// next time instead of listening again and again.
			for i := 0; i < 4 && !next.IsZero() && t.takesSince(next) >= 5; i++ {
				missed := next
				next, _ = nextAfter(times, next)
				sp.Why = fmt.Sprintf("not read since %s (a whole loop heard without it); next expected around %s", missed.Format("15:04"), next.Format("15:04"))
			}
			sp.Expect = next
			sp.Due = !now.Before(next)
		}
		if sp.Due {
			p.DueIDs = append(p.DueIDs, id)
		}
		p.Sections = append(p.Sections, sp)
	}
	// soonest expected refresh
	for _, sp := range p.Sections {
		if sp.Expect.IsZero() {
			continue
		}
		if p.Next.IsZero() || sp.Expect.Before(p.Next) {
			p.Next, p.Reason = sp.Expect, sp.Label+": "+sp.Why
		}
	}
	if now.Sub(t.LastTake) > 2*time.Hour {
		p.Due, p.Next, p.Reason = true, now, fmt.Sprintf("nothing heard from %s for %s", p.Tx, now.Sub(t.LastTake).Round(time.Minute))
	} else if len(p.DueIDs) > 0 {
		p.Due = true
		if p.Next.After(now) {
			p.Next = now
		}
		for _, sp := range p.Sections {
			if sp.Due {
				p.Reason = sp.Label + ": " + sp.Why
				break
			}
		}
	}
	if p.Next.IsZero() {
		p.Next, p.Reason = t.LastTake.Add(time.Hour), "no schedule learned yet: hourly"
		p.Due = !now.Before(p.Next)
	}
	return p
}

// ListenDone says whether a listen started at start has heard every
// section that was due when it began, so the radio can move on (the rest of
// the loop was confirmed unchanged on an earlier listen).
func (a *Areas) ListenDone(freq int64, start time.Time, due []string) (bool, string) {
	t := a.Tx[strconv.FormatInt(freq, 10)]
	if t == nil || len(due) == 0 {
		return false, ""
	}
	var got []string
	for _, id := range due {
		s := t.Sections[id]
		if s == nil || s.LastHeard.Before(start) {
			return false, ""
		}
		if s.Product == ProdObs || s.Product == ProdRoundup {
			if t.LastObsT.Before(start.Add(-75*time.Minute)) && t.StaleObs.Before(start) {
				return false, ""
			}
		}
		got = append(got, s.Label)
	}
	return true, "heard what was due: " + strings.Join(got, ", ")
}

// ---------------------------------------------------------------- views

// ZoneForecast is one zone forecast as heard.
type ZoneForecast struct {
	Key        string    `json:"key"`
	Section    string    `json:"section"`
	Header     string    `json:"header"`
	Label      string    `json:"label"`
	ZoneIDs    []string  `json:"zone_ids"`
	Names      []string  `json:"names,omitempty"`
	Counties   []string  `json:"counties,omitempty"`
	Towns      []string  `json:"towns,omitempty"`
	Tx         string    `json:"tx"`
	FreqHz     int64     `json:"freq_hz"`
	Heard      time.Time `json:"heard"`
	Changed    time.Time `json:"changed,omitempty"`
	Issuance   string    `json:"issuance,omitempty"`
	Takes      int       `json:"takes"`
	Complete   int       `json:"complete_takes"`
	Confidence float64   `json:"confidence"`
	HeadConf   float64   `json:"header_confidence"`
	Periods    []*Period `json:"periods"`
}

// Outlook is the hazardous weather outlook as heard.
type Outlook struct {
	Tx         string    `json:"tx"`
	FreqHz     int64     `json:"freq_hz"`
	Area       string    `json:"area,omitempty"`
	Day1       string    `json:"day1,omitempty"`
	Extended   string    `json:"extended,omitempty"`
	Day1None   bool      `json:"day1_none"`
	ExtNone    bool      `json:"extended_none"`
	Spotter    string    `json:"spotter,omitempty"`
	Heard      time.Time `json:"heard"`
	Confidence float64   `json:"confidence"`
	CWAs       []string  `json:"cwas,omitempty"` // offices whose zones it covers
}

// PlaceOut is one place in the area list.
type PlaceOut struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	State    string    `json:"state,omitempty"`
	Abbr     string    `json:"abbr,omitempty"`
	Lat      float64   `json:"lat,omitempty"`
	Lon      float64   `json:"lon,omitempty"`
	Kinds    []string  `json:"kinds"`
	ZoneID   string    `json:"zone_id,omitempty"`
	ZoneName string    `json:"zone_name,omitempty"`
	County   string    `json:"county,omitempty"`
	Latest   *Obs      `json:"latest,omitempty"`
	Tx       string    `json:"tx,omitempty"`
	Heard    time.Time `json:"heard,omitempty"`
	key      string
	t        *TxArea
}

// AreasView is GET /api/weather/areas.
type AreasView struct {
	Transmitters []TxView        `json:"transmitters"`
	Forecasts    []*ZoneForecast `json:"forecasts"`
	Zones        []ZoneOut       `json:"zones"`
	Places       []*PlaceOut     `json:"places"`
	Changes      []Change        `json:"changes"`
}

// TxView is one transmitter's cycle.
type TxView struct {
	Station  Station   `json:"station"`
	Takes    int       `json:"takes"`
	LastTake time.Time `json:"last_take"`
	Outlook  *Outlook  `json:"outlook,omitempty"`
	Synopsis *Text     `json:"synopsis,omitempty"`
	Plan     Plan      `json:"plan"`
}

// ZoneOut is a zone in the list (no outline: GET /api/weather/zones has them).
type ZoneOut struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	State     string   `json:"state"`
	CWA       string   `json:"cwa,omitempty"`
	Lat       float64  `json:"lat"`
	Lon       float64  `json:"lon"`
	Outline   bool     `json:"outline"`
	Forecasts []string `json:"forecasts,omitempty"` // zone forecast keys that cover it
}

var stateAbbr = func() map[string]string {
	m := map[string]string{}
	for k, v := range stateNames {
		m[v] = k
	}
	return m
}()

// PlaceID is a place's id in URLs: "morgantown-wv".
func PlaceID(name, state string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(name) {
		switch {
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
			b.WriteRune(r)
		case b.Len() > 0 && !strings.HasSuffix(b.String(), "-"):
			b.WriteByte('-')
		}
	}
	id := strings.TrimSuffix(b.String(), "-")
	ab := stateAbbr[state]
	if ab == "" && len(state) == 2 {
		ab = state
	}
	if ab = strings.ToLower(ab); ab != "" && !strings.HasSuffix(id, "-"+ab) {
		id += "-" + ab
	}
	return id
}

func (t *TxArea) callsign() string {
	if t.Station.Call != "" {
		return t.Station.Call
	}
	return t.Station.Name
}

// forecast assembles a zone forecast's accepted periods.
func (t *TxArea) forecast(zk string, now time.Time) *ZoneForecast {
	sec := "zfp|" + zk
	ss := t.Sections[sec]
	if ss == nil {
		return nil
	}
	h := t.Heads[zk]
	f := &ZoneForecast{Key: zk, Section: sec, Label: ss.Label, Tx: t.callsign(), FreqHz: t.Station.FreqHz, Heard: ss.LastHeard, Changed: ss.LastChanged,
		Issuance: ss.Ident, Takes: ss.Takes, Complete: ss.Complete, Confidence: ss.Confidence}
	if h != nil {
		f.Header, f.ZoneIDs, f.Names, f.Counties, f.Towns, f.HeadConf = h.Header, h.ZoneIDs, h.Names, h.Counties, h.Towns, h.Confidence
	}
	newest := time.Time{}
	for _, s := range t.Slots {
		if s.Section == sec && s.Last.After(newest) {
			newest = s.Last
		}
	}
	today := now.Format("2006-01-02")
	for _, s := range t.Slots {
		if s.Section != sec || newest.Sub(s.Last) > 100*time.Minute {
			continue
		}
		c, share := s.winner()
		if c == nil || c.Period == nil {
			continue
		}
		p := *c.Period
		if p.Date < today || p.Date == today && !p.Night && now.Hour() >= 18 {
			continue
		}
		// the voted values, whatever take the words came from
		v := strings.Split(c.Val, "|")
		if len(v) >= 4 {
			p.TMinF, p.TMaxF, p.PoP = atoiP(v[1]), atoiP(v[2]), atoiP(v[3])
		}
		p.Heard = c.Last
		p.Source = ""
		if len(c.Sources) > 0 {
			p.Source = c.Sources[len(c.Sources)-1]
		}
		if share < 0.6 {
			p.Partial = p.Partial || c.Takes < 1
		}
		f.Periods = append(f.Periods, &p)
	}
	sort.Slice(f.Periods, func(i, j int) bool {
		a, b := f.Periods[i], f.Periods[j]
		if a.Date != b.Date {
			return a.Date < b.Date
		}
		return !a.Night && b.Night
	})
	if f.Periods == nil {
		f.Periods = []*Period{}
	}
	return f
}

func (t *TxArea) winnerText(sec, field string) (*Cand, float64) {
	s := t.Slots[sec+"||"+field]
	if s == nil {
		return nil, 0
	}
	return s.winner()
}

func (t *TxArea) outlook(zdb *ZoneDB) *Outlook {
	ss := t.Sections["hwo"]
	if ss == nil {
		return nil
	}
	o := &Outlook{Tx: t.callsign(), FreqHz: t.Station.FreqHz, Heard: ss.LastHeard, Confidence: ss.Confidence}
	if c, _ := t.winnerText("hwo", "area"); c != nil {
		o.Area = c.Text
	}
	if c, _ := t.winnerText("hwo", "day1"); c != nil {
		o.Day1, o.Day1None = c.Text, c.Val == "none"
	}
	if c, _ := t.winnerText("hwo", "extended"); c != nil {
		o.Extended, o.ExtNone = c.Text, c.Val == "none"
	}
	if c, _ := t.winnerText("spotter", "spotter"); c != nil {
		o.Spotter = c.Text
	}
	// the outlook is the office's: every zone of the offices this
	// transmitter's forecasts are for
	cw := map[string]bool{}
	for _, h := range t.Heads {
		for _, id := range h.ZoneIDs {
			if z, ok := zdb.Get(id); ok && z.CWA != "" {
				cw[z.CWA] = true
			}
		}
	}
	for c := range cw {
		o.CWAs = append(o.CWAs, c)
	}
	sort.Strings(o.CWAs)
	return o
}

func (t *TxArea) synopsis() *Text {
	c, _ := t.winnerText("syn", "synopsis")
	if c == nil {
		return nil
	}
	src := ""
	if len(c.Sources) > 0 {
		src = c.Sources[len(c.Sources)-1]
	}
	return &Text{Text: c.Text, Heard: c.Last, Source: src}
}

// places lists every place with its latest observation, merged across
// transmitters.
func (a *Areas) places() map[string]*PlaceOut {
	out := map[string]*PlaceOut{}
	for _, t := range a.Tx {
		for key, pi := range t.Places {
			// a town the roundup or a heading named once or twice is a
			// misheard name (the real ones come round every loop)
			if pi.Hits < 3 && !contains(pi.Kinds, "home") && !contains(pi.Kinds, "gauge") {
				continue
			}
			id := PlaceID(pi.Name, pi.State)
			p := out[id]
			if p == nil {
				p = &PlaceOut{ID: id, Name: pi.Name, State: pi.State, Abbr: stateAbbr[pi.State], Lat: pi.Lat, Lon: pi.Lon, key: key, t: t}
				if z, ok := a.zdb.At(pi.Lat, pi.Lon); ok && (pi.Lat != 0 || pi.Lon != 0) {
					p.ZoneID, p.ZoneName, p.County = z.ID, z.Name, z.County()
				}
				out[id] = p
			}
			for _, k := range pi.Kinds {
				if !contains(p.Kinds, k) {
					p.Kinds = append(p.Kinds, k)
				}
			}
			if ser := t.Series[key]; len(ser) > 0 {
				o := ser[len(ser)-1]
				if p.Latest == nil || o.ObsTime.After(p.Latest.ObsTime) || o.ObsTime.Equal(p.Latest.ObsTime) && !o.Regional && p.Latest.Regional {
					oc := o
					p.Latest, p.Tx, p.key, p.t = &oc, t.callsign(), key, t
					p.Heard = o.ObsTime
				}
			}
		}
	}
	return out
}

// View renders the areas as of now.
func (a *Areas) View(now time.Time) AreasView {
	v := AreasView{Transmitters: []TxView{}, Forecasts: []*ZoneForecast{}, Zones: []ZoneOut{}, Places: []*PlaceOut{}, Changes: []Change{}}
	cover := map[string][]string{}
	keys := make([]string, 0, len(a.Tx))
	for k := range a.Tx {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		t := a.Tx[k]
		v.Transmitters = append(v.Transmitters, TxView{Station: t.Station, Takes: t.Takes, LastTake: t.LastTake, Outlook: t.outlook(a.zdb), Synopsis: t.synopsis(),
			Plan: a.Plan(t.Station.FreqHz, now)})
		for zk := range t.Heads {
			if f := t.forecast(zk, now); f != nil && len(f.Periods) > 0 {
				v.Forecasts = append(v.Forecasts, f)
				for _, id := range f.ZoneIDs {
					cover[id] = append(cover[id], zk)
				}
			}
		}
		v.Changes = append(v.Changes, t.Changes...)
	}
	sort.Slice(v.Forecasts, func(i, j int) bool { return v.Forecasts[i].Heard.After(v.Forecasts[j].Heard) })
	sort.Slice(v.Changes, func(i, j int) bool { return v.Changes[i].At.After(v.Changes[j].At) })
	if len(v.Changes) > 120 {
		v.Changes = v.Changes[:120]
	}
	if a.zdb != nil {
		for _, z := range a.zdb.Zones {
			v.Zones = append(v.Zones, ZoneOut{ID: z.ID, Name: z.Name, State: z.State, CWA: z.CWA, Lat: z.Lat, Lon: z.Lon, Outline: len(z.Rings) > 0, Forecasts: cover[z.ID]})
		}
	}
	for _, p := range a.places() {
		v.Places = append(v.Places, p)
	}
	sort.Slice(v.Places, func(i, j int) bool { return v.Places[i].Name < v.Places[j].Name })
	return v
}

// ---------------------------------------------------------------- one place

// PlaceView is GET /api/weather/place/{id}: everything heard for one place.
type PlaceView struct {
	Place      *PlaceOut     `json:"place"`
	Zone       *Zone         `json:"zone,omitempty"`
	Forecast   *ZoneForecast `json:"forecast,omitempty"`
	FcMatch    string        `json:"forecast_match,omitempty"` // zone (its own zone's forecast) or nearest
	FcDistKm   float64       `json:"forecast_dist_km,omitempty"`
	Current    *Obs          `json:"current,omitempty"`
	CurFrom    string        `json:"current_from,omitempty"` // here, or the place it was read for
	CurDistKm  float64       `json:"current_dist_km,omitempty"`
	Nearby     []*PlaceOut   `json:"nearby"`
	Outlook    *Outlook      `json:"outlook,omitempty"`
	Statements []*Text       `json:"statements"`
	Rivers     []RiverOut    `json:"rivers"`
	Climate    *Climate      `json:"climate,omitempty"`
	Series     []Obs         `json:"series"`
	SeriesFrom string        `json:"series_from,omitempty"`
	PressFrom  string        `json:"pressure_from,omitempty"`
	Pressure   []Obs         `json:"pressure_series,omitempty"` // the nearest full report's, when this place has none
	Synopsis   *Text         `json:"synopsis,omitempty"`
	Sources    []Provenance  `json:"sources"`
	Station    Station       `json:"station"`
}

// RiverOut is a gauge near a place, with its readings.
type RiverOut struct {
	Gauge   string    `json:"gauge"`
	Lat     float64   `json:"lat,omitempty"`
	Lon     float64   `json:"lon,omitempty"`
	DistKm  float64   `json:"dist_km"`
	StageFt float64   `json:"stage_ft"`
	Heard   time.Time `json:"heard"`
	History [][2]any  `json:"history"` // [date, stage]
}

// Provenance is a section used for the place, with the takes it came from.
type Provenance struct {
	Section    string       `json:"section"`
	Label      string       `json:"label"`
	Tx         string       `json:"tx"`
	FreqHz     int64        `json:"freq_hz"`
	Heard      time.Time    `json:"heard"`
	Changed    time.Time    `json:"changed,omitempty"`
	Takes      int          `json:"takes"`
	Confidence float64      `json:"confidence"`
	Lines      []Src        `json:"lines"`
	History    []SecVersion `json:"history,omitempty"`
}

func (t *TxArea) prov(sec string) *Provenance {
	s := t.Sections[sec]
	if s == nil {
		return nil
	}
	return &Provenance{Section: sec, Label: s.Label, Tx: t.callsign(), FreqHz: t.Station.FreqHz, Heard: s.LastHeard, Changed: s.LastChanged, Takes: s.Takes,
		Confidence: s.Confidence, Lines: s.Sources, History: s.History}
}

// Place renders one place by id ("morgantown-wv", or "zone-WVZ509" for a
// zone's own page).
func (a *Areas) Place(id string, now time.Time) (*PlaceView, bool) {
	ps := a.places()
	p := ps[id]
	if p == nil && strings.HasPrefix(id, "zone-") {
		z, ok := a.zdb.Get(strings.ToUpper(strings.TrimPrefix(id, "zone-")))
		if !ok {
			return nil, false
		}
		p = &PlaceOut{ID: id, Name: z.Name, State: StateName(z.State), Abbr: z.State, Lat: z.Lat, Lon: z.Lon, Kinds: []string{"zone"}, ZoneID: z.ID, ZoneName: z.Name, County: z.County()}
	}
	if p == nil {
		return nil, false
	}
	v := &PlaceView{Place: p, Nearby: []*PlaceOut{}, Statements: []*Text{}, Rivers: []RiverOut{}, Series: []Obs{}, Sources: []Provenance{}}
	if z, ok := a.zdb.Get(p.ZoneID); ok {
		v.Zone = &z
	}
	addProv := func(t *TxArea, sec string) {
		if pr := t.prov(sec); pr != nil {
			for _, x := range v.Sources {
				if x.Section == pr.Section && x.FreqHz == pr.FreqHz {
					return
				}
			}
			v.Sources = append(v.Sources, *pr)
		}
	}
	// the zone forecast: the one whose zones hold the place; else the
	// nearest heard
	var fcT *TxArea
	bestD := math.Inf(1)
	for _, t := range a.Tx {
		for zk, h := range t.Heads {
			f := t.forecast(zk, now)
			if f == nil || len(f.Periods) == 0 {
				continue
			}
			own := p.ZoneID != "" && contains(h.ZoneIDs, p.ZoneID)
			d := math.Inf(1)
			for _, zid := range h.ZoneIDs {
				if z, ok := a.zdb.Get(zid); ok {
					d = math.Min(d, distKm(p.Lat, p.Lon, z.Lat, z.Lon))
				}
			}
			if own {
				d = -1
			}
			if d < bestD || d == bestD && v.Forecast != nil && f.Heard.After(v.Forecast.Heard) {
				bestD, v.Forecast, fcT = d, f, t
			}
		}
	}
	if v.Forecast != nil {
		if bestD < 0 {
			v.FcMatch = "zone"
		} else {
			v.FcMatch, v.FcDistKm = "nearest", math.Round(bestD)
		}
		addProv(fcT, v.Forecast.Section)
		v.Station = fcT.Station
		v.Outlook = fcT.outlook(a.zdb)
		v.Synopsis = fcT.synopsis()
		addProv(fcT, "hwo")
		addProv(fcT, "syn")
		if c, _ := fcT.winnerText("statement", "statement"); c != nil && now.Sub(c.Last) < 12*time.Hour {
			v.Statements = append(v.Statements, &Text{Text: c.Text, Heard: c.Last})
			addProv(fcT, "statement")
		}
	}
	// current conditions: here if read in the last 3 hours, else the
	// nearest place read that recently
	type cand struct {
		p *PlaceOut
		d float64
	}
	var near []cand
	for _, q := range ps {
		if q.Latest == nil || q.Lat == 0 && q.Lon == 0 {
			continue
		}
		d := distKm(p.Lat, p.Lon, q.Lat, q.Lon)
		if q.ID == p.ID {
			d = 0
		}
		near = append(near, cand{q, d})
	}
	sort.Slice(near, func(i, j int) bool { return near[i].d < near[j].d })
	for _, c := range near {
		if now.Sub(c.p.Latest.ObsTime) > 3*time.Hour || c.d > 80 {
			continue
		}
		o := *c.p.Latest
		v.Current, v.CurFrom, v.CurDistKm = &o, c.p.Name, math.Round(c.d)
		if c.p.ID == p.ID {
			v.CurFrom = "here"
		}
		if c.p.t != nil {
			if !o.Regional {
				addProv(c.p.t, "obs|"+c.p.key)
			} else {
				addProv(c.p.t, "roundup")
			}
		}
		break
	}
	for _, c := range near {
		if c.p.ID != p.ID && c.d < 120 && len(v.Nearby) < 8 && now.Sub(c.p.Latest.ObsTime) < 6*time.Hour {
			v.Nearby = append(v.Nearby, c.p)
		}
	}
	// history: this place's points; pressure and humidity from the nearest
	// full report when the roundup only gives temperature and sky
	src := p
	if src.t == nil || len(src.t.Series[src.key]) == 0 {
		for _, c := range near {
			if c.d < 60 {
				src = c.p
				break
			}
		}
	}
	if src.t != nil {
		v.Series = src.t.Series[src.key]
		if src.ID != p.ID {
			v.SeriesFrom = src.Name
		}
		full := false
		for _, o := range v.Series {
			if !o.Regional {
				full = true
				break
			}
		}
		if !full {
			for _, c := range near {
				if c.p.t == nil || c.d > 100 {
					continue
				}
				ser := c.p.t.Series[c.p.key]
				if len(ser) > 0 && !ser[len(ser)-1].Regional {
					v.Pressure, v.PressFrom = ser, c.p.Name
					break
				}
			}
		}
	}
	if v.Series == nil {
		v.Series = []Obs{}
	}
	// rivers within 60 km
	for _, t := range a.Tx {
		hist := map[string][][2]any{}
		latest := map[string]*Cand{}
		latestDate := map[string]string{}
		for _, s := range t.Slots {
			if s.Section != "river" || strings.HasPrefix(s.Field, "~") {
				continue
			}
			c, _ := s.winner()
			if c == nil {
				continue
			}
			st, _ := strconv.ParseFloat(c.Val, 64)
			hist[s.Field] = append(hist[s.Field], [2]any{s.Ident, st})
			if s.Ident >= latestDate[s.Field] {
				latestDate[s.Field], latest[s.Field] = s.Ident, c
			}
		}
		for g, c := range latest {
			var pi *PlaceInfo
			for _, x := range t.Places {
				if x.Name == g && contains(x.Kinds, "gauge") {
					pi = x
				}
			}
			if pi == nil {
				continue
			}
			d := distKm(p.Lat, p.Lon, pi.Lat, pi.Lon)
			if d > 60 {
				continue
			}
			st, _ := strconv.ParseFloat(c.Val, 64)
			h := hist[g]
			sort.Slice(h, func(i, j int) bool { return h[i][0].(string) < h[j][0].(string) })
			v.Rivers = append(v.Rivers, RiverOut{Gauge: g, Lat: pi.Lat, Lon: pi.Lon, DistKm: math.Round(d), StageFt: st, Heard: c.Last, History: h})
			addProv(t, "river")
		}
	}
	sort.Slice(v.Rivers, func(i, j int) bool { return v.Rivers[i].DistKm < v.Rivers[j].DistKm })
	// the climate summary, when this is its site
	for _, t := range a.Tx {
		for _, kind := range []string{"yesterday", "evening"} {
			sec := "climate|" + kind
			var best *Cand
			for _, s := range t.Slots {
				if s.Section != sec {
					continue
				}
				if c, _ := s.winner(); c != nil && c.Climate != nil && (best == nil || c.Last.After(best.Last)) {
					best = c
				}
			}
			if best == nil {
				continue
			}
			site := strings.ToLower(best.Climate.Text)
			if site != "" && strings.Contains(site, strings.ToLower(p.Name)) || site == "" && p.Kinds != nil && contains(p.Kinds, "home") {
				c := *best.Climate
				c.Text = kind
				if v.Climate == nil || c.Heard.After(v.Climate.Heard) {
					v.Climate = &c
				}
				addProv(t, sec)
			}
		}
	}
	if v.Station.FreqHz == 0 && p.t != nil {
		v.Station = p.t.Station
	}
	return v, true
}
