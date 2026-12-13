package js8

import (
	"math"
	"testing"
)

// Frame captured shape from JS8Call's mainwindow.cpp sendNetworkMessage.
const directed = `{"params":{"CMD":" MSG","DIAL":7078000,"EXTRA":"","FREQ":7079500,"FROM":"KN4CRD","GRID":" EM73","OFFSET":1500,"SNR":-12,"SPEED":0,"TDRIFT":0.2,"TEXT":"KN4CRD: @GHOSTNET MSG CHECKING IN ♢ ","TO":"@GHOSTNET","UTC":1729600000000,"_ID":-1},"type":"RX.DIRECTED","value":"KN4CRD: @GHOSTNET MSG CHECKING IN ♢ "}`

func TestDirected(t *testing.T) {
	m, err := Parse([]byte(directed))
	if err != nil {
		t.Fatal(err)
	}
	d, ok := m.Directed()
	if !ok {
		t.Fatal("not directed")
	}
	if d.From != "KN4CRD" || d.To != "@GHOSTNET" || !d.Group || d.Cmd != "MSG" {
		t.Errorf("got %+v", d)
	}
	if d.SNR != -12 || d.FreqHz != 7079500 || d.OffsetHz != 1500 {
		t.Errorf("rf = %+v", d.RF)
	}
	if d.Position == nil || d.Position.Grid != "EM73" {
		t.Fatalf("position = %+v", d.Position)
	}
	if d.Time.UnixMilli() != 1729600000000 {
		t.Errorf("time = %s", d.Time)
	}
}

func TestGridToLatLon(t *testing.T) {
	for _, tc := range []struct {
		grid     string
		lat, lon float64
	}{
		{"EM73", 33.5, -85},
		{"FN31pr", 41.729, -72.708}, // ARRL HQ, Newington CT
		{"JO65ha", 55.021, 12.625},
		{"FN31pr44", 41.7375, -72.7125},
	} {
		lat, lon, err := GridToLatLon(tc.grid)
		if err != nil {
			t.Fatalf("%s: %v", tc.grid, err)
		}
		if math.Abs(lat-tc.lat) > 0.03 || math.Abs(lon-tc.lon) > 0.05 {
			t.Errorf("%s = %.4f,%.4f want %.4f,%.4f", tc.grid, lat, lon, tc.lat, tc.lon)
		}
	}
	for _, bad := range []string{"", "ZZ00", "EM7", "EM73zz"} {
		if _, _, err := GridToLatLon(bad); err == nil {
			t.Errorf("%q: expected error", bad)
		}
	}
}
