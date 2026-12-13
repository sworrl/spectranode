package main

import (
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"github.com/sworrl/spectranode/internal/orbit"
)

// What this station can record with one RTL-SDR and a VHF/UHF antenna.
// L-band and above (Metop/FengYun HRPT 1.7 GHz, GOES HRIT 1.69 GHz) needs a
// dish and an LNA, and linear (SSB) transponders need Doppler-tracked
// tuning, so neither is scheduled.
const (
	KindSSTV = "sstv" // FM audio → Robot 36 / PD SSTV decode
	KindLRPT = "lrpt" // raw IQ → SatDump meteor_m2-x_lrpt
	KindFM   = "fm"   // FM audio recording only
)

// Target is one satellite downlink the recorder schedules.
type Target struct {
	ID       string  `json:"id"`
	NORAD    int     `json:"norad"`
	Name     string  `json:"name"`
	Kind     string  `json:"kind"`
	FreqHz   int64   `json:"freq_hz"`
	Priority int     `json:"priority"` // higher wins an overlap
	MinEl    float64 `json:"min_el"`   // skip passes peaking lower
	Note     string  `json:"note,omitempty"`
}

// Priorities, highest first: ISS SSTV while an ARISS event is armed, weather
// imagery, ISS otherwise, amateur FM repeaters.
const (
	prioSSTV = 100
	prioLRPT = 80
	prioISS  = 50
	prioFM   = 30
)

// targets builds the schedule's target list from config. The ISS appears
// once: as SSTV when armed for an ARISS event, else as APRS audio.
func targets(c config, sstvArmed bool) []Target {
	var t []Target
	if sstvArmed {
		t = append(t, Target{ID: "iss-sstv", NORAD: 25544, Name: "ISS", Kind: KindSSTV, FreqHz: int64(c.FreqHz), Priority: prioSSTV, MinEl: c.MinMaxEl, Note: "ARISS SSTV"})
	} else if c.RecordFM {
		t = append(t, Target{ID: "iss-aprs", NORAD: 25544, Name: "ISS", Kind: KindFM, FreqHz: 145_825_000, Priority: prioISS, MinEl: c.MinMaxEl, Note: "APRS digipeater, 1200 bd AFSK"})
	}
	if c.RecordLRPT {
		t = append(t,
			Target{ID: "meteor-m2-3", NORAD: 57166, Name: "Meteor-M2 3", Kind: KindLRPT, FreqHz: c.MeteorM23Hz, Priority: prioLRPT, MinEl: c.LRPTMinEl, Note: "LRPT 72k"},
			Target{ID: "meteor-m2-4", NORAD: 59051, Name: "Meteor-M2 4", Kind: KindLRPT, FreqHz: c.MeteorM24Hz, Priority: prioLRPT, MinEl: c.LRPTMinEl, Note: "LRPT 72k"},
		)
	}
	if c.RecordFM {
		t = append(t,
			Target{ID: "so-50", NORAD: 27607, Name: "SO-50", Kind: KindFM, FreqHz: 436_795_000, Priority: prioFM, MinEl: c.FMMinEl, Note: "FM repeater"},
			Target{ID: "po-101", NORAD: 43678, Name: "PO-101", Kind: KindFM, FreqHz: 145_900_000, Priority: prioFM, MinEl: c.FMMinEl, Note: "FM repeater when scheduled"},
			Target{ID: "ao-91", NORAD: 43017, Name: "AO-91", Kind: KindFM, FreqHz: 145_960_000, Priority: prioFM, MinEl: c.FMMinEl, Note: "FM repeater, daylight only"},
		)
	}
	return t
}

// Planned is one pass in the schedule and what the recorder will do with it.
// Start/Stop are when the dongle is busy (pre-roll included); the SDR pool
// pre-empts background work ahead of Start.
type Planned struct {
	Target
	orbit.Pass
	Start  time.Time
	Stop   time.Time
	Status string // scheduled | skipped | recording
	Reason string
}

// className groups priorities for the schedule consumers.
func className(prio int) string {
	switch {
	case prio >= prioSSTV:
		return "iss-sstv"
	case prio >= prioLRPT:
		return "weather"
	case prio >= prioISS:
		return "iss"
	default:
		return "amateur"
	}
}

// MarshalJSON is the published schedule shape (GET /api/schedule and the
// retained <prefix>/recorder/schedule topic).
func (p Planned) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		ID         string    `json:"id"`
		NORAD      int       `json:"norad"`
		Name       string    `json:"name"`
		Class      string    `json:"class"`
		Priority   int       `json:"priority"`
		AOS        time.Time `json:"aos"`
		TCA        time.Time `json:"tca"`
		LOS        time.Time `json:"los"`
		Start      time.Time `json:"start"`
		Stop       time.Time `json:"stop"`
		MaxEl      float64   `json:"max_el"`
		AOSAz      float64   `json:"aos_az_deg"`
		LOSAz      float64   `json:"los_az_deg"`
		FreqHz     int64     `json:"freq_hz"`
		Pipeline   string    `json:"pipeline"`
		Chosen     bool      `json:"chosen"`
		Status     string    `json:"status"`
		SkipReason string    `json:"skip_reason,omitempty"`
		Note       string    `json:"note,omitempty"`
	}{p.ID, p.NORAD, p.Name, className(p.Priority), p.Priority, p.AOS, p.TCA, p.LOS, p.Start, p.Stop,
		p.MaxElDeg, p.AOSAzDeg, p.LOSAzDeg, p.FreqHz, p.Kind, p.Status != "skipped", p.Status, p.Reason, p.Note})
}

// Key identifies a pass across re-plans.
func (p Planned) Key() string { return fmt.Sprintf("%s@%d", p.ID, p.AOS.Unix()) }

// window is the time the dongle is busy for a pass, pre-roll included.
func (p Planned) window(pre time.Duration) (time.Time, time.Time) {
	return p.AOS.Add(-pre), p.LOS.Add(pre)
}

// plan resolves overlaps: higher priority first, then higher elevation;
// a pass that collides with one already chosen is skipped with a reason.
// The result is in time order.
func plan(cands []Planned, pre time.Duration) []Planned {
	order := make([]int, len(cands))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool {
		x, y := cands[order[a]], cands[order[b]]
		if x.Priority != y.Priority {
			return x.Priority > y.Priority
		}
		if x.MaxElDeg != y.MaxElDeg {
			return x.MaxElDeg > y.MaxElDeg
		}
		return x.AOS.Before(y.AOS)
	})
	var chosen []int
	for _, i := range order {
		c := &cands[i]
		c.Start, c.Stop = c.window(pre)
		if c.MaxElDeg < c.MinEl {
			c.Status, c.Reason = "skipped", fmt.Sprintf("peaks at %.0f°, below %.0f°", c.MaxElDeg, c.MinEl)
			continue
		}
		s0, e0 := c.window(pre)
		clash := -1
		for _, j := range chosen {
			s1, e1 := cands[j].window(pre)
			if s0.Before(e1) && s1.Before(e0) {
				clash = j
				break
			}
		}
		if clash >= 0 {
			c.Status, c.Reason = "skipped", "overlaps "+cands[clash].Name+" ("+cands[clash].Kind+")"
			continue
		}
		c.Status = "scheduled"
		chosen = append(chosen, i)
	}
	out := append([]Planned(nil), cands...)
	sort.SliceStable(out, func(a, b int) bool { return out[a].AOS.Before(out[b].AOS) })
	return out
}

// notReceivable explains what this station deliberately doesn't schedule.
var notReceivable = []struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
}{
	{"NOAA 15 / 18 / 19 (APT 137 MHz)", "decommissioned in 2025"},
	{"Metop-B/C, FengYun-3 (HRPT 1.7 GHz)", "needs a tracking dish and an L-band LNA"},
	{"GOES-16/18, GK-2A (HRIT/LRIT 1.69 GHz)", "needs a fixed dish and an L-band LNA"},
	{"RS-44, FO-29, AO-7 (SSB transponders)", "linear transponders need Doppler-tracked tuning; not recorded"},
	{"Tiangong, Hubble", "no downlink to record; tracked for position only"},
}
