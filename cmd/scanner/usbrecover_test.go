package main

import (
	"context"
	"testing"
	"time"

	"github.com/sworrl/spectranode/internal/sdrpool"
)

func TestStalledDoesNotClobberMissingLadder(t *testing.T) {
	u := &usbHub{recs: map[string]*usbRec{}}
	future := time.Now().Add(time.Minute)
	u.recs["ADSB1090"] = &usbRec{
		ID:      "ADSB1090",
		Present: false,
		State:   "missing",
		Ladder:  "missing",
		Next:    2,
		NextAt:  future,
		Steps:   []usbStep{},
	}
	if u.stalled(context.Background(), sdrpool.Device{ID: "ADSB1090", Serial: "ADSB1090"}, "rtl_tcp exited: exit status 1") {
		t.Fatal("stalled returned true for missing dongle")
	}
	r := u.recs["ADSB1090"]
	if r.Ladder != "missing" || r.Next != 2 || !r.NextAt.Equal(future) {
		t.Fatalf("missing ladder clobbered: ladder=%q next=%d nextAt=%v", r.Ladder, r.Next, r.NextAt)
	}
	if r.LastError == "" {
		t.Fatal("expected LastError to be recorded")
	}
}
