package trip

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sworrl/spectranode/internal/freqdb"
	"github.com/sworrl/spectranode/internal/repeaters"
)

// Real HearHam rows around the station (hearham.com/api/repeaters/v1,
// 2026-10-24), descriptions trimmed.
const hearHamRows = `[
{"id": 6596, "callsign": "W8CUL", "latitude": 39.64611, "longitude": -79.97329, "city": "Morgantown, West Virginia", "group": "DMR", "internet_node": "310796", "mode": "DMR", "encode": "CC1", "decode": "", "frequency": 440637500, "offset": 5000000, "description": "Network: BrandMeister\n", "power": "unknown", "operational": 1, "restriction": ""},
{"id": 6800, "callsign": "KB3CXQ", "latitude": 39.289320000000004, "longitude": -79.57071, "city": "Aurora, WV USA", "group": "IRLP", "internet_node": "8051", "mode": "FM", "encode": "103.5", "decode": "103.5", "frequency": 146410000, "offset": 0, "description": "Internet-connected IRLP node owned by KB3CXQ.", "power": "unknown", "operational": 0, "restriction": ""},
{"id": 8650, "callsign": "W3KKC", "latitude": 39.787119, "longitude": -79.180958, "city": "Mount Davis PA", "group": "Allstar", "internet_node": "41545", "mode": "FM", "encode": "123.0", "decode": "", "frequency": 146760000, "offset": -600000, "description": "Allstar node 41545.", "power": "unknown", "operational": 1, "restriction": ""},
{"id": 24894, "callsign": "KD8FDD", "latitude": 39.405132, "longitude": -80.071689, "city": "Grafton, WV", "group": "Allstar", "internet_node": "65861", "mode": "FM", "encode": "123.0", "decode": "", "frequency": 147330000, "offset": 0, "description": "Allstar node 65861.", "power": "unknown", "operational": 1, "restriction": ""},
{"id": 24927, "callsign": "KD8FDD", "latitude": 39.405132, "longitude": -80.071689, "city": "Grafton, WV", "group": "Allstar", "internet_node": "687781", "mode": "FM", "encode": "123.0", "decode": "", "frequency": 441775000, "offset": -5000000, "description": "Allstar node 687781.", "power": "unknown", "operational": 1, "restriction": ""}
]`

// NOAA Weather Radio transmitters from the NWS station list (same date).
var nwr = []freqdb.Signal{
	{ID: "nws_nwr:KWN35", FreqHz: 162_475_000, Mode: "NFM", Category: freqdb.CatNWR, Callsign: "KWN35", City: "Harmony Grove", State: "WV", Lat: 39.6084, Lon: -79.9878, HasLoc: true, Status: "NORMAL", Source: freqdb.SrcNWR},
	{ID: "nws_nwr:KWN36", FreqHz: 162_500_000, Mode: "NFM", Category: freqdb.CatNWR, Callsign: "KWN36", City: "Terra Alta", State: "WV", Lat: 39.510611, Lon: -79.533139, HasLoc: true, Status: "NORMAL", Source: freqdb.SrcNWR},
	{ID: "nws_nwr:KXI73", FreqHz: 162_450_000, Mode: "NFM", Category: freqdb.CatNWR, Callsign: "KXI73", City: "Thomas", State: "WV", Lat: 39.1456, Lon: -79.5766, HasLoc: true, Status: "NORMAL", Source: freqdb.SrcNWR},
}

func planner(t *testing.T) *Planner {
	t.Helper()
	dir := t.TempDir()
	raw := filepath.Join(dir, "raw")
	os.MkdirAll(filepath.Join(raw, "hearham"), 0o755)
	if err := os.WriteFile(filepath.Join(raw, "hearham", "repeaters_v1.json"), []byte(hearHamRows), 0o644); err != nil {
		t.Fatal(err)
	}
	f := repeaters.Fetcher{CacheDir: raw, Offline: true}
	rows, info, err := f.HearHam(context.Background())
	if err != nil || len(rows) != 5 {
		t.Fatalf("hearham import: %v, %d rows", err, len(rows))
	}
	st, _ := repeaters.Open(filepath.Join(dir, "r.json.gz"))
	st.Replace(repeaters.SrcHearHam, rows, info)
	return &Planner{Repeaters: st, NWR: func() []freqdb.Signal { return nwr }}
}

func TestPlanHome(t *testing.T) {
	p := planner(t)
	req := Request{Area: Area{Center: []float64{39.6295, -79.9559}, RadiusKm: 100}, Radio: Radio{Family: "baofeng", Model: "UV-5R"}}
	plan, err := p.Plan(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range plan.Channels {
		got = append(got, c.Name)
		if len(c.Name) > 7 {
			t.Errorf("name %q longer than the UV-5R's 7", c.Name)
		}
	}
	// No terrain model here: reach is unknown, so repeaters go by distance.
	want := []string{"KD8FDD", "KD8FDD7", "W3KKC", "SPX 146", "SPX 446", "KWN35", "KWN36", "KXI73"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("channels %v, want %v", got, want)
	}
	c := plan.Channels[1]
	if c.RxHz != 441_775_000 || c.TxHz != 436_775_000 || c.Duplex != "-" || c.OffsetHz != 5_000_000 || c.ToneMode != "Tone" || c.CTCSSTx != 123 || c.CTCSSRx != 0 || c.Mode != "FM" {
		t.Errorf("KD8FDD 70 cm: %+v", c)
	}
	if r := c.Why.Reach; r == nil || r.Status != "unknown" || !strings.Contains(r.Reason, "terrain") {
		t.Errorf("reach without a DEM must be unknown: %+v", r)
	}
	// 147.330 listed with no offset: programmed as listed, and flagged.
	if c := plan.Channels[0]; c.Duplex != "" || !strings.Contains(strings.Join(c.Why.Notes, " "), "missing the offset") {
		t.Errorf("KD8FDD 2 m: %+v", c)
	}
	for _, c := range plan.Channels[5:] {
		if c.Kind != "noaa" || c.Duplex != "off" || c.TxHz != 0 {
			t.Errorf("NOAA channel must be receive-only: %+v", c)
		}
	}
	if plan.SkipCount["digital only (DMR): not programmable on UV-5R"] != 1 || plan.SkipCount["off the air (per source)"] != 1 {
		t.Errorf("skips %v", plan.SkipCount)
	}
	again, _ := p.Plan(context.Background(), req)
	if !reflect.DeepEqual(plan, again) {
		t.Error("the same request gave a different plan")
	}
}

func TestPlanSlotsAndRoute(t *testing.T) {
	p := planner(t)
	// Five slots, five extras: the extras may take at most half (2), the
	// repeaters get 3, and the NOAA channels that do not fit are reported.
	plan, err := p.Plan(context.Background(), Request{Area: Area{Center: []float64{39.6295, -79.9559}, RadiusKm: 100},
		Radio: Radio{Model: "UV-5R"}, Prefs: Prefs{MaxChannels: 5}})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Channels) != 5 || plan.Channels[3].Name != "SPX 146" || len(plan.Notes) == 0 || !strings.Contains(strings.Join(plan.Notes, " "), "no slots left") {
		t.Errorf("5 slots: %d channels, notes %v", len(plan.Channels), plan.Notes)
	}
	// Morgantown to Grafton along US-119 (two points), 15 km corridor,
	// ordered by where each repeater comes along it: Mount Davis is 76 km
	// east of the line and drops out.
	plan, err = p.Plan(context.Background(), Request{Area: Area{Route: [][]float64{{39.6295, -79.9559}, {39.3409, -80.0206}}, CorridorKm: 15},
		Radio: Radio{Model: "UV-5R"}, Prefs: Prefs{Sort: "along_route", IncludeNOAA: new(bool), IncludeSimplex: new(bool)}})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Channels) != 2 || plan.Channels[0].Name != "KD8FDD" || plan.Channels[0].Why.AlongKm == nil {
		t.Fatalf("route plan: %+v", plan.Channels)
	}
	if a := *plan.Channels[0].Why.AlongKm; a < 25 || a > 35 {
		t.Errorf("Grafton is ~%.0f km along a Morgantown–Grafton route", a)
	}
}

func TestPlanRejects(t *testing.T) {
	p := planner(t)
	for _, req := range []Request{
		{Area: Area{Center: []float64{39.7, -80}, RadiusKm: 50, State: "WV"}, Radio: Radio{Model: "UV-5R"}},
		{Area: Area{Center: []float64{39.7, -80}, RadiusKm: 50}, Radio: Radio{Model: "IC-705"}},
		{Area: Area{Center: []float64{39.7, -80}, RadiusKm: 50}, Radio: Radio{Model: "UV-5R"}, Prefs: Prefs{Modes: []string{"DMR"}}},
		{Area: Area{Center: []float64{39.7, -80}, RadiusKm: 50}, Radio: Radio{Model: "UV-5R"}, Prefs: Prefs{Sort: "along_route"}},
	} {
		if _, err := p.Plan(context.Background(), req); err == nil {
			t.Errorf("accepted %+v", req)
		}
	}
}
