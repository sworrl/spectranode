package main

// Place names on NOAA Weather Radio (internal/places). The lexicon of the
// towns, counties, rivers, gauges and observation sites within reach is
// built once from federal sources, cached under DATA_DIR/places, and
// rebuilt only when the station moves out of it or it is half a year old
// (from the cached downloads when offline). Each NWR transmitter gets a
// corrector that also learns from the transmitter's own broadcasts: which
// names it reads right, and the order of its round-up.

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/sworrl/spectranode/internal/asr"
	"github.com/sworrl/spectranode/internal/freqdb"
	"github.com/sworrl/spectranode/internal/places"
)

const placesMaxAge = 180 * 24 * time.Hour

type placeHub struct {
	s     *service
	dir   string
	mu    sync.Mutex
	lex   *places.Lexicon
	vocab *places.Vocab
	tx    map[int64]*txPlaces // per NWR frequency
	build bool                // a build is running
	ready []func()            // run when a new lexicon is in place
}

// txPlaces is one transmitter's corrector and what it has learned.
type txPlaces struct {
	c     *places.Corrector
	read  map[string]int // names heard read right, by key
	order *places.Order
	heard map[string]int // the same, as the lexicon spells them (the prompt)
}

func newPlaceHub(s *service) *placeHub {
	return &placeHub{s: s, dir: filepath.Join(s.cfg.DataDir, "places"), vocab: places.NewVocab(), tx: map[int64]*txPlaces{}}
}

func (p *placeHub) path() string { return filepath.Join(p.dir, "lexicon.json.zst") }

// lexicon is the current lexicon (nil until one is built).
func (p *placeHub) lexicon() *places.Lexicon {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.lex
}

// onReady registers f to run each time a new lexicon is put in place.
func (p *placeHub) onReady(f func()) {
	p.mu.Lock()
	p.ready = append(p.ready, f)
	p.mu.Unlock()
}

// load reads the saved lexicon and starts a build when there is none, it
// doesn't cover the station, or it is old.
func (p *placeHub) load(ctx context.Context) {
	l, err := places.Load(p.path())
	if err == nil {
		p.mu.Lock()
		p.lex = l
		p.mu.Unlock()
		p.s.log.Info("place lexicon", "entries", len(l.Entries), "built", l.Built.Format("2006-01-02"), "states", strings.Join(l.States, " "))
	}
	lat, lon := p.s.position()
	if l == nil || !l.Covers(lat, lon) || time.Since(l.Built) > placesMaxAge && !p.s.cfg.DBOffline {
		go p.rebuild(ctx)
	}
}

// moved: the station moved; rebuild around it when out of the lexicon.
func (p *placeHub) moved(ctx context.Context, lat, lon float64) {
	if l := p.lexicon(); l == nil || !l.Covers(lat, lon) {
		go p.rebuild(ctx)
	}
}

func (p *placeHub) rebuild(ctx context.Context) {
	p.mu.Lock()
	if p.build {
		p.mu.Unlock()
		return
	}
	p.build = true
	p.mu.Unlock()
	defer func() { p.mu.Lock(); p.build = false; p.mu.Unlock() }()

	lat, lon := p.s.position()
	var extra []places.Entry // NWR transmitters, from the frequency database
	for _, x := range p.s.db.Search(freqdb.Query{Lat: lat, Lon: lon, RadiusKm: 260, Categories: []string{freqdb.CatNWR}}) {
		if x.Lat == 0 && x.Lon == 0 {
			continue
		}
		if site := strings.TrimSpace(strings.TrimPrefix(x.Name, "NOAA Weather Radio")); site != "" {
			extra = append(extra, places.Entry{Name: site, Kind: places.KindNWR, State: x.State, Lat: x.Lat, Lon: x.Lon, Note: x.Callsign})
		}
	}
	t0 := time.Now()
	l, err := places.Build(ctx, places.Options{CacheDir: filepath.Join(p.dir, "raw"), UserAgent: p.s.cfg.UserAgent,
		Offline: p.s.cfg.DBOffline, Lat: lat, Lon: lon, Extra: extra,
		Log: func(f string, a ...any) { p.s.log.Info("places", "msg", fmt.Sprintf(f, a...)) }})
	if err != nil {
		p.s.log.Warn("place lexicon not built", "err", err)
		return
	}
	if err := l.Save(p.path()); err != nil {
		p.s.log.Warn("place lexicon not saved", "err", err)
	}
	p.mu.Lock()
	p.lex = l
	p.tx = map[int64]*txPlaces{} // correctors are rebuilt against it
	ready := append([]func(){}, p.ready...)
	p.mu.Unlock()
	st := l.Stats()
	p.s.log.Info("place lexicon built", "entries", len(l.Entries), "took", time.Since(t0).Round(time.Second), "states", strings.Join(l.States, " "),
		"towns", st[places.KindCity]+st[places.KindCDP]+st[places.KindLocal], "waters", st[places.KindWater]+st[places.KindLake], "gauges", st[places.KindGauge],
		"obs_sites", st[places.KindObs])
	for _, f := range ready {
		f()
	}
}

// txPos is where an NWR transmitter is: the matched database entry, the
// nearest NWR entry on the frequency, or the station.
func (p *placeHub) txPos(h Hit) (float64, float64) {
	if h.Match != nil && h.Match.Category == freqdb.CatNWR && (h.Match.Lat != 0 || h.Match.Lon != 0) {
		return h.Match.Lat, h.Match.Lon
	}
	lat, lon := p.s.position()
	if m, ok := p.s.db.Nearest(h.FreqHz, 1_000, lat, lon); ok && m.Category == freqdb.CatNWR && (m.Lat != 0 || m.Lon != 0) {
		return m.Lat, m.Lon
	}
	return lat, lon
}

// forTx is the transmitter's corrector (nil without a lexicon). Callers
// hold p.mu.
func (p *placeHub) forTx(h Hit) *txPlaces {
	if p.lex == nil {
		return nil
	}
	t := p.tx[h.FreqHz]
	if t == nil {
		lat, lon := p.txPos(h)
		t = &txPlaces{read: map[string]int{}, order: places.NewOrder(), heard: map[string]int{}}
		read := t.read
		t.c = &places.Corrector{Lex: p.lex, Lat: lat, Lon: lon, Common: p.vocab.Common, Between: t.order.Between, Strong: t.order.Strong,
			Read: func(k string) int { return read[k] }}
		p.tx[h.FreqHz] = t
	}
	return t
}

// learnLocked: what a transcript (before place correction) teaches its
// transmitter's corrector.
func (t *txPlaces) learnLocked(shown string) {
	for _, n := range t.c.Heard(shown) {
		t.read[places.Key(places.Spoken(n))]++
		t.heard[n]++
	}
	t.order.Learn(t.c.RoundUp(shown))
}

// fix corrects the place names of one NWR transcript (already through
// the NWR wording fixes) and learns from it; learn=false only corrects.
// It returns the text, the fixes and the lexicon version used ("" when
// there is no lexicon yet).
func (p *placeHub) fix(h Hit, shown string, learn bool) (string, []asr.Fix, string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	t := p.forTx(h)
	if t == nil {
		return shown, nil, ""
	}
	out, ch := t.c.Correct(shown)
	if learn {
		t.learnLocked(shown)
	}
	var fx []asr.Fix
	for _, c := range ch {
		fx = append(fx, asr.Fix{From: c.From, To: c.To, Why: fmt.Sprintf("place name (%s, %s, %.2f)", c.Context, c.Kind, c.Score)})
	}
	return out, fx, p.lex.Version()
}

// learnText adds a transcript's words to the ordinary-word vocabulary.
func (p *placeHub) learnText(text string) { p.vocab.Learn(text) }

// promptNames: the names most likely on this transmitter, for whisper.
func (p *placeHub) promptNames(h Hit) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	t := p.forTx(h)
	if t == nil {
		return nil
	}
	return p.lex.PromptNames(t.c.Lat, t.c.Lon, 80, t.heard)
}

// replay feeds the stored transcripts through again, oldest first: every
// one teaches the vocabulary and its transmitter's corrector, and NWR
// transcripts corrected with an older lexicon (or none) are corrected
// again from their raw text, which is kept. It returns how many changed.
func (s *service) replayPlaces() int {
	lex := s.places.lexicon()
	if lex == nil {
		return 0
	}
	ver := lex.Version()
	hits := s.hits.list(0, time.Time{})
	sort.Slice(hits, func(i, j int) bool { return hits[i].Start.Before(hits[j].Start) })
	s.places.mu.Lock()
	s.places.tx = map[int64]*txPlaces{} // learn from scratch, in order
	s.places.mu.Unlock()
	for _, h := range hits {
		if h.TxRaw != "" {
			s.places.learnText(h.TxRaw)
		} else {
			s.places.learnText(h.Transcript)
		}
	}
	changed := 0
	for _, h := range hits {
		if h.Transcript == "" || !isNWR(h) {
			continue
		}
		raw := h.TxRaw
		if raw == "" {
			raw = h.Transcript
		}
		shown, fixes := postFix(h, raw)
		text, pf, v := s.places.fix(h, shown, true)
		if h.TxLex == ver {
			continue // corrected with this lexicon already; learned from above
		}
		fixes = append(fixes, pf...)
		s.hits.update(h.ID, func(x *Hit) {
			x.Transcript, x.TxFixes, x.TxLex = text, fixes, v
			if len(fixes) > 0 {
				x.TxRaw = raw
			}
		})
		if text != h.Transcript {
			changed++
		}
	}
	return changed
}

func isNWR(h Hit) bool { return h.Category == freqdb.CatNWR || h.Match != nil && h.Match.Category == freqdb.CatNWR }

// placesStatus is for the API: what the lexicon holds and where from.
func (p *placeHub) status() map[string]any {
	l := p.lexicon()
	if l == nil {
		p.mu.Lock()
		b := p.build
		p.mu.Unlock()
		return map[string]any{"lexicon": nil, "building": b}
	}
	fi, _ := os.Stat(p.path())
	var size int64
	if fi != nil {
		size = fi.Size()
	}
	return map[string]any{"built": l.Built, "lat": l.Lat, "lon": l.Lon, "radius_km": l.RadiusKm, "states": l.States,
		"entries": len(l.Entries), "by_kind": l.Stats(), "sources": l.Sources, "bytes": size, "version": l.Version()}
}
