package main

import (
	"context"
	"encoding/json"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/sworrl/spectranode/internal/lossless"
)

// Lossless storage on the hub. Everything the console caches keeps its
// format and name, so browsers, Leaflet, tar1090 and HTTP caches are
// unaffected: map tiles, aircraft photos and terrain tiles are re-packed
// in place (oxipng for PNG, jpegtran for JPEG, each checked pixel for
// pixel). Archived pass images move to lossless WebP when that is smaller.
// The licence snapshot moves from gzip to zstd. GET /api/lossless reports
// this migrator and the node's two for the Storage view.

var consoleStore *lossless.Migrator

const cacheSettle = 10 * time.Minute

func startLossless(ctx context.Context, cfg config, log *slog.Logger) {
	g := lossless.NewPassGuard(cfg.ISSURL)
	go g.Run(ctx)
	dir := cfg.DataDir
	consoleStore = lossless.New(lossless.Config{
		Service:  "console",
		StateDir: filepath.Join(dir, ".lossless"),
		DataDir:  dir,
		Categories: []lossless.Category{
			{ID: "tiles", Label: "Map tiles", What: "same format, re-packed (oxipng, jpegtran)"},
			{ID: "photos", Label: "Aircraft photos", What: "JPEG, Huffman re-packed by jpegtran"},
			{ID: "images", Label: "Archived pass images", What: "lossless WebP or optimized PNG"},
			{ID: "terrain", Label: "Terrain tiles", What: "PNG re-packed by oxipng"},
			{ID: "trip-db", Label: "Licence database", What: "gzip to zstd"},
			{ID: "trip-raw", Label: "FCC licence downloads", What: "zip members re-packed with zstd"},
		},
		Plan:  func(j *lossless.Journal) []lossless.Task { return consolePlan(dir, j) },
		Busy:  g.Busy,
		Every: 30 * time.Minute,
		Log:   log,
	})
	go consoleStore.Run(ctx)
}

func consolePlan(dir string, j *lossless.Journal) []lossless.Task {
	var out []lossless.Task
	add := func(cat, p string, fi fs.FileInfo, run func(ctx context.Context, th func() error) (lossless.Result, error)) {
		out = append(out, lossless.Task{Category: cat, Path: p, Size: fi.Size(), Run: run})
	}
	walk := func(root string, f func(p string, fi fs.FileInfo)) {
		filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || lossless.IsTemp(p) || strings.HasSuffix(p, ".tmp") || strings.HasPrefix(d.Name(), ".") {
				return nil
			}
			fi, err := d.Info()
			if err != nil || time.Since(fi.ModTime()) < cacheSettle || j.Done(p, fi) {
				return nil
			}
			f(p, fi)
			return nil
		})
	}
	inPlace := func(cat string) func(p string, fi fs.FileInfo) {
		return func(p string, fi fs.FileInfo) {
			add(cat, p, fi, func(ctx context.Context, _ func() error) (lossless.Result, error) {
				return lossless.OptimizeImage(ctx, p, "4")
			})
		}
	}
	walk(filepath.Join(dir, "tiles"), inPlace("tiles"))
	walk(filepath.Join(dir, "trip", "terrain"), inPlace("terrain"))
	walk(filepath.Join(dir, "aircraft-photos"), func(p string, fi fs.FileInfo) {
		if ext := strings.ToLower(filepath.Ext(p)); ext == ".jpg" || ext == ".jpeg" || ext == ".png" {
			inPlace("photos")(p, fi)
		}
	})
	walk(filepath.Join(dir, "images"), func(p string, fi fs.FileInfo) {
		if !strings.HasSuffix(p, ".png") {
			return
		}
		add("images", p, fi, func(ctx context.Context, _ func() error) (lossless.Result, error) {
			if _, err := os.Stat(strings.TrimSuffix(p, ".png") + ".webp"); err == nil {
				return lossless.OptimizePNG(ctx, p, "4") // a WebP copy is already here
			}
			res, err := lossless.CompressPNG(ctx, p, true)
			if err == nil && res.Path != p {
				lossless.UpdateSidecar(strings.TrimSuffix(p, ".png")+".json", filepath.Base(res.Path))
			}
			return res, err
		})
	})
	walk(filepath.Join(dir, "trip", "hamdb", "raw"), func(p string, fi fs.FileInfo) {
		if strings.HasSuffix(p, ".zip") {
			add("trip-raw", p, fi, func(ctx context.Context, th func() error) (lossless.Result, error) {
				return lossless.RepackZip(ctx, p, lossless.Best, th)
			})
		}
	})
	hamdb := filepath.Join(dir, "trip", "hamdb", "hamdb.gob.gz")
	if fi, err := os.Stat(hamdb); err == nil && time.Since(fi.ModTime()) > cacheSettle && !j.Done(hamdb, fi) {
		add("trip-db", hamdb, fi, func(ctx context.Context, th func() error) (lossless.Result, error) {
			return lossless.RecompressGzip(ctx, hamdb, lossless.Best, th)
		})
	}
	return out
}

// losslessRoutes serves GET /api/lossless: this console's progress and the
// node's (scanner clips, pass recorder), fetched in parallel.
func losslessRoutes(mux *http.ServeMux, cfg config) {
	c := &http.Client{Timeout: 4 * time.Second}
	mux.HandleFunc("GET /api/lossless", func(w http.ResponseWriter, r *http.Request) {
		type svc struct {
			Name   string          `json:"name"`
			Status json.RawMessage `json:"status,omitempty"`
			Error  string          `json:"error,omitempty"`
		}
		out := make([]svc, 3)
		var wg sync.WaitGroup
		get := func(i int, name, url string) {
			defer wg.Done()
			out[i].Name = name
			if url == "" {
				out[i].Error = "not configured"
				return
			}
			req, _ := http.NewRequestWithContext(r.Context(), http.MethodGet, url+"/api/lossless", nil)
			resp, err := c.Do(req)
			if err != nil {
				out[i].Error = "unreachable"
				return
			}
			defer resp.Body.Close()
			var raw json.RawMessage
			if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&raw) != nil {
				out[i].Error = resp.Status
				return
			}
			out[i].Status = raw
		}
		wg.Add(2)
		go get(1, "scanner", cfg.ScannerURL)
		go get(2, "pass recorder", cfg.ISSURL)
		out[0].Name = "console"
		if consoleStore != nil {
			b, _ := json.Marshal(consoleStore.Status())
			out[0].Status = b
		}
		wg.Wait()
		writeJSON(w, out)
	})
	// GET /api/retention: what the node keeps and deletes (the pass
	// recorder's and the scanner's retention.go), for the Storage view.
	mux.HandleFunc("GET /api/retention", func(w http.ResponseWriter, r *http.Request) {
		type svc struct {
			Name   string          `json:"name"`
			Status json.RawMessage `json:"status,omitempty"`
			Error  string          `json:"error,omitempty"`
		}
		srcs := []struct{ name, url string }{{"pass recorder", cfg.ISSURL}, {"scanner", cfg.ScannerURL}}
		paths := []string{"/api/retention", "/api/scanner/retention"}
		out := make([]svc, len(srcs))
		var wg sync.WaitGroup
		for i, src := range srcs {
			out[i].Name = src.name
			if src.url == "" {
				out[i].Error = "not configured"
				continue
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				req, _ := http.NewRequestWithContext(r.Context(), http.MethodGet, src.url+paths[i], nil)
				resp, err := c.Do(req)
				if err != nil {
					out[i].Error = "unreachable"
					return
				}
				defer resp.Body.Close()
				var raw json.RawMessage
				if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&raw) != nil {
					out[i].Error = resp.Status
					return
				}
				out[i].Status = raw
			}()
		}
		wg.Wait()
		writeJSON(w, out)
	})
}
