package main

// Estimated positions of fixed sensors (meters, weather stations) from the
// RSSI of each sighting and where the station was (internal/locate: a
// log-distance fit with a 95% ellipse). Only categories that don't move
// are placed; TPMS and remotes ride in vehicles and pockets.
//
//	GET /api/sensors/{key}/locate
//	GET /api/sensors/locations      every placeable sensor with an estimate

import (
	"errors"
	"math"
	"net/http"
	"sort"
	"strconv"
	"sync"

	"github.com/sworrl/spectranode/internal/locate"
)

var fixedCategories = map[string]bool{"meter": true, "weather": true, "energy": true, "security": true}

type sensorFix struct {
	Key      string           `json:"key"`
	Status   string           `json:"status"` // estimated | needs-geometry | not-fixed
	Reason   string           `json:"reason,omitempty"`
	Estimate *locate.Estimate `json:"estimate,omitempty"`
	// When the user has pinned it: how far the estimate is from the pin,
	// and whether the pin is inside the ellipse (the real-data check).
	PinErrM   *float64 `json:"pin_error_m,omitempty"`
	PinInside *bool    `json:"pin_inside,omitempty"`
	Sightings int      `json:"sightings"`
	Spots     int      `json:"spots"`
	Note      string   `json:"note"`
}

const fixNote = "An estimate from signal strength, not a measurement: RSSI = P0 − 10·n·log10(d) with n = 3 and one P0 per dongle, fitted to every sighting with a position. The ellipse holds the transmitter with about 95% probability if the model holds; walls, terrain and antenna patterns can put it anywhere along the ring."

type fixCache struct {
	mu sync.Mutex
	m  map[string]struct {
		n   int
		fix sensorFix
	}
}

var sensorFixes = fixCache{m: map[string]struct {
	n   int
	fix sensorFix
}{}}

func (st *sensorStore) locate(key string) (sensorFix, bool) {
	st.mu.Lock()
	s := st.byID[key]
	if s == nil {
		st.mu.Unlock()
		return sensorFix{}, false
	}
	cat := s.Category
	var pin *[2]float64
	if s.User != nil && s.User.Lat != nil && s.User.Lon != nil {
		pin = &[2]float64{*s.User.Lat, *s.User.Lon}
	}
	h := st.hist[key]
	obs := make([]locate.Obs, 0, len(h))
	for _, p := range h {
		obs = append(obs, locate.Obs{Lat: p.Lat, Lon: p.Lon, RSSI: p.RSSI, Dev: p.Dev})
	}
	st.mu.Unlock()
	out := sensorFix{Key: key, Note: fixNote}
	if !fixedCategories[cat] {
		out.Status, out.Reason = "not-fixed", "a "+cat+" sensor moves, so it isn't placed"
		return out, true
	}
	sensorFixes.mu.Lock()
	if c, ok := sensorFixes.m[key]; ok && c.n == len(obs) && pinSame(c.fix, pin) {
		sensorFixes.mu.Unlock()
		return c.fix, true
	}
	sensorFixes.mu.Unlock()
	e, err := locate.Fit(obs, locate.DefaultOptions())
	out.Sightings, out.Spots = e.N, e.Spots
	switch {
	case errors.Is(err, locate.ErrGeometry) && e.N < 3:
		out.Status = "needs-geometry"
		out.Reason = "only " + plural(e.N, "sighting") + " with a signal level: rtlamr (the ERT meter decoder) doesn't report one, rtl_433 does."
	case errors.Is(err, locate.ErrGeometry):
		out.Status = "needs-geometry"
		out.Reason = "heard from " + plural(e.Spots, "spot") + " spanning " + meters(e.SpreadM) + ": a single place gives a distance ring, not a point. Needs 3 or more spots spread over 100 m (driving past it does it)."
	case err != nil:
		out.Status, out.Reason = "needs-geometry", err.Error()
	default:
		out.Status, out.Estimate = "estimated", &e
		if pin != nil {
			d := haversineM(e.Lat, e.Lon, pin[0], pin[1])
			d = math.Round(d)
			out.PinErrM = &d
			in := insideEllipse(e, pin[0], pin[1])
			out.PinInside = &in
		}
	}
	sensorFixes.mu.Lock()
	sensorFixes.m[key] = struct {
		n   int
		fix sensorFix
	}{len(obs), out}
	sensorFixes.mu.Unlock()
	return out, true
}

func pinSame(f sensorFix, pin *[2]float64) bool { return (f.PinErrM != nil) == (pin != nil) }

func plural(n int, w string) string {
	if n == 1 {
		return "1 " + w
	}
	return strconv.Itoa(n) + " " + w + "s"
}

func meters(m float64) string {
	if m >= 1000 {
		return strconv.Itoa(int(math.Round(m/100))/10) + "." + strconv.Itoa(int(math.Round(m/100))%10) + " km"
	}
	return strconv.Itoa(int(math.Round(m))) + " m"
}

func haversineM(la1, lo1, la2, lo2 float64) float64 {
	r := math.Pi / 180
	x := math.Sin((la2-la1)*r/2)*math.Sin((la2-la1)*r/2) + math.Cos(la1*r)*math.Cos(la2*r)*math.Sin((lo2-lo1)*r/2)*math.Sin((lo2-lo1)*r/2)
	return 2 * 6371008.8 * math.Asin(math.Sqrt(x))
}

func insideEllipse(e locate.Estimate, lat, lon float64) bool {
	kx := 6371008.8 * math.Cos(e.Lat*math.Pi/180) * math.Pi / 180
	ky := 6371008.8 * math.Pi / 180
	dx, dy := (lon-e.Lon)*kx, (lat-e.Lat)*ky
	th := (90 - e.AxisDeg) * math.Pi / 180
	u := dx*math.Cos(th) + dy*math.Sin(th)
	v := -dx*math.Sin(th) + dy*math.Cos(th)
	a, b := math.Max(e.SemiMajorM, 1), math.Max(e.SemiMinorM, 1)
	return (u/a)*(u/a)+(v/b)*(v/b) <= 1
}

func (st *sensorStore) locateRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/sensors/{key}/locate", func(w http.ResponseWriter, r *http.Request) {
		f, ok := st.locate(r.PathValue("key"))
		if !ok {
			http.Error(w, "no such sensor", http.StatusNotFound)
			return
		}
		writeJSON(w, f)
	})
	mux.HandleFunc("GET /api/sensors/locations", func(w http.ResponseWriter, _ *http.Request) {
		st.mu.Lock()
		var keys []string
		for k, s := range st.byID {
			if fixedCategories[s.Category] {
				keys = append(keys, k)
			}
		}
		st.mu.Unlock()
		sort.Strings(keys)
		out := map[string]any{"note": fixNote}
		var est []sensorFix
		var waiting int
		for _, k := range keys {
			f, _ := st.locate(k)
			if f.Status == "estimated" {
				est = append(est, f)
			} else {
				waiting++
			}
		}
		if est == nil {
			est = []sensorFix{}
		}
		out["estimated"], out["waiting_for_geometry"] = est, waiting
		writeJSON(w, out)
	})
}
