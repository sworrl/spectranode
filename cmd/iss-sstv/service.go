package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"io"
	"log/slog"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sworrl/spectranode/internal/bus"
	"github.com/sworrl/spectranode/internal/lossless"
	"github.com/sworrl/spectranode/internal/orbit"
	"github.com/sworrl/spectranode/internal/sstv"
)

type state string

const (
	stateIdle      state = "idle"
	stateWaiting   state = "waiting"
	stateRecording state = "recording"
	stateDisabled  state = "disabled"
)

// ImageMeta is written next to every PNG and published on MQTT. Sat,
// NORAD and Product name what made it (ISS SSTV, Meteor LRPT composites).
type ImageMeta struct {
	File      string    `json:"file"`
	URL       string    `json:"url"`
	Sat       string    `json:"sat,omitempty"`
	NORAD     int       `json:"norad,omitempty"`
	Product   string    `json:"product,omitempty"` // sstv | lrpt
	FreqHz    int64     `json:"freq_hz,omitempty"`
	Mode      string    `json:"mode"`
	Width     int       `json:"width"`
	Height    int       `json:"height"`
	Quality   float64   `json:"quality"`
	Received  time.Time `json:"received"`
	PassAOS   time.Time `json:"pass_aos"`
	PassMaxEl float64   `json:"pass_max_el"`
	Format    string    `json:"format,omitempty"`   // png | webp, as stored
	Lossless  bool      `json:"lossless,omitempty"` // always true: products are never stored lossy
}

type service struct {
	cfg config
	log *slog.Logger
	bus *bus.Bus // nil when MQTT is disabled

	mu        sync.Mutex
	tle       *orbit.TLE // ISS
	obs       orbit.Observer
	pred      *orbit.Predictor // ISS: position, track, /api/passes
	passes    []orbit.Pass     // usable ISS passes
	state     state
	enabled   bool        // ISS SSTV armed (ARISS event)
	recording *orbit.Pass // ISS pass being recorded, for the ISS view

	tles     map[int]orbit.TLE        // every target, by NORAD
	preds    map[int]*orbit.Predictor // every target, by NORAD
	schedule []Planned                // next 48 h, all targets
	current  *Planned                 // pass being recorded, any target
	history  []Recording              // newest last, persisted
	survey   *Survey                  // running or last spectrum survey

	sdr sync.Mutex // the dongle: held while recording or surveying

	tleChanged chan struct{}
	decodeSem  chan struct{} // decodes are CPU-heavy; one at a time

	pipes    atomic.Int32       // post-pass decodes still using their files
	lossless *lossless.Migrator // compresses finished files (lossless.go)
	ret      *retention         // what retention deleted (retention.go)
}

func newService(cfg config, log *slog.Logger) *service {
	obs := cfg.Observer
	if saved, ok := loadObserver(cfg.DataDir); ok {
		obs = saved
		log.Info("using last GPS position", "lat", obs.LatDeg, "lon", obs.LonDeg)
	}
	s := &service{
		cfg:        cfg,
		obs:        obs,
		log:        log,
		state:      stateIdle,
		enabled:    cfg.Enabled,
		tleChanged: make(chan struct{}, 1),
		decodeSem:  make(chan struct{}, 1),
	}
	s.loadHistory()
	s.loadRetention()
	return s
}

func (s *service) run(ctx context.Context) {
	go s.tleLoop(ctx)
	go s.positionLoop(ctx)
	s.scheduleLoop(ctx)
}

func (s *service) wake() {
	select {
	case s.tleChanged <- struct{}{}:
	default:
	}
}

// onGPS follows node-agent's retained position. Pass times shift by
// seconds per few km, so only re-predict after moving more than 2 km.
func (s *service) onGPS(_ string, payload []byte) {
	var p struct {
		Fixed bool    `json:"fixed"`
		Lat   float64 `json:"lat"`
		Lon   float64 `json:"lon"`
		AltM  float64 `json:"alt_m"`
	}
	if json.Unmarshal(payload, &p) != nil || !p.Fixed {
		return
	}
	s.mu.Lock()
	moved := distKm(s.obs.LatDeg, s.obs.LonDeg, p.Lat, p.Lon)
	first := s.obs.LatDeg == 0 && s.obs.LonDeg == 0
	if first || moved > 2 {
		s.obs = orbit.Observer{LatDeg: p.Lat, LonDeg: p.Lon, AltM: p.AltM}
	}
	obs := s.obs
	s.mu.Unlock()
	if !first && moved <= 2 {
		return
	}
	s.log.Info("observer updated from GPS", "lat", obs.LatDeg, "lon", obs.LonDeg, "moved_km", math.Round(moved))
	if err := saveObserver(s.cfg.DataDir, obs); err != nil {
		s.log.Warn("persist observer", "err", err)
	}
	if err := s.rebuild(); err != nil {
		s.log.Error("rebuild predictor", "err", err)
	}
}

func loadObserver(dir string) (orbit.Observer, bool) {
	var o orbit.Observer
	b, err := os.ReadFile(filepath.Join(dir, "observer.json"))
	if err != nil || json.Unmarshal(b, &o) != nil || (o.LatDeg == 0 && o.LonDeg == 0) {
		return o, false
	}
	return o, true
}

func saveObserver(dir string, o orbit.Observer) error {
	b, _ := json.Marshal(o)
	tmp := filepath.Join(dir, ".observer.json")
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, "observer.json"))
}

func distKm(lat1, lon1, lat2, lon2 float64) float64 {
	p1, p2 := lat1*math.Pi/180, lat2*math.Pi/180
	dp, dl := p2-p1, (lon2-lon1)*math.Pi/180
	a := math.Sin(dp/2)*math.Sin(dp/2) + math.Cos(p1)*math.Cos(p2)*math.Sin(dl/2)*math.Sin(dl/2)
	return 2 * 6371 * math.Asin(math.Sqrt(a))
}

// track returns the sub-satellite ground track from now for d.
func (s *service) track(from time.Time, d, step time.Duration) ([]orbit.Look, error) {
	s.mu.Lock()
	p := s.pred
	s.mu.Unlock()
	if p == nil {
		return nil, errors.New("no TLE/position yet")
	}
	var out []orbit.Look
	for t := from; !t.After(from.Add(d)); t = t.Add(step) {
		l, err := p.LookAt(t)
		if err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, nil
}

// rtlFMArgs builds the rtl_fm command line. Defaults: narrowband FM with
// a channel wide enough to cover the pass's Doppler without retuning,
// resampled to SampleRate for the decoder.
func (s *service) rtlFMArgs(freqHz int64) []string {
	if len(s.cfg.RTLFMArgs) > 0 {
		return s.cfg.RTLFMArgs
	}
	// ISS Doppler is ±3.5 kHz on 2 m and ±10.3 kHz on 70 cm, on top of the
	// ~15 kHz FM signal and the dongle's own error.
	channel := s.cfg.ChannelHz
	if channel == 0 {
		channel = 48000
		if freqHz > 300_000_000 {
			channel = 64000
		}
	}
	a := []string{
		"-d", s.rtl().Device,
		"-f", strconv.FormatInt(freqHz, 10),
		"-M", "fm",
		"-s", strconv.Itoa(max(channel, s.cfg.SampleRate)),
		"-r", strconv.Itoa(s.cfg.SampleRate),
		"-E", "deemp",
		"-F", "9",
		"-p", strconv.Itoa(s.rtl().PPM),
	}
	if s.cfg.Gain != "" {
		a = append(a, "-g", s.cfg.Gain)
	}
	return append(a, "-")
}

// record runs rtl_fm until ctx ends, wrapping its raw S16LE output in a WAV.
// If the dongle is wedged and produces 0 bytes, a watchdog kills rtl_fm within
// 10s, triggers USB recovery on the scanner, and retries while the pass is active.
func (s *service) record(ctx context.Context, path string, freqHz int64) error {
	var lastErr error
	for attempt := 1; attempt <= 3 && ctx.Err() == nil; attempt++ {
		rtl := s.rtl()
		actx, cancel := context.WithCancel(ctx)
		cmd := exec.CommandContext(actx, "rtl_fm", s.rtlFMArgs(freqHz)...)
		cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
		cmd.WaitDelay = 5 * time.Second
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			cancel()
			return err
		}
		stderr, err := cmd.StderrPipe()
		if err != nil {
			cancel()
			return err
		}
		w, err := sstv.CreateWAV(path, s.cfg.SampleRate)
		if err != nil {
			cancel()
			return err
		}
		if err := cmd.Start(); err != nil {
			w.Close()
			cancel()
			return fmt.Errorf("start rtl_fm: %w", err)
		}
		go func() {
			sc := bufio.NewScanner(stderr)
			for sc.Scan() {
				s.log.Debug("rtl_fm", "msg", sc.Text())
			}
		}()
		var written atomic.Int64
		done := make(chan struct{})
		var stalled bool
		go func() {
			var lastBytes int64
			lastGrow := time.Now()
			t := time.NewTicker(3 * time.Second)
			defer t.Stop()
			for {
				select {
				case <-done:
					return
				case <-actx.Done():
					return
				case <-t.C:
					cur := written.Load()
					if cur > lastBytes {
						lastBytes = cur
						lastGrow = time.Now()
						continue
					}
					if time.Since(lastGrow) >= 10*time.Second && ctx.Err() == nil {
						stalled = true
						s.log.Warn("rtl_fm stream stalled (no audio bytes flowing); aborting attempt to recover dongle", "device", rtl.Device, "attempt", attempt, "bytes", cur)
						cancel()
						return
					}
				}
			}
		}()
		n, copyErr := io.Copy(&countingWriter{w: w, n: &written}, stdout)
		waitErr := cmd.Wait()
		close(done)
		cancel()
		closeErr := w.Close()
		if closeErr != nil && copyErr == nil {
			copyErr = closeErr
		}
		minBytes := int64(s.cfg.SampleRate * 2 * 10)
		if copyErr == nil && n >= minBytes {
			return nil
		}
		if copyErr != nil {
			lastErr = copyErr
		} else {
			lastErr = fmt.Errorf("rtl_fm produced only %d bytes (dongle missing or busy?): %v", n, waitErr)
		}
		if (stalled || ctx.Err() == nil) && attempt < 3 {
			os.Remove(path)
			s.recoverDongle(ctx, rtl.Device, lastErr.Error())
			select {
			case <-ctx.Done():
			case <-time.After(2 * time.Second):
			}
			continue
		}
		break
	}
	return lastErr
}

type countingWriter struct {
	w io.Writer
	n *atomic.Int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n.Add(int64(n))
	return n, err
}

// decode finds SSTV images in a recording, saves and announces them, and
// returns how many it found.
func (s *service) decode(wav string, p Planned) int {
	ps := p.Pass
	s.decodeSem <- struct{}{}
	defer func() { <-s.decodeSem }()
	start := time.Now()
	f, err := os.Open(wav)
	if err != nil {
		s.log.Error("open recording", "err", err)
		return 0
	}
	imgs, err := sstv.DecodeWAV(f, sstv.Options{})
	f.Close()
	if err != nil {
		s.log.Error("decode failed", "file", wav, "err", err)
		return 0
	}
	s.log.Info("decode finished", "file", wav, "images", len(imgs), "took", time.Since(start).Round(time.Millisecond))
	s.noteProducts(p, len(imgs))
	base := strings.TrimSuffix(filepath.Base(wav), ".wav")
	for i, im := range imgs {
		file := fmt.Sprintf("%s-%d-%s.png", base, i+1, im.Mode.Name)
		meta := ImageMeta{
			File:      file,
			URL:       s.cfg.BaseURL + "/images/" + file,
			Sat:       p.Name,
			NORAD:     p.NORAD,
			Product:   "sstv",
			FreqHz:    p.FreqHz,
			Mode:      im.Mode.Name,
			Width:     im.Mode.Width,
			Height:    im.Mode.Height,
			Quality:   im.Quality,
			Received:  ps.AOS.Add(-s.cfg.PreRoll).Add(im.Start).UTC(),
			PassAOS:   ps.AOS,
			PassMaxEl: ps.MaxElDeg,
			Format:    "png",
			Lossless:  true,
		}
		if err := s.saveImage(meta, im); err != nil {
			s.log.Error("save image", "file", file, "err", err)
			continue
		}
		s.log.Info("SSTV image", "file", file, "mode", im.Mode.Name, "quality", fmt.Sprintf("%.0f%%", im.Quality*100))
		if s.bus != nil {
			s.bus.PublishJSON(s.bus.Topic("sstv", "image"), false, meta)
		}
	}
	if !s.cfg.KeepAudio {
		os.Remove(wav)
	}
	return len(imgs)
}

func (s *service) saveImage(meta ImageMeta, im sstv.Image) error {
	dir := filepath.Join(s.cfg.DataDir, "images")
	tmp := filepath.Join(dir, "."+meta.File)
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if err := png.Encode(f, im.Img); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(dir, meta.File)); err != nil {
		return err
	}
	j, _ := json.MarshalIndent(meta, "", "  ")
	return os.WriteFile(filepath.Join(dir, strings.TrimSuffix(meta.File, ".png")+".json"), j, 0o644)
}

// images lists saved image metadata, newest first.
func (s *service) images() ([]ImageMeta, error) {
	paths, err := filepath.Glob(filepath.Join(s.cfg.DataDir, "images", "*.json"))
	if err != nil {
		return nil, err
	}
	out := make([]ImageMeta, 0, len(paths))
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var m ImageMeta
		if json.Unmarshal(b, &m) == nil {
			out = append(out, m)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Received.After(out[j].Received) })
	return out, nil
}

func (s *service) positionLoop(ctx context.Context) {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			if s.bus == nil {
				continue
			}
			if l, err := s.lookNow(now); err == nil {
				s.bus.PublishJSON(s.bus.Topic("position"), false, l)
			}
		}
	}
}

func (s *service) lookNow(t time.Time) (orbit.Look, error) {
	s.mu.Lock()
	p := s.pred
	s.mu.Unlock()
	if p == nil {
		return orbit.Look{}, errors.New("no TLE loaded yet")
	}
	return p.LookAt(t)
}

func (s *service) setState(st state) {
	s.mu.Lock()
	changed := s.state != st
	s.state = st
	s.mu.Unlock()
	if changed {
		s.publishState()
	}
}

func (s *service) isEnabled() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.enabled
}

// onEnable handles <prefix>/iss/cmd/enable with payload true/false, so an
// operator can arm recording only during announced ARISS SSTV events.
func (s *service) onEnable(_ string, payload []byte) {
	v, err := strconv.ParseBool(strings.TrimSpace(string(payload)))
	if err != nil {
		s.log.Warn("ignoring cmd/enable payload", "payload", string(payload))
		return
	}
	s.mu.Lock()
	s.enabled = v
	s.mu.Unlock()
	s.log.Info("SSTV recording toggled", "enabled", v)
	s.wake()
	s.publishState()
}

type status struct {
	State     state          `json:"state"`
	Current   *Planned       `json:"current,omitempty"` // any satellite
	Enabled   bool           `json:"enabled"`
	Recording *orbit.Pass    `json:"recording,omitempty"`
	NextPass  *orbit.Pass    `json:"next_pass,omitempty"`
	TLEEpoch  *time.Time     `json:"tle_epoch,omitempty"`
	Observer  orbit.Observer `json:"observer"`
}

func (s *service) status() status {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := status{State: s.state, Enabled: s.enabled, Recording: s.recording, Observer: s.obs, Current: s.current}
	for i := range s.passes {
		if s.passes[i].LOS.After(time.Now()) && (s.recording == nil || !s.passes[i].AOS.Equal(s.recording.AOS)) {
			p := s.passes[i]
			st.NextPass = &p
			break
		}
	}
	if s.pred != nil {
		e := s.pred.TLE.Epoch
		st.TLEEpoch = &e
	}
	return st
}

func (s *service) publishState() {
	if s.bus != nil {
		s.bus.PublishJSON(s.bus.Topic("sstv", "state"), true, s.status())
	}
}
