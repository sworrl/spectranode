package main

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sworrl/spectranode/internal/freqdb"
	"github.com/sworrl/spectranode/internal/sdrpool"
)

func TestWriteFileAtomic(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "sub", "state.json")
	if err := writeFileAtomic(p, []byte(`{"ok":1}`)); err != nil {
		t.Fatalf("first write: %v", err)
	}
	if err := writeFileAtomic(p, []byte(`{"ok":2}`)); err != nil {
		t.Fatalf("overwrite: %v", err)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(b) != `{"ok":2}` {
		t.Fatalf("got %q, want %q", string(b), `{"ok":2}`)
	}
	if _, err := os.Stat(p + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("temp file leaked: %v", err)
	}
}

func TestWeatherFailover(t *testing.T) {
	dir := t.TempDir()
	iss := sdrpool.Device{ID: "ISSRX", Serial: "ISSRX", Index: 0}
	voice := sdrpool.Device{ID: "VOICERX", Serial: "VOICERX", Index: 1}
	wxDev := sdrpool.Device{ID: "ADSB1090", Serial: "ADSB1090", Index: 2}

	s := &service{
		cfg:  config{DataDir: dir},
		log:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		pool: sdrpool.New([]sdrpool.Device{iss, voice}),
	}
	s.tasks = newTaskHub(s)
	s.tasks.assign["ISSRX"] = &Assignment{Device: "ISSRX", Idle: "adsb", Locked: true}
	s.tasks.assign["VOICERX"] = &Assignment{Device: "VOICERX", Idle: "voice", Locked: true, Deny: []string{freqdb.CatNWR}}
	s.tasks.assign["ADSB1090"] = &Assignment{Device: "ADSB1090", Idle: "sensors"}
	s.ladder = newLadder(s)

	// ADSB1090 is missing -> VOICERX should take weather failover, ISSRX never should.
	if s.ladder.weatherFailover(iss, *s.tasks.assign["ISSRX"]) {
		t.Fatal("ADS-B radio must never be borrowed for weather failover")
	}
	if !s.ladder.weatherFailover(voice, *s.tasks.assign["VOICERX"]) {
		t.Fatal("VOICERX should cover weather failover when no online radio covers weather")
	}

	// Once ADSB1090 comes back online, VOICERX immediately stops failover.
	s.pool.SetDevices([]sdrpool.Device{iss, voice, wxDev})
	if s.ladder.weatherFailover(voice, *s.tasks.assign["VOICERX"]) {
		t.Fatal("VOICERX must yield weather failover once ADSB1090 is online")
	}
}

func TestUSBRecoverStopsHammeringUnpoweredDeadPort(t *testing.T) {
	dir := t.TempDir()
	s := &service{
		cfg:  config{DataDir: dir},
		log:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		pool: sdrpool.New(nil),
	}
	u := newUSBHub(s)
	u.url, u.tok = "http://127.0.0.1:1", "01234567890123456789012345678901"
	u.host = []hostPort{{ID: "usb0", Port: "1-1", PowerSw: false}}
	u.recs["ADSB1090"] = &usbRec{
		ID:       "ADSB1090",
		HostPort: "1-1",
		Present:  false,
		State:    "needs_replug",
		Ladder:   "missing",
		Next:     len(missingLadder),
		NextAt:   time.Now().Add(-time.Minute),
		GiveUp:   "needs replug",
	}

	u.ladderStep(context.Background(), "ADSB1090")

	u.mu.Lock()
	nextAt := u.recs["ADSB1090"].NextAt
	u.mu.Unlock()
	if !nextAt.IsZero() {
		t.Fatalf("expected NextAt to be cleared on unpowered dead port, got %v", nextAt)
	}
}
