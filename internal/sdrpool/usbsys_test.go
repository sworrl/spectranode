package sdrpool

import (
	"os"
	"path/filepath"
	"testing"
)

func fakeDev(t *testing.T, root, port string, attrs map[string]string) {
	d := filepath.Join(root, "bus/usb/devices", port)
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	for k, v := range attrs {
		os.WriteFile(filepath.Join(d, k), []byte(v+"\n"), 0o644)
	}
}

func TestListRTL(t *testing.T) {
	root := t.TempDir()
	fakeDev(t, root, "4-4", map[string]string{"idVendor": "0bda", "idProduct": "2838", "serial": "VOICERX", "busnum": "4", "devnum": "12", "authorized": "1"})
	fakeDev(t, root, "4-1", map[string]string{"idVendor": "0bda", "idProduct": "2832", "serial": ROMSerial, "product": "RTL2832U", "busnum": "4", "devnum": "13", "authorized": "1"})
	fakeDev(t, root, "4-3", map[string]string{"idVendor": "0a12", "idProduct": "0001"})     // Bluetooth: not ours
	fakeDev(t, root, "4-4:1.0", map[string]string{"idVendor": "0bda", "idProduct": "2838"}) // an interface, not a device
	got := ListRTL(root)
	if len(got) != 2 || got[0].Port != "4-1" || got[1].Port != "4-4" {
		t.Fatalf("%+v", got)
	}
	if !got[0].ROMDefault() || got[1].ROMDefault() {
		t.Fatalf("ROM default detection: %+v", got)
	}
	if got[1].Bus != 4 || got[1].Dev != 12 || !got[1].Authorized {
		t.Fatalf("%+v", got[1])
	}
}

func TestGuestPort(t *testing.T) {
	for in, want := range map[string]string{"4-1": "1", "4-12": "12", "1-10.4": "4", "bad": ""} {
		if g := GuestPort(in); g != want {
			t.Errorf("%s: %q want %q", in, g, want)
		}
	}
	if ValidPort("4-1:1.0") || ValidPort("usb4") || !ValidPort("1-10.4") {
		t.Error("ValidPort")
	}
}
