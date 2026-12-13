package wx

// Areas: the whole broadcast cycle of every NWR transmitter heard, kept
// section by section. Each take (one transcript) is split into its
// products (Sections); each product into facts ("slots": the 3 pm
// temperature at Morgantown, Saturday night's low for the Garrett-Tucker-
// Preston forecast, the HWO's extended part). Every take votes on the slots
// it contains, so a garbled reading loses to the words heard right on the
// other takes, a partial take refreshes only what it heard, and a section
// is "updated" only when its winning facts change. A change in the
// issuance (a new observation hour, the forecast now opening with
// "Overnight") is a new report, and every change is logged with when and
// where it was heard: that log is also what the listening schedule learns
// the broadcast's rhythm from (Plan).

import (
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// AreasVersion is bumped when the model changes so that a saved picture
// is rebuilt from the transcripts on hand instead.
const AreasVersion = 3

// Areas is the picture across transmitters.
type Areas struct {
	Version int                  `json:"version"`
	Tx      map[string]*TxArea   `json:"tx"`   // by frequency
	Done    map[string]time.Time `json:"done"` // takes folded in, by transcript id
	zdb     *ZoneDB
	gz      *Gazetteer
}

// TxArea is everything one transmitter's cycle carries.
type TxArea struct {
	Station   Station                  `json:"station"`
	Slots     map[string]*Slot         `json:"slots"`
	Sections  map[string]*SectionState `json:"sections"`
	Heads     map[string]*ZoneHead     `json:"zone_heads"` // zone forecast headings heard, by zone key
	Places    map[string]*PlaceInfo    `json:"places"`     // by place key "Name|State"
	Series    map[string][]Obs         `json:"series"`     // place key → one point per observation time
	Changes   []Change                 `json:"changes"`
	ObsDelays []float64                `json:"obs_delays_min"` // minutes from an observation's time to first hearing it
	ObsOlds   []float64                `json:"obs_olds_min"`   // minutes past the next hour the old report was still read
	LastObsT  time.Time                `json:"last_obs_time"`
	Takes     int                      `json:"takes"`
	LastTake  time.Time                `json:"last_take"`
	StaleObs  time.Time                `json:"stale_obs,omitempty"`  // a take after the next observation was due still read the old one
	TakeTimes []time.Time              `json:"take_times,omitempty"` // recent takes, for "a whole loop was heard without it"
}

// Slot is one fact and the readings of it.
type Slot struct {
	Section string    `json:"sec"`
	Ident   string    `json:"id,omitempty"` // issuance it belongs to (observation time, period date)
	Field   string    `json:"f,omitempty"`
	Cands   []*Cand   `json:"c"`
	First   time.Time `json:"first"`
	Last    time.Time `json:"last"`
}

// Cand is one reading of a slot and how often it was heard so.
type Cand struct {
	Val      string    `json:"v"`
	Takes    float64   `json:"n"`
	First    time.Time `json:"first"`
	Last     time.Time `json:"last"`
	Complete bool      `json:"complete,omitempty"`
	Text     string    `json:"t,omitempty"` // the words, for prose and periods
	Period   *Period   `json:"p,omitempty"`
	Climate  *Climate  `json:"cl,omitempty"`
	Sources  []string  `json:"src,omitempty"`
}

// SectionState is one product of one transmitter (one zone forecast, the
// HWO, one town's observation...).
type SectionState struct {
	ID          string            `json:"id"`
	Product     string            `json:"product"`
	Label       string            `json:"label"`
	Zone        string            `json:"zone,omitempty"`  // zone key, for zone forecasts
	Place       string            `json:"place,omitempty"` // place key, for observations
	Fp          string            `json:"fp"`
	Ident       string            `json:"ident,omitempty"`
	FirstHeard  time.Time         `json:"first_heard"`
	LastHeard   time.Time         `json:"last_heard"`
	LastChanged time.Time         `json:"last_changed"`
	Takes       int               `json:"takes"`
	Complete    int               `json:"complete_takes"`
	ChangeTimes []time.Time       `json:"change_times,omitempty"`
	Acc         map[string]string `json:"acc,omitempty"` // accepted value per slot of the current issuance
	LastKind    string            `json:"last_kind,omitempty"`
	History     []SecVersion      `json:"history,omitempty"`
	Sources     []Src             `json:"sources,omitempty"`
	Confidence  float64           `json:"confidence"`
}

// SecVersion is one accepted version of a section.
type SecVersion struct {
	Fp      string    `json:"fp"`
	Ident   string    `json:"ident,omitempty"`
	From    time.Time `json:"from"`
	To      time.Time `json:"to"`
	Summary string    `json:"summary,omitempty"`
}

// Src is one take of a section: the provenance shown as "how we know".
type Src struct {
	Hit      string    `json:"hit"`
	Heard    time.Time `json:"heard"`
	Text     string    `json:"text"`
	Complete bool      `json:"complete"`
	Changed  bool      `json:"changed,omitempty"`
}

// ZoneHead is a zone forecast heading and the zones it was resolved to.
type ZoneHead struct {
	Key        string    `json:"key"`
	Header     string    `json:"header"`
	Counties   []string  `json:"counties,omitempty"`
	Towns      []string  `json:"towns,omitempty"`
	ZoneIDs    []string  `json:"zone_ids"`
	Names      []string  `json:"names,omitempty"`
	Confidence float64   `json:"confidence"`
	Takes      int       `json:"takes"`
	LastHeard  time.Time `json:"last_heard"`
}

// PlaceInfo is a place the cycle speaks of.
type PlaceInfo struct {
	Name  string   `json:"name"`
	State string   `json:"state,omitempty"`
	Lat   float64  `json:"lat,omitempty"`
	Lon   float64  `json:"lon,omitempty"`
	Kinds []string `json:"kinds"` // home (the hourly report), roundup, zone_town, gauge
	Hits  int      `json:"hits"`  // takes it was named in
}

// Change is one section updated.
type Change struct {
	At      time.Time `json:"at"`
	Tx      string    `json:"tx"`
	FreqHz  int64     `json:"freq_hz"`
	Section string    `json:"section"`
	Product string    `json:"product"`
	Label   string    `json:"label"`
	Kind    string    `json:"kind"` // new, reissued (a new issuance), updated (same issuance, different words)
	Summary string    `json:"summary,omitempty"`
	Hit     string    `json:"hit,omitempty"`
}

// NewAreas starts an empty picture.
func NewAreas() *Areas {
	return &Areas{Version: AreasVersion, Tx: map[string]*TxArea{}, Done: map[string]time.Time{}}
}

// SetRefs gives the zones and the gazetteer to resolve names with.
func (a *Areas) SetRefs(z *ZoneDB, gz *Gazetteer) {
	a.zdb, a.gz = z, gz
	if a.Tx == nil {
		a.Tx = map[string]*TxArea{}
	}
	if a.Done == nil {
		a.Done = map[string]time.Time{}
	}
	// headings heard before the outlines were on disk resolve better now
	for _, t := range a.Tx {
		for _, h := range t.Heads {
			if z != nil && (len(h.ZoneIDs) == 0 || h.Confidence < 1) {
				ids, names, conf := z.ResolveHeader(ZoneHeader{Counties: h.Counties, Towns: h.Towns}, gz, t.Station.Lat, t.Station.Lon)
				if conf >= h.Confidence && len(ids) > 0 {
					h.ZoneIDs, h.Names, h.Confidence = ids, names, conf
				}
			}
		}
	}
}

// Zones is the zone database in use.
func (a *Areas) Zones() *ZoneDB { return a.zdb }

func (a *Areas) tx(st Station) *TxArea {
	k := strconv.FormatInt(st.FreqHz, 10)
	t := a.Tx[k]
	if t == nil {
		t = &TxArea{Station: st}
		a.Tx[k] = t
	}
	if t.Slots == nil {
		t.Slots, t.Sections, t.Heads, t.Places, t.Series = map[string]*Slot{}, map[string]*SectionState{}, map[string]*ZoneHead{}, map[string]*PlaceInfo{}, map[string][]Obs{}
	}
	if st.Call != "" {
		t.Station.Call = st.Call
	}
	if st.Name != "" {
		t.Station.Name = st.Name
	}
	if st.Lat != 0 || st.Lon != 0 {
		t.Station.Lat, t.Station.Lon = st.Lat, st.Lon
	}
	return t
}

// TakeResult says what one take did.
type TakeResult struct {
	Sections []string `json:"sections"` // section ids the take contained
	Changed  []Change `json:"changed"`
	Fresh    bool     `json:"fresh"` // not folded in before
}

const (
	slotKeep      = 48 * time.Hour
	seriesKeep    = HistoryDays * 24 * time.Hour
	maxChanges    = 400
	maxSecSources = 6
)

// Take folds one transcript (raw, as transcribed) of station st heard at
// heard into the picture.
func (a *Areas) Take(st Station, hit string, heard time.Time, raw string) TakeResult {
	if a.Done == nil {
		a.Done = map[string]time.Time{}
	}
	if _, ok := a.Done[hit]; ok && hit != "" {
		return TakeResult{}
	}
	a.Done[hit] = heard
	t := a.tx(st)
	t.Takes++
	if heard.After(t.LastTake) {
		t.LastTake = heard
	}
	t.TakeTimes = append(t.TakeTimes, heard)
	if len(t.TakeTimes) > 400 {
		t.TakeTimes = t.TakeTimes[len(t.TakeTimes)-400:]
	}
	text := Normalize(raw)
	secs := Sections(text)
	tk := &take{a: a, t: t, hit: hit, heard: heard, touched: map[string]bool{}, secText: map[string]Section{}}
	// the observation time this take's roundup belongs to
	for _, s := range secs {
		if s.Product == ProdObs {
			if r := Parse(s.Text, heard, hit); len(r.Obs) > 0 && !r.Obs[0].Regional {
				tk.obsT = r.Obs[0].ObsTime
				break
			}
		}
	}
	if tk.obsT.IsZero() {
		if !t.LastObsT.IsZero() && heard.Sub(t.LastObsT) < 80*time.Minute && !heard.Before(t.LastObsT) {
			tk.obsT = t.LastObsT
		} else {
			tk.obsT = heard.Truncate(time.Hour)
		}
	}
	for _, s := range secs {
		tk.section(s)
	}
	res := TakeResult{Fresh: true}
	ids := make([]string, 0, len(tk.touched))
	for id := range tk.touched {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if c := tk.settle(id); c != nil {
			res.Changed = append(res.Changed, *c)
		}
	}
	res.Sections = ids
	a.prune(heard)
	return res
}

type take struct {
	a       *Areas
	t       *TxArea
	hit     string
	heard   time.Time
	obsT    time.Time
	touched map[string]bool
	secText map[string]Section
}

func placeKey(name, state string) string { return name + "|" + state }

// place resolves a spoken town to the gazetteer's, noting where it was heard.
func (k *take) place(name, state, kind string) (string, *PlaceInfo, bool) {
	// a town already heard with its state ("in Pennsylvania, ... Johnstown")
	// is the one a stateless mention means (a take that began mid-list, the
	// "once again" recap), not a smaller namesake nearer the transmitter
	if state == "" || kind == "zone_town" {
		var best *PlaceInfo
		bk := ""
		for key, pi := range k.t.Places {
			if pi.State != "" && (contains(pi.Kinds, "roundup") || contains(pi.Kinds, "home")) && placesSimilar(pi.Name, name) && (best == nil || len(pi.Kinds) > len(best.Kinds)) {
				best, bk = pi, key
			}
		}
		if best != nil {
			best.Hits++
			if !contains(best.Kinds, kind) {
				best.Kinds = append(best.Kinds, kind)
			}
			return bk, best, true
		}
	}
	p := Place{Name: name, State: state}
	if k.a.gz != nil {
		m, ok := k.a.gz.Match(name, state, k.t.Station.Lat, k.t.Station.Lon)
		if !ok {
			return "", nil, false
		}
		p = m
	}
	key := placeKey(p.Name, p.State)
	pi := k.t.Places[key]
	if pi == nil {
		pi = &PlaceInfo{Name: p.Name, State: p.State, Lat: p.Lat, Lon: p.Lon}
		k.t.Places[key] = pi
	}
	pi.Hits++
	if !contains(pi.Kinds, kind) {
		pi.Kinds = append(pi.Kinds, kind)
	}
	return key, pi, true
}

func placesSimilar(a, b string) bool {
	return strings.EqualFold(a, b) || len(key(a)) >= 5 && lev(key(a), key(b)) <= 1
}

func subset(a, b []string) bool {
	for _, x := range a {
		if !contains(b, x) {
			return false
		}
	}
	return true
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

// vote adds one reading to a slot.
func (k *take) vote(sec, ident, field, val string, w float64, complete bool, fill func(c *Cand)) {
	if val == "" {
		return
	}
	id := sec + "|" + ident + "|" + field
	s := k.t.Slots[id]
	if s == nil {
		s = &Slot{Section: sec, Ident: ident, Field: field, First: k.heard}
		k.t.Slots[id] = s
	}
	if k.heard.After(s.Last) {
		s.Last = k.heard
	}
	var c *Cand
	for _, x := range s.Cands {
		if x.Val == val {
			c = x
			break
		}
	}
	if c == nil {
		c = &Cand{Val: val, First: k.heard}
		s.Cands = append(s.Cands, c)
	}
	c.Takes += w
	if k.heard.After(c.Last) {
		c.Last = k.heard
	}
	c.Complete = c.Complete || complete
	if fill != nil {
		fill(c)
	}
	if k.hit != "" && !contains(c.Sources, k.hit) {
		c.Sources = append(c.Sources, k.hit)
		if len(c.Sources) > 8 {
			c.Sources = c.Sources[len(c.Sources)-8:]
		}
	}
	k.touched[sec] = true
}

// winner is a slot's accepted reading: the most-heard among those heard
// within three hours of the newest (a reissue outvotes a stale majority).
func (s *Slot) winner() (*Cand, float64) {
	var best *Cand
	total, newest := 0.0, time.Time{}
	for _, c := range s.Cands {
		if c.Last.After(newest) {
			newest = c.Last
		}
	}
	for _, c := range s.Cands {
		if newest.Sub(c.Last) > 3*time.Hour {
			continue
		}
		total += c.Takes
		sc := c.Takes
		if c.Complete {
			sc += 0.25
		}
		bs := 0.0
		if best != nil {
			bs = best.Takes
			if best.Complete {
				bs += 0.25
			}
		}
		// a tie keeps the reading heard first: one odd take can't flip it
		if best == nil || sc > bs || (sc == bs && c.First.Before(best.First)) {
			best = c
		}
	}
	if best == nil || total == 0 {
		return best, 0
	}
	return best, best.Takes / total
}

func itoa(p *int) string {
	if p == nil {
		return ""
	}
	return strconv.Itoa(*p)
}

// section votes one section of the take.
func (k *take) section(s Section) {
	t := k.t
	w := 1.0
	if !s.Complete() {
		w = 0.7 // cut off at a clip boundary: its last words may be missing
	}
	switch s.Product {
	case ProdObs:
		r := Parse(s.Text, k.heard, k.hit)
		for _, o := range r.Obs {
			if o.Regional {
				continue
			}
			pk, _, ok := k.place(o.Place, o.State, "home")
			if !ok {
				continue
			}
			sec := "obs|" + pk
			id := o.ObsTime.Format(time.RFC3339)
			switch {
			case o.ObsTime.After(t.LastObsT):
				// first hearing of a new hour's report: an upper bound on when
				// it went on the air (we may not have been listening)
				if d := k.heard.Sub(o.ObsTime).Minutes(); d >= 0 && d < 60 {
					t.ObsDelays = appendCap(t.ObsDelays, d, 72)
				}
				t.LastObsT = o.ObsTime
				t.StaleObs = time.Time{}
			case o.ObsTime.Equal(t.LastObsT) && k.heard.After(o.ObsTime.Add(time.Hour)):
				// past the hour and still the old report: a lower bound
				if d := k.heard.Sub(o.ObsTime.Add(time.Hour)).Minutes(); d < 60 {
					t.ObsOlds = appendCap(t.ObsOlds, d, 72)
				}
				t.StaleObs = k.heard
			}
			k.vote(sec, id, "sky", o.Sky, w, s.Complete(), nil)
			k.vote(sec, id, "temp", itoa(o.TempF), w, s.Complete(), nil)
			k.vote(sec, id, "dew", itoa(o.DewF), w, s.Complete(), nil)
			k.vote(sec, id, "rh", itoa(o.RH), w, s.Complete(), nil)
			if o.WindDir != "" {
				k.vote(sec, id, "wind", o.WindDir+" "+itoa(o.WindMPH), w, s.Complete(), nil)
			}
			if o.PressureInHg != nil {
				k.vote(sec, id, "press", strconv.FormatFloat(*o.PressureInHg, 'f', 2, 64)+" "+o.PressureTrend, w, s.Complete(), nil)
			}
			k.note(sec, ProdObs, "Conditions at "+o.Place, s, "", pk)
		}
		// some stations read the roundup without its "Conditions around"
		if rr := regionalOnly(r.Obs); len(rr) > 0 {
			k.roundup(rr, s, w)
		}
	case ProdRoundup:
		r := Parse(s.Text, k.heard, k.hit)
		k.roundup(r.Obs, s, w)
	case ProdZFP:
		k.zfp(s, w)
	case ProdSynopsis:
		body := strings.TrimSpace(reSynHead.ReplaceAllString(s.Text, ""))
		if len(strings.Fields(body)) >= 4 {
			k.prose("syn", "synopsis", ProdSynopsis, "Synopsis", body, s, w)
		}
	case ProdHWO:
		k.hwo(s, w)
	case ProdSpotter:
		body := s.Text
		val := ""
		if regexpNotExpected.MatchString(body) {
			val = "none"
		}
		k.prose("spotter", "spotter", ProdSpotter, "Spotter statement", body, s, w, val)
	case ProdClimate:
		r := Parse(s.Text, k.heard, k.hit)
		if r.Climate == nil {
			return
		}
		kind := "yesterday"
		if regexpEvening.MatchString(s.Text) {
			kind = "evening"
		}
		c := r.Climate
		date := c.Date
		if date == "" {
			date = k.heard.Format("2006-01-02")
		}
		site := ""
		if m := regexpClimSite.FindStringSubmatch(s.Text); m != nil {
			site = strings.TrimSpace(m[1])
		}
		sec := "climate|" + kind
		val := strings.Join([]string{itoa(c.HighF), itoa(c.LowF), fmtF(c.PrecipIn), fmtF(c.MonthIn), itoa(c.NormalHighF), itoa(c.NormalLowF), itoa(c.RecordHighF), itoa(c.RecordLowF)}, "|")
		if strings.Trim(val, "|") == "" {
			return
		}
		cc := *c
		cc.Text = site
		k.vote(sec, date, "summary", val, w, s.Complete(), func(x *Cand) {
			if x.Climate == nil || s.Complete() {
				x.Climate = &cc
			}
		})
		lbl := map[string]string{"yesterday": "Climate summary for yesterday", "evening": "Climate summary this evening"}[kind]
		k.note(sec, ProdClimate, lbl, s, "", "")
	case ProdRiver:
		r := Parse(s.Text, k.heard, k.hit)
		date := k.heard.Format("2006-01-02")
		for _, rv := range r.Rivers {
			g := rv.Gauge
			if k.a.gz != nil {
				if e, ok := k.a.gz.Gauge(rv.Gauge, rv.River, t.Station.Lat, t.Station.Lon); ok {
					g = e.Name
					pk := placeKey(e.Name, StateName(e.State))
					if t.Places[pk] == nil {
						t.Places[pk] = &PlaceInfo{Name: e.Name, State: StateName(e.State), Lat: e.Lat, Lon: e.Lon}
					}
					if !contains(t.Places[pk].Kinds, "gauge") {
						t.Places[pk].Kinds = append(t.Places[pk].Kinds, "gauge")
					}
				} else if k.a.gz.HasGauges(t.Station.Lat, t.Station.Lon) {
					continue // a misheard gauge name
				}
			}
			k.vote("river", date, g, strconv.FormatFloat(rv.StageFt, 'f', 1, 64), w, s.Complete(), nil)
		}
		body := strings.TrimSpace(s.Text)
		if len(r.Rivers) == 0 && len(strings.Fields(body)) >= 5 {
			k.vote("river", date, "~report", textPrint(body), w, s.Complete(), func(x *Cand) {
				if len(body) > len(x.Text) || s.Complete() {
					x.Text = body
				}
			})
		}
		k.note("river", ProdRiver, "River report", s, "", "")
	case ProdSun:
		r := Parse(s.Text, k.heard, k.hit)
		if r.Sun != nil {
			k.vote("sun", r.Sun.Date, "times", r.Sun.Sunrise+"-"+r.Sun.Sunset, w, s.Complete(), nil)
			k.note("sun", ProdSun, "Sunrise and sunset", s, "", "")
		}
	case ProdStatement:
		k.prose("statement", "statement", ProdStatement, "Special statement", s.Text, s, w)
	}
}

var (
	reSynHead         = regexp.MustCompile(`(?i)^(?:and )?(?:now )?(?:this|the) synopsis[.,]?\s*`)
	regexpNotExpected = regexp.MustCompile(`(?i)not expected|no hazardous weather is expected`)
	regexpEvening     = regexp.MustCompile(`(?i)this evening|as of \d{1,2} ?pm`)
	regexpClimSite    = regexp.MustCompile(`(?i)\bThe ([A-Z][A-Za-z ]{2,40}?) climate summary`)
	reHWOExt          = regexp.MustCompile(`(?i)(?:and )?now the hazardous weather outlook for the extended period|\bfor the extended period\b`)
	reHWOArea         = regexp.MustCompile(`(?i)hazardous weather outlook for ([^.]+?)(?:,? for today and tonight|\.|$)`)
)

func appendCap(xs []float64, v float64, n int) []float64 {
	xs = append(xs, v)
	if len(xs) > n {
		xs = xs[len(xs)-n:]
	}
	return xs
}

func fmtF(p *float64) string {
	if p == nil {
		return ""
	}
	return strconv.FormatFloat(*p, 'f', 2, 64)
}

func regionalOnly(os []Obs) []Obs {
	var out []Obs
	for _, o := range os {
		if o.Regional {
			out = append(out, o)
		}
	}
	return out
}

func (k *take) roundup(os []Obs, s Section, w float64) {
	id := k.obsT.Format(time.RFC3339)
	n := 0
	for _, o := range os {
		if !o.Regional || o.TempF == nil {
			continue
		}
		st := o.State
		if strings.Contains(strings.ToLower(o.Text), "skies") {
			st = "" // the recap ("once again, at Morgantown, 56 degrees under sunny skies"): the state before it is another town's
		}
		pk, _, ok := k.place(o.Place, st, "roundup")
		if !ok {
			continue
		}
		k.vote("roundup", id, pk, o.Sky+"|"+itoa(o.TempF), w, s.Complete(), nil)
		n++
	}
	if n > 0 {
		k.note("roundup", ProdRoundup, "Regional roundup", s, "", "")
	}
}

// prose votes a free-text product: readings whose words mostly agree are
// one reading; val, when given, is the reading's meaning ("none").
func (k *take) prose(sec, field, prod, label, body string, s Section, w float64, val ...string) {
	body = strings.TrimSpace(body)
	if body == "" {
		return
	}
	v := textPrint(body)
	if len(val) > 0 && val[0] != "" {
		v = val[0]
	} else if sl := k.t.Slots[sec+"||"+field]; sl != nil {
		ws := words(body)
		for _, c := range sl.Cands {
			if c.Text != "" && jaccard(ws, words(c.Text)) >= 0.6 {
				v = c.Val // the same words, transcribed a little differently
				break
			}
		}
	}
	k.vote(sec, "", field, v, w, s.Complete(), func(c *Cand) {
		if c.Text == "" || (s.Complete() && len(body) >= len(c.Text)/2) || len(body) > len(c.Text) && !c.Complete {
			c.Text = body
		}
	})
	k.note(sec, prod, label, s, "", "")
}

func (k *take) hwo(s Section, w float64) {
	text := s.Text
	if m := reHWOArea.FindStringSubmatch(text); m != nil {
		area := strings.TrimSpace(m[1])
		k.vote("hwo", "", "area", textPrint(area), w, s.Complete(), func(c *Cand) {
			if c.Text == "" {
				c.Text = area
			}
		})
	}
	day, ext := text, ""
	if m := reHWOExt.FindStringIndex(text); m != nil {
		day, ext = text[:m[0]], text[m[0]:]
	}
	part := func(field, body string) {
		body = strings.TrimSpace(body)
		if body == "" {
			return
		}
		v := textPrint(body)
		if regexpNotExpected.MatchString(body) && len(strings.Fields(body)) < 30 {
			v = "none"
		}
		k.vote("hwo", "", field, v, w, s.Complete() || ext != "" && field == "day1", func(c *Cand) {
			if len(body) > len(c.Text) {
				c.Text = body
			}
		})
	}
	if reHWOArea.MatchString(day) || ext != "" {
		part("day1", day)
	}
	if ext != "" {
		part("extended", ext)
	}
	k.note("hwo", ProdHWO, "Hazardous weather outlook", s, "", "")
}

// zoneKey names a zone forecast: its zone ids when resolved, else its
// heading's words.
func (k *take) zoneKey(s Section) string {
	t := k.t
	if !s.Opened || s.Header == "" {
		// a forecast heard from the middle: the zone this transmitter
		// reads most (one zone per transmitter is the usual case)
		best, bn := "", 0
		for key, h := range t.Heads {
			if h.Takes > bn || h.Takes == bn && key < best {
				best, bn = key, h.Takes
			}
		}
		return best
	}
	zh := ParseZoneHeader(s.Header)
	var ids, names []string
	conf := 0.0
	if k.a.zdb != nil {
		ids, names, conf = k.a.zdb.ResolveHeader(zh, k.a.gz, t.Station.Lat, t.Station.Lon)
	}
	key := strings.Join(ids, "+")
	if conf < 1 {
		// garbled: the heading heard before whose zones hold these, or
		// that sounds most like it, or else the one this transmitter reads
		ws := words(s.Header)
		dom, dn := "", 0
		for hk, h := range t.Heads {
			if h.Confidence >= 1 && h.Takes > dn {
				dom, dn = hk, h.Takes
			}
		}
		alt := ""
		for hk, h := range t.Heads {
			if h.Confidence >= 1 && len(ids) > 0 && subset(ids, h.ZoneIDs) || jaccard(ws, words(h.Header)) >= 0.5 {
				alt = hk
				break
			}
		}
		switch {
		case alt != "":
			key = alt
		case conf < 0.5 && dn >= 2:
			key = dom
		case key == "" || conf < 0.5:
			key = "h:" + canon(s.Header)
		}
		if h := t.Heads[key]; h != nil && h.Confidence >= 1 {
			h.Takes++
			if k.heard.After(h.LastHeard) {
				h.LastHeard = k.heard
			}
			return key
		}
	}
	h := t.Heads[key]
	if h == nil {
		h = &ZoneHead{Key: key}
		t.Heads[key] = h
	}
	h.Takes++
	if k.heard.After(h.LastHeard) {
		h.LastHeard = k.heard
	}
	if conf >= h.Confidence && len(ids) > 0 {
		h.Header, h.Counties, h.Towns, h.ZoneIDs, h.Names, h.Confidence = s.Header, zh.Counties, zh.Towns, ids, names, conf
	} else if h.Header == "" {
		h.Header, h.Counties, h.Towns = s.Header, zh.Counties, zh.Towns
	}
	for _, town := range zh.Towns {
		k.place(town, "", "zone_town")
	}
	return key
}

func (k *take) zfp(s Section, w float64) {
	zk := k.zoneKey(s)
	if zk == "" {
		zk = "h:unknown"
	}
	r := Parse(s.Text, k.heard, k.hit)
	if len(r.Periods) == 0 {
		return
	}
	sec := "zfp|" + zk
	for i, p := range r.Periods {
		p := p
		pw := w
		if p.Partial || (!s.Closed && i == len(r.Periods)-1) {
			if p.TMinF == nil && p.TMaxF == nil {
				continue // cut before its temperature: nothing to vote on
			}
			pw = 0.5
		}
		dn := "d"
		if p.Night {
			dn = "n"
		}
		// the period's name is not part of the reading: "Tonight" and "Rest
		// of tonight" are the same night, and the slot is keyed by date
		val := strings.Join([]string{"", itoa(p.TMinF), itoa(p.TMaxF), itoa(p.PoP), skyClass(p.Sky + " " + p.Text)}, "|")
		k.vote(sec, p.Date+dn, "period", val, pw, s.Complete() && !p.Partial, func(c *Cand) {
			if c.Period == nil || (!p.Partial && len(p.Text) > len(c.Period.Text)) || c.Period.Partial && !p.Partial {
				cp := p
				c.Period = &cp
			}
		})
	}
	h := t2label(k.t.Heads[zk])
	k.note(sec, ProdZFP, h, s, zk, "")
}

func t2label(h *ZoneHead) string {
	if h == nil {
		return "Zone forecast"
	}
	if len(h.Names) > 0 {
		return "Forecast for " + joinAnd(h.Names)
	}
	if len(h.Counties) > 0 {
		return "Forecast for " + joinAnd(h.Counties)
	}
	if len(h.Towns) > 0 {
		return "Forecast for " + joinAnd(h.Towns)
	}
	return "Zone forecast"
}

func joinAnd(xs []string) string {
	switch len(xs) {
	case 0:
		return ""
	case 1:
		return xs[0]
	}
	return strings.Join(xs[:len(xs)-1], ", ") + " and " + xs[len(xs)-1]
}

// skyClass reduces forecast wording to what an icon shows, so two takes
// that word the sky slightly differently still agree.
func skyClass(s string) string {
	s = strings.ToLower(s)
	switch {
	case strings.Contains(s, "thunder"):
		return "storm"
	case strings.Contains(s, "snow") || strings.Contains(s, "sleet") || strings.Contains(s, "freezing"):
		return "snow"
	case strings.Contains(s, "rain") || strings.Contains(s, "shower") || strings.Contains(s, "drizzle"):
		return "rain"
	case strings.Contains(s, "mostly cloudy") || strings.Contains(s, "becoming cloudy") || strings.HasPrefix(s, "cloudy"):
		return "mcloudy"
	case strings.Contains(s, "partly"):
		return "partly"
	case strings.Contains(s, "sunny") || strings.Contains(s, "clear"):
		return "clear"
	case strings.Contains(s, "fog"):
		return "fog"
	}
	return ""
}

// note records that the take carried a section (provenance).
func (k *take) note(sec, prod, label string, s Section, zone, place string) {
	ss := k.t.Sections[sec]
	if ss == nil {
		ss = &SectionState{ID: sec, Product: prod, FirstHeard: k.heard}
		k.t.Sections[sec] = ss
	}
	ss.Label, ss.Zone, ss.Place = label, zone, place
	k.touched[sec] = true
	if prev, ok := k.secText[sec]; ok && len(prev.Text) >= len(s.Text) {
		return
	}
	k.secText[sec] = s
}

// settle recomputes a section's accepted version after the take and logs a
// change.
func (k *take) settle(sec string) *Change {
	t := k.t
	ss := t.Sections[sec]
	if ss == nil {
		return nil
	}
	ident, fp, sum, conf, vals := t.currentVals(sec)
	if fp == "" {
		return nil
	}
	if k.heard.After(ss.LastHeard) {
		ss.LastHeard = k.heard
	}
	ss.Takes++
	s := k.secText[sec]
	if s.Complete() {
		ss.Complete++
	}
	ss.Confidence = conf
	// What counts as a change: a new issuance (the observation hour, the
	// forecast's first period), or a confirmed reading of a fact already
	// accepted that differs from it. More of the same issuance heard (a
	// roundup town the last take was cut before) is not a change.
	kind := ""
	var what []string
	switch {
	case ss.Fp == "":
		kind = "new"
	case ident != ss.Ident && ident > ss.Ident:
		kind = "reissued"
	case ident != ss.Ident:
		// an older issuance heard late (a replay): keep the newer
		return nil
	default:
		for id, v := range vals {
			if old, ok := ss.Acc[id]; ok && old != v.v && v.ok {
				kind = "updated"
				what = append(what, id)
			}
		}
	}
	if kind == "updated" && ss.LastKind == "reissued" && k.heard.Sub(ss.LastChanged) < 45*time.Minute {
		// the takes settling on the new issuance's words, not a new change
		kind = ""
	}
	if kind == "new" || kind == "reissued" || ss.Acc == nil {
		ss.Acc = map[string]string{}
	}
	for id, v := range vals {
		if _, ok := ss.Acc[id]; !ok || v.ok {
			ss.Acc[id] = v.v
		}
	}
	var ch *Change
	if kind != "" {
		if n := len(ss.History); n > 0 {
			ss.History[n-1].To = k.heard
		}
		ss.History = append(ss.History, SecVersion{Fp: fp, Ident: ident, From: k.heard, To: k.heard, Summary: sum})
		if len(ss.History) > 40 {
			ss.History = ss.History[len(ss.History)-40:]
		}
		ss.Ident = ident
		if kind != "new" {
			ss.LastKind = kind
			ss.LastChanged = k.heard
			ss.ChangeTimes = append(ss.ChangeTimes, k.heard)
			if len(ss.ChangeTimes) > 120 {
				ss.ChangeTimes = ss.ChangeTimes[len(ss.ChangeTimes)-120:]
			}
		} else if ss.LastChanged.IsZero() {
			ss.LastChanged = k.heard
		}
		if len(what) > 0 {
			sort.Strings(what)
			sum = strings.TrimSpace(sum + " (" + strings.Join(what, ", ") + ")")
		}
		ch = &Change{At: k.heard, Tx: t.Station.Call, FreqHz: t.Station.FreqHz, Section: sec, Product: ss.Product, Label: ss.Label, Kind: kind, Summary: sum, Hit: k.hit}
		t.Changes = append(t.Changes, *ch)
		if len(t.Changes) > maxChanges {
			t.Changes = t.Changes[len(t.Changes)-maxChanges:]
		}
	} else if n := len(ss.History); n > 0 && k.heard.After(ss.History[n-1].To) {
		ss.History[n-1].To = k.heard
		ss.History[n-1].Summary = sum
	}
	ss.Fp = fp
	if s.Text != "" {
		ss.Sources = append(ss.Sources, Src{Hit: k.hit, Heard: k.heard, Text: s.Text, Complete: s.Complete(), Changed: ch != nil})
		sort.SliceStable(ss.Sources, func(i, j int) bool { return ss.Sources[i].Heard.Before(ss.Sources[j].Heard) })
		if len(ss.Sources) > maxSecSources {
			ss.Sources = ss.Sources[len(ss.Sources)-maxSecSources:]
		}
	}
	if ss.Product == ProdObs || ss.Product == ProdRoundup {
		t.updateSeries(sec)
	}
	return ch
}

// current is a section's accepted content: its issuance, fingerprint, a
// one-line summary and a confidence (0..1).
func (t *TxArea) current(sec string) (ident, fp, summary string, conf float64) {
	ident, fp, summary, conf, _ = t.currentVals(sec)
	return
}

// currentVals is current with each current slot's accepted reading, and
// whether that reading is confirmed (heard on two takes, or never
// contradicted).
func (t *TxArea) currentVals(sec string) (ident, fp, summary string, conf float64, vals map[string]accVal) {
	var slots []*Slot
	latest := ""
	newest := time.Time{}
	for _, s := range t.Slots {
		if s.Section != sec {
			continue
		}
		slots = append(slots, s)
		if s.Last.After(newest) {
			newest = s.Last
		}
		if s.Ident > latest {
			latest = s.Ident
		}
	}
	if len(slots) == 0 {
		return "", "", "", 0, nil
	}
	prod := strings.SplitN(sec, "|", 2)[0]
	var cur []*Slot
	for _, s := range slots {
		switch prod {
		case "obs", "roundup", "climate", "river", "sun":
			if s.Ident != latest {
				continue
			}
		case "zfp":
			if newest.Sub(s.Last) > 100*time.Minute {
				continue // a period this issuance no longer reads
			}
		}
		cur = append(cur, s)
	}
	sort.Slice(cur, func(i, j int) bool { return cur[i].Ident+cur[i].Field < cur[j].Ident+cur[j].Field })
	var parts []string
	sum := 0.0
	first := ""
	vals = map[string]accVal{}
	for _, s := range cur {
		c, share := s.winner()
		if c == nil {
			continue
		}
		vals[s.Ident+"|"+s.Field] = accVal{c.Val, c.Takes >= 1.5 || len(s.Cands) == 1 && c.Takes >= 1}
		// a fact heard once, in a take that disagreed with nothing, counts half
		if c.Takes < 1.5 && len(s.Cands) == 1 {
			share *= 0.75
		}
		sum += share
		parts = append(parts, s.Ident+"="+s.Field+"="+c.Val)
		if first == "" {
			first = s.Ident
		}
	}
	if len(parts) == 0 {
		return "", "", "", 0, nil
	}
	conf = sum / float64(len(parts))
	ident = latest
	if prod == "zfp" {
		ident = first // the forecast's first period: when it rolls on, a new issuance
		if h := t.Heads[strings.TrimPrefix(sec, "zfp|")]; h != nil {
			conf *= 0.6 + 0.4*h.Confidence
		}
	}
	summary = t.summarize(prod, cur)
	return ident, fingerprint(parts...), summary, math.Round(conf*100) / 100, vals
}

type accVal struct {
	v  string
	ok bool // confirmed
}

func (t *TxArea) summarize(prod string, cur []*Slot) string {
	get := func(f string) string {
		for _, s := range cur {
			if s.Field == f {
				if c, _ := s.winner(); c != nil {
					return c.Val
				}
			}
		}
		return ""
	}
	switch prod {
	case "obs":
		if len(cur) == 0 {
			return ""
		}
		tt, _ := time.Parse(time.RFC3339, cur[0].Ident)
		return strings.TrimSpace(fmt.Sprintf("%s: %s, %s°F", tt.Format("3 pm"), get("sky"), get("temp")))
	case "roundup":
		return fmt.Sprintf("%d places", len(cur))
	case "zfp":
		for _, s := range cur {
			if c, _ := s.winner(); c != nil && c.Period != nil {
				p := c.Period
				return strings.TrimSpace(p.Name + ": " + p.Text)
			}
		}
	case "hwo":
		d, e := get("day1"), get("extended")
		if d == "none" && (e == "none" || e == "") {
			return "no hazardous weather expected"
		}
		return "hazards in the outlook"
	case "syn", "statement", "spotter":
		for _, s := range cur {
			if c, _ := s.winner(); c != nil {
				return clip(c.Text, 140)
			}
		}
	case "river":
		return fmt.Sprintf("%d gauges", len(cur))
	case "climate":
		return "summary for " + cur[0].Ident
	case "sun":
		return get("times")
	}
	return ""
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// updateSeries writes the accepted observations of a section into the
// per-place history.
func (t *TxArea) updateSeries(sec string) {
	byIdent := map[string]map[string]string{} // ident → field → val
	for _, s := range t.Slots {
		if s.Section != sec {
			continue
		}
		if c, _ := s.winner(); c != nil {
			if byIdent[s.Ident] == nil {
				byIdent[s.Ident] = map[string]string{}
			}
			byIdent[s.Ident][s.Field] = c.Val
		}
	}
	put := func(pk string, o Obs) {
		ser := t.Series[pk]
		i := sort.Search(len(ser), func(i int) bool { return !ser[i].ObsTime.Before(o.ObsTime) })
		if i < len(ser) && ser[i].ObsTime.Equal(o.ObsTime) {
			if !ser[i].Regional && o.Regional {
				return // the full report beats the roundup's line
			}
			ser[i] = o
		} else {
			ser = append(ser, Obs{})
			copy(ser[i+1:], ser[i:])
			ser[i] = o
		}
		cut := o.ObsTime.Add(-seriesKeep)
		for len(ser) > 0 && ser[0].ObsTime.Before(cut) {
			ser = ser[1:]
		}
		t.Series[pk] = ser
	}
	for ident, f := range byIdent {
		ot, err := time.Parse(time.RFC3339, ident)
		if err != nil {
			continue
		}
		if strings.HasPrefix(sec, "obs|") {
			pk := strings.TrimPrefix(sec, "obs|")
			pi := t.Places[pk]
			o := Obs{ObsTime: ot, Sky: f["sky"]}
			if pi != nil {
				o.Place, o.State, o.Lat, o.Lon = pi.Name, pi.State, pi.Lat, pi.Lon
			}
			o.TempF, o.DewF, o.RH = atoiP(f["temp"]), atoiP(f["dew"]), atoiP(f["rh"])
			if w := strings.Fields(f["wind"]); len(w) > 0 {
				o.WindDir = w[0]
				if len(w) > 1 {
					o.WindMPH = atoiP(w[1])
				}
			}
			if p := strings.Fields(f["press"]); len(p) > 0 {
				if v, err := strconv.ParseFloat(p[0], 64); err == nil {
					o.PressureInHg = &v
				}
				if len(p) > 1 {
					o.PressureTrend = p[1]
				}
			}
			put(pk, o)
			continue
		}
		for pk, v := range f { // roundup: field is the place
			sky, temp, _ := strings.Cut(v, "|")
			pi := t.Places[pk]
			o := Obs{ObsTime: ot, Sky: sky, TempF: atoiP(temp), Regional: true}
			if pi != nil {
				o.Place, o.State, o.Lat, o.Lon = pi.Name, pi.State, pi.Lat, pi.Lon
			}
			put(pk, o)
		}
	}
}

func atoiP(s string) *int {
	if s == "" {
		return nil
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return nil
	}
	return &n
}

func (a *Areas) prune(now time.Time) {
	for id, t := range a.Done {
		if now.Sub(t) > 5*24*time.Hour {
			delete(a.Done, id)
		}
	}
	for _, t := range a.Tx {
		for id, s := range t.Slots {
			if now.Sub(s.Last) > slotKeep {
				delete(t.Slots, id)
			}
		}
	}
}
