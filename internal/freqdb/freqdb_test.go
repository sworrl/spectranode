package freqdb

import (
	"path/filepath"
	"testing"
	"time"
)

func TestSearchAndNearest(t *testing.T) {
	db := New()
	db.Replace(SrcPlans, ChannelPlans(), SourceInfo{})
	db.Replace(SrcNWR, []Signal{
		{ID: "nws_nwr:WXJ64", FreqHz: 162_550_000, Mode: "NFM", Category: CatNWR, Callsign: "WXJ64", Lat: 40.0, Lon: -80.0, HasLoc: true, Source: SrcNWR},
		{ID: "nws_nwr:FAR", FreqHz: 162_550_000, Mode: "NFM", Category: CatNWR, Callsign: "FAR", Lat: 45.0, Lon: -90.0, HasLoc: true, Source: SrcNWR},
	}, SourceInfo{})
	hits := db.Search(Query{Lat: 39.7, Lon: -80.00, RadiusKm: 100, Categories: []string{CatNWR}})
	for _, h := range hits {
		if h.Callsign == "FAR" {
			t.Fatal("radius filter let a distant transmitter through")
		}
	}
	m, ok := db.Nearest(162_551_000, 5_000, 39.7, -80.00)
	if !ok || m.Callsign != "WXJ64" {
		t.Fatalf("nearest: %+v", m)
	}
	if got := db.Search(Query{MinHz: 26_000_000, MaxHz: 28_000_000, Categories: []string{CatCB}}); len(got) != 40 {
		t.Errorf("CB channels: %d", len(got))
	}
	path := filepath.Join(t.TempDir(), "db.json.gz")
	if err := db.Save(path); err != nil {
		t.Fatal(err)
	}
	db2, err := Load(path)
	if err != nil || db2.Stats(R820T).Total != db.Stats(R820T).Total {
		t.Fatalf("round trip: %v", err)
	}
}

func TestRepeaterBookRow(t *testing.T) {
	// Field names as RepeaterBook's export documents them.
	r := map[string]any{"State ID": "54", "Rptr ID": "123", "Frequency": "146.94000", "Input Freq": "146.34000", "PL": "103.5",
		"Callsign": "W8ZQ", "Nearest City": "Wheeling", "State": "West Virginia", "Lat": "40.06", "Long": "-80.72",
		"Operational Status": "On-air", "FM Analog": "Yes", "DMR": "No"}
	s, ok := repeaterSignal(r, time.Now())
	if !ok || s.FreqHz != 146_940_000 || s.OffsetHz != -600_000 || s.Tone != "103.5" || !s.HasLoc {
		t.Fatalf("%+v", s)
	}
}
