// Command freqdb builds and queries SpectraNode's frequency database
// without the scanner service.
//
//	freqdb build  [-data DIR] [-offline]       fetch every source and write DIR/freqdb/freqdb.json.gz
//	freqdb stats  [-data DIR]
//	freqdb search [-data DIR] -lat L -lon L [-radius KM] [-cat a,b] [-min MHz] [-max MHz] [-q text] [-limit N]
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/sworrl/spectranode/internal/freqdb"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: freqdb build|stats|search [flags]")
		os.Exit(2)
	}
	cmd := os.Args[1]
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	data := fs.String("data", envOr("DATA_DIR", "/data"), "data directory")
	offline := fs.Bool("offline", false, "use cached raw files only")
	ua := fs.String("ua", "SpectraNode-freqdb/1.0 (+https://github.com/sworrl/spectranode)", "User-Agent for downloads")
	lat := fs.Float64("lat", 0, "latitude")
	lon := fs.Float64("lon", 0, "longitude")
	radius := fs.Float64("radius", 0, "radius km")
	cat := fs.String("cat", "", "categories, comma separated")
	minMHz := fs.Float64("min", 0, "min MHz")
	maxMHz := fs.Float64("max", 0, "max MHz")
	text := fs.String("q", "", "text")
	limit := fs.Int("limit", 50, "max rows")
	asJSON := fs.Bool("json", false, "JSON output")
	fs.Parse(os.Args[2:])
	path := filepath.Join(*data, "freqdb", "freqdb.json.gz")
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	switch cmd {
	case "build":
		db, err := freqdb.Load(path)
		if err != nil {
			db = freqdb.New()
		}
		im := freqdb.Importer{CacheDir: filepath.Join(*data, "freqdb", "raw"), UserAgent: *ua, Offline: *offline,
			MaxAge: 7 * 24 * time.Hour, Log: func(f string, a ...any) { fmt.Printf(f+"\n", a...) },
			RepeaterBookToken: os.Getenv("REPEATERBOOK_TOKEN"), RepeaterBookUA: os.Getenv("REPEATERBOOK_USER_AGENT"), RepeaterBookStates: splitList(os.Getenv("REPEATERBOOK_STATES")),
			RepeaterBookCountry: envOr("REPEATERBOOK_COUNTRY", "United States")}
		errs := im.RunAll(ctx, db)
		if err := db.Save(path); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		printStats(db)
		if len(errs) > 0 {
			os.Exit(3)
		}
	case "stats":
		db := mustLoad(path)
		printStats(db)
	case "search":
		db := mustLoad(path)
		q := freqdb.Query{Lat: *lat, Lon: *lon, RadiusKm: *radius, MinHz: int64(*minMHz * 1e6), MaxHz: int64(*maxMHz * 1e6), Text: *text, Limit: *limit, SortBy: "distance"}
		if *cat != "" {
			q.Categories = strings.Split(*cat, ",")
		}
		hits := db.Search(q)
		if *asJSON {
			json.NewEncoder(os.Stdout).Encode(hits)
			return
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "MHz\tmode\tcategory\tname\tcity\tkm")
		for _, h := range hits {
			fmt.Fprintf(tw, "%.4f\t%s\t%s\t%s\t%s\t%.1f\n", float64(h.FreqHz)/1e6, h.Mode, h.Category, h.Name, strings.TrimSpace(h.City+" "+h.State), h.DistKm)
		}
		tw.Flush()
	default:
		fmt.Fprintln(os.Stderr, "unknown command", cmd)
		os.Exit(2)
	}
}

func mustLoad(path string) *freqdb.DB {
	db, err := freqdb.Load(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	return db
}

func printStats(db *freqdb.DB) {
	b, _ := json.MarshalIndent(db.Stats(freqdb.R820T), "", "  ")
	fmt.Println(string(b))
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
