package main

// Transmit tests: key up a handheld and see whether the station hears it,
// how strong it is, and what whisper makes of the audio. A test borrows one
// dongle for a few minutes, points the scanner at a service (FRS/GMRS,
// MURS) or holds one frequency (2 m / 70 cm simplex, or any frequency),
// records and transcribes every hit, and then puts the scanner and the
// dongle's task back exactly as they were. The saved state is on disk, so
// a scanner restart mid-test still restores it.

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// testPreset is one kind of transmit test.
type testPreset struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Categories []string `json:"categories,omitempty"` // scan these services
	FreqHz     int64    `json:"freq_hz,omitempty"`    // or hold this frequency
	Mode       string   `json:"mode,omitempty"`
	Tip        string   `json:"tip"`
	Licence    string   `json:"licence"`
}

var testPresets = []testPreset{
	{ID: "frs", Name: "FRS / GMRS", Categories: []string{"frs", "gmrs"},
		Tip:     "Any FRS channel on low power, no privacy tone. Hold the key for 10 seconds or so; the scanner visits each channel a few times a second and needs a moment to lock on.",
		Licence: "FRS needs no licence on FRS-certified radios; GMRS needs a GMRS licence. A Baofeng UV-5R isn't certified for either, so keep it short and on low power."},
	{ID: "murs", Name: "MURS", Categories: []string{"murs"},
		Tip: "MURS 1 to 5 (151.820 to 154.600 MHz). Hold the key for 10 seconds.", Licence: "MURS needs no licence on certified radios, 2 W max."},
	{ID: "2m", Name: "2 m simplex 146.520", FreqHz: 146_520_000, Mode: "NFM",
		Tip: "Holds 146.520 MHz, the national 2 m simplex calling frequency. Say your call sign.", Licence: "Needs an amateur licence (Technician or higher)."},
	{ID: "70cm", Name: "70 cm simplex 446.000", FreqHz: 446_000_000, Mode: "NFM",
		Tip: "Holds 446.000 MHz, the national 70 cm simplex calling frequency. Say your call sign.", Licence: "Needs an amateur licence (Technician or higher)."},
	{ID: "custom", Name: "Any frequency",
		Tip: "Holds the frequency you enter. The radio must be allowed to transmit there.", Licence: "Depends on the frequency."},
}

// radioTest is one test, running or finished.
type radioTest struct {
	ID         string     `json:"id"`
	Preset     string     `json:"preset"`
	Name       string     `json:"name"`
	Device     string     `json:"device"`
	Categories []string   `json:"categories,omitempty"`
	FreqHz     int64      `json:"freq_hz,omitempty"`
	Mode       string     `json:"mode,omitempty"`
	Started    time.Time  `json:"started"`
	Ends       time.Time  `json:"ends"`
	Stopped    *time.Time `json:"stopped,omitempty"`
	StopReason string     `json:"stop_reason,omitempty"`
	Prev       testPrev   `json:"prev"`
}

// testPrev is everything a test changes, so it can be put back.
type testPrev struct {
	Running    bool       `json:"running"`
	Categories []string   `json:"categories"`
	HoldHz     int64      `json:"hold_hz,omitempty"`
	HoldMode   string     `json:"hold_mode,omitempty"`
	Record     bool       `json:"record"`
	Transcribe bool       `json:"transcribe"`
	Assign     Assignment `json:"assign"`
}

type testHub struct {
	s     *service
	mu    sync.Mutex
	cur   *radioTest
	last  *radioTest
	timer *time.Timer
	path  string
}

func newTestHub(s *service) *testHub {
	return &testHub{s: s, path: filepath.Join(s.cfg.DataDir, "scanner", "radiotest.json")}
}

// recover puts things back if the scanner stopped during a test.
func (t *testHub) recover() {
	b, err := os.ReadFile(t.path)
	if err != nil {
		return
	}
	var rt radioTest
	if json.Unmarshal(b, &rt) != nil || rt.Stopped != nil {
		return
	}
	t.mu.Lock()
	t.cur = &rt
	t.mu.Unlock()
	t.stop("the scanner restarted during the test")
}

func (t *testHub) start(req struct {
	Preset  string `json:"preset"`
	FreqHz  int64  `json:"freq_hz"`
	Mode    string `json:"mode"`
	Device  string `json:"device"`
	Minutes int    `json:"minutes"`
}) (*radioTest, error) {
	var p *testPreset
	for i := range testPresets {
		if testPresets[i].ID == req.Preset {
			p = &testPresets[i]
		}
	}
	if p == nil {
		return nil, fmt.Errorf("unknown test %q", req.Preset)
	}
	if req.Preset == "custom" {
		if req.FreqHz < 24_000_000 || req.FreqHz > 1_766_000_000 {
			return nil, errors.New("freq_hz must be 24 to 1766 MHz")
		}
		p = &testPreset{ID: "custom", Name: fmt.Sprintf("%.4f MHz", float64(req.FreqHz)/1e6), FreqHz: req.FreqHz, Mode: req.Mode}
		if p.Mode == "" {
			p.Mode = "NFM"
		}
	}
	mins := req.Minutes
	if mins <= 0 {
		mins = 10
	}
	if mins > 30 {
		mins = 30
	}
	dev := req.Device
	if dev == "" {
		dev = t.s.tasks.passesDevice()
	}
	d, ok := t.s.pool.Find(dev)
	if !ok {
		return nil, fmt.Errorf("no dongle %q", dev)
	}
	cats := p.Categories
	if p.FreqHz > 0 {
		cats = []string{t.s.categoryOf(p.FreqHz)}
	}
	if len(cats) == 0 {
		cats = []string{""}
	}
	for _, c := range cats {
		if err := t.s.mayBorrow(d.ID, c, "a transmit test"); err != nil {
			return nil, err
		}
	}
	t.mu.Lock()
	if t.cur != nil {
		t.mu.Unlock()
		return nil, errors.New("a test is already running; stop it first")
	}
	e := t.s.scan
	e.mu.Lock()
	prev := testPrev{Running: e.running, Categories: append([]string(nil), e.categories...), HoldHz: e.holdHz, HoldMode: e.holdMode,
		Record: e.record, Transcribe: e.transcribe}
	e.mu.Unlock()
	prev.Assign = t.s.tasks.get(d)
	now := time.Now()
	rt := &radioTest{ID: now.UTC().Format("20060102T150405Z"), Preset: p.ID, Name: p.Name, Device: d.ID,
		Categories: p.Categories, FreqHz: p.FreqHz, Mode: p.Mode, Started: now, Ends: now.Add(time.Duration(mins) * time.Minute), Prev: prev}
	t.cur = rt
	t.save(rt)
	t.timer = time.AfterFunc(time.Until(rt.Ends), func() { t.stop("time up") })
	t.mu.Unlock()

	on := true
	if len(p.Categories) > 0 {
		e.control(control{Action: "resume"})
		e.control(control{Action: "set", Categories: p.Categories, Record: &on, Transcribe: &on})
	} else {
		e.control(control{Action: "set", Record: &on, Transcribe: &on})
		if err := e.control(control{Action: "hold", FreqHz: p.FreqHz, Mode: p.Mode}); err != nil {
			t.stop("could not hold: " + err.Error())
			return nil, err
		}
	}
	e.control(control{Action: "start"})
	a := prev.Assign
	a.Interactive = true
	if _, err := t.s.tasks.set(a); err != nil { // also restarts its worker into scanning
		t.stop("could not take the dongle: " + err.Error())
		return nil, err
	}
	t.s.log.Info("transmit test started", "test", rt.Name, "device", rt.Device, "until", rt.Ends.Format("15:04:05"))
	return rt, nil
}

// stop ends the running test and restores what it changed.
func (t *testHub) stop(reason string) {
	t.mu.Lock()
	rt := t.cur
	if rt == nil {
		t.mu.Unlock()
		return
	}
	if t.timer != nil {
		t.timer.Stop()
	}
	now := time.Now()
	rt.Stopped, rt.StopReason = &now, reason
	t.cur, t.last = nil, rt
	t.save(rt)
	t.mu.Unlock()

	p, e := rt.Prev, t.s.scan
	if !p.Running {
		e.control(control{Action: "stop"})
	}
	e.control(control{Action: "set", Categories: p.Categories, Record: &p.Record, Transcribe: &p.Transcribe})
	if p.HoldHz > 0 {
		e.control(control{Action: "hold", FreqHz: p.HoldHz, Mode: p.HoldMode})
	} else {
		e.control(control{Action: "resume"})
	}
	if p.Assign.Device != "" {
		if _, err := t.s.tasks.set(p.Assign); err != nil {
			t.s.log.Warn("transmit test: restoring the dongle task", "err", err)
		}
	}
	t.s.log.Info("transmit test ended", "test", rt.Name, "reason", reason)
}

func (t *testHub) save(rt *radioTest) {
	b, _ := json.MarshalIndent(rt, "", " ")
	os.MkdirAll(filepath.Dir(t.path), 0o755)
	os.WriteFile(t.path, b, 0o644)
}

// hits are the scanner hits that belong to a test.
func (t *testHub) hits(rt *radioTest) []Hit {
	if rt == nil {
		return []Hit{}
	}
	end := time.Now()
	if rt.Stopped != nil {
		end = *rt.Stopped
	}
	cats := map[string]bool{}
	for _, c := range rt.Categories {
		cats[c] = true
	}
	out := []Hit{}
	for _, h := range t.s.hits.list(1000, rt.Started) {
		if h.Start.After(end) || h.Device != rt.Device {
			continue
		}
		if (len(cats) > 0 && cats[h.Category]) || (rt.FreqHz > 0 && abs64(h.FreqHz-rt.FreqHz) < 6_250) {
			out = append(out, h)
		}
	}
	return out
}

func abs64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

func (t *testHub) routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/scanner/test/presets", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, testPresets) })
	mux.HandleFunc("GET /api/scanner/test", func(w http.ResponseWriter, _ *http.Request) {
		t.mu.Lock()
		cur, last := t.cur, t.last
		t.mu.Unlock()
		shown := cur
		if shown == nil {
			shown = last
		}
		writeJSON(w, map[string]any{"active": cur, "last": last, "hits": t.hits(shown)})
	})
	mux.HandleFunc("POST /api/scanner/test", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Preset  string `json:"preset"`
			FreqHz  int64  `json:"freq_hz"`
			Mode    string `json:"mode"`
			Device  string `json:"device"`
			Minutes int    `json:"minutes"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<12)).Decode(&req); err != nil {
			httpErr(w, http.StatusBadRequest, err)
			return
		}
		rt, err := t.start(req)
		if err != nil {
			httpErr(w, http.StatusConflict, err)
			return
		}
		writeJSON(w, rt)
	})
	mux.HandleFunc("DELETE /api/scanner/test", func(w http.ResponseWriter, _ *http.Request) {
		t.stop("stopped from the console")
		writeJSON(w, map[string]bool{"ok": true})
	})
}
