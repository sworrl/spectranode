package rfpath

import (
	"context"
	"math"
	"testing"
)

func TestFSPLAndKnifeEdge(t *testing.T) {
	if got := FSPL(100e6, 1); math.Abs(got-72.45) > 0.01 {
		t.Errorf("FSPL(100 MHz, 1 km) = %.2f dB, want 72.45", got)
	}
	if got := KnifeEdgeLoss(0); math.Abs(got-6.03) > 0.05 {
		t.Errorf("J(0) = %.2f dB, want ≈6.0 (grazing edge)", got)
	}
	if KnifeEdgeLoss(-1) != 0 {
		t.Error("clear path should have no diffraction loss")
	}
}

type flat float64

func (f flat) Elevation(context.Context, float64, float64) (float64, error) { return float64(f), nil }

type ridge struct{ at Point }

func (r ridge) Elevation(_ context.Context, lat, lon float64) (float64, error) {
	if DistanceKm(Point{lat, lon}, r.at) < 0.3 {
		return 400, nil
	}
	return 0, nil
}

func TestAnalyse(t *testing.T) {
	ctx := context.Background()
	a, b := Point{40, -80}, Point{40, -79.7} // ≈25.6 km
	p, err := TerrainProfile(ctx, flat(0), a, b, 0.1)
	if err != nil {
		t.Fatal(err)
	}
	r := Analyse(p, 150, 40, 100e6) // a low receiver puts nearby ground in the Fresnel zone; 40 m clears it
	if !r.LineOfSight || r.DiffractionDB > 1 {
		t.Errorf("flat 25 km, 150 m and 40 m masts: LOS %v, diffraction %.1f dB; want clear", r.LineOfSight, r.DiffractionDB)
	}
	mid := Destination(a, BearingDeg(a, b), DistanceKm(a, b)/2)
	p, _ = TerrainProfile(ctx, ridge{mid}, a, b, 0.1)
	r = Analyse(p, 150, 10, 100e6)
	if r.LineOfSight || r.DiffractionDB < 15 {
		t.Errorf("400 m ridge mid-path: LOS %v, diffraction %.1f dB; want blocked, >15 dB", r.LineOfSight, r.DiffractionDB)
	}
}

func TestSatEdgeLoss(t *testing.T) {
	if l := SatEdgeLoss(20, 2, 3, 437.55e6); l != 0 {
		t.Errorf("satellite well above a 2° ridge: %.1f dB loss, want 0", l)
	}
	if l := SatEdgeLoss(1, 3, 3, 437.55e6); l < 20 {
		t.Errorf("satellite 2° below the ridge: %.1f dB, want heavy loss", l)
	}
}
