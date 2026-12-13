// Command tripdb builds and queries the trip planner's data (licences,
// repeaters, terrain, NOAA Weather Radio) without the console, and can
// serve the same API on its own port.
//
//	tripdb build    [-data DIR] [-offline] [-no-hamdb]     import every source into DIR
//	tripdb serve    [-data DIR] [-addr :8099] [-offline]   serve /api/trip, /api/hamdb, /api/repeaters
//	tripdb plan     [-data DIR] < request.json             print a channel plan
//	tripdb prefetch [-data DIR] -lat L -lon L -radius KM   cache DEM tiles and repeaters for an area
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/sworrl/spectranode/internal/trip"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: tripdb build|serve|plan|prefetch [flags]")
		os.Exit(2)
	}
	cmd := os.Args[1]
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	data := fs.String("data", envOr("TRIP_DIR", "/data/trip"), "data directory")
	offline := fs.Bool("offline", false, "never download")
	noHam := fs.Bool("no-hamdb", false, "skip the FCC licence database")
	addr := fs.String("addr", ":8099", "listen address (serve)")
	lat := fs.Float64("lat", 0, "latitude (prefetch)")
	lon := fs.Float64("lon", 0, "longitude (prefetch)")
	radius := fs.Float64("radius", 50, "radius km (prefetch)")
	fs.Parse(os.Args[2:])
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	svc, err := trip.New(trip.Config{Dir: *data, Offline: *offline, NoHamDB: *noHam, Log: log,
		RepeaterBookToken: os.Getenv("REPEATERBOOK_TOKEN"), RepeaterBookUA: os.Getenv("REPEATERBOOK_USER_AGENT"),
		RepeaterBookStates: splitList(os.Getenv("REPEATERBOOK_STATES"))})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	switch cmd {
	case "build":
		t0 := time.Now()
		svc.LoadNWR(ctx)
		errs := svc.RefreshRepeaters(ctx, nil, false)
		for k, e := range errs {
			fmt.Printf("repeaters %s: %v\n", k, e)
		}
		if !*noHam {
			if err := svc.RefreshHamDB(ctx, false); err != nil {
				fmt.Println("hamdb:", err)
			}
		}
		fmt.Printf("built in %s; on disk: %v\n", time.Since(t0).Round(time.Second), svc.DataDirBytes())
	case "serve":
		go svc.Run(ctx)
		mux := http.NewServeMux()
		svc.Routes(mux)
		srv := &http.Server{Addr: *addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
		go func() { <-ctx.Done(); srv.Shutdown(context.Background()) }()
		log.Info("tripdb listening", "addr", *addr)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	case "plan":
		var req trip.Request
		if err := json.NewDecoder(os.Stdin).Decode(&req); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		p, err := svc.Planner().Plan(ctx, req)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		e := json.NewEncoder(os.Stdout)
		e.SetIndent("", "  ")
		e.Encode(p)
	case "prefetch":
		j, err := svc.Prefetch(trip.Area{Center: []float64{*lat, *lon}, RadiusKm: *radius}, 5000, false)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		for j.Running {
			time.Sleep(time.Second)
			j = svc.Job()
		}
		b, _ := json.MarshalIndent(j, "", "  ")
		fmt.Println(string(b))
	default:
		fmt.Fprintln(os.Stderr, "unknown command", cmd)
		os.Exit(2)
	}
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
