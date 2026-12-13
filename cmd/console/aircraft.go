package main

// Aircraft from our own receivers only (the hub ultrafeeder's readsb
// aircraft.json, fed by the node's 1090/978 dongle), enriched offline:
// tar1090-db metadata, ICAO-range country, airline from the callsign, the
// Duskfall sub-type classifier and VIP watchlist, frequent visitors and
// local alerts. Position history and trails live in internal/trackdb.
// Positions never come from the internet; optional photos do (photos.go).

import (
	"compress/gzip"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/sworrl/spectranode/internal/bus"
)

//go:embed vip-aircraft.json
var vipJSON []byte

// ---------------------------------------------------------------- VIP list

type vipEntry struct {
	Name     string `json:"name"`
	Category string `json:"category"`
	Type     string `json:"type"`
	Note     string `json:"note"`
	Reg      string `json:"reg"`
}

type vipPattern struct {
	Pattern  string `json:"pattern"`
	Category string `json:"category"`
	Note     string `json:"note"`
	re       *regexp.Regexp
}

type vipCat struct {
	Color     string `json:"color"`
	Icon      string `json:"icon"`
	Priority  int    `json:"priority"`
	Alert     bool   `json:"alert"`
	ShowTrail bool   `json:"show_trail"`
}

type vipList struct {
	Hex      map[string]vipEntry `json:"hex_codes"`
	Patterns []vipPattern        `json:"callsign_patterns"`
	Types    map[string]vipEntry `json:"types"`
	Cats     map[string]vipCat   `json:"categories"`
	typeKeys []string
}

type vipMatch struct {
	MatchType  string  `json:"match_type"`
	Confidence float64 `json:"confidence"`
	Name       string  `json:"name"`
	Category   string  `json:"category"`
	Note       string  `json:"note,omitempty"`
	vipCat
}

func loadVIP() (*vipList, error) {
	var v vipList
	if err := json.Unmarshal(vipJSON, &v); err != nil {
		return nil, err
	}
	for i := range v.Patterns {
		re, err := regexp.Compile(v.Patterns[i].Pattern)
		if err != nil {
			return nil, fmt.Errorf("vip pattern %q: %w", v.Patterns[i].Pattern, err)
		}
		v.Patterns[i].re = re
	}
	for k := range v.Types {
		v.typeKeys = append(v.typeKeys, k)
	}
	// Longest key first so "B52H" wins over "B52".
	sort.Slice(v.typeKeys, func(i, j int) bool { return len(v.typeKeys[i]) > len(v.typeKeys[j]) })
	return &v, nil
}

// match follows Duskfall's order: hex (1.0), callsign (0.9), type (0.7).
// Type matching is stricter than Duskfall's substring test, which flagged
// a Beech 1900 ("B190") as a B-1 bomber and a Cessna 208 as a C-20: here
// the type must equal the key or extend it with letters only (B52H, U2S).
func (v *vipList) match(hex, callsign, typ string) *vipMatch {
	mk := func(mt string, conf float64, name, cat, note string) *vipMatch {
		return &vipMatch{MatchType: mt, Confidence: conf, Name: name, Category: cat, Note: note, vipCat: v.Cats[cat]}
	}
	if e, ok := v.Hex[strings.ToLower(hex)]; ok {
		return mk("hex_code", 1, e.Name, e.Category, e.Note)
	}
	cs := strings.ToUpper(strings.TrimSpace(callsign))
	if cs != "" {
		for _, p := range v.Patterns {
			if p.re.MatchString(cs) {
				return mk("callsign", 0.9, cs+" ("+p.Note+")", p.Category, p.Note)
			}
		}
	}
	t := strings.NewReplacer("-", "", " ", "").Replace(strings.ToUpper(typ))
	if t != "" {
		for _, k := range v.typeKeys {
			if t == k || (strings.HasPrefix(t, k) && strings.Trim(t[len(k):], "ABCDEFGHIJKLMNOPQRSTUVWXYZ") == "") {
				e := v.Types[k]
				return mk("aircraft_type", 0.7, typ+" ("+e.Note+")", e.Category, e.Note)
			}
		}
	}
	return nil
}

// ---------------------------------------------------- Duskfall sub-types

var subCategory = map[string]string{
	"A1": "light", "A2": "general_aviation", "A3": "airliner", "A4": "airliner", "A5": "heavy", "A6": "heavy", "A7": "helicopter",
	"B1": "light", "B2": "light", "B4": "light", "B6": "light", "B7": "light",
}

var subType = map[string]string{
	"B738": "airliner", "B739": "airliner", "A320": "airliner", "A321": "airliner", "A319": "airliner", "B737": "airliner", "B77W": "airliner", "B772": "airliner",
	"B788": "airliner", "B789": "airliner", "A332": "airliner", "A333": "airliner", "A359": "airliner", "A35K": "airliner", "B763": "airliner", "B764": "airliner",
	"E190": "airliner", "E195": "airliner", "CRJ9": "airliner", "CRJ7": "airliner", "A20N": "airliner", "A21N": "airliner", "B38M": "airliner", "B39M": "airliner",
	"A380": "heavy", "B744": "heavy", "B748": "heavy", "AN124": "heavy", "A346": "heavy", "B77L": "heavy", "C17": "heavy",
	"B74S": "cargo", "B77F": "cargo",
	"B429": "helicopter", "EC35": "helicopter", "EC45": "helicopter", "S76": "helicopter", "B407": "helicopter", "R44": "helicopter", "R22": "helicopter", "AS50": "helicopter",
	"H60": "helicopter", "UH60": "helicopter", "AH64": "helicopter",
	"C172": "general_aviation", "C182": "general_aviation", "C208": "general_aviation", "PA28": "general_aviation", "PA32": "general_aviation", "SR22": "general_aviation",
	"PC12": "general_aviation", "TBM9": "general_aviation",
	"GLF5": "bizjet", "GLF6": "bizjet", "GL5T": "bizjet", "C680": "bizjet", "CL60": "bizjet", "LJ45": "bizjet", "LJ60": "bizjet", "F2TH": "bizjet",
	"FA7X": "bizjet", "FA8X": "bizjet", "C56X": "bizjet", "C750": "bizjet", "GLEX": "bizjet", "E55P": "bizjet", "PC24": "bizjet", "GALX": "bizjet",
	"CL35": "bizjet", "C25B": "bizjet", "C525": "bizjet", "C510": "bizjet",
}

func classifySub(category, typ string) string {
	if s, ok := subType[typ]; ok {
		return s
	}
	if s, ok := subCategory[category]; ok {
		return s
	}
	return "unknown"
}

// ---------------------------------------------------------------- tracker

type visit struct {
	Hex       string    `json:"hex"`
	First     time.Time `json:"first_seen"`
	Last      time.Time `json:"last_seen"`
	Sessions  int       `json:"sessions"`
	Callsigns []string  `json:"callsigns,omitempty"`
	Reg       string    `json:"reg,omitempty"`
	Type      string    `json:"type,omitempty"`
	Desc      string    `json:"desc,omitempty"`
	MinKm     float64   `json:"closest_km,omitempty"`
}

type acAlert struct {
	ID       string    `json:"id"`
	Time     time.Time `json:"time"`
	Hex      string    `json:"hex"`
	Callsign string    `json:"callsign,omitempty"`
	Reg      string    `json:"reg,omitempty"`
	Type     string    `json:"type,omitempty"`
	Kind     string    `json:"kind"` // vip emergency military
	Reason   string    `json:"reason"`
	Category string    `json:"category,omitempty"`
	Color    string    `json:"color,omitempty"`
	Note     string    `json:"note,omitempty"`
	Lat      *float64  `json:"lat,omitempty"`
	Lon      *float64  `json:"lon,omitempty"`
	Alt      any       `json:"alt,omitempty"`
}

type tracker struct {
	url    string
	dir    string
	db     *acDB
	vip    *vipList
	bus    *bus.Bus
	topic  string
	log    *slog.Logger
	home   func() (float64, float64, bool)
	client http.Client

	mu      sync.Mutex
	snap    []byte // enriched aircraft.json
	snapAt  time.Time
	visits  map[string]*visit
	alerts  []acAlert
	alerted map[string]time.Time // hex|kind → last raised
	vipNow  map[string]*vipMatch
	regs    []string // registrations in the latest snapshot (photo precache)
	err     string
}

const (
	visitGap  = 30 * time.Minute
	visitKeep = 30 * 24 * time.Hour
	alertKeep = 500
)

var squawkMeaning = map[string]string{"7500": "HIJACK", "7600": "COMMS FAIL", "7700": "EMERGENCY"}

func newTracker(url, dir string, db *acDB, b *bus.Bus, topic string, log *slog.Logger) (*tracker, error) {
	v, err := loadVIP()
	if err != nil {
		return nil, err
	}
	t := &tracker{url: url, dir: dir, db: db, vip: v, bus: b, topic: topic, log: log, client: http.Client{Timeout: 5 * time.Second},
		visits: map[string]*visit{}, alerted: map[string]time.Time{}, vipNow: map[string]*vipMatch{}}
	t.load()
	return t, nil
}

func (t *tracker) run(ctx context.Context) {
	tick := time.NewTicker(2 * time.Second)
	save := time.NewTicker(5 * time.Minute)
	defer tick.Stop()
	defer save.Stop()
	for {
		if err := t.poll(ctx); err != nil && ctx.Err() == nil {
			t.mu.Lock()
			t.err = err.Error()
			t.mu.Unlock()
		}
		select {
		case <-ctx.Done():
			t.save()
			return
		case <-save.C:
			t.save()
		case <-tick.C:
		}
	}
}

func (t *tracker) poll(ctx context.Context) error {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, t.url, nil)
	resp, err := t.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("aircraft.json: %s", resp.Status)
	}
	var raw struct {
		Now      float64          `json:"now"`
		Messages int64            `json:"messages"`
		Aircraft []map[string]any `json:"aircraft"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		return err
	}
	now := time.Now()
	hlat, hlon, hok := 0.0, 0.0, false
	if t.home != nil {
		hlat, hlon, hok = t.home()
	}
	var fresh []acAlert
	var regs []string
	t.mu.Lock()
	for _, a := range raw.Aircraft {
		hex, _ := a["hex"].(string)
		if hex == "" {
			continue
		}
		t.enrich(a, hex)
		if r, _ := a["r"].(string); r != "" {
			regs = append(regs, r)
		}
		cs, _ := a["flight"].(string)
		cs = strings.TrimSpace(cs)
		lat, latOK := a["lat"].(float64)
		lon, lonOK := a["lon"].(float64)
		vm, _ := a["vip"].(*vipMatch)
		// visits
		vs := t.visits[hex]
		if vs == nil {
			vs = &visit{Hex: hex, First: now, Sessions: 1}
			t.visits[hex] = vs
		} else if now.Sub(vs.Last) > visitGap {
			vs.Sessions++
		}
		vs.Last = now
		if cs != "" && !contains(vs.Callsigns, cs) {
			vs.Callsigns = append(vs.Callsigns, cs)
			if len(vs.Callsigns) > 8 {
				vs.Callsigns = vs.Callsigns[1:]
			}
		}
		vs.Reg, _ = a["r"].(string)
		vs.Type, _ = a["t"].(string)
		vs.Desc, _ = a["desc"].(string)
		if latOK && lonOK && hok {
			if d := haversineKm(hlat, hlon, lat, lon); vs.MinKm == 0 || d < vs.MinKm {
				vs.MinKm = math.Round(d*10) / 10
			}
		}
		// alerts: VIP categories with alert set, emergency squawks, military
		sq, _ := a["squawk"].(string)
		reasons := [][3]string{}
		if vm != nil && vm.Alert {
			reasons = append(reasons, [3]string{"vip", vm.Category + ": " + vm.Name, vm.Category})
		}
		if m, ok := squawkMeaning[sq]; ok {
			reasons = append(reasons, [3]string{"emergency", "Squawk " + sq + " " + m, ""})
		}
		if mil, _ := a["mil"].(bool); mil {
			reasons = append(reasons, [3]string{"military", "Military aircraft" + typeSuffix(a), ""})
		}
		for _, r := range reasons {
			key := hex + "|" + r[0]
			if last, ok := t.alerted[key]; ok && now.Sub(last) < visitGap {
				t.alerted[key] = now // still the same sighting
				continue
			}
			t.alerted[key] = now
			al := acAlert{ID: fmt.Sprintf("%s-%s-%d", hex, r[0], now.Unix()), Time: now, Hex: hex, Callsign: cs, Kind: r[0], Reason: r[1], Category: r[2], Alt: a["alt_baro"]}
			al.Reg, _ = a["r"].(string)
			al.Type, _ = a["t"].(string)
			if vm != nil {
				al.Color, al.Note = vm.Color, vm.Note
			}
			if latOK && lonOK {
				la, lo := lat, lon
				al.Lat, al.Lon = &la, &lo
			}
			fresh = append(fresh, al)
		}
	}
	for hex, v := range t.visits {
		if now.Sub(v.Last) > visitKeep {
			delete(t.visits, hex)
		}
	}
	t.alerts = append(t.alerts, fresh...)
	if len(t.alerts) > alertKeep {
		t.alerts = t.alerts[len(t.alerts)-alertKeep:]
	}
	out := map[string]any{"now": raw.Now, "messages": raw.Messages, "aircraft": raw.Aircraft, "db": len(t.db.rows) > 0}
	b, err := json.Marshal(out)
	if err == nil {
		t.snap, t.snapAt, t.err, t.regs = b, now, "", regs
	}
	t.mu.Unlock()
	for _, al := range fresh {
		t.log.Info("aircraft alert", "hex", al.Hex, "kind", al.Kind, "reason", al.Reason)
		if t.bus != nil {
			t.bus.PublishJSON(t.topic, false, al)
		}
	}
	return err
}

func typeSuffix(a map[string]any) string {
	if s, _ := a["desc"].(string); s != "" {
		return " — " + s
	}
	if s, _ := a["t"].(string); s != "" {
		return " — " + s
	}
	return ""
}

// enrich adds offline metadata to one readsb aircraft (in place).
func (t *tracker) enrich(a map[string]any, hex string) {
	m := t.db.lookup(hex)
	setIf := func(k, v string) {
		if v == "" {
			return
		}
		if cur, _ := a[k].(string); cur == "" {
			a[k] = v
		}
	}
	setIf("r", m.Reg)
	setIf("t", m.Type)
	setIf("desc", m.Desc)
	setIf("ownOp", m.OwnOp)
	setIf("year", m.Year)
	if m.Mil {
		a["mil"] = true
	}
	if m.Interesting {
		a["interesting"] = true
	}
	if m.PIA {
		a["pia"] = true
	}
	if m.LADD {
		a["ladd"] = true
	}
	if m.Country != "" {
		a["country"], a["country_code"] = m.Country, strings.ToUpper(m.CountryCode)
	}
	typ, _ := a["t"].(string)
	cat, _ := a["category"].(string)
	if td, ok := t.db.types[typ]; ok {
		a["type_desc"], a["type_class"], a["wtc"] = td[0], td[1], td[2]
	}
	if s := t.db.icon(typ, cat); s != "" {
		a["icon"] = s
	}
	cs, _ := a["flight"].(string)
	cs = strings.TrimSpace(cs)
	if len(cs) > 3 && isUpper3(cs[:3]) && cs[3] >= '0' && cs[3] <= '9' {
		if op, ok := t.db.operators[cs[:3]]; ok {
			a["operator"] = op
		}
	}
	a["sub_type"] = classifySub(cat, typ)
	src, _ := a["type"].(string)
	switch {
	case strings.HasPrefix(src, "uat"):
		a["src"] = "uat"
	case strings.HasPrefix(src, "adsr"):
		a["src"] = "adsr"
	case strings.HasPrefix(src, "tisb"):
		a["src"] = "tisb"
	case src == "mlat":
		a["src"] = "mlat"
	case strings.HasPrefix(src, "adsb"):
		a["src"] = "1090"
	case src != "":
		a["src"] = src
	}
	if vm := t.vip.match(hex, cs, typ); vm != nil {
		a["vip"] = vm
	}
}

func isUpper3(s string) bool {
	for i := 0; i < 3; i++ {
		if s[i] < 'A' || s[i] > 'Z' {
			return false
		}
	}
	return true
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

func haversineKm(a, b, c, d float64) float64 {
	r := math.Pi / 180
	x := math.Sin((c-a)*r/2)*math.Sin((c-a)*r/2) + math.Cos(a*r)*math.Cos(c*r)*math.Sin((d-b)*r/2)*math.Sin((d-b)*r/2)
	return 12742 * math.Asin(math.Sqrt(x))
}

// ---------------------------------------------------------------- persist

type acState struct {
	Visits  map[string]*visit    `json:"visits"`
	Alerts  []acAlert            `json:"alerts"`
	Alerted map[string]time.Time `json:"alerted"`
}

func (t *tracker) statePath() string { return filepath.Join(t.dir, "aircraft-state.json.gz") }

func (t *tracker) save() {
	t.mu.Lock()
	st := acState{Visits: t.visits, Alerts: t.alerts, Alerted: t.alerted}
	b, err := json.Marshal(st)
	t.mu.Unlock()
	if err != nil {
		return
	}
	tmp := t.statePath() + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		t.log.Warn("aircraft state", "err", err)
		return
	}
	zw := gzip.NewWriter(f)
	zw.Write(b)
	zw.Close()
	f.Close()
	os.Rename(tmp, t.statePath())
}

func (t *tracker) load() {
	f, err := os.Open(t.statePath())
	if err != nil {
		return
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return
	}
	var st acState
	if json.NewDecoder(zr).Decode(&st) != nil {
		return
	}
	if st.Visits != nil {
		t.visits = st.Visits
	}
	if st.Alerted != nil {
		t.alerted = st.Alerted
	}
	t.alerts = st.Alerts
}

// ---------------------------------------------------------------- HTTP

func (t *tracker) routes(mux *http.ServeMux, flagDir string) {
	mux.HandleFunc("GET /api/aircraft", func(w http.ResponseWriter, _ *http.Request) {
		t.mu.Lock()
		b, at, e := t.snap, t.snapAt, t.err
		t.mu.Unlock()
		if b == nil || time.Since(at) > 30*time.Second {
			http.Error(w, "no aircraft data: "+e, http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.Write(b)
	})
	mux.HandleFunc("GET /api/aircraft/alerts", func(w http.ResponseWriter, _ *http.Request) {
		t.mu.Lock()
		out := make([]acAlert, len(t.alerts))
		for i, a := range t.alerts {
			out[len(out)-1-i] = a // newest first
		}
		t.mu.Unlock()
		writeJSON(w, out)
	})
	mux.HandleFunc("GET /api/aircraft/visitors", func(w http.ResponseWriter, r *http.Request) {
		t.mu.Lock()
		var out []visit
		for _, v := range t.visits {
			out = append(out, *v)
		}
		t.mu.Unlock()
		sort.Slice(out, func(i, j int) bool {
			if out[i].Sessions != out[j].Sessions {
				return out[i].Sessions > out[j].Sessions
			}
			return out[i].Last.After(out[j].Last)
		})
		if hex := r.URL.Query().Get("hex"); hex != "" {
			for _, v := range out {
				if v.Hex == strings.ToLower(hex) {
					writeJSON(w, v)
					return
				}
			}
			http.NotFound(w, r)
			return
		}
		if len(out) > 100 {
			out = out[:100]
		}
		writeJSON(w, out)
	})
	mux.HandleFunc("GET /api/aircraft/meta", func(w http.ResponseWriter, _ *http.Request) {
		cats := t.vip.Cats
		writeJSON(w, map[string]any{"airframes": len(t.db.rows), "ranges": len(t.db.ranges), "operators": len(t.db.operators), "types": len(t.db.types),
			"icons": len(t.db.iconType), "db_loaded": t.db.loaded, "db_errors": t.db.errs, "vip_categories": cats,
			"vip_counts": map[string]int{"hex": len(t.vip.Hex), "callsign_patterns": len(t.vip.Patterns), "types": len(t.vip.Types)}})
	})
	// Country flags shipped with tar1090 (flags/3x2/<CC>.svg).
	mux.HandleFunc("GET /flags/{cc}", func(w http.ResponseWriter, r *http.Request) {
		cc := strings.ToUpper(strings.TrimSuffix(r.PathValue("cc"), ".svg"))
		if !ccName.MatchString(cc) {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "public, max-age=604800")
		http.ServeFile(w, r, filepath.Join(flagDir, cc+".svg"))
	})
}

var ccName = regexp.MustCompile(`^[A-Z]{2}$`)

// currentRegs lists the registrations we are receiving right now.
func (t *tracker) currentRegs() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]string(nil), t.regs...)
}
