package main

// Live audio: whatever a dongle is demodulating right now (a captured
// transmission, a held frequency, the weather listen, a transcription
// clip) is also streamed to anyone listening, as 16 kHz mono s16le over a
// plain chunked HTTP response — no WebSocket, which stalls behind Caddy's
// HTTP/2 (see cmd/console/feed.go).

import (
	"encoding/binary"
	"math"
	"net/http"
	"sort"
	"sync"
	"time"
)

// NowPlaying describes what a dongle is demodulating.
type NowPlaying struct {
	Device   string    `json:"device"`
	FreqHz   int64     `json:"freq_hz"`
	Mode     string    `json:"mode"`
	Name     string    `json:"name,omitempty"`
	Category string    `json:"category,omitempty"`
	Source   string    `json:"source,omitempty"` // scanner hold duty:weather ...
	Open     bool      `json:"open"`             // squelch open: audio is flowing
	SNRdB    float64   `json:"snr_db"`           // channel power over the noise floor, this block
	PeakdB   float64   `json:"peak_db"`          // highest since this frequency was tuned
	Since    time.Time `json:"since"`
	Updated  time.Time `json:"updated"`
}

type liveHub struct {
	mu    sync.Mutex
	now   map[string]*NowPlaying
	rings map[string]*liveRing // device → its audio, while anyone listens
}

const (
	liveRingN = 2 * audioRate // 2 s of samples: a listener this far behind skips ahead
	liveFadeN = audioRate / 200
)

// liveRing is one dongle's outgoing audio. The demodulator copies each
// block in (no allocation, never blocks); every listener reads from its own
// cursor and is woken by a 1-slot channel. The newest block is held back
// 20 ms so that when the channel closes or the audio moves to another
// channel it can be faded out instead of cut (a cut pops), and the first
// block after an opening fades in over 5 ms.
type liveRing struct {
	buf  []int16
	w    uint64 // samples written, ever
	hold []float32
	on   bool  // a block is held: audio is flowing
	freq int64 // what it's from
	subs map[chan struct{}]bool
}

func newLiveHub() *liveHub {
	return &liveHub{now: map[string]*NowPlaying{}, rings: map[string]*liveRing{}}
}

// push writes samples, scaled by a linear ramp from g0 to g1, and wakes the
// listeners.
func (r *liveRing) push(af []float32, g0, g1 float32) {
	n := len(af)
	for i, v := range af {
		g := g0
		if g0 != g1 && n > 1 {
			g = g0 + (g1-g0)*float32(i)/float32(n-1)
		}
		x := max(-1, min(1, v*g))
		r.buf[(r.w+uint64(i))%liveRingN] = int16(x * 32767)
	}
	r.w += uint64(n)
	for ch := range r.subs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// close fades out the held block, if any.
func (r *liveRing) close() {
	if r.on {
		r.push(r.hold, 1, 0)
		r.on = false
	}
}

// write passes one block of demodulated audio (audioRate, ±1) on, and
// keeps the now-playing record current.
func (h *liveHub) write(dev string, c channel, source string, open bool, snr float64, af []float32) {
	h.mu.Lock()
	defer h.mu.Unlock()
	np := h.now[dev]
	if np == nil || np.FreqHz != c.FreqHz {
		np = &NowPlaying{Device: dev, FreqHz: c.FreqHz, Mode: c.Mode, Name: c.Name, Category: c.Category, Source: source, Since: time.Now()}
		h.now[dev] = np
	}
	np.Open, np.Updated, np.SNRdB = open, time.Now(), math.Round(snr*10)/10
	if np.SNRdB > np.PeakdB {
		np.PeakdB = np.SNRdB
	}
	r := h.rings[dev]
	if r == nil || len(r.subs) == 0 {
		return // nobody listening: nothing to do
	}
	if !open || (r.on && r.freq != c.FreqHz) {
		r.close()
		if !open {
			return
		}
	}
	if r.on {
		r.push(r.hold, 1, 1)
	}
	r.hold = append(r.hold[:0], af...)
	if !r.on {
		for i := range min(liveFadeN, len(r.hold)) {
			r.hold[i] *= float32(i) / liveFadeN
		}
	}
	r.on, r.freq = true, c.FreqHz
}

// quiet: the dongle is still on its channels but nothing should be heard
// (the channel closed, or none is locked). Fades out what was playing.
func (h *liveHub) quiet(dev string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if np := h.now[dev]; np != nil {
		np.Open = false
	}
	if r := h.rings[dev]; r != nil {
		r.close()
	}
}

// stop marks a dongle as no longer demodulating.
func (h *liveHub) stop(dev string) {
	h.mu.Lock()
	delete(h.now, dev)
	if r := h.rings[dev]; r != nil {
		r.close()
	}
	h.mu.Unlock()
}

func (h *liveHub) playing() []NowPlaying {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := []NowPlaying{}
	for _, np := range h.now {
		if time.Since(np.Updated) < 3*time.Second {
			out = append(out, *np)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Device < out[j].Device })
	return out
}

// subscribe returns a listener's wake-up channel and its starting cursor
// (now: a listener hears from here on).
func (h *liveHub) subscribe(dev string) (chan struct{}, uint64) {
	ch := make(chan struct{}, 1)
	h.mu.Lock()
	defer h.mu.Unlock()
	r := h.rings[dev]
	if r == nil {
		r = &liveRing{buf: make([]int16, liveRingN), subs: map[chan struct{}]bool{}}
		h.rings[dev] = r
	}
	r.subs[ch] = true
	return ch, r.w
}

func (h *liveHub) unsubscribe(dev string, ch chan struct{}) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if r := h.rings[dev]; r != nil {
		delete(r.subs, ch)
		if len(r.subs) == 0 {
			delete(h.rings, dev) // nobody left: the demodulator stops copying
		}
	}
}

// read copies what was written since cur into out (s16le) and returns the
// bytes used and the new cursor. A listener more than the ring behind
// skips to 1 s behind live.
func (h *liveHub) read(dev string, cur uint64, out []byte) (int, uint64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	r := h.rings[dev]
	if r == nil || r.w == cur {
		return 0, cur
	}
	if r.w-cur > liveRingN {
		cur = r.w - liveRingN/2
	}
	n := min(int(r.w-cur), len(out)/2)
	for i := range n {
		binary.LittleEndian.PutUint16(out[2*i:], uint16(r.buf[(cur+uint64(i))%liveRingN]))
	}
	return 2 * n, cur + uint64(n)
}

// serve streams one dongle's audio until the client goes away. Silence
// fills the gaps so the player's clock keeps running. Audio only ever goes
// out here, to a console that asked: never over MQTT, never into exports.
func (h *liveHub) serve(w http.ResponseWriter, r *http.Request) {
	dev := r.URL.Query().Get("device")
	if dev == "" {
		http.Error(w, "device required", http.StatusBadRequest)
		return
	}
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Audio-Format", "s16le")
	w.Header().Set("X-Audio-Rate", "16000")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	ch, cur := h.subscribe(dev)
	defer h.unsubscribe(dev, ch)
	out := make([]byte, 2*liveRingN)
	silence := make([]byte, 2*audioRate/10)
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	last := time.Now()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ch:
			var n int
			n, cur = h.read(dev, cur, out)
			if n == 0 {
				continue
			}
			if _, err := w.Write(out[:n]); err != nil {
				return
			}
			fl.Flush()
			last = time.Now()
		case <-tick.C:
			if time.Since(last) >= 150*time.Millisecond {
				if _, err := w.Write(silence); err != nil {
					return
				}
				fl.Flush()
			}
		}
	}
}
