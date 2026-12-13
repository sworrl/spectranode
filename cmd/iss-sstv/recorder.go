package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/png"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sworrl/spectranode/internal/lossless"
	"github.com/sworrl/spectranode/internal/orbit"
)

// The pass recorder: one dongle, every receivable satellite. The ISS-only
// view (position, track, /api/passes, iss/pass/* topics) is kept as is;
// the schedule across all targets lives beside it.

// Recording is one pass the recorder ran, kept for the console.
type Recording struct {
	Key      string    `json:"key"`
	ID       string    `json:"id"`
	NORAD    int       `json:"norad"`
	Name     string    `json:"name"`
	Kind     string    `json:"kind"`
	FreqHz   int64     `json:"freq_hz"`
	AOS      time.Time `json:"aos"`
	LOS      time.Time `json:"los"`
	MaxEl    float64   `json:"max_el_deg"`
	Started  time.Time `json:"started"`
	Ended    time.Time `json:"ended"`
	Status   string    `json:"status"` // done | failed | decoding
	Error    string    `json:"error,omitempty"`
	File     string    `json:"file,omitempty"` // audio/<file> while kept
	Bytes    int64     `json:"bytes"`
	Products int       `json:"products"`
	Decoder  string    `json:"decoder,omitempty"` // what the decode step reported
	Heard    []Heard   `json:"heard,omitempty"`   // FM quieting windows: carrier present, decodable or not
	Audio    []string  `json:"audio,omitempty"`   // demodulated audio still on disk, under /audio/

	HeardChecked bool       `json:"heard_checked,omitempty"` // the quieting test has run on this pass
	LRPTFrames   int        `json:"lrpt_frames,omitempty"`   // CADU frames SatDump got (best channel)
	LRPTSync     bool       `json:"lrpt_sync,omitempty"`     // SatDump's deframer synced at some point
	AudioRemoved string     `json:"audio_removed,omitempty"` // why retention deleted the audio (retention.go)
	RemovedAt    *time.Time `json:"removed_at,omitempty"`
	RemovedBytes int64      `json:"removed_bytes,omitempty"`
	Retention    *verdict   `json:"retention,omitempty"` // what the policy says now (not stored)
}

const maxHistory = 300

// tleLoop loads every target's elements by catalogue number (one small
// Celestrak request each, cached for offline use). The ISS also has the
// configured ISS_TLE_URL as a fallback source.
func (s *service) tleLoop(ctx context.Context) {
	norads := []int{25544}
	seen := map[int]bool{25544: true}
	for _, armed := range []bool{true, false} {
		for _, t := range targets(s.cfg, armed) {
			if !seen[t.NORAD] {
				seen[t.NORAD] = true
				norads = append(norads, t.NORAD)
			}
		}
	}
	for {
		tles := map[int]orbit.TLE{}
		stale := false
		for _, n := range norads {
			src := orbit.Source{
				URL:       s.cfg.TLEBase + "?CATNR=" + strconv.Itoa(n) + "&FORMAT=TLE",
				CachePath: filepath.Join(s.cfg.DataDir, "tle", strconv.Itoa(n)+".tle"),
			}
			t, err := src.Load(ctx)
			if n == 25544 && t.Line1 == "" {
				t, err = orbit.Source{URL: s.cfg.TLEURL, CachePath: filepath.Join(s.cfg.DataDir, "iss.tle")}.Load(ctx)
			}
			if t.Line1 == "" {
				s.log.Error("no TLE", "norad", n, "err", err)
				stale = true
				continue
			}
			if err != nil {
				stale = true
				s.log.Warn("TLE refresh failed, using cache", "norad", n, "err", err)
			}
			if age := time.Since(t.Epoch); age > 14*24*time.Hour {
				s.log.Warn("TLE is old; predictions drift", "norad", n, "epoch", t.Epoch, "age", age.Round(time.Hour))
			}
			tles[n] = t
		}
		s.mu.Lock()
		s.tles = tles
		if t, ok := tles[25544]; ok {
			s.tle = &t
		}
		s.mu.Unlock()
		if err := s.rebuild(); err != nil {
			s.log.Error("bad TLE", "err", err)
		} else {
			s.log.Info("TLEs loaded", "sats", len(tles), "stale", stale)
		}
		retry := s.cfg.TLEEvery
		switch {
		case len(tles) == 0:
			retry = 5 * time.Minute
		case stale:
			retry = 30 * time.Minute
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(retry):
		}
	}
}

// rebuild makes predictors from the current TLEs and observer and wakes
// the scheduler so passes are recomputed.
func (s *service) rebuild() error {
	s.mu.Lock()
	tles, obs := s.tles, s.obs
	s.mu.Unlock()
	if len(tles) == 0 || (obs.LatDeg == 0 && obs.LonDeg == 0) {
		return nil // waiting for TLEs or the first GPS fix
	}
	preds := map[int]*orbit.Predictor{}
	var firstErr error
	for n, t := range tles {
		p, err := orbit.NewPredictor(t, obs)
		if err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("%d: %w", n, err)
			}
			continue
		}
		preds[n] = p
	}
	s.mu.Lock()
	s.preds = preds
	s.pred = preds[25544]
	s.mu.Unlock()
	s.wake()
	return firstErr
}

// predict refreshes the ISS pass list (for the ISS view) and the schedule
// across every target, and publishes both.
func (s *service) predict(now time.Time) []Planned {
	s.mu.Lock()
	preds, armed := s.preds, s.enabled
	s.mu.Unlock()

	var iss []orbit.Pass
	if p := preds[25544]; p != nil {
		for _, ps := range p.Passes(now, 48*time.Hour, s.cfg.HorizonEl) {
			if ps.MaxElDeg >= s.cfg.MinMaxEl {
				iss = append(iss, ps)
			}
		}
	}
	// Start 20 min back so a pass already under way is still planned.
	var cands []Planned
	for _, t := range targets(s.cfg, armed) {
		p := preds[t.NORAD]
		if p == nil {
			continue
		}
		for _, ps := range p.Passes(now.Add(-20*time.Minute), 48*time.Hour, s.cfg.HorizonEl) {
			if ps.LOS.Add(s.cfg.PreRoll).After(now) {
				cands = append(cands, Planned{Target: t, Pass: ps})
			}
		}
	}
	sched := plan(cands, s.cfg.PreRoll)

	s.mu.Lock()
	s.passes, s.schedule = iss, sched
	s.mu.Unlock()
	if s.bus != nil {
		next := any(nil)
		if len(iss) > 0 {
			next = iss[0]
		}
		s.bus.PublishJSON(s.bus.Topic("pass", "next"), true, next)
		s.bus.PublishJSON(s.bus.Topic("passes"), true, iss)
		s.bus.PublishJSON(s.bus.Topic("schedule"), true, sched)
		// The SDR pool reads this to clear background work before each pass.
		s.bus.PublishJSON(path.Join(path.Dir(s.bus.Topic()), "recorder", "schedule"), true, sched)
	}
	return sched
}

func (s *service) scheduleLoop(ctx context.Context) {
	for {
		sched := s.predict(time.Now())
		wait := 10 * time.Minute // re-predict periodically even when idle
		var next *Planned
		for i := range sched {
			if sched[i].Status == "scheduled" {
				next = &sched[i]
				break
			}
		}
		if next != nil {
			if d := time.Until(next.AOS.Add(-s.cfg.PreRoll)); d <= 0 {
				wait = 0
			} else if d < wait {
				wait = d
			}
		}
		if wait == 0 {
			s.recordPlanned(ctx, *next)
			continue
		}
		if !s.isEnabled() {
			s.setState(stateDisabled) // SSTV disarmed; other satellites still record
		} else {
			s.setState(stateWaiting)
		}
		select {
		case <-ctx.Done():
			return
		case <-s.tleChanged:
		case <-time.After(wait):
		}
	}
}

func (s *service) recordPlanned(ctx context.Context, p Planned) {
	stopAt := p.LOS.Add(s.cfg.PreRoll)
	if time.Until(stopAt) < time.Minute {
		// Started mid-pass with under a minute left (e.g. after a restart):
		// not enough for anything. Sleep past it.
		sleepUntil(ctx, stopAt)
		return
	}
	if s.rtl().Device == "" {
		s.log.Info("skipping pass: no dongle has the passes task enabled", "sat", p.Name, "aos", p.AOS, "los", p.LOS)
		sleepUntil(ctx, stopAt)
		return
	}
	base := p.ID + "-" + p.AOS.UTC().Format("20060102T150405Z")
	s.log.Info("recording pass", "sat", p.Name, "kind", p.Kind, "freq", p.FreqHz, "aos", p.AOS, "los", p.LOS, "max_el", p.MaxElDeg)

	p.Status = "recording"
	s.mu.Lock()
	s.state, s.current = stateRecording, &p
	if p.NORAD == 25544 {
		pp := p.Pass
		s.recording = &pp
	}
	s.mu.Unlock()
	s.publishState()

	rec := Recording{Key: p.Key(), ID: p.ID, NORAD: p.NORAD, Name: p.Name, Kind: p.Kind, FreqHz: p.FreqHz,
		AOS: p.AOS, LOS: p.LOS, MaxEl: p.MaxElDeg, Started: time.Now()}
	var path string
	var err error
	rctx, cancel := context.WithDeadline(ctx, stopAt)
	s.sdr.Lock() // waits out a survey that overran
	iqStart := time.Now()
	switch {
	case p.Kind == KindLRPT:
		path = filepath.Join(s.cfg.DataDir, "iq", base+".cu8")
		err = s.recordIQ(rctx, path, s.cfg.LRPTCenter, s.cfg.LRPTRate, s.cfg.LRPTGain)
	case p.Kind == KindSSTV && s.cfg.SSTVDoppler:
		path = filepath.Join(s.cfg.DataDir, "iq", base+".cu8")
		gain := s.cfg.Gain
		if gain == "" {
			gain = "40"
		}
		err = s.recordIQ(rctx, path, sstvCentre(p.FreqHz), s.cfg.SSTVIQRate, gain)
	default:
		path = filepath.Join(s.cfg.DataDir, "audio", base+".wav")
		err = s.record(rctx, path, p.FreqHz)
	}
	s.sdr.Unlock()
	cancel()
	rec.Ended = time.Now()
	if fi, serr := os.Stat(path); serr == nil {
		rec.Bytes = fi.Size()
	}

	s.mu.Lock()
	s.state, s.current, s.recording = stateIdle, nil, nil
	s.mu.Unlock()
	s.publishState()

	if err != nil {
		s.log.Error("recording failed", "sat", p.Name, "err", err)
		os.Remove(path)
		rec.Status, rec.Error, rec.Bytes = "failed", err.Error(), 0
		s.addRecording(rec)
		s.recoverDongle(ctx, s.rtl().Device, err.Error())
		sleepUntil(ctx, stopAt) // don't hot-loop on a missing dongle
		return
	}
	switch {
	case p.Kind == KindSSTV && s.cfg.SSTVDoppler:
		rec.Status, rec.Decoder = "decoding", "doppler-tracked IQ"
		s.addRecording(rec)
		// rtl_sdr's first sample lands a moment after exec; 0.3 s is close
		// enough for Doppler, which moves under 200 Hz/s.
		s.pipeline(func() { s.decodeDoppler(ctx, path, iqStart.Add(300*time.Millisecond), p) })
	case p.Kind == KindSSTV:
		rec.Status, rec.File = "decoding", filepath.Base(path)
		s.addRecording(rec)
		s.pipeline(func() { s.decode(path, p) })
	case p.Kind == KindLRPT:
		rec.Status = "decoding"
		s.addRecording(rec)
		s.pipeline(func() { s.decodeLRPT(ctx, path, p) })
	default:
		rec.Status, rec.File = "done", filepath.Base(path)
		s.addRecording(rec)
		s.pruneAudio()
		if s.lossless != nil {
			s.lossless.Kick()
		}
	}
}

func sleepUntil(ctx context.Context, t time.Time) {
	select {
	case <-ctx.Done():
	case <-time.After(time.Until(t)):
	}
}

// recordIQ captures raw 8-bit IQ with rtl_sdr until ctx ends. For Meteor
// the centre sits between both LRPT channels so either can be decoded; for
// SSTV it sits below the downlink, clear of the DC spike. If the dongle is
// wedged and produces 0 bytes, a watchdog kills rtl_sdr within 10s, triggers
// USB recovery on the scanner, and retries while the pass is still active.
func (s *service) recordIQ(ctx context.Context, path string, centre int64, rate int, gain string) error {
	var lastErr error
	for attempt := 1; attempt <= 3 && ctx.Err() == nil; attempt++ {
		rtl := s.rtl()
		args := []string{"-d", rtl.Device, "-f", strconv.FormatInt(centre, 10),
			"-s", strconv.Itoa(rate), "-g", gain, "-p", strconv.Itoa(rtl.PPM), path}
		actx, cancel := context.WithCancel(ctx)
		cmd := exec.CommandContext(actx, "rtl_sdr", args...)
		cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
		cmd.WaitDelay = 5 * time.Second
		stderr, err := cmd.StderrPipe()
		if err != nil {
			cancel()
			return err
		}
		if err := cmd.Start(); err != nil {
			cancel()
			return fmt.Errorf("start rtl_sdr: %w", err)
		}
		tail := tailLines(stderr, s, "rtl_sdr")
		done := make(chan struct{})
		var stalled bool
		go func() {
			var lastSize int64
			lastGrow := time.Now()
			t := time.NewTicker(3 * time.Second)
			defer t.Stop()
			for {
				select {
				case <-done:
					return
				case <-actx.Done():
					return
				case <-t.C:
					var sz int64
					if fi, err := os.Stat(path); err == nil {
						sz = fi.Size()
					}
					if sz > lastSize {
						lastSize = sz
						lastGrow = time.Now()
						continue
					}
					if time.Since(lastGrow) >= 10*time.Second && ctx.Err() == nil {
						stalled = true
						s.log.Warn("rtl_sdr stream stalled (no IQ bytes flowing); aborting attempt to recover dongle", "device", rtl.Device, "attempt", attempt, "bytes", sz)
						cancel()
						return
					}
				}
			}
		}()
		waitErr := cmd.Wait()
		close(done)
		cancel()
		fi, err := os.Stat(path)
		if err == nil && fi.Size() >= int64(rate)*2*10 {
			return nil
		}
		lastErr = fmt.Errorf("rtl_sdr produced too little IQ (dongle missing or busy?): %v %s", waitErr, strings.Join(*tail, " | "))
		if (stalled || ctx.Err() == nil) && attempt < 3 {
			os.Remove(path)
			s.recoverDongle(ctx, rtl.Device, lastErr.Error())
			select {
			case <-ctx.Done():
			case <-time.After(2 * time.Second):
			}
			continue
		}
		break
	}
	return lastErr
}

// tailLines logs a child's stderr at debug level and keeps its complaints.
func tailLines(r io.Reader, s *service, name string) *[]string {
	var tail []string
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		s.log.Debug(name, "msg", sc.Text())
		if l := strings.ToLower(sc.Text()); strings.Contains(l, "fail") || strings.Contains(l, "error") || strings.Contains(l, "no supported") {
			if tail = append(tail, sc.Text()); len(tail) > 3 {
				tail = tail[1:]
			}
		}
	}
	return &tail
}

// lrptChannels are the frequencies to try, configured one first. Meteor
// operators move each satellite between 137.100 and 137.900 MHz.
func (s *service) lrptChannels(first int64) []int64 {
	out := []int64{first}
	for _, f := range []int64{137_900_000, 137_100_000} {
		if f != first && absI(f-s.cfg.LRPTCenter) < int64(s.cfg.LRPTRate)/2-50_000 {
			out = append(out, f)
		}
	}
	return out
}

func absI(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

// decodeLRPT runs SatDump's meteor_m2-x_lrpt pipeline on the IQ, trying
// each LRPT channel, and archives every PNG it produces.
func (s *service) decodeLRPT(ctx context.Context, iq string, p Planned) {
	s.decodeSem <- struct{}{}
	defer func() { <-s.decodeSem }()
	base := strings.TrimSuffix(filepath.Base(iq), ".cu8")
	var report []string
	n, frames, synced := 0, 0, false
	for _, f := range s.lrptChannels(p.FreqHz) {
		out := filepath.Join(s.cfg.DataDir, "satdump", fmt.Sprintf("%s-%.1f", base, float64(f)/1e6))
		os.RemoveAll(out)
		start := time.Now()
		msg, err := s.runSatDump(ctx, iq, out, f)
		pngs := findPNGs(out)
		if fr, syn := lrptLock(out); fr > frames || syn {
			frames, synced = max(frames, fr), synced || syn
		}
		s.log.Info("SatDump finished", "sat", p.Name, "channel_mhz", float64(f)/1e6, "pngs", len(pngs), "took", time.Since(start).Round(time.Second), "err", err)
		if err != nil {
			report = append(report, fmt.Sprintf("%.1f MHz: %v %s", float64(f)/1e6, err, msg))
		} else {
			report = append(report, fmt.Sprintf("%.1f MHz: %d images %s", float64(f)/1e6, len(pngs), msg))
		}
		if len(pngs) > 0 {
			for _, src := range pngs {
				if s.archiveLRPT(src, base, f, p) {
					n++
				}
			}
			if !s.cfg.KeepIQ {
				os.RemoveAll(out)
			}
			break
		}
		os.RemoveAll(out)
	}
	s.updateRecording(p.Key(), func(r *Recording) {
		r.Status, r.Products, r.Decoder = "done", n, strings.Join(report, "; ")
		r.LRPTFrames, r.LRPTSync = frames, synced
	})
	// The IQ stays for retention to decide (retention.go): kept for a
	// pass that produced images, deleted a day after one that didn't.
}

// deframerSync matches SatDump's progress lines once the LRPT deframer
// has locked ("Deframer : SYNCED"; "NOSYNC" does not match).
var deframerSync = regexp.MustCompile(`(?i)deframer\W*:\W*synced`)

// lrptLock reads what SatDump left in out: CADU frames written (1024
// bytes each) and whether its deframer ever synced.
func lrptLock(out string) (frames int, synced bool) {
	ms, _ := filepath.Glob(filepath.Join(out, "*.cadu"))
	for _, m := range ms {
		if fi, err := os.Stat(m); err == nil {
			frames += int(fi.Size() / 1024)
		}
	}
	if b, err := os.ReadFile(filepath.Join(out, "satdump.log")); err == nil {
		synced = deframerSync.Match(b)
	}
	return frames, synced
}

// runSatDump runs the upstream SatDump CLI (Debian package) on one channel.
// The IQ is centred on LRPTCenter, so the channel is shifted to 0 Hz.
func (s *service) runSatDump(ctx context.Context, iq, out string, chanHz int64) (string, error) {
	if err := os.MkdirAll(out, 0o755); err != nil {
		return "", err
	}
	dctx, cancel := context.WithTimeout(ctx, 45*time.Minute)
	defer cancel()
	args := []string{"meteor_m2-x_lrpt", "baseband", iq, out,
		"--samplerate", strconv.Itoa(s.cfg.LRPTRate),
		"--baseband_format", "cu8",
		"--freq_shift", strconv.FormatInt(s.cfg.LRPTCenter-chanHz, 10),
		"--dc_block",
	}
	cmd := exec.CommandContext(dctx, "satdump", args...)
	cmd.Dir = out
	b, err := cmd.CombinedOutput()
	os.WriteFile(filepath.Join(out, "satdump.log"), b, 0o644)
	return satdumpSummary(string(b)), err
}

// satdumpSummary pulls the lines worth showing from SatDump's log.
func satdumpSummary(log string) string {
	var keep []string
	for _, l := range strings.Split(log, "\n") {
		ll := strings.ToLower(l)
		if strings.Contains(ll, "error") || strings.Contains(ll, "frames") || strings.Contains(ll, "lock") {
			if keep = append(keep, strings.TrimSpace(l)); len(keep) > 4 {
				keep = keep[1:]
			}
		}
	}
	return strings.Join(keep, " / ")
}

func findPNGs(dir string) []string {
	var out []string
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.EqualFold(filepath.Ext(p), ".png") {
			out = append(out, p)
		}
		return nil
	})
	sort.Strings(out)
	return out
}

// archiveLRPT copies one SatDump product into the image archive with a sidecar.
func (s *service) archiveLRPT(src, base string, chanHz int64, p Planned) bool {
	f, err := os.Open(src)
	if err != nil {
		return false
	}
	cfg, _, err := image.DecodeConfig(f)
	f.Close()
	if err != nil || cfg.Width < 64 || cfg.Height < 64 {
		return false // empty or placeholder product
	}
	product := strings.TrimSuffix(filepath.Base(src), filepath.Ext(src))
	file := base + "-" + safeName(product) + ".png"
	dst := filepath.Join(s.cfg.DataDir, "images", file)
	if err := copyFile(src, dst); err != nil {
		s.log.Error("archive LRPT product", "src", src, "err", err)
		return false
	}
	meta := ImageMeta{
		File: file, URL: s.cfg.BaseURL + "/images/" + file,
		Sat: p.Name, NORAD: p.NORAD, Product: "lrpt", FreqHz: chanHz,
		Mode: product, Width: cfg.Width, Height: cfg.Height, Quality: 1,
		Received: p.TCA.UTC(), PassAOS: p.AOS, PassMaxEl: p.MaxElDeg,
	}
	j, _ := json.MarshalIndent(meta, "", "  ")
	if err := os.WriteFile(strings.TrimSuffix(dst, ".png")+".json", j, 0o644); err != nil {
		return false
	}
	if s.bus != nil {
		s.bus.PublishJSON(s.bus.Topic("product"), false, meta)
	}
	return true
}

func safeName(s string) string {
	b := []byte(strings.ToLower(s))
	for i, c := range b {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			b[i] = '-'
		}
	}
	return string(b)
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := filepath.Join(filepath.Dir(dst), "."+filepath.Base(dst))
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}

// noteProducts records the SSTV decode result against its recording.
func (s *service) noteProducts(p Planned, n int) {
	s.updateRecording(p.Key(), func(r *Recording) {
		r.Status, r.Products = "done", n
		r.Decoder = fmt.Sprintf("%d SSTV images", n)
		if !s.cfg.KeepAudio {
			r.File = ""
		}
	})
}

func (s *service) addRecording(r Recording) {
	s.mu.Lock()
	s.history = append(s.history, r)
	if len(s.history) > maxHistory {
		s.history = s.history[len(s.history)-maxHistory:]
	}
	s.mu.Unlock()
	s.saveHistory()
	if s.bus != nil {
		s.bus.PublishJSON(s.bus.Topic("recording"), false, r)
	}
}

func (s *service) updateRecording(key string, fn func(*Recording)) {
	s.mu.Lock()
	var r *Recording
	for i := len(s.history) - 1; i >= 0; i-- {
		if s.history[i].Key == key {
			fn(&s.history[i])
			r = &s.history[i]
			break
		}
	}
	var cp Recording
	if r != nil {
		cp = *r
	}
	s.mu.Unlock()
	if r == nil {
		return
	}
	s.saveHistory()
	if s.bus != nil {
		s.bus.PublishJSON(s.bus.Topic("recording"), false, cp)
	}
}

func (s *service) recordings() []Recording {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Recording, len(s.history))
	for i, r := range s.history {
		r.Audio = s.audioFiles(r)
		if len(r.Audio) > 0 {
			v := passVerdict(r, s.cfg.Retain)
			r.Retention = &v
		}
		if r.File != "" { // may have been compressed since (lossless.go)
			if p, ok := lossless.FindAudio(filepath.Join(s.cfg.DataDir, "audio"), r.File); ok {
				r.File = filepath.Base(p)
			}
		}
		out[len(s.history)-1-i] = r
	}
	return out
}

// audioFiles lists the audio (WAV, FLAC or .wav.zst) a recording left (several channel widths for a
// Doppler-tracked pass), matched on the UTC time stamp in their names.
func (s *service) audioFiles(r Recording) []string {
	dir := filepath.Join(s.cfg.DataDir, "audio")
	seen := map[string]bool{}
	var out []string
	for _, t := range []time.Time{r.Started, r.AOS} {
		if t.IsZero() {
			continue
		}
		ms, _ := filepath.Glob(filepath.Join(dir, "*-"+t.UTC().Format("20060102T150405Z")+"*"))
		for _, m := range ms {
			if b := filepath.Base(m); !seen[b] && lossless.IsAudio(b) && !lossless.IsTemp(b) {
				seen[b] = true
				out = append(out, b)
			}
		}
	}
	sort.Strings(out)
	return out
}

func (s *service) historyPath() string { return filepath.Join(s.cfg.DataDir, "recordings.json") }

func (s *service) saveHistory() {
	s.mu.Lock()
	b, err := json.Marshal(s.history)
	s.mu.Unlock()
	if err != nil {
		return
	}
	tmp := s.historyPath() + ".tmp"
	if os.WriteFile(tmp, b, 0o644) == nil {
		os.Rename(tmp, s.historyPath())
	}
}

func (s *service) loadHistory() {
	b, err := os.ReadFile(s.historyPath())
	if err != nil {
		return
	}
	var h []Recording
	if json.Unmarshal(b, &h) == nil {
		for i := range h {
			if h[i].Status == "decoding" { // interrupted by a restart
				h[i].Status, h[i].Error = "failed", "decode interrupted by restart"
			}
		}
		s.history = h
	}
}

// pruneAudio deletes the oldest audio until the folder fits
// REC_AUDIO_MAX_MB, never that of a pass the retention policy keeps.
func (s *service) pruneAudio() {
	s.mu.Lock()
	hist := append([]Recording(nil), s.history...)
	s.mu.Unlock()
	keep := map[string]bool{}
	for _, r := range hist {
		if passVerdict(r, s.cfg.Retain).Keep {
			for _, f := range s.audioFiles(r) {
				keep[f] = true
			}
		}
	}
	prune(filepath.Join(s.cfg.DataDir, "audio"), []string{".wav", ".flac", ".wav.zst"}, s.cfg.MaxAudioMB<<20, 0, s, keep)
}

// prune removes the oldest files ending in one of exts from dir until their
// total size is at most maxBytes (0: no size limit) and at most keep remain
// (0: any). Compressed copies count at their compressed size. Files named
// in protect are counted but never removed.
func prune(dir string, exts []string, maxBytes int64, keep int, s *service, protect map[string]bool) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	type f struct {
		path string
		size int64
		mod  time.Time
	}
	var fs []f
	var total int64
	for _, e := range ents {
		if e.IsDir() || lossless.IsTemp(e.Name()) || !hasSuffix(e.Name(), exts) {
			continue
		}
		if fi, err := e.Info(); err == nil {
			fs = append(fs, f{filepath.Join(dir, e.Name()), fi.Size(), fi.ModTime()})
			total += fi.Size()
		}
	}
	sort.Slice(fs, func(i, j int) bool { return fs[i].mod.Before(fs[j].mod) })
	for len(fs) > 0 && ((maxBytes > 0 && total > maxBytes) || (keep > 0 && len(fs) > keep)) {
		if protect[filepath.Base(fs[0].path)] {
			fs = fs[1:]
			continue
		}
		if err := os.Remove(fs[0].path); err != nil && !errors.Is(err, os.ErrNotExist) {
			s.log.Warn("prune", "file", fs[0].path, "err", err)
		}
		total -= fs[0].size
		fs = fs[1:]
	}
}

func hasSuffix(name string, exts []string) bool {
	for _, e := range exts {
		if strings.HasSuffix(name, e) {
			return true
		}
	}
	return false
}
