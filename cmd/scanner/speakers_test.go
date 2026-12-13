package main

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

func TestLANOnly(t *testing.T) {
	h := lanOnly(func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok")) })
	for _, c := range []struct {
		remote, xff string
		want        int
	}{
		{"192.168.1.50:5000", "", 200},
		{"127.0.0.1:1", "192.168.1.50", 200},
		{"172.18.0.5:1", "10.0.0.7, 172.18.0.2", 200},
		{"[::1]:1", "fd00::5", 200},
		{"172.18.0.5:1", "203.0.113.9", 403},               // a public client through the console
		{"172.18.0.5:1", "192.168.1.1, 198.51.100.4", 403}, // spoofed private first hop
		{"8.8.8.8:1", "", 403},
		{"172.18.0.5:1", "garbage", 403},
	} {
		r := httptest.NewRequest("GET", "/api/scanner/speakers", nil)
		r.RemoteAddr = c.remote
		if c.xff != "" {
			r.Header.Set("X-Forwarded-For", c.xff)
		}
		w := httptest.NewRecorder()
		h(w, r)
		if w.Code != c.want {
			t.Errorf("remote %s xff %q: %d, want %d", c.remote, c.xff, w.Code, c.want)
		}
	}
}

func TestPicKind(t *testing.T) {
	for b, want := range map[string]string{
		"RIFF\x00\x00\x00\x00WEBPVP8 ":       "webp",
		"\xFF\xD8\xFF\xE0\x00\x10JFIF":       "jpg",
		"\x89PNG\r\n\x1a\n\x00\x00":          "png",
		"\x00\x00\x00\x1cftypavif\x00\x00":   "avif",
		"<svg xmlns='http://www.w3.org/2000": "",
		"GIF89a\x01\x00\x01\x00\x00\x00\x00": "",
	} {
		if got := picKind([]byte(b)); got != want {
			t.Errorf("%q: %q, want %q", b[:8], got, want)
		}
	}
}

func TestRadioLLR(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	t801 := radioPrint{PPM: f(-0.4), DevRMS: f(468), Tone: "D654N", TiltDB: 4}
	again := radioPrint{PPM: f(-0.1), DevRMS: f(500), Tone: "D654N", TiltDB: 4.5}
	bao := radioPrint{PPM: f(-4.6), DevRMS: f(555), Tone: "PL 110.9", TiltDB: 2}
	same, _ := radioLLR(t801, again)
	diff, _ := radioLLR(t801, bao)
	if same < 2 || diff > -3 {
		t.Errorf("same radio %.2f (want > 2), different radio %.2f (want < −3)", same, diff)
	}
}

// End to end on the station's clips: SN_VOICE_CORPUS as for the voiceid
// test (decoded <id>.wav beside hits.jsonl).
//
//	SN_VOICE_CORPUS=/var/tmp/spk-corpus go test -run RealSpeakers -v ./cmd/scanner/
func TestRealSpeakers(t *testing.T) {
	dir := os.Getenv("SN_VOICE_CORPUS")
	if dir == "" {
		t.Skip("SN_VOICE_CORPUS not set")
	}
	data := t.TempDir()
	os.MkdirAll(filepath.Join(data, "scanner"), 0o755)
	if err := os.Symlink(dir, filepath.Join(data, "scanner", "audio")); err != nil {
		t.Fatal(err)
	}
	s := &service{cfg: config{DataDir: data}, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	s.hits = newHitStore(dir, 5000)
	sp := newSpkHub(s)
	s.spk = sp
	t0 := time.Now()
	for i := 0; i < 60; i++ {
		sp.step(context.Background())
		sp.mu.Lock()
		idle := sp.backlog == 0
		left := 0
		for _, tr := range sp.st.Turns {
			if !tr.Done {
				left++
			}
		}
		sp.mu.Unlock()
		if idle && left == 0 && i > 2 {
			break
		}
	}
	t.Logf("processed in %v", time.Since(t0).Round(time.Millisecond))
	hits := sp.hitMap()
	sp.mu.Lock()
	defer sp.mu.Unlock()
	t.Logf("status: %v", sp.statusLocked())
	for id, why := range sp.st.Done {
		if h, ok := hits[id]; ok && h.Transcript != "" && why != "" && !strings.HasPrefix(why, "not a two-way") {
			vp := 0.0
			if h.VAD != nil {
				vp = h.VAD.VoicedPct
			}
			t.Logf("skipped with a transcript: %s %s %.1fs vad voiced %.0f%%: %s %q", id, h.Category, h.DurationS, vp, why, h.Transcript)
		}
	}
	byP := map[string][]*spkTurn{}
	for _, tr := range sp.st.Turns {
		k := tr.Speaker
		if tr.NotVoice {
			k = "(not a voice)"
		} else if tr.EchoOf != "" {
			k = "(echo)"
		} else if k == "" {
			k = "(unassigned)"
		}
		byP[k] = append(byP[k], tr)
	}
	keys := make([]string, 0, len(byP))
	for k := range byP {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		var lines []string
		for _, tr := range byP[k] {
			h := hits[tr.Hit]
			txt := h.Transcript
			if len(txt) > 40 {
				txt = txt[:40]
			}
			lines = append(lines, sprintf("%s %s %.4f %s %.1fs p=%.2f %s %q", tr.Key[9:15], h.Category, float64(tr.FreqHz)/1e6, tr.Print.Tone, tr.speechS(), tr.P, tr.By, txt))
		}
		name := k
		if p := sp.byID[k]; p != nil {
			name = p.name()
		}
		t.Logf("%s: %d turns\n\t%s", name, len(byP[k]), strings.Join(lines, "\n\t"))
	}
}
