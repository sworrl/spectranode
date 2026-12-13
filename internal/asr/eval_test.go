package asr

// Real-clip evaluation, run by hand on the station (skipped otherwise):
//
//	SN_ASR_EVAL=/data            scanner data dir (scanner/hits.jsonl, scanner/audio)
//	SN_ASR_REF=/ref              NWS zone forecasts: wvz509-<issued RFC3339>.txt
//	SN_WHISPER=http://host:8178  whisper.cpp server
//	SN_ASR_CACHE=/cache          whisper replies, per variant and clip
//	SN_ASR_N=80                  speech clips to use
//	SN_ASR_VARIANTS=base,deemph  which variants to run (default: all)
//
// Ground truth: NOAA Weather Radio's synthetic voice reads the NWS zone
// forecast (ZFP) for Monongalia (WVZ509) nearly word for word. Each clip
// is matched to the forecast issued before it that it aligns with best,
// the scored stretch of forecast is the union of what any variant
// aligned to, and every variant is scored on that same stretch.

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sworrl/spectranode/internal/wx"
)

type evalHit struct {
	ID         string    `json:"id"`
	Start      time.Time `json:"start"`
	FreqHz     int64     `json:"freq_hz"`
	Category   string    `json:"category"`
	DurationS  float64   `json:"duration_s"`
	Audio      string    `json:"audio"`
	Transcript string    `json:"transcript"`
	Digital    *struct {
		Family string `json:"family"`
	} `json:"digital"`
}

type evalRef struct {
	issued time.Time
	words  []string
}

type variant struct {
	name string
	prep Prep
	req  Request
	raw  bool // send the stored file untouched (the live pipeline)
}

func variants() []variant {
	pr := NWRPrompt("KWN35", []string{"Morgantown", "Fairmont"})
	vs := []variant{
		{name: "base", raw: true},
		{name: "deemph", prep: Prep{DeemphUS: 750, HighPassHz: 250}},
		{name: "prompt", raw: true, req: Request{Prompt: pr}},
		{name: "deemph+prompt", prep: Prep{DeemphUS: 750, HighPassHz: 250}, req: Request{Prompt: pr}},
		{name: "logmmse", prep: Prep{Enhance: true}},
		{name: "beam5", raw: true, req: Request{BeamSize: 5}},
	}
	// the names-only prompt (TestRealPlacesPrompt writes it): SN_ASR_NAMES_PROMPT=file
	if f := os.Getenv("SN_ASR_NAMES_PROMPT"); f != "" {
		if b, err := os.ReadFile(f); err == nil {
			vs = append(vs, variant{name: "names", raw: true, req: Request{Prompt: strings.TrimSpace(string(b))}})
		}
	}
	return vs
}

func loadHits(t *testing.T, dir string) map[string]evalHit {
	f, err := os.Open(filepath.Join(dir, "scanner", "hits.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	out := map[string]evalHit{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var h evalHit
		if json.Unmarshal(sc.Bytes(), &h) == nil {
			out[h.ID] = h
		}
	}
	return out
}

var periodRe = regexp.MustCompile(`\.([A-Z][A-Z ]+)\.\.\.`)

func loadRefs(t *testing.T, dir string) []evalRef {
	fs, _ := filepath.Glob(filepath.Join(dir, "wvz509-*.txt"))
	var out []evalRef
	for _, f := range fs {
		ts := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(f), "wvz509-"), ".txt")
		at, err := time.Parse(time.RFC3339, ts)
		if err != nil {
			continue
		}
		b, _ := os.ReadFile(f)
		lines := strings.Split(string(b), "\n")
		var body []string
		on := false
		for _, l := range lines {
			if strings.HasPrefix(l, ".") && strings.Contains(l, "...") {
				on = true
			}
			if strings.HasPrefix(l, "$$") {
				break
			}
			if on {
				body = append(body, l)
			}
		}
		text := periodRe.ReplaceAllString(strings.Join(body, " "), " For $1, ")
		out = append(out, evalRef{at, Words(text)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].issued.Before(out[j].issued) })
	return out
}

// selectVariants: the variants whose cache defines the clip set
// (SN_ASR_SELECT=base,deemph), so a new variant runs on the same clips.
func selectVariants(vs []variant) []variant {
	sel := os.Getenv("SN_ASR_SELECT")
	if sel == "" {
		return vs
	}
	var out []variant
	for _, v := range variants() {
		if strings.Contains(","+sel+",", ","+v.name+",") {
			out = append(out, v)
		}
	}
	return out
}

// cachedAll: every variant's reply is cached (SN_ASR_CACHED_ONLY rescoring).
func cachedAll(cache string, vs []variant, id string) bool {
	for _, v := range vs {
		if _, err := os.Stat(filepath.Join(cache, v.name, id+".json")); err != nil {
			return false
		}
	}
	return true
}

// clipAvailable: the stored WAV is there, or whisper's reply is already
// cached (the lossless job turns kept WAVs into FLAC over time; the clip
// set must not change under a rerun).
func clipAvailable(audio, cache string, h evalHit) bool {
	if _, err := os.Stat(filepath.Join(cache, "base", h.ID+".json")); err == nil {
		return true
	}
	if d := os.Getenv("SN_ASR_WAVDIR"); d != "" {
		if _, err := os.Stat(filepath.Join(d, h.ID+".wav")); err == nil {
			return true
		}
	}
	if !strings.HasSuffix(h.Audio, ".wav") {
		return false
	}
	_, err := os.Stat(filepath.Join(audio, h.Audio))
	return err == nil
}

// whisperCached runs one variant on one clip, caching the reply.
func whisperCached(ctx context.Context, c *Client, cache string, v variant, id string, wavPath string) (Result, error) {
	cf := filepath.Join(cache, v.name, id+".json")
	wavPath = strings.TrimSuffix(wavPath, ".flac")
	if !strings.HasSuffix(wavPath, ".wav") {
		wavPath += ".wav"
	}
	if b, err := os.ReadFile(cf); err == nil {
		var r Result
		if json.Unmarshal(b, &r) == nil {
			return r, nil
		}
	}
	raw, err := os.ReadFile(wavPath)
	if err != nil && os.Getenv("SN_ASR_WAVDIR") != "" { // converted to FLAC since: a decoded copy
		raw, err = os.ReadFile(filepath.Join(os.Getenv("SN_ASR_WAVDIR"), filepath.Base(wavPath)))
	}
	if err != nil {
		return Result{}, err
	}
	politeWait(ctx)
	body := raw
	if !v.raw {
		x, rate, err := DecodeWAV(raw)
		if err != nil {
			return Result{}, err
		}
		body = EncodeWAV(v.prep.Apply(x, rate), rate)
	}
	r, err := c.Transcribe(ctx, id+".wav", body, v.req)
	if err != nil {
		return r, err
	}
	os.MkdirAll(filepath.Dir(cf), 0o755)
	b, _ := json.Marshal(r)
	os.WriteFile(cf, b, 0o644)
	return r, nil
}

// politeWait keeps an evaluation from crowding the station's whisper:
// SN_ASR_GAP=20s pauses after each uncached clip, and SN_ASR_SCHEDULE
// (the recorder's /api/schedule) holds off from 15 min before a chosen
// pass until 10 min after it.
func politeWait(ctx context.Context) {
	if g, err := time.ParseDuration(os.Getenv("SN_ASR_GAP")); err == nil {
		time.Sleep(g)
	}
	u := os.Getenv("SN_ASR_SCHEDULE")
	for u != "" {
		resp, err := http.Get(u)
		if err != nil {
			return
		}
		var ps []struct {
			Chosen      bool      `json:"chosen"`
			Status      string    `json:"status"`
			Start, Stop time.Time `json:"-"`
			StartS      string    `json:"start"`
			StopS       string    `json:"stop"`
		}
		err = json.NewDecoder(resp.Body).Decode(&ps)
		resp.Body.Close()
		if err != nil {
			return
		}
		busy := false
		now := time.Now()
		for _, p := range ps {
			a, _ := time.Parse(time.RFC3339, p.StartS)
			b, _ := time.Parse(time.RFC3339, p.StopS)
			if p.Chosen && (p.Status == "recording" || now.After(a.Add(-15*time.Minute)) && now.Before(b.Add(10*time.Minute))) {
				busy = true
			}
		}
		if !busy {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Minute):
		}
	}
}

type clipScore struct {
	id      string
	day     string
	refLen  int
	edits   map[string]int
	conf    map[string]float64
	uncHit  [2]int // base: uncertain words that were errors, uncertain words in total
	errSeen [2]int // base: errors flagged uncertain, errors in total
}

func TestRealClips(t *testing.T) {
	dataDir, refDir, wurl, cache := os.Getenv("SN_ASR_EVAL"), os.Getenv("SN_ASR_REF"), os.Getenv("SN_WHISPER"), os.Getenv("SN_ASR_CACHE")
	if dataDir == "" || refDir == "" || wurl == "" || cache == "" {
		t.Skip("set SN_ASR_EVAL, SN_ASR_REF, SN_WHISPER and SN_ASR_CACHE to run on real clips")
	}
	nWant := 80
	if v, err := strconv.Atoi(os.Getenv("SN_ASR_N")); err == nil {
		nWant = v
	}
	vs := variants()
	if sel := os.Getenv("SN_ASR_VARIANTS"); sel != "" {
		var keep []variant
		for _, v := range vs {
			if strings.Contains(","+sel+",", ","+v.name+",") {
				keep = append(keep, v)
			}
		}
		vs = keep
	}
	hits := loadHits(t, dataDir)
	refs := loadRefs(t, refDir)
	audio := filepath.Join(dataDir, "scanner", "audio")
	t.Logf("%d hits, %d forecasts", len(hits), len(refs))

	// Speech clips: NOAA 162.475 whose live transcript lines up with a forecast.
	type cand struct {
		h   evalHit
		ref []string
	}
	var speech []cand
	for _, h := range hits {
		if h.FreqHz != 162475000 || h.Audio == "" || h.Transcript == "" || h.DurationS > 65 {
			continue
		}
		if !clipAvailable(audio, cache, h) || os.Getenv("SN_ASR_CACHED_ONLY") != "" && !cachedAll(cache, selectVariants(vs), h.ID) {
			continue
		}
		hyp := Words(h.Transcript)
		best, bs := -1, 0
		for i, r := range refs {
			if r.issued.After(h.Start) || h.Start.Sub(r.issued) > 30*time.Hour {
				continue
			}
			rs, re, _, _, sc := LocalAlign(r.words, hyp)
			if re-rs >= 20 && sc > bs {
				best, bs = i, sc
			}
		}
		if best >= 0 {
			speech = append(speech, cand{h, refs[best].words})
		}
	}
	sort.Slice(speech, func(i, j int) bool { return speech[i].h.Start.Before(speech[j].h.Start) })
	if len(speech) > nWant { // evenly over time
		var pick []cand
		for i := 0; i < nWant; i++ {
			pick = append(pick, speech[i*len(speech)/nWant])
		}
		speech = pick
	}
	var nonspeech []evalHit
	for _, h := range hits {
		if h.Digital != nil && h.Digital.Family != "dtmf" && h.Audio != "" {
			if clipAvailable(audio, cache, h) {
				nonspeech = append(nonspeech, h)
			}
		}
	}
	sort.Slice(nonspeech, func(i, j int) bool { return nonspeech[i].ID < nonspeech[j].ID })
	t.Logf("speech clips %d, non-speech (digital) clips %d", len(speech), len(nonspeech))

	c := &Client{URL: wurl, HTTP: &http.Client{Timeout: 10 * time.Minute}}
	ctx := context.Background()
	res := map[string]map[string]Result{} // variant → id → result
	took := map[string]time.Duration{}
	for _, v := range vs {
		res[v.name] = map[string]Result{}
		t0 := time.Now()
		for _, s := range speech {
			r, err := whisperCached(ctx, c, cache, v, s.h.ID, filepath.Join(audio, s.h.Audio))
			if err != nil {
				t.Fatalf("%s %s: %v", v.name, s.h.ID, err)
			}
			res[v.name][s.h.ID] = r
		}
		took[v.name] = time.Since(t0)
	}

	// Scoring.
	th := DefaultThresholds
	pipelines := map[string]func(Result) string{}
	for _, v := range vs {
		pipelines[v.name+" (raw)"] = func(r Result) string { return CleanTags(r.Text) }
		pipelines[v.name+" +filter"] = func(r Result) string { s, _ := Filter(r, th); return s }
		pipelines[v.name+" +filter+call"] = func(r Result) string {
			s, _ := Filter(r, th)
			s, _ = Callsigns(s, []string{"KWN35"})
			return s
		}
		// the weather view's own normalizer (internal/wx), for comparison
		pipelines[v.name+" +filter+wx"] = func(r Result) string {
			s, _ := Filter(r, th)
			return wx.Normalize(s)
		}
	}
	var scores []clipScore
	subs := map[string]int{}
	for _, s := range speech {
		// the scored stretch: union of every variant's best local alignment
		lo, hi := len(s.ref), 0
		for _, v := range vs {
			rs, re, _, _, _ := LocalAlign(s.ref, Words(CleanTags(res[v.name][s.h.ID].Text)))
			if re-rs >= 10 {
				lo, hi = min(lo, rs), max(hi, re)
			}
		}
		if hi <= lo {
			continue
		}
		span := s.ref[lo:hi]
		cs := clipScore{id: s.h.ID, day: s.h.Start.UTC().Format("01-02"), refLen: len(span), edits: map[string]int{}, conf: map[string]float64{}}
		for name, p := range pipelines {
			n, ops := SpanErrors(span, Words(p(res[strings.Fields(name)[0]][s.h.ID])))
			cs.edits[name] = n
			if name == "base (raw)" && s.h.Start.UTC().Before(time.Date(2026, 10, 24, 0, 0, 0, 0, time.UTC)) {
				for _, o := range ops {
					subs[o.Ref+" → "+o.Hyp]++
				}
			}
		}
		for _, v := range vs {
			_, q := Filter(res[v.name][s.h.ID], th)
			cs.conf[v.name] = q.Confidence
		}
		// word-level: are the uncertain words the wrong ones? (base)
		r := res["base"][s.h.ID]
		var hw []string
		var hp []float64
		for _, sg := range r.Segments {
			for _, w := range mergeWords(sg.Words) {
				for _, x := range Words(w.Word) {
					hw, hp = append(hw, x), append(hp, w.P)
				}
			}
		}
		if len(hw) > 0 {
			_, ops := Align(span, hw)
			for _, o := range ops {
				if o.H < 0 {
					continue
				}
				wrong := o.Ref != o.Hyp
				unc := hp[o.H] < th.Uncertain
				if unc {
					cs.uncHit[1]++
					if wrong {
						cs.uncHit[0]++
					}
				}
				if wrong {
					cs.errSeen[1]++
					if unc {
						cs.errSeen[0]++
					}
				}
			}
		}
		scores = append(scores, cs)
	}

	names := make([]string, 0, len(pipelines))
	for n := range pipelines {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, day := range []string{"all", "10-23", "10-24"} {
		var refN int
		for _, cs := range scores {
			if day == "all" || cs.day == day {
				refN += cs.refLen
			}
		}
		t.Logf("--- WER, %s (%d reference words)", day, refN)
		for _, n := range names {
			e := 0
			for _, cs := range scores {
				if day == "all" || cs.day == day {
					e += cs.edits[n]
				}
			}
			t.Logf("  %-26s WER %5.2f%%  (%d edits)", n, 100*float64(e)/float64(max(refN, 1)), e)
		}
	}
	// paired bootstrap of WER(variant) − WER(base raw), clip-level resampling
	rng := rand.New(rand.NewSource(1))
	for _, n := range names {
		if n == "base (raw)" {
			continue
		}
		var diffs []float64
		better, worse := 0, 0
		for _, cs := range scores {
			if cs.edits[n] < cs.edits["base (raw)"] {
				better++
			} else if cs.edits[n] > cs.edits["base (raw)"] {
				worse++
			}
		}
		for b := 0; b < 2000; b++ {
			var e0, e1, rn int
			for range scores {
				cs := scores[rng.Intn(len(scores))]
				e0 += cs.edits["base (raw)"]
				e1 += cs.edits[n]
				rn += cs.refLen
			}
			diffs = append(diffs, 100*float64(e1-e0)/float64(rn))
		}
		sort.Float64s(diffs)
		t.Logf("  Δ %-26s %+5.2f pts, 95%% CI [%+5.2f, %+5.2f]; clips better %d, worse %d", n, diffs[1000], diffs[50], diffs[1950], better, worse)
	}
	// confidence vs error
	for _, v := range vs {
		var xs, ys []float64
		for _, cs := range scores {
			xs = append(xs, cs.conf[v.name])
			ys = append(ys, float64(cs.edits[v.name+" (raw)"])/float64(cs.refLen))
		}
		t.Logf("  %s: Pearson(clip confidence, clip WER) = %.2f over %d clips; took %s", v.name, pearson(xs, ys), len(xs), took[v.name].Round(time.Second))
	}
	var u0, u1, e0, e1 int
	for _, cs := range scores {
		u0, u1, e0, e1 = u0+cs.uncHit[0], u1+cs.uncHit[1], e0+cs.errSeen[0], e1+cs.errSeen[1]
	}
	t.Logf("  base: uncertain words (p < %.2f) that were wrong %d/%d (%.0f%%); wrong words flagged uncertain %d/%d (%.0f%%)",
		th.Uncertain, u0, u1, 100*float64(u0)/float64(max(u1, 1)), e0, e1, 100*float64(e0)/float64(max(e1, 1)))
	type kv struct {
		k string
		v int
	}
	var top []kv
	for k, v := range subs {
		top = append(top, kv{k, v})
	}
	sort.Slice(top, func(i, j int) bool { return top[i].v > top[j].v })
	var sb strings.Builder
	for i := 0; i < len(top) && i < 40; i++ {
		fmt.Fprintf(&sb, "%q×%d  ", top[i].k, top[i].v)
	}
	t.Logf("base errors, 23 Oct clips (rule-building split): %s", sb.String())

	// Non-speech: what reaches the transcript?
	for _, v := range vs {
		if v.name == "beam5" || v.name == "logmmse" {
			continue
		}
		if ns := os.Getenv("SN_ASR_NONSPEECH"); ns != "" && !strings.Contains(","+ns+",", ","+v.name+",") {
			continue
		}
		var rawN, kept int
		var examples []string
		for _, h := range nonspeech {
			r, err := whisperCached(ctx, c, cache, v, h.ID, filepath.Join(audio, h.Audio))
			if err != nil {
				t.Fatalf("%s %s: %v", v.name, h.ID, err)
			}
			if CleanTags(r.Text) != "" {
				rawN++
				if len(examples) < 6 {
					examples = append(examples, CleanTags(r.Text))
				}
			}
			if s, _ := Filter(r, th); s != "" {
				kept++
			}
		}
		t.Logf("  non-speech, %s: %d/%d clips produced text, %d/%d after the filter; e.g. %q", v.name, rawN, len(nonspeech), kept, len(nonspeech), examples)
	}
	// Speech clips the filter would empty (false drops)
	for _, v := range vs {
		var dropped int
		for _, s := range speech {
			if txt, q := Filter(res[v.name][s.h.ID], th); txt == "" || len(q.Dropped) > 0 {
				dropped++
			}
		}
		t.Logf("  speech, %s: %d/%d clips had something dropped by the filter", v.name, dropped, len(speech))
	}
}

func pearson(x, y []float64) float64 {
	if len(x) < 3 {
		return math.NaN()
	}
	var mx, my float64
	for i := range x {
		mx += x[i]
		my += y[i]
	}
	mx /= float64(len(x))
	my /= float64(len(y))
	var sxy, sxx, syy float64
	for i := range x {
		sxy += (x[i] - mx) * (y[i] - my)
		sxx += (x[i] - mx) * (x[i] - mx)
		syy += (y[i] - my) * (y[i] - my)
	}
	return sxy / math.Sqrt(sxx*syy)
}

// Corrections over every NOAA transcript the station has (no whisper
// needed): what the call-sign and vocabulary rules change, split by the
// day the rules were built from (23 Oct) and the day they weren't (24 Oct).
func TestRealFixes(t *testing.T) {
	dir := os.Getenv("SN_ASR_EVAL")
	if dir == "" {
		t.Skip("set SN_ASR_EVAL")
	}
	hits := loadHits(t, dir)
	calls := map[string][2]int{} // day → right, wrong station IDs
	type ex struct{ day, from, to, why string }
	var fixes []ex
	idRe := regexp.MustCompile(`(?i)weather radio,?\s+([A-Z0-9 -]{4,9}?)[,.]?\s+(?:operating|on)\b`)
	for _, h := range hits {
		if h.FreqHz != 162475000 || h.Transcript == "" {
			continue
		}
		day := h.Start.UTC().Format("01-02")
		before := h.Transcript
		after, fx := Callsigns(before, []string{"KWN35"})
		for _, s := range [][2]string{{before, "raw"}, {after, "fixed"}} {
			for _, m := range idRe.FindAllStringSubmatch(s[0], -1) {
				c := calls[day+" "+s[1]]
				if strings.ToUpper(strings.NewReplacer(" ", "", "-", "").Replace(m[1])) == "KWN35" {
					c[0]++
				} else {
					c[1]++
				}
				calls[day+" "+s[1]] = c
			}
		}
		for _, f := range fx {
			fixes = append(fixes, ex{day, f.From, f.To, f.Why})
		}
	}
	// whole stored corpus: loops and lone stock phrases in what was saved
	var loops, stock, total int
	for _, h := range hits {
		tx := CleanTags(h.Transcript)
		if tx == "" {
			continue
		}
		total++
		if CompressionRatio(tx) > DefaultThresholds.Compression && Deloop(tx) != tx {
			loops++
			t.Logf("  loop (%s, %.2f): %.90q", h.ID, CompressionRatio(tx), tx)
		}
		if stockPhrases[Normalize(tx)] {
			stock++
			t.Logf("  stock phrase (%s): %q", h.ID, tx)
		}
	}
	t.Logf("stored transcripts: %d non-empty, %d decoder loops, %d lone stock phrases", total, loops, stock)
	for k, v := range calls {
		t.Logf("station ID %s: KWN35 right %d, wrong %d", k, v[0], v[1])
	}
	per := map[string]int{}
	for _, f := range fixes {
		per[f.day+" "+f.why]++
	}
	keys := make([]string, 0, len(per))
	for k := range per {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		t.Logf("fix %s ×%d", k, per[k])
	}
	for i, f := range fixes {
		if f.day == "10-24" && i%3 == 0 {
			t.Logf("  e.g. %s: %q → %q", f.day, f.from, f.to)
		}
	}
}
