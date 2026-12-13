// Package wx builds a weather picture from nothing but what NOAA Weather
// Radio says on the air: speech-to-text transcripts of the broadcast are
// parsed into current conditions, a regional roundup, the zone forecast,
// the synopsis, climate, sun times, river stages and hazards. No internet
// source is consulted; every value carries the time it was heard and the
// transcript it came from.
//
// NWR's synthesized voice reads a fixed script, so whisper's mistakes are
// consistent ("Sonny 53", "Eyes in the mid-60s", "2.44" for "dew point
// 44") and are corrected before parsing.
package wx

import (
	"regexp"
	"strings"
)

type fix struct {
	re  *regexp.Regexp
	rep string
}

func fx(pat, rep string) fix { return fix{regexp.MustCompile(pat), rep} }

// fixes run in order over the transcript.
var fixes = []fix{
	// sky
	fx(`(?i)\b(sonny|sani|sunni|sunney)\b`, "sunny"),
	fx(`-sunny\b`, " sunny"),
	fx(`(?i)\bpartly sonny\b`, "partly sunny"),
	// highs / lows
	fx(`(?i)\b(eyes|hies|hives|pies|hyes|highs,)\s+(in the|around|near|from)\b`, "Highs $2"),
	fx(`(?i)\blowes\b`, "Lows"),
	// winds
	fx(`(?i)\bwinds? surround\b`, "winds around"),
	fx(`(?i)\bsurround (\d+|five|ten|fifteen)\b`, "around $1"),
	fx(`(?i)\b(wind|win)\s*(comb|column|come|calm|com)\b`, "Wind calm"),
	fx(`(?i)\blight and breath\b`, "light and variable winds"),
	// synopsis, spotter
	fx(`(?i)\b(this )?an?opsis\b`, "this synopsis"),
	fx(`(?i)\b(father|potter|spatter) (information|activation)\b`, "spotter $2"),
	// climate
	fx(`(?i)\bprecipitation (fail|fill|fale)\b`, "precipitation fell"),
	// observation fields: "Temperature 53 degrees, 2.44, relative humidity"
	fx(`(?i)\bdegrees(?: degrees)?,?\s+2\.(\d\d)\b`, "degrees, dew point $1"),
	fx(`(?i)\b(due to the|new point|do point|due point|dewpoint)\b`, "dew point"),
	fx(`(?i)\brelative to with a\b`, "relative humidity"),
	fx(`(?i)\bpressure of\b`, "pressure"),
	fx(`(?i)\binches in (rising|falling|steady)\b`, "inches and $1"),
	fx(`(?i)\bclear (\d+) degrees\b`, "Temperature $1 degrees"),
	// places
	fx(`(?i)\bmorgan town\b`, "Morgantown"),
	fx(`(?i)\b(ed |el )?el kins\b|\bed elkins\b`, "Elkins"),
	fx(`(?i)\bparkers burg\b`, "Parkersburg"),
	fx(`(?i)\bjohn stown\b`, "Johnstown"),
	fx(`(?i)\bclark,? bird\b`, "Clarksburg"),
	// times spoken as words: "at three p.m."
	fx(`(?i)\b(at|until|by) (one|two|three|four|five|six|seven|eight|nine|ten|eleven|twelve)(?: o'clock)? ?(a|p)\.? ?m\b`, "$1 ${2}_ ${3}m"),
	// times "7.38 am", "1.57 a .m."
	fx(`(?i)\b(\d{1,2})\.(\d\d) ?(a|p) ?\.? ?m\b`, "$1:$2 ${3}m"),
	fx(`(?i)\b(\d{1,2}) ?(a|p)\.? ?m\b`, "$1 ${2}m"),
	fx(`\b([ap]m)\.(\s*[a-z,])`, "$1$2"), // "3 pm. at Morgantown": the sentence goes on
	fx(`\b([ap]m)\.(\s*(?:Eastern|Central|Mountain|Pacific|E[DS]T|C[DS]T))`, "$1$2"),
	// possessive town names in the roundup
	fx(`\b([A-Z][a-z]+)'s (sunny|cloudy|clear|mostly|partly)\b`, "$1 $2"),
	// "8. 7 feet"
	fx(`(\d+)\. (\d) feet`, "$1.$2 feet"),
	// stray quoting/exclamations whisper adds
	fx(`["!]+`, ""),
	fx(`\s+([.,])`, "$1"),
	fx(`\s{2,}`, " "),
}

var hourWords = strings.NewReplacer("one_", "1", "two_", "2", "three_", "3", "four_", "4", "five_", "5", "six_", "6",
	"seven_", "7", "eight_", "8", "nine_", "9", "ten_", "10", "eleven_", "11", "twelve_", "12")

// Normalize corrects the systematic transcription errors of NWR speech.
func Normalize(s string) string {
	for _, f := range fixes {
		s = f.re.ReplaceAllString(s, f.rep)
	}
	return strings.TrimSpace(hourWords.Replace(s))
}
