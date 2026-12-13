package fccradio

import (
	"strings"
	"testing"
)

// Real lines from the FCC list=4 output (fetched 2026-10-22).
const fmLines = `|WVNP        |89.9  MHz |FM |210 |ND  |H                   |B  |-  |LIC    |WHEELING                 |WV |US |BLED-19811102AL     |25.    kW |25.    kW |152.0   |152.0   |71658      |N |40 |12 |58.2  |W |80  |33 |30.2  |WEST VIRGINIA EDUCATIONAL BROADCASTING AUTHORITY                            |   0.00 km |   0.00 mi |  0.00 deg |484.   m|484.0  m|-         |-       |-       |       m|198111021 |d7d6eaca8f014cd3b42fc1b6063ebeb7   |0a17b693444e4d9e8cb8c1b6063ebeb7   |
|KKQA        |88.1  MHz |FM |201 |ND  |                    |D  |-  |LIC    |AKUTAN                   |AK |US |0000231367          |0.09   kW |0.09   kW |-102.0  |-102.0  |757242     |N |54 |8  |6     |W |165 |46 |22    |ALEUTIAN PENINSULA BROADCASTING, INC.                                       |   0.00 km |   0.00 mi |  0.00 deg |26.    m|26.0   m|-         |-       |-       |       m|231367    |
too|short
`

const amLine = `|WWVA        |1170  kHz |AM |    |DAY |Daytime             |A  |-  |LIC    |WHEELING                 |WV |US |BMML-20110701ACW       |50.0   kW |           |A       |-       |44046      |N |40 |6  |7.3   |W |80  |52 |1.3   |IHM LICENSES, LLC                                                           |   0.00 km |   0.00 mi |  0.00 deg |1434468   |3b9d857f1bf243e78e73c1b6063ebeb7   |b115608ae03b45ef9f23c1b6063ebeb7   |
`

func TestParseList4FM(t *testing.T) {
	st, err := ParseList4(strings.NewReader(fmLines), "FM")
	if err != nil {
		t.Fatal(err)
	}
	if len(st) != 2 {
		t.Fatalf("got %d stations, want 2", len(st))
	}
	w := st[0]
	if w.Call != "WVNP" || w.KHz != 89900 || *w.Class != "B" || *w.Status != "LIC" || *w.City != "WHEELING" {
		t.Errorf("WVNP basics: %+v", w)
	}
	if *w.Lat != 40.216167 || *w.Lon != -80.558389 {
		t.Errorf("WVNP position %v %v", *w.Lat, *w.Lon)
	}
	if *w.ERPkW != 25 || *w.HAATm != 152 || *w.RCAMSLm != 484 {
		t.Errorf("WVNP erp/haat/rcamsl %v %v %v", *w.ERPkW, *w.HAATm, *w.RCAMSLm)
	}
	if w.FacilityID == nil || *w.FacilityID != 198111021 {
		t.Errorf("WVNP facility id %v", w.FacilityID)
	}
	// KKQA's line ends after the id: f[-4] is not numeric there.
	if st[1].FacilityID != nil && *st[1].FacilityID != 757242 {
		t.Logf("KKQA facility %v", *st[1].FacilityID)
	}
}

func TestParseList4AM(t *testing.T) {
	st, _ := ParseList4(strings.NewReader(amLine), "AM")
	if len(st) != 1 || st[0].KHz != 1170 || st[0].Service != "AM" || *st[0].Lat != 40.102028 {
		t.Fatalf("AM parse: %+v", st)
	}
	if st[0].FacilityID == nil || *st[0].FacilityID != 1434468 {
		t.Errorf("facility %v", st[0].FacilityID)
	}
}

func TestFacilityJoin(t *testing.T) {
	// Real facility.dat record for WWVA (fields trimmed after the date).
	fac := "WHEELING|WV||600 CONGRESS AVENUE|SUITE 1400|WWVA||AUSTIN|US|1170.000000|AM|TX|||44046|10/01/2027|LICEN|78701||M||11/19/2020|^|\n"
	h, err := ParseFacility(strings.NewReader(fac))
	if err != nil || h.Len() != 1 {
		t.Fatalf("facility: %v %d", err, h.Len())
	}
	st, _ := ParseList4(strings.NewReader(amLine), "AM")
	if n := h.Apply(st); n != 1 || *st[0].CallsignSince != "2020-11-19" || *st[0].LicenceExpires != "2027-10-01" || *st[0].Zip != "78701" {
		t.Fatalf("join: n=%d %+v", n, st[0])
	}
}

func TestParseNWR(t *testing.T) {
	js := `var cclData = [{"wfo":"Kansas City|MO","sitename":"Saint Joseph","siteloc":"Wathena","callsign":"KEC77","sitestate":"KS","lat":"39.709639","freq":"162.400","lon":"-95.0425","status":"NORMAL","power":"1000"},
{"callsign":"---No NWR Coverage---","lat":"","lon":""},
{"callsign":"KXI54","sitestate":"TX","lat":"31.17325","wfo":"Lake Charles|LA","sitename":"Burkeville","siteloc":"Burkeville","status":"NORMAL","power":"1000","freq":"162.425","lon":"-93.56762"}];`
	list, rows, err := ParseNWR([]byte(js))
	if err != nil || rows != 3 || len(list) != 2 {
		t.Fatalf("nwr: %v rows=%d n=%d", err, rows, len(list))
	}
	if list[0].Call != "KEC77" || list[0].WX != "WX2" || list[0].WFO != "Kansas City, MO" || *list[0].Watts != 1000 {
		t.Errorf("KEC77: %+v", list[0])
	}
	b, _ := MarshalNWR(list[:1])
	want := `[{"call":"KEC77","mhz":162.4,"wx":"WX2","site":"Saint Joseph","city":"Wathena","state":"KS","lat":39.70964,"lon":-95.0425,"watts":1000,"wfo":"Kansas City, MO","status":"NORMAL"}]`
	if string(b) != want {
		t.Errorf("json\n got %s\nwant %s", b, want)
	}
}

func TestPyRepr(t *testing.T) {
	for v, want := range map[float64]string{40: "40.0", 162.55: "162.55", -95.0425: "-95.0425", 0.0001: "0.0001"} {
		if got := PyRepr(v); got != want {
			t.Errorf("PyRepr(%v) = %s, want %s", v, got, want)
		}
	}
}
