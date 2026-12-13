// Package places is the station's offline place-name lexicon: every town,
// county, river, lake, mountain, forecast zone, weather-observation site,
// river gauge and NOAA Weather Radio transmitter within reach of the
// station, built once from public-domain federal sources (Census, USGS
// GNIS, NWS) and kept on disk, zstd-compressed, so it works with no
// network afterwards. It follows the station: when the station moves far
// from where the lexicon was built, it is rebuilt around the new position
// (from the cached source files when they cover it).
//
// It is used two ways on NOAA Weather Radio transcripts: to bias whisper
// with the names most likely on a transmitter (Prompt), and to set right
// place names whisper misheard (Correct), by sound and spelling, weighted
// by distance and by what the broadcast is reading at that point.
package places

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
)

// Kinds of entry.
const (
	KindCity    = "city"    // incorporated place (city, town, village, borough)
	KindCDP     = "cdp"     // census-designated place
	KindLocal   = "local"   // GNIS populated place (unincorporated community)
	KindCounty  = "county"  // county (name without "County")
	KindZone    = "zone"    // NWS public forecast zone ("Eastern Tucker")
	KindWater   = "water"   // river, creek, run, fork, branch
	KindLake    = "lake"    // lake, reservoir
	KindHigh    = "high"    // summit, ridge, gap, range ("Backbone Mountain")
	KindObs     = "obs"     // weather-observation (ASOS/AWOS) site, as the round-up names it
	KindGauge   = "gauge"   // NWS river forecast point: the town ("Parsons")
	KindNWR     = "nwr"     // NWR transmitter site
	KindStation = "station" // airport / station name ("Garrett County Airport")
)

// Entry is one name.
type Entry struct {
	Name  string  `json:"n"`
	Kind  string  `json:"k"`
	State string  `json:"s,omitempty"` // postal code
	Lat   float64 `json:"la,omitempty"`
	Lon   float64 `json:"lo,omitempty"`
	Pop   int     `json:"p,omitempty"`
	// River is the river a gauge is on ("Cheat River"); Note says where
	// the entry came from beyond its kind (ZFP "including the cities of",
	// the station id an obs site was taken from).
	River string   `json:"r,omitempty"`
	Note  string   `json:"o,omitempty"`
	Say   []string `json:"v,omitempty"` // spoken forms, when the spelling is far from the sound
}

// Source is one input with its terms.
type Source struct {
	Name    string    `json:"name"`
	URL     string    `json:"url"`
	Terms   string    `json:"terms"`
	Fetched time.Time `json:"fetched"`
	Count   int       `json:"count"`
	Error   string    `json:"error,omitempty"`
}

// Lexicon is the built name list.
type Lexicon struct {
	Built    time.Time `json:"built"`
	Lat      float64   `json:"lat"`
	Lon      float64   `json:"lon"`
	RadiusKm float64   `json:"radius_km"`
	States   []string  `json:"states"`
	Sources  []Source  `json:"sources"`
	Entries  []Entry   `json:"entries"`

	idx []indexed
	by  map[string][]int // key → entries
}

type indexed struct {
	key, sound string // of the name with its generic word dropped
	full       string // key of the full name
	fsound     string // sound of the full name
	say        [][2]string
}

// Revision is bumped when the correction rules change, so stored
// transcripts are corrected again.
const Revision = "5"

// Version identifies a lexicon's contents and the correction rules, for
// knowing when stored transcripts were corrected with older ones.
func (l *Lexicon) Version() string {
	if l == nil {
		return ""
	}
	return l.Built.UTC().Format("20060102T150405") + "r" + Revision
}

// generic words: a name is compared without them when the transcript
// carries its own ("the Cheat River" → "Cheat").
var generic = map[string]string{"river": KindWater, "creek": KindWater, "run": KindWater, "fork": KindWater, "branch": KindWater,
	"lake": KindLake, "reservoir": KindLake, "county": KindCounty, "mountain": KindHigh, "knob": KindHigh, "ridge": KindHigh}

// spoken expands the abbreviations NWR's voice reads in full.
var spokenAbbr = strings.NewReplacer("St. ", "Saint ", "Mt. ", "Mount ", "Ft. ", "Fort ", "Pt. ", "Point ", "Pt ", "Point ",
	"St ", "Saint ", "Mt ", "Mount ", "Ft ", "Fort ")

// Spoken is the name as read aloud.
func Spoken(name string) string { return spokenAbbr.Replace(name) }

// stem drops a trailing generic word: "Cheat River" → "Cheat", g "river".
func stem(name string) (string, string) {
	f := strings.Fields(name)
	if len(f) > 1 {
		if _, ok := generic[strings.ToLower(f[len(f)-1])]; ok {
			return strings.Join(f[:len(f)-1], " "), strings.ToLower(f[len(f)-1])
		}
	}
	return name, ""
}

func (l *Lexicon) index() {
	l.idx = make([]indexed, len(l.Entries))
	l.by = map[string][]int{}
	for i, e := range l.Entries {
		sp := Spoken(e.Name)
		st, _ := stem(sp)
		x := indexed{key: Key(st), sound: Sound(st), full: Key(sp), fsound: Sound(sp)}
		for _, s := range append(e.Say, pronounce[Key(st)]...) {
			x.say = append(x.say, [2]string{Key(s), Sound(s)})
		}
		l.idx[i] = x
		l.by[x.full] = append(l.by[x.full], i)
		if x.key != x.full {
			l.by[x.key] = append(l.by[x.key], i)
		}
		if k := Key(e.Name); k != x.full {
			l.by[k] = append(l.by[k], i)
		}
	}
}

// Has reports an entry spelled exactly like s (letters only, with or
// without its generic word).
func (l *Lexicon) Has(s string) bool {
	if l == nil {
		return false
	}
	_, ok := l.by[Key(s)]
	return ok
}

// pronounce: names whose spelling is far from how they are said, with
// the way NWR's voice says them written out (so whisper's phonetic
// spelling has something to match).
var pronounce = map[string][]string{
	"youghiogheny": {"yockageny", "yawkagainy", "yaka gainy"},
	"allegheny":    {"alleganey", "alligany", "allegainy"},
	"monongahela":  {"monongaheela", "manongaheela"},
	"monongalia":   {"monongaylia", "monongailya"},
	"conemaugh":    {"conamaw", "connemaw"},
	"kanawha":      {"kanaw", "kanawa"},
	"duquesne":     {"dukane", "dookane"},
	"chartiers":    {"shartiers", "sharteers"},
	"charleroi":    {"sharleroy", "charleroy"},
	"versailles":   {"versails"},
	"buckhannon":   {"buck hannon"},
	"tygart":       {"tie gart", "tygert"},
	"punxsutawney": {"punksatawny"},
	"loyalhanna":   {"loyal hanna"},
	"shenandoah":   {"shenandoa"},
	"rowlesburg":   {"rolesburg", "rollsburg"},
	"terraalta":    {"tera alta"},
	"belington":    {"bellington"},
	"philippi":     {"fillippee", "philippee", "filipee"},
	"ohiopyle":     {"ohio pile"},
	"dulles":       {"dullus"},
	"cheat":        {"cheet"},
	"oakland":      {"okeland"},
}

// Load reads a saved lexicon.
func Load(path string) (*Lexicon, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	d, err := zstd.NewReader(nil)
	if err != nil {
		return nil, err
	}
	defer d.Close()
	raw, err := d.DecodeAll(b, nil)
	if err != nil {
		return nil, err
	}
	var l Lexicon
	if err := json.Unmarshal(raw, &l); err != nil {
		return nil, err
	}
	l.index()
	return &l, nil
}

// Save writes the lexicon zstd-compressed (atomically).
func (l *Lexicon) Save(path string) error {
	raw, err := json.Marshal(l)
	if err != nil {
		return err
	}
	e, err := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedBestCompression))
	if err != nil {
		return err
	}
	b := e.EncodeAll(raw, nil)
	e.Close()
	os.MkdirAll(filepath.Dir(path), 0o755)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// New builds a lexicon from entries (tests, and Build).
func New(es []Entry) *Lexicon {
	l := &Lexicon{Entries: es}
	l.index()
	return l
}

// Stats counts entries per kind.
func (l *Lexicon) Stats() map[string]int {
	m := map[string]int{}
	if l != nil {
		for _, e := range l.Entries {
			m[e.Kind]++
		}
	}
	return m
}

// Covers reports whether the lexicon was built near enough to (lat, lon)
// to serve a station there.
func (l *Lexicon) Covers(lat, lon float64) bool {
	return l != nil && DistKm(l.Lat, l.Lon, lat, lon) < 60
}

// DistKm is the great-circle distance.
func DistKm(lat1, lon1, lat2, lon2 float64) float64 {
	r := math.Pi / 180
	x := math.Sin((lat2-lat1)*r/2)*math.Sin((lat2-lat1)*r/2) +
		math.Cos(lat1*r)*math.Cos(lat2*r)*math.Sin((lon2-lon1)*r/2)*math.Sin((lon2-lon1)*r/2)
	return 2 * 6371 * math.Asin(math.Sqrt(x))
}

// Find returns the entries of the given kinds within km of (lat, lon),
// nearest first (entries without a position last).
func (l *Lexicon) Find(lat, lon, km float64, kinds ...string) []Entry {
	if l == nil {
		return nil
	}
	want := map[string]bool{}
	for _, k := range kinds {
		want[k] = true
	}
	type de struct {
		e Entry
		d float64
	}
	var out []de
	for _, e := range l.Entries {
		if len(want) > 0 && !want[e.Kind] {
			continue
		}
		d := math.Inf(1)
		if e.Lat != 0 || e.Lon != 0 {
			d = DistKm(lat, lon, e.Lat, e.Lon)
			if d > km {
				continue
			}
		}
		out = append(out, de{e, d})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].d < out[j].d })
	es := make([]Entry, len(out))
	for i, x := range out {
		es[i] = x.e
	}
	return es
}

// state names as NWR reads them, for "in Pennsylvania"
var stateNames = map[string]string{"AL": "Alabama", "AK": "Alaska", "AZ": "Arizona", "AR": "Arkansas", "CA": "California",
	"CO": "Colorado", "CT": "Connecticut", "DE": "Delaware", "DC": "District of Columbia", "FL": "Florida", "GA": "Georgia",
	"HI": "Hawaii", "ID": "Idaho", "IL": "Illinois", "IN": "Indiana", "IA": "Iowa", "KS": "Kansas", "KY": "Kentucky",
	"LA": "Louisiana", "ME": "Maine", "MD": "Maryland", "MA": "Massachusetts", "MI": "Michigan", "MN": "Minnesota",
	"MS": "Mississippi", "MO": "Missouri", "MT": "Montana", "NE": "Nebraska", "NV": "Nevada", "NH": "New Hampshire",
	"NJ": "New Jersey", "NM": "New Mexico", "NY": "New York", "NC": "North Carolina", "ND": "North Dakota", "OH": "Ohio",
	"OK": "Oklahoma", "OR": "Oregon", "PA": "Pennsylvania", "RI": "Rhode Island", "SC": "South Carolina",
	"SD": "South Dakota", "TN": "Tennessee", "TX": "Texas", "UT": "Utah", "VT": "Vermont", "VA": "Virginia",
	"WA": "Washington", "WV": "West Virginia", "WI": "Wisconsin", "WY": "Wyoming", "PR": "Puerto Rico"}

// StateCode is the postal code for a state's name ("" if not one).
func StateCode(name string) string {
	for k, v := range stateNames {
		if strings.EqualFold(v, name) {
			return k
		}
	}
	return ""
}
