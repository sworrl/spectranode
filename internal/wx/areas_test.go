package wx

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"testing"
	"time"
)

var edt = time.FixedZone("EDT", -4*3600)

// testGaz: the towns the two transmitters' roundups and headings name,
// at their real positions (the station's place lexicon, observation sites
// where there is one).
func testGaz() *Gazetteer {
	ps := []Place{}
	for _, x := range []struct {
		n, s     string
		lat, lon float64
	}{
		{"Morgantown", "WV", 39.6500, -79.9210}, {"Fairmont", "WV", 39.4769, -80.1491}, {"Clarksburg", "WV", 39.3020, -80.2240},
		{"Elkins", "WV", 38.8900, -79.8550}, {"Bluefield", "WV", 37.2980, -81.2040}, {"Charleston", "WV", 38.3800, -81.5910},
		{"Beckley", "WV", 37.7840, -81.1230}, {"Wheeling", "WV", 40.1700, -80.6440}, {"Parkersburg", "WV", 39.3390, -81.4440},
		{"Huntington", "WV", 38.3650, -82.5550}, {"Lewisburg", "WV", 37.8670, -80.4000}, {"Petersburg", "WV", 38.9940, -79.1440},
		{"Martinsburg", "WV", 39.4020, -77.9840}, {"Hagerstown", "MD", 39.7060, -77.7300}, {"Oakland", "MD", 39.4171, -79.4024},
		{"Cumberland", "MD", 39.6000, -78.7670}, {"Baltimore", "MD", 39.1730, -76.6840}, {"Washington", "DC", 38.8510, -77.0400},
		{"Winchester", "VA", 39.1430, -78.1440}, {"Dulles", "VA", 38.9410, -77.4600}, {"Staunton", "VA", 38.2640, -78.8960},
		{"Altoona", "PA", 40.3000, -78.3170}, {"Pittsburgh", "PA", 40.3550, -79.9210}, {"Johnstown", "PA", 40.3150, -78.8310},
		{"Latrobe", "PA", 40.2830, -79.4000}, {"Kingwood", "WV", 39.4720, -79.6822}, {"Parsons", "WV", 39.0945, -79.6785},
		{"Terra Alta", "WV", 39.4443, -79.5436},
	} {
		ps = append(ps, Place{Name: x.n, State: x.s, Lat: x.lat, Lon: x.lon})
	}
	return NewGazetteer(ps)
}

// testZones: real NWS outlines (api.weather.gov, thinned) of the zones
// around Morgantown and Backbone Mountain.
func testZones(t *testing.T) *ZoneDB {
	b, err := os.ReadFile("testdata/zones-pbz.json")
	if err != nil {
		t.Fatal(err)
	}
	var zc struct{ Zones []Zone }
	if err := json.Unmarshal(b, &zc); err != nil {
		t.Fatal(err)
	}
	return NewZoneDB(zc.Zones)
}

var (
	kwn35 = Station{Call: "KWN35", FreqHz: 162475000, Name: "NOAA Weather Radio Morgantown", Lat: 39.65, Lon: -79.92}
	kxi73 = Station{Call: "KXI73", FreqHz: 162450000, Name: "NOAA Weather Radio Backbone Mountain", Lat: 39.30, Lon: -79.43}
)

// A real KWN35 take (2026-10-24 11:19:54): the end of the roundup, the
// recap, the synopsis and the start of the zone forecast.
const take1119 = `In Virginia, Winchester sunny-50 in Pennsylvania, out in the sunny 51, Pittsburgh sunny-52, and Johnstown sunny-49. Once again, at Morgantown, 56 degrees under sunny skies, in Clarksburg, 55 under sunny skies, and now this synopsis. Dry weather with near to above normal temperature continues through much of next week. For Morgantown, Fairmont and surrounding communities. For this afternoon, mostly sunny. Highs in the mid-60s. Light and variable winds becoming east around 5 miles an hour. For tonight, clear. Patchy fog after midnight. Lows in the upper 30s. Southeast winds around 5 miles an hour. For Sunday, areas of fog in the morning. Sunny. Highs in the mid-60s, light and variable winds.`

// A real KXI73 take (2026-10-23 01:45:33): roundup tail, synopsis, both
// parts of the HWO, the spotter statement and the zone heading.
const take0145 = `In Virginia, Winchester Clear 52, NOAA's Clear 44, Staunton Clear 36, in Pennsylvania, Altoona Clear 44, Pittsburgh Clear 47, and Johnstown Clear 47. Latrobe Clear 41. Once again, at Elkins, 34 degrees under clear skies. In Clarksburg, 40 under clear skies. And now this synopsis. Dry and quiet conditions continue through much of next week. Now here is the hazardous weather outlook for East Central Ohio, western Pennsylvania, and northern West Virginia. For today and tonight. No hazardous weather is expected at this time. And now the hazardous weather outlook for the extended period Saturday through Thursday. No hazardous weather is expected at this time. spotter information statement, spotter activation is not expected at this time. For the following counties, Garrett, Tucker, and`

func prods(ss []Section) string {
	var p []string
	for _, s := range ss {
		x := s.Product
		if s.Inferred {
			x += "?"
		}
		if !s.Closed {
			x += "…"
		}
		p = append(p, x)
	}
	return strings.Join(p, " ")
}

func TestSectionsRealTakes(t *testing.T) {
	ss := Sections(Normalize(take1119))
	if got, want := prods(ss), "roundup? synopsis zfp…"; got != want {
		t.Errorf("11:19 take: %s, want %s", got, want)
	}
	if ss[2].Header != "For Morgantown, Fairmont and surrounding communities" {
		t.Errorf("header %q", ss[2].Header)
	}
	ss = Sections(Normalize(take0145))
	if got, want := prods(ss), "roundup? synopsis hwo spotter zfp…"; got != want {
		t.Errorf("01:45 take: %s, want %s", got, want)
	}
	// a full station-id-to-roundup take
	ss = Sections(Normalize(`This is NOAA weather radio, KWN35, operating on 162.475 Mhz, with the power output of 300 watts. The current time is 12:58 pm Eastern Daylight Time. At noon, at Morgantown, it was sunny. Temperature 60 degrees, dew point 43, relative humidity 53%. Wind calm. Pressure 30.48 inches and steady. Conditions around West Virginia, Clarksburg, Sunny 60, Elkins Sunny 58, Bluefield, Sunny 52, Charleston, Sunny 60.`))
	if got, want := prods(ss), "station obs roundup…"; got != want {
		t.Errorf("12:58 take: %s, want %s", got, want)
	}
}

func TestZoneHeadersReal(t *testing.T) {
	db, gz := testZones(t), testGaz()
	for _, c := range []struct {
		head    string
		want    string
		minConf float64
	}{
		{"For Morgantown, Fairmont and surrounding communities", "WVZ021 WVZ509", 1},
		{"For the following counties, Garrett, Tucker, and Preston, including the communities of Kingwood, Parsons, Oakland, Endrelsburg, and surrounding areas.", "MDZ509 MDZ510 WVZ511 WVZ512 WVZ513 WVZ514", 1},
		{"For the following counties, Garrett Tucker and Preston including the communities of Chingwood Parsons, Oakland and Roseburg and surrounding areas.", "MDZ509 MDZ510 WVZ511 WVZ512 WVZ513 WVZ514", 1},
		// whisper's worst: "Mary" for Garrett; the towns still place it
		{"For the following counties, Mary, Tucker, and Preston, including the communities of Chulwood, Parsons, both on the end rolls for an end surrounding area.", "WVZ511 WVZ512 WVZ513 WVZ514", 0.6},
	} {
		zh := ParseZoneHeader(c.head)
		ids, names, conf := db.ResolveHeader(zh, gz, 39.4, -79.7)
		if got := strings.Join(ids, " "); got != c.want || conf < c.minConf {
			t.Errorf("%q\n → %v %s (conf %.2f), want %s ≥ %.2f (header %+v)", c.head, names, got, conf, c.want, c.minConf, zh)
		}
	}
	// a place to its zone
	if z, ok := db.At(39.47, -79.68); !ok || z.ID != "WVZ511" { // Kingwood
		t.Errorf("Kingwood in %+v", z.ID)
	}
	if z, ok := db.At(39.637, -79.947); !ok || z.ID != "WVZ509" {
		t.Errorf("Morgantown in %+v", z.ID)
	}
}

// A garbled take ("Pressure 60 degrees" for "Temperature 60 degrees") is
// outvoted by the takes that heard it right; a partial take adds what it has.
func TestTakesVote(t *testing.T) {
	a := NewAreas()
	a.SetRefs(testZones(t), testGaz())
	base := time.Date(2026, 10, 24, 12, 52, 0, 0, edt)
	good := `At noon, at Morgantown, it was sunny. Temperature 60 degrees, dew point 43, relative humidity 53%. Wind calm. Pressure 30.48 inches and steady. Conditions around West Virginia, Clarksburg, sunny 60, Elkins sunny 58.`
	bad := `At noon, at Morgantown, it was sunny. Pressure 60 degrees, dew point 43, relative humidity 53%. Wind calm. Pressure 30. 48 inches and steady. Conditions around West Virginia, Clarksburg, sunny 66, Elkins sunny 58.`
	r1 := a.Take(kwn35, "a", base, good)
	r2 := a.Take(kwn35, "b", base.Add(3*time.Minute), bad)
	r3 := a.Take(kwn35, "c", base.Add(6*time.Minute), good)
	if len(r1.Changed) == 0 || r1.Changed[0].Kind != "new" {
		t.Errorf("first take: %+v", r1.Changed)
	}
	for _, c := range append(r2.Changed, r3.Changed...) {
		if c.Section == "obs|Morgantown|West Virginia" {
			t.Errorf("a garble changed the observation: %+v", c)
		}
	}
	ser := a.Tx["162475000"].Series["Morgantown|West Virginia"]
	if len(ser) != 1 || *ser[0].TempF != 60 || *ser[0].PressureInHg != 30.48 {
		b, _ := json.Marshal(ser)
		t.Errorf("series %s", b)
	}
	if c := a.Tx["162475000"].Series["Clarksburg|West Virginia"]; len(c) != 1 || *c[0].TempF != 60 {
		t.Errorf("Clarksburg %+v", c)
	}
	// the next hour's report is a new issuance
	r4 := a.Take(kwn35, "d", base.Add(65*time.Minute), strings.Replace(strings.Replace(good, "At noon", "At 1 pm", 1), "60 degrees", "62 degrees", 1))
	var kinds []string
	for _, c := range r4.Changed {
		kinds = append(kinds, c.Section+":"+c.Kind)
	}
	if !contains(kinds, "obs|Morgantown|West Virginia:reissued") {
		t.Errorf("1 pm report: %v", kinds)
	}
	// replaying a take changes nothing
	if r := a.Take(kwn35, "d", base.Add(65*time.Minute), good); r.Fresh {
		t.Error("a take folded in twice")
	}
}

type replayStats struct {
	takes    int
	changes  map[string][]time.Time
	areas    *Areas
	lastTime time.Time
}

func replayDay(t *testing.T) replayStats {
	b, err := os.ReadFile("testdata/nwr-2026-10-23-24.json")
	if err != nil {
		t.Fatal(err)
	}
	var ls []fixtureLine
	if err := json.Unmarshal(b, &ls); err != nil {
		t.Fatal(err)
	}
	sort.Slice(ls, func(i, j int) bool { return ls[i].Start.Before(ls[j].Start) })
	a := NewAreas()
	a.SetRefs(testZones(t), testGaz())
	rs := replayStats{changes: map[string][]time.Time{}, areas: a}
	for _, l := range ls {
		st := kwn35
		if l.FreqHz == kxi73.FreqHz {
			st = kxi73
		}
		r := a.Take(st, l.ID, l.Start.In(edt), l.Text)
		rs.takes++
		rs.lastTime = l.Start.In(edt)
		for _, c := range r.Changed {
			if c.Kind != "new" {
				rs.changes[c.Tx+" "+c.Label] = append(rs.changes[c.Tx+" "+c.Label], c.At)
				if c.Product == ProdZFP || c.Product == ProdHWO || c.Product == ProdClimate {
					t.Logf("  %s %s %s %s: %s", c.At.Format("01-02 15:04"), c.Tx, c.Kind, c.Label, clip(c.Summary, 110))
				}
			}
		}
	}
	return rs
}

// TestReplayToday folds in every NWR take the station heard on 2026-10-23 and 24
// (KWN35 Morgantown and KXI73 Backbone Mountain) and reports what came out.
func TestReplayToday(t *testing.T) {
	rs := replayDay(t)
	now := rs.lastTime.Add(5 * time.Minute)
	v := rs.areas.View(now)
	t.Logf("%d takes → %d zone forecasts, %d places, %d transmitters", rs.takes, len(v.Forecasts), len(v.Places), len(v.Transmitters))
	resolved := 0
	for _, f := range v.Forecasts {
		t.Logf("forecast %s %q zones %v (header conf %.2f, conf %.2f, %d takes, %d complete) issuance %q, %d periods",
			f.Tx, f.Label, f.ZoneIDs, f.HeadConf, f.Confidence, f.Takes, f.Complete, f.Issuance, len(f.Periods))
		for _, p := range f.Periods {
			t.Logf("   %s %-14s %v–%v %-24q %s", p.Date, p.Name, deref(p.TMinF), deref(p.TMaxF), p.Sky, clip(p.Text, 70))
		}
		if len(f.ZoneIDs) > 0 && len(f.Periods) >= 6 {
			resolved++
		}
	}
	if resolved < 1 {
		t.Errorf("no zone forecast resolved to zones with a full set of periods")
	}
	homes := 0
	for _, p := range v.Places {
		lat := ""
		if p.Latest != nil {
			lat = fmt.Sprintf("%v°F %s at %s", deref(p.Latest.TempF), p.Latest.Sky, p.Latest.ObsTime.Format("15:04"))
		}
		t.Logf("place %-24s %-6s %v zone %s %s", p.ID, p.ZoneID, p.Kinds, p.ZoneName, lat)
		if contains(p.Kinds, "home") {
			homes++
		}
	}
	if len(v.Places) < 15 || homes < 1 {
		t.Errorf("only %d places (%d with a full report)", len(v.Places), homes)
	}
	for _, tx := range v.Transmitters {
		if o := tx.Outlook; o != nil {
			t.Logf("outlook %s area %q day1 none=%v ext none=%v cwas %v", o.Tx, o.Area, o.Day1None, o.ExtNone, o.CWAs)
		}
		p := tx.Plan
		t.Logf("plan %s: due=%v next %s — %s; obs minute %.1f (%s)", p.Tx, p.Due, p.Next.Format("15:04"), p.Reason, p.Learned.ObsMinute, p.Learned.ObsBasis)
		for _, sp := range p.Sections {
			t.Logf("   %-40s heard %s changed %s, %2d changes/24h every %4.0f min, expect %s due=%v",
				sp.Label, sp.LastHeard.Format("15:04"), sp.LastChanged.Format("15:04"), sp.Changes24h, sp.EveryMin, sp.Expect.Format("15:04"), sp.Due)
		}
	}
	keys := make([]string, 0, len(rs.changes))
	for k := range rs.changes {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		var hs []string
		for _, c := range rs.changes[k] {
			hs = append(hs, c.Format("15:04"))
		}
		t.Logf("changed %-48s %2d× %s", k, len(hs), strings.Join(hs, " "))
	}
	// the hourly report really changes about hourly
	if n := len(rs.changes["KWN35 Conditions at Morgantown"]); n < 8 {
		t.Errorf("Morgantown observation changed only %d times", n)
	}
	if pv, ok := rs.areas.Place("kingwood-wv", now); !ok || pv.Forecast == nil || pv.FcMatch != "zone" {
		t.Errorf("Kingwood: %+v", pv)
	} else {
		t.Logf("kingwood: forecast %s (%s), current from %s %v km, %d sources, outlook %v", pv.Forecast.Label, pv.FcMatch, pv.CurFrom, pv.CurDistKm, len(pv.Sources), pv.Outlook != nil)
	}
	if pv, ok := rs.areas.Place("morgantown-wv", now); !ok || pv.Current == nil || pv.CurFrom != "here" || len(pv.Series) < 8 {
		t.Errorf("Morgantown: %+v", pv)
	} else {
		b, _ := json.Marshal(pv)
		os.WriteFile(os.TempDir()+"/wx-place-morgantown.json", b, 0o644)
		t.Logf("morgantown: %d series points, climate %v, rivers %d, json %d bytes", len(pv.Series), pv.Climate != nil, len(pv.Rivers), len(b))
	}
	b, _ := json.Marshal(rs.areas)
	t.Logf("persisted areas: %d bytes", len(b))
}
