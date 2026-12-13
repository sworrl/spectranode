package wx

import (
	"crypto/sha1"
	"encoding/hex"
	"sort"
	"strings"
	"sync"
	"time"
)

// Entry is one coalesced piece of what was heard: a sentence, with every
// later hearing of the same words (NWR repeats its script every few
// minutes) folded into its count.
type Entry struct {
	ID         string    `json:"id"`
	FreqHz     int64     `json:"freq_hz"`
	Name       string    `json:"name,omitempty"`
	Category   string    `json:"category,omitempty"`
	Kind       string    `json:"kind"`
	Text       string    `json:"text"`
	Count      int       `json:"count"`
	FirstHeard time.Time `json:"first_heard"`
	LastHeard  time.Time `json:"last_heard"`
	Sources    []string  `json:"sources"` // transcript (hit) ids, newest last, capped
	Partial    bool      `json:"partial,omitempty"`
	Orig       string    `json:"orig_text,omitempty"` // the words as first transcribed, when corrected since
	key        string
	words      map[string]bool
}

// Codex keeps the entries in the order they were first heard.
type Codex struct {
	mu      sync.Mutex
	entries []*Entry           // by FirstHeard
	byFreq  map[int64][]*Entry // recent entries per channel, for matching
	done    map[string]bool    // transcripts already folded in
	order   []string
	dirty   bool
}

const (
	maxSources = 12
	recentPer  = 400 // entries per channel considered when matching
	maxDone    = 20000
)

func NewCodex() *Codex { return &Codex{byFreq: map[int64][]*Entry{}, done: map[string]bool{}} }

// Line is one transcript to add.
type Line struct {
	ID       string
	Start    time.Time
	FreqHz   int64
	Name     string
	Category string
	Text     string
}

// Add folds one transcript in (once per id). NWR transcripts should be
// passed already parsed so their sentences carry product kinds.
func (c *Codex) Add(l Line, sents []Sentence) bool {
	added, _, _ := c.AddCount(l, sents)
	return added
}

// AddCount is Add that also says how many of the transcript's sentences
// were new to the codex: the novelty of what was heard.
func (c *Codex) AddCount(l Line, sents []Sentence) (added bool, fresh, total int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.done[l.ID] {
		return false, 0, 0
	}
	c.done[l.ID] = true
	c.order = append(c.order, l.ID)
	if len(c.order) > maxDone {
		for _, id := range c.order[:len(c.order)-maxDone] {
			delete(c.done, id)
		}
		c.order = append([]string(nil), c.order[len(c.order)-maxDone:]...)
	}
	if sents == nil {
		for _, m := range reSent.FindAllString(l.Text, -1) {
			if s := strings.TrimSpace(m); len(s) > 2 {
				sents = append(sents, Sentence{Text: s, Kind: "speech"})
			}
		}
	}
	// A short exchange (aviation, GMRS) stays one entry; a long broadcast
	// is split by sentence.
	if l.Category != "nwr" && len(l.Text) < 400 {
		t := strings.TrimSpace(l.Text)
		if t == "" {
			return false, 0, 0
		}
		sents = []Sentence{{Text: t, Kind: "speech"}}
	}
	before := len(c.entries)
	for _, s := range sents {
		c.addSentence(l, s)
	}
	c.dirty = true
	return true, len(c.entries) - before, len(sents)
}

func words(s string) map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(strings.ToLower(s)) {
		w = strings.Trim(w, ".,;:?!'\"")
		if w != "" {
			m[w] = true
		}
	}
	return m
}

func canon(s string) string {
	return strings.Join(strings.Fields(strings.ToLower(strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == ' ' {
			return r
		}
		return ' '
	}, s))), " ")
}

func jaccard(a, b map[string]bool) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	n := 0
	for w := range a {
		if b[w] {
			n++
		}
	}
	return float64(n) / float64(len(a)+len(b)-n)
}

// fragment is a clip-boundary scrap ("60s.", "Sunny.") with nothing to say
// on its own.
func fragment(text string, partial bool) bool {
	n := len(strings.Fields(text))
	return n < 2 || (partial && n < 4)
}

func (c *Codex) addSentence(l Line, s Sentence) {
	k := canon(s.Text)
	if len(k) < 3 || (l.Category == "nwr" && fragment(s.Text, s.Partial)) {
		return
	}
	ws := words(s.Text)
	var match *Entry
	for _, e := range c.byFreq[l.FreqHz] {
		switch {
		case e.key == k:
		case (s.Partial || e.Partial) && len(k) >= 12 && (strings.Contains(e.key, k) || strings.Contains(k, e.key)):
		case len(ws) >= 6 && jaccard(ws, e.words) >= 0.8:
		default:
			continue
		}
		match = e
		break
	}
	if match == nil {
		h := sha1.Sum([]byte(l.ID + "|" + k))
		e := &Entry{ID: hex.EncodeToString(h[:8]), FreqHz: l.FreqHz, Name: l.Name, Category: l.Category, Kind: s.Kind,
			Text: s.Text, Count: 1, FirstHeard: l.Start, LastHeard: l.Start, Sources: []string{l.ID}, Partial: s.Partial, key: k, words: ws}
		i := sort.Search(len(c.entries), func(i int) bool { return c.entries[i].FirstHeard.After(l.Start) })
		c.entries = append(c.entries, nil)
		copy(c.entries[i+1:], c.entries[i:])
		c.entries[i] = e
		rf := append(c.byFreq[l.FreqHz], e)
		if len(rf) > recentPer {
			rf = rf[len(rf)-recentPer:]
		}
		c.byFreq[l.FreqHz] = rf
		return
	}
	match.Count++
	if l.Start.Before(match.FirstHeard) {
		match.FirstHeard = l.Start
	}
	if l.Start.After(match.LastHeard) {
		match.LastHeard = l.Start
	}
	// Keep the most complete wording.
	if (match.Partial && !s.Partial) || (match.Partial == s.Partial && len(s.Text) > len(match.Text)) {
		match.Text, match.key, match.words, match.Partial = s.Text, k, ws, s.Partial
	}
	if match.Kind == "other" || match.Kind == "speech" {
		match.Kind = s.Kind
	}
	match.Sources = append(match.Sources, l.ID)
	if len(match.Sources) > maxSources {
		match.Sources = match.Sources[len(match.Sources)-maxSources:]
	}
}

// Query selects entries.
type Query struct {
	Before, After time.Time // by first heard
	Limit         int
	Text          string
	FreqHz        int64
	Category      string
	Kind          string
}

// Find returns entries newest first.
func (c *Codex) Find(q Query) []Entry {
	c.mu.Lock()
	defer c.mu.Unlock()
	if q.Limit <= 0 || q.Limit > 500 {
		q.Limit = 100
	}
	needle := strings.ToLower(q.Text)
	var out []Entry
	for i := len(c.entries) - 1; i >= 0 && len(out) < q.Limit; i-- {
		e := c.entries[i]
		if !q.Before.IsZero() && !e.FirstHeard.Before(q.Before) {
			continue
		}
		if !q.After.IsZero() && !e.FirstHeard.After(q.After) {
			break
		}
		if e.Category == "nwr" && fragment(e.Text, e.Partial) {
			continue // saved before scraps were filtered out
		}
		if q.FreqHz != 0 && e.FreqHz != q.FreqHz || q.Category != "" && e.Category != q.Category || q.Kind != "" && e.Kind != q.Kind {
			continue
		}
		if needle != "" && !strings.Contains(strings.ToLower(e.Text), needle) && !strings.Contains(strings.ToLower(e.Name), needle) {
			continue
		}
		out = append(out, *e)
	}
	return out
}

// Snapshot is the persisted form.
type Snapshot struct {
	Entries []*Entry `json:"entries"`
	Done    []string `json:"done"`
}

// Snapshot returns a copy for saving, and whether anything changed since
// the last one.
func (c *Codex) Snapshot() (Snapshot, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	d := c.dirty
	c.dirty = false
	es := make([]*Entry, len(c.entries))
	for i, e := range c.entries {
		cp := *e
		es[i] = &cp
	}
	return Snapshot{Entries: es, Done: append([]string(nil), c.order...)}, d
}

// Restore loads a saved snapshot.
func (c *Codex) Restore(s Snapshot) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries = s.Entries
	sort.SliceStable(c.entries, func(i, j int) bool { return c.entries[i].FirstHeard.Before(c.entries[j].FirstHeard) })
	c.byFreq = map[int64][]*Entry{}
	for _, e := range c.entries {
		e.key, e.words = canon(e.Text), words(e.Text)
		rf := append(c.byFreq[e.FreqHz], e)
		if len(rf) > recentPer {
			rf = rf[1:]
		}
		c.byFreq[e.FreqHz] = rf
	}
	c.done, c.order = map[string]bool{}, s.Done
	for _, id := range s.Done {
		c.done[id] = true
	}
}

// Rewrite corrects the text of a category's entries with fix (place names
// set right after the fact); each entry keeps its first wording in Orig.
// It returns how many changed.
func (c *Codex) Rewrite(category string, fix func(freqHz int64, text string) string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, e := range c.entries {
		if e.Category != category {
			continue
		}
		src := e.Text
		if e.Orig != "" {
			src = e.Orig
		}
		t := fix(e.FreqHz, src)
		if t == e.Text {
			continue
		}
		if e.Orig == "" {
			e.Orig = e.Text
		}
		if t == e.Orig {
			e.Orig = ""
		}
		e.Text, e.key, e.words = t, canon(t), words(t)
		n++
	}
	if n > 0 {
		c.dirty = true
	}
	return n
}
