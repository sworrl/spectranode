package rfpath

import (
	"context"
	"math"
	"os"
	"testing"

	"github.com/sworrl/spectranode/internal/terrain"
)

func near(t *testing.T, what string, got, want, tol float64) {
	t.Helper()
	if math.Abs(got-want) > tol {
		t.Errorf("%s = %.4f, want %.4f ±%g", what, got, want, tol)
	}
}

func TestSkyEdgeHandValues(t *testing.T) {
	// 437.55 MHz: λ = 299792458 / 437.55e6 = 0.685162 m. Ridge 3 km out at
	// 3°, satellite at 2°: the ridge stands 3000·(tan 3° − tan 2°) = 52.461 m
	// above the ray. Zone radius √(λ·3000) = 45.337 m, so −1.157 zones;
	// v = 52.461·√(2/(λ·3000)) = 1.63642, J(v) = 17.452 dB.
	e := Sky(2, 3, 3, 437.55e6)
	near(t, "clearance m", e.ClearanceM, -52.461, 0.001)
	near(t, "zone m", e.ZoneM, 45.337, 0.001)
	near(t, "zones", e.Zones, -52.461/45.337, 0.001)
	near(t, "v", e.V, 1.63642, 0.0001)
	near(t, "J(v)", e.LossDB, 17.452, 0.002)
	if e.Clear || e.SixtyPctMet {
		t.Errorf("below the ridge: %+v", e)
	}
	near(t, "SatEdgeLoss agrees", SatEdgeLoss(2, 3, 3, 437.55e6), e.LossDB, 1e-9)
	// Grazing: v = 0, J = 6.03 dB, the classic half-blocked edge.
	near(t, "grazing", Sky(3, 3, 3, 437.55e6).LossDB, 6.03, 0.005)
	// Well clear: no loss, 60 % rule met.
	if g := Sky(20, 3, 3, 437.55e6); g.LossDB != 0 || !g.SixtyPctMet || !g.Clear {
		t.Errorf("20° over a 3° ridge: %+v", g)
	}
}

func TestEarthGeometry(t *testing.T) {
	// 4/3 earth: drop at 10 km = 100 / (2·(4/3)·6371) km = 5.886 m.
	near(t, "drop 10 km", DropM(10), 5.886, 0.001)
	// From 300 m, ground 500 m high 10 km out: atan((500−300−5.886)/10000).
	near(t, "apparent el", ApparentElDeg(10, 500, 300), 1.11205, 0.0001)
	// 35,000 ft = 10668 m: √(2·(4/3)·6371·10.668) = 425.73 km.
	near(t, "radio horizon FL350", RadioHorizonKm(10668), 425.73, 0.01)
	// Midpoint of a flat 10 km path at 146.94 MHz: bulge 1.4715 m, F1 71.418 m
	// (the same numbers internal/reach tests).
	pts := Points(Profile{DistKm: []float64{0, 5, 10}, ElevM: []float64{0, 0, 0}}, 10, 30, 146.94e6)
	near(t, "bulge", pts[1].BulgeM, 1.4715, 0.0001)
	near(t, "F1", pts[1].F1M, 71.418, 0.001)
	near(t, "LOS", pts[1].LOSM, 20, 1e-9)
	if pts[0].F1M != 0 || pts[2].F1M != 0 {
		t.Error("zone radius at the antennas must be 0")
	}
}

func TestHorizonAt(t *testing.T) {
	var h Horizon
	h.ElDeg[359], h.ElDeg[0], h.ElDeg[10], h.ElDeg[11] = 4, 6, 2, 3
	h.DistKm[10], h.DistKm[11] = 1.5, 9
	if el, _ := h.At(359.5); math.Abs(el-5) > 1e-9 {
		t.Errorf("wraps 359→0: %.2f", el)
	}
	if el, d := h.At(10.75); math.Abs(el-2.75) > 1e-9 || d != 9 {
		t.Errorf("10.75°: %.2f° at %.1f km", el, d)
	}
}

func chestnut(t *testing.T) Elevator {
	f, err := os.Open("../terrain/testdata/chestnut_ridge.dem")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	g, err := terrain.ReadGrid(f)
	if err != nil {
		t.Fatal(err)
	}
	return terrain.GridElevator{G: g}
}

// Real ground east of Morgantown WV: Cheat Lake (263 m) looking east over
// Chestnut Ridge (721 m, 7.4 km). The crest alone subtends
// atan((720.8 − 264.8 − 3.2) / 7400) = 3.50°.
func TestRadialChestnutRidge(t *testing.T) {
	ctx := context.Background()
	e := chestnut(t)
	lake := Point{39.66601, -79.85966}
	eye := 263.3 + 1.5
	r, err := TerrainRadial(ctx, e, lake, eye, 90, 30)
	if err != nil {
		t.Fatal(err)
	}
	if !r.Partial || r.EndKm < 10 || r.EndKm > 12 {
		t.Errorf("the strip ends ~11 km east of the lake: end %.1f km, partial %v", r.EndKm, r.Partial)
	}
	top := r.MaskDeg[len(r.MaskDeg)-1]
	if top < 3.4 || top > 8 {
		t.Errorf("mask east of the lake %.2f°, want at least the crest's 3.5°", top)
	}
	// A target 600 m up sits below the crest: lost before 7.4 km.
	if km, capped := r.MaxRangeKm(600, eye); capped || km > 7.4 {
		t.Errorf("600 m target: %.1f km (capped %v), want blocked short of the crest", km, capped)
	}
	// 3000 m up clears everything here; the answer is the end of the data.
	if km, capped := r.MaxRangeKm(3000, eye); !capped || math.Abs(km-r.EndKm) > 1e-9 {
		t.Errorf("3000 m target: %.1f km capped %v, want the data edge", km, capped)
	}
	if ok, _, known := r.Visible(9, 650, eye); ok || !known {
		t.Errorf("650 m at 9 km is behind the ridge: visible %v known %v", ok, known)
	}
	if _, _, known := r.Visible(25, 9000, eye); known {
		t.Error("25 km is past the data; must not be reported as known")
	}
	// Tiered: the strip near, nothing far; outside the strip is an error, not a guess.
	tr := Tiered{Near: e, Center: lake, NearKm: 50}
	if _, err := tr.Elevation(ctx, 39.9, -79.8); err == nil {
		t.Error("no terrain must stay an error")
	}
}
