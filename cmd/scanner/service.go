package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/sworrl/spectranode/internal/bus"
	"github.com/sworrl/spectranode/internal/env"
	"github.com/sworrl/spectranode/internal/freqdb"
	"github.com/sworrl/spectranode/internal/sdrpool"
)

type service struct {
	cfg config
	log *slog.Logger
	bus *bus.Bus // nil without MQTT

	db       *freqdb.DB
	dbPath   string
	dbMu     sync.Mutex // one rebuild at a time
	building bool
	buildErr string

	pool  *sdrpool.Pool
	guard *sdrpool.Guard

	posMu    sync.Mutex
	lat, lon float64

	scan     *engine
	spec     *specHub
	hits     *hitStore
	trans    *transcriber
	wx       *wxHub
	places   *placeHub // place-name lexicon and per-transmitter correction (places.go)
	live     *liveHub
	tasks    *taskHub
	sensors  *sensorStore
	tests    *testHub
	vehicles *vehicleStore
	usb      *usbHub    // USB recovery (usbrecover.go)
	spk      *spkHub    // who is talking (speakers.go); local only, never published
	keep     *keepStore // starred clips (retention.go)
	fm       *fmHub     // FM listen (fmlisten.go)
	clean    *cleaner   // weak voice clips cleaned up (cleanup.go)
	alerts   *alertHub  // SAME weather alerts off the air (wxalert.go)
	ladder   *ladder    // radio priority ladder and weather escalation (ladder.go)
	diag     *diagHub   // radio & antenna diagnostics (diag.go)
}

func newService(ctx context.Context, cfg config, log *slog.Logger) (*service, error) {
	s := &service{cfg: cfg, log: log, lat: cfg.Lat, lon: cfg.Lon,
		dbPath: filepath.Join(cfg.DataDir, "freqdb", "freqdb.json.gz")}
	if p, ok := loadPos(cfg.DataDir); ok && cfg.GPSTopic != "" {
		s.lat, s.lon = p[0], p[1]
	}
	if db, err := freqdb.Load(s.dbPath); err == nil {
		s.db = db
		st := db.Stats(freqdb.R820T)
		log.Info("frequency database loaded", "signals", st.Total, "built", st.Built)
	} else {
		s.db = freqdb.New()
		s.db.Replace(freqdb.SrcPlans, freqdb.ChannelPlans(), freqdb.SourceInfo{Fetched: time.Now().UTC()})
		log.Info("no frequency database yet; building in the background", "path", s.dbPath)
	}

	// Dongles. Listing them opens device 0 briefly, so do it only while
	// the recorder's dongle is free, or use SCANNER_SDRS to skip it.
	s.pool = sdrpool.New(nil)
	s.guard = &sdrpool.Guard{Pool: s.pool, DeviceID: cfg.RecorderSDR, RecorderURL: cfg.RecorderURL,
		Lead: 2 * time.Minute, Tail: time.Minute, Every: 10 * time.Second, Blackouts: cfg.Blackouts,
		FailSafe: cfg.FailSafe, Log: func(f string, a ...any) { log.Warn("guard", "msg", sprintf(f, a...)) }}
	s.hits = newHitStore(filepath.Join(cfg.DataDir, "scanner"), 1000)
	s.keep = newKeepStore(filepath.Join(cfg.DataDir, "scanner"))
	s.loadClipRetain()
	s.trans = newTranscriber(s)
	s.spec = newSpecHub(s)
	s.scan = newEngine(s)
	s.places = newPlaceHub(s)
	s.wx = newWxHub(s)
	s.live = newLiveHub()
	s.tasks = newTaskHub(s)
	s.guard.SetDevice(s.tasks.passesDevice())
	s.tests = newTestHub(s)
	s.sensors = newSensorStore(filepath.Join(cfg.DataDir, "scanner", "sensors"))
	s.vehicles = newVehicleStore(s)
	s.usb = newUSBHub(s)
	s.spk = newSpkHub(s)
	s.fm = newFMHub(s)
	s.clean = newCleaner(s) // cleanup.go
	s.alerts = newAlertHub(s)
	s.ladder = newLadder(s)
	s.diag = newDiagHub(s)
	return s, nil
}

func (s *service) attachBus(b *bus.Bus) {
	s.bus = b
	if s.cfg.GPSTopic != "" {
		b.Subscribe(s.cfg.GPSTopic, s.onGPS)
	}
	b.Subscribe(b.Topic("cmd"), s.onCommand)
	// Meshtastic text heard by a LoRa node (cmd/loranode) goes in the codex.
	b.Subscribe(strings.Trim(env.String("MQTT_TOPIC_PREFIX", "spectranode"), "/")+"/lora/text", s.wx.onMeshText)
	s.pool.OnChange = func(st []sdrpool.DevState) {
		for _, d := range st {
			b.PublishJSON("spectranode/sdr/"+d.ID+"/lease", true, d)
		}
	}
}

func (s *service) publish(topic string, retained bool, v any) {
	if s.bus != nil {
		s.bus.PublishJSON(s.bus.Topic(topic), retained, v)
	}
}

func (s *service) position() (float64, float64) {
	s.posMu.Lock()
	defer s.posMu.Unlock()
	return s.lat, s.lon
}

func (s *service) onGPS(_ string, payload []byte) {
	var fix struct {
		Lat, Lon float64
		Mode     int
	}
	if json.Unmarshal(payload, &fix) != nil || (fix.Lat == 0 && fix.Lon == 0) {
		return
	}
	s.posMu.Lock()
	moved := freqdb.DistKm(s.lat, s.lon, fix.Lat, fix.Lon)
	if moved > 5 {
		s.lat, s.lon = fix.Lat, fix.Lon
	}
	s.posMu.Unlock()
	if moved > 5 {
		savePos(s.cfg.DataDir, fix.Lat, fix.Lon)
		s.log.Info("moved; rebuilding channel list", "km", int(moved))
		s.scan.rebuild()
		s.places.moved(context.Background(), fix.Lat, fix.Lon) // a new lexicon when out of the old one
	}
}

// onCommand accepts the same JSON as POST /api/scanner/control on MQTT.
func (s *service) onCommand(_ string, payload []byte) {
	var c control
	if err := json.Unmarshal(payload, &c); err != nil {
		s.log.Warn("bad command", "err", err)
		return
	}
	if err := s.scan.control(c); err != nil {
		s.log.Warn("command", "action", c.Action, "err", err)
	}
}

func (s *service) run(ctx context.Context) {
	go s.guard.Run(ctx)
	go s.trans.run(ctx)
	s.places.load(ctx) // before the weather replay; a build runs in the background
	go s.wx.run(ctx)
	go s.alerts.run(ctx) // SAME alerts: stream upkeep, expiry, backfill (wxalert.go)
	go s.ladder.run(ctx) // weather escalation (ladder.go)
	go s.dbLoop(ctx)
	go s.runLossless(ctx) // compress finished clips (lossless.go)
	go s.runVoiceIQ(ctx) // weak voice openings' IQ, pruned (voiceiq.go)
	go s.clean.run(ctx)  // weak clips cleaned up at nice 19 (cleanup.go)
	go s.spk.run(ctx)     // speakers, after clips are saved, at nice 19 (speakers.go)
	go s.fm.run(ctx)      // FM listen job (fmlisten.go)
	s.runRelays(ctx)
	s.initDevices(ctx)
	go s.usb.run(ctx)
	s.tests.recover()
	go s.spec.run(ctx)
	s.scan.run(ctx)
}

// initDevices fills the pool, waiting while the recorder's dongle is busy.
func (s *service) initDevices(ctx context.Context) {
	if len(s.cfg.SDRs) > 0 {
		var ds []sdrpool.Device
		for i, id := range s.cfg.SDRs {
			d := sdrpool.Device{ID: id, Serial: id, Index: i}
			if n, err := atoi(id); err == nil {
				d.Index, d.Serial = n, ""
			}
			ds = append(ds, d)
		}
		s.setDevices(ds)
		return
	}
	// sysfs lists every dongle without opening one, so it works while the
	// recorder holds its dongle. rtl_test is the fallback (no sysfs).
	for {
		ds, err := sdrpool.EnumerateSysfs()
		if err != nil && !s.pool.Reserved(s.cfg.RecorderSDR) {
			ds, err = sdrpool.Enumerate(ctx)
		}
		if err == nil {
			s.setDevices(ds)
			go s.watchDevices(ctx)
			return
		}
		s.log.Warn("no dongles yet", "err", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(15 * time.Second):
		}
	}
}

// watchDevices notices dongles plugged in or removed.
func (s *service) watchDevices(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(20 * time.Second):
		}
		ds, err := sdrpool.EnumerateSysfs()
		if err != nil {
			if _, serr := os.Stat("/sys/bus/usb/devices"); serr != nil {
				continue
			}
			ds = nil
		}
		cur := s.pool.Devices()
		same := len(cur) == len(ds)
		for i := 0; same && i < len(ds); i++ {
			same = cur[i].ID == ds[i].ID && cur[i].Index == ds[i].Index
		}
		if !same {
			s.log.Info("dongles changed", "count", len(ds))
			s.setDevices(ds)
		}
	}
}

func (s *service) setDevices(ds []sdrpool.Device) {
	s.pool.SetDevices(ds)
	s.guard.SetDevice(s.tasks.passesDevice())
	for _, d := range ds {
		s.log.Info("dongle", "id", d.ID, "index", d.Index, "serial", d.Serial, "name", d.Name)
	}
}

// dbLoop builds the frequency database on first start and refreshes it.
func (s *service) dbLoop(ctx context.Context) {
	for {
		st := s.db.Stats(freqdb.R820T)
		due := time.Since(st.Built) > s.cfg.DBRefresh
		for _, src := range []string{freqdb.SrcFCC, freqdb.SrcNWR} {
			if st.Sources[src].Count == 0 {
				due = true // never imported, or the last attempt failed
			}
		}
		if due {
			s.rebuildDB(ctx)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(6 * time.Hour):
		}
	}
}

func (s *service) importer() freqdb.Importer {
	return freqdb.Importer{
		CacheDir: filepath.Join(s.cfg.DataDir, "freqdb", "raw"), UserAgent: s.cfg.UserAgent,
		Offline: s.cfg.DBOffline, MaxAge: s.cfg.DBRefresh,
		Log:               func(f string, a ...any) { s.log.Info("freqdb", "msg", sprintf(f, a...)) },
		RepeaterBookToken: s.cfg.RBToken, RepeaterBookUA: s.cfg.RBUA, RepeaterBookStates: s.cfg.RBStates, RepeaterBookCountry: s.cfg.RBCountry,
	}
}

func (s *service) rebuildDB(ctx context.Context) error {
	s.dbMu.Lock()
	if s.building {
		s.dbMu.Unlock()
		return errors.New("a rebuild is already running")
	}
	s.building = true
	s.dbMu.Unlock()
	defer func() { s.dbMu.Lock(); s.building = false; s.dbMu.Unlock() }()

	errs := s.importer().RunAll(ctx, s.db)
	var msgs []string
	for k, v := range errs {
		msgs = append(msgs, k+": "+v.Error())
	}
	s.dbMu.Lock()
	s.buildErr = strings.Join(msgs, "; ")
	s.dbMu.Unlock()
	if err := s.db.Save(s.dbPath); err != nil {
		s.log.Error("save frequency database", "err", err)
		return err
	}
	st := s.db.Stats(freqdb.R820T)
	s.log.Info("frequency database built", "signals", st.Total, "receivable", st.Receivable)
	s.publish("freqdb/stats", true, st)
	s.scan.rebuild()
	s.wx.rebuildGazetteer()
	return nil
}

func loadPos(dir string) ([2]float64, bool) {
	var p [2]float64
	b, err := os.ReadFile(filepath.Join(dir, "scanner", "position.json"))
	if err != nil || json.Unmarshal(b, &p) != nil {
		return p, false
	}
	return p, true
}

func savePos(dir string, lat, lon float64) {
	b, _ := json.Marshal([2]float64{lat, lon})
	os.MkdirAll(filepath.Join(dir, "scanner"), 0o755)
	os.WriteFile(filepath.Join(dir, "scanner", "position.json"), b, 0o644)
}
