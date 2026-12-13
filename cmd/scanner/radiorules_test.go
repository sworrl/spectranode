package main

import (
	"testing"

	"github.com/sworrl/spectranode/internal/sdrpool"
)

func TestAssignmentCheck(t *testing.T) {
	ok := []Assignment{
		{Idle: "voice", Locked: true, Deny: []string{"nwr"}},
		{Idle: "voice", Voice: []string{"frs", "repeaters"}},
		{Idle: "adsb", Locked: true},
		{Idle: "duty", Interactive: true},
	}
	for _, a := range ok {
		if err := a.check(); err != nil {
			t.Errorf("%+v: %v", a, err)
		}
	}
	bad := []Assignment{
		{Idle: "voice", Locked: true, Interactive: true},
		{Idle: "voice", Deny: []string{"frs", "gmrs", "ham_repeater"}},
		{Idle: "adsb", Deny: []string{"adsb"}},
		{Idle: "adsb+uat", Deny: []string{"uat"}},
		{Idle: "duty", Passes: true, Deny: []string{"satellite"}},
		{Idle: "duty", Deny: []string{"noaa"}},
		{Idle: "voice", Voice: []string{"pagers"}},
	}
	for _, a := range bad {
		if err := a.check(); err == nil {
			t.Errorf("%+v: accepted", a)
		}
	}
	a := Assignment{Idle: "voice", Voice: []string{"frs", "gmrs", "murs"}, Deny: []string{"murs"}}
	if w := a.voiceWatch(); len(w) != 2 || w[0] != "frs" || w[1] != "gmrs" {
		t.Errorf("voiceWatch %v", w)
	}
	if w := (Assignment{Idle: "voice"}).voiceWatch(); len(w) != 3 {
		t.Errorf("default voiceWatch %v", w)
	}
}

func TestNamed(t *testing.T) {
	for _, c := range []struct {
		d    sdrpool.Device
		want bool
	}{
		{sdrpool.Device{ID: "ISSRX", Serial: "ISSRX"}, true},
		{sdrpool.Device{ID: "2", Serial: "00000001", Index: 2}, false},
		{sdrpool.Device{ID: "1", Serial: "77771111153705700", Index: 1}, false},
	} {
		if named(c.d) != c.want {
			t.Errorf("%+v: named=%v", c.d, !c.want)
		}
	}
}
