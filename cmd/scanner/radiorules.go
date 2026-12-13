package main

// Per-radio rules on top of the task: a lock that keeps everything but the
// radio's own task (and passes, if it takes passes) off it, a deny list of
// signal categories it must never tune, and what the voice watch covers.
// check() refuses combinations that would stop a radio doing its job, so a
// misclick on the Radios card can't quietly break, say, the voice watch.

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sworrl/spectranode/internal/freqdb"
	"github.com/sworrl/spectranode/internal/sdrpool"
)

// What the voice task can watch, and the default.
var voiceKinds = []string{"frs", "gmrs", "repeaters", "murs", "ham_simplex", "marine", "business"}
var defaultVoice = []string{"frs", "gmrs", "repeaters"}

// catNWRAlert is the NOAA alert-only watch (ladder.go): parked on a NOAA
// Weather Radio station decoding alert headers and the alarm tone, with
// nothing recorded until an alert starts. It is its own category so a
// radio can deny listening to NOAA ("nwr") and still allow this, or the
// other way round.
const catNWRAlert = "nwr_alert"

// denyable: freqdb categories plus the decoder bands.
var denyable = map[string]bool{
	freqdb.CatBroadcastFM: true, freqdb.CatBroadcastAM: true, freqdb.CatNWR: true, freqdb.CatHamRepeater: true,
	freqdb.CatHamSimplex: true, freqdb.CatSatellite: true, freqdb.CatAviation: true, freqdb.CatMarine: true,
	freqdb.CatPublicSafety: true, freqdb.CatBusiness: true, freqdb.CatGMRS: true, freqdb.CatFRS: true,
	freqdb.CatMURS: true, freqdb.CatCB: true, freqdb.CatADSB: true, freqdb.CatAPRS: true, freqdb.CatAIS: true,
	"uat": true, "sensors": true, catNWRAlert: true,
}

// voiceKindCat maps voice kinds to freqdb categories.
var voiceKindCat = map[string]string{"frs": freqdb.CatFRS, "gmrs": freqdb.CatGMRS, "repeaters": freqdb.CatHamRepeater,
	"murs": freqdb.CatMURS, "ham_simplex": freqdb.CatHamSimplex, "marine": freqdb.CatMarine, "business": freqdb.CatBusiness}

func (a Assignment) denies(cat string) bool { return slices.Contains(a.Deny, cat) }

// voiceWatch is what the voice task covers on this radio, minus denied.
func (a Assignment) voiceWatch() []string {
	kinds := a.Voice
	if len(kinds) == 0 {
		kinds = defaultVoice
	}
	var out []string
	for _, k := range kinds {
		if !a.denies(voiceKindCat[k]) {
			out = append(out, k)
		}
	}
	return out
}

// check refuses settings that contradict each other or the task.
func (a Assignment) check() error {
	var bad []string
	for _, c := range a.Deny {
		if !denyable[c] {
			bad = append(bad, c)
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("can't deny %s: not a signal type", strings.Join(bad, ", "))
	}
	for _, k := range a.Voice {
		if voiceKindCat[k] == "" {
			return fmt.Errorf("voice watch can't cover %q; use %s", k, strings.Join(voiceKinds, ", "))
		}
	}
	switch {
	case a.Locked && a.Interactive:
		return errors.New("a locked radio can't also be shared with the scanner; turn one of them off")
	case a.Passes && a.denies(freqdb.CatSatellite):
		return errors.New("this radio takes satellite passes but denies satellites; turn one of them off")
	case (a.Idle == "adsb" || a.Idle == "adsb+uat") && a.denies(freqdb.CatADSB):
		return errors.New("its task is ADS-B but ADS-B is denied")
	case (a.Idle == "uat" || a.Idle == "adsb+uat") && a.denies("uat"):
		return errors.New("its task is UAT but UAT is denied")
	case a.Idle == "sensors" && a.denies("sensors"):
		return errors.New("its task is sensors but sensors are denied")
	case a.Idle == "voice" && len(a.voiceWatch()) == 0:
		return errors.New("voice watch has nothing left to watch: everything it covers is denied")
	}
	return nil
}

// mayBorrow says whether something other than the radio's own task (a
// transmit test, the live spectrum) may use it, and why not.
func (s *service) mayBorrow(dev string, cat string, what string) error {
	d, ok := s.pool.Find(dev)
	if !ok {
		return fmt.Errorf("no dongle %q", dev)
	}
	a := s.tasks.get(d)
	name := a.Label
	if name == "" {
		name = d.ID
	}
	if a.Locked {
		return fmt.Errorf("%s is locked to its task, so it can't run %s. Unlock it on its Radios card or pick another radio", name, what)
	}
	if cat != "" && a.denies(cat) {
		return fmt.Errorf("%s isn't allowed to tune %s (its deny list). Change that on its Radios card or pick another radio", name, strings.ReplaceAll(cat, "_", " "))
	}
	return nil
}

// categoryOf names the freqdb category a frequency belongs to, nearest
// listed signal within 6.25 kHz ("" if none), for checking deny lists.
func (s *service) categoryOf(hz int64) string {
	lat, lon := s.position()
	for _, h := range s.db.Search(freqdb.Query{Lat: lat, Lon: lon, RadiusKm: 400, MinHz: hz - 6_250, MaxHz: hz + 6_250}) {
		return h.Category
	}
	return ""
}

// named: the dongle has a serial librtlsdr will match as a serial (it has a
// letter) and the scanner uses it as the ID. Numeric serials ("00000001",
// the RTL2832U ROM default "77771111153705700") are read as device indexes.
func named(d sdrpool.Device) bool { return d.ID == d.Serial && hasLetter(d.Serial) }

func hasLetter(s string) bool {
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
			return true
		}
	}
	return false
}
