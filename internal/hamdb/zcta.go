package hamdb

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/sworrl/spectranode/internal/lossless"
)

// LatLon is a ZCTA internal point.
type LatLon struct{ Lat, Lon float32 }

// LoadZCTA reads the Census Gazetteer ZCTA file (the .zip or the .txt in
// it). Columns are found by header name, and the delimiter by sniffing:
// the 2025 file is pipe-delimited, earlier years were tab-delimited.
//
// INTPTLAT/INTPTLONG is the Census "internal point": inside the ZCTA (the
// centroid of an odd-shaped one can fall outside it), which is what a "this
// ZIP is about here" position wants.
func LoadZCTA(path string) (map[string]LatLon, error) {
	var r io.Reader
	if strings.HasSuffix(strings.ToLower(path), ".zip") {
		zr, err := lossless.OpenZip(path) // zstd members after the lossless repack
		if err != nil {
			return nil, err
		}
		defer zr.Close()
		for _, f := range zr.File {
			if strings.HasSuffix(strings.ToLower(f.Name), ".txt") {
				rc, err := f.Open()
				if err != nil {
					return nil, err
				}
				defer rc.Close()
				r = rc
				break
			}
		}
		if r == nil {
			return nil, fmt.Errorf("%s: no .txt inside", path)
		}
	} else {
		f, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		r = f
	}
	return parseZCTA(r)
}

func parseZCTA(r io.Reader) (map[string]LatLon, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	if !sc.Scan() {
		return nil, fmt.Errorf("zcta: empty file")
	}
	head := strings.TrimRight(sc.Text(), "\r")
	sep := "\t"
	if strings.Count(head, "|") > strings.Count(head, "\t") {
		sep = "|"
	}
	col := map[string]int{}
	for i, h := range strings.Split(head, sep) {
		col[strings.ToUpper(strings.TrimSpace(h))] = i
	}
	gi, ok1 := col["GEOID"]
	li, ok2 := col["INTPTLAT"]
	oi, ok3 := col["INTPTLONG"]
	if !ok1 || !ok2 || !ok3 {
		return nil, fmt.Errorf("zcta: header lacks GEOID/INTPTLAT/INTPTLONG: %q", head)
	}
	out := make(map[string]LatLon, 34_000)
	for sc.Scan() {
		f := strings.Split(strings.TrimRight(sc.Text(), "\r"), sep)
		if len(f) <= max(gi, li, oi) {
			continue
		}
		lat, e1 := strconv.ParseFloat(strings.TrimSpace(f[li]), 64)
		lon, e2 := strconv.ParseFloat(strings.TrimSpace(f[oi]), 64)
		if e1 != nil || e2 != nil {
			continue
		}
		out[strings.TrimSpace(f[gi])] = LatLon{float32(lat), float32(lon)}
	}
	return out, sc.Err()
}
