package main

// The broadcast cycle by zone and place (internal/wx Areas), the NWS zone
// outlines it is drawn with, and the listening schedule learnt from it.
//
//	GET /api/weather/areas          every zone forecast, outlook, place and section change heard
//	GET /api/weather/place/{id}     everything for one place ("morgantown-wv", "zone-WVZ509")
//	GET /api/weather/zones          zone outlines (public domain NWS geometry, fetched once, kept on disk)
//	GET /api/weather/schedule       next weather listen and why; per-section freshness
//
// Zone outlines: the zones the place lexicon lists near the station
// (internal/places reads the NWS zone list) are fetched from
// api.weather.gov one at a time, simplified to ~200 m and kept in
// wx/zones.json; nothing is fetched again once on disk. Without them the
// zones are still known by name, placed at their county.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/sworrl/spectranode/internal/freqdb"
	"github.com/sworrl/spectranode/internal/places"
	"github.com/sworrl/spectranode/internal/wx"
)

type zoneCache struct {
	Zones  []wx.Zone            `json:"zones"`
	Failed map[string]time.Time `json:"failed,omitempty"`
	Built  time.Time            `json:"built"`
}

func (h *wxHub) zonesPath() string { return filepath.Join(h.dir, "zones.json") }

func (h *wxHub) loadZones() zoneCache {
	var zc zoneCache
	if b, err := os.ReadFile(h.zonesPath()); err == nil {
		json.Unmarshal(b, &zc)
	}
	if zc.Failed == nil {
		zc.Failed = map[string]time.Time{}
	}
	return zc
}

// rebuildZones merges the lexicon's zone list with the outlines on disk and
// hands the result to the areas.
func (h *wxHub) rebuildZones() {
	zc := h.loadZones()
	have := map[string]wx.Zone{}
	for _, z := range zc.Zones {
		have[z.ID] = z
	}
	for _, z := range wx.ZonesFromLexicon(h.s.places.lexicon()) {
		if _, ok := have[z.ID]; !ok {
			have[z.ID] = z
		}
	}
	zs := make([]wx.Zone, 0, len(have))
	for _, z := range have {
		zs = append(zs, z)
	}
	sort.Slice(zs, func(i, j int) bool { return zs[i].ID < zs[j].ID })
	db := wx.NewZoneDB(zs)
	h.mu.Lock()
	h.zdb = db
	h.areas.SetRefs(db, h.gz)
	h.dirty = true
	h.mu.Unlock()
}

// fetchZones gets the outlines not yet on disk, gently, then stops.
func (h *wxHub) fetchZones(ctx context.Context) {
	lat, lon := h.s.position()
	zc := h.loadZones()
	got := map[string]bool{}
	for _, z := range zc.Zones {
		if len(z.Rings) > 0 {
			got[z.ID] = true
		}
	}
	var want []wx.Zone
	for _, z := range wx.ZonesFromLexicon(h.s.places.lexicon()) {
		if got[z.ID] || time.Since(zc.Failed[z.ID]) < 6*time.Hour {
			continue
		}
		if z.Lat != 0 && places.DistKm(lat, lon, z.Lat, z.Lon) > 260 {
			continue
		}
		want = append(want, z)
	}
	if len(want) == 0 {
		return
	}
	h.s.log.Info("fetching NWS zone outlines", "zones", len(want))
	cl := &http.Client{Timeout: 25 * time.Second}
	n := 0
	for i, z := range want {
		if ctx.Err() != nil {
			return
		}
		nz, err := fetchZone(ctx, cl, z.ID)
		if err != nil {
			zc.Failed[z.ID] = time.Now()
			h.s.log.Debug("zone outline", "zone", z.ID, "err", err)
			if n == 0 && i >= 3 {
				h.s.log.Info("zone outlines not reachable now; using zone names only", "err", err)
				break // offline: try again another time
			}
		} else {
			delete(zc.Failed, z.ID)
			replaced := false
			for j := range zc.Zones {
				if zc.Zones[j].ID == nz.ID {
					zc.Zones[j], replaced = nz, true
				}
			}
			if !replaced {
				zc.Zones = append(zc.Zones, nz)
			}
			n++
		}
		if n > 0 && (n%10 == 0 || i == len(want)-1) {
			h.saveZones(zc)
			h.rebuildZones()
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(700 * time.Millisecond):
		}
	}
	h.saveZones(zc)
	h.rebuildZones()
	h.s.log.Info("NWS zone outlines", "fetched", n, "of", len(want))
}

func (h *wxHub) saveZones(zc zoneCache) {
	zc.Built = time.Now().UTC()
	b, err := json.Marshal(zc)
	if err != nil {
		return
	}
	os.MkdirAll(h.dir, 0o755)
	tmp := h.zonesPath() + ".tmp"
	if os.WriteFile(tmp, b, 0o644) == nil {
		os.Rename(tmp, h.zonesPath())
	}
}

func fetchZone(ctx context.Context, cl *http.Client, id string) (wx.Zone, error) {
	req, _ := http.NewRequestWithContext(ctx, "GET", "https://api.weather.gov/zones/forecast/"+id, nil)
	req.Header.Set("User-Agent", "SpectraNode offline weather (github.com/sworrl/spectranode)")
	req.Header.Set("Accept", "application/geo+json")
	resp, err := cl.Do(req)
	if err != nil {
		return wx.Zone{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return wx.Zone{}, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return wx.Zone{}, err
	}
	var f struct {
		Geometry struct {
			Type        string          `json:"type"`
			Coordinates json.RawMessage `json:"coordinates"`
		} `json:"geometry"`
		Properties struct {
			ID    string   `json:"id"`
			Name  string   `json:"name"`
			State string   `json:"state"`
			CWA   []string `json:"cwa"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(b, &f); err != nil {
		return wx.Zone{}, err
	}
	var polys [][][][2]float64
	switch f.Geometry.Type {
	case "Polygon":
		var p [][][2]float64
		if err := json.Unmarshal(f.Geometry.Coordinates, &p); err != nil {
			return wx.Zone{}, err
		}
		polys = append(polys, p)
	case "MultiPolygon":
		if err := json.Unmarshal(f.Geometry.Coordinates, &polys); err != nil {
			return wx.Zone{}, err
		}
	default:
		return wx.Zone{}, fmt.Errorf("no geometry (%q)", f.Geometry.Type)
	}
	z := wx.Zone{ID: f.Properties.ID, Name: f.Properties.Name, State: f.Properties.State}
	if len(f.Properties.CWA) > 0 {
		z.CWA = f.Properties.CWA[0]
	}
	for _, p := range polys {
		if len(p) > 0 && len(p[0]) >= 4 {
			z.Rings = append(z.Rings, wx.Simplify(p[0], 0.002))
		}
	}
	if len(z.Rings) == 0 {
		return wx.Zone{}, fmt.Errorf("empty outline")
	}
	nz := wx.NewZoneDB([]wx.Zone{z}).Zones[0] // centre and bbox
	return nz, nil
}

// takeArea folds an NWR transcript into the areas (once per transcript).
func (h *wxHub) takeArea(hit Hit) {
	if hit.Category != freqdb.CatNWR || hit.Transcript == "" {
		return
	}
	st := h.station(hit)
	h.mu.Lock()
	if old := h.st[hit.FreqHz]; old != nil && old.Station.Call != "" {
		st.Call = old.Station.Call
	}
	res := h.areas.Take(st, hit.ID, hit.Start.In(time.Local), hit.Transcript)
	if res.Fresh {
		h.dirty = true
	}
	h.mu.Unlock()
	if time.Since(hit.Start) < 30*time.Minute {
		for _, c := range res.Changed {
			if c.Kind != "new" {
				h.s.log.Info("weather section updated", "tx", c.Tx, "section", c.Label, "kind", c.Kind, "summary", c.Summary)
			}
		}
	}
}

// plan is the listening plan for a transmitter (ok false before anything is known).
func (h *wxHub) plan(freq int64, now time.Time) (wx.Plan, bool) {
	if h == nil {
		return wx.Plan{}, false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.areas == nil || h.areas.Tx[fmt.Sprint(freq)] == nil {
		return wx.Plan{}, false
	}
	return h.areas.Plan(freq, now), true
}

// listenDone: a listen begun at start has heard every section that was due.
func (h *wxHub) listenDone(freq int64, start time.Time, due []string) (bool, string) {
	if h == nil {
		return false, ""
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.areas.ListenDone(freq, start, due)
}

func (h *wxHub) areaRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/weather/areas", func(w http.ResponseWriter, _ *http.Request) {
		h.mu.Lock()
		v := h.areas.View(time.Now())
		h.mu.Unlock()
		writeJSON(w, v)
	})
	mux.HandleFunc("GET /api/weather/place/{id}", func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		v, ok := h.areas.Place(r.PathValue("id"), time.Now())
		var b []byte
		if ok {
			b, _ = json.Marshal(v) // while locked: the view shares the series
		}
		h.mu.Unlock()
		if !ok {
			http.Error(w, "no such place heard", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write(b)
	})
	mux.HandleFunc("GET /api/weather/zones", func(w http.ResponseWriter, _ *http.Request) {
		h.mu.Lock()
		var zs []wx.Zone
		if h.zdb != nil {
			zs = append(zs, h.zdb.Zones...)
		}
		h.mu.Unlock()
		if zs == nil {
			zs = []wx.Zone{}
		}
		w.Header().Set("Cache-Control", "max-age=3600")
		writeJSON(w, map[string]any{"zones": zs, "source": "NWS public forecast zones (public domain), api.weather.gov, fetched once and kept on this station"})
	})
	mux.HandleFunc("GET /api/weather/schedule", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, h.schedule(time.Now()))
	})
}

// schedule is what the radios will do about the weather, and why.
func (h *wxHub) schedule(now time.Time) map[string]any {
	out := map[string]any{"smart": true, "every_fallback_min": h.s.cfg.WxEvery.Minutes()}
	e := h.s.scan
	var best int64
	if e != nil {
		e.mu.Lock()
		if c, ok := e.bestNWRLocked(); ok {
			best = c.FreqHz
			out["listening_to"] = map[string]any{"freq_hz": c.FreqHz, "name": c.Name}
		}
		out["last_listen"] = e.lastWx
		e.mu.Unlock()
		esc := h.s.ladder != nil && h.s.ladder.escalation().Escalated
		out["escalated"] = esc
		e.mu.Lock()
		due, why := e.wxDueLocked(esc)
		e.mu.Unlock()
		out["due_now"], out["due_why"] = due, why
	}
	var plans []wx.Plan
	h.mu.Lock()
	for _, t := range h.areas.Tx {
		p := h.areas.Plan(t.Station.FreqHz, now)
		plans = append(plans, p)
		if t.Station.FreqHz == best {
			out["next"], out["reason"] = p.Next, p.Reason
		}
	}
	h.mu.Unlock()
	sort.Slice(plans, func(i, j int) bool { return plans[i].FreqHz < plans[j].FreqHz })
	if plans == nil {
		plans = []wx.Plan{}
	}
	out["plans"] = plans
	return out
}

// wxDueLocked decides whether the weather listen is due (e.mu held). The
// schedule comes from the cycle heard (Areas.Plan): just after the hourly
// observation is due on the air, when a forecast or outlook is due its
// refresh, at once on bad weather; never more often than every 10 min, and
// at least every 2 h. Without a learnt plan it is every WxEvery as before.
func (e *engine) wxDueLocked(escalated bool) (bool, string) {
	if e.s.cfg.WxEvery <= 0 {
		return false, ""
	}
	c, ok := e.bestNWRLocked()
	if !ok {
		return false, ""
	}
	since := time.Since(e.lastWx)
	p, smart := e.s.wx.plan(c.FreqHz, time.Now())
	if !smart {
		if since < e.s.cfg.WxEvery {
			return false, ""
		}
		return true, fmt.Sprintf("listening to %s for the weather report", c.Name)
	}
	switch {
	case since < 10*time.Minute:
		return false, ""
	case escalated && since >= 15*time.Minute:
		return true, fmt.Sprintf("listening to %s: bad weather is likely, so every 15 min", c.Name)
	case p.Due:
		return true, fmt.Sprintf("listening to %s: %s", c.Name, p.Reason)
	case since >= 2*time.Hour:
		return true, fmt.Sprintf("listening to %s: no weather listen for 2 h", c.Name)
	}
	return false, ""
}
