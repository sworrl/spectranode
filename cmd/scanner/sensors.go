package main

// Nearby wireless sensors: the duty cycle listens every DUTY_SENSORS_EVERY
// (or, with the "sensors" idle task, continuously) for DUTY_SENSORS_LISTEN
// with upstream decoders: rtl_433 hopping sensorBands (weather stations,
// tire-pressure sensors, alarm sensors, other ISM devices), then rtlamr on 912.6 MHz (ERT utility meters). Every device is
// kept and sorted into a category; each sighting records where the station
// was and how strong the signal was, so fixed transmitters (meters,
// weather stations) can later be placed by multilateration as the station
// moves (see the BeaconFix interop plan).

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sworrl/spectranode/internal/sdrpool"
)

// weather/environment fields, as rtl_433 names them.
var weatherFields = map[string]bool{
	"temperature_C": true, "temperature_F": true, "temperature_1_C": true, "temperature_2_C": true,
	"humidity": true, "humidity_1": true, "moisture": true, "dew_point_C": true, "pressure_hPa": true,
	"wind_avg_km_h": true, "wind_avg_m_s": true, "wind_avg_mi_h": true, "wind_max_km_h": true, "wind_max_m_s": true,
	"wind_max_mi_h": true, "wind_dir_deg": true, "wind_speed_km_h": true,
	"rain_mm": true, "rain_in": true, "rain_rate_mm_h": true, "rain_rate_in_h": true,
	"uv": true, "uvi": true, "light_lux": true, "lux": true, "strike_count": true, "storm_dist": true, "storm_dist_km": true,
}

// fields that describe the decode, not the device
var metaFields = map[string]bool{"time": true, "model": true, "id": true, "channel": true, "mic": true, "rssi": true,
	"snr": true, "noise": true, "freq": true, "freq1": true, "freq2": true, "mod": true, "protocol": true}

// sensorCategory sorts a device: weather, tpms, meter, security, remote,
// energy, other.
func sensorCategory(model, typ string, vals map[string]float64) string {
	m := strings.ToLower(model + " " + typ)
	toks := strings.FieldsFunc(m, func(r rune) bool { return r < 'a' || r > 'z' })
	has := func(ws ...string) bool {
		for _, t := range toks {
			for _, w := range ws {
				if t == w {
					return true
				}
			}
		}
		return false
	}
	switch {
	case strings.Contains(m, "tpms") || strings.Contains(m, "tire") || strings.Contains(m, "tyre") || has("schrader", "toyota", "ford", "renault", "citroen", "pmv", "jansite", "abarth", "hyundai", "kia", "bmw", "porsche", "truck"):
		return "tpms"
	case has("ert", "scm", "scmplus", "idm", "netidm", "r900", "neptune", "gridstream") || strings.Contains(m, "meter"):
		return "meter"
	case has("door", "window", "security", "alarm", "motion", "pir", "smoke", "contact", "interlogix", "dsc", "honeywell", "visonic"):
		return "security"
	case has("remote", "keyfob", "doorbell", "button", "switch", "garage", "gate"):
		return "remote"
	case has("energy", "power", "current", "efergy", "owl", "cm180", "currentcost"):
		return "energy"
	}
	for k := range vals {
		if weatherFields[k] {
			return "weather"
		}
	}
	return "other"
}

// Sensor is one station or sensor heard.
type Sensor struct {
	Key      string             `json:"key"`
	Model    string             `json:"model"`
	ID       string             `json:"id"`
	Channel  string             `json:"channel,omitempty"`
	FreqMHz  float64            `json:"freq_mhz,omitempty"`
	Category string             `json:"category"` // weather tpms meter security remote energy other
	Readings map[string]float64 `json:"readings"`
	Info     map[string]string  `json:"info,omitempty"` // non-numeric fields (flags, state, codes)
	// Series: numeric arrays from the last decode (IDM's 47 differential
	// consumption intervals).
	Series    map[string][]float64 `json:"series,omitempty"`
	Lat       float64              `json:"lat,omitempty"` // station position at the last sighting
	Lon       float64              `json:"lon,omitempty"`
	RSSI      float64              `json:"rssi,omitempty"`
	SNR       float64              `json:"snr,omitempty"`
	FirstSeen time.Time            `json:"first_seen"`
	LastSeen  time.Time            `json:"last_seen"`
	Count     int                  `json:"count"`
	// HeardBy is per dongle, so radios and antennas can be compared on the
	// same transmitters.
	HeardBy map[string]*DevHeard `json:"heard_by,omitempty"`
	// User is what the user knows about it; decodes never change it.
	User *SensorUser `json:"user,omitempty"`
	// Decoded and Summary are rebuilt on every read (sensordecode.go) and
	// never stored, so a fixed rule applies to everything heard before.
	Decoded []DecodedField `json:"decoded,omitempty"`
	Summary string         `json:"summary,omitempty"`
}

// SensorUser is the user's own note on a sensor: whose it is, a name, and
// where it is.
type SensorUser struct {
	Owner   string    `json:"owner,omitempty"` // mine mine? neighbor neighbor? passing ignore ("" = unknown)
	Name    string    `json:"name,omitempty"`
	Where   string    `json:"where,omitempty"` // "Jeep, left front", "back porch rain gauge"
	Lat     *float64  `json:"lat,omitempty"`   // placed by the user
	Lon     *float64  `json:"lon,omitempty"`
	Notes   string    `json:"notes,omitempty"`
	Updated time.Time `json:"updated"`
}

var sensorOwners = map[string]bool{"": true, "mine": true, "mine?": true, "neighbor": true, "neighbor?": true, "passing": true, "ignore": true}

// mine: the user's own sensors (or suspected), which get listening priority.
func (u *SensorUser) mine() bool { return u != nil && (u.Owner == "mine" || u.Owner == "mine?") }

// DevHeard is how one dongle has heard one sensor.
type DevHeard struct {
	Count    int       `json:"count"`
	Last     time.Time `json:"last"`
	RSSI     float64   `json:"rssi,omitempty"` // last
	BestRSSI float64   `json:"best_rssi,omitempty"`
	SNR      float64   `json:"snr,omitempty"` // last
}

// SensorRound is one decoder run on one dongle.
type SensorRound struct {
	Device  string         `json:"device"`
	Decoder string         `json:"decoder"` // rtl_433 or rtlamr
	Start   time.Time      `json:"start"`
	End     time.Time      `json:"end"`
	Kept    int            `json:"kept"`
	Bands   map[string]int `json:"bands,omitempty"` // decodes per band (MHz)
	Error   string         `json:"error,omitempty"`
}

// SensorPoint is one sighting: the reading, and where and how strongly
// the station heard it (inputs for placing fixed transmitters).
type SensorPoint struct {
	T time.Time          `json:"t"`
	V map[string]float64 `json:"v"`
	// A: arrays (IDM intervals), kept on about one point an hour; 47
	// intervals of 5 min cover 3 h 55 min, so that's enough to chart usage.
	A    map[string][]float64 `json:"a,omitempty"`
	Lat  float64              `json:"lat,omitempty"`
	Lon  float64              `json:"lon,omitempty"`
	RSSI float64              `json:"rssi,omitempty"`
	Dev  string               `json:"dev,omitempty"`
}

type sensorStore struct {
	dir    string
	mu     sync.Mutex
	byID   map[string]*Sensor
	hist   map[string][]SensorPoint // last 30 days (weather: a point per 5 min)
	rounds []SensorRound            // last 500
}

func newSensorStore(dir string) *sensorStore {
	st := &sensorStore{dir: dir, byID: map[string]*Sensor{}, hist: map[string][]SensorPoint{}}
	os.MkdirAll(dir, 0o755)
	if b, err := os.ReadFile(filepath.Join(dir, "sensors.json")); err == nil {
		var saved struct {
			Sensors map[string]*Sensor       `json:"sensors"`
			History map[string][]SensorPoint `json:"history"`
			Rounds  []SensorRound            `json:"rounds"`
		}
		if json.Unmarshal(b, &saved) == nil {
			st.rounds = saved.Rounds
			// Re-key entries saved before keys were made topic-safe and
			// numeric ids stopped printing as floats.
			for _, sn := range saved.Sensors {
				if f, err := strconv.ParseFloat(sn.ID, 64); err == nil && strings.ContainsAny(sn.ID, "e.") {
					sn.ID = idString(f)
				}
				old := sn.Key
				sn.Decoded, sn.Summary = nil, ""
				if sn.Category == "other" { // saved before the category rule knew the model
					sn.Category = sensorCategory(sn.Model, sn.Info["type"], sn.Readings)
				}
				sn.Key = keySafe.Replace(sn.Model + "-" + sn.ID + "-" + sn.Channel)
				st.byID[sn.Key] = sn
				if h, ok := saved.History[old]; ok {
					st.hist[sn.Key] = h
				}
			}
		}
	}
	return st
}

func (st *sensorStore) save() {
	st.mu.Lock()
	b, err := json.Marshal(map[string]any{"sensors": st.byID, "history": st.hist, "rounds": st.rounds})
	st.mu.Unlock()
	if err == nil {
		p := filepath.Join(st.dir, "sensors.json")
		if os.WriteFile(p+".tmp", b, 0o644) == nil {
			os.Rename(p+".tmp", p)
		}
	}
}

// ingest takes one rtl_433 JSON line heard by dongle dev at lat, lon.
func (st *sensorStore) ingest(line []byte, dev string, lat, lon float64) (*Sensor, bool) {
	var m map[string]any
	if json.Unmarshal(line, &m) != nil {
		return nil, false
	}
	model, _ := m["model"].(string)
	if model == "" {
		return nil, false
	}
	typ, _ := m["type"].(string)
	vals := map[string]float64{}
	info := map[string]string{}
	series := map[string][]float64{}
	for k, v := range m {
		if metaFields[k] {
			continue
		}
		switch x := v.(type) {
		case float64:
			vals[k] = x
		case string:
			info[k] = x
		case bool:
			info[k] = strconv.FormatBool(x)
		case []any:
			if a, ok := numArray(x); ok {
				series[k] = a
			}
		}
	}
	id := idString(m["id"])
	ch := ""
	if c, ok := m["channel"]; ok {
		ch = idString(c)
	}
	var rssi, snr, freq float64
	if f, ok := m["rssi"].(float64); ok {
		rssi = math.Round(f*10) / 10
	}
	if f, ok := m["snr"].(float64); ok {
		snr = math.Round(f*10) / 10
	}
	if f, ok := m["freq"].(float64); ok {
		freq = math.Round(f*1000) / 1000
	}
	return st.record(model, id, ch, sensorCategory(model, typ, vals), vals, info, series, rssi, snr, freq, dev, lat, lon)
}

// numArray keeps a JSON array if every element is a number.
func numArray(x []any) ([]float64, bool) {
	out := make([]float64, len(x))
	for i, e := range x {
		f, ok := e.(float64)
		if !ok {
			return nil, false
		}
		out[i] = f
	}
	return out, len(out) > 0
}

// ingestAMR takes one rtlamr JSON line (ERT utility meters).
func (st *sensorStore) ingestAMR(line []byte, dev string, lat, lon float64) (*Sensor, bool) {
	var m struct {
		Type    string         `json:"Type"`
		Message map[string]any `json:"Message"`
	}
	if json.Unmarshal(line, &m) != nil || m.Message == nil {
		return nil, false
	}
	id := ""
	for _, k := range []string{"ID", "ERTSerialNumber", "EndpointID", "Serial"} {
		if v, ok := m.Message[k]; ok {
			id = idString(v)
			break
		}
	}
	if id == "" {
		return nil, false
	}
	vals := map[string]float64{}
	info := map[string]string{}
	series := map[string][]float64{}
	for k, v := range m.Message {
		switch x := v.(type) {
		case float64:
			if k != "ID" && k != "ERTSerialNumber" && k != "EndpointID" && !strings.HasPrefix(k, "Checksum") && k != "PacketCRC" {
				vals[k] = x
			}
		case string:
			info[k] = x
		case []any:
			if a, ok := numArray(x); ok {
				series[k] = a
			}
		}
	}
	// ERT type (low nibble) tells the utility; see ertCommodity.
	for _, k := range []string{"Type", "ERTType", "EndpointType"} {
		if t, ok := m.Message[k].(float64); ok {
			if c := ertCommodity(int(t)); c != "" {
				info["utility"] = c
			}
			break
		}
	}
	if m.Type == "R900" || m.Type == "R900BCD" {
		info["utility"] = "water"
	}
	return st.record("ERT-"+m.Type, id, "", "meter", vals, info, series, 0, 0, 912.6, dev, lat, lon)
}

// keySafe makes a sensor key usable in URLs and as an MQTT topic level
// ("ERT-SCM+" would otherwise publish to a wildcard topic, which brokers
// reject as malformed).
var keySafe = strings.NewReplacer(" ", "_", "+", "plus", "#", "_", "/", "_")

// idString prints a numeric id without float notation (rtlamr and rtl_433
// ids arrive as JSON numbers).
func idString(v any) string {
	if f, ok := v.(float64); ok && f == math.Trunc(f) && math.Abs(f) < 1e15 {
		return strconv.FormatInt(int64(f), 10)
	}
	return fmt.Sprint(v)
}

func (st *sensorStore) record(model, id, ch, cat string, vals map[string]float64, info map[string]string, series map[string][]float64, rssi, snr, freq float64, dev string, lat, lon float64) (*Sensor, bool) {
	key := keySafe.Replace(model + "-" + id + "-" + ch)
	now := time.Now().UTC()
	st.mu.Lock()
	defer st.mu.Unlock()
	s := st.byID[key]
	if s == nil {
		s = &Sensor{Key: key, Model: model, ID: id, Channel: ch, FirstSeen: now}
		st.byID[key] = s
	}
	s.Category, s.Readings, s.LastSeen = cat, vals, now
	if len(info) > 0 {
		s.Info = info
	}
	if len(series) > 0 {
		s.Series = series
	} else {
		s.Series = nil
	}
	s.Count++
	if rssi != 0 {
		s.RSSI = rssi
	}
	if snr != 0 {
		s.SNR = snr
	}
	if freq != 0 {
		s.FreqMHz = freq
	}
	s.Lat, s.Lon = lat, lon
	if dev != "" {
		if s.HeardBy == nil {
			s.HeardBy = map[string]*DevHeard{}
		}
		dh := s.HeardBy[dev]
		if dh == nil {
			dh = &DevHeard{}
			s.HeardBy[dev] = dh
		}
		dh.Count++
		dh.Last = now
		dh.RSSI, dh.SNR = rssi, snr
		if rssi != 0 && (dh.BestRSSI == 0 || rssi > dh.BestRSSI) {
			dh.BestRSSI = rssi
		}
	}
	h := st.hist[key]
	// Weather keeps a point per 5 min; everything else every sighting (they
	// are sparse) so position/strength samples accumulate for placing it.
	if n := len(h); n == 0 || cat != "weather" || now.Sub(h[n-1].T) >= 5*time.Minute {
		pt := SensorPoint{T: now, V: vals, Lat: lat, Lon: lon, RSSI: rssi, Dev: dev}
		if len(series) > 0 {
			keep := true
			for i := len(h) - 1; i >= 0 && now.Sub(h[i].T) < 55*time.Minute; i-- {
				if h[i].A != nil {
					keep = false
					break
				}
			}
			if keep {
				pt.A = series
			}
		}
		h = append(h, pt)
		cut := now.Add(-30 * 24 * time.Hour)
		for len(h) > 0 && h[0].T.Before(cut) {
			h = h[1:]
		}
		if len(h) > 5000 {
			h = h[len(h)-5000:]
		}
		st.hist[key] = h
	}
	cp := *s
	cp.HeardBy = nil
	cp.Decoded, cp.Summary = decodeSensor(&cp, h)
	return &cp, true
}

func (st *sensorStore) addRound(r SensorRound) {
	st.mu.Lock()
	st.rounds = append(st.rounds, r)
	if len(st.rounds) > 500 {
		st.rounds = st.rounds[len(st.rounds)-500:]
	}
	st.mu.Unlock()
}

func (st *sensorStore) list() []Sensor {
	st.mu.Lock()
	defer st.mu.Unlock()
	out := make([]Sensor, 0, len(st.byID))
	for _, s := range st.byID {
		cp := *s
		cp.HeardBy = map[string]*DevHeard{}
		for k, v := range s.HeardBy {
			d := *v
			cp.HeardBy[k] = &d
		}
		if s.User != nil {
			u := *s.User
			cp.User = &u
		}
		cp.Decoded, cp.Summary = decodeSensor(&cp, st.hist[s.Key])
		out = append(out, cp)
	}
	// the same meter heard as several message types (SCM+ and IDM, rtlamr
	// and rtl_433): point at the others
	byID := map[string][]int{}
	for i, s := range out {
		if s.Category == "meter" || meterProto(s.Model) != "" {
			byID[s.ID] = append(byID[s.ID], i)
		}
	}
	for _, ix := range byID {
		if len(ix) < 2 {
			continue
		}
		for _, i := range ix {
			var also []string
			for _, j := range ix {
				if j != i {
					also = append(also, sensorSource(out[j].Model))
				}
			}
			sort.Strings(also)
			out[i].Decoded = append(out[i].Decoded, DecodedField{Key: "_also", Label: "Also heard as", Value: strings.Join(also, ", "), Group: "device",
				Note: "Same meter ID in another message type. One meter often sends SCM+ and IDM."})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].LastSeen.After(out[j].LastSeen) })
	return out
}

// sensorSource: "ERT-SCM+" -> "SCM+ (rtlamr)", "IDM" -> "IDM (rtl_433)".
func sensorSource(model string) string {
	if strings.HasPrefix(model, "ERT-") && meterProto(model) != "" && model != "ERT-SCM" {
		return strings.TrimPrefix(model, "ERT-") + " (rtlamr)"
	}
	if model == "ERT-SCM" {
		return "SCM"
	}
	return model + " (rtl_433)"
}

// withLatest adds the newest intervals when the history point for them
// kept none (A is kept about once an hour).
func withLatest(h []SensorPoint, s *Sensor) []SensorPoint {
	if len(s.Series) > 0 && (len(h) == 0 || h[len(h)-1].A == nil) {
		h = append(h, SensorPoint{T: s.LastSeen, V: s.Readings, A: s.Series})
	}
	return h
}

// charts: the detail panel's charts for one sensor, in display units.
func (st *sensorStore) charts(key string) ([]SensorChart, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	s := st.byID[key]
	if s == nil {
		return nil, false
	}
	hist := append([]SensorPoint(nil), st.hist[key]...)
	hist = withLatest(hist, s)
	sib, models := map[string][]SensorPoint{}, map[string]string{}
	if s.Category == "meter" || meterProto(s.Model) != "" {
		for k, o := range st.byID {
			if k != key && o.ID == s.ID && (o.Category == "meter" || meterProto(o.Model) != "") {
				sib[k], models[k] = withLatest(append([]SensorPoint(nil), st.hist[k]...), o), o.Model
			}
		}
	}
	return sensorCharts(*s, hist, sib, models), true
}

// setUser stores the user's note on a sensor.
func (st *sensorStore) setUser(key string, u SensorUser) (*SensorUser, error) {
	if !sensorOwners[u.Owner] {
		return nil, fmt.Errorf("owner must be mine, mine?, neighbor, neighbor?, passing, ignore or empty")
	}
	if (u.Lat == nil) != (u.Lon == nil) || (u.Lat != nil && (math.Abs(*u.Lat) > 90 || math.Abs(*u.Lon) > 180)) {
		return nil, fmt.Errorf("lat and lon go together and must be valid")
	}
	if len(u.Name) > 80 || len(u.Where) > 160 || len(u.Notes) > 2000 {
		return nil, fmt.Errorf("name, where or notes too long")
	}
	st.mu.Lock()
	s := st.byID[key]
	if s == nil {
		st.mu.Unlock()
		return nil, fmt.Errorf("no sensor %q", key)
	}
	u.Updated = time.Now().UTC()
	s.User = &u
	st.mu.Unlock()
	st.save()
	return &u, nil
}

// priorityBands are extra rtl_433 hop slots for the bands the user's own
// sensors were heard on, so they're caught more often.
func (st *sensorStore) priorityBands() []string {
	st.mu.Lock()
	defer st.mu.Unlock()
	seen := map[string]bool{}
	var out []string
	for _, s := range st.byID {
		if !s.User.mine() || s.Category == "meter" && s.Model != "SCMplus" && strings.HasPrefix(s.Model, "ERT") {
			continue // rtlamr meters have their own round
		}
		b := sensorBand(s.FreqMHz)
		if s.FreqMHz == 0 && s.Category == "tpms" {
			b = "315"
		}
		if b == "?" || b == "912.6" || seen[b] {
			continue
		}
		seen[b] = true
		out = append(out, b+"M")
	}
	sort.Strings(out)
	if len(out) > 3 {
		out = out[:3]
	}
	return out
}

func (st *sensorStore) history(key string) []SensorPoint {
	st.mu.Lock()
	defer st.mu.Unlock()
	return append([]SensorPoint(nil), st.hist[key]...)
}

func (st *sensorStore) routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/sensors", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, st.list()) })
	mux.HandleFunc("GET /api/sensors/{key}/history", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, st.history(r.PathValue("key")))
	})
	mux.HandleFunc("GET /api/sensors/{key}/charts", func(w http.ResponseWriter, r *http.Request) {
		c, ok := st.charts(r.PathValue("key"))
		if !ok {
			httpErr(w, http.StatusNotFound, fmt.Errorf("no sensor %q", r.PathValue("key")))
			return
		}
		writeJSON(w, c)
	})
	mux.HandleFunc("PUT /api/sensors/{key}/user", func(w http.ResponseWriter, r *http.Request) {
		var u SensorUser
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<13)).Decode(&u); err != nil {
			httpErr(w, http.StatusBadRequest, err)
			return
		}
		out, err := st.setUser(r.PathValue("key"), u)
		if err != nil {
			httpErr(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, out)
	})
	mux.HandleFunc("GET /api/sensors/rounds", func(w http.ResponseWriter, _ *http.Request) {
		st.mu.Lock()
		out := append([]SensorRound(nil), st.rounds...)
		st.mu.Unlock()
		writeJSON(w, out)
	})
}

// sensors runs one listen on the leased dongle: rtl_433 for two thirds of
// it, rtlamr (through rtl_tcp) for the rest.
// sensorBands are the US bands rtl_433 hops: 315 MHz (most TPMS, car
// remotes), 345 MHz (Honeywell / 2GIG alarm sensors), 433.92 MHz (weather
// stations, thermometers, more TPMS) and 915 MHz (Fine Offset / Ambient
// weather stations, LaCrosse).
var sensorBands = []string{"315M", "345M", "433.92M", "915M"}

// tireBands: once the user has claimed tire sensors (vehicles.go), 315 MHz
// (US TPMS: Ford, Chrysler/Jeep, GM, Toyota, Schrader) gets three slots
// of six, so parked sensors that only check in now and then are caught.
var tireBands = []string{"315M", "345M", "315M", "433.92M", "315M", "915M"}

const sensorsReason = "rtl_433 (315 / 345 / 433.92 / 915 MHz) + rtlamr (utility meters)"

func (e *engine) sensors(ctx context.Context, lease *sdrpool.Lease) error {
	dev := lease.Dev.ID
	total := e.s.cfg.SensorsListen
	ism := total * 2 / 3
	port := e.s.cfg.PortBase + lease.Dev.Index
	e.setWorker(dev, func(w *workerState) { w.State = "decoding"; w.Error = "" })

	// Reuse the persistent rtl_tcp server for both rtl_433 and rtlamr so
	// switching between sensors, weather, and alert_watch does zero USB
	// open/close cycles.
	srv, err := e.tcp.Ensure(ctx, lease, port, e.s.cfg.Rate)
	if err != nil {
		return err
	}
	args := []string{"-d", "rtl_tcp:" + srv.Addr}
	bands := sensorBands
	if e.s.vehicles.claimed() {
		bands = tireBands
	}
	// one extra slot per band a sensor marked as yours lives on
	bands = append(append([]string(nil), bands...), e.s.sensors.priorityBands()...)
	for _, f := range bands {
		args = append(args, "-f", f)
	}
	args = append(args, "-H", strconv.Itoa(max(10, int(ism.Seconds())/len(bands))),
		"-T", strconv.Itoa(int(ism.Seconds())), "-F", "json", "-F", "log", "-M", "level",
		"-p", strconv.Itoa(e.s.tasks.ppm(e.s.tasks.get(lease.Dev))))
	n1, err := e.runDecoder(ctx, ism, "rtl_433", e.s.sensors.ingest, dev, args...)
	if err != nil {
		if ctx.Err() == nil {
			e.tcp.Invalidate(dev)
		} else {
			e.tcp.MarkIdle(dev)
		}
		return err
	}
	e.tcp.MarkIdle(dev)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	n2 := 0
	if amr := total - ism; amr > 20*time.Second {
		srv, err = e.tcp.Ensure(ctx, lease, port, 2_359_296)
		if err == nil {
			n2, err = e.runDecoder(ctx, amr, "rtlamr", e.s.sensors.ingestAMR, dev, "-server="+srv.Addr, "-msgtype=all",
				"-format=json", "-unique=false", "-duration="+amr.String(), "-centerfreq=912600155")
			if err != nil && ctx.Err() == nil {
				e.tcp.Invalidate(dev)
			} else {
				e.tcp.MarkIdle(dev)
			}
		}
		if err != nil && ctx.Err() == nil {
			e.s.log.Warn("rtlamr", "err", err)
			if stallErr(err.Error()) {
				e.s.sensors.save()
				return err
			}
		}
	}
	e.s.sensors.save()
	e.s.log.Info("sensor listen done", "device", dev, "ism", n1, "meters", n2)
	return ctx.Err()
}

// runDecoder runs a JSON-lines decoder for d, feeding each line to ingest.
func (e *engine) runDecoder(ctx context.Context, d time.Duration, name string,
	ingest func([]byte, string, float64, float64) (*Sensor, bool), dev string, args ...string) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, d+10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	var stderr tailBuffer
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return 0, err
	}
	t0 := time.Now()
	round := SensorRound{Device: dev, Decoder: name, Start: t0.UTC(), Bands: map[string]int{}}
	defer func() {
		round.End = time.Now().UTC()
		e.s.sensors.addRound(round)
	}()
	if err := cmd.Start(); err != nil {
		round.Error = err.Error()
		return 0, err
	}
	sc := bufio.NewScanner(out)
	sc.Buffer(make([]byte, 1<<16), 1<<20)
	kept := 0
	for sc.Scan() {
		lat, lon := e.s.position()
		if s, ok := ingest(sc.Bytes(), dev, lat, lon); ok {
			kept++
			round.Kept++
			round.Bands[sensorBand(s.FreqMHz)]++
			e.s.publish("sensors/"+s.Category+"/"+s.Key, true, s)
			e.s.vehicles.check(s)
		}
	}
	werr := cmd.Wait()
	if ctx.Err() == nil && time.Since(t0) < d/2 {
		// Quit long before its time: a bad device or option, not a quiet band.
		err := fmt.Errorf("%s exited after %s (%v): %s", name, time.Since(t0).Round(time.Second), werr, stderr.String())
		round.Error = err.Error()
		return kept, err
	}
	return kept, nil
}

// sensorBand names the hop band a decode came from.
func sensorBand(mhz float64) string {
	for _, b := range []float64{315, 345, 433.92, 912.6, 915} {
		if math.Abs(mhz-b) < 3 {
			return strconv.FormatFloat(b, 'f', -1, 64)
		}
	}
	if mhz == 0 {
		return "?"
	}
	return strconv.FormatFloat(math.Round(mhz), 'f', 0, 64)
}

// tailBuffer keeps the last 512 bytes written to it.
type tailBuffer struct{ b []byte }

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	if len(t.b) > 512 {
		t.b = t.b[len(t.b)-512:]
	}
	return len(p), nil
}

func (t *tailBuffer) String() string { return strings.TrimSpace(string(t.b)) }
