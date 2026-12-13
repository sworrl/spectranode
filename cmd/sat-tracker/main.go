// Command sat-tracker predicts positions and passes for a set of
// satellites (amateur, weather, space stations) from Celestrak TLEs with
// SGP4, follows the station's GPS, and serves positions, ground tracks,
// pass timelines and Doppler-corrected downlinks over HTTP and MQTT.
//
//	sat-tracker          run the service
//	sat-tracker passes   print the next 24 h of passes and exit
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sworrl/spectranode/internal/bus"
	"github.com/sworrl/spectranode/internal/env"
	"github.com/sworrl/spectranode/internal/orbit"
)

type config struct {
	Observer orbit.Observer
	GPSTopic string // retained node-agent position topic; overrides STATION_*

	TLEBase   string   // Celestrak gp.php
	TLEGroups []string // Celestrak GP groups to load
	TLEURLs   []string // other TLE feeds, merged with the groups
	TLEEvery  time.Duration

	Defaults bool  // track the built-in catalogue
	Extra    []int // SAT_NORAD_IDS
	TrackAll bool  // track every satellite in the loaded groups

	PassHours float64
	MinEl     float64

	DataDir  string
	HTTPAddr string
	MQTT     bool
}

func loadConfig() (config, error) {
	var errs env.Errors
	var c config
	var err error
	c.Observer.LatDeg, err = env.Float("STATION_LAT", 0)
	errs.Add(err)
	c.Observer.LonDeg, err = env.Float("STATION_LON", 0)
	errs.Add(err)
	c.Observer.AltM, err = env.Float("STATION_ALT_M", 0)
	errs.Add(err)
	c.GPSTopic = env.String("SAT_GPS_TOPIC", "")
	if c.Observer.LatDeg == 0 && c.Observer.LonDeg == 0 && c.GPSTopic == "" {
		errs.Add(errors.New("set STATION_LAT/STATION_LON, or SAT_GPS_TOPIC to follow a GPS"))
	}
	c.TLEBase = env.String("SAT_TLE_BASE", "https://celestrak.org/NORAD/elements/gp.php")
	c.TLEGroups = env.List("SAT_TLE_GROUPS", []string{"stations", "amateur", "weather"})
	// AMSAT and ARISS keep working when Celestrak is unreachable or blocked
	// by a DNS filter; the newest element set per satellite wins.
	c.TLEURLs = env.List("SAT_TLE_URLS", []string{
		"https://www.amsat.org/tle/current/nasabare.txt",
		"https://live.ariss.org/iss.txt",
	})
	c.TLEEvery, err = env.Duration("SAT_TLE_REFRESH", 12*time.Hour)
	errs.Add(err)
	c.Defaults, err = env.Bool("SAT_DEFAULTS", true)
	errs.Add(err)
	for _, s := range env.List("SAT_NORAD_IDS", nil) {
		n, err := strconv.Atoi(strings.TrimSpace(s))
		if err != nil || n <= 0 {
			errs.Add(fmt.Errorf("SAT_NORAD_IDS: bad catalogue number %q", s))
			continue
		}
		c.Extra = append(c.Extra, n)
	}
	c.TrackAll, err = env.Bool("SAT_TRACK_ALL", false)
	errs.Add(err)
	c.PassHours, err = env.Float("SAT_PASS_HOURS", 48)
	errs.Add(err)
	c.MinEl, err = env.Float("SAT_MIN_EL", 0)
	errs.Add(err)
	c.DataDir = env.String("DATA_DIR", "/data")
	c.HTTPAddr = env.String("HTTP_ADDR", ":8080")
	c.MQTT, err = env.Bool("MQTT_ENABLED", true)
	errs.Add(err)
	return c, errs.Err()
}

func main() {
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	var err error
	switch {
	case len(os.Args) == 1:
		err = run(log)
	case os.Args[1] == "passes":
		err = passesCmd(log)
	default:
		fmt.Fprintln(os.Stderr, "usage: sat-tracker [passes]")
		os.Exit(2)
	}
	if err != nil {
		log.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(cfg.DataDir, 0o755); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	svc := newService(cfg, log)
	if cfg.MQTT {
		b, err := bus.Connect(bus.ConfigFromEnv("sats"), log)
		if err != nil {
			return err
		}
		defer b.Close()
		svc.bus = b
		if cfg.GPSTopic != "" {
			if err := b.Subscribe(cfg.GPSTopic, svc.onGPS); err != nil {
				return err
			}
		}
	}
	errc := make(chan error, 1)
	go func() { errc <- svc.serveHTTP(ctx) }()
	go svc.run(ctx)
	select {
	case <-ctx.Done():
		log.Info("shutting down")
		return nil
	case err := <-errc:
		return err
	}
}

// passesCmd loads TLEs once and prints the merged pass timeline.
func passesCmd(log *slog.Logger) error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	svc := newService(cfg, log)
	svc.loadTLEs(context.Background())
	if err := svc.rebuild(); err != nil {
		return err
	}
	ps := svc.timeline(time.Now(), 24*time.Hour, cfg.MinEl)
	fmt.Printf("%d passes in the next 24 h from %.4f, %.4f\n", len(ps), svc.obs.LatDeg, svc.obs.LonDeg)
	for _, p := range ps {
		fmt.Printf("%-20s %s  %5.1f°  AOS az %3.0f°  LOS az %3.0f°  %s\n", p.Name,
			p.AOS.Local().Format("Mon 15:04:05"), p.MaxElDeg, p.AOSAzDeg, p.LOSAzDeg, p.Duration().Round(time.Second))
	}
	return nil
}
