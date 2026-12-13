package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEvalADSBChecks(t *testing.T) {
	adsb := &ADSBStats{
		GainDB:        49.6,
		SignalDBFS:    -9.2,
		NoiseDBFS:     -24.1, // severely elevated > -25
		PeakDBFS:      -1.2,
		StrongPct:     6.5, // warn > 4%
		MaxRangeKm:    85.0,
		MessagesValid: 1400,
		TracksAll:     12,
		TracksSingle:  2,
	}
	checks := evalADSBChecks(adsb, nil)
	byID := map[string]DiagCheck{}
	for _, c := range checks {
		byID[c.ID] = c
	}
	if byID["antenna_floor"].Status != "bad" {
		t.Fatalf("expected antenna_floor bad for -24.1 dBFS, got %s (%s)", byID["antenna_floor"].Status, byID["antenna_floor"].Detail)
	}
	if byID["adc_headroom"].Status != "warn" || !strings.Contains(byID["adc_headroom"].Action, "42") {
		t.Fatalf("expected adc_headroom warn with gain reduction advice, got %+v", byID["adc_headroom"])
	}
	if byID["ref_beacon"].Status != "ok" {
		t.Fatalf("expected ref_beacon ok, got %+v", byID["ref_beacon"])
	}
}

func TestEvalAntennaFloor(t *testing.T) {
	if c := evalAntennaFloor(-90.0, true, "wide FFT"); c.Status != "warn" {
		t.Fatalf("expected warn for -90 dBFS (open coax/dead antenna), got %+v", c)
	}
	if c := evalAntennaFloor(-70.0, true, "wide FFT"); c.Status != "ok" {
		t.Fatalf("expected ok for -70 dBFS, got %+v", c)
	}
	if c := evalAntennaFloor(-50.0, true, "wide FFT"); c.Status != "bad" {
		t.Fatalf("expected bad for -50 dBFS (severe broadband RFI), got %+v", c)
	}
}

func TestEvalPPMDrift(t *testing.T) {
	c := evalPPMDrift(34, []float64{5.2, 5.5, 5.4})
	if c.Status != "warn" {
		t.Fatalf("expected warn for +5.4 ppm drift, got %+v", c)
	}
	if !strings.Contains(c.Action, "39") {
		t.Fatalf("expected recommendation to adjust PPM to 39, got %q", c.Action)
	}
	okC := evalPPMDrift(34, []float64{-0.4, -0.2, 0.1})
	if okC.Status != "ok" {
		t.Fatalf("expected ok for -0.2 ppm drift, got %+v", okC)
	}
}

func TestEvalUSBPower(t *testing.T) {
	dir := t.TempDir()
	devDir := filepath.Join(dir, "bus/usb/devices/1-14.1")
	if err := os.MkdirAll(filepath.Join(devDir, "power"), 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(devDir, "speed"), []byte("480\n"), 0o644)
	os.WriteFile(filepath.Join(devDir, "power/control"), []byte("auto\n"), 0o644)

	spd, pwr := usbSysfsInfo(dir, "1-14.1")
	if spd != "480" || pwr != "auto" {
		t.Fatalf("unexpected sysfs info: speed=%q power=%q", spd, pwr)
	}
	cWarn := evalUSBPower(RadioUSBDiag{VMPort: "1-14.1", HostPort: "1-14.1", SpeedMbps: spd, PowerControl: pwr}, true, 12.0)
	if cWarn.Status != "warn" {
		t.Fatalf("expected warn for power/control=auto, got %+v", cWarn)
	}

	os.WriteFile(filepath.Join(devDir, "power/control"), []byte("on\n"), 0o644)
	spd, pwr = usbSysfsInfo(dir, "1-14.1")
	cOK := evalUSBPower(RadioUSBDiag{VMPort: "1-14.1", HostPort: "1-14.1", SpeedMbps: spd, PowerControl: pwr}, true, 12.0)
	if cOK.Status != "ok" {
		t.Fatalf("expected ok for power/control=on, got %+v", cOK)
	}
}
