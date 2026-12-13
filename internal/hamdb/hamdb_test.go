package hamdb

import (
	"archive/zip"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// W1AW's rows exactly as they appear in the ULS weekly dump of 2026-10-18
// (HD, EN, AM; CRLF line ends as the FCC writes them). The ARRL HQ club
// station: a public institution's address.
const (
	w1awHD = "HD|780866|0012222154||W1AW|A|HA|12/08/2020|02/26/2031||||||||||N||||||||||N||JOSHUA|D|WELLS||||||||||10/16/2026|10/16/2026|||||||||||||||\r\n"
	w1awEN = "EN|780866|||W1AW|L|L00306106|ARRL HQ OPERATORS CLUB||||||||225 MAIN ST|NEWINGTON|CT|06111||JOSHUA D WELLS|000|0004511143|B||||||\r\n"
	w1awAM = "AM|780866|||W1AW|||1|AF5ID|||||||||WELLS, JOSHUA D\r\n"
	// Census 2025 Gazetteer ZCTA rows (pipe-delimited, with header).
	zctaRows = "GEOID|GEOIDFQ|ALAND|AWATER|ALAND_SQMI|AWATER_SQMI|INTPTLAT|INTPTLONG\r\n" +
		"06111|860Z200US06111|33746725|0|13.03|0.|41.686764|-72.730593\r\n" +
		"26505|860Z200US26505|32717948|687569|12.632|0.265|39.653049|-79.945502\r\n"
)

func writeZip(t *testing.T, path string, files map[string]string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for name, body := range files {
		w, _ := zw.Create(name)
		w.Write([]byte(body))
	}
	zw.Close()
	f.Close()
}

func TestField(t *testing.T) {
	if got := field(w1awHD, hdCall); got != "W1AW" {
		t.Errorf("call %q", got)
	}
	if got := field(w1awHD, hdLastAct); got != "10/16/2026" {
		t.Errorf("last action %q", got)
	}
	if got := field(w1awEN, enZIP); got != "06111" {
		t.Errorf("zip %q", got)
	}
	if got := field(w1awAM, amTrusteeNm); got != "WELLS, JOSHUA D" {
		t.Errorf("trustee name %q", got)
	}
}

func TestImportW1AW(t *testing.T) {
	dir := t.TempDir()
	weekly := filepath.Join(dir, "l_amat.zip")
	writeZip(t, weekly, map[string]string{
		"counts": "File Creation Date: Sun Oct 18 09:08:42 EDT 2026\n",
		"HD.dat": w1awHD, "EN.dat": w1awEN, "AM.dat": w1awAM,
	})
	zcta, err := parseZCTA(strings.NewReader(zctaRows))
	if err != nil || len(zcta) != 2 {
		t.Fatalf("zcta: %v %d", err, len(zcta))
	}
	recs, infos, err := Import(weekly, nil, zcta, ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(infos) != 1 || infos[0].Created.Format("2006-01-02") != "2026-10-18" || infos[0].Active != 1 {
		t.Errorf("dump info %+v", infos)
	}
	db := Build(recs, Meta{})
	l, ok := db.Call("w1aw/p")
	if !ok {
		t.Fatal("W1AW not found")
	}
	want := License{Call: "W1AW", Name: "ARRL HQ OPERATORS CLUB", Club: true, Trustee: "AF5ID", City: "NEWINGTON", State: "CT", ZIP: "06111",
		FRN: "0004511143", Status: "A", Granted: "2020-12-08", Expires: "2031-02-26", LastAction: "2026-10-16",
		Lat: 41.6868, Lon: -72.7306, LocPrecision: "zip", ULSID: 780866}
	if !reflect.DeepEqual(l, want) {
		t.Errorf("got  %+v\nwant %+v", l, want)
	}
	// Newington CT from Morgantown WV is ~560 km; from Hartford it is close.
	if n, _ := db.Near(39.65, -79.95, 100, Page{}); n != 0 {
		t.Errorf("W1AW within 100 km of Morgantown: %d", n)
	}
	n, hits := db.Near(41.7637, -72.6851, 15, Page{})
	if n != 1 || hits[0].Call != "W1AW" || hits[0].DistKm < 8 || hits[0].DistKm > 10 {
		t.Errorf("near Hartford: %d %+v", n, hits)
	}
	if n, ls, _ := db.Find(Filter{City: "newington", State: "ct"}, Page{}); n != 1 || ls[0].Call != "W1AW" {
		t.Errorf("by city: %d", n)
	}
	// Snapshot round trip.
	p := filepath.Join(dir, "hamdb.gob.gz")
	if err := db.Save(p); err != nil {
		t.Fatal(err)
	}
	db2, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if l2, ok := db2.Call("W1AW"); !ok || !reflect.DeepEqual(l2, want) {
		t.Errorf("after reload %+v", l2)
	}
}

func TestFindCalls(t *testing.T) {
	for _, c := range []struct {
		in   string
		want []string
	}{
		{"W1AW this is KD8ABC/M calling, KD8ABC listening", []string{"W1AW", "KD8ABC"}},
		{"kilo delta eight alpha bravo charlie for ID", []string{"KD8ABC"}},
		{"this is N 8 X Y Z on the repeater", []string{"N8XYZ"}},
		{"AA4RC and AL7A are fine, AM4AA is not a US call", []string{"AA4RC", "AL7A"}},
		{"the N95 mask, I-79 at mile 152, 146.940 minus, a 2 b", nil},
		{"Whiskey Eight Charlie Uniform Lima on 147.075", []string{"W8CUL"}},
	} {
		if got := FindCalls(c.in); !reflect.DeepEqual(got, c.want) {
			t.Errorf("FindCalls(%q) = %v, want %v", c.in, got, c.want)
		}
	}
}
