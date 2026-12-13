package main

import (
	"context"
	"encoding/binary"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sworrl/spectranode/internal/lossless"
	"github.com/sworrl/spectranode/internal/same"
)

// Runs the decoder (and multimon-ng, if there) over stored NWR clips:
// SAME_CLIPS_DIR=/data/scanner/audio. Off by default; it checks the
// decoder against real broadcasts, where any header or tone found had
// better be a real one.
func TestStoredNWRClips(t *testing.T) {
	dir := os.Getenv("SAME_CLIPS_DIR")
	if dir == "" {
		t.Skip("SAME_CLIPS_DIR not set")
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*-1624*"))
	mm, _ := exec.LookPath("multimon-ng")
	var secs float64
	n, headers, tones, eoms, unreadable, mmHeaders := 0, 0, 0, 0, 0, 0
	for _, f := range files {
		r, err := lossless.OpenAudio(context.Background(), f)
		if err != nil {
			continue
		}
		b, _ := io.ReadAll(r)
		r.Close()
		if len(b) < 44 || string(b[:4]) != "RIFF" {
			continue
		}
		fs := int(binary.LittleEndian.Uint32(b[24:28]))
		x := make([]float32, (len(b)-44)/2)
		for i := range x {
			x[i] = float32(int16(binary.LittleEndian.Uint16(b[44+2*i:]))) / 32768 / 0.6
		}
		d := same.NewDecoder(fs)
		evs := append(d.Feed(x, time.Now()), d.Flush()...)
		for _, e := range evs {
			switch {
			case e.Kind == "header" && e.Header != nil:
				headers++
				t.Logf("%s: header %s (%s)", filepath.Base(f), e.Raw, e.Confidence)
			case e.Kind == "header":
				unreadable++
				t.Logf("%s: unreadable header bursts %q", filepath.Base(f), e.Bursts)
			case e.Kind == "tone":
				tones++
				t.Logf("%s: tone %.1f s", filepath.Base(f), e.ToneS)
			case e.Kind == "eom":
				eoms++
				t.Logf("%s: NNNN", filepath.Base(f))
			}
		}
		if mm != "" {
			cmd := exec.Command(mm, "-q", "-c", "-a", "EAS", "-t", "raw", "-")
			cmd.Stdin = strings.NewReader(string(same.S16(same.NewLinear(fs, 22050).Process(x, nil), nil)))
			out, _ := cmd.Output()
			for _, l := range strings.Split(string(out), "\n") {
				if strings.HasPrefix(l, "EAS:") {
					mmHeaders++
					t.Logf("%s: multimon-ng %s", filepath.Base(f), l)
				}
			}
		}
		n++
		secs += float64(len(x)) / float64(fs)
	}
	t.Logf("%d clips, %.1f h: ours %d headers, %d unreadable, %d tones, %d NNNN; multimon-ng %d lines", n, secs/3600, headers, unreadable, tones, eoms, mmHeaders)
}
