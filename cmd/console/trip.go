package main

// Trip planner (internal/trip): the FCC amateur licence database, the
// merged repeater directory, terrain tiles and NOAA Weather Radio, served
// by the console itself rather than proxied to the node's scanner — the
// licence database is ~200 MB in memory, which belongs on the hub, not on
// the roof Pi. Data lives in DATA_DIR/trip.
//
//	TRIP_ENABLED=false            turn it off
//	TRIP_OFFLINE=true             never download (serve what is cached)
//	TRIP_HAMDB=false              skip the FCC licence database
//	TRIP_REFRESH=168h             re-import sources this often
//	REPEATERBOOK_TOKEN            RepeaterBook app token (optional; their terms apply)
//	REPEATERBOOK_USER_AGENT       the User-Agent registered with that token (with an email)
//	REPEATERBOOK_STATES           states always fetched, e.g. "WV,PA"

import (
	"context"
	"log/slog"
	"path/filepath"
	"time"

	"github.com/sworrl/spectranode/internal/env"
	"github.com/sworrl/spectranode/internal/trip"
)

func newTrip(ctx context.Context, cfg config, log *slog.Logger) *trip.Service {
	var errs env.Errors
	enabled, err := env.Bool("TRIP_ENABLED", true)
	errs.Add(err)
	offline, err := env.Bool("TRIP_OFFLINE", false)
	errs.Add(err)
	ham, err := env.Bool("TRIP_HAMDB", true)
	errs.Add(err)
	refresh, err := env.Duration("TRIP_REFRESH", 7*24*time.Hour)
	errs.Add(err)
	if err := errs.Err(); err != nil {
		log.Error("trip planner disabled: bad setting", "err", err)
		return nil
	}
	if !enabled {
		return nil
	}
	svc, err := trip.New(trip.Config{
		Dir: filepath.Join(cfg.DataDir, "trip"), Offline: offline, NoHamDB: !ham, Refresh: refresh,
		RepeaterBookToken: env.String("REPEATERBOOK_TOKEN", ""), RepeaterBookUA: env.String("REPEATERBOOK_USER_AGENT", ""),
		RepeaterBookStates: env.List("REPEATERBOOK_STATES", nil), Log: log.With("svc", "trip"),
	})
	if err != nil {
		log.Error("trip planner disabled", "err", err)
		return nil
	}
	go svc.Run(ctx)
	return svc
}
