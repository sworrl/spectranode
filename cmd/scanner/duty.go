package main

// The background duty cycle: no dongle sits idle. Per dongle, in priority
// order (sdrpool enforces the order with leases and reservations):
//
//	1 pass       the satellite pass recorder (reserved around every pass,
//	             2 min pre-roll, through recordings and surveys)
//	2 capture    the scanner locked on a signal
//	3 spectrum   a user's live spectrum / waterfall
//	4 background this rotation, weighted by DUTY_WEIGHTS:
//	     mapping       one wide rtl_power sweep (24–1766 MHz), stored as a
//	                   time-series row with the station position, folded
//	                   into hour-of-day occupancy, and searched for carriers
//	                   the database doesn't list
//	     updating      measure every database entry near us (FM, NWR,
//	                   repeaters, channel plans) and mark it heard / not heard
//	     transcribing  short clips of voice channels heard recently (NWR,
//	                   repeaters, airband, marine...) sent for transcription
//	     listening     the quick-hop scanner over the location-filtered DB
//	   and, ahead of the rotation every DUTY_SENSORS_EVERY:
//	     sensors       rtl_433 hopping 315 / 345 / 433.92 / 915 MHz and rtlamr on
//	                   912.6 MHz: weather stations, tyre sensors, meters,
//	                   anything they decode (sensors.go)
//	   and every DUTY_WEATHER_EVERY:
//	     weather       one long listen (DUTY_WEATHER_LISTEN, a whole loop of
//	                   the broadcast) to the strongest NOAA Weather Radio
//	                   station, transcribed and parsed into the weather view
//	   and, when the radio ladder makes it guaranteed on this radio:
//	     alert watch   parked on NOAA decoding alert headers only (ladder.go)
//
// Radios on the sensors or voice task are run by the priority ladder
// instead (ladder.go), which also decides the sensors and weather jobs here.
//
// Anything above preempts the background within about a second: hops last
// ~130 ms and rtl_power is killed outright.

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sworrl/spectranode/internal/freqdb"
	"github.com/sworrl/spectranode/internal/rtltcp"
	"github.com/sworrl/spectranode/internal/sdrpool"
)

var dutyNames = map[string]bool{"mapping": true, "updating": true, "transcribing": true, "listening": true, "weather": true, "sensors": true}

// voice categories worth a clip for the "what's being said" log.
var voiceCats = map[string]bool{
	freqdb.CatNWR: true, freqdb.CatHamRepeater: true, freqdb.CatHamSimplex: true, freqdb.CatAviation: true,
	freqdb.CatMarine: true, freqdb.CatPublicSafety: true, freqdb.CatBusiness: true, freqdb.CatGMRS: true,
	freqdb.CatFRS: true, freqdb.CatMURS: true, freqdb.CatCB: true,
}

func (e *engine) active() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.running || e.dutyOn
}

func (e *engine) setDuty(dev, duty, reason string) {
	e.s.tasks.note(dev, duty, reason)
	e.setWorker(dev, func(w *workerState) {
		if w.Duty != duty || w.Reason != reason {
			w.Since = time.Now()
		}
		w.Duty, w.Reason = duty, reason
	})
	e.publishSDR(dev)
}

// publishSDR sends spectranode/sdr/<id>/state (retained).
func (e *engine) publishSDR(dev string) {
	if e.s.bus == nil {
		return
	}
	e.mu.Lock()
	w := e.workers[dev]
	var ws workerState
	if w != nil {
		ws = *w
	}
	e.mu.Unlock()
	e.s.bus.PublishJSON("spectranode/sdr/"+dev+"/state", true, ws)
}

// worker keeps one dongle busy for as long as it may have it, with the
// user's scanning (interactive dongles), its idle decoder task, or the
// duty rotation.
func (e *engine) worker(ctx context.Context, dev string) {
	defer e.setDuty(dev, "idle", "worker stopped")
	for ctx.Err() == nil {
		d, ok := e.s.pool.Find(dev)
		if !ok {
			return
		}
		a := e.s.tasks.get(d)
		e.mu.Lock()
		scanning, dutyOn := e.running && a.Interactive, e.dutyOn
		e.mu.Unlock()
		if !scanning && (a.Idle == "adsb" || a.Idle == "uat" || a.Idle == "adsb+uat") {
			if why, held := e.heldBy(dev); held {
				e.setDuty(dev, "yielding", why)
			}
			lease, err := e.s.pool.AcquireWait(ctx, "task:"+a.Idle, sdrpool.PrioHop, dev)
			if err != nil {
				return
			}
			e.setDuty(dev, a.Idle, taskReason(a.Idle))
			e.setWorker(dev, func(w *workerState) { w.State, w.Error = "decoding", "" })
			err = e.s.tasks.runIdle(ctx, lease, a)
			lease.Release()
			if err != nil && ctx.Err() == nil {
				e.s.log.Warn("task ended", "device", dev, "task", a.Idle, "err", err)
				e.setWorker(dev, func(w *workerState) { w.State, w.Error = "error", err.Error() })
				e.recoverDongle(d, err)
				select {
				case <-ctx.Done():
				case <-time.After(5 * time.Second):
				}
			}
			continue
		}
		if !scanning && (a.Idle == "sensors" || a.Idle == "voice") {
			if why, held := e.heldBy(dev); held {
				e.setDuty(dev, "yielding", why)
			}
			lease, err := e.s.pool.AcquireWait(ctx, "task:"+a.Idle, sdrpool.PrioHop, dev)
			if err != nil {
				return
			}
			err = e.sharedLoop(ctx, lease) // the ladder runs sensors and voice radios (ladder.go)
			e.tcp.Stop(dev)
			lease.Release()
			if err != nil && ctx.Err() == nil {
				e.s.log.Warn("task ended", "device", dev, "task", a.Idle, "err", err)
				e.setWorker(dev, func(w *workerState) { w.State, w.Error = "error", err.Error() })
				e.recoverDongle(d, err)
				select {
				case <-ctx.Done():
				case <-time.After(5 * time.Second):
				}
			}
			continue
		}
		if !scanning && (a.Idle != "duty" || !dutyOn) {
			why := "idle task off"
			if a.Idle == "duty" {
				why = "duty cycle off"
			}
			e.setDuty(dev, "idle", why)
			select {
			case <-ctx.Done():
				return
			case <-time.After(5 * time.Second):
			}
			continue
		}
		yd, why := e.yieldDuty(dev)
		e.setDuty(dev, yd, why)
		lease, err := e.s.pool.AcquireWait(ctx, "scanner", sdrpool.PrioHop, dev)
		if err != nil {
			return
		}
		err = e.dutyLoop(ctx, lease)
		e.tcp.Stop(dev)
		lease.Release()
		if err != nil && ctx.Err() == nil {
			e.s.log.Warn("duty ended", "device", dev, "err", err)
			e.setWorker(dev, func(w *workerState) { w.State, w.Error = "error", err.Error() })
			e.recoverDongle(d, err)
			select {
			case <-ctx.Done():
			case <-time.After(5 * time.Second):
			}
		}
	}
}

// sensorsLoop runs the sensors radio by the priority ladder (ladder.go):
// sensor rounds, the scheduled NOAA listen when due and the NOAA alert
// watch, until the lease is revoked (a pass, a capture, the spectrum
// view) or the task changes.
func (e *engine) sensorsLoop(ctx context.Context, lease *sdrpool.Lease) error {
	return e.sharedLoop(ctx, lease)
}

// wantsDuty: the dongle should be scanning (user scanner on an interactive
// dongle) or running the duty rotation, rather than its decoder task.
func (e *engine) wantsDuty(dev string) bool {
	d, ok := e.s.pool.Find(dev)
	if !ok {
		return false
	}
	a := e.s.tasks.get(d)
	e.mu.Lock()
	defer e.mu.Unlock()
	return (e.running && a.Interactive) || (a.Idle == "duty" && e.dutyOn)
}

func taskReason(t string) string {
	switch t {
	case "adsb":
		return "decoding 1090 MHz ADS-B"
	case "uat":
		return "decoding 978 MHz UAT"
	default:
		return "alternating 1090 MHz ADS-B and 978 MHz UAT"
	}
}

// heldBy says who holds a dongle, if anyone.
func (e *engine) heldBy(dev string) (string, bool) {
	for _, d := range e.s.pool.Snapshot() {
		if d.ID != dev {
			continue
		}
		if !d.ReservedUntil.IsZero() {
			return d.ReservedFor + " until " + d.ReservedUntil.Local().Format("15:04:05"), true
		}
		if d.Owner != "" {
			return "held by " + d.Owner, true
		}
	}
	return "", false
}

// recoverDongle resets a dongle that has stopped streaming: rtl_tcp
// connects but no samples come (a wedged RTL2832U, as after some passes).
// Explicit hardware/PLL/USB failures trigger recovery immediately; generic
// i/o timeouts take two failures within ten minutes.
func (e *engine) recoverDongle(d sdrpool.Device, err error) {
	msg := err.Error()
	if !stallErr(msg) {
		return
	}
	e.mu.Lock()
	if e.stalls == nil {
		e.stalls = map[string][]time.Time{}
	}
	var recent []time.Time
	for _, t := range e.stalls[d.ID] {
		if time.Since(t) < 10*time.Minute {
			recent = append(recent, t)
		}
	}
	recent = append(recent, time.Now())
	e.stalls[d.ID] = recent
	e.mu.Unlock()
	if len(recent) < 2 && !hardStallErr(msg) {
		return
	}
	// the next step of the recovery ladder: in-VM reset, re-authorize,
	// rebind, then the host (usbrecover.go)
	if e.s.usb.stalled(context.Background(), d, msg) {
		e.mu.Lock()
		e.stalls[d.ID] = nil
		e.mu.Unlock()
	}
}

// stallErr: the dongle opened but isn't streaming, or libusb lost it.
func stallErr(msg string) bool {
	for _, k := range []string{
		"i/o timeout", "no samples", "0 samples processed",
		"LIBUSB_ERROR_IO", "LIBUSB_ERROR_NO_DEVICE", "LIBUSB_ERROR_PIPE", "LIBUSB_ERROR_TIMEOUT", "LIBUSB_ERROR_BUSY",
		"usb_claim_interface error", "Failed to submit transfer", "Failed to open rtlsdr device",
		"PLL not locked", "rtlsdr_demod_write_reg failed", "rtlsdr_demod_read_reg failed", "rtlsdr_write_reg failed",
		"dongle missing or busy", "exited after", "rtl_tcp exited", "rtl_tcp did not start listening", "not an rtl_tcp server",
	} {
		if strings.Contains(msg, k) {
			return true
		}
	}
	return false
}

// hardStallErr: an explicit hardware/tuner/USB error that shouldn't wait
// for a second strike before resetting the dongle. Transient startup races
// ("rtl_tcp did not start listening", "exited after") wait for a second strike
// so we don't fire unnecessary USB resets that stall QEMU xHCI.
func hardStallErr(msg string) bool {
	for _, k := range []string{
		"0 samples processed", "LIBUSB_ERROR_", "usb_claim_interface error",
		"Failed to submit transfer", "Failed to open rtlsdr device",
		"PLL not locked", "rtlsdr_demod_write_reg failed", "rtlsdr_demod_read_reg failed", "rtlsdr_write_reg failed",
	} {
		if strings.Contains(msg, k) {
			return true
		}
	}
	return false
}

// yieldDuty explains who has the dongle while we wait for it.
func (e *engine) yieldDuty(dev string) (string, string) {
	for _, d := range e.s.pool.Snapshot() {
		if d.ID != dev {
			continue
		}
		if !d.ReservedUntil.IsZero() {
			return "pass", d.ReservedFor + " until " + d.ReservedUntil.Local().Format("15:04:05")
		}
		if d.Owner == "spectrum" {
			return "spectrum", "live spectrum / waterfall in use"
		}
		if d.Owner != "" {
			return "yielding", "held by " + d.Owner
		}
	}
	return "yielding", "waiting for the dongle"
}

func (e *engine) dutyLoop(ctx context.Context, lease *sdrpool.Lease) error {
	lctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-lease.Revoked():
			cancel()
		case <-lctx.Done():
		}
	}()
	dev := lease.Dev.ID
	for lctx.Err() == nil && e.active() && e.wantsDuty(dev) {
		duty, reason, user := e.pickDuty(dev)
		e.setDuty(dev, duty, reason)
		var err error
		switch duty {
		case "mapping":
			e.tcp.Stop(dev) // rtl_power opens the dongle directly
			err = e.mapSweep(lctx, lease)
		case "sensors":
			err = e.sensors(lctx, lease)
		default:
			err = e.withTCP(lctx, lease, func(conn *rtltcp.Conn) error {
				switch duty {
				case "updating":
					return e.verify(lctx, lease, conn)
				case "transcribing":
					return e.clips(lctx, lease, conn)
				case "weather":
					return e.weather(lctx, lease, conn)
				case "alert watch":
					actx, acancel := context.WithTimeout(lctx, 5*time.Minute)
					defer acancel()
					return e.alertWatch(actx, lease, conn, 0)
				default:
					until := time.Now().Add(e.s.cfg.DutySlot)
					if user {
						until = time.Time{}
					}
					return e.hop(lctx, lease, conn, until, user)
				}
			})
		}
		if err != nil && !errors.Is(err, context.Canceled) {
			return err
		}
	}
	select {
	case <-lease.Revoked():
		e.setWorker(dev, func(w *workerState) { w.State, w.Channel = "yielding", nil })
	default:
	}
	return nil
}

// pickDuty chooses the next background job for a dongle.
func (e *engine) pickDuty(dev string) (duty, reason string, user bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.running {
		if e.holdHz > 0 {
			return "listening", fmt.Sprintf("holding %.4f MHz", float64(e.holdHz)/1e6), true
		}
		return "listening", "scanner started by the user", true
	}
	// the ladder (ladder.go): a guaranteed alert watch on this radio comes
	// first; sensors and the NOAA listen only where the ladder allows them
	sensorsOK, wxOK := true, true
	if d, ok := e.findDev(dev); ok && e.s.ladder != nil {
		L, a := e.s.ladder, e.s.tasks.get(d)
		if m, why := L.effMode(L.job("alert_watch")); m == "guaranteed" && L.alertRadio() == dev {
			if c, ok := e.bestNWRLocked(); ok {
				return "alert watch", "watching " + c.Name + " for alerts: guaranteed because " + why, false
			}
		}
		ok1, _ := L.allowed("sensors", d, a)
		ok2, _ := L.allowed("weather", d, a)
		m1, _ := L.effMode(L.job("sensors"))
		m2, _ := L.effMode(L.job("weather"))
		sensorsOK, wxOK = ok1 && m1 != "off", ok2 && m2 != "off"
	}
	if sensorsOK && e.s.cfg.SensorsEvery > 0 && time.Since(e.lastSensors) >= e.s.cfg.SensorsEvery {
		e.lastSensors = time.Now()
		return "sensors", sensorsReason, false
	}
	if wxOK {
		// when the cycle says a section is due (wxareas.go), or every WxEvery without a plan
		esc := e.s.ladder != nil && e.s.ladder.escalation().Escalated
		if due, why := e.wxDueLocked(esc); due {
			e.lastWx = time.Now()
			return "weather", why, false
		}
	}
	var seq []string
	for _, d := range []string{"mapping", "updating", "transcribing", "listening"} {
		for i := 0; i < e.weights[d]; i++ {
			seq = append(seq, d)
		}
	}
	if len(seq) == 0 {
		return "listening", "no duty weights set", false
	}
	for tries := 0; tries < len(seq); tries++ {
		d := seq[e.rot[dev]%len(seq)]
		e.rot[dev]++
		switch d {
		case "mapping":
			if time.Since(e.lastMap) < e.s.cfg.MapEvery {
				continue
			}
			e.lastMap = time.Now()
			return d, "wide sweep for the occupancy map", false
		case "updating":
			if len(e.verifyWin) == 0 {
				continue
			}
			return d, fmt.Sprintf("checking %d database entries near here", len(e.verifyCh)), false
		case "transcribing":
			if len(e.clipCandidatesLocked()) == 0 {
				continue
			}
			return d, "clips of active voice channels", false
		default:
			return d, "quick-hop over nearby channels", false
		}
	}
	return "listening", "quick-hop over nearby channels", false
}

// withTCP runs f with a persistent rtl_tcp connection on the leased dongle.
// Keeping rtl_tcp alive across jobs avoids USB close/reopen churn on QEMU.
func (e *engine) withTCP(ctx context.Context, lease *sdrpool.Lease, f func(*rtltcp.Conn) error) error {
	dev := lease.Dev.ID
	port := e.s.cfg.PortBase + lease.Dev.Index
	srv, err := e.tcp.Ensure(ctx, lease, port, e.s.cfg.Rate)
	if err != nil {
		return err
	}
	conn, err := rtltcp.Dial(ctx, srv.Addr)
	if err != nil {
		e.tcp.Invalidate(dev)
		return err
	}
	err = setup(conn, e.s.cfg.Rate, e.s.gainFor(lease.Dev), e.s.ppmFor(lease.Dev))
	if err != nil {
		conn.Close()
		e.tcp.Invalidate(dev)
		return err
	}
	e.setWorker(dev, func(w *workerState) { w.State = "running"; w.Error = "" })
	err = f(conn)
	conn.Close()
	if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		e.tcp.Invalidate(dev)
	} else {
		e.tcp.MarkIdle(dev)
	}
	return err
}

// ---------------------------------------------------------------- updating

// verifyList is every receivable database entry near us worth checking.
func (e *engine) verifyList(lat, lon, radius float64) []channel {
	hw := freqdb.R820T
	hits := e.s.db.Search(freqdb.Query{Lat: lat, Lon: lon, RadiusKm: radius, Receivable: &hw})
	var out []channel
	seen := map[int64]bool{}
	for _, h := range hits {
		if h.Category == freqdb.CatSatellite || h.Category == freqdb.CatADSB || h.Category == "unknown" {
			continue // satellites are pass-only; ADS-B is bursts; unknowns come from mapping
		}
		if seen[h.FreqHz] && !h.HasLoc {
			continue
		}
		seen[h.FreqHz] = true
		bw := h.BandwidthHz
		if bw <= 0 || bw > 250_000 {
			bw = 12_500
		}
		out = append(out, channel{FreqHz: h.FreqHz, BW: bw, Mode: h.Mode, Category: h.Category, Name: h.Name, SignalID: h.ID, DistKm: h.DistKm})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].FreqHz < out[j].FreqHz })
	return out
}

func (e *engine) verify(ctx context.Context, lease *sdrpool.Lease, conn *rtltcp.Conn) error {
	e.mu.Lock()
	wins, chans := e.verifyWin, e.verifyCh
	e.mu.Unlock()
	rate := float64(e.s.cfg.Rate)
	for _, w := range wins {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		spec, err := e.measure(conn, w.Center)
		if err != nil {
			return err
		}
		e.s.spec.tap(lease.Dev.ID, "updating", w.Center, rate, spec)
		e.observeWindow(spec.Linear(), noiseFloor(spec.Linear()), w, chans, rate)
	}
	e.heard.flush()
	return nil
}

// observeWindow records, for every channel in a measured window, whether
// it was heard and how strongly, at the station's current position.
func (e *engine) observeWindow(lin []float64, floor float64, w window, chans []channel, rate float64) {
	lat, lon := e.s.position()
	for _, k := range w.Chans {
		if k >= len(chans) {
			continue
		}
		c := chans[k]
		if c.SignalID == "" {
			continue
		}
		snr := channelSNR(lin, floor, w.Center, rate, c)
		e.heard.observe(c.SignalID, c.FreqHz, snr, snr >= e.s.cfg.HeardDB, lat, lon, "hop")
	}
}

// ---------------------------------------------------------------- transcribing

// clipCandidatesLocked: voice channels heard in the last half hour.
func (e *engine) clipCandidatesLocked() []channel {
	var out []channel
	cutoff := time.Now().Add(-30 * time.Minute)
	for _, c := range e.verifyCh {
		if !voiceCats[c.Category] {
			continue
		}
		// Two empty transcripts in a row: it's noise, not voice (the
		// R820T's low end, a spur). Leave it an hour.
		if b := e.emptyClips[c.FreqHz]; b.streak >= 2 && time.Since(b.last) < time.Hour {
			continue
		}
		if hi, ok := e.heard.get(c.SignalID); ok && hi.LastHeard.After(cutoff) && hi.LastSNR >= e.s.cfg.HeardDB {
			out = append(out, c)
		}
	}
	return out
}

func (e *engine) clips(ctx context.Context, lease *sdrpool.Lease, conn *rtltcp.Conn) error {
	e.mu.Lock()
	cands := e.clipCandidatesLocked()
	start := e.clipNext
	e.clipNext += 2
	e.mu.Unlock()
	if len(cands) == 0 {
		return nil
	}
	for i := 0; i < 2 && i < len(cands); i++ {
		c := cands[(start+i)%len(cands)]
		e.mu.Lock()
		busy := e.capturing[c.FreqHz] != ""
		if !busy {
			e.capturing[c.FreqHz] = lease.Dev.ID
		}
		e.mu.Unlock()
		if busy {
			continue
		}
		err := e.listen(ctx, lease, conn, c, 0, listenOpts{source: "duty:transcribing", maxDur: e.s.cfg.ClipSeconds, noCooldown: true})
		e.mu.Lock()
		delete(e.capturing, c.FreqHz)
		e.mu.Unlock()
		if err != nil {
			return err
		}
		if err := setup(conn, e.s.cfg.Rate, e.s.gainFor(lease.Dev), e.s.ppmFor(lease.Dev)); err != nil {
			return err
		}
	}
	return nil
}

// bestNWRLocked is the NOAA Weather Radio channel heard best lately.
func (e *engine) bestNWRLocked() (channel, bool) {
	var best channel
	bestSNR := -1.0
	for _, c := range e.verifyCh {
		if c.Category != freqdb.CatNWR {
			continue
		}
		if hi, ok := e.heard.get(c.SignalID); ok && hi.LastSNR >= e.s.cfg.HeardDB && hi.LastSNR > bestSNR &&
			time.Since(hi.LastHeard) < 6*time.Hour {
			best, bestSNR = c, hi.LastSNR
		}
	}
	if bestSNR >= 0 {
		return best, true
	}
	// Nothing checked in the last 6 hours: only the hop rotation refreshes
	// these levels, and a radio on the sensors task never hops. Fall back
	// to the station heard most often this past week.
	most := 0
	for _, c := range e.verifyCh {
		if c.Category != freqdb.CatNWR {
			continue
		}
		if hi, ok := e.heard.get(c.SignalID); ok && hi.BestSNR >= e.s.cfg.HeardDB && hi.Heard > most &&
			time.Since(hi.LastHeard) < 7*24*time.Hour {
			best, most = c, hi.Heard
		}
	}
	if most > 0 {
		return best, true
	}
	// If no radio is assigned to the hop/updating rotation at all, LastHeard
	// in heard.json may be older than 7 days even though the station was
	// reliably heard before. Fall back to the historically most-heard NWR
	// station regardless of age.
	for _, c := range e.verifyCh {
		if c.Category != freqdb.CatNWR {
			continue
		}
		if hi, ok := e.heard.get(c.SignalID); ok && hi.BestSNR >= e.s.cfg.HeardDB && hi.Heard > most {
			best, most = c, hi.Heard
		}
	}
	return best, most > 0
}

// weather listens to one whole loop of the NWR broadcast.
func (e *engine) weather(ctx context.Context, lease *sdrpool.Lease, conn *rtltcp.Conn) error {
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
	// Listen in 2-minute segments while they still bring something new.
	// The broadcast is a loop: once a segment's transcript is mostly
	// sentences the codex already has, the loop has been heard and the
	// dongle moves on, however strong the station is. Without transcripts
	// (whisper down) it falls back to one WxListen-long listen.
	const seg = 2 * time.Minute
	start := time.Now()
	var ids []string
	// what this listen is for (wxareas.go): it can stop as soon as those
	// sections have been heard, the rest of the loop being known unchanged
	var due []string
	if p, ok := e.s.wx.plan(c.FreqHz, start); ok {
		due = p.DueIDs
	}
	for n := 0; ; n++ {
		err := e.listen(ctx, lease, conn, c, 0, listenOpts{source: "duty:weather", maxDur: seg, noCooldown: true, transcribe: true,
			onHit: func(id string) { ids = append(ids, id) }})
		if err != nil || ctx.Err() != nil {
			return err
		}
		if err := setup(conn, e.s.cfg.Rate, e.s.gainFor(lease.Dev), e.s.ppmFor(lease.Dev)); err != nil {
			return err
		}
		elapsed := time.Since(start)
		if elapsed >= e.s.cfg.WxListenMax && !(e.s.alerts.recording(lease.Dev.ID) && elapsed < e.s.cfg.WxListenMax+5*time.Minute) {
			e.s.log.Info("weather listen: time cap", "minutes", elapsed.Minutes())
			return nil
		}
		// Novelty of the newest transcript that is ready (whisper lags a segment).
		known, share := false, 1.0
		for i := len(ids) - 1; i >= 0; i-- {
			if sh, tot, ok := e.s.wx.Novelty(ids[i]); ok && tot >= 3 {
				known, share = true, sh
				break
			}
		}
		switch {
		case !known && elapsed >= e.s.cfg.WxListen:
			e.s.log.Info("weather listen: no transcripts yet; fixed length done")
			return nil
		case e.s.alerts.recording(lease.Dev.ID):
			// an alert is on the air: stay for its message
			e.setDuty(lease.Dev.ID, "weather", fmt.Sprintf("listening to %s: recording an alert", c.Name))
			continue
		case known && len(due) > 0 && e.wxHeardDue(c.FreqHz, start, due, n):
			return nil
		case known && n >= 1 && share < 0.25:
			e.s.log.Info("weather listen: loop heard", "segments", n+1, "new_share", math.Round(share*100))
			return nil
		case known && n == 0 && len(due) == 0 && share < 0.1:
			e.s.log.Info("weather listen: nothing due and the first segment was all known", "new_share", math.Round(share*100))
			return nil
		}
		e.setDuty(lease.Dev.ID, "weather", fmt.Sprintf("listening to %s: still new (%.0f%% new)", c.Name, share*100))
	}
}

// wxHeardDue: the sections this listen was for have been heard.
func (e *engine) wxHeardDue(f int64, start time.Time, due []string, n int) bool {
	done, why := e.s.wx.listenDone(f, start, due)
	if done {
		e.s.log.Info("weather listen: done early", "segments", n+1, "why", why)
	}
	return done
}

// noteTranscript tracks empty transcripts per frequency for the back-off.
func (e *engine) noteTranscript(f int64, text string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	b := e.emptyClips[f]
	if strings.TrimSpace(text) == "" {
		b.streak++
	} else {
		b.streak = 0
	}
	b.last = time.Now()
	e.emptyClips[f] = b
}

// ---------------------------------------------------------------- mapping

// mapSweep runs one rtl_power pass over the whole tuning range.
func (e *engine) mapSweep(ctx context.Context, lease *sdrpool.Lease) error {
	dev := lease.Dev.ID
	lat, lon := e.s.position()
	// rtl_power's last hop must stay inside the tuner: ending at the
	// R820T's 1766 MHz limit crashes it, so the map stops at 1700 MHz.
	start, stop, bin := int64(24_000_000), int64(1_700_000_000), e.s.cfg.MapBinHz
	// "-1 -i 1" over this span crashes rtl_power (floating point exception);
	// a 10 s interval for 75 s gives one or two full sweeps, kept as the max.
	args := []string{"-d", lease.Dev.Arg(), "-f", fmt.Sprintf("%d:%d:%d", start, stop, bin), "-i", "10", "-e", "75", "-c", "0.2"}
	if g := e.s.gainFor(lease.Dev); g >= 0 {
		args = append(args, "-g", strconv.FormatFloat(float64(g)/10, 'f', 1, 64))
	}
	if p := e.s.ppmFor(lease.Dev); p != 0 {
		args = append(args, "-p", strconv.Itoa(e.s.ppmFor(lease.Dev)))
	}
	args = append(args, "-")
	e.setWorker(dev, func(w *workerState) { w.State = "sweeping"; w.Error = "" })
	cmd := exec.CommandContext(ctx, "rtl_power", args...)
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start rtl_power: %w", err)
	}
	n := int((stop - start) / bin)
	row := make([]float64, n)
	for i := range row {
		row[i] = math.NaN()
	}
	sc := bufio.NewScanner(out)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		f := strings.Split(sc.Text(), ",")
		if len(f) < 7 {
			continue
		}
		low, e1 := strconv.ParseFloat(strings.TrimSpace(f[2]), 64)
		step, e2 := strconv.ParseFloat(strings.TrimSpace(f[4]), 64)
		if e1 != nil || e2 != nil || step <= 0 {
			continue
		}
		for i, v := range f[6:] {
			db, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
			if err != nil || math.IsNaN(db) {
				continue
			}
			k := int((low + (float64(i)+0.5)*step - float64(start)) / float64(bin))
			if k >= 0 && k < n && (math.IsNaN(row[k]) || db > row[k]) {
				row[k] = db
			}
		}
	}
	werr := cmd.Wait()
	if ctx.Err() != nil {
		return ctx.Err() // preempted: drop the partial row
	}
	filled := 0
	for _, v := range row {
		if !math.IsNaN(v) {
			filled++
		}
	}
	if filled < n/2 {
		return fmt.Errorf("rtl_power sweep incomplete (%d/%d bins): %v", filled, n, werr)
	}
	t := time.Now()
	r := e.maps.addRow(t, lat, lon, start, stop, bin, row)
	e.s.spec.publishSweepRow(dev, start, stop, bin, row)
	e.learnFromSweep(r, row, lat, lon)
	e.s.log.Info("mapping sweep", "device", dev, "bins", filled)
	return nil
}

// learnFromSweep marks database entries heard in the sweep and records
// carriers the database doesn't know.
func (e *engine) learnFromSweep(r mapRow, row []float64, lat, lon float64) {
	floor := localFloor(row, 20)
	hw := freqdb.R820T
	near := e.s.db.Search(freqdb.Query{Lat: lat, Lon: lon, RadiusKm: e.radiusKmLocked(), Receivable: &hw, LocalOnly: true})
	for _, h := range near {
		k := int((h.FreqHz - r.StartHz) / r.BinHz)
		if k < 0 || k >= len(row) || math.IsNaN(row[k]) {
			continue
		}
		snr := row[k] - floor[k]
		e.heard.observe(h.ID, h.FreqHz, snr, snr >= e.s.cfg.HeardDB, lat, lon, "sweep")
	}
	e.heard.flush()
	// Unknown carriers: local peaks well over the floor with no entry nearby.
	var found []freqdb.Signal
	for k := 1; k+1 < len(row); k++ {
		v := row[k]
		if math.IsNaN(v) || v-floor[k] < 15 || v < row[k-1] || v < row[k+1] {
			continue
		}
		f := r.StartHz + int64(k)*r.BinHz + r.BinHz/2
		if _, ok := e.s.db.Nearest(f, r.BinHz*3/2, lat, lon); ok {
			continue
		}
		found = append(found, freqdb.Signal{FreqHz: f, BandwidthHz: int(r.BinHz)})
		e.heard.discover(f, v-floor[k], lat, lon, spurSuspect(f))
	}
	if len(found) > 0 {
		e.s.db.Replace("observed", e.heard.discoveredSignals(), freqdb.SourceInfo{Fetched: time.Now().UTC(),
			Terms: "carriers observed by this station that no database lists"})
		if err := e.s.db.Save(e.s.dbPath); err != nil {
			e.s.log.Warn("save frequency database", "err", err)
		}
	}
}

func (e *engine) radiusKmLocked() float64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.radiusKm
}

// spurSuspect flags frequencies near harmonics of the RTL-SDR's 28.8 MHz crystal.
func spurSuspect(f int64) bool {
	const xtal = 28_800_000
	r := f % xtal
	return r < 150_000 || xtal-r < 150_000
}

// localFloor is a running median over ±w bins.
func localFloor(row []float64, w int) []float64 {
	out := make([]float64, len(row))
	buf := make([]float64, 0, 2*w+1)
	for i := range row {
		buf = buf[:0]
		for j := max(0, i-w); j <= min(len(row)-1, i+w); j++ {
			if !math.IsNaN(row[j]) {
				buf = append(buf, row[j])
			}
		}
		if len(buf) == 0 {
			out[i] = math.NaN()
			continue
		}
		sort.Float64s(buf)
		out[i] = buf[len(buf)/2]
	}
	return out
}

// ---------------------------------------------------------------- heard store

type heardInfo struct {
	SignalID    string    `json:"signal_id"`
	FreqHz      int64     `json:"freq_hz"`
	LastChecked time.Time `json:"last_checked"`
	LastHeard   time.Time `json:"last_heard,omitempty"`
	LastSNR     float64   `json:"last_snr_db"`
	BestSNR     float64   `json:"best_snr_db"`
	Checks      int       `json:"checks"`
	Heard       int       `json:"heard"`
	Lat         float64   `json:"lat,omitempty"`
	Lon         float64   `json:"lon,omitempty"`
}

// Observation is one coverage point: a signal's level at a position.
type Observation struct {
	T        time.Time `json:"t"`
	SignalID string    `json:"signal_id"`
	FreqHz   int64     `json:"freq_hz"`
	SNR      float64   `json:"snr_db"`
	Heard    bool      `json:"heard"`
	Lat      float64   `json:"lat"`
	Lon      float64   `json:"lon"`
	Via      string    `json:"via"` // hop or sweep
}

type discovery struct {
	FreqHz    int64     `json:"freq_hz"`
	FirstSeen time.Time `json:"first_seen"`
	LastSeen  time.Time `json:"last_seen"`
	Count     int       `json:"count"`
	MaxSNR    float64   `json:"max_snr_db"`
	Spur      bool      `json:"spur_suspect"`
	Lat       float64   `json:"lat"`
	Lon       float64   `json:"lon"`
}

type heardStore struct {
	mu     sync.Mutex
	dir    string
	m      map[string]*heardInfo
	disc   map[int64]*discovery
	lastOb map[string]Observation
	dirty  bool
}

func newHeardStore(dataDir string) *heardStore {
	hs := &heardStore{dir: filepath.Join(dataDir, "scanner"), m: map[string]*heardInfo{}, disc: map[int64]*discovery{}, lastOb: map[string]Observation{}}
	if b, err := os.ReadFile(filepath.Join(hs.dir, "heard.json")); err == nil {
		var st struct {
			Heard      map[string]*heardInfo `json:"heard"`
			Discovered map[int64]*discovery  `json:"discovered"`
		}
		if json.Unmarshal(b, &st) == nil {
			if st.Heard != nil {
				hs.m = st.Heard
			}
			if st.Discovered != nil {
				hs.disc = st.Discovered
			}
		}
	}
	return hs
}

func (hs *heardStore) get(id string) (heardInfo, bool) {
	hs.mu.Lock()
	defer hs.mu.Unlock()
	if h, ok := hs.m[id]; ok {
		return *h, true
	}
	return heardInfo{}, false
}

func (hs *heardStore) observe(id string, f int64, snr float64, heard bool, lat, lon float64, via string) {
	snr = math.Round(snr*10) / 10
	now := time.Now().UTC()
	hs.mu.Lock()
	h := hs.m[id]
	if h == nil {
		h = &heardInfo{SignalID: id, FreqHz: f, BestSNR: -99}
		hs.m[id] = h
	}
	h.LastChecked, h.LastSNR = now, snr
	h.Checks++
	if heard {
		h.LastHeard, h.Lat, h.Lon = now, lat, lon
		h.Heard++
	}
	if snr > h.BestSNR {
		h.BestSNR = snr
	}
	// Coverage points: one per signal per 10 minutes, or after a move of a
	// kilometre, so a parked RV doesn't fill the disk.
	ob := Observation{T: now, SignalID: id, FreqHz: f, SNR: snr, Heard: heard, Lat: lat, Lon: lon, Via: via}
	prev, had := hs.lastOb[id]
	write := !had || now.Sub(prev.T) > 10*time.Minute || freqdb.DistKm(prev.Lat, prev.Lon, lat, lon) > 1
	if write {
		hs.lastOb[id] = ob
	}
	hs.dirty = true
	hs.mu.Unlock()
	if write {
		appendJSONL(filepath.Join(hs.dir, "coverage.jsonl"), ob)
	}
}

func (hs *heardStore) discover(f int64, snr, lat, lon float64, spur bool) {
	key := f / 100_000
	now := time.Now().UTC()
	hs.mu.Lock()
	d := hs.disc[key]
	if d == nil {
		d = &discovery{FreqHz: f, FirstSeen: now, Spur: spur}
		hs.disc[key] = d
	}
	d.LastSeen, d.Lat, d.Lon = now, lat, lon
	d.Count++
	if snr > d.MaxSNR {
		d.MaxSNR = math.Round(snr*10) / 10
	}
	hs.dirty = true
	hs.mu.Unlock()
}

// discoveredSignals turns discoveries into "unknown, observed" DB entries.
func (hs *heardStore) discoveredSignals() []freqdb.Signal {
	hs.mu.Lock()
	defer hs.mu.Unlock()
	var out []freqdb.Signal
	for _, d := range hs.disc {
		note := fmt.Sprintf("seen %d times, max %.1f dB over floor, last %s", d.Count, d.MaxSNR, d.LastSeen.Format(time.RFC3339))
		if d.Spur {
			note += "; near a 28.8 MHz harmonic, possibly the dongle's own spur"
		}
		id := fmt.Sprintf("%d", d.FreqHz)
		out = append(out, freqdb.Signal{ID: "observed:" + id, FreqHz: d.FreqHz, BandwidthHz: 100_000, Mode: "UNKNOWN",
			Category: "unknown", Name: "Unidentified carrier", Status: "unverified", Notes: note,
			Lat: d.Lat, Lon: d.Lon, HasLoc: true, Source: "observed", SourceID: id, Updated: d.LastSeen})
	}
	return out
}

func (hs *heardStore) flush() {
	hs.mu.Lock()
	if !hs.dirty {
		hs.mu.Unlock()
		return
	}
	b, err := json.Marshal(map[string]any{"heard": hs.m, "discovered": hs.disc})
	hs.dirty = false
	hs.mu.Unlock()
	if err != nil {
		return
	}
	os.MkdirAll(hs.dir, 0o755)
	tmp := filepath.Join(hs.dir, "heard.json.tmp")
	if os.WriteFile(tmp, b, 0o644) == nil {
		os.Rename(tmp, filepath.Join(hs.dir, "heard.json"))
	}
}

func (hs *heardStore) list() []heardInfo {
	hs.mu.Lock()
	defer hs.mu.Unlock()
	out := make([]heardInfo, 0, len(hs.m))
	for _, h := range hs.m {
		out = append(out, *h)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].LastHeard.After(out[j].LastHeard) })
	return out
}

func (hs *heardStore) discoveries() []discovery {
	hs.mu.Lock()
	defer hs.mu.Unlock()
	out := make([]discovery, 0, len(hs.disc))
	for _, d := range hs.disc {
		out = append(out, *d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].FreqHz < out[j].FreqHz })
	return out
}

func appendJSONL(path string, v any) {
	os.MkdirAll(filepath.Dir(path), 0o755)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	b, _ := json.Marshal(v)
	f.Write(append(b, '\n'))
	f.Close()
}

// ---------------------------------------------------------------- mapping store

// mapRow is one full sweep. Data is uint8 levels: dB = DBMin + v*DBStep
// (0 = no data).
type mapRow struct {
	T       time.Time `json:"t"`
	Lat     float64   `json:"lat"`
	Lon     float64   `json:"lon"`
	StartHz int64     `json:"start_hz"`
	StopHz  int64     `json:"stop_hz"`
	BinHz   int64     `json:"bin_hz"`
	Bins    int       `json:"bins"`
	DBMin   float64   `json:"db_min"`
	DBStep  float64   `json:"db_step"`
	Data    string    `json:"data"` // base64 of Bins bytes
}

const (
	mapDBMin  = -60.0 // rtl_power's uncalibrated dB at gain 40 sits roughly -40…+20
	mapDBStep = 0.5
)

type occupancy struct {
	StartHz  int64       `json:"start_hz"`
	BucketHz int64       `json:"bucket_hz"`
	Buckets  int         `json:"buckets"`
	TZ       string      `json:"tz"`
	Total    [24][]int32 `json:"total"` // sweeps per local hour
	Busy     [24][]int32 `json:"busy"`  // sweeps where the bucket had a carrier 10 dB over the local floor
}

type mapStore struct {
	mu  sync.Mutex
	dir string
	occ *occupancy
}

func newMapStore(dataDir string) *mapStore {
	ms := &mapStore{dir: filepath.Join(dataDir, "mapping")}
	if b, err := os.ReadFile(filepath.Join(ms.dir, "occupancy.json")); err == nil {
		var o occupancy
		if json.Unmarshal(b, &o) == nil {
			ms.occ = &o
		}
	}
	return ms
}

func quantRow(row []float64) []byte {
	out := make([]byte, len(row))
	for i, v := range row {
		if math.IsNaN(v) {
			continue
		}
		q := math.Round((v-mapDBMin)/mapDBStep) + 1
		out[i] = byte(math.Max(1, math.Min(255, q)))
	}
	return out
}

func (ms *mapStore) addRow(t time.Time, lat, lon float64, start, stop, bin int64, row []float64) mapRow {
	r := mapRow{T: t.UTC(), Lat: lat, Lon: lon, StartHz: start, StopHz: stop, BinHz: bin, Bins: len(row),
		DBMin: mapDBMin - mapDBStep, DBStep: mapDBStep, Data: base64.StdEncoding.EncodeToString(quantRow(row))}
	appendJSONL(filepath.Join(ms.dir, "rows-"+t.UTC().Format("20060102")+".jsonl"), r)

	const bucket = 1_000_000
	nb := int((stop - start + bucket - 1) / bucket)
	floor := localFloor(row, 20)
	hour := t.Local().Hour()
	ms.mu.Lock()
	if ms.occ == nil || ms.occ.StartHz != start || ms.occ.Buckets != nb {
		ms.occ = &occupancy{StartHz: start, BucketHz: bucket, Buckets: nb, TZ: time.Local.String()}
		for h := 0; h < 24; h++ {
			ms.occ.Total[h], ms.occ.Busy[h] = make([]int32, nb), make([]int32, nb)
		}
	}
	busy := make([]bool, nb)
	for k, v := range row {
		if !math.IsNaN(v) && v-floor[k] >= 10 {
			busy[int(int64(k)*bin/bucket)] = true
		}
	}
	for b := 0; b < nb; b++ {
		ms.occ.Total[hour][b]++
		if busy[b] {
			ms.occ.Busy[hour][b]++
		}
	}
	b, _ := json.Marshal(ms.occ)
	ms.mu.Unlock()
	os.MkdirAll(ms.dir, 0o755)
	tmp := filepath.Join(ms.dir, "occupancy.json.tmp")
	if os.WriteFile(tmp, b, 0o644) == nil {
		os.Rename(tmp, filepath.Join(ms.dir, "occupancy.json"))
	}
	return r
}

// rows returns stored sweeps between from and to, each reduced to at most
// bins columns (by maximum) over [startHz, stopHz].
func (ms *mapStore) rows(from, to time.Time, startHz, stopHz int64, bins, limit int) ([]mapRow, error) {
	var out []mapRow
	for d := from.UTC().Truncate(24 * time.Hour); !d.After(to.UTC()); d = d.Add(24 * time.Hour) {
		f, err := os.Open(filepath.Join(ms.dir, "rows-"+d.Format("20060102")+".jsonl"))
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 1<<20), 4<<20)
		for sc.Scan() {
			var r mapRow
			if json.Unmarshal(sc.Bytes(), &r) != nil || r.T.Before(from) || r.T.After(to) {
				continue
			}
			out = append(out, reduceRow(r, startHz, stopHz, bins))
		}
		f.Close()
	}
	if limit > 0 && len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out, nil
}

func reduceRow(r mapRow, startHz, stopHz int64, bins int) mapRow {
	raw, err := base64.StdEncoding.DecodeString(r.Data)
	if err != nil {
		return r
	}
	if startHz < r.StartHz || startHz == 0 {
		startHz = r.StartHz
	}
	if stopHz > r.StopHz || stopHz == 0 {
		stopHz = r.StopHz
	}
	a, b := int((startHz-r.StartHz)/r.BinHz), int((stopHz-r.StartHz)/r.BinHz)
	if b > len(raw) {
		b = len(raw)
	}
	if a >= b {
		r.Data, r.Bins = "", 0
		return r
	}
	seg := raw[a:b]
	if bins <= 0 || bins >= len(seg) {
		bins = len(seg)
	}
	out := make([]byte, bins)
	for j := range out {
		lo, hi := j*len(seg)/bins, (j+1)*len(seg)/bins
		if hi <= lo {
			hi = lo + 1
		}
		for _, v := range seg[lo:hi] {
			if v > out[j] {
				out[j] = v
			}
		}
	}
	r.StartHz, r.StopHz = r.StartHz+int64(a)*r.BinHz, r.StartHz+int64(b)*r.BinHz
	r.BinHz = (r.StopHz - r.StartHz) / int64(bins)
	r.Bins, r.Data = bins, base64.StdEncoding.EncodeToString(out)
	return r
}

func (ms *mapStore) occupancy() *occupancy {
	ms.mu.Lock()
	defer ms.mu.Unlock()
	if ms.occ == nil {
		return nil
	}
	c := *ms.occ
	return &c
}

// coverage reads coverage points for one signal (or a frequency).
func (hs *heardStore) coverage(id string, freq int64, limit int) []Observation {
	f, err := os.Open(filepath.Join(hs.dir, "coverage.jsonl"))
	if err != nil {
		return []Observation{}
	}
	defer f.Close()
	out := []Observation{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var o Observation
		if json.Unmarshal(sc.Bytes(), &o) != nil {
			continue
		}
		if (id != "" && o.SignalID == id) || (freq > 0 && abs(o.FreqHz-freq) < 5_000) {
			out = append(out, o)
		}
	}
	if limit > 0 && len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out
}
