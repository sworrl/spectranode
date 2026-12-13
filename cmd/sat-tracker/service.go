package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/sworrl/spectranode/internal/bus"
	"github.com/sworrl/spectranode/internal/orbit"
)

// sat is one tracked satellite with its predictor and cached passes.
type sat struct {
	Entry
	tle    orbit.TLE
	pred   *orbit.Predictor
	passes []orbit.Pass
}

// TimedPass is a pass labelled with its satellite, for merged timelines.
type TimedPass struct {
	NORAD    int    `json:"norad"`
	Name     string `json:"name"`
	Category string `json:"category"`
	orbit.Pass
}

type service struct {
	cfg config
	log *slog.Logger
	bus *bus.Bus // nil when MQTT is disabled

	mu       sync.Mutex
	obs      orbit.Observer
	obsSrc   string
	tles     map[int]orbit.TLE // everything loaded, by NORAD
	groupOf  map[int]string
	loadedAt time.Time
	tleErr   string
	missing  []int  // wanted but in no feed
	sats     []*sat // tracked, in display order
	byID     map[int]*sat
	passTime time.Time // when passes were last computed

	rebuilt chan struct{}
}

func newService(cfg config, log *slog.Logger) *service {
	s := &service{
		cfg:     cfg,
		log:     log,
		obs:     cfg.Observer,
		obsSrc:  "config",
		tles:    map[int]orbit.TLE{},
		groupOf: map[int]string{},
		byID:    map[int]*sat{},
		rebuilt: make(chan struct{}, 1),
	}
	if saved, ok := loadObserver(cfg.DataDir); ok && cfg.GPSTopic != "" {
		s.obs, s.obsSrc = saved, "gps (last fix)"
		log.Info("using last GPS position", "lat", saved.LatDeg, "lon", saved.LonDeg)
	}
	return s
}

func (s *service) run(ctx context.Context) {
	go s.tleLoop(ctx)
	go s.publishLoop(ctx)
	// Passes slide forward: recompute every half hour so the window stays full.
	t := time.NewTicker(30 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.computePasses()
		}
	}
}

func (s *service) tleLoop(ctx context.Context) {
	for {
		ok := s.loadTLEs(ctx)
		if err := s.rebuild(); err != nil {
			s.log.Error("rebuild", "err", err)
		}
		retry := s.cfg.TLEEvery
		if !ok {
			retry = 30 * time.Minute
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(retry):
		}
	}
}

// loadTLEs fetches each Celestrak group and each extra feed once, then
// any wanted satellite still missing by catalogue number (only when
// Celestrak answered). The newest element set per satellite wins. It
// reports whether every fetch came from the network.
func (s *service) loadTLEs(ctx context.Context) bool {
	tles := map[int]orbit.TLE{}
	group := map[int]string{}
	fresh := true
	var errs []string
	add := func(ts []orbit.TLE, g string) {
		for _, t := range ts {
			if old, ok := tles[t.NORAD()]; !ok || t.Epoch.After(old.Epoch) {
				tles[t.NORAD()] = t
				if _, named := group[t.NORAD()]; !named || g != "feed" {
					group[t.NORAD()] = g
				}
			}
		}
	}
	type feed struct{ name, url, cache string }
	var feeds []feed
	for _, g := range s.cfg.TLEGroups {
		feeds = append(feeds, feed{g, s.cfg.TLEBase + "?GROUP=" + url.QueryEscape(g) + "&FORMAT=TLE", g + ".tle"})
	}
	for i, u := range s.cfg.TLEURLs {
		feeds = append(feeds, feed{"feed", u, fmt.Sprintf("feed-%d-%s", i, filepath.Base(u))})
	}
	celestrakOK := false
	for i, f := range feeds {
		src := orbit.Source{URL: f.url, CachePath: filepath.Join(s.cfg.DataDir, "tle", f.cache)}
		ts, err := src.LoadAll(ctx)
		if err != nil {
			fresh = false
			errs = append(errs, f.url+": "+err.Error())
			s.log.Warn("TLE feed", "url", f.url, "sets", len(ts), "err", err)
		} else if i < len(s.cfg.TLEGroups) {
			celestrakOK = true
		}
		add(ts, f.name)
	}
	for _, id := range s.wanted() {
		if _, ok := tles[id]; ok || !celestrakOK {
			continue
		}
		src := orbit.Source{
			URL:       s.cfg.TLEBase + "?CATNR=" + strconv.Itoa(id) + "&FORMAT=TLE",
			CachePath: filepath.Join(s.cfg.DataDir, "tle", "catnr-"+strconv.Itoa(id)+".tle"),
		}
		t, err := src.Load(ctx)
		if t.Line1 == "" {
			fresh = false
			errs = append(errs, fmt.Sprintf("%d: %v", id, err))
			s.log.Warn("TLE for catalogue number", "norad", id, "err", err)
			continue
		}
		add([]orbit.TLE{t}, "catnr")
	}
	var missing []int
	for _, id := range s.wanted() {
		if _, ok := tles[id]; !ok {
			missing = append(missing, id)
		}
	}
	s.mu.Lock()
	if len(tles) > 0 {
		s.tles, s.groupOf, s.loadedAt = tles, group, time.Now()
	}
	s.tleErr = ""
	if len(errs) > 0 {
		s.tleErr = fmt.Sprint(errs)
	}
	s.missing = missing
	s.mu.Unlock()
	s.log.Info("TLEs loaded", "sets", len(tles), "fresh", fresh, "missing", missing)
	return fresh
}

// wanted lists the catalogue numbers to track, in display order.
func (s *service) wanted() []int {
	var ids []int
	seen := map[int]bool{}
	add := func(id int) {
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	if s.cfg.Defaults {
		for _, e := range catalog {
			add(e.NORAD)
		}
	}
	for _, id := range s.cfg.Extra {
		add(id)
	}
	return ids
}

// rebuild makes predictors for every tracked satellite from the current
// TLEs and observer, then recomputes passes.
func (s *service) rebuild() error {
	s.mu.Lock()
	obs, tles, group := s.obs, s.tles, s.groupOf
	s.mu.Unlock()
	if obs.LatDeg == 0 && obs.LonDeg == 0 {
		return nil // waiting for the first GPS fix
	}
	ids := s.wanted()
	if s.cfg.TrackAll {
		var rest []int
		for id := range tles {
			rest = append(rest, id)
		}
		sort.Ints(rest)
		ids = append(ids, rest...)
	}
	entries := map[int]Entry{}
	for _, e := range catalog {
		entries[e.NORAD] = e
	}
	var sats []*sat
	byID := map[int]*sat{}
	for _, id := range ids {
		if byID[id] != nil {
			continue
		}
		t, ok := tles[id]
		if !ok {
			continue
		}
		e, ok := entries[id]
		if !ok {
			e = Entry{NORAD: id, Name: t.Name, Category: categoryOf(group[id])}
		}
		p, err := orbit.NewPredictor(t, obs)
		if err != nil {
			s.log.Warn("skipping satellite", "norad", id, "name", t.Name, "err", err)
			continue
		}
		st := &sat{Entry: e, tle: t, pred: p}
		sats = append(sats, st)
		byID[id] = st
	}
	if len(sats) == 0 {
		if len(tles) == 0 {
			return errors.New("no TLEs loaded")
		}
		return errors.New("none of the requested satellites are in the loaded TLEs")
	}
	s.mu.Lock()
	s.sats, s.byID = sats, byID
	s.mu.Unlock()
	s.computePasses()
	select {
	case s.rebuilt <- struct{}{}:
	default:
	}
	return nil
}

func categoryOf(group string) string {
	switch group {
	case "stations":
		return "station"
	case "amateur":
		return "amateur"
	case "weather", "noaa", "goes":
		return "weather"
	case "visual":
		return "visual"
	}
	return "other"
}

// computePasses predicts the pass window for every tracked satellite.
func (s *service) computePasses() {
	s.mu.Lock()
	sats := s.sats
	s.mu.Unlock()
	if len(sats) == 0 {
		return
	}
	now := time.Now().Truncate(time.Second)
	window := time.Duration(s.cfg.PassHours * float64(time.Hour))
	start := time.Now()
	res := make([][]orbit.Pass, len(sats))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for i, st := range sats {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer func() { <-sem; wg.Done() }()
			res[i] = st.pred.Passes(now, window, s.cfg.MinEl)
		}()
	}
	wg.Wait()
	s.mu.Lock()
	for i, st := range sats {
		st.passes = res[i]
	}
	s.passTime = now
	s.mu.Unlock()
	s.log.Info("passes predicted", "sats", len(sats), "took", time.Since(start).Round(time.Millisecond))
	s.publishNext()
}

// timeline merges every tracked satellite's passes between now and
// now+window whose maximum elevation reaches minEl, sorted by AOS.
// A pass in progress is included.
func (s *service) timeline(now time.Time, window time.Duration, minEl float64) []TimedPass {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []TimedPass
	end := now.Add(window)
	for _, st := range s.sats {
		for _, p := range st.passes {
			if p.LOS.Before(now) || p.AOS.After(end) || p.MaxElDeg < minEl {
				continue
			}
			out = append(out, TimedPass{NORAD: st.NORAD, Name: st.Name, Category: st.Category, Pass: p})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].AOS.Before(out[j].AOS) })
	return out
}

// onGPS follows node-agent's retained position. Re-predict only after
// moving more than 2 km; pass times shift by seconds per few km.
func (s *service) onGPS(_ string, payload []byte) {
	var p struct {
		Fixed bool    `json:"fixed"`
		Lat   float64 `json:"lat"`
		Lon   float64 `json:"lon"`
		AltM  float64 `json:"alt_m"`
	}
	if json.Unmarshal(payload, &p) != nil || !p.Fixed {
		return
	}
	s.mu.Lock()
	moved := distKm(s.obs.LatDeg, s.obs.LonDeg, p.Lat, p.Lon)
	first := s.obsSrc != "gps"
	if first || moved > 2 {
		s.obs, s.obsSrc = orbit.Observer{LatDeg: p.Lat, LonDeg: p.Lon, AltM: p.AltM}, "gps"
	}
	obs := s.obs
	s.mu.Unlock()
	if !first && moved <= 2 {
		return
	}
	s.log.Info("observer updated from GPS", "lat", obs.LatDeg, "lon", obs.LonDeg, "moved_km", math.Round(moved))
	if err := saveObserver(s.cfg.DataDir, obs); err != nil {
		s.log.Warn("persist observer", "err", err)
	}
	go func() {
		if err := s.rebuild(); err != nil {
			s.log.Error("rebuild", "err", err)
		}
	}()
}

func distKm(lat1, lon1, lat2, lon2 float64) float64 {
	r := math.Pi / 180
	a := math.Sin((lat2-lat1)*r/2)*math.Sin((lat2-lat1)*r/2) +
		math.Cos(lat1*r)*math.Cos(lat2*r)*math.Sin((lon2-lon1)*r/2)*math.Sin((lon2-lon1)*r/2)
	return 2 * 6371 * math.Asin(math.Sqrt(a))
}

func loadObserver(dir string) (orbit.Observer, bool) {
	var o orbit.Observer
	b, err := os.ReadFile(filepath.Join(dir, "observer.json"))
	if err != nil || json.Unmarshal(b, &o) != nil || (o.LatDeg == 0 && o.LonDeg == 0) {
		return o, false
	}
	return o, true
}

func saveObserver(dir string, o orbit.Observer) error {
	b, _ := json.Marshal(o)
	tmp := filepath.Join(dir, "observer.json.tmp")
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, "observer.json"))
}

// publishNext sends the next few passes (retained) for dashboards.
func (s *service) publishNext() {
	if s.bus == nil {
		return
	}
	next := s.timeline(time.Now(), 24*time.Hour, 10)
	if len(next) > 12 {
		next = next[:12]
	}
	s.bus.PublishJSON(s.bus.Topic("next"), true, next)
}

// publishLoop publishes the satellites above the horizon whenever that set
// changes, checking every 5 s.
func (s *service) publishLoop(ctx context.Context) {
	if s.bus == nil {
		return
	}
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	last := "-"
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.rebuilt:
		case <-t.C:
		}
		var up []map[string]any
		key := ""
		for _, v := range s.views(time.Now(), false) {
			if v.Now != nil && v.Now.Visible {
				up = append(up, map[string]any{"norad": v.NORAD, "name": v.Name, "az_deg": v.Now.AzDeg, "el_deg": v.Now.ElDeg})
				key += strconv.Itoa(v.NORAD) + ","
			}
		}
		if key != last {
			last = key
			if up == nil {
				up = []map[string]any{}
			}
			s.bus.PublishJSON(s.bus.Topic("visible"), true, up)
		}
	}
}
