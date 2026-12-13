package main

// USB recovery for the dongles, as far as this hardware allows.
//
// Three kinds of trouble, each with its own ladder (lightest step first,
// with backoff between steps, every attempt logged and kept per dongle):
//
//	stalled   the dongle is on the bus but stops sending samples (rtl_tcp
//	          connects, nothing arrives). Two stalls in 10 min take the
//	          next step: in the VM a USB reset, then sysfs re-authorize,
//	          then unbind/rebind; then the host (below).
//	missing   a named dongle that was here is gone from the VM's bus (it
//	          fell off after a lockup, or QEMU lost it). Only the host can
//	          help: re-attach the passthrough, reset the host device,
//	          re-authorize it, cycle the host port, waiting 1, 5 and 15 min
//	          between steps.
//	eeprom    a device came up on a named dongle's port with the RTL2832U
//	          ROM defaults (0bda:2832, serial 77771111153705700): its EEPROM
//	          did not load. A reset makes it enumerate again and re-read it.
//
// When the ladder runs out the dongle is marked needs_replug, with the
// port and what was tried. The hub on this station can't switch port
// power, so "port-cycle" only drops the data link; a physical replug may
// still be the only fix. Nothing here touches a dongle while a satellite
// pass is recording on it or due within 10 minutes.
//
// The host steps go to spectranode-usbctl on the Proxmox host
// (cmd/usbctl), USBCTL_URL and USBCTL_TOKEN.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/sworrl/spectranode/internal/sdrpool"
)

// usbStep is one recovery attempt.
type usbStep struct {
	At      time.Time `json:"at"`
	Action  string    `json:"action"` // reset reauthorize rebind (vm) / host-reattach host-reset host-reauthorize host-port-cycle
	By      string    `json:"by"`     // auto, manual
	OK      bool      `json:"ok"`
	Skipped bool      `json:"skipped,omitempty"`
	Detail  string    `json:"detail"`
}

// usbRec is what we know about one named dongle.
type usbRec struct {
	ID           string    `json:"id"`
	Label        string    `json:"label,omitempty"`
	VMPort       string    `json:"vm_port,omitempty"`   // last sysfs port in the VM (4-1)
	HostPort     string    `json:"host_port,omitempty"` // host port it is passed through from (1-2)
	Present      bool      `json:"present"`
	LastSeen     time.Time `json:"last_seen,omitempty"`
	State        string    `json:"state"` // ok missing recovering eeprom failing needs_replug
	Since        time.Time `json:"since"` // in this state since
	Ladder       string    `json:"ladder,omitempty"`
	Next         int       `json:"next_step"`
	NextAt       time.Time `json:"next_at,omitempty"`
	LastError    string    `json:"last_error,omitempty"`
	LastErrorAt  time.Time `json:"last_error_at,omitempty"`
	Attempts     int       `json:"attempts"`
	LastAttempt  time.Time `json:"last_attempt,omitempty"`
	LastAction   string    `json:"last_action,omitempty"`
	LastSuccess  time.Time `json:"last_success,omitempty"`
	SuccessBy    string    `json:"success_by,omitempty"`
	GiveUp       string    `json:"give_up,omitempty"` // why it needs hands
	ROMPort      string    `json:"rom_port,omitempty"`
	Steps        []usbStep `json:"steps"`
	Busy         string    `json:"busy,omitempty"`
	Blocked      string    `json:"blocked,omitempty"` // why actions are refused right now (a pass)
	lastStallAct time.Time
}

const (
	usbGrace      = 45 * time.Second // missing this long before the ladder starts
	stallQuiet    = 30 * time.Minute // a stall episode ends after this without stalls
	stallStepGap  = 2 * time.Minute
	passKeepClear = 10 * time.Minute
)

var (
	missingLadder = []string{"host-reattach", "host-reset", "host-reauthorize", "host-port-cycle"}
	missingWaits  = []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, 2 * time.Minute}
	eepromLadder  = []string{"reset", "reset", "reauthorize", "host-reset", "host-port-cycle"}
	eepromWaits   = []time.Duration{30 * time.Second, 2 * time.Minute, 2 * time.Minute, 5 * time.Minute, 2 * time.Minute}
	stallLadder   = []string{"reset", "reauthorize", "rebind", "host-reattach", "host-reset", "host-reauthorize", "host-port-cycle"}
)

// hostPort is spectranode-usbctl's view of one passed-through port.
type hostPort struct {
	ID   string `json:"id"`
	Port string `json:"port"`
	Host struct {
		Present    bool   `json:"present"`
		Authorized bool   `json:"authorized"`
		VIDPID     string `json:"vid_pid"`
		Product    string `json:"product"`
		Serial     string `json:"serial"`
	} `json:"host"`
	VM struct {
		Attached  bool   `json:"attached"`
		GuestPort string `json:"guest_port"`
		Product   string `json:"product"`
		Line      string `json:"line"`
	} `json:"vm"`
	LastSeen *struct {
		Serial  string    `json:"serial"`
		Product string    `json:"product"`
		At      time.Time `json:"at"`
	} `json:"last_seen"`
	PortDev  string   `json:"port_dev"`
	PortOff  bool     `json:"port_disabled"`
	Stale    bool     `json:"vm_stale"`
	PowerSw  bool     `json:"power_switching"`
	PowerMsg string   `json:"power_note"`
	Siblings []string `json:"siblings"`
	Log      []struct {
		Time string `json:"time"`
		Text string `json:"text"`
	} `json:"log"`
}

type usbHub struct {
	s    *service
	path string
	url  string
	tok  string
	cli  *http.Client

	mu      sync.Mutex
	recs    map[string]*usbRec
	host    []hostPort
	hostAt  time.Time
	hostErr string
	roms    []sdrpool.USBDev // devices with ROM defaults right now
	vm      []sdrpool.USBDev
	act     sync.Mutex // one recovery action at a time (host actions serialize per hub this way too)
}

func newUSBHub(s *service) *usbHub {
	u := &usbHub{s: s, path: filepath.Join(s.cfg.DataDir, "scanner", "usb.json"), recs: map[string]*usbRec{},
		url: strings.TrimRight(os.Getenv("USBCTL_URL"), "/"), tok: os.Getenv("USBCTL_TOKEN"), cli: &http.Client{Timeout: 2 * time.Minute}}
	if b, err := os.ReadFile(u.path); err == nil {
		var rs []*usbRec
		if json.Unmarshal(b, &rs) == nil {
			for _, r := range rs {
				r.Busy = ""
				u.recs[r.ID] = r
			}
		}
	}
	return u
}

func (u *usbHub) saveLocked() {
	rs := make([]*usbRec, 0, len(u.recs))
	for _, r := range u.recs {
		rs = append(rs, r)
	}
	sort.Slice(rs, func(i, j int) bool { return rs[i].ID < rs[j].ID })
	b, _ := json.MarshalIndent(rs, "", " ")
	_ = writeFileAtomic(u.path, b)
}

func (u *usbHub) hostOn() bool { return u.url != "" && u.tok != "" }

// rec returns (making it) the record for a named dongle. Caller holds mu.
func (u *usbHub) recLocked(id string) *usbRec {
	r := u.recs[id]
	if r == nil {
		r = &usbRec{ID: id, State: "ok", Since: time.Now(), Steps: []usbStep{}}
		u.recs[id] = r
	}
	return r
}

func (r *usbRec) setState(st string) {
	if r.State != st {
		r.State, r.Since = st, time.Now()
	}
}

func (r *usbRec) addStep(st usbStep) {
	r.Steps = append(r.Steps, st)
	if len(r.Steps) > 40 {
		r.Steps = r.Steps[len(r.Steps)-40:]
	}
	if st.Skipped {
		return
	}
	r.Attempts++
	r.LastAttempt, r.LastAction = st.At, st.Action
	if !st.OK {
		r.LastError, r.LastErrorAt = st.Action+": "+st.Detail, st.At
	}
}

func (u *usbHub) logStep(id string, st usbStep) {
	lg := u.s.log.With("device", id, "action", st.Action, "by", st.By, "ok", st.OK, "detail", st.Detail)
	switch {
	case st.Skipped:
		lg.Info("usb recovery step skipped")
	case st.OK:
		lg.Warn("usb recovery step")
	default:
		lg.Error("usb recovery step failed")
	}
}

// ---------------------------------------------------------------- watching

func (u *usbHub) run(ctx context.Context) {
	// Seed the expected dongles from the task assignments: a named dongle
	// that has a task and isn't here is missing, even across restarts.
	u.s.tasks.mu.Lock()
	var named []string
	labels := map[string]string{}
	for id, a := range u.s.tasks.assign {
		if hasLetter(id) {
			named = append(named, id)
			labels[id] = a.Label
		}
	}
	u.s.tasks.mu.Unlock()
	u.mu.Lock()
	if _, err := os.Stat(u.path); err != nil {
		for _, id := range named {
			r := u.recLocked(id)
			r.Label = labels[id]
		}
	}
	u.saveLocked()
	u.mu.Unlock()
	u.refreshHost(ctx)
	for {
		u.tick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(10 * time.Second):
		}
	}
}

func (u *usbHub) tick(ctx context.Context) {
	devs := sdrpool.ListRTL("/sys")
	now := time.Now()
	var roms []sdrpool.USBDev
	u.mu.Lock()
	seen := map[string]bool{}
	for _, d := range devs {
		if d.ROMDefault() {
			roms = append(roms, d)
			continue
		}
		if !hasLetter(d.Serial) {
			continue
		}
		r := u.recLocked(d.Serial)
		seen[d.Serial] = true
		if !r.Present && !r.LastSeen.IsZero() && r.State != "ok" {
			// back: whatever ran last brought it back (or a person did)
			by := "it came back by itself or someone replugged it"
			if r.LastAction != "" && now.Sub(r.LastAttempt) < 3*time.Minute {
				by = "after " + r.LastAction
			}
			r.LastSuccess, r.SuccessBy = now, by
			r.addStep(usbStep{At: now, Action: "back", By: "auto", OK: true, Skipped: true, Detail: d.Serial + " is back on VM port " + d.Port + " (" + by + ")"})
			u.s.log.Warn("dongle back", "device", d.Serial, "port", d.Port, "by", by)
		}
		r.Present, r.LastSeen, r.VMPort = true, now, d.Port
		if r.Ladder == "missing" || r.Ladder == "eeprom" || r.State == "missing" || r.State == "needs_replug" && r.Ladder != "stall" {
			r.setState("ok")
			r.Ladder, r.Next, r.NextAt, r.GiveUp, r.ROMPort = "", 0, time.Time{}, "", ""
		}
		if r.Ladder == "stall" && now.Sub(r.lastStallAct) > stallQuiet && now.Sub(r.LastErrorAt) > stallQuiet {
			r.LastSuccess, r.SuccessBy = now, "no stalls for 30 min after "+r.LastAction
			r.setState("ok")
			r.Ladder, r.Next, r.GiveUp = "", 0, ""
		}
	}
	if a := u.s.tasks; a != nil {
		for id, r := range u.recs {
			if r.Label == "" {
				if d, ok := u.s.pool.Find(id); ok {
					r.Label = a.get(d).Label
				}
			}
		}
	}
	for id, r := range u.recs {
		if seen[id] {
			continue
		}
		if r.Present {
			r.Present = false
			u.s.log.Error("dongle gone from the VM's USB bus", "device", id, "last_port", r.VMPort)
		}
		if r.State == "ok" || r.Ladder == "stall" {
			r.setState("missing")
			r.Ladder, r.Next, r.NextAt, r.GiveUp = "missing", 0, now.Add(usbGrace), ""
		}
		// a ROM-default device on its port: the EEPROM didn't load
		for _, d := range roms {
			if r.VMPort != "" && d.Port == r.VMPort && r.Ladder != "eeprom" {
				r.setState("eeprom")
				r.Ladder, r.Next, r.NextAt, r.GiveUp, r.ROMPort = "eeprom", 0, now.Add(10*time.Second), "", d.Port
				u.s.log.Error("dongle came up without its EEPROM (ROM defaults)", "device", id, "port", d.Port, "ids", d.VIDPID, "serial", d.Serial)
			}
		}
		if r.Ladder == "eeprom" && !slices.ContainsFunc(roms, func(d sdrpool.USBDev) bool { return d.Port == r.ROMPort }) {
			r.setState("missing") // the ROM device went away too
			r.Ladder, r.Next, r.NextAt, r.ROMPort = "missing", 0, now.Add(usbGrace), ""
		}
	}
	u.roms, u.vm = roms, devs
	var due []string
	for id, r := range u.recs {
		if r.Ladder != "" && r.Ladder != "stall" && r.Busy == "" && !r.NextAt.IsZero() && now.After(r.NextAt) {
			due = append(due, id)
		}
	}
	busyLadder := false
	for _, r := range u.recs {
		busyLadder = busyLadder || (r.Ladder != "" && r.GiveUp == "")
	}
	u.saveLocked()
	u.mu.Unlock()
	if every := map[bool]time.Duration{true: time.Minute, false: 5 * time.Minute}[busyLadder]; time.Since(u.hostAt) > every {
		u.refreshHost(ctx)
	}
	sort.Strings(due)
	for _, id := range due {
		u.ladderStep(ctx, id)
	}
}

// ladderStep runs the next step of a dongle's missing/eeprom ladder.
func (u *usbHub) ladderStep(ctx context.Context, id string) {
	u.mu.Lock()
	r := u.recs[id]
	if r == nil || r.Present || r.Ladder == "" || r.Ladder == "stall" {
		u.mu.Unlock()
		return // back already, or nothing to do
	}
	steps, waits := missingLadder, missingWaits
	if r.Ladder == "eeprom" {
		steps, waits = eepromLadder, eepromWaits
	}
	if r.Next >= len(steps) {
		hp := u.hostPortFor(id)
		canPowerCycle := hp.PowerSw || hp.Host.Present
		if r.GiveUp == "" {
			r.GiveUp = u.giveUpLocked(r)
			r.setState("needs_replug")
			if canPowerCycle {
				u.s.log.Error("dongle needs a physical replug; will retry host recovery every 15m", "device", id, "why", r.GiveUp)
			} else {
				u.s.log.Error("dongle needs a physical replug; pausing auto-retries until it reappears on host USB", "device", id, "why", r.GiveUp)
			}
		}
		// If the dongle is completely gone from the host bus and the hub
		// cannot cut 5V VBUS power, stop hammering host-port-cycle (which
		// only spams xHCI -62/-110 timeouts). refreshHost() automatically
		// resumes recovery the moment the dongle reappears on the host bus.
		if !canPowerCycle {
			r.NextAt = time.Time{}
		} else if u.hostOn() && len(steps) >= 2 {
			r.Next = len(steps) - 2
			r.NextAt = time.Now().Add(15 * time.Minute)
		} else {
			r.Next = 0
			r.NextAt = time.Now().Add(15 * time.Minute)
		}
		u.saveLocked()
		u.mu.Unlock()
		return
	}
	if r.State == "needs_replug" && r.GiveUp != "" {
		hp := u.hostPortFor(id)
		if !hp.PowerSw && !hp.Host.Present {
			r.NextAt = time.Time{}
			u.saveLocked()
			u.mu.Unlock()
			return
		}
	}
	action := steps[r.Next]
	if why := u.blockedForAction(id, action); why != "" {
		r.NextAt = time.Now().Add(time.Minute)
		r.Blocked = why
		u.mu.Unlock()
		return
	}
	if r.GiveUp == "" {
		r.setState(map[string]string{"missing": "recovering", "eeprom": "eeprom"}[r.Ladder])
	}
	short := u.hostDeauthorized(id)
	u.mu.Unlock()
	if short {
		action = "host-reauthorize"
	}

	st := u.perform(ctx, id, action, "auto")

	u.mu.Lock()
	r.Next++
	i := min(r.Next-1, len(waits)-1)
	wait := waits[i]
	if st.Skipped {
		wait = 2 * time.Second
	}
	r.NextAt = time.Now().Add(wait)
	u.saveLocked()
	u.mu.Unlock()
}

func (u *usbHub) giveUpLocked(r *usbRec) string {
	var tried []string
	for _, st := range r.Steps {
		if st.At.After(r.Since.Add(-time.Second)) && !st.Skipped && st.Action != "back" {
			tried = append(tried, st.Action)
		}
	}
	where := "host port " + r.HostPort
	if r.HostPort == "" {
		where = "its USB port"
	}
	msg := fmt.Sprintf("%s needs a physical replug at %s", r.ID, where)
	if r.Ladder == "eeprom" {
		msg = fmt.Sprintf("%s keeps coming up without its EEPROM at %s; unplug it for a few seconds and plug it back in", r.ID, where)
	}
	if len(tried) > 0 {
		msg += ". Tried: " + strings.Join(tried, ", ")
	}
	if !u.hostOn() {
		msg += ". The host USB service isn't set up (USBCTL_URL), so only in-VM steps could run"
	} else {
		msg += ". This hub can't cut port power, so software can't power-cycle it"
	}
	return msg
}

// stalled is called when a dongle stops sending samples: it runs the next
// step of the stall ladder and reports whether an action was attempted.
func (u *usbHub) stalled(ctx context.Context, d sdrpool.Device, why string) bool {
	if u == nil {
		return false
	}
	if !named(d) {
		// unnamed dongles are parked; a plain reset is still fine
		if port := sdrpool.PortOf(d); port != "" {
			err := sdrpool.ResetPort(port)
			u.s.log.Warn("unnamed dongle stalled; USB reset", "device", d.ID, "port", port, "err", err)
			return true
		}
		return false
	}
	u.mu.Lock()
	r := u.recLocked(d.ID)
	now := time.Now()
	if !r.Present || r.Ladder == "missing" || r.Ladder == "eeprom" {
		r.LastError, r.LastErrorAt = "stalled: "+why, now
		u.mu.Unlock()
		return false
	}
	if r.Ladder != "stall" || now.Sub(r.lastStallAct) > stallQuiet {
		r.Ladder, r.Next, r.GiveUp = "stall", 0, ""
	}
	r.LastError, r.LastErrorAt = "stalled: "+why, now
	if r.Busy != "" || now.Sub(r.lastStallAct) < stallStepGap {
		u.mu.Unlock()
		return false
	}
	u.mu.Unlock()
	u.refreshHost(ctx)
	u.mu.Lock()
	if r.Next >= len(stallLadder) {
		if r.GiveUp == "" {
			r.GiveUp = u.giveUpLocked(r)
			r.setState("needs_replug")
			u.s.log.Error("dongle keeps stalling; wrapping stall ladder to keep trying", "device", d.ID, "why", r.GiveUp)
			u.saveLocked()
		}
		// Wrap around to the start of the stall ladder so unattended radios
		// never stay permanently wedged.
		r.Next = 0
	}
	action := stallLadder[r.Next]
	if why := u.blockedForAction(d.ID, action); why != "" {
		r.Blocked = why
		u.mu.Unlock()
		return false
	}
	if u.hostDeauthorized(d.ID) {
		action = "host-reauthorize" // the host has it switched off: that first
	} else {
		r.Next++
	}
	r.lastStallAct = now
	r.setState("failing")
	u.mu.Unlock()
	st := u.perform(ctx, d.ID, action, "auto")
	if st.OK {
		u.s.scan.kick(d.ID)
	}
	u.s.scan.setWorker(d.ID, func(w *workerState) { w.Error = "stopped sending samples; " + st.Action + ": " + st.Detail })
	return true
}

// ---------------------------------------------------------------- guards

// blocked says why a dongle must be left alone right now for a manual/hub-wide
// action: a satellite pass is actively recording on it or on a sibling port.
func (u *usbHub) blocked(id string) string {
	return u.blockedForAction(id, "")
}

// blockedForAction checks whether action on id would disrupt an active pass.
// If id itself is stalling or missing, recovering id before an upcoming pass
// is essential so the pass can succeed; only hub-wide port-cycle actions are
// blocked while a sibling dongle on the same hub is actively recording a pass.
func (u *usbHub) blockedForAction(id, action string) string {
	if action == "" {
		if w := u.passBlock(id, false); w != "" {
			return w
		}
	}
	if action == "host-port-cycle" || action == "" {
		hp := u.hostPortFor(id)
		for _, sib := range hp.Siblings {
			for oid, o := range u.recs {
				if oid != id && o.HostPort == sib {
					if w := u.passBlock(oid, true); w != "" {
						return "shares a hub with " + oid + ": " + w
					}
				}
			}
		}
	}
	return ""
}

func (u *usbHub) passBlock(id string, activeOnly bool) string {
	pd := u.s.tasks.passesDevice()
	if id != pd {
		if d, ok := u.s.pool.Find(id); !ok || (d.ID != pd && d.Serial != pd) {
			return ""
		}
	}
	if u.s.pool.Reserved(id) {
		for _, d := range u.s.pool.Snapshot() {
			if d.ID == id && !d.ReservedUntil.IsZero() {
				return d.ReservedFor + " until " + d.ReservedUntil.Local().Format("15:04")
			}
		}
		return "reserved for a satellite pass"
	}
	if activeOnly {
		return ""
	}
	now := time.Now()
	_, wins := u.s.guard.Status()
	for _, w := range wins {
		if w.Reason == "blackout" {
			continue
		}
		if now.After(w.Start) && now.Before(w.End) {
			return fmt.Sprintf("satellite pass %s–%s on this radio", w.Start.Local().Format("15:04"), w.End.Local().Format("15:04"))
		}
	}
	return ""
}

// ---------------------------------------------------------------- host service

func (u *usbHub) refreshHost(ctx context.Context) {
	if !u.hostOn() {
		return
	}
	var out struct {
		Ports []hostPort `json:"ports"`
	}
	err := u.hostCall(ctx, http.MethodGet, "/api/ports", &out)
	u.mu.Lock()
	defer u.mu.Unlock()
	u.hostAt = time.Now()
	if err != nil {
		u.hostErr = err.Error()
		return
	}
	u.hostErr, u.host = "", out.Ports
	// learn which host port each named dongle lives on
	presentPorts := map[string]bool{}
	for _, p := range out.Ports {
		if p.Host.Present {
			presentPorts[p.Port] = true
		}
		for id, r := range u.recs {
			switch {
			case p.Host.Present && p.Host.Serial == id:
				r.HostPort = p.Port
			case !p.Host.Present && p.LastSeen != nil && p.LastSeen.Serial == id && (r.HostPort == "" || !presentPorts[r.HostPort]):
				r.HostPort = p.Port
			}
		}
	}
	// it gave up, and now the host has it again (someone replugged it) but
	// the VM still doesn't: run the ladder again (re-attach comes first)
	for _, p := range out.Ports {
		for id, r := range u.recs {
			if r.GiveUp != "" && r.Ladder == "missing" && !r.Present && p.Host.Present && p.Host.Serial == id {
				r.GiveUp, r.Next, r.NextAt = "", 0, time.Now().Add(20*time.Second)
				r.setState("recovering")
				r.addStep(usbStep{At: time.Now(), Action: "host-sees-it", By: "auto", OK: true, Skipped: true, Detail: "the host has " + id + " on " + p.Port + " again but the VM doesn't; trying again"})
			}
		}
	}
	// a VM port maps to a host port through the guest port number
	for _, r := range u.recs {
		if r.HostPort != "" || r.VMPort == "" {
			continue
		}
		for _, p := range out.Ports {
			if p.VM.GuestPort != "" && p.VM.GuestPort == sdrpool.GuestPort(r.VMPort) {
				r.HostPort = p.Port
			}
		}
	}
}

// hostDeauthorized: the host has the device on its bus but switched off
// (authorized=0), which leaves the VM with a half-working dongle. Caller
// holds mu.
func (u *usbHub) hostDeauthorized(id string) bool {
	hp := u.hostPortFor(id)
	return hp.ID != "" && hp.Host.Present && !hp.Host.Authorized
}

func (u *usbHub) hostPortFor(id string) hostPort {
	r := u.recs[id]
	if r == nil || r.HostPort == "" {
		return hostPort{}
	}
	for _, p := range u.host {
		if p.Port == r.HostPort {
			return p
		}
	}
	return hostPort{Port: r.HostPort}
}

func (u *usbHub) hostCall(ctx context.Context, method, path string, out any) error {
	cctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, method, u.url+path, bytes.NewReader(nil))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+u.tok)
	req.Header.Set("X-Requested-By", "scanner")
	resp, err := u.cli.Do(req)
	if err != nil {
		return fmt.Errorf("host USB service: %w", err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(b, &e) == nil && e.Error != "" {
			return errors.New(e.Error)
		}
		return fmt.Errorf("host USB service: %s", resp.Status)
	}
	return json.Unmarshal(b, out)
}

// ---------------------------------------------------------------- actions

var usbActions = map[string]bool{"reset": true, "eeprom": true, "reauthorize": true, "rebind": true,
	"host-reattach": true, "host-reset": true, "host-reauthorize": true, "host-port-cycle": true}

// perform runs one action on a dongle and records it.
func (u *usbHub) perform(ctx context.Context, id, action, by string) usbStep {
	u.act.Lock()
	defer u.act.Unlock()
	u.mu.Lock()
	r := u.recLocked(id)
	r.Busy = action
	vmPort, romPort, present := r.VMPort, r.ROMPort, r.Present
	hp := u.hostPortFor(id)
	u.mu.Unlock()
	if !named(sdrpool.Device{ID: id, Serial: id}) {
		// a parked, unnamed dongle: act on its current port
		if d, ok := u.s.pool.Find(id); ok {
			vmPort, present = sdrpool.PortOf(d), true
		}
	}
	st := usbStep{At: time.Now(), Action: action, By: by}
	skip := func(why string) { st.Skipped, st.Detail = true, why }
	vmTarget := func() string {
		if romPort != "" && !present {
			return romPort
		}
		if present {
			return vmPort
		}
		return ""
	}
	switch action {
	case "reset", "eeprom", "reauthorize", "rebind":
		port := vmTarget()
		if port == "" {
			skip("not on the VM's USB bus")
			break
		}
		var err error
		switch action {
		case "reset", "eeprom":
			err = sdrpool.ResetPort(port)
		case "reauthorize":
			err = sdrpool.Reauthorize(port)
		case "rebind":
			err = sdrpool.Rebind(port)
		}
		if err != nil {
			st.Detail = err.Error()
			break
		}
		got := u.waitVM(ctx, id, port, 12*time.Second)
		st.OK = got != nil && !got.ROMDefault()
		switch {
		case got == nil:
			st.Detail = "done, but nothing is on VM port " + port + " yet"
		case got.ROMDefault():
			st.Detail = fmt.Sprintf("done; VM port %s still shows ROM defaults (%s, serial %s)", port, got.VIDPID, got.Serial)
		default:
			st.Detail = fmt.Sprintf("done; %s is on VM port %s (%s)", got.Serial, got.Port, got.Product)
		}
	default: // host
		if !u.hostOn() {
			skip("host USB service not set up (USBCTL_URL)")
			break
		}
		if hp.Port == "" {
			u.refreshHost(ctx)
			u.mu.Lock()
			hp = u.hostPortFor(id)
			u.mu.Unlock()
		}
		if hp.Port == "" {
			skip("don't know which host port it is on")
			break
		}
		hostAct := strings.TrimPrefix(action, "host-")
		if (hostAct == "reset" || hostAct == "reauthorize") && hp.Host.VIDPID == "" && !hp.Host.Present && hp.ID != "" {
			skip("nothing on host port " + hp.Port + " (it fell off the host's bus too)")
			break
		}
		var res struct {
			OK     bool     `json:"ok"`
			Detail string   `json:"detail"`
			Steps  []string `json:"steps"`
			Warn   string   `json:"warning"`
			Log    []struct {
				Text string `json:"text"`
			} `json:"log"`
		}
		if err := u.hostCall(ctx, http.MethodPost, "/api/ports/"+url.PathEscape(hp.Port)+"/"+hostAct, &res); err != nil {
			st.Detail = err.Error()
			break
		}
		got := u.waitVM(ctx, id, "", 15*time.Second)
		st.OK = res.OK && got != nil && !got.ROMDefault()
		st.Detail = "host " + hp.Port + ": " + res.Detail
		if got != nil && !got.ROMDefault() {
			st.Detail += "; the VM sees it on port " + got.Port
		} else if res.OK {
			st.Detail += "; not in the VM yet"
		}
		if res.Warn != "" {
			st.Detail += " (" + res.Warn + ")"
		}
		var kl []string
		for _, l := range res.Log {
			kl = append(kl, l.Text)
		}
		if len(kl) > 0 {
			st.Detail += ". Kernel: " + strings.Join(kl[max(0, len(kl)-4):], " | ")
		}
	}
	u.mu.Lock()
	r.Busy = ""
	r.addStep(st)
	if st.OK {
		r.LastSuccess, r.SuccessBy = st.At, action
	}
	u.saveLocked()
	u.mu.Unlock()
	u.logStep(id, st)
	if !st.Skipped && strings.HasPrefix(action, "host-") {
		u.refreshHost(ctx)
	}
	return st
}

// waitVM waits for the dongle (by serial; or anything on port) to show
// up in the VM's sysfs.
func (u *usbHub) waitVM(ctx context.Context, id, port string, d time.Duration) *sdrpool.USBDev {
	end := time.Now().Add(d)
	var last *sdrpool.USBDev
	for {
		for _, x := range sdrpool.ListRTL("/sys") {
			if x.Serial == id {
				return &x
			}
			if port != "" && x.Port == port {
				cp := x
				last = &cp
			}
		}
		if time.Now().After(end) || ctx.Err() != nil {
			return last
		}
		time.Sleep(time.Second)
	}
}

// ---------------------------------------------------------------- API

type usbView struct {
	Dongles []*usbRec        `json:"dongles"`
	Others  []sdrpool.USBDev `json:"others"` // RTL devices without a name (ROM defaults, numeric serials)
	Host    struct {
		Configured bool       `json:"configured"`
		At         time.Time  `json:"at,omitempty"`
		Error      string     `json:"error,omitempty"`
		Ports      []hostPort `json:"ports"`
	} `json:"host"`
	Note string `json:"note"`
}

func (u *usbHub) view() usbView {
	u.mu.Lock()
	defer u.mu.Unlock()
	var v usbView
	for _, r := range u.recs {
		cp := *r
		cp.Steps = append([]usbStep{}, r.Steps...)
		cp.Blocked = u.blocked(r.ID)
		v.Dongles = append(v.Dongles, &cp)
	}
	sort.Slice(v.Dongles, func(i, j int) bool { return v.Dongles[i].ID < v.Dongles[j].ID })
	if v.Dongles == nil {
		v.Dongles = []*usbRec{}
	}
	v.Others = []sdrpool.USBDev{}
	for _, d := range u.vm {
		if !hasLetter(d.Serial) || d.ROMDefault() {
			v.Others = append(v.Others, d)
		}
	}
	v.Host.Configured, v.Host.At, v.Host.Error, v.Host.Ports = u.hostOn(), u.hostAt, u.hostErr, u.host
	if v.Host.Ports == nil {
		v.Host.Ports = []hostPort{}
	}
	v.Note = "No hub here switches port power, so software can reset, re-authorize, re-attach and drop the port link but can't cut power. A dongle that fell off the bus may still need a physical replug."
	for _, p := range u.host {
		if p.PowerSw {
			v.Note = "Port power switching is available (uhubctl); port-cycle cuts power on those ports."
		}
	}
	return v
}

func (u *usbHub) routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/sdr/usb", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, u.view()) })
	mux.HandleFunc("POST /api/sdr/usb/{device}/{action}", func(w http.ResponseWriter, r *http.Request) {
		id, action := r.PathValue("device"), r.PathValue("action")
		if action == "revive" {
			u.mu.Lock()
			rec := u.recs[id]
			if rec == nil {
				u.mu.Unlock()
				httpErr(w, http.StatusNotFound, fmt.Errorf("no record of %s", id))
				return
			}
			if why := u.blocked(id); why != "" {
				u.mu.Unlock()
				httpErr(w, http.StatusConflict, fmt.Errorf("not now: %s", why))
				return
			}
			if rec.Present {
				u.mu.Unlock()
				httpErr(w, http.StatusConflict, fmt.Errorf("%s is on the bus; use Reset USB instead", id))
				return
			}
			if rec.Ladder != "eeprom" {
				rec.Ladder = "missing"
			}
			rec.Next, rec.NextAt, rec.GiveUp = 0, time.Now(), ""
			rec.setState("recovering")
			rec.addStep(usbStep{At: time.Now(), Action: "revive", By: "manual", OK: true, Skipped: true, Detail: "started the recovery ladder again"})
			u.saveLocked()
			u.mu.Unlock()
			go u.ladderStep(context.WithoutCancel(r.Context()), id)
			writeJSON(w, map[string]any{"ok": true, "detail": "Started. Each step waits a while before the next; this page shows them as they run."})
			return
		}
		if action == "stalled" {
			why := strings.TrimSpace(r.URL.Query().Get("why"))
			if why == "" {
				why = "reported stalled by pass recorder"
			}
			d, ok := u.s.pool.Find(id)
			if !ok {
				d = sdrpool.Device{ID: id, Serial: id}
			}
			ran := u.stalled(context.WithoutCancel(r.Context()), d, why)
			writeJSON(w, map[string]any{"ok": ran, "device": id, "action": "stalled"})
			return
		}
		if !usbActions[action] {
			httpErr(w, http.StatusBadRequest, fmt.Errorf("unknown action %q", action))
			return
		}
		_, inPool := u.s.pool.Find(id)
		u.mu.Lock()
		_, known := u.recs[id]
		why := u.blockedForAction(id, action)
		busy := ""
		if rec := u.recs[id]; rec != nil {
			busy = rec.Busy
		}
		u.mu.Unlock()
		switch {
		case !known && !inPool:
			httpErr(w, http.StatusNotFound, fmt.Errorf("no dongle %q", id))
			return
		case why != "":
			httpErr(w, http.StatusConflict, fmt.Errorf("not now: %s", why))
			return
		case busy != "":
			httpErr(w, http.StatusConflict, fmt.Errorf("%s is already running on %s", busy, id))
			return
		}
		st := u.perform(context.WithoutCancel(r.Context()), id, action, "manual")
		if !known {
			u.mu.Lock()
			if !named(sdrpool.Device{ID: id, Serial: id}) {
				delete(u.recs, id) // no lasting record for parked numeric IDs
				u.saveLocked()
			}
			u.mu.Unlock()
		}
		if st.OK {
			u.s.scan.kick(id) // restart its task on the fresh device
		}
		writeJSON(w, st)
	})
	mux.HandleFunc("DELETE /api/sdr/usb/{device}", func(w http.ResponseWriter, r *http.Request) {
		u.mu.Lock()
		defer u.mu.Unlock()
		id := r.PathValue("device")
		if rec := u.recs[id]; rec == nil || rec.Present {
			httpErr(w, http.StatusConflict, fmt.Errorf("%s is not a missing dongle", id))
			return
		}
		delete(u.recs, id)
		u.saveLocked()
		writeJSON(w, map[string]bool{"ok": true})
	})
}
