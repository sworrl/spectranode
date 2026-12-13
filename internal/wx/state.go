package wx

import (
	"sort"
	"strings"
	"time"
)

// Station is the NWR transmitter a State was built from.
type Station struct {
	Call      string    `json:"call,omitempty"`
	FreqHz    int64     `json:"freq_hz"`
	Name      string    `json:"name,omitempty"`
	Office    string    `json:"office,omitempty"`
	PowerW    int       `json:"power_w,omitempty"`
	Lat       float64   `json:"lat,omitempty"`
	Lon       float64   `json:"lon,omitempty"`
	LastHeard time.Time `json:"last_heard"`
	Reports   int       `json:"transcripts"`
}

// State is the merged weather picture from one NWR station.
type State struct {
	Station  Station            `json:"station"`
	Home     string             `json:"home,omitempty"` // town the hourly report is mostly for
	HomeN    map[string]int     `json:"home_counts,omitempty"`
	Current  *Obs               `json:"current,omitempty"`
	History  []Obs              `json:"history"` // home town, one per observation time
	Regional map[string]*Obs    `json:"regional"`
	Zone     string             `json:"zone,omitempty"`
	ZoneSeen time.Time          `json:"zone_heard,omitempty"`
	Periods  map[string]*Period `json:"periods"` // date+day/night
	Synopsis *Text              `json:"synopsis,omitempty"`
	Climate  *Climate           `json:"climate,omitempty"`
	Sun      *Sun               `json:"sun,omitempty"`
	Rivers   map[string]*River  `json:"rivers"`
	Hazards  map[string]*Hazard `json:"hazards"`
	Quiet    *Text              `json:"no_hazards,omitempty"` // last "no hazardous weather is expected"
}

// NewState starts an empty picture for a station.
func NewState(st Station) *State {
	return &State{Station: st, HomeN: map[string]int{}, Regional: map[string]*Obs{}, Periods: map[string]*Period{}, Rivers: map[string]*River{}, Hazards: map[string]*Hazard{}}
}

// HistoryDays is how long the hourly history is kept.
const HistoryDays = 14

// Merge folds one transcript's report into the picture. Reports may
// arrive out of order (a replay at start-up); newer facts win.
func (s *State) Merge(r Report, gz *Gazetteer) {
	if r.Heard.After(s.Station.LastHeard) {
		s.Station.LastHeard = r.Heard
	}
	s.Station.Reports++
	if r.Office != "" {
		s.Station.Office = r.Office
	}
	if r.PowerW > 0 {
		s.Station.PowerW = r.PowerW
	}
	if s.HomeN == nil {
		s.HomeN = map[string]int{}
	}
	for _, o := range r.Obs {
		if !o.Regional {
			s.HomeN[o.Place]++
			if s.HomeN[o.Place] > s.HomeN[s.Home] {
				s.Home = o.Place
			}
		}
	}
	for _, o := range r.Obs {
		o := o
		if gz != nil {
			p, ok := gz.Match(o.Place, o.State, s.Station.Lat, s.Station.Lon)
			if !ok {
				continue // a misheard name we can't place
			}
			o.Place, o.State, o.Lat, o.Lon = p.Name, p.State, p.Lat, p.Lon
		}
		if o.Place == s.Home && o.Regional {
			continue // "once again at Morgantown": already in the full report
		}
		if o.Place != s.Home && !o.Regional {
			o.Regional = true // some stations also read a full report for a second town
		}
		if o.Regional {
			cur := s.Regional[o.Place]
			if cur == nil || !o.ObsTime.Before(cur.ObsTime) {
				if cur != nil && o.ObsTime.Equal(cur.ObsTime) && o.Heard.Before(cur.Heard) {
					continue
				}
				s.Regional[o.Place] = &o
			}
			continue
		}
		s.addHistory(o)
	}
	if len(s.History) > 0 {
		c := s.History[len(s.History)-1]
		s.Current = &c
	}
	if r.Zone != "" && !r.Heard.Before(s.ZoneSeen) {
		s.Zone, s.ZoneSeen = r.Zone, r.Heard
	}
	for _, p := range r.Periods {
		p := p
		k := p.Date + map[bool]string{false: "d", true: "n"}[p.Night]
		cur := s.Periods[k]
		switch {
		case cur == nil:
			s.Periods[k] = &p
		case p.Partial && !cur.Partial && cur.Heard.After(p.Heard.Add(-3*time.Hour)):
			// keep the complete reading unless it is hours older
		case p.Heard.After(cur.Heard) || (cur.Partial && !p.Partial):
			if p.Partial && len(p.Text) < len(cur.Text) && strings.HasPrefix(cur.Text, p.Text[:min(len(p.Text), 20)]) {
				cur.Heard = p.Heard // same words, shorter cut: just refresh
				continue
			}
			s.Periods[k] = &p
		}
	}
	if r.Synopsis != nil && (s.Synopsis == nil || r.Heard.After(s.Synopsis.Heard)) {
		s.Synopsis = r.Synopsis
	}
	if r.Climate != nil {
		s.Climate = mergeClimate(s.Climate, r.Climate)
	}
	if r.Sun != nil && (s.Sun == nil || r.Heard.After(s.Sun.Heard)) {
		s.Sun = r.Sun
	}
	for _, rv := range r.Rivers {
		rv := rv
		if e, ok := gz.Gauge(rv.Gauge, rv.River, s.Station.Lat, s.Station.Lon); ok {
			// the NWS forecast point: its name, and the river it is on
			// (the report's "also for the Ohio River" is easy to miss)
			rv.Gauge, rv.Lat, rv.Lon, rv.ID = e.Name, e.Lat, e.Lon, e.Note
			rv.River = strings.TrimSuffix(e.River, " River")
		} else if gz.HasGauges(s.Station.Lat, s.Station.Lon) {
			continue // a misheard name no gauge near here goes by
		}
		k := rv.Gauge
		for g := range s.Rivers { // misheard spellings of a gauge already known
			if g != k && lev(key(g), key(k)) <= max(1, len(key(k))/5) {
				k = g
			}
		}
		if cur := s.Rivers[k]; cur == nil || rv.Heard.After(cur.Heard) {
			rv.Gauge = k
			s.Rivers[k] = &rv
		}
	}
	for _, h := range r.Hazards {
		h := h
		if cur := s.Hazards[h.Event]; cur == nil || h.Heard.After(cur.Heard) {
			s.Hazards[h.Event] = &h
		}
	}
	if r.NoHazards && (s.Quiet == nil || r.Heard.After(s.Quiet.Heard)) {
		s.Quiet = &Text{Text: "No hazardous weather is expected at this time.", Heard: r.Heard, Source: r.Source}
	}
}

// addHistory merges o into the history entry for its observation time.
func (s *State) addHistory(o Obs) {
	i := sort.Search(len(s.History), func(i int) bool { return !s.History[i].ObsTime.Before(o.ObsTime) })
	if i < len(s.History) && s.History[i].ObsTime.Equal(o.ObsTime) && s.History[i].Place == o.Place {
		h := &s.History[i]
		if o.Heard.After(h.Heard) {
			h.Heard = o.Heard
		}
		if h.TempF == nil {
			h.TempF = o.TempF
		}
		if h.DewF == nil {
			h.DewF = o.DewF
		}
		if h.RH == nil {
			h.RH = o.RH
		}
		if h.WindDir == "" {
			h.WindDir, h.WindMPH = o.WindDir, o.WindMPH
		}
		if h.PressureInHg == nil {
			h.PressureInHg, h.PressureTrend = o.PressureInHg, o.PressureTrend
		}
		if len(o.Text) > len(h.Text) {
			h.Text, h.Source = o.Text, o.Source
		}
		return
	}
	s.History = append(s.History, Obs{})
	copy(s.History[i+1:], s.History[i:])
	s.History[i] = o
	cut := s.History[len(s.History)-1].ObsTime.AddDate(0, 0, -HistoryDays)
	for len(s.History) > 0 && s.History[0].ObsTime.Before(cut) {
		s.History = s.History[1:]
	}
}

func mergeClimate(a, b *Climate) *Climate {
	if a == nil || (b.Date != "" && a.Date != "" && b.Date > a.Date) {
		return b
	}
	if b.Date != "" && a.Date != "" && b.Date < a.Date {
		return a
	}
	out := *a
	pick := func(dst **int, v *int) {
		if v != nil {
			*dst = v
		}
	}
	pick(&out.HighF, b.HighF)
	pick(&out.LowF, b.LowF)
	pick(&out.NormalHighF, b.NormalHighF)
	pick(&out.NormalLowF, b.NormalLowF)
	pick(&out.RecordHighF, b.RecordHighF)
	pick(&out.RecordHighY, b.RecordHighY)
	pick(&out.RecordLowF, b.RecordLowF)
	pick(&out.RecordLowY, b.RecordLowY)
	if b.PrecipIn != nil {
		out.PrecipIn = b.PrecipIn
	}
	if b.MonthIn != nil {
		out.MonthIn = b.MonthIn
	}
	if b.Date != "" {
		out.Date = b.Date
	}
	if b.Heard.After(out.Heard) {
		out.Heard, out.Source = b.Heard, b.Source
	}
	return &out
}

// View is the JSON served to the console.
type View struct {
	Station  Station `json:"station"`
	Current  *Obs    `json:"current,omitempty"`
	History  []Obs   `json:"history"`
	Regional []*Obs  `json:"regional"`
	Forecast struct {
		Zone    string    `json:"zone,omitempty"`
		Heard   time.Time `json:"heard,omitempty"`
		Periods []*Period `json:"periods"`
	} `json:"forecast"`
	Synopsis *Text     `json:"synopsis,omitempty"`
	Alerts   []*Hazard `json:"alerts"`
	Quiet    *Text     `json:"no_hazards,omitempty"`
	Climate  *Climate  `json:"climate,omitempty"`
	Sun      *Sun      `json:"sun,omitempty"`
	Rivers   []*River  `json:"rivers"`
}

// View renders the picture as of now: past forecast periods, roundup
// entries older than 6 h and hazards not repeated for 3 h are dropped.
func (s *State) View(now time.Time) View {
	v := View{Station: s.Station, Current: s.Current, History: s.History, Synopsis: s.Synopsis, Quiet: s.Quiet, Climate: s.Climate, Sun: s.Sun}
	if v.History == nil {
		v.History = []Obs{}
	}
	for _, o := range s.Regional {
		if now.Sub(o.ObsTime) < 6*time.Hour {
			v.Regional = append(v.Regional, o)
		}
	}
	sort.Slice(v.Regional, func(i, j int) bool { return v.Regional[i].Place < v.Regional[j].Place })
	today := now.Format("2006-01-02")
	for _, p := range s.Periods {
		if p.Date > today || (p.Date == today && (p.Night || now.Hour() < 18)) {
			v.Forecast.Periods = append(v.Forecast.Periods, p)
		}
		if p.Heard.After(v.Forecast.Heard) {
			v.Forecast.Heard = p.Heard
		}
	}
	sort.Slice(v.Forecast.Periods, func(i, j int) bool {
		a, b := v.Forecast.Periods[i], v.Forecast.Periods[j]
		if a.Date != b.Date {
			return a.Date < b.Date
		}
		return !a.Night && b.Night
	})
	v.Forecast.Zone = s.Zone
	for _, h := range s.Hazards {
		if now.Sub(h.Heard) < 3*time.Hour && (s.Quiet == nil || h.Heard.After(s.Quiet.Heard)) {
			v.Alerts = append(v.Alerts, h)
		}
	}
	for _, r := range s.Rivers {
		if now.Sub(r.Heard) < 48*time.Hour {
			v.Rivers = append(v.Rivers, r)
		}
	}
	sort.Slice(v.Rivers, func(i, j int) bool { return v.Rivers[i].Gauge < v.Rivers[j].Gauge })
	if v.Regional == nil {
		v.Regional = []*Obs{}
	}
	if v.Forecast.Periods == nil {
		v.Forecast.Periods = []*Period{}
	}
	if v.Alerts == nil {
		v.Alerts = []*Hazard{}
	}
	if v.Rivers == nil {
		v.Rivers = []*River{}
	}
	return v
}

// KeepOlder carries over from old (a picture built before the place
// lexicon changed) what this one, rebuilt from the transcripts still on
// hand, cannot know: history before the first of them, and the climate,
// sun and synopsis when none was heard since. Place names are matched
// again with gz.
func (s *State) KeepOlder(old *State, before time.Time, gz *Gazetteer) {
	if old == nil {
		return
	}
	for _, o := range old.History {
		if !o.ObsTime.Before(before) {
			continue
		}
		if p, ok := gz.Match(o.Place, o.State, s.Station.Lat, s.Station.Lon); ok {
			o.Place, o.State, o.Lat, o.Lon = p.Name, p.State, p.Lat, p.Lon
		}
		s.addHistory(o)
	}
	if s.Climate == nil {
		s.Climate = old.Climate
	}
	if s.Sun == nil {
		s.Sun = old.Sun
	}
	if s.Synopsis == nil {
		s.Synopsis = old.Synopsis
	}
	if s.Home == "" {
		s.Home = old.Home
	}
	if len(s.History) > 0 {
		c := s.History[len(s.History)-1]
		s.Current = &c
	}
}
