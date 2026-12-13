package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/sworrl/spectranode/internal/lossless"
)

// Retention for scanner clips: audio goes AUDIO_KEEP (30 days) after the
// transmission, except a clip the owner starred, or one whose voice is
// a speaker the owner has named or marked as themselves (speakers.go).
// The hit itself, with its transcript and measurements, stays and is
// marked "audio removed". AUDIO_MAX_MB still caps the folder, oldest
// unprotected clips first. It runs as the clip migrator's Prune step
// (lossless.go): nice 19, idle I/O, never while a pass is near or being
// recorded, never alongside a compression.

// clipPolicy is the configurable part (main.go).
type clipPolicy struct {
	Keep   time.Duration // AUDIO_KEEP
	MaxMB  int64         // AUDIO_MAX_MB
	DryRun bool          // RETAIN_DRY_RUN
}

// clipVerdict is what the policy says about one clip.
type clipVerdict struct {
	Keep     bool      `json:"keep"`
	Reason   string    `json:"reason"`
	DeleteAt time.Time `json:"delete_at,omitzero"`
}

// clipFacts is what the decision needs about one clip.
type clipFacts struct {
	Start    time.Time // the transmission (or the file's time when no hit is known)
	Starred  bool
	Speaker  string // a named speaker or "me" heard in it ("" none)
	SelfHint bool   // the owner said this transmission was theirs
	Pending  bool   // speaker analysis hasn't looked at it yet
}

// decideClip is the keep/delete rule, pure for the tests.
func decideClip(f clipFacts, p clipPolicy) clipVerdict {
	switch {
	case f.Starred:
		return clipVerdict{Keep: true, Reason: "starred"}
	case f.Speaker != "":
		return clipVerdict{Keep: true, Reason: "voice of " + f.Speaker}
	case f.SelfHint:
		return clipVerdict{Keep: true, Reason: "you said this was you"}
	case p.Keep <= 0:
		return clipVerdict{Keep: true, Reason: "AUDIO_KEEP is off"}
	}
	v := clipVerdict{Reason: fmt.Sprintf("older than %s", days(p.Keep)), DeleteAt: f.Start.Add(p.Keep)}
	if f.Pending && !time.Now().Before(v.DeleteAt) {
		return clipVerdict{Keep: true, Reason: "waiting for speaker analysis"}
	}
	return v
}

func days(d time.Duration) string {
	if d%(24*time.Hour) == 0 {
		n := int(d / (24 * time.Hour))
		if n == 1 {
			return "1 day"
		}
		return fmt.Sprintf("%d days", n)
	}
	return d.String()
}

// clipIDRe takes the hit id from a stored clip or decoded-voice file.
var clipIDRe = regexp.MustCompile(`^([0-9TZ]+-[0-9]+)(-voice)?\.(wav|flac|wav\.zst)$`)

// ---------------------------------------------------------------- stars

// keepStore is the owner's starred hits: hit id → when. It is its own
// file so a star outlives the hit falling out of the in-memory log.
type keepStore struct {
	mu   sync.Mutex
	path string
	ids  map[string]time.Time
}

func newKeepStore(dir string) *keepStore {
	k := &keepStore{path: filepath.Join(dir, "keep.json"), ids: map[string]time.Time{}}
	if b, err := os.ReadFile(k.path); err == nil {
		json.Unmarshal(b, &k.ids)
	}
	return k
}

func (k *keepStore) set(id string, on bool) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if on {
		k.ids[id] = time.Now().UTC()
	} else {
		delete(k.ids, id)
	}
	b, _ := json.Marshal(k.ids)
	tmp := k.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, k.path)
}

func (k *keepStore) has(id string) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	_, ok := k.ids[id]
	return ok
}

// ---------------------------------------------------------------- speakers

// clipKeepers returns, per hit id, the named speaker heard in it (or
// "Me"), the hits the owner says were theirs, and the hits speaker
// analysis hasn't reached yet.
func (sp *spkHub) clipKeepers(ids []string) (named map[string]string, self, pending map[string]bool) {
	named, self, pending = map[string]string{}, map[string]bool{}, map[string]bool{}
	if sp == nil {
		return
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	for _, t := range sp.st.Turns {
		p := sp.byID[t.Speaker]
		for n := 0; p != nil && p.MergedInto != "" && n < 10; n++ {
			p = sp.byID[p.MergedInto]
		}
		if p != nil && (p.Kind == kindMe || p.Kind == kindKnown || p.Label != "") {
			named[t.Hit] = p.name()
		}
	}
	for _, h := range sp.st.SelfHits {
		self[h] = true
	}
	for _, id := range ids {
		if _, ok := sp.st.Done[id]; !ok {
			pending[id] = true
		}
	}
	return
}

// ---------------------------------------------------------------- plan

// clipItem is one clip under the policy.
type clipItem struct {
	ID      string      `json:"id"`
	Files   []string    `json:"files"`
	Bytes   int64       `json:"bytes"`
	Start   time.Time   `json:"start"`
	FreqHz  int64       `json:"freq_hz,omitempty"`
	Name    string      `json:"name,omitempty"`
	Verdict clipVerdict `json:"verdict"`
	Due     bool        `json:"due"`
	mod     time.Time
}

type clipAction struct {
	At     time.Time `json:"at"`
	Files  int       `json:"files"`
	Bytes  int64     `json:"bytes"`
	DryRun bool      `json:"dry_run,omitempty"`
	Note   string    `json:"note"`
}

type clipRetainState struct {
	FreedBytes int64        `json:"freed_bytes"`
	FreedFiles int          `json:"freed_files"`
	LastRun    time.Time    `json:"last_run,omitzero"`
	Log        []clipAction `json:"log"`
}

var (
	clipRetMu sync.Mutex
	clipRet   clipRetainState
	clipDry   = map[string]bool{} // dry-run deletions already logged, by file
)

func (s *service) clipRetainPath() string {
	return filepath.Join(s.cfg.DataDir, "scanner", ".lossless", "retention.json")
}

func (s *service) loadClipRetain() {
	if b, err := os.ReadFile(s.clipRetainPath()); err == nil {
		clipRetMu.Lock()
		json.Unmarshal(b, &clipRet)
		clipRetMu.Unlock()
	}
}

func (s *service) saveClipRetain() {
	clipRetMu.Lock()
	b, _ := json.Marshal(clipRet)
	clipRetMu.Unlock()
	os.MkdirAll(filepath.Dir(s.clipRetainPath()), 0o755)
	tmp := s.clipRetainPath() + ".tmp"
	if os.WriteFile(tmp, b, 0o644) == nil {
		os.Rename(tmp, s.clipRetainPath())
	}
}

// clipPlan lists every stored clip, oldest first, with its verdict.
func (s *service) clipPlan(now time.Time) []clipItem {
	dir := filepath.Join(s.cfg.DataDir, "scanner", "audio")
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	byID := map[string]*clipItem{}
	var items []*clipItem
	have := map[string]bool{}
	for _, e := range ents {
		n := e.Name()
		if e.IsDir() || !lossless.IsAudio(n) || lossless.IsTemp(n) { // .wav, .flac, .wav.zst
			continue
		}
		fi, err := e.Info()
		if err != nil {
			continue
		}
		have[n] = true
		id := n // decoder scratch files stand alone
		if m := clipIDRe.FindStringSubmatch(n); m != nil {
			id = m[1]
		}
		it := byID[id]
		if it == nil {
			it = &clipItem{ID: id, Start: fi.ModTime(), mod: fi.ModTime()}
			byID[id] = it
			items = append(items, it)
		}
		it.Files = append(it.Files, n)
		it.Bytes += fi.Size()
		if fi.ModTime().After(it.mod) {
			it.mod = fi.ModTime()
		}
	}
	s.hits.linkAudio(have)
	ids := make([]string, 0, len(items))
	for _, it := range items {
		ids = append(ids, it.ID)
		if h, ok := s.hits.get(it.ID); ok {
			it.Start, it.FreqHz, it.Name = h.Start, h.FreqHz, h.Name
		}
	}
	named, self, pending := s.spk.clipKeepers(ids)
	for _, it := range items {
		// Only hits still in the log can be waiting for the speaker
		// worker: older ones never will be looked at.
		_, inLog := s.hits.get(it.ID)
		v := decideClip(clipFacts{Start: it.Start, Starred: s.keep.has(it.ID), Speaker: named[it.ID], SelfHint: self[it.ID],
			Pending: pending[it.ID] && inLog}, s.cfg.Clips)
		if !v.Keep && now.Sub(it.mod) < clipSettle {
			v = clipVerdict{Keep: true, Reason: "still being written"}
		}
		it.Verdict, it.Due = v, !v.Keep && !now.Before(v.DeleteAt)
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Start.Before(items[j].Start) })
	// AUDIO_MAX_MB: the oldest clips the policy doesn't protect go first.
	var total int64
	for _, it := range items {
		total += it.Bytes
	}
	for _, it := range items {
		if s.cfg.Clips.MaxMB <= 0 || total <= s.cfg.Clips.MaxMB<<20 {
			break
		}
		if it.Verdict.Keep && it.Verdict.Reason != "still being written" && it.Verdict.Reason != "waiting for speaker analysis" {
			continue // starred or a named voice: never for space
		}
		if it.Verdict.Reason == "still being written" {
			continue
		}
		if !it.Due {
			it.Verdict = clipVerdict{Reason: fmt.Sprintf("over the %d MB clip limit (oldest go first)", s.cfg.Clips.MaxMB), DeleteAt: now}
			it.Due = true
		}
		total -= it.Bytes
	}
	out := make([]clipItem, len(items))
	for i, it := range items {
		out[i] = *it
	}
	return out
}

// retainClips is the migrator's Prune step.
func (s *service) retainClips(ctx context.Context, busy func() string) {
	defer func() {
		clipRetMu.Lock()
		clipRet.LastRun = time.Now()
		clipRetMu.Unlock()
		s.saveClipRetain()
	}()
	dir := filepath.Join(s.cfg.DataDir, "scanner", "audio")
	now := time.Now()
	var nFiles, would int
	var freed, wouldB int64
	for _, it := range s.clipPlan(now) {
		if !it.Due {
			continue
		}
		if ctx.Err() != nil || busy() != "" {
			break
		}
		if s.cfg.Clips.DryRun {
			clipRetMu.Lock()
			if !clipDry[it.ID] {
				clipDry[it.ID] = true
				would++
				wouldB += it.Bytes
				s.log.Info("clip retention (dry run): would delete", "id", it.ID, "files", strings.Join(it.Files, ","), "bytes", it.Bytes, "why", it.Verdict.Reason)
			}
			clipRetMu.Unlock()
			continue
		}
		var gone int64
		n := 0
		for _, f := range it.Files {
			p := filepath.Join(dir, f)
			fi, err := os.Stat(p)
			if err != nil {
				continue
			}
			if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
				s.log.Warn("clip retention: delete", "file", p, "err", err)
				continue
			}
			gone += fi.Size()
			n++
		}
		if n == 0 {
			continue
		}
		nFiles += n
		freed += gone
		why := it.Verdict.Reason
		t := time.Now().UTC()
		if _, ok := s.hits.get(it.ID); ok {
			s.hits.update(it.ID, func(h *Hit) {
				h.Audio, h.AudioKept, h.AudioRemoved, h.AudioRemovedAt = "", false, why, &t
				if h.Digital != nil {
					h.Digital.VoiceAudio = ""
				}
			})
		}
	}
	clipRetMu.Lock()
	switch {
	case nFiles > 0:
		clipRet.FreedBytes += freed
		clipRet.FreedFiles += nFiles
		clipRet.Log = append(clipRet.Log, clipAction{At: now, Files: nFiles, Bytes: freed, Note: "deleted"})
	case would > 0:
		clipRet.Log = append(clipRet.Log, clipAction{At: now, Files: would, Bytes: wouldB, DryRun: true, Note: "would delete"})
	}
	if len(clipRet.Log) > 100 {
		clipRet.Log = clipRet.Log[len(clipRet.Log)-100:]
	}
	clipRetMu.Unlock()
	if nFiles > 0 {
		s.log.Info("clip retention: deleted", "files", nFiles, "freed", freed)
	}
}

// ---------------------------------------------------------------- HTTP

type clipRetainView struct {
	Service   string           `json:"service"`
	DryRun    bool             `json:"dry_run"`
	Settings  []map[string]any `json:"settings"`
	Rules     []map[string]any `json:"rules"`
	Clips     int              `json:"clips"`
	Bytes     int64            `json:"bytes"`
	Kept      int              `json:"kept"`
	KeptBytes int64            `json:"kept_bytes"`
	WouldFree int64            `json:"would_free_bytes"`
	Next      []clipItem       `json:"next"`      // the soonest to go
	Protected []clipItem       `json:"protected"` // kept past AUDIO_KEEP or for a reason
	clipRetainState
}

func (s *service) clipRetainView() clipRetainView {
	now := time.Now()
	p := s.cfg.Clips
	v := clipRetainView{Service: "scanner", DryRun: p.DryRun, Next: []clipItem{}, Protected: []clipItem{}}
	items := s.clipPlan(now)
	for _, it := range items {
		v.Clips++
		v.Bytes += it.Bytes
		switch {
		case it.Due:
			v.WouldFree += it.Bytes
			if len(v.Next) < 40 {
				v.Next = append(v.Next, it)
			}
		case it.Verdict.Keep && it.Verdict.Reason != "still being written":
			v.Kept++
			v.KeptBytes += it.Bytes
			if len(v.Protected) < 60 {
				v.Protected = append(v.Protected, it)
			}
		}
	}
	for _, it := range items { // then the next ones in line
		if !it.Due && !it.Verdict.Keep && len(v.Next) < 40 {
			v.Next = append(v.Next, it)
		}
	}
	clipRetMu.Lock()
	v.clipRetainState = clipRet
	v.Log = append([]clipAction(nil), clipRet.Log...)
	clipRetMu.Unlock()
	set := func(env, val, def, what string) map[string]any {
		return map[string]any{"env": env, "value": val, "default": def, "what": what}
	}
	v.Settings = []map[string]any{
		set("AUDIO_KEEP", days(p.Keep), "30 days", "how long a voice clip's audio is kept"),
		set("AUDIO_MAX_MB", fmt.Sprintf("%d MB", p.MaxMB), "4000 MB", "most clip audio kept; the oldest unprotected clips go first"),
		set("RETAIN_DRY_RUN", fmt.Sprint(p.DryRun), "false", "true: only list what would be deleted"),
	}
	v.Rules = []map[string]any{{"cat": "clips", "label": "Scanner voice clips",
		"explain": fmt.Sprintf("Audio is deleted %s after the transmission. Clips you star are kept, and so are clips whose voice is a speaker you have named or marked as you. The hit stays in the log with its transcript and measurements; only the sound goes.", days(p.Keep))}}
	return v
}

func (s *service) retentionRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/scanner/retention", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, s.clipRetainView()) })
	// The keep star on a hit (LAN only: it changes what is stored).
	mux.HandleFunc("PUT /api/scanner/hits/{id}/keep", lanOnly(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		var body struct {
			Keep bool `json:"keep"`
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&body) != nil {
			httpErr(w, http.StatusBadRequest, errors.New(`body must be {"keep": true|false}`))
			return
		}
		if _, ok := s.hits.get(id); !ok {
			httpErr(w, http.StatusNotFound, errors.New("no such hit in the recent log"))
			return
		}
		if err := s.keep.set(id, body.Keep); err != nil {
			httpErr(w, http.StatusInternalServerError, err)
			return
		}
		h, _ := s.hits.update(id, func(h *Hit) { h.Keep = body.Keep })
		writeJSON(w, h)
	}))
}
