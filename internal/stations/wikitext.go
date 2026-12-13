package stations

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Wikitext handling for formats.go: a port of HioneOS add_formats.py's
// parser. Go's regexp has no look-around, so the call-sign token matching
// that Python did with (?<!...) and (?!...) is done by hand below, in the
// same greedy order Python's backtracking tries.

// templates yields [start, end) of every top-level {{...}} in text.
func templates(text string) [][2]int {
	var out [][2]int
	i, n := 0, len(text)
	for {
		k := strings.Index(text[i:], "{{")
		if k < 0 {
			return out
		}
		i += k
		depth, j := 0, i
		for j < n-1 {
			two := text[j : j+2]
			if two == "{{" {
				depth++
				j += 2
				continue
			}
			if two == "}}" {
				depth--
				j += 2
				if depth == 0 {
					break
				}
				continue
			}
			j++
		}
		if depth != 0 {
			return out
		}
		out = append(out, [2]int{i, j})
		i = j
	}
}

// splitTop splits a template body on '|' outside nested templates and links.
func splitTop(body string) []string {
	var parts []string
	var cur strings.Builder
	dt, dl := 0, 0
	for i := 0; i < len(body); {
		if i+1 < len(body) {
			switch body[i : i+2] {
			case "{{":
				dt++
				cur.WriteString("{{")
				i += 2
				continue
			case "}}":
				dt--
				cur.WriteString("}}")
				i += 2
				continue
			case "[[":
				dl++
				cur.WriteString("[[")
				i += 2
				continue
			case "]]":
				dl--
				cur.WriteString("]]")
				i += 2
				continue
			}
		}
		if body[i] == '|' && dt == 0 && dl == 0 {
			parts = append(parts, cur.String())
			cur.Reset()
		} else {
			cur.WriteByte(body[i])
		}
		i++
	}
	return append(parts, cur.String())
}

// Infobox is one infobox: Kind is "station" for a radio station infobox,
// otherwise the template name ("infobox radio network"). It is stored in
// the cache as the two-element JSON array add_formats.py writes.
type Infobox struct {
	Kind   string
	Fields map[string]string
}

var (
	reComment = regexp.MustCompile(`(?s)<!--.*?-->`)
	reWSUnder = regexp.MustCompile(`[\s_]+`)
)

func infoboxes(text string) []Infobox {
	text = reComment.ReplaceAllString(text, "")
	var out []Infobox
	for _, t := range templates(text) {
		parts := splitTop(text[t[0]+2 : t[1]-2])
		name := strings.ToLower(strings.TrimSpace(reWSUnder.ReplaceAllString(parts[0], " ")))
		if !strings.HasPrefix(name, "infobox") {
			continue
		}
		fields := map[string]string{}
		for _, p := range parts[1:] {
			if k, v, ok := strings.Cut(p, "="); ok {
				fields[strings.ToLower(strings.TrimSpace(k))] = strings.TrimSpace(v)
			}
		}
		kind := name
		if isStation(name) {
			kind = "station"
		}
		out = append(out, Infobox{Kind: kind, Fields: fields})
	}
	return out
}

func isStation(kind string) bool {
	// "Infobox radio station dual" covers two stations in one article.
	return kind == "station" || kind == "infobox radio" || kind == "infobox radio stations" ||
		strings.HasPrefix(kind, "infobox radio station")
}

var listTemplates = setOf("ubl", "unbulleted list", "plainlist", "plain list", "flatlist", "flat list",
	"hlist", "bulleted list", "bull list", "ublist", "unbulleted")
var keepTemplates = setOf("nowrap", "nobr", "small", "big", "nowrap begin", "longitem", "lang", "lang-es",
	"lang-fr", "transl", "abbr", "sic", "frequency", "radio relay", "nbsp", "spaces",
	"nobold", "noitalic", "smaller", "resize", "tooltip", "plain")

func setOf(v ...string) map[string]bool {
	m := map[string]bool{}
	for _, s := range v {
		m[s] = true
	}
	return m
}

var (
	reNamedArg  = regexp.MustCompile(`^[\pL\pN_][\pL\pN_ ]*=`)
	reListSplit = regexp.MustCompile(`(?:^|\n)\s*[*#]+`)
)

func renderTemplate(body string) string {
	raw := splitTop(body)
	parts := make([]string, len(raw))
	for i, p := range raw {
		parts[i] = strings.TrimSpace(p)
	}
	name := strings.TrimSpace(strings.ReplaceAll(strings.ToLower(parts[0]), "_", " "))
	var args []string
	for _, p := range parts[1:] {
		if p != "" && !reNamedArg.MatchString(p) {
			args = append(args, p)
		}
	}
	switch {
	case listTemplates[name]:
		var items []string
		for _, a := range args { // {{plainlist|\n* a\n* b}} puts the whole list in one argument
			for _, x := range reListSplit.Split(a, -1) {
				if x = strings.TrimSpace(x); x != "" {
					items = append(items, x)
				}
			}
		}
		return strings.Join(items, ", ")
	case name == "nbsp" || name == "spaces":
		return " "
	case name == "lang" && len(args) >= 2:
		return args[len(args)-1]
	case (name == "abbr" || name == "tooltip") && len(args) > 0:
		return args[0]
	case keepTemplates[name] || strings.HasPrefix(name, "lang-"):
		return strings.Join(args, " ")
	}
	return "" // citations, {{HD Radio}}, dates, efn notes: none of it is format text
}

var (
	reRefSelf   = regexp.MustCompile(`(?i)<ref[^>]*/\s*>`)
	reRefPair   = regexp.MustCompile(`(?is)<ref[^>]*>.*?</ref\s*>`)
	reBr        = regexp.MustCompile(`(?i)<br\s*/?\s*>`)
	reFile      = regexp.MustCompile(`(?i)\[\[(?:File|Image):[^\]]*\]\]`)
	rePipedLink = regexp.MustCompile(`\[\[[^\[\]|]*\|([^\[\]]*)\]\]`)
	reLink      = regexp.MustCompile(`\[\[([^\[\]]*)\]\]`)
	reInnerTpl  = regexp.MustCompile(`\{\{([^{}]*)\}\}`)
	reBraces    = regexp.MustCompile(`\{\{|\}\}`)
	reExtLinkT  = regexp.MustCompile(`\[https?://\S+\s+([^\]]*)\]`)
	reExtLink   = regexp.MustCompile(`\[https?://\S+\]`)
	reTag       = regexp.MustCompile(`<[^>]+>`)
	reQuotes    = regexp.MustCompile(`'{2,}`)
	reBullets   = regexp.MustCompile(`(?:^|\n)\s*[*#]+\s*`)
	reSpaces    = regexp.MustCompile(`\s+`)
	reCommas    = regexp.MustCompile(`\s*,\s*(?:,\s*)+`)
	reSpacePunc = regexp.MustCompile(`\s+([,;:)])`)
)

func stripMarkup(s string) string {
	s = reComment.ReplaceAllString(s, "")
	s = reRefSelf.ReplaceAllString(s, "")
	s = reRefPair.ReplaceAllString(s, "")
	s = reBr.ReplaceAllString(s, ", ")
	s = reFile.ReplaceAllString(s, "")
	// wikilinks before templates: a piped link inside {{ubl|...}} would otherwise split it
	s = rePipedLink.ReplaceAllString(s, "$1")
	s = reLink.ReplaceAllString(s, "$1")
	for i := 0; i < 10; i++ { // innermost templates first, so nesting resolves outward
		t := reInnerTpl.ReplaceAllStringFunc(s, func(m string) string { return renderTemplate(m[2 : len(m)-2]) })
		if t == s {
			break
		}
		s = t
	}
	s = reBraces.ReplaceAllString(s, "")
	s = reExtLinkT.ReplaceAllString(s, "$1")
	s = reExtLink.ReplaceAllString(s, "")
	s = reTag.ReplaceAllString(s, "")
	s = reQuotes.ReplaceAllString(s, "")
	s = strings.NewReplacer("&nbsp;", " ", "&amp;", "&", " ", " ").Replace(s)
	s = reBullets.ReplaceAllString(s, ", ")
	s = reSpaces.ReplaceAllString(s, " ")
	s = reCommas.ReplaceAllString(s, ", ")
	s = reSpacePunc.ReplaceAllString(s, "$1")
	return strings.Trim(s, " ,;:-")
}

// shorten cuts to n characters at a list boundary where it can.
func shorten(s string, n int) string {
	rs := []rune(s)
	if len(rs) <= n {
		return s
	}
	cut := string(rs[:n])
	k := max(strings.LastIndex(cut, ", "), strings.LastIndex(cut, "; "), strings.LastIndex(cut, " / "))
	if k >= 0 && utf8.RuneCountInString(cut[:k]) < 20 {
		k = -1
	}
	if k < 0 {
		k = strings.LastIndex(cut, " ")
	}
	if k > 0 {
		return strings.TrimRight(cut[:k], " ,;/")
	}
	return cut
}

var reBadFormat = regexp.MustCompile(`[|=\[\]{}]`)

func formatOf(f map[string]string) string {
	raw := f["format"]
	if raw == "" {
		raw = f["format1"]
	}
	v := shorten(stripMarkup(raw), 80)
	if reBadFormat.MatchString(v) { // an unclosed link in the article swallowed the infobox
		return ""
	}
	return v
}

// ---------------------------------------------------------------- calls

var (
	reCallParen = regexp.MustCompile(`\s*\((?:AM|FM)\)$`)
	reCallBand  = regexp.MustCompile(`-(?:FM|AM)$`)
	reCA1       = regexp.MustCompile(`^([A-Z]{3,4})FM$`)
	reCA2       = regexp.MustCompile(`^([A-Z]{4})-?FM-?(\d+)$`)
	reCA3       = regexp.MustCompile(`^([A-Z]{4})-?(\d+)$`)
)

func normCall(c string) string {
	c = reCallParen.ReplaceAllString(strings.ToUpper(strings.TrimSpace(c)), "")
	return reCallBand.ReplaceAllString(c, "")
}

// caCall respells FCC Canadian calls (CBEEFM, CHRI-FM1, CBON23) the way
// Wikipedia titles them (CBEE-FM, CHRI-FM-1, CBON-FM-23).
func caCall(call string) string {
	if m := reCA1.FindStringSubmatch(call); m != nil {
		return m[1] + "-FM"
	}
	if m := reCA2.FindStringSubmatch(call); m != nil {
		return m[1] + "-FM-" + m[2]
	}
	if m := reCA3.FindStringSubmatch(call); m != nil {
		return m[1] + "-FM-" + m[2]
	}
	return call
}

func variants(call, service, country string) []string {
	if country == "CA" && service != "AM" {
		call = caCall(call)
	}
	switch {
	case service == "FX":
		return []string{call}
	case service == "AM":
		if strings.Contains(call, "-") {
			return []string{call}
		}
		return []string{call, call + " (AM)"}
	case strings.HasSuffix(call, "-FM"):
		base := call[:len(call)-3]
		return []string{call, base, base + " (FM)"}
	case strings.Contains(call, "-"): // -LP, Canadian -FM-2 rebroadcasters: the title is the call
		return []string{call}
	}
	return []string{call, call + "-FM", call + " (FM)"}
}

var (
	reNum      = regexp.MustCompile(`\d+(?:\.\d+)?`)
	reFreqKey  = regexp.MustCompile(`^frequency\d?$`)
	reRefAny   = regexp.MustCompile(`(?is)<ref[^>]*/\s*>|<ref[^>]*>.*?</ref\s*>`)
	reRelayKey = regexp.MustCompile(`translat|repeat|rebroad|booster|relay`)
	reHD       = regexp.MustCompile(`HD\s*\d`)
	reOwnKey   = regexp.MustCompile(`former|sister|meaning`)
)

func freqNumbers(f map[string]string) ([]float64, string) {
	var vs []string
	for k, x := range f { // numbered keys are the dual-station infobox
		if reFreqKey.MatchString(k) {
			vs = append(vs, x)
		}
	}
	v := reRefAny.ReplaceAllString(strings.Join(vs, " "), "")
	var nums []float64
	for _, m := range reNum.FindAllString(strings.ReplaceAll(v, ",", ""), -1) {
		if x, err := strconv.ParseFloat(m, 64); err == nil {
			nums = append(nums, x)
		}
	}
	return nums, strings.ToLower(v)
}

func freqMatch(f map[string]string, service string, khzs []int) bool {
	nums, _ := freqNumbers(f)
	for _, k := range khzs {
		want := float64(k)
		if service != "AM" {
			want = float64(k) / 1000
		}
		for _, x := range nums {
			if absf(x-want) < 0.001 {
				return true
			}
		}
	}
	return false
}

func absf(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}

func isAMBox(f map[string]string) bool {
	nums, raw := freqNumbers(f)
	if strings.Contains(raw, "khz") {
		return true
	}
	for _, x := range nums {
		if x >= 530 && x <= 1710 {
			return true
		}
	}
	return false
}

func bandOK(f map[string]string, service string) bool {
	if service == "AM" {
		return isAMBox(f)
	}
	nums, raw := freqNumbers(f)
	if strings.Contains(raw, "mhz") {
		return true
	}
	for _, x := range nums {
		if x >= 87.5 && x <= 108 {
			return true
		}
	}
	return false
}

func nameMatch(f map[string]string, call, service string) bool {
	want := normCall(call)
	for _, k := range []string{"name", "callsign", "call_sign", "call_letters", "call", "station_name"} {
		for _, n := range []string{"", "1", "2"} {
			v := strings.ToUpper(stripMarkup(f[k+n]))
			if v != "" && normCall(v) == want {
				return bandOK(f, service)
			}
		}
	}
	return false
}

// callTokenAt matches [KWC][A-Z0-9]{2,5}(?:-(?:FM|LP|AM))?(?:-\d+)? at s[i:]
// followed by a non-alnum (or the end), trying lengths in the order a
// backtracking engine would. alnum decides the boundary characters.
func callTokenAt(s string, i int, alnum func(byte) bool) (int, bool) {
	if i >= len(s) || (s[i] != 'K' && s[i] != 'W' && s[i] != 'C') {
		return 0, false
	}
	up := func(b byte) bool { return (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') }
	run := 0
	for run < 5 && i+1+run < len(s) && up(s[i+1+run]) {
		run++
	}
	endOK := func(j int) bool { return j >= len(s) || !alnum(s[j]) }
	for core := run; core >= 2; core-- {
		j0 := i + 1 + core
		var opts []int
		for _, suf := range []string{"-FM", "-LP", "-AM"} {
			if strings.HasPrefix(s[j0:], suf) {
				opts = append(opts, j0+len(suf))
			}
		}
		opts = append(opts, j0)
		for _, j1 := range opts {
			if j1+1 < len(s) && s[j1] == '-' && s[j1+1] >= '0' && s[j1+1] <= '9' {
				j2 := j1 + 1
				for j2 < len(s) && s[j2] >= '0' && s[j2] <= '9' {
					j2++
				}
				if endOK(j2) {
					return j2, true
				}
			}
			if endOK(j1) {
				return j1, true
			}
		}
	}
	return 0, false
}

func alnumAny(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9')
}
func alnumUpper(b byte) bool { return (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') }

// callTokens is every call-sign-shaped token, as add_formats.py's
// CALL_TOKEN.findall with its (?<![A-Za-z0-9]) / (?![A-Za-z0-9]) bounds.
func callTokens(s string, alnum func(byte) bool) [][2]int {
	var out [][2]int
	for i := 0; i < len(s); {
		if i > 0 && alnum(s[i-1]) {
			i++
			continue
		}
		if j, ok := callTokenAt(s, i, alnum); ok {
			out = append(out, [2]int{i, j})
			i = j
			continue
		}
		i++
	}
	return out
}

func callTokenIn(call, text string) bool {
	for off := 0; ; {
		k := strings.Index(text[off:], call)
		if k < 0 {
			return false
		}
		a, b := off+k, off+k+len(call)
		if (a == 0 || !alnumAny(text[a-1])) && (b >= len(text) || !alnumAny(text[b])) {
			return true
		}
		off = a + 1
	}
}

// relayedCalls is the calls in an infobox's translator/repeater fields,
// minus any relaying an HD subchannel (a different programme).
func relayedCalls(f map[string]string) map[string]bool {
	out := map[string]bool{}
	for k, v := range f {
		if !reRelayKey.MatchString(k) {
			continue
		}
		for _, m := range callTokens(v, alnumUpper) {
			// The window around the call, as add_formats.py takes it, with
			// two changes: a list separator '|' also ends it (so one
			// entry's "HD2" does not drop its neighbour in {{ubl|...}}),
			// and the start is clamped at 0 (Python let a negative start
			// wrap to the string's end, skipping the check near the start).
			a := max(strings.LastIndex(v[:m[0]], "{{"), strings.LastIndex(v[:m[0]], "<br"),
				strings.LastIndex(v[:m[0]], "\n"), strings.LastIndex(v[:m[0]], "|"), m[0]-40, 0)
			b := m[1] + 40
			for _, d := range []string{"{{", "<br", "\n", "|"} {
				if x := strings.Index(v[m[1]:], d); x >= 0 {
					b = min(b, m[1]+x)
				}
			}
			b = min(b, len(v))
			if reHD.MatchString(v[a:b]) {
				continue
			}
			out[v[m[0]:m[1]]] = true
		}
	}
	return out
}

var (
	reNetworkKind = regexp.MustCompile(`radio|broadcast|television|network`)
	reGenericNet  = regexp.MustCompile(`(?i)^(radio|radio network|network|broadcast(ing)? network|public broadcasting|television|tv)$`)
	reTV          = regexp.MustCompile(`(?i)televi|\btv\b`)
	reNPR         = regexp.MustCompile(`\bNPR\b|National Public Radio`)
	reWikiTarget  = regexp.MustCompile(`\[\[([^\]|#]+)`)
)

func networkFormat(f map[string]string) string {
	for _, key := range []string{"format", "network_type", "genre", "programming", "type"} {
		v := shorten(stripMarkup(f[key]), 80)
		if key == "type" && reTV.MatchString(v) {
			continue
		}
		if v != "" && !reGenericNet.MatchString(v) {
			return v
		}
	}
	if reNPR.MatchString(stripMarkup(f["affiliations"] + " " + f["network"])) {
		return "Public radio"
	}
	return ""
}

func upperFirst(s string) string {
	r, n := utf8.DecodeRuneInString(s)
	if n == 0 {
		return s
	}
	return string(unicode.ToUpper(r)) + s[n:]
}

// ---------------------------------------------------------------- genres

// Genres are add_formats.py's two tiers. The first wins wherever it
// appears ("adult contemporary Christian" is a Christian station). In the
// second the keyword appearing earliest wins, because infoboxes list the
// primary format first; ties go to the longer keyword ("classic rock"
// beats "rock").
type genreRule struct {
	Genre string
	Keys  []*regexp.Regexp
}

func rules(t [][]string) []genreRule {
	var out []genreRule
	for _, r := range t {
		g := genreRule{Genre: r[0]}
		for _, k := range r[1:] {
			g.Keys = append(g.Keys, regexp.MustCompile(k))
		}
		out = append(out, g)
	}
	return out
}

var dominant = rules([][]string{
	{"Gospel", `gospel`},
	{"Christian", `christian`, `\bccm\b`, `worship`, `praise`, `inspirational`},
	{"Religious", `religio`, `catholic`, `bible`, `islam`, `sermon`, `teaching`, `ministr`, `evangel`, `church`, `jewish`},
	{"Spanish", `spanish`, `regional mexican`, `mexican`, `tejano`, `ranchera`, `\blatin`, `tropical`, `banda`,
		`norte[ñn]o`, `salsa`, `reggaet`, `hispanic`, `\bespa[ñn]ol`},
	{"College", `college`, `student`, `campus`, `high school`, `\bschool`},
	{"Children's", `children`, `\bkids\b`, `radio disney`},
	{"Comedy", `comedy`},
})

var positional = rules([][]string{
	{"Classic Rock", `classic rock`},
	{"Classic Hits", `classic hits`, `greatest hits`, `\b(?:19)?[5-9]0'?s hits`},
	{"Oldies", `oldies`, `adult standards`, `nostalgia`, `big band`, `\bstandards`},
	{"Variety", `adult album alternative`, `\baaa\b`, `triple a`, `variety`, `free ?-?form`, `eclectic`, `community`,
		`full[ -]service`, `various`, `diversified`, `adult hits`},
	{"Alternative", `alternative`, `modern rock`, `\bindie`},
	{"Rock", `rock`, `metal`},
	{"Country", `country`, `americana`, `bluegrass`},
	{"Hot AC", `hot adult`, `hot ac\b`, `adult top 40`, `modern adult`},
	{"Top 40", `contemporary hit`, `\bchr\b`, `top 40`, `top-40`, `\bpop\b`, `rhythmic`},
	{"Adult Contemporary", `rhythmic adult contemporary`, `adult contemporary`, `soft ac\b`, `\bac\b`, `soft adult`,
		`easy listening`, `\blite\b`, `beautiful music`},
	{"Urban", `urban`},
	{"Hip Hop", `hip[ -]?hop`, `\brap\b`},
	{"R&B", `r&b`, `rhythm and blues`, `\bsoul\b`, `\brnb\b`},
	{"Jazz", `jazz`},
	{"Classical", `classical`, `fine arts`},
	{"Dance", `\bdance`, `\bedm\b`, `electronic`},
	{"Public Radio", `\bnpr\b`, `public radio`, `public broadcast`, `\bcbc\b`, `radio-canada`, `pacifica`, `\bpublic\b`},
	{"Sports", `sports?\b`, `\bespn`},
	{"News/Talk", `\bnews`, `\btalk`, `conservative`, `information`, `business`},
})

// Genres lists the buckets GenreOf can return, for filter chips.
func Genres() []string {
	var out []string
	for _, r := range dominant {
		out = append(out, r.Genre)
	}
	for _, r := range positional {
		out = append(out, r.Genre)
	}
	return append(out, "Other")
}

// GenreOf folds an infobox format into one bucket; "" for no format.
func GenreOf(format string) string {
	if format == "" {
		return ""
	}
	t := strings.ToLower(format)
	for _, r := range dominant {
		for _, k := range r.Keys {
			if k.MatchString(t) {
				return r.Genre
			}
		}
	}
	best, bestStart, bestLen := "", 0, 0
	for _, r := range positional {
		for _, k := range r.Keys {
			m := k.FindStringIndex(t)
			if m == nil {
				continue
			}
			s, l := utf8.RuneCountInString(t[:m[0]]), utf8.RuneCountInString(t[m[0]:m[1]])
			if best == "" || s < bestStart || (s == bestStart && (l > bestLen || (l == bestLen && r.Genre < best))) {
				best, bestStart, bestLen = r.Genre, s, l
			}
		}
	}
	if best == "" {
		return "Other"
	}
	return best
}
