package places

import (
	"math"
	"regexp"
	"sort"
	"strings"
	"sync"
)

// Correction of misheard place names in NOAA Weather Radio transcripts.
//
// Only words in a place slot are looked at: the slots NWR's script puts
// names in ("Clarksburg, clear, 43" in the round-up, "At 7 am at
// Morgantown, it was", "the following counties, Garrett, Tucker and
// Preston", "including the communities of", "the Cheat River", "the stage
// at Parsons was", "Preston County"), plus capitalized words after at/in/
// near that aren't ordinary words. Each slot is matched against the
// lexicon entries that can fill it, by sound and spelling, with a small
// prior for what is near the transmitter, what the round-up reads, what
// the zone forecast lists, and population. A name changes only when the
// match is good enough for that slot and clearly better than the next
// different name; an ordinary word changes only in a round-up slot and
// only on a close match.

// Change is one correction.
type Change struct {
	From    string  `json:"from"`
	To      string  `json:"to"`
	Kind    string  `json:"kind"`    // the entry's kind
	Context string  `json:"context"` // the slot it was in
	Score   float64 `json:"score"`   // sound/spelling similarity, 0–1
}

// Corrector corrects one transmitter's transcripts.
type Corrector struct {
	Lex      *Lexicon
	Lat, Lon float64          // the transmitter (or the station)
	Common   func(string) bool // ordinary English word (lower case)
	// Read counts the names this transmitter has been heard reading
	// right, by Key (Heard over its past transcripts, before correction).
	// A name read twice is what the broadcast reads: it gets the prior of
	// an observation site, a zone town and a gauge.
	Read func(key string) int
	// Between is the name the round-up reads between two others, learned
	// from this transmitter's past round-ups (RoundUp), "" if none is
	// clear. NWR reads its round-up in a fixed order, so a slot between
	// two names read right is all but known.
	Between func(prev, next string) string
	// Strong is Between with its evidence: the name, how many round-ups
	// read it there and its share of them. A name read there five times
	// in nine of ten round-ups overrides a real town name the slot holds
	// that the round-up has never read there ("Franklin, clear, 48"
	// between Hagerstown and Cumberland is Oakland).
	Strong func(prev, next string) (string, int, float64)

	pools map[string][]int // context → candidate entry indices
	flags map[string]uint8 // full key → zfp/obs/gauge
}

const (
	flagZFP = 1 << iota
	flagObs
	flagGauge
)

// slot contexts
const (
	ctxRound   = "round-up"
	ctxObs     = "observation"
	ctxCounty  = "counties"
	ctxTowns   = "communities"
	ctxRiver   = "river"
	ctxGauge   = "river gauge"
	ctxWeak    = "place"
	ctxStation = "transmitter"
)

var ctxKinds = map[string][]string{
	ctxRound:   {KindObs, KindCity, KindCDP},
	ctxObs:     {KindObs, KindCity, KindCDP},
	ctxCounty:  {KindCounty, KindZone},
	ctxTowns:   {KindCity, KindCDP, KindLocal, KindObs},
	ctxRiver:   {KindWater, KindLake},
	ctxGauge:   {KindGauge, KindCity, KindCDP, KindLocal},
	ctxWeak:    {KindCity, KindCDP, KindObs, KindCounty, KindNWR, KindHigh},
	ctxStation: {KindNWR, KindHigh, KindCity, KindCDP, KindLocal},
}

// minimum similarity per slot
var ctxMin = map[string]float64{ctxRound: 0.70, ctxObs: 0.72, ctxCounty: 0.72, ctxTowns: 0.70, ctxRiver: 0.72, ctxGauge: 0.72,
	ctxWeak: 0.86, ctxStation: 0.80}

// reach per slot: how far from the transmitter a name can be
var ctxKm = map[string]float64{ctxRound: 450, ctxObs: 450, ctxCounty: 160, ctxTowns: 160, ctxRiver: 250, ctxGauge: 250,
	ctxWeak: 200, ctxStation: 120}

func (c *Corrector) prepare() {
	if c.pools != nil || c.Lex == nil {
		return
	}
	c.pools = map[string][]int{}
	c.flags = map[string]uint8{}
	for i, e := range c.Lex.Entries {
		k := c.Lex.idx[i].full
		near := e.Lat == 0 && e.Lon == 0 || DistKm(c.Lat, c.Lon, e.Lat, e.Lon) < 250
		switch {
		case strings.Contains(e.Note, "zfp") && near:
			c.flags[k] |= flagZFP
		case e.Kind == KindObs:
			c.flags[k] |= flagObs
		case e.Kind == KindGauge && near:
			c.flags[k] |= flagGauge
		}
	}
	for ctx, kinds := range ctxKinds {
		want := map[string]bool{}
		for _, k := range kinds {
			want[k] = true
		}
		for i, e := range c.Lex.Entries {
			if !want[e.Kind] {
				continue
			}
			if (e.Lat != 0 || e.Lon != 0) && DistKm(c.Lat, c.Lon, e.Lat, e.Lon) > ctxKm[ctx] {
				continue
			}
			c.pools[ctx] = append(c.pools[ctx], i)
		}
	}
}

// slot is a stretch of text that should hold a name.
type slot struct {
	a, b    int    // byte range of the words
	ctx     string // context
	generic string // "river" etc. when the text carries it after the slot
	anchor  int    // +1: the name ends at b (an anchor follows); -1: starts at a; 0: whole item
}

const wordRe = `[A-Za-z][A-Za-z'’.]*(?:-[A-Za-z][A-Za-z'’.]*)?`

var (
	skyRe  = `(?:mostly |partly )?(?:sunny|cloudy|clear|fair)|fog|haze|smoke|overcast|mist|light rain|heavy rain|rain|drizzle|showers|light snow|snow|thunderstorms?`
	reRnd  = regexp.MustCompile(`(?i)((?:` + wordRe + `\s+){1,4}?)(?:` + skyRe + `)[,]?\s+-?\d{1,3}\b`)
	reRnd2 = regexp.MustCompile(`(?i)\b(?:at|in|again,?)\s+((?:` + wordRe + `\s*){1,4}?),?\s+-?\d{1,3}(?: degrees)? under\b`)
	reObs  = regexp.MustCompile(`(?i)\bat (?:noon|midnight|\d{1,2}(?::\d\d|\.\d\d)? ?[ap]\.? ?m\.?),? (?:at |in )?((?:` + wordRe + `\s*){1,4}?),? it was\b`)
	reCnty = regexp.MustCompile(`(?i)\b(?:following|the) counties,?\s+((?:[A-Za-z'’.-]+,?\s+){0,7}?[A-Za-z'’.-]+)(?:,?\s+including\b|\.|$)`)
	reCty1 = regexp.MustCompile(`((?:` + wordRe + `\s+){1,3}?)Count(?:y|ies)\b`)
	reTwn  = regexp.MustCompile(`(?i)\bincluding the (?:communities|cities|city|towns) of\s+((?:[A-Za-z'’.-]+,?\s+){0,11}?[A-Za-z'’.-]+)(?:,?\s+and (?:the )?surrounding\b|\.|$)`)
	reTwn2 = regexp.MustCompile(`(?i)\bfor\s+((?:[A-Za-z'’.-]+,?\s+){0,5}?[A-Za-z'’.-]+),?\s+and surrounding communities\b`)
	reRiv  = regexp.MustCompile(`((?:` + wordRe + `\s+){1,3}?)(River|Creek|Run|Fork|Lake|Reservoir)\b`)
	reLake = regexp.MustCompile(`\bLake\s+((?:[A-Z]` + `[A-Za-z'’.]*\s*){1,2})`)
	reGag  = regexp.MustCompile(`(?i)\bstage (?:at|of)\s+((?:` + wordRe + `\s+){1,4}?)(?:was|is)\b`)
	reGag2 = regexp.MustCompile(`(?i)\b(?:at|near)\s+((?:` + wordRe + `\s+){1,3}?)(?:was|is)\s+\d+(?:\.\d+)?\s+feet`)
	reGag3 = regexp.MustCompile(`(?:^|[.,;]\s+|\btributaries,?\s+)((?:[A-Z][A-Za-z'’.]*(?:-[A-Za-z][A-Za-z'’.]*)?\s+){1,3}?)(?:was|is)\s+\d+(?:\.\d+)?\s+feet`)
	reWeak = regexp.MustCompile(`\b(?:at|in|near|around|of|from|toward|towards|At|In|Near)\s+((?:[A-Z][A-Za-z'’.]*(?:-[A-Za-z][A-Za-z'’.]*)?\s*){1,3})`)
	reTx   = regexp.MustCompile(`(?i)\blocated (?:at|near|on)\s+(?:the\s+)?([^.]*?)(?:\.|$)`)
	reList = regexp.MustCompile(`\s*,\s*(?:and\s+)?|\s+and\s+`)
	reWord = regexp.MustCompile(wordRe)
)

// filler words that never start or end a name in a slot
var filler = map[string]bool{"the": true, "on": true, "for": true, "also": true, "and": true, "in": true, "at": true, "of": true,
	"a": true, "to": true, "is": true, "was": true, "it": true, "it's": true, "its": true, "now": true, "again": true, "once": true,
	"conditions": true, "around": true, "near": true, "including": true, "communities": true, "cities": true, "both": true,
	"following": true, "with": true, "under": true, "skies": true, "degrees": true, "this": true, "that": true, "from": true,
	"most": true, "mostly": true, "partly": true, "mainly": true}

func (c *Corrector) slots(text string) []slot {
	var out []slot
	add := func(a, b int, ctx, gen string, anchor int) {
		if b > a {
			out = append(out, slot{a, b, ctx, gen, anchor})
		}
	}
	list := func(a, b int, ctx string) {
		seg := text[a:b]
		pos := 0
		for _, m := range reList.FindAllStringIndex(seg+",", -1) {
			add(a+pos, a+m[0], ctx, "", 0)
			pos = m[1]
		}
	}
	for _, m := range reObs.FindAllStringSubmatchIndex(text, -1) {
		add(m[2], m[3], ctxObs, "", +1)
	}
	for _, m := range reRnd2.FindAllStringSubmatchIndex(text, -1) {
		add(m[2], m[3], ctxRound, "", +1)
	}
	for _, m := range reRnd.FindAllStringSubmatchIndex(text, -1) {
		add(m[2], m[3], ctxRound, "", +1)
	}
	for _, m := range reCnty.FindAllStringSubmatchIndex(text, -1) {
		list(m[2], m[3], ctxCounty)
	}
	for _, m := range reCty1.FindAllStringSubmatchIndex(text, -1) {
		add(m[2], m[3], ctxCounty, "county", +1)
	}
	for _, m := range reTwn.FindAllStringSubmatchIndex(text, -1) {
		list(m[2], m[3], ctxTowns)
	}
	for _, m := range reTwn2.FindAllStringSubmatchIndex(text, -1) {
		list(m[2], m[3], ctxTowns)
	}
	for _, m := range reRiv.FindAllStringSubmatchIndex(text, -1) {
		add(m[2], m[3], ctxRiver, strings.ToLower(text[m[4]:m[5]]), +1)
	}
	for _, m := range reLake.FindAllStringSubmatchIndex(text, -1) {
		add(m[2], m[3], ctxRiver, "lake", -1)
	}
	for _, m := range reGag.FindAllStringSubmatchIndex(text, -1) {
		add(m[2], m[3], ctxGauge, "", +1)
	}
	for _, m := range reGag2.FindAllStringSubmatchIndex(text, -1) {
		add(m[2], m[3], ctxGauge, "", +1)
	}
	for _, m := range reGag3.FindAllStringSubmatchIndex(text, -1) {
		add(m[2], m[3], ctxGauge, "", +1)
	}
	for _, m := range reTx.FindAllStringSubmatchIndex(text, -1) {
		add(m[2], m[3], ctxStation, "", -1)
	}
	for _, m := range reWeak.FindAllStringSubmatchIndex(text, -1) {
		add(m[2], m[3], ctxWeak, "", -1)
	}
	return out
}

type word struct {
	s    string
	a, b int
}

func wordsIn(text string, a, b int) []word {
	var ws []word
	for _, m := range reWord.FindAllStringIndex(text[a:b], -1) {
		ws = append(ws, word{strings.TrimRight(text[a+m[0]:a+m[1]], "."), a + m[0], a + m[0] + len(strings.TrimRight(text[a+m[0]:a+m[1]], "."))})
	}
	return ws
}

// spans: the runs of up to four words in a slot a name may be. A name
// reaches the slot's anchor (ends right before "clear, 43", starts right
// after "at", fills a list item): only filler words may lie between.
// Filler may also be part of a misheard name ("Elk and" for Elkins), so
// runs keep it inside; a run of filler alone is never a name.
func spans(ws []word, anchor int) [][]word {
	if len(ws) == 0 || len(ws) > 7 {
		return nil
	}
	isF := func(w word) bool { return filler[strings.ToLower(w.s)] }
	var out [][]word
	for n := min(4, len(ws)); n >= 1; n-- {
		for i := 0; i+n <= len(ws); i++ {
			sp := ws[i : i+n]
			all := true
			for _, w := range sp {
				all = all && isF(w)
			}
			if all {
				continue
			}
			ok := true
			if anchor >= 0 {
				for _, w := range ws[i+n:] {
					ok = ok && isF(w)
				}
			}
			if anchor <= 0 {
				for _, w := range ws[:i] {
					ok = ok && isF(w)
				}
			}
			if ok {
				out = append(out, sp)
			}
		}
	}
	return out
}

// any run of up to four words: for finding a right name anywhere in a slot
func allRuns(ws []word) [][]word {
	var out [][]word
	for n := min(4, len(ws)); n >= 1; n-- {
		for i := 0; i+n <= len(ws); i++ {
			out = append(out, ws[i:i+n])
		}
	}
	return out
}

type cand struct {
	e     int
	sim   float64
	score float64
}

// Correct returns the text with misheard names set right, and the changes.
func (c *Corrector) Correct(text string) (string, []Change) {
	if c == nil || c.Lex == nil || len(c.Lex.Entries) == 0 {
		return text, nil
	}
	c.prepare()
	type repl struct {
		a, b int
		to   string
		ch   Change
	}
	var reps []repl
	taken := func(a, b int) bool {
		for _, r := range reps {
			if a < r.b && r.a < b {
				return true
			}
		}
		return false
	}
	done := map[[2]int]bool{} // spans already decided (a strong slot wins over a weak one)
	type rslot struct {
		s     slot
		ws    []word
		name  string
		known bool // name was in the text already
	}
	var round []rslot // round-up slots in order, with the name each turned out to hold
	for _, s := range c.slots(text) {
		ws := wordsIn(text, s.a, s.b)
		var best *cand
		var bestSpan []word
		noop := false // the best fit is a name already spelled right
		if len(ws) > 7 {
			continue
		}
		rs := -1
		if s.ctx == ctxRound {
			round = append(round, rslot{s: s, ws: ws})
			rs = len(round) - 1
		}
		for _, sp := range allRuns(ws) {
			if n := c.knownName(text[sp[0].a:sp[len(sp)-1].b], s); n != "" {
				noop = true // a right name is in the slot: nothing changes
				if rs >= 0 {
					round[rs].name, round[rs].known = n, true
				}
				break
			}
		}
		sps := spans(ws, s.anchor)
		for _, sp := range sps {
			if noop {
				break
			}
			a, b := sp[0].a, sp[len(sp)-1].b
			if done[[2]int{a, b}] || taken(a, b) {
				continue
			}
			if !c.eligible(sp, s.ctx) || StateCode(strings.Join(strings.Fields(letters(text[a:b])), " ")) != "" {
				continue
			}
			cd, known := c.match(text[a:b], s, sp)
			if known {
				noop = true
				break
			}
			if cd != nil && (best == nil || cd.score > best.score+0.005 || math.Abs(cd.score-best.score) <= 0.005 && len(sp) > len(bestSpan)) {
				best, bestSpan = cd, sp
			}
		}
		for _, sp := range sps {
			done[[2]int{sp[0].a, sp[len(sp)-1].b}] = true
		}
		if best == nil || noop {
			continue
		}
		a, b := bestSpan[0].a, bestSpan[len(bestSpan)-1].b
		e := c.Lex.Entries[best.e]
		if rs >= 0 {
			round[rs].name = e.Name
		}
		to := e.Name
		if s.generic != "" {
			to, _ = stem(e.Name)
		}
		if sameWords(text[a:b], to, false) {
			continue
		}
		reps = append(reps, repl{a, b, to, Change{From: text[a:b], To: to, Kind: e.Kind, Context: s.ctx, Score: math.Round(best.sim*100) / 100}})
	}
	// second pass: a round-up slot still unread, between two names read
	// (or set) right, takes the name the round-up puts there, on a loose
	// sound match
	if c.Between != nil {
		sort.SliceStable(round, func(i, j int) bool { return round[i].s.a < round[j].s.a })
		for i := 1; i+1 < len(round); i++ {
			r := round[i]
			if round[i-1].name == "" || round[i+1].name == "" {
				continue
			}
			want := ""
			switch {
			case r.name == "":
				want = c.Between(round[i-1].name, round[i+1].name)
			case r.known && c.Strong != nil:
				if w, n, share := c.Strong(round[i-1].name, round[i+1].name); w != "" && w != r.name && n >= 5 && share >= 0.9 {
					want = w
				}
			}
			if want == "" {
				continue
			}
			wk, ws := Key(Spoken(want)), Sound(Spoken(want))
			var bsp []word
			bsim := 0.0
			// the slot's words up to the anchor, from the first that is not
			// filler on ("and Opel and" → "Opel and"): the position says
			// they are the name
			for i := range r.ws {
				if filler[strings.ToLower(r.ws[i].s)] && i < len(r.ws)-1 {
					continue
				}
				sp := r.ws[i:]
				if len(sp) > 4 {
					continue
				}
				a, b := sp[0].a, sp[len(sp)-1].b
				if taken(a, b) || !c.eligible(sp, ctxRound) {
					break
				}
				h := text[a:b]
				bsp, bsim = sp, similarity(Key(Spoken(h)), Sound(Spoken(h)), wk, ws)
				break
			}
			if bsp == nil || bsim < 0.4 && r.name == "" {
				continue
			}
			a, b := bsp[0].a, bsp[len(bsp)-1].b
			if sameWords(text[a:b], want, false) {
				continue
			}
			round[i].name = want
			reps = append(reps, repl{a, b, want, Change{From: text[a:b], To: want, Kind: KindObs, Context: ctxRound + " order", Score: math.Round(bsim*100) / 100}})
		}
	}
	if len(reps) == 0 {
		return text, nil
	}
	sort.Slice(reps, func(i, j int) bool { return reps[i].a < reps[j].a })
	var sb strings.Builder
	var changes []Change
	pos := 0
	for _, r := range reps {
		sb.WriteString(text[pos:r.a])
		sb.WriteString(r.to)
		pos = r.b
		changes = append(changes, r.ch)
	}
	sb.WriteString(text[pos:])
	return sb.String(), changes
}

// eligible: may these words be a misheard name in this slot?
func (c *Corrector) eligible(sp []word, ctx string) bool {
	common := 0
	for _, w := range sp {
		lw := strings.ToLower(strings.Trim(w.s, "'’"))
		if filler[lw] && len(sp) == 1 {
			return false
		}
		if c.common(lw) {
			common++
		}
	}
	switch ctx {
	case ctxWeak:
		// capitalized, and not all ordinary words
		for _, w := range sp {
			if w.s[0] < 'A' || w.s[0] > 'Z' {
				return false
			}
		}
		return common < len(sp)
	}
	return true
}

func (c *Corrector) common(w string) bool {
	if builtinCommon[w] {
		return true
	}
	return c.Common != nil && c.Common(w)
}

// knownName: heard is already a name that fits slot s, spelled right;
// the name, or "".
func (c *Corrector) knownName(heard string, s slot) string {
	hk := Key(Spoken(heard))
	if len(hk) < 3 || StateCode(strings.Join(strings.Fields(letters(heard)), " ")) != "" {
		return ""
	}
	for _, i := range c.Lex.by[hk] {
		e := c.Lex.Entries[i]
		if !c.fitsGeneric(i, hk, s) {
			continue
		}
		fits := s.ctx == ctxWeak
		for _, k := range ctxKinds[s.ctx] {
			fits = fits || e.Kind == k
		}
		if fits && sameWords(heard, e.Name, s.generic != "" && c.Lex.idx[i].full != hk) {
			return e.Name
		}
	}
	return ""
}

// match finds the best entry for heard in slot s. known is true when
// heard already is a name that fits.
func (c *Corrector) match(heard string, s slot, sp []word) (*cand, bool) {
	hk, hs := Key(Spoken(heard)), Sound(Spoken(heard))
	if len(hk) < 3 {
		return nil, false
	}
	pool := c.pools[s.ctx]
	// already right? (spelled as an entry of a kind that fits, or, for a
	// loose slot, as any entry at all)
	if ix, ok := c.Lex.by[hk]; ok {
		for _, i := range ix {
			if !c.fitsGeneric(i, hk, s) {
				continue // "New" is not "New Creek" unless the text says Creek
			}
			fits := s.ctx == ctxWeak
			for _, k := range ctxKinds[s.ctx] {
				fits = fits || c.Lex.Entries[i].Kind == k
			}
			if !fits {
				continue
			}
			if sameWords(heard, c.Lex.Entries[i].Name, s.generic != "") {
				return nil, true
			}
			// the right letters, split or joined wrong ("John's Town")
			return &cand{e: i, sim: 1, score: 1.1}, false
		}
	}
	hasCommon := true // every word an ordinary word ("Willing" for Wheeling)
	for _, w := range sp {
		if !c.common(strings.ToLower(strings.Trim(w.s, "'’"))) {
			hasCommon = false
		}
	}
	var best, second *cand
	for _, i := range pool {
		e := &c.Lex.Entries[i]
		x := &c.Lex.idx[i]
		if s.ctx == ctxRiver {
			_, g := stem(e.Name)
			if g == "" || g != s.generic && !(s.generic == "lake" && g == "reservoir") {
				continue
			}
		}
		if s.ctx == ctxCounty && s.generic == "county" && e.Kind != KindCounty {
			continue
		}
		key, snd := x.full, x.fsound
		if s.generic != "" || e.Kind == KindCounty {
			key, snd = x.key, x.sound
		}
		if lk := len(key); lk < len(hk)/2-1 || lk > len(hk)*2+2 {
			continue
		}
		sim := similarity(hk, hs, key, snd)
		for _, v := range x.say {
			sim = max(sim, similarity(hk, hs, v[0], v[1]))
		}
		if sim < ctxMin[s.ctx]-0.08 {
			continue
		}
		cd := &cand{e: i, sim: sim, score: sim + c.prior(e, x.full, s.ctx)}
		if best == nil || cd.score > best.score {
			if best != nil && Key(c.Lex.Entries[best.e].Name) != Key(e.Name) {
				second = best
			}
			best = cd
		} else if Key(c.Lex.Entries[best.e].Name) != Key(e.Name) && (second == nil || cd.score > second.score) {
			second = cd
		}
	}
	if best == nil {
		return nil, false
	}
	need := ctxMin[s.ctx]
	if hasCommon {
		if s.ctx != ctxRound && s.ctx != ctxObs {
			return nil, false
		}
		need = max(need, 0.80)
	}
	be, bf := c.Lex.Entries[best.e], c.flagsOf(c.Lex.idx[best.e].full)
	switch {
	case (s.ctx == ctxRound || s.ctx == ctxObs) && be.Kind != KindObs && bf&flagObs == 0:
		need = max(need, 0.93) // the round-up reads observation sites; another town must be a very close match
	case s.ctx == ctxGauge && be.Kind != KindGauge && bf&flagGauge == 0:
		need = max(need, 0.93) // the river report reads NWS forecast points
	case s.ctx == ctxTowns && bf&flagZFP == 0:
		need = max(need, 0.85) // the zone header lists the zone forecast's towns
	case s.ctx == ctxTowns:
		need = max(need, 0.78)
	}
	if best.sim < need {
		return nil, false
	}
	if second != nil && best.score-second.score < 0.03 {
		return nil, false // two names fit about as well: leave it
	}
	return best, false
}

func (c *Corrector) flagsOf(full string) uint8 {
	f := c.flags[full]
	if c.Read != nil && c.Read(full) >= 2 {
		f |= flagObs | flagZFP | flagGauge
	}
	return f
}

// prior: what the slot expects, nearness and size.
func (c *Corrector) prior(e *Entry, full, ctx string) float64 {
	p := 0.0
	f := c.flagsOf(full)
	switch ctx {
	case ctxRound, ctxObs:
		if e.Kind == KindObs || f&flagObs != 0 {
			p += 0.10
		}
	case ctxTowns:
		if f&flagZFP != 0 {
			p += 0.08
		}
	case ctxGauge:
		if e.Kind == KindGauge || f&flagGauge != 0 {
			p += 0.08
		}
	case ctxRiver:
		if strings.Contains(e.Note, "gauge") {
			p += 0.06
		}
	case ctxCounty:
		if e.Kind == KindCounty {
			p += 0.03
		}
	}
	switch e.Kind {
	case KindLocal:
		p -= 0.02
	case KindStation:
		p -= 0.1
	}
	if e.Pop > 0 {
		p += 0.03 * min(1, math.Log10(1+float64(e.Pop))/5)
	}
	if e.Lat != 0 || e.Lon != 0 {
		p -= 0.06 * min(1, DistKm(c.Lat, c.Lon, e.Lat, e.Lon)/ctxKm[ctx])
	}
	return p
}

// builtinCommon: the broadcast's own words and English function words,
// never taken for a misheard name outside a round-up slot.
var builtinCommon = func() map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(`the a an and or but of to in on at by for from with near around about over under
	this that these those it its is was are were be been being has have had will would can could may might should
	today tonight tomorrow morning afternoon evening night overnight monday tuesday wednesday thursday friday saturday sunday
	high highs low lows temperature temperatures degrees dew point humidity relative wind winds calm variable light pressure
	inches rising falling steady north south east west northeast northwest southeast southwest mph miles hour
	sunny cloudy clear fair fog patchy frost rain showers snow thunderstorms mostly partly mainly becoming then chance percent
	upper lower mid teens twenties thirties forties fifties sixties seventies eighties nineties
	conditions synopsis forecast extended weather radio noaa national service hazardous expected time stage feet river report
	water climate summary yesterday normal record occurred precipitation fell monthly total sunrise sunset
	once again now taking look here is following counties including communities surrounding areas transmitter located
	power output watts operating frequency megahertz station broadcast high school school emergency management agency
	county city town lake mountain valley ridge fork run creek park hill hills grove spring springs mill mills`) {
		m[w] = true
	}
	return m
}()

// sameWords: heard reads as name already (case and punctuation aside).
func sameWords(heard, name string, stemmed bool) bool {
	if stemmed {
		name, _ = stem(name)
	}
	h := strings.Fields(letters(heard))
	for _, n := range []string{name, Spoken(name)} {
		if strings.Join(h, " ") == strings.Join(strings.Fields(letters(n)), " ") {
			return true
		}
	}
	return false
}

// Heard lists the names a (corrected) transcript reads in its place
// slots, as the lexicon spells them: what this transmitter talks about,
// for its whisper prompt.
func (c *Corrector) Heard(text string) []string {
	if c == nil || c.Lex == nil {
		return nil
	}
	c.prepare()
	var out []string
	seen := map[string]bool{}
	for _, s := range c.slots(text) {
		if s.ctx == ctxWeak {
			continue // only what the script puts in a place slot
		}
		for _, sp := range spans(wordsIn(text, s.a, s.b), s.anchor) {
			heard := text[sp[0].a:sp[len(sp)-1].b]
			for _, i := range c.Lex.by[Key(Spoken(heard))] {
				e := c.Lex.Entries[i]
				if !c.fitsGeneric(i, Key(Spoken(heard)), s) {
					continue
				}
				name := e.Name
				if g := genericOf(e.Name); s.generic != "" && e.Kind != KindCounty && g == "" {
					name += " " + strings.ToUpper(s.generic[:1]) + s.generic[1:]
				}
				if sameWords(heard, e.Name, s.generic != "") {
					if !seen[name] {
						seen[name] = true
						out = append(out, name)
					}
					break
				}
			}
		}
	}
	return out
}

// RoundUp lists, in order, the name each round-up slot of a transcript
// holds when it is spelled right ("" when not): what Between learns from.
func (c *Corrector) RoundUp(text string) []string {
	if c == nil || c.Lex == nil {
		return nil
	}
	c.prepare()
	type at struct {
		a    int
		name string
	}
	var out []at
	for _, s := range c.slots(text) {
		if s.ctx != ctxRound {
			continue
		}
		name := ""
		for _, sp := range allRuns(wordsIn(text, s.a, s.b)) {
			if n := c.knownName(text[sp[0].a:sp[len(sp)-1].b], s); n != "" {
				name = n
				break
			}
		}
		out = append(out, at{s.a, name})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].a < out[j].a })
	names := make([]string, len(out))
	for i, x := range out {
		names[i] = x.name
	}
	return names
}

// Order learns a transmitter's round-up order from its round-ups.
type Order struct {
	mu  sync.Mutex
	mid map[[2]string]map[string]int
}

// NewOrder starts empty.
func NewOrder() *Order { return &Order{mid: map[[2]string]map[string]int{}} }

// Learn adds one round-up (RoundUp's list): every run of three names read
// right.
func (o *Order) Learn(names []string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for i := 1; i+1 < len(names); i++ {
		a, b, c := names[i-1], names[i], names[i+1]
		if a == "" || b == "" || c == "" || a == b || b == c {
			continue
		}
		k := [2]string{a, c}
		if o.mid[k] == nil {
			o.mid[k] = map[string]int{}
		}
		o.mid[k][b]++
	}
}

// Between is the name read between prev and next at least twice and in
// at least four of five such round-ups; "" otherwise.
func (o *Order) Between(prev, next string) string {
	b, n, share := o.Strong(prev, next)
	if n < 2 || share < 0.8 {
		return ""
	}
	return b
}

// Strong is the name most often read between prev and next, how often,
// and its share of the round-ups that read anything there.
func (o *Order) Strong(prev, next string) (string, int, float64) {
	o.mu.Lock()
	defer o.mu.Unlock()
	m := o.mid[[2]string{prev, next}]
	best, n, all := "", 0, 0
	for b, k := range m {
		all += k
		if k > n || k == n && b < best {
			best, n = b, k
		}
	}
	if all == 0 {
		return "", 0, 0
	}
	return best, n, float64(n) / float64(all)
}

func genericOf(name string) string { _, g := stem(name); return g }

// fitsGeneric: entry i matches key k as itself, or by its stem when the
// text carries the same generic word ("Cheat" + River is Cheat River,
// "Hill" + River is not Hill Run).
func (c *Corrector) fitsGeneric(i int, k string, s slot) bool {
	x := c.Lex.idx[i]
	if x.full == k || Key(c.Lex.Entries[i].Name) == k {
		return true
	}
	g := genericOf(c.Lex.Entries[i].Name)
	return s.generic != "" && (g == s.generic || s.generic == "lake" && g == "reservoir")
}
