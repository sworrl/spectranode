package main

import (
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/sworrl/spectranode/internal/freqdb"
	"github.com/sworrl/spectranode/internal/same"
	"github.com/sworrl/spectranode/internal/sdrpool"
)

// ladderRig: the station as it is now: the NooElec on satellites and
// sensors, the ADS-B radio locked, the voice radio locked and denying NWR.
func ladderRig(t *testing.T) (*service, *engine, map[string]sdrpool.Device) {
	dir := t.TempDir()
	s := &service{cfg: config{DataDir: dir, WxEvery: 30 * time.Minute, HeardDB: 8}, log: slog.New(slog.NewTextHandler(io.Discard, nil)), lat: 39.63, lon: -79.96}
	devs := []sdrpool.Device{{ID: "ADSB1090", Serial: "ADSB1090", Index: 0}, {ID: "ISSRX", Serial: "ISSRX", Index: 1}, {ID: "VOICERX", Serial: "VOICERX", Index: 2}}
	s.pool = sdrpool.New(devs)
	s.guard = &sdrpool.Guard{Pool: s.pool}
	s.tasks = &taskHub{s: s, assign: map[string]*Assignment{
		"ADSB1090": {Device: "ADSB1090", Passes: true, Interactive: true, Idle: "sensors"},
		"ISSRX":    {Device: "ISSRX", Idle: "adsb", Locked: true},
		"VOICERX":  {Device: "VOICERX", Idle: "voice", Locked: true, Deny: []string{"nwr"}},
	}, stats: map[string]*TaskStats{}, path: dir + "/assign.json"}
	s.alerts = newAlertHub(s)
	s.ladder = newLadder(s)
	e := &engine{s: s, heard: newHeardStore(dir), capturing: map[int64]string{}}
	e.verifyCh = []channel{{FreqHz: 162_475_000, Category: freqdb.CatNWR, Name: "NOAA Weather Radio Morgantown", SignalID: "nwr:kwn35"}}
	e.heard.observe("nwr:kwn35", 162_475_000, 25, true, 39.6, -79.9, "hop")
	e.lastWx = time.Now() // the weather listen isn't due
	m := map[string]sdrpool.Device{}
	for _, d := range devs {
		m[d.ID] = d
	}
	return s, e, m
}

func TestLadderDefaults(t *testing.T) {
	s, e, d := ladderRig(t)
	L := s.ladder
	nooelec, voice, adsb := d["ADSB1090"], d["VOICERX"], d["ISSRX"]
	a := s.tasks.get(nooelec)

	// first round: sensors (guaranteed); then a best-effort alert slot; then sensors again
	dc := L.decide(e, nooelec, a)
	if dc.Job != "sensors" {
		t.Fatalf("first: %+v", dc)
	}
	L.running(nooelec.ID, dc)
	dc = L.decide(e, nooelec, a)
	if dc.Job != "alert_watch" || dc.Mode != "best_effort" || dc.Slot != 2*time.Minute {
		t.Fatalf("between rounds: %+v", dc)
	}
	L.running(nooelec.ID, dc)
	if dc = L.decide(e, nooelec, a); dc.Job != "sensors" {
		t.Fatalf("after the slot: %+v", dc)
	}
	// the weather listen comes due: it goes first
	e.lastWx = time.Now().Add(-time.Hour)
	if dc = L.decide(e, nooelec, a); dc.Job != "weather" {
		t.Fatalf("weather due: %+v", dc)
	}
	e.lastWx = time.Now()

	// the voice radio denies NWR and isn't allowed the alert watch by default
	if ok, why := L.allowed("alert_watch", voice, s.tasks.get(voice)); ok {
		t.Errorf("voice radio allowed the alert watch: %s", why)
	}
	if ok, _ := L.allowed("weather", voice, s.tasks.get(voice)); ok {
		t.Error("voice radio allowed the weather listen despite denying nwr")
	}
	if dc := L.decide(e, voice, s.tasks.get(voice)); dc.Job != "voice" || dc.Slot != 0 {
		t.Errorf("voice radio: %+v", dc)
	}
	// the ADS-B radio is never on the ladder
	for _, id := range ladderJobIDs {
		if ok, _ := L.allowed(id, adsb, s.tasks.get(adsb)); ok {
			t.Errorf("ADS-B radio allowed %s", id)
		}
	}
	if L.alertRadio() != "ADSB1090" {
		t.Errorf("alert radio %q", L.alertRadio())
	}
}

func TestLadderEscalation(t *testing.T) {
	s, e, d := ladderRig(t)
	L := s.ladder
	nooelec := d["ADSB1090"]
	a := s.tasks.get(nooelec)
	sensorsRound := L.decide(e, nooelec, a)
	L.running(nooelec.ID, sensorsRound)

	L.mu.Lock()
	L.esc.Escalated = true
	L.mu.Unlock()
	dc := L.decide(e, nooelec, a)
	if dc.Job != "alert_watch" || dc.Mode != "guaranteed" {
		t.Fatalf("escalated: %+v", dc)
	}
	if !L.preempts(dc, sensorsRound, nooelec, a) {
		t.Error("an escalated alert watch should interrupt a sensor round")
	}
	// it stays on the alert watch round after round
	L.running(nooelec.ID, dc)
	if dc = L.decide(e, nooelec, a); dc.Job != "alert_watch" {
		t.Errorf("second chunk: %+v", dc)
	}
	// the weather listen still runs when due (it decodes alerts too)
	e.lastWx = time.Now().Add(-time.Hour)
	if dc = L.decide(e, nooelec, a); dc.Job != "weather" {
		t.Errorf("weather due while escalated: %+v", dc)
	}
	e.lastWx = time.Now()
	// auto-escalate off: back to best effort
	c := L.snapshot()
	c.AutoEscalate = false
	if err := L.set(c); err != nil {
		t.Fatal(err)
	}
	if dc = L.decide(e, nooelec, a); dc.Job == "alert_watch" && dc.Mode == "guaranteed" {
		t.Errorf("auto-escalate off: %+v", dc)
	}
	// a pass reservation takes the radio away from the alert watch
	c.AutoEscalate = true
	L.set(c)
	s.pool.Reserve("ADSB1090", time.Now().Add(10*time.Minute), "ISS pass")
	if r := L.alertRadio(); r != "" {
		t.Errorf("alert radio during a pass: %q", r)
	}
}

func TestLadderEdits(t *testing.T) {
	s, e, d := ladderRig(t)
	L := s.ladder
	voice := d["VOICERX"]
	c := L.snapshot()
	for i := range c.Jobs {
		if c.Jobs[i].ID == "alert_watch" {
			c.Jobs[i].Radios = map[string]string{"VOICERX": "allow"}
		}
		if c.Jobs[i].ID == "sensors" {
			c.Jobs[i].Mode = "off"
		}
	}
	if err := L.set(c); err != nil {
		t.Fatal(err)
	}
	if ok, why := L.allowed("alert_watch", voice, s.tasks.get(voice)); !ok {
		t.Fatalf("allowed on the ladder but: %s", why)
	}
	// the NooElec is on NOAA already? no: nobody is streaming, so the voice
	// radio gets a slot after a voice round
	va := s.tasks.get(voice)
	dc := L.decide(e, voice, va)
	if dc.Job != "voice" || dc.Slot != 10*time.Minute {
		t.Fatalf("voice with a waiting best-effort job: %+v", dc)
	}
	L.running(voice.ID, dc)
	if dc = L.decide(e, voice, va); dc.Job != "alert_watch" {
		t.Fatalf("after the voice round: %+v", dc)
	}
	// sensors off: the NooElec has only the alert watch left, best effort, in chunks
	n := d["ADSB1090"]
	if dc = L.decide(e, n, s.tasks.get(n)); dc.Job != "alert_watch" || dc.Slot != 5*time.Minute {
		t.Errorf("sensors off: %+v", dc)
	}
	bad := L.snapshot()
	bad.Jobs[0].Level = 9
	if L.set(bad) == nil {
		t.Error("level 9 accepted")
	}

	// allowing voice on the sensors radio runs voice between sensor rounds
	s.cfg.SensorsEvery = 15 * time.Minute
	e.lastSensors = time.Now()
	c = L.snapshot()
	for i := range c.Jobs {
		if c.Jobs[i].ID == "sensors" {
			c.Jobs[i].Mode = "guaranteed"
		}
		if c.Jobs[i].ID == "voice" {
			c.Jobs[i].Radios = map[string]string{"ADSB1090": "allow"}
		}
	}
	if err := L.set(c); err != nil {
		t.Fatal(err)
	}
	L.stopped(n.ID)
	if dc = L.decide(e, n, s.tasks.get(n)); dc.Job != "voice" || dc.Slot <= 0 {
		t.Errorf("sensors radio with voice allowed between rounds: %+v", dc)
	}
	e.lastSensors = time.Now().Add(-20 * time.Minute)
	if dc = L.decide(e, n, s.tasks.get(n)); dc.Job != "sensors" {
		t.Errorf("sensors due on shared sensors+voice radio: %+v", dc)
	}
}

func TestHazardMention(t *testing.T) {
	for text, want := range map[string]bool{
		"Mostly sunny. Highs in the upper 60s. Light and variable winds":                                  false,
		"No hazardous weather is expected at this time.":                                                  false,
		"Showers and thunderstorms likely after 2 pm. Some storms could be severe.":                       true,
		"A flood watch is in effect until 8 pm Sunday.":                                                   true,
		"Breezy, with gusts up to 45 miles an hour.":                                                      true,
		"Breezy, with gusts up to 25 miles an hour.":                                                      false,
		"Expect near to above normal temperature with no precipitation through the majority of the week.": false,
		"A Winter Storm Watch remains in effect from Tuesday evening through Wednesday afternoon.":        true,
	} {
		if got := hazardMention(text) != ""; got != want {
			t.Errorf("%q: %v", text, got)
		}
	}
}

// A whole alert through the hub as the listen feeds it: header, tone,
// message recorded, NNNN ends it.
func TestAlertHubFeed(t *testing.T) {
	s, e, _ := ladderRig(t)
	s.scan = e
	s.db = freqdb.New()
	s.hits = newHitStore(t.TempDir(), 100)
	e.workers = map[string]*workerState{}
	c := e.verifyCh[0]
	jt := time.Now().UTC().Format("002") + time.Now().UTC().Format("1504") // issued now
	audio := same.SynthAlert("ZCZC-WXR-SVR-054061-042059+0100-"+jt+"-KPBZ/NWS-", 9, 4, audioRate, 0.4)
	for i := 0; i < len(audio); i += 256 {
		s.alerts.feed("ADSB1090", c, audio[i:min(i+256, len(audio))], 20, "duty:weather")
	}
	al := s.alerts.active()
	all := s.alerts.alerts
	if len(all) != 1 {
		t.Fatalf("alerts %+v", all)
	}
	a := all[0]
	if a.EventName != "Severe Thunderstorm Warning" || a.Relevance != "here" || a.Confidence != "high" || a.Quiet {
		t.Errorf("alert %+v", a)
	}
	if a.Status != "ended" || a.EndReason == "" || len(al) != 0 {
		t.Errorf("not ended by NNNN: %s %s", a.Status, a.EndReason)
	}
	if a.ToneS < 8.5 || a.ToneS > 9.5 {
		t.Errorf("tone %.1f s", a.ToneS)
	}
	if a.VoiceHit == "" {
		t.Errorf("message not recorded: %q", a.VoiceStatus)
	}
	if h := s.hits.list(0, time.Time{}); len(h) != 1 || h[0].Source != "alert" || h[0].DurationS < 3 {
		t.Errorf("hits %+v", h)
	}
	// a test is listed quietly; elsewhere is quiet too
	for _, raw := range []string{"ZCZC-WXR-RWT-054061+0015-" + jt + "-KPBZ/NWS-", "ZCZC-WXR-TOR-048201+0030-" + jt + "-KHGX/NWS-"} {
		a := same.SynthAlert(raw, 0, 1, audioRate, 0.4)
		for i := 0; i < len(a); i += 256 {
			s.alerts.feed("ADSB1090", c, a[i:min(i+256, len(a))], 20, "alert watch")
		}
	}
	if n := len(s.alerts.alerts); n != 3 || !s.alerts.alerts[1].Quiet || !s.alerts.alerts[1].Test || s.alerts.alerts[2].Relevance != "elsewhere" || !s.alerts.alerts[2].Quiet {
		t.Errorf("quiet ones: %+v", s.alerts.alerts[1:])
	}
}
