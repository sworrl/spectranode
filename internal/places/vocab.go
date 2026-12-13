package places

import (
	"math"
	"sort"
	"strings"
	"sync"
	"unicode"
)

// Vocab learns the station's ordinary words from its own transcripts:
// a word whisper writes in lower case in the middle of a sentence is an
// ordinary word, not a name. (A name spelled right is never changed, so
// whisper's odd lower-case "fairmont" does no harm here.)
type Vocab struct {
	mu sync.Mutex
	n  map[string]int
}

// NewVocab starts an empty vocabulary.
func NewVocab() *Vocab { return &Vocab{n: map[string]int{}} }

// Learn counts the lower-case mid-sentence words of a transcript.
func (v *Vocab) Learn(text string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	start := true
	for _, w := range strings.Fields(text) {
		t := strings.TrimFunc(w, func(r rune) bool { return !unicode.IsLetter(r) && r != '\'' })
		if t != "" && !start && unicode.IsLower([]rune(t)[0]) {
			v.n[strings.ToLower(t)]++
		}
		start = strings.ContainsAny(w[len(w)-1:], ".?!")
	}
}

// Common reports a word seen at least twice in lower case.
func (v *Vocab) Common(w string) bool {
	if v == nil {
		return false
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.n[strings.ToLower(w)] >= 2
}

// PromptNames are the names most likely on a transmitter at (lat, lon),
// most likely first, at most n: its zones' counties and listed towns,
// the round-up's observation sites, then river gauges and their rivers.
//
// heard counts the names already heard on this transmitter (Heard over
// its past transcripts); those NWR reads every cycle come first, most
// often heard first.
func (l *Lexicon) PromptNames(lat, lon float64, n int, heard map[string]int) []string {
	if l == nil {
		return nil
	}
	type sc struct {
		name string
		s    float64
	}
	var all []sc
	top := 0
	for _, k := range heard {
		top = max(top, k)
	}
	for name, k := range heard {
		// read every cycle: three times at least, and a twentieth as often
		// as the most read (a misheard word that is a real town, "Alton"
		// for Altoona, is heard now and then)
		if k >= 3 && k*20 >= top {
			all = append(all, sc{name, 10 + math.Log10(float64(k))})
		}
	}
	for _, e := range l.Entries {
		if e.Lat == 0 && e.Lon == 0 {
			continue
		}
		d := DistKm(lat, lon, e.Lat, e.Lon)
		var s float64
		switch {
		case e.Kind == KindCounty && d < 60:
			s = 3 - d/60
		case strings.Contains(e.Note, "zfp") && d < 60:
			s = 2.8 - d/60
		case e.Kind == KindObs && d < 330:
			s = 2.5 - d/330
		case e.Kind == KindGauge && d < 90:
			s = 1.6 - d/90
		case e.Kind == KindWater && strings.Contains(e.Note, "gauge") && d < 90:
			s = 1.5 - d/90
		case e.Kind == KindCity && d < 40 && e.Pop >= 1500:
			s = 1 + math.Log10(float64(e.Pop))/10 - d/40
		default:
			continue
		}
		all = append(all, sc{Spoken(e.Name), s})
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].s > all[j].s })
	seen := map[string]bool{}
	var out []string
	for _, x := range all {
		k := Key(x.name)
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, x.name)
		if len(out) == n {
			break
		}
	}
	return out
}
