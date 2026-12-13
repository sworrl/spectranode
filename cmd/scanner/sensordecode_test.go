package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// Fixtures are real devices from the test station's /api/sensors and
// /api/sensors/{key}/history (2026-10-24), heard_by and user dropped.
const (
	fxGasSCM  = `{"key":"ERT-SCM-43508077-","model":"ERT-SCM","id":"43508077","freq_mhz":912.6,"category":"meter","readings":{"Consumption":688600,"TamperEnc":0,"TamperPhy":2,"Type":12},"info":{"utility":"gas"},"lat":40.4406,"lon":-79.9959,"first_seen":"2026-10-24T01:39:00.2959728Z","last_seen":"2026-10-24T15:11:31.11156088Z","count":41}`
	fxSCMPlus = `{"key":"ERT-SCMplus-1554213460-","model":"ERT-SCM+","id":"1554213460","freq_mhz":912.6,"category":"meter","readings":{"Consumption":4217330,"EndpointType":7,"FrameSync":5795,"ProtocolID":30,"Tamper":3},"lat":40.4406,"lon":-79.9959,"first_seen":"2026-10-24T01:39:50.145330122Z","last_seen":"2026-10-24T15:11:30.444166475Z","count":43}`
	fxIDM     = `{"key":"ERT-IDM-1554213460-","model":"ERT-IDM","id":"1554213460","freq_mhz":912.6,"category":"meter","readings":{"ApplicationVersion":4,"AsynchronousCounters":0,"ConsumptionIntervalCount":206,"ERTType":7,"HammingCode":198,"LastConsumptionCount":4217321,"ModuleProgrammingState":188,"PacketLength":92,"PacketTypeID":28,"Preamble":1431639715,"SerialNumberCRC":23402,"TransmitTimeOffset":1608},"info":{"PowerOutageFlags":"AAIAAAAA","TamperCounters":"ARMAKQMA","utility":"electric"},"lat":40.4406,"lon":-79.9959,"first_seen":"2026-10-24T01:39:49.845258962Z","last_seen":"2026-10-24T15:11:30.119287717Z","count":40}`
	fxFord    = `{"key":"Ford-6b09abf2-","model":"Ford","id":"6b09abf2","category":"tpms","readings":{"learn":0,"moving":0,"pressure_PSI":64.25,"temperature_C":7},"info":{"code":"013fa5","type":"TPMS","unknown":"80","unknown_3":"1"},"lat":40.4406,"lon":-79.9959,"rssi":-4.5,"snr":19.6,"first_seen":"2026-10-24T14:27:57.887290119Z","last_seen":"2026-10-24T14:28:56.363381745Z","count":12}`
	fxRtlSCMp = `{"key":"SCMplus-1550272564-","model":"SCMplus","id":"1550272564","freq_mhz":915.022,"category":"other","readings":{"Consumption":4157018,"EndpointID":1550272564},"info":{"EndpointType":"0x07","MeterType":"Electric","PacketCRC":"0x76B3","ProtocolID":"0x1E","Tamper":"0x0003"},"lat":40.4406,"lon":-79.9959,"rssi":-9.6,"snr":24.1,"first_seen":"2026-10-24T13:37:49.205709633Z","last_seen":"2026-10-24T13:37:49.205709633Z","count":1}`
	fxRtlNet  = `{"key":"NETIDM-1550272564-","model":"NETIDM","id":"1550272564","freq_mhz":915.023,"category":"meter","readings":{"ApplicationVersion":4,"ConsumptionIntervalCount":157,"ERTSerialNumber":1550272564,"ERTType":23,"LastConsumptionCount":-2118082480,"LastGenerationCount":63,"MeterIdCRC":44415,"ModuleProgrammingState":188,"PacketCRC":22486,"PacketLength":92,"TransmitTimeOffset":2848},"info":{"MeterType":"Electric","PacketTypeID":"0x1C","TamperCounters":"0x000300A80300","Unknown_field_1":"0x00000000000000","Unknown_field_2":"0x6E5608"},"lat":40.4406,"lon":-79.9959,"rssi":-9.6,"snr":25.5,"first_seen":"2026-10-24T13:37:48.94456391Z","last_seen":"2026-10-24T13:37:48.94456391Z","count":1}`
	fxRtlIDM  = `{"key":"IDM-1550272564-","model":"IDM","id":"1550272564","freq_mhz":915.023,"category":"meter","readings":{"ApplicationVersion":4,"AsynchronousCounters":0,"ConsumptionIntervalCount":157,"ERTSerialNumber":1550272564,"ERTType":23,"LastConsumptionCount":4157014,"MeterIdCRC":44415,"ModuleProgrammingState":188,"PacketCRC":22486,"PacketLength":92,"TransmitTimeOffset":2848},"info":{"MeterType":"Electric","PacketTypeID":"0x1C","PowerOutageFlags":"0x000000000000","TamperCounters":"0x000300A80300"},"lat":40.4406,"lon":-79.9959,"rssi":-9.6,"snr":25.5,"first_seen":"2026-10-24T13:37:48.94416457Z","last_seen":"2026-10-24T13:37:48.94416457Z","count":1}`
	fxGasHist = `[{"t":"2026-10-24T13:34:31.13719386Z","v":{"Consumption":688574,"TamperEnc":0,"TamperPhy":2,"Type":12}},{"t":"2026-10-24T13:47:00.65680075Z","v":{"Consumption":688588,"TamperEnc":0,"TamperPhy":2,"Type":12}},{"t":"2026-10-24T14:35:45.145943283Z","v":{"Consumption":688598,"TamperEnc":0,"TamperPhy":2,"Type":12}},{"t":"2026-10-24T14:45:00.11120071Z","v":{"Consumption":688598,"TamperEnc":0,"TamperPhy":2,"Type":12}},{"t":"2026-10-24T15:02:00.633315746Z","v":{"Consumption":688600,"TamperEnc":0,"TamperPhy":2,"Type":12}},{"t":"2026-10-24T15:10:16.114850138Z","v":{"Consumption":688600,"TamperEnc":0,"TamperPhy":2,"Type":12}},{"t":"2026-10-24T15:11:31.11156088Z","v":{"Consumption":688600,"TamperEnc":0,"TamperPhy":2,"Type":12}},{"t":"2026-10-24T15:24:01.097524624Z","v":{"Consumption":688600,"TamperEnc":0,"TamperPhy":2,"Type":12}}]`
	fxIDMHist = `[{"t":"2026-10-24T13:54:15.195604104Z","v":{"ApplicationVersion":4,"AsynchronousCounters":0,"ConsumptionIntervalCount":190,"ERTType":7,"HammingCode":198,"LastConsumptionCount":4216803,"ModuleProgrammingState":188,"PacketLength":92,"PacketTypeID":28,"Preamble":1431639715,"SerialNumberCRC":23402,"TransmitTimeOffset":4252}},{"t":"2026-10-24T14:40:23.580181553Z","v":{"ApplicationVersion":4,"AsynchronousCounters":0,"ConsumptionIntervalCount":200,"ERTType":7,"HammingCode":198,"LastConsumptionCount":4217141,"ModuleProgrammingState":188,"PacketLength":92,"PacketTypeID":28,"Preamble":1431639715,"SerialNumberCRC":23402,"TransmitTimeOffset":543}},{"t":"2026-10-24T14:44:24.392428468Z","v":{"ApplicationVersion":4,"AsynchronousCounters":0,"ConsumptionIntervalCount":200,"ERTType":7,"HammingCode":198,"LastConsumptionCount":4217141,"ModuleProgrammingState":188,"PacketLength":92,"PacketTypeID":28,"Preamble":1431639715,"SerialNumberCRC":23402,"TransmitTimeOffset":4397}},{"t":"2026-10-24T15:02:29.190245972Z","v":{"ApplicationVersion":4,"AsynchronousCounters":0,"ConsumptionIntervalCount":204,"ERTType":7,"HammingCode":198,"LastConsumptionCount":4217267,"ModuleProgrammingState":188,"PacketLength":92,"PacketTypeID":28,"Preamble":1431639715,"SerialNumberCRC":23402,"TransmitTimeOffset":2554}},{"t":"2026-10-24T15:11:30.119287717Z","v":{"ApplicationVersion":4,"AsynchronousCounters":0,"ConsumptionIntervalCount":206,"ERTType":7,"HammingCode":198,"LastConsumptionCount":4217321,"ModuleProgrammingState":188,"PacketLength":92,"PacketTypeID":28,"Preamble":1431639715,"SerialNumberCRC":23402,"TransmitTimeOffset":1608}}]`
	// rtlamr IDM line quoted in rtl_433's ert_idm.c (a real capture, with intervals)
	fxAMRIDMLine = `{"Time":"2020-06-25T08:22:52.404629556-04:00","Offset":1835008,"Length":229376,"Type":"IDM","Message":{"Preamble":1431639715,"PacketTypeID":28,"PacketLength":92,"HammingCode":198,"ApplicationVersion":4,"ERTType":7,"ERTSerialNumber":11278109,"ConsumptionIntervalCount":246,"ModuleProgrammingState":188,"TamperCounters":"QgUWry0H","AsynchronousCounters":0,"PowerOutageFlags":"QUgmCEEF","LastConsumptionCount":339972,"DifferentialConsumptionIntervals":[0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,1,0,0,0,0,0,0,0,0,0,1,0,0,0,0,0,0,0,0,0,1,0,0],"TransmitTimeOffset":476,"SerialNumberCRC":60090,"PacketCRC":31799}}`
)

func fixture(t *testing.T, js string) *Sensor {
	t.Helper()
	var s Sensor
	if err := json.Unmarshal([]byte(js), &s); err != nil {
		t.Fatal(err)
	}
	return &s
}

func hist(t *testing.T, js string) []SensorPoint {
	t.Helper()
	var h []SensorPoint
	if err := json.Unmarshal([]byte(js), &h); err != nil {
		t.Fatal(err)
	}
	return h
}

func field(fs []DecodedField, key string) *DecodedField {
	for i := range fs {
		if fs[i].Key == key {
			return &fs[i]
		}
	}
	return nil
}

type want struct{ key, label, value, unit, group, alt, note string }

func check(t *testing.T, name string, fs []DecodedField, ws []want) {
	t.Helper()
	for _, w := range ws {
		f := field(fs, w.key)
		if f == nil {
			t.Errorf("%s: no %s in %+v", name, w.key, fs)
			continue
		}
		if w.label != "" && f.Label != w.label || w.value != "" && f.Value != w.value || w.unit != "" && f.Unit != w.unit ||
			w.group != "" && f.Group != w.group || w.alt != "" && f.Alt != w.alt || w.note != "" && !strings.Contains(f.Note, w.note) {
			t.Errorf("%s %s: got %+v, want %+v", name, w.key, *f, w)
		}
	}
}

func TestDecodeMeters(t *testing.T) {
	cases := []struct {
		name, js, hist string
		ws             []want
		summary        string
	}{
		{"gas SCM", fxGasSCM, fxGasHist, []want{
			{key: "Type", label: "ERT type", value: "12 (gas)", group: "device", note: "4 gas, 1 electric"},
			{key: "Consumption", label: "Meter reading", value: "688,600", group: "reading", note: "cubic feet"},
			{key: "_rate", value: "3.1", unit: "per hour", note: "39 min"},
			{key: "TamperPhy", label: "Physical tamper", value: "2", group: "status", note: "Steady across 8 readings"},
			{key: "TamperEnc", label: "Encoder tamper", value: "0", group: "status"},
		}, "Gas meter · reads 688,600 · about 3.1 an hour · no new tamper"},
		{"SCM+ rtlamr", fxSCMPlus, "", []want{
			{key: "EndpointType", value: "7 (electric)", group: "device"},
			{key: "Consumption", value: "4,217,330", note: "10 Wh"},
			{key: "Tamper", label: "Tamper flags", value: "0x0003", group: "status"},
			{key: "FrameSync", value: "0x16A3", group: "protocol"},
			{key: "ProtocolID", value: "0x1E", group: "protocol"},
		}, "Electric meter · reads 4,217,330"},
		{"IDM rtlamr", fxIDM, fxIDMHist, []want{
			{key: "ERTType", value: "7 (electric)"},
			{key: "LastConsumptionCount", label: "Meter reading", value: "4,217,321"},
			// interval boundaries 14:39:49.6 and 15:09:49.6: 180 in 30 min
			{key: "_rate", label: "Usage rate", value: "360", unit: "per hour", note: "10 Wh steps (about 3.6 kW)"},
			{key: "TamperCounters", value: "01 13 00 29 03 00", group: "status"},
			{key: "PowerOutageFlags", value: "flagged in 1 of the last 47 intervals", note: "about 1 h 5 min ago"},
			{key: "TransmitTimeOffset", value: "100.5", unit: "s"},
			{key: "ConsumptionIntervalCount", label: "Interval number", value: "206"},
			{key: "ModuleProgrammingState", value: "0xBC", group: "device"},
			{key: "Preamble", value: "0x555516A3", group: "protocol"},
			{key: "SerialNumberCRC", value: "0x5B6A", group: "protocol"},
		}, "Electric meter · reads 4,217,321 · about 360 an hour · outage flag in 1 of the last 47 intervals"},
		{"SCMplus rtl_433 filed as other", fxRtlSCMp, "", []want{
			{key: "EndpointType", value: "7 (electric)"},
			{key: "Consumption", value: "4,157,018"},
			{key: "Tamper", value: "0x0003"},
			{key: "EndpointID", value: "1550272564", group: "protocol"},
			{key: "PacketCRC", value: "0x76B3", group: "protocol"},
		}, "Electric meter · reads 4,157,018"},
		{"NETIDM rtl_433 on an IDM meter", fxRtlNet, "", []want{
			{key: "ERTType", value: "7 (electric)", note: "Sent as 0x17"},
			{key: "_layout", value: "probably the wrong layout", note: "ERT type 7 meters send IDM"},
			{key: "LastConsumptionCount", label: "Consumed (total)", value: "2,176,884,816"},
			{key: "LastGenerationCount", label: "Generated (total)", value: "63"},
			{key: "Unknown_field_2", group: "protocol"},
		}, "Electric meter · wrong layout, see IDM"},
		{"IDM rtl_433", fxRtlIDM, "", []want{
			{key: "LastConsumptionCount", value: "4,157,014"},
			{key: "PowerOutageFlags", value: "none in the last 3 h 55 min"},
			{key: "TamperCounters", value: "00 03 00 A8 03 00"},
			{key: "PacketTypeID", value: "0x1C", group: "protocol"},
		}, "Electric meter · reads 4,157,014 · no outage in 3 h 55 min"},
	}
	for _, c := range cases {
		s := fixture(t, c.js)
		var h []SensorPoint
		if c.hist != "" {
			h = hist(t, c.hist)
		}
		fs, sum := decodeSensor(s, h)
		check(t, c.name, fs, c.ws)
		if sum != c.summary {
			t.Errorf("%s summary %q, want %q", c.name, sum, c.summary)
		}
		if f := field(fs, "_rate"); f != nil && f.Group != "reading" {
			t.Errorf("%s rate group %q", c.name, f.Group)
		}
	}
}

func TestDecodeTPMS(t *testing.T) {
	fs, sum := decodeSensor(fixture(t, fxFord), nil)
	check(t, "ford", fs, []want{
		{key: "pressure_PSI", label: "Tire pressure", value: "64.2", unit: "psi", alt: "443 kPa", group: "reading"},
		{key: "temperature_C", label: "Temperature", value: "44.6", unit: "°F", alt: "7.0 °C"},
		{key: "moving", label: "Mode", value: "parked", group: "status", note: "every 6 hours"},
		{key: "unknown", value: "0x80", group: "protocol"},
		{key: "code", group: "protocol"},
	})
	if field(fs, "learn") != nil || field(fs, "type") != nil {
		t.Errorf("learn and type should fold into Mode: %+v", fs)
	}
	if sum != "Tire sensor · 64.2 psi · 44.6 °F · parked" {
		t.Errorf("summary %q", sum)
	}
}

// Field names from rtl_433's DATA_FORMAT.md and its security decoders; the
// station hasn't heard one of these yet, so the lines are from the test
// above (TestSensorCategories) in rtl_433's output format.
func TestDecodeWeatherSecurity(t *testing.T) {
	st := newSensorStore(t.TempDir())
	w, _ := st.ingest([]byte(`{"time":"2026-10-23 20:41:02","model":"Acurite-5n1","message_type":56,"id":1234,"channel":"A","battery_ok":1,"wind_avg_km_h":7.2,"wind_dir_deg":315,"temperature_F":51.4,"humidity":63,"rain_mm":12.3,"mic":"CHECKSUM"}`), "T0", 0, 0)
	check(t, "acurite", w.Decoded, []want{
		{key: "wind_avg_km_h", label: "Wind", value: "4.5", unit: "mph", alt: "7.2 km/h"},
		{key: "wind_dir_deg", label: "Wind from", value: "315° NW"},
		{key: "rain_mm", label: "Rain total", value: "0.48", unit: "in", note: "last reset"},
		{key: "battery_ok", label: "Battery", value: "good", group: "status"},
		{key: "message_type", label: "Message type", group: "protocol"},
		{key: "_channel", value: "A", group: "device"},
	})
	if w.Summary != "Weather sensor · 51.4 °F · 63% · 4.5 mph" {
		t.Errorf("weather summary %q", w.Summary)
	}
	sec, _ := st.ingest([]byte(`{"time":"2026-10-23 20:41:23","model":"Interlogix-Security","subtype":"contact","id":"a1b2c3","battery_ok":0,"switch1":"OPEN"}`), "T0", 0, 0)
	check(t, "interlogix", sec.Decoded, []want{{key: "switch1", label: "Input 1", value: "open"}, {key: "battery_ok", value: "LOW"}})
	if sec.Summary != "Door / window sensor · open · battery LOW" {
		t.Errorf("security summary %q", sec.Summary)
	}
}

func TestIDMIntervals(t *testing.T) {
	st := newSensorStore(t.TempDir())
	s, ok := st.ingestAMR([]byte(fxAMRIDMLine), "T0", 0, 0)
	if !ok || len(s.Series["DifferentialConsumptionIntervals"]) != 47 {
		t.Fatalf("intervals not kept: %+v", s)
	}
	check(t, "idm intervals", s.Decoded, []want{
		{key: "_rate", label: "Usage, last hour", value: "0"},
		{key: "DifferentialConsumptionIntervals", label: "Usage, last 3 h 55 min", value: "3", note: "busiest 1 in 5 minutes"},
		{key: "TamperCounters", value: "42 05 16 AF 2D 07"},
	})
	if h := st.history(s.Key); len(h) != 1 || len(h[0].A["DifferentialConsumptionIntervals"]) != 47 {
		t.Errorf("history kept no intervals: %+v", h)
	}
	// a second message within the hour adds no second copy of the array
	st.ingestAMR([]byte(fxAMRIDMLine), "T0", 0, 0)
	if h := st.history(s.Key); len(h) != 2 || h[1].A != nil {
		t.Errorf("second point should skip A: %+v", h)
	}
	iv := meterIntervals([][]SensorPoint{st.history(s.Key)})
	if len(iv) != 47 {
		t.Errorf("%d merged intervals, want 47 (repeats land on the same slots)", len(iv))
	}
	// QUgmCEEF = 41 48 26 08 41 05: bit 46-i set marks interval i
	b, _ := bytesOf("QUgmCEEF")
	bits := outageBits(b, 47)
	if !bits[0] || bits[1] || !bits[46] {
		t.Errorf("outage bits %v", bits)
	}
}

func TestMeterCharts(t *testing.T) {
	s := fixture(t, fxGasSCM)
	cs := sensorCharts(*s, hist(t, fxGasHist), nil, nil)
	var rate *SensorChart
	for i := range cs {
		if cs[i].Key == "usage_rate" {
			rate = &cs[i]
		}
	}
	if rate == nil || rate.Unit != "meter units, likely ft³ per hour" || len(rate.Series[0].Pts) < 3 {
		t.Fatalf("charts %+v", cs)
	}
	// 13:34:31 -> 13:47:00, 14 counts in 12.5 min
	if p := rate.Series[0].Pts[0]; p[1] < 67 || p[1] > 68 {
		t.Errorf("first rate %v", p)
	}
	f := fixture(t, fxFord)
	if cs := sensorCharts(*f, []SensorPoint{{V: f.Readings}}, nil, nil); len(cs) != 0 {
		t.Errorf("one reading should chart nothing: %+v", cs)
	}
}

func TestHelpers(t *testing.T) {
	for in, out := range map[string]string{"LastConsumptionCount": "Last consumption count", "ERTType": "ERT type", "Unknown_field_1": "Unknown field 1",
		"PacketCRC": "Packet CRC", "battery_ok": "Battery ok", "ModuleProgrammingState": "Module programming state"} {
		if got := humanize(in); got != out {
			t.Errorf("humanize(%q) = %q, want %q", in, got, out)
		}
	}
	for v, out := range map[float64]string{4157018: "4,157,018", 999: "999", -2118082480: "-2,118,082,480", 0: "0"} {
		if got := fnum(v, 0); got != out {
			t.Errorf("fnum(%v) = %q", v, got)
		}
	}
	if d, ok := wrapDelta(16777200, 20, 1<<24); !ok || d != 36 {
		t.Errorf("wrap %v %v", d, ok)
	}
	if _, ok := wrapDelta(5000, 100, 1<<24); ok {
		t.Error("a drop mid-range is a reset, not a wrap")
	}
	if ertCommodity(0x17) != "electric" || ertCommodity(12) != "gas" || ertCommodity(3) != "water" || ertCommodity(6) != "" {
		t.Error("ertCommodity")
	}
}
