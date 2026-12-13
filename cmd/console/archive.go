package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/sworrl/spectranode/internal/lossless"
)

// archive copies decoded SSTV images from the roof node's iss-sstv to the
// hub, so they survive the node's SD card and show up when WiFi was down
// at decode time (a periodic sync backfills anything missed).
type archive struct {
	dir    string
	issURL string
	log    *slog.Logger
	client http.Client
}

var safeName = regexp.MustCompile(`^[A-Za-z0-9._-]+\.(png|webp)$`)

func (a *archive) syncLoop(ctx context.Context) {
	a.client.Timeout = 60 * time.Second
	for {
		if err := a.sync(ctx); err != nil && ctx.Err() == nil {
			a.log.Debug("image sync", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(10 * time.Minute):
		}
	}
}

func (a *archive) sync(ctx context.Context) error {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, a.issURL+"/api/images", nil)
	resp, err := a.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var metas []json.RawMessage
	if err := json.NewDecoder(resp.Body).Decode(&metas); err != nil {
		return err
	}
	for _, raw := range metas {
		var m struct {
			File string `json:"file"`
		}
		if json.Unmarshal(raw, &m) != nil || !safeName.MatchString(m.File) {
			continue
		}
		// Either form here is the same image (both sides convert PNG to
		// lossless WebP on their own schedule; lossless.go).
		if _, ok := lossless.FindImage(a.dir, m.File); ok {
			continue
		}
		if err := a.save(ctx, m.File, raw); err != nil {
			a.log.Warn("archive image", "file", m.File, "err", err)
		}
	}
	return nil
}

// fetch is called on a live MQTT announcement; the node's metadata JSON
// is re-read from its API so we store exactly what it has.
func (a *archive) fetch(ctx context.Context, file string) {
	if !safeName.MatchString(file) {
		return
	}
	// Give the node a moment: it announces right after writing.
	time.Sleep(2 * time.Second)
	if err := a.sync(ctx); err != nil {
		a.log.Warn("fetch new image", "file", file, "err", err)
	}
}

func (a *archive) save(ctx context.Context, file string, meta json.RawMessage) error {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, a.issURL+"/images/"+url.PathEscape(file), nil)
	resp, err := a.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: %s", file, resp.Status)
	}
	tmp := filepath.Join(a.dir, "."+file)
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, io.LimitReader(resp.Body, 32<<20)); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(a.dir, file)); err != nil {
		return err
	}
	a.log.Info("archived SSTV image", "file", file)
	return os.WriteFile(filepath.Join(a.dir, strings.TrimSuffix(file, filepath.Ext(file))+".json"), meta, 0o644)
}

// list returns archived image metadata, newest first.
func (a *archive) list() []json.RawMessage {
	paths, _ := filepath.Glob(filepath.Join(a.dir, "*.json"))
	type item struct {
		raw json.RawMessage
		at  time.Time
	}
	var items []item
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var m struct {
			Received time.Time `json:"received"`
		}
		json.Unmarshal(b, &m)
		items = append(items, item{b, m.Received})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].at.After(items[j].at) })
	out := make([]json.RawMessage, len(items))
	for i, it := range items {
		out[i] = it.raw
	}
	return out
}
