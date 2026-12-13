package main

// The FM listen's own audio stream: 32 kHz stereo s16le, interleaved, over
// a plain chunked HTTP response like the 16 kHz live stream (live.go). The
// mono live stream carries the same programme, so the Listen dock and
// everything else that plays /api/audio/live keep working; this one is
// for the FM screen, which wants stereo and the full 15 kHz.

import (
	"encoding/binary"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/sworrl/spectranode/internal/fm"
)

const fmRingN = 2 * fm.AudioRate * 2 // two seconds of interleaved samples

type fmAudioHub struct {
	mu    sync.Mutex
	rings map[string]*fmRing
}

type fmRing struct {
	buf  []int16
	w    uint64
	subs map[chan struct{}]bool
}

func newFMAudioHub() *fmAudioHub { return &fmAudioHub{rings: map[string]*fmRing{}} }

// write copies one block in if anyone is listening.
func (h *fmAudioHub) write(dev string, st []float32) {
	h.mu.Lock()
	defer h.mu.Unlock()
	r := h.rings[dev]
	if r == nil || len(r.subs) == 0 {
		return
	}
	for i, v := range st {
		r.buf[(r.w+uint64(i))%fmRingN] = int16(max(-1, min(1, v)) * 32767)
	}
	r.w += uint64(len(st))
	for ch := range r.subs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (h *fmAudioHub) subscribe(dev string) (chan struct{}, uint64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	r := h.rings[dev]
	if r == nil {
		r = &fmRing{buf: make([]int16, fmRingN), subs: map[chan struct{}]bool{}}
		h.rings[dev] = r
	}
	ch := make(chan struct{}, 1)
	r.subs[ch] = true
	return ch, r.w
}

func (h *fmAudioHub) unsubscribe(dev string, ch chan struct{}) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if r := h.rings[dev]; r != nil {
		delete(r.subs, ch)
		if len(r.subs) == 0 {
			delete(h.rings, dev)
		}
	}
}

func (h *fmAudioHub) read(dev string, cur uint64, out []byte) (int, uint64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	r := h.rings[dev]
	if r == nil || r.w == cur {
		return 0, cur
	}
	if r.w-cur > fmRingN {
		cur = r.w - fmRingN/2
		cur -= cur % 2 // stay on a left sample
	}
	n := min(int(r.w-cur), len(out)/2)
	n -= n % 2
	for i := range n {
		binary.LittleEndian.PutUint16(out[2*i:], uint16(r.buf[(cur+uint64(i))%fmRingN]))
	}
	return 2 * n, cur + uint64(n)
}

func (h *fmAudioHub) serve(w http.ResponseWriter, r *http.Request) {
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
	w.Header().Set("X-Audio-Rate", strconv.Itoa(fm.AudioRate))
	w.Header().Set("X-Audio-Channels", "2")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	ch, cur := h.subscribe(dev)
	defer h.unsubscribe(dev, ch)
	out := make([]byte, 2*fmRingN)
	silence := make([]byte, 2*2*fm.AudioRate/10)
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
