package main

// Weather alerts off the air. Every block of NOAA Weather Radio audio the
// scanner demodulates (the weather listen, the alert watch, a hold, the
// live audio) also goes through the SAME decoder (internal/same): the
// three header bursts, the 1050 Hz alarm tone and the NNNN end of message.
// multimon-ng's EAS decoder hears the same audio as a cross-check. A
// header becomes an alert: placed against the station's county and its
// neighbours, pushed to the console and to MQTT spectranode/weather/alert
// (public broadcast data, nothing about us in it), and the voice message
// that follows is recorded and transcribed as the alert's text. It ends on
// NNNN or when its valid time runs out. The tone alone, with no header
// decoded, is an "alarm tone heard" alert with lower confidence.
//
// Stored NWR clips are run through the decoder once (backfill), so the
// decoder is checked against everything already recorded.
//
//	GET  /api/weather/alerts            alerts, counties, watch state, backfill, next weekly test
//	PUT  /api/weather/alerts/config     {neighbour_km, extra, exclude} (LAN only)

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/sworrl/spectranode/internal/env"
	"github.com/sworrl/spectranode/internal/freqdb"
	"github.com/sworrl/spectranode/internal/lossless"
	"github.com/sworrl/spectranode/internal/same"
)

// WxAlert is one alert heard on the air.
type WxAlert struct {
	ID          string          `json:"id"`
	Kind        string          `json:"kind"` // same (a header) or tone (the alarm tone alone)
	Event       string          `json:"event,omitempty"`
	EventName   string          `json:"event_name"`
	Level       string          `json:"level"` // warning watch statement emergency advisory test admin unknown
	Originator  string          `json:"originator,omitempty"`
	OrigName    string          `json:"originator_name,omitempty"`
	Locations   []same.Location `json:"locations,omitempty"`
	Areas       string          `json:"areas,omitempty"`
	Relevance   string          `json:"relevance"` // here, nearby, elsewhere, unknown
	Issued      *time.Time      `json:"issued,omitempty"`
	Expires     *time.Time      `json:"expires,omitempty"`
	ValidMin    int             `json:"valid_min,omitempty"`
	Station     string          `json:"station,omitempty"` // the sender's identifier from the header
	Raw         string          `json:"raw,omitempty"`
	Bursts      []string        `json:"bursts,omitempty"`
	Confidence  string          `json:"confidence"` // high medium low
	Corrected   int             `json:"corrected,omitempty"`
	Decoders    []string        `json:"decoders"`             // ours, multimon-ng
	Crosscheck  string          `json:"crosscheck,omitempty"` // what multimon-ng made of the same audio
	ToneS       float64         `json:"tone_s,omitempty"`
	FreqHz      int64           `json:"freq_hz"`
	Transmitter string          `json:"transmitter,omitempty"` // the NWR station we heard it on
	Device      string          `json:"device,omitempty"`
	Heard       time.Time       `json:"heard"`
	LastHeard   time.Time       `json:"last_heard"`
	Times       int             `json:"times_heard"`
	Status      string          `json:"status"` // active, ended, expired
	EndedAt     *time.Time      `json:"ended_at,omitempty"`
	EndReason   string          `json:"end_reason,omitempty"`
	VoiceHit    string          `json:"voice_hit,omitempty"` // the recorded message (a hit)
	VoiceStatus string          `json:"voice_status,omitempty"`
	VoiceText   string          `json:"voice_text,omitempty"`
	Test        bool            `json:"test,omitempty"`
	Quiet       bool            `json:"quiet,omitempty"`  // listed only: a test, or not for our area
	Source      string          `json:"source"`           // live, recording
	Clip        string          `json:"clip,omitempty"`   // recording: the clip it was found in
	Note        string          `json:"note,omitempty"`
}

type alertCfg struct {
	NeighbourKm float64  `json:"neighbour_km"`      // counties whose centre is this close count as neighbours
	Extra       []string `json:"extra,omitempty"`   // more counties (SSCCC) to treat as neighbours
	Exclude     []string `json:"exclude,omitempty"` // counties to leave out
}

type sameStream struct {
	dev      string
	c        channel
	dec      *same.Decoder
	last     time.Time
	snr      float64
	rec      *clip
	recAlert string
	recStart time.Time
	mm       *mmProc
	rs       *same.Linear
	rsBuf    []float32
	pcm      []byte
	since    time.Time
	source   string
}

type alertHub struct {
	s       *service
	mu      sync.Mutex
	streams map[string]*sameStream
	alerts  []*WxAlert
	cfg     alertCfg
	dir     string
	mmPath  string
	stats   backfillStats
	lastDec time.Time // last event of any kind, for "decoder heard something"
	notify  func()    // escalation re-check (ladder.go)
}

type backfillStats struct {
	Done        map[string]bool `json:"done"`
	Clips       int             `json:"clips"`
	AudioS      float64         `json:"audio_s"`
	Headers     int             `json:"headers"`
	Tones       int             `json:"tones"`
	EOMs        int             `json:"eoms"`
	Unreadable  int             `json:"unreadable"`
	MMHeaders   int             `json:"multimon_headers"`
	MMChecked   int             `json:"multimon_clips"`
	Disagree    int             `json:"disagree"`
	LastRun     time.Time       `json:"last_run"`
	Running     bool            `json:"running"`
	Errors      int             `json:"errors"`
	LiveAudioS  float64         `json:"live_audio_s"` // NOAA audio decoded live since start
	LiveHeaders int             `json:"live_headers"`
}

func newAlertHub(s *service) *alertHub {
	a := &alertHub{s: s, streams: map[string]*sameStream{}, dir: filepath.Join(s.cfg.DataDir, "scanner", "wx"),
		cfg: alertCfg{NeighbourKm: 45}}
	a.stats.Done = map[string]bool{}
	if p, err := exec.LookPath("multimon-ng"); err == nil && envBool("SAME_MULTIMON", true) {
		a.mmPath = p
	}
	if b, err := os.ReadFile(filepath.Join(a.dir, "alerts.json")); err == nil {
		json.Unmarshal(b, &a.alerts)
	}
	if b, err := os.ReadFile(filepath.Join(a.dir, "alerts-config.json")); err == nil {
		json.Unmarshal(b, &a.cfg)
	}
	if b, err := os.ReadFile(filepath.Join(a.dir, "same-backfill.json")); err == nil {
		json.Unmarshal(b, &a.stats)
		if a.stats.Done == nil {
			a.stats.Done = map[string]bool{}
		}
	}
	a.stats.Running, a.stats.LiveAudioS, a.stats.LiveHeaders = false, 0, 0
	return a
}

// ---------------------------------------------------------------- live audio

// feed takes one block of demodulated NWR audio (16 kHz) from a dongle.
func (a *alertHub) feed(dev string, c channel, af []float32, snr float64, source string) {
	if a == nil || len(af) == 0 {
		return
	}
	now := time.Now()
	t0 := now.Add(-time.Duration(float64(len(af)) / audioRate * float64(time.Second)))
	var done []finishJob
	a.mu.Lock()
	st := a.streams[dev]
	if st != nil && st.c.FreqHz != c.FreqHz {
		done = append(done, a.closeStreamLocked(st, "retuned")...)
		st = nil
	}
	if st == nil {
		st = &sameStream{dev: dev, c: c, dec: same.NewDecoder(audioRate), since: now, source: source}
		if a.mmPath != "" {
			st.mm = a.startMultimon(dev, c)
			st.rs = same.NewLinear(audioRate, 22050)
		}
		a.streams[dev] = st
	}
	st.last, st.snr, st.source = now, snr, source
	evs := st.dec.Feed(af, t0)
	a.stats.LiveAudioS += float64(len(af)) / audioRate
	if st.mm != nil {
		st.rsBuf = st.rs.Process(af, st.rsBuf[:0])
		st.pcm = same.S16(st.rsBuf, st.pcm[:0])
		st.mm.write(st.pcm)
	}
	if st.rec != nil && !st.dec.ToneOn() {
		st.rec.write(af)
		if now.Sub(st.recStart) > 4*time.Minute {
			done = append(done, a.stopRecLocked(st, "four-minute cap"))
		}
	}
	for _, ev := range evs {
		done = append(done, a.onEventLocked(st, ev, "live", nil)...)
	}
	a.mu.Unlock()
	a.finishAll(done)
}

// finishJob is a recorded message to file as a hit, outside the lock.
type finishJob struct {
	rec    *clip
	dev    string
	c      channel
	snr    float64
	reason string
	alert  string
}

func (a *alertHub) finishAll(js []finishJob) {
	for _, j := range js {
		if j.rec == nil {
			continue
		}
		id := j.alert
		a.s.scan.finish(j.rec, listenOpts{source: "alert", forceRec: true, transcribe: true, onHit: func(hid string) {
			a.mu.Lock()
			if al := a.findLocked(id); al != nil {
				al.VoiceHit, al.VoiceStatus = hid, "transcribing"
			}
			a.mu.Unlock()
		}}, j.dev, j.c, j.snr, j.snr, j.reason, true, true)
		a.mu.Lock()
		al := a.findLocked(id)
		if al != nil && al.VoiceHit == "" {
			al.VoiceStatus = "too short to keep"
		}
		var cp WxAlert
		if al != nil {
			cp = *al
		}
		a.saveLocked()
		a.mu.Unlock()
		if al != nil {
			a.publish(cp)
		}
	}
}

// onEventLocked turns a decoder event into an alert, or updates one.
// clip is set for a recording being backfilled.
func (a *alertHub) onEventLocked(st *sameStream, ev same.Event, source string, clip *Hit) []finishJob {
	var done []finishJob
	a.lastDec = time.Now()
	switch ev.Kind {
	case "header":
		if ev.Header == nil {
			a.stats.Unreadable++
			a.s.log.Info("SAME header unreadable", "freq_mhz", float64(st.c.FreqHz)/1e6, "err", ev.Err, "bursts", len(ev.Bursts))
			return nil
		}
		if source == "live" {
			a.stats.LiveHeaders++
		}
		al, fresh := a.headerAlertLocked(st, ev, source, clip)
		if fresh && source == "live" && st.rec == nil {
			a.startRecLocked(st, al)
		}
		a.later(al.ID, fresh)
	case "tone":
		var al *WxAlert
		for i := len(a.alerts) - 1; i >= 0; i-- {
			x := a.alerts[i]
			if x.FreqHz == st.c.FreqHz && x.Kind == "same" && ev.Start.Sub(x.LastHeard) < 2*time.Minute && ev.Start.After(x.Heard.Add(-time.Second)) {
				al = x
				break
			}
		}
		if al != nil {
			al.ToneS = ev.ToneS
			break
		}
		al = &WxAlert{ID: alertID(ev.Start, st.c.FreqHz, "tone"), Kind: "tone", EventName: "Alarm tone heard", Level: "unknown",
			Relevance: "unknown", Confidence: "low", Decoders: []string{"ours"}, ToneS: ev.ToneS, Status: "active",
			Heard: ev.Start, LastHeard: ev.Start, Times: 1, Source: source,
			Note: fmt.Sprintf("The 1050 Hz warning alarm tone sounded for %.0f s with no SAME header decoded before it: an alert went out from this transmitter but which one, and for where, wasn't heard. The message after the tone says.", ev.ToneS)}
		a.placeLocked(al, st)
		if clip != nil {
			a.fromClip(al, clip)
		}
		a.alerts = append(a.alerts, al)
		if source == "live" && st.rec == nil {
			a.startRecLocked(st, al)
		}
		a.s.log.Warn("weather alarm tone heard", "freq_mhz", float64(st.c.FreqHz)/1e6, "seconds", ev.ToneS, "source", source)
		a.later(al.ID, true)
	case "eom":
		for i := len(a.alerts) - 1; i >= 0; i-- {
			x := a.alerts[i]
			if x.FreqHz == st.c.FreqHz && x.Status == "active" && ev.Start.Sub(x.LastHeard) < 15*time.Minute && ev.Start.After(x.Heard) {
				t := ev.Start
				x.Status, x.EndedAt, x.EndReason = "ended", &t, "end of message (NNNN) heard"
				a.later(x.ID, false)
				break
			}
		}
		if st.rec != nil {
			done = append(done, a.stopRecLocked(st, "end of message"))
		}
		a.s.log.Info("SAME end of message", "freq_mhz", float64(st.c.FreqHz)/1e6, "source", source)
	}
	a.saveLocked()
	return done
}

// headerAlertLocked files a decoded header: a new alert, or one heard again.
func (a *alertHub) headerAlertLocked(st *sameStream, ev same.Event, source string, clip *Hit) (*WxAlert, bool) {
	h := ev.Header
	for i := len(a.alerts) - 1; i >= 0; i-- {
		x := a.alerts[i]
		if x.Raw == h.Raw && ev.Start.Sub(x.Heard) < 12*time.Hour && ev.Start.Sub(x.Heard) > -12*time.Hour {
			x.Times++
			if ev.Start.After(x.LastHeard) {
				x.LastHeard = ev.Start
			}
			if !slices.Contains(x.Decoders, "ours") {
				x.Decoders = append(x.Decoders, "ours")
				x.Crosscheck = "multimon-ng decoded it first; ours agrees"
			}
			if confRank(ev.Confidence) > confRank(x.Confidence) {
				x.Confidence, x.Bursts, x.Corrected = ev.Confidence, ev.Bursts, ev.Corrected
			}
			return x, false
		}
	}
	al := alertFromHeader(*h, ev.Start)
	al.ID = alertID(ev.Start, st.c.FreqHz, h.Event)
	al.Bursts, al.Confidence, al.Corrected, al.Decoders, al.Source = ev.Bursts, ev.Confidence, ev.Corrected, []string{"ours"}, source
	a.placeLocked(al, st)
	if clip != nil {
		a.fromClip(al, clip)
	}
	if al.Expires != nil && time.Now().After(*al.Expires) {
		t := *al.Expires
		al.Status, al.EndedAt, al.EndReason = "expired", &t, "valid time ran out"
	}
	a.alerts = append(a.alerts, al)
	if len(a.alerts) > 500 {
		a.alerts = a.alerts[len(a.alerts)-500:]
	}
	a.s.log.Warn("SAME alert", "event", al.EventName, "areas", al.Areas, "relevance", al.Relevance, "confidence", al.Confidence,
		"raw", al.Raw, "source", source)
	return al, true
}

func confRank(c string) int { return map[string]int{"low": 1, "medium": 2, "high": 3}[c] }

func alertID(t time.Time, f int64, ev string) string {
	return t.UTC().Format("20060102T150405Z") + "-" + fmt.Sprint(f) + "-" + strings.ToLower(ev)
}

func alertFromHeader(h same.Header, heard time.Time) *WxAlert {
	issued, exp := h.Issued, h.Expires
	al := &WxAlert{Kind: "same", Event: h.Event, EventName: h.EventName, Level: h.Level, Originator: h.Originator, OrigName: h.OriginatorName,
		Locations: h.Locations, Issued: &issued, Expires: &exp, ValidMin: int(time.Duration(h.ValidFor) / time.Minute), Station: h.Station,
		Raw: h.Raw, Status: "active", Heard: heard, LastHeard: heard, Times: 1, Test: h.Test()}
	var names []string
	for _, l := range h.Locations {
		names = append(names, l.Name)
	}
	al.Areas = strings.Join(names, "; ")
	return al
}

// placeLocked sets the transmitter and whether the alert is for us.
func (a *alertHub) placeLocked(al *WxAlert, st *sameStream) {
	al.FreqHz, al.Device, al.Transmitter = st.c.FreqHz, st.dev, st.c.Name
	if al.Kind == "same" {
		home, near := a.countiesLocked()
		al.Relevance = "elsewhere"
		for _, l := range al.Locations {
			if l.Matches(home.FIPS) {
				al.Relevance = "here"
				break
			}
			for _, n := range near {
				if l.Matches(n.FIPS) {
					al.Relevance = "nearby"
				}
			}
		}
	}
	al.Quiet = al.Test || al.Level == "admin" || al.Relevance == "elsewhere"
}

func (a *alertHub) fromClip(al *WxAlert, h *Hit) {
	al.Clip, al.VoiceHit = h.ID, h.ID
	if h.Transcript != "" {
		al.VoiceText, al.VoiceStatus = h.Transcript, "from the recording it was found in"
	}
}

// countiesLocked: the county we're in and its neighbours.
func (a *alertHub) countiesLocked() (same.CountyInfo, []same.CountyInfo) {
	lat, lon := a.s.position()
	cs := same.Nearby(lat, lon, a.cfg.NeighbourKm)
	if len(cs) == 0 {
		return same.CountyInfo{}, nil
	}
	home := cs[0]
	var near []same.CountyInfo
	for _, c := range cs[1:] {
		if !slices.Contains(a.cfg.Exclude, c.FIPS) {
			near = append(near, c)
		}
	}
	for _, f := range a.cfg.Extra {
		if c, ok := same.County(f); ok && !slices.ContainsFunc(near, func(x same.CountyInfo) bool { return x.FIPS == f }) {
			near = append(near, c)
		}
	}
	return home, near
}

func (a *alertHub) startRecLocked(st *sameStream, al *WxAlert) {
	cl, err := a.s.scan.newClip(st.c, st.dev, time.Now())
	if err != nil {
		a.s.log.Warn("alert recording", "err", err)
		return
	}
	st.rec, st.recAlert, st.recStart = cl, al.ID, time.Now()
	al.VoiceStatus = "recording"
}

func (a *alertHub) stopRecLocked(st *sameStream, why string) finishJob {
	j := finishJob{rec: st.rec, dev: st.dev, c: st.c, snr: st.snr, reason: why, alert: st.recAlert}
	st.rec, st.recAlert = nil, ""
	return j
}

func (a *alertHub) closeStreamLocked(st *sameStream, why string) []finishJob {
	var done []finishJob
	for _, ev := range st.dec.Flush() {
		done = append(done, a.onEventLocked(st, ev, "live", nil)...)
	}
	if st.rec != nil {
		done = append(done, a.stopRecLocked(st, "listen ended ("+why+")"))
	}
	if st.mm != nil {
		st.mm.close()
	}
	delete(a.streams, st.dev)
	return done
}

func (a *alertHub) findLocked(id string) *WxAlert {
	for i := len(a.alerts) - 1; i >= 0; i-- {
		if a.alerts[i].ID == id {
			return a.alerts[i]
		}
	}
	return nil
}

// later publishes an alert (after the lock is let go), re-checks the
// escalation, and half a minute on notes whether multimon-ng agreed.
func (a *alertHub) later(id string, fresh bool) {
	go func() {
		a.mu.Lock()
		al := a.findLocked(id)
		var cp WxAlert
		if al != nil {
			cp = *al
		}
		a.mu.Unlock()
		if al != nil {
			a.publish(cp)
		}
		if a.notify != nil {
			a.notify()
		}
	}()
	if fresh && a.mmPath != "" {
		time.AfterFunc(30*time.Second, func() {
			a.mu.Lock()
			defer a.mu.Unlock()
			if al := a.findLocked(id); al != nil && al.Source == "live" && al.Kind == "same" && al.Crosscheck == "" {
				al.Crosscheck = "multimon-ng decoded nothing from the same audio"
				a.saveLocked()
			}
		})
	}
}

func (a *alertHub) publish(al WxAlert) {
	if a.s.bus == nil || al.Source != "live" {
		return // backfilled finds are history, not news
	}
	prefix := strings.Trim(env.String("MQTT_TOPIC_PREFIX", "spectranode"), "/")
	al.Bursts = nil
	a.s.bus.PublishJSON(prefix+"/weather/alert", false, al)
}

// onTranscript attaches a recorded message's transcript to its alert.
func (a *alertHub) onTranscript(h Hit) {
	if h.Source != "alert" {
		return
	}
	a.mu.Lock()
	var cp *WxAlert
	for i := len(a.alerts) - 1; i >= 0; i-- {
		if al := a.alerts[i]; al.VoiceHit == h.ID {
			al.VoiceText, al.VoiceStatus = h.Transcript, "transcribed"
			c := *al
			cp = &c
			break
		}
	}
	if cp != nil {
		a.saveLocked()
	}
	a.mu.Unlock()
	if cp != nil {
		a.publish(*cp)
		if a.notify != nil {
			a.notify()
		}
	}
}

// run closes streams that stopped (the listen ended), expires alerts
// past their valid time, and backfills stored clips once.
func (a *alertHub) run(ctx context.Context) {
	go func() {
		select {
		case <-ctx.Done():
			return
		case <-time.After(3 * time.Minute):
		}
		a.backfill(ctx)
	}()
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		now := time.Now()
		var done []finishJob
		changed := []string{}
		a.mu.Lock()
		for _, st := range a.streams {
			// a weather listen restarts every two minutes; a gap that short
			// is the same listen
			if now.Sub(st.last) > 6*time.Second {
				done = append(done, a.closeStreamLocked(st, "listen ended")...)
			}
		}
		for _, al := range a.alerts {
			if al.Status != "active" {
				continue
			}
			switch {
			case al.Expires != nil && now.After(*al.Expires):
				t := *al.Expires
				al.Status, al.EndedAt, al.EndReason = "expired", &t, "valid time ran out"
				changed = append(changed, al.ID)
			case al.Kind == "tone" && now.Sub(al.Heard) > time.Hour:
				t := al.Heard.Add(time.Hour)
				al.Status, al.EndedAt, al.EndReason = "expired", &t, "an hour after the tone"
				changed = append(changed, al.ID)
			}
		}
		if len(changed) > 0 {
			a.saveLocked()
		}
		a.mu.Unlock()
		a.finishAll(done)
		for _, id := range changed {
			a.later(id, false)
		}
	}
}

func (a *alertHub) saveLocked() {
	b, err := json.Marshal(a.alerts)
	if err != nil {
		return
	}
	os.MkdirAll(a.dir, 0o755)
	tmp := filepath.Join(a.dir, "alerts.json.tmp")
	if os.WriteFile(tmp, b, 0o644) == nil {
		os.Rename(tmp, filepath.Join(a.dir, "alerts.json"))
	}
}

// active lists alerts in force that matter here (not tests, not for
// counties far away), newest first.
func (a *alertHub) active() []WxAlert {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []WxAlert
	for i := len(a.alerts) - 1; i >= 0; i-- {
		if al := a.alerts[i]; al.Status == "active" {
			out = append(out, *al)
		}
	}
	return out
}

// watching says which dongle is decoding NWR audio now.
func (a *alertHub) watching() []map[string]any {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := []map[string]any{}
	for _, st := range a.streams {
		out = append(out, map[string]any{"device": st.dev, "freq_hz": st.c.FreqHz, "station": st.c.Name, "since": st.since,
			"source": st.source, "multimon": st.mm != nil, "recording": st.rec != nil, "tone_now": st.dec.ToneOn()})
	}
	return out
}

// ---------------------------------------------------------------- multimon-ng

type mmProc struct {
	cmd  *exec.Cmd
	in   io.WriteCloser
	q    chan []byte
	once sync.Once
	mu   sync.Mutex
	shut bool
}

func (a *alertHub) startMultimon(dev string, c channel) *mmProc {
	cmd := exec.Command(a.mmPath, "-q", "-c", "-a", "EAS", "-t", "raw", "-")
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil
	}
	if err := cmd.Start(); err != nil {
		a.s.log.Warn("multimon-ng", "err", err)
		return nil
	}
	m := &mmProc{cmd: cmd, in: in, q: make(chan []byte, 64)}
	go func() {
		for b := range m.q {
			if _, err := in.Write(b); err != nil {
				for range m.q {
				}
				return
			}
		}
	}()
	go func() {
		sc := bufio.NewScanner(out)
		for sc.Scan() {
			if l := strings.TrimSpace(sc.Text()); strings.HasPrefix(l, "EAS: ") {
				a.onMultimon(dev, c, strings.TrimPrefix(l, "EAS: "), time.Now())
			}
		}
		cmd.Wait()
	}()
	return m
}

func (m *mmProc) write(b []byte) {
	if m == nil {
		return
	}
	cp := append([]byte(nil), b...)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.shut {
		return
	}
	select {
	case m.q <- cp:
	default:
	}
}

func (m *mmProc) close() {
	if m == nil {
		return
	}
	m.once.Do(func() {
		m.mu.Lock()
		m.shut = true
		close(m.q)
		m.mu.Unlock()
		m.in.Close()
		go func() {
			time.Sleep(3 * time.Second)
			if m.cmd.ProcessState == nil && m.cmd.Process != nil {
				m.cmd.Process.Kill()
			}
		}()
	})
}

// onMultimon compares multimon-ng's reading of a header with ours. One we
// missed becomes a low-confidence alert, but only if it parses and reads
// as a real alert: multimon-ng prints wrong headers from noisy audio.
func (a *alertHub) onMultimon(dev string, c channel, raw string, at time.Time) {
	if strings.HasPrefix(raw, "NNNN") {
		return
	}
	match := func() (*WxAlert, bool) {
		for i := len(a.alerts) - 1; i >= 0; i-- {
			x := a.alerts[i]
			if x.FreqHz != c.FreqHz || at.Sub(x.Heard) > 90*time.Second || x.Heard.Sub(at) > 30*time.Second {
				continue
			}
			return x, x.Raw == raw
		}
		return nil, false
	}
	a.mu.Lock()
	if x, eq := match(); x != nil {
		if eq {
			x.Crosscheck = "multimon-ng decoded the same header"
		} else if x.Crosscheck == "" {
			x.Crosscheck = "multimon-ng read it differently: " + raw
		}
		if !slices.Contains(x.Decoders, "multimon-ng") {
			x.Decoders = append(x.Decoders, "multimon-ng")
		}
		a.saveLocked()
		a.mu.Unlock()
		return
	}
	a.mu.Unlock()
	// give ours ten seconds (it reports after the third burst)
	time.AfterFunc(10*time.Second, func() {
		a.mu.Lock()
		if x, _ := match(); x != nil {
			if x.Crosscheck == "" {
				x.Crosscheck = "multimon-ng read: " + raw
			}
			a.mu.Unlock()
			return
		}
		h, err := same.Parse(raw, at)
		if err == nil {
			err = h.Plausible(at)
		}
		if err != nil {
			a.mu.Unlock()
			a.s.log.Info("multimon-ng header not believed", "raw", raw, "err", err)
			return
		}
		st := &sameStream{dev: dev, c: c}
		al := alertFromHeader(h, at)
		al.ID = alertID(at, c.FreqHz, h.Event)
		al.Confidence, al.Decoders, al.Source = "low", []string{"multimon-ng"}, "live"
		al.Crosscheck = "only multimon-ng decoded this one"
		a.placeLocked(al, st)
		a.alerts = append(a.alerts, al)
		a.saveLocked()
		a.mu.Unlock()
		a.s.log.Warn("SAME alert (multimon-ng only)", "event", al.EventName, "raw", raw)
		a.later(al.ID, false)
	})
}

// ---------------------------------------------------------------- backfill

// backfill runs the decoder over every stored NWR clip not yet checked.
// Real headers turn up only if a test or an alert aired while recording.
func (a *alertHub) backfill(ctx context.Context) {
	hits := a.s.hits.list(0, time.Time{})
	sort.Slice(hits, func(i, j int) bool { return hits[i].Start.Before(hits[j].Start) })
	a.mu.Lock()
	a.stats.Running = true
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		a.stats.Running, a.stats.LastRun = false, time.Now()
		a.saveStatsLocked()
		a.mu.Unlock()
	}()
	n := 0
	for _, h := range hits {
		if ctx.Err() != nil {
			return
		}
		if h.Category != freqdb.CatNWR || h.Audio == "" || h.Source == "alert" {
			continue
		}
		a.mu.Lock()
		done := a.stats.Done[h.ID]
		a.mu.Unlock()
		if done {
			continue
		}
		err := a.scanClip(ctx, h)
		a.mu.Lock()
		if err != nil {
			a.stats.Errors++
			if !errors.Is(err, os.ErrNotExist) {
				a.s.log.Info("SAME backfill", "clip", h.ID, "err", err)
			}
		}
		a.stats.Done[h.ID] = true
		if n++; n%20 == 0 {
			a.saveStatsLocked()
		}
		a.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-time.After(150 * time.Millisecond):
		}
	}
	a.mu.Lock()
	a.s.log.Info("SAME backfill done", "clips", a.stats.Clips, "hours", math.Round(a.stats.AudioS/360)/10, "headers", a.stats.Headers,
		"tones", a.stats.Tones, "eom", a.stats.EOMs, "multimon_headers", a.stats.MMHeaders)
	a.mu.Unlock()
}

func (a *alertHub) saveStatsLocked() {
	b, _ := json.Marshal(a.stats)
	os.MkdirAll(a.dir, 0o755)
	os.WriteFile(filepath.Join(a.dir, "same-backfill.json"), b, 0o644)
}

// scanClip decodes one stored clip, and has multimon-ng read it too.
func (a *alertHub) scanClip(ctx context.Context, h Hit) error {
	r, err := lossless.OpenAudio(ctx, filepath.Join(a.s.cfg.DataDir, "scanner", "audio", h.Audio))
	if err != nil {
		return err
	}
	defer r.Close()
	b, err := io.ReadAll(io.LimitReader(r, 64<<20))
	if err != nil {
		return err
	}
	if len(b) < 44 || string(b[:4]) != "RIFF" {
		return errors.New("not a WAV")
	}
	fs := int(binary.LittleEndian.Uint32(b[24:28]))
	pcm := b[44:]
	x := make([]float32, len(pcm)/2)
	for i := range x {
		x[i] = float32(int16(binary.LittleEndian.Uint16(pcm[2*i:]))) / 32768 / 0.6 // clips are written at 0.6 gain
	}
	dec := same.NewDecoder(fs)
	evs := dec.Feed(x, h.Start)
	evs = append(evs, dec.Flush()...)
	st := &sameStream{dev: h.Device, c: channel{FreqHz: h.FreqHz, Name: h.Name, Category: h.Category, Mode: h.Mode}}
	var mmHeaders []string
	if a.mmPath != "" && fs == audioRate {
		cmd := exec.CommandContext(ctx, "nice", "-n", "19", a.mmPath, "-q", "-c", "-a", "EAS", "-t", "raw", "-")
		cmd.Stdin = strings.NewReader(string(same.S16(same.NewLinear(fs, 22050).Process(x, nil), nil)))
		if out, err := cmd.Output(); err == nil {
			for _, l := range strings.Split(string(out), "\n") {
				if l = strings.TrimSpace(l); strings.HasPrefix(l, "EAS: ZCZC") {
					mmHeaders = append(mmHeaders, strings.TrimPrefix(l, "EAS: "))
				}
			}
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.stats.Clips++
	a.stats.AudioS += float64(len(x)) / float64(fs)
	if a.mmPath != "" {
		a.stats.MMChecked++
	}
	a.stats.MMHeaders += len(mmHeaders)
	ours := map[string]bool{}
	for _, ev := range evs {
		switch ev.Kind {
		case "header":
			if ev.Header != nil {
				a.stats.Headers++
				ours[ev.Raw] = true
			}
		case "tone":
			a.stats.Tones++
		case "eom":
			a.stats.EOMs++
		}
		hc := h
		a.onEventLocked(st, ev, "recording", &hc)
	}
	for _, m := range mmHeaders {
		if !ours[m] {
			a.stats.Disagree++
			a.s.log.Info("SAME backfill: multimon-ng heard a header ours didn't", "clip", h.ID, "raw", m)
		}
	}
	return nil
}

// ---------------------------------------------------------------- next test

// nextTest is when the next Required Weekly Test is expected: the window
// set on the ladder (by default Wednesday 11:00–12:00 local, the usual NWS
// slot). The monthly test takes its place once a month.
func nextTest(w testWindow, now time.Time) (time.Time, time.Time) {
	now = now.In(time.Local)
	sh, sm := hhmm(w.Start)
	eh, em := hhmm(w.End)
	for d := 0; d < 8; d++ {
		day := now.AddDate(0, 0, d)
		if int(day.Weekday()) != w.Weekday {
			continue
		}
		s := time.Date(day.Year(), day.Month(), day.Day(), sh, sm, 0, 0, time.Local)
		e := time.Date(day.Year(), day.Month(), day.Day(), eh, em, 0, 0, time.Local)
		if e.After(now) {
			return s, e
		}
	}
	return time.Time{}, time.Time{}
}

func hhmm(s string) (int, int) {
	var h, m int
	fmt.Sscanf(s, "%d:%d", &h, &m)
	return h, m
}

// ---------------------------------------------------------------- HTTP

func (a *alertHub) routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/weather/alerts", func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		list := make([]WxAlert, 0, len(a.alerts))
		for i := len(a.alerts) - 1; i >= 0 && len(list) < 200; i-- {
			list = append(list, *a.alerts[i])
		}
		home, near := a.countiesLocked()
		cfg := a.cfg
		st := a.stats
		st.Done = nil
		a.mu.Unlock()
		lc := a.s.ladder.snapshot()
		ts, te := nextTest(lc.TestWindow, time.Now())
		writeJSON(w, map[string]any{
			"alerts": list, "watching": a.watching(), "counties": map[string]any{"home": home, "neighbours": near, "config": cfg},
			"backfill": st, "next_test": map[string]any{"start": ts, "end": te, "guaranteed_watch": lc.TestWindow.Listen},
			"decoders": map[string]any{"ours": true, "multimon_ng": a.mmPath != ""},
			"escalation": a.s.ladder.escalation(),
		})
	})
	mux.HandleFunc("PUT /api/weather/alerts/config", lanWrite(func(w http.ResponseWriter, r *http.Request) {
		var c alertCfg
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<14)).Decode(&c); err != nil {
			httpErr(w, http.StatusBadRequest, err)
			return
		}
		if c.NeighbourKm < 0 || c.NeighbourKm > 300 {
			httpErr(w, http.StatusBadRequest, errors.New("neighbour_km must be 0–300"))
			return
		}
		for _, f := range append(append([]string{}, c.Extra...), c.Exclude...) {
			if _, ok := same.County(f); !ok {
				httpErr(w, http.StatusBadRequest, fmt.Errorf("no county with FIPS code %q (five digits: state then county)", f))
				return
			}
		}
		a.mu.Lock()
		a.cfg = c
		b, _ := json.Marshal(c)
		os.MkdirAll(a.dir, 0o755)
		os.WriteFile(filepath.Join(a.dir, "alerts-config.json"), b, 0o644)
		a.mu.Unlock()
		writeJSON(w, c)
	}))
}
