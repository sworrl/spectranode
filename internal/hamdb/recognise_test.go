package hamdb

import (
	"fmt"
	"math/rand"
	"testing"
)

// testList: the KD8FDD repeater, some named neighbours (including near
// misses of KD8FDD, so the ranker has to choose), and 2500 made-up
// licensees spread over 80 km, like the real list around Grafton WV.
func testList() []Licensee {
	l := []Licensee{
		{Call: "KD8FDD", DistKm: 8.5, Repeater: true},
		{Call: "KD8FBD", DistKm: 61},
		{Call: "KD8FDE", DistKm: 70},
		{Call: "K8LEB", DistKm: 33},
		{Call: "AF4SY", DistKm: 33},
		{Call: "N8XYZ", DistKm: 12},
		{Call: "KC8ABC", DistKm: 20},
		{Call: "W8MOC", DistKm: 40},
		{Call: "KE8TGV", DistKm: 25},
		{Call: "WV8ZZ", DistKm: 15},
		{Call: "W0ABC", DistKm: 50},
	}
	rng := rand.New(rand.NewSource(7))
	pre := []string{"K", "N", "W", "KA", "KB", "KC", "KD", "KE", "KF", "WA", "WB", "WD", "N8", "AB", "AC"}
	seen := map[string]bool{}
	for _, x := range l {
		seen[x.Call] = true
	}
	for len(l) < 2500 {
		p := pre[rng.Intn(len(pre))]
		if len(p) == 2 && p[1] == '8' {
			p = p[:1]
		}
		suf := ""
		for k := 0; k < 1+rng.Intn(3); k++ {
			suf += string(rune('A' + rng.Intn(26)))
		}
		d := "8"
		if rng.Intn(5) == 0 {
			d = fmt.Sprint(rng.Intn(10))
		}
		c := p + d + suf
		if seen[c] || !wellFormed(c) {
			continue
		}
		// keep the made-up ones off the test calls' near neighbours
		if c == "KD8FDB" || c == "KD8FED" || c == "KD8FTD" || c == "KD8FD" || c == "KD8DD" {
			continue
		}
		seen[c] = true
		l = append(l, Licensee{Call: c, DistKm: 5 + rng.Float64()*75})
	}
	return l
}

func words(text string, p float64) []Token {
	t := Tokens(text)
	for i := range t {
		t[i].P = p
	}
	return t
}

func first(ms []CallMatch, call string) (CallMatch, bool) {
	for _, m := range ms {
		if m.Call == call {
			return m, true
		}
	}
	return CallMatch{}, false
}

func TestRecogniseKD8FDD(t *testing.T) {
	r := NewRecogniser(testList())
	cases := []struct {
		name, text string
		p          float64 // word probability; -1 unknown
		call       string
		how        string
		min, max   float64
	}{
		{"written whole", "KD8FDD repeater, this is a test.", 0.9, "KD8FDD", "exact", 0.85, 1},
		{"phonetic", "kilo delta eight foxtrot delta delta", 0.9, "KD8FDD", "phonetic", 0.85, 1},
		{"split letters", "kd eight fdd", 0.8, "KD8FDD", "exact", 0.7, 1},
		{"split caps", "Thanks for the call, KD8 FDD.", 0.85, "KD8FDD", "exact", 0.8, 1},
		{"spelled", "K D 8 F D D", 0.85, "KD8FDD", "exact", 0.8, 1},
		{"hyphens", "This is K-D-8-F-D-D, Grafton.", 0.9, "KD8FDD", "exact", 0.8, 1},
		{"kilowatt and fox trot", "This is kilowatt delta 8 fox trot delta delta", 0.6, "KD8FDD", "phonetic", 0.6, 1},
		{"noisy E-set", "uh K B eight F T D", 0.4, "KD8FDD", "fuzzy", 0.4, 0.95},
		{"lost first letter", "the eight F D D", 0.35, "KD8FDD", "fuzzy", 0.3, 0.9},
		{"niner and alfa", "whiskey zero alfa bravo charlie", 0.85, "W0ABC", "phonetic", 0.8, 1},
		{"called station", "N8XYZ this is KC8ABC", 0.9, "KC8ABC", "exact", 0.85, 1},
		{"letter names", "kay dee eight eff dee dee", 0.8, "KD8FDD", "exact", 0.6, 1},
		{"no probabilities", "kilo delta 8 foxtrot delta delta", -1, "KD8FDD", "phonetic", 0.8, 1},
	}
	for _, c := range cases {
		ms := r.Recognise(words(c.text, c.p))
		m, ok := first(ms, c.call)
		if !ok {
			t.Errorf("%s: %q: %s not found in %+v", c.name, c.text, c.call, ms)
			continue
		}
		if m.How != c.how || m.Confidence < c.min || m.Confidence > c.max {
			t.Errorf("%s: %q: got %s %s %.2f (cost %.2f), want %s in [%.2f, %.2f]", c.name, c.text, m.Call, m.How, m.Confidence, m.Cost, c.how, c.min, c.max)
		}
		t.Logf("%-22s %-50q → %s %-8s %.2f role=%q heard=%q", c.name, c.text, m.Call, m.How, m.Confidence, m.Role, m.Heard)
	}
}

func TestRecogniseNearMissPrefersListedNeighbour(t *testing.T) {
	r := NewRecogniser(testList())
	// written exactly: KD8FBD is listed (61 km away) but one "ee" letter
	// off the repeater's call. Both are shown, KD8FBD exactly as heard.
	ms := r.Recognise(words("KD8FBD portable", 0.9))
	m, ok := first(ms, "KD8FBD")
	if !ok || m.How != "exact" || !m.Listed {
		t.Fatalf("exact listed neighbour: %+v", ms)
	}
	t.Logf("KD8FBD heard: %+v", ms)
	// a clean exact listed call that sounds like nothing else wins outright
	ms = r.Recognise(words("this is KE8TGV mobile", 0.9))
	if m, _ := first(ms, "KE8TGV"); m.Confidence < 0.8 || m.Role != "own" {
		t.Fatalf("KE8TGV: %+v", ms)
	}
	// clean phonetics for an unlisted KD8FTD: reported, unlisted, and not
	// pushed to KD8FDD (tango and delta don't sound alike)
	ms = r.Recognise(words("kilo delta eight foxtrot tango delta", 0.9))
	u, ok := first(ms, "KD8FTD")
	if !ok || u.Listed || u.Licensed {
		t.Fatalf("unlisted exact call: %+v", ms)
	}
	t.Logf("unlisted KD8FTD: %+v", ms)
	// the same, but the ULS says KD8FTD is licensed (far away): now it
	// holds its own against the repeater's call
	r.Lookup = func(c string) (bool, float64) { return c == "KD8FTD", 300 }
	ms = r.Recognise(words("kilo delta eight foxtrot tango delta", 0.9))
	if u, ok := first(ms, "KD8FTD"); !ok || !u.Licensed || u.Confidence < 0.25 {
		t.Fatalf("licensed KD8FTD: %+v", ms)
	}
	t.Logf("licensed KD8FTD: %+v", ms)
}

func TestRecogniseUnlistedLookup(t *testing.T) {
	r := NewRecogniser(testList())
	r.Lookup = func(c string) (bool, float64) { return c == "W1AW", 900 }
	ms := r.Recognise(words("W1AW, this is the ARRL bulletin station", 0.9))
	m, ok := first(ms, "W1AW")
	if !ok || m.Listed || !m.Licensed || m.Confidence < 0.3 {
		t.Fatalf("W1AW licensed elsewhere: %+v", ms)
	}
	ms = r.Recognise(words("this is K8QQQ", 0.9))
	m, ok = first(ms, "K8QQQ")
	if !ok || m.Licensed || m.Confidence > 0.6 {
		t.Fatalf("K8QQQ unknown: %+v", ms)
	}
	t.Logf("K8QQQ %+v", ms)
}

func TestRecogniseRoles(t *testing.T) {
	r := NewRecogniser(testList())
	ms := r.Recognise(words("N8XYZ this is KC8ABC, how copy", 0.9))
	a, _ := first(ms, "N8XYZ")
	b, _ := first(ms, "KC8ABC")
	if a.Role != "called" || b.Role != "own" {
		t.Fatalf("roles: %+v", ms)
	}
	ms = r.Recognise(words("kilo delta eight foxtrot delta delta repeater", 0.9))
	if m, _ := first(ms, "KD8FDD"); m.Role != "repeater" {
		t.Fatalf("repeater role: %+v", ms)
	}
	ms = r.Recognise(words("Good evening everybody, KE8TGV", 0.9))
	if m, _ := first(ms, "KE8TGV"); m.Role != "own" {
		t.Fatalf("closing call: %+v", ms)
	}
}

func TestRecogniseNoFalseCalls(t *testing.T) {
	r := NewRecogniser(testList())
	for _, text := range []string{
		"I have a 2 meter radio on 147.330 and the weather is fine.",
		"Are you there? See you at four for the net, too.",
		"Yeah, I'll be over at 8 tomorrow with a 2 by 4.",
		"Copy that, the net starts at 9 pm on the 147 machine.",
		"Thank you.",
		"Roger, five by nine, good signal into Fairmont.",
		"You know, I was up on I 79 near exit 132 this morning.",
	} {
		for _, p := range []float64{0.9, 0.3} {
			if ms := r.Recognise(words(text, p)); len(ms) > 0 {
				for _, m := range ms {
					if m.Listed {
						t.Errorf("%q (p=%.1f): invented %+v", text, p, m)
					}
				}
			}
		}
	}
}

func TestRecogniseTwoCallsInOneRun(t *testing.T) {
	r := NewRecogniser(testList())
	ms := r.Recognise(words("KC8ABC N8XYZ", 0.9))
	if _, ok := first(ms, "KC8ABC"); !ok {
		t.Fatalf("%+v", ms)
	}
	if _, ok := first(ms, "N8XYZ"); !ok {
		t.Fatalf("%+v", ms)
	}
}

func TestRecogniseLowProbabilityLowersConfidence(t *testing.T) {
	r := NewRecogniser(testList())
	hi, _ := first(r.Recognise(words("K D 8 F D D", 0.95)), "KD8FDD")
	lo, _ := first(r.Recognise(words("K D 8 F D D", 0.2)), "KD8FDD")
	if !(hi.Confidence > lo.Confidence) {
		t.Fatalf("hi %.2f lo %.2f", hi.Confidence, lo.Confidence)
	}
}

func TestTokensFromPieces(t *testing.T) {
	toks := TokensFromPieces([]string{"[_BEG_]", " K", "D", "8", " F", "DD", " this", " is"}, []float64{1, 0.9, 0.5, 0.8, 0.7, 0.6, 0.99, 0.99}, []float64{0, 0.1, 0.2, 0.3, 0.5, 0.6, 1, 1.2})
	if len(toks) != 4 || toks[0].Text != "KD8" || toks[0].P != 0.5 || toks[0].At != 0.1 || toks[1].Text != "FDD" || toks[1].P != 0.6 {
		t.Fatalf("%+v", toks)
	}
}

func BenchmarkRecognise(b *testing.B) {
	r := NewRecogniser(testList())
	toks := words("KD8FDD this is kilowatt delta 8 fox trot delta delta, good evening, N8XYZ clear", 0.6)
	for i := 0; i < b.N; i++ {
		r.Recognise(toks)
	}
}
