// Package trip plans a radio for a trip: given where you are going and
// what you carry, it ranks the local repeaters by whether they will
// actually work from there (terrain and link budget, both ways), fills the
// rest of the memories with calling channels and the NOAA Weather Radio
// transmitters that cover the area, and explains every pick. It never
// invents a repeater, a tone or a terrain profile: what no source says is
// left out or marked unknown.
package trip

import (
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/sworrl/spectranode/internal/repeaters"
)

// Area is where the trip goes. Exactly one of: Center+RadiusKm, Polygon,
// Route(+CorridorKm), State. Points are [lat, lon].
type Area struct {
	Center     []float64   `json:"center,omitempty"`
	RadiusKm   float64     `json:"radius_km,omitempty"`
	Polygon    [][]float64 `json:"polygon,omitempty"`
	Route      [][]float64 `json:"route,omitempty"`
	CorridorKm float64     `json:"corridor_km,omitempty"`
	State      string      `json:"state,omitempty"`
	// From is where reach is judged for a polygon or a state (default: the
	// polygon's centroid; a state has none, so reach is unknown without it).
	From []float64 `json:"from,omitempty"`
}

// Limits keep one request bounded.
const (
	MaxRadiusKm   = 400
	MaxCorridorKm = 100
	MaxPoints     = 5000
)

type pt struct{ lat, lon float64 }

func toPt(p []float64) (pt, error) {
	if len(p) != 2 || p[0] < -90 || p[0] > 90 || p[1] < -180 || p[1] > 180 || (p[0] == 0 && p[1] == 0) {
		return pt{}, fmt.Errorf("bad point %v: want [lat, lon]", p)
	}
	return pt{p[0], p[1]}, nil
}

// area is a validated Area.
type area struct {
	kind     string // circle, polygon, route, state
	center   pt
	radiusKm float64
	poly     []pt
	route    []pt
	cumKm    []float64 // route distance at each vertex
	corrKm   float64
	state    string
	from     *pt
	bbox     [4]float64 // minLat, minLon, maxLat, maxLon (state: filled by the planner)
}

func (a Area) parse() (*area, error) {
	n := 0
	if len(a.Center) > 0 {
		n++
	}
	if len(a.Polygon) > 0 {
		n++
	}
	if len(a.Route) > 0 {
		n++
	}
	if a.State != "" {
		n++
	}
	if n != 1 {
		return nil, errors.New("area: give exactly one of center+radius_km, polygon, route(+corridor_km) or state")
	}
	ar := &area{}
	if len(a.From) > 0 {
		p, err := toPt(a.From)
		if err != nil {
			return nil, fmt.Errorf("area.from: %w", err)
		}
		ar.from = &p
	}
	switch {
	case len(a.Center) > 0:
		c, err := toPt(a.Center)
		if err != nil {
			return nil, fmt.Errorf("area.center: %w", err)
		}
		if a.RadiusKm <= 0 || a.RadiusKm > MaxRadiusKm {
			return nil, fmt.Errorf("area.radius_km must be 0–%d", MaxRadiusKm)
		}
		ar.kind, ar.center, ar.radiusKm = "circle", c, a.RadiusKm
		dLat := a.RadiusKm / 111.2
		dLon := dLat / math.Max(0.05, math.Cos(c.lat*math.Pi/180))
		ar.bbox = [4]float64{c.lat - dLat, c.lon - dLon, c.lat + dLat, c.lon + dLon}
	case len(a.Polygon) > 0:
		if len(a.Polygon) < 3 || len(a.Polygon) > MaxPoints {
			return nil, fmt.Errorf("area.polygon needs 3–%d points", MaxPoints)
		}
		ar.kind = "polygon"
		for _, p := range a.Polygon {
			q, err := toPt(p)
			if err != nil {
				return nil, fmt.Errorf("area.polygon: %w", err)
			}
			ar.poly = append(ar.poly, q)
		}
		ar.bbox = bounds(ar.poly)
		var c pt
		for _, p := range ar.poly {
			c.lat += p.lat / float64(len(ar.poly))
			c.lon += p.lon / float64(len(ar.poly))
		}
		ar.center = c
	case len(a.Route) > 0:
		if len(a.Route) < 2 || len(a.Route) > MaxPoints {
			return nil, fmt.Errorf("area.route needs 2–%d points", MaxPoints)
		}
		if a.CorridorKm == 0 {
			a.CorridorKm = 25
		}
		if a.CorridorKm < 0 || a.CorridorKm > MaxCorridorKm {
			return nil, fmt.Errorf("area.corridor_km must be 0–%d", MaxCorridorKm)
		}
		ar.kind, ar.corrKm = "route", a.CorridorKm
		for _, p := range a.Route {
			q, err := toPt(p)
			if err != nil {
				return nil, fmt.Errorf("area.route: %w", err)
			}
			ar.route = append(ar.route, q)
		}
		ar.cumKm = make([]float64, len(ar.route))
		for i := 1; i < len(ar.route); i++ {
			ar.cumKm[i] = ar.cumKm[i-1] + km(ar.route[i-1], ar.route[i])
		}
		b := bounds(ar.route)
		dLat := a.CorridorKm / 111.2
		dLon := dLat / math.Max(0.05, math.Cos((b[0]+b[2])/2*math.Pi/180))
		ar.bbox = [4]float64{b[0] - dLat, b[1] - dLon, b[2] + dLat, b[3] + dLon}
		ar.center = ar.route[0]
	default:
		st := repeaters.StateAbbr(a.State)
		if st == "" {
			return nil, fmt.Errorf("area.state %q is not a US state", a.State)
		}
		ar.kind, ar.state = "state", st
	}
	return ar, nil
}

func bounds(ps []pt) [4]float64 {
	b := [4]float64{90, 180, -90, -180}
	for _, p := range ps {
		b[0], b[1], b[2], b[3] = math.Min(b[0], p.lat), math.Min(b[1], p.lon), math.Max(b[2], p.lat), math.Max(b[3], p.lon)
	}
	return b
}

func km(a, b pt) float64 {
	r := math.Pi / 180
	h := math.Pow(math.Sin((b.lat-a.lat)*r/2), 2) + math.Cos(a.lat*r)*math.Cos(b.lat*r)*math.Pow(math.Sin((b.lon-a.lon)*r/2), 2)
	return 12742 * math.Asin(math.Min(1, math.Sqrt(h)))
}

// nearestOnRoute projects p onto the route: the closest point, how far it
// is, and how far along the route that point lies. Each segment is
// flattened around its own latitude, which is plenty for corridors of tens
// of km.
func (a *area) nearestOnRoute(p pt) (q pt, distKm, alongKm float64) {
	distKm = math.Inf(1)
	for i := 0; i+1 < len(a.route); i++ {
		s, e := a.route[i], a.route[i+1]
		kx := 111.32 * math.Cos((s.lat+e.lat)/2*math.Pi/180)
		ky := 110.57
		ex, ey := (e.lon-s.lon)*kx, (e.lat-s.lat)*ky
		px, py := (p.lon-s.lon)*kx, (p.lat-s.lat)*ky
		t := 0.0
		if l2 := ex*ex + ey*ey; l2 > 0 {
			t = math.Max(0, math.Min(1, (px*ex+py*ey)/l2))
		}
		c := pt{s.lat + (e.lat-s.lat)*t, s.lon + (e.lon-s.lon)*t}
		if d := km(p, c); d < distKm {
			q, distKm, alongKm = c, d, a.cumKm[i]+km(s, c)
		}
	}
	return q, distKm, alongKm
}

func (a *area) inPolygon(p pt) bool {
	in := false
	for i, j := 0, len(a.poly)-1; i < len(a.poly); j, i = i, i+1 {
		pi, pj := a.poly[i], a.poly[j]
		if (pi.lat > p.lat) != (pj.lat > p.lat) && p.lon < (pj.lon-pi.lon)*(p.lat-pi.lat)/(pj.lat-pi.lat)+pi.lon {
			in = !in
		}
	}
	return in
}

// contains reports whether a repeater at p (in state st) is in the area.
func (a *area) contains(p pt, st string) bool {
	switch a.kind {
	case "circle":
		return km(a.center, p) <= a.radiusKm
	case "polygon":
		return a.inPolygon(p)
	case "route":
		_, d, _ := a.nearestOnRoute(p)
		return d <= a.corrKm
	case "state":
		return strings.EqualFold(st, a.state)
	}
	return false
}

// refPoint is where the handheld is assumed to be when judging a
// repeater at p, and why; ok is false when there is no such place.
func (a *area) refPoint(p pt) (pt, string, bool) {
	switch a.kind {
	case "circle":
		return a.center, "from the area centre", true
	case "polygon":
		if a.from != nil {
			return *a.from, "from area.from", true
		}
		return a.center, "from the polygon's centroid", true
	case "route":
		q, _, along := a.nearestOnRoute(p)
		return q, fmt.Sprintf("from the nearest point of the route (%.0f km along)", along), true
	case "state":
		if a.from != nil {
			return *a.from, "from area.from", true
		}
	}
	return pt{}, "", false
}

// grow pads the bbox by km on every side.
func (a *area) grown(padKm float64) [4]float64 {
	b := a.bbox
	dLat := padKm / 111.2
	dLon := dLat / math.Max(0.05, math.Cos((b[0]+b[2])/2*math.Pi/180))
	return [4]float64{b[0] - dLat, b[1] - dLon, b[2] + dLat, b[3] + dLon}
}

func inBox(b [4]float64, p pt) bool {
	return p.lat >= b[0] && p.lat <= b[2] && p.lon >= b[1] && p.lon <= b[3]
}
