package main

import (
	"reflect"
	"testing"
)

// The real VM 150 config from proxmox-host (2026-10-24), with a pending section.
const conf150 = `agent: enabled=1
memory: 6144
name: spectranode
usb0: host=1-2
usb1: host=1-10.4
usb2: host=0a12:0001
usb3: host=1-10.1,usb3=1

[PENDING]
memory: 8192
usb4: host=1-5
`

func TestParseConf(t *testing.T) {
	got := parseConf(conf150)
	want := []passthrough{{"usb0", "1-2"}, {"usb1", "1-10.4"}, {"usb3", "1-10.1"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestHubOf(t *testing.T) {
	for _, c := range []struct {
		port, hub string
		n         int
		root      bool
		dev, dir  string
	}{
		{"1-2", "1", 2, true, "usb1-port2", "/sys/bus/usb/devices/1-0:1.0/usb1-port2"},
		{"1-10.4", "1-10", 4, false, "1-10-port4", "/sys/bus/usb/devices/1-10:1.0/1-10-port4"},
		{"2-1.3.2", "2-1.3", 2, false, "2-1.3-port2", "/sys/bus/usb/devices/2-1.3:1.0/2-1.3-port2"},
	} {
		hub, n, root := hubOf(c.port)
		if hub != c.hub || n != c.n || root != c.root || portDevName(c.port) != c.dev || portDir(c.port) != c.dir {
			t.Errorf("%s: %s %d %v %s %s", c.port, hub, n, root, portDevName(c.port), portDir(c.port))
		}
	}
	pts := parseConf(conf150)
	if s := siblings(pts, "1-10.1"); !reflect.DeepEqual(s, []string{"1-10.4"}) {
		t.Errorf("siblings 1-10.1: %v", s)
	}
	if s := siblings(pts, "1-2"); len(s) != 0 {
		t.Errorf("root port has no siblings: %v", s)
	}
}

func TestDeviceArgs(t *testing.T) {
	cmd := `/usr/bin/kvm \
  -device 'usb-host,bus=xhci.0,port=1,hostbus=1,hostport=2,id=usb0' \
  -device 'usb-host,bus=xhci.0,port=2,hostbus=1,hostport=10.4,id=usb1' \
  -device 'usb-host,bus=xhci.0,port=4,hostbus=1,hostport=10.1,id=usb3' \`
	a, err := findDeviceArgs(cmd, "usb1")
	if err != nil || a != "usb-host,bus=xhci.0,port=2,hostbus=1,hostport=10.4,id=usb1" {
		t.Fatalf("%q %v", a, err)
	}
	if _, err := findDeviceArgs(cmd, "usb"); err == nil {
		t.Fatal("matched a prefix")
	}
}

func TestInfoUSB(t *testing.T) {
	m := parseInfoUSB(`  Device 0.2, Port 1, Speed 480 Mb/s, Product QEMU USB Tablet, ID: tablet
  Device 2.0, Port 1, Speed 480 Mb/s, Product R820T-ISS, ID: usb0
  Device 2.0, Port 2, Speed 1.5 Mb/s, Product USB Host Device, ID: usb1
  Device 2.2, Port 4, Speed 480 Mb/s, Product R820T-VOICE, ID: usb3`)
	if v := m["usb0"]; !v.Attached || v.Port != "1" || v.Product != "R820T-ISS" {
		t.Fatalf("%+v", v)
	}
	if v := m["usb3"]; !v.Attached || v.Port != "4" || v.Product != "R820T-VOICE" {
		t.Fatalf("%+v", v)
	}
	if v := m["usb1"]; v.Attached {
		t.Fatalf("placeholder USB Host Device should not be attached: %+v", v)
	}
}

func TestPlanRelocations(t *testing.T) {
	pts := []passthrough{
		{ID: "usb0", Port: "1-1"},
		{ID: "usb1", Port: "1-10.4"},
		{ID: "usb3", Port: "1-10.1"},
	}
	seenMap := map[string]seen{
		"1-1":    {Serial: "ADSB1090"},
		"1-10.4": {Serial: "ISSRX"},
		"1-10.1": {Serial: "VOICERX"},
	}
	present := map[string]hostDev{
		"1-1": {Present: true, Serial: "ADSB1090"},
	}
	hostRTL := map[string]string{
		"ADSB1090": "1-1",
		"ISSRX":    "1-14.4",
		"VOICERX":  "1-14.1",
	}
	claimed := map[string]bool{
		"1-1":    true,
		"1-10.4": true,
		"1-10.1": true,
		"1-14.1": true, // already claimed by another VM
	}
	got := planRelocations(pts, seenMap, present, hostRTL, claimed)
	want := []relocation{
		{ID: "usb1", OldPort: "1-10.4", NewPort: "1-14.4", Serial: "ISSRX"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v want %+v", got, want)
	}
}
