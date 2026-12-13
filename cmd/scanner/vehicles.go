package main

// My vehicles: TPMS sensors claimed as the wheels of the user's own rigs,
// so the station can watch their pressure and temperature (the RV's dash
// doesn't show them). Each wheel is a position on a layout and the key of a
// sensor in the sensor store; readings come straight from rtl_433's TPMS
// decodes. Thresholds raise alerts (low, high, hot, a fast pressure drop)
// on MQTT and in the console.
//
// Most TPMS sensors only transmit while the wheels turn, and parked they
// go quiet for minutes to hours (it varies by make and generation), so a
// parked rig shows how long ago each wheel was last heard rather than
// pretending to be live.

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// Wheel positions per layout, in drawing order.
var vehicleLayouts = map[string][]string{
	"car":       {"LF", "RF", "LR", "RR"},
	"car-spare": {"LF", "RF", "LR", "RR", "SPARE"},
	"dually":    {"LF", "RF", "LRO", "LRI", "RRI", "RRO"},
	"trailer-1": {"L", "R"},
	"trailer-2": {"LF", "RF", "LR", "RR"},
}

type Wheel struct {
	Pos    string `json:"pos"`
	Sensor string `json:"sensor,omitempty"` // sensor store key
	Dead   bool   `json:"dead,omitempty"`   // known dead sensor: don't alert on silence
}

type Vehicle struct {
	ID      string  `json:"id"`
	Name    string  `json:"name"`
	Layout  string  `json:"layout"`
	Wheels  []Wheel `json:"wheels"`
	LowPSI  float64 `json:"low_psi"`
	HighPSI float64 `json:"high_psi"`
	HotC    float64 `json:"hot_c"`
	DropPSI float64 `json:"drop_psi_h"` // alert on a pressure drop faster than this per hour
	Notes   string  `json:"notes,omitempty"`
}

// WheelNow is a wheel with its latest reading, for the console.
type WheelNow struct {
	Wheel
	PSI      *float64  `json:"psi,omitempty"`
	TempC    *float64  `json:"temp_c,omitempty"`
	Battery  string    `json:"battery,omitempty"`
	Moving   *bool     `json:"moving,omitempty"`
	RSSI     float64   `json:"rssi,omitempty"`
	LastSeen time.Time `json:"last_seen,omitempty"`
	Status   string    `json:"status"` // ok low high hot dropping stale unassigned dead never
}

type VehicleNow struct {
	Vehicle
	Wheels []WheelNow `json:"wheels"`
}

type VehicleAlert struct {
	Vehicle string    `json:"vehicle"`
	Name    string    `json:"name"`
	Pos     string    `json:"pos"`
	Kind    string    `json:"kind"`
	Text    string    `json:"text"`
	T       time.Time `json:"t"`
}

type vehicleStore struct {
	s      *service
	path   string
	mu     sync.Mutex
	list   []*Vehicle
	alerts []VehicleAlert
	last   map[string]time.Time // vehicle/pos/kind → last alert, to not repeat every decode
}

func newVehicleStore(s *service) *vehicleStore {
	v := &vehicleStore{s: s, path: filepath.Join(s.cfg.DataDir, "scanner", "vehicles.json"), last: map[string]time.Time{}}
	if b, err := os.ReadFile(v.path); err == nil {
		var saved struct {
			Vehicles []*Vehicle     `json:"vehicles"`
			Alerts   []VehicleAlert `json:"alerts"`
		}
		if json.Unmarshal(b, &saved) == nil {
			v.list, v.alerts = saved.Vehicles, saved.Alerts
		}
	}
	return v
}

func (v *vehicleStore) saveLocked() {
	b, _ := json.MarshalIndent(map[string]any{"vehicles": v.list, "alerts": v.alerts}, "", " ")
	os.MkdirAll(filepath.Dir(v.path), 0o755)
	if os.WriteFile(v.path+".tmp", b, 0o644) == nil {
		os.Rename(v.path+".tmp", v.path)
	}
}

// claimed reports whether any vehicle uses a sensor (the sensor rounds
// then give 315 MHz, the US TPMS band, more time).
func (v *vehicleStore) claimed() bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, vh := range v.list {
		for _, w := range vh.Wheels {
			if w.Sensor != "" {
				return true
			}
		}
	}
	return false
}

// tpmsPSI pulls pressure in psi from whichever unit rtl_433 used.
func tpmsPSI(r map[string]float64) (float64, bool) {
	if p, ok := r["pressure_PSI"]; ok {
		return p, true
	}
	if p, ok := r["pressure_kPa"]; ok {
		return p * 0.1450377, true
	}
	if p, ok := r["pressure_bar"]; ok {
		return p * 14.50377, true
	}
	return 0, false
}

func tpmsTempC(r map[string]float64) (float64, bool) {
	if t, ok := r["temperature_C"]; ok {
		return t, true
	}
	if t, ok := r["temperature_F"]; ok {
		return (t - 32) * 5 / 9, true
	}
	return 0, false
}

// staleAfter: a wheel not heard for this long shows as stale.
const staleAfter = 3 * time.Hour

func (v *vehicleStore) now() []VehicleNow {
	byKey := map[string]Sensor{}
	for _, s := range v.s.sensors.list() {
		byKey[s.Key] = s
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	out := []VehicleNow{}
	for _, vh := range v.list {
		vn := VehicleNow{Vehicle: *vh}
		for _, w := range vh.Wheels {
			wn := WheelNow{Wheel: w, Status: "unassigned"}
			if w.Sensor != "" {
				wn.Status = "never"
				if s, ok := byKey[w.Sensor]; ok {
					wn.LastSeen, wn.RSSI = s.LastSeen, s.RSSI
					if p, ok := tpmsPSI(s.Readings); ok {
						p = math.Round(p*10) / 10
						wn.PSI = &p
					}
					if t, ok := tpmsTempC(s.Readings); ok {
						wn.TempC = &t
					}
					if m, ok := s.Readings["moving"]; ok {
						b := m != 0
						wn.Moving = &b
					}
					if b, ok := s.Readings["battery_ok"]; ok {
						wn.Battery = map[bool]string{true: "ok", false: "low"}[b != 0]
					}
					wn.Status = wheelStatus(vh, wn, v.s.sensors.history(w.Sensor))
				}
			}
			if w.Dead && wn.Status != "ok" {
				wn.Status = "dead"
			}
			vn.Wheels = append(vn.Wheels, wn)
		}
		out = append(out, vn)
	}
	return out
}

func wheelStatus(vh *Vehicle, wn WheelNow, hist []SensorPoint) string {
	switch {
	case time.Since(wn.LastSeen) > staleAfter:
		return "stale"
	case wn.PSI != nil && vh.LowPSI > 0 && *wn.PSI < vh.LowPSI:
		return "low"
	case wn.PSI != nil && vh.HighPSI > 0 && *wn.PSI > vh.HighPSI:
		return "high"
	case wn.TempC != nil && vh.HotC > 0 && *wn.TempC > vh.HotC:
		return "hot"
	case vh.DropPSI > 0 && dropRate(hist) > vh.DropPSI:
		return "dropping"
	}
	return "ok"
}

// dropRate is the pressure loss in psi per hour over the last hour of
// readings (0 when it isn't falling or there's too little to tell).
func dropRate(hist []SensorPoint) float64 {
	cut := time.Now().Add(-time.Hour)
	var first, last *SensorPoint
	for i := range hist {
		if hist[i].T.Before(cut) {
			continue
		}
		if _, ok := tpmsPSI(hist[i].V); !ok {
			continue
		}
		if first == nil {
			first = &hist[i]
		}
		last = &hist[i]
	}
	if first == nil || last == first {
		return 0
	}
	h := last.T.Sub(first.T).Hours()
	if h < 0.1 {
		return 0
	}
	p0, _ := tpmsPSI(first.V)
	p1, _ := tpmsPSI(last.V)
	if p1 >= p0 {
		return 0
	}
	return (p0 - p1) / h
}

// check runs on every TPMS decode and raises an alert when a claimed wheel
// crosses a threshold (at most once an hour per wheel and kind).
func (v *vehicleStore) check(s *Sensor) {
	if s == nil || s.Category != "tpms" {
		return
	}
	for _, vn := range v.now() {
		for _, w := range vn.Wheels {
			if w.Sensor != s.Key {
				continue
			}
			var text string
			switch w.Status {
			case "low":
				text = fmt.Sprintf("%s %s is low: %.1f psi (alert below %.0f)", vn.Name, w.Pos, *w.PSI, vn.LowPSI)
			case "high":
				text = fmt.Sprintf("%s %s is high: %.1f psi (alert above %.0f)", vn.Name, w.Pos, *w.PSI, vn.HighPSI)
			case "hot":
				text = fmt.Sprintf("%s %s is hot: %.0f °F (alert above %.0f °F)", vn.Name, w.Pos, *w.TempC*9/5+32, vn.HotC*9/5+32)
			case "dropping":
				text = fmt.Sprintf("%s %s is losing pressure: now %.1f psi", vn.Name, w.Pos, *w.PSI)
			default:
				continue
			}
			k := vn.ID + "/" + w.Pos + "/" + w.Status
			v.mu.Lock()
			if time.Since(v.last[k]) < time.Hour {
				v.mu.Unlock()
				continue
			}
			v.last[k] = time.Now()
			a := VehicleAlert{Vehicle: vn.ID, Name: vn.Name, Pos: w.Pos, Kind: w.Status, Text: text, T: time.Now().UTC()}
			v.alerts = append(v.alerts, a)
			if len(v.alerts) > 200 {
				v.alerts = v.alerts[len(v.alerts)-200:]
			}
			v.saveLocked()
			v.mu.Unlock()
			v.s.log.Warn("tire alert", "text", text)
			v.s.publish("vehicles/"+vn.ID+"/alert", false, a)
		}
	}
}

// Candidate is an unclaimed TPMS sensor, ranked by how likely it is to be
// on one of the user's own rigs: heard on several different days from the
// station (it parks here), or heard while the station was moving.
type Candidate struct {
	Sensor
	Days  int     `json:"days"`
	PSI   float64 `json:"psi,omitempty"`
	TempC float64 `json:"temp_c,omitempty"`
	Score float64 `json:"score"`
}

func (v *vehicleStore) candidates() []Candidate {
	v.mu.Lock()
	used := map[string]bool{}
	for _, vh := range v.list {
		for _, w := range vh.Wheels {
			used[w.Sensor] = true
		}
	}
	v.mu.Unlock()
	out := []Candidate{}
	for _, s := range v.s.sensors.list() {
		if s.Category != "tpms" || used[s.Key] {
			continue
		}
		if s.User != nil && (strings.HasPrefix(s.User.Owner, "neighbor") || s.User.Owner == "passing" || s.User.Owner == "ignore") {
			continue
		}
		days := map[string]bool{}
		for _, p := range v.s.sensors.history(s.Key) {
			days[p.T.Local().Format("2006-01-02")] = true
		}
		c := Candidate{Sensor: s, Days: len(days)}
		c.PSI, _ = tpmsPSI(s.Readings)
		c.TempC, _ = tpmsTempC(s.Readings)
		c.Score = float64(c.Days)*10 + math.Min(float64(s.Count), 50)
		if s.User.mine() {
			c.Score += 1000 // marked as yours: top of the list
		}
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Score > out[j].Score })
	return out
}

var vehicleIDRe = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)

func (v *vehicleStore) put(in Vehicle) (Vehicle, error) {
	in.ID = strings.ToLower(strings.TrimSpace(in.ID))
	if !vehicleIDRe.MatchString(in.ID) {
		return in, errors.New("id must be 1–32 of a-z, 0-9 and -")
	}
	if strings.TrimSpace(in.Name) == "" {
		return in, errors.New("name it")
	}
	pos, ok := vehicleLayouts[in.Layout]
	if !ok {
		return in, fmt.Errorf("layout must be one of car, car-spare, dually, trailer-1, trailer-2")
	}
	// keep wheel assignments by position, in the layout's order
	have := map[string]Wheel{}
	for _, w := range in.Wheels {
		have[w.Pos] = w
	}
	in.Wheels = nil
	for _, p := range pos {
		w := have[p]
		w.Pos = p
		in.Wheels = append(in.Wheels, w)
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	for i, x := range v.list {
		if x.ID == in.ID {
			v.list[i] = &in
			v.saveLocked()
			return in, nil
		}
	}
	v.list = append(v.list, &in)
	v.saveLocked()
	return in, nil
}

func (v *vehicleStore) del(id string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	for i, x := range v.list {
		if x.ID == id {
			v.list = append(v.list[:i], v.list[i+1:]...)
			v.saveLocked()
			return
		}
	}
}

func (v *vehicleStore) routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/vehicles", func(w http.ResponseWriter, _ *http.Request) {
		v.mu.Lock()
		al := append([]VehicleAlert(nil), v.alerts...)
		v.mu.Unlock()
		writeJSON(w, map[string]any{"vehicles": v.now(), "alerts": al, "layouts": vehicleLayouts})
	})
	mux.HandleFunc("GET /api/vehicles/candidates", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, v.candidates()) })
	mux.HandleFunc("PUT /api/vehicles/{id}", func(w http.ResponseWriter, r *http.Request) {
		var in Vehicle
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<14)).Decode(&in); err != nil {
			httpErr(w, http.StatusBadRequest, err)
			return
		}
		in.ID = r.PathValue("id")
		out, err := v.put(in)
		if err != nil {
			httpErr(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, out)
	})
	mux.HandleFunc("DELETE /api/vehicles/{id}", func(w http.ResponseWriter, r *http.Request) {
		v.del(r.PathValue("id"))
		writeJSON(w, map[string]bool{"ok": true})
	})
}
