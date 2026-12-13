//go:build ignore

// Cuts a small crop of real terrarium tiles into a committed test fixture:
//
//	go run ./internal/terrain/testdata/cut.go -cache /var/tmp/dem \
//	    -box 39.660,-79.880,39.672,-79.730 -out internal/terrain/testdata/chestnut_ridge.dem
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/sworrl/spectranode/internal/terrain"
)

func main() {
	cache := flag.String("cache", "/var/tmp/dem", "tile cache")
	box := flag.String("box", "", "minLat,minLon,maxLat,maxLon")
	out := flag.String("out", "", "output file")
	zoom := flag.Int("zoom", 11, "zoom")
	flag.Parse()
	var b [4]float64
	for i, p := range strings.Split(*box, ",") {
		b[i], _ = strconv.ParseFloat(strings.TrimSpace(p), 64)
	}
	d := terrain.New(*cache)
	d.Zoom = *zoom
	g, err := d.Crop(context.Background(), b[0], b[1], b[2], b[3])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	f, err := os.Create(*out)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer f.Close()
	if err := terrain.WriteGrid(f, g); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Printf("%d×%d px at z%d, origin %d,%d\n", g.W, g.H, g.Zoom, g.X0, g.Y0)
}
