package main

// Voice lock: the per-channel state machine of the channelized watch.
//
//	idle ──noise squelch opens──▶ candidate ──voice or a sub-audible tone
//	  ▲                              │        within VOICE_LOCK_MS──▶ locked
//	  │                              │ quieting gone                    │
//	  │◀──────── dropped (a burst) ──┘                                  │ carrier gone 300 ms
//	  │                              │ no voice by VOICE_LOCK_MS       ▼ (tail trimmed)
//	  │                              ▼                                hang ──reopens──▶ candidate
//	  │                            data ──closes──▶ digital classifier    │  (same conversation)
//	  └──────────────────── VOICE_HANG with nothing ──────────────────────┘
//
// The noise squelch (internal/dsp vad.go) opens on a quieted
// discriminator, which a wideband glitch or impulse can't fake. A
// candidate is only recorded as voice once the audio is voiced (pitch
// harmonicity, low spectral flatness) or carries a CTCSS tone. Openings
// that never sound like voice go to the digital classifier; the ones that
// aren't digital either (dead carriers, birdies, tones) are counted and,
// when they keep coming, the channel is locked out for a while
// (autolocks). Clips end at the last quieted block, so the unkey noise
// burst isn't kept, and a CTCSS reverse burst ends a turn at once.

import (
	"encoding/json"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sworrl/spectranode/internal/dsp"
)

type chState int

const (
	stIdle chState = iota
	stCand
	stLocked
	stData
	stHang
)

func (s chState) String() string {
	return [...]string{"idle", "candidate", "locked", "data", "hang"}[s]
}

const (
	voiceOpenQ  = 5.0 // dB of quieting to open (≈ CNR 4–5 dB); noise reads ≤ 1.2 dB
	voiceCloseQ = 2.5 // and to stay open
	voiceEndBlk = 15  // 300 ms below closeQ ends a turn
	voicePend   = 20  // blocks (400 ms) held back so the tail can be trimmed
	voiceRing   = 15  // 300 ms of voiced/unvoiced decisions
)

// vadSummary rides on a hit: why it was kept and where it was cut.
type vadSummary struct {
	Verdict    string  `json:"verdict"` // voice tone data
	VoicedPct  float64 `json:"voiced_pct"`
	Flatness   float64 `json:"flatness"`
	Syllabic   float64 `json:"syllabic"`
	QuietingDB float64 `json:"quieting_db"`
	ToneHz     float64 `json:"tone_hz,omitempty"`
	DCS        string  `json:"dcs,omitempty"` // e.g. D023N
	LockMs     float64 `json:"lock_ms"`       // candidate → locked
	TrimmedMs  float64 `json:"trimmed_ms"`    // squelch tail cut off the end
	EndBy      string  `json:"end_by"`
}

type pendBlock struct {
	af []float32
	q  float64
}

// lockFSM is the voice-lock part of a watched channel.
type lockFSM struct {
	ns       *dsp.NoiseSquelch
	prevQ, q float64
	st       chState
	candAt   time.Time
	hangAt   time.Time
	lowFor   int
	vf       *dsp.VoiceFeatures
	ring     []bool
	frames   int
	voiced   int
	flat     []float64
	env      []float64
	qs       []float64
	sub      *dsp.RealDecimator
	subBuf   []float32
	tone     float64 // confirmed CTCSS tone
	toneCand float64
	toneVote int
	dcs      string // confirmed DCS code, e.g. "D023N"
	tt       *dsp.ToneTracker
	toneOK   int // consecutive blocks the tone has been up at a steady level
	jumps    []float64
	pend     []pendBlock
	revAt    int // pend index where a CTCSS reverse burst began (-1 none)
	lockMs   float64
	conv     string
	convAt   time.Time
}

func (f *lockFSM) reset() {
	f.vf = dsp.NewVoiceFeatures(audioRate)
	f.ring, f.frames, f.voiced = f.ring[:0], 0, 0
	f.flat, f.env, f.qs = nil, nil, nil
	f.sub = dsp.NewRealDecimator(32, 300, watchOut, 257)
	f.subBuf, f.tone, f.tt, f.jumps, f.toneOK = nil, 0, nil, nil, 0
	f.toneCand, f.toneVote, f.dcs = 0, 0, ""
	f.pend, f.lockMs, f.lowFor, f.revAt = nil, 0, 0, -1
}

// feed adds one block's audio features while not idle.
func (f *lockFSM) feed(af, pcm []float32) (reversed bool) {
	fr := f.vf.Frame(af)
	// audio is the 300–3600 Hz speech band, so a CTCSS tone alone has
	// next to no energy here (−40 dB); speech at ±1.5 kHz is ~0.05
	v := fr.Harmonic >= 0.5 && fr.Flatness <= 0.3 && fr.Energy > 1e-4
	f.ring = append(f.ring, v)
	if len(f.ring) > voiceRing {
		f.ring = f.ring[1:]
	}
	f.frames++
	if v {
		f.voiced++
	}
	f.flat = append(f.flat, fr.Flatness)
	f.env = append(f.env, fr.Energy)
	f.qs = append(f.qs, f.q)
	sub := f.sub.Process(pcm, nil)
	f.subBuf = append(f.subBuf, sub...)
	if len(f.subBuf) > 2000 {
		f.subBuf = f.subBuf[len(f.subBuf)-2000:]
	}
	// CTCSS: the same standard tone in five checks 100 ms apart, each over
	// the last second (a strong signal overloading the dongle gave every
	// channel a different "tone"; a real one doesn't move)
	if f.tone == 0 && f.dcs == "" && len(f.subBuf) >= 1000 && f.frames%5 == 0 {
		hz, _ := dsp.SubTone(f.subBuf[len(f.subBuf)-1000:], 1000)
		switch {
		case hz > 0 && hz == f.toneCand:
			f.toneVote++
		case hz > 0:
			f.toneCand, f.toneVote = hz, 1
		default:
			f.toneVote = 0
		}
		if f.toneVote >= 5 {
			f.tone = hz
			f.tt = dsp.NewToneTracker(hz, 1000)
		}
	}
	// DCS: a standard code repeating in the last 2 s
	if f.tone == 0 && f.dcs == "" && len(f.subBuf) >= 2000 && f.frames%10 == 0 {
		if r, ok := dsp.DCS(f.subBuf, 1000); ok && r.Hits >= 4 {
			f.dcs = r.String()
		}
	}
	if f.tt != nil {
		j, amp := f.tt.Block(sub)
		f.jumps = append(f.jumps, j)
		if len(f.jumps) > 5 {
			f.jumps = f.jumps[1:]
		}
		// A reversal counts only on a tone that has been up for 300 ms
		// (15 blocks) and is still up (not fading out), and only while
		// no voice is coming through (an unkey comes after the talking).
		if amp > 0.01 {
			f.toneOK++
		} else {
			f.toneOK = 0
		}
		reversed = f.toneOK > 15 && !v && f.tt.Reversed(f.jumps)
	}
	if v && f.revAt >= 0 {
		f.revAt = -1 // still talking: whatever that was, it wasn't the unkey
	}
	return reversed
}

func (f *lockFSM) voicedRecent() int {
	n := 0
	for _, v := range f.ring {
		if v {
			n++
		}
	}
	return n
}

func (f *lockFSM) summary(verdict, endBy string, trimmed int) *vadSummary {
	med := func(x []float64) float64 {
		if len(x) == 0 {
			return 0
		}
		return math.Round(dsp.Median(x)*100) / 100
	}
	vs := &vadSummary{Verdict: verdict, Flatness: med(f.flat), QuietingDB: math.Round(dsp.Median(f.qs)*10) / 10, ToneHz: f.tone, DCS: f.dcs,
		LockMs: math.Round(f.lockMs), TrimmedMs: float64(trimmed * 20), EndBy: endBy, Syllabic: math.Round(dsp.SyllabicShare(f.env, 50)*100) / 100}
	if f.frames > 0 {
		vs.VoicedPct = math.Round(1000*float64(f.voiced)/float64(f.frames)) / 10
	}
	return vs
}

// trimTail drops the trailing blocks whose quieting is below the open
// level (the noise burst at unkey), and everything from a CTCSS reverse
// burst seen in the held-back audio (the radio's "I'm unkeying" signal,
// the carrier still up), and returns how many blocks it dropped.
func (f *lockFSM) trimTail() int {
	n := 0
	for len(f.pend) > 0 && f.pend[len(f.pend)-1].q < voiceOpenQ {
		f.pend = f.pend[:len(f.pend)-1]
		n++
	}
	if f.revAt >= 0 && f.revAt < len(f.pend) {
		n += len(f.pend) - f.revAt
		f.pend = f.pend[:f.revAt]
	}
	return n
}

// ---------------------------------------------------------------- counters

type watchCounters struct {
	Candidates, Bursts, VoiceLocks, ToneLocks, DataOpens, DataDigital, DataCarrier, Wideband, ReverseBursts, Autolocks atomic.Int64
	Ghosts, Overloads, GainSteps                                                                                       atomic.Int64
	since                                                                                                              time.Time
}

var watchCount = struct {
	mu sync.Mutex
	m  map[string]*watchCounters
}{m: map[string]*watchCounters{}}

func counters(dev string) *watchCounters {
	watchCount.mu.Lock()
	defer watchCount.mu.Unlock()
	c := watchCount.m[dev]
	if c == nil {
		c = &watchCounters{since: time.Now()}
		watchCount.m[dev] = c
	}
	return c
}

func (c *watchCounters) json() map[string]any {
	h := time.Since(c.since).Hours()
	per := func(v int64) float64 { return math.Round(float64(v)/math.Max(h, 1e-3)*10) / 10 }
	return map[string]any{"since": c.since, "hours": math.Round(h*100) / 100,
		"candidates": c.Candidates.Load(), "bursts_rejected": c.Bursts.Load(), "voice_locks": c.VoiceLocks.Load(), "tone_locks": c.ToneLocks.Load(),
		"data_opens": c.DataOpens.Load(), "data_digital": c.DataDigital.Load(), "data_carrier_rejected": c.DataCarrier.Load(),
		"wideband_events": c.Wideband.Load(), "reverse_bursts": c.ReverseBursts.Load(), "autolocks": c.Autolocks.Load(),
		"ghosts_dropped": c.Ghosts.Load(), "overload_events": c.Overloads.Load(), "gain_steps": c.GainSteps.Load(),
		"per_hour": map[string]float64{"candidates": per(c.Candidates.Load()), "recorded": per(c.VoiceLocks.Load() + c.ToneLocks.Load() + c.DataDigital.Load()),
			"rejected": per(c.Bursts.Load() + c.DataCarrier.Load() + c.Ghosts.Load())}}
}

// ---------------------------------------------------------------- autolocks

// autoLock is a temporary lockout of a channel that keeps opening without
// ever carrying voice or data (a birdie, a dead carrier, an impulsive
// interferer).
type autoLock struct {
	FreqHz int64     `json:"freq_hz"`
	Name   string    `json:"name,omitempty"`
	Until  time.Time `json:"until"`
	Reason string    `json:"reason"`
	Count  int       `json:"count"` // times locked; each doubles the lockout
}

type autoLockStore struct {
	mu    sync.Mutex
	path  string
	locks map[int64]*autoLock
	ev    map[int64][]time.Time
	hold  map[int64]time.Duration // non-voice carrier time in the current 10 min
	holdT map[int64]time.Time
}

var autolocks = &autoLockStore{locks: map[int64]*autoLock{}, ev: map[int64][]time.Time{}, hold: map[int64]time.Duration{}, holdT: map[int64]time.Time{}}

func (a *autoLockStore) load(dir string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.path != "" {
		return
	}
	a.path = filepath.Join(dir, "scanner", "autolocks.json")
	if b, err := os.ReadFile(a.path); err == nil {
		var ls []*autoLock
		if json.Unmarshal(b, &ls) == nil {
			for _, l := range ls {
				a.locks[l.FreqHz] = l
			}
		}
	}
}

func (a *autoLockStore) saveLocked() {
	if a.path == "" {
		return
	}
	ls := make([]*autoLock, 0, len(a.locks))
	for _, l := range a.locks {
		ls = append(ls, l)
	}
	b, _ := json.MarshalIndent(ls, "", " ")
	os.WriteFile(a.path, b, 0o644)
}

func (a *autoLockStore) locked(f int64) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	l := a.locks[f]
	return l != nil && time.Now().Before(l.Until)
}

// nonVoice records an opening that was neither voice nor data. Ten in 30
// minutes, or a minute of non-impulsive carrier in 10 minutes, locks the
// channel out for 15 minutes (up to an hour; 10 minutes for ham repeaters).
func (a *autoLockStore) nonVoice(c channel, dur time.Duration, impulsive bool) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	f := c.FreqHz
	var keep []time.Time
	for _, t := range a.ev[f] {
		if now.Sub(t) < 30*time.Minute {
			keep = append(keep, t)
		}
	}
	keep = append(keep, now)
	a.ev[f] = keep
	if now.Sub(a.holdT[f]) > 10*time.Minute {
		a.hold[f], a.holdT[f] = 0, now
	}
	if !impulsive {
		a.hold[f] += dur
	}
	reason := ""
	switch {
	case a.hold[f] >= time.Minute:
		reason = "a carrier with no voice for a minute in 10 minutes"
	case len(keep) >= 10:
		reason = strconv.Itoa(len(keep)) + " openings in 30 minutes without voice or data"
	}
	if reason == "" {
		return false
	}
	if impulsive {
		reason += " (impulsive: spectral kurtosis high)"
	}
	l := a.locks[f]
	if l == nil {
		l = &autoLock{FreqHz: f, Name: c.Name}
		a.locks[f] = l
	}
	l.Count++
	d := 15 * time.Minute * time.Duration(1<<min(l.Count-1, 2))
	if c.Category == "ham_repeater" {
		d = min(d, 10*time.Minute)
	}
	l.Until, l.Reason = now.Add(d), reason
	a.ev[f], a.hold[f] = nil, 0
	a.saveLocked()
	return true
}

func (a *autoLockStore) list() []*autoLock {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := []*autoLock{}
	for _, l := range a.locks {
		if time.Now().Before(l.Until) {
			cp := *l
			out = append(out, &cp)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].FreqHz < out[j].FreqHz })
	return out
}

func (a *autoLockStore) clear(f int64) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	l := a.locks[f]
	if l == nil {
		return false
	}
	l.Until = time.Now()
	l.Count = 0
	a.ev[f], a.hold[f] = nil, 0
	a.saveLocked()
	return true
}

func (s *service) registerAutolock(mux *http.ServeMux) {
	autolocks.load(s.cfg.DataDir)
	mux.HandleFunc("GET /api/scanner/autolock", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, autolocks.list()) })
	mux.HandleFunc("DELETE /api/scanner/autolock/{freq}", func(w http.ResponseWriter, r *http.Request) {
		f, err := strconv.ParseInt(r.PathValue("freq"), 10, 64)
		if err != nil || !autolocks.clear(f) {
			http.NotFound(w, r)
			return
		}
		writeJSON(w, autolocks.list())
	})
}

// ---------------------------------------------------------------- scheduling

// winStat is one window's activity and visits.
type winStat struct {
	Center    int64   `json:"center_hz"`
	Score     float64 `json:"activity"` // locked transmissions, decaying (half-life 15 min)
	scoreAt   time.Time
	LastVisit time.Time `json:"last_visit"`
	Visits    int       `json:"visits"`
	gapSum    time.Duration
	GapMax    time.Duration `json:"-"`
	Watched   time.Duration `json:"-"`
}

func (w *winStat) score(now time.Time) float64 {
	if !w.scoreAt.IsZero() {
		w.Score *= math.Pow(0.5, now.Sub(w.scoreAt).Minutes()/15)
	}
	w.scoreAt = now
	return w.Score
}

// voiceSchedule: the primary (FRS/GMRS 462) window gets every other visit;
// the rest go to whichever other window is most overdue, where a window's
// target revisit time shrinks with its recent activity (VOICE_MAX_REVISIT
// for a quiet window, down to 10 s for a busy one) and its stay grows
// with it (VOICE_DWELL up to 4×).
type voiceSchedule struct {
	mu      sync.Mutex
	n       int
	primary int
	other   []int
	st      []*winStat
	t0      time.Time
	cur     int
	curAt   time.Time
}

func newVoiceSchedule(wins []window, chans []channel) *voiceSchedule {
	vs := &voiceSchedule{t0: time.Now(), cur: -1}
	best, bestN := -1, 0
	for i, w := range wins {
		n := 0
		for _, k := range w.Chans {
			if chans[k].Category == "frs" || chans[k].Category == "gmrs" {
				n++
			}
		}
		if n > bestN {
			best, bestN = i, n
		}
		vs.st = append(vs.st, &winStat{Center: w.Center})
	}
	if best < 0 {
		best = 0
	}
	vs.primary = best
	for i := range wins {
		if i != best {
			vs.other = append(vs.other, i)
		}
	}
	return vs
}

// next returns the window to visit and its dwell, and books the visit.
// If another voice radio is already watching a window, that window is
// de-prioritised so two radios sweep different bands in parallel.
func (vs *voiceSchedule) next() (int, time.Duration) {
	otherCenters := map[int64]bool{}
	voiceScheds.mu.Lock()
	for _, o := range voiceScheds.m {
		if o != vs && o != nil {
			o.mu.Lock()
			if o.cur >= 0 && o.cur < len(o.st) {
				otherCenters[o.st[o.cur].Center] = true
			}
			o.mu.Unlock()
		}
	}
	voiceScheds.mu.Unlock()

	vs.mu.Lock()
	defer vs.mu.Unlock()
	now := time.Now()
	if vs.cur >= 0 {
		vs.st[vs.cur].Watched += now.Sub(vs.curAt)
	}
	vs.n++
	pd, od := envDur("VOICE_PRIMARY_DWELL", 3*time.Second), envDur("VOICE_DWELL", 1500*time.Millisecond)
	maxRev := envDur("VOICE_MAX_REVISIT", 25*time.Second)
	stride := max(2, min(3, len(vs.other)))
	pick, dwell := vs.primary, pd
	if len(vs.other) > 0 && (vs.n%stride != 1 || otherCenters[vs.st[vs.primary].Center]) {
		best, bu := -1, -1.0
		for _, i := range vs.other {
			w := vs.st[i]
			target := math.Max(6, maxRev.Seconds()/(1+w.score(now)))
			since := now.Sub(w.LastVisit).Seconds()
			if w.LastVisit.IsZero() {
				since = 1e6
			}
			u := since / target
			if otherCenters[w.Center] {
				u *= 0.01 // another radio is watching this window right now
			}
			if u > bu {
				best, bu = i, u
			}
		}
		if best >= 0 {
			pick = best
			dwell = time.Duration(float64(od) * (1 + math.Min(3, vs.st[best].score(now))))
		}
	}
	w := vs.st[pick]
	if !w.LastVisit.IsZero() {
		g := now.Sub(w.LastVisit)
		w.gapSum += g
		w.GapMax = max(w.GapMax, g)
	}
	w.LastVisit, w.Visits = now, w.Visits+1
	vs.cur, vs.curAt = pick, now
	return pick, dwell
}

// leave books the end of a visit (the watch may stay past its dwell
// while a channel is open).
func (vs *voiceSchedule) leave(i int, recorded int) {
	vs.mu.Lock()
	defer vs.mu.Unlock()
	if i == vs.cur {
		vs.st[i].Watched += time.Since(vs.curAt)
		vs.cur = -1
	}
	if recorded > 0 {
		w := vs.st[i]
		w.score(time.Now())
		w.Score += float64(recorded)
	}
}

func (vs *voiceSchedule) report(wins []window, chans []channel) []map[string]any {
	vs.mu.Lock()
	defer vs.mu.Unlock()
	el := time.Since(vs.t0)
	var out []map[string]any
	for i, w := range vs.st {
		watched := w.Watched
		if i == vs.cur {
			watched += time.Since(vs.curAt)
		}
		r := map[string]any{"center_hz": w.Center, "primary": i == vs.primary, "activity": math.Round(w.score(time.Now())*100) / 100,
			"visits": w.Visits, "listening_pct": math.Round(1000*watched.Seconds()/math.Max(1, el.Seconds())) / 10}
		if w.Visits > 1 {
			r["revisit_avg_s"] = math.Round(w.gapSum.Seconds()/float64(w.Visits-1)*10) / 10
			r["revisit_max_s"] = math.Round(w.GapMax.Seconds()*10) / 10
		}
		if i < len(wins) {
			var fs []int64
			for _, k := range wins[i].Chans {
				fs = append(fs, chans[k].FreqHz)
			}
			r["freqs_hz"] = fs
		}
		out = append(out, r)
	}
	return out
}

var voiceScheds = struct {
	mu sync.Mutex
	m  map[string]*voiceSchedule
}{m: map[string]*voiceSchedule{}}

// ---------------------------------------------------------------- overload and gain

// clipFraction is the share of u8 IQ samples at the ADC's end stops.
func clipFraction(raw []byte) float64 {
	n := 0
	for i := 0; i+1 < len(raw); i += 2 {
		if raw[i] == 0 || raw[i] == 255 || raw[i+1] == 0 || raw[i+1] == 255 {
			n++
		}
	}
	if len(raw) < 2 {
		return 0
	}
	return float64(n) / float64(len(raw)/2)
}

// r820tGains are the tuner's gain steps, tenths of a dB.
var r820tGains = []int{0, 9, 14, 27, 37, 77, 87, 125, 144, 157, 166, 197, 207, 229, 254, 280, 297, 328, 338, 364, 372, 386, 402, 421, 434, 439, 445, 480, 496}

// gainCtl backs the voice dongle's gain off when the ADC clips (a handheld
// next to the antenna) and brings it back once the band is quiet again.
//
// Recovery used to be one notch per 3 minutes, and any single 20 ms block
// with 0.05–0.5% clipping (a retune transient, a pager burst on one of the
// six windows) restarted that 3 minutes. The T801 test at 16:38 pushed it
// from 28 to 15.7 dB in five seconds; climbing back meant six clean
// 3-minute stretches in a row, 18 minutes at best, with the radio about
// 12 dB deaf the whole time. Now: blocks in the 0.05–0.5% band pause the
// quiet clock instead of resetting it, a single over-0.5% block doesn't
// reset it either (only a real overload, 100 ms or more, does), the first
// step up waits twice as long as the overload lasted (20 s to 3 min), and
// after that each further quiet 10 s brings back one more notch.
//
// It also stops going down when going down doesn't help: a radio keyed
// centimetres from the antenna overloads the tuner's front end before the
// gain stage, and at 16:44 the old rule walked all the way to 1.4 dB with
// the clipping still at 85%. Two steps that don't cut the clipping by a
// fifth and it holds where it is.
type gainCtl struct {
	mu         sync.Mutex
	conf, cur  int // tenths, -1 = tuner AGC
	clipEMA    float64
	overFor    time.Duration // continuous time over 0.5%
	quietFor   time.Duration // time under 0.05% since the last real overload
	lastChange time.Time
	center     int64             // window being watched now
	byWin      map[int64]float64 // clip EMA per window, to spot a hot one
	epOver     time.Duration     // time over 0.5% in this overload episode
	stepClip   float64           // clipping when the last down step went in
	futile     int               // down steps in a row that didn't help
	holding    bool              // gave up stepping down this episode
	upSteps    int               // up steps since the overload ended
	Events     []gainEvent
}

type gainEvent struct {
	T       time.Time `json:"t"`
	GainDB  float64   `json:"gain_db"` // −1 = automatic
	ClipPct float64   `json:"clip_pct"`
	Why     string    `json:"why"`
	Dir     string    `json:"dir"` // down, up, hold
}

type gainStore struct {
	mu sync.Mutex
	m  map[string]*gainCtl
}

var gains = &gainStore{m: map[string]*gainCtl{}}

func (g2 *gainStore) attach(dev string, conf int) *gainCtl {
	g2.mu.Lock()
	defer g2.mu.Unlock()
	g := g2.m[dev]
	if g == nil || g.conf != conf {
		g = &gainCtl{conf: conf, cur: conf}
		g2.m[dev] = g
	}
	return g
}

func (g2 *gainStore) forDev(dev string) *gainCtl {
	g2.mu.Lock()
	defer g2.mu.Unlock()
	return g2.m[dev]
}

func notch(t int) int { // index of the nearest step at or below t
	i := 0
	for k, v := range r820tGains {
		if v <= t {
			i = k
		}
	}
	return i
}

// at tells the controller which window the dongle is tuned to now.
func (g *gainCtl) at(center int64) {
	g.mu.Lock()
	g.center = center
	g.mu.Unlock()
}

// holdFor is how long the band has to stay clean before the first step
// back up: twice the overload's length, 20 s to VOICE_GAIN_HOLD (3 min).
func (g *gainCtl) holdFor() time.Duration {
	return min(envDur("VOICE_GAIN_HOLD", 3*time.Minute), max(20*time.Second, 2*g.epOver))
}

// upNeed is the quiet time the next up step needs.
func (g *gainCtl) upNeed() time.Duration {
	if g.upSteps > 0 {
		return envDur("VOICE_GAIN_UP_EVERY", 10*time.Second)
	}
	return g.holdFor()
}

// block takes one 20 ms block's clip fraction and returns a new gain when
// it should change: down one step after 300 ms over 0.5% clipping (at most
// once a second, and not at all once two steps in a row didn't help), up
// one step after holdFor under 0.05% and then one every 10 s while it
// stays quiet, never above the configured gain.
func (g *gainCtl) block(clip float64, now time.Time) (int, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !envBool("VOICE_ADAPTIVE_GAIN", true) {
		return g.cur, false
	}
	g.clipEMA += (clip - g.clipEMA) * 0.2
	if g.byWin == nil {
		g.byWin = map[int64]float64{}
	}
	g.byWin[g.center] += (clip - g.byWin[g.center]) * 0.05
	switch {
	case clip > 0.005:
		g.overFor += watchBlock
		if g.overFor >= 100*time.Millisecond {
			g.quietFor = 0 // a real overload, not one glitched block
			g.epOver += watchBlock
		}
	case clip < 0.0005:
		g.overFor = 0
		g.quietFor += watchBlock
		if g.quietFor >= time.Second { // that key-up is over: the next one starts fresh
			g.holding, g.futile, g.stepClip = false, 0, 0
		}
	default:
		g.overFor = 0 // a little clipping: neither quiet nor overload
	}
	switch {
	case g.overFor >= 300*time.Millisecond && now.Sub(g.lastChange) >= time.Second:
		if g.holding {
			return g.cur, false
		}
		from := g.cur
		if from < 0 {
			from = 297 // from the AGC: start at 29.7 dB
		}
		i := notch(from)
		if i == 0 && g.cur >= 0 {
			return g.cur, false
		}
		if g.stepClip > 0 && g.clipEMA > 0.8*g.stepClip {
			g.futile++
		} else {
			g.futile = 0
		}
		if g.futile >= 2 {
			g.holding, g.lastChange = true, now
			g.log(now, clip, "hold", "turning the gain down isn't reducing the clipping, so the signal is overloading the tuner ahead of the gain stage; holding here")
			return g.cur, false
		}
		if g.cur >= 0 {
			i--
		}
		g.cur, g.lastChange, g.overFor, g.stepClip, g.upSteps = r820tGains[i], now, 0, g.clipEMA, 0
		g.log(now, clip, "down", "ADC clipping over 0.5% for 300 ms")
		return g.cur, true
	case g.cur != g.conf && g.cur >= 0 && g.quietFor >= g.upNeed():
		i := notch(g.cur) + 1
		next := -1
		if i < len(r820tGains) && (g.conf < 0 || r820tGains[i] <= g.conf) {
			next = r820tGains[i]
		} else if g.conf >= 0 {
			next = g.conf
		}
		q := g.quietFor
		g.cur, g.lastChange, g.quietFor = next, now, 0
		g.upSteps++
		g.log(now, clip, "up", strconv.FormatFloat(math.Round(q.Seconds()), 'f', 0, 64)+" s without clipping, one step back toward the configured gain")
		if g.cur == g.conf { // back where it belongs: the episode is over
			g.epOver, g.stepClip, g.futile, g.upSteps = 0, 0, 0, 0
		}
		return g.cur, true
	}
	return g.cur, false
}

func (g *gainCtl) log(now time.Time, clip float64, dir, why string) {
	gd := float64(g.cur) / 10
	if g.cur < 0 {
		gd = -1
	}
	g.Events = append(g.Events, gainEvent{T: now, GainDB: gd, ClipPct: math.Round(clip*1000) / 10, Why: why, Dir: dir})
	if len(g.Events) > 50 {
		g.Events = g.Events[1:]
	}
}

// lastWhy is the reason for the latest change, for the log line.
func (g *gainCtl) lastWhy() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.Events) == 0 {
		return ""
	}
	return g.Events[len(g.Events)-1].Why
}

func (g *gainCtl) json() map[string]any {
	g.mu.Lock()
	defer g.mu.Unlock()
	f := func(t int) float64 {
		if t < 0 {
			return -1
		}
		return float64(t) / 10
	}
	out := map[string]any{"configured_db": f(g.conf), "current_db": f(g.cur), "clip_pct": math.Round(g.clipEMA*10000) / 100, "events": g.Events,
		"quiet_s": math.Round(g.quietFor.Seconds()), "holding": g.holding}
	if g.cur != g.conf && g.cur >= 0 {
		out["next_up_s"] = math.Round(max(0, (g.upNeed() - g.quietFor).Seconds()))
	}
	wins := map[string]float64{}
	for c, v := range g.byWin {
		if c != 0 {
			wins[strconv.FormatInt(c, 10)] = math.Round(v*10000) / 100
		}
	}
	out["clip_pct_by_window"] = wins
	return out
}

// g0heavy: is this dongle clipping hard (over 20% of samples, smoothed)?
// At 74–88% the same transmission copies onto several channels and the
// audio can't be judged voice or data.
func g0heavy(dev string) bool {
	if g := gains.forDev(dev); g != nil {
		g.mu.Lock()
		defer g.mu.Unlock()
		return g.clipEMA > 0.2
	}
	return false
}

// g0clip: is this dongle clipping right now (smoothed)?
func g0clip(dev string, clip float64) bool {
	if g := gains.forDev(dev); g != nil {
		g.mu.Lock()
		defer g.mu.Unlock()
		return g.clipEMA > 0.005 || clip > 0.02
	}
	return clip > 0.005
}

// ---------------------------------------------------------------- conversations

// convs remembers each channel's conversation across window visits:
// turns less than VOICE_CONV_GAP apart (default 10 s) share an id.
var convs = &convStore{m: map[int64]convRec{}}

type convRec struct {
	id string
	at time.Time
}

type convStore struct {
	mu sync.Mutex
	m  map[int64]convRec
}

func (c *convStore) get(f int64, now time.Time) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, ok := c.m[f]
	if ok && now.Sub(r.at) <= envDur("VOICE_CONV_GAP", 10*time.Second) {
		return r.id
	}
	return ""
}

func (c *convStore) set(f int64, id string, at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.m[f] = convRec{id, at}
}
