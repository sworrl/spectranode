package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/sworrl/spectranode/internal/asr"
	"github.com/sworrl/spectranode/internal/freqdb"
	"github.com/sworrl/spectranode/internal/hamdb"
)

// Call signs heard on ham channels.
//
// The hub's licence database (FCC ULS, /api/hamdb on the console) gives
// the active licensees near the station and near the repeater a clip
// came in on. That list does two jobs:
//
//   - hamPrompt: whisper's initial prompt for a ham clip, written like the
//     transmission before it ("KD8FDD repeater. N8XYZ, this is KC8ABC..."),
//     so the decoder expects call signs and writes them whole;
//
//   - heardCalls: the recogniser (internal/hamdb recognise.go) reads the
//     transcript, letters, digits and phonetics, and ranks the licensees
//     against what was heard, with whisper's word probabilities.
//
// Everything is cached (an hour for the lists, a day for single-call
// lookups) and saved under DATA_DIR/scanner/hamcalls, so a restart or a
// hub that is down costs nothing: with no list at all the recogniser
// still reports calls heard exactly, flagged unknown. Nothing here waits
// on the hub for more than about two seconds, and a hub that hangs is
// waited for once, not on every clip.

// heardCall is one call sign recognised in a transcript.
type heardCall struct {
	Call       string   `json:"call"`
	Confidence float64  `json:"confidence"`
	How        string   `json:"how"`   // exact | phonetic | fuzzy
	Heard      string   `json:"heard"` // the transcript words it came from
	Name       string   `json:"name,omitempty"`
	City       string   `json:"city,omitempty"`
	State      string   `json:"state,omitempty"`
	Class      string   `json:"class,omitempty"` // licence class name, from the ULS
	DistKm     float64  `json:"dist_km,omitempty"`
	Licensed   bool     `json:"licensed"`
	Role       string   `json:"role,omitempty"` // own ("this is …"), called ("… this is"), repeater (the machine's call)
	AtS        *float64 `json:"at_s,omitempty"` // seconds into the clip, when whisper gave word times
}

const (
	hamRadiusKm    = 80
	hamPageLimit   = 1000 // the console's most per page (hamdb.MaxPage)
	hamCapPerArea  = 3000
	hamListTTL     = time.Hour
	hamLookupTTL   = 24 * time.Hour
	hamMissTTL     = 6 * time.Hour
	hamWaitFirst   = 1500 * time.Millisecond // a cold cache waits this long for the hub, once
	hamLookupSpend = 2 * time.Second         // single-call lookups per transcript, in all
	hamPromptCalls = 30
	hamPromptTok   = 140 // estimated whisper tokens; its prompt window is 224
)

// hamLic is the part of a ULS row kept for each licensee.
type hamLic struct {
	Call      string  `json:"call"`
	Name      string  `json:"name"`
	ClassName string  `json:"class_name,omitempty"`
	City      string  `json:"city,omitempty"`
	State     string  `json:"state,omitempty"`
	Status    string  `json:"status,omitempty"`
	Lat       float64 `json:"lat,omitempty"`
	Lon       float64 `json:"lon,omitempty"`
}

type hamArea struct {
	key      string
	lat, lon float64
	lics     []hamLic
	at       time.Time // last good fetch (or the saved file's time)
	ver      int
	tried    time.Time
	fetching bool
	waited   bool          // a caller has already waited for the first fetch
	done     chan struct{} // closed when the fetch in flight ends
	err      string
}

type hamLook struct {
	lic   hamLic
	found bool
	at    time.Time
}

type hamRep struct {
	Call     string  `json:"call"`
	OutputHz int64   `json:"output_hz"`
	Lat      float64 `json:"lat"`
	Lon      float64 `json:"lon"`
	HasLoc   bool    `json:"has_loc"`
}

type hamRecKey struct {
	a, b       string // area keys
	va, vb     int
	call       string
	rlat, rlon float64
}

type hamCallHub struct {
	s      *service
	mu     sync.Mutex
	areas  map[string]*hamArea
	look   map[string]hamLook
	reps   []hamRep
	repsAt time.Time
	repsGo bool
	recKey hamRecKey
	rec    *hamdb.Recogniser
	byCall map[string]hamLic
	hc     *http.Client
	// lookDown: a lookup timed out; skip them until then
	lookDown time.Time
}

var hamHubs sync.Map // *service → *hamCallHub

func (s *service) hamCalls() *hamCallHub {
	if v, ok := hamHubs.Load(s); ok {
		return v.(*hamCallHub)
	}
	v, _ := hamHubs.LoadOrStore(s, &hamCallHub{s: s, areas: map[string]*hamArea{}, look: map[string]hamLook{},
		hc: &http.Client{Timeout: 30 * time.Second}})
	return v.(*hamCallHub)
}

func (hc *hamCallHub) dir() string { return filepath.Join(hc.s.cfg.DataDir, "scanner", "hamcalls") }

// areaKey rounds to about 5 km so a moving station doesn't refetch for
// every fix.
func areaKey(lat, lon float64) string {
	return fmt.Sprintf("%.2f,%.2f", math.Round(lat*20)/20, math.Round(lon*20)/20)
}

func (hc *hamCallHub) getJSON(ctx context.Context, path string, v any) (int, error) {
	if hc.s.cfg.TripURL == "" {
		return 0, fmt.Errorf("TRIP_URL not set")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, hc.s.cfg.TripURL+path, nil)
	if err != nil {
		return 0, err
	}
	res, err := hc.hc.Do(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return res.StatusCode, fmt.Errorf("%s: %s", path, res.Status)
	}
	return res.StatusCode, json.NewDecoder(res.Body).Decode(v)
}

// area returns the licensees around a point, as cached, kicking off a
// refresh when they are stale. A cold cache waits up to hamWaitFirst,
// once.
func (hc *hamCallHub) area(lat, lon float64, wait bool) *hamArea {
	if lat == 0 && lon == 0 {
		return nil
	}
	key := areaKey(lat, lon)
	hc.mu.Lock()
	a := hc.areas[key]
	if a == nil {
		a = &hamArea{key: key, lat: math.Round(lat*20) / 20, lon: math.Round(lon*20) / 20}
		hc.areas[key] = a
		hc.loadSavedLocked(a)
	}
	stale := time.Since(a.at) > hamListTTL
	if stale && !a.fetching && time.Since(a.tried) > 5*time.Minute && hc.s.cfg.TripURL != "" {
		a.fetching, a.tried, a.done = true, time.Now(), make(chan struct{})
		go hc.fetchArea(a)
	}
	done := a.done
	wait = wait && !a.waited && a.at.IsZero() && a.fetching && done != nil
	if wait {
		a.waited = true // once: a hub that hangs costs one wait, not one per clip
	}
	hc.mu.Unlock()
	if wait {
		select {
		case <-done:
		case <-time.After(hamWaitFirst):
		}
	}
	return a
}

func (hc *hamCallHub) loadSavedLocked(a *hamArea) {
	p := filepath.Join(hc.dir(), "near-"+a.key+".json")
	b, err := os.ReadFile(p)
	if err != nil {
		return
	}
	var lics []hamLic
	if json.Unmarshal(b, &lics) != nil {
		return
	}
	a.lics, a.ver = lics, a.ver+1
	if fi, err := os.Stat(p); err == nil {
		a.at = fi.ModTime()
	}
}

func (hc *hamCallHub) fetchArea(a *hamArea) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	var all []hamLic
	var err error
	for off := 0; off < hamCapPerArea; off += hamPageLimit {
		var page struct {
			Total   int      `json:"total"`
			Results []hamLic `json:"results"`
		}
		q := url.Values{"lat": {fmt.Sprintf("%.4f", a.lat)}, "lon": {fmt.Sprintf("%.4f", a.lon)}, "radius_km": {fmt.Sprint(hamRadiusKm)},
			"limit": {fmt.Sprint(hamPageLimit)}, "offset": {fmt.Sprint(off)}}
		if _, err = hc.getJSON(ctx, "/api/hamdb/near?"+q.Encode(), &page); err != nil {
			break
		}
		for _, l := range page.Results {
			if l.Status == "" || l.Status == "A" {
				all = append(all, l)
			}
		}
		if len(page.Results) < hamPageLimit || off+hamPageLimit >= page.Total {
			break
		}
	}
	hc.mu.Lock()
	defer hc.mu.Unlock()
	a.fetching = false
	close(a.done)
	if err != nil && len(all) == 0 {
		a.err = err.Error()
		hc.s.log.Warn("ham call list", "area", a.key, "err", err)
		return
	}
	a.lics, a.at, a.err = all, time.Now(), ""
	a.ver++
	if b, err := json.Marshal(all); err == nil {
		os.MkdirAll(hc.dir(), 0o755)
		os.WriteFile(filepath.Join(hc.dir(), "near-"+a.key+".json"), b, 0o644)
	}
	hc.s.log.Info("ham call list", "area", a.key, "licensees", len(all))
}

// repeater: the hit's repeater call and position. The database match
// first; the voice watch names its channels after the repeater
// ("KD8FDD Grafton") and has no match, so then the name and the hub's
// repeater list for the position.
func (hc *hamCallHub) repeater(h Hit) (call string, lat, lon float64) {
	if m := h.Match; m != nil {
		call = hamdb.NormalizeCall(m.Callsign)
		if m.HasLoc || m.Lat != 0 || m.Lon != 0 {
			lat, lon = m.Lat, m.Lon
		}
	}
	if call == "" {
		if cs := hamdb.FindCalls(h.Name); len(cs) > 0 {
			call = cs[0]
		}
	}
	if lat == 0 && lon == 0 {
		for _, r := range hc.repList() {
			if abs64(r.OutputHz-h.FreqHz) > 3000 || !r.HasLoc && r.Lat == 0 {
				continue
			}
			if call != "" && !strings.EqualFold(r.Call, call) {
				continue
			}
			lat, lon = r.Lat, r.Lon
			if call == "" {
				call = hamdb.NormalizeCall(r.Call)
			}
			break
		}
	}
	return call, lat, lon
}

// repList: the hub's repeaters near the station, refreshed hourly in the
// background (the voice watch asks the same endpoint).
func (hc *hamCallHub) repList() []hamRep {
	hc.mu.Lock()
	defer hc.mu.Unlock()
	if hc.reps == nil && hc.repsAt.IsZero() {
		if b, err := os.ReadFile(filepath.Join(hc.dir(), "repeaters.json")); err == nil {
			json.Unmarshal(b, &hc.reps)
		}
	}
	if time.Since(hc.repsAt) > hamListTTL && !hc.repsGo && hc.s.cfg.TripURL != "" {
		hc.repsGo, hc.repsAt = true, time.Now()
		go func() {
			lat, lon := hc.s.position()
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			var page struct {
				Results []hamRep `json:"results"`
			}
			_, err := hc.getJSON(ctx, fmt.Sprintf("/api/repeaters/near?lat=%.4f&lon=%.4f&radius_km=150&limit=1000", lat, lon), &page)
			hc.mu.Lock()
			hc.repsGo = false
			if err == nil {
				hc.reps = page.Results
				if b, err := json.Marshal(page.Results); err == nil {
					os.MkdirAll(hc.dir(), 0o755)
					os.WriteFile(filepath.Join(hc.dir(), "repeaters.json"), b, 0o644)
				}
			} else {
				hc.repsAt = time.Now().Add(-hamListTTL + 5*time.Minute) // try again in 5 minutes
			}
			hc.mu.Unlock()
		}()
	}
	return hc.reps
}

// nearLic is a licensee with its distance from the station or the
// repeater, whichever is nearer.
type nearLic struct {
	hamLic
	d float64
}

// nearList: the licensees for a hit, nearest first.
func (hc *hamCallHub) nearList(h Hit, wait bool) (rcall string, list []nearLic, key hamRecKey) {
	slat, slon := hc.s.position()
	if h.Lat != 0 || h.Lon != 0 {
		slat, slon = h.Lat, h.Lon
	}
	rcall, rlat, rlon := hc.repeater(h)
	a := hc.area(slat, slon, wait)
	var b *hamArea
	if rlat != 0 || rlon != 0 {
		b = hc.area(rlat, rlon, wait)
	}
	hc.mu.Lock()
	defer hc.mu.Unlock()
	seen := map[string]int{}
	add := func(ar *hamArea) {
		if ar == nil {
			return
		}
		for _, l := range ar.lics {
			d := math.Inf(1)
			if l.Lat != 0 || l.Lon != 0 {
				d = freqdb.DistKm(slat, slon, l.Lat, l.Lon)
				if rlat != 0 || rlon != 0 {
					d = math.Min(d, freqdb.DistKm(rlat, rlon, l.Lat, l.Lon))
				}
			}
			if i, ok := seen[l.Call]; ok {
				list[i].d = math.Min(list[i].d, d)
				continue
			}
			seen[l.Call] = len(list)
			list = append(list, nearLic{l, d})
		}
	}
	add(a)
	if b != a {
		add(b)
	}
	sort.SliceStable(list, func(i, j int) bool { return list[i].d < list[j].d })
	if a != nil {
		key.a, key.va = a.key, a.ver
	}
	if b != nil {
		key.b, key.vb = b.key, b.ver
	}
	key.call, key.rlat, key.rlon = rcall, rlat, rlon
	return rcall, list, key
}

// recogniser for a hit, rebuilt only when the lists or the repeater change.
func (hc *hamCallHub) recogniser(h Hit) (*hamdb.Recogniser, map[string]hamLic, string) {
	rcall, list, key := hc.nearList(h, true)
	hc.mu.Lock()
	if hc.rec != nil && hc.recKey == key {
		r, m := hc.rec, hc.byCall
		hc.mu.Unlock()
		return r, m, rcall
	}
	hc.mu.Unlock()
	ls := make([]hamdb.Licensee, 0, len(list)+1)
	m := make(map[string]hamLic, len(list))
	for _, l := range list {
		d := l.d
		if math.IsInf(d, 1) {
			d = hamRadiusKm
		}
		ls = append(ls, hamdb.Licensee{Call: l.Call, DistKm: d, Repeater: l.Call == rcall})
		m[l.Call] = l.hamLic
	}
	if rcall != "" {
		ls = append(ls, hamdb.Licensee{Call: rcall, Repeater: true})
	}
	r := hamdb.NewRecogniser(ls)
	hc.mu.Lock()
	hc.rec, hc.recKey, hc.byCall = r, key, m
	hc.mu.Unlock()
	return r, m, rcall
}

// lookup: one call in the ULS, cached. It gives up when the deadline
// passes (the answer then lands in the cache for next time), and after a
// timeout skips the hub for two minutes.
func (hc *hamCallHub) lookup(call string, deadline time.Time) (hamLic, bool) {
	hc.mu.Lock()
	if l, ok := hc.look[call]; ok && (l.found && time.Since(l.at) < hamLookupTTL || !l.found && time.Since(l.at) < hamMissTTL) {
		hc.mu.Unlock()
		return l.lic, l.found
	}
	down := time.Now().Before(hc.lookDown)
	hc.mu.Unlock()
	if hc.s.cfg.TripURL == "" || time.Until(deadline) <= 0 || down {
		return hamLic{}, false
	}
	type res struct {
		lic   hamLic
		found bool
	}
	ch := make(chan res, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		var l hamLic
		code, err := hc.getJSON(ctx, "/api/hamdb/call/"+url.PathEscape(call), &l)
		r := res{lic: l, found: err == nil && l.Call != ""}
		if err == nil || code == http.StatusNotFound {
			hc.mu.Lock()
			if len(hc.look) > 5000 {
				hc.look = map[string]hamLook{}
			}
			hc.look[call] = hamLook{lic: l, found: r.found, at: time.Now()}
			hc.mu.Unlock()
		}
		ch <- r
	}()
	select {
	case r := <-ch:
		return r.lic, r.found
	case <-time.After(time.Until(deadline)):
		hc.mu.Lock()
		hc.lookDown = time.Now().Add(2 * time.Minute)
		hc.mu.Unlock()
		return hamLic{}, false
	}
}

// hamPrompt is whisper's initial prompt for a ham clip: a plausible
// previous transmission with the repeater's call and the nearest active
// licensees, under about 140 tokens. "" when the hit isn't ham or
// nothing is known.
func (s *service) hamPrompt(h Hit) string {
	if !isHam(h.Category) {
		return ""
	}
	rcall, list, _ := s.hamCalls().nearList(h, true)
	var calls []string
	for _, l := range list {
		if len(calls) >= hamPromptCalls {
			break
		}
		if l.Call != rcall {
			calls = append(calls, l.Call)
		}
	}
	return buildHamPrompt(rcall, calls)
}

// estTokens: GPT-2 BPE splits a call sign into about one token per two
// characters plus the leading space ("KD8FDD" → " KD", "8", "F", "DD").
func estTokens(call string) int { return (len(call)+1)/2 + 1 }

func buildHamPrompt(rcall string, calls []string) string {
	if rcall == "" && len(calls) == 0 {
		return ""
	}
	var b strings.Builder
	tok := 0
	write := func(s string, t int) { b.WriteString(s); tok += t }
	if rcall != "" {
		write(rcall+" repeater. ", estTokens(rcall)+2)
	}
	rest := calls
	if len(rest) >= 2 {
		write(rest[0]+", this is "+rest[1]+", go ahead. ", estTokens(rest[0])+estTokens(rest[1])+6)
		rest = rest[2:]
	}
	if len(rest) > 0 {
		write("Checking in:", 3)
		n := 0
		for _, c := range rest {
			t := estTokens(c) + 1
			if tok+t > hamPromptTok-8 {
				break
			}
			if n > 0 {
				write(",", 1)
			}
			write(" "+c, t-1)
			n++
		}
		write(". ", 1)
	}
	if rcall != "" && tok+estTokens(rcall)+3 <= hamPromptTok {
		write("This is "+rcall+".", estTokens(rcall)+3)
	}
	return strings.TrimSpace(b.String())
}

// heardCalls runs the recogniser on a transcript. With word
// probabilities (whisper's verbose_json) they weight each call's
// confidence; without them the text alone is read. nil if none.
func (s *service) heardCalls(h Hit, text string, words []asr.Word) []heardCall {
	if !isHam(h.Category) || strings.TrimSpace(text) == "" && len(words) == 0 {
		return nil
	}
	hc := s.hamCalls()
	deadline := time.Now().Add(hamLookupSpend)
	r, byCall, _ := hc.recogniser(h)
	var toks []hamdb.Token
	if len(words) > 0 {
		pieces, ps, at := make([]string, len(words)), make([]float64, len(words)), make([]float64, len(words))
		for i, w := range words {
			pieces[i], ps[i], at[i] = w.Word, w.P, w.Start
		}
		toks = hamdb.TokensFromPieces(pieces, ps, at)
	} else {
		toks = hamdb.Tokens(text)
	}
	// a prompt echoed back on a dead carrier is not a list of calls heard
	if pr := s.hamPrompt(h); pr != "" && callPromptEcho(toks, pr) {
		return nil
	}
	lookups := 0
	rr := *r // a copy, so the lookup's deadline is this transcript's
	rr.Lookup = func(call string) (bool, float64) {
		if lookups >= 4 {
			return false, 0
		}
		lookups++
		l, ok := hc.lookup(call, deadline)
		if !ok {
			return false, 0
		}
		slat, slon := s.position()
		d := 0.0
		if l.Lat != 0 || l.Lon != 0 {
			d = freqdb.DistKm(slat, slon, l.Lat, l.Lon)
		}
		return true, d
	}
	ms := rr.Recognise(toks)
	if len(ms) == 0 {
		return nil
	}
	out := make([]heardCall, 0, min(len(ms), 6))
	for _, m := range ms {
		if len(out) >= 6 {
			break
		}
		c := heardCall{Call: m.Call, Confidence: m.Confidence, How: m.How, Heard: m.Heard, Licensed: m.Licensed, Role: m.Role,
			DistKm: math.Round(m.DistKm*10) / 10}
		if m.At >= 0 && len(words) > 0 {
			at := math.Round(m.At*10) / 10
			c.AtS = &at
		}
		l, ok := byCall[m.Call]
		if !ok && m.Licensed {
			l, ok = hc.lookup(m.Call, time.Time{}) // cached by the Lookup above
		}
		if ok {
			c.Name, c.City, c.State, c.Class = l.Name, l.City, l.State, l.ClassName
		}
		out = append(out, c)
	}
	return out
}

// callPromptEcho: the transcript repeats four or more of the prompt's calls
// in the prompt's order, which is whisper writing out its prompt.
func callPromptEcho(toks []hamdb.Token, prompt string) bool {
	pc := hamdb.FindCalls(prompt)
	if len(pc) < 4 {
		return false
	}
	var ws []string
	for _, t := range toks {
		ws = append(ws, t.Text)
	}
	tc := hamdb.FindCalls(strings.Join(ws, " "))
	if len(tc) < 4 {
		return false
	}
	idx := map[string]int{}
	for i, c := range pc {
		idx[c] = i
	}
	run, last := 0, -1
	for _, c := range tc {
		if i, ok := idx[c]; ok && i > last {
			run, last = run+1, i
			if run >= 4 {
				return true
			}
		}
	}
	return false
}

// keptWords: whisper's words from the segments the hallucination filter
// keeps (asr.Filter's no-speech rule), for heardCalls. None when the
// filter left no text.
func keptWords(res asr.Result, th asr.Thresholds, text string) []asr.Word {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	var out []asr.Word
	for _, sg := range res.Segments {
		if sg.NoSpeechProb > th.NoSpeech && sg.AvgLogprob < th.LogProb {
			continue
		}
		out = append(out, sg.Words...)
	}
	return out
}
