package wx

// NWS public forecast zones: ids, names and outlines (public domain, from
// the NWS zone list the place lexicon already reads and each zone's
// geometry, fetched once and kept on disk). A zone forecast heading names
// counties or towns; this resolves them to zone ids, and a place to the
// zone it is in.

import (
	"math"
	"sort"
	"strings"

	"github.com/sworrl/spectranode/internal/places"
)

// Zone is one NWS public forecast zone.
type Zone struct {
	ID    string         `json:"id"` // WVZ509
	Name  string         `json:"name"`
	State string         `json:"state"` // postal code
	CWA   string         `json:"cwa,omitempty"`
	Lat   float64        `json:"lat"` // a point inside, for labels and distances
	Lon   float64        `json:"lon"`
	Rings [][][2]float64 `json:"rings,omitempty"` // [lon, lat] outer rings (holes dropped), simplified
	BBox  [4]float64     `json:"bbox,omitempty"`  // minLon minLat maxLon maxLat
}

// ZoneDB is the zones near the station.
type ZoneDB struct {
	Zones []Zone `json:"zones"`
	byID  map[string]int
}

// NewZoneDB indexes zones.
func NewZoneDB(zs []Zone) *ZoneDB {
	db := &ZoneDB{Zones: zs, byID: map[string]int{}}
	for i := range db.Zones {
		z := &db.Zones[i]
		if len(z.Rings) > 0 {
			z.BBox = bbox(z.Rings)
			if z.Lat == 0 && z.Lon == 0 {
				z.Lon, z.Lat = ringCentre(z.Rings)
			}
		}
		db.byID[z.ID] = i
	}
	return db
}

// ZonesFromLexicon lists the zones the place lexicon knows (ids and names,
// positioned at their county), for resolving headings before outlines are
// on disk.
func ZonesFromLexicon(l *places.Lexicon) []Zone {
	if l == nil {
		return nil
	}
	var out []Zone
	seen := map[string]bool{}
	for _, e := range l.Entries {
		if e.Kind != places.KindZone {
			continue
		}
		for _, id := range strings.Fields(e.Note) {
			if len(id) != 6 || seen[id] {
				continue
			}
			seen[id] = true
			// the lexicon folds same-named zones of several states into one
			// entry ("MDZ003 OHZ076 PAZ029"): the id says the state, and the
			// fetched outline puts each where it is
			out = append(out, Zone{ID: id, Name: e.Name, State: id[:2], Lat: e.Lat, Lon: e.Lon})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Get returns a zone by id.
func (db *ZoneDB) Get(id string) (Zone, bool) {
	if db == nil {
		return Zone{}, false
	}
	i, ok := db.byID[id]
	if !ok {
		return Zone{}, false
	}
	return db.Zones[i], true
}

// At returns the zone a point is in, or the nearest zone centre within
// 40 km when no outline holds it (outlines not fetched yet).
func (db *ZoneDB) At(lat, lon float64) (Zone, bool) {
	if db == nil {
		return Zone{}, false
	}
	for _, z := range db.Zones {
		if len(z.Rings) == 0 || lon < z.BBox[0] || lon > z.BBox[2] || lat < z.BBox[1] || lat > z.BBox[3] {
			continue
		}
		for _, r := range z.Rings {
			if inRing(r, lon, lat) {
				return z, true
			}
		}
	}
	best, bd := -1, 40.0
	for i, z := range db.Zones {
		if d := distKm(lat, lon, z.Lat, z.Lon); d < bd {
			best, bd = i, d
		}
	}
	if best < 0 {
		return Zone{}, false
	}
	return db.Zones[best], true
}

var dirWords = map[string]bool{"northern": true, "southern": true, "eastern": true, "western": true, "central": true,
	"northeast": true, "northwest": true, "southeast": true, "southwest": true, "north": true, "south": true, "east": true, "west": true,
	"northeastern": true, "northwestern": true, "southeastern": true, "southwestern": true, "extreme": true, "and": true, "upper": true, "lower": true}

// County is the county a zone is named after ("Eastern Tucker" →
// "Tucker"); "" for zones named for terrain ("Ridges of ...").
func (z Zone) County() string {
	n := strings.ToLower(z.Name)
	if strings.Contains(n, " of ") || strings.HasPrefix(n, "ridges") || strings.HasPrefix(n, "higher elevations") {
		return ""
	}
	var rest []string
	for _, w := range strings.Fields(z.Name) {
		if !dirWords[strings.ToLower(w)] {
			rest = append(rest, w)
		}
	}
	return strings.Join(rest, " ")
}

// ForCounty lists the zones named after a county ("Tucker" → Western
// Tucker, Eastern Tucker), best spelling match first, within reach of
// (lat, lon). Whisper's spellings are matched by sound.
func (db *ZoneDB) ForCounty(name string, lat, lon float64) []Zone {
	if db == nil || len(name) < 3 {
		return nil
	}
	type sc struct {
		z   Zone
		sim float64
	}
	var all []sc
	best := 0.0
	for _, z := range db.Zones {
		c := z.County()
		if c == "" {
			continue
		}
		if (lat != 0 || lon != 0) && distKm(lat, lon, z.Lat, z.Lon) > 260 {
			continue
		}
		sim := places.Similarity(name, c)
		if strings.EqualFold(name, c) {
			sim = 1.01
		}
		if sim >= 0.8 {
			all = append(all, sc{z, sim})
			best = max(best, sim)
		}
	}
	var out []Zone
	for _, s := range all {
		if s.sim >= best-0.001 {
			out = append(out, s.z)
		}
	}
	// two counties sound the same in different states: keep the nearer one's zones
	if len(out) > 1 && (lat != 0 || lon != 0) {
		sort.Slice(out, func(i, j int) bool {
			return distKm(lat, lon, out[i].Lat, out[i].Lon) < distKm(lat, lon, out[j].Lat, out[j].Lon)
		})
		st, c := out[0].State, out[0].County()
		k := out[:0]
		for _, z := range out {
			if z.State == st && strings.EqualFold(z.County(), c) {
				k = append(k, z)
			}
		}
		out = k
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// ResolveHeader maps a zone heading to zone ids: counties by name, towns
// by where they are (gz places them). conf is the share of named things
// that resolved.
func (db *ZoneDB) ResolveHeader(h ZoneHeader, gz *Gazetteer, lat, lon float64) (ids []string, names []string, conf float64) {
	set := map[string]bool{}
	n, ok := 0, 0
	add := func(z Zone) {
		if !set[z.ID] {
			set[z.ID] = true
			ids = append(ids, z.ID)
		}
	}
	var counties []string
	for _, c := range h.Counties {
		// "Garrett Tucker" (whisper dropped the comma): two counties, unless
		// the two words are one county's name
		if f := strings.Fields(c); len(f) > 1 && len(db.ForCounty(c, lat, lon)) == 0 {
			counties = append(counties, f...)
			continue
		}
		counties = append(counties, c)
	}
	for _, c := range counties {
		n++
		zs := db.ForCounty(c, lat, lon)
		if len(zs) > 0 {
			ok++
			names = append(names, zs[0].County())
		}
		for _, z := range zs {
			add(z)
		}
	}
	towns := 0
	for _, t := range h.Towns {
		p, found := gz.Match(t, "", lat, lon)
		if !found {
			if len(h.Counties) == 0 {
				n++
			}
			continue
		}
		if z, found := db.At(p.Lat, p.Lon); found {
			towns++
			if len(h.Counties) == 0 { // a heading of towns only: the towns' zones are the forecast's
				n++
				ok++
				add(z)
				names = append(names, p.Name)
			}
		}
	}
	if len(h.Counties) > 0 && towns > 0 && ok < n {
		ok++ // the towns confirm the place even when a county was garbled
	}
	sort.Strings(ids)
	if n > 0 {
		conf = math.Min(1, float64(ok)/float64(n))
	}
	return ids, names, conf
}

func bbox(rs [][][2]float64) [4]float64 {
	b := [4]float64{math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)}
	for _, r := range rs {
		for _, p := range r {
			b[0], b[1], b[2], b[3] = math.Min(b[0], p[0]), math.Min(b[1], p[1]), math.Max(b[2], p[0]), math.Max(b[3], p[1])
		}
	}
	return b
}

// ringCentre is the area centroid of the largest ring.
func ringCentre(rs [][][2]float64) (float64, float64) {
	bi, ba := 0, 0.0
	for i, r := range rs {
		if a := math.Abs(ringArea(r)); a > ba {
			bi, ba = i, a
		}
	}
	r := rs[bi]
	var cx, cy, a float64
	for i := range r {
		j := (i + 1) % len(r)
		f := r[i][0]*r[j][1] - r[j][0]*r[i][1]
		cx += (r[i][0] + r[j][0]) * f
		cy += (r[i][1] + r[j][1]) * f
		a += f
	}
	if a == 0 {
		return r[0][0], r[0][1]
	}
	return cx / (3 * a), cy / (3 * a)
}

func ringArea(r [][2]float64) float64 {
	a := 0.0
	for i := range r {
		j := (i + 1) % len(r)
		a += r[i][0]*r[j][1] - r[j][0]*r[i][1]
	}
	return a / 2
}

func inRing(r [][2]float64, x, y float64) bool {
	in := false
	for i, j := 0, len(r)-1; i < len(r); j, i = i, i+1 {
		if (r[i][1] > y) != (r[j][1] > y) && x < (r[j][0]-r[i][0])*(y-r[i][1])/(r[j][1]-r[i][1])+r[i][0] {
			in = !in
		}
	}
	return in
}

// Simplify thins a ring (Douglas–Peucker, tol in degrees), keeping it closed.
func Simplify(r [][2]float64, tol float64) [][2]float64 {
	if len(r) < 8 {
		return r
	}
	keep := make([]bool, len(r))
	keep[0], keep[len(r)-1] = true, true
	var dp func(a, b int)
	dp = func(a, b int) {
		if b <= a+1 {
			return
		}
		ax, ay, bx, by := r[a][0], r[a][1], r[b][0], r[b][1]
		dx, dy := bx-ax, by-ay
		l := math.Hypot(dx, dy)
		bi, bd := -1, tol
		for i := a + 1; i < b; i++ {
			var d float64
			if l == 0 {
				d = math.Hypot(r[i][0]-ax, r[i][1]-ay)
			} else {
				d = math.Abs(dy*r[i][0]-dx*r[i][1]+bx*ay-by*ax) / l
			}
			if d > bd {
				bi, bd = i, d
			}
		}
		if bi >= 0 {
			keep[bi] = true
			dp(a, bi)
			dp(bi, b)
		}
	}
	// split the closed ring in two so the first point is no special case
	mid := len(r) / 2
	keep[mid] = true
	dp(0, mid)
	dp(mid, len(r)-1)
	out := make([][2]float64, 0, len(r)/4)
	for i, k := range keep {
		if k {
			out = append(out, [2]float64{math.Round(r[i][0]*1e4) / 1e4, math.Round(r[i][1]*1e4) / 1e4})
		}
	}
	return out
}
