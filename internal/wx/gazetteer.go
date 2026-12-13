package wx

import (
	"math"
	"strings"

	"github.com/sworrl/spectranode/internal/places"
)

// Place is a town with a position.
type Place struct {
	Name  string
	State string // full name, as NWR says it
	Lat   float64
	Lon   float64
}

// Gazetteer resolves the town names the roundup reads (as transcribed,
// so often misspelled) to real towns with positions. It is built offline
// from the station's place lexicon (internal/places: Census towns, NWS
// observation sites and river gauges), the same one the transcripts are
// corrected with, and from the frequency database's broadcast licences,
// whose community of licence is a town and whose transmitter is near it.
type Gazetteer struct {
	places []Place
	keys   []string
	lex    *places.Lexicon
	byKey  map[string][]places.Entry // lexicon towns and sites by spoken key
	gauges []places.Entry
}

// WithLexicon adds the place lexicon to a gazetteer: its towns and sites
// are tried first, its gauges name the river report's.
//
// What the lexicon already holds for per-zone work, so it need not be
// fetched again (internal/places, cached under DATA_DIR/places/raw,
// public domain):
//
//   - NWS forecast zones: entries of kind places.KindZone, Name the zone
//     name ("Eastern Tucker"), Note the zone id ("WVZ510"), position the
//     county the name mentions. Raw: nws/zones-{ST}.json.zst, the reply
//     of api.weather.gov/zones?type=forecast&area={ST} (zone id, name,
//     cwa, observationStations; geometry is null in that listing and must
//     be asked for per zone with /zones/forecast/{id}?include_geometry=true).
//   - The towns each zone forecast lists ("Including the cities of ..."):
//     entries of kind places.KindLocal with Note "zfp", placed at the zone's
//     county. Raw: nws/zfp-{WFO}-text-{n}.json.zst (the last eight ZFP
//     issuances per office).
//   - River gauges: kind places.KindGauge, Name the town, River the river,
//     Note the NWS location id ("PSNW2"), position the gauge. Raw:
//     nwps/gauges-*.json.zst (api.water.noaa.gov/nwps/v1/gauges).
//   - Observation sites the round-up reads: kind places.KindObs, Note the
//     ICAO id ("KMGW"); the airport names as kind places.KindStation.
//
// places.Lexicon.Find(lat, lon, km, kinds...) lists them; the scanner's
// current lexicon is at /api/places and s.places.lexicon() (cmd/scanner/places.go).
func (g *Gazetteer) WithLexicon(l *places.Lexicon) *Gazetteer {
	if g == nil {
		g = &Gazetteer{}
	}
	if l == nil {
		return g
	}
	g.lex, g.byKey = l, map[string][]places.Entry{}
	for _, e := range l.Entries {
		switch e.Kind {
		case places.KindObs, places.KindCity, places.KindCDP, places.KindLocal:
			if e.Lat != 0 || e.Lon != 0 {
				k := places.Key(places.Spoken(e.Name))
				g.byKey[k] = append(g.byKey[k], e)
			}
		case places.KindGauge:
			g.gauges = append(g.gauges, e)
		}
	}
	return g
}

var stateNames = map[string]string{"AL": "Alabama", "AK": "Alaska", "AZ": "Arizona", "AR": "Arkansas", "CA": "California",
	"CO": "Colorado", "CT": "Connecticut", "DE": "Delaware", "DC": "District of Columbia", "FL": "Florida", "GA": "Georgia",
	"HI": "Hawaii", "ID": "Idaho", "IL": "Illinois", "IN": "Indiana", "IA": "Iowa", "KS": "Kansas", "KY": "Kentucky",
	"LA": "Louisiana", "ME": "Maine", "MD": "Maryland", "MA": "Massachusetts", "MI": "Michigan", "MN": "Minnesota",
	"MS": "Mississippi", "MO": "Missouri", "MT": "Montana", "NE": "Nebraska", "NV": "Nevada", "NH": "New Hampshire",
	"NJ": "New Jersey", "NM": "New Mexico", "NY": "New York", "NC": "North Carolina", "ND": "North Dakota", "OH": "Ohio",
	"OK": "Oklahoma", "OR": "Oregon", "PA": "Pennsylvania", "RI": "Rhode Island", "SC": "South Carolina",
	"SD": "South Dakota", "TN": "Tennessee", "TX": "Texas", "UT": "Utah", "VT": "Vermont", "VA": "Virginia",
	"WA": "Washington", "WV": "West Virginia", "WI": "Wisconsin", "WY": "Wyoming", "PR": "Puerto Rico"}

// StateName expands a postal abbreviation.
func StateName(s string) string {
	if n, ok := stateNames[strings.ToUpper(s)]; ok {
		return n
	}
	return s
}

// NewGazetteer averages the positions given for each town.
func NewGazetteer(ps []Place) *Gazetteer {
	type acc struct {
		p   Place
		n   float64
		lat float64
		lon float64
	}
	m := map[string]*acc{}
	for _, p := range ps {
		if p.Name == "" || (p.Lat == 0 && p.Lon == 0) {
			continue
		}
		p.Name, p.State = titleCase(strings.ToLower(p.Name)), StateName(p.State)
		k := key(p.Name) + "|" + p.State
		a := m[k]
		if a == nil {
			a = &acc{p: p}
			m[k] = a
		}
		a.lat += p.Lat
		a.lon += p.Lon
		a.n++
	}
	g := &Gazetteer{}
	for _, a := range m {
		a.p.Lat, a.p.Lon = a.lat/a.n, a.lon/a.n
		g.places = append(g.places, a.p)
		g.keys = append(g.keys, key(a.p.Name))
	}
	return g
}

func key(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if r >= 'a' && r <= 'z' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// Match finds the town a (possibly misheard) name most likely means:
// the closest spelling within about one edit in four letters, preferring
// the named state and then the town nearest the station.
func (g *Gazetteer) Match(name, state string, lat, lon float64) (Place, bool) {
	if g == nil {
		return Place{}, false
	}
	k := key(name)
	if len(k) < 3 {
		return Place{}, false
	}
	if p, ok := g.lexMatch(name, state, lat, lon); ok {
		return p, true
	}
	best, bestScore := -1, math.Inf(1)
	for i, pk := range g.keys {
		if abs(len(pk)-len(k)) > max(1, len(k)/4) {
			continue
		}
		d := lev(k, pk)
		if d > max(1, len(k)/4) {
			continue
		}
		score := float64(d) * 1000
		p := g.places[i]
		if state != "" && p.State != state {
			score += 400
		}
		if lat != 0 || lon != 0 {
			score += distKm(lat, lon, p.Lat, p.Lon) // a near town beats a far one at equal spelling
		}
		if score < bestScore {
			best, bestScore = i, score
		}
	}
	if best < 0 {
		return Place{}, false
	}
	p := g.places[best]
	if (lat != 0 || lon != 0) && distKm(lat, lon, p.Lat, p.Lon) > 500 {
		return Place{}, false // no NWR roundup reaches that far
	}
	return p, true
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

func lev(a, b string) int {
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			c := 1
			if a[i-1] == b[j-1] {
				c = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+c)
		}
		prev, cur = cur, prev
	}
	return prev[len(b)]
}

func distKm(lat1, lon1, lat2, lon2 float64) float64 {
	r := math.Pi / 180
	x := math.Sin((lat2-lat1)*r/2)*math.Sin((lat2-lat1)*r/2) +
		math.Cos(lat1*r)*math.Cos(lat2*r)*math.Sin((lon2-lon1)*r/2)*math.Sin((lon2-lon1)*r/2)
	return 2 * 6371 * math.Asin(math.Sqrt(x))
}

// lexMatch: a lexicon town or observation site spelled as name (the
// transcript is already corrected against the same lexicon), nearest the
// transmitter, the named state first.
func (g *Gazetteer) lexMatch(name, state string, lat, lon float64) (Place, bool) {
	es := g.byKey[places.Key(places.Spoken(name))]
	var best *places.Entry
	bs := math.Inf(1)
	for i := range es {
		e := &es[i]
		sc := 0.0
		if lat != 0 || lon != 0 {
			sc = distKm(lat, lon, e.Lat, e.Lon)
		}
		if state != "" && StateName(e.State) != state {
			sc += 400
		}
		if e.Kind == places.KindObs {
			sc -= 30 // the round-up reads observation sites: place it at the site
		}
		if sc < bs {
			best, bs = e, sc
		}
	}
	if best == nil || (lat != 0 || lon != 0) && distKm(lat, lon, best.Lat, best.Lon) > 500 {
		return Place{}, false
	}
	return Place{Name: best.Name, State: StateName(best.State), Lat: best.Lat, Lon: best.Lon}, true
}

// Gauge resolves a river-report gauge ("the stage at Grays Landing") to
// the NWS forecast point: its name, river and position. river, when the
// report named it, breaks ties.
func (g *Gazetteer) Gauge(name, river string, lat, lon float64) (places.Entry, bool) {
	if g == nil || len(g.gauges) == 0 {
		return places.Entry{}, false
	}
	var best *places.Entry
	bs := 0.0
	for i := range g.gauges {
		e := &g.gauges[i]
		if (lat != 0 || lon != 0) && distKm(lat, lon, e.Lat, e.Lon) > 300 {
			continue
		}
		sim := places.Similarity(name, e.Name)
		if river != "" && places.Similarity(strings.TrimSuffix(river, " River"), strings.TrimSuffix(e.River, " River")) > 0.8 {
			sim += 0.1 // two Franklins: the report said which river
		}
		if lat != 0 || lon != 0 {
			sim -= 0.02 * distKm(lat, lon, e.Lat, e.Lon) / 300
		}
		if sim > bs {
			best, bs = e, sim
		}
	}
	if best == nil || bs < 0.85 {
		return places.Entry{}, false
	}
	return *best, true
}

// HasGauges reports lexicon river gauges within reach of (lat, lon): when
// it does, a river reading that matches none of them is a misheard name.
func (g *Gazetteer) HasGauges(lat, lon float64) bool {
	if g == nil {
		return false
	}
	for _, e := range g.gauges {
		if distKm(lat, lon, e.Lat, e.Lon) < 150 {
			return true
		}
	}
	return false
}
