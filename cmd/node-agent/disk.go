package main

// Disk usage, windirstat style: walk one filesystem (du -x semantics) and
// serve a size tree the console draws as a cushion treemap. Docker and
// containerd internals get names a person can act on ("volume node_iss-data",
// "build cache") instead of hashes.

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

type duNode struct {
	Name     string    `json:"name"`
	Label    string    `json:"label,omitempty"` // human name for docker internals
	Size     int64     `json:"size"`            // bytes on disk (blocks × 512)
	Files    int64     `json:"files"`
	Dir      bool      `json:"dir,omitempty"`
	Other    bool      `json:"other,omitempty"` // merged small items
	Children []*duNode `json:"children,omitempty"`
}

type duReport struct {
	Root      string    `json:"root"`
	Scanned   time.Time `json:"scanned"`
	TookS     float64   `json:"took_s"`
	Total     int64     `json:"fs_total"`
	Used      int64     `json:"fs_used"`
	Free      int64     `json:"fs_avail"`
	Errors    int       `json:"errors"`
	MinBytes  int64     `json:"min_bytes"` // items smaller than this are merged
	Tree      *duNode   `json:"tree"`
	Scanning  bool      `json:"scanning"`
	LastError string    `json:"last_error,omitempty"`
}

type diskWalker struct {
	root  string // where the host's / is visible (/host in the container)
	every time.Duration
	log   *slog.Logger

	mu       sync.Mutex
	rep      *duReport
	scanning bool
	kick     chan struct{}
}

// dockerLabel names the directories people ask about.
func dockerLabel(rel string) string {
	switch {
	case rel == "/var/lib/docker/buildkit":
		return "Docker build cache"
	case rel == "/var/lib/docker/volumes":
		return "Docker volumes"
	case strings.HasPrefix(rel, "/var/lib/docker/volumes/"):
		name := strings.TrimPrefix(rel, "/var/lib/docker/volumes/")
		if !strings.Contains(name, "/") {
			if len(name) == 64 {
				return "anonymous volume " + name[:12]
			}
			return "volume " + name
		}
	case rel == "/var/lib/docker/containers":
		return "container logs & state"
	case rel == "/var/lib/docker/overlay2":
		return "container layers (overlay2)"
	case rel == "/var/lib/docker/image":
		return "image metadata"
	case rel == "/var/lib/containerd/io.containerd.content.v1.content":
		return "image downloads (compressed layers)"
	case rel == "/var/lib/containerd/io.containerd.snapshotter.v1.overlayfs":
		return "image layers (unpacked)"
	case rel == "/var/lib/containerd/io.containerd.snapshotter.v1.overlayfs/snapshots":
		return "layer snapshots"
	case rel == "/var/log/journal":
		return "systemd journal"
	case rel == "/var/cache/apt":
		return "apt package cache"
	case rel == "/usr/lib/modules", rel == "/lib/modules":
		return "kernel modules"
	}
	return ""
}

func (d *diskWalker) run(ctx context.Context) {
	t := time.NewTicker(d.every)
	defer t.Stop()
	for {
		d.scan(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-d.kick:
		}
	}
}

func (d *diskWalker) scan(ctx context.Context) {
	d.mu.Lock()
	d.scanning = true
	d.mu.Unlock()
	t0 := time.Now()
	rep := &duReport{Root: "/", Scanned: t0}
	var sf syscall.Statfs_t
	if err := syscall.Statfs(d.root, &sf); err == nil {
		bs := int64(sf.Bsize)
		rep.Total = int64(sf.Blocks) * bs
		rep.Free = int64(sf.Bavail) * bs
		rep.Used = (int64(sf.Blocks) - int64(sf.Bfree)) * bs
	}
	var rootDev uint64
	if fi, err := os.Lstat(d.root); err == nil {
		rootDev = uint64(fi.Sys().(*syscall.Stat_t).Dev)
	}
	tree := &duNode{Name: "/", Dir: true}
	errs := 0
	var walk func(dir string, n *duNode)
	walk = func(dir string, n *duNode) {
		if ctx.Err() != nil {
			return
		}
		ents, err := os.ReadDir(dir)
		if err != nil {
			errs++
		}
		for _, e := range ents {
			p := filepath.Join(dir, e.Name())
			fi, err := os.Lstat(p)
			if err != nil {
				errs++
				continue
			}
			st, ok := fi.Sys().(*syscall.Stat_t)
			if !ok || uint64(st.Dev) != rootDev {
				continue // another filesystem: /proc, /sys, container mounts
			}
			c := &duNode{Name: e.Name(), Size: st.Blocks * 512}
			if fi.IsDir() {
				c.Dir = true
				c.Size = 0
				rel := strings.TrimPrefix(p, strings.TrimRight(d.root, "/"))
				c.Label = dockerLabel(rel)
				walk(p, c)
			} else {
				c.Files = 1
			}
			n.Size += c.Size
			n.Files += c.Files
			n.Children = append(n.Children, c)
		}
	}
	walk(d.root, tree)
	rep.Errors = errs
	rep.TookS = time.Since(t0).Seconds()
	// Keep anything ≥ 0.05 % of the used space; fold the rest per directory.
	rep.MinBytes = max(rep.Used, tree.Size) / 2000
	prune(tree, rep.MinBytes)
	rep.Tree = tree
	d.mu.Lock()
	d.rep, d.scanning = rep, false
	d.mu.Unlock()
	d.log.Info("disk scan", "took", time.Since(t0).Round(time.Millisecond), "bytes", tree.Size, "errors", errs)
}

func prune(n *duNode, min int64) {
	if len(n.Children) == 0 {
		return
	}
	var keep []*duNode
	other := &duNode{Other: true}
	for _, c := range n.Children {
		if c.Size >= min {
			prune(c, min)
			keep = append(keep, c)
		} else {
			other.Size += c.Size
			other.Files += max(c.Files, 1)
		}
	}
	if other.Size > 0 {
		other.Name = "(small items)"
		keep = append(keep, other)
	}
	sort.Slice(keep, func(i, j int) bool { return keep[i].Size > keep[j].Size })
	n.Children = keep
}

func (d *diskWalker) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("refresh") == "1" {
		select {
		case d.kick <- struct{}{}:
		default:
		}
	}
	d.mu.Lock()
	rep := d.rep
	scanning := d.scanning
	d.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if rep == nil {
		w.WriteHeader(http.StatusAccepted)
		json.NewEncoder(w).Encode(map[string]any{"scanning": true})
		return
	}
	out := *rep
	out.Scanning = scanning
	json.NewEncoder(w).Encode(out)
}

// serveDisk starts the walker and the HTTP listener.
func serveDisk(ctx context.Context, addr, root string, every time.Duration, log *slog.Logger) {
	if fi, err := os.Stat(root); err != nil || !fi.IsDir() {
		root = "/"
	}
	d := &diskWalker{root: root, every: every, log: log, kick: make(chan struct{}, 1)}
	go d.run(ctx)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/disk", d.serve)
	srv := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		srv.Close()
	}()
	log.Info("disk usage listening", "addr", addr, "root", root)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Error("disk listener", "err", err)
	}
}
