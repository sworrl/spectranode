package js8

import (
	"fmt"
	"strings"
)

// GridToLatLon returns the centre of a 4-, 6- or 8-character Maidenhead
// locator (e.g. "EM48", "EM48sp").
func GridToLatLon(grid string) (lat, lon float64, err error) {
	g := strings.ToUpper(strings.TrimSpace(grid))
	if n := len(g); n != 4 && n != 6 && n != 8 {
		return 0, 0, fmt.Errorf("grid %q: want 4, 6 or 8 characters", grid)
	}
	in := func(c byte, lo, hi byte) bool { return c >= lo && c <= hi }
	if !in(g[0], 'A', 'R') || !in(g[1], 'A', 'R') || !in(g[2], '0', '9') || !in(g[3], '0', '9') {
		return 0, 0, fmt.Errorf("grid %q: invalid field/square", grid)
	}
	lon = float64(g[0]-'A')*20 + float64(g[2]-'0')*2 - 180
	lat = float64(g[1]-'A')*10 + float64(g[3]-'0') - 90
	w, h := 2.0, 1.0 // size of the current cell, degrees
	if len(g) >= 6 {
		if !in(g[4], 'A', 'X') || !in(g[5], 'A', 'X') {
			return 0, 0, fmt.Errorf("grid %q: invalid subsquare", grid)
		}
		w, h = w/24, h/24
		lon += float64(g[4]-'A') * w
		lat += float64(g[5]-'A') * h
	}
	if len(g) == 8 {
		if !in(g[6], '0', '9') || !in(g[7], '0', '9') {
			return 0, 0, fmt.Errorf("grid %q: invalid extended square", grid)
		}
		w, h = w/10, h/10
		lon += float64(g[6]-'0') * w
		lat += float64(g[7]-'0') * h
	}
	return lat + h/2, lon + w/2, nil
}
