// Command node-agent publishes a host's vitals and GPS fix to MQTT.
// Run it on every SpectraNode machine (roof Pi and hub alike).
//
//	spectranode/node/<NODE_NAME>/status   online/offline (retained, last-will)
//	spectranode/node/<NODE_NAME>/health   temp, throttling, wifi, SDRs… (retained)
//	spectranode/node/<NODE_NAME>/gps      position + moving/parked (retained)
package main

import (
	"context"
	"log/slog"
	"math"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/sworrl/spectranode/internal/bus"
	"github.com/sworrl/spectranode/internal/env"
	"github.com/sworrl/spectranode/internal/gpsd"
	"github.com/sworrl/spectranode/internal/health"
)

// Position is what other services consume (iss-sstv uses it as observer).
type Position struct {
	gpsd.Fix
	Fixed  bool `json:"fixed"`  // has a 2D/3D fix
	Moving bool `json:"moving"` // RV is driving
}

func main() {
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if err := run(log); err != nil {
		log.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	var errs env.Errors
	name := env.String("NODE_NAME", "")
	if name == "" {
		name, _ = os.Hostname()
	}
	gpsAddr := env.String("GPSD_ADDR", "") // e.g. host.docker.internal:2947; blank = no GPS
	every, err := env.Duration("HEALTH_INTERVAL", 30*time.Second)
	errs.Add(err)
	disk := env.String("DISK_PATH", "/")
	// Disk-usage tree for the console (blank = off). Mount the host's / at
	// DISK_ROOT read-only for it to see the whole filesystem.
	duAddr := env.String("DISK_HTTP_ADDR", "")
	duRoot := env.String("DISK_ROOT", "/host")
	duEvery, err := env.Duration("DISK_SCAN_INTERVAL", 10*time.Minute)
	errs.Add(err)
	if err := errs.Err(); err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	b, err := bus.Connect(bus.ConfigFromEnv("node/"+name), log)
	if err != nil {
		return err
	}
	defer b.Close()

	if duAddr != "" {
		go serveDisk(ctx, duAddr, duRoot, duEvery, log)
	}
	if gpsAddr != "" {
		go watchGPS(ctx, b, gpsAddr, log)
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		r := health.Sample(disk)
		b.PublishJSON(b.Topic("health"), true, r)
		if r.Throttled != nil && (r.Throttled.UnderVoltage || r.Throttled.Throttled) {
			log.Warn("pi is throttling", "flags", r.Throttled.Raw, "temp_c", r.TempC)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

// watchGPS publishes on meaningful change (moved > 25 m, fix or motion
// state changed) or at least once a minute, so MQTT isn't flooded at 1 Hz.
func watchGPS(ctx context.Context, b *bus.Bus, addr string, log *slog.Logger) {
	var mu sync.Mutex
	var last Position
	var lastPub, stillSince time.Time
	gpsd.Watch(ctx, addr, log, func(f gpsd.Fix) {
		mu.Lock()
		defer mu.Unlock()
		p := Position{Fix: f, Fixed: f.Valid(), Moving: last.Moving}
		// Hysteresis: moving above 2 m/s, parked after 2 min below 0.5 m/s.
		switch {
		case !p.Fixed:
		case f.SpeedMPS > 2:
			p.Moving, stillSince = true, time.Time{}
		case f.SpeedMPS < 0.5:
			if stillSince.IsZero() {
				stillSince = time.Now()
			}
			if time.Since(stillSince) > 2*time.Minute {
				p.Moving = false
			}
		}
		changed := p.Fixed != last.Fixed || p.Moving != last.Moving ||
			(p.Fixed && distM(p.Lat, p.Lon, last.Lat, last.Lon) > 25)
		if changed || time.Since(lastPub) > time.Minute {
			if p.Moving != last.Moving {
				log.Info("motion state changed", "moving", p.Moving)
			}
			b.PublishJSON(b.Topic("gps"), true, p)
			last, lastPub = p, time.Now()
		}
	})
}

func distM(lat1, lon1, lat2, lon2 float64) float64 {
	const r = 6371e3
	p1, p2 := lat1*math.Pi/180, lat2*math.Pi/180
	dp, dl := p2-p1, (lon2-lon1)*math.Pi/180
	a := math.Sin(dp/2)*math.Sin(dp/2) + math.Cos(p1)*math.Cos(p2)*math.Sin(dl/2)*math.Sin(dl/2)
	return 2 * r * math.Asin(math.Sqrt(a))
}
