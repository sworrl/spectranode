package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/sworrl/spectranode/internal/lossless"
	"github.com/sworrl/spectranode/internal/sstv"
)

// Retention: what pass files are worth keeping. A pass's audio and IQ
// stay only when the pass decoded or came close; everything else goes
// after a grace period, so a fresh failed pass can still be looked at.
// The recording's row stays (marked "audio removed") so history and
// stats are intact. It runs on the lossless migrator's thread (nice 19,
// idle I/O, one thing at a time, paused around passes and decodes), so it
// never touches a file a recorder, decoder or compression has open.
//
// "Came close" means any one of:
//
//   - a product: any SSTV image (the decoder emits one from 15 % of its
//     sync pulses up) or any Meteor image;
//   - Meteor: SatDump's deframer synced, or it wrote any CADU frames;
//   - the FM quieting test (quieting.go) found a window at least
//     RETAIN_HEARD_DB deep. On the station's passes of 23–24 Oct 2026 the
//     noise-only windows reached −0.07 to −0.21 dB (FM satellites never
//     past −0.15), the faint-but-real ISS SSTV dips (≈40 s long, 160 s
//     apart, the ARISS cadence) were −0.45 to −0.63 dB, and the pass that
//     decoded was −4.16 dB. 0.40 dB is about twice the deepest noise.
//     For FM transponders this is also the voice test: a transponder
//     only transmits while someone is talking through it, and pass audio
//     is not transcribed.

// retainPolicy is the configurable part (main.go).
type retainPolicy struct {
	Grace   time.Duration // RETAIN_GRACE: failed passes are kept this long
	HeardDB float64       // RETAIN_HEARD_DB: quieting this deep means "heard"
	DryRun  bool          // RETAIN_DRY_RUN: only log and show what would go
	IQMaxMB int64         // REC_IQ_MAX_MB: decoded passes' IQ, oldest over this goes
}

// verdict is what the policy says about one pass's files now.
type verdict struct {
	Keep     bool      `json:"keep"`
	Reason   string    `json:"reason"`
	DeleteAt time.Time `json:"delete_at,omitzero"` // when not kept
}

// due reports whether a not-kept item's grace period is over.
func (v verdict) due(now time.Time) bool { return !v.Keep && !now.Before(v.DeleteAt) }

// deepest returns the deepest heard window (0 when none).
func deepest(hs []Heard) Heard {
	var d Heard
	for _, h := range hs {
		if h.DropDB < d.DropDB {
			d = h
		}
	}
	return d
}

// passVerdict decides a pass's audio. It is pure: tests feed it records.
func passVerdict(r Recording, p retainPolicy) verdict {
	switch {
	case r.Status == "decoding":
		return verdict{Keep: true, Reason: "still decoding"}
	case r.Products > 0:
		return verdict{Keep: true, Reason: fmt.Sprintf("decoded %d image%s", r.Products, plural(r.Products))}
	case r.LRPTFrames > 0:
		return verdict{Keep: true, Reason: fmt.Sprintf("Meteor decoder got %d frames", r.LRPTFrames)}
	case r.LRPTSync:
		return verdict{Keep: true, Reason: "Meteor decoder found sync"}
	}
	if d := deepest(r.Heard); d.DropDB <= -p.HeardDB && p.HeardDB > 0 {
		return verdict{Keep: true, Reason: fmt.Sprintf("signal heard: %.2f dB quieting for %.0f s (keeps from %.2f dB)", d.DropDB, d.EndS-d.StartS, p.HeardDB)}
	}
	if !r.HeardChecked && r.Kind != KindLRPT {
		return verdict{Keep: true, Reason: "waiting for the carrier check"}
	}
	end := r.Ended
	if end.IsZero() {
		end = r.LOS
	}
	why := "nothing decoded, no carrier heard"
	if d := deepest(r.Heard); d.DropDB < 0 {
		why = fmt.Sprintf("nothing decoded, deepest quieting %.2f dB (under %.2f)", d.DropDB, p.HeardDB)
	}
	if r.Kind == KindLRPT {
		why = "no Meteor sync or frames"
	}
	return verdict{Reason: why, DeleteAt: end.Add(p.Grace)}
}

// iqVerdict: IQ stays only for passes that produced something.
func iqVerdict(r *Recording, mod time.Time, p retainPolicy) verdict {
	if r == nil {
		return verdict{Reason: "no recording matches this file", DeleteAt: mod.Add(p.Grace)}
	}
	switch {
	case r.Status == "decoding":
		return verdict{Keep: true, Reason: "still decoding"}
	case r.Products > 0:
		return verdict{Keep: true, Reason: fmt.Sprintf("decoded %d image%s", r.Products, plural(r.Products))}
	}
	end := r.Ended
	if end.IsZero() {
		end = r.LOS
	}
	return verdict{Reason: "the pass produced no image", DeleteAt: end.Add(p.Grace)}
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// retainItem is one row of the Storage view and one unit of work.
type retainItem struct {
	Cat     string    `json:"cat"` // pass-audio | pass-iq | sstv-dup
	Key     string    `json:"key,omitempty"`
	Sat     string    `json:"sat,omitempty"`
	AOS     time.Time `json:"aos,omitzero"`
	Files   []string  `json:"files"`
	Bytes   int64     `json:"bytes"`
	paths   []string
	Verdict verdict `json:"verdict"`
	Due     bool    `json:"due"`
}

// retainAction is one deletion (or, in a dry run, one that would be).
type retainAction struct {
	At     time.Time `json:"at"`
	Cat    string    `json:"cat"`
	Sat    string    `json:"sat,omitempty"`
	Files  []string  `json:"files"`
	Bytes  int64     `json:"bytes"`
	Reason string    `json:"reason"`
	DryRun bool      `json:"dry_run,omitempty"`
}

// retainState is persisted in .lossless/retention.json.
type retainState struct {
	FreedBytes int64          `json:"freed_bytes"`
	FreedFiles int            `json:"freed_files"`
	LastRun    time.Time      `json:"last_run,omitzero"`
	Log        []retainAction `json:"log"`
}

type retention struct {
	mu    sync.Mutex
	st    retainState
	whole map[string]bool // read-back checks done (audioWhole)
}

func (s *service) retainPath() string {
	return filepath.Join(s.cfg.DataDir, ".lossless", "retention.json")
}

func (s *service) loadRetention() {
	s.ret = &retention{}
	if b, err := os.ReadFile(s.retainPath()); err == nil {
		json.Unmarshal(b, &s.ret.st)
	}
}

func (s *service) saveRetention() {
	s.ret.mu.Lock()
	b, _ := json.Marshal(s.ret.st)
	s.ret.mu.Unlock()
	os.MkdirAll(filepath.Dir(s.retainPath()), 0o755)
	tmp := s.retainPath() + ".tmp"
	if os.WriteFile(tmp, b, 0o644) == nil {
		os.Rename(tmp, s.retainPath())
	}
}

func (s *service) noteRetain(a retainAction) {
	s.ret.mu.Lock()
	if !a.DryRun {
		s.ret.st.FreedBytes += a.Bytes
		s.ret.st.FreedFiles += len(a.Files)
	}
	if s.ret.st.Log = append(s.ret.st.Log, a); len(s.ret.st.Log) > 200 {
		s.ret.st.Log = s.ret.st.Log[len(s.ret.st.Log)-200:]
	}
	s.ret.mu.Unlock()
}

var stampRe = regexp.MustCompile(`[0-9]{8}T[0-9]{6}Z`)

// channelRe finds a Doppler demod's width in its name: x-16k.wav.zst.
var channelRe = regexp.MustCompile(`-([0-9]+)k\.(wav|flac|wav\.zst)$`)

func fileSize(p string) int64 {
	if fi, err := os.Stat(p); err == nil {
		return fi.Size()
	}
	return 0
}

// retentionPlan lists every pass file under the policy, kept or not.
// verify allows reading the first demod back in full (the Prune step
// does; the status view only uses what it already knows).
func (s *service) retentionPlan(now time.Time, verify bool) []retainItem {
	s.mu.Lock()
	hist := append([]Recording(nil), s.history...)
	s.mu.Unlock()
	pol := s.cfg.Retain
	audioDir, iqDir, imgDir := filepath.Join(s.cfg.DataDir, "audio"), filepath.Join(s.cfg.DataDir, "iq"), filepath.Join(s.cfg.DataDir, "images")
	var out []retainItem
	byStamp := map[string]*Recording{}
	for i := range hist {
		r := &hist[i]
		byStamp[r.AOS.UTC().Format("20060102T150405Z")] = r
		if !r.Started.IsZero() {
			if _, ok := byStamp[r.Started.UTC().Format("20060102T150405Z")]; !ok {
				byStamp[r.Started.UTC().Format("20060102T150405Z")] = r
			}
		}
		files := s.audioFiles(*r)
		if len(files) == 0 {
			continue
		}
		v := passVerdict(*r, pol)
		it := retainItem{Cat: "pass-audio", Key: r.Key, Sat: r.Name, AOS: r.AOS, Verdict: v, Due: v.due(now)}
		for _, f := range files {
			it.Files = append(it.Files, f)
			it.paths = append(it.paths, filepath.Join(audioDir, f))
			it.Bytes += fileSize(filepath.Join(audioDir, f))
		}
		out = append(out, it)
		// Two Doppler demods of one pass that stays (for now): the wider
		// one was only a second try. It goes once the first width's file
		// has read back whole, unless an image came from it.
		if it.Due {
			continue // both go with the pass
		}
		if dup, checked := s.sstvDuplicate(files, audioDir, imgDir, verify); dup != "" {
			p := filepath.Join(audioDir, dup)
			d := retainItem{Cat: "sstv-dup", Key: r.Key, Sat: r.Name, AOS: r.AOS, Files: []string{dup}, paths: []string{p}, Bytes: fileSize(p),
				Verdict: verdict{Reason: "second demodulation of the same pass; the decoder and carrier check use the first", DeleteAt: now}, Due: checked}
			if !checked {
				d.Verdict.Reason += " (deleted after the first file is read back whole)"
			}
			out = append(out, d)
		}
	}
	// IQ: decoded passes keep theirs, newest first within REC_IQ_MAX_MB.
	if !s.cfg.KeepIQ {
		ents, _ := os.ReadDir(iqDir)
		var kept []int
		for _, e := range ents {
			n := e.Name()
			if e.IsDir() || lossless.IsTemp(n) || strings.HasPrefix(n, ".") || !hasSuffix(n, []string{".cu8", ".cu8.flac", ".cu8.zst"}) {
				continue
			}
			fi, err := e.Info()
			if err != nil {
				continue
			}
			r := byStamp[stampRe.FindString(n)]
			v := iqVerdict(r, fi.ModTime(), pol)
			it := retainItem{Cat: "pass-iq", Files: []string{n}, paths: []string{filepath.Join(iqDir, n)}, Bytes: fi.Size(), Verdict: v, Due: v.due(now)}
			if r != nil {
				it.Key, it.Sat, it.AOS = r.Key, r.Name, r.AOS
			}
			if v.Keep {
				kept = append(kept, len(out))
			}
			out = append(out, it)
		}
		sort.Slice(kept, func(i, j int) bool { return out[kept[i]].AOS.After(out[kept[j]].AOS) })
		var total int64
		for _, i := range kept {
			if total += out[i].Bytes; pol.IQMaxMB > 0 && total > pol.IQMaxMB<<20 && out[i].Verdict.Reason != "still decoding" {
				out[i].Verdict = verdict{Reason: fmt.Sprintf("decoded, but over the %d MB kept for IQ (oldest go first)", pol.IQMaxMB), DeleteAt: now}
				out[i].Due = true
			}
		}
	}
	return out
}

// sstvDuplicate returns the wider Doppler demod of a pass when the first
// width's file is there too ("" otherwise), and whether that file is
// known to read back whole.
func (s *service) sstvDuplicate(files []string, audioDir, imgDir string, verify bool) (string, bool) {
	if len(s.cfg.SSTVChannels) == 0 {
		return "", false
	}
	first := fmt.Sprintf("-%dk.", int(s.cfg.SSTVChannels[0]/1000))
	var keep, other string
	for _, f := range files {
		switch m := channelRe.FindStringSubmatch(f); {
		case m == nil:
		case strings.Contains(f, first):
			keep = f
		default:
			other = f
		}
	}
	if keep == "" || other == "" {
		return "", false
	}
	// An image decoded from the wider demod makes it the one in use.
	if ms, _ := filepath.Glob(filepath.Join(imgDir, lossless.AudioStem(other)+"-*")); len(ms) > 0 {
		return "", false
	}
	ok, known := s.audioWhole(filepath.Join(audioDir, keep), verify)
	if known && !ok {
		return "", false // the first file is damaged: keep the spare
	}
	return other, ok
}

// audioWhole reads a stored pass file to the end and checks it holds at
// least a minute of audio (cached by path, size and time). Without
// verify it only answers from the cache (known false when it can't).
func (s *service) audioWhole(p string, verify bool) (ok, known bool) {
	fi, err := os.Stat(p)
	if err != nil {
		return false, true
	}
	key := fmt.Sprintf("%s|%d|%d", p, fi.Size(), fi.ModTime().UnixNano())
	s.ret.mu.Lock()
	ok, seen := s.ret.whole[key]
	s.ret.mu.Unlock()
	if seen || !verify {
		return ok, seen
	}
	ok = readsWhole(p)
	s.ret.mu.Lock()
	if s.ret.whole == nil {
		s.ret.whole = map[string]bool{}
	}
	s.ret.whole[key] = ok
	s.ret.mu.Unlock()
	return ok, true
}

func readsWhole(p string) bool {
	f, err := lossless.OpenAudio(context.Background(), p)
	if err != nil {
		return false
	}
	defer f.Close()
	r, err := sstv.NewWAVReader(f)
	if err != nil {
		return false
	}
	buf := make([]float32, 1<<15)
	n := 0
	for {
		k, err := r.Read(buf)
		n += k
		if errors.Is(err, io.EOF) || (err == nil && k == 0) {
			break
		}
		if err != nil {
			return false
		}
	}
	return n >= r.Rate*60
}

// heardFile picks the file the quieting test runs on: the first Doppler
// width (as decodeDoppler does), else the pass's only file.
func (s *service) heardFile(files []string) string {
	if len(s.cfg.SSTVChannels) > 0 {
		first := fmt.Sprintf("-%dk.", int(s.cfg.SSTVChannels[0]/1000))
		for _, f := range files {
			if strings.Contains(f, first) {
				return f
			}
		}
	}
	for _, f := range files {
		if channelRe.FindString(f) == "" {
			return f
		}
	}
	if len(files) > 0 {
		return files[0]
	}
	return ""
}

// retain is the migrator's Prune step: measure what hasn't been, then
// delete what is due (or, in a dry run, log it).
func (s *service) retain(ctx context.Context, busy func() string) {
	defer func() {
		s.ret.mu.Lock()
		s.ret.st.LastRun = time.Now()
		s.ret.mu.Unlock()
		s.saveRetention()
	}()
	// The carrier check for passes that never had one (FM satellites,
	// and passes from before it existed).
	s.mu.Lock()
	hist := append([]Recording(nil), s.history...)
	s.mu.Unlock()
	for _, r := range hist {
		if ctx.Err() != nil || busy() != "" {
			return
		}
		if r.HeardChecked || r.Status == "decoding" || r.Kind == KindLRPT || r.AudioRemoved != "" {
			continue
		}
		f := s.heardFile(s.audioFiles(r))
		if f == "" {
			continue
		}
		hs, _, err := quieting(filepath.Join(s.cfg.DataDir, "audio", f), 0.06, 15)
		if err != nil {
			s.log.Warn("retention: carrier check", "file", f, "err", err)
			continue // stays "waiting for the carrier check": kept
		}
		s.updateRecording(r.Key, func(x *Recording) { x.Heard, x.HeardChecked = hs, true })
		s.log.Info("retention: carrier check", "sat", r.Name, "file", f, "windows", len(hs), "deepest_db", deepest(hs).DropDB)
	}
	now := time.Now()
	for _, it := range s.retentionPlan(now, true) {
		if !it.Due {
			continue
		}
		if ctx.Err() != nil || busy() != "" {
			return
		}
		a := retainAction{At: now, Cat: it.Cat, Sat: it.Sat, Files: it.Files, Bytes: it.Bytes, Reason: it.Verdict.Reason, DryRun: s.cfg.Retain.DryRun}
		if a.DryRun {
			if !s.loggedDry(it) {
				s.log.Info("retention (dry run): would delete", "cat", it.Cat, "sat", it.Sat, "files", strings.Join(it.Files, ","), "bytes", it.Bytes, "why", it.Verdict.Reason)
				s.noteRetain(a)
			}
			continue
		}
		var freed int64
		var gone []string
		for i, p := range it.paths {
			sz := fileSize(p)
			if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
				s.log.Warn("retention: delete", "file", p, "err", err)
				continue
			}
			freed += sz
			gone = append(gone, it.Files[i])
		}
		if len(gone) == 0 {
			continue
		}
		a.Files, a.Bytes = gone, freed
		s.noteRetain(a)
		s.log.Info("retention: deleted", "cat", it.Cat, "sat", it.Sat, "files", strings.Join(gone, ","), "freed", freed, "why", it.Verdict.Reason)
		if it.Cat == "pass-audio" && it.Key != "" {
			t := time.Now()
			s.updateRecording(it.Key, func(x *Recording) {
				x.AudioRemoved, x.RemovedAt, x.File = "nothing decoded", &t, ""
				x.RemovedBytes += freed
			})
		}
	}
}

// loggedDry reports whether a dry-run deletion was already logged, so
// the log lists each file once instead of every round.
func (s *service) loggedDry(it retainItem) bool {
	s.ret.mu.Lock()
	defer s.ret.mu.Unlock()
	for _, a := range s.ret.st.Log {
		if a.DryRun && a.Cat == it.Cat && strings.Join(a.Files, ",") == strings.Join(it.Files, ",") {
			return true
		}
	}
	return false
}

// removedAudio finds the recording a pass file belonged to, when its
// audio was removed by the policy.
func (s *service) removedAudio(name string) (Recording, bool) {
	st := stampRe.FindString(name)
	if st == "" {
		return Recording{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.history {
		if r.AudioRemoved != "" && (r.AOS.UTC().Format("20060102T150405Z") == st || r.Started.UTC().Format("20060102T150405Z") == st) {
			return r, true
		}
	}
	return Recording{}, false
}

// retentionView is GET /api/retention.
type retentionView struct {
	Service   string       `json:"service"`
	DryRun    bool         `json:"dry_run"`
	Busy      string       `json:"busy,omitempty"`
	Settings  []envSetting `json:"settings"`
	Rules     []retainRule `json:"rules"`
	Items     []retainItem `json:"items"`
	WouldFree int64        `json:"would_free_bytes"` // due now (what a dry run is holding back)
	Pending   int64        `json:"pending_bytes"`    // in a grace period
	Kept      int64        `json:"kept_bytes"`
	retainState
}

// envSetting is one setting the Storage view shows, changed by env.
type envSetting struct {
	Env     string `json:"env"`
	Value   string `json:"value"`
	Default string `json:"default"`
	What    string `json:"what"`
}

type retainRule struct {
	Cat     string `json:"cat"`
	Label   string `json:"label"`
	Explain string `json:"explain"`
}

func (s *service) retentionStatus() retentionView {
	now := time.Now()
	p := s.cfg.Retain
	v := retentionView{Service: "pass recorder", DryRun: p.DryRun, Busy: s.losslessBusy(), Items: s.retentionPlan(now, false)}
	if v.Items == nil {
		v.Items = []retainItem{}
	}
	for _, it := range v.Items {
		switch {
		case it.Due:
			v.WouldFree += it.Bytes
		case it.Verdict.Keep:
			v.Kept += it.Bytes
		default:
			v.Pending += it.Bytes
		}
	}
	s.ret.mu.Lock()
	v.retainState = s.ret.st
	v.Log = append([]retainAction(nil), s.ret.st.Log...)
	s.ret.mu.Unlock()
	g := fmt.Sprintf("%g h", p.Grace.Hours())
	v.Settings = []envSetting{
		{"RETAIN_GRACE", g, "24 h", "how long a pass that decoded nothing is kept, so a fresh one can still be looked at"},
		{"RETAIN_HEARD_DB", fmt.Sprintf("%.2f dB", p.HeardDB), "0.40 dB", "FM quieting at least this deep counts as signal heard"},
		{"REC_IQ_MAX_MB", fmt.Sprintf("%d MB", p.IQMaxMB), "12000 MB", "most IQ kept for decoded passes; the oldest goes first"},
		{"RETAIN_DRY_RUN", fmt.Sprint(p.DryRun), "false", "true: only list what would be deleted"},
	}
	v.Rules = []retainRule{
		{"pass-audio", "Satellite pass audio", fmt.Sprintf("Kept when the pass decoded or came close: any image, even a partial one; any Meteor sync or frames; or the FM quieting test heard a signal at least %.2f dB deep. Noise alone measured −0.07 to −0.21 dB here; faint real ISS SSTV was −0.45 to −0.63 dB and the pass that decoded −4.16 dB. FM transponders only transmit while someone talks, so the same test finds voices on them. Anything else is deleted %s after the pass. The pass stays in the list with its numbers; only the audio goes.", p.HeardDB, g)},
		{"pass-iq", "Pass IQ recordings", fmt.Sprintf("Kept only for passes that produced an image (up to %d MB, oldest first after that). Other IQ is deleted %s after the pass.", p.IQMaxMB, g)},
		{"sstv-dup", "Second ISS SSTV demodulation", fmt.Sprintf("Each ISS pass used to be demodulated at two widths. The decoder and the carrier check use the %d kHz one, so the wider copy is deleted once the %d kHz file has been read back whole. New passes keep only the one that was used.", int(s.cfg.SSTVChannels[0]/1000), int(s.cfg.SSTVChannels[0]/1000))},
	}
	return v
}
