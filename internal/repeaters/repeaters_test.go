package repeaters

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestToneTables(t *testing.T) {
	if len(CTCSSTones) != 50 || len(DCSCodes) != 104 {
		t.Fatalf("%d CTCSS tones, %d DCS codes; the standard sets are 50 and 104", len(CTCSSTones), len(DCSCodes))
	}
}

func TestParseTone(t *testing.T) {
	for in, want := range map[string]string{
		"100.0": "100.0", "100": "100.0", "107.20": "107.2", "  141.3": "141.3", "88.5*": "88.5",
		"DCS023": "D023N", "DCS 411N": "D411N", "D023I": "D023I", "023 DCS": "D023N",
		"": "", "0.00": "", "CSQ": "", "COS": "",
	} {
		tn, ok := ParseTone(in)
		if !ok || tn.String() != want {
			t.Errorf("ParseTone(%q) = %v %v, want %q", in, tn, ok, want)
		}
	}
	for _, bad := range []string{"CC1", "NAC293/100.0", "RAN1", "100.6", "DCS999", "B"} {
		if tn, ok := ParseTone(bad); ok || tn != nil {
			t.Errorf("ParseTone(%q) = %v, want rejected", bad, tn)
		}
	}
}

func TestParseModes(t *testing.T) {
	m, analog, narrow := ParseModes("YSF/FM ")
	if strings.Join(m, ",") != "FM,FUSION" || !analog || narrow {
		t.Errorf("YSF/FM: %v %v %v", m, analog, narrow)
	}
	if m, analog, _ := ParseModes("DMR    "); strings.Join(m, ",") != "DMR" || analog {
		t.Errorf("DMR: %v %v", m, analog)
	}
	if _, _, narrow := ParseModes("NFM"); !narrow {
		t.Error("NFM is narrow")
	}
}

// Real rows, as each source publishes them (2026-10-24).
const (
	hhKC8NDZ = `{"id": 652, "callsign": "KC8NDZ", "latitude": 38.282778, "longitude": -81.492222, "city": "Charleston, WV USA", "group": "IRLP", "internet_node": "4873", "mode": "FM", "encode": "107.20", "decode": "107.20", "frequency": 145430000, "offset": -600000, "description": "Internet-connected IRLP node owned by KC8NDZ.\nhttp://www.qsl.net/kc8ndz\nSee http://www.irlp.net/status/index.php?nodeid=4873", "power": "unknown", "operational": 0, "restriction": ""}`
	hhWA7VHF = `{"id": 16907, "callsign": "WA7VHF", "latitude": 41.0686, "longitude": -111.6594, "city": "Morgan, UT", "group": "UVHFS", "internet_node": null, "mode": "FM", "encode": "100.0", "decode": "", "frequency": 145350000, "offset": -600000, "description": "Morgan TV Site repeater. Altitude 7270 ft. Primary ARES system. Wide area coverage. Direct access to law enforcement or emergency services. Sourced from the Utah VHF Society (https://utahvhfs.org).", "power": "grid", "operational": 1, "restriction": ""}`
	uvhfsCSV = "BAND,OUTPUT,INPUT,STATE,LOCATION,CALLSIGN,SPONSOR,SOURCE,AREA,COORDINATED,OPEN,CLOSED,BILINGUAL,EXPERIMENTAL,LITZ,TONE,CTCSS_IN,CTCSS_OUT,DCS,DCS_CODE,DTMF,REMOTE_BASE,SNP,AUTOPATCH,PATCH_SEQ,CLOSED_PATCH,EMERG_POWER,EMERG_SUN,EMERG_WIND,LINKED,LINK_FREQ,PORTABLE,RACES,ARES,WIDE_AREA,LAW,LAW_DTMF,WEATHER,WEATHER_DTMF,LATITUDE,LONGITUDE,INTERNET,INTERNET_LINK,NOTES,UPDATE,CORD_DATE,USE,LATITUDE_DDMMSS,LONGITUDE_DDDMMSS,AMSL_FEET,TX_POWER,ANT_INFO,ERP,PUB_CODE,Active,Site Name,Coverage Area,Footnotes,Contact Email,Repeater Web Page,MapSel,Contact Phone,Update Source,Coord. Notes,Mailing Address\n" +
		"144,145.3500,144.7500,UT,Morgan,WA7VHF,UVHFS,UVHFS,Wasatch Front,Y,Y,N,,N,N,Y,100.0,,N,,N,N,N,N,,N,N,N,N,Y,Intertie,N,N,N,N,N,,N,,41.0686,-111.6594,N,,O L,8/25/2025,11/12/2021,RO,410407,1113934,7270,,,100,Y,Y,Morgan TV Site,SLM,,,,NUT,,NM7P,Proposed 11-12-2021 NM7P,On Air November 2024\n"
	osmWA1ZMS = `{"type": "node", "id": 4220614657, "lat": 37.5172504, "lon": -79.5095016, "tags": {"communication:amateur_radio:callsign": "WA1ZMS", "communication:amateur_radio:repeater": "yes", "communication:amateur_radio:repeater:ctcss": "100.0", "communication:amateur_radio:repeater:frequency_out": "146.685", "communication:amateur_radio:repeater:modulation": "FM", "communication:amateur_radio:repeater:shift": "-0.6", "communication:amateur_radio:repeater:toneburst": "100.0", "man_made": "tower", "operator": "WA1ZMS", "tower:construction": "freestanding", "tower:type": "communication"}}`
)

func hearHam(t *testing.T, js string) Repeater {
	var h hearHamRow
	if err := json.Unmarshal([]byte(js), &h); err != nil {
		t.Fatal(err)
	}
	r, ok := hearHamRepeater(h, time.Date(2026, 10, 24, 0, 0, 0, 0, time.UTC))
	if !ok {
		t.Fatalf("row rejected: %s", js)
	}
	return r
}

func TestHearHam(t *testing.T) {
	r := hearHam(t, hhKC8NDZ)
	if r.OutputHz != 145_430_000 || r.InputHz != 144_830_000 || r.ToneEncode.String() != "107.2" || r.ToneDecode.String() != "107.2" ||
		r.State != "WV" || r.City != "Charleston" || r.Status != "off-air" || !r.Analog || r.LocPrecision != "approx" ||
		len(r.Linked) != 1 || r.Linked[0] != "IRLP 4873" {
		t.Errorf("%+v", r)
	}
	for city, want := range map[string]string{"Fresno, California": "CA", "Spokane, WA": "WA", "Vancouver, BC Canada": "", "Perrysville / EchoPiRLP #80065, OH USA": "OH", "Mount Davis PA": "PA", "Hays Mill PA": "PA", "Toronto ON": ""} {
		if _, st := hearHamState(city); st != want {
			t.Errorf("state of %q = %q, want %q", city, st, want)
		}
	}
}

func TestOSM(t *testing.T) {
	var e osmElem
	if err := json.Unmarshal([]byte(osmWA1ZMS), &e); err != nil {
		t.Fatal(err)
	}
	r, ok := osmRepeater(e, time.Now())
	if !ok || r.OutputHz != 146_685_000 || r.InputHz != 146_085_000 || r.ToneEncode.String() != "100.0" || r.Call != "WA1ZMS" || r.LocPrecision != "site" {
		t.Errorf("%+v", r)
	}
	// Frequencies in Hz or MHz, and nonsense outside the amateur bands.
	for in, want := range map[string]int64{"145350000": 145_350_000, "146.685": 146_685_000, "442.1 MHz": 442_100_000, "1466100000": 0} {
		if got := osmFreq(in); got != want {
			t.Errorf("osmFreq(%q) = %d, want %d", in, got, want)
		}
	}
}

func TestCoordinatorAndMerge(t *testing.T) {
	fetched := time.Date(2026, 10, 24, 0, 0, 0, 0, time.UTC)
	rows, err := parseARRLCSV(strings.NewReader(uvhfsCSV), SrcCoordinator+":uvhfs", "UT", fetched)
	if err != nil || len(rows) != 1 {
		t.Fatalf("%v %d", err, len(rows))
	}
	u := rows[0]
	if u.OutputHz != 145_350_000 || u.InputHz != 144_750_000 || u.ToneEncode.String() != "100.0" || u.ERPW != 100 ||
		u.AntennaAMSLm != 2215.9 || u.Status != "on-air" || u.Use != "open" || u.LocPrecision != "site" ||
		u.Sources[0].Updated.Format("2006-01-02") != "2025-08-25" {
		t.Errorf("uvhfs row %+v", u)
	}
	h := hearHam(t, hhWA7VHF)
	// HearHam lists WA7VHF at -600 kHz, UVHFS at 144.750 (also -600 kHz):
	// same machine, same place, one record, coordinator's fields first.
	merged, st := Merge([]Repeater{h, u, hearHam(t, hhKC8NDZ)})
	if st.Input != 3 || st.Output != 2 || st.Merged != 1 || st.Groups["coordinator:uvhfs+hearham"] != 1 {
		t.Fatalf("merge stats %+v", st)
	}
	var m Repeater
	for _, r := range merged {
		if r.Call == "WA7VHF" {
			m = r
		}
	}
	if m.ID != u.ID || len(m.Sources) != 2 || m.ERPW != 100 || len(m.Provenance["tone_encode"]) != 2 || len(m.Conflicts) != 0 {
		t.Errorf("merged %+v", m)
	}
	// A different tone on the same pair from another call is another machine.
	other := h
	other.ID, other.Call = "hearham:x", "N0CALL"
	other.ToneEncode = &Tone{Kind: "ctcss", Hz: 123.0}
	if _, st := Merge([]Repeater{u, other}); st.Merged != 0 {
		t.Error("different call and tone merged")
	}
	// The same call with a disagreeing tone merges, and says so.
	same := h
	same.ToneEncode = &Tone{Kind: "ctcss", Hz: 123.0}
	out, _ := Merge([]Repeater{u, same})
	if len(out) != 1 || len(out[0].Conflicts) != 1 || out[0].Conflicts[0] != "tone_encode" || out[0].ToneEncode.String() != "100.0" {
		t.Errorf("conflict: %+v", out)
	}
}

func TestRepeaterBookRow(t *testing.T) {
	// Field names as RepeaterBook's export returns them.
	r, ok := RepeaterBookRow(map[string]any{"State ID": "54", "Rptr ID": float64(123), "Frequency": "146.94000", "Input Freq": "146.34000",
		"PL": "103.5", "TSQ": "", "Callsign": "W8ZQ", "Nearest City": "Wheeling", "State": "West Virginia", "Country": "United States",
		"Lat": "40.06", "Long": "-80.72", "Precise": float64(0), "Use": "OPEN", "Operational Status": "On-air",
		"FM Analog": "Yes", "FM Bandwidth": "25 kHz", "DMR": "No", "EchoLink Node": "12345", "Last Update": "2026-03-01"}, time.Now())
	if !ok || r.ID != "repeaterbook:54-123" || r.OffsetHz() != -600_000 || r.ToneEncode.String() != "103.5" || r.ToneDecode != nil ||
		r.State != "WV" || r.LocPrecision != "approx" || r.Use != "open" || r.Status != "on-air" || r.Narrow || len(r.Linked) != 1 {
		t.Errorf("%+v", r)
	}
}

func TestStoreRoundTrip(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "r.json.gz"))
	if err != nil {
		t.Fatal(err)
	}
	s.Replace(SrcHearHam, []Repeater{hearHam(t, hhKC8NDZ), hearHam(t, hhWA7VHF)}, HearHamInfo)
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	s2, err := Open(s.path)
	if err != nil {
		t.Fatal(err)
	}
	hits := s2.Search(Query{Lat: 38.35, Lon: -81.63, RadiusKm: 50})
	if len(hits) != 1 || hits[0].Call != "KC8NDZ" {
		t.Fatalf("%+v", hits)
	}
	if hits := s2.Search(Query{Lat: 38.35, Lon: -81.63, RadiusKm: 50, OnAir: true}); len(hits) != 0 {
		t.Error("an off-air repeater passed OnAir")
	}
	if _, ok := s2.Get("hearham:16907"); !ok {
		t.Error("Get by member id")
	}
}
