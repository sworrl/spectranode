package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sworrl/spectranode/internal/lossless"
)

// Lossless storage for the pass recorder. rtl_sdr and rtl_fm stream raw
// IQ and PCM straight to disk during a pass (nothing may slow that down),
// so each file is compressed as soon as its pipeline is finished with it:
// pass audio to FLAC (or seekable zstd for full-scale FM noise), IQ to
// FLAC (I and Q as two 8-bit channels), PNG products to lossless WebP or an oxipng re-pack. The
// same migrator converts the files already on disk. It never runs within
// 10 minutes of a pass, while recording, or while a decode is running.

const losslessMargin = 10 * time.Minute

// settle is how long a file must sit unchanged before it is compressed.
const settle = 15 * time.Minute

func (s *service) newLossless() *lossless.Migrator {
	return lossless.New(lossless.Config{
		Service:  "pass recorder",
		StateDir: filepath.Join(s.cfg.DataDir, ".lossless"),
		DataDir:  s.cfg.DataDir,
		Categories: []lossless.Category{
			{ID: "pass-iq", Label: "Pass IQ recordings", What: "FLAC (I/Q as two 8-bit channels)"},
			{ID: "pass-audio", Label: "Pass audio", What: "FLAC, or seekable zstd when smaller"},
			{ID: "pass-images", Label: "Pass images", What: "lossless WebP or optimized PNG"},
		},
		Plan:  s.losslessPlan,
		Busy:  s.losslessBusy,
		Prune: s.retain, // retention.go: on this same thread, first in each round
		Log:   s.log,
	})
}

// losslessBusy holds compression off around passes and decodes.
func (s *service) losslessBusy() string {
	if s.pipes.Load() > 0 || len(s.decodeSem) > 0 {
		return "decoding a pass"
	}
	if !s.sdr.TryLock() {
		return "recording or surveying"
	}
	s.sdr.Unlock()
	s.mu.Lock()
	st, sched := s.state, s.schedule
	s.mu.Unlock()
	var wins []lossless.PassWindow
	for _, p := range sched {
		if p.Status == "scheduled" || p.Status == "recording" {
			wins = append(wins, lossless.Window(p.Name, p.Start, p.Stop))
		}
	}
	return lossless.PassBusy(string(st), wins, time.Now(), losslessMargin)
}

// pipeline runs a post-pass decode, marking its files as in use, and
// compresses what it left as soon as it is done.
func (s *service) pipeline(f func()) {
	s.pipes.Add(1)
	go func() {
		defer func() {
			s.pipes.Add(-1)
			if s.lossless != nil {
				s.lossless.Kick()
			}
		}()
		f()
	}()
}

func (s *service) losslessPlan(j *lossless.Journal) []lossless.Task {
	var out []lossless.Task
	ready := func(dir string, keep func(name string) bool) []string {
		ents, _ := os.ReadDir(dir)
		var ps []string
		for _, e := range ents {
			if e.IsDir() || lossless.IsTemp(e.Name()) || strings.HasPrefix(e.Name(), ".") || !keep(e.Name()) {
				continue
			}
			fi, err := e.Info()
			if err != nil || time.Since(fi.ModTime()) < settle || j.Done(filepath.Join(dir, e.Name()), fi) {
				continue
			}
			ps = append(ps, filepath.Join(dir, e.Name()))
		}
		return ps
	}
	size := func(p string) int64 {
		fi, _ := os.Stat(p)
		if fi == nil {
			return 0
		}
		return fi.Size()
	}
	for _, p := range ready(filepath.Join(s.cfg.DataDir, "iq"), func(n string) bool { return strings.HasSuffix(n, ".cu8") }) {
		out = append(out, lossless.Task{Category: "pass-iq", Path: p, Size: size(p), Run: func(ctx context.Context, th func() error) (lossless.Result, error) {
			return lossless.CompressIQ(ctx, p, th)
		}})
	}
	for _, p := range ready(filepath.Join(s.cfg.DataDir, "audio"), func(n string) bool { return strings.HasSuffix(n, ".wav") }) {
		out = append(out, lossless.Task{Category: "pass-audio", Path: p, Size: size(p), Run: func(ctx context.Context, th func() error) (lossless.Result, error) {
			return lossless.CompressAudio(ctx, p, th)
		}})
	}
	for _, p := range ready(filepath.Join(s.cfg.DataDir, "images"), func(n string) bool { return strings.HasSuffix(n, ".png") }) {
		out = append(out, lossless.Task{Category: "pass-images", Path: p, Size: size(p), Run: func(ctx context.Context, th func() error) (lossless.Result, error) {
			return s.compressImage(ctx, p)
		}})
	}
	return out
}

// compressImage converts one product and points its sidecar at the result.
func (s *service) compressImage(ctx context.Context, p string) (lossless.Result, error) {
	res, err := lossless.CompressPNG(ctx, p, true)
	if err != nil || res.Path == p {
		return res, err
	}
	side := strings.TrimSuffix(p, ".png") + ".json"
	if err := lossless.UpdateSidecar(side, filepath.Base(res.Path)); err != nil {
		s.log.Warn("lossless: image sidecar", "file", side, "err", err)
	}
	return res, nil
}
