package orbit

import (
	"math"
	"strings"
	"testing"
	"time"
)

func TestParseTLEsGroup(t *testing.T) {
	group := issTLE + "\n" + strings.Replace(issTLE, "0  9990", "0  9991", 1) + "\n" + issTLE + "\n"
	ts, err := ParseTLEs(strings.NewReader(group))
	if err != nil {
		t.Fatal(err)
	}
	if len(ts) != 2 {
		t.Fatalf("got %d sets, want 2 (bad checksum skipped)", len(ts))
	}
	if ts[0].NORAD() != 25544 || ts[1].Name != "ISS (ZARYA)" {
		t.Errorf("got %+v", ts[0])
	}
}

func TestFootprint(t *testing.T) {
	// ISS at 420 km sees ~2,260 km; a GEO sees ~9,050 km.
	if f := FootprintKm(420); math.Abs(f-2264) > 15 {
		t.Errorf("ISS footprint %.0f km", f)
	}
	if f := FootprintKm(35786); math.Abs(f-9050) > 50 {
		t.Errorf("GEO footprint %.0f km", f)
	}
}

func TestDopplerSign(t *testing.T) {
	if d := Doppler(437.55e6, -7) - 437.55e6; d < 10000 || d > 10400 {
		t.Errorf("approaching at 7 km/s: shift %.0f Hz, want ≈ +10.2 kHz", d)
	}
	if d := Doppler(145.8e6, 7) - 145.8e6; d > -3300 || d < -3500 {
		t.Errorf("receding at 7 km/s: shift %.0f Hz, want ≈ -3.4 kHz", d)
	}
}

// Over a real pass the range rate is negative before TCA, about zero at
// TCA, and positive after.
func TestRangeRateAcrossPass(t *testing.T) {
	tle, _ := ParseTLE(strings.NewReader(issTLE))
	p, err := NewPredictor(tle, Observer{LatDeg: 39.1, LonDeg: -94.6, AltM: 300})
	if err != nil {
		t.Fatal(err)
	}
	passes := p.Passes(tle.Epoch, 24*time.Hour, 10)
	if len(passes) == 0 {
		t.Fatal("no pass above 10°")
	}
	ps := passes[0]
	before, _ := p.RangeRate(ps.AOS.Add(30 * time.Second))
	at, _ := p.RangeRate(ps.TCA)
	after, _ := p.RangeRate(ps.LOS.Add(-30 * time.Second))
	if before >= -1 || after <= 1 || math.Abs(at) > 1 {
		t.Errorf("range rate before/at/after TCA = %.2f/%.2f/%.2f km/s", before, at, after)
	}
}
