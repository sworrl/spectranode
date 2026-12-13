package terrain

import (
	"bytes"
	"context"
	"errors"
	"math"
	"os"
	"testing"
)

// chestnut_ridge.dem is a 229×12 px crop of the real z11 terrarium tiles
// along latitude 39.666 from Cheat Lake (west) over Chestnut Ridge, east of
// Morgantown WV. Cut with testdata/cut.go; nothing in it is synthetic.
func fixture(t *testing.T) *Grid {
	t.Helper()
	f, err := os.Open("testdata/chestnut_ridge.dem")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	g, err := ReadGrid(f)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func TestGeometry(t *testing.T) {
	// One degree of latitude on a 6371 km sphere: π/180 · 6 371 000 = 111 194.9 m.
	if d := HaversineM(39, -80, 40, -80); math.Abs(d-111194.9) > 0.5 {
		t.Errorf("1° of latitude = %.1f m, want 111194.9", d)
	}
	// A quarter of the equator: π/2 · R = 10 007 543 m.
	if d := HaversineM(0, 0, 0, 90); math.Abs(d-10007543) > 1 {
		t.Errorf("quarter equator = %.0f m", d)
	}
	// Great-circle midpoints that can be worked by hand.
	if la, lo := Interpolate(0, 0, 0, 90, 0.5); math.Abs(la) > 1e-9 || math.Abs(lo-45) > 1e-9 {
		t.Errorf("equator midpoint %v,%v", la, lo)
	}
	if la, lo := Interpolate(0, 0, 90, 0, 0.5); math.Abs(la-45) > 1e-9 || math.Abs(lo) > 1e-9 {
		t.Errorf("meridian midpoint %v,%v", la, lo)
	}
	// Between two points at 40°N the great circle bulges poleward of the
	// parallel: at the midpoint of 40N 0E → 40N 20E, tan φ = tan 40° / cos 10°.
	la, _ := Interpolate(40, 0, 40, 20, 0.5)
	if want := math.Atan(math.Tan(40*math.Pi/180)/math.Cos(10*math.Pi/180)) * 180 / math.Pi; math.Abs(la-want) > 1e-9 {
		t.Errorf("40N midpoint lat %.6f, want %.6f", la, want)
	}
}

func TestGridRoundTrip(t *testing.T) {
	g := fixture(t)
	var buf bytes.Buffer
	if err := WriteGrid(&buf, g); err != nil {
		t.Fatal(err)
	}
	g2, err := ReadGrid(&buf)
	if err != nil || g2.W != g.W || g2.H != g.H || g2.M[100] != g.M[100] {
		t.Fatalf("round trip: %v", err)
	}
}

func TestFixtureAgainstUSGS(t *testing.T) {
	e := GridElevator{fixture(t)}
	// Reference heights from the USGS 3DEP point query service
	// (epqs.nationalmap.gov, 2026-10-24). The z11 tiles are ~58 m pixels of
	// the same 3DEP data, so they agree to within a few metres here.
	for _, c := range []struct {
		lat, lon, usgs float64
		what           string
	}{
		{39.66601, -79.85966, 263.3, "Cheat Lake"},
		{39.66602, -79.77322, 720.8, "Chestnut Ridge crest"},
		{39.666, -79.880, 339.0, "west end"},
		{39.666, -79.730, 572.0, "east end, on the plateau"},
	} {
		got, err := e.Elevation(context.Background(), c.lat, c.lon)
		if err != nil {
			t.Fatal(err)
		}
		if math.Abs(got-c.usgs) > 10 {
			t.Errorf("%s: DEM %.0f m, USGS %.1f m", c.what, got, c.usgs)
		}
	}
	if _, err := e.Elevation(context.Background(), 39.7, -79.8); err == nil {
		t.Error("a point off the fixture must fail, not read as sea level")
	}
}

func TestProfile(t *testing.T) {
	e := GridElevator{fixture(t)}
	p, err := Profile(context.Background(), e, 39.666, -79.880, 39.666, -79.730, 60)
	if err != nil {
		t.Fatal(err)
	}
	if len(p) != 60 || p[0].DistM != 0 || math.Abs(p[59].DistM-12840) > 5 {
		t.Fatalf("profile: %d samples, %.0f m long", len(p), p[len(p)-1].DistM)
	}
	lo, hi := math.Inf(1), math.Inf(-1)
	for _, s := range p {
		lo, hi = min(lo, s.GroundM), max(hi, s.GroundM)
	}
	if lo > 280 || hi < 700 {
		t.Errorf("profile spans %.0f–%.0f m; the lake is ~265 m and the ridge ~720 m", lo, hi)
	}
	// A path running off the fixture fails whole rather than half-filled.
	if _, err := Profile(context.Background(), e, 39.666, -79.880, 40.44, -79.70, 30); err == nil {
		t.Error("profile past the data should fail")
	}
}

func TestOfflineMissingTile(t *testing.T) {
	d := New(t.TempDir())
	d.Offline = true
	if _, err := d.Elevation(context.Background(), 39.7, -80.00); !errors.Is(err, ErrNotCached) {
		t.Errorf("offline with an empty cache: %v, want ErrNotCached", err)
	}
	have, need := d.Covered(39.6, -80.2, 39.8, -79.9)
	if have != 0 || need == 0 {
		t.Errorf("covered %d/%d", have, need)
	}
}
