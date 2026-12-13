package hamdb

import (
	"regexp"
	"strings"
)

// US amateur call signs (47 CFR 2.302, 97.3 and the FCC sequential call
// sign system): a prefix of K, N or W with an optional second letter, or
// AA–AL; one digit; a suffix of one to three letters. Portable indicators
// ("/P", "/M", "/4") are allowed after it. 1×1 special-event calls (K1A)
// fit the same pattern.
var callRe = regexp.MustCompile(`(?i)\b((?:[KNW][A-Z]?|A[A-L])[0-9][A-Z]{1,3})(?:/[A-Z0-9]{1,4})?\b`)

// NATO phonetics and spoken digits, for transcripts of someone giving
// their call ("kilo delta eight alpha bravo charlie").
var spoken = map[string]string{
	"alpha": "A", "alfa": "A", "bravo": "B", "charlie": "C", "delta": "D", "echo": "E", "foxtrot": "F",
	"golf": "G", "hotel": "H", "india": "I", "juliet": "J", "juliett": "J", "kilo": "K", "lima": "L",
	"mike": "M", "november": "N", "oscar": "O", "papa": "P", "quebec": "Q", "romeo": "R", "sierra": "S",
	"tango": "T", "uniform": "U", "victor": "V", "whiskey": "W", "whisky": "W", "xray": "X", "x-ray": "X",
	"yankee": "Y", "zulu": "Z",
	"zero": "0", "one": "1", "two": "2", "three": "3", "four": "4", "five": "5", "six": "6",
	"seven": "7", "eight": "8", "nine": "9", "niner": "9",
}

// FindCalls returns the US call signs mentioned in text, upper-case, in
// order of first appearance, without duplicates. Besides calls written as
// one word it reads calls spelled out a character at a time ("K D 8 A B C",
// "K-D-8-A-B-C") or in phonetics, which is how they arrive from speech to
// text. A spelled call must be at least four characters, so stray single
// letters and a digit ("a 2 b") are not taken for one.
func FindCalls(text string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(c string) {
		c = strings.ToUpper(c)
		if !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	for _, m := range callRe.FindAllStringSubmatch(text, -1) {
		add(m[1])
	}
	// Spelled form: runs of single characters or phonetic words.
	toks := strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return r == ' ' || r == '\t' || r == '\n' || r == ',' || r == '.' || r == '-' || r == '!' || r == '?' || r == ';' || r == ':'
	})
	var run []string
	flush := func() {
		if len(run) >= 4 {
			s := strings.Join(run, "")
			// Every run of 4–6 characters inside it that is a whole call.
			for i := 0; i < len(s); i++ {
				for j := min(len(s), i+6); j >= i+4; j-- {
					if m := callRe.FindString(s[i:j]); m == s[i:j] {
						add(m)
						i = j - 1
						break
					}
				}
			}
		}
		run = run[:0]
	}
	for _, t := range toks {
		if v, ok := spoken[t]; ok {
			run = append(run, v)
		} else if len(t) == 1 && (t[0] >= 'a' && t[0] <= 'z' || t[0] >= '0' && t[0] <= '9') {
			run = append(run, strings.ToUpper(t))
		} else {
			flush()
		}
	}
	flush()
	return out
}
