package main

// Aircraft photos: an online extra, never hard data. Ported from Duskfall's
// aircraft_images.py (Planespotters first, JetPhotos fallback, ≤ 400 px
// JPEG, one request per 2 s per source), but every photo and its credit is
// kept on disk for good, so they keep working with no internet. Nothing is
// fetched unless the console's network check says online and the settings
// allow it: photos "off" | "on view" (fetch when a detail panel asks) |
// "precache" (fetch for every aircraft we receive, in a slow background
// queue). Photos the user drops in aircraft-photos/<REG>.jpg|png are used
// as-is.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	_ "image/png"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	photoUA        = "SpectraNode/1.0 (offline-first aircraft station; +https://github.com/sworrl/spectranode)"
	photoRate      = 2 * time.Second
	photoMaxW      = 400
	photoNoneRetry = 7 * 24 * time.Hour // re-ask after a "no photo anywhere"
)

type photoCredit struct {
	Reg          string    `json:"registration"`
	Source       string    `json:"source,omitempty"` // planespotters | jetphotos | local
	Photographer string    `json:"photographer,omitempty"`
	Link         string    `json:"link,omitempty"` // the photo's page, for attribution
	ImageURL     string    `json:"image_url,omitempty"`
	AircraftType string    `json:"aircraft_type,omitempty"`
	Airline      string    `json:"airline,omitempty"`
	Fetched      time.Time `json:"fetched"`
	None         bool      `json:"none,omitempty"` // looked, found nothing
}

type photoService struct {
	dir   string
	self  string // this console, for /api/net and /api/settings
	trk   *tracker
	log   *slog.Logger
	http  http.Client
	local http.Client

	mu       sync.Mutex
	last     map[string]time.Time // per source, for the rate limit
	inflight map[string]chan struct{}
	stCache  struct {
		at     time.Time
		online bool
		mode   string
	}
	queued int
}

func loopback(addr string) string {
	_, port, ok := strings.Cut(addr, ":")
	if !ok || port == "" {
		port = "8080"
	}
	return "http://127.0.0.1:" + port
}

func newPhotoService(dir, self string, trk *tracker, log *slog.Logger) *photoService {
	os.MkdirAll(dir, 0o755)
	return &photoService{dir: dir, self: self, trk: trk, log: log, http: http.Client{Timeout: 15 * time.Second}, local: http.Client{Timeout: 3 * time.Second},
		last: map[string]time.Time{}, inflight: map[string]chan struct{}{}}
}

// state reads the network status and the photo setting from this console's
// own APIs (/api/net, /api/settings), cached for 30 s. Unknown = offline,
// "on view".
func (p *photoService) state() (online bool, mode string) {
	p.mu.Lock()
	if time.Since(p.stCache.at) < 30*time.Second {
		defer p.mu.Unlock()
		return p.stCache.online, p.stCache.mode
	}
	p.mu.Unlock()
	mode = "on view"
	var net struct {
		Online bool `json:"online"`
	}
	if getJSON(&p.local, p.self+"/api/net", &net) == nil {
		online = net.Online
	}
	var set struct {
		Extras struct {
			Photos   string `json:"photos"`
			Precache bool   `json:"precache"`
		} `json:"extras"`
	}
	if getJSON(&p.local, p.self+"/api/settings", &set) == nil && set.Extras.Photos != "" {
		mode = set.Extras.Photos
		if set.Extras.Precache && mode != "off" {
			mode = "precache"
		}
	}
	p.mu.Lock()
	p.stCache.at, p.stCache.online, p.stCache.mode = time.Now(), online, mode
	p.mu.Unlock()
	return online, mode
}

func getJSON(c *http.Client, url string, v any) error {
	resp, err := c.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", url, resp.Status)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(v)
}

var photoReg = regexp.MustCompile(`^[A-Z0-9-]{2,10}$`)

func (p *photoService) paths(reg string) (img, meta string) {
	return filepath.Join(p.dir, reg+".jpg"), filepath.Join(p.dir, reg+".json")
}

// cached returns the image path (user's own files win) and credit.
func (p *photoService) cached(reg string) (string, *photoCredit) {
	for _, ext := range []string{".jpg", ".jpeg", ".png"} {
		f := filepath.Join(p.dir, reg+ext)
		if _, err := os.Stat(f); err == nil {
			cr := &photoCredit{Reg: reg, Source: "local"}
			if b, err := os.ReadFile(filepath.Join(p.dir, reg+".json")); err == nil {
				json.Unmarshal(b, cr)
			}
			return f, cr
		}
	}
	if b, err := os.ReadFile(filepath.Join(p.dir, reg+".json")); err == nil {
		var cr photoCredit
		if json.Unmarshal(b, &cr) == nil {
			return "", &cr
		}
	}
	return "", nil
}

// get returns a cached photo or fetches one (single-flight per reg).
func (p *photoService) get(ctx context.Context, reg string) (string, *photoCredit, error) {
	if f, cr := p.cached(reg); f != "" || (cr != nil && cr.None && time.Since(cr.Fetched) < photoNoneRetry) {
		return f, cr, nil
	}
	p.mu.Lock()
	if ch, ok := p.inflight[reg]; ok {
		p.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			return "", nil, ctx.Err()
		}
		f, cr := p.cached(reg)
		return f, cr, nil
	}
	ch := make(chan struct{})
	p.inflight[reg] = ch
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		delete(p.inflight, reg)
		p.mu.Unlock()
		close(ch)
	}()
	cr, jpg, err := p.planespotters(ctx, reg)
	if cr == nil && ctx.Err() == nil {
		var err2 error
		cr, jpg, err2 = p.jetphotos(ctx, reg)
		if err == nil {
			err = err2
		}
	}
	img, meta := p.paths(reg)
	if cr == nil {
		if err != nil {
			return "", nil, err // transient: don't remember a failure as "none"
		}
		cr = &photoCredit{Reg: reg, None: true, Fetched: time.Now()}
	} else {
		cr.Fetched = time.Now()
		if err := os.WriteFile(img, jpg, 0o644); err != nil {
			return "", nil, err
		}
	}
	b, _ := json.MarshalIndent(cr, "", " ")
	os.WriteFile(meta, b, 0o644)
	if cr.None {
		return "", cr, nil
	}
	p.log.Info("aircraft photo cached", "reg", reg, "source", cr.Source)
	return img, cr, nil
}

func (p *photoService) rateWait(ctx context.Context, src string) error {
	p.mu.Lock()
	wait := photoRate - time.Since(p.last[src])
	p.last[src] = time.Now().Add(max(wait, 0))
	p.mu.Unlock()
	if wait <= 0 {
		return nil
	}
	select {
	case <-time.After(wait):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *photoService) fetch(ctx context.Context, url, accept string) ([]byte, int, error) {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	req.Header.Set("User-Agent", photoUA)
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	resp, err := p.http.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	return b, resp.StatusCode, err
}

func (p *photoService) planespotters(ctx context.Context, reg string) (*photoCredit, []byte, error) {
	if err := p.rateWait(ctx, "planespotters"); err != nil {
		return nil, nil, err
	}
	b, code, err := p.fetch(ctx, "https://api.planespotters.net/pub/photos/reg/"+reg, "application/json")
	if err != nil {
		return nil, nil, err
	}
	if code == 404 {
		return nil, nil, nil
	}
	if code != 200 {
		return nil, nil, fmt.Errorf("planespotters: HTTP %d", code)
	}
	var d struct {
		Photos []struct {
			Link           string `json:"link"`
			Photographer   string `json:"photographer"`
			ThumbnailLarge struct {
				Src string `json:"src"`
			} `json:"thumbnail_large"`
			Thumbnail struct {
				Src string `json:"src"`
			} `json:"thumbnail"`
		} `json:"photos"`
	}
	if err := json.Unmarshal(b, &d); err != nil {
		return nil, nil, err
	}
	if len(d.Photos) == 0 {
		return nil, nil, nil
	}
	ph := d.Photos[0]
	src := ph.ThumbnailLarge.Src
	if src == "" {
		src = ph.Thumbnail.Src
	}
	if src == "" {
		return nil, nil, nil
	}
	jpg, err := p.thumbnail(ctx, src)
	if err != nil {
		return nil, nil, err
	}
	return &photoCredit{Reg: reg, Source: "planespotters", Photographer: ph.Photographer, Link: ph.Link, ImageURL: src}, jpg, nil
}

var (
	jpImg   = regexp.MustCompile(`<img[^>]+class="[^"]*result__photo[^"]*"[^>]+src="([^"]+)"`)
	jpOG    = regexp.MustCompile(`<meta\s+property="og:image"\s+content="([^"]+)"`)
	jpPhoto = regexp.MustCompile(`class="[^"]*result__photographer[^"]*"[^>]*>([^<]+)<`)
)

func (p *photoService) jetphotos(ctx context.Context, reg string) (*photoCredit, []byte, error) {
	if err := p.rateWait(ctx, "jetphotos"); err != nil {
		return nil, nil, err
	}
	page := "https://www.jetphotos.com/photo/keyword/" + reg
	b, code, err := p.fetch(ctx, page, "text/html")
	if err != nil {
		return nil, nil, err
	}
	if code == 404 || code == 429 {
		return nil, nil, nil
	}
	if code != 200 {
		return nil, nil, fmt.Errorf("jetphotos: HTTP %d", code)
	}
	m := jpImg.FindSubmatch(b)
	if m == nil {
		m = jpOG.FindSubmatch(b)
	}
	if m == nil {
		return nil, nil, nil
	}
	src := string(m[1])
	if strings.HasPrefix(src, "//") {
		src = "https:" + src
	}
	cr := &photoCredit{Reg: reg, Source: "jetphotos", Link: page, ImageURL: src}
	if pm := jpPhoto.FindSubmatch(b); pm != nil {
		cr.Photographer = strings.TrimSpace(string(pm[1]))
	}
	jpg, err := p.thumbnail(ctx, src)
	if err != nil {
		return nil, nil, err
	}
	return cr, jpg, nil
}

// thumbnail downloads an image and re-encodes it ≤ 400 px wide, JPEG q75.
func (p *photoService) thumbnail(ctx context.Context, url string) ([]byte, error) {
	b, code, err := p.fetch(ctx, url, "image/*")
	if err != nil {
		return nil, err
	}
	if code != 200 {
		return nil, fmt.Errorf("image: HTTP %d", code)
	}
	img, _, err := image.Decode(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	if img.Bounds().Dx() > photoMaxW {
		img = shrink(img, photoMaxW)
	}
	var out bytes.Buffer
	if err := jpeg.Encode(&out, img, &jpeg.Options{Quality: 75}); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// shrink scales down by area averaging (good quality for reductions,
// no dependency beyond the standard library).
func shrink(src image.Image, w int) image.Image {
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	h := max(1, sh*w/sw)
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		y0, y1 := sb.Min.Y+y*sh/h, sb.Min.Y+max((y+1)*sh/h, y*sh/h+1)
		for x := 0; x < w; x++ {
			x0, x1 := sb.Min.X+x*sw/w, sb.Min.X+max((x+1)*sw/w, x*sw/w+1)
			var r, g, b, n uint64
			for yy := y0; yy < y1; yy++ {
				for xx := x0; xx < x1; xx++ {
					cr, cg, cb, _ := src.At(xx, yy).RGBA()
					r, g, b, n = r+uint64(cr), g+uint64(cg), b+uint64(cb), n+1
				}
			}
			dst.Set(x, y, color.RGBA64{uint16(r / n), uint16(g / n), uint16(b / n), 0xffff})
		}
	}
	return dst
}

// run is the precache queue: when online and set to "precache", fetch one
// uncached registration at a time from what we're receiving.
func (p *photoService) run(ctx context.Context) {
	tick := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		online, mode := p.state()
		if !online || mode != "precache" {
			continue
		}
		var todo []string
		for _, r := range p.trk.currentRegs() {
			r = strings.ToUpper(r)
			if !photoReg.MatchString(r) {
				continue
			}
			if f, cr := p.cached(r); f == "" && (cr == nil || (cr.None && time.Since(cr.Fetched) > photoNoneRetry)) {
				todo = append(todo, r)
			}
		}
		p.mu.Lock()
		p.queued = len(todo)
		p.mu.Unlock()
		for _, r := range todo {
			if ctx.Err() != nil {
				return
			}
			if on, m := p.state(); !on || m != "precache" {
				break
			}
			fctx, cancel := context.WithTimeout(ctx, time.Minute)
			if _, _, err := p.get(fctx, r); err != nil && !errors.Is(err, context.Canceled) {
				p.log.Debug("photo precache", "reg", r, "err", err)
			}
			cancel()
		}
	}
}

func (p *photoService) routes(mux *http.ServeMux) {
	// The image: cached/local file, or (online, allowed) fetched now.
	mux.HandleFunc("GET /api/aircraft/photo/{reg}", func(w http.ResponseWriter, r *http.Request) {
		reg := strings.ToUpper(r.PathValue("reg"))
		if !photoReg.MatchString(reg) {
			http.NotFound(w, r)
			return
		}
		f, _ := p.cached(reg)
		if f == "" {
			online, mode := p.state()
			if online && mode != "off" {
				ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
				f, _, _ = p.get(ctx, reg)
				cancel()
			}
		}
		if f == "" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "public, max-age=86400")
		http.ServeFile(w, r, f)
	})
	// Credit and status, so the UI can say why there's no photo.
	mux.HandleFunc("GET /api/aircraft/photo/{reg}/info", func(w http.ResponseWriter, r *http.Request) {
		reg := strings.ToUpper(r.PathValue("reg"))
		if !photoReg.MatchString(reg) {
			http.NotFound(w, r)
			return
		}
		f, cr := p.cached(reg)
		online, mode := p.state()
		writeJSON(w, map[string]any{"registration": reg, "cached": f != "", "credit": cr, "online": online, "mode": mode})
	})
	mux.HandleFunc("GET /api/aircraft/photos", func(w http.ResponseWriter, _ *http.Request) {
		ents, _ := os.ReadDir(p.dir)
		n, none, bytes := 0, 0, int64(0)
		for _, e := range ents {
			if fi, err := e.Info(); err == nil {
				bytes += fi.Size()
			}
			switch filepath.Ext(e.Name()) {
			case ".jpg", ".jpeg", ".png":
				n++
			case ".json":
				if b, err := os.ReadFile(filepath.Join(p.dir, e.Name())); err == nil && strings.Contains(string(b), `"none": true`) {
					none++
				}
			}
		}
		online, mode := p.state()
		p.mu.Lock()
		q := p.queued
		p.mu.Unlock()
		writeJSON(w, map[string]any{"photos": n, "none_found": none, "bytes": bytes, "online": online, "mode": mode, "queued": q})
	})
}
