package main

import (
	"io"
	"log/slog"
	"os"
	"testing"
)

func TestVIPTypeMatch(t *testing.T) {
	v, err := loadVIP()
	if err != nil {
		t.Fatal(err)
	}
	for typ, want := range map[string]string{"B52H": "NUCLEAR", "B52": "NUCLEAR", "R135": "RECON", "C32A": "VIP", "E-4B": "DOOMSDAY",
		"B190": "", "C208": "", "C206": "", "B350": "", "C172": "", "PC12": "", "U28": ""} {
		m := v.match("000000", "", typ)
		got := ""
		if m != nil {
			got = m.Category
		}
		if got != want {
			t.Errorf("type %s: got %q want %q", typ, got, want)
		}
	}
	if m := v.match("AE4C44", "", ""); m == nil || m.Confidence != 1 || m.Category != "POTUS" {
		t.Errorf("hex match: %+v", m)
	}
	if m := v.match("abcdef", "SAM44 ", ""); m == nil || m.MatchType != "callsign" {
		t.Errorf("callsign match: %+v", m)
	}
}

// TAR1090_DIR=/path/to/extracted/tar1090db go test -run DB ./cmd/console
func TestAircraftDB(t *testing.T) {
	dir := os.Getenv("TAR1090_DIR")
	if dir == "" {
		t.Skip("TAR1090_DIR not set")
	}
	db := loadAircraftDB(dir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if len(db.errs) > 0 {
		t.Fatal(db.errs)
	}
	m := db.lookup("a00001")
	if m.Reg != "N1" || m.Type != "C680" || !m.LADD || m.CountryCode != "us" {
		t.Errorf("a00001: %+v", m)
	}
	if m := db.lookup("ae0000"); !m.Mil {
		t.Errorf("ae0000 should be military: %+v", m)
	}
	if s := db.icon("C172", "A1"); s != "cessna" {
		t.Errorf("C172 icon %q", s)
	}
	if op, ok := db.operators["AAL"]; !ok || op.Name == "" {
		t.Errorf("AAL operator: %+v", op)
	}
	t.Logf("rows %d ranges %d ops %d types %d icons %d/%d/%d", len(db.rows), len(db.ranges), len(db.operators), len(db.types), len(db.iconType), len(db.iconDesc), len(db.iconCat))
}
