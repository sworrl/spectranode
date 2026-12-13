package main

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"
)

var clipTestPolicy = clipPolicy{Keep: 30 * 24 * time.Hour, MaxMB: 4000}

func TestDecideClip(t *testing.T) {
	old := time.Now().Add(-31 * 24 * time.Hour)
	young := time.Now().Add(-29 * 24 * time.Hour)
	cases := []struct {
		name string
		f    clipFacts
		keep bool
		due  bool
	}{
		{"31 days, nobody named", clipFacts{Start: old}, false, true},
		{"29 days, nobody named", clipFacts{Start: young}, false, false},
		{"31 days, starred", clipFacts{Start: old, Starred: true}, true, false},
		{"31 days, the owner's voice", clipFacts{Start: old, Speaker: "Station Owner (Me)"}, true, false},
		{"31 days, a named speaker", clipFacts{Start: old, Speaker: "Dave"}, true, false},
		{"31 days, owner said it was theirs", clipFacts{Start: old, SelfHint: true}, true, false},
		{"31 days, speaker analysis not done", clipFacts{Start: old, Pending: true}, true, false},
		{"29 days, speaker analysis not done", clipFacts{Start: young, Pending: true}, false, false},
	}
	now := time.Now()
	for _, c := range cases {
		v := decideClip(c.f, clipTestPolicy)
		due := !v.Keep && !now.Before(v.DeleteAt)
		if v.Keep != c.keep || due != c.due {
			t.Errorf("%s: keep=%v due=%v (%s), want keep=%v due=%v", c.name, v.Keep, due, v.Reason, c.keep, c.due)
		}
		if v.Reason == "" {
			t.Errorf("%s: no reason", c.name)
		}
	}
}

func clipService(t *testing.T) *service {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "scanner", "audio"), 0o755)
	s := &service{cfg: config{DataDir: dir, Clips: clipTestPolicy}, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	s.hits = newHitStore(filepath.Join(dir, "scanner"), 1000)
	s.keep = newKeepStore(filepath.Join(dir, "scanner"))
	s.spk = &spkHub{s: s, byID: map[string]*spkProfile{}, byK: map[string]*spkTurn{}}
	s.spk.st.Done = map[string]string{}
	return s
}

// Old clips lose their audio but keep the hit and transcript; starred
// and named-voice clips stay; a dry run deletes nothing.
func TestRetainClips(t *testing.T) {
	for _, dry := range []bool{true, false} {
		s := clipService(t)
		s.cfg.Clips.DryRun = dry
		dir := filepath.Join(s.cfg.DataDir, "scanner", "audio")
		old := time.Now().Add(-40 * 24 * time.Hour)
		ids := map[string]string{"plain": "20260901T120000000Z-146520000", "star": "20260901T120100000Z-146520000",
			"me": "20260901T120200000Z-146520000", "new": "20261024T120000000Z-146520000"}
		for k, id := range ids {
			at := old
			if k == "new" {
				at = time.Now().Add(-time.Hour)
			}
			p := filepath.Join(dir, id+".flac")
			os.WriteFile(p, make([]byte, 1000), 0o644)
			os.Chtimes(p, at, at)
			s.hits.add(Hit{ID: id, Start: at, End: at.Add(5 * time.Second), Audio: id + ".flac", AudioKept: true, Transcript: "check " + k})
			s.spk.st.Done[id] = ""
		}
		s.keep.set(ids["star"], true)
		s.spk.st.Profiles = []*spkProfile{{ID: "s5", Label: "Station Owner (Me)", Kind: kindMe}, {ID: "s9", Kind: kindUnknown, Seq: 3}}
		s.spk.st.Turns = []*spkTurn{{Key: ids["me"], Hit: ids["me"], Speaker: "s5"}, {Key: ids["plain"], Hit: ids["plain"], Speaker: "s9"}}
		s.spk.index()

		s.retainClips(context.Background(), func() string { return "" })

		for k, id := range ids {
			_, err := os.Stat(filepath.Join(dir, id+".flac"))
			wantGone := k == "plain" && !dry
			if (err != nil) != wantGone {
				t.Errorf("dry=%v %s: gone=%v, want %v", dry, k, err != nil, wantGone)
			}
			h, ok := s.hits.get(id)
			if !ok || h.Transcript != "check "+k {
				t.Errorf("dry=%v %s: hit or transcript lost", dry, k)
			}
			if (h.AudioRemoved != "") != wantGone || (wantGone && h.Audio != "") {
				t.Errorf("dry=%v %s: audio_removed=%q audio=%q", dry, k, h.AudioRemoved, h.Audio)
			}
		}
	}
}

// Nothing is touched while a pass is near.
func TestRetainClipsBusy(t *testing.T) {
	s := clipService(t)
	dir := filepath.Join(s.cfg.DataDir, "scanner", "audio")
	old := time.Now().Add(-40 * 24 * time.Hour)
	p := filepath.Join(dir, "20260901T120000000Z-146520000.flac")
	os.WriteFile(p, make([]byte, 10), 0o644)
	os.Chtimes(p, old, old)
	s.retainClips(context.Background(), func() string { return "ISS pass at 01:54" })
	if _, err := os.Stat(p); err != nil {
		t.Fatal("deleted while a pass was near")
	}
}

// The size cap takes the oldest unprotected clips and never a star.
func TestClipSizeCap(t *testing.T) {
	s := clipService(t)
	s.cfg.Clips.MaxMB = 1
	dir := filepath.Join(s.cfg.DataDir, "scanner", "audio")
	base := time.Now().Add(-5 * 24 * time.Hour)
	var ids []string
	for i := range 3 {
		id := base.Add(time.Duration(i)*time.Minute).UTC().Format("20060102T150405") + "000Z-146520000"
		ids = append(ids, id)
		p := filepath.Join(dir, id+".flac")
		os.WriteFile(p, make([]byte, 400<<10), 0o644)
		at := base.Add(time.Duration(i) * time.Minute)
		os.Chtimes(p, at, at)
		s.hits.add(Hit{ID: id, Start: at})
		s.spk.st.Done[id] = ""
	}
	s.keep.set(ids[0], true) // the oldest is starred
	plan := s.clipPlan(time.Now())
	due := map[string]bool{}
	for _, it := range plan {
		due[it.ID] = it.Due
	}
	if due[ids[0]] || !due[ids[1]] || due[ids[2]] {
		t.Fatalf("size cap picked %v, want only the oldest unstarred", due)
	}
}
