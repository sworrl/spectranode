package main

// The antenna pointer: a Pi Zero W with a small OLED (and optionally an
// orientation sensor and buttons) that helps aim a handheld directional
// antenna (pointer/ in the repo). It is a thin client; the station works
// out where to point:
//
//	GET  /api/pointer/aim      what to point at now, by mode:
//	                             sat  look angles + rates + Doppler (sat-tracker)
//	                             air  look angles to an aircraft we receive
//	                             df   live signal level on a held frequency
//	GET  /api/pointer/config   mode and target (set from the console)
//	PUT  /api/pointer/config
//	POST /api/pointer/status   the device reports heading/tilt/buttons
//	GET  /api/pointer/status
//	POST /api/df/sweeps        a finished direction-finding sweep
//	GET  /api/df/sweeps        recent sweeps (bearing lines for the map)

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sworrl/spectranode/internal/env"
)

var pointerVer = regexp.MustCompile(`(?m)^VERSION = "([^"]+)"`)

type pointerConfig struct {
	Mode        string  `json:"mode"`        // sat | air | df
	NORAD       int     `json:"norad"`       // sat: 0 = whatever is up or next
	Hex         string  `json:"hex"`         // air: "" = nearest
	FreqHz      int64   `json:"freq_hz"`     // df
	Demod       string  `json:"demod"`       // df: WFM NFM AM USB LSB ("" = from the database)
	Declination float64 `json:"declination"` // degrees east; magnetic → true heading
	HeadingOff  float64 `json:"heading_off"` // sensor mounting/calibration offset
	MinEl       float64 `json:"min_el"`      // sat auto-pick: lowest elevation worth aiming at
}

type pointerStatus struct {
	Heading float64   `json:"heading"` // true heading the antenna points, degrees
	Pitch   float64   `json:"pitch"`   // elevation the antenna points, degrees
	Roll    float64   `json:"roll"`
	Calib   string    `json:"calib,omitempty"` // sensor calibration state
	Sensor  string    `json:"sensor,omitempty"`
	Mode    string    `json:"mode,omitempty"`
	Host    string    `json:"host,omitempty"`
	Version string    `json:"version,omitempty"`
	Updated time.Time `json:"updated"`
}

// DFSample is one reading during a sweep.
type DFSample struct {
	Bearing float64 `json:"bearing"`
	Pitch   float64 `json:"pitch"`
	SNR     float64 `json:"snr"`
}

// DFSweep is a finished direction-finding sweep.
type DFSweep struct {
	ID      string     `json:"id"`
	Time    time.Time  `json:"time"`
	FreqHz  int64      `json:"freq_hz"`
	Name    string     `json:"name,omitempty"`
	Lat     float64    `json:"lat"`
	Lon     float64    `json:"lon"`
	Best    float64    `json:"best_bearing"` // weighted peak bearing
	Spread  float64    `json:"spread_deg"`   // width of the peak (half power)
	PeakSNR float64    `json:"peak_snr"`
	Samples []DFSample `json:"samples"`
}

type pointerSvc struct {
	cfg  config
	trk  *tracker
	dir  string
	log  *slog.Logger
	alt  float64
	http http.Client

	mu     sync.Mutex
	pc     pointerConfig
	status pointerStatus
	held   int64 // frequency we asked the scanner to hold
}

func newPointerSvc(cfg config, trk *tracker, log *slog.Logger) *pointerSvc {
	alt, _ := env.Float("STATION_ALT_M", 0)
	p := &pointerSvc{cfg: cfg, trk: trk, dir: filepath.Join(cfg.DataDir, "pointer"), log: log, alt: alt,
		http: http.Client{Timeout: 4 * time.Second}, pc: pointerConfig{Mode: "sat", MinEl: 0}}
	os.MkdirAll(p.dir, 0o755)
	if b, err := os.ReadFile(filepath.Join(p.dir, "config.json")); err == nil {
		json.Unmarshal(b, &p.pc)
	}
	return p
}

func (p *pointerSvc) getJSON(url string, v any) error {
	resp, err := p.http.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", url, resp.Status)
	}
	return json.NewDecoder(resp.Body).Decode(v)
}

// hold parks a scanner dongle on the DF frequency (or releases it).
func (p *pointerSvc) hold(freq int64, demod string) error {
	p.mu.Lock()
	if p.held == freq {
		p.mu.Unlock()
		return nil
	}
	p.held = freq
	p.mu.Unlock()
	body := `{"action":"resume"}`
	if freq > 0 {
		b, _ := json.Marshal(map[string]any{"action": "hold", "freq_hz": freq, "mode": demod})
		body = string(b)
	}
	resp, err := p.http.Post(p.cfg.ScannerURL+"/api/scanner/control", "application/json", strings.NewReader(body))
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}

// aim answers "where do I point?" for the current mode.
func (p *pointerSvc) aim() (map[string]any, error) {
	p.mu.Lock()
	pc := p.pc
	p.mu.Unlock()
	switch pc.Mode {
	case "df":
		return p.aimDF(pc)
	case "air":
		return p.aimAir(pc)
	default:
		return p.aimSat(pc)
	}
}

func (p *pointerSvc) aimSat(pc pointerConfig) (map[string]any, error) {
	norad := pc.NORAD
	if norad == 0 {
		// Highest satellite above the mask now, else the next pass.
		var pos struct {
			Sats []struct {
				NORAD int     `json:"n"`
				El    float64 `json:"el"`
			} `json:"sats"`
		}
		if err := p.getJSON(p.cfg.SatsURL+"/api/sats/positions", &pos); err == nil {
			best := pc.MinEl
			for _, s := range pos.Sats {
				if s.El > best {
					best, norad = s.El, s.NORAD
				}
			}
		}
		if norad == 0 {
			var passes []struct {
				NORAD int       `json:"norad"`
				AOS   time.Time `json:"aos"`
			}
			if err := p.getJSON(p.cfg.SatsURL+"/api/passes?hours=24", &passes); err == nil {
				for _, ps := range passes {
					if ps.AOS.After(time.Now()) {
						norad = ps.NORAD
						break
					}
				}
			}
		}
	}
	if norad == 0 {
		return nil, fmt.Errorf("no satellite up or due")
	}
	var out map[string]any
	if err := p.getJSON(fmt.Sprintf("%s/api/sats/%d/aim", p.cfg.SatsURL, norad), &out); err != nil {
		return nil, err
	}
	out["auto"] = pc.NORAD == 0
	return out, nil
}

// aimAir points at an aircraft we are receiving.
func (p *pointerSvc) aimAir(pc pointerConfig) (map[string]any, error) {
	p.trk.mu.Lock()
	snap := p.trk.snap
	p.trk.mu.Unlock()
	var aj struct {
		Aircraft []map[string]any `json:"aircraft"`
	}
	if err := json.Unmarshal(snap, &aj); err != nil {
		return nil, fmt.Errorf("no aircraft data yet")
	}
	lat0, lon0 := p.cfg.StationLat, p.cfg.StationLon
	var best map[string]any
	bestD := math.Inf(1)
	for _, a := range aj.Aircraft {
		lat, ok1 := a["lat"].(float64)
		lon, ok2 := a["lon"].(float64)
		if !ok1 || !ok2 {
			continue
		}
		hex, _ := a["hex"].(string)
		d := haversineKm(lat0, lon0, lat, lon)
		if pc.Hex != "" {
			if strings.EqualFold(hex, pc.Hex) {
				best, bestD = a, d
				break
			}
			continue
		}
		if d < bestD {
			best, bestD = a, d
		}
	}
	if best == nil {
		return nil, fmt.Errorf("aircraft not being received")
	}
	lat, lon := best["lat"].(float64), best["lon"].(float64)
	altFt := 0.0
	if v, ok := best["alt_geom"].(float64); ok {
		altFt = v
	} else if v, ok := best["alt_baro"].(float64); ok {
		altFt = v
	}
	az := bearingDeg(lat0, lon0, lat, lon)
	el := elevationDeg(bestD*1000, altFt*0.3048-p.alt)
	out := map[string]any{"kind": "air", "hex": best["hex"], "flight": strings.TrimSpace(fmt.Sprint(best["flight"])),
		"r": best["r"], "t": best["t"], "az_deg": round2(az), "el_deg": round2(el), "range_km": math.Round(bestD*10) / 10,
		"alt_ft": altFt, "auto": pc.Hex == ""}
	// Rates from ground speed and track, for smooth display between polls.
	if gs, ok := best["gs"].(float64); ok {
		if trk, ok := best["track"].(float64); ok {
			v := gs * 0.514444 / 1000 // km/s
			la1 := lat + v*math.Cos(trk*math.Pi/180)/111.2
			lo1 := lon + v*math.Sin(trk*math.Pi/180)/(111.2*math.Cos(lat*math.Pi/180))
			daz := bearingDeg(lat0, lon0, la1, lo1) - az
			if daz > 180 {
				daz -= 360
			} else if daz < -180 {
				daz += 360
			}
			el1 := elevationDeg(haversineKm(lat0, lon0, la1, lo1)*1000, altFt*0.3048-p.alt)
			out["az_rate"], out["el_rate"] = round2(daz), round2(el1-el)
		}
	}
	return out, nil
}

// aimDF reports the live level of the held frequency.
func (p *pointerSvc) aimDF(pc pointerConfig) (map[string]any, error) {
	if pc.FreqHz <= 0 {
		return nil, fmt.Errorf("set a frequency to hunt")
	}
	if err := p.hold(pc.FreqHz, pc.Demod); err != nil {
		return nil, err
	}
	var now []struct {
		Device string  `json:"device"`
		FreqHz int64   `json:"freq_hz"`
		Mode   string  `json:"mode"`
		Name   string  `json:"name"`
		Open   bool    `json:"open"`
		SNR    float64 `json:"snr_db"`
		Peak   float64 `json:"peak_db"`
	}
	if err := p.getJSON(p.cfg.ScannerURL+"/api/audio/now", &now); err != nil {
		return nil, err
	}
	for _, n := range now {
		if n.FreqHz == pc.FreqHz {
			return map[string]any{"kind": "df", "freq_hz": n.FreqHz, "name": n.Name, "mode": n.Mode, "device": n.Device,
				"snr_db": n.SNR, "peak_db": n.Peak, "open": n.Open, "time": time.Now().UTC()}, nil
		}
	}
	return map[string]any{"kind": "df", "freq_hz": pc.FreqHz, "waiting": "scanner is tuning (a pass or the spectrum view may hold the dongle)"}, nil
}

func round2(v float64) float64 { return math.Round(v*100) / 100 }

func bearingDeg(lat1, lon1, lat2, lon2 float64) float64 {
	r := math.Pi / 180
	y := math.Sin((lon2-lon1)*r) * math.Cos(lat2*r)
	x := math.Cos(lat1*r)*math.Sin(lat2*r) - math.Sin(lat1*r)*math.Cos(lat2*r)*math.Cos((lon2-lon1)*r)
	return math.Mod(math.Atan2(y, x)/r+360, 360)
}

// elevationDeg is the angle up to a target dist metres away and h metres
// higher, allowing for earth curvature with standard refraction (k = 4/3).
func elevationDeg(dist, h float64) float64 {
	drop := dist * dist / (2 * 4.0 / 3 * 6371e3)
	return math.Atan2(h-drop, dist) * 180 / math.Pi
}

// summarize turns raw sweep samples into a best bearing: the SNR-weighted
// circular mean of the samples within 3 dB of the peak.
func summarizeSweep(sw *DFSweep) {
	if len(sw.Samples) == 0 {
		return
	}
	peak := math.Inf(-1)
	for _, s := range sw.Samples {
		peak = math.Max(peak, s.SNR)
	}
	var sx, sy, wsum float64
	var in []float64
	for _, s := range sw.Samples {
		if s.SNR < peak-3 {
			continue
		}
		w := math.Pow(10, (s.SNR-peak)/10)
		sx += w * math.Cos(s.Bearing*math.Pi/180)
		sy += w * math.Sin(s.Bearing*math.Pi/180)
		wsum += w
		in = append(in, s.Bearing)
	}
	best := math.Mod(math.Atan2(sy, sx)*180/math.Pi+360, 360)
	spread := 0.0
	for _, b := range in {
		d := math.Abs(math.Mod(b-best+540, 360) - 180)
		spread = math.Max(spread, 2*d)
	}
	sw.Best, sw.Spread, sw.PeakSNR = round2(best), round2(spread), peak
}

func (p *pointerSvc) sweepsPath() string { return filepath.Join(p.dir, "df-sweeps.jsonl") }

func (p *pointerSvc) routes(mux *http.ServeMux) {
	// Self-update for the pointer client: it compares the hash and
	// downloads the script when it changed (POINTER_DIR holds pointer/).
	mux.HandleFunc("GET /api/pointer/client", func(w http.ResponseWriter, _ *http.Request) {
		b, err := os.ReadFile(filepath.Join(env.String("POINTER_DIR", "/usr/share/spectranode/pointer"), "spectranode_pointer.py"))
		if err != nil {
			http.Error(w, "pointer client not bundled", http.StatusNotFound)
			return
		}
		sum := sha256.Sum256(b)
		ver := ""
		if m := pointerVer.FindSubmatch(b); m != nil {
			ver = string(m[1])
		}
		writeJSONResp(w, map[string]any{"version": ver, "sha256": hex.EncodeToString(sum[:]), "size": len(b), "url": "pointer/spectranode_pointer.py"})
	})
	mux.HandleFunc("GET /pointer/spectranode_pointer.py", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/x-python")
		http.ServeFile(w, r, filepath.Join(env.String("POINTER_DIR", "/usr/share/spectranode/pointer"), "spectranode_pointer.py"))
	})
	mux.HandleFunc("GET /api/pointer/aim", func(w http.ResponseWriter, _ *http.Request) {
		out, err := p.aim()
		if err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		p.mu.Lock()
		out["declination"], out["heading_off"] = p.pc.Declination, p.pc.HeadingOff
		p.mu.Unlock()
		writeJSONResp(w, out)
	})
	mux.HandleFunc("GET /api/pointer/config", func(w http.ResponseWriter, _ *http.Request) {
		p.mu.Lock()
		defer p.mu.Unlock()
		writeJSONResp(w, p.pc)
	})
	mux.HandleFunc("PUT /api/pointer/config", func(w http.ResponseWriter, r *http.Request) {
		var pc pointerConfig
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<14)).Decode(&pc); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		switch pc.Mode {
		case "sat", "air", "df":
		default:
			http.Error(w, "mode must be sat, air or df", http.StatusBadRequest)
			return
		}
		p.mu.Lock()
		p.pc = pc
		b, _ := json.MarshalIndent(pc, "", " ")
		p.mu.Unlock()
		os.WriteFile(filepath.Join(p.dir, "config.json"), b, 0o644)
		if pc.Mode != "df" {
			p.hold(0, "") // give the dongle back to the scanner
		}
		writeJSONResp(w, pc)
	})
	mux.HandleFunc("POST /api/pointer/status", func(w http.ResponseWriter, r *http.Request) {
		var st pointerStatus
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<14)).Decode(&st); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		st.Updated = time.Now()
		p.mu.Lock()
		p.status = st
		pc := p.pc
		p.mu.Unlock()
		writeJSONResp(w, pc) // the device learns config changes from the reply
	})
	mux.HandleFunc("GET /api/pointer/status", func(w http.ResponseWriter, _ *http.Request) {
		p.mu.Lock()
		st := p.status
		p.mu.Unlock()
		online := !st.Updated.IsZero() && time.Since(st.Updated) < 15*time.Second
		writeJSONResp(w, map[string]any{"online": online, "status": st})
	})
	mux.HandleFunc("POST /api/df/sweeps", func(w http.ResponseWriter, r *http.Request) {
		var sw DFSweep
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&sw); err != nil || len(sw.Samples) == 0 {
			http.Error(w, "need samples", http.StatusBadRequest)
			return
		}
		sw.Time = time.Now().UTC()
		sw.ID = strconv.FormatInt(sw.Time.UnixMilli(), 36)
		if sw.Lat == 0 && sw.Lon == 0 {
			sw.Lat, sw.Lon = p.cfg.StationLat, p.cfg.StationLon
		}
		summarizeSweep(&sw)
		b, _ := json.Marshal(sw)
		f, err := os.OpenFile(p.sweepsPath(), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		f.Write(append(b, '\n'))
		f.Close()
		writeJSONResp(w, sw)
	})
	mux.HandleFunc("GET /api/df/sweeps", func(w http.ResponseWriter, r *http.Request) {
		hours, err := strconv.ParseFloat(r.URL.Query().Get("hours"), 64)
		if err != nil || hours <= 0 {
			hours = 24
		}
		cut := time.Now().Add(-time.Duration(hours * float64(time.Hour)))
		out := []DFSweep{}
		if f, err := os.Open(p.sweepsPath()); err == nil {
			sc := bufio.NewScanner(f)
			sc.Buffer(make([]byte, 1<<20), 1<<20)
			for sc.Scan() {
				var sw DFSweep
				if json.Unmarshal(sc.Bytes(), &sw) == nil && sw.Time.After(cut) {
					out = append(out, sw)
				}
			}
			f.Close()
		}
		writeJSONResp(w, out)
	})
}
