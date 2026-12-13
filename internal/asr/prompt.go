package asr

import "strings"

// Domain prompts. Whisper's prompt is meant to be the text that came
// before the clip, so a prompt written as a plausible previous broadcast
// works better than a bare word list (Wang et al. 2025, arXiv:2502.11572,
// found word lists raise the error on ordinary words). It biases the
// decoder toward the right spellings and the forecast's phrasing.

// NWRPrompt is a previous-broadcast-style prompt for NOAA Weather Radio,
// with the transmitter's call sign and the places it serves.
func NWRPrompt(callsign string, places []string) string {
	var b strings.Builder
	b.WriteString("This is NOAA Weather Radio")
	if callsign != "" {
		b.WriteString(", " + strings.ToUpper(callsign))
	}
	b.WriteString(".")
	if len(places) > 0 {
		b.WriteString(" For " + strings.Join(places, ", ") + " and surrounding communities.")
	}
	b.WriteString(" For today, patchy fog this morning. Mostly sunny. Highs in the mid 60s. Light and variable winds becoming east around five miles an hour." +
		" For tonight, partly cloudy. Lows in the upper 30s. At 7 a.m., it was clear. Temperature 44 degrees, dew point 38, relative humidity 79%. Wind calm. Pressure 30.44 inches and rising.")
	return b.String()
}

// NWRNamesPrompt is a names-only prompt: the place names a transmitter
// reads (its zone's towns, the round-up, the river gauges), most likely
// first, written as a list the broadcast could have just read. Whisper
// keeps the last 224 prompt tokens, so the list is cut at about 150.
func NWRNamesPrompt(names []string) string {
	var b strings.Builder
	words := 0
	for _, n := range names {
		w := len(strings.Fields(n))
		if words+w > 110 {
			break
		}
		if b.Len() > 0 {
			b.WriteString(", ")
		}
		b.WriteString(n)
		words += w
	}
	if b.Len() == 0 {
		return ""
	}
	return b.String() + "."
}
