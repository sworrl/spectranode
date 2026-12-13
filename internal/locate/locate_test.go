package locate

import (
	"math"
	"math/rand"
	"testing"
)

// A meter at a known spot, heard from a drive past it with 6 dB of
// shadowing: the 95% ellipse should hold the truth, and the error should
// be well under the ellipse.
func TestFitDrive(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	tx := [2]float64{40.4406, -79.9959}
	kx := earthM * math.Cos(tx[0]*math.Pi/180) * math.Pi / 180
	ky := earthM * math.Pi / 180
	hit := 0
	for trial := 0; trial < 50; trial++ {
		var obs []Obs
		for i := 0; i < 60; i++ {
			// a road 150 m south of the meter, 1 km long
			ex, ny := -500+float64(i)*1000/59, -150.0
			d := math.Hypot(ex, ny)
			obs = append(obs, Obs{Lat: tx[0] + ny/ky, Lon: tx[1] + ex/kx, RSSI: -20 - 30*math.Log10(d) + 6*rng.NormFloat64(), Dev: "A"})
		}
		e, err := Fit(obs, DefaultOptions())
		if err != nil {
			t.Fatal(err)
		}
		dx, dy := (e.Lon-tx[1])*kx, (e.Lat-tx[0])*ky
		// inside the 95% ellipse?
		th := (90 - e.AxisDeg) * math.Pi / 180
		u := dx*math.Cos(th) + dy*math.Sin(th)
		v := -dx*math.Sin(th) + dy*math.Cos(th)
		if (u/e.SemiMajorM)*(u/e.SemiMajorM)+(v/e.SemiMinorM)*(v/e.SemiMinorM) <= 1 {
			hit++
		}
		if trial == 0 {
			t.Logf("error %.0f m, ellipse %.0f × %.0f m at %.0f°, σ %.1f dB", math.Hypot(dx, dy), e.SemiMajorM, e.SemiMinorM, e.AxisDeg, e.SigmaDB)
		}
	}
	if hit < 45 { // 95% nominal
		t.Errorf("truth inside the 95%% ellipse in %d/50 trials", hit)
	}
	t.Logf("truth inside the 95%% ellipse in %d/50 trials", hit)
}

func TestFitOneSpot(t *testing.T) {
	var obs []Obs
	for i := 0; i < 40; i++ {
		obs = append(obs, Obs{Lat: 40.4406, Lon: -79.9959, RSSI: -60 + float64(i%5), Dev: "A"})
	}
	if _, err := Fit(obs, DefaultOptions()); err != ErrGeometry {
		t.Errorf("one spot: err %v, want ErrGeometry", err)
	}
}

// A drive that turns the corner pins the meter to one side.
func TestFitCorner(t *testing.T) {
	rng := rand.New(rand.NewSource(9))
	tx := [2]float64{40.4406, -79.9959}
	kx := earthM * math.Cos(tx[0]*math.Pi/180) * math.Pi / 180
	ky := earthM * math.Pi / 180
	var obs []Obs
	for i := 0; i < 40; i++ {
		ex, ny := -500+float64(i)*600/39, -150.0 // east along a road south of it
		if i >= 20 {
			ex, ny = 100, -150+float64(i-20)*500/19 // then north past its east side
		}
		d := math.Hypot(ex, ny)
		obs = append(obs, Obs{Lat: tx[0] + ny/ky, Lon: tx[1] + ex/kx, RSSI: -20 - 30*math.Log10(d) + 6*rng.NormFloat64(), Dev: "A"})
	}
	e, err := Fit(obs, DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	errM := math.Hypot((e.Lon-tx[1])*kx, (e.Lat-tx[0])*ky)
	t.Logf("corner: error %.0f m, ellipse %.0f × %.0f m", errM, e.SemiMajorM, e.SemiMinorM)
	if errM > e.SemiMajorM {
		t.Errorf("corner drive: error %.0f m outside the %.0f m ellipse", errM, e.SemiMajorM)
	}
}
