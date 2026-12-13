package main

// FM clips: a button on the FM screen records the next 15–120 s of the
// stereo programme as a 32 kHz, 16-bit WAV under DATA_DIR/scanner/fm/clips.
// Local only; nothing is uploaded. Retention is by count: the oldest go
// beyond fmClipsMax.

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/sworrl/spectranode/internal/fm"
)

const fmClipsMax = 200

type fmClip struct {
	ID      string    `json:"id"`
	File    string    `json:"file"`
	FreqHz  int64     `json:"freq_hz"`
	Call    string    `json:"call,omitempty"`
	Start   time.Time `json:"start"`
	Seconds float64   `json:"seconds"`
	Bytes   int64     `json:"bytes"`
}

type fmRecInfo struct {
	ID          string  `json:"id"`
	File        string  `json:"file"`
	SecondsLeft float64 `json:"seconds_left"`
}

type fmRecorder struct {
	dir string
	mu  sync.Mutex
	cur *fmRecording
}

type fmRecording struct {
	clip fmClip
	f    *os.File
	want int // samples (interleaved) still to write
	n    int64
}

func newFMRecorder(dataDir string) *fmRecorder {
	return &fmRecorder{dir: filepath.Join(dataDir, "scanner", "fm", "clips")}
}

func (r *fmRecorder) start(seconds int, freq int64, call string) (fmClip, error) {
	if seconds < 5 || seconds > 120 {
		return fmClip{}, fmt.Errorf("seconds must be 5–120")
	}
	if err := os.MkdirAll(r.dir, 0o755); err != nil {
		return fmClip{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cur != nil {
		return fmClip{}, fmt.Errorf("already recording %s", r.cur.clip.File)
	}
	now := time.Now()
	id := fmt.Sprintf("fm-%s-%d", now.Format("20060102-150405"), freq/100_000)
	c := fmClip{ID: id, File: id + ".wav", FreqHz: freq, Call: call, Start: now}
	f, err := os.Create(filepath.Join(r.dir, c.File))
	if err != nil {
		return fmClip{}, err
	}
	f.Write(make([]byte, 44)) // header written at the end
	r.cur = &fmRecording{clip: c, f: f, want: seconds * fm.AudioRate * 2}
	return c, nil
}

// write is called with every block of interleaved stereo.
func (r *fmRecorder) write(st []float32) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c := r.cur
	if c == nil {
		return
	}
	n := min(len(st), c.want)
	b := make([]byte, 2*n)
	for i := 0; i < n; i++ {
		binary.LittleEndian.PutUint16(b[2*i:], uint16(int16(max(-1, min(1, st[i]))*32767)))
	}
	c.f.Write(b)
	c.n += int64(len(b))
	c.want -= n
	if c.want <= 0 {
		r.finishLocked()
	}
}

// abort ends a recording early (the listen stopped), keeping what was made.
func (r *fmRecorder) abort() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cur != nil {
		r.finishLocked()
	}
}

func (r *fmRecorder) finishLocked() {
	c := r.cur
	r.cur = nil
	hdr := wavHeader(uint32(c.n), fm.AudioRate, 2)
	c.f.WriteAt(hdr, 0)
	c.f.Close()
	c.clip.Bytes = c.n + 44
	c.clip.Seconds = float64(c.n) / 4 / fm.AudioRate
	if b, err := json.Marshal(c.clip); err == nil {
		os.WriteFile(filepath.Join(r.dir, c.clip.ID+".json"), b, 0o644)
	}
	r.trim()
}

func (r *fmRecorder) info() *fmRecInfo {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cur == nil {
		return nil
	}
	return &fmRecInfo{ID: r.cur.clip.ID, File: r.cur.clip.File, SecondsLeft: float64(r.cur.want) / 2 / fm.AudioRate}
}

func (r *fmRecorder) list() []fmClip {
	out := []fmClip{}
	ms, _ := filepath.Glob(filepath.Join(r.dir, "fm-*.json"))
	for _, m := range ms {
		b, err := os.ReadFile(m)
		if err != nil {
			continue
		}
		var c fmClip
		if json.Unmarshal(b, &c) == nil {
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Start.After(out[j].Start) })
	return out
}

func (r *fmRecorder) trim() {
	cs := r.list()
	for _, c := range cs[min(len(cs), fmClipsMax):] {
		os.Remove(filepath.Join(r.dir, c.File))
		os.Remove(filepath.Join(r.dir, c.ID+".json"))
	}
}

// path resolves a clip file name safely.
func (r *fmRecorder) path(name string) (string, bool) {
	if !strings.HasPrefix(name, "fm-") || !strings.HasSuffix(name, ".wav") || strings.ContainsAny(name, "/\\") || strings.Contains(name, "..") {
		return "", false
	}
	return filepath.Join(r.dir, name), true
}

func wavHeader(dataBytes uint32, rate, channels int) []byte {
	h := make([]byte, 44)
	copy(h[0:], "RIFF")
	binary.LittleEndian.PutUint32(h[4:], 36+dataBytes)
	copy(h[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(h[16:], 16)
	binary.LittleEndian.PutUint16(h[20:], 1)
	binary.LittleEndian.PutUint16(h[22:], uint16(channels))
	binary.LittleEndian.PutUint32(h[24:], uint32(rate))
	binary.LittleEndian.PutUint32(h[28:], uint32(rate*channels*2))
	binary.LittleEndian.PutUint16(h[32:], uint16(channels*2))
	binary.LittleEndian.PutUint16(h[34:], 16)
	copy(h[36:], "data")
	binary.LittleEndian.PutUint32(h[40:], dataBytes)
	return h
}
