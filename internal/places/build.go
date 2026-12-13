package places

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
)

// Sources, all US federal works (public domain, 17 U.S.C. § 105):
//
//	Census 2024 Gazetteer, places and counties   positions, CDPs
//	Census Vintage 2024 population estimates     population of incorporated places and counties
//	USGS GNIS Domestic Names, per state          rivers, creeks, lakes, summits, ridges, communities
//	NWS API forecast zones, per state            zone names ("Eastern Tucker")
//	NWS zone forecasts (ZFP), per office         "Including the cities of ..." for each zone
//	NCEI Integrated Surface Database history     ASOS/AWOS sites (positions, ids)
//	NWS API station metadata                     the names those sites go by
//	NWS National Water Prediction Service gauges river forecast points ("Cheat River at Parsons")
//
// Raw downloads are kept under the cache directory (zip as fetched, the
// rest zstd-compressed) and reused until MaxAge, so a rebuild for a new
// position works offline when the states it needs were fetched before.
const (
	urlGazPlaces   = "https://www2.census.gov/geo/docs/maps-data/data/gazetteer/2024_Gazetteer/2024_Gaz_place_national.zip"
	urlGazCounties = "https://www2.census.gov/geo/docs/maps-data/data/gazetteer/2024_Gazetteer/2024_Gaz_counties_national.zip"
	urlPopulation  = "https://www2.census.gov/programs-surveys/popest/datasets/2020-2024/cities/totals/sub-est2024.csv"
	urlGNIS        = "https://prd-tnm.s3.amazonaws.com/StagedProducts/GeographicNames/DomesticNames/DomesticNames_%s_Text.zip"
	urlZones       = "https://api.weather.gov/zones?type=forecast&area=%s"
	urlZFPList     = "https://api.weather.gov/products/types/ZFP/locations/%s"
	urlProduct     = "https://api.weather.gov/products/%s"
	urlISD         = "https://www.ncei.noaa.gov/pub/data/noaa/isd-history.csv"
	urlStation     = "https://api.weather.gov/stations/%s"
	urlGauges      = "https://api.water.noaa.gov/nwps/v1/gauges?bbox.xmin=%.3f&bbox.ymin=%.3f&bbox.xmax=%.3f&bbox.ymax=%.3f&srid=EPSG_4326"

	termsUS = "US federal work, public domain (17 U.S.C. § 105)"
)

// Options for Build.
type Options struct {
	CacheDir  string // raw downloads
	UserAgent string // NWS asks for a contact in it
	Offline   bool   // cached files only
	MaxAge    time.Duration
	Lat, Lon  float64
	NearKm    float64 // everything within this (default 200 km)
	FarKm     float64 // observation sites and towns over 10,000 within this (default 420 km): the round-ups reach that far
	Extra     []Entry // e.g. NWR transmitters from the frequency database
	Client    *http.Client
	Log       func(string, ...any)
}

func (o *Options) defaults() {
	if o.NearKm == 0 {
		o.NearKm = 200
	}
	if o.FarKm == 0 {
		o.FarKm = 420
	}
	if o.MaxAge == 0 {
		o.MaxAge = 180 * 24 * time.Hour
	}
	if o.Client == nil {
		o.Client = &http.Client{Timeout: 3 * time.Minute}
	}
	if o.Log == nil {
		o.Log = func(string, ...any) {}
	}
}

type builder struct {
	o         Options
	ctx       context.Context
	sources   []Source
	es        []Entry
	zoneSites map[string][]string // observation station → the zones that list it
	zoneTown  map[string]string   // zone → the first town its forecast lists
}

var reICAO = regexp.MustCompile(`^K[A-Z0-9]{3}$`)

// Build fetches (or reads cached) sources and builds the lexicon around
// o.Lat, o.Lon. A source that fails is listed with its error; the rest
// still go in.
func Build(ctx context.Context, o Options) (*Lexicon, error) {
	o.defaults()
	b := &builder{o: o, ctx: ctx, zoneSites: map[string][]string{}, zoneTown: map[string]string{}}
	counties, err := b.counties()
	if err != nil {
		return nil, fmt.Errorf("counties: %w", err)
	}
	pop := b.population()
	cities := b.places(pop)
	near := map[string]bool{}
	for _, c := range counties {
		c.Pop = pop[c.Note]
		if d := DistKm(o.Lat, o.Lon, c.Lat, c.Lon); d <= o.NearKm+40 {
			near[c.State] = true
		}
		if d := DistKm(o.Lat, o.Lon, c.Lat, c.Lon); d <= o.NearKm {
			c.Note = ""
			b.es = append(b.es, c)
		}
	}
	for _, c := range cities {
		b.es = append(b.es, c)
		if c.State == "DC" { // NWR says "Washington DC"
			c.Name += " DC"
			b.es = append(b.es, c)
		}
	}
	var states []string
	for s := range near {
		states = append(states, s)
	}
	sort.Strings(states)
	for _, st := range states {
		b.gnis(st, cities)
	}
	offices := map[string]bool{}
	for _, st := range states {
		for _, off := range b.zones(st, counties) {
			offices[off] = true
		}
	}
	var offs []string
	for k := range offices {
		offs = append(offs, k)
	}
	sort.Strings(offs)
	for _, off := range offs {
		b.zfp(off, counties)
	}
	b.obsSites(cities)
	b.gauges()
	b.es = append(b.es, o.Extra...)
	l := New(dedup(b.es, o.Lat, o.Lon))
	l.Built, l.Lat, l.Lon, l.RadiusKm, l.States, l.Sources = time.Now().UTC(), o.Lat, o.Lon, o.NearKm, states, b.sources
	return l, nil
}

// dedup keeps one entry per name and kind: the nearest, with the largest
// population seen and every note.
func dedup(es []Entry, lat, lon float64) []Entry {
	type k struct{ key, kind, river string }
	best := map[k]int{}
	var out []Entry
	for _, e := range es {
		if strings.TrimSpace(e.Name) == "" {
			continue
		}
		kk := k{Key(Spoken(e.Name)), e.Kind, e.River} // two Franklins: on the Allegheny and the South Branch
		i, ok := best[kk]
		if !ok {
			best[kk] = len(out)
			out = append(out, e)
			continue
		}
		cur := &out[i]
		if e.Note != "" && !strings.Contains(cur.Note, e.Note) {
			cur.Note = strings.TrimSpace(cur.Note + " " + e.Note)
		}
		pop := max(cur.Pop, e.Pop)
		if (e.Lat != 0 || e.Lon != 0) && (cur.Lat == 0 && cur.Lon == 0 || DistKm(lat, lon, e.Lat, e.Lon) < DistKm(lat, lon, cur.Lat, cur.Lon)) {
			note := cur.Note
			*cur = e
			cur.Note = note
		}
		cur.Pop = pop
	}
	return out
}

// ------------------------------------------------------------ fetching

func (b *builder) fetch(name, url string, compress bool) ([]byte, time.Time, error) {
	path := filepath.Join(b.o.CacheDir, name)
	if compress {
		path += ".zst"
	}
	if fi, err := os.Stat(path); err == nil && (b.o.Offline || time.Since(fi.ModTime()) < b.o.MaxAge) {
		raw, err := os.ReadFile(path)
		if err == nil {
			if compress {
				raw, err = unzstd(raw)
			}
			if err == nil {
				return raw, fi.ModTime(), nil
			}
		}
	}
	if b.o.Offline {
		return nil, time.Time{}, fmt.Errorf("%s: not cached and offline", name)
	}
	raw, err := b.get(url)
	if err != nil {
		if old, rerr := os.ReadFile(path); rerr == nil { // stale beats nothing
			if compress {
				old, rerr = unzstd(old)
			}
			if rerr == nil {
				b.o.Log("places: %s: %v; using the cached copy", name, err)
				fi, _ := os.Stat(path)
				return old, fi.ModTime(), nil
			}
		}
		return nil, time.Time{}, err
	}
	store := raw
	if compress {
		e, _ := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedBetterCompression))
		store = e.EncodeAll(raw, nil)
		e.Close()
	}
	os.MkdirAll(filepath.Dir(path), 0o755)
	if err := os.WriteFile(path+".part", store, 0o644); err == nil {
		os.Rename(path+".part", path)
	}
	return raw, time.Now(), nil
}

func (b *builder) get(url string) ([]byte, error) {
	var last error
	for try := 0; try < 3; try++ {
		if try > 0 {
			select {
			case <-b.ctx.Done():
				return nil, b.ctx.Err()
			case <-time.After(time.Duration(try*3) * time.Second):
			}
		}
		req, err := http.NewRequestWithContext(b.ctx, http.MethodGet, url, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", b.o.UserAgent)
		req.Header.Set("Accept", "*/*")
		resp, err := b.o.Client.Do(req)
		if err != nil {
			last = err
			continue
		}
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 200<<20))
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			last = fmt.Errorf("%s: %s", url, resp.Status)
			if resp.StatusCode == http.StatusNotFound {
				return nil, last
			}
			continue
		}
		if err != nil {
			last = err
			continue
		}
		return raw, nil
	}
	return nil, last
}

func unzstd(b []byte) ([]byte, error) {
	d, err := zstd.NewReader(nil)
	if err != nil {
		return nil, err
	}
	defer d.Close()
	return d.DecodeAll(b, nil)
}

func (b *builder) note(name, url string, fetched time.Time, n int, err error) {
	s := Source{Name: name, URL: url, Terms: termsUS, Fetched: fetched, Count: n}
	if err != nil {
		s.Error = err.Error()
		b.o.Log("places: %s: %v", name, err)
	}
	b.sources = append(b.sources, s)
}

func zipText(raw []byte, suffix string) ([]byte, error) {
	z, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return nil, err
	}
	for _, f := range z.File {
		if strings.HasSuffix(f.Name, suffix) {
			r, err := f.Open()
			if err != nil {
				return nil, err
			}
			defer r.Close()
			return io.ReadAll(r)
		}
	}
	return nil, fmt.Errorf("no %s in the archive", suffix)
}

// tsv reads a header-led tab- (or other-) separated table.
func tsv(raw []byte, sep string, f func(col func(string) string)) {
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	var head map[string]int
	for sc.Scan() {
		parts := strings.Split(strings.TrimRight(sc.Text(), "\r"), sep)
		if head == nil {
			head = map[string]int{}
			for i, h := range parts {
				head[strings.TrimSpace(strings.TrimPrefix(h, "\ufeff"))] = i
			}
			continue
		}
		f(func(c string) string {
			if i, ok := head[c]; ok && i < len(parts) {
				return strings.TrimSpace(parts[i])
			}
			return ""
		})
	}
}

func atof(s string) float64 { f, _ := strconv.ParseFloat(strings.TrimSpace(s), 64); return f }

// ------------------------------------------------------------ Census

var postal = map[string]string{"01": "AL", "02": "AK", "04": "AZ", "05": "AR", "06": "CA", "08": "CO", "09": "CT", "10": "DE", "11": "DC",
	"12": "FL", "13": "GA", "15": "HI", "16": "ID", "17": "IL", "18": "IN", "19": "IA", "20": "KS", "21": "KY", "22": "LA", "23": "ME",
	"24": "MD", "25": "MA", "26": "MI", "27": "MN", "28": "MS", "29": "MO", "30": "MT", "31": "NE", "32": "NV", "33": "NH", "34": "NJ",
	"35": "NM", "36": "NY", "37": "NC", "38": "ND", "39": "OH", "40": "OK", "41": "OR", "42": "PA", "44": "RI", "45": "SC", "46": "SD",
	"47": "TN", "48": "TX", "49": "UT", "50": "VT", "51": "VA", "53": "WA", "54": "WV", "55": "WI", "56": "WY", "72": "PR"}

// counties returns every US county (Note holds its GEOID for joining the
// population; Build clears it).
func (b *builder) counties() ([]Entry, error) {
	raw, at, err := b.fetch("census/2024_Gaz_counties_national.zip", urlGazCounties, false)
	if err == nil {
		raw, err = zipText(raw, ".txt")
	}
	if err != nil {
		b.note("Census Gazetteer counties", urlGazCounties, at, 0, err)
		return nil, err
	}
	var out []Entry
	tsv(raw, "\t", func(col func(string) string) {
		name := col("NAME")
		for _, suf := range []string{" County", " city", " Parish", " Borough"} {
			name = strings.TrimSuffix(name, suf)
		}
		out = append(out, Entry{Name: name, Kind: KindCounty, State: col("USPS"), Lat: atof(col("INTPTLAT")), Lon: atof(col("INTPTLONG")), Note: col("GEOID")})
	})
	b.note("Census Gazetteer counties", urlGazCounties, at, len(out), nil)
	return out, nil
}

// population: GEOID (state+place, state+county) → 2024 estimate.
func (b *builder) population() map[string]int {
	raw, at, err := b.fetch("census/sub-est2024.csv", urlPopulation, true)
	m := map[string]int{}
	if err == nil {
		tsv(raw, ",", func(col func(string) string) {
			p, _ := strconv.Atoi(col("POPESTIMATE2024"))
			switch col("SUMLEV") {
			case "162":
				m[col("STATE")+col("PLACE")] = p
			case "050":
				m[col("STATE")+col("COUNTY")] = p
			}
		})
	}
	b.note("Census population estimates 2024", urlPopulation, at, len(m), err)
	return m
}

var placeSuffix = regexp.MustCompile(` (city|town|village|borough|CDP|municipality|city and borough|urban county|consolidated government|metro township|unified government)( \(balance\))?$`)

// places: incorporated places and CDPs out to FarKm. Every one is kept:
// a right name the lexicon lacks would be "corrected" into its neighbour.
func (b *builder) places(pop map[string]int) []Entry {
	raw, at, err := b.fetch("census/2024_Gaz_place_national.zip", urlGazPlaces, false)
	if err == nil {
		raw, err = zipText(raw, ".txt")
	}
	var out []Entry
	if err == nil {
		tsv(raw, "\t", func(col func(string) string) {
			e := Entry{State: col("USPS"), Lat: atof(col("INTPTLAT")), Lon: atof(col("INTPTLONG"))}
			d := DistKm(b.o.Lat, b.o.Lon, e.Lat, e.Lon)
			if d > b.o.FarKm {
				return
			}
			full := col("NAME")
			e.Name = placeSuffix.ReplaceAllString(full, "")
			e.Kind = KindCity
			if strings.HasSuffix(full, " CDP") {
				e.Kind = KindCDP
			}
			e.Pop = pop[col("GEOID")]
			out = append(out, e)
		})
	}
	b.note("Census Gazetteer places", urlGazPlaces, at, len(out), err)
	return out
}

// ------------------------------------------------------------ GNIS

var gnisKinds = map[string]string{"Stream": KindWater, "Lake": KindLake, "Reservoir": KindLake, "Summit": KindHigh, "Ridge": KindHigh,
	"Range": KindHigh, "Gap": KindHigh, "Populated Place": KindLocal, "Falls": KindWater}

func (b *builder) gnis(st string, cities []Entry) {
	url := fmt.Sprintf(urlGNIS, st)
	raw, at, err := b.fetch("gnis/DomesticNames_"+st+"_Text.zip", url, false)
	if err == nil {
		raw, err = zipText(raw, "DomesticNames_"+st+".txt")
	}
	n := 0
	if err == nil {
		have := map[string]bool{}
		for _, c := range cities {
			have[Key(c.Name)+"|"+c.State] = true
		}
		tsv(raw, "|", func(col func(string) string) {
			kind, ok := gnisKinds[col("feature_class")]
			if !ok {
				return
			}
			lat, lon := atof(col("prim_lat_dec")), atof(col("prim_long_dec"))
			if lat == 0 && lon == 0 {
				lat, lon = atof(col("source_lat_dec")), atof(col("source_long_dec"))
			}
			if lat == 0 || DistKm(b.o.Lat, b.o.Lon, lat, lon) > b.o.NearKm {
				return
			}
			name := col("feature_name")
			if kind == KindLocal && have[Key(name)+"|"+st] {
				return // the Census place already
			}
			if strings.Contains(name, "(historical)") {
				return
			}
			b.es = append(b.es, Entry{Name: name, Kind: kind, State: st, Lat: lat, Lon: lon})
			n++
		})
	}
	b.note("USGS GNIS Domestic Names "+st, url, at, n, err)
}

// ------------------------------------------------------------ NWS zones and ZFP

// zones adds the state's forecast zones and returns their offices.
func (b *builder) zones(st string, counties []Entry) []string {
	url := fmt.Sprintf(urlZones, st)
	raw, at, err := b.fetch("nws/zones-"+st+".json", url, true)
	var fc struct {
		Features []struct {
			Properties struct {
				ID       string   `json:"id"`
				Name     string   `json:"name"`
				CWA      []string `json:"cwa"`
				Stations []string `json:"observationStations"`
			} `json:"properties"`
		} `json:"features"`
	}
	offices := map[string]bool{}
	n := 0
	if err == nil {
		err = json.Unmarshal(raw, &fc)
	}
	if err == nil {
		for _, f := range fc.Features {
			p := f.Properties
			lat, lon := zoneCentre(p.Name, st, counties)
			if lat == 0 || DistKm(b.o.Lat, b.o.Lon, lat, lon) > b.o.NearKm {
				continue
			}
			b.es = append(b.es, Entry{Name: p.Name, Kind: KindZone, State: st, Lat: lat, Lon: lon, Note: p.ID})
			for _, c := range p.CWA {
				offices[c] = true
			}
			for _, u := range p.Stations {
				if id := u[strings.LastIndex(u, "/")+1:]; reICAO.MatchString(id) {
					b.zoneSites[id] = append(b.zoneSites[id], p.ID)
				}
			}
			n++
		}
	}
	b.note("NWS forecast zones "+st, url, at, n, err)
	var out []string
	for k := range offices {
		out = append(out, k)
	}
	return out
}

// zoneCentre places a zone at the county it names ("Eastern Tucker",
// "Ridges of Eastern Monongalia and Northwestern Preston": the first).
func zoneCentre(name, st string, counties []Entry) (float64, float64) {
	best, at := -1, len(name)
	for i, c := range counties {
		if c.State != st {
			continue
		}
		if j := strings.Index(name, c.Name); j >= 0 && (j < at || j == at && len(c.Name) > len(counties[best].Name)) {
			best, at = i, j
		}
	}
	if best < 0 {
		return 0, 0
	}
	return counties[best].Lat, counties[best].Lon
}

var (
	reZFPIDs   = regexp.MustCompile(`^(?:[A-Z]{2}[ZC]\d{3}|\d{3})[-0-9>A-Z]*-$`)
	reZFPTime  = regexp.MustCompile(`^\d{3,4} [AP]M `)
	reZFPSplit = regexp.MustCompile(`,\s*(?:and\s+)?|\s+and\s+`)
	reZFPID    = regexp.MustCompile(`[A-Z]{2}Z\d{3}`)
)

type zfpZone struct {
	ids   []string
	name  string
	towns []string
}

// parseZFP reads each zone's header: ids, name, "Including the cities of".
func parseZFP(text string) []zfpZone {
	var out []zfpZone
	for _, blk := range strings.Split(strings.ReplaceAll(text, "\r", ""), "$$") {
		var z zfpZone
		var inc []string
		including := false
		for _, ln := range strings.Split(strings.TrimSpace(blk), "\n") {
			ln = strings.TrimSpace(ln)
			if len(z.ids) == 0 || z.name == "" && !including && reZFPIDs.MatchString(ln) {
				if reZFPIDs.MatchString(ln) {
					z.ids = append(z.ids, reZFPID.FindAllString(ln, -1)...)
				}
				continue
			}
			if ln == "" || reZFPTime.MatchString(ln) || strings.HasPrefix(ln, ".") {
				break
			}
			switch {
			case strings.HasPrefix(ln, "Including the cit"):
				including = true
				ln = strings.TrimPrefix(strings.TrimPrefix(ln, "Including the cities of"), "Including the city of")
				inc = append(inc, ln)
			case including:
				inc = append(inc, ln)
			case strings.HasSuffix(ln, "-") && z.name == "":
				z.name = strings.TrimSuffix(ln, "-")
			}
		}
		if len(z.ids) == 0 || len(inc) == 0 {
			continue
		}
		for _, c := range reZFPSplit.Split(strings.Join(strings.Fields(strings.Join(inc, " ")), " "), -1) {
			if c = strings.TrimSpace(c); c != "" && !strings.Contains(c, "Metro Area") && !strings.Contains(c, "Airport") {
				z.towns = append(z.towns, c)
			}
		}
		out = append(out, z)
	}
	return out
}

// zfp adds the towns each zone forecast names ("Including the cities of
// Kingwood and Bruceton Mills"): what NWR reads as "including the
// communities of".
func (b *builder) zfp(office string, counties []Entry) {
	listURL := fmt.Sprintf(urlZFPList, office)
	raw, at, err := b.fetch("nws/zfp-"+office+".json", listURL, true)
	n := 0
	var text string
	if err == nil {
		var l struct {
			Graph []struct {
				ID string `json:"id"`
			} `json:"@graph"`
		}
		// an issuance can be a partial update for a few zones: read the
		// last several, newest first, a zone's first header winning
		if err = json.Unmarshal(raw, &l); err == nil {
			for i := 0; i < len(l.Graph) && i < 8; i++ {
				p, _, perr := b.fetch(fmt.Sprintf("nws/zfp-%s-text-%d.json", office, i), fmt.Sprintf(urlProduct, l.Graph[i].ID), true)
				var prod struct {
					ProductText string `json:"productText"`
				}
				if perr == nil && json.Unmarshal(p, &prod) == nil {
					text += "\n$$\n" + prod.ProductText
				}
			}
		}
	}
	seenZone := map[string]bool{}
	for _, z := range parseZFP(text) {
		if seenZone[z.ids[0]] {
			continue
		}
		for _, id := range z.ids {
			seenZone[id] = true
		}
		st := z.ids[0][:2]
		lat, lon := zoneCentre(z.name, st, counties)
		if lat == 0 { // no county in the name: the first town it lists
			for _, e := range b.es {
				if (e.Kind == KindCity || e.Kind == KindCDP) && e.State == st && len(z.towns) > 0 && Key(e.Name) == Key(z.towns[0]) {
					lat, lon = e.Lat, e.Lon
					break
				}
			}
		}
		if lat == 0 || DistKm(b.o.Lat, b.o.Lon, lat, lon) > b.o.NearKm {
			continue
		}
		for _, id := range z.ids {
			if _, ok := b.zoneTown[id]; !ok && len(z.towns) > 0 {
				b.zoneTown[id] = z.towns[0]
			}
		}
		for _, c := range z.towns {
			b.es = append(b.es, Entry{Name: c, Kind: KindLocal, State: st, Lat: lat, Lon: lon, Note: "zfp"})
			n++
		}
	}
	b.note("NWS zone forecast "+office, listURL, at, n, err)
}

// ------------------------------------------------------------ observation sites

var reAirportWord = regexp.MustCompile(`(?i)\b(municipal|regional|rgnl|international|intl|airport|arpt|field|memorial|county|co\.?|air|airfield|ap|station)\b.*$`)

// obsSites: the ASOS/AWOS sites the hourly round-up reads, named by the
// town they go by ("Clarksburg, Clarksburg Benedum Airport" → Clarksburg).
func (b *builder) obsSites(cities []Entry) {
	raw, at, err := b.fetch("ncei/isd-history.csv", urlISD, true)
	type site struct {
		id       string
		lat, lon float64
	}
	var sites []site
	if err == nil {
		r := csv.NewReader(bytes.NewReader(raw))
		r.FieldsPerRecord = -1
		recs, cerr := r.ReadAll()
		err = cerr
		cut := time.Now().AddDate(-3, 0, 0).Format("20060102") // the file lags by months
		seen := map[string]bool{}
		for _, rec := range recs {
			if len(rec) < 11 || rec[3] != "US" || !reICAO.MatchString(rec[5]) || rec[10] < cut || seen[rec[5]] {
				continue
			}
			lat, lon := atof(rec[6]), atof(rec[7])
			if DistKm(b.o.Lat, b.o.Lon, lat, lon) > b.o.FarKm {
				continue
			}
			seen[rec[5]] = true
			sites = append(sites, site{rec[5], lat, lon})
		}
	}
	b.note("NCEI ISD station history", urlISD, at, len(sites), err)

	// sites the forecast zones list that ISD lacks (K2G4 Garrett County)
	inISD := map[string]bool{}
	for _, s := range sites {
		inISD[s.id] = true
	}
	for id := range b.zoneSites {
		if !inISD[id] {
			sites = append(sites, site{id: id})
		}
	}
	sort.Slice(sites, func(i, j int) bool { return sites[i].id < sites[j].id })

	// NWS names and positions, cached together
	type stInfo struct {
		Name     string  `json:"name"`
		Lat, Lon float64 `json:",omitempty"`
	}
	infoPath := filepath.Join(b.o.CacheDir, "nws", "station-info.json")
	info := map[string]stInfo{}
	if raw, err := os.ReadFile(infoPath); err == nil {
		json.Unmarshal(raw, &info)
	}
	fetched := 0
	for _, s := range sites {
		if _, ok := info[s.id]; ok || b.o.Offline {
			continue
		}
		raw, err := b.get(fmt.Sprintf(urlStation, s.id))
		var st struct {
			Geometry struct {
				Coordinates []float64 `json:"coordinates"`
			} `json:"geometry"`
			Properties struct {
				Name string `json:"name"`
			} `json:"properties"`
		}
		if err != nil || json.Unmarshal(raw, &st) != nil {
			info[s.id] = stInfo{} // not on the NWS API; don't ask again
			continue
		}
		in := stInfo{Name: st.Properties.Name}
		if len(st.Geometry.Coordinates) == 2 {
			in.Lon, in.Lat = st.Geometry.Coordinates[0], st.Geometry.Coordinates[1]
		}
		info[s.id] = in
		fetched++
		time.Sleep(150 * time.Millisecond)
	}
	if fetched > 0 {
		os.MkdirAll(filepath.Dir(infoPath), 0o755)
		if raw, err := json.Marshal(info); err == nil {
			os.WriteFile(infoPath, raw, 0o644)
		}
	}
	n := 0
	for _, s := range sites {
		in := info[s.id]
		if in.Name == "" {
			continue
		}
		if s.lat == 0 && s.lon == 0 {
			s.lat, s.lon = in.Lat, in.Lon
		}
		if s.lat == 0 || DistKm(b.o.Lat, b.o.Lon, s.lat, s.lon) > b.o.FarKm {
			continue
		}
		b.es = append(b.es, Entry{Name: in.Name, Kind: KindStation, Lat: s.lat, Lon: s.lon, Note: s.id})
		towns := obsTowns(in.Name, s.lat, s.lon, cities)
		near := false
		for _, t := range towns {
			near = near || t.Lat == 0 || DistKm(s.lat, s.lon, t.Lat, t.Lon) < 15
		}
		if !near { // "Garrett County Airport": the nearest town a zone forecast lists first (Oakland)
			var best *Entry
			bd := 30.0
			for z := range b.zoneTown {
				for i := range cities {
					c := &cities[i]
					if d := DistKm(s.lat, s.lon, c.Lat, c.Lon); Key(c.Name) == Key(b.zoneTown[z]) && d < bd {
						best, bd = c, d
					}
				}
			}
			if best != nil {
				towns = append(towns, *best)
			}
		}
		for _, town := range towns {
			b.es = append(b.es, Entry{Name: town.Name, Kind: KindObs, State: town.State, Lat: s.lat, Lon: s.lon, Pop: town.Pop, Note: s.id})
			n++
		}
	}
	b.note("NWS station names", "https://api.weather.gov/stations/{id}", time.Now(), n, nil)
}

// obsTowns: the town names a station goes by. The parts of its NWS name
// before the airport words that name a town within 60 km, else the
// largest town within 15 km.
func obsTowns(name string, lat, lon float64, cities []Entry) []Entry {
	var out []Entry
	lead := strings.Split(name, ",")[0]
	matched := false
	for _, alt := range strings.Split(lead, "/") { // "Washington/Dulles", "Staunton / Shenandoah"
		found := false
		for _, part := range reNameSplit.Split(alt, -1) { // "Morgantown Municipal-Hart Field"
			part = strings.TrimSpace(reAirportWord.ReplaceAllString(part, ""))
			if part == "" {
				continue
			}
			k := Key(part)
			var best *Entry
			for i := range cities {
				c := &cities[i]
				if Key(c.Name) == k && DistKm(lat, lon, c.Lat, c.Lon) < 60 && (best == nil || c.Pop > best.Pop) {
					best = c
				}
			}
			if best != nil {
				out = append(out, *best)
				matched, found = true, true
			}
		}
		// an alternate name that is no town ("Dulles"): kept as said
		if a := strings.TrimSpace(reAirportWord.ReplaceAllString(alt, "")); !found && strings.Contains(lead, "/") &&
			a != "" && len(strings.Fields(a)) <= 2 && !strings.ContainsAny(a, "0123456789-") {
			out = append(out, Entry{Name: a})
		}
	}
	if !matched { // the nearest town of some size: KLBE "Arnold Palmer Regional" → Latrobe
		var best *Entry
		bd := 0.0
		for i := range cities {
			c := &cities[i]
			d := DistKm(lat, lon, c.Lat, c.Lon)
			if c.Kind == KindCity && c.Pop >= 1000 && d < 15 && (best == nil || d < bd) {
				best, bd = c, d
			}
		}
		if best != nil {
			out = append(out, *best)
		}
	}
	return out
}

var reNameSplit = regexp.MustCompile(`\s*[–-]\s*`)

// ------------------------------------------------------------ river gauges

var (
	reGaugeName = regexp.MustCompile(`^(.+?) (?:at|near|below|above) (.+)$`)
	reGaugeTail = regexp.MustCompile(`\s*\(.*\)$|\s+-\s+.*$|\s+(Lock and Dam|L&D|L/d|Dam|Lock|Locks|Pool|Tailwater|Outlet)\b.*$`)
	reGaugeJunk = regexp.MustCompile(`\d|/|\b(Road|Rd|Ave|Avenue|Street|St|Pike|Highway|Bridge|TWP|IFLOWS|abv|Feeder|Canal)\b|\.`)
)

// gauges: NWS river forecast points ("Cheat River at Parsons"): the river
// and the town both go in.
func (b *builder) gauges() {
	dLat := b.o.NearKm / 111
	dLon := dLat / 0.77
	url := fmt.Sprintf(urlGauges, b.o.Lon-dLon, b.o.Lat-dLat, b.o.Lon+dLon, b.o.Lat+dLat)
	raw, at, err := b.fetch(fmt.Sprintf("nwps/gauges-%.1f_%.1f.json", b.o.Lat, b.o.Lon), url, true)
	var g struct {
		Gauges []struct {
			LID   string `json:"lid"`
			Name  string `json:"name"`
			State struct {
				Abbreviation string `json:"abbreviation"`
			} `json:"state"`
			Lat float64 `json:"latitude"`
			Lon float64 `json:"longitude"`
		} `json:"gauges"`
	}
	n := 0
	if err == nil {
		err = json.Unmarshal(raw, &g)
	}
	for _, x := range g.Gauges {
		m := reGaugeName.FindStringSubmatch(strings.TrimSpace(x.Name))
		if m == nil {
			continue
		}
		if DistKm(b.o.Lat, b.o.Lon, x.Lat, x.Lon) > b.o.NearKm {
			continue
		}
		river, town := strings.TrimSpace(m[1]), strings.TrimSpace(m[2])
		town = strings.TrimSpace(reGaugeTail.ReplaceAllString(town, ""))
		if reGaugeJunk.MatchString(town) {
			town = ""
		}
		b.es = append(b.es, Entry{Name: river, Kind: KindWater, State: x.State.Abbreviation, Lat: x.Lat, Lon: x.Lon, Note: "gauge"})
		if town != "" {
			b.es = append(b.es, Entry{Name: town, Kind: KindGauge, State: x.State.Abbreviation, Lat: x.Lat, Lon: x.Lon, River: river, Note: x.LID})
		}
		n++
	}
	b.note("NWPS river gauges", url, at, n, err)
}
