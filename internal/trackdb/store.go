package trackdb

// On disk:
//
//	wal/<hour>.jsonl.gz       the current hour's raw records, gzip, flushed
//	                          every couple of seconds (crash safety)
//	blocks/YYYY/MM/DD/HH.trk  sealed hours: an index of aircraft (hex,
//	                          point count, time span, bounding box,
//	                          callsigns) then each aircraft's encoded track
//	days/YYYY-MM-DD.json      per-day catalog of aircraft seen
//	settings.json             retention
//
// The current hour lives in memory and in its WAL; on the hour it is
// encoded into a block, the day catalog is updated and the WAL removed. A
// WAL left by a crash is replayed on start.

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sworrl/spectranode/internal/lossless"
)

// Settings is the user's retention policy.
type Settings struct {
	RetentionDays int     `json:"retention_days"`  // 0 = keep forever
	MaxGB         float64 `json:"max_gb"`          // 0 = no cap; else oldest hours go first
	ThinAfterDays int     `json:"thin_after_days"` // 0 = never; else older hours are simplified (lossy)
	ThinMeters    float64 `json:"thin_m"`          // simplification tolerance (default 10 m)
}

// Summary describes one aircraft over a span.
type Summary struct {
	Hex     string    `json:"hex"`
	First   time.Time `json:"first"`
	Last    time.Time `json:"last"`
	Points  int       `json:"points"`
	Flights []string  `json:"flights,omitempty"`
	MinLat  float64   `json:"min_lat"`
	MaxLat  float64   `json:"max_lat"`
	MinLon  float64   `json:"min_lon"`
	MaxLon  float64   `json:"max_lon"`
	Hours   []int64   `json:"hours,omitempty"` // unix hour starts with data (catalog only)
}

// Stats describes the store.
type Stats struct {
	Points        int64     `json:"points"`
	Aircraft      int       `json:"aircraft"`
	Bytes         int64     `json:"bytes"`
	BytesPerPoint float64   `json:"bytes_per_point"`
	Oldest        time.Time `json:"oldest,omitempty"`
	Newest        time.Time `json:"newest,omitempty"`
	Files         int       `json:"files"`
	LiveAircraft  int       `json:"live_aircraft"`
	LivePoints    int       `json:"live_points"`
}

// Store is the track database.
type Store struct {
	dir string

	mu       sync.Mutex
	hour     int64 // unix seconds of the current hour
	cur      map[string]*Builder
	wal      *gzip.Writer
	walF     *os.File
	dirty    bool
	settings Settings
	cache    map[string]*block // recently read blocks
	cacheOrd []string
}

// Open opens (or creates) a store, replaying any WAL left behind.
func Open(dir string) (*Store, error) {
	s := &Store{dir: dir, cur: map[string]*Builder{}, cache: map[string]*block{}, settings: Settings{ThinMeters: 10}}
	for _, d := range []string{"wal", "blocks", "days"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o755); err != nil {
			return nil, err
		}
	}
	if b, err := os.ReadFile(filepath.Join(dir, "settings.json")); err == nil {
		json.Unmarshal(b, &s.settings)
	}
	now := time.Now().Truncate(time.Hour).Unix()
	wals, _ := filepath.Glob(filepath.Join(dir, "wal", "*.jsonl.gz"))
	sort.Strings(wals)
	for _, w := range wals {
		h, err := strconv.ParseInt(strings.TrimSuffix(filepath.Base(w), ".jsonl.gz"), 10, 64)
		if err != nil {
			continue
		}
		bs := map[string]*Builder{}
		readWAL(w, func(r Record) {
			if bs[r.Hex] == nil {
				bs[r.Hex] = NewBuilder(r.Hex)
			}
			bs[r.Hex].Add(r)
		})
		if h == now {
			s.hour, s.cur = h, bs
			continue
		}
		if err := s.seal(h, bs); err != nil {
			return nil, fmt.Errorf("recover %s: %w", w, err)
		}
		os.Remove(w)
	}
	if s.hour == 0 {
		s.hour = now
	}
	if err := s.openWAL(); err != nil {
		return nil, err
	}
	return s, nil
}

func readWAL(path string, f func(Record)) {
	fh, err := os.Open(path)
	if err != nil {
		return
	}
	defer fh.Close()
	z, err := gzip.NewReader(fh)
	if err != nil {
		return
	}
	sc := bufio.NewScanner(z)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() { // a crash leaves a truncated tail: stop there
		if r, err := ParseRecord(sc.Bytes()); err == nil {
			f(r)
		}
	}
}

// openWAL appends to this hour's WAL. gzip members concatenate, so a WAL
// reopened after a restart is still one readable stream.
func (s *Store) openWAL() error {
	f, err := os.OpenFile(filepath.Join(s.dir, "wal", strconv.FormatInt(s.hour, 10)+".jsonl.gz"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	s.walF, s.wal = f, gzip.NewWriter(f)
	return nil
}

// Add stores one raw record line from readsb's JSON position stream.
func (s *Store) Add(line []byte) error {
	r, err := ParseRecord(line)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if h := time.Now().Truncate(time.Hour).Unix(); h != s.hour {
		s.rollLocked(h)
	}
	if _, err := s.wal.Write(append(bytes.TrimSpace(line), '\n')); err != nil {
		return err
	}
	s.dirty = true
	b := s.cur[r.Hex]
	if b == nil {
		b = NewBuilder(r.Hex)
		s.cur[r.Hex] = b
	}
	b.Add(r)
	return nil
}

// Flush makes the WAL durable; call every second or two.
func (s *Store) Flush() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if h := time.Now().Truncate(time.Hour).Unix(); h != s.hour {
		s.rollLocked(h)
	}
	if !s.dirty {
		return nil
	}
	s.dirty = false
	if err := s.wal.Flush(); err != nil {
		return err
	}
	return s.walF.Sync()
}

func (s *Store) rollLocked(h int64) {
	s.wal.Close()
	s.walF.Close()
	old := filepath.Join(s.dir, "wal", strconv.FormatInt(s.hour, 10)+".jsonl.gz")
	if err := s.seal(s.hour, s.cur); err == nil {
		os.Remove(old)
	} // on failure the WAL stays and is replayed on the next start
	s.hour, s.cur = h, map[string]*Builder{}
	s.openWAL()
}

// Close seals nothing (the hour is still open) but makes the WAL durable.
func (s *Store) Close() error {
	s.Flush()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.wal.Close()
	return s.walF.Close()
}

// ---------------------------------------------------------------- blocks

const blockMagic = "SNTK"

type entry struct {
	Summary
	off, n int
}

type block struct {
	hour    int64
	thinned bool
	entries []entry
	data    []byte
}

func (s *Store) blockPath(h int64) string {
	t := time.Unix(h, 0).UTC()
	return filepath.Join(s.dir, "blocks", t.Format("2006"), t.Format("01"), t.Format("02"), t.Format("15")+".trk")
}

func summarize(tr Track) Summary {
	sm := Summary{Hex: tr.Hex, Points: len(tr.Points), MinLat: 90, MaxLat: -90, MinLon: 180, MaxLon: -180}
	if len(tr.Points) == 0 {
		return sm
	}
	sm.First = time.UnixMilli(tr.Points[0].T).UTC()
	sm.Last = time.UnixMilli(tr.Points[len(tr.Points)-1].T).UTC()
	for _, p := range tr.Points {
		la, lo := float64(p.Lat)/1e6, float64(p.Lon)/1e6
		sm.MinLat, sm.MaxLat = math.Min(sm.MinLat, la), math.Max(sm.MaxLat, la)
		sm.MinLon, sm.MaxLon = math.Min(sm.MinLon, lo), math.Max(sm.MaxLon, lo)
	}
	seen := map[string]bool{}
	for _, e := range tr.Events {
		if e.Field != "flight" {
			continue
		}
		var f string
		if json.Unmarshal(e.Value, &f) == nil {
			if f = strings.TrimSpace(f); f != "" && !seen[f] {
				seen[f] = true
				sm.Flights = append(sm.Flights, f)
			}
		}
	}
	return sm
}

// writeBlock encodes tracks into an hour block file (atomically).
func (s *Store) writeBlock(h int64, tracks []Track, thinned bool) ([]Summary, error) {
	sort.Slice(tracks, func(i, j int) bool { return tracks[i].Hex < tracks[j].Hex })
	var idx, data bytes.Buffer
	var sums []Summary
	put := func(w *bytes.Buffer, v uint64) {
		var b [binary.MaxVarintLen64]byte
		w.Write(b[:binary.PutUvarint(b[:], v)])
	}
	putS := func(w *bytes.Buffer, str string) { put(w, uint64(len(str))); w.WriteString(str) }
	put(&idx, uint64(len(tracks)))
	for _, tr := range tracks {
		if len(tr.Points) == 0 {
			continue
		}
		enc, err := encodeRaw(tr)
		if err != nil {
			return nil, err
		}
		sm := summarize(tr)
		sums = append(sums, sm)
		putS(&idx, tr.Hex)
		put(&idx, uint64(data.Len()))
		put(&idx, uint64(len(enc)))
		put(&idx, uint64(sm.Points))
		put(&idx, uint64(sm.First.UnixMilli()))
		put(&idx, uint64(sm.Last.UnixMilli()-sm.First.UnixMilli()))
		for _, v := range []float64{sm.MinLat, sm.MaxLat, sm.MinLon, sm.MaxLon} {
			put(&idx, zz(int64(math.Round(v*1e6))))
		}
		put(&idx, uint64(len(sm.Flights)))
		for _, f := range sm.Flights {
			putS(&idx, f)
		}
		data.Write(enc)
	}
	var body bytes.Buffer
	put(&body, uint64(h))
	put(&body, uint64(idx.Len()))
	body.Write(idx.Bytes())
	body.Write(data.Bytes())
	var out bytes.Buffer
	out.WriteString(blockMagic)
	flags := byte(2) // version 2: everything after this byte is one zstd frame
	if thinned {
		flags |= 0x80
	}
	out.WriteByte(flags)
	out.Write(lossless.EncodeBytes(body.Bytes(), lossless.Best))
	p := s.blockPath(h)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return nil, err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, out.Bytes(), 0o644); err != nil {
		return nil, err
	}
	return sums, os.Rename(tmp, p)
}

func readBlock(path string) (*block, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(b) < 6 || string(b[:4]) != blockMagic || (b[4]&0x7f != 1 && b[4]&0x7f != 2) {
		return nil, errors.New("trackdb: not a track block")
	}
	blk := &block{thinned: b[4]&0x80 != 0}
	body := b[5:]
	if b[4]&0x7f == 2 {
		if body, err = lossless.DecodeBytes(body); err != nil {
			return nil, fmt.Errorf("trackdb: block: %w", err)
		}
	}
	r := &rd{b: body}
	blk.hour = int64(r.u())
	il := int(r.u())
	if r.err != nil || il > len(r.b) {
		return nil, errors.New("trackdb: bad block header")
	}
	ir := &rd{b: r.b[:il]}
	blk.data = r.b[il:]
	str := func() string {
		l := int(ir.u())
		if ir.err != nil || l > len(ir.b) {
			ir.err = errors.New("trackdb: bad index")
			return ""
		}
		v := string(ir.b[:l])
		ir.b = ir.b[l:]
		return v
	}
	n := int(ir.u())
	for i := 0; i < n && ir.err == nil; i++ {
		var e entry
		e.Hex = str()
		e.off, e.n = int(ir.u()), int(ir.u())
		e.Points = int(ir.u())
		first := int64(ir.u())
		e.First = time.UnixMilli(first).UTC()
		e.Last = time.UnixMilli(first + int64(ir.u())).UTC()
		e.MinLat, e.MaxLat = float64(ir.s())/1e6, float64(ir.s())/1e6
		e.MinLon, e.MaxLon = float64(ir.s())/1e6, float64(ir.s())/1e6
		nf := int(ir.u())
		for j := 0; j < nf; j++ {
			e.Flights = append(e.Flights, str())
		}
		if e.off+e.n > len(blk.data) {
			return nil, errors.New("trackdb: index points past the data")
		}
		blk.entries = append(blk.entries, e)
	}
	return blk, ir.err
}

func (b *block) track(hex string) (Track, bool, error) {
	i := sort.Search(len(b.entries), func(i int) bool { return b.entries[i].Hex >= hex })
	if i >= len(b.entries) || b.entries[i].Hex != hex {
		return Track{}, false, nil
	}
	e := b.entries[i]
	tr, err := Decode(hex, b.data[e.off:e.off+e.n])
	return tr, true, err
}

// loadBlock reads a block through a small cache.
func (s *Store) loadBlock(h int64) (*block, error) {
	p := s.blockPath(h)
	s.mu.Lock()
	if b := s.cache[p]; b != nil {
		s.mu.Unlock()
		return b, nil
	}
	s.mu.Unlock()
	b, err := readBlock(p)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.cache[p] = b
	s.cacheOrd = append(s.cacheOrd, p)
	for len(s.cacheOrd) > 48 {
		delete(s.cache, s.cacheOrd[0])
		s.cacheOrd = s.cacheOrd[1:]
	}
	s.mu.Unlock()
	return b, nil
}

// seal writes an hour's builders as a block and folds it into the day
// catalog. Hours are UTC; days are UTC dates.
func (s *Store) seal(h int64, bs map[string]*Builder) error {
	if len(bs) == 0 {
		return nil
	}
	var tracks []Track
	for _, b := range bs {
		tracks = append(tracks, b.Track)
	}
	sums, err := s.writeBlock(h, tracks, false)
	if err != nil {
		return err
	}
	return s.catalogAdd(h, sums)
}

func (s *Store) dayPath(day string) string { return filepath.Join(s.dir, "days", day+".json") }

func (s *Store) readDay(day string) map[string]*Summary {
	m := map[string]*Summary{}
	if b, err := os.ReadFile(s.dayPath(day)); err == nil {
		json.Unmarshal(b, &m)
	}
	return m
}

func (s *Store) catalogAdd(h int64, sums []Summary) error {
	day := time.Unix(h, 0).UTC().Format("2006-01-02")
	m := s.readDay(day)
	for _, sm := range sums {
		c := m[sm.Hex]
		if c == nil {
			cp := sm
			cp.Hours = []int64{h}
			m[sm.Hex] = &cp
			continue
		}
		mergeSummary(c, sm)
		if !containsHour(c.Hours, h) {
			c.Hours = append(c.Hours, h)
		}
	}
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	tmp := s.dayPath(day) + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, s.dayPath(day))
}

func containsHour(hs []int64, h int64) bool {
	for _, x := range hs {
		if x == h {
			return true
		}
	}
	return false
}

func mergeSummary(c *Summary, sm Summary) {
	if c.Points == 0 || sm.First.Before(c.First) {
		c.First = sm.First
	}
	if sm.Last.After(c.Last) {
		c.Last = sm.Last
	}
	c.Points += sm.Points
	c.MinLat, c.MaxLat = math.Min(c.MinLat, sm.MinLat), math.Max(c.MaxLat, sm.MaxLat)
	c.MinLon, c.MaxLon = math.Min(c.MinLon, sm.MinLon), math.Max(c.MaxLon, sm.MaxLon)
	for _, f := range sm.Flights {
		dup := false
		for _, g := range c.Flights {
			dup = dup || g == f
		}
		if !dup {
			c.Flights = append(c.Flights, f)
		}
	}
}

// ---------------------------------------------------------------- queries

// hours lists the hour starts in [from, to].
func hours(from, to time.Time) []int64 {
	var out []int64
	for h := from.Truncate(time.Hour); !h.After(to); h = h.Add(time.Hour) {
		out = append(out, h.Unix())
	}
	return out
}

// Track returns everything stored for one aircraft between from and to.
// Events before the first returned point are folded into its state.
func (s *Store) Track(hex string, from, to time.Time) (Track, error) {
	hex = strings.ToLower(hex)
	out := Track{Hex: hex}
	var parts []Track
	if days := to.Sub(from).Hours() / 24; days > 400 {
		return out, errors.New("span too long (400 days max per query)")
	}
	// Only hours the catalog says this aircraft was in, plus the open hour.
	for d := from.UTC().Truncate(24 * time.Hour); !d.After(to); d = d.Add(24 * time.Hour) {
		c := s.readDay(d.Format("2006-01-02"))[hex]
		if c == nil {
			continue
		}
		sort.Slice(c.Hours, func(i, j int) bool { return c.Hours[i] < c.Hours[j] })
		for _, h := range c.Hours {
			if h+3600 < from.Unix() || h > to.Unix() {
				continue
			}
			b, err := s.loadBlock(h)
			if err != nil {
				continue
			}
			if tr, ok, err := b.track(hex); err == nil && ok {
				parts = append(parts, tr)
			}
		}
	}
	s.mu.Lock()
	if b := s.cur[hex]; b != nil {
		parts = append(parts, Track{Hex: hex, Points: append([]Point(nil), b.Points...), Events: append([]Event(nil), b.Events...)})
	}
	s.mu.Unlock()
	f, t := from.UnixMilli(), to.UnixMilli()
	state := map[string]json.RawMessage{}
	for _, p := range parts {
		ei := 0
		for i, pt := range p.Points {
			for ei < len(p.Events) && p.Events[ei].Index == i {
				e := p.Events[ei]
				ei++
				if pt.T < f {
					state[e.Field] = e.Value // before the window: becomes initial state
					continue
				}
				if pt.T <= t {
					out.Events = append(out.Events, Event{Index: len(out.Points), Field: e.Field, Value: e.Value})
				}
			}
			if pt.T < f || pt.T > t {
				continue
			}
			if len(out.Points) == 0 && len(state) > 0 {
				var init []Event
				keys := make([]string, 0, len(state))
				for k := range state {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				for _, k := range keys {
					init = append(init, Event{Index: 0, Field: k, Value: state[k]})
				}
				out.Events = append(init, out.Events...)
				state = map[string]json.RawMessage{}
			}
			out.Points = append(out.Points, pt)
		}
	}
	return out, nil
}

// Live returns the trail of every aircraft heard since `since`.
func (s *Store) Live(since time.Time) map[string][]Point {
	out := map[string][]Point{}
	cutoff := since.UnixMilli()
	for _, h := range hours(since, time.Now().Add(-time.Hour)) {
		b, err := s.loadBlock(h)
		if err != nil {
			continue
		}
		for _, e := range b.entries {
			if e.Last.UnixMilli() < cutoff {
				continue
			}
			if tr, ok, err := b.track(e.Hex); err == nil && ok {
				for _, p := range tr.Points {
					if p.T >= cutoff {
						out[e.Hex] = append(out[e.Hex], p)
					}
				}
			}
		}
	}
	s.mu.Lock()
	for hex, b := range s.cur {
		for _, p := range b.Points {
			if p.T >= cutoff {
				out[hex] = append(out[hex], p)
			}
		}
	}
	s.mu.Unlock()
	for _, ps := range out {
		sort.Slice(ps, func(i, j int) bool { return ps[i].T < ps[j].T })
	}
	return out
}

// Aircraft lists aircraft seen between from and to, newest first.
// q filters on hex or callsign.
func (s *Store) Aircraft(from, to time.Time, q string, limit int) []Summary {
	q = strings.ToLower(strings.TrimSpace(q))
	all := map[string]*Summary{}
	for d := from.UTC().Truncate(24 * time.Hour); !d.After(to); d = d.Add(24 * time.Hour) {
		for hex, sm := range s.readDay(d.Format("2006-01-02")) {
			if sm.Last.Before(from) || sm.First.After(to) {
				continue
			}
			if c := all[hex]; c != nil {
				mergeSummary(c, *sm)
			} else {
				cp := *sm
				cp.Hours = nil
				all[hex] = &cp
			}
		}
	}
	s.mu.Lock()
	for hex, b := range s.cur {
		sm := summarize(b.Track)
		if sm.Last.Before(from) || sm.First.After(to) {
			continue
		}
		if c := all[hex]; c != nil {
			mergeSummary(c, sm)
		} else {
			all[hex] = &sm
		}
	}
	s.mu.Unlock()
	out := []Summary{}
	for _, sm := range all {
		if q != "" && !strings.Contains(sm.Hex, q) && !strings.Contains(strings.ToLower(strings.Join(sm.Flights, " ")), q) {
			continue
		}
		out = append(out, *sm)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Last.After(out[j].Last) })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

// Stats sums up the store.
func (s *Store) Stats() Stats {
	var st Stats
	filepath.Walk(filepath.Join(s.dir, "blocks"), func(p string, fi os.FileInfo, err error) error {
		if err == nil && !fi.IsDir() && strings.HasSuffix(p, ".trk") {
			st.Bytes += fi.Size()
			st.Files++
		}
		return nil
	})
	days, _ := filepath.Glob(filepath.Join(s.dir, "days", "*.json"))
	hexes := map[string]bool{}
	for _, d := range days {
		for hex, sm := range s.readDay(strings.TrimSuffix(filepath.Base(d), ".json")) {
			hexes[hex] = true
			st.Points += int64(sm.Points)
			if st.Oldest.IsZero() || sm.First.Before(st.Oldest) {
				st.Oldest = sm.First
			}
			if sm.Last.After(st.Newest) {
				st.Newest = sm.Last
			}
		}
	}
	if st.Points > 0 {
		st.BytesPerPoint = float64(st.Bytes) / float64(st.Points)
	}
	s.mu.Lock()
	for hex, b := range s.cur {
		hexes[hex] = true
		st.LivePoints += len(b.Points)
		if n := len(b.Points); n > 0 {
			if t := time.UnixMilli(b.Points[n-1].T).UTC(); t.After(st.Newest) {
				st.Newest = t
			}
			if t := time.UnixMilli(b.Points[0].T).UTC(); st.Oldest.IsZero() || t.Before(st.Oldest) {
				st.Oldest = t
			}
		}
	}
	st.LiveAircraft = len(s.cur)
	s.mu.Unlock()
	st.Aircraft = len(hexes)
	return st
}

// ---------------------------------------------------------------- retention

// Settings returns the retention policy.
func (s *Store) Settings() Settings {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.settings
}

// SetSettings saves a retention policy.
func (s *Store) SetSettings(st Settings) error {
	if st.RetentionDays < 0 || st.MaxGB < 0 || st.ThinAfterDays < 0 || st.ThinMeters < 0 {
		return errors.New("retention values must not be negative")
	}
	if st.ThinMeters == 0 {
		st.ThinMeters = 10
	}
	b, _ := json.MarshalIndent(st, "", " ")
	if err := os.WriteFile(filepath.Join(s.dir, "settings.json"), b, 0o644); err != nil {
		return err
	}
	s.mu.Lock()
	s.settings = st
	s.mu.Unlock()
	return nil
}

// Janitor applies the retention policy; run it hourly.
func (s *Store) Janitor(log func(string, ...any)) {
	st := s.Settings()
	var files []string
	filepath.Walk(filepath.Join(s.dir, "blocks"), func(p string, fi os.FileInfo, err error) error {
		if err == nil && !fi.IsDir() && strings.HasSuffix(p, ".trk") {
			files = append(files, p)
		}
		return nil
	})
	sort.Strings(files) // path order is time order
	hourOf := func(p string) time.Time {
		rel, _ := filepath.Rel(filepath.Join(s.dir, "blocks"), p)
		t, _ := time.Parse("2006/01/02/15.trk", filepath.ToSlash(rel))
		return t
	}
	removed := 0
	if st.RetentionDays > 0 {
		cut := time.Now().AddDate(0, 0, -st.RetentionDays)
		for len(files) > 0 && hourOf(files[0]).Before(cut) {
			s.removeHour(files[0])
			files, removed = files[1:], removed+1
		}
	}
	if st.MaxGB > 0 {
		var total int64
		sizes := make([]int64, len(files))
		for i, f := range files {
			if fi, err := os.Stat(f); err == nil {
				sizes[i] = fi.Size()
				total += fi.Size()
			}
		}
		cap := int64(st.MaxGB * (1 << 30))
		for i := 0; total > cap && i < len(files)-1; i++ {
			s.removeHour(files[i])
			total -= sizes[i]
			removed++
		}
	}
	thinned := 0
	if st.ThinAfterDays > 0 {
		cut := time.Now().AddDate(0, 0, -st.ThinAfterDays)
		for _, f := range files {
			if !hourOf(f).Before(cut) {
				break
			}
			if ok, err := s.thinBlock(f, st.ThinMeters); err != nil {
				log("thin", "file", f, "err", err)
			} else if ok {
				thinned++
			}
		}
	}
	if removed+thinned > 0 && log != nil {
		log("track retention", "removed_hours", removed, "thinned_hours", thinned)
	}
}

// removeHour deletes an hour block and its entries in the day catalog.
func (s *Store) removeHour(path string) {
	blk, err := readBlock(path)
	os.Remove(path)
	s.mu.Lock()
	delete(s.cache, path)
	s.mu.Unlock()
	if err != nil {
		return
	}
	day := time.Unix(blk.hour, 0).UTC().Format("2006-01-02")
	m := s.readDay(day)
	for _, e := range blk.entries {
		c := m[e.Hex]
		if c == nil {
			continue
		}
		c.Points -= e.Points
		var hs []int64
		for _, h := range c.Hours {
			if h != blk.hour {
				hs = append(hs, h)
			}
		}
		c.Hours = hs
		if len(hs) == 0 || c.Points <= 0 {
			delete(m, e.Hex)
		}
	}
	if len(m) == 0 {
		os.Remove(s.dayPath(day))
		return
	}
	if b, err := json.Marshal(m); err == nil {
		os.WriteFile(s.dayPath(day), b, 0o644)
	}
}

// ---------------------------------------------------------------- thinning

// thinBlock rewrites an old hour keeping only the points needed to draw
// each track within tolerance (and every point where a field changed).
// This is the one lossy operation, and it is off unless the user sets
// thin_after_days.
func (s *Store) thinBlock(path string, tolM float64) (bool, error) {
	blk, err := readBlock(path)
	if err != nil || blk.thinned {
		return false, err
	}
	var tracks []Track
	for _, e := range blk.entries {
		tr, ok, err := blk.track(e.Hex)
		if err != nil || !ok {
			return false, fmt.Errorf("%s: %v", e.Hex, err)
		}
		tracks = append(tracks, Thin(tr, tolM))
	}
	if _, err := s.writeBlock(blk.hour, tracks, true); err != nil {
		return false, err
	}
	s.mu.Lock()
	delete(s.cache, path)
	s.mu.Unlock()
	return true, nil
}

// Thin simplifies a track with Ramer–Douglas–Peucker in 3-D (metres,
// altitude in feet scaled to metres), always keeping the ends, gaps of
// more than a minute, and points where a sparse field changed.
func Thin(tr Track, tolM float64) Track {
	n := len(tr.Points)
	if n < 3 {
		return tr
	}
	keep := make([]bool, n)
	keep[0], keep[n-1] = true, true
	for _, e := range tr.Events {
		if e.Index < n {
			keep[e.Index] = true
		}
	}
	for i := 1; i < n; i++ {
		if tr.Points[i].T-tr.Points[i-1].T > 60_000 {
			keep[i-1], keep[i] = true, true
		}
	}
	lat0 := float64(tr.Points[0].Lat) / 1e6 * math.Pi / 180
	xyz := func(p Point) [3]float64 {
		x := float64(p.Lon) / 1e6 * 111_320 * math.Cos(lat0)
		y := float64(p.Lat) / 1e6 * 110_574
		z := 0.0
		if p.Present&hasAlt != 0 && p.Present&onGround == 0 {
			z = float64(p.Alt) * 0.3048
		}
		return [3]float64{x, y, z}
	}
	var rdp func(a, b int)
	rdp = func(a, b int) {
		if b-a < 2 {
			return
		}
		pa, pb := xyz(tr.Points[a]), xyz(tr.Points[b])
		best, bi := 0.0, -1
		for i := a + 1; i < b; i++ {
			if d := segDist(xyz(tr.Points[i]), pa, pb); d > best {
				best, bi = d, i
			}
		}
		if best > tolM {
			keep[bi] = true
			rdp(a, bi)
			rdp(bi, b)
		}
	}
	// Run between consecutive kept points so forced points split segments.
	last := 0
	for i := 1; i < n; i++ {
		if keep[i] {
			rdp(last, i)
			last = i
		}
	}
	out := Track{Hex: tr.Hex}
	newIdx := make([]int, n)
	for i, p := range tr.Points {
		newIdx[i] = len(out.Points)
		if keep[i] {
			out.Points = append(out.Points, p)
		}
	}
	for _, e := range tr.Events {
		e.Index = newIdx[e.Index]
		out.Events = append(out.Events, e)
	}
	return out
}

func segDist(p, a, b [3]float64) float64 {
	var ab, ap [3]float64
	var l2, dot float64
	for i := 0; i < 3; i++ {
		ab[i], ap[i] = b[i]-a[i], p[i]-a[i]
		l2 += ab[i] * ab[i]
		dot += ab[i] * ap[i]
	}
	t := 0.0
	if l2 > 0 {
		t = math.Max(0, math.Min(1, dot/l2))
	}
	var d2 float64
	for i := 0; i < 3; i++ {
		v := ap[i] - t*ab[i]
		d2 += v * v
	}
	return math.Sqrt(d2)
}
