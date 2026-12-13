package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sworrl/spectranode/internal/dsp"
	"github.com/sworrl/spectranode/internal/freqdb"
	"github.com/sworrl/spectranode/internal/rtltcp"
	"github.com/sworrl/spectranode/internal/sdrpool"
)

// channel is one frequency the scanner visits.
type channel struct {
	FreqHz   int64   `json:"freq_hz"`
	BW       int     `json:"bandwidth_hz"`
	Mode     string  `json:"mode"`
	Category string  `json:"category"`
	Name     string  `json:"name"`
	SignalID string  `json:"signal_id,omitempty"`
	DistKm   float64 `json:"dist_km,omitempty"`
	Favorite bool    `json:"favorite,omitempty"`
}

// window is one tuning of the dongle: every channel inside it is measured
// from the same FFT, so a cluster of repeaters costs a single hop.
type window struct {
	Center   int64 `json:"center_hz"`
	Chans    []int `json:"channels"`
	Favorite bool  `json:"favorite,omitempty"`
}

type emptyStreak struct {
	streak int
	last   time.Time
}

// control is the scanner's command set (HTTP body or MQTT payload).
type control struct {
	Action     string         `json:"action"` // start stop hold resume lockout unlock favorite unfavorite set
	FreqHz     int64          `json:"freq_hz,omitempty"`
	Mode       string         `json:"mode,omitempty"` // hold: WFM NFM AM USB LSB (default from the database)
	Categories []string       `json:"categories,omitempty"`
	RadiusKm   *float64       `json:"radius_km,omitempty"`
	SquelchDB  *float64       `json:"squelch_db,omitempty"`
	Record     *bool          `json:"record,omitempty"`
	Transcribe *bool          `json:"transcribe,omitempty"`
	Weights    map[string]int `json:"weights,omitempty"`
}

type workerState struct {
	Device  string    `json:"device"`
	Duty    string    `json:"duty"`   // pass capture spectrum mapping updating transcribing listening yielding idle
	Reason  string    `json:"reason"` // why this duty now
	State   string    `json:"state"`  // finer detail: running hopping capturing sweeping yielding error
	FreqHz  int64     `json:"freq_hz,omitempty"`
	Channel *channel  `json:"channel,omitempty"`
	SNR     float64   `json:"snr_db,omitempty"`
	Since   time.Time `json:"since"`
	Hops    int64     `json:"hops"`
	HopRate float64   `json:"hops_per_s"`
	Error   string    `json:"error,omitempty"`

	FalseTriggers int64 `json:"false_triggers"` // hop hits that didn't confirm after retuning
}

type engine struct {
	s *service

	voiceMu sync.Mutex
	voices  map[string]*voiceList // per dongle: the voice watch task's own channel list (voice.go)
	tcp     *tcpManager           // persistent rtl_tcp per leased dongle (tcpman.go)

	mu          sync.Mutex
	running     bool
	categories  []string
	radiusKm    float64
	squelchDB   float64
	record      bool
	transcribe  bool
	holdHz      int64
	lockouts    map[int64]bool
	favorites   map[int64]bool
	cooldown    map[int64]time.Time
	capturing   map[int64]string
	channels    []channel
	windows     []window
	workers     map[string]*workerState
	lastWx      time.Time
	lastSensors time.Time
	holdMode    string
	stalls      map[string][]time.Time
	kickCh      chan string

	cursor  atomic.Int64
	wake    chan struct{}
	started time.Time

	// background duty cycle (duty.go)
	dutyOn     bool
	weights    map[string]int
	rot        map[string]int // per-dongle rotation position
	lastMap    time.Time
	verifyCh   []channel
	verifyWin  []window
	clipNext   int
	heard      *heardStore
	emptyClips map[int64]emptyStreak
	maps       *mapStore
}

func newEngine(s *service) *engine {
	e := &engine{s: s, tcp: newTCPManager(), running: s.cfg.Autostart, categories: s.cfg.Categories, radiusKm: s.cfg.RadiusKm,
		squelchDB: s.cfg.SquelchDB, record: s.cfg.Record, transcribe: s.cfg.Transcribe,
		lockouts: map[int64]bool{}, favorites: map[int64]bool{}, cooldown: map[int64]time.Time{},
		capturing: map[int64]string{}, workers: map[string]*workerState{}, wake: make(chan struct{}, 1), kickCh: make(chan string, 8),
		dutyOn: s.cfg.DutyOn, weights: s.cfg.DutyWeights, rot: map[string]int{},
		heard: newHeardStore(s.cfg.DataDir), maps: newMapStore(s.cfg.DataDir), emptyClips: map[int64]emptyStreak{}}
	for _, f := range s.cfg.Lockouts {
		e.lockouts[f] = true
	}
	for _, f := range s.cfg.Favorites {
		e.favorites[f] = true
	}
	e.rebuild()
	return e
}

// rebuild recomputes the channel list from the database.
func (e *engine) rebuild() {
	lat, lon := e.s.position()
	e.mu.Lock()
	cats, radius := e.categories, e.radiusKm
	favs := make(map[int64]bool, len(e.favorites))
	for f := range e.favorites {
		favs[f] = true
	}
	e.mu.Unlock()
	hw := freqdb.R820T
	hits := e.s.db.Search(freqdb.Query{Lat: lat, Lon: lon, RadiusKm: radius, Categories: cats, Receivable: &hw})
	seen := map[int64]int{}
	var chans []channel
	add := func(c channel) {
		if i, ok := seen[c.FreqHz]; ok { // keep the nearest located entry per frequency
			if chans[i].DistKm == 0 || (c.DistKm > 0 && c.DistKm < chans[i].DistKm) {
				c.Favorite = chans[i].Favorite || c.Favorite
				chans[i] = c
			}
			return
		}
		seen[c.FreqHz] = len(chans)
		chans = append(chans, c)
	}
	for _, h := range hits {
		if h.Mode == "DIGITAL" && h.Category != freqdb.CatAPRS {
			continue // nothing to listen to
		}
		bw := h.BandwidthHz
		if bw <= 0 || bw > 250_000 {
			bw = 12_500
		}
		name := h.Name
		if h.Callsign != "" && h.Callsign != h.Name {
			name = h.Callsign + " " + name
		}
		add(channel{FreqHz: h.FreqHz, BW: bw, Mode: h.Mode, Category: h.Category, Name: name, SignalID: h.ID, DistKm: h.DistKm, Favorite: favs[h.FreqHz]})
	}
	for f := range favs {
		if _, ok := seen[f]; !ok {
			add(channel{FreqHz: f, BW: 12_500, Mode: "NFM", Category: "favorite", Name: "Favourite " + strconv.FormatFloat(float64(f)/1e6, 'f', 4, 64), Favorite: true})
		}
	}
	sort.Slice(chans, func(i, j int) bool { return chans[i].FreqHz < chans[j].FreqHz })
	wins := makeWindows(chans, float64(e.s.cfg.Rate))
	vch := e.verifyList(lat, lon, radius)
	vwin := makeWindows(vch, float64(e.s.cfg.Rate))
	e.mu.Lock()
	e.channels, e.windows = chans, wins
	e.verifyCh, e.verifyWin = vch, vwin
	e.mu.Unlock()
	e.s.log.Info("channel list", "channels", len(chans), "windows", len(wins), "radius_km", radius)
	e.publishState()
}

// makeWindows groups sorted channels into tunings no wider than 80% of the
// sample rate, keeping every channel clear of the DC spike at the centre.
func makeWindows(chans []channel, rate float64) []window {
	usable := int64(rate * 0.8)
	var out []window
	for i := 0; i < len(chans); {
		j := i
		for j+1 < len(chans) && chans[j+1].FreqHz+int64(chans[j+1].BW/2)-(chans[i].FreqHz-int64(chans[i].BW/2)) <= usable {
			j++
		}
		w := window{}
		for k := i; k <= j; k++ {
			w.Chans = append(w.Chans, k)
			w.Favorite = w.Favorite || chans[k].Favorite
		}
		lo, hi := chans[i].FreqHz, chans[j].FreqHz
		w.Center = (lo + hi) / 2
		// Shift off any channel sitting within 20 kHz of DC.
		for tries := 0; tries < 8; tries++ {
			clash := false
			for _, k := range w.Chans {
				if abs(chans[k].FreqHz-w.Center) < 20_000+int64(chans[k].BW/2) {
					clash = true
				}
			}
			if !clash {
				break
			}
			w.Center += 25_000
			if hi-w.Center > usable/2 { // shifted too far; try the other side
				w.Center = (lo+hi)/2 - 25_000*int64(tries+1)
			}
		}
		out = append(out, w)
		i = j + 1
	}
	return out
}

func abs(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

func (e *engine) control(c control) error {
	e.mu.Lock()
	rebuild := false
	switch c.Action {
	case "start":
		e.running = true
		e.started = time.Now()
	case "stop":
		e.running = false
	case "hold":
		if c.FreqHz <= 0 {
			e.mu.Unlock()
			return errors.New("hold needs freq_hz")
		}
		e.holdHz = c.FreqHz
		e.holdMode = strings.ToUpper(c.Mode)
		if e.holdMode != "" && !map[string]bool{"WFM": true, "NFM": true, "AM": true, "USB": true, "LSB": true}[e.holdMode] {
			e.holdHz, e.holdMode = 0, ""
			e.mu.Unlock()
			return errors.New("mode must be WFM, NFM, AM, USB or LSB")
		}
	case "resume":
		e.holdHz, e.holdMode = 0, ""
	case "duty_on":
		e.dutyOn = true
	case "duty_off":
		e.dutyOn = false
	case "duty_weights":
		for k, v := range c.Weights {
			if _, ok := dutyNames[k]; ok && v >= 0 {
				e.weights[k] = v
			}
		}
	case "lockout":
		e.lockouts[c.FreqHz] = true
	case "unlock":
		delete(e.lockouts, c.FreqHz)
		delete(e.cooldown, c.FreqHz)
	case "favorite":
		e.favorites[c.FreqHz] = true
		rebuild = true
	case "unfavorite":
		delete(e.favorites, c.FreqHz)
		rebuild = true
	case "set":
		if len(c.Categories) > 0 {
			e.categories = c.Categories
			rebuild = true
		}
		if c.RadiusKm != nil {
			e.radiusKm = *c.RadiusKm
			rebuild = true
		}
		if c.SquelchDB != nil {
			e.squelchDB = *c.SquelchDB
		}
		if c.Record != nil {
			e.record = *c.Record
		}
		if c.Transcribe != nil {
			e.transcribe = *c.Transcribe
		}
	default:
		e.mu.Unlock()
		return fmt.Errorf("unknown action %q", c.Action)
	}
	e.mu.Unlock()
	if rebuild {
		e.rebuild()
	}
	if c.Action == "start" || c.Action == "stop" {
		// Interactive dongles on a decoder or sensor task only look at the
		// scanner between runs; restart them so they switch now.
		for _, a := range e.s.tasks.list() {
			if a.Interactive && a.Idle != "duty" {
				e.kick(a.Device)
			}
		}
	}
	select {
	case e.wake <- struct{}{}:
	default:
	}
	e.publishState()
	return nil
}

type scanState struct {
	Running    bool               `json:"running"`
	DutyOn     bool               `json:"duty_cycle"`
	Weights    map[string]int     `json:"duty_weights"`
	Mode       string             `json:"mode"` // hop, hold, stopped
	HoldHz     int64              `json:"hold_hz,omitempty"`
	Categories []string           `json:"categories"`
	RadiusKm   float64            `json:"radius_km"`
	SquelchDB  float64            `json:"squelch_db"`
	Record     bool               `json:"record"`
	Transcribe bool               `json:"transcribe"`
	Whisper    bool               `json:"transcriber_configured"`
	Channels   int                `json:"channels"`
	Windows    int                `json:"windows"`
	Lockouts   []int64            `json:"lockouts"`
	Favorites  []int64            `json:"favorites"`
	Workers    []workerState      `json:"workers"`
	Dongles    []sdrpool.DevState `json:"dongles"`
	Guard      string             `json:"guard"`
	Upcoming   []sdrpool.Window   `json:"guard_windows"`
	Position   [2]float64         `json:"position"`
}

func (e *engine) state() scanState {
	lat, lon := e.s.position()
	gs, up := e.s.guard.Status()
	e.mu.Lock()
	defer e.mu.Unlock()
	w := map[string]int{}
	for k, v := range e.weights {
		w[k] = v
	}
	st := scanState{Running: e.running, DutyOn: e.dutyOn, Weights: w, Mode: "stopped", HoldHz: e.holdHz, Categories: e.categories, RadiusKm: e.radiusKm,
		SquelchDB: e.squelchDB, Record: e.record, Transcribe: e.transcribe, Whisper: e.s.cfg.WhisperURL != "",
		Channels: len(e.channels), Windows: len(e.windows), Dongles: e.s.pool.Snapshot(), Guard: gs, Upcoming: up,
		Position: [2]float64{lat, lon}, Lockouts: []int64{}, Favorites: []int64{}, Workers: []workerState{}}
	if e.dutyOn {
		st.Mode = "duty"
	}
	if e.running {
		st.Mode = "hop"
		if e.holdHz > 0 {
			st.Mode = "hold"
		}
	}
	for f := range e.lockouts {
		st.Lockouts = append(st.Lockouts, f)
	}
	for f := range e.favorites {
		st.Favorites = append(st.Favorites, f)
	}
	sort.Slice(st.Lockouts, func(i, j int) bool { return st.Lockouts[i] < st.Lockouts[j] })
	sort.Slice(st.Favorites, func(i, j int) bool { return st.Favorites[i] < st.Favorites[j] })
	for _, w := range e.workers {
		st.Workers = append(st.Workers, *w)
	}
	sort.Slice(st.Workers, func(i, j int) bool { return st.Workers[i].Device < st.Workers[j].Device })
	return st
}

func (e *engine) publishState() { e.s.publish("scanner/state", true, e.state()) }

func (e *engine) setWorker(dev string, f func(w *workerState)) {
	e.mu.Lock()
	w := e.workers[dev]
	if w == nil {
		w = &workerState{Device: dev, Since: time.Now()}
		e.workers[dev] = w
	}
	f(w)
	e.mu.Unlock()
}

// run keeps one worker per usable dongle while scanning is on.
func (e *engine) run(ctx context.Context) {
	defer e.tcp.StopAll()
	active := map[string]context.CancelFunc{}
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	pub := time.NewTicker(5 * time.Second)
	defer pub.Stop()
	for {
		// Every dongle we may use gets a worker; the worker decides from
		// its assignment whether to scan, decode or rest.
		want := map[string]bool{}
		for _, d := range e.s.pool.Devices() {
			if len(e.s.cfg.SDRs) == 0 || contains(e.s.cfg.SDRs, d.ID) || contains(e.s.cfg.SDRs, d.Serial) || contains(e.s.cfg.SDRs, strconv.Itoa(d.Index)) {
				want[d.ID] = true
			}
		}
		for id := range want {
			if active[id] == nil {
				wctx, cancel := context.WithCancel(ctx)
				active[id] = cancel
				go e.worker(wctx, id)
			}
		}
		for id, cancel := range active {
			if !want[id] {
				cancel()
				delete(active, id)
			}
		}
		select {
		case <-ctx.Done():
			for _, c := range active {
				c()
			}
			return
		case <-tick.C:
		case id := <-e.kickCh:
			if c := active[id]; c != nil {
				c()
				delete(active, id)
			}
		case <-e.wake:
		case <-pub.C:
			e.publishState()
		}
	}
}

// kick restarts a dongle's worker (its assignment changed).
func (e *engine) kick(dev string) {
	select {
	case e.kickCh <- dev:
	default:
	}
}

func contains(xs []string, v string) bool {
	for _, x := range xs {
		if x == v {
			return true
		}
	}
	return false
}

func setup(conn *rtltcp.Conn, rate, gain, ppm int) error {
	if err := conn.SetRate(rate); err != nil {
		return err
	}
	if err := conn.SetGain(gain); err != nil {
		return err
	}
	if ppm != 0 {
		return conn.SetPPM(ppm)
	}
	return nil
}

// settleBytes is the IQ that may still be from the previous frequency:
// rtl_tcp hands data over in 256 KiB transfers, plus the tuner's PLL settling.
func (e *engine) settleBytes(rate int) int {
	return 2*262144 + int(e.s.cfg.Settle.Seconds()*float64(rate))*2
}

const hopFFT = 4096
const hopFFTs = 6

// hop is the quick-hop loop for one dongle. It returns at until (zero =
// never) or when the user stops scanning and the duty cycle is off.
func (e *engine) hop(ctx context.Context, lease *sdrpool.Lease, conn *rtltcp.Conn, until time.Time, userMode bool) error {
	rate := e.s.cfg.Rate
	dev := lease.Dev.ID
	var hops int64
	t0 := time.Now()
	n := 0
	for ctx.Err() == nil {
		e.mu.Lock()
		running, holdHz := e.running, e.holdHz
		wins, chans := e.windows, e.channels
		sq := e.squelchDB
		e.mu.Unlock()
		if running != userMode || (!until.IsZero() && time.Now().After(until)) {
			return nil // the user started/stopped the scanner, or the slot is over
		}
		if holdHz > 0 {
			if err := e.hold(ctx, lease, conn, holdHz); err != nil {
				return err
			}
			continue
		}
		if len(wins) == 0 {
			select {
			case <-ctx.Done():
			case <-time.After(2 * time.Second):
			}
			continue
		}
		// Favourite windows come round every fourth hop as well as in turn.
		var w window
		n++
		if favs := favWindows(wins); len(favs) > 0 && n%4 == 0 {
			w = favs[(n/4)%len(favs)]
		} else {
			w = wins[int(e.cursor.Add(1)-1)%len(wins)]
		}
		spec, err := e.measure(conn, w.Center)
		if err != nil {
			return err
		}
		e.s.spec.tap(dev, "scanner", w.Center, float64(rate), spec)
		hops++
		if hops%20 == 0 {
			rate := float64(hops) / time.Since(t0).Seconds()
			e.setWorker(dev, func(ws *workerState) { ws.Hops, ws.HopRate, ws.FreqHz = hops, math.Round(rate*10)/10, w.Center })
		}

		// Strongest channel in this window above squelch, not busy elsewhere.
		floor := noiseFloor(spec.Linear())
		e.observeWindow(spec.Linear(), floor, w, chans, float64(rate))
		best, bestSNR := -1, sq
		now := time.Now()
		e.mu.Lock()
		for _, k := range w.Chans {
			c := chans[k]
			if e.lockouts[c.FreqHz] || autolocks.locked(c.FreqHz) || e.capturing[c.FreqHz] != "" || now.Before(e.cooldown[c.FreqHz]) {
				continue
			}
			if snr := channelSNR(spec.Linear(), floor, w.Center, float64(rate), c); snr >= bestSNR {
				best, bestSNR = k, snr
			}
		}
		if best >= 0 {
			e.capturing[chans[best].FreqHz] = dev
		}
		e.mu.Unlock()
		if best >= 0 {
			src := "duty:listening"
			if userMode {
				src = "scanner"
			}
			var err error
			if len(w.Chans) >= 3 && allNFM(w, chans) && envBool("SCANNER_CHANNELIZE", true) {
				// several channels here: watch them all at once while this
				// one is up (chanwatch.go), so a reply on a neighbour isn't missed
				_, err = e.watchWindow(ctx, lease, conn, w, chans, watchOpts{listenOpts: listenOpts{source: src},
					dwell: 500 * time.Millisecond, untilQ: true, scanOnly: true})
			} else {
				err = e.listen(ctx, lease, conn, chans[best], bestSNR, listenOpts{source: src})
			}
			e.mu.Lock()
			delete(e.capturing, chans[best].FreqHz)
			e.mu.Unlock()
			if err != nil {
				return err
			}
			if err := setup(conn, rate, e.s.gainFor(lease.Dev), e.s.ppmFor(lease.Dev)); err != nil {
				return err
			}
			e.setWorker(dev, func(ws *workerState) { ws.State, ws.Since, ws.Channel, ws.SNR = "hopping", time.Now(), nil, 0 })
		}
	}
	return ctx.Err()
}

// measure tunes to center and returns the mean of hopFFTs spectra taken
// after the retune has settled.
func (e *engine) measure(conn *rtltcp.Conn, center int64) (*dsp.Spectrum, error) {
	// marked retune (retune.go): drop exactly the samples from before the
	// retune instead of a fixed 169 ms
	have, _, err := e.retuneMarked(conn, center)
	if err != nil {
		return nil, err
	}
	raw := make([]byte, hopFFT*hopFFTs*2)
	if _, err := readAfter(conn, raw, have); err != nil {
		return nil, err
	}
	iq := dsp.U8ToIQ(raw, make([]complex64, 0, hopFFT*hopFFTs))
	spec := dsp.NewSpectrum(hopFFT, dsp.BlackmanHarris)
	for k := 0; k < hopFFTs; k++ {
		spec.Alpha = 1 / float64(k+1)
		spec.Add(iq[k*hopFFT : (k+1)*hopFFT])
	}
	return spec, nil
}

func favWindows(ws []window) []window {
	var out []window
	for _, w := range ws {
		if w.Favorite {
			out = append(out, w)
		}
	}
	return out
}

// noiseFloor is the median bin of the central 80% of the spectrum.
func noiseFloor(lin []float64) float64 {
	n := len(lin)
	a, b := n/10, n-n/10
	tmp := append([]float64(nil), lin[a:b]...)
	sort.Float64s(tmp)
	return tmp[len(tmp)/2]
}

// channelSNR is the mean power across a channel's bandwidth over the floor, in dB.
func channelSNR(lin []float64, floor float64, center int64, rate float64, c channel) float64 {
	n := len(lin)
	binHz := rate / float64(n)
	mid := float64(n)/2 + float64(c.FreqHz-center)/binHz
	half := math.Max(1, float64(c.BW)/2/binHz*0.8)
	a, b := int(mid-half), int(mid+half)
	if a < 0 || b >= n || b < a {
		return -99
	}
	var sum float64
	for i := a; i <= b; i++ {
		sum += lin[i]
	}
	mean := sum / float64(b-a+1)
	return 10 * math.Log10((mean+1e-30)/(floor+1e-30))
}

// allNFM: the channelized watch demodulates NFM only (aviation is AM).
func allNFM(w window, chans []channel) bool {
	for _, k := range w.Chans {
		if m := chans[k].Mode; m != "NFM" && m != "FM" && m != "" {
			return false
		}
	}
	return true
}
