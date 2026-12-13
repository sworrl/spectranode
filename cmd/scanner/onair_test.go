package main

import (
	"testing"
	"time"
)

func TestOnAir(t *testing.T) {
	a := &airStore{m: map[*wchan]*airEntry{}}
	start := time.Date(2026, 10, 24, 20, 1, 2, 345e6, time.UTC)
	c := &wchan{c: channel{FreqHz: 462_562_500, Name: "FRS 1", Category: "frs", Mode: "NFM"}}
	c.st, c.start, c.snr, c.q = stCand, start, 18, 9
	af := make([]float32, 320)
	for i := range af {
		af[i] = 0.1
	}
	for range 150 {
		a.block("1", "voice", c, af)
	}
	c.st = stLocked
	a.block("1", "voice", c, af)
	l := a.list()
	if len(l) != 1 || l[0].State != "voice" || l[0].ID != "20261024T200102345Z-462562500" {
		t.Fatalf("got %+v", l)
	}
	if len(l[0].Trace) != airTrace || l[0].LevelDB != -20 {
		t.Fatalf("trace %d level %v", len(l[0].Trace), l[0].LevelDB)
	}
	a.done(c, "carrier dropped")
	c.st = stHang
	a.block("1", "voice", c, af) // hang isn't on air
	if l = a.list(); l[0].State != "done" || l[0].Ended.IsZero() {
		t.Fatalf("got %+v", l[0])
	}
	// the next turn on the same channel is a new card
	c.st, c.start = stCand, start.Add(5*time.Second)
	a.block("1", "voice", c, af)
	a.reject(c, "a short burst")
	if l = a.list(); len(l) != 2 || l[0].State != "rejected" || l[1].State != "done" {
		t.Fatalf("got %+v", l)
	}
	// a clip's id is the one newClip gives it
	if id := clipID(start, 462_562_500); id != l[1].ID {
		t.Fatalf("id %s", id)
	}
}
