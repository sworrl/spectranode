package main

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/sworrl/spectranode/internal/dsp"
	"github.com/sworrl/spectranode/internal/rtltcp"
	"github.com/sworrl/spectranode/internal/sdrpool"
)

// The spectrum hub publishes power spectra from three kinds of source:
//
//	live   its own dongle lease: rtl_tcp IQ at a chosen centre and span,
//	       optionally decimated in Go for sub-100 Hz zoom
//	sweep  rtl_power hops stitched into one row per sweep (24–1766 MHz)
//	follow whatever the scanner on a given dongle is looking at
//
// Browsers subscribe over a WebSocket and pick their own bin count, frame
// rate and dB range; the server reduces bins by maximum so narrow carriers
// survive.

type specMeta struct {
	Source     string  `json:"source"`
	Device     string  `json:"device"`
	CenterHz   int64   `json:"center_hz"`
	StartHz    int64   `json:"start_hz"`
	StopHz     int64   `json:"stop_hz"`
	SampleRate float64 `json:"sample_rate,omitempty"`
	FFT        int     `json:"fft"`
	BinHz      float64 `json:"bin_hz"`
	Window     string  `json:"window"`
	Avg        int     `json:"avg,omitempty"`
}

type specFrame struct {
	meta specMeta
	seq  uint32 // changes whenever meta does
	n    uint64 // frame counter
	t    time.Time
	lin  []float64
	peak []float64

	stOnce sync.Once   // floor, threshold, peak, occupancy (specstats.go),
	st     *frameStats // worked out the first time a viewer asks
}

type specSettings struct {
	Mode     string  `json:"mode"` // live sweep follow stop
	Device   string  `json:"device"`
	CenterHz int64   `json:"center_hz"`
	SpanHz   int64   `json:"span_hz"`
	StartHz  int64   `json:"start_hz"`
	StopHz   int64   `json:"stop_hz"`
	BinHz    int64   `json:"bin_hz"`
	FFT      int     `json:"fft"`
	Window   string  `json:"window"`
	Gain     int     `json:"gain_tenths_db"` // -1 auto
	Avg      int     `json:"avg"`
	Interval float64 `json:"sweep_interval_s"`
}

type specHub struct {
	s *service

	mu       sync.Mutex
	set      specSettings
	running  context.CancelFunc
	err      string
	status   string
	frame    *specFrame
	seq      uint32
	lastMeta specMeta
	clients  int
	notify   chan struct{} // closed and replaced on every new frame
	restart  chan struct{}

	// Per-radio feeds: every spectrum a dongle's own task computes (scanner
	// hops, the voice watch, the live view on it), kept per dongle so each
	// card can show its own radio whatever the global spectrum mode is.
	// Filled only while someone watches that dongle (or "auto").
	devs       map[string]*devFeed
	devClients map[string]int
}

type devFeed struct {
	frame    *specFrame
	seq      uint32
	lastMeta specMeta
}

func newSpecHub(s *service) *specHub {
	return &specHub{s: s, notify: make(chan struct{}), restart: make(chan struct{}, 1), devs: map[string]*devFeed{}, devClients: map[string]int{},
		set: specSettings{Mode: "follow", CenterHz: 100_000_000, SpanHz: 2_400_000, FFT: 8192, Window: dsp.BlackmanHarris,
			Gain: s.cfg.Gain, Avg: 4, StartHz: 24_000_000, StopHz: 1_700_000_000, BinHz: 100_000, Interval: 10}}
}

// publish stores a new frame (copies the arrays) and wakes subscribers.
func (h *specHub) publish(meta specMeta, lin, peak []float64) {
	f := &specFrame{meta: meta, t: time.Now(), lin: append([]float64(nil), lin...)}
	if peak != nil {
		f.peak = append([]float64(nil), peak...)
	}
	h.mu.Lock()
	if meta != h.lastMeta {
		h.seq++
		h.lastMeta = meta
	}
	f.seq = h.seq
	if h.frame != nil {
		f.n = h.frame.n + 1
	}
	h.frame = f
	close(h.notify)
	h.notify = make(chan struct{})
	if meta.Device != "" {
		h.devPublishLocked(meta, f.lin, f.peak)
	}
	h.mu.Unlock()
}

// devPublishLocked stores a frame in a dongle's own feed (h.mu held).
func (h *specHub) devPublishLocked(meta specMeta, lin, peak []float64) {
	if h.devClients[meta.Device] == 0 && h.devClients["auto"] == 0 {
		return
	}
	d := h.devs[meta.Device]
	if d == nil {
		d = &devFeed{}
		h.devs[meta.Device] = d
	}
	if meta != d.lastMeta {
		d.seq++
		d.lastMeta = meta
	}
	f := &specFrame{meta: meta, t: time.Now(), lin: lin, peak: peak, seq: d.seq}
	if d.frame != nil {
		f.n = d.frame.n + 1
	}
	d.frame = f
}

// devFrame picks the frame for a per-radio stream: that dongle's, or for
// "auto" the freshest one, staying on the current dongle while it keeps
// producing (so the picture doesn't flip between radios every frame).
func (h *specHub) devFrame(want string, cur *string) *specFrame {
	h.mu.Lock()
	defer h.mu.Unlock()
	if want != "auto" {
		if d := h.devs[want]; d != nil {
			return d.frame
		}
		return nil
	}
	if d := h.devs[*cur]; d != nil && d.frame != nil && time.Since(d.frame.t) < 3*time.Second {
		return d.frame
	}
	var best *specFrame
	for id, d := range h.devs {
		if d.frame != nil && (best == nil || d.frame.t.After(best.t)) {
			best, *cur = d.frame, id
		}
	}
	return best
}

// tap is called by the scanner with every spectrum it computes; in follow
// mode it becomes the published frame.
func (h *specHub) tap(dev, what string, center int64, rate float64, spec *dsp.Spectrum) {
	peeks.offer(dev, what, center, rate, spec) // radio cards and the Tests screen (fftstats.go)
	echoes.tap(dev, center, rate, spec)        // a strong signal's harmonics, if this dongle happens to be there (echoes.go)
	n := spec.Size()
	h.mu.Lock()
	follow := h.set.Mode == "follow" && (h.set.Device == "" || h.set.Device == dev) && h.clients > 0
	if !follow && (h.devClients[dev] > 0 || h.devClients["auto"] > 0) {
		h.devPublishLocked(specMeta{Source: "radio:" + what, Device: dev, CenterHz: center,
			StartHz: center - int64(rate/2), StopHz: center + int64(rate/2), SampleRate: rate,
			FFT: n, BinHz: rate / float64(n), Window: dsp.BlackmanHarris}, spec.Linear(), spec.PeakLinear())
	}
	h.mu.Unlock()
	if !follow {
		return
	}
	h.publish(specMeta{Source: "follow:" + what, Device: dev, CenterHz: center,
		StartHz: center - int64(rate/2), StopHz: center + int64(rate/2), SampleRate: rate,
		FFT: n, BinHz: rate / float64(n), Window: dsp.BlackmanHarris}, spec.Linear(), spec.PeakLinear())
}

// publishSweepRow shows a duty-cycle mapping sweep in follow mode.
func (h *specHub) publishSweepRow(dev string, start, stop, bin int64, row []float64) {
	h.mu.Lock()
	follow := h.set.Mode == "follow" && (h.set.Device == "" || h.set.Device == dev) && h.clients > 0
	h.mu.Unlock()
	if !follow {
		return
	}
	lin := make([]float64, len(row))
	for i, v := range row {
		if !math.IsNaN(v) {
			lin[i] = math.Pow(10, v/10)
		}
	}
	h.publish(specMeta{Source: "follow:mapping", Device: dev, CenterHz: (start + stop) / 2, StartHz: start, StopHz: stop,
		FFT: len(row), BinHz: float64(bin), Window: "rtl_power"}, lin, nil)
}

func (h *specHub) settings() (specSettings, string, string, int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.set, h.status, h.err, h.clients
}

// tune applies new settings and restarts the source.
func (h *specHub) tune(ns specSettings) error {
	switch ns.Mode {
	case "live", "sweep", "follow", "stop":
	default:
		return fmt.Errorf("mode must be live, sweep, follow or stop")
	}
	if ns.FFT < 256 || ns.FFT > 65536 || ns.FFT&(ns.FFT-1) != 0 {
		return errors.New("fft must be a power of two from 256 to 65536")
	}
	if ns.Window != dsp.Hann && ns.Window != dsp.BlackmanHarris {
		return errors.New("window must be hann or blackman-harris")
	}
	if ns.Mode == "live" && (ns.CenterHz < 24_000_000 || ns.CenterHz > 1_766_000_000 || ns.SpanHz < 1_000 || ns.SpanHz > 2_400_000) {
		return errors.New("live needs centre 24–1766 MHz and span 1 kHz–2.4 MHz")
	}
	if ns.Mode == "sweep" && (ns.StartHz < 24_000_000 || ns.StopHz > 1_740_000_000 || ns.StopHz <= ns.StartHz || ns.BinHz < 1_000 || ns.BinHz > 1_000_000) {
		return errors.New("sweep needs 24–1740 MHz (rtl_power crashes at the tuner's edge) and a bin of 1 kHz–1 MHz")
	}
	if ns.Avg < 1 {
		ns.Avg = 1
	}
	h.mu.Lock()
	h.set = ns
	h.mu.Unlock()
	select {
	case h.restart <- struct{}{}:
	default:
	}
	return nil
}

func (h *specHub) setStatus(st, err string) {
	h.mu.Lock()
	h.status, h.err = st, err
	h.mu.Unlock()
}

// run starts and stops the live/sweep source as settings change.
func (h *specHub) run(ctx context.Context) {
	var cancel context.CancelFunc = func() {}
	for {
		h.mu.Lock()
		set := h.set
		h.mu.Unlock()
		cancel()
		var sctx context.Context
		sctx, cancel = context.WithCancel(ctx)
		switch set.Mode {
		case "live", "sweep":
			go h.source(sctx, set)
		case "follow":
			h.setStatus("following the scanner", "")
		default:
			h.setStatus("stopped", "")
		}
		select {
		case <-ctx.Done():
			cancel()
			return
		case <-h.restart:
		}
	}
}

// source holds a lease for live or sweep mode, retrying while it is needed elsewhere.
func (h *specHub) source(ctx context.Context, set specSettings) {
	for ctx.Err() == nil {
		h.setStatus("waiting for dongle", "")
		if set.Device == "" { // leave dedicated (non-interactive) dongles alone
			for _, d := range h.s.pool.Devices() {
				if h.s.tasks.get(d).Interactive {
					set.Device = d.ID
					break
				}
			}
		}
		lease, err := h.s.pool.AcquireWait(ctx, "spectrum", sdrpool.PrioSpectrum, set.Device)
		if err != nil {
			return
		}
		lctx, cancel := context.WithCancel(ctx)
		go func() {
			select {
			case <-lease.Revoked():
				cancel()
			case <-lctx.Done():
			}
		}()
		if set.Mode == "sweep" {
			err = h.sweep(lctx, lease, set)
		} else {
			err = h.live(lctx, lease, set)
		}
		cancel()
		lease.Release()
		if ctx.Err() != nil {
			return
		}
		msg := "yielded the dongle"
		if err != nil && !errors.Is(err, context.Canceled) {
			msg = err.Error()
		}
		h.setStatus("paused", msg)
		select {
		case <-ctx.Done():
			return
		case <-time.After(3 * time.Second):
		}
	}
}

// liveRate picks a hardware rate for a span: 2.4 MS/s down to 1 MS/s
// directly, below that 256 kS/s decimated in Go by a power of two (the
// span shown is the requested one or a little wider).
func liveRate(span int64) (rate, decim int) {
	if span >= 1_000_000 {
		r := int(span)
		if r > 2_400_000 {
			r = 2_400_000
		}
		return r, 1
	}
	d := 1
	for 256_000/(d*2) >= int(span) && d < 1024 {
		d *= 2
	}
	return 256_000, d
}

// cascade decimates by a power of two in stages of 4 and 2, each with a
// short filter, so a deep zoom costs little more than a shallow one.
type cascade []*dsp.Decimator

func newCascade(d int, fs float64) cascade {
	var c cascade
	for d > 1 {
		m := 4
		if d%4 != 0 {
			m = 2
		}
		c = append(c, dsp.NewDecimator(m, fs/float64(m)*0.45, fs, 8*m+1))
		fs /= float64(m)
		d /= m
	}
	return c
}

func (c cascade) process(in []complex64, out []complex64) []complex64 {
	buf := in
	for i, st := range c {
		if i == len(c)-1 {
			return st.Process(buf, out)
		}
		buf = st.Process(buf, nil)
	}
	return append(out, buf...)
}

func (h *specHub) live(ctx context.Context, lease *sdrpool.Lease, set specSettings) error {
	rate, decim := liveRate(set.SpanHz)
	lo := set.CenterHz
	if decim > 1 {
		lo = set.CenterHz + int64(rate/4) // keep the zoomed span away from the DC spike
	}
	srv, err := rtltcp.Start(ctx, lease.Dev.Arg(), h.s.cfg.PortBase+100+lease.Dev.Index, rate)
	if err != nil {
		return err
	}
	defer srv.Stop()
	conn, err := rtltcp.Dial(ctx, srv.Addr)
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := setup(conn, rate, set.Gain, h.s.ppmFor(lease.Dev)); err != nil {
		return err
	}
	if err := conn.SetFreq(lo); err != nil {
		return err
	}
	conn.Discard(2 * 262144)
	h.setStatus(fmt.Sprintf("live on dongle %s", lease.Dev.ID), "")

	eff := float64(rate) / float64(decim)
	spec := dsp.NewSpectrum(set.FFT, set.Window)
	spec.Alpha = 2 / float64(set.Avg+1)
	var nco *dsp.NCO
	var dec cascade
	if decim > 1 {
		nco = dsp.NewNCO(-float64(rate)/4, float64(rate))
		dec = newCascade(decim, float64(rate))
	}
	meta := specMeta{Source: "live", Device: lease.Dev.ID, CenterHz: set.CenterHz,
		StartHz: set.CenterHz - int64(eff/2), StopHz: set.CenterHz + int64(eff/2), SampleRate: eff,
		FFT: set.FFT, BinHz: eff / float64(set.FFT), Window: set.Window, Avg: set.Avg}
	raw := make([]byte, 16384*2)
	var iq, buf []complex64
	lastPub := time.Time{}
	for ctx.Err() == nil {
		if err := conn.Read(raw); err != nil {
			return err
		}
		noteClip(lease.Dev.ID, raw) // ADC clipping for the chart readout (specstats.go)
		iq = dsp.U8ToIQ(raw, iq[:0])
		if decim > 1 {
			nco.Mix(iq)
			buf = dec.process(iq, buf)
		} else {
			buf = append(buf, iq...)
		}
		for len(buf) >= set.FFT {
			spec.Add(buf[:set.FFT])
			buf = buf[set.FFT:]
		}
		if len(buf) == 0 {
			buf = buf[:0:0]
		}
		if spec.Frames() > 0 && time.Since(lastPub) >= 33*time.Millisecond {
			h.publish(meta, spec.Linear(), spec.PeakLinear())
			lastPub = time.Now()
		}
	}
	return ctx.Err()
}

// sweep runs rtl_power continuously and publishes one row per full sweep.
func (h *specHub) sweep(ctx context.Context, lease *sdrpool.Lease, set specSettings) error {
	args := []string{"-d", lease.Dev.Arg(), "-f", fmt.Sprintf("%d:%d:%d", set.StartHz, set.StopHz, set.BinHz),
		"-i", strconv.FormatFloat(math.Max(10, set.Interval), 'f', 0, 64), "-c", "0.2"}
	if set.Gain >= 0 {
		args = append(args, "-g", strconv.FormatFloat(float64(set.Gain)/10, 'f', 1, 64))
	}
	if p := h.s.ppmFor(lease.Dev); p != 0 {
		args = append(args, "-p", strconv.Itoa(h.s.ppmFor(lease.Dev)))
	}
	args = append(args, "-")
	cmd := exec.CommandContext(ctx, "rtl_power", args...)
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start rtl_power: %w", err)
	}
	defer cmd.Wait()
	h.setStatus(fmt.Sprintf("sweeping %.1f–%.1f MHz on dongle %s", float64(set.StartHz)/1e6, float64(set.StopHz)/1e6, lease.Dev.ID), "")
	nbins := int((set.StopHz - set.StartHz) / set.BinHz)
	row := make([]float64, nbins)
	peak := make([]float64, nbins)
	meta := specMeta{Source: "sweep", Device: lease.Dev.ID, CenterHz: (set.StartHz + set.StopHz) / 2,
		StartHz: set.StartHz, StopHz: set.StopHz, FFT: nbins, BinHz: float64(set.BinHz), Window: "rtl_power"}
	sc := bufio.NewScanner(out)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	var lastLow float64 = -1
	filled := false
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
		if lastLow >= 0 && low < lastLow && filled { // wrapped: a sweep is complete
			h.publish(meta, row, peak)
			filled = false
		}
		lastLow = low
		for i, v := range f[6:] {
			db, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
			if err != nil || math.IsNaN(db) {
				continue
			}
			k := int((low + (float64(i)+0.5)*step - float64(set.StartHz)) / float64(set.BinHz))
			if k < 0 || k >= nbins {
				continue
			}
			p := math.Pow(10, db/10)
			row[k] = p
			if p > peak[k] {
				peak[k] = p
			}
			filled = true
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return errors.New("rtl_power stopped")
}

// ---------------------------------------------------------------- WebSocket

var upgrader = websocket.Upgrader{
	ReadBufferSize: 1024, WriteBufferSize: 64 << 10,
	// The console is served from another host name (the hub), so accept any
	// origin; this API is LAN-only like the rest of the node.
	CheckOrigin: func(*http.Request) bool { return true },
}

// header is the first message and is re-sent whenever the source changes.
type wsHeader struct {
	Type string `json:"type"` // "header"
	specMeta
	Seq   uint32  `json:"seq"`
	Bins  int     `json:"bins"`
	DBMin float64 `json:"db_min"`
	DBMax float64 `json:"db_max"`
	FPS   float64 `json:"fps"`
	Peak  bool    `json:"peak"`
}

func qf(r *http.Request, k string, def float64) float64 {
	if v, err := strconv.ParseFloat(r.URL.Query().Get(k), 64); err == nil {
		return v
	}
	return def
}

func (h *specHub) serveWS(w http.ResponseWriter, r *http.Request) {
	bins := int(qf(r, "bins", 2048))
	fps := qf(r, "fps", 20)
	dbMin, dbMax := qf(r, "db_min", -110), qf(r, "db_max", -20)
	wantPeak := r.URL.Query().Get("peak") == "1"
	dev := r.URL.Query().Get("device") // "", a dongle id, or "auto" (per-radio feed)
	autoCur, lastDev := "", ""
	if bins < 64 || bins > 65536 || fps <= 0 || fps > 60 || dbMax <= dbMin {
		http.Error(w, "bins 64–65536, fps 0–60, db_max > db_min", http.StatusBadRequest)
		return
	}
	c, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer c.Close()
	h.mu.Lock()
	if dev != "" {
		h.devClients[dev]++
	} else {
		h.clients++
	}
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		if dev != "" {
			h.devClients[dev]--
		} else {
			h.clients--
		}
		h.mu.Unlock()
	}()

	// Reader: lets the client change bins/fps/db range live with a JSON
	// text message {"bins":..,"fps":..,"db_min":..,"db_max":..,"peak":bool}.
	type opts struct {
		Bins  *int     `json:"bins"`
		FPS   *float64 `json:"fps"`
		DBMin *float64 `json:"db_min"`
		DBMax *float64 `json:"db_max"`
		Peak  *bool    `json:"peak"`
	}
	upd := make(chan opts, 4)
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		for {
			_, msg, err := c.ReadMessage()
			if err != nil {
				return
			}
			var o opts
			if json.Unmarshal(msg, &o) == nil {
				upd <- o
			}
		}
	}()

	var sentSeq uint32
	var sentN, statsN uint64
	var statsT time.Time
	forceHeader := true
	out := make([]float64, bins)
	pkt := make([]byte, 16+bins)
	tick := time.NewTicker(time.Duration(float64(time.Second) / fps))
	defer tick.Stop()
	quant := func(dst []byte, db []float64) {
		scale := 255 / (dbMax - dbMin)
		for i, v := range db {
			q := (v - dbMin) * scale
			if q < 0 {
				q = 0
			} else if q > 255 {
				q = 255
			}
			dst[i] = byte(q + 0.5)
		}
	}
	send := func(kind byte, lin []float64, f *specFrame) error {
		dsp.DecimateMaxDB(lin, out)
		pkt[0] = kind
		pkt[1], pkt[2], pkt[3] = 0, 0, 0
		binary.LittleEndian.PutUint32(pkt[4:], f.seq)
		binary.LittleEndian.PutUint64(pkt[8:], uint64(f.t.UnixMilli()))
		quant(pkt[16:], out)
		c.SetWriteDeadline(time.Now().Add(5 * time.Second))
		return c.WriteMessage(websocket.BinaryMessage, pkt)
	}
	for {
		select {
		case <-closed:
			return
		case o := <-upd:
			if o.Bins != nil && *o.Bins >= 64 && *o.Bins <= 65536 {
				bins = *o.Bins
				out, pkt = make([]float64, bins), make([]byte, 16+bins)
			}
			if o.FPS != nil && *o.FPS > 0 && *o.FPS <= 60 {
				fps = *o.FPS
				tick.Reset(time.Duration(float64(time.Second) / fps))
			}
			if o.DBMin != nil && o.DBMax != nil && *o.DBMax > *o.DBMin {
				dbMin, dbMax = *o.DBMin, *o.DBMax
			}
			if o.Peak != nil {
				wantPeak = *o.Peak
			}
			forceHeader = true
		case <-tick.C:
			var f *specFrame
			if dev != "" {
				f = h.devFrame(dev, &autoCur)
				if dev == "auto" && autoCur != lastDev { // switched radios: new header
					lastDev, forceHeader = autoCur, true
				}
			} else {
				h.mu.Lock()
				f = h.frame
				h.mu.Unlock()
			}
			if f == nil || (f.n == sentN && f.seq == sentSeq && !forceHeader) {
				continue
			}
			if f.seq != sentSeq || forceHeader {
				hdr := wsHeader{Type: "header", specMeta: f.meta, Seq: f.seq, Bins: bins, DBMin: dbMin, DBMax: dbMax, FPS: fps, Peak: wantPeak}
				c.SetWriteDeadline(time.Now().Add(5 * time.Second))
				if err := c.WriteJSON(hdr); err != nil {
					return
				}
				sentSeq, forceHeader = f.seq, false
				statsT = time.Time{}
			}
			if err := send(0, f.lin, f); err != nil {
				return
			}
			if wantPeak && f.peak != nil {
				if err := send(1, f.peak, f); err != nil {
					return
				}
			}
			// the chart overlay's numbers, twice a second at most and only
			// for a new frame (a sweep's per-bin floor goes once per sweep)
			if f.n != statsN && time.Since(statsT) >= 500*time.Millisecond {
				st := h.stats(f).forBins(bins, f.t)
				c.SetWriteDeadline(time.Now().Add(5 * time.Second))
				if err := c.WriteJSON(st); err != nil {
					return
				}
				statsN, statsT = f.n, time.Now()
			}
			sentN = f.n
		}
	}
}
