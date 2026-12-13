package main

// Per-dongle tasks. Each dongle has an assignment: whether the satellite
// pass recorder may take it, whether the scanner and live spectrum may
// (interactive), and what it does the rest of the time (idle):
//
//	duty      the background rotation (mapping, updating, transcribing,
//	          listening, weather)
//	adsb      1090 MHz Mode S / ADS-B through readsb
//	uat       978 MHz UAT through dump978-fa
//	adsb+uat  both on one dongle, alternating (internal/hop)
//	sensors   rtl_433 and rtlamr back to back, nothing else (sensors.go)
//	voice     FRS/GMRS and reachable repeaters, recorded and transcribed (voice.go)
//	off       left alone
//
// Anything with a higher priority (a pass, a capture lock, the spectrum
// view) preempts the idle task, which comes back by itself afterwards.
// The decoders serve Beast (readsb) on 30105+index and raw UAT
// (dump978-fa) on 30978+index, through standing relays (relay.go);
// ultrafeeder connects to those and does the feeding.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sworrl/spectranode/internal/dsp"
	"github.com/sworrl/spectranode/internal/hop"
	"github.com/sworrl/spectranode/internal/rtltcp"
	"github.com/sworrl/spectranode/internal/sdrpool"
)

// Assignment is what one dongle is for.
type Assignment struct {
	Device      string   `json:"device"`
	Label       string   `json:"label,omitempty"`
	Passes      bool     `json:"passes"`
	Interactive bool     `json:"interactive"`
	Idle        string   `json:"idle"`
	PPM         *int     `json:"ppm,omitempty"`        // nil: SCANNER_PPM
	GainDB      *float64 `json:"gain_db,omitempty"`    // nil: auto
	HopHz       float64  `json:"hop_hz,omitempty"`     // adsb+uat: full 1090→978→1090 cycles per second
	Split1090   float64  `json:"split_1090,omitempty"` // share of each cycle on 1090 (0.6)
	Locked      bool     `json:"locked,omitempty"`     // only its own task (and passes, if Passes): no tests, live spectrum or scanner
	Deny        []string `json:"deny,omitempty"`       // signal categories it must never tune (radiorules.go)
	Voice       []string `json:"voice,omitempty"`      // voice task: what it watches (frs gmrs repeaters ...)
}

var idleTasks = map[string]bool{"duty": true, "adsb": true, "uat": true, "adsb+uat": true, "sensors": true, "voice": true, "off": true}

const (
	beastPortBase = 30105
	uatPortBase   = 30978
	uatRate       = 2_083_334 // dump978-fa's sample rate
	hopRate       = 2_400_000
)

// ADSBStats captures detailed readsb RF & decoder health metrics.
type ADSBStats struct {
	GainDB         float64   `json:"gain_db"`
	SignalDBFS     float64   `json:"signal_dbfs"`
	NoiseDBFS      float64   `json:"noise_dbfs"`
	PeakDBFS       float64   `json:"peak_dbfs"`
	StrongSignals  int       `json:"strong_signals"`
	StrongPct      float64   `json:"strong_pct"`
	Accepted       int       `json:"accepted"`
	BadCRC         int       `json:"bad_crc"`
	BadCRCPct      float64   `json:"bad_crc_pct"`
	MessagesValid  int       `json:"messages_valid"`
	TracksAll      int       `json:"tracks_all"`
	TracksSingle   int       `json:"tracks_single"`
	MaxRangeKm     float64   `json:"max_range_km"`
	SamplesDropped uint64    `json:"samples_dropped"`
	SamplesLost    uint64    `json:"samples_lost"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// TaskStats describes a running idle decoder task.
type TaskStats struct {
	Kind      string             `json:"kind"`
	Since     time.Time          `json:"since"`
	ADSBMsgsS float64            `json:"adsb_msgs_s"`
	UATMsgsS  float64            `json:"uat_msgs_s"`
	UATUplink float64            `json:"uat_uplink_s,omitempty"` // FIS-B ground station messages
	Aircraft  int                `json:"aircraft"`
	ADSB      *ADSBStats         `json:"adsb,omitempty"`
	HopHz     float64            `json:"hop_hz,omitempty"`
	UsablePct float64            `json:"usable_pct,omitempty"`
	SwitchMs  float64            `json:"switch_ms,omitempty"`
	BandPct   map[string]float64 `json:"band_pct,omitempty"`
	BeastPort int                `json:"beast_port,omitempty"`
	UATPort   int                `json:"uat_port,omitempty"`
	Error     string             `json:"error,omitempty"`
}

// TimelineEvent is one stretch of a dongle doing one duty.
type TimelineEvent struct {
	Device string     `json:"device"`
	Duty   string     `json:"duty"`
	Reason string     `json:"reason"`
	Start  time.Time  `json:"start"`
	End    *time.Time `json:"end"`
}

type taskHub struct {
	s      *service
	mu     sync.Mutex
	assign map[string]*Assignment
	stats  map[string]*TaskStats
	tl     []TimelineEvent
	path   string
}

func newTaskHub(s *service) *taskHub {
	h := &taskHub{s: s, assign: map[string]*Assignment{}, stats: map[string]*TaskStats{},
		path: filepath.Join(s.cfg.DataDir, "scanner", "assign.json")}
	if b, err := os.ReadFile(h.path); err == nil {
		var as []*Assignment
		if json.Unmarshal(b, &as) == nil {
			for _, a := range as {
				h.assign[a.Device] = a
			}
		}
	}
	if b, err := os.ReadFile(filepath.Join(s.cfg.DataDir, "scanner", "timeline.json")); err == nil {
		json.Unmarshal(b, &h.tl)
	}
	return h
}

// get returns a dongle's assignment, making the default on first sight:
// the ADS-B dongle (ADSB_SDR_SERIAL) decodes 1090+978 and is left out of
// scanning; the voice dongle (VOICE_SDR) runs the voice watch; the recorder's dongle does passes and scanning and, while it
// is the only dongle, ADS-B when idle; any other does the duty rotation.
func (h *taskHub) get(d sdrpool.Device) Assignment {
	h.mu.Lock()
	defer h.mu.Unlock()
	if a := h.assign[d.ID]; a != nil {
		return *a
	}
	a := &Assignment{Device: d.ID, Interactive: true, Idle: "duty", HopHz: 1, Split1090: 0.6}
	switch {
	case !named(d):
		// librtlsdr reads a numeric serial as a device index, and its index
		// order isn't the scanner's, so a radio without a named serial could
		// open a different dongle. Keep it parked until it has a name.
		a.Label, a.Interactive, a.Idle, a.Locked = "Needs a unique name (factory serial "+d.Serial+")", false, "off", true
	case d.ID == h.s.cfg.ADSBSDR || d.Serial == h.s.cfg.ADSBSDR:
		a.Label, a.Interactive, a.Idle = "ADS-B", false, "adsb+uat"
	case h.s.cfg.VoiceSDR != "" && (d.ID == h.s.cfg.VoiceSDR || d.Serial == h.s.cfg.VoiceSDR):
		a.Label, a.Idle = "Voice", "voice"
	case d.ID == h.s.cfg.RecorderSDR || d.Serial == h.s.cfg.RecorderSDR:
		a.Label, a.Passes = "Satellites", true
		if len(h.s.pool.Devices()) == 1 {
			a.Idle = "adsb+uat"
		}
	}
	h.assign[d.ID] = a
	h.saveLocked()
	return *a
}

func (h *taskHub) set(a Assignment) (Assignment, error) {
	if !idleTasks[a.Idle] {
		return a, fmt.Errorf("idle must be one of duty, adsb, uat, adsb+uat, sensors, voice, off")
	}
	if a.HopHz < 0 || a.HopHz > 20 {
		return a, errors.New("hop_hz must be 0–20")
	}
	if a.Split1090 < 0 || a.Split1090 >= 1 {
		return a, errors.New("split_1090 must be in [0, 1)")
	}
	if _, ok := h.s.pool.Find(a.Device); !ok {
		return a, fmt.Errorf("no dongle %q", a.Device)
	}
	if err := a.check(); err != nil {
		return a, err
	}
	if d, _ := h.s.pool.Find(a.Device); !named(d) && (a.Idle != "off" || a.Passes || a.Interactive) {
		return a, fmt.Errorf("this radio has no unique named serial (factory %q), so it could open a different dongle; give it a name (rtl_eeprom -s) and replug it before giving it a task", d.Serial)
	}
	h.mu.Lock()
	if a.Passes {
		for _, o := range h.assign { // one pass recorder dongle
			if o.Device != a.Device {
				o.Passes = false
			}
		}
	}
	cp := a
	h.assign[a.Device] = &cp
	h.saveLocked()
	h.mu.Unlock()
	h.s.guard.SetDevice(h.passesDevice())
	h.s.scan.kick(a.Device) // restart its worker with the new task
	return a, nil
}

func (h *taskHub) saveLocked() {
	var as []*Assignment
	for _, a := range h.assign {
		as = append(as, a)
	}
	b, _ := json.MarshalIndent(as, "", " ")
	_ = writeFileAtomic(h.path, b)
}

func (h *taskHub) list() []Assignment {
	var out []Assignment
	for _, d := range h.s.pool.Devices() {
		out = append(out, h.get(d))
	}
	return out
}

// passesDevice is the dongle the pass recorder uses ("" when none is assigned).
func (h *taskHub) passesDevice() string {
	devs := h.s.pool.Devices()
	for _, d := range devs {
		if h.get(d).Passes {
			if d.Serial != "" && d.ID == d.Serial {
				return d.Serial
			}
			return d.ID
		}
	}
	if len(devs) > 0 {
		return ""
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, a := range h.assign {
		if a.Passes {
			return a.Device
		}
	}
	if len(h.assign) > 0 {
		return ""
	}
	return h.s.cfg.RecorderSDR
}

// gainFor is a dongle's gain in tenths of a dB: its own (Radios card) or
// SCANNER_GAIN (-1 = auto).
func (s *service) gainFor(d sdrpool.Device) int {
	if g := s.tasks.gainTenths(s.tasks.get(d)); g >= 0 {
		return g
	}
	return s.cfg.Gain
}

// ppmFor is a dongle's frequency correction: its own (Radios card) or
// SCANNER_PPM. Every tuning path uses this, not the global setting.
func (s *service) ppmFor(d sdrpool.Device) int { return s.tasks.ppm(s.tasks.get(d)) }

func (h *taskHub) ppm(a Assignment) int {
	if a.PPM != nil {
		return *a.PPM
	}
	return h.s.cfg.PPM
}

func (h *taskHub) gainTenths(a Assignment) int {
	if a.GainDB == nil {
		return -1
	}
	return int(*a.GainDB*10 + 0.5)
}

// note records a duty change for the timeline.
func (h *taskHub) note(dev, duty, reason string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := time.Now()
	for i := len(h.tl) - 1; i >= 0; i-- {
		if h.tl[i].Device == dev && h.tl[i].End == nil {
			if h.tl[i].Duty == duty {
				h.tl[i].Reason = reason
				return
			}
			t := now
			h.tl[i].End = &t
			break
		}
	}
	h.tl = append(h.tl, TimelineEvent{Device: dev, Duty: duty, Reason: reason, Start: now})
	cut := now.Add(-48 * time.Hour)
	i := 0
	for i < len(h.tl) && h.tl[i].End != nil && h.tl[i].End.Before(cut) {
		i++
	}
	h.tl = h.tl[i:]
	if b, err := json.Marshal(h.tl); err == nil {
		_ = writeFileAtomic(filepath.Join(h.s.cfg.DataDir, "scanner", "timeline.json"), b)
	}
}

func (h *taskHub) timeline(since time.Time) []TimelineEvent {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := []TimelineEvent{}
	for _, e := range h.tl {
		if e.End == nil || e.End.After(since) {
			out = append(out, e)
		}
	}
	return out
}

func (h *taskHub) setStats(dev string, f func(*TaskStats)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	st := h.stats[dev]
	if st == nil {
		return
	}
	f(st)
}

func (h *taskHub) statsFor(dev string) *TaskStats {
	h.mu.Lock()
	defer h.mu.Unlock()
	if st := h.stats[dev]; st != nil {
		cp := *st
		return &cp
	}
	return nil
}

// ---------------------------------------------------------------- running

// runIdle runs a decoder task on a leased dongle until the lease is
// revoked or ctx ends.
func (h *taskHub) runIdle(ctx context.Context, lease *sdrpool.Lease, a Assignment) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-lease.Revoked():
			cancel()
		case <-ctx.Done():
		}
	}()
	d := lease.Dev
	st := &TaskStats{Kind: a.Idle, Since: time.Now()}
	if a.Idle != "uat" {
		st.BeastPort = beastPortBase + d.Index
	}
	if a.Idle != "adsb" {
		st.UATPort = uatPortBase + d.Index
	}
	h.mu.Lock()
	h.stats[d.ID] = st
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		delete(h.stats, d.ID)
		h.mu.Unlock()
	}()
	var err error
	switch a.Idle {
	case "adsb":
		err = h.runADSB(ctx, d, a)
	case "uat":
		err = h.runUAT(ctx, d, a)
	case "adsb+uat":
		err = h.runHop(ctx, d, a)
	}
	if err != nil && ctx.Err() == nil {
		h.setStats(d.ID, func(s *TaskStats) { s.Error = err.Error() })
		return err
	}
	return nil
}

func (h *taskHub) readsbArgs(d sdrpool.Device) (args []string, jsonDir string) {
	lat, lon := h.s.position()
	jsonDir = filepath.Join(os.TempDir(), "readsb-"+d.ID)
	os.MkdirAll(jsonDir, 0o755)
	return []string{"--net", "--net-bind-address=127.0.0.1", "--net-bo-port=" + strconv.Itoa(beastPortBase+privateShift+d.Index), "--quiet",
		"--lat=" + strconv.FormatFloat(lat, 'f', 4, 64), "--lon=" + strconv.FormatFloat(lon, 'f', 4, 64),
		"--write-json=" + jsonDir, "--write-json-every=2"}, jsonDir
}

// runADSB lets readsb drive the dongle itself (best timing for MLAT).
func (h *taskHub) runADSB(ctx context.Context, d sdrpool.Device, a Assignment) error {
	args, dir := h.readsbArgs(d)
	gain := "auto"
	if a.GainDB != nil {
		gain = strconv.FormatFloat(*a.GainDB, 'f', 1, 64)
	}
	args = append([]string{"--device-type=rtlsdr", "--device=" + d.Arg(), "--gain=" + gain, "--ppm=" + strconv.Itoa(h.ppm(a))}, args...)
	rctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(rctx, "readsb", args...)
	cmd.Stdout, cmd.Stderr = io.Discard, prefixWriter{h.s, "readsb " + d.ID}
	if err := cmd.Start(); err != nil {
		return err
	}
	var stalled atomic.Bool
	go h.watchReadsb(rctx, d.ID, dir, func() {
		stalled.Store(true)
		cancel()
	})
	err := cmd.Wait()
	if stalled.Load() {
		return fmt.Errorf("readsb %s: 0 samples processed for 15s (dongle stalled)", d.ID)
	}
	if ctx.Err() != nil {
		return nil
	}
	return fmt.Errorf("readsb exited: %v (dongle missing or busy?)", err)
}

// startReadsbStdin runs readsb on u8 IQ at 2.4 MS/s fed through the
// returned writer (which drops data rather than block).
func (h *taskHub) startReadsbStdin(ctx context.Context, d sdrpool.Device) (*feeder, error) {
	args, dir := h.readsbArgs(d)
	args = append([]string{"--device-type=ifile", "--ifile=-", "--iformat=UC8"}, args...)
	cmd := exec.CommandContext(ctx, "readsb", args...)
	f, err := startFeeder(cmd, prefixWriter{h.s, "readsb " + d.ID}, nil)
	if err != nil {
		return nil, err
	}
	go h.watchReadsb(ctx, d.ID, dir, nil)
	return f, nil
}

// startDump978 runs dump978-fa on CU8 at 2.083 MS/s; conv, when set,
// converts each block first (the hopper's 2.4 MS/s stream).
func (h *taskHub) startDump978(ctx context.Context, d sdrpool.Device, conv func([]byte) []byte) (*feeder, error) {
	port := uatPortBase + privateShift + d.Index
	cmd := exec.CommandContext(ctx, "dump978-fa", "--stdin", "--format", "CU8", "--raw-port", "127.0.0.1:"+strconv.Itoa(port))
	f, err := startFeeder(cmd, prefixWriter{h.s, "dump978 " + d.ID}, conv)
	if err != nil {
		return nil, err
	}
	go h.watchUAT(ctx, d.ID, port)
	return f, nil
}

func (h *taskHub) dial(ctx context.Context, d sdrpool.Device, a Assignment, rate int, freq int64) (*rtltcp.Server, *rtltcp.Conn, error) {
	srv, err := rtltcp.Start(ctx, d.Arg(), h.s.cfg.PortBase+d.Index, rate)
	if err != nil {
		return nil, nil, err
	}
	conn, err := rtltcp.Dial(ctx, srv.Addr)
	if err != nil {
		srv.Stop()
		return nil, nil, err
	}
	if err := setup(conn, rate, h.gainTenths(a), h.ppm(a)); err == nil {
		err = conn.SetFreq(freq)
	}
	if err != nil {
		conn.Close()
		srv.Stop()
		return nil, nil, err
	}
	return srv, conn, nil
}

func (h *taskHub) runUAT(ctx context.Context, d sdrpool.Device, a Assignment) error {
	srv, conn, err := h.dial(ctx, d, a, uatRate, 978_000_000)
	if err != nil {
		return err
	}
	defer srv.Stop()
	defer conn.Close()
	f, err := h.startDump978(ctx, d, nil)
	if err != nil {
		return err
	}
	defer f.close()
	buf := make([]byte, 1<<16)
	for ctx.Err() == nil {
		if err := conn.Read(buf); err != nil {
			return err
		}
		f.write(buf)
		if f.exited() {
			return errors.New("dump978-fa exited")
		}
	}
	return nil
}

func (h *taskHub) runHop(ctx context.Context, d sdrpool.Device, a Assignment) error {
	srv, conn, err := h.dial(ctx, d, a, hopRate, 1_090_000_000)
	if err != nil {
		return err
	}
	defer srv.Stop()
	defer conn.Close()
	rb, err := h.startReadsbStdin(ctx, d)
	if err != nil {
		return err
	}
	defer rb.close()
	rs := dsp.NewResampler(125, 144, 1_000_000, hopRate, 24)
	var iq, out []complex64
	cu8 := []byte{}
	uat, err := h.startDump978(ctx, d, func(b []byte) []byte {
		iq = dsp.U8ToIQ(b, iq[:0])
		out = rs.Process(iq, out[:0])
		cu8 = cu8[:0]
		for _, v := range out {
			cu8 = append(cu8, u8(real(v)), u8(imag(v)))
		}
		return cu8
	})
	if err != nil {
		return err
	}
	defer uat.close()
	cycle := 1.0
	if a.HopHz > 0 {
		cycle = 1 / a.HopHz
	}
	split := a.Split1090
	if split <= 0 {
		split = 0.6
	}
	hp := &hop.Hopper{Rate: hopRate, Settle: time.Millisecond, Bands: []hop.Band{
		{Name: "1090", Hz: 1_090_000_000, Dwell: time.Duration(cycle * split * float64(time.Second)), Out: rb.write},
		{Name: "978", Hz: 978_000_000, Dwell: time.Duration(cycle * (1 - split) * float64(time.Second)), Out: uat.write},
	}}
	done := make(chan struct{})
	defer close(done)
	go func() {
		t := time.NewTicker(2 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				hs := hp.Stats()
				h.setStats(d.ID, func(s *TaskStats) {
					s.HopHz, s.UsablePct, s.SwitchMs, s.BandPct = 1/cycle, hs.UsablePct, hs.SwitchMs, hs.BandPct
				})
				if rb.exited() || uat.exited() {
					conn.Close() // ends the hopper; the worker restarts the task
				}
			}
		}
	}()
	return hp.Run(ctx, conn)
}

func u8(v float32) byte {
	x := v*128 + 127.5
	if x < 0 {
		return 0
	}
	if x > 255 {
		return 255
	}
	return byte(x)
}

type readsbWindow struct {
	Local struct {
		SamplesProcessed uint64  `json:"samples_processed"`
		SamplesDropped   uint64  `json:"samples_dropped"`
		SamplesLost      uint64  `json:"samples_lost"`
		Modes            int     `json:"modes"`
		Bad              int     `json:"bad"`
		UnknownICAO      int     `json:"unknown_icao"`
		Accepted         []int   `json:"accepted"`
		Signal           float64 `json:"signal"`
		Noise            float64 `json:"noise"`
		PeakSignal       float64 `json:"peak_signal"`
		StrongSignals    int     `json:"strong_signals"`
	} `json:"local"`
	MessagesValid int `json:"messages_valid"`
	Tracks        struct {
		All           int `json:"all"`
		SingleMessage int `json:"single_message"`
	} `json:"tracks"`
	MaxDistance float64 `json:"max_distance"`
}

func sumAccepted(a []int) int {
	t := 0
	for _, v := range a {
		t += v
	}
	return t
}

// watchReadsb turns readsb's aircraft.json into message rate and count, and
// watches stats.json for RF health metrics and stalled RTL-SDR recovery.
func (h *taskHub) watchReadsb(ctx context.Context, dev, dir string, onStall func()) {
	var lastMsgs float64
	var lastT time.Time
	var lastSamples uint64
	var stallTicks int
	started := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
		if sb, err := os.ReadFile(filepath.Join(dir, "stats.json")); err == nil {
			var st struct {
				GainDB   float64      `json:"gain_db"`
				Last1Min readsbWindow `json:"last1min"`
				Last5Min readsbWindow `json:"last5min"`
				Total    readsbWindow `json:"total"`
			}
			if json.Unmarshal(sb, &st) == nil {
				if onStall != nil && time.Since(started) > 15*time.Second {
					if st.Total.Local.SamplesProcessed > lastSamples {
						lastSamples = st.Total.Local.SamplesProcessed
						stallTicks = 0
					} else {
						stallTicks++
						if stallTicks >= 3 {
							h.s.log.Warn("readsb sample stream stalled", "device", dev, "samples", lastSamples)
							onStall()
							return
						}
					}
				}
				rf := st.Last1Min
				if sumAccepted(rf.Local.Accepted) == 0 && sumAccepted(st.Last5Min.Local.Accepted) > 0 {
					rf = st.Last5Min
				}
				acc := sumAccepted(rf.Local.Accepted)
				var badPct float64
				if rf.Local.Modes > 0 {
					badPct = math.Round(1000*float64(rf.Local.Bad)/float64(rf.Local.Modes)) / 10
				}
				sw := st.Last5Min
				if sumAccepted(sw.Local.Accepted) == 0 {
					sw = st.Last1Min
				}
				swAcc := sumAccepted(sw.Local.Accepted)
				var strongPct float64
				if swAcc > 0 {
					strongPct = math.Round(1000*float64(sw.Local.StrongSignals)/float64(swAcc)) / 10
				}
				maxDist := st.Last5Min.MaxDistance
				if maxDist <= 0 {
					maxDist = st.Total.MaxDistance
				}
				adsb := &ADSBStats{
					GainDB:         math.Round(st.GainDB*10) / 10,
					SignalDBFS:     math.Round(rf.Local.Signal*10) / 10,
					NoiseDBFS:      math.Round(rf.Local.Noise*10) / 10,
					PeakDBFS:       math.Round(rf.Local.PeakSignal*10) / 10,
					StrongSignals:  sw.Local.StrongSignals,
					StrongPct:      strongPct,
					Accepted:       acc,
					BadCRC:         rf.Local.Bad,
					BadCRCPct:      badPct,
					MessagesValid:  rf.MessagesValid,
					TracksAll:      rf.Tracks.All,
					TracksSingle:   rf.Tracks.SingleMessage,
					MaxRangeKm:     math.Round(maxDist/100) / 10,
					SamplesDropped: st.Total.Local.SamplesDropped,
					SamplesLost:    st.Total.Local.SamplesLost,
					UpdatedAt:      time.Now().UTC(),
				}
				h.setStats(dev, func(s *TaskStats) { s.ADSB = adsb })
			}
		}
		b, err := os.ReadFile(filepath.Join(dir, "aircraft.json"))
		if err != nil {
			continue
		}
		var aj struct {
			Messages float64           `json:"messages"`
			Aircraft []json.RawMessage `json:"aircraft"`
		}
		if json.Unmarshal(b, &aj) != nil {
			continue
		}
		now := time.Now()
		if !lastT.IsZero() && aj.Messages >= lastMsgs {
			rate := (aj.Messages - lastMsgs) / now.Sub(lastT).Seconds()
			h.setStats(dev, func(s *TaskStats) { s.ADSBMsgsS, s.Aircraft = rate, len(aj.Aircraft) })
		}
		lastMsgs, lastT = aj.Messages, now
	}
}

// watchUAT counts dump978-fa's raw messages: '-' lines are aircraft
// (ADS-B downlink), '+' lines ground uplink (FIS-B weather, TIS-B).
func (h *taskHub) watchUAT(ctx context.Context, dev string, port int) {
	for ctx.Err() == nil {
		c, err := (&net.Dialer{}).DialContext(ctx, "tcp", "127.0.0.1:"+strconv.Itoa(port))
		if err != nil {
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
			continue
		}
		go func() { <-ctx.Done(); c.Close() }()
		sc := bufio.NewScanner(c)
		var down, up float64
		t0 := time.Now()
		for sc.Scan() {
			switch l := sc.Text(); {
			case strings.HasPrefix(l, "-"):
				down++
			case strings.HasPrefix(l, "+"):
				up++
			}
			if dt := time.Since(t0).Seconds(); dt >= 10 {
				d, u := down/dt, up/dt
				h.setStats(dev, func(s *TaskStats) { s.UATMsgsS, s.UATUplink = d, u })
				down, up, t0 = 0, 0, time.Now()
			}
		}
		c.Close()
	}
}

// ---------------------------------------------------------------- helpers

// feeder writes to a child's stdin from a queue, so the dongle never waits
// on a decoder.
type feeder struct {
	cmd  *exec.Cmd
	in   io.WriteCloser
	q    chan []byte
	conv func([]byte) []byte
	done chan struct{}
	once sync.Once
	mu   sync.Mutex
	shut bool
}

func startFeeder(cmd *exec.Cmd, stderr io.Writer, conv func([]byte) []byte) (*feeder, error) {
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	cmd.Stdout, cmd.Stderr = io.Discard, stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	f := &feeder{cmd: cmd, in: in, q: make(chan []byte, 128), conv: conv, done: make(chan struct{})}
	go func() { cmd.Wait(); close(f.done) }()
	go func() {
		for b := range f.q {
			if f.conv != nil {
				b = f.conv(b)
			}
			if _, err := f.in.Write(b); err != nil {
				return
			}
		}
	}()
	return f, nil
}

func (f *feeder) write(b []byte) {
	cp := append([]byte(nil), b...)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.shut {
		return
	}
	select {
	case f.q <- cp:
	default: // decoder behind: drop
	}
}

func (f *feeder) exited() bool {
	select {
	case <-f.done:
		return true
	default:
		return false
	}
}

func (f *feeder) close() {
	f.once.Do(func() {
		f.mu.Lock()
		f.shut = true
		close(f.q)
		f.mu.Unlock()
		f.in.Close()
		if f.cmd.Process != nil {
			f.cmd.Process.Signal(os.Interrupt)
		}
		select {
		case <-f.done:
		case <-time.After(3 * time.Second):
			f.cmd.Process.Kill()
			<-f.done
		}
	})
}

// prefixWriter logs a child's stderr lines.
type prefixWriter struct {
	s    *service
	name string
}

func (p prefixWriter) Write(b []byte) (int, error) {
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			p.s.log.Info(p.name, "msg", l)
		}
	}
	return len(b), nil
}
