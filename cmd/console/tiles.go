package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Base maps, served through /tiles/{id}/{z}/{x}/{y} and cached on disk, the
// way WanderMage does it: the browser never talks to a tile server, so there
// are no usage-policy warnings, and every tile once seen keeps working when
// the RV loses its uplink. tile.openstreetmap.org is deliberately absent; its
// policy forbids this kind of use.
type tileSource struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Group       string `json:"group"`
	Overlay     bool   `json:"overlay,omitempty"`
	Dark        bool   `json:"dark,omitempty"`
	Labels      string `json:"labels,omitempty"` // overlay drawn on top by default
	MaxZoom     int    `json:"max_zoom"`
	Attribution string `json:"attribution"`
	// atlas (atlas.go): Href is the path the browser loads instead of
	// tiles/{id} (atlas layers go through the /atlas proxy); the rest is
	// catalog detail for the layer picker.
	Href        string         `json:"href,omitempty"`
	MinZoom     int            `json:"min_zoom,omitempty"`
	Opacity     float64        `json:"opacity,omitempty"`
	Live        bool           `json:"live,omitempty"`
	License     string         `json:"license,omitempty"`
	Description string         `json:"description,omitempty"`
	Cycle       string         `json:"cycle,omitempty"`
	Policy      string         `json:"policy,omitempty"`
	Freshness   map[string]any `json:"freshness,omitempty"`
	url         string         // {z} {x} {y}
	atlasPath   string         // atlas tile path (fmt %d z, x, y); tried before url when atlas is up
}

const esri = "https://server.arcgisonline.com/ArcGIS/rest/services/"

var tileSources = []tileSource{
	{ID: "esri_dark", Name: "Dark gray", Group: "Esri", Dark: true, Labels: "esri_dark_ref", MaxZoom: 16, Attribution: "Tiles © Esri", url: esri + "Canvas/World_Dark_Gray_Base/MapServer/tile/{z}/{y}/{x}"},
	{ID: "esri_light", Name: "Light gray", Group: "Esri", Labels: "esri_light_ref", MaxZoom: 16, Attribution: "Tiles © Esri", url: esri + "Canvas/World_Light_Gray_Base/MapServer/tile/{z}/{y}/{x}"},
	{ID: "esri_topo", Name: "Topographic", Group: "Esri", MaxZoom: 19, Attribution: "Tiles © Esri, USGS, NOAA", url: esri + "World_Topo_Map/MapServer/tile/{z}/{y}/{x}"},
	{ID: "esri_streets", Name: "Streets", Group: "Esri", MaxZoom: 19, Attribution: "Tiles © Esri, HERE, Garmin, © OpenStreetMap contributors", url: esri + "World_Street_Map/MapServer/tile/{z}/{y}/{x}"},
	{ID: "esri_imagery", Name: "Satellite", Group: "Esri", Dark: true, Labels: "esri_places", MaxZoom: 19, Attribution: "Tiles © Esri, Maxar, Earthstar Geographics", url: esri + "World_Imagery/MapServer/tile/{z}/{y}/{x}"},
	{ID: "esri_natgeo", Name: "National Geographic", Group: "Esri", MaxZoom: 16, Attribution: "Tiles © Esri, National Geographic", url: esri + "NatGeo_World_Map/MapServer/tile/{z}/{y}/{x}"},
	{ID: "usgs_topo", Name: "USGS Topo", Group: "USGS", MaxZoom: 16, Attribution: "USGS The National Map", url: "https://basemap.nationalmap.gov/arcgis/rest/services/USGSTopo/MapServer/tile/{z}/{y}/{x}", atlasPath: "tiles/usgs-topo/%d/%d/%d.jpg"},
	{ID: "usgs_imagery_topo", Name: "USGS Imagery + Topo", Group: "USGS", Dark: true, MaxZoom: 16, Attribution: "USGS The National Map", url: "https://basemap.nationalmap.gov/arcgis/rest/services/USGSImageryTopo/MapServer/tile/{z}/{y}/{x}", atlasPath: "tiles/usgs-imagery-topo/%d/%d/%d.jpg"},
	{ID: "opentopomap", Name: "OpenTopoMap", Group: "OpenStreetMap", MaxZoom: 17, Attribution: "© OpenStreetMap contributors, SRTM, OpenTopoMap (CC-BY-SA)", url: "https://a.tile.opentopomap.org/{z}/{x}/{y}.png"},

	{ID: "esri_dark_ref", Name: "Labels (dark)", Group: "Overlays", Overlay: true, MaxZoom: 16, Attribution: "Tiles © Esri", url: esri + "Canvas/World_Dark_Gray_Reference/MapServer/tile/{z}/{y}/{x}"},
	{ID: "esri_light_ref", Name: "Labels (light)", Group: "Overlays", Overlay: true, MaxZoom: 16, Attribution: "Tiles © Esri", url: esri + "Canvas/World_Light_Gray_Reference/MapServer/tile/{z}/{y}/{x}"},
	{ID: "esri_places", Name: "Places and borders", Group: "Overlays", Overlay: true, MaxZoom: 19, Attribution: "Tiles © Esri", url: esri + "Reference/World_Boundaries_and_Places/MapServer/tile/{z}/{y}/{x}"},
	{ID: "esri_hillshade", Name: "Hillshade", Group: "Overlays", Overlay: true, MaxZoom: 16, Attribution: "Tiles © Esri", url: "https://server.arcgisonline.com/ArcGIS/rest/services/Elevation/World_Hillshade/MapServer/tile/{z}/{y}/{x}"},
}

type tileCache struct {
	dir    string
	client *http.Client
	sem    chan struct{} // interactive upstream concurrency
	bulk   chan struct{} // precache concurrency (its own lane: never starves the map)
	mu     sync.Mutex
	flight map[string]*sync.WaitGroup // one upstream fetch per tile

	jobMu sync.Mutex
	job   precacheStatus
}

// precacheStatus is the state of the current or last precache job.
type precacheStatus struct {
	Running    bool      `json:"running"`
	Started    time.Time `json:"started,omitempty"`
	Finished   time.Time `json:"finished,omitempty"`
	Lat        float64   `json:"lat"`
	Lon        float64   `json:"lon"`
	Layers     []string  `json:"layers"`
	Total      int       `json:"total"`
	Done       int       `json:"done"`
	Cached     int       `json:"already_cached"`
	Downloaded int       `json:"downloaded"`
	Errors     int       `json:"errors"`
	Zoom       int       `json:"zoom"`
}

func newTileCache(dataDir string) *tileCache {
	return &tileCache{
		dir:    filepath.Join(dataDir, "tiles"),
		client: &http.Client{Timeout: 15 * time.Second},
		sem:    make(chan struct{}, 16),
		bulk:   make(chan struct{}, 3),
		flight: map[string]*sync.WaitGroup{},
	}
}

func findTileSource(id string) (tileSource, bool) {
	for _, s := range mapSources() {
		if s.ID == id {
			return s, true
		}
	}
	return tileSource{}, false
}

// serve handles GET /tiles/{id}/{z}/{x}/{y}.
func (tc *tileCache) serve(w http.ResponseWriter, r *http.Request) {
	src, ok := findTileSource(r.PathValue("id"))
	z, ez := strconv.Atoi(r.PathValue("z"))
	x, ex := strconv.Atoi(r.PathValue("x"))
	y, ey := strconv.Atoi(strings.TrimSuffix(r.PathValue("y"), ".png"))
	if !ok || ez != nil || ex != nil || ey != nil || z < 0 || z > src.MaxZoom || x < 0 || y < 0 || x >= 1<<z || y >= 1<<z {
		http.NotFound(w, r)
		return
	}
	key := fmt.Sprintf("%s/%d/%d/%d", src.ID, z, x, y)
	path := filepath.Join(tc.dir, key)
	if tc.sendCached(w, path, "cache") {
		return
	}

	tc.mu.Lock()
	wg, busy := tc.flight[key]
	if !busy {
		wg = &sync.WaitGroup{}
		wg.Add(1)
		tc.flight[key] = wg
	}
	tc.mu.Unlock()
	if busy {
		wg.Wait()
		if tc.sendCached(w, path, "cache") {
			return
		}
		http.Error(w, "tile unavailable", http.StatusBadGateway)
		return
	}
	defer func() {
		tc.mu.Lock()
		delete(tc.flight, key)
		tc.mu.Unlock()
		wg.Done()
	}()

	// The fetch outlives the request: a tile the browser gave up on (the
	// user panned on) still lands in the cache for next time.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 20*time.Second)
	defer cancel()
	if err := tc.fetch(ctx, src, z, x, y, path, tc.sem); err != nil {
		http.Error(w, "tile unavailable: "+err.Error(), http.StatusBadGateway)
		return
	}
	tc.sendCached(w, path, "fetched")
}

func (tc *tileCache) sendCached(w http.ResponseWriter, path, how string) bool {
	b, err := os.ReadFile(path)
	if err != nil || len(b) == 0 {
		return false
	}
	w.Header().Set("Content-Type", http.DetectContentType(b))
	w.Header().Set("Cache-Control", "public, max-age=2592000")
	w.Header().Set("X-Tile", how)
	w.Write(b)
	return true
}

func (tc *tileCache) fetch(ctx context.Context, src tileSource, z, x, y int, path string, lane chan struct{}) error {
	select {
	case lane <- struct{}{}:
		defer func() { <-lane }()
	case <-ctx.Done():
		return ctx.Err()
	}
	// atlas first when it has this layer (archive on proxmox-host, or a local edge);
	// the tile lands in the same disk cache, so offline still works.
	if src.atlasPath != "" && atlasC.enabled() && !src.Live {
		if b, err := atlasC.fetchTile(ctx, fmt.Sprintf(src.atlasPath, z, x, y)); err == nil && strings.HasPrefix(http.DetectContentType(b), "image/") {
			return writeTile(path, b)
		} else if src.url == "" {
			if err == nil {
				err = fmt.Errorf("atlas sent a non-image")
			}
			return err
		}
	}
	u := strings.NewReplacer("{z}", strconv.Itoa(z), "{x}", strconv.Itoa(x), "{y}", strconv.Itoa(y)).Replace(src.url)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	req.Header.Set("User-Agent", "SpectraNode/1.0 (+https://github.com/sworrl/spectranode)")
	resp, err := tc.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("upstream %s", resp.Status)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return err
	}
	if ct := http.DetectContentType(b); !strings.HasPrefix(ct, "image/") {
		return fmt.Errorf("upstream sent %s, not an image", ct)
	}
	return writeTile(path, b)
}

func writeTile(path string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// ---------------------------------------------------------------- precache
// After Duskfall's tile cache (precache_area): walk a bounding box per zoom
// and fetch every tile not on disk, politely, so the map is instant and
// keeps working offline. Rings get tighter as the zoom deepens.

type precacheRing struct {
	minZ, maxZ int
	radiusKm   float64 // 0 = whole world
}

var precachePlan = []precacheRing{{0, 5, 0}, {6, 8, 1500}, {9, 10, 400}, {11, 12, 150}, {13, 14, 30}, {15, 15, 8}, {16, 16, 3}}

func tileXY(lat, lon float64, z int) (int, int) {
	n := float64(int(1) << z)
	lat = math.Max(-85.0511, math.Min(85.0511, lat))
	x := int((lon + 180) / 360 * n)
	r := lat * math.Pi / 180
	y := int((1 - math.Log(math.Tan(r)+1/math.Cos(r))/math.Pi) / 2 * n)
	clamp := func(v int) int { return max(0, min(int(n)-1, v)) }
	return clamp(x), clamp(y)
}

type tileJob struct {
	src     tileSource
	z, x, y int
}

func precacheTiles(lat, lon float64, layers []tileSource) []tileJob {
	var out []tileJob
	for _, src := range layers {
		for _, ring := range precachePlan {
			for z := ring.minZ; z <= min(ring.maxZ, src.MaxZoom); z++ {
				x0, y0, x1, y1 := 0, 0, (1<<z)-1, (1<<z)-1
				if ring.radiusKm > 0 {
					dLat := ring.radiusKm / 111.0
					dLon := ring.radiusKm / (111.0 * math.Max(0.1, math.Cos(lat*math.Pi/180)))
					x0, y0 = tileXY(lat+dLat, lon-dLon, z)
					x1, y1 = tileXY(lat-dLat, lon+dLon, z)
				}
				for x := x0; x <= x1; x++ {
					for y := y0; y <= y1; y++ {
						out = append(out, tileJob{src, z, x, y})
					}
				}
			}
		}
	}
	return out
}

// precache warms the cache around lat, lon; one job at a time.
func (tc *tileCache) precache(ctx context.Context, lat, lon float64, ids []string, log *slog.Logger) bool {
	var layers []tileSource
	for _, id := range ids {
		if src, ok := findTileSource(strings.TrimSpace(id)); ok {
			layers = append(layers, src)
		}
	}
	tc.jobMu.Lock()
	if tc.job.Running || len(layers) == 0 {
		tc.jobMu.Unlock()
		return false
	}
	jobs := precacheTiles(lat, lon, layers)
	tc.job = precacheStatus{Running: true, Started: time.Now().UTC(), Lat: lat, Lon: lon, Layers: ids, Total: len(jobs)}
	tc.jobMu.Unlock()
	log.Info("tile precache", "layers", len(layers), "tiles", len(jobs))
	go func() {
		tick := time.NewTicker(120 * time.Millisecond) // ~8 tiles/s upstream
		defer tick.Stop()
		for _, j := range jobs {
			if ctx.Err() != nil {
				break
			}
			path := filepath.Join(tc.dir, fmt.Sprintf("%s/%d/%d/%d", j.src.ID, j.z, j.x, j.y))
			upd := func(f func(*precacheStatus)) {
				tc.jobMu.Lock()
				f(&tc.job)
				tc.job.Done++
				tc.job.Zoom = j.z
				tc.jobMu.Unlock()
			}
			if fi, err := os.Stat(path); err == nil && fi.Size() > 0 {
				upd(func(p *precacheStatus) { p.Cached++ })
				continue
			}
			select {
			case <-ctx.Done():
			case <-tick.C:
			}
			fctx, cancel := context.WithTimeout(ctx, 20*time.Second)
			err := tc.fetch(fctx, j.src, j.z, j.x, j.y, path, tc.bulk)
			cancel()
			if err != nil {
				upd(func(p *precacheStatus) { p.Errors++ })
			} else {
				upd(func(p *precacheStatus) { p.Downloaded++ })
			}
		}
		tc.jobMu.Lock()
		tc.job.Running, tc.job.Finished = false, time.Now().UTC()
		st := tc.job
		tc.jobMu.Unlock()
		log.Info("tile precache done", "downloaded", st.Downloaded, "cached", st.Cached, "errors", st.Errors)
	}()
	return true
}

// precacheLoop warms the station's area at start and once a day.
func (tc *tileCache) precacheLoop(ctx context.Context, pos func() (float64, float64, bool), ids []string, log *slog.Logger) {
	for {
		if lat, lon, ok := pos(); ok {
			tc.precache(ctx, lat, lon, ids, log)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(24 * time.Hour):
		}
	}
}

// stats walks the cache (cheap enough at tens of thousands of files).
func (tc *tileCache) stats() map[string]any {
	type s struct {
		Files int   `json:"files"`
		Bytes int64 `json:"bytes"`
	}
	by := map[string]*s{}
	var files int
	var bytes int64
	filepath.WalkDir(tc.dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || strings.HasSuffix(p, ".tmp") {
			return nil
		}
		rel, _ := filepath.Rel(tc.dir, p)
		src, _, _ := strings.Cut(rel, string(filepath.Separator))
		if by[src] == nil {
			by[src] = &s{}
		}
		if fi, err := d.Info(); err == nil {
			by[src].Files++
			by[src].Bytes += fi.Size()
			files++
			bytes += fi.Size()
		}
		return nil
	})
	tc.jobMu.Lock()
	job := tc.job
	tc.jobMu.Unlock()
	return map[string]any{"files": files, "bytes": bytes, "by_source": by, "precache": job}
}

func (tc *tileCache) apiRoutes(mux *http.ServeMux, ctx context.Context, def []string, log *slog.Logger) {
	mux.HandleFunc("GET /api/tiles/cache/stats", func(w http.ResponseWriter, _ *http.Request) { writeJSONResp(w, tc.stats()) })
	// POST /api/tiles/precache?lat=&lon=[&layers=a,b] — warm another area (a trip destination).
	mux.HandleFunc("POST /api/tiles/precache", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		lat, e1 := strconv.ParseFloat(q.Get("lat"), 64)
		lon, e2 := strconv.ParseFloat(q.Get("lon"), 64)
		if e1 != nil || e2 != nil || math.Abs(lat) > 85 || math.Abs(lon) > 180 {
			http.Error(w, "lat and lon required", http.StatusBadRequest)
			return
		}
		ids := def
		if l := q.Get("layers"); l != "" {
			ids = strings.Split(l, ",")
		}
		if !tc.precache(ctx, lat, lon, ids, log) {
			http.Error(w, "a precache is already running (or no known layers)", http.StatusConflict)
			return
		}
		writeJSONResp(w, tc.stats()["precache"])
	})
}
