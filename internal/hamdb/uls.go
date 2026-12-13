// Package hamdb is the FCC amateur licence database: every active US
// amateur licence from the ULS public data files, placed at its ZIP code's
// Census ZCTA point, with lookups by call sign, area and ZIP/city/state.
//
// Positions are of the licensee's MAILING ADDRESS ZIP code, never of a
// station: ULS has no station locations for amateurs. Every record says so
// (LocPrecision "zip"), and street addresses are not kept at all.
//
// Sources (both US federal, public domain):
//   - FCC ULS amateur weekly full dump l_amat.zip and daily transaction
//     files l_am_{sun..sat}.zip from data.fcc.gov/download/pub/uls/.
//     Field layout: FCC "Public Access Database Definitions", SQL table
//     definitions public_access_database_definitions_sql_20260707.txt
//     (PUBACC_HD, PUBACC_EN, PUBACC_AM), www.fcc.gov/sites/default/files/.
//   - US Census Bureau Gazetteer, ZIP Code Tabulation Areas
//     (2025_Gaz_zcta_national.zip): each ZCTA's internal point.
package hamdb

import (
	"archive/zip"
	"bufio"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sworrl/spectranode/internal/lossless"
)

// Pipe-delimited field positions, 1-based as in the FCC definitions.
const (
	// PUBACC_HD (application/licence header)
	hdUSI       = 2
	hdCall      = 5
	hdStatus    = 6 // A active, C cancelled, E expired, T terminated
	hdService   = 7 // HA amateur, HV vanity
	hdGrant     = 8 // MM/DD/YYYY
	hdExpired   = 9
	hdCancelled = 10
	hdLastAct   = 44
	// PUBACC_EN (entity)
	enUSI        = 2
	enCall       = 5
	enEntityType = 6 // L licensee, CL contact licensee, ...
	enName       = 8 // entity_name, "Last, First M" for individuals
	enFirst      = 9
	enMI         = 10
	enLast       = 11
	enSuffix     = 12
	enCity       = 17
	enState      = 18
	enZIP        = 19 // 5 or 9 digits
	enFRN        = 23
	// PUBACC_AM (amateur)
	amUSI       = 2
	amCall      = 5
	amClass     = 6 // T G E A N P; blank for club, military recreation and RACES licences
	amTrustee   = 9
	amPrevCall  = 16
	amPrevClass = 17
	amTrusteeNm = 18
)

// ClassNames spells out the operator class codes.
var ClassNames = map[string]string{"T": "Technician", "G": "General", "E": "Amateur Extra", "A": "Advanced", "N": "Novice", "P": "Technician Plus"}

// field returns the i-th (1-based) pipe-delimited field without splitting
// the whole line: HD rows have 59 fields and we want eight of them.
func field(line string, i int) string {
	for n := 1; n < i; n++ {
		j := strings.IndexByte(line, '|')
		if j < 0 {
			return ""
		}
		line = line[j+1:]
	}
	if j := strings.IndexByte(line, '|'); j >= 0 {
		line = line[:j]
	}
	return strings.TrimSpace(line)
}

// ulsDate parses MM/DD/YYYY into days since 1970 (0 = none).
func ulsDate(s string) int32 {
	t, err := time.Parse("01/02/2006", s)
	if err != nil {
		return 0
	}
	return int32(t.Unix() / 86400)
}

// rec is one licence as kept in memory. Strings are interned where they
// repeat (city, state, ZIP), dates are days since 1970, positions float32
// (a ZIP centroid needs nowhere near float64).
type rec struct {
	Call, Name, PrevCall, Trustee, FRN string
	City, State, ZIP                   string
	Class, PrevClass, Status           byte
	Granted, Expires, LastAction       int32
	Lat, Lon                           float32
	HasLoc                             bool
	USI                                uint32
}

// building collects one licence across the three files.
type building struct {
	r     rec
	hasHD bool
}

type parser struct {
	byUSI           map[uint32]*building
	includeInactive bool
	intern          map[string]string
}

func (p *parser) in(s string) string {
	if v, ok := p.intern[s]; ok {
		return v
	}
	s = strings.Clone(s)
	p.intern[s] = s
	return s
}

// keep copies a field out of its line: field() returns substrings, and a
// kept substring would pin the whole 150-byte record line in memory.
func keep(s string) string { return strings.Clone(s) }

// scanDat feeds each record of a .dat member to f. Lines end in CRLF;
// a record broken across lines (a stray newline inside a field, which some
// older ULS dumps had) is rejoined: a line that does not start with the
// record type continues the previous one.
func scanDat(r io.Reader, typ string, f func(string)) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	prefix := typ + "|"
	var pending string
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r")
		if strings.HasPrefix(line, prefix) {
			if pending != "" {
				f(pending)
			}
			pending = line
		} else if pending != "" {
			pending += " " + line
		}
	}
	if pending != "" {
		f(pending)
	}
	return sc.Err()
}

func usi(s string) (uint32, bool) {
	v, err := strconv.ParseUint(s, 10, 32)
	return uint32(v), err == nil
}

func (p *parser) hd(line string) {
	id, ok := usi(field(line, hdUSI))
	if !ok {
		return
	}
	st := field(line, hdStatus)
	if st != "A" && !p.includeInactive {
		// A daily file can carry a licence that just stopped being active:
		// remember the USI so the old active record is dropped.
		p.byUSI[id] = nil
		return
	}
	b := p.get(id)
	b.hasHD = true
	b.r.USI = id
	b.r.Call = keep(field(line, hdCall))
	if st != "" {
		b.r.Status = st[0]
	}
	b.r.Granted = ulsDate(field(line, hdGrant))
	b.r.Expires = ulsDate(field(line, hdExpired))
	b.r.LastAction = ulsDate(field(line, hdLastAct))
}

func (p *parser) get(id uint32) *building {
	b := p.byUSI[id]
	if b == nil {
		b = &building{}
		p.byUSI[id] = b
	}
	return b
}

func (p *parser) en(line string) {
	id, ok := usi(field(line, enUSI))
	if !ok {
		return
	}
	b, seen := p.byUSI[id]
	if seen && b == nil {
		return // inactive
	}
	if et := field(line, enEntityType); et != "L" && et != "" {
		return // contacts and others; the licensee row is "L"
	}
	b = p.get(id)
	name := field(line, enName)
	if name == "" {
		name = strings.TrimSpace(strings.Join(strings.Fields(field(line, enFirst)+" "+field(line, enMI)+" "+field(line, enLast)+" "+field(line, enSuffix)), " "))
	}
	b.r.Name = keep(name)
	if b.r.Call == "" {
		b.r.Call = keep(field(line, enCall))
	}
	b.r.City = p.in(strings.ToUpper(field(line, enCity)))
	b.r.State = p.in(strings.ToUpper(field(line, enState)))
	z := field(line, enZIP)
	if len(z) > 5 {
		z = z[:5]
	}
	b.r.ZIP = p.in(z)
	b.r.FRN = keep(field(line, enFRN))
}

func (p *parser) am(line string) {
	id, ok := usi(field(line, amUSI))
	if !ok {
		return
	}
	b, seen := p.byUSI[id]
	if seen && b == nil {
		return
	}
	b = p.get(id)
	if c := field(line, amClass); c != "" {
		b.r.Class = c[0]
	}
	if c := field(line, amPrevClass); c != "" {
		b.r.PrevClass = c[0]
	}
	b.r.PrevCall = keep(field(line, amPrevCall))
	b.r.Trustee = keep(field(line, amTrustee))
	if b.r.Call == "" {
		b.r.Call = keep(field(line, amCall))
	}
}

// DumpInfo describes one ULS zip.
type DumpInfo struct {
	File    string    `json:"file"`
	Created time.Time `json:"created"` // from its "counts" member
	HD      int       `json:"hd_records"`
	Active  int       `json:"active"`
}

var countsDate = regexp.MustCompile(`File Creation Date:\s*(.+)`)

// parseZip reads HD, EN and AM out of one ULS zip into p (HD first: it
// decides which licences are active).
func (p *parser) parseZip(path string) (DumpInfo, error) {
	info := DumpInfo{File: path}
	zr, err := lossless.OpenZip(path) // zstd members after the lossless repack
	if err != nil {
		return info, err
	}
	defer zr.Close()
	members := map[string]*zip.File{}
	for _, f := range zr.File {
		members[strings.ToUpper(f.Name)] = f
	}
	if f := members["COUNTS"]; f != nil {
		if rc, err := f.Open(); err == nil {
			b, _ := io.ReadAll(io.LimitReader(rc, 1<<16))
			rc.Close()
			if m := countsDate.FindStringSubmatch(string(b)); m != nil {
				// "Sun Oct 18 09:08:42 EDT 2026"
				for _, layout := range []string{"Mon Jan 2 15:04:05 MST 2006", "Mon Jan _2 15:04:05 MST 2006"} {
					if t, err := time.Parse(layout, strings.TrimSpace(m[1])); err == nil {
						info.Created = t
						break
					}
				}
			}
		}
	}
	for _, typ := range []string{"HD", "EN", "AM"} {
		f := members[typ+".DAT"]
		if f == nil {
			continue // a quiet day's daily file holds only "counts"
		}
		rc, err := f.Open()
		if err != nil {
			return info, err
		}
		var fn func(string)
		switch typ {
		case "HD":
			fn = func(l string) {
				info.HD++
				if field(l, hdStatus) == "A" {
					info.Active++
				}
				p.hd(l)
			}
		case "EN":
			fn = p.en
		case "AM":
			fn = p.am
		}
		err = scanDat(rc, typ, fn)
		rc.Close()
		if err != nil {
			return info, fmt.Errorf("%s %s.dat: %w", path, typ, err)
		}
	}
	return info, nil
}

// ImportOptions controls Import.
type ImportOptions struct {
	IncludeInactive bool // keep cancelled/expired/terminated licences too
	Log             func(string, ...any)
}

// Import builds the record set from the weekly dump and any daily files
// newer than it, applied oldest first. Each daily file carries the complete
// current records of the licences that changed that day, so a licence in a
// daily file replaces the weekly one whole.
func Import(weekly string, dailies []string, zcta map[string]LatLon, o ImportOptions) ([]rec, []DumpInfo, error) {
	logf := o.Log
	if logf == nil {
		logf = func(string, ...any) {}
	}
	p := &parser{byUSI: make(map[uint32]*building, 900_000), includeInactive: o.IncludeInactive, intern: map[string]string{}}
	wi, err := p.parseZip(weekly)
	if err != nil {
		return nil, nil, err
	}
	logf("hamdb: weekly %s: %d HD records, %d active", wi.Created.Format("2006-01-02"), wi.HD, wi.Active)
	infos := []DumpInfo{wi}
	type daily struct {
		path string
		info DumpInfo
	}
	var ds []daily
	for _, d := range dailies {
		// Read just the date first; the order matters.
		dp := &parser{byUSI: map[uint32]*building{}, intern: map[string]string{}}
		di, err := dp.parseZip(d)
		if err != nil {
			logf("hamdb: daily %s: %v (skipped)", d, err)
			continue
		}
		if !di.Created.After(wi.Created) {
			continue // already in the weekly dump
		}
		ds = append(ds, daily{d, di})
	}
	sort.Slice(ds, func(i, j int) bool { return ds[i].info.Created.Before(ds[j].info.Created) })
	for _, d := range ds {
		dp := &parser{byUSI: map[uint32]*building{}, includeInactive: o.IncludeInactive, intern: p.intern}
		if _, err := dp.parseZip(d.path); err != nil {
			continue
		}
		var repl, gone int
		for id, b := range dp.byUSI {
			if b == nil {
				p.byUSI[id] = nil
				gone++
				continue
			}
			old := p.byUSI[id]
			if b.hasHD || old == nil {
				p.byUSI[id] = b
			} else {
				// EN/AM without HD: an amendment to fields of a licence we have.
				mergeInto(&old.r, b.r)
			}
			repl++
		}
		logf("hamdb: daily %s: %d licences updated, %d no longer active", d.info.Created.Format("2006-01-02"), repl, gone)
		infos = append(infos, d.info)
	}
	out := make([]rec, 0, len(p.byUSI))
	for _, b := range p.byUSI {
		if b == nil || !b.hasHD || b.r.Call == "" {
			continue
		}
		r := b.r
		if ll, ok := zcta[r.ZIP]; ok {
			r.Lat, r.Lon, r.HasLoc = ll.Lat, ll.Lon, true
		}
		out = append(out, r)
	}
	// One call sign, one licence: a call reissued after a cancellation
	// appears under both USIs with the old one inactive, so among actives
	// this only bites with IncludeInactive, where the newest grant wins.
	sort.Slice(out, func(i, j int) bool {
		if out[i].Call != out[j].Call {
			return out[i].Call < out[j].Call
		}
		if (out[i].Status == 'A') != (out[j].Status == 'A') {
			return out[i].Status == 'A'
		}
		return out[i].Granted > out[j].Granted
	})
	dedup := out[:0]
	for i, r := range out {
		if i > 0 && r.Call == out[i-1].Call {
			continue
		}
		dedup = append(dedup, r)
	}
	return dedup, infos, nil
}

func mergeInto(dst *rec, src rec) {
	if src.Name != "" {
		dst.Name, dst.City, dst.State, dst.ZIP, dst.FRN = src.Name, src.City, src.State, src.ZIP, src.FRN
	}
	if src.Class != 0 {
		dst.Class = src.Class
	}
	if src.PrevCall != "" {
		dst.PrevCall = src.PrevCall
	}
	if src.Trustee != "" {
		dst.Trustee = src.Trustee
	}
}
