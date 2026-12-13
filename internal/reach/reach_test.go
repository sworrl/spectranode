package reach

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

func TestFormulas(t *testing.T) {
	// λ at 146.94 MHz = 299792458 / 146.94e6 = 2.040237 m. Mid-path of
	// 10 km: r1 = √(λ·5000·5000/10000) = √5100.59 = 71.418 m.
	near(t, "Fresnel radius", FresnelRadiusM(146.94e6, 5000, 5000), 71.418, 0.001)
	near(t, "Fresnel radius at an end", FresnelRadiusM(146.94e6, 0, 10000), 0, 0)
	// J(v) = 6.9 + 20 log(√((v−0.1)²+1) + v − 0.1)
	near(t, "J(0)", KnifeEdgeDB(0), 6.9+20*math.Log10(math.Sqrt(1.01)-0.1), 1e-9)
	near(t, "J(0) ≈ 6.03 dB", KnifeEdgeDB(0), 6.03, 0.005)
	near(t, "J(1)", KnifeEdgeDB(1), 13.926, 0.001)
	near(t, "J(−0.78)", KnifeEdgeDB(-0.78), 0, 0)
	// Free space: 32.45 + 20 log 146.94 + 20 log 10 = 32.45 + 43.343 + 20.
	near(t, "free space", FreeSpaceDB(146.94, 10), 95.793, 0.001)
	// Egli: 43.343 + 40 − 20 log 30 (29.542) + 76.3 − 10 log 1.5 (1.761);
	// the horizon for 30 m and 1.5 m is 4.12·(√30 + √1.5) = 27.612 km, so
	// no extra term at 10 km.
	near(t, "Egli 10 km", EgliDB(146.94, 10, 30, 1.5), 128.340, 0.001)
	near(t, "horizon", HorizonKm(30, 1.5), 27.612, 0.001)
	// Past the horizon each km adds 0.35 dB on top of the 40 log d slope.
	near(t, "Egli 40 km", EgliDB(146.94, 40, 30, 1.5), 128.340+40*math.Log10(4)+0.35*(40-HorizonKm(30, 1.5)), 0.001)
}

func TestBullingtonSingleEdge(t *testing.T) {
	// A 50 m edge at the middle of a 10 km sea-level path, antennas at 0 m.
	// Bulge there: 5000·5000/(2·(4/3)·6371000) = 1.4715 m, so the edge is
	// effectively 51.4715 m. Both rays meet over it, and
	// v = 51.4715·√(2·10000/(2.040237·5000·5000)) = 1.01922, J(v) = 14.049 dB.
	lambda := cMps / 146.94e6
	v, loss := Bullington([]float64{0, 5000, 10000}, []float64{0, 50, 0}, 0, 0, lambda)
	near(t, "v", v, 1.01922, 0.0001)
	near(t, "loss", loss, 14.049, 0.002)
	// Clear by a wide margin: v well negative, no loss.
	v, loss = Bullington([]float64{0, 5000, 10000}, []float64{0, 0, 0}, 300, 300, lambda)
	if v > -0.78 || loss != 0 {
		t.Errorf("clear path: v %.2f loss %.1f", v, loss)
	}
}

func fixture(t *testing.T) terrain.Elevator {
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

// Real ground: Cheat Lake (263 m, USGS) to Chestnut Ridge (721 m) and to
// the plateau beyond it (572 m), east of Morgantown WV.
func TestChestnutRidge(t *testing.T) {
	ctx := context.Background()
	e := fixture(t)
	b := DefaultBudget()
	lake := [2]float64{39.66601, -79.85966}

	// A repeater on the crest, seen from the water. Cheat Lake lies in a
	// gorge: the east bank ~3 km out rises above the line to the crest, so
	// even this short path is behind a ridge — but 7 km from a 750 m site
	// it is still loud.
	crest := Assess(ctx, e, lake[0], lake[1], Station{Lat: 39.66602, Lon: -79.77322, FreqHz: 146.94e6, InputHz: 146.34e6}, b)
	if crest.Status != "known" || !crest.Blocked || crest.Verdict != "likely" {
		t.Errorf("lake → crest: %+v", crest)
	}
	near(t, "lake → crest distance km", crest.DistKm, 7.4, 0.1)
	if crest.WorstKm < 2 || crest.WorstKm > 4 {
		t.Errorf("lake → crest: worst point %.1f km out, want the gorge wall at ~3 km", crest.WorstKm)
	}

	// The same repeater moved onto the plateau behind the ridge: 572 m
	// ground + 30 m antenna, below the 721 m crest as seen from the lake.
	behind := Assess(ctx, e, lake[0], lake[1], Station{Lat: 39.666, Lon: -79.731, FreqHz: 146.94e6, InputHz: 146.34e6}, b)
	if behind.Status != "known" || !behind.Blocked || behind.Terrain != "behind a ridge" {
		t.Errorf("lake → plateau: %+v", behind)
	}
	if behind.DiffractionDB < crest.DiffractionDB+5 {
		t.Errorf("the ridge adds only %.1f dB of diffraction over the gorge alone (%.1f)", behind.DiffractionDB, crest.DiffractionDB)
	}
	if behind.PathLossDB <= crest.PathLossDB+10 {
		t.Errorf("behind the ridge %.1f dB vs on it %.1f dB", behind.PathLossDB, crest.PathLossDB)
	}
	// Talk-in is the weak direction with these defaults.
	if behind.UpMarginDB >= behind.DownMarginDB {
		t.Errorf("uplink %.1f ≥ downlink %.1f", behind.UpMarginDB, behind.DownMarginDB)
	}
	t.Logf("crest:  %s, %.1f km, loss %.1f dB (%s), hear %+.1f dB, talk %+.1f dB", crest.Terrain, crest.DistKm, crest.PathLossDB, crest.LossModel, crest.DownMarginDB, crest.UpMarginDB)
	t.Logf("behind: %s, %.1f km, worst %.1f km, diffraction %.1f dB, loss %.1f dB, hear %+.1f dB, talk %+.1f dB", behind.Terrain, behind.DistKm, behind.WorstKm, behind.DiffractionDB, behind.PathLossDB, behind.DownMarginDB, behind.UpMarginDB)
}

type noTerrain struct{}

func (noTerrain) Elevation(context.Context, float64, float64) (float64, error) {
	return 0, terrain.ErrNotCached
}

func TestNoTerrainIsUnknown(t *testing.T) {
	r := Assess(context.Background(), noTerrain{}, 39.63, -80.10, Station{Lat: 39.63, Lon: -79.95, FreqHz: 146.94e6}, DefaultBudget())
	if r.Status != "unknown" || r.Verdict != "unknown" || r.DownMarginDB != 0 || r.PathLossDB != 0 {
		t.Errorf("without elevation data the answer must be unknown, got %+v", r)
	}
	if r.DistKm < 12 || r.DistKm > 14 {
		t.Errorf("distance is still known: %.1f km", r.DistKm)
	}
}
