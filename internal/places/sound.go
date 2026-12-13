package places

import "strings"

// Sound-alike matching. Whisper spells a place it doesn't know the way it
// sounds ("Menonga Hill" for Monongahela, "Clark's Berg" for Clarksburg,
// "Chingwood" for Kingwood), so names are compared twice: as letters, and
// as a rough phoneme string where spelling variants that sound the same
// collapse (ph/f, c/k/s, -burgh/-berg, silent e, any vowel run → one
// vowel). The phoneme distance is weighted: voiced/voiceless pairs and
// vowels cost less than unrelated consonants.

// Sound is the phoneme string of s. Vowels are written 'a'; č is the
// ch/j sound, š sh, θ th.
func Sound(s string) string {
	var out []rune
	for _, w := range strings.Fields(letters(s)) {
		out = append(out, soundWord(w)...)
	}
	// a vowel run across a word boundary is one vowel
	var b []rune
	for _, r := range out {
		if len(b) > 0 && b[len(b)-1] == r && (r == 'a' || !isVowelRune(r)) {
			continue
		}
		b = append(b, r)
	}
	return string(b)
}

// letters keeps a–z and spaces (hyphens and apostrophes join words:
// "Clark's" is "clarks", "Monon-Galia" "monongalia").
func letters(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z':
			b.WriteRune(r)
		case r == '\'' || r == '’' || r == '-' || r == '.':
		default:
			b.WriteRune(' ')
		}
	}
	return b.String()
}

// Key is the letters of s with nothing else: the spelling compared.
func Key(s string) string { return strings.ReplaceAll(letters(s), " ", "") }

func isV(c byte) bool { return c == 'a' || c == 'e' || c == 'i' || c == 'o' || c == 'u' || c == 'y' }

func isVowelRune(r rune) bool { return r == 'a' }

func soundWord(w string) []rune {
	n := len(w)
	at := func(i int) byte {
		if i < 0 || i >= n {
			return 0
		}
		return w[i]
	}
	var out []rune
	emit := func(r rune) {
		if len(out) > 0 && out[len(out)-1] == r {
			return
		}
		out = append(out, r)
	}
	i := 0
	// silent initial letters
	if n > 2 {
		switch w[:2] {
		case "kn", "gn", "pn", "wr", "ps":
			i = 1
		}
	}
	// a silent final e: "Pike", "Lake", "Rowlesburg" keeps its e (not final)
	end := n
	if n > 3 && w[n-1] == 'e' && !isV(w[n-2]) && w[n-2] != 'l' {
		end = n - 1
	}
	for ; i < end; i++ {
		c := w[i]
		nx := at(i + 1)
		switch {
		case isV(c):
			if c == 'y' && (i == 0 || isV(nx)) && i+1 < end {
				emit('y')
				continue
			}
			emit('a')
		case c == 'p' && nx == 'h':
			emit('f')
			i++
		case c == 'g' && nx == 'h':
			if isV(at(i+2)) && i+2 < end {
				emit('g')
			} // else silent: "burgh", "Pittsburgh"
			i++
		case c == 'c' && nx == 'k', c == 'c' && nx == 'q':
			emit('k')
			i++
		case c == 't' && nx == 'c' && at(i+2) == 'h':
			emit('č')
			i += 2
		case c == 's' && nx == 'c' && at(i+2) == 'h':
			emit('s')
			emit('k')
			i += 2
		case c == 'c' && nx == 'h':
			if at(i+2) == 'r' || at(i+2) == 'l' {
				emit('k')
			} else {
				emit('č')
			}
			i++
		case c == 's' && nx == 'h':
			emit('š')
			i++
		case c == 't' && nx == 'h':
			emit('θ')
			i++
		case c == 'w' && nx == 'h':
			emit('w')
			i++
		case c == 'q':
			emit('k')
			if nx == 'u' {
				emit('w')
				i++
			}
		case c == 'd' && nx == 'g' && (at(i+2) == 'e' || at(i+2) == 'i' || at(i+2) == 'y'):
			emit('č')
			i++
		case c == 'c':
			if nx == 'e' || nx == 'i' || nx == 'y' {
				emit('s')
			} else {
				emit('k')
			}
		case c == 'j':
			emit('č')
		case c == 'x':
			if i == 0 {
				emit('s')
			} else {
				emit('k')
				emit('s')
			}
		case c == 'z':
			emit('s')
		case c == 'h':
			// heard only before a vowel and not after a consonant
			if isV(nx) && (i == 0 || isV(at(i-1))) {
				emit('h')
			}
		case c == 'w':
			if isV(nx) {
				emit('w')
			} // "town", "Rowles": part of the vowel
		case c == 'm' && nx == 'b' && i+2 >= end:
			emit('m')
			i++
		default:
			emit(rune(c))
		}
	}
	return out
}

// subCost is the cost of hearing a as b.
func subCost(a, b rune) float64 {
	if a == b {
		return 0
	}
	pair := func(x, y rune) bool { return a == x && b == y || a == y && b == x }
	switch {
	case pair('b', 'p'), pair('d', 't'), pair('g', 'k'), pair('s', 'š'), pair('č', 'š'), pair('č', 'j'),
		pair('f', 'v'), pair('f', 'θ'), pair('θ', 't'), pair('θ', 'd'), pair('v', 'b'), pair('m', 'n'), pair('n', 'g'):
		return 0.5
	case pair('l', 'r'), pair('w', 'v'), pair('č', 't'), pair('č', 'k'), pair('s', 'θ'), pair('č', 's'):
		return 0.7
	}
	return 1
}

func indelCost(r rune) float64 {
	switch r {
	case 'a', 'h', 'w', 'y':
		return 0.5
	}
	return 1
}

// soundDist is the weighted edit distance between two phoneme strings.
func soundDist(a, b string) float64 {
	ra, rb := []rune(a), []rune(b)
	prev := make([]float64, len(rb)+1)
	cur := make([]float64, len(rb)+1)
	for j := 1; j <= len(rb); j++ {
		prev[j] = prev[j-1] + indelCost(rb[j-1])
	}
	for i := 1; i <= len(ra); i++ {
		cur[0] = prev[0] + indelCost(ra[i-1])
		for j := 1; j <= len(rb); j++ {
			cur[j] = min(prev[j-1]+subCost(ra[i-1], rb[j-1]), prev[j]+indelCost(ra[i-1]), cur[j-1]+indelCost(rb[j-1]))
		}
		prev, cur = cur, prev
	}
	return prev[len(rb)]
}

func lev(a, b string) int {
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			c := 1
			if a[i-1] == b[j-1] {
				c = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+c)
		}
		prev, cur = cur, prev
	}
	return prev[len(b)]
}

// weight of a phoneme string: what the distance is divided by
func soundLen(s string) float64 {
	var w float64
	for _, r := range s {
		w += indelCost(r)
	}
	return w
}

// Similarity scores how alike a heard name and a real one are, 0–1:
// mostly by sound, partly by spelling.
func Similarity(heard, name string) float64 {
	return similarity(Key(heard), Sound(heard), Key(name), Sound(name))
}

func similarity(ka, sa, kb, sb string) float64 {
	if ka == "" || kb == "" {
		return 0
	}
	ps := 1 - soundDist(sa, sb)/max(soundLen(sa), soundLen(sb), 1)
	ls := 1 - float64(lev(ka, kb))/float64(max(len(ka), len(kb)))
	return max(0, 0.65*ps+0.35*ls)
}
