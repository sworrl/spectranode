package orbit

import (
	"strings"
	"testing"
	"time"
)

// ISS element set from live.ariss.org, epoch 2026-10-21.
const issTLE = `ISS (ZARYA)
1 25544U 98067A   26294.95113894  .00010428  00000-0  19720-3 0  9990
2 25544  51.6330  32.7943 0006789 293.2617  66.7657 15.48983994591404`

func TestParseTLE(t *testing.T) {
	tle, err := ParseTLE(strings.NewReader(issTLE))
	if err != nil {
		t.Fatal(err)
	}
	if tle.Name != "ISS (ZARYA)" {
		t.Errorf("name = %q", tle.Name)
	}
	want := time.Date(2026, 10, 21, 22, 49, 38, 400e6, time.UTC)
	if d := tle.Epoch.Sub(want); d < -time.Second || d > time.Second {
		t.Errorf("epoch = %s, want %s", tle.Epoch, want)
	}
}

func TestParseTLEBadChecksum(t *testing.T) {
	bad := strings.Replace(issTLE, "0  9990", "0  9991", 1)
	if _, err := ParseTLE(strings.NewReader(bad)); err == nil {
		t.Fatal("expected checksum error")
	}
}

func TestPasses(t *testing.T) {
	tle, err := ParseTLE(strings.NewReader(issTLE))
	if err != nil {
		t.Fatal(err)
	}
	// Kansas City-ish; the ISS (51.6° incl.) passes several times a day.
	p, err := NewPredictor(tle, Observer{LatDeg: 39.1, LonDeg: -94.6, AltM: 300})
	if err != nil {
		t.Fatal(err)
	}
	l, err := p.LookAt(tle.Epoch)
	if err != nil {
		t.Fatal(err)
	}
	if l.AltKm < 370 || l.AltKm > 440 {
		t.Errorf("ISS altitude %.1f km, want ~410", l.AltKm)
	}
	passes := p.Passes(tle.Epoch, 24*time.Hour, 0)
	if len(passes) < 3 || len(passes) > 8 {
		t.Fatalf("got %d passes in 24h, want 3..8", len(passes))
	}
	for _, ps := range passes {
		if d := ps.Duration(); d < time.Minute || d > 12*time.Minute {
			t.Errorf("pass %s duration %s out of range", ps.AOS, d)
		}
		if ps.MaxElDeg <= 0 || ps.MaxElDeg > 90 {
			t.Errorf("pass %s max el %.1f", ps.AOS, ps.MaxElDeg)
		}
		if !(ps.AOS.Before(ps.TCA) && ps.TCA.Before(ps.LOS)) {
			t.Errorf("pass %s: AOS/TCA/LOS out of order", ps.AOS)
		}
		t.Logf("AOS %s  max %.1f°  %s", ps.AOS.Format(time.RFC3339), ps.MaxElDeg, ps.Duration())
	}
}
