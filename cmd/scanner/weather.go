package main

// Weather from the air: every NOAA Weather Radio transcript is parsed into
// a weather picture (internal/wx), and every transcript of any channel is
// folded into the codex, a coalesced chronological log of what was said.
// Nothing here touches the internet; the gazetteer that places roundup
// towns on the map comes from the place lexicon (places.go) and the
// frequency database already on disk.

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/sworrl/spectranode/internal/freqdb"
	"github.com/sworrl/spectranode/internal/wx"
)

const wxParserVersion = 2

type wxHub struct {
	s        *service
	novMu    sync.Mutex
	novelty  map[string][2]int // transcript id → new sentences, all sentences
	mu       sync.Mutex
	st       map[int64]*wx.State // per NWR channel
	gz       *wx.Gazetteer
	codex    *wx.Codex
	areas    *wx.Areas  // the cycle by zone and place (wxareas.go)
	zdb      *wx.ZoneDB // NWS forecast zones near the station
	dirty    bool
	dir      string
	plVer    string // place lexicon the saved picture was built with
	parseVer int    // parser version the saved picture was built with
}

func newWxHub(s *service) *wxHub {
	return &wxHub{s: s, st: map[int64]*wx.State{}, codex: wx.NewCodex(), areas: wx.NewAreas(), dir: filepath.Join(s.cfg.DataDir, "scanner", "wx")}
}

// run restores saved state, folds in every transcript the hit store
// already holds, then saves now and then.
func (h *wxHub) run(ctx context.Context) {
	h.load()
	h.rebuildGazetteer()
	h.rebuildZones()
	h.applyPlaces()
	h.s.places.onReady(func() { h.rebuildGazetteer(); h.rebuildZones(); h.applyPlaces(); h.save(); go h.fetchZones(ctx) })
	go h.fetchZones(ctx)
	hits := h.s.hits.list(0, time.Time{})
	sort.Slice(hits, func(i, j int) bool { return hits[i].Start.Before(hits[j].Start) })
	for _, hit := range hits {
		h.ingest(hit)
	}
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			h.save()
			return
		case <-t.C:
			h.save()
		}
	}
}

// rebuildGazetteer places towns from broadcast licences near us.
func (h *wxHub) rebuildGazetteer() {
	lat, lon := h.s.position()
	hits := h.s.db.Search(freqdb.Query{Lat: lat, Lon: lon, RadiusKm: 600, LocalOnly: true,
		Categories: []string{freqdb.CatBroadcastFM, freqdb.CatBroadcastAM}})
	ps := make([]wx.Place, 0, len(hits))
	for _, x := range hits {
		if x.City != "" {
			ps = append(ps, wx.Place{Name: x.City, State: x.State, Lat: x.Lat, Lon: x.Lon})
		}
	}
	g := wx.NewGazetteer(ps).WithLexicon(h.s.places.lexicon())
	h.mu.Lock()
	h.gz = g
	h.areas.SetRefs(h.zdb, g)
	h.mu.Unlock()
	h.s.log.Info("weather gazetteer", "licences", len(ps))
}

// ingest takes one finished transcript.
func (h *wxHub) ingest(hit Hit) {
	if hit.Transcript == "" {
		return
	}
	heard := hit.Start.In(time.Local)
	line := wx.Line{ID: hit.ID, Start: heard, FreqHz: hit.FreqHz, Name: hit.Name, Category: hit.Category, Text: hit.Transcript}
	if hit.Category != freqdb.CatNWR {
		h.codex.Add(line, nil)
		return
	}
	h.takeArea(hit) // once per transcript, before the codex's own once-only check
	r := wx.Parse(hit.Transcript, heard, hit.ID)
	added, fresh, total := h.codex.AddCount(line, r.Sentences)
	if !added {
		return // already folded in (restored from disk)
	}
	h.noteNovelty(hit.ID, fresh, total)
	h.mu.Lock()
	defer h.mu.Unlock()
	st := h.st[hit.FreqHz]
	if st == nil {
		st = wx.NewState(h.station(hit))
		h.st[hit.FreqHz] = st
	}
	st.Merge(r, h.gz)
	h.dirty = true
}

// applyPlaces brings stored transcripts and the weather picture in line
// with the current place lexicon and parser version.
func (h *wxHub) applyPlaces() {
	lex := h.s.places.lexicon()
	t0 := time.Now()
	var n int
	plVer := h.plVer
	if lex != nil {
		n = h.s.replayPlaces()
		plVer = lex.Version()
	}
	h.mu.Lock()
	same := (lex == nil || h.plVer == lex.Version()) && h.parseVer == wxParserVersion
	h.mu.Unlock()
	if same {
		h.s.log.Info("place names replayed", "transcripts_corrected", n, "took", time.Since(t0).Round(time.Second))
		return
	}
	hits := h.s.hits.list(0, time.Time{})
	sort.Slice(hits, func(i, j int) bool { return hits[i].Start.Before(hits[j].Start) })
	fresh := map[int64]*wx.State{}
	first := map[int64]time.Time{}
	h.mu.Lock()
	for _, hit := range hits {
		if hit.Transcript == "" || hit.Category != freqdb.CatNWR {
			continue
		}
		st := fresh[hit.FreqHz]
		if st == nil {
			if old := h.st[hit.FreqHz]; old != nil {
				st = wx.NewState(old.Station)
				st.Station.LastHeard, st.Station.Reports = time.Time{}, 0
			} else {
				st = wx.NewState(h.station(hit))
			}
			fresh[hit.FreqHz], first[hit.FreqHz] = st, hit.Start
		}
		st.Merge(wx.Parse(hit.Transcript, hit.Start.In(time.Local), hit.ID), h.gz)
	}
	for f, old := range h.st {
		if st := fresh[f]; st != nil {
			st.KeepOlder(old, first[f], h.gz)
		} else {
			fresh[f] = old
		}
	}
	h.st, h.plVer, h.parseVer, h.dirty = fresh, plVer, wxParserVersion, true
	// the areas too: names resolve differently with the new lexicon
	ar := wx.NewAreas()
	ar.SetRefs(h.zdb, h.gz)
	h.areas = ar
	h.mu.Unlock()
	for _, hit := range hits {
		h.takeArea(hit)
	}
	c := h.codex.Rewrite(freqdb.CatNWR, func(freqHz int64, text string) string {
		out, _, _ := h.s.places.fix(Hit{FreqHz: freqHz, Category: freqdb.CatNWR}, text, false)
		return out
	})
	h.s.log.Info("weather re-parsed with the place lexicon", "transcripts_corrected", n, "codex_sentences", c, "stations", len(fresh),
		"took", time.Since(t0).Round(time.Second))
}

// onMeshText adds a Meshtastic text message (from a LoRa node) to the codex.
func (h *wxHub) onMeshText(_ string, payload []byte) {
	var m struct {
		ID       string    `json:"id"`
		Time     time.Time `json:"time"`
		FreqHz   int64     `json:"freq_hz"`
		Preset   string    `json:"preset"`
		Channel  string    `json:"channel"`
		FromName string    `json:"from_name"`
		Text     string    `json:"text"`
	}
	if json.Unmarshal(payload, &m) != nil || m.Text == "" || m.ID == "" {
		return
	}
	name := "Meshtastic " + m.Preset
	if m.Channel != "" && m.Channel != m.Preset {
		name += " / " + m.Channel
	}
	h.codex.Add(wx.Line{ID: m.ID, Start: m.Time.In(time.Local), FreqHz: m.FreqHz, Name: name, Category: "meshtastic",
		Text: m.FromName + ": " + m.Text}, nil)
	h.mu.Lock()
	h.dirty = true
	h.mu.Unlock()
}

func (h *wxHub) noteNovelty(id string, fresh, total int) {
	h.novMu.Lock()
	defer h.novMu.Unlock()
	if h.novelty == nil {
		h.novelty = map[string][2]int{}
	}
	h.novelty[id] = [2]int{fresh, total}
	if len(h.novelty) > 200 {
		for k := range h.novelty {
			delete(h.novelty, k)
			break
		}
	}
}

// Novelty reports what share of a transcript's sentences were new; ok is
// false until the transcript has been folded in.
func (h *wxHub) Novelty(id string) (share float64, total int, ok bool) {
	h.novMu.Lock()
	defer h.novMu.Unlock()
	n, ok := h.novelty[id]
	if !ok || n[1] == 0 {
		return 0, n[1], ok
	}
	return float64(n[0]) / float64(n[1]), n[1], true
}

// station describes an NWR channel from the database entry nearest us.
func (h *wxHub) station(hit Hit) wx.Station {
	st := wx.Station{FreqHz: hit.FreqHz, Name: hit.Name}
	lat, lon := h.s.position()
	if m, ok := h.s.db.Nearest(hit.FreqHz, 1_000, lat, lon); ok && m.Category == freqdb.CatNWR {
		st.Call, st.Name, st.Lat, st.Lon = m.Callsign, m.Name, m.Lat, m.Lon
	}
	if st.Lat == 0 && st.Lon == 0 {
		st.Lat, st.Lon = lat, lon
	}
	return st
}

type wxSaved struct {
	States   map[string]*wx.State `json:"states"`
	Codex    wx.Snapshot          `json:"codex"`
	Places   string               `json:"places_lexicon,omitempty"` // lexicon version the names were corrected with
	ParseVer int                  `json:"parse_ver,omitempty"`      // parser version the weather picture was built with
	Areas    *wx.Areas            `json:"areas,omitempty"`          // the cycle by zone and place (wxareas.go)
}

func (h *wxHub) load() {
	b, err := os.ReadFile(filepath.Join(h.dir, "wx.json"))
	if err != nil {
		return
	}
	var sv wxSaved
	if err := json.Unmarshal(b, &sv); err != nil {
		h.s.log.Warn("weather state unreadable; rebuilding from transcripts", "err", err)
		return
	}
	h.mu.Lock()
	h.plVer = sv.Places
	h.parseVer = sv.ParseVer
	if sv.Areas != nil && sv.Areas.Version == wx.AreasVersion { // else rebuilt from the transcripts by run()
		h.areas = sv.Areas
		h.areas.SetRefs(h.zdb, h.gz)
	}
	for k, st := range sv.States {
		if f, err := strconv.ParseInt(k, 10, 64); err == nil {
			h.st[f] = st
		}
	}
	h.mu.Unlock()
	h.codex.Restore(sv.Codex)
}

func (h *wxHub) save() {
	snap, cdirty := h.codex.Snapshot()
	h.mu.Lock()
	if !h.dirty && !cdirty {
		h.mu.Unlock()
		return
	}
	sv := wxSaved{States: map[string]*wx.State{}, Codex: snap, Places: h.plVer, ParseVer: h.parseVer, Areas: h.areas}
	for f, st := range h.st {
		sv.States[strconv.FormatInt(f, 10)] = st
	}
	b, err := json.Marshal(sv)
	h.dirty = false
	h.mu.Unlock()
	if err != nil {
		return
	}
	os.MkdirAll(h.dir, 0o755)
	tmp := filepath.Join(h.dir, "wx.json.tmp")
	if os.WriteFile(tmp, b, 0o644) == nil {
		os.Rename(tmp, filepath.Join(h.dir, "wx.json"))
	}
}

// view picks the station with the freshest home-town observation (the
// RV may hear several as it moves) and lists the others.
func (h *wxHub) view(now time.Time) map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	var best *wx.State
	var others []wx.Station
	for _, st := range h.st {
		if best == nil || fresher(st, best) {
			if best != nil {
				others = append(others, best.Station)
			}
			best = st
		} else {
			others = append(others, st.Station)
		}
	}
	if best == nil {
		return map[string]any{"station": nil, "note": "no NOAA Weather Radio transcript yet", "sensors": h.nearbySensors()}
	}
	v := best.View(now)
	b, _ := json.Marshal(v)
	var out map[string]any
	json.Unmarshal(b, &out)
	out["other_stations"] = others
	out["home"] = best.Home
	out["sensors"] = h.nearbySensors()
	if h.areas != nil { // additions only: /api/weather stays as it was
		p := h.areas.Plan(best.Station.FreqHz, now)
		out["next_listen"] = map[string]any{"at": p.Next, "reason": p.Reason, "due": p.Due}
	}
	return out
}

// nearbySensors are weather stations heard directly (rtl_433) in the last
// two hours: the closest thing to a reading outside our own door.
func (h *wxHub) nearbySensors() []Sensor {
	out := []Sensor{}
	for _, s := range h.s.sensors.list() {
		if s.Category == "weather" && time.Since(s.LastSeen) < 2*time.Hour {
			out = append(out, s)
		}
	}
	return out
}

func fresher(a, b *wx.State) bool {
	at, bt := a.Station.LastHeard, b.Station.LastHeard
	if a.Current != nil && b.Current != nil {
		at, bt = a.Current.ObsTime, b.Current.ObsTime
	}
	return at.After(bt)
}

func (h *wxHub) routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/weather", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, h.view(time.Now()))
	})
	h.areaRoutes(mux)
	mux.HandleFunc("GET /api/places", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, h.s.places.status())
	})
	mux.HandleFunc("GET /api/codex", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		cq := wx.Query{Text: q.Get("q"), Category: q.Get("cat"), Kind: q.Get("kind")}
		cq.Limit, _ = strconv.Atoi(q.Get("limit"))
		cq.Before, _ = time.Parse(time.RFC3339Nano, q.Get("before"))
		cq.After, _ = time.Parse(time.RFC3339Nano, q.Get("after"))
		if f, err := strconv.ParseFloat(q.Get("freq"), 64); err == nil {
			if f < 10_000 { // MHz
				f *= 1e6
			}
			cq.FreqHz = int64(f + 0.5)
		}
		es := h.codex.Find(cq)
		if es == nil {
			es = []wx.Entry{}
		}
		out := map[string]any{"entries": es}
		if len(es) > 0 {
			out["next_before"] = es[len(es)-1].FirstHeard.Format(time.RFC3339Nano)
		}
		writeJSON(w, out)
	})
}
