package stations

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Formats from English Wikipedia: a Go port of HioneOS
// tools/radiodb/add_formats.py, same matching rules, same cache layout
// (CacheDir/wikipedia_formats.json.gz is interchangeable with the
// script's .cache/wikipedia_formats.json.gz).
//
// The FCC record says where a station is and how loud, never what it
// plays. Articles are titled by call sign, inconsistently (WDVE, WCLG-FM,
// KDKA (AM), WKEL (FM)), and the bare call is often a disambiguation page
// or a different station, so a page is accepted only when its radio
// station infobox has our frequency, or our call sign in the right band,
// or lists our call among its translators. Redirects are followed with
// care (a repeater to its parent, a call to its network), translators
// inherit their parent's format unless they relay an HD subchannel, and
// a network infobox that says only "Radio network" takes the majority
// format of its member stations' articles.
//
// Licence: Wikipedia text is CC BY-SA 4.0, not public domain, so every
// row keeps format_source, the article to credit.

const (
	wikiAPI   = "https://en.wikipedia.org/w/api.php"
	wikiBatch = 50                     // the API's per-request title limit
	wikiPause = 150 * time.Millisecond // between requests; Wikipedia asks for serial, polite clients
	// FormatsCacheFile is the cache's name inside Options.CacheDir.
	FormatsCacheFile = "wikipedia_formats.json.gz"
)

// MarshalJSON writes an infobox as add_formats.py does: [kind, fields].
func (b Infobox) MarshalJSON() ([]byte, error) { return json.Marshal([]any{b.Kind, b.Fields}) }

// UnmarshalJSON reads [kind, fields].
func (b *Infobox) UnmarshalJSON(p []byte) error {
	var raw []json.RawMessage
	if err := json.Unmarshal(p, &raw); err != nil {
		return err
	}
	if len(raw) != 2 {
		return errors.New("infobox: want [kind, fields]")
	}
	if err := json.Unmarshal(raw[0], &b.Kind); err != nil {
		return err
	}
	return json.Unmarshal(raw[1], &b.Fields)
}

type wikiCache struct {
	Titles map[string][2]*string `json:"titles"` // requested title -> [final title or null, fragment or null]
	Pages  map[string][]Infobox  `json:"pages"`  // final title -> its lead's infoboxes
	Full   map[string][]string   `json:"full"`   // redirect target -> call signs its full text mentions
	Links  map[string]string     `json:"links"`  // wikilink target -> where it ends up
}

func loadWikiCache(path string) *wikiCache {
	c := &wikiCache{}
	_ = readGzJSON(path, c)
	if c.Titles == nil {
		c.Titles = map[string][2]*string{}
	}
	if c.Pages == nil {
		c.Pages = map[string][]Infobox{}
	}
	if c.Full == nil {
		c.Full = map[string][]string{}
	}
	if c.Links == nil {
		c.Links = map[string]string{}
	}
	return c
}

func (c *wikiCache) final(title string) (final, frag string, ok bool) {
	t, have := c.Titles[title]
	if !have || t[0] == nil {
		return "", "", false
	}
	if t[1] != nil {
		frag = *t[1]
	}
	return *t[0], frag, true
}

func (c *wikiCache) fullHas(page, call string) bool {
	for _, x := range c.Full[page] {
		if x == call {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------- fetching

type wiki struct {
	client *http.Client
	ua     string
	logf   func(string, ...any)
}

type apiResp struct {
	Error *struct {
		Code string `json:"code"`
		Info string `json:"info"`
	} `json:"error"`
	Continue map[string]any `json:"continue"`
	Query    struct {
		Normalized []struct{ From, To string } `json:"normalized"`
		Redirects  []struct {
			From       string `json:"from"`
			To         string `json:"to"`
			ToFragment string `json:"tofragment"`
		} `json:"redirects"`
		Pages []struct {
			Title     string `json:"title"`
			Missing   bool   `json:"missing"`
			Invalid   bool   `json:"invalid"`
			Revisions []struct {
				Slots struct {
					Main struct {
						Content string `json:"content"`
					} `json:"main"`
				} `json:"slots"`
			} `json:"revisions"`
		} `json:"pages"`
	} `json:"query"`
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// api is one GET against the MediaWiki API, retrying 429/5xx, network
// errors and maxlag with backoff.
func (w *wiki) api(ctx context.Context, p url.Values) (*apiResp, error) {
	p.Set("format", "json")
	p.Set("formatversion", "2")
	p.Set("maxlag", "5")
	u := wikiAPI + "?" + p.Encode()
	delay := 2 * time.Second
	for attempt := 0; attempt < 8; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", w.ua)
		resp, err := w.client.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			w.logf("    %v, retrying in %s", err, delay)
			if err := sleepCtx(ctx, delay); err != nil {
				return nil, err
			}
			delay = min(delay*2, 120*time.Second)
			continue
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode == 429 || resp.StatusCode >= 500 {
			wait := delay
			if s, e := strconv.Atoi(resp.Header.Get("Retry-After")); e == nil && s > 0 {
				wait = time.Duration(s) * time.Second
			}
			w.logf("    HTTP %d, backing off %s", resp.StatusCode, wait)
			if err := sleepCtx(ctx, wait); err != nil {
				return nil, err
			}
			delay = min(delay*2, 120*time.Second)
			continue
		}
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("wikipedia: %s", resp.Status)
		}
		if err != nil {
			return nil, err
		}
		var r apiResp
		if err := json.Unmarshal(body, &r); err != nil {
			return nil, fmt.Errorf("wikipedia: %w", err)
		}
		if r.Error != nil && r.Error.Code == "maxlag" {
			if err := sleepCtx(ctx, delay); err != nil {
				return nil, err
			}
			delay = min(delay*2, 60*time.Second)
			continue
		}
		if r.Error != nil {
			return nil, fmt.Errorf("wikipedia: %s: %s", r.Error.Code, r.Error.Info)
		}
		if err := sleepCtx(ctx, wikiPause); err != nil {
			return nil, err
		}
		return &r, nil
	}
	return nil, errors.New("wikipedia API kept failing; rerun later, the cache keeps what we have")
}

type fetched struct {
	Final, Frag, Text string
	OK                bool
}

// fetchContent returns, per requested title, where it ends up after
// redirects and that page's wikitext (the lead section only when
// leadOnly). A call-sign title is very often a redirect: a translator's
// call points at the station it relays, a repeater's at its network.
func (w *wiki) fetchContent(ctx context.Context, titles []string, leadOnly bool) (map[string]fetched, error) {
	p := url.Values{"action": {"query"}, "prop": {"revisions"}, "rvprop": {"content"}, "rvslots": {"main"},
		"redirects": {"1"}, "titles": {strings.Join(titles, "|")}}
	if leadOnly {
		p.Set("rvsection", "0")
	}
	norm, redir, frag, text := map[string]string{}, map[string]string{}, map[string]string{}, map[string]string{}
	missing := map[string]bool{}
	cont := map[string]any{}
	for {
		q := url.Values{}
		for k, v := range p {
			q[k] = v
		}
		for k, v := range cont {
			q.Set(k, fmt.Sprint(v))
		}
		d, err := w.api(ctx, q)
		if err != nil {
			return nil, err
		}
		for _, n := range d.Query.Normalized {
			norm[n.From] = n.To
		}
		for _, r := range d.Query.Redirects {
			redir[r.From] = r.To
			frag[r.From] = r.ToFragment
		}
		for _, pg := range d.Query.Pages {
			if pg.Missing || pg.Invalid {
				missing[pg.Title] = true
				continue
			}
			if len(pg.Revisions) > 0 { // a big batch can come back across several continuations
				text[pg.Title] = pg.Revisions[0].Slots.Main.Content
			}
		}
		if d.Continue == nil {
			break
		}
		cont = d.Continue
	}
	out := map[string]fetched{}
	for _, t := range titles {
		cur, fr := t, ""
		if n, ok := norm[t]; ok {
			cur = n
		}
		for i := 0; i < 5; i++ { // follow a short redirect chain, never loop
			to, ok := redir[cur]
			if !ok {
				break
			}
			if f := frag[cur]; f != "" {
				fr = f
			}
			cur = to
		}
		tx, ok := text[cur]
		if missing[cur] || !ok {
			out[t] = fetched{}
		} else {
			out[t] = fetched{Final: cur, Frag: fr, Text: tx, OK: true}
		}
	}
	return out, nil
}

// ---------------------------------------------------------------- run

type stKey struct{ Call, Svc, Ctry string }

type fres struct{ Fmt, Src, How string }

type formatRun struct {
	o       Options
	w       *wiki
	fetch   bool
	path    string
	cache   *wikiCache
	dirty   bool
	keys    []stKey
	khz     map[stKey][]int
	result  map[stKey]fres
	order   []stKey // result insertion order, as a Python dict keeps it
	reasons map[string]int
}

func (r *formatRun) set(k stKey, v fres) {
	if _, ok := r.result[k]; !ok {
		r.order = append(r.order, k)
	}
	r.result[k] = v
}

func (r *formatRun) save() error {
	if !r.dirty {
		return nil
	}
	r.dirty = false
	return writeGzJSON(r.path, r.cache)
}

var reCallLike = regexp.MustCompile(`^[KWC][A-Z0-9]{2,}`)

func (r *formatRun) ensureTitles(ctx context.Context, titles []string, label string) error {
	seen := map[string]bool{}
	var todo []string
	for _, t := range titles {
		if !seen[t] {
			seen[t] = true
			if _, ok := r.cache.Titles[t]; !ok {
				todo = append(todo, t)
			}
		}
	}
	if len(todo) == 0 {
		r.o.logf("  %s: %d titles, all cached", label, len(seen))
		return nil
	}
	if !r.fetch {
		r.o.logf("  %s: %d titles, %d not cached (not fetching)", label, len(seen), len(todo))
		return nil
	}
	sort.Strings(todo)
	r.o.logf("  %s: %d titles, fetching %d", label, len(seen), len(todo))
	t0 := time.Now()
	for i := 0; i < len(todo); i += wikiBatch {
		chunk := todo[i:min(i+wikiBatch, len(todo))]
		got, err := r.w.fetchContent(ctx, chunk, true)
		if err != nil {
			r.save()
			return err
		}
		for _, req := range chunk {
			f := got[req]
			if !f.OK {
				r.cache.Titles[req] = [2]*string{nil, nil}
				continue
			}
			fin := f.Final
			var fp *string
			if f.Frag != "" {
				fr := f.Frag
				fp = &fr
			}
			r.cache.Titles[req] = [2]*string{&fin, fp}
			if _, ok := r.cache.Pages[fin]; !ok {
				// Keep only the infoboxes; the prose would make the cache ten times larger.
				r.cache.Pages[fin] = infoboxes(f.Text)
			}
		}
		r.dirty = true
		done := min(i+wikiBatch, len(todo))
		if (i/wikiBatch)%10 == 9 || done == len(todo) {
			rate := float64(done) / max(time.Since(t0).Seconds(), 1e-6)
			r.o.logf("    %d/%d  (%.0f titles/s)", done, len(todo), rate)
			if err := r.save(); err != nil {
				return err
			}
		}
	}
	return nil
}

// ensureFull fetches redirect targets' full text, reduced to the call
// signs they mention, so a redirect from a call can be confirmed against
// the target's own station list instead of trusted blindly.
func (r *formatRun) ensureFull(ctx context.Context, pages map[string]bool) error {
	var todo []string
	for p := range pages {
		if _, ok := r.cache.Full[p]; !ok {
			todo = append(todo, p)
		}
	}
	if len(todo) == 0 || !r.fetch {
		return nil
	}
	sort.Strings(todo)
	r.o.logf("  redirect targets: fetching full text of %d", len(todo))
	for i := 0; i < len(todo); i += 10 { // full articles are big; keep responses modest
		chunk := todo[i:min(i+10, len(todo))]
		got, err := r.w.fetchContent(ctx, chunk, false)
		if err != nil {
			r.save()
			return err
		}
		for _, t := range chunk {
			calls := []string{}
			if f := got[t]; f.OK {
				set := map[string]bool{}
				for _, m := range callTokens(f.Text, alnumAny) {
					set[f.Text[m[0]:m[1]]] = true
				}
				for c := range set {
					calls = append(calls, c)
				}
				sort.Strings(calls)
			}
			r.cache.Full[t] = calls
		}
		r.dirty = true
	}
	return r.save()
}

// resolveTitles is where each wikilink target ends up after redirects.
func (r *formatRun) resolveTitles(ctx context.Context, titles []string) error {
	seen := map[string]bool{}
	var todo []string
	for _, t := range titles {
		if _, ok := r.cache.Links[t]; !ok && !seen[t] {
			seen[t] = true
			todo = append(todo, t)
		}
	}
	if len(todo) == 0 || !r.fetch {
		return nil
	}
	sort.Strings(todo)
	r.o.logf("  resolving %d network link targets", len(todo))
	for i := 0; i < len(todo); i += wikiBatch {
		chunk := todo[i:min(i+wikiBatch, len(todo))]
		d, err := r.w.api(ctx, url.Values{"action": {"query"}, "redirects": {"1"}, "titles": {strings.Join(chunk, "|")}})
		if err != nil {
			r.save()
			return err
		}
		norm, redir := map[string]string{}, map[string]string{}
		for _, n := range d.Query.Normalized {
			norm[n.From] = n.To
		}
		for _, x := range d.Query.Redirects {
			redir[x.From] = x.To
		}
		for _, t := range chunk {
			cur := t
			if n, ok := norm[t]; ok {
				cur = n
			}
			for j := 0; j < 5; j++ {
				to, ok := redir[cur]
				if !ok {
					break
				}
				cur = to
			}
			r.cache.Links[t] = cur
		}
		r.dirty = true
	}
	return r.save()
}

func stationBoxes(bx []Infobox) []map[string]string {
	var out []map[string]string
	for _, b := range bx {
		if isStation(b.Kind) {
			out = append(out, b.Fields)
		}
	}
	return out
}

// judge decides whether the page title resolves to describes this station.
func (r *formatRun) judge(k stKey, title string) (fres, bool) {
	call, svc := k.Call, k.Svc
	if k.Ctry == "CA" && svc != "AM" {
		call = caCall(call)
	}
	final, frag, ok := r.cache.final(title)
	if !ok {
		return fres{}, false
	}
	boxes := r.cache.Pages[final]
	redirected := final != title
	for _, b := range boxes {
		if !isStation(b.Kind) {
			continue
		}
		if freqMatch(b.Fields, svc, r.khz[k]) || nameMatch(b.Fields, call, svc) {
			return fres{formatOf(b.Fields), final, "article"}, true
		}
		if relayedCalls(b.Fields)[call] {
			return fres{formatOf(b.Fields), final, "relay field"}, true
		}
	}
	sb := stationBoxes(boxes)
	if svc == "FX" && redirected && frag == "" && len(sb) > 0 {
		// A translator's call redirecting to a station article is an
		// editor's statement that it relays that station. Not for an FM
		// parent with HD subchannels: translators very often carry
		// HD2/HD3, a different format, so do not guess there.
		f := sb[0]
		if isAMBox(f) || stripMarkup(f["subchannels"]) == "" {
			return fres{formatOf(f), final, "translator redirect"}, true
		}
		r.reasons["FX redirect to FM parent with HD subchannels"]++
		return fres{}, false
	}
	if svc != "FX" && redirected && frag == "" && len(sb) > 0 {
		// A full-power or LPFM call redirecting to another station's
		// article is usually a satellite of it (WHRE -> WHRV). Confirm the
		// article names this call, and not as a former call or a sister
		// station. Same band only: an old Canadian AM call redirecting to
		// the FM it moved to is gone, not relaying anything.
		targetAM := isAMBox(sb[0])
		if r.cache.fullHas(final, call) && targetAM == (svc == "AM") {
			var own []string
			for kk, v := range sb[0] {
				if reOwnKey.MatchString(kk) {
					own = append(own, v)
				}
			}
			if !callTokenIn(call, strings.Join(own, " ")) {
				return fres{formatOf(sb[0]), final, "repeater redirect"}, true
			}
		}
		return fres{}, false
	}
	// Networks only. "WHO" redirects to the World Health Organization and
	// a college LPFM to its university, and both articles mention the call.
	var others []map[string]string
	for _, b := range boxes {
		if !isStation(b.Kind) && reNetworkKind.MatchString(b.Kind) {
			others = append(others, b.Fields)
		}
	}
	if redirected && len(others) > 0 && len(sb) == 0 {
		fm := networkFormat(others[0])
		if svc == "FX" || r.cache.fullHas(final, call) {
			return fres{fm, final, "network redirect"}, true
		}
	}
	return fres{}, false
}

// needsFull is the article whose full text judge would want, if any.
func (r *formatRun) needsFull(k stKey, title string) string {
	final, frag, ok := r.cache.final(title)
	if !ok || final == title {
		return ""
	}
	if _, have := r.cache.Full[final]; have {
		return ""
	}
	bx := r.cache.Pages[final]
	if len(bx) == 0 {
		return ""
	}
	if len(stationBoxes(bx)) == 0 {
		for _, b := range bx {
			if reNetworkKind.MatchString(b.Kind) {
				return final
			}
		}
		return ""
	}
	if k.Svc != "FX" && frag == "" {
		return final
	}
	return ""
}

func (r *formatRun) run(ctx context.Context) error {
	vars := map[stKey][]string{}
	depth := 0
	var mainKeys []stKey
	for _, k := range r.keys {
		vars[k] = variants(k.Call, k.Svc, k.Ctry)
		depth = max(depth, len(vars[k]))
		if k.Svc != "FX" {
			mainKeys = append(mainKeys, k)
		}
	}
	// Pass over title variants in order; a station stops at the first page that matches it.
	for i := 0; i < depth; i++ {
		var pending []stKey
		for _, k := range mainKeys {
			if _, done := r.result[k]; !done && len(vars[k]) > i {
				pending = append(pending, k)
			}
		}
		if len(pending) == 0 {
			continue
		}
		r.o.logf("variant pass %d: %d stations unresolved", i+1, len(pending))
		titles := make([]string, len(pending))
		for j, k := range pending {
			titles[j] = vars[k][i]
		}
		if err := r.ensureTitles(ctx, titles, fmt.Sprintf("pass %d", i+1)); err != nil {
			return err
		}
		for _, k := range pending {
			if v, ok := r.judge(k, vars[k][i]); ok {
				r.set(k, v)
			}
		}
		// Only the redirects that did not match on their own need the target's full text.
		need := map[string]bool{}
		for _, k := range pending {
			if _, done := r.result[k]; !done {
				if p := r.needsFull(k, vars[k][i]); p != "" {
					need[p] = true
				}
			}
		}
		if err := r.ensureFull(ctx, need); err != nil {
			return err
		}
		for _, k := range pending {
			if _, done := r.result[k]; done {
				continue
			}
			if v, ok := r.judge(k, vars[k][i]); ok {
				r.set(k, v)
			}
		}
		r.o.logf("  resolved so far: %d", len(r.result))
	}

	// Translators. First, for free: every accepted article whose infobox
	// lists translators hands its format to them. Then each remaining
	// translator's own call, which is almost always a redirect to the
	// station or network it relays.
	type relay struct{ Fmt, Src string }
	relayMap, conflict := map[string]relay{}, map[string]bool{}
	for _, k := range append([]stKey(nil), r.order...) {
		v := r.result[k]
		if v.How != "article" {
			continue
		}
		for _, b := range r.cache.Pages[v.Src] {
			if !isStation(b.Kind) || !(freqMatch(b.Fields, k.Svc, r.khz[k]) || nameMatch(b.Fields, k.Call, k.Svc)) {
				continue
			}
			for c := range relayedCalls(b.Fields) {
				if old, ok := relayMap[c]; ok {
					if old.Fmt != v.Fmt {
						conflict[c] = true
					}
					continue
				}
				relayMap[c] = relay{v.Fmt, v.Src}
			}
		}
	}
	var fxKeys []stKey
	for _, k := range r.keys {
		if k.Svc == "FX" {
			fxKeys = append(fxKeys, k)
		}
	}
	nRelay := 0
	for _, k := range fxKeys {
		if rl, ok := relayMap[k.Call]; ok && !conflict[k.Call] {
			r.set(k, fres{rl.Fmt, rl.Src, "parent's translator field"})
			nRelay++
		}
	}
	r.o.logf("translators: %d named in a parent station's infobox", nRelay)
	var pending []stKey
	var titles []string
	for _, k := range fxKeys {
		if _, done := r.result[k]; !done {
			pending = append(pending, k)
			titles = append(titles, vars[k][0])
		}
	}
	if err := r.ensureTitles(ctx, titles, "translator calls"); err != nil {
		return err
	}
	for _, k := range pending {
		if v, ok := r.judge(k, vars[k][0]); ok {
			r.set(k, v)
		}
	}

	// Networks. Most network infoboxes say only "Radio network"; member
	// stations with their own article name the network and carry a
	// format. With at least three members and one format at least half of
	// them, the network gets that format. Still infobox data, one hop removed.
	blank := map[string]bool{}
	for _, v := range r.result {
		if v.How == "network redirect" && v.Fmt == "" {
			blank[v.Src] = true
		}
	}
	if len(blank) > 0 {
		type member struct{ Net, Fmt string }
		var members []member
		for _, k := range r.order {
			v := r.result[k]
			if v.How != "article" || v.Fmt == "" {
				continue
			}
			for _, b := range r.cache.Pages[v.Src] {
				if !isStation(b.Kind) {
					continue
				}
				raw := b.Fields["network"] + " " + b.Fields["affiliations"]
				for _, m := range reWikiTarget.FindAllStringSubmatch(raw, -1) {
					if t := strings.TrimSpace(reWSUnder.ReplaceAllString(m[1], " ")); t != "" {
						members = append(members, member{upperFirst(t), v.Fmt})
					}
				}
				break
			}
		}
		var ts []string
		for _, m := range members {
			ts = append(ts, m.Net)
		}
		if err := r.resolveTitles(ctx, ts); err != nil {
			return err
		}
		type vote struct {
			order []string
			n     map[string]int
			total int
		}
		votes := map[string]*vote{}
		for _, m := range members {
			net := m.Net
			if l, ok := r.cache.Links[net]; ok {
				net = l
			}
			v := votes[net]
			if v == nil {
				v = &vote{n: map[string]int{}}
				votes[net] = v
			}
			if v.n[m.Fmt] == 0 {
				v.order = append(v.order, m.Fmt)
			}
			v.n[m.Fmt]++
			v.total++
		}
		netFmt := map[string]string{}
		for net := range blank {
			v := votes[net]
			if v == nil {
				continue
			}
			top, n := "", 0
			for _, f := range v.order { // most_common: ties go to the first seen
				if v.n[f] > n {
					top, n = f, v.n[f]
				}
			}
			if v.total >= 3 && n*2 >= v.total {
				netFmt[net] = top
				r.o.logf("  %s: %s (%d of %d member articles)", net, top, n, v.total)
			}
		}
		for _, k := range r.order {
			v := r.result[k]
			if v.How == "network redirect" && v.Fmt == "" {
				if f, ok := netFmt[v.Src]; ok {
					r.result[k] = fres{f, v.Src, "network members"}
				}
			}
		}
	}
	return r.save()
}

// applyFormats fills Format, Genre and FormatSource for US and Canadian
// rows. It fetches only with o.Formats and not o.Offline; otherwise it
// uses whatever the cache already holds.
func applyFormats(ctx context.Context, rows []Station, o Options) (SourceInfo, error) {
	info := SourceInfo{Name: "English Wikipedia (radio station infoboxes)",
		Licence: "CC BY-SA 4.0; credit the article named in format_source",
		URL:     "https://en.wikipedia.org/"}
	path := filepath.Join(o.CacheDir, FormatsCacheFile)
	fetch := o.Formats && !o.Offline
	if _, err := os.Stat(path); err != nil && !fetch {
		info.Note = "no cache yet (build once with Formats)"
		return info, nil
	}
	r := &formatRun{o: o, fetch: fetch, path: path, cache: loadWikiCache(path),
		w:      &wiki{client: o.client(), ua: o.ua(), logf: o.logf},
		khz:    map[stKey][]int{},
		result: map[stKey]fres{}, reasons: map[string]int{}}
	for i := range rows {
		s := &rows[i]
		if (s.Country != "US" && s.Country != "CA") || !reCallLike.MatchString(s.Call) {
			continue
		}
		k := stKey{s.Call, s.Service, s.Country}
		if _, ok := r.khz[k]; !ok {
			r.keys = append(r.keys, k)
		}
		have := false
		for _, x := range r.khz[k] {
			have = have || x == s.KHz
		}
		if !have {
			r.khz[k] = append(r.khz[k], s.KHz)
		}
	}
	o.logf("formats: %d distinct US/CA call+service pairs", len(r.keys))
	err := r.run(ctx)
	hows := map[string]int{}
	n, noFmt := 0, 0
	for i := range rows {
		s := &rows[i]
		v, ok := r.result[stKey{s.Call, s.Service, s.Country}]
		if !ok || v.Fmt == "" {
			continue
		}
		s.Format, s.Genre, s.FormatSource, s.FormatHow = v.Fmt, GenreOf(v.Fmt), v.Src, v.How
		n++
	}
	for _, v := range r.result {
		if v.Fmt == "" {
			noFmt++
		} else {
			hows[v.How]++
		}
	}
	var hs []string
	for h, c := range hows {
		hs = append(hs, fmt.Sprintf("%s %d", h, c))
	}
	sort.Strings(hs)
	info.Count = n
	info.Note = fmt.Sprintf("%d call signs matched to an article (%d of those have no format); by: %s",
		len(r.result), noFmt, strings.Join(hs, ", "))
	for k, v := range r.reasons {
		info.Note += fmt.Sprintf("; skipped: %s: %d", k, v)
	}
	if fi, e := os.Stat(path); e == nil {
		info.Fetched = fi.ModTime().UTC()
	}
	o.logf("formats: %d rows with a format; %s", n, info.Note)
	return info, err
}
