package places

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// a few real names around KWN35 (positions rounded)
func testLex() *Lexicon {
	return New([]Entry{
		{Name: "Morgantown", Kind: KindCity, State: "WV", Lat: 39.63, Lon: -79.95, Pop: 30000},
		{Name: "Morgantown", Kind: KindObs, State: "WV", Lat: 39.65, Lon: -79.92, Pop: 30000, Note: "KMGW"},
		{Name: "Fairmont", Kind: KindCity, State: "WV", Lat: 39.48, Lon: -80.14, Pop: 18000},
		{Name: "Clarksburg", Kind: KindObs, State: "WV", Lat: 39.30, Lon: -80.22, Pop: 15700},
		{Name: "Clarksburg", Kind: KindCity, State: "WV", Lat: 39.28, Lon: -80.34, Pop: 15700},
		{Name: "Wheeling", Kind: KindObs, State: "WV", Lat: 40.17, Lon: -80.64, Pop: 26000},
		{Name: "Parkersburg", Kind: KindObs, State: "WV", Lat: 39.34, Lon: -81.44, Pop: 29000},
		{Name: "Lewisburg", Kind: KindObs, State: "WV", Lat: 37.87, Lon: -80.40, Pop: 3900},
		{Name: "Martinsburg", Kind: KindObs, State: "WV", Lat: 39.40, Lon: -77.98, Pop: 18800},
		{Name: "Elkins", Kind: KindObs, State: "WV", Lat: 38.89, Lon: -79.86, Pop: 6900},
		{Name: "Hagerstown", Kind: KindObs, State: "MD", Lat: 39.71, Lon: -77.73, Pop: 43000},
		{Name: "Cumberland", Kind: KindObs, State: "MD", Lat: 39.62, Lon: -78.76, Pop: 19000},
		{Name: "Winchester", Kind: KindObs, State: "VA", Lat: 39.14, Lon: -78.14, Pop: 28000},
		{Name: "Oakland", Kind: KindCity, State: "MD", Lat: 39.41, Lon: -79.40, Pop: 1800},
		{Name: "Oakland", Kind: KindLocal, State: "MD", Lat: 39.41, Lon: -79.40, Note: "zfp"},
		{Name: "Altoona", Kind: KindObs, State: "PA", Lat: 40.30, Lon: -78.32, Pop: 43000},
		{Name: "Johnstown", Kind: KindObs, State: "PA", Lat: 40.32, Lon: -78.83, Pop: 18000},
		{Name: "Latrobe", Kind: KindObs, State: "PA", Lat: 40.27, Lon: -79.40, Pop: 7800},
		{Name: "Pittsburgh", Kind: KindObs, State: "PA", Lat: 40.49, Lon: -80.23, Pop: 303000},
		{Name: "Kingwood", Kind: KindCity, State: "WV", Lat: 39.47, Lon: -79.68, Pop: 2900},
		{Name: "Kingwood", Kind: KindLocal, State: "WV", Lat: 39.47, Lon: -79.68, Note: "zfp"},
		{Name: "Parsons", Kind: KindCity, State: "WV", Lat: 39.10, Lon: -79.68, Pop: 1400},
		{Name: "Rowlesburg", Kind: KindCity, State: "WV", Lat: 39.35, Lon: -79.67, Pop: 500},
		{Name: "Garrett", Kind: KindCounty, State: "MD", Lat: 39.53, Lon: -79.27, Pop: 28000},
		{Name: "Tucker", Kind: KindCounty, State: "WV", Lat: 39.11, Lon: -79.56, Pop: 6700},
		{Name: "Preston", Kind: KindCounty, State: "WV", Lat: 39.47, Lon: -79.67, Pop: 34000},
		{Name: "Monongalia", Kind: KindCounty, State: "WV", Lat: 39.63, Lon: -80.05, Pop: 106000},
		{Name: "Monongahela River", Kind: KindWater, State: "PA", Lat: 40.44, Lon: -80.01, Note: "gauge"},
		{Name: "Cheat River", Kind: KindWater, State: "WV", Lat: 39.75, Lon: -79.90, Note: "gauge"},
		{Name: "Allegheny River", Kind: KindWater, State: "PA", Lat: 40.44, Lon: -80.01, Note: "gauge"},
		{Name: "Grays Landing", Kind: KindGauge, State: "PA", Lat: 39.82, Lon: -79.92, River: "Monongahela River"},
		{Name: "Charleroi", Kind: KindGauge, State: "PA", Lat: 40.14, Lon: -79.90, River: "Monongahela River"},
		{Name: "Kittanning", Kind: KindGauge, State: "PA", Lat: 40.82, Lon: -79.53, River: "Allegheny River"},
		{Name: "Dashields", Kind: KindGauge, State: "PA", Lat: 40.55, Lon: -80.20, River: "Ohio River"},
		{Name: "Willow Island", Kind: KindGauge, State: "WV", Lat: 39.36, Lon: -81.32, River: "Ohio River"},
		{Name: "Point Marion", Kind: KindCity, State: "PA", Lat: 39.74, Lon: -79.90, Pop: 1100},
	})
}

func TestCorrect(t *testing.T) {
	c := &Corrector{Lex: testLex(), Lat: 40.44, Lon: -80.00}
	cases := []struct{ in, want string }{
		{"Conditions around West Virginia, Clark's Berg Clear 43, Elkins Clear 36, Willing Clear 52, Parker's Berg Clear 44, Lewis Berg Clear 43, and Martins Berg Clear 55.",
			"Conditions around West Virginia, Clarksburg Clear 43, Elkins Clear 36, Wheeling Clear 52, Parkersburg Clear 44, Lewisburg Clear 43, and Martinsburg Clear 55."},
		{"in Pennsylvania, Altona Clear 54, Pittsburgh Clear 54, and John's Town Clear 51.",
			"in Pennsylvania, Altoona Clear 54, Pittsburgh Clear 54, and Johnstown Clear 51."},
		{"On the Manonga Hill River, the stage at Grey's Landing was 12.", "On the Monongahela River, the stage at Grays Landing was 12."},
		{"1 feet the stage at charlaraoy was 8.", "1 feet the stage at Charleroi was 8."},
		{"6 feet, the stage at Catanning was 10.", "6 feet, the stage at Kittanning was 10."},
		{"For the following counties, Garrett, Tucker, and Preston, including the communities of Chingwood, Parsons, Oakland, and Rowlesburg and surrounding areas.",
			"For the following counties, Garrett, Tucker, and Preston, including the communities of Kingwood, Parsons, Oakland, and Rowlesburg and surrounding areas."},
		{"The transmitter is located at the Magangalia County West Virginia Emergency Management Agency.",
			"The transmitter is located at the Monongalia County West Virginia Emergency Management Agency."},
		{"For Morgant own, Fairmont and surrounding communities.", "For Morgantown, Fairmont and surrounding communities."},
		// ordinary words stay
		{"Light and variable winds. Highs in the mid 60s. A willing crowd in the park.", "Light and variable winds. Highs in the mid 60s. A willing crowd in the park."},
		{"Patchy fog in the morning. Sunny.", "Patchy fog in the morning. Sunny."},
	}
	for _, tc := range cases {
		got, ch := c.Correct(tc.in)
		if got != tc.want {
			t.Errorf("\n in   %q\n got  %q\n want %q\n %+v", tc.in, got, tc.want, ch)
		}
	}
}

func TestRoundUpOrder(t *testing.T) {
	lex := testLex()
	ord := NewOrder()
	c := &Corrector{Lex: lex, Lat: 40.44, Lon: -80.00, Between: ord.Between, Strong: ord.Strong}
	heard := "In Maryland, Hagerstown Clear 51 degrees, Oakland Clear 48, Cumberland Clear 50, in Virginia, Winchester Clear 46."
	for i := 0; i < 6; i++ {
		ord.Learn(c.RoundUp(heard))
	}
	if b := ord.Between("Hagerstown", "Cumberland"); b != "Oakland" {
		t.Fatalf("learned %q between Hagerstown and Cumberland", b)
	}
	for in, want := range map[string]string{
		// too far by sound for the first pass; the order says Oakland
		"In Maryland, Hagerstown Clear 51 degrees, Othew and Clear 48, Cumberland Clear 50.": "In Maryland, Hagerstown Clear 51 degrees, Oakland Clear 48, Cumberland Clear 50.",
		// a real town in Oakland's slot that the round-up never reads there
		"In Maryland, Hagerstown Clear 51 degrees, Parsons Clear 48, Cumberland Clear 50.": "In Maryland, Hagerstown Clear 51 degrees, Oakland Clear 48, Cumberland Clear 50.",
		// no neighbours read right: left alone
		"Othew and Clear 48.": "Othew and Clear 48.",
	} {
		if got, ch := c.Correct(in); got != want {
			t.Errorf("\n in   %q\n got  %q\n want %q %+v", in, got, want, ch)
		}
	}
}

func TestGaugeSentences(t *testing.T) {
	c := &Corrector{Lex: New(append(testLex().Entries,
		Entry{Name: "Belington", Kind: KindGauge, State: "WV", Lat: 39.03, Lon: -79.94, River: "Tygart Valley River"},
		Entry{Name: "Philippi", Kind: KindGauge, State: "WV", Lat: 39.15, Lon: -80.04, River: "Tygart Valley River"},
		Entry{Name: "Ambridge", Kind: KindCity, State: "PA", Lat: 40.59, Lon: -80.23, Pop: 6900},
		Entry{Name: "Albright", Kind: KindGauge, State: "WV", Lat: 39.49, Lon: -79.64, River: "Cheat River"})), Lat: 40.44, Lon: -80.00}
	in := "This morning on the Cheat and Tygart Rivers and tributaries, Bellington was 3.4 feet. Filippi was 4.6 feet. Albright was 12.1 feet."
	want := "This morning on the Cheat and Tygart Rivers and tributaries, Belington was 3.4 feet. Philippi was 4.6 feet. Albright was 12.1 feet."
	if got, ch := c.Correct(in); got != want {
		t.Errorf("\n got  %q\n want %q %+v", got, want, ch)
	}
}

func TestSound(t *testing.T) {
	for _, p := range [][2]string{{"Menonga Hill", "Monongahela"}, {"Clark's Berg", "Clarksburg"}, {"Chingwood", "Kingwood"}, {"Willing", "Wheeling"}} {
		if s := Similarity(p[0], p[1]); s < 0.75 {
			t.Errorf("%s ~ %s = %.2f (%s / %s)", p[0], p[1], s, Sound(p[0]), Sound(p[1]))
		}
	}
	for _, p := range [][2]string{{"Morgantown", "Fairmont"}, {"Sunny", "Sandy"}, {"Clear", "Clearfield"}} {
		if s := Similarity(p[0], p[1]); s > 0.7 {
			t.Errorf("%s ~ %s = %.2f, want low", p[0], p[1], s)
		}
	}
}

// Build the real lexicon (network, or the cache): SN_PLACES=/dir.
func TestBuildReal(t *testing.T) {
	dir := os.Getenv("SN_PLACES")
	if dir == "" {
		t.Skip("set SN_PLACES to build the real lexicon")
	}
	l, err := Build(context.Background(), Options{CacheDir: filepath.Join(dir, "raw"), UserAgent: "spectranode (github@falcontechnix.com)",
		Lat: 40.4406, Lon: -79.9959, Offline: os.Getenv("SN_PLACES_OFFLINE") != "", Log: t.Logf})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range l.Sources {
		t.Logf("source %-40s %6d %s", s.Name, s.Count, s.Error)
	}
	t.Logf("states %v, entries %d %v", l.States, len(l.Entries), l.Stats())
	if err := l.Save(filepath.Join(dir, "lexicon.json.zst")); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(filepath.Join(dir, "lexicon.json.zst"))
	t.Logf("saved %d bytes", fi.Size())
	t.Logf("prompt names: %s", strings.Join(l.PromptNames(39.6295, -79.9559, 60, nil), ", "))
	t.Logf("prompt names KXI73: %s", strings.Join(l.PromptNames(39.29, -79.47, 60, nil), ", "))
	for _, k := range []string{KindObs, KindGauge} {
		var ns []string
		for _, e := range l.Find(40.44, -80.00, 300, k) {
			ns = append(ns, e.Name+"/"+e.Note)
		}
		t.Logf("%s: %s", k, strings.Join(ns, ", "))
	}
}
