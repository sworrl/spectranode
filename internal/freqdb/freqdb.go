// Package freqdb is SpectraNode's own frequency database: every signal we
// know of from public records (FCC broadcast, NOAA Weather Radio, SatNOGS,
// RepeaterBook) plus the fixed national channel plans, in one schema.
//
// It is small enough (tens of thousands of rows) to keep in memory; it is
// stored as gzipped JSON so a Pi can load it in well under a second and a
// person can read it with zcat.
package freqdb

import (
	"compress/gzip"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Categories. Kept as plain strings so new importers can add their own.
const (
	CatBroadcastFM  = "broadcast_fm"
	CatBroadcastAM  = "broadcast_am"
	CatNWR          = "nwr"
	CatHamRepeater  = "ham_repeater"
	CatHamSimplex   = "ham_simplex"
	CatSatellite    = "satellite"
	CatAviation     = "aviation"
	CatMarine       = "marine"
	CatPublicSafety = "public_safety"
	CatBusiness     = "business"
	CatGMRS         = "gmrs"
	CatFRS          = "frs"
	CatMURS         = "murs"
	CatCB           = "cb"
	CatADSB         = "adsb"
	CatAPRS         = "aprs"
	CatAIS          = "ais"
)

// Signal is one frequency we might hear.
type Signal struct {
	ID          string    `json:"id"` // source:source_id
	FreqHz      int64     `json:"freq_hz"`
	BandwidthHz int       `json:"bandwidth_hz,omitempty"`
	Mode        string    `json:"mode"` // WFM NFM AM USB LSB CW DIGITAL (with Digital naming the scheme)
	Digital     string    `json:"digital,omitempty"`
	Category    string    `json:"category"`
	Name        string    `json:"name,omitempty"`
	Callsign    string    `json:"callsign,omitempty"`
	City        string    `json:"city,omitempty"`
	State       string    `json:"state,omitempty"`
	Country     string    `json:"country,omitempty"`
	Lat         float64   `json:"lat,omitempty"`
	Lon         float64   `json:"lon,omitempty"`
	HasLoc      bool      `json:"has_loc,omitempty"`
	ERPkW       float64   `json:"erp_kw,omitempty"`
	HAATm       float64   `json:"haat_m,omitempty"`
	Tone        string    `json:"tone,omitempty"` // CTCSS "100.0" or DCS "D023"
	OffsetHz    int64     `json:"offset_hz,omitempty"`
	NORAD       int       `json:"norad,omitempty"`
	Status      string    `json:"status,omitempty"`
	Notes       string    `json:"notes,omitempty"`
	Source      string    `json:"source"`
	SourceID    string    `json:"source_id,omitempty"`
	Updated     time.Time `json:"updated"`
}

// SourceInfo records how each importer last went.
type SourceInfo struct {
	Count   int       `json:"count"`
	Fetched time.Time `json:"fetched"`
	Error   string    `json:"error,omitempty"`
	Terms   string    `json:"terms,omitempty"`
}

// DB is the in-memory database. Safe for concurrent use.
type DB struct {
	mu      sync.RWMutex
	signals []Signal
	sources map[string]SourceInfo
	built   time.Time
}

type fileFormat struct {
	Built   time.Time             `json:"built"`
	Sources map[string]SourceInfo `json:"sources"`
	Signals []Signal              `json:"signals"`
}

// New returns an empty database.
func New() *DB { return &DB{sources: map[string]SourceInfo{}} }

// Load reads a database file written by Save.
func Load(path string) (*DB, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	var ff fileFormat
	if err := json.NewDecoder(zr).Decode(&ff); err != nil {
		return nil, err
	}
	if ff.Sources == nil {
		ff.Sources = map[string]SourceInfo{}
	}
	db := &DB{signals: ff.Signals, sources: ff.Sources, built: ff.Built}
	db.sort()
	return db, nil
}

// Save writes the database atomically.
func (db *DB) Save(path string) error {
	db.mu.RLock()
	ff := fileFormat{Built: db.built, Sources: db.sources, Signals: db.signals}
	db.mu.RUnlock()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	zw := gzip.NewWriter(f)
	err = json.NewEncoder(zw).Encode(ff)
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
	return os.Rename(tmp, path)
}

// Replace swaps in one source's rows, keeping every other source's.
func (db *DB) Replace(source string, rows []Signal, info SourceInfo) {
	db.mu.Lock()
	defer db.mu.Unlock()
	kept := db.signals[:0:0]
	for _, s := range db.signals {
		if s.Source != source {
			kept = append(kept, s)
		}
	}
	db.signals = append(kept, rows...)
	info.Count = len(rows)
	db.sources[source] = info
	db.built = time.Now().UTC()
	db.sortLocked()
}

// SetSourceError records a failed import without touching the old rows.
func (db *DB) SetSourceError(source string, err error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	info := db.sources[source]
	info.Error = err.Error()
	db.sources[source] = info
}

func (db *DB) sort() {
	db.mu.Lock()
	defer db.mu.Unlock()
	db.sortLocked()
}

func (db *DB) sortLocked() {
	sort.SliceStable(db.signals, func(i, j int) bool { return db.signals[i].FreqHz < db.signals[j].FreqHz })
}

// Stats summarises the database.
type Stats struct {
	Built      time.Time             `json:"built"`
	Total      int                   `json:"total"`
	Receivable int                   `json:"receivable"`
	ByCategory map[string]int        `json:"by_category"`
	Sources    map[string]SourceInfo `json:"sources"`
}

// Stats counts rows by category and source.
func (db *DB) Stats(hw Hardware) Stats {
	db.mu.RLock()
	defer db.mu.RUnlock()
	st := Stats{Built: db.built, Total: len(db.signals), ByCategory: map[string]int{}, Sources: map[string]SourceInfo{}}
	for _, s := range db.signals {
		st.ByCategory[s.Category]++
		if hw.Receivable(s.FreqHz) {
			st.Receivable++
		}
	}
	for k, v := range db.sources {
		st.Sources[k] = v
	}
	return st
}

// Hardware is the tuning range of our receivers.
type Hardware struct{ MinHz, MaxHz int64 }

// R820T is a generic RTL-SDR's usable range without direct sampling.
var R820T = Hardware{MinHz: 24_000_000, MaxHz: 1_766_000_000}

// Receivable reports whether f is inside the tuning range.
func (h Hardware) Receivable(f int64) bool { return f >= h.MinHz && f <= h.MaxHz }

// Query selects signals. Zero values mean "no constraint". Signals without
// a location (channel plans, satellites) pass any radius filter: they are
// usable everywhere.
type Query struct {
	Lat, Lon   float64
	RadiusKm   float64 // needs Lat/Lon
	MinHz      int64
	MaxHz      int64
	Categories []string
	Text       string // call sign, name, city, notes
	Receivable *Hardware
	LocalOnly  bool // drop rows without a location
	SortBy     string
	Limit      int
}

// Hit is a query result with distance from the query point.
type Hit struct {
	Signal
	DistKm     float64 `json:"dist_km,omitempty"`
	Receivable bool    `json:"receivable"`
}

// DistKm is the great-circle distance.
func DistKm(lat1, lon1, lat2, lon2 float64) float64 {
	r := math.Pi / 180
	a := math.Pow(math.Sin((lat2-lat1)*r/2), 2) + math.Cos(lat1*r)*math.Cos(lat2*r)*math.Pow(math.Sin((lon2-lon1)*r/2), 2)
	return 12742 * math.Asin(math.Min(1, math.Sqrt(a)))
}

// Search runs a query. Results sort by frequency unless SortBy is "distance".
func (db *DB) Search(q Query) []Hit {
	db.mu.RLock()
	defer db.mu.RUnlock()
	cats := map[string]bool{}
	for _, c := range q.Categories {
		if c = strings.TrimSpace(c); c != "" {
			cats[c] = true
		}
	}
	text := strings.ToLower(strings.TrimSpace(q.Text))
	hw := R820T
	if q.Receivable != nil {
		hw = *q.Receivable
	}
	var out []Hit
	for _, s := range db.signals {
		if q.MinHz > 0 && s.FreqHz < q.MinHz {
			continue
		}
		if q.MaxHz > 0 && s.FreqHz > q.MaxHz {
			break // sorted by frequency
		}
		if len(cats) > 0 && !cats[s.Category] {
			continue
		}
		if q.Receivable != nil && !q.Receivable.Receivable(s.FreqHz) {
			continue
		}
		if q.LocalOnly && !s.HasLoc {
			continue
		}
		h := Hit{Signal: s, Receivable: hw.Receivable(s.FreqHz)}
		if s.HasLoc && (q.Lat != 0 || q.Lon != 0) {
			h.DistKm = math.Round(DistKm(q.Lat, q.Lon, s.Lat, s.Lon)*10) / 10
			if q.RadiusKm > 0 && h.DistKm > q.RadiusKm {
				continue
			}
		}
		if text != "" && !strings.Contains(strings.ToLower(s.Callsign+" "+s.Name+" "+s.City+" "+s.State+" "+s.Notes), text) {
			continue
		}
		out = append(out, h)
	}
	if q.SortBy == "distance" {
		sort.SliceStable(out, func(i, j int) bool {
			if out[i].HasLoc != out[j].HasLoc {
				return out[i].HasLoc
			}
			return out[i].DistKm < out[j].DistKm
		})
	}
	if q.Limit > 0 && len(out) > q.Limit {
		out = out[:q.Limit]
	}
	return out
}

// Nearest returns the best match for a frequency heard at a location: the
// closest located signal within tolHz, else a channel-plan entry.
func (db *DB) Nearest(freqHz int64, tolHz int64, lat, lon float64) (Hit, bool) {
	hits := db.Search(Query{MinHz: freqHz - tolHz, MaxHz: freqHz + tolHz, Lat: lat, Lon: lon})
	if len(hits) == 0 {
		return Hit{}, false
	}
	sort.SliceStable(hits, func(i, j int) bool {
		di, dj := abs64(hits[i].FreqHz-freqHz), abs64(hits[j].FreqHz-freqHz)
		if di != dj {
			return di < dj
		}
		if hits[i].HasLoc != hits[j].HasLoc {
			return hits[i].HasLoc
		}
		return hits[i].DistKm < hits[j].DistKm
	})
	return hits[0], true
}

// Get returns a signal by id.
func (db *DB) Get(id string) (Signal, bool) {
	db.mu.RLock()
	defer db.mu.RUnlock()
	for _, s := range db.signals {
		if s.ID == id {
			return s, true
		}
	}
	return Signal{}, false
}

func abs64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

// ErrNoToken is returned by importers that need a user-supplied credential.
var ErrNoToken = errors.New("not configured: needs a user-supplied token")
