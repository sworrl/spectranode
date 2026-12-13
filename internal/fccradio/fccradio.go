// Package fccradio reads the public-record broadcast databases: the FCC's
// AM/FM query output in "list=4" pipe-delimited form (FM full power, FX
// translators, FL low power, AM), the CDBS facility table, and the NWS
// NOAA Weather Radio transmitter list. All of it is US federal public-domain
// data.
//
// The package depends only on the standard library so the same file can live
// in SpectraNode (internal/fccradio) and in HioneOS (tools/radiodb/go). Its
// parsing reproduces HioneOS's original build_stations_db.py and
// build_nwr.py field for field, so either repo builds the same catalogue.
package fccradio

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Station is one row of the broadcast catalogue. Pointer fields are NULL
// when the record leaves them blank.
type Station struct {
	Call           string   `json:"call"`
	Service        string   `json:"service"` // FM, FX (translator), FL (LPFM), AM
	KHz            int      `json:"khz"`     // kHz for every service
	Class          *string  `json:"class,omitempty"`
	Status         *string  `json:"status,omitempty"`
	City           *string  `json:"city,omitempty"`
	State          *string  `json:"state,omitempty"`
	Country        *string  `json:"country,omitempty"`
	Licensee       *string  `json:"licensee,omitempty"`
	Lat            *float64 `json:"lat,omitempty"`
	Lon            *float64 `json:"lon,omitempty"`
	ERPkW          *float64 `json:"erp_kw,omitempty"`
	HAATm          *float64 `json:"haat_m,omitempty"`
	RCAMSLm        *float64 `json:"rcamsl_m,omitempty"`
	FacilityID     *int     `json:"facility_id,omitempty"`
	CallsignSince  *string  `json:"callsign_since,omitempty"`
	LicenceExpires *string  `json:"licence_expires,omitempty"`
	Zip            *string  `json:"zip,omitempty"`
}

// Sources, as fetched by HioneOS's fetch_sources.sh. Files keep the names
// that script gives them.
const (
	fmQuery = "https://transition.fcc.gov/fcc-bin/fmq?state=&call=&city=&arn=&serv=%s&vac=&freq=0.0&fre2=108.0&facid=&class=&dkt=&list=4&dist=&dlat2=&mlat2=&slat2=&dlon2=&mlon2=&slon2=&NS=N&EW=W&size=9"
	amQuery = "https://transition.fcc.gov/fcc-bin/amq?state=&call=&arn=&city=&freq=0&fre2=1700&type=0&facid=&class=&list=4&dist=&dlat2=&mlat2=&slat2=&dlon2=&mlon2=&slon2=&NS=N&EW=W&size=9"
	// FacilityURL is the CDBS facility table (call sign effective dates).
	// (fetch_sources.sh uses the /ftp/ alias, which now redirects here.)
	FacilityURL = "https://transition.fcc.gov/Bureaus/MB/Databases/cdbs/facility.zip"
	// NWRURL is the data file behind NWS's own NWR station listing.
	NWRURL = "https://www.weather.gov/source/nwr/JS/ccl-data.js"
)

// ListFiles maps each list=4 file to its service, in build order.
var ListFiles = []struct{ File, Service string }{
	{"fm.txt", "FM"}, {"FX.txt", "FX"}, {"FL.txt", "FL"}, {"am.txt", "AM"},
}

// Fetcher downloads the raw files politely: one at a time, a real
// User-Agent, generous timeouts (the FCC query takes minutes).
type Fetcher struct {
	Client    *http.Client
	UserAgent string
	Log       func(format string, args ...any)
}

func (f Fetcher) logf(format string, args ...any) {
	if f.Log != nil {
		f.Log(format, args...)
	}
}

func (f Fetcher) get(ctx context.Context, url, dst string) (int64, error) {
	c := f.Client
	if c == nil {
		c = &http.Client{Timeout: 5 * time.Minute}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, err
	}
	ua := f.UserAgent
	if ua == "" {
		ua = "radiodb/1.0"
	}
	req.Header.Set("User-Agent", ua)
	req.Header.Set("Accept", "*/*") // the FCC's edge refuses requests without one
	resp, err := c.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("%s: %s", url, resp.Status)
	}
	tmp := dst + ".part"
	out, err := os.Create(tmp)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(out, resp.Body)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(tmp)
		return n, err
	}
	return n, os.Rename(tmp, dst)
}

// FetchFCC downloads fm.txt, FX.txt, FL.txt, am.txt and facility.dat into dir.
func (f Fetcher) FetchFCC(ctx context.Context, dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for _, lf := range ListFiles {
		url := fmt.Sprintf(fmQuery, lf.Service)
		if lf.Service == "AM" {
			url = amQuery
		}
		n, err := f.get(ctx, url, filepath.Join(dir, lf.File))
		if err != nil {
			return fmt.Errorf("%s: %w", lf.File, err)
		}
		f.logf("%s: %d bytes", lf.File, n)
	}
	zipPath := filepath.Join(dir, "facility.zip")
	if _, err := f.get(ctx, FacilityURL, zipPath); err != nil {
		return fmt.Errorf("facility.zip: %w", err)
	}
	if err := unzipFile(zipPath, "facility.dat", filepath.Join(dir, "facility.dat")); err != nil {
		return err
	}
	f.logf("facility.dat extracted")
	return nil
}

// FetchNWR downloads ccl-data.js into dir.
func (f Fetcher) FetchNWR(ctx context.Context, dir string) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	dst := filepath.Join(dir, "ccl-data.js")
	n, err := f.get(ctx, NWRURL, dst)
	if err == nil {
		f.logf("ccl-data.js: %d bytes", n)
	}
	return dst, err
}

func unzipFile(zipPath, name, dst string) error {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return err
	}
	defer zr.Close()
	for _, zf := range zr.File {
		if !strings.EqualFold(filepath.Base(zf.Name), name) {
			continue
		}
		rc, err := zf.Open()
		if err != nil {
			return err
		}
		defer rc.Close()
		out, err := os.Create(dst + ".part")
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, rc); err != nil {
			out.Close()
			return err
		}
		if err := out.Close(); err != nil {
			return err
		}
		return os.Rename(dst+".part", dst)
	}
	return fmt.Errorf("%s: no %s inside", zipPath, name)
}

// ---------------------------------------------------------------- list=4

func clean(s string) *string {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	return &s
}

var nonNum = regexp.MustCompile(`[^0-9.\-]`)

// num keeps digits, '.', '-' and parses what is left, like the Python num().
func num(s string) *float64 {
	t := nonNum.ReplaceAllString(s, "")
	switch t {
	case "", "-", ".", "-.":
		return nil
	}
	v, err := strconv.ParseFloat(t, 64)
	if err != nil {
		return nil
	}
	return &v
}

// pyFloat parses like Python float(): surrounding whitespace allowed.
func pyFloat(s string) (float64, bool) {
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	return v, err == nil
}

// round matches Python's round(v, places): the exact binary value rounded
// to that many decimals (strconv does exactly that), not v*10^n rounded.
func round(v float64, places int) float64 {
	r, _ := strconv.ParseFloat(strconv.FormatFloat(v, 'f', places, 64), 64)
	return r
}

func dms(d, m, s string, hemi *string) *float64 {
	dv, ok1 := pyFloat(d)
	mv, ok2 := pyFloat(m)
	sv, ok3 := pyFloat(s)
	if !ok1 || !ok2 || !ok3 {
		return nil
	}
	v := math.Abs(dv) + mv/60 + sv/3600
	if hemi != nil && (*hemi == "S" || *hemi == "W") {
		v = -v
	}
	v = round(v, 6)
	return &v
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// ParseList4 parses one FCC list=4 file. service is FM, FX, FL or AM.
func ParseList4(r io.Reader, service string) ([]Station, error) {
	var out []Station
	br := bufio.NewReaderSize(r, 1<<16)
	for {
		line, err := br.ReadString('\n')
		if line != "" {
			if st, ok := parseList4Line(strings.TrimRight(line, "\n"), service); ok {
				out = append(out, st)
			}
		}
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return out, err
		}
	}
}

func parseList4Line(line, service string) (Station, bool) {
	line = strings.ToValidUTF8(line, "�")
	f := strings.Split(line, "|")
	if len(f) < 30 {
		return Station{}, false
	}
	call := clean(f[1])
	if call == nil || *call == "-" {
		return Station{}, false
	}
	freq := num(f[2])
	if freq == nil {
		return Station{}, false
	}
	khz := int(math.RoundToEven(*freq))
	if service != "AM" {
		khz = int(math.RoundToEven(*freq * 1000))
	}
	st := Station{
		Call: *call, Service: service, KHz: khz,
		Class: clean(f[7]), Status: clean(f[9]), City: clean(f[10]), State: clean(f[11]),
		Country: clean(f[12]), Licensee: clean(f[27]),
		Lat:   dms(f[20], f[21], f[22], clean(f[19])),
		Lon:   dms(f[24], f[25], f[26], clean(f[23])),
		ERPkW: num(f[14]), HAATm: num(f[16]),
	}
	if len(f) > 31 {
		st.RCAMSLm = num(f[31])
	}
	// The line ends |<facility_id>|<uuid>|<uuid>| so the id is f[-4].
	if c := clean(f[len(f)-4]); c != nil && isDigits(*c) {
		if v, err := strconv.Atoi(*c); err == nil {
			st.FacilityID = &v
		}
	}
	return st, true
}

// LoadList4Dir parses every list file present in dir, in build order, and
// reports per-file counts. Missing files are skipped.
func LoadList4Dir(dir string, logf func(string, ...any)) ([]Station, error) {
	var all []Station
	for _, lf := range ListFiles {
		fh, err := os.Open(filepath.Join(dir, lf.File))
		if errors.Is(err, os.ErrNotExist) {
			if logf != nil {
				logf("  (skip %s, not present)", lf.File)
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		st, err := ParseList4(fh, lf.Service)
		fh.Close()
		if err != nil {
			return nil, fmt.Errorf("%s: %w", lf.File, err)
		}
		if logf != nil {
			logf("  %s: %d parsed", lf.File, len(st))
		}
		all = append(all, st...)
	}
	return all, nil
}

// ---------------------------------------------------------------- CDBS facility

// History is the CDBS facility table keyed by (call, service), in first-seen
// order with the last record winning, exactly like the Python dict.
type History struct {
	keys []histKey
	vals map[histKey]histVal
}

type histKey struct{ Call, Service string }
type histVal struct{ Since, Expires, Zip *string }

func iso(d string) *string {
	d = strings.TrimSpace(d)
	if d == "" || strings.Count(d, "/") != 2 {
		return nil
	}
	p := strings.Split(d, "/")
	m, e1 := strconv.Atoi(strings.TrimSpace(p[0]))
	dd, e2 := strconv.Atoi(strings.TrimSpace(p[1]))
	y, e3 := strconv.Atoi(strings.TrimSpace(p[2]))
	if e1 != nil || e2 != nil || e3 != nil {
		return nil
	}
	s := fmt.Sprintf("%04d-%02d-%02d", y, m, dd)
	return &s
}

// ParseFacility reads facility.dat.
func ParseFacility(r io.Reader) (*History, error) {
	h := &History{vals: map[histKey]histVal{}}
	br := bufio.NewReaderSize(r, 1<<16)
	for {
		line, err := br.ReadString('\n')
		if line != "" {
			f := strings.Split(strings.ToValidUTF8(strings.TrimRight(line, "\n"), "�"), "|")
			if len(f) >= 23 {
				call := strings.ToUpper(strings.TrimSpace(f[5]))
				if call != "" {
					k := histKey{call, strings.ToUpper(strings.TrimSpace(f[10]))}
					if _, seen := h.vals[k]; !seen {
						h.keys = append(h.keys, k)
					}
					h.vals[k] = histVal{iso(f[21]), iso(f[15]), clean(f[17])}
				}
			}
		}
		if err == io.EOF {
			return h, nil
		}
		if err != nil {
			return h, err
		}
	}
}

// Each visits the records in first-seen order (last value wins), the order
// HioneOS's build_stations_db.py applies them in.
func (h *History) Each(f func(call, service string, since, expires, zip *string) error) error {
	for _, k := range h.keys {
		v := h.vals[k]
		if err := f(k.Call, k.Service, v.Since, v.Expires, v.Zip); err != nil {
			return err
		}
	}
	return nil
}

// Len is the number of (call, service) records.
func (h *History) Len() int { return len(h.keys) }

// Apply joins the history onto stations by call sign (not facility id: the
// list=4 id is LMS-era, facility.dat's is the legacy CDBS id). A record with
// a blank service applies to every service of that call. Returns how many
// stations carry a callsign_since afterwards.
func (h *History) Apply(st []Station) int {
	byCall := map[string][]int{}
	for i := range st {
		byCall[st[i].Call] = append(byCall[st[i].Call], i)
	}
	for _, k := range h.keys {
		v := h.vals[k]
		for _, i := range byCall[k.Call] {
			if k.Service == "" || st[i].Service == k.Service {
				st[i].CallsignSince, st[i].LicenceExpires, st[i].Zip = v.Since, v.Expires, v.Zip
			}
		}
	}
	n := 0
	for i := range st {
		if st[i].CallsignSince != nil {
			n++
		}
	}
	return n
}

// ---------------------------------------------------------------- NOAA Weather Radio

// NWR is one NOAA Weather Radio transmitter. Field order and omission match
// HioneOS's nwr_transmitters.json.
type NWR struct {
	Call   string   `json:"call"`
	MHz    *float64 `json:"mhz,omitempty"`
	WX     string   `json:"wx,omitempty"`
	Site   string   `json:"site,omitempty"`
	City   string   `json:"city,omitempty"`
	State  string   `json:"state,omitempty"`
	Lat    float64  `json:"lat"`
	Lon    float64  `json:"lon"`
	Watts  *int     `json:"watts,omitempty"`
	WFO    string   `json:"wfo,omitempty"`
	Status string   `json:"status,omitempty"`
}

// WXChannels are the seven NWR channels, conventionally numbered.
var WXChannels = map[string]string{
	"162.550": "WX1", "162.400": "WX2", "162.475": "WX3", "162.425": "WX4",
	"162.450": "WX5", "162.500": "WX6", "162.525": "WX7",
}

func anyString(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(t)
	case float64:
		return strings.TrimSpace(strconv.FormatFloat(t, 'f', -1, 64))
	default:
		return strings.TrimSpace(fmt.Sprint(t))
	}
}

func anyNum(v any) (float64, bool) {
	s := anyString(v)
	if s == "" {
		return 0, false
	}
	return pyFloat(s)
}

// ParseNWR parses ccl-data.js ("var cclData = [...];") into transmitters,
// sorted by (state, call), dropping rows without real coordinates.
func ParseNWR(js []byte) ([]NWR, int, error) {
	a, b := bytes.IndexByte(js, '['), bytes.LastIndexByte(js, ']')
	if a < 0 || b < a {
		return nil, 0, errors.New("ccl-data.js: no JSON array found -- has NWS changed the format?")
	}
	var rows []map[string]any
	if err := json.Unmarshal(js[a:b+1], &rows); err != nil {
		return nil, 0, fmt.Errorf("ccl-data.js: %w", err)
	}
	var out []NWR
	for _, r := range rows {
		lat, okLat := anyNum(r["lat"])
		lon, okLon := anyNum(r["lon"])
		call := anyString(r["callsign"])
		if call == "" || !okLat || !okLon || (lat == 0 && lon == 0) {
			continue
		}
		if lat < -90 || lat > 90 || lon < -180 || lon > 180 {
			continue
		}
		rec := NWR{Call: call, Lat: round(lat, 5), Lon: round(lon, 5),
			Site: anyString(r["sitename"]), City: anyString(r["siteloc"]),
			State: anyString(r["sitestate"]), Status: anyString(r["status"])}
		if mhz, ok := anyNum(r["freq"]); ok {
			m := round(mhz, 3)
			rec.MHz = &m
			rec.WX = WXChannels[strconv.FormatFloat(mhz, 'f', 3, 64)]
		}
		if w, ok := anyNum(r["power"]); ok && w != 0 {
			wi := int(w)
			rec.Watts = &wi
		}
		wfo := anyString(r["wfo"])
		if name, st, ok := strings.Cut(wfo, "|"); ok {
			name, st = strings.TrimSpace(name), strings.TrimSpace(st)
			wfo = name
			if st != "" {
				wfo = name + ", " + st
			}
		}
		rec.WFO = wfo
		out = append(out, rec)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].State != out[j].State {
			return out[i].State < out[j].State
		}
		return out[i].Call < out[j].Call
	})
	return out, len(rows), nil
}

// MarshalNWR writes the list the way build_nwr.py does: compact separators,
// keys in its order, absent values omitted, non-ASCII kept as UTF-8 and
// floats in Python's repr (40.0, not 40).
func MarshalNWR(list []NWR) ([]byte, error) {
	var b bytes.Buffer
	str := func(s string) {
		var sb bytes.Buffer
		enc := json.NewEncoder(&sb)
		enc.SetEscapeHTML(false)
		enc.Encode(s)
		b.Write(bytes.TrimRight(sb.Bytes(), "\n"))
	}
	b.WriteByte('[')
	for i, n := range list {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`{"call":`)
		str(n.Call)
		if n.MHz != nil {
			b.WriteString(`,"mhz":` + PyRepr(*n.MHz))
		}
		for _, kv := range [][2]string{{"wx", n.WX}, {"site", n.Site}, {"city", n.City}, {"state", n.State}} {
			if kv[1] != "" {
				b.WriteString(`,"` + kv[0] + `":`)
				str(kv[1])
			}
		}
		b.WriteString(`,"lat":` + PyRepr(n.Lat) + `,"lon":` + PyRepr(n.Lon))
		if n.Watts != nil {
			b.WriteString(`,"watts":` + strconv.Itoa(*n.Watts))
		}
		for _, kv := range [][2]string{{"wfo", n.WFO}, {"status", n.Status}} {
			if kv[1] != "" {
				b.WriteString(`,"` + kv[0] + `":`)
				str(kv[1])
			}
		}
		b.WriteByte('}')
	}
	b.WriteByte(']')
	return b.Bytes(), nil
}

// PyRepr formats a float the way Python's repr does for ordinary
// magnitudes: shortest round-trip digits, always with a decimal point.
func PyRepr(v float64) string {
	s := strconv.FormatFloat(v, 'g', -1, 64)
	if strings.ContainsAny(s, "e") {
		// Python switches to exponent form at 1e16 / 1e-4.
		if a := math.Abs(v); a >= 1e-4 && a < 1e16 {
			s = strconv.FormatFloat(v, 'f', -1, 64)
		} else {
			return strings.Replace(strings.Replace(s, "e+0", "e+", 1), "e-0", "e-", 1)
		}
	}
	if !strings.ContainsAny(s, ".eEn") {
		s += ".0"
	}
	return s
}
