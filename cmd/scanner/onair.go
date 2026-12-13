package main

// On air: what the channelized watch has open right now, for the
// console's "listening now" cards. The watch loop publishes each open
// channel's state once per 20 ms block (onair.block, a map lookup and a
// few stores under one mutex, nothing allocated) and its ending
// (onair.done, onair.reject); GET /api/scanner/live reads it. An opening
// carries the id its clip and hit will get, so the console can turn the
// live card into the hit card in place when the hit lands.

import (
	"fmt"
	"math"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	airTrace   = 100             // level trace length: 2 s of 20 ms blocks
	airStale   = 2 * time.Second // an opening not updated this long has gone (the watch left the window)
	airKeepEnd = 8 * time.Second // ended ones stay this long so the console sees how they ended
)

// clipID is the id newClip gives a clip (and finish gives its hit).
func clipID(start time.Time, freq int64) string {
	return strings.ReplaceAll(fmt.Sprintf("%s-%d", start.UTC().Format("20060102T150405.000Z"), freq), ".", "")
}

type airEntry struct {
	ID       string    `json:"id"`
	Device   string    `json:"device"`
	FreqHz   int64     `json:"freq_hz"`
	Name     string    `json:"name,omitempty"`
	Category string    `json:"category,omitempty"`
	Mode     string    `json:"mode,omitempty"`
	Source   string    `json:"source,omitempty"`
	Start    time.Time `json:"start"`
	Updated  time.Time `json:"updated"`
	State    string    `json:"state"`         // opening voice data checking done rejected
	Why      string    `json:"why,omitempty"` // how it ended
	SNRdB    float64   `json:"snr_db"`
	PeakdB   float64   `json:"peak_db"`
	QuietDB  float64   `json:"quieting_db"`
	LevelDB  float64   `json:"level_db"` // audio RMS, dBFS
	Voiced   int       `json:"voiced"`   // voiced blocks of the last 15
	ToneHz   float64   `json:"tone_hz,omitempty"`
	DCS      string    `json:"dcs,omitempty"`
	LockMs   float64   `json:"lock_ms,omitempty"`
	Ended    time.Time `json:"ended,omitzero"`
	trace    [airTrace]float32
	n        int // blocks seen
}

type airStore struct {
	mu   sync.Mutex
	m    map[*wchan]*airEntry // the channel's current or last opening
	past []*airEntry          // earlier openings, kept until airKeepEnd after they ended
}

var onair = &airStore{m: map[*wchan]*airEntry{}}

// block records one block of a channel that isn't idle. af is its audio.
func (a *airStore) block(dev, source string, c *wchan, af []float32) {
	var st string
	switch c.st {
	case stCand:
		st = "opening"
	case stLocked:
		st = "voice"
	case stData:
		st = "data"
	default:
		return
	}
	var ss float64
	for _, v := range af {
		ss += float64(v) * float64(v)
	}
	lv := -90.0 // squelched blocks (the unkey noise burst) read as silence, as on a radio's speaker
	if len(af) > 0 && ss > 0 && c.q >= voiceCloseQ {
		lv = math.Max(-90, 10*math.Log10(ss/float64(len(af))))
	}
	now := time.Now()
	a.mu.Lock()
	defer a.mu.Unlock()
	e := a.m[c]
	if e == nil || !e.Start.Equal(c.start) || !e.Ended.IsZero() {
		if e != nil {
			if e.Ended.IsZero() {
				e.State, e.Why, e.Ended = "rejected", "dropped", now
			}
			a.past = append(a.past, e) // the last turn of a conversation, still showing
		}
		a.prune(now) // once per opening, so nothing piles up while no one is looking
		e = &airEntry{ID: clipID(c.start, c.c.FreqHz), Device: dev, FreqHz: c.c.FreqHz, Name: c.c.Name, Category: c.c.Category,
			Mode: c.c.Mode, Source: source, Start: c.start}
		a.m[c] = e
	}
	e.Updated, e.State = now, st
	e.SNRdB, e.PeakdB, e.QuietDB, e.LevelDB = c.snr, c.peak, c.q, lv
	e.Voiced, e.ToneHz, e.DCS, e.LockMs = c.voicedRecent(), c.tone, c.dcs, c.lockMs
	e.trace[e.n%airTrace] = float32(lv)
	e.n++
}

// end marks a channel's opening as over: done (a hit is on its way, under
// the same id), checking (the digital classifier is deciding) or rejected.
func (a *airStore) end(c *wchan, state, why string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	e := a.m[c]
	if e == nil || !e.Ended.IsZero() {
		return
	}
	e.State, e.Why, e.Updated = state, why, time.Now()
	e.Ended = e.Updated
}

// settle resolves a "checking" opening once the classifier has spoken
// (from its goroutine, so by id: the channel may have reopened since).
func (a *airStore) settle(id, state, why string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, e := range append(a.cur(), a.past...) {
		if e.ID == id && e.State == "checking" {
			e.State, e.Why, e.Updated = state, why, time.Now()
		}
	}
}

func (a *airStore) cur() []*airEntry {
	out := make([]*airEntry, 0, len(a.m))
	for _, e := range a.m {
		out = append(out, e)
	}
	return out
}

func (a *airStore) done(c *wchan, why string)   { a.end(c, "done", why) }
func (a *airStore) reject(c *wchan, why string) { a.end(c, "rejected", why) }

// airView is an entry as served: the trace in time order, oldest first.
type airView struct {
	airEntry
	ElapsedS float64   `json:"elapsed_s"`
	Trace    []float32 `json:"trace"`
}

// prune ends openings that went quiet without an ending and forgets the
// ones that ended a while ago.
func (a *airStore) prune(now time.Time) {
	for k, e := range a.m {
		if e.Ended.IsZero() && now.Sub(e.Updated) > airStale {
			// only a candidate can go quiet without an ending (the watch
			// left the window); a locked clip is always closed with one
			e.State, e.Why, e.Ended = "rejected", "the radio moved on before it locked", e.Updated
		}
		if !e.Ended.IsZero() && now.Sub(e.Ended) > airKeepEnd {
			delete(a.m, k)
		}
	}
	keep := a.past[:0]
	for _, e := range a.past {
		if now.Sub(e.Ended) <= airKeepEnd {
			keep = append(keep, e)
		}
	}
	clear(a.past[len(keep):])
	a.past = keep
}

// list is what's open, and what ended in the last few seconds, newest first.
func (a *airStore) list() []airView {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	a.prune(now)
	out := []airView{}
	for _, e := range append(a.cur(), a.past...) {
		v := airView{airEntry: *e}
		end := now
		if !e.Ended.IsZero() {
			end = e.Ended
		}
		v.ElapsedS = math.Round(end.Sub(e.Start).Seconds()*10) / 10
		n := min(e.n, airTrace)
		v.Trace = make([]float32, n)
		for i := range n {
			v.Trace[i] = float32(math.Round(float64(e.trace[(e.n-n+i)%airTrace])*10) / 10)
		}
		v.SNRdB, v.PeakdB = math.Round(v.SNRdB*10)/10, math.Round(v.PeakdB*10)/10
		v.QuietDB, v.LevelDB = math.Round(v.QuietDB*10)/10, math.Round(v.LevelDB*10)/10
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Start.After(out[j].Start) })
	return out
}

// registerOnAir serves GET /api/scanner/live: the openings, and what each
// radio's live audio (/api/audio/live) is playing right now.
func (s *service) registerOnAir(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/scanner/live", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"now": time.Now(), "open": onair.list(), "playing": s.live.playing()})
	})
}
