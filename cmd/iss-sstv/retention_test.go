package main

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sworrl/spectranode/internal/sstv"
)

var testPolicy = retainPolicy{Grace: 24 * time.Hour, HeardDB: 0.40, IQMaxMB: 12000}

// The keep/delete decision on records shaped like the station's real
// passes of 23–24 Oct 2026 (recordings.json).
func TestPassVerdict(t *testing.T) {
	end := time.Date(2026, 10, 24, 15, 0, 0, 0, time.UTC)
	rec := func(kind string, f func(*Recording)) Recording {
		r := Recording{Kind: kind, Status: "done", Ended: end, HeardChecked: true}
		f(&r)
		return r
	}
	cases := []struct {
		name string
		r    Recording
		keep bool
	}{
		{"decoded ISS SSTV (−4.16 dB, 1 image)", rec(KindSSTV, func(r *Recording) {
			r.Products = 1
			r.Heard = []Heard{{375, 418, -4.16}, {556, 574, -0.16}}
		}), true},
		{"faint real SSTV, ARISS cadence (−0.63 dB)", rec(KindSSTV, func(r *Recording) {
			r.Heard = []Heard{{177, 219, -0.63}, {273, 298, -0.10}, {337, 375, -0.45}}
		}), true},
		{"faint real SSTV (−0.59 dB)", rec(KindSSTV, func(r *Recording) {
			r.Heard = []Heard{{268, 284, -0.08}, {293, 347, -0.19}, {465, 505, -0.59}}
		}), true},
		{"noise baseline (−0.14/−0.21 dB)", rec(KindSSTV, func(r *Recording) {
			r.Heard = []Heard{{230, 271, -0.21}, {395, 427, -0.14}}
		}), false},
		{"FM satellite, noise windows only (−0.15 dB)", rec("fm", func(r *Recording) {
			r.Heard = []Heard{{496, 511, -0.12}, {525, 573, -0.15}}
		}), false},
		{"FM satellite, nothing heard", rec("fm", func(r *Recording) {}), false},
		{"FM satellite, someone talking (−1.2 dB)", rec("fm", func(r *Recording) { r.Heard = []Heard{{100, 130, -1.2}} }), true},
		{"just at the threshold", rec("fm", func(r *Recording) { r.Heard = []Heard{{100, 130, -0.40}} }), true},
		{"carrier check not run yet", rec("fm", func(r *Recording) { r.HeardChecked = false }), true},
		{"still decoding", rec(KindSSTV, func(r *Recording) { r.Status = "decoding" }), true},
		{"Meteor, no sync", rec(KindLRPT, func(r *Recording) { r.HeardChecked = false }), false},
		{"Meteor, frames but no image", rec(KindLRPT, func(r *Recording) { r.LRPTFrames = 312 }), true},
		{"Meteor, deframer synced", rec(KindLRPT, func(r *Recording) { r.LRPTSync = true }), true},
		{"Meteor image", rec(KindLRPT, func(r *Recording) { r.Products = 6 }), true},
	}
	for _, c := range cases {
		v := passVerdict(c.r, testPolicy)
		if v.Keep != c.keep {
			t.Errorf("%s: keep=%v (%s), want %v", c.name, v.Keep, v.Reason, c.keep)
		}
		if v.Reason == "" {
			t.Errorf("%s: no reason given", c.name)
		}
		if !v.Keep {
			if !v.DeleteAt.Equal(end.Add(24 * time.Hour)) {
				t.Errorf("%s: delete at %v, want a day after the pass", c.name, v.DeleteAt)
			}
			if v.due(end.Add(23*time.Hour)) || !v.due(end.Add(24*time.Hour)) {
				t.Errorf("%s: grace period wrong", c.name)
			}
		}
	}
}

func TestIQVerdict(t *testing.T) {
	end := time.Date(2026, 10, 24, 15, 0, 0, 0, time.UTC)
	if v := iqVerdict(&Recording{Status: "done", Products: 2, Ended: end}, end, testPolicy); !v.Keep {
		t.Error("IQ of a decoded pass must stay")
	}
	if v := iqVerdict(&Recording{Status: "done", Ended: end, Heard: []Heard{{0, 40, -0.6}}}, end, testPolicy); v.Keep || !v.DeleteAt.Equal(end.Add(24*time.Hour)) {
		t.Errorf("IQ of a pass with no image goes a day later: %+v", v)
	}
	if v := iqVerdict(&Recording{Status: "decoding", Ended: end}, end, testPolicy); !v.Keep {
		t.Error("IQ being decoded must stay")
	}
	if v := iqVerdict(nil, end, testPolicy); v.Keep || !v.DeleteAt.Equal(end.Add(24*time.Hour)) {
		t.Errorf("orphan IQ goes a day after it was written: %+v", v)
	}
}

func writeWAV(t *testing.T, p string, rate, secs int) {
	t.Helper()
	w, err := sstv.CreateWAV(p, rate)
	if err != nil {
		t.Fatal(err)
	}
	w.Write(make([]byte, 2*rate*secs))
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
}

func testService(t *testing.T) *service {
	dir := t.TempDir()
	for _, d := range []string{"audio", "iq", "images"} {
		os.MkdirAll(filepath.Join(dir, d), 0o755)
	}
	cfg := config{DataDir: dir, SSTVChannels: []float64{16000, 28000}, Retain: testPolicy}
	s := &service{cfg: cfg, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	s.loadRetention()
	return s
}

// The real run: a failed pass past its grace loses its audio and IQ and
// keeps its row; a kept pass loses only its 28 kHz duplicate; a fresh
// failed pass and a decoded pass's IQ are untouched; a dry run deletes
// nothing.
func TestRetainDeletes(t *testing.T) {
	for _, dry := range []bool{true, false} {
		s := testService(t)
		s.cfg.Retain.DryRun = dry
		now := time.Now()
		old, fresh := now.Add(-30*time.Hour), now.Add(-2*time.Hour)
		mk := func(id string, at time.Time, f func(*Recording)) Recording {
			r := Recording{Key: id, ID: id, Name: id, Kind: KindSSTV, Status: "done", AOS: at, LOS: at.Add(10 * time.Minute), Started: at, Ended: at.Add(10 * time.Minute), HeardChecked: true}
			f(&r)
			return r
		}
		st := func(t time.Time) string { return t.UTC().Format("20060102T150405Z") }
		failed := mk("failed", old, func(r *Recording) { r.Heard = []Heard{{0, 40, -0.14}} })
		heard := mk("heard", old.Add(time.Hour), func(r *Recording) { r.Heard = []Heard{{0, 40, -0.63}} })
		recent := mk("recent", fresh, func(r *Recording) {})
		decoded := mk("decoded", old.Add(2*time.Hour), func(r *Recording) { r.Products = 1 })
		s.history = []Recording{failed, heard, recent, decoded}
		a := filepath.Join(s.cfg.DataDir, "audio")
		files := map[string]string{
			"failed16": "iss-sstv-" + st(failed.AOS) + "-16k.wav", "failed28": "iss-sstv-" + st(failed.AOS) + "-28k.wav",
			"heard16": "iss-sstv-" + st(heard.AOS) + "-16k.wav", "heard28": "iss-sstv-" + st(heard.AOS) + "-28k.wav",
			"recent16": "iss-sstv-" + st(recent.AOS) + "-16k.wav",
			"dec16":    "iss-sstv-" + st(decoded.AOS) + "-16k.wav",
		}
		for _, f := range files {
			writeWAV(t, filepath.Join(a, f), 1000, 61)
		}
		iqFail := filepath.Join(s.cfg.DataDir, "iq", "iss-sstv-"+st(failed.AOS)+".cu8")
		iqDec := filepath.Join(s.cfg.DataDir, "iq", "iss-sstv-"+st(decoded.AOS)+".cu8.flac")
		os.WriteFile(iqFail, make([]byte, 4096), 0o644)
		os.WriteFile(iqDec, make([]byte, 4096), 0o644)

		s.retain(context.Background(), func() string { return "" })

		exists := func(p string) bool { _, err := os.Stat(p); return err == nil }
		gone := map[string]bool{"failed16": !dry, "failed28": !dry, "heard28": !dry}
		for k, f := range files {
			if exists(filepath.Join(a, f)) == gone[k] {
				t.Errorf("dry=%v: %s exists=%v, want %v", dry, f, !gone[k], gone[k])
			}
		}
		if exists(iqFail) == !dry {
			t.Errorf("dry=%v: failed pass IQ exists=%v", dry, exists(iqFail))
		}
		if !exists(iqDec) {
			t.Errorf("dry=%v: decoded pass IQ was deleted", dry)
		}
		if len(s.history) != 4 {
			t.Fatalf("rows dropped: %d left", len(s.history))
		}
		if got := s.history[0].AudioRemoved != ""; got == dry {
			t.Errorf("dry=%v: failed pass marked removed=%v", dry, got)
		}
		if s.history[1].AudioRemoved != "" || s.history[3].AudioRemoved != "" {
			t.Error("a kept pass was marked removed")
		}
		if _, ok := s.removedAudio(files["failed16"]); ok == dry {
			t.Errorf("dry=%v: removed-audio lookup ok=%v", dry, ok)
		}
		if dry && s.ret.st.FreedBytes != 0 {
			t.Error("a dry run counted freed space")
		}
		if !dry && s.ret.st.FreedBytes == 0 {
			t.Error("freed space not counted")
		}
	}
}

// A busy recorder (a pass coming, a decode running) stops the round
// before it touches anything.
func TestRetainWaitsWhenBusy(t *testing.T) {
	s := testService(t)
	at := time.Now().Add(-30 * time.Hour)
	s.history = []Recording{{Key: "x", Name: "x", Kind: "fm", Status: "done", AOS: at, Started: at, Ended: at.Add(10 * time.Minute), HeardChecked: true}}
	p := filepath.Join(s.cfg.DataDir, "audio", "so-50-"+at.UTC().Format("20060102T150405Z")+".wav")
	writeWAV(t, p, 1000, 61)
	s.retain(context.Background(), func() string { return "SO-50 pass at 04:38" })
	if _, err := os.Stat(p); err != nil {
		t.Fatal("deleted while busy")
	}
}

// The 28 kHz copy stays when the 16 kHz file doesn't read back whole.
func TestDuplicateNeedsWholeFirst(t *testing.T) {
	s := testService(t)
	a := filepath.Join(s.cfg.DataDir, "audio")
	writeWAV(t, filepath.Join(a, "iss-sstv-20261024T064139Z-16k.wav"), 1000, 20) // too short
	writeWAV(t, filepath.Join(a, "iss-sstv-20261024T064139Z-28k.wav"), 1000, 61)
	files := []string{"iss-sstv-20261024T064139Z-16k.wav", "iss-sstv-20261024T064139Z-28k.wav"}
	if d, _ := s.sstvDuplicate(files, a, filepath.Join(s.cfg.DataDir, "images"), true); d != "" {
		t.Fatalf("would delete %s with a short first file", d)
	}
	writeWAV(t, filepath.Join(a, "iss-sstv-20261024T064139Z-16k.wav"), 1000, 61)
	if d, ok := s.sstvDuplicate(files, a, filepath.Join(s.cfg.DataDir, "images"), true); d != files[1] || !ok {
		t.Fatalf("got %q %v, want the 28k file", d, ok)
	}
	// An image from the 28 kHz demod makes it the one in use.
	os.WriteFile(filepath.Join(s.cfg.DataDir, "images", "iss-sstv-20261024T064139Z-28k-1-Robot36.png"), nil, 0o644)
	if d, _ := s.sstvDuplicate(files, a, filepath.Join(s.cfg.DataDir, "images"), true); d != "" {
		t.Fatal("deleted the demod an image came from")
	}
}
