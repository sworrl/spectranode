package main

import (
	"testing"
	"time"

	"github.com/sworrl/spectranode/internal/orbit"
)

func pass(id string, prio int, aos time.Time, mins int, el float64) Planned {
	return Planned{
		Target: Target{ID: id, Name: id, Kind: "fm", Priority: prio, MinEl: 10},
		Pass:   orbit.Pass{AOS: aos, LOS: aos.Add(time.Duration(mins) * time.Minute), MaxElDeg: el},
	}
}

func TestPlanResolvesOverlapsByPriority(t *testing.T) {
	t0 := time.Date(2026, 10, 23, 7, 0, 0, 0, time.UTC)
	got := plan([]Planned{
		pass("fm-early", prioFM, t0, 10, 60),                                  // overlaps the Meteor pass
		pass("meteor", prioLRPT, t0.Add(8*time.Minute), 14, 40),               // wins on priority
		pass("iss-sstv", prioSSTV, t0.Add(3*time.Hour), 10, 20),               // alone
		pass("low", prioFM, t0.Add(5*time.Hour), 8, 5),                        // below MinEl
		pass("iss-other", prioISS, t0.Add(3*time.Hour), 10, 80),               // loses to SSTV despite elevation
		pass("fm-late", prioFM, t0.Add(22*time.Minute+31*time.Second), 6, 30), // pre-roll windows still touch the Meteor pass
	}, 30*time.Second)
	want := map[string]string{
		"fm-early": "skipped", "meteor": "scheduled", "iss-sstv": "scheduled",
		"low": "skipped", "iss-other": "skipped", "fm-late": "skipped",
	}
	for _, p := range got {
		if p.Status != want[p.ID] {
			t.Errorf("%s: %s (%s), want %s", p.ID, p.Status, p.Reason, want[p.ID])
		}
	}
	for i := 1; i < len(got); i++ {
		if got[i].AOS.Before(got[i-1].AOS) {
			t.Fatal("plan not in time order")
		}
	}
}

func TestTargetsISSRole(t *testing.T) {
	c := config{FreqHz: 437_550_000, RecordFM: true, RecordLRPT: true, MeteorM23Hz: 137_900_000, MeteorM24Hz: 137_900_000}
	armed, disarmed := targets(c, true), targets(c, false)
	if armed[0].ID != "iss-sstv" || armed[0].FreqHz != 437_550_000 {
		t.Errorf("armed ISS target = %+v", armed[0])
	}
	if disarmed[0].ID != "iss-aprs" || disarmed[0].Priority >= prioLRPT {
		t.Errorf("disarmed ISS target = %+v", disarmed[0])
	}
}
