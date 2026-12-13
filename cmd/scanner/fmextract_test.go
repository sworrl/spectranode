package main

import (
	"testing"
	"time"
)

func TestClassifyTalk(t *testing.T) {
	known := func(c string) bool { return map[string]bool{"WVAQ": true, "WCLG": true, "WWVU": true, "WAJR": true}[c] }
	at := func(h, m int) time.Time { return time.Date(2026, 10, 24, h, m, 5, 0, time.Local) }
	cases := []struct {
		text    string
		at      time.Time
		kind    string
		call    string
		title   string
		artist  string
		sponsor string
		legal   bool
	}{
		{"You're listening to WVAQ Morgantown, the number one hit music station.", at(20, 59), "station_id", "WVAQ", "", "", "", true},
		{"That was Espresso by Sabrina Carpenter, and next up more music.", at(20, 14), "song_announce", "", "Espresso", "Sabrina Carpenter", "", false},
		{"Here's Taylor Swift with Fortnight.", at(20, 14), "song_announce", "", "Fortnight", "Taylor Swift", "", false},
		{"Support for WWVU comes from Mountaineer Ford, serving the region since 1960.", at(9, 30), "ad", "WWVU", "", "", "Mountaineer Ford", false},
		{"Big sale this weekend at Jim's Furniture, forty percent off, call now, financing available.", at(10, 3), "ad", "", "", "", "", false},
		{"Traffic on I-79 northbound is backed up near exit 155 after a crash, expect delays.", at(7, 40), "traffic", "", "", "", "", false},
		{"Tonight's forecast, cloudy with a chance of rain, lows near 45 degrees.", at(18, 0), "weather", "", "", "", "", false},
		{"The governor announced today that the county commission will meet, officials said.", at(12, 0), "news", "", "", "", "", false},
		{"This is a test of the Emergency Alert System. This is only a test.", at(11, 20), "eas", "", "", "", "", false},
		{"Plus we got Chevy trucks stock deeper than ever, starting at only $20,999.", at(23, 59), "ad", "", "", "", "", false},
		{"We will be right back with more after this.", at(13, 10), "talk", "", "", "", "", false},
		{"We heard W-C-L-G earlier today.", at(13, 30), "station_id", "WCLG", "", "", "", false},
		{"Wake up with the morning crew.", at(6, 0), "talk", "", "", "", "", false},
	}
	for _, c := range cases {
		kind, f := classifyTalk(c.text, c.at, known)
		if kind != c.kind || f.Callsign != c.call || f.Title != c.title || f.Artist != c.artist || f.Sponsor != c.sponsor || f.LegalID != c.legal {
			t.Errorf("%q\n got %s %+v\nwant %s call=%q title=%q artist=%q sponsor=%q legal=%v", c.text, kind, f, c.kind, c.call, c.title, c.artist, c.sponsor, c.legal)
		}
	}
}

func TestFuzzyEq(t *testing.T) {
	if !fuzzyEq("The Chain", "chain") || fuzzyEq("Espresso", "Taste") || fuzzyEq("", "x") {
		t.Fatal("fuzzyEq")
	}
}

func TestPICode(t *testing.T) {
	if piCode("54A8") != 0x54A8 || piCode("zz") != 0 {
		t.Fatal("piCode")
	}
}
