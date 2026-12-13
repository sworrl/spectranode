package repeaters

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// SourceInfo records one source: how its last import went and its terms.
type SourceInfo struct {
	Count        int       `json:"count"`
	Fetched      time.Time `json:"fetched,omitzero"`
	Error        string    `json:"error,omitempty"`
	URL          string    `json:"url,omitempty"`
	Licence      string    `json:"licence"`
	Terms        string    `json:"terms"`
	Attribution  string    `json:"attribution,omitempty"`
	Redistribute bool      `json:"redistribute"` // may the data leave this station (bulk)? false = keep it local
}

// Store holds every source's rows and the merged view. Safe for
// concurrent use.
type Store struct {
	mu       sync.RWMutex
	path     string
	bySource map[string][]Repeater
	info     map[string]SourceInfo
	merged   []Repeater
	byID     map[string]int // any member id → index in merged
	stats    MergeStats
}

type storeFile struct {
	Sources map[string]SourceInfo `json:"sources"`
	Rows    map[string][]Repeater `json:"rows"`
}

// Open loads the store at path (an empty one if it does not exist yet).
func Open(path string) (*Store, error) {
	s := &Store{path: path, bySource: map[string][]Repeater{}, info: map[string]SourceInfo{}}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		s.remerge()
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	var sf storeFile
	if err := json.NewDecoder(zr).Decode(&sf); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if sf.Rows != nil {
		s.bySource = sf.Rows
	}
	if sf.Sources != nil {
		s.info = sf.Sources
	}
	s.remerge()
	return s, nil
}

// Save writes the store atomically.
func (s *Store) Save() error {
	s.mu.RLock()
	sf := storeFile{Sources: s.info, Rows: s.bySource}
	b, err := json.Marshal(sf)
	s.mu.RUnlock()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	zw := gzip.NewWriter(f)
	_, err = zw.Write(b)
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
	return os.Rename(tmp, s.path)
}

// Replace swaps in one source's rows and re-merges.
func (s *Store) Replace(source string, rows []Repeater, info SourceInfo) {
	s.mu.Lock()
	info.Count = len(rows)
	s.bySource[source] = rows
	s.info[source] = info
	s.mu.Unlock()
	s.remerge()
}

// SetError records a failed import without touching the old rows; the
// terms are recorded either way, so the UI can say why a source is empty.
func (s *Store) SetError(source string, info SourceInfo, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	old := s.info[source]
	info.Count, info.Fetched = old.Count, old.Fetched
	info.Error = err.Error()
	s.info[source] = info
}

func (s *Store) remerge() {
	s.mu.Lock()
	defer s.mu.Unlock()
	var all []Repeater
	names := make([]string, 0, len(s.bySource))
	for k := range s.bySource {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		all = append(all, s.bySource[k]...)
	}
	s.merged, s.stats = Merge(all)
	s.byID = make(map[string]int, len(all))
	for i, r := range s.merged {
		for _, id := range r.Members {
			s.byID[id] = i
		}
	}
}

// Sources returns every source's info.
func (s *Store) Sources() map[string]SourceInfo {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[string]SourceInfo, len(s.info))
	for k, v := range s.info {
		out[k] = v
	}
	return out
}

// Stats is the last merge.
func (s *Store) Stats() MergeStats {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.stats
}

// Get finds a repeater by any of its member ids ("hearham:652").
func (s *Store) Get(id string) (Repeater, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if i, ok := s.byID[id]; ok {
		return s.merged[i], true
	}
	return Repeater{}, false
}

// Hit is a repeater with its distance from a query point.
type Hit struct {
	Repeater
	DistKm float64 `json:"dist_km"`
}

// Query selects repeaters. Zero values mean no constraint.
type Query struct {
	Lat, Lon float64
	RadiusKm float64
	Bands    [][2]int64 // output AND input must both lie in one of these (Hz)
	Analog   bool       // analog FM only
	OnAir    bool       // drop rows a source marks off the air
	Open     bool       // drop closed and private
	State    string
	Within   func(lat, lon float64) bool // area test (polygon, corridor)
	Limit    int
}

// InBands reports whether hz lies in one of the bands (any, if none given).
func InBands(hz int64, bands [][2]int64) bool {
	if len(bands) == 0 {
		return true
	}
	for _, b := range bands {
		if hz >= b[0] && hz <= b[1] {
			return true
		}
	}
	return false
}

// Search returns matching repeaters, nearest first (ties by frequency then id).
func (s *Store) Search(q Query) []Hit {
	s.mu.RLock()
	defer s.mu.RUnlock()
	st := StateAbbr(q.State)
	var out []Hit
	for _, r := range s.merged {
		if !InBands(r.OutputHz, q.Bands) || !InBands(r.InputHz, q.Bands) {
			continue
		}
		if q.Analog && !r.Analog {
			continue
		}
		if q.OnAir && r.Status == "off-air" {
			continue
		}
		if q.Open && (r.Use == "closed" || r.Use == "private") {
			continue
		}
		if st != "" && r.State != st {
			continue
		}
		h := Hit{Repeater: r}
		if r.HasLoc && (q.Lat != 0 || q.Lon != 0) {
			h.DistKm = math.Round(distKm(q.Lat, q.Lon, r.Lat, r.Lon)*10) / 10
		}
		if q.RadiusKm > 0 && (!r.HasLoc || h.DistKm > q.RadiusKm) {
			continue
		}
		if q.Within != nil && (!r.HasLoc || !q.Within(r.Lat, r.Lon)) {
			continue
		}
		out = append(out, h)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].DistKm != out[j].DistKm {
			return out[i].DistKm < out[j].DistKm
		}
		if out[i].OutputHz != out[j].OutputHz {
			return out[i].OutputHz < out[j].OutputHz
		}
		return out[i].ID < out[j].ID
	})
	if q.Limit > 0 && len(out) > q.Limit {
		out = out[:q.Limit]
	}
	return out
}

// ---------------------------------------------------------------- downloads

// Fetcher downloads raw source files into a cache dir; a rebuild with
// Offline set works from what is there.
type Fetcher struct {
	CacheDir  string
	UserAgent string
	Offline   bool
	MaxAge    time.Duration
	Client    *http.Client
	Log       func(string, ...any)
}

func (f Fetcher) logf(s string, a ...any) {
	if f.Log != nil {
		f.Log(s, a...)
	}
}

func (f Fetcher) client() *http.Client {
	if f.Client != nil {
		return f.Client
	}
	return &http.Client{Timeout: 5 * time.Minute}
}

// HTTPError carries a non-200 reply (RepeaterBook's 429 wants Retry-After).
type HTTPError struct {
	URL        string
	Status     int
	Body       string
	RetryAfter string
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("%s: HTTP %d %s", e.URL, e.Status, strings.TrimSpace(e.Body))
}

// get fetches url (GET, or POST of body as form when body != "") to dst
// unless a fresh copy is there.
func (f Fetcher) get(ctx context.Context, url, dst string, hdr map[string]string, form string) error {
	if fi, err := os.Stat(dst); err == nil && fi.Size() > 0 && (f.Offline || f.MaxAge <= 0 || time.Since(fi.ModTime()) < f.MaxAge) {
		return nil
	}
	if f.Offline {
		return fmt.Errorf("%s: not cached and offline", filepath.Base(dst))
	}
	method := http.MethodGet
	var body io.Reader
	if form != "" {
		method, body = http.MethodPost, strings.NewReader(form)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", f.UserAgent)
	req.Header.Set("Accept", "application/json, text/csv, */*")
	if form != "" {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := f.client().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 400))
		return &HTTPError{URL: url, Status: resp.StatusCode, Body: string(b), RetryAfter: resp.Header.Get("Retry-After")}
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	tmp := dst + ".part"
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}
	n, err := io.Copy(out, io.LimitReader(resp.Body, 256<<20))
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	f.logf("repeaters: downloaded %s (%d KB)", filepath.Base(dst), n/1024)
	return os.Rename(tmp, dst)
}

func modTime(p string) time.Time {
	if fi, err := os.Stat(p); err == nil {
		return fi.ModTime().UTC()
	}
	return time.Time{}
}
