// Package stations is the broadcast station catalogue behind FM listen
// mode: every FCC-licensed FM, FM translator, LPFM and AM station (with
// the Canadian and Mexican ones coordinated under the border agreements),
// joined with what each one plays (English Wikipedia infoboxes), its
// internet stream where the Radio-Browser community directory lists one,
// the RDS PI code its call sign implies, and whether it should reach a
// given receiver over the real terrain.
//
// It is a port of the HioneOS FM radio's catalogue (fmradio
// FmStationCatalogue/FmReach/FmFresnel and tools/radiodb), kept faithful
// in its rules: nothing is invented, unknowns stay unknown, and every
// value that came from a non-public-domain source says where it came from.
//
// Like freqdb it lives in memory (tens of thousands of rows) and is stored
// as gzipped JSON, so the scanner can load a prebuilt catalogue in well
// under a second without touching the network.
package stations

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sworrl/spectranode/internal/fccradio"
	"github.com/sworrl/spectranode/internal/rfpath"
)

// Station is one licensed transmitter. Text fields are empty and pointer
// fields nil when the record leaves them blank.
type Station struct {
	Call           string   `json:"call"`
	Service        string   `json:"service"` // FM, FX (translator/booster), FL (LPFM), AM
	Kind           string   `json:"kind"`    // "full power", "translator", "low power", "AM"
	KHz            int      `json:"khz"`
	FreqHz         int64    `json:"freq_hz"`
	Class          string   `json:"class,omitempty"`
	Status         string   `json:"status,omitempty"`
	City           string   `json:"city,omitempty"`
	State          string   `json:"state,omitempty"`
	Country        string   `json:"country,omitempty"`
	Licensee       string   `json:"licensee,omitempty"`
	Lat            *float64 `json:"lat,omitempty"`
	Lon            *float64 `json:"lon,omitempty"`
	ERPkW          *float64 `json:"erp_kw,omitempty"`
	HAATm          *float64 `json:"haat_m,omitempty"`
	RCAMSLm        *float64 `json:"rcamsl_m,omitempty"`
	FacilityID     *int     `json:"facility_id,omitempty"`
	CallsignSince  string   `json:"callsign_since,omitempty"` // when this call sign took effect; not a founding date
	LicenceExpires string   `json:"licence_expires,omitempty"`
	Zip            string   `json:"zip,omitempty"`

	// From English Wikipedia (CC BY-SA 4.0): the infobox format text, one
	// of the fixed genre buckets, and the article it came from, which is
	// the credit anything showing the format must give.
	Format       string `json:"format,omitempty"`
	Genre        string `json:"genre,omitempty"`
	FormatSource string `json:"format_source,omitempty"`
	FormatHow    string `json:"format_how,omitempty"` // article, relay field, translator redirect, ...

	// PI is the RDS code the call sign implies under NRSC-4-B ("8C2C"),
	// for US FM and LPFM rows. What the station really sends may differ.
	PI string `json:"pi,omitempty"`

	RadioBrowser *RadioBrowser `json:"radio_browser"`
}

// pos is the transmitter position, ok false when the record has none.
func (s *Station) pos() (lat, lon float64, ok bool) {
	if s.Lat == nil || s.Lon == nil {
		return 0, 0, false
	}
	return *s.Lat, *s.Lon, true
}

// FMBand is true for the services on 88-108 MHz.
func (s *Station) FMBand() bool { return s.Service != "AM" }

// Heard is the last time the scanner measured this station here. The
// scanner fills it; the catalogue never does.
type Heard struct {
	RSSIdB float64   `json:"rssi_db"`
	SNRdB  float64   `json:"snr_db"`
	PIOK   bool      `json:"pi_ok"` // the PI decoded on air matched this station
	At     time.Time `json:"at"`
}

// Located is a station seen from a receiver position.
type Located struct {
	Station
	DistanceKm float64 `json:"distance_km"`
	BearingDeg float64 `json:"bearing_deg"`
	// Score is HioneOS's ranking in dB-ish units: power and height help,
	// distance hurts. Comparable between stations, blind to terrain,
	// meaningless as an absolute.
	Score float64 `json:"score"`
	Reach Reach   `json:"reach"`
	Heard *Heard  `json:"heard"`
}

// SourceInfo describes one source the catalogue was built from.
type SourceInfo struct {
	Name    string    `json:"name"`
	Licence string    `json:"licence"`
	URL     string    `json:"url,omitempty"`
	Fetched time.Time `json:"fetched,omitempty"`
	Count   int       `json:"count"`
	Note    string    `json:"note,omitempty"`
	Error   string    `json:"error,omitempty"`
}

// Options for Build.
type Options struct {
	FCCDir    string // fm.txt FX.txt FL.txt am.txt facility.dat (freqdb's raw/fcc)
	CacheDir  string // wikipedia_formats.json.gz, radio-browser-US.json.gz
	Offline   bool   // never touch the network; caches only
	UserAgent string
	Log       func(string, ...any)
	Client    *http.Client

	// Formats fetches whatever the Wikipedia cache lacks (a cold run is
	// 10-15 minutes). Without it an existing cache is still applied,
	// offline.
	Formats bool
	// SkipRadioBrowser leaves streams out entirely. Otherwise the
	// directory is fetched at most weekly and used from cache in between.
	SkipRadioBrowser bool
	// RadioBrowserMaxAge overrides the weekly refresh.
	RadioBrowserMaxAge time.Duration
}

// DefaultUserAgent names the project, as Wikipedia and Radio-Browser ask.
const DefaultUserAgent = "SpectraNode-stations/1.0 (+https://github.com/sworrl/spectranode)"

func (o Options) logf(f string, a ...any) {
	if o.Log != nil {
		o.Log(f, a...)
	}
}

func (o Options) ua() string {
	if o.UserAgent != "" {
		return o.UserAgent
	}
	return DefaultUserAgent
}

func (o Options) client() *http.Client {
	if o.Client != nil {
		return o.Client
	}
	return &http.Client{Timeout: 2 * time.Minute}
}

// Catalogue is the in-memory station list. Safe for concurrent use.
type Catalogue struct {
	mu      sync.RWMutex
	built   time.Time
	sources []SourceInfo
	rows    []Station

	// indexes, rebuilt by index()
	byLat  []int32            // rows with a position, by latitude
	byBase map[string][]int32 // BaseCall -> rows
	byPI   map[uint16][]int32
	// dup marks rows that repeat another row's call, service and
	// frequency (an AM's night pattern, an STA or CP beside the licence):
	// queries show one row per transmitter, All keeps every record.
	dup []bool
	// text is each row's searchable fields, lower case, NUL separated.
	text []string

	reach        *ReachCache
	cal          *Calibration
	rxLat, rxLon float64 // where NoteMeasured measurements are taken (SetReceiver)
	haveRx       bool
}

type fileFormat struct {
	Version  int          `json:"version"`
	Built    time.Time    `json:"built"`
	Sources  []SourceInfo `json:"sources"`
	Stations []Station    `json:"stations"`
}

const fileVersion = 1

// Build reads the FCC files and joins every other source onto them.
// Only the FCC files are required; the rest degrade to "not known".
func Build(ctx context.Context, o Options) (*Catalogue, error) {
	if o.FCCDir == "" {
		return nil, errors.New("stations: no FCC directory")
	}
	raw, err := fccradio.LoadList4Dir(o.FCCDir, o.Log)
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return nil, fmt.Errorf("stations: no list=4 files in %s", o.FCCDir)
	}
	dated := 0
	if fh, err := os.Open(filepath.Join(o.FCCDir, "facility.dat")); err == nil {
		h, perr := fccradio.ParseFacility(fh)
		fh.Close()
		if perr != nil {
			o.logf("stations: facility.dat: %v (continuing undated)", perr)
		} else {
			dated = h.Apply(raw)
		}
	}
	c := &Catalogue{built: time.Now().UTC(), rows: make([]Station, 0, len(raw))}
	withPI := 0
	for _, r := range raw {
		s := fromFCC(r)
		if s.PI != "" {
			withPI++
		}
		c.rows = append(c.rows, s)
	}
	raw = nil
	var fetched time.Time
	if fi, err := os.Stat(filepath.Join(o.FCCDir, "fm.txt")); err == nil {
		fetched = fi.ModTime().UTC()
	}
	c.sources = append(c.sources, SourceInfo{
		Name: "FCC LMS/CDBS", Licence: "US public domain (federal record)",
		URL:     "https://transition.fcc.gov/fcc-bin/fmq (list=4), cdbs facility.dat",
		Fetched: fetched, Count: len(c.rows),
		Note: fmt.Sprintf("%d with a call sign date from facility.dat", dated),
	})
	c.sources = append(c.sources, SourceInfo{
		Name: "RDS PI from call sign", Licence: "computed (NRSC-4-B Annex D rule)", Count: withPI,
		Note: "what the call sign implies; stations may send another code",
	})
	o.logf("stations: %d FCC rows, %d dated, %d with a PI", len(c.rows), dated, withPI)

	if o.CacheDir != "" {
		info, err := applyFormats(ctx, c.rows, o)
		if err != nil {
			info.Error = err.Error()
			o.logf("stations: formats: %v", err)
		}
		c.sources = append(c.sources, info)
		if !o.SkipRadioBrowser {
			info, err := applyRadioBrowser(ctx, c.rows, o)
			if err != nil {
				info.Error = err.Error()
				o.logf("stations: radio-browser: %v", err)
			}
			c.sources = append(c.sources, info)
		}
	}
	c.index()
	return c, nil
}

// preferRow: the licence over an STA, CP or application; then the
// stronger record (an AM's day power over its night power); else the first.
func preferRow(a, b *Station) bool {
	if (a.Status == "LIC") != (b.Status == "LIC") {
		return a.Status == "LIC"
	}
	ea, eb := 0.0, 0.0
	if a.ERPkW != nil {
		ea = *a.ERPkW
	}
	if b.ERPkW != nil {
		eb = *b.ERPkW
	}
	return ea > eb
}

func str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// KindOf is the plain word for a service code.
func KindOf(service string) string {
	switch service {
	case "FX":
		return "translator"
	case "FL":
		return "low power"
	case "AM":
		return "AM"
	}
	return "full power"
}

func fromFCC(r fccradio.Station) Station {
	s := Station{
		Call: r.Call, Service: r.Service, Kind: KindOf(r.Service), KHz: r.KHz, FreqHz: int64(r.KHz) * 1000,
		Class: str(r.Class), Status: str(r.Status), City: str(r.City), State: str(r.State),
		Country: str(r.Country), Licensee: str(r.Licensee),
		Lat: r.Lat, Lon: r.Lon, ERPkW: r.ERPkW, HAATm: r.HAATm, RCAMSLm: r.RCAMSLm,
		FacilityID: r.FacilityID, CallsignSince: str(r.CallsignSince),
		LicenceExpires: str(r.LicenceExpires), Zip: str(r.Zip),
	}
	if s.Country == "US" && (s.Service == "FM" || s.Service == "FL") {
		if pi, ok := PIFromCall(s.Call); ok {
			s.PI = FormatPI(pi)
		}
	}
	return s
}

func (c *Catalogue) index() {
	c.byLat = c.byLat[:0]
	c.byBase = make(map[string][]int32, len(c.rows))
	c.byPI = map[uint16][]int32{}
	c.dup = make([]bool, len(c.rows))
	c.text = make([]string, len(c.rows))
	type key struct {
		call, svc string
		khz       int
	}
	first := map[key]int{}
	for i := range c.rows {
		s := &c.rows[i]
		k := key{s.Call, s.Service, s.KHz}
		j, seen := first[k]
		if !seen {
			first[k] = i
			continue
		}
		if preferRow(s, &c.rows[j]) {
			c.dup[j], first[k] = true, i
		} else {
			c.dup[i] = true
		}
	}
	for i := range c.rows {
		if c.dup[i] {
			continue
		}
		{
			s := &c.rows[i]
			f := []string{s.Call, s.City, s.Licensee, s.Format, s.Genre}
			if s.RadioBrowser != nil {
				f = append(f, s.RadioBrowser.Name)
			}
			c.text[i] = strings.ToLower(strings.Join(f, "\x00"))
		}
		s := &c.rows[i]
		if _, _, ok := s.pos(); ok {
			c.byLat = append(c.byLat, int32(i))
		}
		b := BaseCall(s.Call)
		c.byBase[b] = append(c.byBase[b], int32(i))
		if pi, ok := ParsePI(s.PI); ok && s.PI != "" {
			c.byPI[pi] = append(c.byPI[pi], int32(i))
		}
	}
	sort.Slice(c.byLat, func(a, b int) bool { return *c.rows[c.byLat[a]].Lat < *c.rows[c.byLat[b]].Lat })
}

// Load reads a catalogue written by Save.
func Load(path string) (*Catalogue, error) {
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
	if ff.Version != fileVersion {
		return nil, fmt.Errorf("stations: %s is version %d, want %d (rebuild it)", path, ff.Version, fileVersion)
	}
	c := &Catalogue{built: ff.Built, sources: ff.Sources, rows: ff.Stations}
	c.index()
	return c, nil
}

// Save writes the catalogue atomically.
func (c *Catalogue) Save(path string) error {
	c.mu.RLock()
	ff := fileFormat{Version: fileVersion, Built: c.built, Sources: c.sources, Stations: c.rows}
	c.mu.RUnlock()
	return writeGzJSON(path, ff)
}

func writeGzJSON(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	zw := gzip.NewWriter(f)
	err = json.NewEncoder(zw).Encode(v)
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

func readGzJSON(path string, v any) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	return json.NewDecoder(zr).Decode(v)
}

// Built is when the catalogue was assembled.
func (c *Catalogue) Built() time.Time { return c.built }

// Len is the number of rows (every record, duplicates included).
func (c *Catalogue) Len() int { return len(c.rows) }

// All returns a copy of every row, in FCC file order.
func (c *Catalogue) All() []Station {
	out := make([]Station, len(c.rows))
	copy(out, c.rows)
	return out
}

// Sources lists each source with its licence, when it was fetched and
// how many rows it contributed.
func (c *Catalogue) Sources() []SourceInfo {
	out := make([]SourceInfo, len(c.sources))
	copy(out, c.sources)
	return out
}

// SetReachCache makes Near, AtFrequency, Search and ByPI fill Reach from
// terrain assessments already in rc (never computing new ones). Without it
// they give the plain-ground prediction.
func (c *Catalogue) SetReachCache(rc *ReachCache) {
	c.mu.Lock()
	c.reach = rc
	c.mu.Unlock()
}

// ---------------------------------------------------------------- queries

// DefaultFMServices is what Near searches when given none.
var DefaultFMServices = []string{"FM", "FX", "FL"}

// Score is HioneOS's ranking: 10 log ERP + 10 log HAAT - 20 log distance,
// with a missing ERP read as 10 W and a missing HAAT as 30 m.
func Score(erpKW, haatM *float64, km float64) float64 {
	erp, haat := 0.01, 30.0
	if erpKW != nil {
		erp = *erpKW
	}
	if haatM != nil {
		haat = *haatM
	}
	return 10*math.Log10(max(erp, 0.001)) + 10*math.Log10(max(haat, 1)) - 20*math.Log10(max(km, 1))
}

func (c *Catalogue) locate(s *Station, lat, lon float64, havePos bool) Located {
	l := Located{Station: *s}
	sLat, sLon, ok := s.pos()
	if ok && havePos {
		km := rfpath.DistanceKm(rfpath.Point{Lat: lat, Lon: lon}, rfpath.Point{Lat: sLat, Lon: sLon})
		l.DistanceKm = math.Round(km*10) / 10
		l.BearingDeg = math.Round(rfpath.BearingDeg(rfpath.Point{Lat: lat, Lon: lon}, rfpath.Point{Lat: sLat, Lon: sLon}))
		if l.BearingDeg == 360 {
			l.BearingDeg = 0
		}
		l.Score = math.Round(Score(s.ERPkW, s.HAATm, km)*10) / 10
		l.Reach = c.reachFor(s, lat, lon, km)
	} else {
		l.Reach = Reach{Verdict: VerdictUnknown, Terrain: TerrainNotAssessed, Note: "no receiver position"}
		if !ok {
			l.Reach.Note = "no transmitter position in the record"
		}
	}
	return l
}

func (c *Catalogue) reachFor(s *Station, lat, lon, km float64) Reach {
	c.mu.RLock()
	rc, cal := c.reach, c.cal
	c.mu.RUnlock()
	agl, offset := DefaultRxAGLm, DefaultOffsetDB
	if rc != nil {
		agl, offset = rc.RxAGLm, rc.OffsetDB
	}
	if cal != nil {
		offset, _ = cal.Offset()
	}
	var r Reach
	ok := false
	if rc != nil {
		r, ok = rc.lookup(lat, lon, agl, offset, *s)
	}
	if !ok {
		r = plainReach(*s, km, agl, offset)
	}
	if cal != nil {
		r = cal.apply(r, *s, lat, lon)
	}
	return r
}

func serviceSet(services []string) map[string]bool {
	if len(services) == 0 {
		services = DefaultFMServices
	}
	m := map[string]bool{}
	for _, s := range services {
		if s = strings.ToUpper(strings.TrimSpace(s)); s != "" {
			m[s] = true
		}
	}
	return m
}

// Near is every station of the given services (FM, FX, FL by default)
// whose transmitter is within radiusKm, best score first. limit <= 0 means
// all of them.
func (c *Catalogue) Near(lat, lon, radiusKm float64, services []string, limit int) []Located {
	want := serviceSet(services)
	dLat := radiusKm / 111.0
	dLon := radiusKm / (111.0 * max(math.Cos(lat*math.Pi/180), 0.2))
	lo := sort.Search(len(c.byLat), func(i int) bool { return *c.rows[c.byLat[i]].Lat >= lat-dLat })
	var out []Located
	for _, i := range c.byLat[lo:] {
		s := &c.rows[i]
		if *s.Lat > lat+dLat {
			break
		}
		if !want[s.Service] || math.Abs(*s.Lon-lon) > dLon {
			continue
		}
		km := rfpath.DistanceKm(rfpath.Point{Lat: lat, Lon: lon}, rfpath.Point{Lat: *s.Lat, Lon: *s.Lon})
		if km > radiusKm {
			continue
		}
		out = append(out, c.locate(s, lat, lon, true))
	}
	sort.SliceStable(out, func(a, b int) bool { return out[a].Score > out[b].Score })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

// AtFrequency is the most plausible station on a frequency here: the best
// score within 200 km and tolKHz (60 kHz when 0) of khz, as the FM radio
// labels its dial. AM frequencies (under 2 MHz) search AM rows.
func (c *Catalogue) AtFrequency(lat, lon float64, khz, tolKHz int) (Located, bool) {
	if tolKHz <= 0 {
		tolKHz = 60
		if khz < 2000 {
			tolKHz = 5
		}
	}
	svc := DefaultFMServices
	if khz < 2000 {
		svc = []string{"AM"}
	}
	var best Located
	found := false
	for _, l := range c.Near(lat, lon, 200, svc, 0) {
		if abs(l.KHz-khz) > tolKHz {
			continue
		}
		if !found || l.Score > best.Score {
			best, found = l, true
		}
	}
	return best, found
}

// ParseSearchFrequencyKHz reads a typed FM frequency as kHz: "94.5",
// "94.5 FM", "94.5MHz", "945" (94.5), "76.3" or "763". Anything outside
// 76.0-108.0 MHz is not a frequency here. (HioneOS's rule, unchanged.)
func ParseSearchFrequencyKHz(q string) (int, bool) {
	t := strings.TrimSpace(q)
	t = strings.TrimSuffix(t, "MHz")
	t = strings.TrimSuffix(t, "FM")
	t = strings.TrimSuffix(t, "fm")
	v, err := strconv.ParseFloat(strings.TrimSpace(t), 64)
	if err != nil {
		return 0, false
	}
	switch {
	case v >= 76 && v <= 108:
		return int(math.Round(v * 1000)), true
	case v >= 760 && v <= 1080:
		return int(math.Round(v * 100)), true
	}
	return 0, false
}

// parseAMKHz reads "1170 AM", "1170 kHz", "1170AM": AM needs the suffix,
// because a bare "945" already means 94.5 FM.
func parseAMKHz(q string) (int, bool) {
	t := strings.ToLower(strings.TrimSpace(q))
	if !strings.HasSuffix(t, "am") && !strings.HasSuffix(t, "khz") {
		return 0, false
	}
	t = strings.TrimSpace(strings.TrimSuffix(strings.TrimSuffix(t, "khz"), "am"))
	v, err := strconv.Atoi(t)
	if err != nil || v < 530 || v > 1710 {
		return 0, false
	}
	return v, true
}

// Search looks through the whole catalogue, not just what is near: call
// sign, city, licensee, format, genre, stream name, or a frequency
// ("94.5", "945", "1170 AM"). An exact call sign comes first, then the
// nearest. lat = lon = 0 means no position (then no distance ordering).
func (c *Catalogue) Search(q string, lat, lon float64, limit int) []Located {
	q = strings.TrimSpace(q)
	if q == "" {
		return nil
	}
	havePos := lat != 0 || lon != 0
	fmKHz, isFM := ParseSearchFrequencyKHz(q)
	amKHz, isAM := parseAMKHz(q)
	like := strings.ToLower(strings.NewReplacer("%", "", "_", "").Replace(q))
	exact := strings.ToUpper(q)
	var out []Located
	for i := range c.rows {
		s := &c.rows[i]
		if s.Lat == nil || c.dup[i] {
			continue
		}
		hit := (isFM && s.FMBand() && abs(s.KHz-fmKHz) <= 50) || (isAM && s.Service == "AM" && s.KHz == amKHz)
		if !hit && like != "" {
			hit = strings.Contains(c.text[i], like)
		}
		if hit {
			out = append(out, c.locate(s, lat, lon, havePos))
		}
	}
	isExact := func(l *Located) bool { return l.Call == exact || BaseCall(l.Call) == exact }
	sort.SliceStable(out, func(a, b int) bool {
		ea, eb := isExact(&out[a]), isExact(&out[b])
		if ea != eb {
			return ea
		}
		if havePos {
			return out[a].DistanceKm < out[b].DistanceKm
		}
		return false
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

// ByPI is every FM-band station whose call sign implies this PI, nearest
// first. Several can share one (KDKA-FM and an LPFM KDKA would), and a
// station sending some other station's code will not be among them.
func (c *Catalogue) ByPI(pi uint16, lat, lon float64) []Located {
	havePos := lat != 0 || lon != 0
	var out []Located
	for _, i := range c.byPI[pi] {
		out = append(out, c.locate(&c.rows[i], lat, lon, havePos))
	}
	if havePos {
		sort.SliceStable(out, func(a, b int) bool { return out[a].DistanceKm < out[b].DistanceKm })
	}
	return out
}

// ByCall is every transmitter with this call sign (one row per call,
// service and frequency), matched on the bare letters
// (WVAQ finds WVAQ; KDKA finds KDKA and KDKA-FM).
func (c *Catalogue) ByCall(call string) []Station {
	var out []Station
	for _, i := range c.byBase[BaseCall(call)] {
		out = append(out, c.rows[i])
	}
	return out
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
