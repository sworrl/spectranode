package songid

import "testing"

func TestFromRadioText(t *testing.T) {
	cases := []struct {
		rt, title, artist string // RT+ title/artist in title/artist when rt is ""
		ok                bool
		wantTitle         string
		wantArtist        string
		source            string
	}{
		// RT+ wins and is trusted.
		{"", "Bohemian Rhapsody", "Queen", true, "Bohemian Rhapsody", "Queen", SourceRTPlus},
		{"QUEEN - BOHEMIAN RHAPSODY", "Bohemian Rhapsody", "", true, "Bohemian Rhapsody", "", SourceRTPlus},
		{"", "Video Killed the Radio Star", "The Buggles", true, "Video Killed the Radio Star", "The Buggles", SourceRTPlus},
		{"", "www.kxyz.com", "", false, "", "", ""},
		{"", "Song", "call 555-1234", false, "", "", ""},                      // a phone number as the artist: an ad
		{"", "American Homes", "www.SeeAmericanHomes.com", false, "", "", ""}, // seen on WVAQ, 24 Oct

		// Plain RadioText.
		{"Queen - Bohemian Rhapsody", "", "", true, "Bohemian Rhapsody", "Queen", SourceRT},
		{"  QUEEN  –  BOHEMIAN RHAPSODY ", "", "", true, "BOHEMIAN RHAPSODY", "QUEEN", SourceRT},
		{"Now playing: Daft Punk - Get Lucky", "", "", true, "Get Lucky", "Daft Punk", SourceRT},
		{"NP: U2 - One", "", "", true, "One", "U2", SourceRT},
		{"Prince - 1999", "", "", true, "1999", "Prince", SourceRT},
		{"Get Lucky by Daft Punk", "", "", true, "Get Lucky", "Daft Punk", SourceRT},
		{"On air: \"Hello\" by Adele", "", "", true, "Hello", "Adele", SourceRT},
		{"Bon Jovi — Livin' On A Prayer", "", "", true, "Livin' On A Prayer", "Bon Jovi", SourceRT},

		// Station chatter is refused.
		{"KXYZ 101.5 - Today's Best Hits", "", "", false, "", "", ""},
		{"Call 1-800-555-0199 to win tickets", "", "", false, "", "", ""},
		{"Win tickets - call now", "", "", false, "", "", ""},
		{"Listen live at kxyz.com", "", "", false, "", "", ""},
		{"Follow us on Instagram - @kxyz", "", "", false, "", "", ""},
		{"Traffic and Weather - every 10 minutes", "", "", false, "", "", ""},
		{"The Morning Show - with Bob and Sue", "", "", false, "", "", ""},
		{"Your #1 Hit Music Station", "", "", false, "", "", ""},
		{"Mix 96.5 FM", "", "", false, "", "", ""},
		{"Text 55512 - for requests", "", "", false, "", "", ""},
		{"Commercial free - for an hour", "", "", false, "", "", ""},
		{"Downloads our app by KXYZ", "", "", false, "", "", ""},

		// Shapes that are not a song.
		{"KXYZ", "", "", false, "", "", ""},
		{"Classic Rock", "", "", false, "", "", ""},
		{"A - B - C", "", "", false, "", "", ""},
		{"- Title", "", "", false, "", "", ""},
		{"Queen - ", "", "", false, "", "", ""},
		{"#### - ****", "", "", false, "", "", ""},
		{"", "", "", false, "", "", ""},
	}
	for _, c := range cases {
		m, ok := FromRadioText(c.rt, c.title, c.artist)
		if ok != c.ok {
			t.Errorf("%q / %q / %q: ok %v, want %v (%+v)", c.rt, c.title, c.artist, ok, c.ok, m)
			continue
		}
		if ok && (m.Title != c.wantTitle || m.Artist != c.wantArtist || m.Source != c.source || m.At.IsZero()) {
			t.Errorf("%q: got %q / %q / %s", c.rt, m.Title, m.Artist, m.Source)
		}
	}
}

func TestMatchSame(t *testing.T) {
	a := Match{Title: "Back in Black", Artist: "AC/DC"}
	b := Match{Title: "back in black", Artist: "ac dc"}
	if !a.Same(b) {
		t.Fatal("folded titles should match")
	}
	if a.Same(Match{Title: "Back in Black", Artist: "Shakira"}) {
		t.Fatal("different artists matched")
	}
}
