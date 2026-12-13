package wx

import (
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Obs is one observation read on the air: the hourly report for the
// station's home town, or one entry of the regional roundup.
type Obs struct {
	Place         string    `json:"place"`
	State         string    `json:"state,omitempty"`
	Lat           float64   `json:"lat,omitempty"`
	Lon           float64   `json:"lon,omitempty"`
	ObsTime       time.Time `json:"obs_time"`
	Heard         time.Time `json:"heard"`
	Sky           string    `json:"sky,omitempty"`
	TempF         *int      `json:"temp_f,omitempty"`
	DewF          *int      `json:"dewpoint_f,omitempty"`
	RH            *int      `json:"rh_pct,omitempty"`
	WindDir       string    `json:"wind_dir,omitempty"` // N NE ... calm variable
	WindMPH       *int      `json:"wind_mph,omitempty"`
	PressureInHg  *float64  `json:"pressure_inhg,omitempty"`
	PressureTrend string    `json:"pressure_trend,omitempty"`
	Regional      bool      `json:"regional,omitempty"`
	Source        string    `json:"source,omitempty"` // transcript (hit) id
	Text          string    `json:"text,omitempty"`   // the words it came from
}

// Period is one forecast period ("Tonight", "Saturday night").
type Period struct {
	Name    string    `json:"name"`
	Date    string    `json:"date"` // local date the period starts on
	Night   bool      `json:"night"`
	Text    string    `json:"text"`
	Sky     string    `json:"sky,omitempty"`
	TMinF   *int      `json:"temp_f_min,omitempty"`
	TMaxF   *int      `json:"temp_f_max,omitempty"`
	PoP     *int      `json:"pop_pct,omitempty"`
	Wind    string    `json:"wind,omitempty"`
	Heard   time.Time `json:"heard"`
	Source  string    `json:"source,omitempty"`
	Partial bool      `json:"partial,omitempty"` // cut off by the end of the clip
}

// Climate is the daily climate summary.
type Climate struct {
	Date        string    `json:"date,omitempty"`
	HighF       *int      `json:"high_f,omitempty"`
	LowF        *int      `json:"low_f,omitempty"`
	PrecipIn    *float64  `json:"precip_in,omitempty"`
	MonthIn     *float64  `json:"month_precip_in,omitempty"`
	NormalHighF *int      `json:"normal_high_f,omitempty"`
	NormalLowF  *int      `json:"normal_low_f,omitempty"`
	RecordHighF *int      `json:"record_high_f,omitempty"`
	RecordHighY *int      `json:"record_high_year,omitempty"`
	RecordLowF  *int      `json:"record_low_f,omitempty"`
	RecordLowY  *int      `json:"record_low_year,omitempty"`
	Text        string    `json:"text,omitempty"`
	Heard       time.Time `json:"heard"`
	Source      string    `json:"source,omitempty"`
}

// Sun is sunrise and sunset as announced.
type Sun struct {
	Sunrise string    `json:"sunrise"`
	Sunset  string    `json:"sunset"`
	Date    string    `json:"date"`
	Heard   time.Time `json:"heard"`
}

// River is one gauge reading.
type River struct {
	Gauge   string    `json:"gauge"`
	River   string    `json:"river,omitempty"`
	Lat     float64   `json:"lat,omitempty"` // the NWS forecast point, when the lexicon knows the gauge
	Lon     float64   `json:"lon,omitempty"`
	ID      string    `json:"nws_id,omitempty"` // its NWS location id (PSNW2)
	StageFt float64   `json:"stage_ft"`
	Heard   time.Time `json:"heard"`
	Source  string    `json:"source,omitempty"`
}

// Hazard is a watch, warning or advisory read on the air.
type Hazard struct {
	Event  string    `json:"event"`
	Until  string    `json:"until,omitempty"`
	Text   string    `json:"text"`
	Heard  time.Time `json:"heard"`
	Source string    `json:"source,omitempty"`
}

// Text is a free-text product (synopsis, outlook).
type Text struct {
	Text   string    `json:"text"`
	Heard  time.Time `json:"heard"`
	Source string    `json:"source,omitempty"`
}

// Report is everything parsed from one transcript.
type Report struct {
	Heard     time.Time
	Source    string
	Obs       []Obs
	Zone      string
	Periods   []Period
	Synopsis  *Text
	Climate   *Climate
	Sun       *Sun
	Rivers    []River
	Hazards   []Hazard
	NoHazards bool
	Office    string
	Callsign  string
	PowerW    int
	Sentences []Sentence
}

// Sentence is one sentence of a transcript and what it was about.
type Sentence struct {
	Text    string `json:"text"`
	Kind    string `json:"kind"` // obs roundup forecast synopsis climate sun river hazard station other
	Partial bool   `json:"partial,omitempty"`
}

var (
	reObs      = regexp.MustCompile(`(?i)\bAt (noon|midnight|\d{1,2}(?::\d\d)? [ap]m),? (?:at |in )?([A-Z][A-Za-z.']+(?: [A-Z][A-Za-z.']+)?),? (?:(?:it|the sky) was ([a-z][a-z ]*?)|([a-z][a-z ]*?) (?:was|were) (?:reported|falling))[.,]`)
	reTemp     = regexp.MustCompile(`(?i)(?:temperature )?(-?\d{1,3}) degrees`)
	reDew      = regexp.MustCompile(`(?i)dew point (-?\d{1,2})`)
	reRH       = regexp.MustCompile(`(?i)(?:relative )?humidity (\d{1,3}) ?(?:%|percent)`)
	reWindCalm = regexp.MustCompile(`(?i)\bwind calm\b`)
	reWind     = regexp.MustCompile(`(?i)\bwind (north|south|east|west|northeast|northwest|southeast|southwest|variable) at (\d{1,3}) miles an hour`)
	rePress    = regexp.MustCompile(`(?i)pressure (\d\d\.\d\d) inches(?: and (rising|falling|steady))?`)
	reAnchor   = regexp.MustCompile(`(?i)\bAt (noon|midnight|\d{1,2}(?::\d\d)? [ap]m)\b|Conditions around|Winds around [A-Z]|Once again|this synopsis|Climate Summary`)

	skyWords = `light rain and fog|heavy rain and fog|rain and fog|light snow and fog|heavy snow and fog|snow and fog|mixed precipitation and fog|mix precipitation and fog|mixed precipitation|mix precipitation|snow flurries|freezing drizzle|rain and snow|snow and rain|(?:mostly |partly )?(?:sunny|cloudy|clear)|fair|fog|haze|smoke|overcast|mist|light rain|heavy rain|rain|drizzle|showers|light snow|heavy snow|snow|sleet|freezing rain|thunderstorms?|windy`
	reRound  = regexp.MustCompile(`([A-Z][A-Za-z.']+(?:[ -][A-Z][A-Za-z.']+)?)[,-]?\s+((?i:` + skyWords + `))\s+(-?\d{1,3})\b(?:\s+degrees)?`)
	reAgain  = regexp.MustCompile(`([A-Z][A-Za-z.']+),? (-?\d{1,3})(?: degrees)? (?:under ((?i:` + skyWords + `)) skies|with ((?i:` + skyWords + `)))`)
	reState  = regexp.MustCompile(`(?i)\b(?:around|in) (West Virginia|Virginia|Maryland|Pennsylvania|Ohio|Kentucky|North Carolina|Tennessee|New York|Delaware|New Jersey|Indiana|Michigan)\b`)

	reZone      = regexp.MustCompile(`For ([A-Z][^.]{3,80}?),? and surrounding communities`)
	rePeriod    = regexp.MustCompile(`(?i)(?:^|[.,]\s*)(?:and\s+)?(?:now,?\s+taking a look at the extended forecast,?\s+)?(?:extended forecast\s+)?for (this afternoon|this morning|this evening|today|tonight|overnight|rest of today|rest of tonight|(?:monday|tuesday|wednesday|thursday|friday|saturday|sunday)(?: night)?)[,.]\s*`)
	rePeriodEnd = regexp.MustCompile(`(?i)\bAt (?:noon|midnight|\d{1,2}(?::\d\d)? [ap]m)\b|The [A-Z][a-z]+ [A-Z][a-z ]*Climate|Here (?:is|are) the|This is NOAA|Conditions around|Sunrise today`)
	reHiLo      = regexp.MustCompile(`(?i)\b(highs|lows|temperatures?)\s+(?:in the\s+)?(lower|mid|upper)?[ -]?(\d)0s\b`)
	reHiLoW     = regexp.MustCompile(`(?i)\b(highs|lows|temperatures?)\s+(?:in the\s+)?(lower|mid|upper)?[ -]?(teens|twenties|thirties|forties|fifties|sixties|seventies|eighties|nineties)\b`)
	reHiLoN     = regexp.MustCompile(`(?i)\b(highs|lows)\s+(?:around|near)\s+(-?\d{1,3})\b`)
	reHiLoR     = regexp.MustCompile(`(?i)\b(highs|lows)\s+(?:from\s+)?(-?\d{1,3}) to (-?\d{1,3})\b`)
	rePoP       = regexp.MustCompile(`(?i)chance of [a-z ]+? (?:is )?(\d{1,3}) ?(?:percent|%)|(\d{1,3}) ?(?:percent|%) chance`)
	reFWind     = regexp.MustCompile(`(?i)\b(north|south|east|west|northeast|northwest|southeast|southwest) winds?(?: (?:around|at|near) (\d{1,2}|five|ten|fifteen|twenty)| (\d{1,2}|five|ten|fifteen) to (\d{1,2}|ten|fifteen|twenty|twenty five))? miles an hour|\blight and variable winds\b|\bwinds? light and variable\b`)

	reSynopsis = regexp.MustCompile(`(?i)this synopsis[.,]\s*(.+?)(?:\s*For [A-Z][^.]*?surrounding communities|$)`)

	reClimDate = regexp.MustCompile(`(?i)Climate Summary for yesterday,? ([A-Z][a-z]+ \d{1,2})(?:st|nd|rd|th)?,? (\d{4})`)
	reClimHiLo = regexp.MustCompile(`(?i)high temperature was (-?\d{1,3}) degrees and the low (?:was )?(-?\d{1,3})`)
	reClimNone = regexp.MustCompile(`(?i)\bno precipitation fell yesterday`)
	reClimPcp  = regexp.MustCompile(`(?i)(\d+\.\d+) inch(?:es)? of precipitation fell yesterday|precipitation yesterday was (\d+\.\d+)`)
	reClimMon  = regexp.MustCompile(`(?i)monthly total at (\d+\.\d+) inches`)
	reNormal   = regexp.MustCompile(`(?i)normal high temperature for today is (-?\d{1,3}) degrees and the normal low is (-?\d{1,3})`)
	reRecHi    = regexp.MustCompile(`(?i)record high for today is (-?\d{1,3}),? which occurred in (\d{4})`)
	reRecLo    = regexp.MustCompile(`(?i)record low (?:for today )?is (-?\d{1,3}),? which occurred in (\d{4})`)

	reSun = regexp.MustCompile(`(?i)sunrise today is at (\d{1,2}):(\d\d) am and sunset is at (\d{1,2}):(\d\d) pm`)

	reRiverCtx = regexp.MustCompile(`(?i)\b(?:on|for) the ([A-Z][A-Za-z]+(?: [A-Z][A-Za-z]+)?) River`)
	reGauge    = regexp.MustCompile(`(?:the stage at |stage at )?\b([A-Z][A-Za-z']+(?: [A-Z][A-Za-z']+)?) was (\d{1,3}(?:\.\d{1,2})?) feet`)

	reNoHaz  = regexp.MustCompile(`(?i)no hazardous weather is expected`)
	reHazard = regexp.MustCompile(`\b((?:[A-Z][a-z]+ ){1,3}(?:Warning|Watch|Advisory))\b(?:[^.]*?\buntil ([^.]+))?`)

	reOffice = regexp.MustCompile(`(?i)originates from the ([A-Z][A-Za-z .]+?) National Weather Service`)
	reCall   = regexp.MustCompile(`(?i)NOAA weather radio,?\s+([KW])\s?([A-Z]{2})\s?(\d{2,3})\b`)
	rePower  = regexp.MustCompile(`(?i)power output of (\d{2,5}) watts`)
	reSent   = regexp.MustCompile(`(?:[^.?]|\.\d|\d\.\s?\d)+(?:[.?]+|$)`)
)

var dirAbbr = map[string]string{"north": "N", "south": "S", "east": "E", "west": "W", "northeast": "NE", "northwest": "NW",
	"southeast": "SE", "southwest": "SW", "variable": "variable"}

var notPlace = map[string]bool{"Highs": true, "Lows": true, "For": true, "And": true, "Tonight": true, "Today": true,
	"Monday": true, "Tuesday": true, "Wednesday": true, "Thursday": true, "Friday": true, "Saturday": true, "Sunday": true,
	"Then": true, "Becoming": true, "Mostly": true, "Partly": true, "Sunny": true, "Clear": true, "Temperature": true}

func ip(v int) *int             { return &v }
func fp(v float64) *float64     { return &v }
func atoi(s string) int         { n, _ := strconv.Atoi(s); return n }
func atof(s string) float64     { f, _ := strconv.ParseFloat(s, 64); return f }
func lowerTrim(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

// clockTime resolves "3 pm"/"noon"/"midnight" to the latest such time not
// more than 15 minutes after heard.
func clockTime(s string, heard time.Time) time.Time {
	s = lowerTrim(s)
	h, m := 0, 0
	switch s {
	case "noon":
		h = 12
	case "midnight":
		h = 0
	default:
		num, ap, _ := strings.Cut(s, " ")
		hs, ms, _ := strings.Cut(num, ":")
		h, m = atoi(hs)%12, atoi(ms)
		if strings.HasPrefix(ap, "p") {
			h += 12
		}
	}
	t := time.Date(heard.Year(), heard.Month(), heard.Day(), h, m, 0, 0, heard.Location())
	if t.After(heard.Add(15 * time.Minute)) {
		t = t.AddDate(0, 0, -1)
	}
	return t
}

// Parse extracts everything it can from one NWR transcript heard at heard
// (in the station's local time zone).
func Parse(raw string, heard time.Time, source string) Report {
	text := Normalize(raw)
	r := Report{Heard: heard, Source: source}
	kinds := map[[2]int]string{} // byte spans → sentence kind

	// Hourly observation for the home town.
	for _, m := range reObs.FindAllStringSubmatchIndex(text, -1) {
		place := text[m[4]:m[5]]
		if notPlace[place] {
			continue
		}
		sky := ""
		if m[6] >= 0 {
			sky = lowerTrim(text[m[6]:m[7]])
		} else if m[8] >= 0 {
			sky = lowerTrim(text[m[8]:m[9]])
		}
		o := Obs{Place: place, ObsTime: clockTime(text[m[2]:m[3]], heard), Heard: heard, Sky: sky, Source: source}
		// Fields follow until the next anchor.
		rest := text[m[1]:]
		if n := reAnchor.FindStringIndex(rest); n != nil {
			rest = rest[:n[0]]
		}
		if len(rest) > 260 {
			rest = rest[:260]
		}
		if t := reTemp.FindStringSubmatch(rest); t != nil {
			o.TempF = ip(atoi(t[1]))
		}
		if t := reDew.FindStringSubmatch(rest); t != nil {
			o.DewF = ip(atoi(t[1]))
		}
		if t := reRH.FindStringSubmatch(rest); t != nil && atoi(t[1]) <= 100 {
			o.RH = ip(atoi(t[1]))
		}
		if reWindCalm.MatchString(rest) {
			o.WindDir, o.WindMPH = "calm", ip(0)
		} else if t := reWind.FindStringSubmatch(rest); t != nil {
			o.WindDir, o.WindMPH = dirAbbr[strings.ToLower(t[1])], ip(atoi(t[2]))
		}
		if t := rePress.FindStringSubmatch(rest); t != nil {
			if p := atof(t[1]); p > 27 && p < 32 {
				o.PressureInHg = fp(p)
			}
			o.PressureTrend = strings.ToLower(t[2])
		}
		o.Text = strings.TrimSpace(text[m[0]:m[1]] + rest)
		r.Obs = append(r.Obs, o)
		kinds[[2]int{m[0], m[1] + len(rest)}] = "obs"
	}

	// Regional roundup. The roundup follows the hourly report, so its
	// time is that report's (or the top of the hour it was heard in).
	rt := heard.Truncate(time.Hour)
	if len(r.Obs) > 0 {
		rt = r.Obs[0].ObsTime
	}
	states := reState.FindAllStringSubmatchIndex(text, -1)
	stateAt := func(pos int) string {
		st := ""
		for _, s := range states {
			if s[0] < pos {
				st = text[s[2]:s[3]]
			}
		}
		return st
	}
	seen := map[string]bool{}
	addRound := func(place, sky, temp string, span [2]int) {
		if notPlace[place] || seen[place] {
			return
		}
		t := atoi(temp)
		if t < -40 || t > 125 {
			return
		}
		seen[place] = true
		r.Obs = append(r.Obs, Obs{Place: place, State: stateAt(span[0]), ObsTime: rt, Heard: heard, Sky: strings.ToLower(sky),
			TempF: ip(t), Regional: true, Source: source, Text: text[span[0]:span[1]]})
		kinds[span] = "roundup"
	}
	for _, m := range reAgain.FindAllStringSubmatchIndex(text, -1) {
		sky := ""
		if m[6] >= 0 {
			sky = text[m[6]:m[7]]
		} else if m[8] >= 0 {
			sky = text[m[8]:m[9]]
		}
		addRound(text[m[2]:m[3]], sky, text[m[4]:m[5]], [2]int{m[0], m[1]})
	}
	for _, m := range reRound.FindAllStringSubmatchIndex(text, -1) {
		// "Highs in the lower 60s" etc. never match (no sky word); skip
		// matches inside the home-town report ("it was sunny. Temperature").
		addRound(text[m[2]:m[3]], text[m[4]:m[5]], text[m[6]:m[7]], [2]int{m[0], m[1]})
	}
	// The home town also appears in the roundup; keep it as regional only
	// when there was no full report for it in this transcript.
	if len(r.Obs) > 0 && !r.Obs[0].Regional {
		home := r.Obs[0].Place
		out := r.Obs[:0]
		for _, o := range r.Obs {
			if o.Regional && o.Place == home {
				continue
			}
			out = append(out, o)
		}
		r.Obs = out
	}

	// Zone forecast.
	if m := reZone.FindStringSubmatch(text); m != nil {
		r.Zone = strings.TrimSpace(m[1])
	}
	pm := rePeriod.FindAllStringSubmatchIndex(text, -1)
	for i, m := range pm {
		end := len(text)
		if i+1 < len(pm) {
			end = pm[i+1][0]
		}
		body := text[m[1]:end]
		partial := i+1 == len(pm)
		if n := rePeriodEnd.FindStringIndex(body); n != nil {
			body, partial = body[:n[0]], false
		}
		body = strings.TrimSpace(strings.TrimRight(strings.TrimSpace(body), ","))
		if partial && strings.HasSuffix(body, ".") && i+1 < len(pm) {
			partial = false
		}
		if body == "" {
			continue
		}
		name := text[m[2]:m[3]]
		p := periodFor(name, heard)
		p.Text, p.Heard, p.Source, p.Partial = sentenceCase(body), heard, source, partial
		fillPeriod(&p)
		r.Periods = append(r.Periods, p)
		kinds[[2]int{m[0], m[1] + len(body)}] = "forecast"
	}

	if m := reSynopsis.FindStringSubmatchIndex(text); m != nil {
		s := strings.TrimSpace(text[m[2]:m[3]])
		if len(s) > 15 {
			r.Synopsis = &Text{Text: s, Heard: heard, Source: source}
			kinds[[2]int{m[0], m[1]}] = "synopsis"
		}
	}

	r.Climate = parseClimate(text, heard, source, kinds)

	if m := reSun.FindStringSubmatch(text); m != nil {
		r.Sun = &Sun{Sunrise: m[1] + ":" + m[2], Sunset: strconv.Itoa(atoi(m[3])+12) + ":" + m[4], Date: heard.Format("2006-01-02"), Heard: heard}
	}

	river := ""
	ctx := reRiverCtx.FindAllStringSubmatchIndex(text, -1)
	for _, m := range reGauge.FindAllStringSubmatchIndex(text, -1) {
		g := text[m[2]:m[3]]
		if notPlace[g] || strings.EqualFold(g, "Yesterday") {
			continue
		}
		for _, c := range ctx {
			if c[0] < m[0] {
				river = text[c[2]:c[3]]
			}
		}
		r.Rivers = append(r.Rivers, River{Gauge: g, River: river, StageFt: atof(text[m[4]:m[5]]), Heard: heard, Source: source})
		kinds[[2]int{m[0], m[1]}] = "river"
	}

	r.NoHazards = reNoHaz.MatchString(text)
	for _, m := range reHazard.FindAllStringSubmatchIndex(text, -1) {
		h := Hazard{Event: text[m[2]:m[3]], Text: text[m[0]:m[1]], Heard: heard, Source: source}
		if m[4] >= 0 {
			h.Until = strings.TrimSpace(text[m[4]:m[5]])
		}
		r.Hazards = append(r.Hazards, h)
		kinds[[2]int{m[0], m[1]}] = "hazard"
	}

	if m := reOffice.FindStringSubmatch(text); m != nil {
		r.Office = strings.TrimSpace(m[1])
	}
	if m := reCall.FindStringSubmatch(text); m != nil {
		r.Callsign = strings.ToUpper(m[1] + m[2] + m[3])
	}
	if m := rePower.FindStringSubmatch(text); m != nil {
		r.PowerW = atoi(m[1])
	}

	r.Sentences = sentences(text, kinds)
	return r
}

func parseClimate(text string, heard time.Time, source string, kinds map[[2]int]string) *Climate {
	c := &Climate{Heard: heard, Source: source}
	any := false
	mark := func(m []int) {
		any = true
		kinds[[2]int{m[0], m[1]}] = "climate"
	}
	if m := reClimDate.FindStringSubmatchIndex(text); m != nil {
		if t, err := time.Parse("January 2 2006", text[m[2]:m[3]]+" "+text[m[4]:m[5]]); err == nil {
			c.Date = t.Format("2006-01-02")
		}
		mark(m)
	}
	if m := reClimHiLo.FindStringSubmatchIndex(text); m != nil {
		c.HighF, c.LowF = ip(atoi(text[m[2]:m[3]])), ip(atoi(text[m[4]:m[5]]))
		mark(m)
	}
	if m := reClimNone.FindStringIndex(text); m != nil {
		c.PrecipIn = fp(0)
		mark(m)
	} else if m := reClimPcp.FindStringSubmatchIndex(text); m != nil {
		v := text[m[2]:m[3]]
		if m[2] < 0 {
			v = text[m[4]:m[5]]
		}
		c.PrecipIn = fp(atof(v))
		mark(m)
	}
	if m := reClimMon.FindStringSubmatchIndex(text); m != nil {
		c.MonthIn = fp(atof(text[m[2]:m[3]]))
		mark(m)
	}
	if m := reNormal.FindStringSubmatchIndex(text); m != nil {
		c.NormalHighF, c.NormalLowF = ip(atoi(text[m[2]:m[3]])), ip(atoi(text[m[4]:m[5]]))
		mark(m)
	}
	if m := reRecHi.FindStringSubmatchIndex(text); m != nil {
		c.RecordHighF, c.RecordHighY = ip(atoi(text[m[2]:m[3]])), ip(atoi(text[m[4]:m[5]]))
		mark(m)
	}
	if m := reRecLo.FindStringSubmatchIndex(text); m != nil {
		c.RecordLowF, c.RecordLowY = ip(atoi(text[m[2]:m[3]])), ip(atoi(text[m[4]:m[5]]))
		mark(m)
	}
	if !any {
		return nil
	}
	return c
}

var weekdays = map[string]time.Weekday{"sunday": 0, "monday": 1, "tuesday": 2, "wednesday": 3, "thursday": 4, "friday": 5, "saturday": 6}

// periodFor names and dates a forecast period heard at heard.
func periodFor(name string, heard time.Time) Period {
	n := lowerTrim(name)
	p := Period{Name: titleCase(n)}
	day := heard
	switch n {
	case "today", "this morning", "this afternoon", "rest of today":
	case "tonight", "this evening", "rest of tonight":
		p.Night = true
		if heard.Hour() < 6 { // "tonight" read after midnight is the night that began yesterday
			day = heard.AddDate(0, 0, -1)
		}
	case "overnight":
		p.Night = true
		if heard.Hour() < 12 {
			day = heard.AddDate(0, 0, -1)
		}
	default:
		wd, night := n, false
		if strings.HasSuffix(n, " night") {
			wd, night = strings.TrimSuffix(n, " night"), true
		}
		p.Night = night
		ahead := (int(weekdays[wd]) - int(heard.Weekday()) + 7) % 7
		if ahead == 0 && heard.Hour() >= 6 {
			ahead = 7 // a forecast read in the day never names today
		}
		day = heard.AddDate(0, 0, ahead)
	}
	p.Date = day.Format("2006-01-02")
	return p
}

func spokenNum(s string) string {
	if n, ok := map[string]string{"five": "5", "ten": "10", "fifteen": "15", "twenty": "20", "twenty five": "25"}[strings.ToLower(s)]; ok {
		return n
	}
	return s
}

var decade = map[string]int{"teens": 10, "twenties": 20, "thirties": 30, "forties": 40, "fifties": 50, "sixties": 60,
	"seventies": 70, "eighties": 80, "nineties": 90}

func fillPeriod(p *Period) {
	set := func(lo, hi int) { p.TMinF, p.TMaxF = ip(lo), ip(hi) }
	band := func(q string, d int) {
		switch strings.ToLower(q) {
		case "lower":
			set(d, d+3)
		case "mid":
			set(d+3, d+6)
		case "upper":
			set(d+6, d+9)
		default:
			set(d, d+9)
		}
	}
	if m := reHiLoR.FindStringSubmatch(p.Text); m != nil {
		set(atoi(m[2]), atoi(m[3]))
	} else if m := reHiLoN.FindStringSubmatch(p.Text); m != nil {
		v := atoi(m[2])
		set(v-1, v+1)
	} else if m := reHiLo.FindStringSubmatch(p.Text); m != nil {
		band(m[2], atoi(m[3])*10)
	} else if m := reHiLoW.FindStringSubmatch(p.Text); m != nil {
		band(m[2], decade[strings.ToLower(m[3])])
	}
	if m := rePoP.FindStringSubmatch(p.Text); m != nil {
		v := m[1]
		if v == "" {
			v = m[2]
		}
		if n := atoi(v); n <= 100 {
			p.PoP = ip(n)
		}
	}
	if m := reFWind.FindStringSubmatch(p.Text); m != nil {
		switch {
		case m[1] == "":
			p.Wind = "light and variable"
		case m[2] != "":
			p.Wind = dirAbbr[strings.ToLower(m[1])] + " " + spokenNum(m[2]) + " mph"
		case m[3] != "":
			p.Wind = dirAbbr[strings.ToLower(m[1])] + " " + spokenNum(m[3]) + "–" + spokenNum(m[4]) + " mph"
		default:
			p.Wind = dirAbbr[strings.ToLower(m[1])]
		}
	}
	// Sky: the first clause that names one, else the first clause.
	skyRe := regexp.MustCompile(`(?i)\b(` + skyWords + `|mainly clear|patchy frost|frost|fog|partly cloudy in the evening)\b`)
	clauses := strings.FieldsFunc(p.Text, func(r rune) bool { return r == '.' || r == ',' })
	for _, c := range clauses {
		if skyRe.MatchString(c) && !strings.Contains(strings.ToLower(c), "winds") {
			p.Sky = lowerTrim(c)
			break
		}
	}
	if p.Sky == "" && len(clauses) > 0 {
		p.Sky = lowerTrim(clauses[0])
	}
}

func titleCase(s string) string {
	w := strings.Fields(s)
	for i, x := range w {
		w[i] = strings.ToUpper(x[:1]) + x[1:]
	}
	return strings.Join(w, " ")
}

func sentenceCase(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// sentences splits the normalized transcript, labelling each sentence by
// the products it overlaps. The first and last are usually cut off by the
// clip boundaries.
func sentences(text string, kinds map[[2]int]string) []Sentence {
	idx := reSent.FindAllStringIndex(text, -1)
	var out []Sentence
	for i, m := range idx {
		s := strings.TrimSpace(text[m[0]:m[1]])
		if len(s) < 3 {
			continue
		}
		k := "other"
		best := 0
		for span, kind := range kinds {
			if ov := min(m[1], span[1]) - max(m[0], span[0]); ov > best {
				best, k = ov, kind
			}
		}
		if k == "other" && regexp.MustCompile(`(?i)NOAA weather radio|this broadcast|transmitter|current time is|operating on`).MatchString(s) {
			k = "station"
		}
		partial := (i == 0 && m[0] == 0 && !startsSentence(s)) || (i == len(idx)-1 && !strings.HasSuffix(s, "."))
		out = append(out, Sentence{Text: s, Kind: k, Partial: partial})
	}
	return out
}

func startsSentence(s string) bool {
	r := s[0]
	return r >= 'A' && r <= 'Z'
}
