package main

// What a transcript of FM talk says, by plain pattern rules: the legal
// station ID (call sign, usually at the top of the hour), a DJ naming the
// song ("that was X by Y"), sponsors, and whether it is news, weather,
// traffic or an emergency message. Rules, not a model: every rule is a
// pattern here, and a miss just leaves the segment as "talk".

import (
	"regexp"
	"strings"
	"time"
	"unicode"
)

type fmFound struct {
	Callsign string `json:"callsign,omitempty"`
	LegalID  bool   `json:"legal_id,omitempty"` // call sign said within two minutes of the hour
	Title    string `json:"title,omitempty"`
	Artist   string `json:"artist,omitempty"`
	Sponsor  string `json:"sponsor,omitempty"`
	Phone    string `json:"phone,omitempty"`
	Web      string `json:"web,omitempty"`
}

var (
	// W/K call signs, written whole (WVAQ, WVAQ-FM), spelled (W-V-A-Q,
	// W.V.A.Q.) or spaced (W V A Q).
	reCall      = regexp.MustCompile(`\b([KW])[-. ]?([A-Z])[-. ]?([A-Z])(?:[-. ]?([A-Z]))?\.?(?:[- ](FM|HD ?\d|AM))?\b`)
	reSongWas   = regexp.MustCompile(`(?i)\b(?:that was|that's|this is|you(?:'re| are) listening to|here(?:'s| is)|we heard|just heard|playing|up next,?|next up,?|new music from)\s+(?:the new one\s+)?["“]?([^"”,.!?]{2,60}?)["”]?\s+(?:by|from)\s+([^,.!?]{2,50}?)(?:[,.!?]|\s+(?:on|here|right|and|at)\b|$)`)
	reSongWith  = regexp.MustCompile(`(?i)\b(?:that was|here(?:'s| is)|this is)\s+([A-Z][^,.!?]{1,40}?)\s+with\s+["“]?([^"”,.!?]{2,60}?)["”]?(?:[,.!?]|$)`)
	reSponsor   = regexp.MustCompile(`(?i)\b(?:brought to you by|sponsored by|presented by|underwritten by|support (?:for [^,.]{1,60} )?comes from|is made possible by)\s+([^,.!?]{2,60})`)
	rePhone     = regexp.MustCompile(`\b(?:1[-. ])?\(?([2-9]\d\d)\)?[-. ]?(\d{3})[-. ](\d{4})\b|\b1[-. ]?8[0-9]{2}[-. ]?[A-Z0-9]{3}[-. ]?[A-Z0-9]{4}\b`)
	reWeb       = regexp.MustCompile(`(?i)\b([a-z0-9-]+(?:\.[a-z0-9-]+)*\.(?:com|org|net|fm|radio|us|edu|gov))\b`)
	reAdWords   = regexp.MustCompile(`(?i)\b(?:on sale|percent off|% off|promo code|call now|limited time|financing|free estimate|visit (?:us|our)|stop (?:in|by)|apply today|now hiring|order (?:now|today)|terms apply|see store|dealer|dealership|lawyer|attorney|insurance|starting at|no payments|free consultation|restrictions apply|apr|in stock|for complete details)\b|\$\s?\d`)
	reEAS       = regexp.MustCompile(`(?i)\b(?:emergency alert system|this is a (?:test|required (?:weekly|monthly) test)|national weather service (?:has issued|in [a-z ]+ has issued)|civil (?:emergency|danger)|amber alert|shelter in place|evacuat(?:e|ion)|tornado warning|flash flood warning|severe thunderstorm warning|blue alert|nuclear power plant warning)\b`)
	reTraffic   = regexp.MustCompile(`(?i)\b(?:traffic|accident|crash|lane(?:s)? (?:closed|blocked)|backup|backed up|delays?|interstate|i-\d{2,3}|route \d+|exit \d+|construction|tie-?ups?|rush hour|commute)\b`)
	reWeather   = regexp.MustCompile(`(?i)\b(?:forecast|degrees|chance of (?:rain|snow|showers|storms)|high(?:s)? (?:of|near|around|in the)|low(?:s)? (?:of|near|around|in the)|sunny|cloudy|showers|thunderstorms|snow|wind chill|humidity|dew point|weather)\b`)
	reNews      = regexp.MustCompile(`(?i)\b(?:news|reporting|reports?|according to|officials? (?:said|say)|associated press|police|governor|senate|congress|white house|president|county commission|city council|announced|investigation)\b`)
	reStationID = regexp.MustCompile(`(?i)\b(?:you're listening to|this is|you are listening to|listening to)\b`)
)

var callNotCalls = map[string]bool{"WHO": true, "WAS": true, "WAY": true, "WE": true, "KID": true, "KEY": true, "WOW": true, "WHY": true, "WAR": true, "WET": true, "WIN": true, "WON": true}

// extractCall finds US broadcast call signs in text, most likely first.
// Only calls the catalogue knows (known) are trusted when given.
func extractCall(text string, known func(string) bool) string {
	up := strings.ToUpper(text)
	for _, m := range reCall.FindAllStringSubmatch(up, -1) {
		call := m[1] + m[2] + m[3] + m[4]
		if len(call) < 3 || callNotCalls[call] {
			continue
		}
		// Spelled-out calls are written with separators; a bare word must
		// be all capitals in the original to count (so "Wake" is not WAKE).
		raw := m[0]
		if !strings.ContainsAny(raw, "-. ") || len(strings.TrimSpace(raw)) <= 4 {
			if !strings.Contains(text, strings.TrimSpace(raw)) {
				continue
			}
		}
		if known != nil && !known(call) {
			continue
		}
		return call
	}
	return ""
}

// classifyTalk picks the segment's kind and what it found.
func classifyTalk(text string, start time.Time, known func(string) bool) (string, fmFound) {
	var f fmFound
	t := strings.TrimSpace(text)
	f.Callsign = extractCall(t, known)
	if f.Callsign != "" {
		m := start.Minute()
		f.LegalID = m >= 58 || m <= 2
	}
	if m := reSongWas.FindStringSubmatch(t); m != nil {
		f.Title, f.Artist = cleanSongPart(m[1]), cleanSongPart(m[2])
	} else if m := reSongWith.FindStringSubmatch(t); m != nil {
		f.Artist, f.Title = cleanSongPart(m[1]), cleanSongPart(m[2])
	}
	if f.Title != "" && (looksLikeStation(f.Title) || looksLikeStation(f.Artist)) {
		f.Title, f.Artist = "", ""
	}
	if m := reSponsor.FindStringSubmatch(t); m != nil {
		f.Sponsor = strings.TrimSpace(m[1])
	}
	if m := rePhone.FindString(t); m != "" {
		f.Phone = m
	}
	if m := reWeb.FindString(t); m != "" {
		f.Web = strings.ToLower(m)
	}
	ads := len(reAdWords.FindAllString(t, -1))
	switch {
	case reEAS.MatchString(t):
		return "eas", f
	case f.Callsign != "" && (f.LegalID || reStationID.MatchString(t)):
		return "station_id", f
	case f.Title != "" && f.Artist != "":
		return "song_announce", f
	case f.Sponsor != "" || ads >= 2 || (ads >= 1 && (f.Phone != "" || f.Web != "")):
		return "ad", f
	}
	tr, wx, nw := len(reTraffic.FindAllString(t, -1)), len(reWeather.FindAllString(t, -1)), len(reNews.FindAllString(t, -1))
	switch {
	case tr >= 2 && tr >= wx:
		return "traffic", f
	case wx >= 2 && wx >= nw:
		return "weather", f
	case nw >= 2:
		return "news", f
	case f.Callsign != "":
		return "station_id", f
	}
	return "talk", f
}

func cleanSongPart(s string) string {
	s = strings.TrimSpace(strings.Trim(s, `"“”'`))
	s = strings.TrimSuffix(s, " right here")
	if len(s) < 2 {
		return ""
	}
	// Title case only the first letter; whisper's casing is usually right.
	r := []rune(s)
	r[0] = unicode.ToUpper(r[0])
	return string(r)
}

func looksLikeStation(s string) bool {
	l := strings.ToLower(s)
	for _, w := range []string{"radio", "fm", "the station", "your home for", "number one", "hit music", "news talk", "public radio"} {
		if strings.Contains(l, w) {
			return true
		}
	}
	return false
}
