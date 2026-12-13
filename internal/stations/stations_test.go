package stations

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Real list=4 lines from the FCC files the station cached on 2026-10-22.
const (
	fixFM = `|KDKA-FM     |93.7  MHz |FM |229 |ND  |H                   |B  |-  |LIC    |PITTSBURGH               |PA |US |BMLH-20110302AAR    |41.    kW |41.    kW |167.0   |167.0   |20350      |N |40 |26 |28.2  |W |80  |1  |31.2  |AUDACY LICENSE, LLC                                                         |   0.00 km |   0.00 mi |  0.00 deg |485.   m|485.0  m|-         |-       |1033386 |       m|201103021 |f8cfb8b441fb43458bdbc1b6063ebeb7   |ac041892b8e949ed9506c1b6063ebeb7   |
|WCLG-FM     |100.1 MHz |FM |261 |ND  |H                   |A  |-  |LIC    |MORGANTOWN               |WV |US |0000187048          |6.     kW |6.     kW |91.0    |91.0    |6553       |N |39 |37 |40    |W |79  |58 |10    |AJG CORPORATION                                                             |   0.00 km |   0.00 mi |  0.00 deg |464.   m|464.0  m|-         |-       |1035256 |       m|187048    |25076f91801fe91a01802e23c64804f3   |25076f91801fe91a01802e23c6ee04fa   |
|WVAQ        |101.9 MHz |FM |270 |ND  |H                   |B  |-  |LIC    |MORGANTOWN               |WV |US |BLH-19810417AI      |50.    kW |50.    kW |152.0   |152.0   |71677      |N |39 |36 |30.2  |W |79  |59 |6.2   |WEST VIRGINIA RADIO CORPORATION                                             |   0.00 km |   0.00 mi |  0.00 deg |535.   m|535.0  m|-         |-       |-       |       m|198104170 |c84df8d987ed4d588081c1b6063ebeb7   |785dd1d1bb1d4523bbe2c1b6063ebeb7   |
`
	fixFX = `|W221DR      |92.1  MHz |FX |221 |DA  |                    |D  |-  |LIC    |MORGANTOWN               |WV |US |BLFT-20170123FKZ    |0.24   kW |0.24   kW |0.0     |0.0     |139879     |N |39 |36 |26.7  |W |79  |59 |1.4   |AJG CORPORATION                                                             |   0.00 km |   0.00 mi |  0.00 deg |494.   m|494.0  m|-         |0.      |1034409 |       m|201701237 |560e9e74067541a48f5fc1b6063ebeb7   |ac02aea7d7c44aa3a523c1b6063ebeb7   |
|W237FP      |95.3  MHz |FX |237 |DA  |                    |D  |-  |LIC    |MORGANTOWN               |WV |US |0000268674          |0.25   kW |0.25   kW |0.0     |0.0     |76086      |N |39 |32 |44.3  |W |79  |55 |57.2  |LHTC MEDIA OF WEST VIRGINIA, INC.                                           |   0.00 km |   0.00 mi |  0.00 deg |519.5  m|519.5  m|-         |0.      |-       |       m|268674    |25076ff395b07bd80195dd14e0390c1d   |25076ff395b07bd80195dd14e29f0c24   |
`
	fixFL = `|WTSQ-LP     |88.1  MHz |FL |201 |ND  |                    |LP1|-  |LIC    |CHARLESTON               |WV |US |0000203545          |0.1    kW |0.1    kW |-27.0   |-27.0   |194844     |N |38 |20 |59.8  |W |81  |37 |58.6  |MASQUE INFORMED                                                             |   0.00 km |   0.00 mi |  0.00 deg |250.   m|250.0  m|-         |-       |-       |       m|203545    |25076ff384355af0018476f6633b2557   |25076ff384355af0018476f66395255e   |
`
	fixAM = `|KDKA        |1020  kHz |AM |    |UNL |Unlimited           |A  |A  |LIC    |PITTSBURGH               |PA |US |BL-19950214AB          |50.0   kW |           |H       |-       |25443      |N |40 |33 |33.2  |W |79  |57 |10.2  |AUDACY LICENSE, LLC                                                         |   0.00 km |   0.00 mi |  0.00 deg |206451    |2ca6de49f7a94e9e8a4ac1b6063ebeb7   |cb411fb754074bbebaa1c1b6063ebeb7   |
|WAJR        |1440  kHz |AM |    |NIG |Nighttime           |B  |B  |LIC    |MORGANTOWN               |WV |US |BL-12666               |0.5    kW |Directional|A       |-       |71671      |N |39 |40 |34.3  |W |80  |0  |11.2  |WEST VIRGINIA RADIO CORPORATION                                             |   0.00 km |   0.00 mi |  0.00 deg |419745    |d95db10e9c3b4b3098b9c1b6063ebeb7   |a0d7a64f025a43cda9f0c1b6063ebeb7   |
|WAJR        |1440  kHz |AM |    |DAY |Daytime             |B  |B  |LIC    |MORGANTOWN               |WV |US |BL-12666               |5.0    kW |Directional|A       |-       |71671      |N |39 |40 |34.3  |W |80  |0  |11.2  |WEST VIRGINIA RADIO CORPORATION                                             |   0.00 km |   0.00 mi |  0.00 deg |419745    |d95db10e9c3b4b3098b9c1b6063ebeb7   |0e445f778a9840dda51dc1b6063ebeb7   |
|KYW         |1060  kHz |AM |    |UNL |Unlimited           |A  |-  |LIC    |PHILADELPHIA             |PA |US |BMML-20111020AHT       |50.0   kW |Directional|A       |-       |25441      |N |40 |6  |12.4  |W |75  |14 |54.6  |AUDACY LICENSE, LLC                                                         |   0.00 km |   0.00 mi |  0.00 deg |1455707   |7a3485c536a0418eb00dc1b6063ebeb7   |99eea2bc7f5145ba8ed1c1b6063ebeb7   |
`
)

// The receive position the station runs at.
const rxLat, rxLon = 39.6800, -80.0400

func fixtureDir(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	for name, body := range map[string]string{"fm.txt": fixFM, "FX.txt": fixFX, "FL.txt": fixFL, "am.txt": fixAM} {
		if err := os.WriteFile(filepath.Join(d, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

func fixture(t *testing.T) *Catalogue {
	t.Helper()
	c, err := Build(context.Background(), Options{FCCDir: fixtureDir(t)})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestPI(t *testing.T) {
	cases := []struct {
		call string
		pi   uint16
	}{
		// Captured off air: redsea's test suite decodes these real RDS
		// Spy logs (walczakp/rds-spy-logs, USA/4569 and USA/16C6) to these
		// calls (redsea test/components-hex.cc, "Callsign").
		{"KUFX", 0x4569},
		{"KCOS", 0x16C6},
		// The ends of the NRSC-4-B ranges: K 0x1000-0x54A7, W 0x54A8-0x994F.
		{"KAAA", 0xAFA1}, // 0x1000 is P1 0 0 0, so it goes out as A F A P1
		{"KZZZ", 0x54A7},
		{"WAAA", 0x54A8},
		{"WZZZ", 0x994F},
		// WVAQ 101.9 Morgantown: 21672 + 21*676 + 0*26 + 16 = 35884.
		{"WVAQ", 0x8C2C},
		{"KDKA-FM", 0x18F0}, // 4096 + 3*676 + 10*26 + 0 = 6384
		// NRSC-4-B Table D.7 three-letter calls (redsea's table).
		{"KYW", 0x996B},
		{"WHO", 0x9978},
		{"KDKA", 0x18F0},
		// Zero nibbles, rearranged behind an A (D.7):
		{"KAHX", 0xA1CD}, // 0x10CD: P1 0 P3 P4 -> A P1 P3 P4
		{"KAJW", 0xAF11}, // 0x1100: P1 P2 0 0 -> A F P1 P2
		{"KGBO", 0xAFA2}, // 0x2000: P1 0 0 0 -> A F A P1
	}
	for _, c := range cases {
		got, ok := PIFromCall(c.call)
		if !ok || got != c.pi {
			t.Errorf("PIFromCall(%s) = %04X %v, want %04X", c.call, got, ok, c.pi)
			continue
		}
		back, ok := CallFromPI(c.pi)
		if !ok || back != BaseCall(c.call) {
			t.Errorf("CallFromPI(%04X) = %q %v, want %s", c.pi, back, ok, BaseCall(c.call))
		}
	}
	if n, ok := CallFromPI(0xB001); !ok || n != "NPR-1" {
		t.Errorf("0xB001 = %q", n)
	}
	for _, bad := range []string{"W221DR", "CBC", "XEW", "K2", "WABCD"} {
		if _, ok := PIFromCall(bad); ok {
			t.Errorf("PIFromCall(%s) should be false", bad)
		}
	}
	// Every 4-letter call round-trips.
	for v := 0; v < 26*26*26; v += 7 {
		for _, first := range "KW" {
			call := string([]byte{byte(first), byte('A' + v/676), byte('A' + (v/26)%26), byte('A' + v%26)})
			pi, _ := PIFromCall(call)
			if back, ok := CallFromPI(pi); !ok || back != call {
				t.Fatalf("%s -> %04X -> %q", call, pi, back)
			}
		}
	}
}

func TestBuildAndQueries(t *testing.T) {
	c := fixture(t)
	if w := c.ByCall("WAJR"); len(w) != 1 || *w[0].ERPkW != 5 {
		t.Errorf("WAJR day and night records should collapse to the day one: %+v", w)
	}
	if c.Len() != 10 {
		t.Fatalf("rows %d", c.Len())
	}
	kinds := map[string]string{}
	for _, s := range c.All() {
		kinds[s.Call] = s.Kind
	}
	if kinds["W221DR"] != "translator" || kinds["WTSQ-LP"] != "low power" || kinds["KDKA"] != "AM" || kinds["WVAQ"] != "full power" {
		t.Errorf("kinds %v", kinds)
	}
	w := c.ByCall("WVAQ")
	if len(w) != 1 || w[0].PI != "8C2C" || w[0].FreqHz != 101_900_000 || *w[0].RCAMSLm != 535 {
		t.Fatalf("WVAQ %+v", w)
	}
	if len(c.ByCall("KDKA")) != 2 {
		t.Errorf("KDKA should find the AM and the FM")
	}

	near := c.Near(rxLat, rxLon, 150, nil, 0)
	if len(near) != 5 { // WVAQ WCLG-FM KDKA-FM W221DR W237FP (WTSQ-LP is ~200 km off)
		t.Fatalf("near %d: %v", len(near), calls(near))
	}
	if near[0].Call != "WVAQ" {
		t.Errorf("best score should be WVAQ: %v", calls(near))
	}
	if near[0].DistanceKm < 5 || near[0].DistanceKm > 15 || near[0].BearingDeg < 130 || near[0].BearingDeg > 160 {
		t.Errorf("WVAQ from rx: %.1f km at %.0f deg", near[0].DistanceKm, near[0].BearingDeg)
	}
	if near[0].Reach.Verdict != VerdictStrong || near[0].Reach.Terrain != TerrainNotAssessed {
		t.Errorf("WVAQ plain reach %+v", near[0].Reach)
	}
	if l, ok := c.AtFrequency(rxLat, rxLon, 101900, 0); !ok || l.Call != "WVAQ" {
		t.Errorf("101.9 -> %v %v", l.Call, ok)
	}
	if l, ok := c.AtFrequency(rxLat, rxLon, 1020, 0); !ok || l.Call != "KDKA" {
		t.Errorf("1020 kHz -> %v %v", l.Call, ok)
	}
	for q, want := range map[string]string{"101.9": "WVAQ", "1019": "WVAQ", "93.7 FM": "KDKA-FM", "wvaq": "WVAQ",
		"1020 AM": "KDKA", "kdka-fm": "KDKA-FM", "philadelphia": "KYW"} {
		got := c.Search(q, rxLat, rxLon, 10)
		if len(got) == 0 || got[0].Call != want {
			t.Errorf("Search(%q) = %v, want %s first", q, calls(got), want)
		}
	}
	if got := c.ByPI(0x8C2C, rxLat, rxLon); len(got) != 1 || got[0].Call != "WVAQ" {
		t.Errorf("ByPI 8C2C = %v", calls(got))
	}

	// JSON shape: the fields the FM API promises.
	b, _ := json.Marshal(near[0])
	var m map[string]any
	json.Unmarshal(b, &m)
	for _, k := range []string{"call", "service", "kind", "khz", "freq_hz", "class", "city", "state", "licensee", "lat", "lon",
		"erp_kw", "haat_m", "facility_id", "pi", "radio_browser", "distance_km", "bearing_deg", "score", "reach", "heard"} {
		if _, ok := m[k]; !ok {
			t.Errorf("Located JSON lacks %q: %s", k, b)
		}
	}
	r := m["reach"].(map[string]any)
	for _, k := range []string{"verdict", "predicted_dbuv", "terrain", "fresnel", "terrain_loss_db"} {
		if _, ok := r[k]; !ok {
			t.Errorf("reach JSON lacks %q", k)
		}
	}

	p := filepath.Join(t.TempDir(), "catalogue.json.gz")
	if err := c.Save(p); err != nil {
		t.Fatal(err)
	}
	c2, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if c2.Len() != c.Len() || len(c2.Near(rxLat, rxLon, 150, nil, 0)) != 5 || len(c2.Sources()) == 0 {
		t.Errorf("reload lost rows or sources")
	}
}

func calls(l []Located) []string {
	var out []string
	for _, x := range l {
		out = append(out, x.Call)
	}
	return out
}

func TestParseSearchFrequency(t *testing.T) {
	for q, want := range map[string]int{"94.5": 94500, "94.5 FM": 94500, "945": 94500, "94.5MHz": 94500, "76.3": 76300, "763": 76300} {
		if got, ok := ParseSearchFrequencyKHz(q); !ok || got != want {
			t.Errorf("%q = %d %v", q, got, ok)
		}
	}
	for _, q := range []string{"1170", "WVAQ", "50", "108.5"} {
		if _, ok := ParseSearchFrequencyKHz(q); ok {
			t.Errorf("%q should not parse", q)
		}
	}
}

// ---------------------------------------------------------------- wikitext / formats

// A lead section shaped like the real WVAQ article's.
const wvaqLead = `{{Short description|Radio station in Morgantown, West Virginia}}
{{Infobox radio station
| name = WVAQ
| image = WVAQ logo.png
| city = [[Morgantown, West Virginia]]
| frequency = 101.9 [[Megahertz|MHz]]
| branding = 101.9 WVAQ
| format = [[Contemporary hit radio|Top 40 (CHR)]]<ref>{{cite web|url=http://x|title=y}}</ref>
| translators = {{ubl|W221DR 92.1 ([[WCLG-FM]] HD2)|W290XY 105.9 (Fairmont)}}
| owner = West Virginia Radio Corporation
| sister_stations = [[WAJR]], [[WKKW]]
}}
'''WVAQ''' is a radio station...`

func TestInfoboxParse(t *testing.T) {
	bx := infoboxes(wvaqLead)
	if len(bx) != 1 || bx[0].Kind != "station" {
		t.Fatalf("infoboxes %+v", bx)
	}
	f := bx[0].Fields
	if got := formatOf(f); got != "Top 40 (CHR)" {
		t.Errorf("format %q", got)
	}
	if !freqMatch(f, "FM", []int{101900}) || freqMatch(f, "FM", []int{100100}) {
		t.Errorf("freqMatch")
	}
	if !nameMatch(f, "WVAQ", "FM") || nameMatch(f, "WVAQ", "AM") {
		t.Errorf("nameMatch")
	}
	rc := relayedCalls(f)
	if !rc["W290XY"] || rc["W221DR"] {
		t.Errorf("relayed %v (W221DR relays an HD2 and must be dropped)", rc)
	}
	if g := GenreOf("Top 40 (CHR)"); g != "Top 40" {
		t.Errorf("genre %q", g)
	}
	for in, want := range map[string]string{
		"Classic rock": "Classic Rock", "News/talk/sports": "News/Talk", "Sports/talk": "Sports",
		"Adult contemporary Christian": "Christian", "Regional Mexican": "Spanish", "Public radio, News/Talk, Classical": "Public Radio",
		"Country": "Country", "Hot adult contemporary": "Hot AC", "Weather": "Other",
	} {
		if g := GenreOf(in); g != want {
			t.Errorf("GenreOf(%q) = %q, want %q", in, g, want)
		}
	}
	if v := variants("WCLG-FM", "FM", "US"); strings.Join(v, ",") != "WCLG-FM,WCLG,WCLG (FM)" {
		t.Errorf("variants %v", v)
	}
	if v := variants("KDKA", "AM", "US"); strings.Join(v, ",") != "KDKA,KDKA (AM)" {
		t.Errorf("variants %v", v)
	}
	if caCall("CHRI-FM1") != "CHRI-FM-1" || caCall("CBEEFM") != "CBEE-FM" || caCall("CBON23") != "CBON-FM-23" {
		t.Errorf("caCall")
	}
	toks := callTokens("relays WCLG-FM-2, KDKA and xWVAQ and WHO", alnumAny)
	var got []string
	for _, m := range toks {
		got = append(got, "relays WCLG-FM-2, KDKA and xWVAQ and WHO"[m[0]:m[1]])
	}
	if strings.Join(got, ",") != "WCLG-FM-2,KDKA,WHO" {
		t.Errorf("callTokens %v", got)
	}
	if s := stripMarkup("[[Album-oriented rock|AOR]]<br/>{{nowrap|Classic hits}}{{efn|x}}"); s != "AOR, Classic hits" {
		t.Errorf("stripMarkup %q", s)
	}
}

func TestFormatsFromCache(t *testing.T) {
	dir := fixtureDir(t)
	cacheDir := t.TempDir()
	s := func(v string) *string { return &v }
	wc := &wikiCache{
		Titles: map[string][2]*string{
			"WVAQ":    {s("WVAQ"), nil},
			"W290XY":  {nil, nil},
			"WCLG-FM": {s("WCLG-FM"), nil},
			"W221DR":  {s("WCLG-FM"), nil}, // a translator redirecting to its parent
			"KDKA":    {s("KDKA (AM)"), nil},
		},
		Pages: map[string][]Infobox{
			"WVAQ":      infoboxes(wvaqLead),
			"WCLG-FM":   {{Kind: "station", Fields: map[string]string{"frequency": "100.1 MHz", "format": "[[Active rock]]", "subchannels": ""}}},
			"KDKA (AM)": {{Kind: "station", Fields: map[string]string{"frequency": "1020 [[kHz]]", "format": "[[News radio|News]]"}}},
		},
		Full: map[string][]string{}, Links: map[string]string{},
	}
	if err := writeGzJSON(filepath.Join(cacheDir, FormatsCacheFile), wc); err != nil {
		t.Fatal(err)
	}
	c, err := Build(context.Background(), Options{FCCDir: dir, CacheDir: cacheDir, Offline: true, SkipRadioBrowser: true})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][3]string{
		"WVAQ":    {"Top 40 (CHR)", "Top 40", "WVAQ"},
		"WCLG-FM": {"Active rock", "Rock", "WCLG-FM"},
		"W221DR":  {"Active rock", "Rock", "WCLG-FM"},
		"KDKA":    {"News", "News/Talk", "KDKA (AM)"},
	}
	for _, st := range c.All() {
		w, ok := want[st.Call]
		got := [3]string{st.Format, st.Genre, st.FormatSource}
		if ok && got != w {
			t.Errorf("%s %s: %v, want %v (%s)", st.Call, st.Service, got, w, st.FormatHow)
		}
		if !ok && st.Format != "" {
			t.Errorf("%s should have no format, has %q", st.Call, st.Format)
		}
	}
	// KDKA-FM must not inherit the AM's article: the variant "KDKA" is
	// for the FM's second try, and the AM page fails the band check.
	for _, st := range c.ByCall("KDKA-FM") {
		if st.Service == "FM" && st.Format != "" {
			t.Errorf("KDKA-FM took %q from %s", st.Format, st.FormatSource)
		}
	}
}

// ---------------------------------------------------------------- radio-browser

func TestRadioBrowserMatch(t *testing.T) {
	c := fixture(t)
	rows := c.All()
	f := func(v float64) *float64 { return &v }
	list := []rbStation{
		{StationUUID: "a", Name: "101.9 WVAQ", URLResolved: "https://s/wvaq", State: "West Virginia", LastCheckOK: 1, Codec: "MP3", Bitrate: 128},
		{StationUUID: "b", Name: "KDKA NewsRadio", URL: "https://s/kdka", State: "Pennsylvania", LastCheckOK: 1},           // AM or FM? no frequency: dropped
		{StationUUID: "c", Name: "93-7 The Fan", Homepage: "https://kdkafm.radio.com/", URL: "https://s/fan", State: "PA"}, // homepage label kdkafm -> KDKA FM
		{StationUUID: "d", Name: "Kiss FM 103.5", URL: "https://s/kiss", State: "Texas"},                                   // no such call here
		{StationUUID: "e", Name: "WCLG Rock", URL: "https://s/wclg", State: "Ohio", GeoLat: f(39.6), GeoLong: f(-79.9)},    // state wrong, but geo fits
		{StationUUID: "g", Name: "WVAQ-HD2 101.9 Classic", URL: "https://s/hd2", State: "WV", LastCheckOK: 1, Votes: 500},  // a subchannel
		{StationUUID: "f", Name: "WVAQ fan stream", URL: "https://s/fake", State: "California", LastCheckOK: 1, Votes: 99}, // state contradicts
	}
	n := matchRadioBrowser(rows, list)
	got := map[string]string{}
	for _, s := range rows {
		if s.RadioBrowser != nil {
			got[s.Call] = s.RadioBrowser.UUID
		}
	}
	want := map[string]string{"WVAQ": "a", "KDKA-FM": "c", "WCLG-FM": "e"}
	if n != len(want) {
		t.Errorf("matched %d: %v", n, got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s -> %q, want %q (all %v)", k, got[k], v, got)
		}
	}
}

// ---------------------------------------------------------------- reach

type flatGround float64

func (f flatGround) Elevation(context.Context, float64, float64) (float64, error) {
	return float64(f), nil
}

// ridge raises a wall of height h between two longitudes.
type ridge struct {
	base, h, lonA, lonB float64
}

func (r ridge) Elevation(_ context.Context, lat, lon float64) (float64, error) {
	if lon > r.lonA && lon < r.lonB {
		return r.base + r.h, nil
	}
	return r.base, nil
}

type noGround struct{}

func (noGround) Elevation(context.Context, float64, float64) (float64, error) {
	return 0, errors.New("terrain tile not cached (offline)")
}

func TestReach(t *testing.T) {
	c := fixture(t)
	wvaq := c.ByCall("WVAQ")[0]
	ctx := context.Background()

	flat := Assess(ctx, flatGround(300), rxLat, rxLon, DefaultRxAGLm, wvaq)
	// Flat ground: only the ground right under a 4 m antenna is near the
	// first zone ("grazing"), costing a few dB at most.
	if flat.Verdict != VerdictStrong || flat.Terrain == "behind a ridge" || flat.TerrainLossDB == nil || *flat.TerrainLossDB > 6 {
		t.Errorf("flat %+v", flat)
	}
	// A 400 m wall halfway: behind a ridge, tens of dB of diffraction.
	wall := Assess(ctx, ridge{300, 400, -80.02, -80.01}, rxLat, rxLon, DefaultRxAGLm, wvaq)
	if wall.Terrain != "behind a ridge" || *wall.TerrainLossDB < 15 || *wall.PredictedDBuV >= *flat.PredictedDBuV {
		t.Errorf("wall %+v", wall)
	}
	if wall.Fresnel == nil || *wall.Fresnel >= 0 {
		t.Errorf("wall fresnel %v", wall.Fresnel)
	}
	none := Assess(ctx, noGround{}, rxLat, rxLon, DefaultRxAGLm, wvaq)
	if none.Terrain != TerrainNoData || none.Verdict == VerdictUnknown || none.Fresnel != nil {
		t.Errorf("no terrain %+v", none)
	}
	if am := Assess(ctx, flatGround(300), rxLat, rxLon, DefaultRxAGLm, c.ByCall("KYW")[0]); am.Verdict != VerdictUnknown {
		t.Errorf("AM should be unknown: %+v", am)
	}
	if VerdictFor(30) != VerdictStrong || VerdictFor(22) != VerdictListenable || VerdictFor(15) != VerdictFringe || VerdictFor(5) != VerdictUnlikely {
		t.Errorf("thresholds")
	}

	// Egli by hand for WVAQ at its distance, plain ground: ERP 50 kW = 77 dBm.
	km := c.Near(rxLat, rxLon, 50, nil, 1)[0].DistanceKm
	egli := 20*math.Log10(101.9) + 40*math.Log10(km) - 20*math.Log10(152) + 76.3 - 10*math.Log10(DefaultRxAGLm)
	want := 10*math.Log10(50e6) - egli + 107
	if p := plainReach(wvaq, km, DefaultRxAGLm, 0); math.Abs(*p.RawDBuV-want) > 0.2 {
		t.Errorf("egli %.1f want %.1f", *p.RawDBuV, want)
	}

	// The cache: profile once, then answer from disk with no terrain at all.
	path := filepath.Join(t.TempDir(), "reach.json.gz")
	rc, _ := OpenReachCache(path)
	st, err := rc.AssessNear(ctx, ridge{300, 400, -80.02, -80.01}, c, rxLat, rxLon, 150, nil)
	if err != nil || st.Profiled != 5 || st.Stations != 5 {
		t.Fatalf("AssessNear %+v %v", st, err)
	}
	rc2, err := OpenReachCache(path)
	if err != nil || rc2.Len() != 5 {
		t.Fatalf("reopen %d %v", rc2.Len(), err)
	}
	c.SetReachCache(rc2)
	got := c.Near(rxLat+0.001, rxLon, 150, nil, 0) // GPS wander inside the rounding
	for _, l := range got {
		if l.Reach.Terrain == TerrainNotAssessed {
			t.Errorf("%s not from the cache", l.Call)
		}
		if l.Call == "WVAQ" && l.Reach.Terrain != "behind a ridge" {
			t.Errorf("WVAQ cached %+v", l.Reach)
		}
	}
	if st, _ := rc2.AssessNear(ctx, noGround{}, c, rxLat, rxLon, 150, nil); st.Cached != 5 {
		t.Errorf("second run should be all cached: %+v", st)
	}
}

func TestCalibration(t *testing.T) {
	c := fixture(t)
	path := filepath.Join(t.TempDir(), CalibrationFile)
	cal, err := OpenCalibration(path)
	if err != nil {
		t.Fatal(err)
	}
	c.SetCalibration(cal)
	if err := c.NoteMeasured("WVAQ", 101900, 30, time.Time{}); err == nil {
		t.Fatal("NoteMeasured without a receiver position should fail")
	}
	c.SetReceiver(rxLat, rxLon)
	if off, n := cal.Offset(); off != DefaultOffsetDB || n != 0 {
		t.Fatalf("fresh offset %v from %d", off, n)
	}
	// WVAQ heard well, KDKA-FM (85 km off) at the floor, WCLG-FM fringe.
	for _, m := range []struct {
		call string
		khz  int
		snr  float64
	}{{"WVAQ", 101900, 32}, {"KDKA-FM", 93700, 1}, {"", 100100, 9}} {
		if err := c.NoteMeasured(m.call, m.khz, m.snr, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	off, n := cal.Offset()
	if n != 2 { // WVAQ and WCLG-FM; KDKA-FM at the floor only bounds the level
		t.Errorf("fitted from %d", n)
	}
	want := map[string]string{"WVAQ": VerdictHeard, "KDKA-FM": VerdictNotHeard, "WCLG-FM": VerdictFringe}
	for _, l := range c.Near(rxLat, rxLon, 150, nil, 0) {
		if w, ok := want[l.Call]; ok {
			if l.Reach.Verdict != w || l.Reach.MeasuredSNRdB == nil || l.Reach.Predicted == "" {
				t.Errorf("%s: %+v, want %s", l.Call, l.Reach, w)
			}
		} else if l.Reach.MeasuredSNRdB != nil || l.Reach.OffsetDB != off {
			t.Errorf("%s: unmeasured row %+v (offset %v)", l.Call, l.Reach, off)
		}
	}
	cal2, err := OpenCalibration(path)
	if err != nil || len(cal2.Measurements()) != 3 {
		t.Fatalf("reload %v %d", err, len(cal2.Measurements()))
	}
	if o2, n2 := cal2.Offset(); o2 != off || n2 != n {
		t.Errorf("reloaded offset %v/%d, want %v/%d", o2, n2, off, n)
	}
}
