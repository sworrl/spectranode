package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/sworrl/spectranode/internal/lossless"
)

// Lossless storage for scanner clips. A clip is written as a WAV while it
// is live (the demodulator streams into it), handed to whisper as that
// WAV, and compressed once it is closed and transcribed: FLAC (it plays
// in every browser), or seekable zstd when that is smaller or the WAV's
// header was never written (a clip cut off by a restart). The original
// goes only after the compressed copy decodes back to the same bytes.

var clipStore *lossless.Migrator // GET /api/lossless; nil until started

// storedClipRe matches clip and decoded-voice files in any stored form.
var storedClipRe = regexp.MustCompile(`^[0-9TZ]+-[0-9]+(-voice)?\.(wav|flac|wav\.zst)$`)

const (
	clipSettle   = 3 * time.Minute  // closed and untouched this long
	orphanSettle = 30 * time.Minute // header never written: surely abandoned
)

func (s *service) runLossless(ctx context.Context) {
	g := lossless.NewPassGuard(s.cfg.RecorderURL)
	go g.Run(ctx)
	clipStore = lossless.New(lossless.Config{
		Service:  "scanner",
		StateDir: filepath.Join(s.cfg.DataDir, "scanner", ".lossless"),
		DataDir:  s.cfg.DataDir,
		Categories: []lossless.Category{
			{ID: "clips", Label: "Scanner clips", What: "FLAC, or seekable zstd when smaller"},
		},
		Plan:  s.losslessClips,
		Busy:  g.Busy,
		Prune: s.retainClips, // retention.go: same thread, first in each round
		Every: 10 * time.Minute,
		Log:   s.log,
	})
	clipStore.Run(ctx)
}

func (s *service) losslessClips(j *lossless.Journal) []lossless.Task {
	dir := filepath.Join(s.cfg.DataDir, "scanner", "audio")
	ents, _ := os.ReadDir(dir)
	var out []lossless.Task
	for _, e := range ents {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".wav") || !storedClipRe.MatchString(name) {
			continue // decoder scratch files (-disc48k, -afsk48k) are not clips
		}
		fi, err := e.Info()
		p := filepath.Join(dir, name)
		if err != nil || j.Done(p, fi) {
			continue
		}
		age := time.Since(fi.ModTime())
		if age < clipSettle || (!headerWritten(p) && age < orphanSettle) {
			continue // still being written
		}
		id := strings.TrimSuffix(strings.TrimSuffix(name, ".wav"), "-voice")
		if s.hits.awaitingText(id) {
			continue // whisper reads the WAV first
		}
		out = append(out, lossless.Task{Category: "clips", Path: p, Size: fi.Size(),
			Run: func(ctx context.Context, th func() error) (lossless.Result, error) {
				res, err := lossless.CompressAudio(ctx, p, th)
				if err == nil && res.Path != p {
					s.hits.renameAudio(name, filepath.Base(res.Path))
				}
				return res, err
			}})
	}
	return out
}

// headerWritten reports whether a clip's WAV header has been patched in
// (the scanner writes zeros first and fills them in on close).
func headerWritten(p string) bool {
	f, err := os.Open(p)
	if err != nil {
		return false
	}
	defer f.Close()
	var b [4]byte
	n, _ := f.Read(b[:])
	return n == 4 && bytes.Equal(b[:], []byte("RIFF"))
}

// awaitingText reports whether a clip is still queued for whisper.
func (hs *hitStore) awaitingText(id string) bool {
	hs.mu.Lock()
	defer hs.mu.Unlock()
	for i := len(hs.hits) - 1; i >= 0; i-- {
		if hs.hits[i].ID == id {
			return hs.hits[i].TxStatus == "queued"
		}
	}
	return false
}

// renameAudio points hits at a clip's compressed file. Only the in-memory
// copy changes: hits.jsonl keeps the .wav name, which linkAudio and the
// audio handler resolve to the compressed file.
func (hs *hitStore) renameAudio(from, to string) {
	hs.mu.Lock()
	defer hs.mu.Unlock()
	for i := range hs.hits {
		h := &hs.hits[i]
		if h.Audio == from {
			h.Audio = to
		}
		if h.Digital != nil && h.Digital.VoiceAudio == from {
			h.Digital.VoiceAudio = to
		}
	}
}

// storedAudioName returns the file a clip named in any form is kept as
// now, from the set of files present ("" when none is).
func storedAudioName(have map[string]bool, name string) string {
	stem := lossless.AudioStem(name)
	for _, e := range []string{lossless.FLACExt, lossless.WAVZstExt, lossless.WAVExt} {
		if have[stem+e] {
			return stem + e
		}
	}
	return ""
}
