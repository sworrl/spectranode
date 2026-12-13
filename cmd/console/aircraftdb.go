package main

// Offline aircraft metadata, all from files baked into the console image
// from the pinned ultrafeeder image (tar1090 and tar1090-db, GPL-3.0 by
// wiedehopf and contributors; see README credits):
//
//	aircraft.csv.gz          hex;reg;type;flags;desc;year;ownop  (620k rows)
//	flags.js                 ICAO 24-bit address allocations → country
//	ranges.js                military address ranges
//	operators.js             ICAO 3-letter airline designator → name/country/radio callsign
//	icao_aircraft_types2.js  type designator → [description, class (L2J…), wake category]
//	markers.js               tar1090's type/class/category → icon shape tables
//
// The .js files under db-*/ are gzip-compressed JSON despite the name.

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

type acRow struct {
	hex uint32
	off uint32 // into acDB.blob: "reg;type;flags;desc;year;ownop"
}

type icaoRange struct {
	start, end uint32
	country    string
	code       string
}

type operator struct {
	Name    string `json:"n"`
	Country string `json:"c"`
	Radio   string `json:"r"`
}

type acDB struct {
	blob      []byte
	rows      []acRow
	ranges    []icaoRange
	mil       [][2]uint32
	operators map[string]operator
	types     map[string][3]string // desc, class, wtc
	iconType  map[string]string    // tar1090 TypeDesignatorIcons
	iconDesc  map[string]string    // TypeDescriptionIcons
	iconCat   map[string]string    // CategoryIcons
	loaded    time.Time
	errs      []string
}

// acMeta is what the database knows about one airframe.
type acMeta struct {
	Reg, Type, Desc, Year, OwnOp string
	Mil, Interesting, PIA, LADD  bool
	Country, CountryCode         string
}

func loadAircraftDB(dir string, log *slog.Logger) *acDB {
	db := &acDB{operators: map[string]operator{}, types: map[string][3]string{}, iconType: map[string]string{}, iconDesc: map[string]string{}, iconCat: map[string]string{}}
	t0 := time.Now()
	note := func(err error) {
		if err != nil {
			db.errs = append(db.errs, err.Error())
			log.Warn("aircraft db", "err", err)
		}
	}
	note(db.loadCSV(filepath.Join(dir, "aircraft.csv.gz")))
	note(db.loadRanges(firstGlob(dir, "flags*.js")))
	note(readGzJSON(filepath.Join(dir, "operators.js"), &db.operators))
	note(readGzJSON(filepath.Join(dir, "icao_aircraft_types2.js"), &db.types))
	var mr struct {
		Military [][2]string `json:"military"`
	}
	if err := readGzJSON(filepath.Join(dir, "ranges.js"), &mr); err != nil {
		note(err)
	} else {
		for _, r := range mr.Military {
			a, _ := strconv.ParseUint(r[0], 16, 32)
			b, _ := strconv.ParseUint(r[1], 16, 32)
			db.mil = append(db.mil, [2]uint32{uint32(a), uint32(b)})
		}
	}
	note(db.loadMarkers(firstGlob(dir, "markers*.js")))
	db.loaded = time.Now()
	log.Info("aircraft db loaded", "airframes", len(db.rows), "ranges", len(db.ranges), "operators", len(db.operators),
		"types", len(db.types), "icons", len(db.iconType), "took", time.Since(t0).Round(time.Millisecond))
	return db
}

func firstGlob(dir, pat string) string {
	m, _ := filepath.Glob(filepath.Join(dir, pat))
	if len(m) == 0 {
		return filepath.Join(dir, pat)
	}
	return m[0]
}

func readGzJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if len(b) > 2 && b[0] == 0x1f && b[1] == 0x8b {
		zr, err := gzip.NewReader(bytes.NewReader(b))
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		if b, err = io.ReadAll(zr); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

func (db *acDB) loadCSV(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	sc := bufio.NewScanner(zr)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	blob := make([]byte, 0, 40<<20)
	for sc.Scan() {
		line := sc.Bytes()
		i := bytes.IndexByte(line, ';')
		if i != 6 {
			continue
		}
		h, err := strconv.ParseUint(string(line[:6]), 16, 32)
		if err != nil {
			continue
		}
		db.rows = append(db.rows, acRow{hex: uint32(h), off: uint32(len(blob))})
		blob = append(blob, line[7:]...)
		blob = append(blob, '\n')
	}
	if err := sc.Err(); err != nil {
		return err
	}
	db.blob = blob
	sort.Slice(db.rows, func(i, j int) bool { return db.rows[i].hex < db.rows[j].hex })
	return nil
}

var rangeRe = regexp.MustCompile(`start:\s*0x([0-9A-Fa-f]+),\s*end:\s*0x([0-9A-Fa-f]+),\s*country:\s*"([^"]*)",\s*country_code:\s*"(\w*)"`)

func (db *acDB) loadRanges(path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	for _, m := range rangeRe.FindAllSubmatch(b, -1) {
		a, _ := strconv.ParseUint(string(m[1]), 16, 32)
		e, _ := strconv.ParseUint(string(m[2]), 16, 32)
		db.ranges = append(db.ranges, icaoRange{uint32(a), uint32(e), string(m[3]), string(m[4])})
	}
	if len(db.ranges) == 0 {
		return fmt.Errorf("%s: no ICAO ranges found", path)
	}
	return nil
}

var iconEntryRe = regexp.MustCompile(`'([A-Za-z0-9-]+)'\s*:\s*\[\s*'([a-z0-9_]+)'`)

// loadMarkers reads tar1090's three icon tables out of markers.js.
func (db *acDB) loadMarkers(path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	for name, dst := range map[string]map[string]string{"TypeDesignatorIcons": db.iconType, "TypeDescriptionIcons": db.iconDesc, "CategoryIcons": db.iconCat} {
		i := bytes.Index(b, []byte("let "+name+" = {"))
		if i < 0 {
			return fmt.Errorf("%s: %s not found", path, name)
		}
		j := bytes.Index(b[i:], []byte("\n};"))
		if j < 0 {
			return fmt.Errorf("%s: %s not closed", path, name)
		}
		for _, m := range iconEntryRe.FindAllSubmatch(b[i:i+j], -1) {
			dst[string(m[1])] = string(m[2])
		}
	}
	return nil
}

func (db *acDB) lookup(hex string) acMeta {
	var m acMeta
	h, err := strconv.ParseUint(strings.TrimPrefix(hex, "~"), 16, 32)
	if err != nil || strings.HasPrefix(hex, "~") {
		return m // non-ICAO (TIS-B / anonymised) addresses aren't in any table
	}
	a := uint32(h)
	i := sort.Search(len(db.rows), func(i int) bool { return db.rows[i].hex >= a })
	if i < len(db.rows) && db.rows[i].hex == a {
		rest := db.blob[db.rows[i].off:]
		if n := bytes.IndexByte(rest, '\n'); n >= 0 {
			rest = rest[:n]
		}
		f := strings.Split(string(rest), ";")
		get := func(k int) string {
			if k < len(f) {
				return strings.TrimSpace(f[k])
			}
			return ""
		}
		m.Reg, m.Type, m.Desc, m.Year, m.OwnOp = get(0), get(1), get(3), get(4), get(5)
		fl := get(2)
		bit := func(k int) bool { return k < len(fl) && fl[k] == '1' }
		m.Mil, m.Interesting, m.PIA, m.LADD = bit(0), bit(1), bit(2), bit(3)
	}
	for _, r := range db.mil {
		if a >= r[0] && a <= r[1] {
			m.Mil = true
			break
		}
	}
	// Ranges are nested (a country block inside a region): the narrowest wins.
	best := uint32(1<<32 - 1)
	for _, r := range db.ranges {
		if a >= r.start && a <= r.end && r.end-r.start < best {
			best, m.Country, m.CountryCode = r.end-r.start, r.country, r.code
		}
	}
	return m
}

// icon resolves tar1090's shape: type designator, then ICAO type class
// with wake category, the class, its first letter, then the ADS-B emitter
// category.
func (db *acDB) icon(typ, emitter string) string {
	if s, ok := db.iconType[typ]; ok {
		return s
	}
	if t, ok := db.types[typ]; ok {
		for _, k := range []string{t[1] + "-" + t[2], t[1], firstN(t[1], 1)} {
			if s, ok := db.iconDesc[k]; ok && k != "" {
				return s
			}
		}
	}
	if s, ok := db.iconCat[emitter]; ok {
		return s
	}
	return ""
}

func firstN(s string, n int) string {
	if len(s) < n {
		return s
	}
	return s[:n]
}
