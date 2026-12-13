package main

// FM listen: an interactive job that parks one radio on a broadcast FM
// station and demodulates it properly (internal/fm): stereo, 75 µs
// de-emphasis, RDS with RT+, an MPX spectrum, signal measurements, and a
// music/speech verdict that sends only the talk to whisper (fmtalk.go).
//
// Which radio. The listener can name one; otherwise the best free one.
// Never a radio whose task is ADS-B/UAT, never a locked radio or one not
// shared with the scanner (the Radios card decides that), never one that
// denies broadcast FM, and never a radio that takes satellite passes from
// 15 minutes before a pass until it ends: the listen ends itself at that
// point (ends_at in the state) and the pass recorder's reservation would
// take the radio anyway.
//
// Priority. It leases at sdrpool.PrioSpectrum, the level of the live
// spectrum view: above the idle tasks (duty rotation, sensors, voice watch
// hops), below capture locks and passes. fmJobPrio is the one place that
// says so; when the priority ladder lands, register "fm" there and return
// its level from fmJobPrio.

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sworrl/spectranode/internal/dsp"
	"github.com/sworrl/spectranode/internal/fm"
	"github.com/sworrl/spectranode/internal/freqdb"
	"github.com/sworrl/spectranode/internal/rtltcp"
	"github.com/sworrl/spectranode/internal/sdrpool"
)

const (
	fmJobName   = "fm"
	fmPassGuard = 15 * time.Minute // a passes radio is left alone this long before a pass
	fmBandLo    = 87_700_000
	fmBandHi    = 108_000_000
)

// fmJobPrio is the FM listen's lease priority (see the file comment).
func fmJobPrio() int { return sdrpool.PrioSpectrum }

// fmRadio is one radio as the FM screen's picker shows it.
type fmRadio struct {
	Device string `json:"device"`
	Label  string `json:"label,omitempty"`
	Usable bool   `json:"usable"`
	Why    string `json:"why"`
}

// fmState is what GET /api/scanner/fm/state returns.
type fmState struct {
	Active     bool          `json:"active"`
	Status     string        `json:"status"` // listening starting waiting scanning stopped error
	Error      string        `json:"error,omitempty"`
	Device     string        `json:"device,omitempty"`
	Want       string        `json:"want_device,omitempty"` // what the listener asked for ("" = auto)
	FreqHz     int64         `json:"freq_hz"`
	Since      time.Time     `json:"since"`
	EndsAt     *time.Time    `json:"ends_at,omitempty"`
	Radios     []fmRadio     `json:"radios"`
	Signal     *fmSignal     `json:"signal,omitempty"`
	RDS        *fmRDS        `json:"rds,omitempty"`
	Station    any           `json:"station"`
	NowPlaying *fmNowPlaying `json:"now_playing"`
	Speech     *fm.Class     `json:"speech,omitempty"`
	Audio      fmAudioInfo   `json:"audio"`
	Recording  *fmRecInfo    `json:"recording"`
}

type fmSignal struct {
	fm.Signal
	SNRdB      float64        `json:"snr_db"`       // RF: channel over the noise floor (same figure as cnr_db; kept for older clients)
	ClipPct    float64        `json:"adc_clip_pct"` // share of ADC samples at the rails: overload
	GainDB     any            `json:"gain"`         // tenths of dB, or "auto"
	AudioSNRdB *float64       `json:"audio_snr_db"` // demodulated: L+R over the MPX noise floor (estimate, see internal/fm)
	OffsetPPM  float64        `json:"offset_ppm"`   // offset_hz against the tuned frequency
	RDSBLER    *float64       `json:"rds_bler_pct"` // RDS blocks that failed their check, %
	RDSSync    bool           `json:"rds_sync"`
	RF         fmRFStats      `json:"rf"`
	HK         fmHousekeeping `json:"housekeeping"`
}

type fmRDS struct {
	fm.RDSState
	PICall string `json:"pi_call,omitempty"` // the call sign the PI encodes (US, NRSC-4-B)
}

type fmNowPlaying struct {
	Title  string    `json:"title"`
	Artist string    `json:"artist,omitempty"`
	Source string    `json:"source"` // rt+ rt acoustid shazam dj
	At     time.Time `json:"at"`
}

type fmAudioInfo struct {
	URL      string `json:"url,omitempty"`
	Rate     int    `json:"rate"`
	Channels int    `json:"channels"`
	Format   string `json:"format"`
	MonoURL  string `json:"mono_url,omitempty"`
}

type fmHub struct {
	s *service

	mu       sync.Mutex
	on       bool
	freq     int64
	want     string // requested device
	stereoOn bool
	cancel   context.CancelFunc
	tuneCh   chan int64
	st       fmState
	sig      *fmSignal
	rds      *fmRDS
	cls      *fm.Class
	mpx      *fm.MPX
	rf       *fmRF
	np       *fmNowPlaying
	scanReq  chan struct{}
	scanning bool

	audio *fmAudioHub
	rows  *fmRowHub
	rec   *fmRecorder
	scan  *fmScanner
	talk  *fmTalk
	extra *fmExtras // stations catalogue and song id (fmextras.go)
}

func newFMHub(s *service) *fmHub {
	h := &fmHub{s: s, stereoOn: true, tuneCh: make(chan int64, 4), scanReq: make(chan struct{}, 1),
		st: fmState{Status: "stopped"}, audio: newFMAudioHub(), rows: newFMRowHub()}
	h.rec = newFMRecorder(s.cfg.DataDir)
	h.scan = newFMScanner(h)
	h.talk = newFMTalk(h)
	h.extra = newFMExtras(h)
	return h
}

func (h *fmHub) run(ctx context.Context) {
	go h.talk.run(ctx)
	go h.extra.run(ctx)
	<-ctx.Done()
	h.mu.Lock()
	if h.cancel != nil {
		h.cancel()
	}
	h.mu.Unlock()
}

// tune starts the listen, or retunes it.
func (h *fmHub) tune(freq int64, dev string) (fmState, error) {
	if freq < fmBandLo || freq > fmBandHi {
		return h.state(), fmt.Errorf("FM broadcast is %.1f–%.1f MHz", float64(fmBandLo)/1e6, float64(fmBandHi)/1e6)
	}
	if dev != "" {
		if _, ok := h.s.pool.Find(dev); !ok {
			return h.state(), fmt.Errorf("no radio %q", dev)
		}
		if r := h.radioFor(dev); !r.Usable {
			return h.state(), fmt.Errorf("%s can't be used for FM: %s", dev, r.Why)
		}
	}
	h.mu.Lock()
	same := h.on && h.want == dev
	h.freq = freq
	if same {
		h.mu.Unlock()
		select {
		case h.tuneCh <- freq:
		default:
		}
		return h.state(), nil
	}
	if h.cancel != nil {
		h.cancel()
	}
	h.on, h.want = true, dev
	ctx, cancel := context.WithCancel(context.Background())
	h.cancel = cancel
	h.st = fmState{Active: true, Status: "starting", FreqHz: freq, Since: time.Now(), Want: dev}
	h.mu.Unlock()
	go h.loop(ctx)
	return h.state(), nil
}

func (h *fmHub) stop() fmState {
	h.mu.Lock()
	if h.cancel != nil {
		h.cancel()
		h.cancel = nil
	}
	h.on = false
	h.st = fmState{Status: "stopped", FreqHz: h.freq}
	h.sig, h.rds, h.cls, h.mpx, h.rf, h.np = nil, nil, nil, nil, nil, nil
	h.mu.Unlock()
	return h.state()
}

func (h *fmHub) setStatus(status, err string) {
	h.mu.Lock()
	h.st.Status, h.st.Error = status, err
	h.mu.Unlock()
}

// radios lists every radio with whether FM listen may use it, and why.
func (h *fmHub) radios() []fmRadio {
	var out []fmRadio
	for _, d := range h.s.pool.Devices() {
		out = append(out, h.radioFor(d.ID))
	}
	return out
}

func (h *fmHub) radioFor(id string) fmRadio {
	d, ok := h.s.pool.Find(id)
	if !ok {
		return fmRadio{Device: id, Why: "not connected"}
	}
	a := h.s.tasks.get(d)
	r := fmRadio{Device: d.ID, Label: a.Label}
	switch {
	case !named(d):
		r.Why = "needs a unique name first"
	case h.usbMissing(d.ID) != "":
		r.Why = h.usbMissing(d.ID)
	case a.Idle == "adsb" || a.Idle == "uat" || a.Idle == "adsb+uat":
		r.Why = "its task is ADS-B/UAT"
	case a.Locked:
		r.Why = "locked to its own task (Radios card)"
	case !a.Interactive:
		r.Why = "not shared with the scanner (Radios card)"
	case a.denies(freqdb.CatBroadcastFM):
		r.Why = "denies broadcast FM (Radios card)"
	default:
		if t, why := h.passBlock(d, a, time.Now()); !t.IsZero() && !time.Now().Before(t) {
			r.Why = why
		} else {
			r.Usable, r.Why = true, "free"
			if !t.IsZero() {
				r.Why = "free until " + t.Local().Format("15:04") + " (" + why + ")"
			}
		}
	}
	return r
}

// usbMissing says why a radio the pool still lists is not really there
// (off the USB bus, or being recovered), from the USB recovery's records.
func (h *fmHub) usbMissing(id string) string {
	if h.s.usb == nil {
		return ""
	}
	h.s.usb.mu.Lock()
	defer h.s.usb.mu.Unlock()
	r := h.s.usb.recs[id]
	switch {
	case r == nil:
		return ""
	case !r.Present:
		return "not on the USB bus (" + r.State + ")"
	case r.State != "ok" && r.State != "":
		return "USB recovery: " + r.State
	}
	return ""
}

// passBlock is when a radio that takes passes must be given back: 15
// minutes before the next pass or blackout window on it (zero = none
// known). A time not after now means it is blocked now.
func (h *fmHub) passBlock(d sdrpool.Device, a Assignment, now time.Time) (time.Time, string) {
	if !a.Passes && d.ID != h.s.guard.DeviceID && d.Serial != h.s.guard.DeviceID {
		return time.Time{}, ""
	}
	_, wins := h.s.guard.Status()
	var best time.Time
	why := ""
	for _, w := range wins {
		if !w.End.After(now) {
			continue
		}
		t := w.Start.Add(-fmPassGuard)
		if best.IsZero() || t.Before(best) {
			best, why = t, w.Reason+" at "+w.Start.Local().Format("15:04")
		}
	}
	if !best.IsZero() && !now.Before(best) {
		why = "kept free for the " + why
	}
	return best, why
}

// pick chooses the radio: the listener's, or the first usable one, a free
// one (no lease) before one whose idle task would be preempted.
func (h *fmHub) pick(want string) (sdrpool.Device, error) {
	if want != "" {
		d, ok := h.s.pool.Find(want)
		if !ok {
			return d, fmt.Errorf("no radio %q", want)
		}
		if r := h.radioFor(d.ID); !r.Usable {
			return d, errors.New(r.Why)
		}
		return d, nil
	}
	snap := map[string]sdrpool.DevState{}
	for _, s := range h.s.pool.Snapshot() {
		snap[s.ID] = s
	}
	var cands []sdrpool.Device
	for _, d := range h.s.pool.Devices() {
		if h.radioFor(d.ID).Usable {
			cands = append(cands, d)
		}
	}
	if len(cands) == 0 {
		var why []string
		for _, r := range h.radios() {
			why = append(why, r.Device+": "+r.Why)
		}
		return sdrpool.Device{}, errors.New("no radio is free for FM (" + strings.Join(why, "; ") + ")")
	}
	slices.SortStableFunc(cands, func(a, b sdrpool.Device) int {
		pa, pb := snap[a.ID].Priority, snap[b.ID].Priority
		return pa - pb
	})
	return cands[0], nil
}

// loop holds a lease and listens until stopped, retrying after the radio
// is taken away.
func (h *fmHub) loop(ctx context.Context) {
	for ctx.Err() == nil {
		h.mu.Lock()
		want := h.want
		h.mu.Unlock()
		d, err := h.pick(want)
		if err != nil {
			h.setStatus("waiting", err.Error())
			if !sleepCtx(ctx, 10*time.Second) {
				return
			}
			continue
		}
		h.setStatus("waiting", "waiting for "+d.ID)
		lease, err := h.acquire(ctx, d)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			h.setStatus("waiting", d.ID+" is busy with higher-priority work")
			continue
		}
		lctx, cancel := context.WithCancel(ctx)
		go func() {
			select {
			case <-lease.Revoked():
				cancel()
			case <-lctx.Done():
			}
		}()
		err = h.listen(lctx, lease)
		cancel()
		h.rec.abort()
		lease.Release()
		h.s.live.stop(lease.Dev.ID)
		h.rows.clear()
		h.s.scan.setWorker(lease.Dev.ID, func(w *workerState) { w.Duty, w.State, w.Reason = "yielding", "yielding", "FM listen ended" })
		if ctx.Err() != nil {
			return
		}
		msg := "the radio was needed elsewhere"
		if err != nil && !errors.Is(err, context.Canceled) {
			msg = err.Error()
		}
		h.mu.Lock()
		h.st.Status, h.st.Error, h.st.Device = "waiting", msg, ""
		h.mu.Unlock()
		// A radio that would not start (rtl_tcp never came up: a wedged
		// or missing dongle) is left alone for a minute rather than
		// hammered; the USB recovery (usbrecover.go) deals with it.
		pause := 5 * time.Second
		if err != nil && strings.Contains(err.Error(), "rtl_tcp") {
			pause = time.Minute
		}
		if !sleepCtx(ctx, pause) {
			return
		}
	}
}

// acquire takes the radio for the listen. A plain AcquireWait loses the
// race to the radio's own idle task, which takes the dongle straight back
// the moment its revoked lease is released. So, as the IQ snapshot does,
// a short reservation keeps the idle task off while the listen takes it,
// but only when nothing at or above the listen's priority holds it (a
// capture lock or another interactive job is left alone; we wait).
func (h *fmHub) acquire(ctx context.Context, d sdrpool.Device) (*sdrpool.Lease, error) {
	deadline := time.Now().Add(20 * time.Second)
	for ctx.Err() == nil && time.Now().Before(deadline) {
		busy := false
		for _, st := range h.s.pool.Snapshot() {
			if st.ID == d.ID && st.Owner != "" && st.Priority >= fmJobPrio() {
				busy = true
			}
		}
		// Never touch someone else's reservation (a pass, a snapshot).
		if !busy && !h.s.pool.Reserved(d.ID) {
			h.s.pool.Reserve(d.ID, time.Now().Add(10*time.Second), "FM listen starting")
			actx, cancel := context.WithTimeout(ctx, 8*time.Second)
			l, err := h.s.pool.AcquireWait(actx, fmJobName, sdrpool.PrioExternal, d.ID)
			cancel()
			h.s.pool.Unreserve(d.ID)
			if err == nil {
				l.SetPriority(fmJobPrio())
				return l, nil
			}
		}
		if !sleepCtx(ctx, time.Second) {
			break
		}
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return nil, errors.New("busy")
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

// fmRF is the RF spectrum around the station, for the HD sideband view.
type fmRF struct {
	CenterHz int64     `json:"center_hz"`
	SpanHz   int64     `json:"span_hz"`
	BinHz    float64   `json:"bin_hz"`
	DB       []float64 `json:"db"`
	HD       bool      `json:"hd"`
	HDNote   string    `json:"hd_note,omitempty"`
}

// listen runs one lease: rtl_tcp, the receiver, and every output.
func (h *fmHub) listen(ctx context.Context, lease *sdrpool.Lease) error {
	dev := lease.Dev.ID
	a := h.s.tasks.get(lease.Dev)
	// The task that had the radio may still be letting go of the USB
	// device (its decoder exits after the lease is revoked), so give
	// rtl_tcp a few tries.
	var srv *rtltcp.Server
	var err error
	for try := 0; try < 2; try++ {
		if srv, err = rtltcp.Start(ctx, lease.Dev.Arg(), h.s.cfg.PortBase+200+lease.Dev.Index, fm.IQRate); err == nil {
			break
		}
		if !sleepCtx(ctx, 2*time.Second) {
			return ctx.Err()
		}
	}
	if err != nil {
		return err
	}
	defer srv.Stop()
	conn, err := rtltcp.Dial(ctx, srv.Addr)
	if err != nil {
		return err
	}
	defer conn.Close()
	gain := h.s.gainFor(lease.Dev)
	if err := setup(conn, fm.IQRate, gain, h.s.ppmFor(lease.Dev)); err != nil {
		return err
	}
	h.mu.Lock()
	freq := h.freq
	h.mu.Unlock()
	retune := func(f int64) error {
		if err := conn.SetFreq(f - fm.Offset); err != nil {
			return err
		}
		return conn.Discard(2 * 262144)
	}
	if err := retune(freq); err != nil {
		return err
	}
	rx := fm.NewReceiver()
	cls := fm.NewClassifier()
	spec := dsp.NewSpectrum(squelchFFT, dsp.BlackmanHarris)
	spec.Alpha = 0.3
	raw := make([]byte, capBlock*2)
	iq := make([]complex64, 0, capBlock)
	var gainShown any = "auto"
	if gain >= 0 {
		gainShown = gain
	}

	setLive := func(f int64) {
		h.mu.Lock()
		h.st.Status, h.st.Error, h.st.Device, h.st.FreqHz, h.st.Since = "listening", "", dev, f, time.Now()
		h.sig, h.rds, h.cls, h.mpx, h.rf, h.np = nil, nil, nil, nil, nil, nil
		h.mu.Unlock()
		h.s.scan.setWorker(dev, func(w *workerState) {
			w.Duty, w.State, w.Since, w.FreqHz = "listening", "fm", time.Now(), f
			w.Reason = fmt.Sprintf("FM listen %.1f MHz", float64(f)/1e6)
		})
		h.s.tasks.note(dev, "listening", fmt.Sprintf("FM listen %.1f MHz", float64(f)/1e6))
		h.extra.onTune(f)
		h.talk.onTune(f)
	}
	setLive(freq)
	var lastSnap, lastPass, lastRow time.Time
	var hk hkMeter
	ch := channel{FreqHz: freq, BW: 200_000, Mode: "WFM", Category: freqdb.CatBroadcastFM, Name: fmt.Sprintf("FM %.1f", float64(freq)/1e6)}
	var snr float64
	for ctx.Err() == nil {
		select {
		case f := <-h.tuneCh:
			if f != freq {
				freq = f
				if err := retune(f); err != nil {
					return err
				}
				rx = fm.NewReceiver()
				cls.Reset()
				spec.Reset()
				ch.FreqHz, ch.Name = f, fmt.Sprintf("FM %.1f", float64(f)/1e6)
				setLive(f)
			}
		case <-h.scanReq:
			h.mu.Lock()
			h.st.Status = "scanning"
			h.mu.Unlock()
			h.s.live.quiet(dev)
			h.scan.sweep(ctx, conn, lease.Dev, a)
			if err := conn.SetRate(fm.IQRate); err != nil {
				return err
			}
			if err := retune(freq); err != nil {
				return err
			}
			rx = fm.NewReceiver()
			setLive(freq)
		default:
		}
		if time.Since(lastPass) > 5*time.Second {
			lastPass = time.Now()
			if t, why := h.passBlock(lease.Dev, a, time.Now()); !t.IsZero() {
				if !time.Now().Before(t) {
					return errors.New("stopped: " + why)
				}
				h.mu.Lock()
				tt := t
				h.st.EndsAt = &tt
				h.mu.Unlock()
			}
		}
		if err := conn.Read(raw); err != nil {
			return err
		}
		noteClip(dev, raw)
		iq = dsp.U8ToIQ(raw, iq[:0])
		spec.Add(iq[:squelchFFT])
		lin := spec.Linear()
		lo := freq - fm.Offset
		snr = snr*0.8 + channelSNR(lin, noiseFloor(lin), lo, fm.IQRate, channel{FreqHz: freq, BW: 160_000})*0.2
		h.s.spec.tap(dev, "fm", lo, fm.IQRate, spec)

		h.mu.Lock()
		rx.StereoOn = h.stereoOn
		h.mu.Unlock()
		t0 := time.Now()
		out := rx.Process(iq)
		h.audio.write(dev, out.Stereo)
		h.s.live.write(dev, ch, "fm", true, snr, out.Mono)
		busy := time.Since(t0)
		h.rec.write(out.Stereo)
		t1 := time.Now()
		if cls.Add(out.Mono) {
			c := cls.Last()
			h.mu.Lock()
			h.cls = &c
			h.mu.Unlock()
			h.talk.verdict(c)
			h.extra.song.musicTick(c)
		}
		h.talk.feed(out.Mono, out.Stereo, cls.Last())
		h.extra.feed(out.Mono)
		hk.add(len(iq), busy+time.Since(t1))

		if time.Since(lastRow) >= 50*time.Millisecond {
			lastRow = time.Now()
			h.publishRow(lin, freq, rx, snr, cls.Last())
		}

		if time.Since(lastSnap) >= 250*time.Millisecond {
			lastSnap = time.Now()
			sg := &fmSignal{Signal: rx.Signal(), SNRdB: math.Round(snr*10) / 10, ClipPct: clipPctFor(dev), GainDB: gainShown,
				RF: rfStats(lin, noiseFloor(lin)), HK: hk.last}
			sg.OffsetPPM = math.Round(sg.OffsetHz/float64(freq)*1e6*100) / 100
			rs := rx.RDS().State()
			sg.RDSSync = rs.Synced
			if rs.Blocks > 0 {
				b := math.Round((100-rs.OKPct)*10) / 10
				sg.RDSBLER = &b
			}
			fr := &fmRDS{RDSState: rs}
			if rs.PICode != 0 {
				fr.PICall = h.extra.callForPI(rs.PICode)
			}
			rf := rfView(lin, freq)
			var mp *fm.MPX
			if m, ok := rx.MPXSpectrum(); ok {
				m.Marks.HD, m.Marks.HDNote = rf.HD, rf.HDNote
				mp = &m
				sg.AudioSNRdB = m.Marks.LPRSNRdB
			}
			np := h.extra.nowPlaying(freq, rs)
			h.mu.Lock()
			h.sig, h.rds, h.mpx, h.rf = sg, fr, mp, rf
			if np != nil {
				h.np = np
			}
			h.mu.Unlock()
			h.scan.noteHeard(freq, snr, sg.RSSIdBFS, rs)
		}
	}
	return ctx.Err()
}

// clipPctFor reads the ADC clipping estimate kept for the spectrum view.
func clipPctFor(dev string) float64 {
	clipNow.Lock()
	defer clipNow.Unlock()
	r := clipNow.m[dev]
	return math.Round(r.ema*10000) / 100
}

// rfView takes ±256 kHz around the station out of the capture spectrum
// (DC centred, 2048 bins over 1.024 MHz) and looks for HD Radio: digital
// sidebands 129–198 kHz either side of the carrier, flat-topped, on both
// sides, falling away before the next channel's centre.
func rfView(lin []float64, freq int64) *fmRF {
	n := len(lin)
	binHz := float64(fm.IQRate) / float64(n)
	mid := n/2 + int(fm.Offset/binHz)
	half := int(256_000 / binHz)
	a, b := mid-half, mid+half
	if a < 0 {
		a = 0
	}
	if b > n {
		b = n
	}
	seg := lin[a:b]
	out := make([]float64, 512)
	dsp.DecimateMaxDB(seg, out)
	for i := range out {
		out[i] = math.Round(out[i]*10) / 10
	}
	mean := func(f0, f1 float64) float64 {
		i0, i1 := mid+int(f0/binHz), mid+int(f1/binHz)
		if i0 > i1 {
			i0, i1 = i1, i0
		}
		i0, i1 = max(i0, 0), min(i1, n-1)
		var s float64
		for i := i0; i <= i1; i++ {
			s += lin[i]
		}
		return 10 * math.Log10(s/float64(i1-i0+1)+1e-20)
	}
	core := mean(-60_000, 60_000)
	floor := 10 * math.Log10(noiseFloor(lin)+1e-20)
	up, dn := mean(135_000, 190_000), mean(-190_000, -135_000)
	upBeyond, dnBeyond := mean(205_000, 250_000), mean(-250_000, -205_000)
	rf := &fmRF{CenterHz: freq, SpanHz: int64(float64(b-a) * binHz), BinHz: math.Round(float64(b-a)*binHz/512*10) / 10, DB: out}
	if up-floor > 6 && dn-floor > 6 && up-upBeyond > 4 && dn-dnBeyond > 4 && core-up > 8 && core-dn > 8 {
		rf.HD = true
		rf.HDNote = fmt.Sprintf("digital sidebands %.0f / %.0f dB under the analogue carrier, %.0f / %.0f dB over the floor", core-dn, core-up, dn-floor, up-floor)
	}
	return rf
}

// state assembles the API view.
func (h *fmHub) state() fmState {
	h.mu.Lock()
	st := h.st
	st.Signal, st.RDS, st.Speech, st.NowPlaying = h.sig, h.rds, h.cls, h.np
	freq := h.freq
	h.mu.Unlock()
	st.Radios = h.radios()
	if st.FreqHz == 0 {
		st.FreqHz = freq
	}
	st.Audio = fmAudioInfo{Rate: fm.AudioRate, Channels: 2, Format: "s16le"}
	if st.Device != "" && st.Status == "listening" {
		st.Audio.URL = "api/audio/fm?device=" + st.Device
		st.Audio.MonoURL = "api/audio/live?device=" + st.Device
	}
	pi := uint16(0)
	if st.RDS != nil {
		pi = st.RDS.PICode
	}
	st.Station = h.extra.stationFor(st.FreqHz, pi)
	st.Recording = h.rec.info()
	return st
}

// publishRow sends one row to the FM screen's live waterfalls.
func (h *fmHub) publishRow(lin []float64, freq int64, rx *fm.Receiver, snr float64, c fm.Class) {
	rf := rfView(lin, freq)
	lo, hi := rangeFor(rf.DB, 80)
	row := fmRow{T: time.Now().UnixMilli(), RF: quantise(rf.DB, lo, hi), RFLo: lo, RFHi: hi,
		RSSI: rx.Signal().RSSIdBFS, SNR: math.Round(snr*10) / 10, Stereo: rx.Signal().Stereo, Class: c.Class}
	if m, ok := rx.MPXSpectrum(); ok {
		mlo, mhi := rangeFor(m.DB, 70)
		row.MPX, row.MPXLo, row.MPXHi = quantise(m.DB, mlo, mhi), mlo, mhi
	}
	row.RDSOK = rx.RDS().State().OKPct
	h.rows.publish(row)
}

func (h *fmHub) mpxView() (*fm.MPX, *fmRF) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.mpx, h.rf
}
