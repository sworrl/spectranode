package hamdb

import (
	"math"
	"sort"
	"strings"
	"unicode"
)

// Call-sign recognition in speech-to-text output.
//
// Hams give their call in plain letters and digits ("KD8 FDD", "kd eight
// fdd") or in ITU phonetics ("kilo delta eight foxtrot delta delta"), and
// on a weak repeater whisper hears half of it: "kilowatt delta 8 fox trot
// the delta". The recogniser has three steps:
//
//  1. Normalise: every word that can stand for one character becomes a
//     symbol (a letter or a digit) with a note of how it got there and how
//     much to trust it: a NATO word or a single character is solid, a
//     letter's name ("dee", "kay") a little less, a known mishearing
//     ("kilowatt", "gulf") less again, an English homophone ("to", "for",
//     "you") least. Runs of symbols are the places a call might be.
//
//  2. Rank: each run is aligned against every licensee in a list (the
//     active licences near the station and the repeater) with an edit
//     distance whose substitution costs know which letters sound alike
//     when said as letters (the "ee" set B C D E G P T V Z, M/N, F/S/X,
//     A/J/K, I/Y, Q/U/W, O/0) and that NATO words are hard to confuse.
//     The heard run may run past the call on either side for free.
//
//  3. Score: a small Bayesian model. The prior is the repeater's own call
//     (strong) and the licensees by distance (closer is likelier); the
//     likelihood is exp(−λ·cost), with λ lower when whisper was unsure of
//     the words, so a noisy transcript leans on the prior. Hypotheses that
//     nothing in the list explains — some other call, or not a call at
//     all — keep their share, so a near miss to a far-off licensee never
//     scores well.
//
// Nothing is invented: a well-formed call heard exactly that is not in the
// list is still reported, flagged Listed=false, and its confidence is
// what the model gives it against the listed near misses.

// Token is one transcript word with whisper's probability for it (P < 0:
// unknown) and its start time in the clip (At < 0: unknown).
type Token struct {
	Text string
	P    float64
	At   float64
}

// Tokens splits plain text into words with no probabilities.
func Tokens(text string) []Token {
	var out []Token
	for _, w := range strings.Fields(text) {
		out = append(out, Token{Text: w, P: -1, At: -1})
	}
	return out
}

// TokensFromPieces joins decoder pieces (whisper tokens or words, a piece
// starting with a space begins a new word) into words. A word's
// probability is the lowest of its pieces' and its time the first's.
func TokensFromPieces(pieces []string, p, at []float64) []Token {
	var out []Token
	cur := Token{P: -1, At: -1}
	flush := func() {
		if strings.TrimSpace(cur.Text) != "" {
			cur.Text = strings.TrimSpace(cur.Text)
			out = append(out, cur)
		}
		cur = Token{P: -1, At: -1}
	}
	for i, s := range pieces {
		if t := strings.TrimSpace(s); t == "" || strings.HasPrefix(t, "[") && strings.HasSuffix(t, "]") || strings.HasPrefix(t, "<|") { // [_BEG_], [_TT_123], <|endoftext|>
			if s != "" && (s[0] == ' ' || s[0] == '\n') {
				flush()
			}
			continue
		}
		if s[0] == ' ' || s[0] == '\n' || s[0] == '\t' {
			flush()
		}
		// a piece with spaces inside (word-level output) is several words
		parts := strings.Fields(s)
		for k, part := range parts {
			if k > 0 {
				flush()
			}
			if cur.Text == "" && i < len(at) {
				cur.At = at[i]
			}
			cur.Text += part
			if i < len(p) && (cur.P < 0 || p[i] < cur.P) {
				cur.P = p[i]
			}
		}
	}
	flush()
	return out
}

// symbol sources, most to least trusted
const (
	srcChar = iota // a single character, or one character of a call-like token
	srcNATO        // the ITU / NATO word for it
	srcName        // the letter's name: "dee", "kay", "double-u"
	srcMis         // a mishearing of the NATO word: "kilowatt", "gulf"
	srcHomo        // an English homophone: "to", "for", "you", "see"
)

var srcWeight = [...]float64{srcChar: 1, srcNATO: 1, srcName: 0.85, srcMis: 0.7, srcHomo: 0.45}

type symDef struct {
	c, alt byte
	src    int
}

// words that stand for one character
var symWords = func() map[string]symDef {
	m := map[string]symDef{}
	set := func(src int, c byte, words ...string) {
		for _, w := range words {
			m[w] = symDef{c: c, src: src}
		}
	}
	set(srcNATO, 'A', "alpha", "alfa")
	set(srcNATO, 'B', "bravo")
	set(srcNATO, 'C', "charlie")
	set(srcNATO, 'D', "delta")
	set(srcNATO, 'E', "echo")
	set(srcNATO, 'F', "foxtrot")
	set(srcNATO, 'G', "golf")
	set(srcNATO, 'H', "hotel")
	set(srcNATO, 'I', "india")
	set(srcNATO, 'J', "juliet", "juliett")
	set(srcNATO, 'K', "kilo")
	set(srcNATO, 'L', "lima")
	set(srcNATO, 'M', "mike")
	set(srcNATO, 'N', "november")
	set(srcNATO, 'O', "oscar")
	set(srcNATO, 'P', "papa")
	set(srcNATO, 'Q', "quebec")
	set(srcNATO, 'R', "romeo")
	set(srcNATO, 'S', "sierra")
	set(srcNATO, 'T', "tango")
	set(srcNATO, 'U', "uniform")
	set(srcNATO, 'V', "victor")
	set(srcNATO, 'W', "whiskey", "whisky")
	set(srcNATO, 'X', "xray")
	set(srcNATO, 'Y', "yankee")
	set(srcNATO, 'Z', "zulu")
	set(srcNATO, '0', "zero")
	set(srcNATO, '1', "one")
	set(srcNATO, '2', "two")
	set(srcNATO, '3', "three")
	set(srcNATO, '4', "four")
	set(srcNATO, '5', "five")
	set(srcNATO, '6', "six")
	set(srcNATO, '7', "seven")
	set(srcNATO, '8', "eight")
	set(srcNATO, '9', "nine", "niner")

	// what whisper writes for the NATO words on a noisy channel
	set(srcMis, 'A', "alphas", "elfa", "alfa's")
	set(srcMis, 'B', "brava", "bravos")
	set(srcMis, 'C', "charley", "charly", "charlie's", "charlies")
	set(srcMis, 'D', "deltas", "delta's", "delt", "dealta")
	set(srcMis, 'E', "eko", "ekko", "echos", "echoes")
	set(srcMis, 'F', "fox", "foxtrots")
	set(srcMis, 'G', "gulf", "golfs")
	set(srcMis, 'H', "hotels")
	set(srcMis, 'I', "indie", "indya")
	set(srcMis, 'J', "julia", "juliette", "juliet's")
	set(srcMis, 'K', "kilowatt", "kilowatts", "killo", "keelo", "kylo", "kielo", "kilos", "kilo's", "keylo", "chilo")
	set(srcMis, 'L', "leema", "lema", "limo")
	set(srcMis, 'M', "mic", "mikey", "mikes", "mike's")
	set(srcMis, 'N', "novembers")
	set(srcMis, 'O', "oskar")
	set(srcMis, 'P', "poppa", "pappa", "papas")
	set(srcMis, 'Q', "kebec", "kebeck", "québec")
	set(srcMis, 'R', "romero", "romeos")
	set(srcMis, 'S', "siera", "sierras", "cierra")
	set(srcMis, 'T', "tangos", "tangle")
	set(srcMis, 'U', "uniforms")
	set(srcMis, 'V', "viktor", "victors")
	set(srcMis, 'W', "whiskeys", "whiskies")
	set(srcMis, 'X', "xrays")
	set(srcMis, 'Y', "yankees", "yanky")
	set(srcMis, 'Z', "zoolu", "zulus")
	set(srcMis, '3', "tree")
	set(srcMis, '4', "fower")
	set(srcMis, '5', "fife")
	set(srcMis, '9', "nein", "niners")

	// letters said by name
	set(srcName, 'A', "ay", "eh")
	set(srcName, 'B', "bee")
	set(srcName, 'C', "cee")
	set(srcName, 'D', "dee")
	set(srcName, 'F', "eff", "ef")
	set(srcName, 'G', "gee")
	set(srcName, 'H', "aitch", "haitch")
	set(srcName, 'I', "eye")
	set(srcName, 'J', "jay")
	set(srcName, 'K', "kay")
	set(srcName, 'L', "el", "ell")
	set(srcName, 'M', "em")
	set(srcName, 'N', "en")
	set(srcName, 'P', "pee")
	set(srcName, 'Q', "cue")
	set(srcName, 'R', "ar")
	set(srcName, 'S', "ess")
	set(srcName, 'T', "tee")
	set(srcName, 'V', "vee")
	set(srcName, 'W', "doubleu", "doubleyou", "dubya", "dub")
	set(srcName, 'X', "ex")
	set(srcName, 'Y', "wye")
	set(srcName, 'Z', "zee", "zed")

	// English words that sound like a letter or a digit
	set(srcHomo, 'B', "be")
	set(srcHomo, 'C', "see", "sea")
	set(srcHomo, 'I', "aye")
	set(srcHomo, 'J', "jay's")
	set(srcHomo, 'P', "pea")
	set(srcHomo, 'Q', "queue")
	set(srcHomo, 'R', "are")
	set(srcHomo, 'T', "tea")
	set(srcHomo, 'U', "you")
	set(srcHomo, 'Y', "why")
	set(srcHomo, '1', "won")
	set(srcHomo, '2', "to", "too")
	set(srcHomo, '4', "for", "fore")
	set(srcHomo, '8', "ate")
	m["oh"] = symDef{c: '0', alt: 'O', src: srcName}
	return m
}()

// two-word forms ("fox trot", "x ray", "double u")
var symPairs = map[[2]string]symDef{
	{"fox", "trot"}:   {c: 'F', src: srcNATO},
	{"x", "ray"}:      {c: 'X', src: srcNATO},
	{"ex", "ray"}:     {c: 'X', src: srcNATO},
	{"double", "u"}:   {c: 'W', src: srcName},
	{"double", "you"}: {c: 'W', src: srcName},
	{"kilo", "watt"}:  {c: 'K', src: srcMis},
	{"you", "nephew"}: {c: 'U', src: srcMis}, // "uniform" heard badly
	{"see", "era"}:    {c: 'S', src: srcMis},
	{"yankee's", "s"}: {c: 'Y', src: srcMis},
	{"no", "vember"}:  {c: 'N', src: srcMis},
	{"oh", "scar"}:    {c: 'O', src: srcMis},
	{"ro", "meo"}:     {c: 'R', src: srcMis},
	{"vic", "tor"}:    {c: 'V', src: srcMis},
	{"jules", "yet"}:  {c: 'J', src: srcMis},
	{"tan", "go"}:     {c: 'T', src: srcMis},
}

// words that may sit inside a spelled call without breaking it
var fillers = map[string]bool{"uh": true, "um": true, "ah": true, "er": true, "erm": true, "mm": true}

type sym struct {
	c, alt byte
	src    int
	w      float64 // source weight × word probability
	tok    int     // token index
}

func normWord(w string) string {
	w = strings.ToLower(w)
	w = strings.TrimFunc(w, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '\'' })
	w = strings.TrimSuffix(strings.TrimPrefix(w, "'"), "'")
	return strings.ReplaceAll(w, "-", "")
}

func isVowel(c byte) bool { return strings.IndexByte("aeiouy", c) >= 0 }

// letterRun: a short token that is evidently spelled letters, not a word:
// written in capitals ("FDD", "KD"), or a lower-case run of consonants
// ("fdd", "kd").
func letterRun(orig, w string) bool {
	if len(w) < 2 || len(w) > 4 {
		return false
	}
	for i := 0; i < len(w); i++ {
		if w[i] < 'a' || w[i] > 'z' {
			return false
		}
	}
	up := true
	for _, r := range orig {
		if unicode.IsLetter(r) && !unicode.IsUpper(r) {
			up = false
		}
	}
	if up && !commonCaps[w] {
		return true
	}
	for i := 0; i < len(w); i++ {
		if isVowel(w[i]) {
			return false
		}
	}
	return !consonantWords[w]
}

var commonCaps = map[string]bool{"ok": true, "i": true, "am": true, "pm": true, "fm": true, "am's": true, "usa": true, "ups": true}
var consonantWords = map[string]bool{"hmm": true, "mm": true, "mr": true, "mrs": true, "dr": true, "st": true, "nd": true, "rd": true, "th": true, "ft": true, "pm": true, "tv": true, "pls": true, "thx": true, "shh": true, "pfft": true, "brr": true, "grr": true, "hm": true, "mhm": true, "nth": true}

// callToken: a single token with letters and exactly one or two digit
// groups, like a call written whole or in part ("kd8fdd", "KD8", "8fdd").
func callToken(w string) bool {
	if len(w) < 2 || len(w) > 7 {
		return false
	}
	digits, letters := 0, 0
	for i := 0; i < len(w); i++ {
		switch {
		case w[i] >= '0' && w[i] <= '9':
			digits++
		case w[i] >= 'a' && w[i] <= 'z':
			letters++
		default:
			return false
		}
	}
	return digits >= 1 && digits <= 2 && letters >= 1
}

// symbolise turns tokens into runs of symbols.
func symbolise(toks []Token) [][]sym {
	var runs [][]sym
	var cur []sym
	gap := 0 // fillers since the last symbol
	flush := func() {
		if len(cur) >= 3 {
			runs = append(runs, cur)
		}
		cur, gap = nil, 0
	}
	pw := func(i int) float64 {
		if toks[i].P < 0 {
			return 0.75 // no word probabilities: assume a middling decode
		}
		return math.Max(0.05, math.Min(1, toks[i].P))
	}
	add := func(d symDef, i int, wt float64) {
		cur = append(cur, sym{c: d.c, alt: d.alt, src: d.src, w: srcWeight[d.src] * wt, tok: i})
		gap = 0
	}
	norm := make([]string, len(toks))
	for i, t := range toks {
		norm[i] = normWord(t.Text)
	}
	for i := 0; i < len(toks); i++ {
		w := norm[i]
		// hyphenated or dotted spellings: "K-D-8", "K.D.8", "Kilo-Delta-8"
		if parts := strings.FieldsFunc(strings.ToLower(toks[i].Text), func(r rune) bool { return r == '-' || r == '.' || r == '/' }); len(parts) > 1 {
			ok := true
			var ds []symDef
			for _, p := range parts {
				p = normWord(p)
				if d, hit := symWords[p]; hit && d.src <= srcMis {
					ds = append(ds, d)
				} else if len(p) == 1 && (p[0] >= 'a' && p[0] <= 'z' || p[0] >= '0' && p[0] <= '9') {
					ds = append(ds, symDef{c: upper(p[0]), src: srcChar})
				} else if p == "x" || p == "ray" {
					continue
				} else {
					ok = false
					break
				}
			}
			if ok && len(ds) > 1 {
				for _, d := range ds {
					add(d, i, pw(i))
				}
				continue
			}
		}
		if i+1 < len(toks) {
			if d, ok := symPairs[[2]string{w, norm[i+1]}]; ok && d.c != 0 {
				add(d, i, math.Min(pw(i), pw(i+1)))
				i++
				continue
			}
		}
		if d, ok := symWords[w]; ok {
			// homophones only count inside a run already going, or right
			// before a solid symbol
			if d.src == srcHomo && len(cur) == 0 && !(i+1 < len(toks) && solid(norm[i+1], toks[i+1].Text)) {
				flush()
				continue
			}
			add(d, i, pw(i))
			continue
		}
		switch {
		case len(w) == 1 && (w[0] >= 'a' && w[0] <= 'z' || w[0] >= '0' && w[0] <= '9'):
			// "a" and "i" are words as often as letters: only inside a run
			if (w == "a" || w == "i") && len(cur) == 0 && !(i+1 < len(toks) && solid(norm[i+1], toks[i+1].Text)) {
				flush()
				continue
			}
			add(symDef{c: upper(w[0]), src: srcChar}, i, pw(i))
		case callToken(w):
			for k := 0; k < len(w); k++ {
				add(symDef{c: upper(w[k]), src: srcChar}, i, pw(i))
			}
		case letterRun(toks[i].Text, w):
			for k := 0; k < len(w); k++ {
				add(symDef{c: upper(w[k]), src: srcChar}, i, 0.9*pw(i))
			}
		case fillers[w] && len(cur) > 0 && gap == 0:
			gap++
		default:
			flush()
		}
	}
	flush()
	return runs
}

// solid: the word is a symbol on its own merits (not a homophone).
func solid(w, orig string) bool {
	if d, ok := symWords[w]; ok {
		return d.src != srcHomo
	}
	return len(w) == 1 && w != "a" && w != "i" || callToken(w) || letterRun(orig, w)
}

func upper(c byte) byte {
	if c >= 'a' && c <= 'z' {
		return c - 'a' + 'A'
	}
	return c
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

// ------------------------------------------------------------ the ranker

// sound-alike groups for letters said by name
var soundGroup = func() [256]uint8 {
	var g [256]uint8
	for i, s := range []string{"BCDEGPTVZ3", "MN", "FSX", "AJK8", "IY5", "QUW", "O0", "LR"} {
		for k := 0; k < len(s); k++ {
			g[s[k]] |= 1 << i
		}
	}
	return g
}()

// subCost: the cost of hearing h when c was said.
func subCost(h sym, c byte) float64 {
	if h.c == c {
		return 0
	}
	if h.alt != 0 && h.alt == c {
		return 0.1
	}
	hd, cd := isDigit(h.c), isDigit(c)
	shared := soundGroup[h.c]&soundGroup[c] != 0
	switch h.src {
	case srcNATO:
		// the phonetic alphabet is built not to be confused; digits said as
		// words mix up a little more ("five"/"nine")
		if hd && cd && (h.c == '5' && c == '9' || h.c == '9' && c == '5') {
			return 0.6
		}
		return 1.5
	case srcMis:
		return 0.85
	}
	// letters, digits, letter names, homophones
	if shared {
		if hd != cd {
			return 0.6
		}
		return 0.35
	}
	if hd != cd {
		return 1.2 // a digit for a letter is an unlikely mishearing
	}
	return 1
}

// insertion of a heard symbol inside the call (cost of an extra symbol)
func insCost(h sym) float64 {
	if h.src == srcHomo {
		return 0.5
	}
	return 1
}

// deletion of a call character not heard; digits matter most
func delCost(c byte, edge bool) float64 {
	d := 1.0
	if isDigit(c) {
		d = 1.5
	}
	if edge {
		d *= 0.7 // the first or last character, clipped by the squelch or a fade
	}
	return d
}

const cutCost = 0.8

// align: semi-global alignment of call against heard symbols run[lo:].
// Heard symbols before and after the call are free. It returns the cost
// and the heard span [i0, i1) the call lined up with.
func align(run []sym, call string) (cost float64, i0, i1 int) {
	n, m := len(run), len(call)
	// D[i][j]: cost of call[:j] against a heard stretch ending at i
	D := make([][]float64, n+1)
	S := make([][]int, n+1) // start of the heard stretch
	// Heard symbols left over before or after the call are free when they
	// could be a call of their own (a digit and three symbols: "KC8ABC
	// N8XYZ"); otherwise they are probably part of this one and cost
	// something ("kilo delta eight foxtrot tango delta" is not KD8F).
	// Cutting a written word ("KC8ABC" read as KC8A) costs more.
	cut := func(i int, after bool) float64 {
		lo, hi := 0, i
		if after {
			lo, hi = i, n
		}
		var c float64
		if hi-lo < 3 || !hasDigitSym(run[lo:hi]) {
			for _, x := range run[lo:hi] {
				if x.src == srcHomo {
					c += 0.25
				} else {
					c += 0.6
				}
			}
		}
		k := 0
		if after {
			for j := i; j < n && i > 0 && run[j].tok == run[i-1].tok; j++ {
				k++
			}
		} else {
			for j := i - 1; j >= 0 && i < n && run[j].tok == run[i].tok; j-- {
				k++
			}
		}
		return c + cutCost*float64(k)
	}
	for i := range D {
		D[i] = make([]float64, m+1)
		S[i] = make([]int, m+1)
		S[i][0] = i
		D[i][0] = cut(i, false)
	}
	for j := 1; j <= m; j++ {
		D[0][j] = D[0][j-1] + delCost(call[j-1], j == 1 || j == m)
	}
	for i := 1; i <= n; i++ {
		for j := 1; j <= m; j++ {
			best := D[i-1][j-1] + subCost(run[i-1], call[j-1])
			st := S[i-1][j-1]
			if j > 1 && j < m { // an extra heard symbol inside the call
				if v := D[i-1][j] + insCost(run[i-1]); v < best {
					best, st = v, S[i-1][j]
				}
			}
			if v := D[i][j-1] + delCost(call[j-1], j == 1 || j == m); v < best {
				best, st = v, S[i][j-1]
			}
			D[i][j], S[i][j] = best, st
		}
	}
	cost, i1 = math.Inf(1), 0
	for i := 0; i <= n; i++ {
		if v := D[i][m] + cut(i, true); v < cost {
			cost, i1 = v, i
		}
	}
	return cost, S[i1][m], i1
}

// Licensee is one call the ranker may pick.
type Licensee struct {
	Call     string
	DistKm   float64 // from the station or the repeater, whichever is nearer
	Repeater bool    // the repeater's own call: it identifies itself, and its trustee talks on it
}

// CallMatch is one call recognised in a transcript.
type CallMatch struct {
	Call       string
	Confidence float64 // 0–1
	How        string  // exact: written as a call; phonetic: spelled in NATO words; fuzzy: a near miss to a listed call
	Heard      string  // the transcript words it came from
	Listed     bool    // in the licensee list given
	Licensed   bool    // listed, or Lookup found an active licence
	DistKm     float64 // the list's distance (listed only)
	Role       string  // own: "this is …"; called: "… this is"; repeater: the machine's own call; "" not clear
	At         float64 // seconds into the clip, when the words had times; −1 otherwise
	Cost       float64 // alignment cost of the heard words to the call
}

// Recogniser holds the licensee list and its prior.
type Recogniser struct {
	list  []Licensee
	prior []float64
	index map[string]int
	// Lookup, optional, says whether a call heard exactly but not in the
	// list holds an active licence anywhere (the ULS by call). It should
	// be quick and cached; nil treats every such call as unknown.
	Lookup func(call string) (found bool, distKm float64)
}

// Priors. The repeater's own call is a big share of what is said on it
// (the machine's ID, its trustee); the rest of the listed share is spread
// over the licensees by distance; the unlisted share covers everyone else.
const (
	priorRepeater  = 0.08
	priorListed    = 0.6
	priorElsewhere = 2e-7 // one specific active call outside the list (≈0.15 over 750k US licences)
	priorUnknown   = 2e-8 // one specific well-formed string with no active licence
	otherMass      = 1e-4 // "some call nobody listed", per unit of exp(−λ·c)
	distScaleKm    = 30.0
)

// NewRecogniser builds a recogniser over list (duplicates merged, the
// repeater flag and the nearest distance kept).
func NewRecogniser(list []Licensee) *Recogniser {
	r := &Recogniser{index: map[string]int{}}
	for _, l := range list {
		l.Call = NormalizeCall(l.Call)
		if !wellFormed(l.Call) {
			continue
		}
		if i, ok := r.index[l.Call]; ok {
			r.list[i].Repeater = r.list[i].Repeater || l.Repeater
			r.list[i].DistKm = math.Min(r.list[i].DistKm, l.DistKm)
			continue
		}
		r.index[l.Call] = len(r.list)
		r.list = append(r.list, l)
	}
	r.prior = make([]float64, len(r.list))
	var sum float64
	nRep := 0
	for i, l := range r.list {
		if l.Repeater {
			nRep++
			continue
		}
		r.prior[i] = math.Exp(-math.Max(0, l.DistKm) / distScaleKm)
		sum += r.prior[i]
	}
	for i, l := range r.list {
		if l.Repeater {
			r.prior[i] = priorRepeater / float64(nRep)
		} else if sum > 0 {
			r.prior[i] = priorListed * r.prior[i] / sum
		}
	}
	return r
}

// Len is the number of licensees.
func (r *Recogniser) Len() int { return len(r.list) }

func wellFormed(c string) bool {
	m := callRe.FindStringSubmatch(c)
	return m != nil && m[1] == c
}

// completion: the least cost to make the heard stretch a well-formed call
// by dropping or adding characters, as a measure of how many calls
// nobody listed could also explain it.
func completion(s string) float64 {
	if wellFormed(s) {
		return 1 // its neighbours one edit away
	}
	best := 3.0
	for i := 0; i < len(s); i++ {
		for j := i + 3; j <= len(s); j++ {
			if wellFormed(s[i:j]) {
				best = math.Min(best, 0.5*float64(len(s)-(j-i)))
			}
		}
	}
	// short of a prefix or a suffix letter
	for _, p := range []string{"K", "W", "N", "KD", "KC", "KE"} {
		if wellFormed(p + s) {
			best = math.Min(best, 0.7*float64(len(p)))
		}
	}
	for _, x := range []string{"A", "AA"} {
		if wellFormed(s + x) {
			best = math.Min(best, 0.7*float64(len(x)))
		}
	}
	return math.Max(0.5, best)
}

func runString(run []sym) string {
	b := make([]byte, len(run))
	for i, s := range run {
		b[i] = s.c
	}
	return string(b)
}

func reliability(run []sym, i0, i1 int) float64 {
	if i1 <= i0 {
		return 0.5
	}
	var s float64
	for _, x := range run[i0:i1] {
		s += x.w
	}
	return s / float64(i1-i0)
}

func lambda(rel float64) float64 { return 2 + 7*rel }

func hasDigitSym(r []sym) bool {
	for _, x := range r {
		if isDigit(x.c) {
			return true
		}
	}
	return false
}

type cand struct {
	li       int // licensee index, −1 for an unlisted exact call
	call     string
	cost     float64
	i0, i1   int
	w        float64
	licensed bool
	dist     float64
}

// Recognise finds the calls in a transcript, best first; one call is
// reported once, at its best.
func (r *Recogniser) Recognise(toks []Token) []CallMatch {
	runs := symbolise(toks)
	best := map[string]CallMatch{}
	for _, run := range runs {
		for _, m := range r.rankRun(run, toks) {
			if old, ok := best[m.Call]; !ok || m.Confidence > old.Confidence {
				best[m.Call] = m
			}
		}
	}
	out := make([]CallMatch, 0, len(best))
	for _, m := range best {
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Confidence != out[j].Confidence {
			return out[i].Confidence > out[j].Confidence
		}
		return out[i].Call < out[j].Call
	})
	return out
}

// minReport: listed matches below this are not worth showing
const minReport = 0.2

func (r *Recogniser) rankRun(run []sym, toks []Token) []CallMatch {
	s := runString(run)
	hasDigit := strings.IndexAny(s, "0123456789") >= 0
	if !hasDigit {
		return nil // a call always has its region digit; without one it's just letters
	}
	var out []CallMatch
	// A run can hold more than one call ("KD8ABC this is" is broken by
	// words, but "KD8ABC KD8XYZ" is not): pick a call, then look again in
	// what is left on either side.
	var rec func(lo, hi int)
	rec = func(lo, hi int) {
		if hi-lo < 3 || strings.IndexAny(s[lo:hi], "0123456789") < 0 {
			return
		}
		ms := r.bestIn(run[lo:hi], toks)
		if len(ms) == 0 {
			return
		}
		for _, x := range ms {
			out = append(out, x.CallMatch)
		}
		m := ms[0]
		rec(lo, lo+m.i0)
		rec(lo+m.i1, hi)
	}
	rec(0, len(run))
	return out
}

type spanMatch struct {
	CallMatch
	i0, i1 int
}

// bestIn ranks the candidates for one stretch of symbols. The first
// result is the best; after it come a close second or third and any call
// heard exactly, so the owner sees the doubt.
func (r *Recogniser) bestIn(run []sym, toks []Token) []spanMatch {
	s := runString(run)
	var cs []cand
	// listed licensees
	for i, l := range r.list {
		// quick bound: a call whose digit isn't heard, and that shares
		// fewer than two characters with the run, can't be close
		if !roughly(s, l.Call) {
			continue
		}
		c, i0, i1 := align(run, l.Call)
		if c > 3 {
			continue
		}
		cs = append(cs, cand{li: i, call: l.Call, cost: c, i0: i0, i1: i1, licensed: true, dist: l.DistKm})
	}
	// the well-formed exact calls inside the run that aren't listed
	for i := 0; i < len(s); i++ {
		for j := min(len(s), i+7); j >= i+3; j-- {
			sub := s[i:j]
			if !wellFormed(sub) {
				continue
			}
			if _, ok := r.index[sub]; ok {
				break
			}
			lic, d := false, 0.0
			if r.Lookup != nil {
				lic, d = r.Lookup(sub)
			}
			cs = append(cs, cand{li: -1, call: sub, i0: i, i1: j, licensed: lic, dist: d})
			break // longest well-formed at this start
		}
	}
	if len(cs) == 0 {
		return nil
	}
	var z float64
	for k := range cs {
		c := &cs[k]
		lam := lambda(reliability(run, c.i0, c.i1))
		pr := priorUnknown
		if c.li >= 0 {
			pr = r.prior[c.li]
		} else if c.licensed {
			pr = priorElsewhere
		}
		c.w = pr * math.Exp(-lam*c.cost)
		z += c.w
	}
	sort.Slice(cs, func(i, j int) bool { return cs[i].w > cs[j].w })
	var out []spanMatch
	for k, c := range cs {
		rel := reliability(run, c.i0, c.i1)
		other := otherMass * math.Exp(-lambda(rel)*completion(s[c.i0:c.i1]))
		conf := c.w / (z + other) * (0.6 + 0.4*rel)
		conf *= 1 - 0.3*math.Min(1, c.cost) // a near miss is never certain
		exact := c.cost < 0.05
		switch {
		case k == 0 && (conf >= minReport || exact):
		case k > 0 && k < 3 && conf >= minReport:
			// a close second: both are shown, each with its share
		case exact:
			// heard exactly as written: always reported, listed or not,
			// at whatever the model gives it
		default:
			continue
		}
		m := spanMatch{i0: c.i0, i1: c.i1}
		m.Call, m.Cost, m.Licensed, m.Listed = c.call, math.Round(c.cost*100)/100, c.licensed, c.li >= 0
		m.Confidence = math.Round(math.Max(0.01, math.Min(0.99, conf))*100) / 100
		if c.li >= 0 || c.licensed {
			m.DistKm = math.Round(c.dist*10) / 10
		}
		m.How = how(run[c.i0:c.i1], c.cost)
		t0, t1 := run[c.i0].tok, run[c.i1-1].tok
		words := make([]string, 0, t1-t0+1)
		for _, t := range toks[t0 : t1+1] {
			words = append(words, t.Text)
		}
		m.Heard = strings.Join(words, " ")
		m.At = toks[t0].At
		m.Role = role(toks, t0, t1)
		if c.li >= 0 && r.list[c.li].Repeater {
			m.Role = "repeater"
		}
		out = append(out, m)
	}
	return out
}

// how: exact (letters and digits, no change), phonetic (NATO words, no
// change), fuzzy (any change).
func how(span []sym, cost float64) string {
	if cost > 0.05 {
		return "fuzzy"
	}
	for _, s := range span {
		if (s.src == srcNATO || s.src == srcMis) && !isDigit(s.c) {
			return "phonetic"
		}
	}
	return "exact"
}

// roughly: cheap filter before the alignment.
func roughly(heard, call string) bool {
	shared := 0
	for k := 0; k < len(call); k++ {
		if strings.IndexByte(heard, call[k]) >= 0 {
			shared++
		}
	}
	return shared*2 >= len(call)
}

var ownBefore = [][]string{{"this", "is"}, {"this"}, {"de"}, {"from"}, {"it's"}, {"its"}, {"here's"}, {"it", "is"}, {"i'm"}, {"im"}}
var calledAfter = [][]string{{"this", "is"}, {"this"}, {"from"}, {"de"}, {"you"}, {"go", "ahead"}}
var ownAfter = [][]string{{"clear"}, {"monitoring"}, {"listening"}, {"mobile"}, {"portable"}, {"out"}, {"qrt"}, {"for", "id"}, {"for", "identification"}, {"here"}}

func role(toks []Token, t0, t1 int) string {
	has := func(at int, seqs [][]string, back bool) bool {
		for _, q := range seqs {
			ok := true
			for k, w := range q {
				i := at + k
				if back {
					i = at - len(q) + 1 + k
				}
				if i < 0 || i >= len(toks) || normWord(toks[i].Text) != w {
					ok = false
					break
				}
			}
			if ok {
				return true
			}
		}
		return false
	}
	if has(t0-1, ownBefore, true) {
		return "own"
	}
	if has(t1+1, calledAfter, false) {
		return "called"
	}
	if has(t1+1, ownAfter, false) {
		return "own"
	}
	// at the very end of a transmission a call is usually the speaker's
	if t1 >= len(toks)-1 {
		return "own"
	}
	return ""
}
