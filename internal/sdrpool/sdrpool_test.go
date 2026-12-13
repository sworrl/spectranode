package sdrpool

import (
	"encoding/json"
	"testing"
	"time"
)

func TestParseRTLTest(t *testing.T) {
	out := "Found 2 device(s):\n  0:  Realtek, RTL2838UHIDIR, SN: 00000001\n  1:  RTLSDRBlog, Blog V4, SN: ISSRX\n\nUsing device 0: Generic RTL2832U OEM\n"
	ds := ParseRTLTest(out)
	if len(ds) != 2 || ds[0].ID != "0" || ds[0].Arg() != "0" || ds[1].ID != "ISSRX" || ds[1].Arg() != "ISSRX" {
		t.Fatalf("%+v", ds)
	}
}

func TestPriorityAndReservation(t *testing.T) {
	p := New([]Device{{ID: "0", Index: 0, Serial: "00000001"}})
	hop, err := p.Acquire("scanner", PrioHop, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Acquire("other", PrioHop, ""); err != ErrBusy {
		t.Fatal("equal priority must not take the dongle")
	}
	if _, err := p.Acquire("spectrum", PrioSpectrum, ""); err != ErrBusy {
		t.Fatal("first try at higher priority should revoke and report busy")
	}
	select {
	case <-hop.Revoked():
	default:
		t.Fatal("lower lease not revoked")
	}
	hop.Release()
	spec, err := p.Acquire("spectrum", PrioSpectrum, "")
	if err != nil {
		t.Fatal(err)
	}
	// The recorder reserves the dongle by index: the lease is revoked and
	// nobody below external priority can take it until the window ends.
	p.Reserve("0", time.Now().Add(time.Minute), "pass")
	select {
	case <-spec.Revoked():
	default:
		t.Fatal("reservation did not revoke")
	}
	spec.Release()
	if _, err := p.Acquire("scanner", PrioLock, ""); err != ErrBusy {
		t.Fatal("reserved dongle was leased")
	}
	if !p.Reserved("00000001") {
		t.Fatal("reservation not found by serial")
	}
	p.Unreserve("0")
	if _, err := p.Acquire("scanner", PrioHop, ""); err != nil {
		t.Fatal(err)
	}
}

func TestDecodeSchedule(t *testing.T) {
	raw := json.RawMessage(`{"passes":[{"name":"ISS","aos":"2026-10-23T07:28:57Z","los":"2026-10-23T07:39:46Z","chosen":true},
	{"name":"SO-50","aos":"2026-10-23T08:00:00Z","los":"2026-10-23T08:10:00Z","chosen":false}]}`)
	w := decodeSchedule(raw)
	if len(w) != 1 || w[0].Reason != "pass ISS" {
		t.Fatalf("%+v", w)
	}
}

func TestParseWindows(t *testing.T) {
	w, err := ParseWindows("2026-10-23T03:15:00-04:00/2026-10-23T03:45:00-04:00")
	if err != nil || len(w) != 1 || w[0].End.Sub(w[0].Start) != 30*time.Minute {
		t.Fatalf("%v %+v", err, w)
	}
}
