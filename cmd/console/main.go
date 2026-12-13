// Command console is SpectraNode's web UI. It subscribes to the whole
// spectranode/# tree, keeps the latest state plus a JS8 log, archives ISS
// SSTV images from the node, and serves a single-page dashboard with a
// live map (aircraft, ISS, JS8 stations, the RV) over Server-Sent Events.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sworrl/spectranode/internal/bus"
	"github.com/sworrl/spectranode/internal/env"
)

type config struct {
	HTTPAddr    string
	DataDir     string
	AircraftURL string // hub ultrafeeder aircraft.json
	TrackSource string // hub readsb --net-json-port: every position, for the track store
	ISSURL      string // iss-sstv API on the node
	SatsURL     string // sat-tracker API
	ScannerURL  string // scanner + SDR pool API on the node
	DiskURL     string // node-agent disk-usage tree (blank = off)
	LoraURL     string // loranode bridge for the Heltec LoRa board (blank = off)
	AircraftDB  string // offline tar1090 / tar1090-db files (see aircraftdb.go)
	StationLat  float64
	StationLon  float64
	GuideDir    string // build guide (repo docs/), served at /guide/
	Prefix      string
	Links       map[string]string
}

func main() {
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if err := run(log); err != nil {
		log.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	cfg := config{
		HTTPAddr:    env.String("HTTP_ADDR", ":8080"),
		DataDir:     env.String("DATA_DIR", "/data"),
		AircraftURL: env.String("AIRCRAFT_URL", "http://ultrafeeder/data/aircraft.json"),
		TrackSource: env.String("TRACK_SOURCE", "ultrafeeder:30047"),
		ISSURL:      strings.TrimRight(env.String("ISS_URL", "http://roof:8081"), "/"),
		SatsURL:     strings.TrimRight(env.String("SATS_URL", "http://sat-tracker:8080"), "/"),
		ScannerURL:  strings.TrimRight(env.String("SCANNER_URL", "http://roof:8083"), "/"),
		DiskURL:     strings.TrimRight(env.String("DISK_URL", ""), "/"),
		LoraURL:     strings.TrimRight(env.String("LORA_URL", ""), "/"),
		AircraftDB:  env.String("AIRCRAFT_DB_DIR", "/usr/share/spectranode/tar1090"),
		GuideDir:    env.String("GUIDE_DIR", "/usr/share/spectranode/guide"),
		Prefix:      strings.Trim(env.String("MQTT_TOPIC_PREFIX", "spectranode"), "/"),
		// ":port/path" means "same host the browser used, this port".
		Links: map[string]string{
			"tar1090": env.String("LINK_TAR1090", ":8078"),
			"goatak":  env.String("LINK_GOATAK", ":8088"),
			"js8call": env.String("LINK_JS8CALL", ":6080/vnc.html?autoconnect=1&resize=scale&reconnect=1"),
			"fr24":    env.String("LINK_FR24", ":8754"),
			"piaware": env.String("LINK_PIAWARE", ":8082"),
		},
	}
	cfg.StationLat, _ = strconv.ParseFloat(os.Getenv("STATION_LAT"), 64)
	cfg.StationLon, _ = strconv.ParseFloat(os.Getenv("STATION_LON"), 64)
	if err := os.MkdirAll(filepath.Join(cfg.DataDir, "images"), 0o755); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	st, err := newStore(cfg.Prefix, filepath.Join(cfg.DataDir, "js8.jsonl"), log)
	if err != nil {
		return err
	}
	b, err := bus.Connect(bus.ConfigFromEnv("console"), log)
	if err != nil {
		return err
	}
	defer b.Close()
	if err := b.Subscribe(cfg.Prefix+"/#", st.ingest); err != nil {
		return err
	}

	startLossless(ctx, cfg, log) // compress what the console caches (lossless.go)
	arc := &archive{dir: filepath.Join(cfg.DataDir, "images"), issURL: cfg.ISSURL, log: log}
	st.onImage = func(file string) { go arc.fetch(ctx, file) }
	go arc.syncLoop(ctx)

	acdb := loadAircraftDB(cfg.AircraftDB, log)
	trk, err := newTracker(cfg.AircraftURL, cfg.DataDir, acdb, b, cfg.Prefix+"/aircraft/alert", log)
	if err != nil {
		return err
	}
	if cfg.StationLat != 0 || cfg.StationLon != 0 {
		trk.home = func() (float64, float64, bool) { return cfg.StationLat, cfg.StationLon, true }
	}
	go trk.run(ctx)
	photos := newPhotoService(filepath.Join(cfg.DataDir, "aircraft-photos"), loopback(cfg.HTTPAddr), trk, log)
	go photos.run(ctx)
	tsvc, err := newTrackService(filepath.Join(cfg.DataDir, "tracks"), cfg.TrackSource, log)
	if err != nil {
		return err
	}
	go tsvc.run(ctx)
	ptr := newPointerSvc(cfg, trk, log)
	tp := newTrip(ctx, cfg, log)   // trip planner, licences, repeaters (trip.go)
	lk := newLinkSvc(cfg, tp, log) // terrain link math from the station (linkmath.go)
	go lk.run(ctx)

	h := routes(cfg, st, arc, b, trk, photos, tsvc, ptr, tp, lk)
	recoverH := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				log.Error("http handler panic", "method", r.Method, "path", r.URL.Path, "panic", rec, "stack", string(debug.Stack()))
				http.Error(w, "internal server error", http.StatusInternalServerError)
			}
		}()
		h.ServeHTTP(w, r)
	})
	srv := &http.Server{Addr: cfg.HTTPAddr, Handler: recoverH, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(sctx)
	}()
	log.Info("console listening", "addr", cfg.HTTPAddr)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
