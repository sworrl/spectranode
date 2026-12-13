package main

// The radio priority ladder: which job a shared radio does next, and why.
//
// Jobs, each with a level (1 is the top) and a mode:
//
//	satellites   pass recordings. The pass recorder reserves its radio
//	             around every pass; nothing on the ladder can take it then.
//	weather      the scheduled NOAA Weather Radio listen (recorded,
//	             transcribed, parsed into the weather view)
//	alert_watch  NOAA alert-only watch: parked on the NWR station decoding
//	             SAME headers and the 1050 Hz tone, nothing recorded until
//	             an alert starts (its own permission, apart from "nwr")
//	sensors      rtl_433 and rtlamr rounds
//	voice        the voice watch
//	duty         the duty rotation (mapping, updating, transcribing, hopping)
//
// Modes: off; best effort (runs only in gaps: between rounds of a job
// ranked at or below it, or when nothing else wants the radio);
// guaranteed (runs whenever it wants to, ahead of every job ranked below
// it and of every best-effort job); auto (best effort, guaranteed while
// bad weather is likely: the escalation below).
//
// At each round the scheduler, per radio: (1) a satellite pass always
// wins: its reservation revokes everything; (2) among the guaranteed jobs
// that want the radio it takes the highest level, a due scheduled listen
// first among equals; (3) before that job's next round, a best-effort job
// ranked at or above it gets one short slot; (4) with nothing guaranteed,
// best-effort jobs share the radio, highest first. A change that makes a
// job guaranteed and higher (escalation, an edit here) interrupts the
// round in progress; a scheduled listen coming due waits for the round to
// end. Deny lists on the Radios card still apply on top of all this.
//
// Escalation: while inclement weather is likely, auto jobs become
// guaranteed. Triggers, all from data the station already has: a SAME
// watch, warning, emergency or statement for our county or a neighbour,
// the alarm tone, hazards read on NWR, forecast or synopsis text for the
// next day naming thunderstorms, severe weather, flooding, winter storms,
// high wind, tornadoes; pressure falling fast or strong wind in the NWR
// observations; gusts or a fast pressure drop on a local weather sensor.
// It clears once no trigger has been seen for ClearAfterMin.
//
//	GET  /api/sdr/ladder          the ladder, escalation, who is on what and why
//	PUT  /api/sdr/ladder          a new ladder (LAN only)
//	POST /api/sdr/ladder/reset    back to the defaults (LAN only)

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/sworrl/spectranode/internal/env"
	"github.com/sworrl/spectranode/internal/freqdb"
	"github.com/sworrl/spectranode/internal/rtltcp"
	"github.com/sworrl/spectranode/internal/sdrpool"
	"github.com/sworrl/spectranode/internal/wx"
)

type ladderJob struct {
	ID     string            `json:"id"`
	Name   string            `json:"name"`
	Level  int               `json:"level"`            // 1 (top, with satellites) … 5 (lowest)
	Mode   string            `json:"mode"`             // off best_effort guaranteed auto
	Radios map[string]string `json:"radios,omitempty"` // device → allow | deny; missing: the default for its task
	Fixed  bool              `json:"fixed,omitempty"`
	About  string            `json:"about"`
}

type testWindow struct {
	Weekday int    `json:"weekday"` // 0 Sunday … 6 Saturday
	Start   string `json:"start"`   // "11:00" local
	End     string `json:"end"`
	Listen  bool   `json:"listen"` // make the alert watch guaranteed inside it
}

type ladderCfg struct {
	Jobs          []ladderJob `json:"jobs"`
	AutoEscalate  bool        `json:"auto_escalate"`
	AlertSlotMin  int         `json:"alert_slot_min"`  // a best-effort alert watch slot
	VoiceRoundMin int         `json:"voice_round_min"` // voice watch round when something best-effort waits
	ClearAfterMin int         `json:"clear_after_min"` // escalation hysteresis
	TestWindow    testWindow  `json:"test_window"`
	Updated       time.Time   `json:"updated"`
}

var ladderJobIDs = []string{"satellites", "weather", "alert_watch", "sensors", "voice", "duty"}

var ladderModes = map[string]bool{"off": true, "best_effort": true, "guaranteed": true, "auto": true}

func defaultLadder() ladderCfg {
	return ladderCfg{
		Jobs: []ladderJob{
			{ID: "satellites", Name: "Satellite passes", Level: 1, Mode: "guaranteed", Fixed: true,
				About: "Pass recordings. The pass recorder reserves its radio from two minutes before each pass to a minute after; nothing here can take it then. Which radio takes passes is set on its Radios card."},
			{ID: "weather", Name: "NOAA weather listen", Level: 1, Mode: "guaranteed",
				About: "The scheduled listen to the strongest NOAA Weather Radio station, about every half hour, recorded and transcribed for the weather view. Alerts are decoded during it too."},
			{ID: "alert_watch", Name: "NOAA alert watch", Level: 1, Mode: "auto",
				About: "Parked on the NOAA station decoding alert headers (SAME) and the 1050 Hz alarm tone only. Nothing is recorded or transcribed until an alert starts; then its message is. A separate permission from tuning NOAA for the weather listen, so a radio can do one and not the other."},
			{ID: "sensors", Name: "Sensors", Level: 3, Mode: "guaranteed",
				About: "rtl_433 and rtlamr rounds of about four minutes: weather stations, tire sensors, meters."},
			{ID: "voice", Name: "Voice watch", Level: 4, Mode: "guaranteed",
				About: "FRS, GMRS and repeaters, recorded and transcribed, on the voice radio."},
			{ID: "duty", Name: "Duty rotation", Level: 5, Mode: "best_effort",
				About: "Mapping sweeps, database checks, clips and quick-hop listening, on radios whose task is the duty cycle."},
		},
		AutoEscalate: true, AlertSlotMin: 2, VoiceRoundMin: 10, ClearAfterMin: 45,
		TestWindow: testWindow{Weekday: 3, Start: "11:00", End: "12:00", Listen: true},
	}
}

// radioSched is what one radio is doing on the ladder.
type radioSched struct {
	Job     string    `json:"job"`
	Why     string    `json:"why"`
	Mode    string    `json:"mode"`
	Level   int       `json:"level"`
	Since   time.Time `json:"since"`
	lastBE  bool
	lastJob string
}

type escReason struct {
	Kind  string    `json:"kind"` // same, tone, nwr_hazard, forecast, synopsis, obs, sensor
	Text  string    `json:"text"`
	Seen  time.Time `json:"seen"`
	Until time.Time `json:"until"`
}

type escState struct {
	Escalated   bool        `json:"escalated"`
	Since       *time.Time  `json:"since,omitempty"`
	Reasons     []escReason `json:"reasons"`
	LastTrigger *time.Time  `json:"last_trigger,omitempty"`
	ClearsAt    *time.Time  `json:"clears_at,omitempty"`
	Checked     time.Time   `json:"checked"`
	TestWindow  bool        `json:"test_window"` // the weekly test window is open now
	Auto        bool        `json:"auto"`
}

type ladder struct {
	s       *service
	mu      sync.Mutex
	cfg     ladderCfg
	path    string
	radios  map[string]*radioSched
	esc     escState
	changed chan struct{}
	kick    chan struct{}
}

func newLadder(s *service) *ladder {
	l := &ladder{s: s, cfg: defaultLadder(), path: filepath.Join(s.cfg.DataDir, "scanner", "ladder.json"),
		radios: map[string]*radioSched{}, changed: make(chan struct{}), kick: make(chan struct{}, 1)}
	if b, err := os.ReadFile(l.path); err == nil {
		var c ladderCfg
		if json.Unmarshal(b, &c) == nil && c.check() == nil {
			l.cfg = mergeDefaults(c)
		}
	}
	return l
}

// mergeDefaults keeps a saved ladder but adds jobs it lacks and refreshes
// the fixed wording.
func mergeDefaults(c ladderCfg) ladderCfg {
	d := defaultLadder()
	for _, dj := range d.Jobs {
		i := slices.IndexFunc(c.Jobs, func(j ladderJob) bool { return j.ID == dj.ID })
		if i < 0 {
			c.Jobs = append(c.Jobs, dj)
			continue
		}
		c.Jobs[i].Name, c.Jobs[i].About, c.Jobs[i].Fixed = dj.Name, dj.About, dj.Fixed
		if dj.Fixed {
			c.Jobs[i].Level, c.Jobs[i].Mode = dj.Level, dj.Mode
		}
	}
	return c
}

func (c ladderCfg) check() error {
	seen := map[string]bool{}
	for _, j := range c.Jobs {
		if !slices.Contains(ladderJobIDs, j.ID) {
			return fmt.Errorf("no job %q", j.ID)
		}
		if seen[j.ID] {
			return fmt.Errorf("job %q listed twice", j.ID)
		}
		seen[j.ID] = true
		if j.Level < 1 || j.Level > 5 {
			return fmt.Errorf("%s: level must be 1 (top) to 5", j.ID)
		}
		if !ladderModes[j.Mode] {
			return fmt.Errorf("%s: mode must be off, best_effort, guaranteed or auto", j.ID)
		}
		for dev, v := range j.Radios {
			if v != "allow" && v != "deny" && v != "" {
				return fmt.Errorf("%s on %s: allow or deny", j.ID, dev)
			}
		}
	}
	switch {
	case c.AlertSlotMin < 1 || c.AlertSlotMin > 30:
		return errors.New("alert watch slot must be 1–30 minutes")
	case c.VoiceRoundMin < 2 || c.VoiceRoundMin > 120:
		return errors.New("voice round must be 2–120 minutes")
	case c.ClearAfterMin < 10 || c.ClearAfterMin > 720:
		return errors.New("escalation must clear after 10–720 minutes")
	case c.TestWindow.Weekday < 0 || c.TestWindow.Weekday > 6:
		return errors.New("test window weekday must be 0 (Sunday) to 6")
	}
	sh, sm := hhmm(c.TestWindow.Start)
	eh, em := hhmm(c.TestWindow.End)
	if sh*60+sm >= eh*60+em || eh > 23 || sm > 59 || em > 59 {
		return errors.New("test window: start must be before end, as hh:mm")
	}
	return nil
}

func (l *ladder) snapshot() ladderCfg {
	l.mu.Lock()
	defer l.mu.Unlock()
	c := l.cfg
	c.Jobs = append([]ladderJob(nil), c.Jobs...)
	return c
}

func (l *ladder) escalation() escState {
	l.mu.Lock()
	defer l.mu.Unlock()
	e := l.esc
	e.Reasons = append([]escReason{}, e.Reasons...)
	return e
}

func (l *ladder) set(c ladderCfg) error {
	if err := c.check(); err != nil {
		return err
	}
	c = mergeDefaults(c)
	c.Updated = time.Now().UTC()
	l.mu.Lock()
	l.cfg = c
	b, _ := json.MarshalIndent(c, "", " ")
	l.mu.Unlock()
	if err := writeFileAtomic(l.path, b); err != nil {
		return err
	}
	l.s.log.Info("radio ladder changed")
	l.broadcast()
	l.poke()
	return nil
}

// broadcast wakes every running job's watcher (ladder or escalation changed).
func (l *ladder) broadcast() {
	l.mu.Lock()
	close(l.changed)
	l.changed = make(chan struct{})
	l.mu.Unlock()
}

func (l *ladder) changes() <-chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.changed
}

// poke asks for an escalation check soon.
func (l *ladder) poke() {
	select {
	case l.kick <- struct{}{}:
	default:
	}
}

func (l *ladder) job(id string) ladderJob {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.jobLocked(id)
}

func (l *ladder) jobLocked(id string) ladderJob {
	for _, j := range l.cfg.Jobs {
		if j.ID == id {
			return j
		}
	}
	return ladderJob{ID: id, Mode: "off", Level: 5}
}

// effMode is a job's mode right now: auto resolves by the escalation, and
// the alert watch is guaranteed through the weekly test window.
func (l *ladder) effMode(j ladderJob) (string, string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	m, why := j.Mode, ""
	if m == "auto" {
		m = "best_effort"
		if l.esc.Escalated && l.cfg.AutoEscalate {
			m, why = "guaranteed", "bad weather is likely"
		}
	}
	if j.ID == "alert_watch" && m != "off" && l.esc.TestWindow {
		m, why = "guaranteed", "the weekly test is due now, so the decoder can be checked on it"
	}
	return m, why
}

// ---------------------------------------------------------------- permissions

var adsbTasks = map[string]bool{"adsb": true, "uat": true, "adsb+uat": true}

// allowed says whether a radio may do a job, and why or why not.
func (l *ladder) allowed(id string, d sdrpool.Device, a Assignment) (bool, string) {
	j := l.job(id)
	switch {
	case adsbTasks[a.Idle]:
		return false, "ADS-B radio: its decoder has it full time"
	case a.Idle == "off":
		return false, "parked (task off)"
	case !named(d):
		return false, "no unique serial yet"
	}
	if id == "satellites" {
		if a.Passes {
			return true, "takes passes (Radios card)"
		}
		return false, "doesn't take passes (Radios card)"
	}
	cat := map[string]string{"weather": freqdb.CatNWR, "alert_watch": catNWRAlert, "sensors": "sensors"}[id]
	if cat != "" && a.denies(cat) {
		return false, "its deny list has " + strings.ReplaceAll(cat, "_", " ")
	}
	// what the radio's own loop can run
	can := map[string][]string{"sensors": {"weather", "alert_watch", "sensors", "voice"}, "voice": {"voice", "alert_watch", "weather", "sensors"},
		"duty": {"duty", "weather", "alert_watch", "sensors"}}[a.Idle]
	if !slices.Contains(can, id) {
		return false, "its task (" + a.Idle + ") doesn't run this"
	}
	switch j.Radios[d.ID] {
	case "allow":
		return true, "allowed here on the ladder"
	case "deny":
		return false, "not allowed here on the ladder"
	}
	// defaults: a radio does its own task; the sensors and duty radios
	// also do the NOAA jobs; a locked radio only its own task
	own := map[string]string{"sensors": "sensors", "voice": "voice", "duty": "duty"}[a.Idle]
	switch {
	case id == own:
		return true, "its own task"
	case a.Locked:
		return false, "locked to its task (allow it here to add this)"
	case a.Idle == "voice":
		return false, "voice radio: off unless allowed here"
	case a.Idle == "sensors" && id == "voice":
		return false, "sensors radio: off unless allowed here"
	}
	return true, "default for a " + a.Idle + " radio"
}

// alertRadio picks the one radio that keeps a guaranteed alert watch: of
// the radios allowed it and not reserved for a pass, the one whose own
// job ranks lowest (it loses least), then by name.
func (l *ladder) alertRadio() string {
	type cand struct {
		id    string
		level int
	}
	var cs []cand
	for _, d := range l.s.pool.Devices() {
		a := l.s.tasks.get(d)
		if ok, _ := l.allowed("alert_watch", d, a); !ok || l.s.pool.Reserved(d.ID) {
			continue
		}
		own := map[string]string{"sensors": "sensors", "voice": "voice", "duty": "duty"}[a.Idle]
		cs = append(cs, cand{d.ID, l.job(own).Level})
	}
	sort.Slice(cs, func(i, j int) bool {
		if cs[i].level != cs[j].level {
			return cs[i].level > cs[j].level
		}
		return cs[i].id < cs[j].id
	})
	if len(cs) == 0 {
		return ""
	}
	return cs[0].id
}

// weatherFailover reports whether radio d should temporarily cover NOAA
// weather listens because no online dongle is normally allowed to run weather
// (for example, the primary weather/sensors dongle dropped off the USB bus).
// ADS-B, parked, and reserved radios are never borrowed.
func (l *ladder) weatherFailover(d sdrpool.Device, a Assignment) bool {
	if l == nil || l.s == nil || l.s.pool == nil {
		return false
	}
	if m, _ := l.effMode(l.job("weather")); m == "off" {
		return false
	}
	if adsbTasks[a.Idle] || a.Idle == "off" || !named(d) || l.s.pool.Reserved(d.ID) {
		return false
	}
	type cand struct {
		id    string
		level int
	}
	var cs []cand
	for _, o := range l.s.pool.Devices() {
		oa := l.s.tasks.get(o)
		if ok, _ := l.allowed("weather", o, oa); ok {
			return false // an online radio already covers weather normally
		}
		if adsbTasks[oa.Idle] || oa.Idle == "off" || !named(o) || l.s.pool.Reserved(o.ID) {
			continue
		}
		own := map[string]string{"sensors": "sensors", "voice": "voice", "duty": "duty"}[oa.Idle]
		if own == "" {
			continue
		}
		cs = append(cs, cand{o.ID, l.job(own).Level})
	}
	if len(cs) == 0 {
		return false
	}
	sort.Slice(cs, func(i, j int) bool {
		if cs[i].level != cs[j].level {
			return cs[i].level > cs[j].level
		}
		return cs[i].id < cs[j].id
	})
	return cs[0].id == d.ID
}

// ---------------------------------------------------------------- deciding

type decision struct {
	Job   string
	Why   string
	Mode  string
	Level int
	Slot  time.Duration // 0: the job's natural round
}

// decide picks a radio's next job. own is the radio's task loop: sensors or voice.
func (l *ladder) decide(e *engine, d sdrpool.Device, a Assignment) decision {
	type cand struct {
		decision
		periodic bool
	}
	var G, B []cand
	add := func(id string, want bool, why string) {
		if !want {
			return
		}
		if ok, _ := l.allowed(id, d, a); !ok {
			return
		}
		j := l.job(id)
		m, mwhy := l.effMode(j)
		if m == "off" {
			return
		}
		if mwhy != "" {
			why += ": guaranteed because " + mwhy
		}
		c := cand{decision{Job: id, Why: why, Mode: m, Level: j.Level}, id == "weather"}
		if m == "guaranteed" {
			G = append(G, c)
		} else {
			B = append(B, c)
		}
	}
	wxWant, wxWhy := e.weatherWanted()
	wxFailover := l.weatherFailover(d, a)
	if wxFailover {
		e.mu.Lock()
		recentWx := !e.lastWx.IsZero() && time.Since(e.lastWx) < 45*time.Minute
		e.mu.Unlock()
		if wxWant && !recentWx {
			j := l.job("weather")
			G = append(G, cand{decision{Job: "weather", Why: wxWhy + " (failover: primary weather SDR offline)", Mode: "guaranteed", Level: j.Level}, true})
		}
	} else {
		add("weather", wxWant, wxWhy)
	}
	if c, ok := e.bestNWR(); ok {
		j := l.job("alert_watch")
		m, _ := l.effMode(j)
		switch {
		case m == "guaranteed" && l.alertRadio() == d.ID:
			add("alert_watch", true, "watching "+c.Name+" for alerts")
		case m == "best_effort" && !l.s.alerts.otherWatching(d.ID):
			add("alert_watch", true, "watching "+c.Name+" for alerts between rounds")
		}
	}
	switch a.Idle {
	case "sensors":
		voiceOK, _ := l.allowed("voice", d, a)
		if !voiceOK || e.sensorsDue() || e.lastSensors.IsZero() {
			add("sensors", true, sensorsReason)
		}
		if voiceOK {
			add("voice", true, "voice watch between sensor & weather rounds")
		}
	case "voice":
		add("voice", true, "voice watch")
		if ok, _ := l.allowed("sensors", d, a); ok && e.sensorsDue() {
			add("sensors", true, sensorsReason)
		}
	}
	l.mu.Lock()
	st := l.radios[d.ID]
	if st == nil {
		st = &radioSched{}
		l.radios[d.ID] = st
	}
	lastJob, lastBE := st.lastJob, st.lastBE
	slot := time.Duration(l.cfg.AlertSlotMin) * time.Minute
	voiceRound := time.Duration(l.cfg.VoiceRoundMin) * time.Minute
	l.mu.Unlock()
	byLevel := func(cs []cand) {
		sort.SliceStable(cs, func(i, j int) bool {
			if cs[i].Level != cs[j].Level {
				return cs[i].Level < cs[j].Level
			}
			if cs[i].periodic != cs[j].periodic {
				return cs[i].periodic
			}
			return cs[j].Job == lastJob // among equals, take turns
		})
	}
	byLevel(G)
	byLevel(B)
	if len(G) > 0 {
		best := G[0]
		if !lastBE && lastJob != "" {
			for _, b := range B {
				if b.Level <= best.Level && !(b.Job == "alert_watch" && best.Job == "weather") {
					b.Slot = slot
					if b.Job == "alert_watch" {
						b.Why += fmt.Sprintf(" (best effort: a %d min slot before the next %s round)", l.cfg.AlertSlotMin, jobWord(best.Job))
					}
					return b.decision
				}
			}
		}
		if best.Job == "voice" && (slices.ContainsFunc(B, func(b cand) bool { return b.Level <= best.Level }) || wxFailover) {
			best.Slot = voiceRound // let the waiting best-effort job or weather failover in now and then
		}
		if best.Job == "voice" && a.Idle == "sensors" && e.s.cfg.SensorsEvery > 0 {
			untilSens := time.Until(e.lastSensors.Add(e.s.cfg.SensorsEvery))
			if untilSens < time.Minute {
				untilSens = time.Minute
			}
			if best.Slot == 0 || untilSens < best.Slot {
				best.Slot = untilSens
			}
		}
		if best.Job == "alert_watch" {
			best.Slot = 5 * time.Minute // a chunk; decided afresh after it
		}
		return best.decision
	}
	if len(B) > 0 {
		b := B[0]
		if b.Job == "alert_watch" {
			b.Slot = 5 * time.Minute
			b.Why += " (best effort: nothing else wants this radio)"
		}
		return b.decision
	}
	return decision{Job: "idle", Why: "nothing on the ladder wants this radio"}
}

func jobWord(id string) string {
	return map[string]string{"sensors": "sensor", "voice": "voice watch", "weather": "weather", "duty": "duty"}[id]
}

func (l *ladder) running(dev string, d decision) {
	l.mu.Lock()
	st := l.radios[dev]
	if st == nil {
		st = &radioSched{}
		l.radios[dev] = st
	}
	if st.Job != d.Job || st.Why != d.Why {
		st.Since = time.Now()
	}
	st.Job, st.Why, st.Mode, st.Level = d.Job, d.Why, d.Mode, d.Level
	st.lastJob, st.lastBE = d.Job, d.Mode == "best_effort" && d.Slot > 0
	l.mu.Unlock()
}

func (l *ladder) stopped(dev string) {
	l.mu.Lock()
	delete(l.radios, dev)
	l.mu.Unlock()
}

// preempts says whether a fresh decision should interrupt the job running.
func (l *ladder) preempts(nd, cur decision, d sdrpool.Device, a Assignment) bool {
	if nd.Job == cur.Job {
		return false
	}
	if ok, _ := l.allowed(cur.Job, d, a); !ok && cur.Job != "idle" {
		return true // no longer allowed here
	}
	if m, _ := l.effMode(l.job(cur.Job)); m == "off" && cur.Job != "idle" {
		return true
	}
	if nd.Mode != "guaranteed" || nd.Job == "weather" {
		return false // a scheduled listen waits for the round to end
	}
	return cur.Job == "idle" || cur.Mode == "best_effort" || nd.Level < cur.Level
}

// ---------------------------------------------------------------- the loop

// sharedLoop runs a sensors or voice radio by the ladder until the lease
// is revoked (a pass) or the task changes.
func (e *engine) sharedLoop(ctx context.Context, lease *sdrpool.Lease) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-lease.Revoked():
			cancel()
		case <-ctx.Done():
		}
	}()
	dev := lease.Dev.ID
	L := e.s.ladder
	defer L.stopped(dev)
	start := e.s.tasks.get(lease.Dev).Idle
	for ctx.Err() == nil {
		a := e.s.tasks.get(lease.Dev)
		if a.Idle != start {
			return nil // the worker picks up the new task
		}
		dc := L.decide(e, lease.Dev, a)
		L.running(dev, dc)
		var jctx context.Context
		var jcancel context.CancelFunc
		if dc.Slot > 0 && dc.Job != "alert_watch" { // the alert watch times its own slot (an alert in progress stretches it)
			jctx, jcancel = context.WithTimeout(ctx, dc.Slot)
		} else {
			jctx, jcancel = context.WithCancel(ctx)
		}
		// interrupt the round when the ladder or the escalation changes
		// in a way that outranks it
		go func(ch <-chan struct{}) {
			for {
				select {
				case <-jctx.Done():
					return
				case <-ch:
					ch = L.changes()
					if nd := L.decide(e, lease.Dev, e.s.tasks.get(lease.Dev)); L.preempts(nd, dc, lease.Dev, e.s.tasks.get(lease.Dev)) {
						e.s.log.Info("ladder: interrupting", "device", dev, "job", dc.Job, "for", nd.Job, "why", nd.Why)
						jcancel()
						return
					}
				}
			}
		}(L.changes())
		t0 := time.Now()
		var err error
		switch dc.Job {
		case "weather":
			e.markWx()
			e.setDuty(dev, "weather", dc.Why)
			err = e.withTCP(jctx, lease, func(conn *rtltcp.Conn) error { return e.weather(jctx, lease, conn) })
		case "alert_watch":
			e.setDuty(dev, "alert watch", dc.Why)
			err = e.withTCP(jctx, lease, func(conn *rtltcp.Conn) error { return e.alertWatch(jctx, lease, conn, dc.Slot) })
		case "sensors":
			e.markSensors()
			e.setDuty(dev, "sensors", dc.Why)
			err = e.sensors(jctx, lease)
		case "voice":
			err = e.voiceLoop(jctx, lease)
		default:
			e.setDuty(dev, "idle", dc.Why)
			select {
			case <-jctx.Done():
			case <-L.changes():
			case <-time.After(30 * time.Second):
			}
		}
		jerr := jctx.Err()
		jcancel()
		if err != nil && jerr == nil && ctx.Err() == nil && !errors.Is(err, context.Canceled) {
			return err
		}
		if time.Since(t0) < 3*time.Second && ctx.Err() == nil {
			// the job had nothing to do (no station heard, a pass about to
			// start): don't spin
			select {
			case <-ctx.Done():
			case <-time.After(10 * time.Second):
			}
		}
	}
	return nil
}

// alertWatch parks on the best NWR station decoding SAME and the tone
// only, for slot (0: until ctx ends: a preemption, a pass). An alert that
// starts near the end of the slot keeps the radio until its message is
// recorded (NNNN, or four minutes).
func (e *engine) alertWatch(ctx context.Context, lease *sdrpool.Lease, conn *rtltcp.Conn, slot time.Duration) error {
	e.mu.Lock()
	c, ok := e.bestNWRLocked()
	busy := ok && e.capturing[c.FreqHz] != ""
	if ok && !busy {
		e.capturing[c.FreqHz] = lease.Dev.ID
	}
	e.mu.Unlock()
	if !ok || busy {
		return nil
	}
	defer func() {
		e.mu.Lock()
		delete(e.capturing, c.FreqHz)
		e.mu.Unlock()
	}()
	end := time.Time{}
	if slot > 0 {
		end = time.Now().Add(slot)
	}
	for ctx.Err() == nil {
		left := 30 * time.Minute
		if !end.IsZero() {
			left = time.Until(end)
		}
		if e.s.alerts.recording(lease.Dev.ID) {
			left = max(left, time.Minute)
		}
		if left < time.Second {
			return nil
		}
		t0 := time.Now()
		err := e.listen(ctx, lease, conn, c, 0, listenOpts{source: "alert watch", maxDur: left, noCooldown: true, alertOnly: true})
		if err != nil || ctx.Err() != nil {
			return err
		}
		if err := setup(conn, e.s.cfg.Rate, e.s.gainFor(lease.Dev), e.s.ppmFor(lease.Dev)); err != nil {
			return err
		}
		if time.Since(t0) < 5*time.Second && !e.s.alerts.recording(lease.Dev.ID) { // carrier not there, or a pass is close
			select {
			case <-ctx.Done():
			case <-time.After(20 * time.Second):
			}
		}
	}
	return nil
}

// weatherWanted: the scheduled NOAA listen is due (any radio) and there is
// a station to hear. markWx starts the next interval.
// When it is due comes from the cycle heard (wxDueLocked, wxareas.go).
func (e *engine) weatherWanted() (bool, string) {
	esc := e.s.ladder != nil && e.s.ladder.escalation().Escalated
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.wxDueLocked(esc)
}

func (e *engine) markWx() {
	e.mu.Lock()
	e.lastWx = time.Now()
	e.mu.Unlock()
}

func (e *engine) sensorsDue() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.s.cfg.SensorsEvery > 0 && time.Since(e.lastSensors) >= e.s.cfg.SensorsEvery
}

func (e *engine) markSensors() {
	e.mu.Lock()
	e.lastSensors = time.Now()
	e.mu.Unlock()
}

// findDev finds a dongle when there is a pool (tests run without one).
func (e *engine) findDev(dev string) (sdrpool.Device, bool) {
	if e.s.pool == nil {
		return sdrpool.Device{}, false
	}
	return e.s.pool.Find(dev)
}

func (e *engine) bestNWR() (channel, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.bestNWRLocked()
}

// recording: an alert's message is being recorded on this radio.
func (a *alertHub) recording(dev string) bool {
	if a == nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	st := a.streams[dev]
	return st != nil && st.rec != nil
}

// otherWatching: another radio is decoding NWR audio now.
func (a *alertHub) otherWatching(dev string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	for d := range a.streams {
		if d != dev {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------- escalation

var (
	reHazardWords = regexp.MustCompile(`(?i)\b(thunderstorms?|t-?storms?|severe|tornado(es)?|funnel cloud|flash flood(ing)?|flood(ing)?|winter storm|blizzard|ice storm|freezing rain|heavy snow|snow squall|high winds?|damaging winds?|wind advisory|hurricane|tropical storm|large hail|hail)\b`)
	reInEffect    = regexp.MustCompile(`(?i)\b(watch|warning)\b.{0,40}\bin effect\b`)
	reNegated     = regexp.MustCompile(`(?i)\b(no|not)\b[^.]{0,40}\b(hazardous|severe|thunder|expected|anticipated)|\bno precipitation\b`)
	reGust        = regexp.MustCompile(`(?i)gust(s|ing)?( up)? (to|of|near) (\d{2,3})`)
)

// hazardMention finds the first sentence in text that names hazardous
// weather and isn't a "no ... expected".
func hazardMention(text string) string {
	for _, s := range regexp.MustCompile(`[.!?;]+`).Split(text, -1) {
		s = strings.TrimSpace(s)
		if s == "" || reNegated.MatchString(s) {
			continue
		}
		if m := reGust.FindStringSubmatch(s); m != nil {
			if v := atoiSafe(m[4]); v >= 40 {
				return s
			}
		}
		if reHazardWords.MatchString(s) || reInEffect.MatchString(s) {
			return s
		}
	}
	return ""
}

func atoiSafe(s string) int { n, _ := atoi(s); return n }

// wxViews are the weather pictures of every NWR station heard.
func (h *wxHub) wxViews(now time.Time) []wx.View {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []wx.View
	for _, st := range h.st {
		out = append(out, st.View(now))
	}
	return out
}

// triggers gathers every current reason to expect inclement weather.
func (l *ladder) triggers(now time.Time) []escReason {
	var rs []escReason
	add := func(kind, text string, seen, until time.Time) {
		if until.After(now) {
			rs = append(rs, escReason{Kind: kind, Text: text, Seen: seen, Until: until})
		}
	}
	// SAME alerts for us, and the tone alone
	for _, al := range l.s.alerts.active() {
		switch {
		case al.Kind == "tone":
			add("tone", fmt.Sprintf("alarm tone heard on %s at %s", al.Transmitter, al.Heard.Local().Format("15:04")), al.Heard, al.Heard.Add(2*time.Hour))
		case al.Test || al.Level == "admin" || al.Level == "test":
		case al.Relevance == "here" || al.Relevance == "nearby":
			until := al.Heard.Add(3 * time.Hour)
			if al.Expires != nil {
				until = al.Expires.Add(30 * time.Minute)
			}
			add("same", fmt.Sprintf("%s for %s (heard %s)", al.EventName, al.Areas, al.Heard.Local().Format("15:04")), al.Heard, until)
		}
	}
	// what NWR reads: hazards, the forecast for the next day, the synopsis
	for _, v := range l.s.wx.wxViews(now) {
		for _, hz := range v.Alerts {
			add("nwr_hazard", "NWR read: "+hz.Event+untilText(hz.Until), hz.Heard, hz.Heard.Add(3*time.Hour))
		}
		for i, p := range v.Forecast.Periods {
			if i >= 3 {
				break
			}
			if m := hazardMention(p.Text); m != "" {
				add("forecast", fmt.Sprintf("forecast for %s: %q", p.Name, m), p.Heard, periodEnd(p, now))
			}
		}
		if v.Synopsis != nil && now.Sub(v.Synopsis.Heard) < 12*time.Hour {
			if m := hazardMention(v.Synopsis.Text); m != "" {
				add("synopsis", fmt.Sprintf("synopsis: %q", m), v.Synopsis.Heard, v.Synopsis.Heard.Add(12*time.Hour))
			}
		}
		// observations: pressure falling fast, strong wind
		if c := v.Current; c != nil && now.Sub(c.ObsTime) < 3*time.Hour {
			if c.WindMPH != nil && *c.WindMPH >= 30 {
				add("obs", fmt.Sprintf("%s wind %d mph at %s", c.Place, *c.WindMPH, c.ObsTime.Local().Format("15:04")), c.ObsTime, c.ObsTime.Add(2*time.Hour))
			}
			if m := reGust.FindStringSubmatch(c.Text); m != nil && atoiSafe(m[4]) >= 40 {
				add("obs", fmt.Sprintf("%s gusts to %s mph", c.Place, m[4]), c.ObsTime, c.ObsTime.Add(2*time.Hour))
			}
			if c.PressureInHg != nil {
				for _, o := range v.History {
					dt := c.ObsTime.Sub(o.ObsTime)
					if o.PressureInHg != nil && dt >= 2*time.Hour && dt <= 3*time.Hour+30*time.Minute {
						if drop := *o.PressureInHg - *c.PressureInHg; drop >= 0.09 {
							add("obs", fmt.Sprintf("pressure at %s fell %.2f inHg in %.0f h", c.Place, drop, dt.Hours()), c.ObsTime, c.ObsTime.Add(3*time.Hour))
							break
						}
					}
				}
			}
		}
	}
	// local weather sensors heard by our radios
	for _, sn := range l.s.sensors.list() {
		if sn.Category != "weather" || now.Sub(sn.LastSeen) > time.Hour {
			continue
		}
		gust := 0.0
		for k, f := range map[string]float64{"wind_max_km_h": 0.621371, "wind_max_m_s": 2.236936, "wind_max_mi_h": 1} {
			if v, ok := sn.Readings[k]; ok {
				gust = math.Max(gust, v*f)
			}
		}
		if gust >= 40 {
			add("sensor", fmt.Sprintf("%s: gust %.0f mph", sn.Model, gust), sn.LastSeen, sn.LastSeen.Add(2*time.Hour))
		}
		if p, ok := sn.Readings["pressure_hPa"]; ok {
			for _, pt := range l.s.sensors.history(sn.Key) {
				dt := sn.LastSeen.Sub(pt.T)
				if v, ok := pt.V["pressure_hPa"]; ok && dt >= 2*time.Hour && dt <= 3*time.Hour+30*time.Minute && v-p >= 3 {
					add("sensor", fmt.Sprintf("%s: pressure fell %.1f hPa in %.0f h", sn.Model, v-p, dt.Hours()), sn.LastSeen, sn.LastSeen.Add(3*time.Hour))
					break
				}
			}
		}
	}
	sort.Slice(rs, func(i, j int) bool { return rs[i].Seen.After(rs[j].Seen) })
	return rs
}

func untilText(u string) string {
	if u == "" {
		return ""
	}
	return " until " + u
}

// periodEnd: when a forecast period is over (6 am / 6 pm boundaries).
func periodEnd(p *wx.Period, now time.Time) time.Time {
	d, err := time.ParseInLocation("2006-01-02", p.Date, time.Local)
	if err != nil {
		return now.Add(12 * time.Hour)
	}
	if p.Night {
		return d.Add(30 * time.Hour) // 6 am the next day
	}
	return d.Add(18 * time.Hour)
}

// evaluate updates the escalation; true when it changed.
func (l *ladder) evaluate(now time.Time) bool {
	rs := l.triggers(now)
	cfg := l.snapshot()
	ts, te := nextTest(cfg.TestWindow, now)
	inTest := cfg.TestWindow.Listen && !ts.IsZero() && !now.Before(ts) && now.Before(te)
	l.mu.Lock()
	defer l.mu.Unlock()
	was, wasTest := l.esc.Escalated, l.esc.TestWindow
	l.esc.Reasons, l.esc.Checked, l.esc.TestWindow, l.esc.Auto = rs, now, inTest, cfg.AutoEscalate
	if rs == nil {
		l.esc.Reasons = []escReason{}
	}
	if len(rs) > 0 {
		t := now
		l.esc.LastTrigger, l.esc.ClearsAt = &t, nil
		if !l.esc.Escalated {
			l.esc.Escalated, l.esc.Since = true, &t
		}
	} else if l.esc.Escalated && l.esc.LastTrigger != nil {
		clears := l.esc.LastTrigger.Add(time.Duration(cfg.ClearAfterMin) * time.Minute)
		l.esc.ClearsAt = &clears
		if now.After(clears) {
			l.esc.Escalated, l.esc.Since, l.esc.ClearsAt = false, nil, nil
		}
	}
	return was != l.esc.Escalated || wasTest != inTest
}

func (l *ladder) run(ctx context.Context) {
	l.s.alerts.notify = l.poke
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	first := time.After(20 * time.Second)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-l.kick:
		case <-first:
		}
		if l.evaluate(time.Now()) {
			e := l.escalation()
			l.s.log.Warn("weather escalation", "escalated", e.Escalated, "test_window", e.TestWindow, "reasons", len(e.Reasons))
			if l.s.bus != nil {
				prefix := strings.Trim(env.String("MQTT_TOPIC_PREFIX", "spectranode"), "/")
				l.s.bus.PublishJSON(prefix+"/weather/escalation", true, e)
			}
			l.broadcast()
		}
	}
}

// ---------------------------------------------------------------- HTTP

type ladderRadio struct {
	Device   string            `json:"device"`
	Label    string            `json:"label,omitempty"`
	Task     string            `json:"task"`
	Locked   bool              `json:"locked,omitempty"`
	Job      string            `json:"job"`
	Why      string            `json:"why"`
	Mode     string            `json:"mode,omitempty"`
	Level    int               `json:"level,omitempty"`
	Since    *time.Time        `json:"since,omitempty"`
	Duty     string            `json:"duty,omitempty"` // the worker's own word for it
	Reserved string            `json:"reserved,omitempty"`
	Allowed  map[string]bool   `json:"allowed"`
	AllowWhy map[string]string `json:"allow_why"`
}

func (l *ladder) view() map[string]any {
	cfg := l.snapshot()
	var radios []ladderRadio
	snap := map[string]sdrpool.DevState{}
	for _, ds := range l.s.pool.Snapshot() {
		snap[ds.ID] = ds
	}
	for _, d := range l.s.pool.Devices() {
		a := l.s.tasks.get(d)
		r := ladderRadio{Device: d.ID, Label: a.Label, Task: a.Idle, Locked: a.Locked, Allowed: map[string]bool{}, AllowWhy: map[string]string{}}
		for _, id := range ladderJobIDs {
			r.Allowed[id], r.AllowWhy[id] = l.allowed(id, d, a)
		}
		l.mu.Lock()
		if st := l.radios[d.ID]; st != nil {
			t := st.Since
			r.Job, r.Why, r.Mode, r.Level, r.Since = st.Job, st.Why, st.Mode, st.Level, &t
		}
		l.mu.Unlock()
		if ds, ok := snap[d.ID]; ok && !ds.ReservedUntil.IsZero() {
			r.Reserved = ds.ReservedFor + " until " + ds.ReservedUntil.Local().Format("15:04")
			r.Job, r.Why = "satellites", "reserved by the pass recorder: "+r.Reserved
		}
		if r.Job == "" {
			switch {
			case adsbTasks[a.Idle]:
				r.Job, r.Why = "adsb", "dedicated ADS-B / UAT decoder; not on the ladder"
			case a.Idle == "off":
				r.Job, r.Why = "off", "parked"
			default:
				r.Job, r.Why = a.Idle, "not run by the ladder right now"
			}
		}
		l.s.scan.mu.Lock()
		if w := l.s.scan.workers[d.ID]; w != nil {
			r.Duty = w.Duty
		}
		l.s.scan.mu.Unlock()
		radios = append(radios, r)
	}
	eff := map[string]string{}
	for _, j := range cfg.Jobs {
		eff[j.ID], _ = l.effMode(j)
	}
	return map[string]any{"config": cfg, "effective_mode": eff, "escalation": l.escalation(), "radios": radios,
		"alert_radio": l.alertRadio(), "next_pass": l.s.guard.NextBlock(time.Now())}
}

// lanWrite refuses a change that comes from, or was forwarded for, a
// public address: the ladder and alert settings are changed from the
// local network only (reading them is fine from anywhere).
func lanWrite(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		addrs := []string{r.RemoteAddr}
		for _, v := range r.Header.Values("X-Forwarded-For") {
			addrs = append(addrs, strings.Split(v, ",")...)
		}
		addrs = append(addrs, r.Header.Values("X-Real-Ip")...)
		for _, a := range addrs {
			a = strings.TrimSpace(a)
			if host, _, err := net.SplitHostPort(a); err == nil {
				a = host
			}
			ip := net.ParseIP(strings.Trim(a, "[]"))
			if ip == nil || !(ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast()) {
				httpErr(w, http.StatusForbidden, errors.New("radio and alert settings can only be changed from the local network"))
				return
			}
		}
		h(w, r)
	}
}

func (l *ladder) routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/sdr/ladder", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, l.view()) })
	mux.HandleFunc("PUT /api/sdr/ladder", lanWrite(func(w http.ResponseWriter, r *http.Request) {
		var c ladderCfg
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&c); err != nil {
			httpErr(w, http.StatusBadRequest, err)
			return
		}
		if err := l.set(c); err != nil {
			httpErr(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, l.view())
	}))
	mux.HandleFunc("POST /api/sdr/ladder/reset", lanWrite(func(w http.ResponseWriter, _ *http.Request) {
		if err := l.set(defaultLadder()); err != nil {
			httpErr(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, l.view())
	}))
}
