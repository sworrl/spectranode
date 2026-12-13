package main

// atlas: the LAN map server on proxmox-host (docs/integrations/atlas.md).
//
// The console fronts it at /atlas/*: the API key and the public base
// (X-Atlas-Base) are added here, server-side, so browsers never see the key and
// every URL atlas generates (styles, TileJSON, glyphs, sprites) points back at
// this console. Upstreams are tried in order (SN_ATLAS_URLS, e.g. a local
// atlas-edge mirror first, then atlas itself); a health loop picks the first
// healthy one. Responses that are safe to keep (archive tiles, styles, fonts,
// the catalog) are copied to a bounded disk cache so maps keep working when
// the RV is away from atlas. Unset SN_ATLAS_KEY = the whole feature is off.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sworrl/spectranode/internal/terrain"
)

type atlasUpstream struct {
	URL  string `json:"url"`
	Kind string `json:"kind"` // edge | direct
}

type atlasClient struct {
	ups      []atlasUpstream
	key      string
	client   *http.Client
	cacheDir string
	cacheCap int64
	log      *slog.Logger

	mu        sync.RWMutex
	cur       int // index of the healthy upstream, -1 = offline
	fails     int // consecutive failed checks while online
	latency   time.Duration
	lastOK    time.Time
	lastErr   string
	catalog   *atlasCatalog
	catalogAt time.Time
}

// atlasCatalog is the subset of atlas /api/layers the console uses.
type atlasCatalog struct {
	Raster []atlasLayer      `json:"raster"`
	Vector []json.RawMessage `json:"vector"`
	Themes []struct {
		ID          string `json:"id"`
		Name        string `json:"name"`
		Description string `json:"description"`
	} `json:"themes"`
}

type atlasLayer struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Kind        string    `json:"kind"`
	Group       string    `json:"group"`
	Format      string    `json:"format"`
	MinZoom     int       `json:"minzoom"`
	MaxZoom     int       `json:"maxzoom"`
	Attribution string    `json:"attribution"`
	License     string    `json:"license"`
	Description string    `json:"description"`
	Encoding    string    `json:"encoding"`
	Overlay     *bool     `json:"overlay"`
	Opacity     float64   `json:"opacity"`
	TTL         int       `json:"ttl_s"`
	Cycle       string    `json:"cycle"`
	Bounds      []float64 `json:"bounds"`
	Policy      string    `json:"policy"`
	Time        *struct {
		StepS int `json:"step_s"`
	} `json:"time"`
	Freshness map[string]any `json:"freshness"`
}

func newAtlasClient(dataDir string, log *slog.Logger) *atlasClient {
	key := strings.TrimSpace(os.Getenv("SN_ATLAS_KEY"))
	raw := os.Getenv("SN_ATLAS_URLS")
	if raw == "" {
		raw = os.Getenv("SN_ATLAS_URL")
	}
	a := &atlasClient{key: key, cur: -1, log: log,
		client:   &http.Client{Timeout: 45 * time.Second, Transport: &http.Transport{MaxIdleConnsPerHost: 32, IdleConnTimeout: 90 * time.Second, ForceAttemptHTTP2: true}},
		cacheDir: filepath.Join(dataDir, "atlas-cache"),
		cacheCap: int64(envInt("SN_ATLAS_CACHE_MB", 4096)) << 20,
	}
	for _, u := range strings.Split(raw, ",") {
		u = strings.TrimRight(strings.TrimSpace(u), "/")
		if u == "" {
			continue
		}
		kind := "direct"
		if k, rest, ok := strings.Cut(u, "="); ok && (k == "edge" || k == "direct") {
			kind, u = k, rest
		} else if pu, err := url.Parse(u); err == nil {
			h := pu.Hostname()
			if ip := net.ParseIP(h); (ip != nil && ip.IsLoopback()) || h == "localhost" || strings.Contains(h, "edge") || pu.Scheme == "http" {
				kind = "edge"
			}
		}
		a.ups = append(a.ups, atlasUpstream{URL: u, Kind: kind})
	}
	if b, err := os.ReadFile(filepath.Join(dataDir, "atlas-catalog.json")); err == nil {
		var c atlasCatalog
		if json.Unmarshal(b, &c) == nil {
			a.catalog = &c
		}
	}
	return a
}

func envInt(k string, def int) int {
	if v, err := strconv.Atoi(os.Getenv(k)); err == nil && v > 0 {
		return v
	}
	return def
}

func (a *atlasClient) enabled() bool { return a != nil && a.key != "" && len(a.ups) > 0 }

// run: health loop, catalog refresh, cache trim. Also plugs atlas in as the
// first terrain source for the DEM (Ham Map 3D, reach, horizon).
func (a *atlasClient) run(ctx context.Context, dataDir string) {
	if !a.enabled() {
		return
	}
	terrain.AltFetch = a.terrainTile
	trim := time.NewTicker(30 * time.Minute)
	defer trim.Stop()
	for {
		a.check(ctx, dataDir)
		wait := 20 * time.Second
		if a.current() < 0 {
			wait = 60 * time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-trim.C:
			a.trimCache()
		case <-time.After(wait):
		}
	}
}

func (a *atlasClient) current() int {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.cur
}

func (a *atlasClient) check(ctx context.Context, dataDir string) {
	best, lat, errs := -1, time.Duration(0), []string{}
	for i, u := range a.ups {
		c, cancel := context.WithTimeout(ctx, 4*time.Second)
		t0 := time.Now()
		req, _ := http.NewRequestWithContext(c, http.MethodGet, u.URL+"/api/health", nil)
		resp, err := a.client.Do(req)
		cancel()
		if err == nil {
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode == 200 {
				best, lat = i, time.Since(t0)
				break
			}
			err = fmt.Errorf("HTTP %d", resp.StatusCode)
		}
		errs = append(errs, u.Kind+": "+err.Error())
	}
	a.mu.Lock()
	prev := a.cur
	if best < 0 && prev >= 0 && a.fails < 1 {
		// one missed check (atlas restarting) is not offline yet
		a.fails++
		a.mu.Unlock()
		return
	}
	if best >= 0 {
		a.fails = 0
	}
	a.cur, a.latency = best, lat
	if best >= 0 {
		a.lastOK, a.lastErr = time.Now(), ""
	} else {
		a.lastErr = strings.Join(errs, "; ")
	}
	stale := time.Since(a.catalogAt) > 10*time.Minute
	a.mu.Unlock()
	if prev != best {
		if best >= 0 {
			a.log.Info("atlas reachable", "via", a.ups[best].Kind, "url", a.ups[best].URL, "latency", lat.Round(time.Millisecond))
		} else {
			a.log.Warn("atlas unreachable; maps use the local cache", "err", a.lastErr)
		}
	}
	if best >= 0 && stale {
		a.refreshCatalog(ctx, dataDir)
	}
}

func (a *atlasClient) refreshCatalog(ctx context.Context, dataDir string) {
	b, _, code, err := a.do(ctx, http.MethodGet, "api/layers", "", nil, nil)
	if err != nil || code != 200 {
		return
	}
	var c atlasCatalog
	if json.Unmarshal(b, &c) != nil || len(c.Raster) == 0 {
		return
	}
	a.mu.Lock()
	a.catalog, a.catalogAt = &c, time.Now()
	a.mu.Unlock()
	tmp := filepath.Join(dataDir, "atlas-catalog.json.tmp")
	if os.WriteFile(tmp, b, 0o644) == nil {
		os.Rename(tmp, filepath.Join(dataDir, "atlas-catalog.json"))
	}
}

type atlasStatus struct {
	Configured bool     `json:"configured"`
	State      string   `json:"state"` // edge | direct | offline | off
	Upstream   string   `json:"upstream,omitempty"`
	LatencyMS  float64  `json:"latency_ms,omitempty"`
	LastOK     string   `json:"last_ok,omitempty"`
	LastErr    string   `json:"last_error,omitempty"`
	CacheMB    int64    `json:"cache_mb"`
	Themes     []string `json:"themes,omitempty"`
}

func (a *atlasClient) status() atlasStatus {
	if !a.enabled() {
		return atlasStatus{State: "off"}
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	s := atlasStatus{Configured: true, State: "offline", LastErr: a.lastErr}
	if a.cur >= 0 {
		u := a.ups[a.cur]
		s.State, s.LatencyMS = u.Kind, float64(a.latency.Microseconds())/1000
		if pu, err := url.Parse(u.URL); err == nil {
			s.Upstream = pu.Host
		}
	}
	if !a.lastOK.IsZero() {
		s.LastOK = a.lastOK.UTC().Format(time.RFC3339)
	}
	if a.catalog != nil {
		for _, t := range a.catalog.Themes {
			s.Themes = append(s.Themes, t.ID)
		}
	}
	s.CacheMB = dirSize(a.cacheDir) >> 20
	return s
}

// do performs one request against the healthy upstream, falling through the
// others on transport errors. base is the X-Atlas-Base to send ("" = none).
func (a *atlasClient) do(ctx context.Context, method, path, base string, body []byte, hdr http.Header) ([]byte, http.Header, int, error) {
	cur := a.current()
	if cur < 0 {
		return nil, nil, 0, errors.New("atlas offline") // the health loop brings it back
	}
	order := []int{cur}
	for i := range a.ups {
		if i != cur {
			order = append(order, i)
		}
	}
	var lastErr error
	for _, i := range order {
		var rd io.Reader
		if body != nil {
			rd = bytes.NewReader(body)
		}
		req, err := http.NewRequestWithContext(ctx, method, a.ups[i].URL+"/"+path, rd)
		if err != nil {
			return nil, nil, 0, err
		}
		for k, v := range hdr {
			req.Header[k] = v
		}
		req.Header.Set("X-Atlas-Key", a.key)
		req.Header.Set("User-Agent", "SpectraNode-console (atlas proxy)")
		if base != "" {
			req.Header.Set("X-Atlas-Base", base)
		}
		resp, err := a.client.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		b, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
		resp.Body.Close()
		if err != nil {
			lastErr = err
			continue
		}
		return b, resp.Header, resp.StatusCode, nil
	}
	return nil, nil, 0, lastErr
}

// Paths the browser may reach through /atlas/ (read-only, plus seeding).
var atlasGet = regexp.MustCompile(`^(tiles/|v/|terrain/|terrain\.json$|styles/|fonts/|sprites/|poi/tiles/|api/layers$|api/search$|api/elevation$|api/health$|api/seed(/\d+)?$|api/poi/layers(/[a-z0-9._-]+(/features)?)?$|api/frames/)`)

// cacheable: immutable-ish content worth keeping for offline use.
var atlasCacheable = regexp.MustCompile(`^(tiles/|v/|terrain/|terrain\.json$|styles/|fonts/|sprites/|api/layers$)`)

func (a *atlasClient) publicBase(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if p := r.Header.Get("X-Forwarded-Proto"); p == "https" || p == "http" {
		scheme = p
	}
	host := r.Host
	if h := r.Header.Get("X-Forwarded-Host"); h != "" {
		host = h
	}
	return scheme + "://" + host + "/atlas"
}

func (a *atlasClient) serve(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.PathValue("path"), "/")
	if !a.enabled() {
		http.Error(w, "atlas is not configured on this hub (SN_ATLAS_URLS / SN_ATLAS_KEY)", http.StatusNotFound)
		return
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		if !atlasGet.MatchString(path) {
			http.Error(w, "not available through the console", http.StatusForbidden)
			return
		}
	case http.MethodPost:
		if path != "api/seed" && path != "api/seed/estimate" && path != "api/tiles/batch" {
			http.Error(w, "read-only", http.StatusForbidden)
			return
		}
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	q := r.URL.Query()
	q.Del("key")
	full := path
	if enc := q.Encode(); enc != "" {
		full += "?" + enc
	}
	var body []byte
	if r.Method == http.MethodPost {
		body, _ = io.ReadAll(io.LimitReader(r.Body, 4<<20))
	}
	hdr := http.Header{}
	for _, k := range []string{"Accept", "Accept-Encoding", "If-None-Match", "If-Modified-Since", "Content-Type"} {
		if v := r.Header.Get(k); v != "" {
			hdr.Set(k, v)
		}
	}
	base := a.publicBase(r)
	cacheable := r.Method == http.MethodGet && atlasCacheable.MatchString(path)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 45*time.Second)
	defer cancel()
	b, h, code, err := a.do(ctx, r.Method, full, base, body, hdr)
	if err != nil || code >= 500 {
		if cacheable && a.sendCache(w, full, base) {
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		if err == nil {
			err = fmt.Errorf("HTTP %d", code)
		}
		http.Error(w, "atlas unreachable: "+err.Error(), http.StatusBadGateway)
		return
	}
	for _, k := range []string{"Content-Type", "Content-Encoding", "Cache-Control", "ETag", "Last-Modified", "Vary", "X-Atlas-Tier"} {
		if v := h.Get(k); v != "" {
			w.Header().Set(k, v)
		}
	}
	w.Header().Set("X-Atlas-Via", a.status().State)
	w.WriteHeader(code)
	if r.Method != http.MethodHead {
		w.Write(b)
	}
	if cacheable && code == 200 && !shortLived(h.Get("Cache-Control")) {
		a.putCache(full, base, b, h)
	}
}

// shortLived: live layers (radar, warnings) are not kept for offline use.
func shortLived(cc string) bool {
	cc = strings.ToLower(cc)
	if strings.Contains(cc, "no-store") || strings.Contains(cc, "no-cache") {
		return true
	}
	if i := strings.Index(cc, "max-age="); i >= 0 {
		n, _ := strconv.Atoi(strings.TrimFunc(strings.SplitN(cc[i+8:], ",", 2)[0], func(r rune) bool { return r < '0' || r > '9' }))
		return n < 3600
	}
	return false
}

type cacheMeta struct {
	CT    string `json:"ct"`
	CE    string `json:"ce,omitempty"`
	ETag  string `json:"etag,omitempty"`
	Templ bool   `json:"templ,omitempty"` // body has the public base replaced by a placeholder
}

const basePH = "{{SN_ATLAS_BASE}}"

func (a *atlasClient) cachePath(full string) string {
	sum := sha256.Sum256([]byte(full))
	h := hex.EncodeToString(sum[:])
	return filepath.Join(a.cacheDir, h[:2], h[2:])
}

func (a *atlasClient) putCache(full, base string, b []byte, h http.Header) {
	m := cacheMeta{CT: h.Get("Content-Type"), CE: h.Get("Content-Encoding"), ETag: h.Get("ETag")}
	if strings.Contains(m.CT, "json") && m.CE == "" && bytes.Contains(b, []byte(base)) {
		b = bytes.ReplaceAll(b, []byte(base), []byte(basePH))
		m.Templ = true
	}
	p := a.cachePath(full)
	if os.MkdirAll(filepath.Dir(p), 0o755) != nil {
		return
	}
	mb, _ := json.Marshal(m)
	if os.WriteFile(p+".tmp", b, 0o644) == nil && os.WriteFile(p+".m", mb, 0o644) == nil {
		os.Rename(p+".tmp", p)
	}
}

func (a *atlasClient) readCache(full, base string) ([]byte, cacheMeta, bool) {
	p := a.cachePath(full)
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, cacheMeta{}, false
	}
	var m cacheMeta
	if mb, err := os.ReadFile(p + ".m"); err == nil {
		json.Unmarshal(mb, &m)
	}
	if m.Templ {
		b = bytes.ReplaceAll(b, []byte(basePH), []byte(base))
	}
	now := time.Now()
	os.Chtimes(p, now, now) // LRU by mtime
	return b, m, true
}

func (a *atlasClient) sendCache(w http.ResponseWriter, full, base string) bool {
	b, m, ok := a.readCache(full, base)
	if !ok {
		return false
	}
	if m.CT != "" {
		w.Header().Set("Content-Type", m.CT)
	}
	if m.CE != "" {
		w.Header().Set("Content-Encoding", m.CE)
	}
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Atlas-Via", "offline-cache")
	w.Write(b)
	return true
}

// fetchTile is the /tiles proxy's atlas path: one archive tile, cached by the caller.
func (a *atlasClient) fetchTile(ctx context.Context, path string) ([]byte, error) {
	if !a.enabled() || a.current() < 0 {
		return nil, errors.New("atlas offline")
	}
	b, h, code, err := a.do(ctx, http.MethodGet, path, "", nil, nil)
	if err != nil {
		return nil, err
	}
	if code != 200 {
		return nil, fmt.Errorf("atlas HTTP %d", code)
	}
	if ce := h.Get("Content-Encoding"); ce != "" {
		return nil, fmt.Errorf("unexpected encoding %s", ce)
	}
	return b, nil
}

// terrainTile: atlas terrarium tiles (3DEP where built, global elsewhere) for the DEM.
func (a *atlasClient) terrainTile(ctx context.Context, z, x, y int) ([]byte, error) {
	return a.fetchTile(ctx, fmt.Sprintf("terrain/%d/%d/%d.png", z, x, y))
}

func dirSize(dir string) int64 {
	var n int64
	filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if fi, err := d.Info(); err == nil {
				n += fi.Size()
			}
		}
		return nil
	})
	return n
}

// trimCache drops the least recently used files until under the cap.
func (a *atlasClient) trimCache() {
	type f struct {
		p string
		t time.Time
		n int64
	}
	var all []f
	var total int64
	filepath.WalkDir(a.cacheDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || strings.HasSuffix(p, ".m") || strings.HasSuffix(p, ".tmp") {
			return nil
		}
		if fi, err := d.Info(); err == nil {
			all = append(all, f{p, fi.ModTime(), fi.Size()})
			total += fi.Size()
		}
		return nil
	})
	if total <= a.cacheCap {
		return
	}
	sort.Slice(all, func(i, j int) bool { return all[i].t.Before(all[j].t) })
	for _, x := range all {
		if total <= a.cacheCap*9/10 {
			break
		}
		os.Remove(x.p)
		os.Remove(x.p + ".m")
		total -= x.n
	}
}

// catalogSources turns the atlas catalog into console map sources. The browser
// loads them through /atlas/ (href), so the key stays here; DEM layers (terrain
// RGB) are not pictures and are left out.
func (a *atlasClient) catalogSources() []tileSource {
	if !a.enabled() {
		return nil
	}
	a.mu.RLock()
	c := a.catalog
	a.mu.RUnlock()
	if c == nil {
		return nil
	}
	var out []tileSource
	for _, l := range c.Raster {
		if l.Encoding != "" || l.Format == "" {
			continue
		}
		ov := l.Group != "basemap" && l.Group != "imagery"
		if l.Overlay != nil {
			ov = *l.Overlay
		}
		op := l.Opacity
		if op == 0 && ov {
			op = 0.7
		}
		ts := tileSource{ID: "atlas-" + l.ID, Name: l.Name, Group: "Atlas · " + titleCase(l.Group), Overlay: ov,
			Dark: l.Group == "imagery", MaxZoom: l.MaxZoom, Attribution: l.Attribution, License: l.License,
			Href: fmt.Sprintf("atlas/tiles/%s/{z}/{x}/{y}.%s", l.ID, l.Format), Opacity: op, Live: l.TTL > 0 || l.Time != nil,
			Freshness: l.Freshness, Policy: l.Policy,
			Description: l.Description, Cycle: l.Cycle, MinZoom: l.MinZoom,
			atlasPath: fmt.Sprintf("tiles/%s/%%d/%%d/%%d.%s", l.ID, l.Format)}
		out = append(out, ts)
	}
	return out
}

func titleCase(s string) string {
	if s == "" {
		return "Layers"
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// mapSources: the console's own cached sources plus atlas's catalog.
func mapSources() []tileSource {
	out := append([]tileSource{}, tileSources...)
	return append(out, atlasC.catalogSources()...)
}

var atlasC *atlasClient

func atlasRoutes(mux *http.ServeMux, dataDir string, stLat, stLon float64, log *slog.Logger) {
	atlasC = newAtlasClient(dataDir, log)
	go atlasC.run(context.Background(), dataDir)
	go atlasC.pushLoop(context.Background(), mux, stLat, stLon, log)
	mux.HandleFunc("GET /atlas/{path...}", atlasC.serve) // GET also answers HEAD
	mux.HandleFunc("POST /atlas/{path...}", atlasC.serve)
	mux.HandleFunc("GET /api/atlas/status", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, atlasC.status()) })
}
