package main

// Ham map support: the DEM around a point as a compact grid for the 3D
// view, and every voice transmitter in the frequency database that has a
// location, with its terrain path from the station.

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/sworrl/spectranode/internal/terrain"
)

const noGround = -32768 // grid cell with no DEM tile

// GET /api/terrain/grid?lat=&lon=&radius_km=30&n=161[&fetch=1]
//
// n×n ground heights (whole m AMSL) on a square centred on the point, in a
// local east/north frame: row 0 is the north edge, column 0 the west edge,
// spacing 2·radius/(n−1) km. Cached tiles only unless fetch=1; a cell with
// no tile is -32768, never filled in.
func (s *linkSvc) handleGrid(w http.ResponseWriter, r *http.Request) {
	lat, ok1 := qfloat(r, "lat")
	lon, ok2 := qfloat(r, "lon")
	if !ok1 || !ok2 || math.Abs(lat) > 85 || math.Abs(lon) > 180 {
		http.Error(w, "lat and lon are required", http.StatusBadRequest)
		return
	}
	rad, ok := qfloat(r, "radius_km")
	if !ok {
		rad = 30
	}
	rad = math.Min(math.Max(rad, 1), 80)
	n := 161
	if v, ok := qfloat(r, "n"); ok {
		n = int(math.Min(math.Max(v, 9), 241))
	}
	fetch := r.URL.Query().Get("fetch") == "1"
	// Pick the zoom whose pixel is no coarser than the grid step needs.
	step := 2 * rad / float64(n-1)
	dem := s.dem
	if step > 1.2 {
		dem = s.far
	}
	el := func(ctx context.Context, la, lo float64) (float64, error) {
		if fetch {
			return dem.Elevation(ctx, la, lo)
		}
		return dem.ElevationCached(ctx, la, lo)
	}
	kmLat := 110.574
	kmLon := 111.320 * math.Cos(lat*math.Pi/180)
	out := make([]int, n*n)
	missing := 0
	lo, hi := math.Inf(1), math.Inf(-1)
	for row := 0; row < n; row++ {
		north := rad - float64(row)*step
		for col := 0; col < n; col++ {
			east := -rad + float64(col)*step
			e, err := el(r.Context(), lat+north/kmLat, lon+east/kmLon)
			if err != nil {
				if r.Context().Err() != nil {
					return
				}
				out[row*n+col] = noGround
				missing++
				continue
			}
			out[row*n+col] = int(math.Round(e))
			lo, hi = math.Min(lo, e), math.Max(hi, e)
		}
	}
	res := map[string]any{"lat": lat, "lon": lon, "radius_km": rad, "n": n, "step_km": step, "zoom": dem.Zoom,
		"missing": missing, "no_data": noGround, "elev": out, "source": terrain.Attribution,
		"frame": "local east/north km around the point; row 0 north, column 0 west"}
	if missing < n*n {
		res["min_m"], res["max_m"] = math.Round(lo), math.Round(hi)
	}
	w.Header().Set("Cache-Control", "private, max-age=600")
	writeJSON(w, res)
}

// voiceCats are the freqdb categories that carry voice (or broadcast
// audio) from a fixed site. AM broadcast is left out: at MF the signal
// travels as a ground wave, which a VHF knife-edge model does not describe.
var voiceCats = []string{"nwr", "broadcast_fm", "gmrs", "business", "public_safety", "marine", "aviation", "ham_repeater", "ham_simplex", "murs"}

type txOut struct {
	ID       string   `json:"id"`
	Category string   `json:"category"`
	Name     string   `json:"name"`
	Callsign string   `json:"callsign"`
	City     string   `json:"city"`
	State    string   `json:"state"`
	Mode     string   `json:"mode"`
	FreqHz   int64    `json:"freq_hz"`
	Lat      float64  `json:"lat"`
	Lon      float64  `json:"lon"`
	ERPkW    float64  `json:"erp_kw,omitempty"`
	Path     pathOut  `json:"path"`
	PredDBm  *float64 `json:"predicted_dbm,omitempty"`
	Heard    *struct {
		BestSNR float64 `json:"best_snr_db"`
		Heard   int     `json:"heard"`
		Checks  int     `json:"checks"`
	} `json:"heard,omitempty"`
}

type txCache struct {
	at     time.Time
	st     *linkStation
	radius float64
	list   []txOut
}

var txc txCache

// GET /api/link/transmitters?radius_km=100
func (s *linkSvc) handleTransmitters(w http.ResponseWriter, r *http.Request) {
	st := s.needStation(w)
	if st == nil {
		return
	}
	rad, ok := qfloat(r, "radius_km")
	if !ok {
		rad = 100
	}
	rad = math.Min(math.Max(rad, 5), 200)
	s.mu.Lock()
	c := txc
	s.mu.Unlock()
	if c.st == st && c.radius == rad && time.Since(c.at) < time.Hour {
		writeJSON(w, map[string]any{"transmitters": c.list, "computed": c.at})
		return
	}
	var raw []struct {
		fdbSignal
		Source string `json:"source"`
		Status string `json:"status"`
		Heard  *struct {
			BestSNR float64 `json:"best_snr_db"`
			Heard   int     `json:"heard"`
			Checks  int     `json:"checks"`
		} `json:"heard"`
	}
	q := url.Values{"cat": {strings.Join(voiceCats, ",")}, "radius_km": {fmt.Sprint(rad)}, "limit": {"3000"}}
	if err := s.getJSON(r.Context(), s.cfg.ScannerURL+"/api/freqdb/search?"+q.Encode(), &raw); err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	list := []txOut{}
	for _, x := range raw {
		// "observed" entries are carriers logged at the station itself, not transmitter sites.
		if !x.HasLoc || x.Source == "observed" || (x.Lat == 0 && x.Lon == 0) {
			continue
		}
		if terrain.HaversineM(st.Lat, st.Lon, x.Lat, x.Lon) < 300 {
			continue
		}
		p, pred := s.txPath(r.Context(), st, x.fdbSignal, false)
		list = append(list, txOut{ID: x.ID, Category: x.Category, Name: x.Name, Callsign: x.Callsign, City: x.City, State: x.State, Mode: x.Mode,
			FreqHz: x.FreqHz, Lat: x.Lat, Lon: x.Lon, ERPkW: x.ERPkW, Path: p, PredDBm: pred, Heard: x.Heard})
	}
	s.mu.Lock()
	txc = txCache{at: time.Now(), st: st, radius: rad, list: list}
	s.mu.Unlock()
	writeJSON(w, map[string]any{"transmitters": list, "computed": time.Now()})
}
