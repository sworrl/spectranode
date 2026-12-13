package main

import (
	"strings"
	"testing"
)

// Lines in rtl_433's (-F json -M level) and rtlamr's (-format=json) output formats.
func TestSensorCategories(t *testing.T) {
	st := newSensorStore(t.TempDir())
	cases := []struct{ line, cat string }{
		{`{"time":"2026-10-23 20:41:02","model":"Acurite-5n1","message_type":56,"id":1234,"channel":"A","battery_ok":1,"wind_avg_km_h":7.2,"temperature_F":51.4,"humidity":63,"mic":"CHECKSUM","rssi":-12.1,"snr":14.2}`, "weather"},
		{`{"time":"2026-10-23 20:41:10","model":"Fineoffset-WH65B","id":77,"battery_ok":1,"temperature_C":11.2,"humidity":70,"rain_mm":12.3,"mic":"CRC","freq":914.98}`, "weather"},
		{`{"time":"2026-10-23 20:41:20","model":"Schrader","type":"TPMS","flags":"0","id":"0A1B2C3D","pressure_kPa":230.0,"temperature_C":18.0,"mic":"CRC"}`, "tpms"},
		{`{"time":"2026-10-23 20:41:21","model":"Toyota","type":"TPMS","id":"1a2b3c4d","status":128,"pressure_PSI":32.5,"temperature_C":20,"mic":"CRC"}`, "tpms"},
		{`{"time":"2026-10-23 20:41:22","model":"Generic-Remote","id":4321,"cmd":5,"tristate":"ZZ01"}`, "remote"},
		{`{"time":"2026-10-24 13:37:49","model":"SCMplus","id":1550272564,"ProtocolID":30,"EndpointType":7,"EndpointID":1550272564,"Consumption":4157018,"Tamper":0,"PacketCRC":1,"mic":"CRC","freq":915.022}`, "meter"},
		{`{"time":"2026-10-23 20:41:23","model":"Interlogix-Security","subtype":"contact","id":"a1b2c3","battery_ok":1,"switch1":"OPEN"}`, "security"},
	}
	for _, c := range cases {
		s, ok := st.ingest([]byte(c.line), "T0", 39.7, -80.00)
		if !ok || s.Category != c.cat {
			t.Errorf("%s: got %+v, want %s", c.line[:60], s, c.cat)
		}
	}
	m, ok := st.ingestAMR([]byte(`{"Time":"2026-10-23T20:41:30Z","Offset":0,"Length":0,"Type":"SCM","Message":{"ID":12345678,"Type":7,"TamperPhy":0,"TamperEnc":0,"Consumption":2345678,"ChecksumVal":12345}}`), "T0", 39.7, -80.00)
	if !ok || m.Category != "meter" || m.Readings["Consumption"] != 2345678 || m.Info["utility"] != "electric" {
		t.Errorf("meter %+v", m)
	}
	if m.ID != "12345678" {
		t.Errorf("meter id %q", m.ID)
	}
	plus, _ := st.ingestAMR([]byte(`{"Type":"SCM+","Message":{"FrameSync":5795,"ProtocolID":30,"EndpointType":7,"EndpointID":1551074586,"Consumption":7540335,"Tamper":0,"PacketCRC":1}}`), "T0", 39.7, -80.00)
	if plus == nil || strings.ContainsAny(plus.Key, "+#/ ") || plus.ID != "1551074586" {
		t.Errorf("SCM+ key %+v", plus)
	}
	if h := st.history(m.Key); len(h) != 1 || h[0].Lat != 39.7 {
		t.Errorf("history %+v", h)
	}
	if n := len(st.list()); n != 9 {
		t.Errorf("%d sensors, want 9", n)
	}
	st.ingest([]byte(cases[0].line), "T1", 39.7, -80.00)
	for _, s := range st.list() {
		if s.Model == "Acurite-5n1" && (len(s.HeardBy) != 2 || s.HeardBy["T0"].BestRSSI != -12.1 || s.Count != 2) {
			t.Errorf("heard_by %+v", s.HeardBy)
		}
	}
}
