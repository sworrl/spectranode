package main

import (
	"log/slog"
	"testing"
	"time"
)

func TestVehicles(t *testing.T) {
	s := &service{cfg: config{DataDir: t.TempDir()}, log: slog.Default()}
	s.sensors = newSensorStore(t.TempDir())
	s.vehicles = newVehicleStore(s)
	// a real Ford TPMS decode from this station (rtl_433 25.12)
	line := `{"time":"2026-10-24 10:28:56","model":"Ford","type":"TPMS","id":"6b09abf2","pressure_PSI":64.25,"temperature_C":7,"moving":0,"learn":0,"mic":"CHECKSUM","rssi":-4.5}`
	sn, ok := s.sensors.ingest([]byte(line), "ISSRX", 39.7, -80.00)
	if !ok || sn.Category != "tpms" {
		t.Fatalf("ingest %+v", sn)
	}
	if _, err := s.vehicles.put(Vehicle{ID: "Bad ID!", Name: "x", Layout: "car"}); err == nil {
		t.Error("bad id accepted")
	}
	v, err := s.vehicles.put(Vehicle{ID: "rv", Name: "Station RV", Layout: "dually", LowPSI: 70, HighPSI: 90, HotC: 70,
		Wheels: []Wheel{{Pos: "RRO", Sensor: sn.Key}, {Pos: "LF", Dead: true}}})
	if err != nil || len(v.Wheels) != 6 || v.Wheels[0].Pos != "LF" || !v.Wheels[0].Dead || v.Wheels[5].Sensor != sn.Key {
		t.Fatalf("put %+v %v", v, err)
	}
	if !s.vehicles.claimed() {
		t.Error("claimed")
	}
	now := s.vehicles.now()
	w := now[0].Wheels[5]
	if w.PSI == nil || *w.PSI != 64.3 || w.TempC == nil || *w.TempC != 7 || w.Status != "low" {
		t.Errorf("wheel %+v", w)
	}
	if now[0].Wheels[1].Status != "unassigned" || now[0].Wheels[0].Status != "dead" {
		t.Errorf("empty wheels %+v %+v", now[0].Wheels[0], now[0].Wheels[1])
	}
	s.vehicles.check(sn)
	s.vehicles.check(sn) // same alert within the hour: once
	if len(s.vehicles.alerts) != 1 || s.vehicles.alerts[0].Kind != "low" {
		t.Errorf("alerts %+v", s.vehicles.alerts)
	}
	if p, _ := tpmsPSI(map[string]float64{"pressure_kPa": 250}); p < 36.2 || p > 36.3 {
		t.Errorf("kPa %v", p)
	}
	h := []SensorPoint{{T: time.Now().Add(-50 * time.Minute), V: map[string]float64{"pressure_PSI": 75}},
		{T: time.Now(), V: map[string]float64{"pressure_PSI": 70}}}
	if r := dropRate(h); r < 5.9 || r > 6.1 {
		t.Errorf("drop %v psi/h", r)
	}
	if c := s.vehicles.candidates(); len(c) != 0 {
		t.Errorf("claimed sensor offered as candidate %+v", c)
	}
}
