package hamdb

import (
	"encoding/gob"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/sworrl/spectranode/internal/lossless"
)

// License is one licence as the API returns it.
type License struct {
	Call         string  `json:"call"`
	Name         string  `json:"name"` // as filed: "Last, First M" for people, the club's name for clubs
	Class        string  `json:"class,omitempty"`
	ClassName    string  `json:"class_name,omitempty"`
	Club         bool    `json:"club,omitempty"` // has a trustee: club, military recreation or RACES licence
	Trustee      string  `json:"trustee,omitempty"`
	PrevCall     string  `json:"previous_call,omitempty"`
	PrevClass    string  `json:"previous_class,omitempty"`
	City         string  `json:"city,omitempty"`
	State        string  `json:"state,omitempty"`
	ZIP          string  `json:"zip,omitempty"`
	FRN          string  `json:"frn,omitempty"`
	Status       string  `json:"status"`
	Granted      string  `json:"granted,omitempty"` // YYYY-MM-DD
	Expires      string  `json:"expires,omitempty"`
	LastAction   string  `json:"last_action,omitempty"`
	Lat          float64 `json:"lat,omitempty"`
	Lon          float64 `json:"lon,omitempty"`
	LocPrecision string  `json:"loc_precision"` // "zip": the ZCTA point of the mailing ZIP, never the station; "none"
	ULSID        uint32  `json:"uls_id"`
}

// Hit is a licence with its distance from a query point.
type Hit struct {
	License
	DistKm float64 `json:"dist_km"`
}

// Meta describes how the database was built.
type Meta struct {
	Built       time.Time  `json:"built"`
	Dumps       []DumpInfo `json:"dumps"`
	ZCTAFile    string     `json:"zcta_file"`
	ZCTAs       int        `json:"zctas"`
	Records     int        `json:"records"`
	WithLoc     int        `json:"with_location"`
	Inactive    bool       `json:"includes_inactive"`
	Terms       string     `json:"terms"`
	Attribution string     `json:"attribution"`
}

// Terms of both sources.
const (
	Terms       = "FCC ULS public data files and US Census Gazetteer: US federal government works, public domain. Positions are ZIP-code points of mailing addresses, not station locations."
	Attribution = "FCC Universal Licensing System; US Census Bureau Gazetteer (ZCTA)"
)

// DB is the loaded database. Safe for concurrent reads.
type DB struct {
	mu    sync.RWMutex
	meta  Meta
	recs  []rec // sorted by call
	zips  map[string][]int32
	zpt   map[string]LatLon // only ZIPs that have licences
	state map[string][]int32
	box   map[string][4]float64
}

// On disk: gob, gzip — Meta, the record count, then the records in chunks
// of snapshotChunk. One 800k-element slice would make gob hold a second
// full copy while decoding; chunks keep that garbage small.
const snapshotChunk = 20_000

type snapHead struct {
	Version int
	Meta    Meta
	Count   int
}

// Build makes a DB from imported records.
func Build(recs []rec, meta Meta) *DB {
	meta.Records = len(recs)
	meta.WithLoc = 0
	for _, r := range recs {
		if r.HasLoc {
			meta.WithLoc++
		}
	}
	meta.Terms, meta.Attribution = Terms, Attribution
	db := &DB{meta: meta, recs: recs}
	db.index()
	return db
}

func (db *DB) index() {
	db.zips, db.zpt, db.state, db.box = map[string][]int32{}, map[string]LatLon{}, map[string][]int32{}, map[string][4]float64{}
	lats, lons := map[string][]float64{}, map[string][]float64{}
	for i, r := range db.recs {
		db.state[r.State] = append(db.state[r.State], int32(i))
		if r.HasLoc {
			db.zips[r.ZIP] = append(db.zips[r.ZIP], int32(i))
			db.zpt[r.ZIP] = LatLon{r.Lat, r.Lon}
			lats[r.State] = append(lats[r.State], float64(r.Lat))
			lons[r.State] = append(lons[r.State], float64(r.Lon))
		}
	}
	// A state's extent from where its licensees' ZIPs are, trimmed at the
	// 0.5th/99.5th percentiles: a WV licensee with a Florida ZIP is a typo
	// or a snowbird and should not stretch the box across five states.
	for st, la := range lats {
		lo := lons[st]
		if len(la) < 20 {
			continue
		}
		sort.Float64s(la)
		sort.Float64s(lo)
		q := func(v []float64, f float64) float64 { return v[int(f*float64(len(v)-1))] }
		db.box[st] = [4]float64{q(la, 0.005), q(lo, 0.005), q(la, 0.995), q(lo, 0.995)}
	}
}

// Save writes the snapshot atomically (gob, zstd; see internal/lossless).
// A legacy .gob.gz next to it is removed once the new file is in place.
func (db *DB) Save(path string) error {
	db.mu.RLock()
	defer db.mu.RUnlock()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	zw, err := lossless.NewWriter(f, lossless.Best)
	if err != nil {
		f.Close()
		return err
	}
	enc := gob.NewEncoder(zw)
	err = enc.Encode(snapHead{Version: 1, Meta: db.meta, Count: len(db.recs)})
	for i := 0; err == nil && i < len(db.recs); i += snapshotChunk {
		err = enc.Encode(db.recs[i:min(i+snapshotChunk, len(db.recs))])
	}
	if cerr := zw.Close(); err == nil {
		err = cerr
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	if strings.HasSuffix(path, ".zst") {
		os.Remove(strings.TrimSuffix(path, ".zst") + ".gz")
	}
	return nil
}

// Load reads a snapshot written by Save, zstd or (older) gzip. A missing
// x.gob.zst falls back to x.gob.gz.
func Load(path string) (*DB, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) && strings.HasSuffix(path, ".zst") {
		f, err = os.Open(strings.TrimSuffix(path, ".zst") + ".gz")
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	zr, err := lossless.Decompressing(f)
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	dec := gob.NewDecoder(zr)
	var h snapHead
	if err := dec.Decode(&h); err != nil {
		return nil, err
	}
	if h.Version != 1 || h.Count < 0 || h.Count > 10_000_000 {
		return nil, fmt.Errorf("%s: unknown snapshot version %d", path, h.Version)
	}
	recs := make([]rec, 0, h.Count)
	for len(recs) < h.Count {
		var chunk []rec
		if err := dec.Decode(&chunk); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		recs = append(recs, chunk...)
	}
	// Re-intern after decoding: gob gives every row its own copy of "WV".
	in := map[string]string{}
	ii := func(v string) string {
		if w, ok := in[v]; ok {
			return w
		}
		in[v] = v
		return v
	}
	for i := range recs {
		r := &recs[i]
		r.City, r.State, r.ZIP = ii(r.City), ii(r.State), ii(r.ZIP)
	}
	db := &DB{meta: h.Meta, recs: recs}
	db.index()
	debug.FreeOSMemory() // hand the decoding garbage back now, not at the next GC cycle
	return db, nil
}

// Meta returns the build description.
func (db *DB) Meta() Meta {
	db.mu.RLock()
	defer db.mu.RUnlock()
	return db.meta
}

func day(d int32) string {
	if d == 0 {
		return ""
	}
	return time.Unix(int64(d)*86400, 0).UTC().Format("2006-01-02")
}

func (r rec) license() License {
	l := License{Call: r.Call, Name: r.Name, Trustee: r.Trustee, Club: r.Trustee != "", PrevCall: r.PrevCall,
		City: r.City, State: r.State, ZIP: r.ZIP, FRN: r.FRN, Granted: day(r.Granted), Expires: day(r.Expires),
		LastAction: day(r.LastAction), LocPrecision: "none", ULSID: r.USI}
	if r.Class != 0 {
		l.Class = string(r.Class)
		l.ClassName = ClassNames[l.Class]
	}
	if r.PrevClass != 0 {
		l.PrevClass = string(r.PrevClass)
	}
	if r.Status != 0 {
		l.Status = string(r.Status)
	}
	if r.HasLoc {
		// Rounded to what a ZIP point means: ~100 m is already generous.
		l.Lat, l.Lon = math.Round(float64(r.Lat)*1e4)/1e4, math.Round(float64(r.Lon)*1e4)/1e4
		l.LocPrecision = "zip"
	}
	return l
}

// Call looks up a call sign (case-insensitive, portable suffixes such as
// "/P" or "/M" ignored).
func (db *DB) Call(call string) (License, bool) {
	call = NormalizeCall(call)
	db.mu.RLock()
	defer db.mu.RUnlock()
	i := sort.Search(len(db.recs), func(i int) bool { return db.recs[i].Call >= call })
	if i < len(db.recs) && db.recs[i].Call == call {
		return db.recs[i].license(), true
	}
	return License{}, false
}

// NormalizeCall upper-cases a call and drops a "/x" suffix or prefix
// (portable indicators), keeping the longest part.
func NormalizeCall(c string) string {
	c = strings.ToUpper(strings.TrimSpace(c))
	if strings.Contains(c, "/") {
		best := ""
		for _, p := range strings.Split(c, "/") {
			if len(p) > len(best) {
				best = p
			}
		}
		c = best
	}
	return c
}

func distKm(lat1, lon1, lat2, lon2 float64) float64 {
	r := math.Pi / 180
	a := math.Pow(math.Sin((lat2-lat1)*r/2), 2) + math.Cos(lat1*r)*math.Cos(lat2*r)*math.Pow(math.Sin((lon2-lon1)*r/2), 2)
	return 12742 * math.Asin(math.Min(1, math.Sqrt(a)))
}

// Page bounds a listing. Limit is capped at MaxPage.
type Page struct{ Offset, Limit int }

// MaxPage is the most rows one call returns.
const MaxPage = 1000

func (p Page) clamp() Page {
	if p.Limit <= 0 {
		p.Limit = 100
	}
	p.Limit = min(p.Limit, MaxPage)
	p.Offset = max(p.Offset, 0)
	return p
}

// Near lists licences whose ZIP point lies within radiusKm, nearest first
// (ties by call). Every licence in one ZIP is at the same point, so the
// scan is over ZIPs, not licences.
func (db *DB) Near(lat, lon, radiusKm float64, p Page) (total int, out []Hit) {
	p = p.clamp()
	db.mu.RLock()
	defer db.mu.RUnlock()
	type z struct {
		zip string
		d   float64
	}
	var zs []z
	dLat := radiusKm / 111.2
	for zip, pt := range db.zpt {
		if math.Abs(float64(pt.Lat)-lat) > dLat+0.01 {
			continue
		}
		if d := distKm(lat, lon, float64(pt.Lat), float64(pt.Lon)); d <= radiusKm {
			zs = append(zs, z{zip, d})
		}
	}
	sort.Slice(zs, func(i, j int) bool {
		if zs[i].d != zs[j].d {
			return zs[i].d < zs[j].d
		}
		return zs[i].zip < zs[j].zip
	})
	for _, zz := range zs {
		for _, i := range db.zips[zz.zip] { // already in call order
			if total >= p.Offset && len(out) < p.Limit {
				out = append(out, Hit{License: db.recs[i].license(), DistKm: math.Round(zz.d*10) / 10})
			}
			total++
		}
	}
	return total, out
}

// Filter selects licences by ZIP, city and/or state (all optional, ANDed;
// at least one required). Results are in call order.
type Filter struct{ ZIP, City, State string }

// ErrNoFilter is returned by Find with an empty filter.
var ErrNoFilter = errors.New("give a zip, city or state")

// Find lists licences matching f.
func (db *DB) Find(f Filter, p Page) (int, []License, error) {
	p = p.clamp()
	f.ZIP = strings.TrimSpace(f.ZIP)
	if len(f.ZIP) > 5 {
		f.ZIP = f.ZIP[:5]
	}
	f.City, f.State = strings.ToUpper(strings.TrimSpace(f.City)), strings.ToUpper(strings.TrimSpace(f.State))
	db.mu.RLock()
	defer db.mu.RUnlock()
	var idx []int32
	switch {
	case f.ZIP != "":
		idx = db.zips[f.ZIP]
		if idx == nil { // a ZIP with no ZCTA point: scan
			for i, r := range db.recs {
				if r.ZIP == f.ZIP {
					idx = append(idx, int32(i))
				}
			}
		}
	case f.State != "":
		idx = db.state[f.State]
	case f.City != "":
		for i := range db.recs {
			idx = append(idx, int32(i))
		}
	default:
		return 0, nil, ErrNoFilter
	}
	total := 0
	var out []License
	for _, i := range idx {
		r := db.recs[i]
		if (f.State != "" && r.State != f.State) || (f.City != "" && r.City != f.City) {
			continue
		}
		if total >= p.Offset && len(out) < p.Limit {
			out = append(out, r.license())
		}
		total++
	}
	return total, out, nil
}

// StateBounds is the extent of a state's licensees' ZIP points
// [minLat, minLon, maxLat, maxLon]: a usable stand-in for the state's own
// outline, from data we already hold.
func (db *DB) StateBounds(state string) ([4]float64, bool) {
	db.mu.RLock()
	defer db.mu.RUnlock()
	b, ok := db.box[strings.ToUpper(state)]
	return b, ok
}

// Stats counts licences by state and class.
type Stats struct {
	Meta    Meta           `json:"meta"`
	ByState map[string]int `json:"by_state"`
	ByClass map[string]int `json:"by_class"`
	Clubs   int            `json:"clubs"`
}

func (db *DB) Stats() Stats {
	db.mu.RLock()
	defer db.mu.RUnlock()
	s := Stats{Meta: db.meta, ByState: map[string]int{}, ByClass: map[string]int{}}
	for _, r := range db.recs {
		s.ByState[r.State]++
		c := "club/other"
		if r.Class != 0 {
			c = ClassNames[string(r.Class)]
		}
		s.ByClass[c]++
		if r.Trustee != "" {
			s.Clubs++
		}
	}
	return s
}
