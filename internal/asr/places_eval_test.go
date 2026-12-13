package asr

// Place-name evaluation on the station's own NOAA Weather Radio
// transcripts, run by hand (skipped otherwise):
//
//	SN_ASR_EVAL=/data          scanner data dir (scanner/hits.jsonl, scanner/audio)
//	SN_PLACES=/lexicon.json.zst  the place lexicon (internal/places)
//	SN_WHISPER, SN_ASR_CACHE   for TestRealPlacesPrompt (re-transcribes clips)
//	SN_ASR_WAVDIR              decoded copies of clips since compressed to FLAC
//
// Ground truth: testdata/nwr-place-labels.txt, hand labels of every
// misheard name in the stored transcripts ("Clark's Berg => Clarksburg").
// The reference for a transcript is the transcript with those labels
// applied; the scored words are the true names (@names), and a name is
// right when the aligned word of the hypothesis is the same word.

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sworrl/spectranode/internal/places"
	"github.com/sworrl/spectranode/internal/wx"
)

type placeLabels struct {
	rules [][2]string // longest first
	names map[string]bool
}

func loadPlaceLabels(t *testing.T) placeLabels {
	f, err := os.Open("testdata/nwr-place-labels.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	pl := placeLabels{names: map[string]bool{}}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		l := strings.TrimSpace(sc.Text())
		switch {
		case l == "" || strings.HasPrefix(l, "#"):
		case strings.HasPrefix(l, "@names "):
			for _, w := range Words(strings.TrimPrefix(l, "@names ")) {
				pl.names[w] = true
			}
		default:
			a, b, ok := strings.Cut(l, " => ")
			if ok {
				pl.rules = append(pl.rules, [2]string{a, b})
			}
		}
	}
	sort.SliceStable(pl.rules, func(i, j int) bool { return len(pl.rules[i][0]) > len(pl.rules[j][0]) })
	return pl
}

// reference applies the labels to a raw transcript.
func (pl placeLabels) reference(raw string) string {
	// one pass, longest phrase first, never relabelling labelled text
	type hit struct {
		a, b int
		to   string
	}
	var hs []hit
	for _, r := range pl.rules {
		for i := 0; ; {
			j := strings.Index(raw[i:], r[0])
			if j < 0 {
				break
			}
			a, b := i+j, i+j+len(r[0])
			free := true
			for _, h := range hs {
				if a < h.b && h.a < b {
					free = false
				}
			}
			if free {
				hs = append(hs, hit{a, b, r[1]})
			}
			i = b
		}
	}
	sort.Slice(hs, func(i, j int) bool { return hs[i].a < hs[j].a })
	var sb strings.Builder
	pos := 0
	for _, h := range hs {
		sb.WriteString(raw[pos:h.a])
		sb.WriteString(h.to)
		pos = h.b
	}
	sb.WriteString(raw[pos:])
	return sb.String()
}

type placeScore struct {
	names, wrong int // name words in the reference, those not right in the hypothesis
	other        int // word errors elsewhere (not on a name word)
}

// scorePlaces aligns hyp to ref and counts the name words not right, and
// the other word errors (a correction that damages ordinary words shows
// there).
func (pl placeLabels) scorePlaces(ref, hyp, _ string) (placeScore, []string) {
	var s placeScore
	rw := Words(ref)
	_, ops := Align(rw, Words(hyp))
	var bad []string
	for _, o := range ops {
		if o.Ref != "" && pl.names[o.Ref] {
			s.names++
			if o.Hyp != o.Ref {
				s.wrong++
				bad = append(bad, o.Ref+"→"+o.Hyp)
			}
		}
	}
	for _, o := range ops {
		if o.Ref != o.Hyp && !(o.Ref != "" && pl.names[o.Ref]) {
			s.other++
		}
	}
	return s, bad
}

func loadLexicon(t *testing.T) *places.Lexicon {
	p := os.Getenv("SN_PLACES")
	if p == "" {
		t.Skip("set SN_PLACES to the place lexicon")
	}
	l, err := places.Load(p)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// transmitter positions (NWS station list, as the frequency database has them)
var evalTx = map[int64][2]float64{162475000: {39.6084, -79.9878}, 162450000: {39.1456, -79.5766}}

type fullHit struct {
	evalHit
	Raw string `json:"transcript_raw"`
}

func loadFullHits(t *testing.T, dir string) []fullHit {
	f, err := os.Open(filepath.Join(dir, "scanner", "hits.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	by := map[string]int{}
	var out []fullHit
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var h fullHit
		if json.Unmarshal(sc.Bytes(), &h) != nil {
			continue
		}
		if i, ok := by[h.ID]; ok {
			out[i] = h
			continue
		}
		by[h.ID] = len(out)
		out = append(out, h)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Start.Before(out[j].Start) })
	return out
}

func rawOf(h fullHit) string {
	if h.Raw != "" {
		return h.Raw
	}
	return h.Transcript
}

// reads: per corrector, the names its transmitter was heard reading right
var (
	reads  = map[*places.Corrector]map[string]int{}
	orders = map[*places.Corrector]*places.Order{}
)

// learn counts the names a transcript reads right (before correction), as
// the live scanner does after each one.
func learn(c *places.Corrector, shownText string) {
	for _, n := range c.Heard(shownText) {
		reads[c][places.Key(places.Spoken(n))]++
	}
	orders[c].Learn(c.RoundUp(shownText))
}

func correctors(lex *places.Lexicon, hits []fullHit) (map[int64]*places.Corrector, *places.Vocab) {
	v := places.NewVocab()
	for _, h := range hits {
		v.Learn(rawOf(h))
	}
	cs := map[int64]*places.Corrector{}
	for f, p := range evalTx {
		read, ord := map[string]int{}, places.NewOrder()
		cs[f] = &places.Corrector{Lex: lex, Lat: p[0], Lon: p[1], Common: v.Common, Read: func(k string) int { return read[k] }, Between: ord.Between, Strong: ord.Strong}
		reads[cs[f]], orders[cs[f]] = read, ord
	}
	return cs, v
}

// shown is the live pipeline's text before this change: call sign and NWR
// wording fixes.
func shown(raw string) string {
	s, _ := Callsigns(raw, []string{"KWN35", "KXI73"})
	return wx.Normalize(s)
}

// Every stored NWR transcript: place errors before and after correction.
func TestRealPlaces(t *testing.T) {
	dir := os.Getenv("SN_ASR_EVAL")
	if dir == "" {
		t.Skip("set SN_ASR_EVAL")
	}
	lex := loadLexicon(t)
	pl := loadPlaceLabels(t)
	hits := loadFullHits(t, dir)
	cs, _ := correctors(lex, hits)
	type tot struct{ raw, shown, fixed placeScore }
	totals := map[string]*tot{}
	changes := map[string]int{}
	left := map[string]int{} // name errors after correction
	var badFix []string
	n := 0
	for _, h := range hits {
		if h.Category != "nwr" || rawOf(h) == "" || cs[h.FreqHz] == nil {
			continue
		}
		n++
		raw := rawOf(h)
		ref := pl.reference(raw)
		sh := shown(raw)
		fixed, ch := cs[h.FreqHz].Correct(sh) // with what was heard before this one only
		learn(cs[h.FreqHz], sh)
		for _, c := range ch {
			changes[fmt.Sprintf("%-11s %q → %q", c.Context, c.From, c.To)]++
		}
		a, _ := pl.scorePlaces(ref, raw, "")
		b, _ := pl.scorePlaces(ref, sh, raw)
		c, bad := pl.scorePlaces(ref, fixed, sh)
		for _, b := range bad {
			left[b]++
		}
		if c.other > b.other {
			badFix = append(badFix, fmt.Sprintf("%s: other errors %d → %d %v %+v", h.ID, b.other, c.other, bad, ch))
		}
		for _, k := range []string{"all", fmt.Sprintf("%d", h.FreqHz/1000)} {
			x := totals[k]
			if x == nil {
				x = &tot{}
				totals[k] = x
			}
			x.raw.names, x.raw.wrong = x.raw.names+a.names, x.raw.wrong+a.wrong
			x.raw.other += a.other
			x.shown.names, x.shown.wrong, x.shown.other = x.shown.names+b.names, x.shown.wrong+b.wrong, x.shown.other+b.other
			x.fixed.names, x.fixed.wrong, x.fixed.other = x.fixed.names+c.names, x.fixed.wrong+c.wrong, x.fixed.other+c.other
		}
	}
	t.Logf("%d NWR transcripts", n)
	keys := make([]string, 0, len(totals))
	for k := range totals {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	pct := func(s placeScore) string {
		return fmt.Sprintf("%5.1f%% (%d/%d)", 100*float64(s.wrong)/float64(max(s.names, 1)), s.wrong, s.names)
	}
	for _, k := range keys {
		x := totals[k]
		t.Logf("place-name error %-6s raw %s | shown today %s | + lexicon %s; other word errors %d / %d / %d", k, pct(x.raw), pct(x.shown), pct(x.fixed),
			x.raw.other, x.shown.other, x.fixed.other)
	}
	type kv struct {
		k string
		v int
	}
	var top []kv
	for k, v := range changes {
		top = append(top, kv{k, v})
	}
	sort.Slice(top, func(i, j int) bool { return top[i].v > top[j].v || top[i].v == top[j].v && top[i].k < top[j].k })
	for _, x := range top {
		t.Logf("  ×%-3d %s", x.v, x.k)
	}
	for _, b := range badFix {
		t.Logf("  MORE OTHER ERRORS %s", b)
	}
	top = top[:0]
	for k, v := range left {
		top = append(top, kv{k, v})
	}
	sort.Slice(top, func(i, j int) bool { return top[i].v > top[j].v || top[i].v == top[j].v && top[i].k < top[j].k })
	var sb strings.Builder
	for _, x := range top {
		fmt.Fprintf(&sb, "%s×%d  ", x.k, x.v)
	}
	t.Logf("name errors left: %s", sb.String())
}

// The names-only whisper prompt, on stored KWN35 clips that read names:
// place errors and the words around them, with and without the prompt.
func TestRealPlacesPrompt(t *testing.T) {
	dir, wurl, cache := os.Getenv("SN_ASR_EVAL"), os.Getenv("SN_WHISPER"), os.Getenv("SN_ASR_CACHE")
	if dir == "" || wurl == "" || cache == "" {
		t.Skip("set SN_ASR_EVAL, SN_WHISPER, SN_ASR_CACHE")
	}
	lex := loadLexicon(t)
	pl := loadPlaceLabels(t)
	hits := loadFullHits(t, dir)
	cs, _ := correctors(lex, hits)
	audio := filepath.Join(dir, "scanner", "audio")
	var clips []fullHit
	for _, h := range hits {
		if h.FreqHz != 162475000 || rawOf(h) == "" || h.DurationS > 125 || !clipAvailable(audio, cache, h.evalHit) {
			continue
		}
		if s, _ := pl.scorePlaces(pl.reference(rawOf(h)), rawOf(h), ""); s.names >= 3 {
			clips = append(clips, h)
		}
	}
	nWant := 30
	if v, err := strconv.Atoi(os.Getenv("SN_ASR_N")); err == nil {
		nWant = v
	}
	if len(clips) > nWant {
		var pick []fullHit
		for i := 0; i < nWant; i++ {
			pick = append(pick, clips[i*len(clips)/nWant])
		}
		clips = pick
	}
	// the prompt: names heard on KWN35 in the stored transcripts, then the
	// lexicon's for its position
	heard := map[string]int{}
	for _, h := range hits {
		if h.FreqHz == 162475000 && rawOf(h) != "" {
			sh := shown(rawOf(h))
			for _, n := range cs[162475000].Heard(sh) {
				heard[n]++
			}
			learn(cs[162475000], sh)
		}
	}
	names := lex.PromptNames(39.6084, -79.9878, 80, heard)
	pr := NWRNamesPrompt(names)
	t.Logf("%d clips; prompt (%d words): %s", len(clips), len(strings.Fields(pr)), pr)
	os.WriteFile(filepath.Join(cache, "names-prompt.txt"), []byte(pr), 0o644)
	vs := []variant{{name: "base", raw: true}, {name: "names", raw: true, req: Request{Prompt: pr}}}
	c := &Client{URL: wurl, HTTP: &http.Client{Timeout: 10 * time.Minute}}
	type acc struct{ raw, fixed placeScore }
	tot := map[string]*acc{}
	for _, v := range vs {
		tot[v.name] = &acc{}
	}
	for _, h := range clips {
		ref := pl.reference(rawOf(h))
		for _, v := range vs {
			r, err := whisperCached(context.Background(), c, cache, v, h.ID, filepath.Join(audio, h.Audio))
			if err != nil {
				t.Fatalf("%s %s: %v", v.name, h.ID, err)
			}
			txt, _ := Filter(r, DefaultThresholds)
			sh := shown(txt)
			fx, _ := cs[162475000].Correct(sh)
			a, _ := pl.scorePlaces(ref, sh, "")
			b, _ := pl.scorePlaces(ref, fx, "")
			x := tot[v.name]
			x.raw.names, x.raw.wrong = x.raw.names+a.names, x.raw.wrong+a.wrong
			x.fixed.names, x.fixed.wrong = x.fixed.names+b.names, x.fixed.wrong+b.wrong
		}
	}
	for _, v := range vs {
		x := tot[v.name]
		t.Logf("%-6s place-name error: shown %5.1f%% (%d/%d), + lexicon %5.1f%% (%d/%d)", v.name,
			100*float64(x.raw.wrong)/float64(max(x.raw.names, 1)), x.raw.wrong, x.raw.names,
			100*float64(x.fixed.wrong)/float64(max(x.fixed.names, 1)), x.fixed.wrong, x.fixed.names)
	}
}
