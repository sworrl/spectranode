package asr

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// Word error rate, for measuring transcription changes against a known
// script (NOAA Weather Radio reads the NWS zone forecast nearly word for
// word). Both sides are normalized the same way first, so "5 mph" and
// "five miles an hour", or "mid 60s" and "mid-sixties", are the same words.

var ones = []string{"zero", "one", "two", "three", "four", "five", "six", "seven", "eight", "nine", "ten", "eleven", "twelve",
	"thirteen", "fourteen", "fifteen", "sixteen", "seventeen", "eighteen", "nineteen"}
var tens = []string{"", "", "twenty", "thirty", "forty", "fifty", "sixty", "seventy", "eighty", "ninety"}

// NumberWords spells 0–9999 the way a reader says it.
func NumberWords(n int) []string {
	switch {
	case n < 0:
		return append([]string{"minus"}, NumberWords(-n)...)
	case n < 20:
		return []string{ones[n]}
	case n < 100:
		if n%10 == 0 {
			return []string{tens[n/10]}
		}
		return []string{tens[n/10], ones[n%10]}
	case n < 1000:
		w := []string{ones[n/100], "hundred"}
		if n%100 != 0 {
			w = append(w, NumberWords(n%100)...)
		}
		return w
	case n < 10000:
		w := append(NumberWords(n/1000), "thousand")
		if n%1000 != 0 {
			w = append(w, NumberWords(n%1000)...)
		}
		return w
	}
	return strings.Split(strconv.Itoa(n), "")
}

func plural(w string) string {
	if strings.HasSuffix(w, "y") {
		return w[:len(w)-1] + "ies"
	}
	return w + "s"
}

var dotsRe = regexp.MustCompile(`\.{2,}`)

var spoken = strings.NewReplacer("mph", " miles an hour ", "%", " percent ", "&", " and ", "a.m.", " am ", "p.m.", " pm ", "°", " degrees ")

// Normalize lowercases, spells numbers out and strips punctuation.
func Normalize(s string) string { return strings.Join(Words(s), " ") }

// Words is Normalize as a word list.
func Words(s string) []string {
	s = spoken.Replace(strings.ToLower(s))
	s = dotsRe.ReplaceAllString(s, " ")
	s = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsLetter(r), unicode.IsDigit(r), r == '.', r == '\'':
			return r
		}
		return ' '
	}, s)
	var out []string
	for _, t := range strings.Fields(s) {
		t = strings.Trim(t, ".'")
		if t == "" {
			continue
		}
		t = strings.ReplaceAll(t, "'", " ")
		for _, u := range strings.Fields(t) {
			out = append(out, numberToken(u)...)
		}
	}
	return out
}

// numberToken spells "38", "60s", "30.44" and "3rd"; anything else is
// returned as is.
func numberToken(t string) []string {
	if t == "" || !unicode.IsDigit(rune(t[0])) {
		return []string{strings.ReplaceAll(t, ".", "")}
	}
	if n, err := strconv.Atoi(t); err == nil {
		return NumberWords(n)
	}
	if strings.HasSuffix(t, "s") {
		if n, err := strconv.Atoi(t[:len(t)-1]); err == nil {
			w := NumberWords(n)
			w[len(w)-1] = plural(w[len(w)-1])
			return w
		}
	}
	if i := strings.IndexByte(t, '.'); i > 0 {
		a, err1 := strconv.Atoi(t[:i])
		if err1 == nil && i+1 < len(t) {
			w := append(NumberWords(a), "point")
			for _, d := range t[i+1:] {
				if d >= '0' && d <= '9' {
					w = append(w, ones[d-'0'])
				}
			}
			return w
		}
	}
	for _, suf := range []string{"st", "nd", "rd", "th"} {
		if strings.HasSuffix(t, suf) {
			if _, err := strconv.Atoi(t[:len(t)-2]); err == nil {
				return []string{t}
			}
		}
	}
	return []string{t}
}

// LocalAlign finds the best-matching stretch of ref and hyp
// (Smith–Waterman, match +2, mismatch and gaps −1) and returns the ref
// span [rs, re) and the hyp span [hs, he).
func LocalAlign(ref, hyp []string) (rs, re, hs, he, score int) {
	n, m := len(ref), len(hyp)
	if n == 0 || m == 0 {
		return 0, 0, 0, 0, 0
	}
	H := make([][]int32, n+1)
	for i := range H {
		H[i] = make([]int32, m+1)
	}
	var bi, bj int
	var best int32
	for i := 1; i <= n; i++ {
		for j := 1; j <= m; j++ {
			d := H[i-1][j-1] - 1
			if ref[i-1] == hyp[j-1] {
				d = H[i-1][j-1] + 2
			}
			v := max(0, d, H[i-1][j]-1, H[i][j-1]-1)
			H[i][j] = v
			if v > best {
				best, bi, bj = v, i, j
			}
		}
	}
	i, j := bi, bj
	for i > 0 && j > 0 && H[i][j] > 0 {
		switch {
		case ref[i-1] == hyp[j-1] && H[i][j] == H[i-1][j-1]+2, ref[i-1] != hyp[j-1] && H[i][j] == H[i-1][j-1]-1:
			i, j = i-1, j-1
		case H[i][j] == H[i-1][j]-1:
			i--
		default:
			j--
		}
	}
	return i, bi, j, bj, int(best)
}

// Op is one alignment step: Ref or Hyp empty for a deletion or insertion;
// H is the hyp word index (−1 for a deletion).
type Op struct {
	Ref, Hyp string
	H        int
}

// SpanErrors aligns all of ref against the best-matching stretch of hyp
// (free hyp words before and after: the clip can start and stop anywhere
// in the broadcast) and returns the edit count and the non-matching steps.
func SpanErrors(ref, hyp []string) (int, []Op) {
	n, all := Align(ref, hyp)
	var ops []Op
	for _, o := range all {
		if o.Ref != o.Hyp {
			ops = append(ops, o)
		}
	}
	return n, ops
}

// Align is SpanErrors with the matching steps kept too.
func Align(ref, hyp []string) (int, []Op) {
	n, m := len(ref), len(hyp)
	D := make([][]int32, n+1)
	for i := range D {
		D[i] = make([]int32, m+1)
		D[i][0] = int32(i)
	}
	for i := 1; i <= n; i++ {
		for j := 1; j <= m; j++ {
			c := int32(1)
			if ref[i-1] == hyp[j-1] {
				c = 0
			}
			D[i][j] = min(D[i-1][j-1]+c, D[i-1][j]+1, D[i][j-1]+1)
		}
	}
	bj := 0
	for j := 1; j <= m; j++ {
		if D[n][j] < D[n][bj] {
			bj = j
		}
	}
	var ops []Op
	i, j := n, bj
	for i > 0 {
		switch {
		case j > 0 && D[i][j] == D[i-1][j-1] && ref[i-1] == hyp[j-1]:
			ops = append(ops, Op{ref[i-1], hyp[j-1], j - 1})
			i, j = i-1, j-1
		case j > 0 && D[i][j] == D[i-1][j-1]+1:
			ops = append(ops, Op{ref[i-1], hyp[j-1], j - 1})
			i, j = i-1, j-1
		case D[i][j] == D[i-1][j]+1:
			ops = append(ops, Op{Ref: ref[i-1], H: -1})
			i--
		default:
			ops = append(ops, Op{Hyp: hyp[j-1], H: j - 1})
			j--
		}
	}
	for a, b := 0, len(ops)-1; a < b; a, b = a+1, b-1 {
		ops[a], ops[b] = ops[b], ops[a]
	}
	return int(D[n][bj]), ops
}
