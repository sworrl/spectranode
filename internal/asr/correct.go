package asr

import (
	"regexp"
	"strings"
)

// Post-correction: things whisper gets wrong in a predictable way on this
// station's traffic. Every fix is listed, so the UI can show what changed
// and the raw transcript is never lost.

// Fix is one change made to a transcript.
type Fix struct {
	From string `json:"from"`
	To   string `json:"to"`
	Why  string `json:"why"`
}

// ------------------------------------------------------------ call signs

var nato = map[string]string{
	"alpha": "A", "alfa": "A", "bravo": "B", "charlie": "C", "delta": "D", "echo": "E", "foxtrot": "F", "fox": "F",
	"golf": "G", "hotel": "H", "india": "I", "juliet": "J", "juliett": "J", "kilo": "K", "lima": "L", "mike": "M",
	"november": "N", "oscar": "O", "papa": "P", "quebec": "Q", "romeo": "R", "sierra": "S", "tango": "T",
	"uniform": "U", "victor": "V", "whiskey": "W", "whisky": "W", "xray": "X", "x-ray": "X", "yankee": "Y", "zulu": "Z",
	"zero": "0", "one": "1", "two": "2", "three": "3", "tree": "3", "four": "4", "fower": "4", "five": "5", "fife": "5",
	"six": "6", "seven": "7", "eight": "8", "nine": "9", "niner": "9",
}

// US amateur (1×2, 2×1, 2×3 ...) and NOAA Weather Radio (KEC55, WXL21,
// KWN35) call-sign shapes.
var (
	hamCall = regexp.MustCompile(`^[AKNW][A-Z]?[0-9][A-Z]{1,3}$`)
	nwrCall = regexp.MustCompile(`^(K[A-Z]{2}|W[A-Z]{2}|WN[A-Z])[0-9]{2,3}$`)
	callTok = regexp.MustCompile(`\b[A-Za-z]{1,3}[ -]?[0-9][ -]?[A-Za-z0-9]{1,3}\b`)
)

// IsCallsign reports a US ham or NWR call-sign shape.
func IsCallsign(s string) bool { return hamCall.MatchString(s) || nwrCall.MatchString(s) }

// Phonetics turns a run of three or more NATO-alphabet or digit words that
// spells a call sign ("kilo delta eight alpha bravo charlie") into the
// call sign (KD8ABC).
func Phonetics(text string) (string, []Fix) {
	w := strings.Fields(text)
	var out []string
	var fixes []Fix
	for i := 0; i < len(w); {
		j := i
		var sb strings.Builder
		for j < len(w) {
			c, ok := nato[strings.ToLower(strings.Trim(w[j], ".,;:!?"))]
			if !ok {
				break
			}
			sb.WriteString(c)
			j++
			if strings.ContainsAny(w[j-1], ".,;:!?") {
				break
			}
		}
		if j-i >= 3 && IsCallsign(sb.String()) {
			from := strings.Join(w[i:j], " ")
			to := sb.String() + trailingPunct(w[j-1])
			out = append(out, to)
			fixes = append(fixes, Fix{From: from, To: sb.String(), Why: "phonetic alphabet"})
			i = j
			continue
		}
		out = append(out, w[i])
		i++
	}
	return strings.Join(out, " "), fixes
}

func trailingPunct(s string) string {
	t := strings.TrimRight(s, ".,;:!?")
	return s[len(t):]
}

// Callsigns replaces call-sign-shaped tokens that are one character off a
// call sign the station knows is on this frequency (the NWR transmitter,
// the repeater's own call) with that call sign. Nothing is invented: with
// no known call within one edit, the token stays.
func Callsigns(text string, known []string) (string, []Fix) {
	if len(known) == 0 {
		return text, nil
	}
	var fixes []Fix
	out := callTok.ReplaceAllStringFunc(text, func(tok string) string {
		c := strings.ToUpper(strings.NewReplacer(" ", "", "-", "").Replace(tok))
		if !IsCallsign(c) && !looseCall(c) {
			return tok
		}
		best, bd := "", 99
		for _, k := range known {
			k = strings.ToUpper(k)
			if d := editDistance(c, k); d < bd {
				best, bd = k, d
			}
		}
		if bd == 0 && c != tok {
			fixes = append(fixes, Fix{From: tok, To: best, Why: "call sign spacing"})
			return best
		}
		if bd == 1 && len(c) >= 4 {
			fixes = append(fixes, Fix{From: tok, To: best, Why: "one character off the known call sign " + best})
			return best
		}
		return tok
	})
	return out, fixes
}

// looseCall: letters then digits then optional letters, 4–6 long.
var looseRe = regexp.MustCompile(`^[A-Z]{1,3}[0-9]{1,3}[A-Z]{0,3}$`)

func looseCall(s string) bool { return len(s) >= 4 && len(s) <= 6 && looseRe.MatchString(s) }

func editDistance(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	prev := make([]int, len(rb)+1)
	cur := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		cur[0] = i
		for j := 1; j <= len(rb); j++ {
			c := 1
			if ra[i-1] == rb[j-1] {
				c = 0
			}
			cur[j] = min(prev[j-1]+c, prev[j]+1, cur[j-1]+1)
		}
		prev, cur = cur, prev
	}
	return prev[len(rb)]
}
