package songid

import (
	"regexp"
	"strings"
	"time"
	"unicode"
)

// FromRadioText makes a Match from what RDS carries. RT+ tags win: when
// the demodulator decoded an ITEM.TITLE (rtPlusTitle) it is used with
// ITEM.ARTIST (rtPlusArtist, may be empty) as Source "rt+". Otherwise the
// plain RadioText rt is parsed, conservatively, as Source "rt":
//
//	"Artist - Title"  (a hyphen, en dash or em dash with spaces around it)
//	"Title by Artist"
//	either one after "Now playing:", "Now on air:", "On air:", "NP:", "Playing:"
//
// A few stations send "Title - Artist"; that cannot be told apart from
// the text alone, so "Artist - Title", by far the more common, is assumed.
//
// Anything that looks like station chatter is refused: web and email
// addresses, phone numbers, frequencies, calls to action ("call", "text",
// "win", "listen", "download", "follow"), and station words ("radio",
// "FM", "hits", "the best", "weather", "traffic", "news"). That also
// refuses a few real titles ("Video Killed the Radio Star"); a missed
// title costs nothing, a slogan in the played-songs log is wrong. RT+
// tags are explicit, so they are refused only for addresses and numbers
// (in either tag: an address as the artist means an ad).
func FromRadioText(rt string, rtPlusTitle, rtPlusArtist string) (Match, bool) {
	if t := cleanRT(rtPlusTitle); t != "" && !looksLikeContact(t) {
		a := cleanRT(rtPlusArtist)
		// An "artist" that is a web address or a phone number is an ad
		// using the RT+ tags (seen on air: ITEM.ARTIST
		// "www.SeeAmericanHomes.com", ITEM.TITLE "American Homes").
		if looksLikeContact(a) {
			return Match{}, false
		}
		return Match{Title: t, Artist: a, Source: SourceRTPlus, At: time.Now()}, true
	}
	s := cleanRT(rt)
	if s == "" || len([]rune(s)) > 64 {
		return Match{}, false
	}
	s = rtPrefix.ReplaceAllString(s, "")
	if s == "" {
		return Match{}, false
	}
	// The whole text, not just the parts: "Win tickets - call now" has
	// two clean-looking halves.
	if looksLikeChatter(s) {
		return Match{}, false
	}
	var title, artist string
	if parts := dashSep.Split(s, -1); len(parts) == 2 {
		artist, title = parts[0], parts[1]
	} else if parts := bySep.Split(s, -1); len(parts) == 2 && len(dashSep.FindAllString(s, -1)) == 0 {
		title, artist = parts[0], parts[1]
	} else {
		return Match{}, false
	}
	title, artist = trimPart(title), trimPart(artist)
	if !plausiblePart(title) || !plausiblePart(artist) || !hasLetter(title+artist) {
		return Match{}, false
	}
	return Match{Title: title, Artist: artist, Source: SourceRT, At: time.Now()}, true
}

var (
	rtPrefix = regexp.MustCompile(`(?i)^\s*(now\s+playing|now\s+on\s+air|on\s+air|playing\s+now|playing|np)\s*[:\-–—]\s*`)
	dashSep  = regexp.MustCompile(`\s+[-–—]\s+`)
	bySep    = regexp.MustCompile(`(?i)\s+by\s+`)

	urlLike   = regexp.MustCompile(`(?i)(https?:|www\.|\.(com|net|org|fm|us|ca|co\.uk|radio|app|io)\b|@)`)
	phoneLike = regexp.MustCompile(`\d[\d\s().\-]{5,}\d|\b\d{3}[\s.\-]\d{4}\b|\b1?-?8[0-9]{2}[\s.\-]`)
	freqLike  = regexp.MustCompile(`(?i)\b(8[89]|9\d|10[0-7])\.\d\b|\b\d{2,3}\.\d\s*(fm|mhz)\b|\bfm\b`)
	chatter   = regexp.MustCompile(`(?i)\b(call|text|txt|win|winner|tickets?|contest|giveaway|listen|listening|stream|download|app|follow|like us|facebook|instagram|twitter|tiktok|podcast|traffic|weather|forecast|news|sports|request|requests|commercial|hits|the best|variety|station|radio|playing the|your home|number one|today'?s|non-?stop|in the morning|morning show|on demand|visit|website|sponsored|presented by|brought to you)\b`)
)

func cleanRT(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

func trimPart(s string) string {
	return strings.Trim(strings.TrimSpace(s), `"'“”‘’«»*~`)
}

func looksLikeContact(s string) bool {
	return urlLike.MatchString(s) || phoneLike.MatchString(s)
}

func looksLikeChatter(s string) bool {
	return looksLikeContact(s) || freqLike.MatchString(s) || chatter.MatchString(s) || strings.Contains(s, "#1")
}

// plausiblePart wants 1 to 40 characters, at least two of them letters
// or digits ("U2", "1999"), and mostly letters, digits, spaces and light
// punctuation.
func plausiblePart(s string) bool {
	r := []rune(s)
	if len(r) == 0 || len(r) > 40 {
		return false
	}
	alnum, odd := 0, 0
	for _, c := range r {
		switch {
		case unicode.IsLetter(c) || unicode.IsDigit(c):
			alnum++
		case c == ' ' || strings.ContainsRune(`'’&.,!?()-+/:`, c):
		default:
			odd++
		}
	}
	return alnum >= 2 && odd*4 <= len(r)
}

func hasLetter(s string) bool {
	return strings.IndexFunc(s, unicode.IsLetter) >= 0
}
