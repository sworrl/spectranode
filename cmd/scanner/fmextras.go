package main

// Glue between the FM listen and the station catalogue (internal/stations)
// and song ID (fmsong.go).
//
// The catalogue lives in DATA_DIR/stations/: catalogue.json.gz (built from
// the FCC files freqdb already keeps in DATA_DIR/freqdb/raw/fcc, plus the
// Wikipedia formats and Radio-Browser caches beside it), reach-cache.json.gz
// (terrain verdicts) and calibration.json (measured against predicted).
// Everything works offline from those files; a weekly rebuild refreshes
// them when the network allows.

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sworrl/spectranode/internal/fm"
	"github.com/sworrl/spectranode/internal/stations"
	"github.com/sworrl/spectranode/internal/terrain"
)

const fmRxAGLm = stations.DefaultRxAGLm

type fmExtras struct {
	h    *fmHub
	dir  string
	mu   sync.RWMutex
	cat  *stations.Catalogue
	err  string
	song *fmSongs
}

func newFMExtras(h *fmHub) *fmExtras {
	x := &fmExtras{h: h, dir: filepath.Join(h.s.cfg.DataDir, "stations")}
	x.song = newFMSongs(x)
	return x
}

func (x *fmExtras) catalogue() *stations.Catalogue {
	x.mu.RLock()
	defer x.mu.RUnlock()
	return x.cat
}

// run loads (or builds) the catalogue, profiles the terrain around the
// station once, and rebuilds weekly.
func (x *fmExtras) run(ctx context.Context) {
	go x.song.run(ctx)
	path := filepath.Join(x.dir, "catalogue.json.gz")
	if c, err := stations.Load(path); err == nil {
		x.install(c)
		x.h.s.log.Info("station catalogue loaded", "rows", c.Len(), "built", c.Built())
	}
	for {
		c := x.catalogue()
		if c == nil || time.Since(c.Built()) > 7*24*time.Hour {
			if err := x.build(ctx, path); err != nil {
				x.mu.Lock()
				x.err = err.Error()
				x.mu.Unlock()
				x.h.s.log.Warn("station catalogue build", "err", err)
			}
		}
		x.profile(ctx)
		if !sleepCtx(ctx, 6*time.Hour) {
			return
		}
	}
}

func (x *fmExtras) build(ctx context.Context, path string) error {
	os.MkdirAll(x.dir, 0o755)
	c, err := stations.Build(ctx, stations.Options{FCCDir: filepath.Join(x.h.s.cfg.DataDir, "freqdb", "raw", "fcc"),
		CacheDir: x.dir, UserAgent: stations.DefaultUserAgent,
		Log: func(f string, a ...any) { x.h.s.log.Info("stations", "msg", sprintf(f, a...)) }})
	if err != nil {
		return err
	}
	if err := c.Save(path); err != nil {
		return err
	}
	x.install(c)
	return nil
}

func (x *fmExtras) install(c *stations.Catalogue) {
	if rc, err := stations.OpenReachCache(filepath.Join(x.dir, "reach-cache.json.gz")); err == nil {
		c.SetReachCache(rc)
	}
	if cal, err := stations.OpenCalibration(filepath.Join(x.dir, "calibration.json")); err == nil {
		c.SetCalibration(cal)
	}
	lat, lon := x.h.s.position()
	c.SetReceiver(lat, lon)
	x.mu.Lock()
	x.cat, x.err = c, ""
	x.mu.Unlock()
}

// profile assesses terrain to every FM-band station within 150 km that
// the reach cache lacks (normally none: the cache was made once).
func (x *fmExtras) profile(ctx context.Context) {
	c := x.catalogue()
	if c == nil {
		return
	}
	rc, err := stations.OpenReachCache(filepath.Join(x.dir, "reach-cache.json.gz"))
	if err != nil {
		return
	}
	lat, lon := x.h.s.position()
	dem := terrain.New(filepath.Join(x.dir, "terrain"))
	st, err := rc.AssessNear(ctx, dem, c, lat, lon, 150, nil)
	if st.Profiled > 0 || err != nil {
		x.h.s.log.Info("station reach", "stations", st.Stations, "cached", st.Cached, "profiled", st.Profiled, "no_data", st.NoData, "err", err)
		c.SetReachCache(rc)
	}
}

func (x *fmExtras) onTune(f int64)   { x.song.onTune(f) }
func (x *fmExtras) feed(m []float32) { x.song.feed(m) }

// candidates are the catalogue rows a frequency and PI point to, best first.
func (x *fmExtras) locate(freq int64, pi uint16) (stations.Located, bool) {
	c := x.catalogue()
	if c == nil || freq == 0 {
		return stations.Located{}, false
	}
	lat, lon := x.h.s.position()
	khz := int(freq / 1000)
	if pi != 0 {
		for _, l := range c.ByPI(pi, lat, lon) {
			if l.KHz == khz {
				return l, true
			}
		}
	}
	return c.AtFrequency(lat, lon, khz, 0)
}

func (x *fmExtras) withHeard(l stations.Located) stations.Located {
	if hd, ok := x.h.scan.heardAt(l.FreqHz); ok {
		l.Heard = &stations.Heard{RSSIdB: hd.RSSI, SNRdB: hd.SNRdB, PIOK: hd.PI != "" && hd.PI == l.PI, At: hd.At}
	}
	return l
}

// stationFor is the catalogue row for the state and scan views (nil when
// there is none or no catalogue yet; the console says so).
func (x *fmExtras) stationFor(freq int64, pi uint16) any {
	if l, ok := x.locate(freq, pi); ok {
		l = x.withHeard(l)
		return &l
	}
	return nil
}

func (x *fmExtras) callFor(freq int64, pi uint16) string {
	if l, ok := x.locate(freq, pi); ok {
		return l.Call
	}
	return ""
}

// callForPI is the call sign a PI encodes (NRSC-4-B), or "".
func (x *fmExtras) callForPI(pi uint16) string {
	c, _ := stations.CallFromPI(pi)
	return c
}

func (x *fmExtras) knownCall(call string) bool {
	c := x.catalogue()
	if c == nil {
		return true
	}
	return len(c.ByCall(call)) > 0 || len(c.ByCall(call+"-FM")) > 0
}

// noteMeasured feeds a measurement to the reach calibration.
func (x *fmExtras) noteMeasured(freq int64, snr float64, pi uint16) {
	c := x.catalogue()
	if c == nil {
		return
	}
	call := ""
	if l, ok := x.locate(freq, pi); ok && pi != 0 && l.PI == stations.FormatPI(pi) {
		call = l.Call
	}
	c.NoteMeasured(call, int(freq/1000), snr, time.Now())
}

func (x *fmExtras) nowPlaying(freq int64, rs fm.RDSState) *fmNowPlaying {
	return x.song.nowPlaying(freq, rs)
}
func (x *fmExtras) logDJSong(seg fmTalkSeg) { x.song.logDJ(seg) }

func (x *fmExtras) routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/scanner/fm/stations", func(w http.ResponseWriter, r *http.Request) {
		c := x.catalogue()
		if c == nil {
			x.mu.RLock()
			e := x.err
			x.mu.RUnlock()
			if e == "" {
				e = "the station catalogue is still being built"
			}
			httpErr(w, http.StatusServiceUnavailable, errors.New(e))
			return
		}
		q := r.URL.Query()
		lat, lon := x.h.s.position()
		if v, err := strconv.ParseFloat(q.Get("lat"), 64); err == nil {
			lat = v
		}
		if v, err := strconv.ParseFloat(q.Get("lon"), 64); err == nil {
			lon = v
		}
		radius, _ := strconv.ParseFloat(q.Get("radius_km"), 64)
		if radius <= 0 || radius > 1000 {
			radius = 150
		}
		limit, _ := strconv.Atoi(q.Get("limit"))
		if limit <= 0 || limit > 2000 {
			limit = 200
		}
		services := splitCSV(strings.ToUpper(q.Get("service")))
		var rows []stations.Located
		if text := strings.TrimSpace(q.Get("q")); text != "" {
			rows = c.Search(text, lat, lon, 2000)
		} else {
			rows = c.Near(lat, lon, radius, services, 0)
		}
		genres, reaches := splitCSV(strings.ToLower(q.Get("genre"))), splitCSV(strings.ToLower(q.Get("reach")))
		out := []stations.Located{}
		for _, l := range rows {
			if len(services) > 0 && !slices.Contains(services, l.Service) {
				continue
			}
			if len(genres) > 0 && !slices.Contains(genres, strings.ToLower(l.Genre)) {
				continue
			}
			if len(reaches) > 0 && !slices.Contains(reaches, l.Reach.Verdict) {
				continue
			}
			out = append(out, x.withHeard(l))
		}
		// Local first: what is heard or predicted to come in, then distance.
		rank := map[string]int{"heard": 0, "strong": 1, "listenable": 2, "fringe": 3, "unknown": 4, "unlikely": 5, "not_heard": 6}
		if q.Get("q") == "" {
			slices.SortStableFunc(out, func(a, b stations.Located) int {
				if d := rank[a.Reach.Verdict] - rank[b.Reach.Verdict]; d != 0 {
					return d
				}
				if a.DistanceKm < b.DistanceKm {
					return -1
				}
				if a.DistanceKm > b.DistanceKm {
					return 1
				}
				return 0
			})
		}
		n := len(out)
		if len(out) > limit {
			out = out[:limit]
		}
		writeJSON(w, map[string]any{"count": n, "rx": map[string]float64{"lat": lat, "lon": lon}, "stations": out,
			"sources": c.Sources(), "genres": stations.Genres(), "built": c.Built()})
	})
	x.song.routes(mux)
}

func splitCSV(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
