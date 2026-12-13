package main

import (
	"math"
	"math/cmplx"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestVoiceIQRoundTrip(t *testing.T) {
	c := &wchan{}
	c.start = time.Now()
	var want []complex64
	for b := 0; b < 5; b++ {
		y := make([]complex64, 640)
		for i := range y {
			ph := 0.01 * float64(b*640+i)
			y[i] = complex64(cmplx.Exp(complex(0, ph)) * 0.03)
		}
		want = append(want, y...)
		c.iqKeep(y)
	}
	if len(c.iqr.data) != 2*len(want) {
		t.Fatalf("kept %d, want %d", len(c.iqr.data), 2*len(want))
	}
	dir := t.TempDir()
	meta := voiceIQMeta{ID: "x", RateHz: voiceIQRate, Samples: len(want), Scale: c.iqr.scale, File: "x.iq.wav"}
	os.WriteFile(filepath.Join(dir, "x.iq.wav"), stereoWAV(c.iqr.data, voiceIQRate), 0o644)
	writeIQMeta(dir, meta)
	got, _, err := readVoiceIQ(dir, "x")
	if err != nil || len(got) != len(want) {
		t.Fatalf("read %d %v", len(got), err)
	}
	for i := range got {
		if d := cmplx.Abs(complex128(got[i] - want[i])); d > 0.03/5000 {
			t.Fatalf("sample %d off by %g", i, d)
		}
	}
	// a new opening starts a new buffer
	c.start = c.start.Add(time.Second)
	c.iqKeep(want[:10])
	if len(c.iqr.data) != 20 || math.Abs(c.iqr.scale-5800/0.03) > 1 {
		t.Fatalf("new opening: %d samples, scale %g", len(c.iqr.data)/2, c.iqr.scale)
	}
}
