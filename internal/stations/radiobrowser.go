package stations

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Internet streams from Radio-Browser (radio-browser.info), the open
// community directory of radio streams. Its site states: "Data license:
// public domain" and "Everyone is free to use the collected data (station
// names, tags, links to stream, links to homepages, language, country,
// state) in their works. I give all the rights I have at the accumulated
// data to the public domain." Favicons are NOT taken: they are the
// stations' own marks (the site says so too), and the UI draws outline art.
//
// The directory is keyed by stream, not by licence, so matching is
// deliberately conservative: a call sign must appear as a token in the
// entry's name (in capitals), as a whole tag, or as a label of its
// homepage's host name, AND the entry must agree with the row on
// frequency when it states one, otherwise on state or position. An entry
// that could be either the AM or the FM of one call stays unmatched.

const (
	// RadioBrowserCacheFile is the cache's name inside Options.CacheDir.
	RadioBrowserCacheFile = "radio-browser-US.json.gz"
	radioBrowserMaxAge    = 7 * 24 * time.Hour
)

// RadioBrowser is the stream entry matched to a station.
type RadioBrowser struct {
	UUID      string `json:"uuid"`
	Name      string `json:"name"`
	Homepage  string `json:"homepage,omitempty"`
	Tags      string `json:"tags,omitempty"`
	StreamURL string `json:"stream_url"`
	Codec     string `json:"codec,omitempty"`
	Bitrate   int    `json:"bitrate,omitempty"` // kbit/s
	HLS       bool   `json:"hls,omitempty"`
	LastOK    bool   `json:"last_check_ok"`
}

// rbStation is the part of the API's station record we read.
type rbStation struct {
	StationUUID string   `json:"stationuuid"`
	Name        string   `json:"name"`
	URL         string   `json:"url"`
	URLResolved string   `json:"url_resolved"`
	Homepage    string   `json:"homepage"`
	Tags        string   `json:"tags"`
	CountryCode string   `json:"countrycode"`
	State       string   `json:"state"`
	Codec       string   `json:"codec"`
	Bitrate     int      `json:"bitrate"`
	HLS         int      `json:"hls"`
	LastCheckOK int      `json:"lastcheckok"`
	Votes       int      `json:"votes"`
	GeoLat      *float64 `json:"geo_lat"`
	GeoLong     *float64 `json:"geo_long"`
}

type rbCache struct {
	Fetched  time.Time   `json:"fetched"`
	Server   string      `json:"server"`
	Stations []rbStation `json:"stations"`
}

// radioBrowserServers follows the API's advice: resolve
// all.api.radio-browser.info, name each address by reverse lookup, and
// try them in random order. de1 is the fallback if DNS gives nothing.
func radioBrowserServers(ctx context.Context) []string {
	var r net.Resolver
	seen := map[string]bool{}
	var out []string
	ips, _ := r.LookupHost(ctx, "all.api.radio-browser.info")
	for _, ip := range ips {
		names, _ := r.LookupAddr(ctx, ip)
		for _, n := range names {
			n = strings.TrimSuffix(n, ".")
			if strings.HasSuffix(n, ".api.radio-browser.info") && !seen[n] {
				seen[n] = true
				out = append(out, n)
			}
		}
	}
	rand.Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })
	if !seen["de1.api.radio-browser.info"] {
		out = append(out, "de1.api.radio-browser.info")
	}
	return out
}

func fetchRadioBrowser(ctx context.Context, o Options) (rbCache, error) {
	var lastErr error
	for _, host := range radioBrowserServers(ctx) {
		u := "https://" + host + "/json/stations/bycountrycodeexact/US?" +
			url.Values{"hidebroken": {"true"}, "order": {"name"}, "limit": {"100000"}}.Encode()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return rbCache{}, err
		}
		req.Header.Set("User-Agent", o.ua())
		resp, err := o.client().Do(req)
		if err != nil {
			lastErr = err
			o.logf("radio-browser: %s: %v", host, err)
			continue
		}
		var list []rbStation
		if resp.StatusCode != http.StatusOK {
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 200))
			lastErr = fmt.Errorf("%s: %s %s", host, resp.Status, strings.TrimSpace(string(b)))
		} else {
			lastErr = json.NewDecoder(resp.Body).Decode(&list)
		}
		resp.Body.Close()
		if lastErr == nil {
			return rbCache{Fetched: time.Now().UTC(), Server: host, Stations: list}, nil
		}
		o.logf("radio-browser: %v", lastErr)
	}
	if lastErr == nil {
		lastErr = errors.New("no server")
	}
	return rbCache{}, lastErr
}

// applyRadioBrowser loads (refreshing at most weekly) the US directory
// and attaches the best matching entry to each row.
func applyRadioBrowser(ctx context.Context, rows []Station, o Options) (SourceInfo, error) {
	info := SourceInfo{Name: "Radio-Browser community directory", Licence: "public domain (radio-browser.info: \"Data license: public domain\")",
		URL: "https://www.radio-browser.info/"}
	path := filepath.Join(o.CacheDir, RadioBrowserCacheFile)
	maxAge := o.RadioBrowserMaxAge
	if maxAge <= 0 {
		maxAge = radioBrowserMaxAge
	}
	var c rbCache
	cacheErr := readGzJSON(path, &c)
	var fetchErr error
	if !o.Offline && (cacheErr != nil || time.Since(c.Fetched) > maxAge) {
		if fresh, err := fetchRadioBrowser(ctx, o); err != nil {
			fetchErr = fmt.Errorf("fetch failed (%w); using the cache", err)
		} else {
			c = fresh
			if err := writeGzJSON(path, c); err != nil {
				o.logf("radio-browser: caching: %v", err)
			}
			o.logf("radio-browser: %d US entries from %s", len(c.Stations), c.Server)
		}
	}
	if len(c.Stations) == 0 {
		info.Note = "no directory cached"
		if fetchErr != nil {
			return info, fetchErr
		}
		return info, nil
	}
	info.Fetched = c.Fetched
	n := matchRadioBrowser(rows, c.Stations)
	info.Count = n
	info.Note = fmt.Sprintf("%d directory entries, %d stations matched", len(c.Stations), n)
	o.logf("radio-browser: %s", info.Note)
	return info, fetchErr
}

var usStateNames = map[string]string{
	"alabama": "AL", "alaska": "AK", "arizona": "AZ", "arkansas": "AR", "california": "CA", "colorado": "CO",
	"connecticut": "CT", "delaware": "DE", "district of columbia": "DC", "washington dc": "DC", "washington, d.c.": "DC",
	"florida": "FL", "georgia": "GA", "hawaii": "HI", "idaho": "ID", "illinois": "IL", "indiana": "IN", "iowa": "IA",
	"kansas": "KS", "kentucky": "KY", "louisiana": "LA", "maine": "ME", "maryland": "MD", "massachusetts": "MA",
	"michigan": "MI", "minnesota": "MN", "mississippi": "MS", "missouri": "MO", "montana": "MT", "nebraska": "NE",
	"nevada": "NV", "new hampshire": "NH", "new jersey": "NJ", "new mexico": "NM", "new york": "NY",
	"north carolina": "NC", "north dakota": "ND", "ohio": "OH", "oklahoma": "OK", "oregon": "OR",
	"pennsylvania": "PA", "rhode island": "RI", "south carolina": "SC", "south dakota": "SD", "tennessee": "TN",
	"texas": "TX", "utah": "UT", "vermont": "VT", "virginia": "VA", "washington": "WA", "west virginia": "WV",
	"wisconsin": "WI", "wyoming": "WY", "puerto rico": "PR", "guam": "GU", "virgin islands": "VI",
}

func stateCode(s string) string {
	t := strings.ToLower(strings.TrimSpace(s))
	if c, ok := usStateNames[t]; ok {
		return c
	}
	if len(t) == 2 {
		return strings.ToUpper(t)
	}
	return ""
}

var (
	reRBCall  = regexp.MustCompile(`\b([KW][A-Z]{2,3})(?:-(FM|AM|LP|LPFM))?\b`)
	reRBFreq  = regexp.MustCompile(`(?:^|[^0-9.])(\d{2,3}\.\d)(?:[^0-9]|$)`)
	reRBAMKHz = regexp.MustCompile(`(?i)(?:^|[^0-9.])(\d{3,4})\s*(?:am|khz)\b`)
	reRBAMTag = regexp.MustCompile(`(?i)\bam\b`)
	reRBFMTag = regexp.MustCompile(`(?i)\bfm\b`)
	reRBHD    = regexp.MustCompile(`(?i)\bHD\s*-?[2-9]\b|-HD[2-9]\b`)
)

type rbCand struct {
	call string
	band string // "FM", "AM" or "" from a suffix or the text
}

// rbCalls is every call-sign token an entry offers: capitals in its name,
// a whole tag, a homepage host label (wvaq.com, kdka.radio.com, wvaqfm.com).
func rbCalls(e *rbStation) []rbCand {
	var out []rbCand
	seen := map[string]bool{}
	add := func(c, band string) {
		if !seen[c+band] {
			seen[c+band] = true
			out = append(out, rbCand{c, band})
		}
	}
	for _, m := range reRBCall.FindAllStringSubmatch(e.Name, -1) {
		band := m[2]
		if band == "LP" || band == "LPFM" {
			band = "FM"
		}
		add(m[1], band)
	}
	for _, t := range strings.Split(e.Tags, ",") {
		t = strings.ToUpper(strings.TrimSpace(t))
		if m := reRBCall.FindStringSubmatch(t); m != nil && m[0] == t {
			add(m[1], m[2])
		}
	}
	if u, err := url.Parse(strings.TrimSpace(e.Homepage)); err == nil {
		for _, l := range strings.Split(strings.ToUpper(u.Hostname()), ".") {
			switch {
			case reRBCall.MatchString(l) && reRBCall.FindString(l) == l:
				add(l, "")
			case len(l) >= 5 && (strings.HasSuffix(l, "FM") || strings.HasSuffix(l, "AM")):
				base := l[:len(l)-2]
				if m := reRBCall.FindString(base); m == base && len(base) >= 3 {
					add(base, l[len(l)-2:])
				}
			}
		}
	}
	return out
}

// rbFreqs is the frequencies an entry's name or tags state.
func rbFreqs(e *rbStation) (fmKHz, amKHz []int) {
	text := e.Name + " , " + e.Tags
	for _, m := range reRBFreq.FindAllStringSubmatch(text, -1) {
		var v float64
		fmt.Sscanf(m[1], "%g", &v)
		if v >= 87.5 && v <= 108 {
			fmKHz = append(fmKHz, int(math.Round(v*1000)))
		}
	}
	for _, m := range reRBAMKHz.FindAllStringSubmatch(text, -1) {
		var v int
		fmt.Sscanf(m[1], "%d", &v)
		if v >= 530 && v <= 1710 {
			amKHz = append(amKHz, v)
		}
	}
	return
}

func containsInt(xs []int, v, tol int) bool {
	for _, x := range xs {
		if abs(x-v) <= tol {
			return true
		}
	}
	return false
}

// rbScore orders several entries for one station: working, then voted,
// then bitrate.
func rbScore(e *rbStation) int { return e.LastCheckOK*1_000_000 + e.Votes*10 + min(e.Bitrate, 9) }

func matchRadioBrowser(rows []Station, list []rbStation) int {
	byBase := map[string][]int{}
	for i := range rows {
		if rows[i].Country == "US" && rows[i].Service != "FX" {
			b := BaseCall(rows[i].Call)
			byBase[b] = append(byBase[b], i)
		}
	}
	best := map[int]int{} // row -> entry
	for ei := range list {
		e := &list[ei]
		// An HD2/HD3 stream carries a different programme from the
		// station's main channel, which is what the row describes.
		if (e.URLResolved == "" && e.URL == "") || reRBHD.MatchString(e.Name) {
			continue
		}
		fmK, amK := rbFreqs(e)
		hasFreq := len(fmK)+len(amK) > 0
		st := stateCode(e.State)
		var hits []int
		for _, cd := range rbCalls(e) {
			for _, ri := range byBase[cd.call] {
				s := &rows[ri]
				if cd.band == "FM" && !s.FMBand() || cd.band == "AM" && s.FMBand() {
					continue
				}
				ok := false
				switch {
				case hasFreq:
					ok = (s.FMBand() && containsInt(fmK, s.KHz, 50)) || (!s.FMBand() && containsInt(amK, s.KHz, 0))
				case st != "" && st == s.State:
					ok = true
				case e.GeoLat != nil && e.GeoLong != nil && s.Lat != nil:
					ok = (*e.GeoLat != 0 || *e.GeoLong != 0) &&
						distKm(*e.GeoLat, *e.GeoLong, *s.Lat, *s.Lon) <= 150
				}
				if ok {
					hits = append(hits, ri)
				}
			}
		}
		// Without a stated frequency an entry that fits both an AM and an
		// FM row of one call (KDKA, KDKA-FM) cannot be told apart.
		if !hasFreq && len(hits) > 1 {
			am, fm := false, false
			for _, ri := range hits {
				if rows[ri].FMBand() {
					fm = true
				} else {
					am = true
				}
			}
			if am && fm {
				switch {
				case reRBFMTag.MatchString(e.Name + " " + e.Tags):
					hits = filterRows(rows, hits, true)
				case reRBAMTag.MatchString(e.Name + " " + e.Tags):
					hits = filterRows(rows, hits, false)
				default:
					hits = nil
				}
			}
		}
		for _, ri := range hits {
			if old, ok := best[ri]; !ok || rbScore(e) > rbScore(&list[old]) {
				best[ri] = ei
			}
		}
	}
	idx := make([]int, 0, len(best))
	for ri := range best {
		idx = append(idx, ri)
	}
	sort.Ints(idx)
	for _, ri := range idx {
		e := &list[best[ri]]
		stream := e.URLResolved
		if stream == "" {
			stream = e.URL
		}
		rows[ri].RadioBrowser = &RadioBrowser{UUID: e.StationUUID, Name: strings.TrimSpace(e.Name),
			Homepage: e.Homepage, Tags: e.Tags, StreamURL: stream, Codec: e.Codec, Bitrate: e.Bitrate,
			HLS: e.HLS != 0, LastOK: e.LastCheckOK != 0}
	}
	return len(best)
}

func filterRows(rows []Station, hits []int, fm bool) []int {
	var out []int
	for _, ri := range hits {
		if rows[ri].FMBand() == fm {
			out = append(out, ri)
		}
	}
	return out
}

func distKm(aLat, aLon, bLat, bLon float64) float64 {
	r := math.Pi / 180
	h := math.Pow(math.Sin((bLat-aLat)*r/2), 2) + math.Cos(aLat*r)*math.Cos(bLat*r)*math.Pow(math.Sin((bLon-aLon)*r/2), 2)
	return 12742 * math.Asin(math.Min(1, math.Sqrt(h)))
}

// RadioBrowserCacheAge is how old the cached directory is, for a status
// line; false when there is none.
func RadioBrowserCacheAge(cacheDir string) (time.Duration, bool) {
	var c rbCache
	if err := readGzJSON(filepath.Join(cacheDir, RadioBrowserCacheFile), &c); err != nil {
		return 0, false
	}
	return time.Since(c.Fetched), true
}
