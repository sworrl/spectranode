package main

// Link math over real terrain for everything with a position and a path to
// the station: the skyline satellites have to clear, fixed transmitters the
// scanner hears, aircraft, pinned sensors and mesh nodes.
//
// Which model where. internal/rfpath (Deygout, up to three knife edges) is
// the station-side model: the station is a fixed receiver listening to
// transmitters over long WV paths that often cross more than one ridge, and
// rfpath also carries the horizon mask and the satellite edge. The
// user's own internal/reach (Bullington single edge plus Egli, ported from
// the FM radio's FmReach) stays the handheld↔repeater planner in the trip
// service; it is not used here so the two never disagree on the same path.
// Both share one J(v) and one Fresnel radius (reach calls rfpath for them).
//
// Real data only: no DEM tile for a path means "unknown", never a guess.
//
//	LINK_RX_AGL_M=3       station antenna above the ground the DEM reports
//	LINK_RX_NF_DB=6       receiver noise figure incl. feedline (sat C/N)
//	LINK_POL_DB=3         average polarization loss, linear whip vs a satellite
//	LINK_RX_LOSS_DB=0     any other fixed loss (window, RV body)

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/sworrl/spectranode/internal/env"
	"github.com/sworrl/spectranode/internal/rfpath"
	"github.com/sworrl/spectranode/internal/terrain"
	"github.com/sworrl/spectranode/internal/trip"
)

const (
	nearKm      = 90  // zoom 11 (~45 m px here) within this; zoom 8 beyond
	horizonKm   = 60  // a ridge past 60 km cannot rise a degree above this valley
	moveM       = 200 // recompute the station's terrain after it moves this far
	terrainNote = "4/3 earth (ITU-R P.453 median refractivity), first Fresnel zone, knife edges by ITU-R P.526 J(v), Deygout main edge plus one secondary each side (ITU-R P.526 4.5.2)"
)

type linkSvc struct {
	cfg              config
	log              *slog.Logger
	dem, far         *terrain.DEM
	dir              string
	rxAGL, nf, pol   float64
	extra            float64
	mu               sync.Mutex
	st               *linkStation
	horizonBusy      bool
	cov              *coverage
	covBusy          bool
	cal              *calibration
	calBusy          bool
	passes           map[string]passSummary
	client           *http.Client
	stationRefreshed chan struct{}
}

// linkStation is where the station is and what its terrain looks like.
type linkStation struct {
	Lat        float64         `json:"lat"`
	Lon        float64         `json:"lon"`
	Source     string          `json:"source"`
	GroundM    float64         `json:"ground_m"`
	AntennaAGL float64         `json:"antenna_agl_m"`
	EyeAMSL    float64         `json:"antenna_amsl_m"`
	Horizon    *rfpath.Horizon `json:"horizon,omitempty"`
	HorizonErr string          `json:"horizon_error,omitempty"`
	Computed   time.Time       `json:"computed"`
	Sectors    []sector        `json:"sectors,omitempty"`
}

type sector struct {
	Name  string  `json:"name"`
	From  int     `json:"from_deg"`
	To    int     `json:"to_deg"`
	MinEl float64 `json:"min_el_deg"`
	MaxEl float64 `json:"max_el_deg"`
	Mean  float64 `json:"mean_el_deg"`
	AtKm  float64 `json:"ridge_km"` // distance of the highest point in the sector
}

func newLinkSvc(cfg config, tp *trip.Service, log *slog.Logger) *linkSvc {
	var errs env.Errors
	agl, err := env.Float("LINK_RX_AGL_M", 3)
	errs.Add(err)
	nf, err := env.Float("LINK_RX_NF_DB", 6)
	errs.Add(err)
	pol, err := env.Float("LINK_POL_DB", 3)
	errs.Add(err)
	extra, err := env.Float("LINK_RX_LOSS_DB", 0)
	errs.Add(err)
	if err := errs.Err(); err != nil {
		log.Warn("link math: bad setting, using defaults", "err", err)
		agl, nf, pol, extra = 3, 6, 3, 0
	}
	var dem *terrain.DEM
	if tp != nil {
		dem = tp.Planner().DEM
	} else {
		dem = terrain.New(filepath.Join(cfg.DataDir, "trip", "terrain"))
	}
	// Same tile source and cache directory, three zooms coarser (~380 m px):
	// enough for ridges 100–450 km out, where only aircraft look.
	far := terrain.New(dem.Dir)
	far.Zoom, far.Offline = 8, dem.Offline
	s := &linkSvc{cfg: cfg, log: log.With("svc", "link"), dem: dem, far: far, dir: filepath.Join(cfg.DataDir, "link"),
		rxAGL: agl, nf: nf, pol: pol, extra: extra, passes: map[string]passSummary{},
		client: &http.Client{Timeout: 30 * time.Second}, stationRefreshed: make(chan struct{}, 1)}
	os.MkdirAll(s.dir, 0o755)
	s.loadStation()
	return s
}

func (s *linkSvc) getJSON(ctx context.Context, u string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 200))
		return fmt.Errorf("%s: %s %s", u, resp.Status, b)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 64<<20)).Decode(v)
}

// elev is the DEM seen from the station: fine near, coarse far.
func (s *linkSvc) elev(at rfpath.Point) rfpath.Elevator {
	return rfpath.Tiered{Near: s.dem, Far: s.far, Center: at, NearKm: nearKm}
}

func (s *linkSvc) station() *linkStation {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.st
}

func (s *linkSvc) loadStation() {
	b, err := os.ReadFile(filepath.Join(s.dir, "station.json"))
	if err != nil {
		return
	}
	var st linkStation
	if json.Unmarshal(b, &st) == nil && st.Horizon != nil && st.AntennaAGL == s.rxAGL {
		s.st = &st
	}
}

// run follows the station position (sat-tracker's observer: GPS when the
// node has a fix, else the configured spot) and keeps its terrain current.
func (s *linkSvc) run(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		s.refreshStation(ctx)
		// Keep the slower answers warm so the views do not wait on them.
		if st := s.station(); st != nil && st.EyeAMSL != 0 {
			s.calibrationNow(st)
			s.coverageNow(st)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (s *linkSvc) position(ctx context.Context) (lat, lon float64, src string, ok bool) {
	var o struct {
		Observer struct {
			Lat float64 `json:"lat"`
			Lon float64 `json:"lon"`
		} `json:"observer"`
		Source string `json:"source"`
	}
	if err := s.getJSON(ctx, s.cfg.SatsURL+"/api/observer", &o); err == nil && (o.Observer.Lat != 0 || o.Observer.Lon != 0) {
		return o.Observer.Lat, o.Observer.Lon, "sat-tracker observer (" + o.Source + ")", true
	}
	if s.cfg.StationLat != 0 || s.cfg.StationLon != 0 {
		return s.cfg.StationLat, s.cfg.StationLon, "STATION_LAT/LON", true
	}
	return 0, 0, "", false
}

func (s *linkSvc) refreshStation(ctx context.Context) {
	lat, lon, src, ok := s.position(ctx)
	if !ok {
		return
	}
	s.mu.Lock()
	cur := s.st
	if s.horizonBusy || (cur != nil && cur.HorizonErr == "" && terrain.HaversineM(cur.Lat, cur.Lon, lat, lon) < moveM) {
		if cur != nil && cur.Source != src {
			cur.Source = src
		}
		s.mu.Unlock()
		return
	}
	if cur != nil && cur.HorizonErr != "" && terrain.HaversineM(cur.Lat, cur.Lon, lat, lon) < moveM && time.Since(cur.Computed) < 30*time.Minute {
		s.mu.Unlock()
		return // retry a failed horizon every half hour, not every minute
	}
	s.horizonBusy = true
	s.mu.Unlock()
	defer func() { s.mu.Lock(); s.horizonBusy = false; s.mu.Unlock() }()

	t0 := time.Now()
	st := &linkStation{Lat: lat, Lon: lon, Source: src, AntennaAGL: s.rxAGL, Computed: time.Now()}
	g, err := s.dem.Elevation(ctx, lat, lon)
	if err != nil {
		st.HorizonErr = "no DEM at the station: " + err.Error()
	} else {
		st.GroundM, st.EyeAMSL = math.Round(g*10)/10, math.Round((g+s.rxAGL)*10)/10
		hz, err := rfpath.TerrainHorizon(ctx, s.dem, rfpath.Point{Lat: lat, Lon: lon}, g+s.rxAGL, horizonKm)
		if err != nil {
			st.HorizonErr = "terrain horizon: " + err.Error()
		} else {
			for i := range hz.ElDeg {
				hz.ElDeg[i] = math.Round(hz.ElDeg[i]*100) / 100
				hz.DistKm[i] = math.Round(hz.DistKm[i]*100) / 100
			}
			st.Horizon, st.Sectors = &hz, sectors(&hz)
		}
	}
	s.log.Info("station terrain", "lat", lat, "lon", lon, "ground_m", st.GroundM, "err", st.HorizonErr, "took", time.Since(t0).Round(time.Millisecond))
	s.mu.Lock()
	s.st = st
	// Everything that hangs off the position is stale now.
	s.cov, s.cal, s.passes = nil, nil, map[string]passSummary{}
	s.mu.Unlock()
	if st.Horizon != nil {
		if b, err := json.Marshal(st); err == nil {
			os.WriteFile(filepath.Join(s.dir, "station.json"), b, 0o644)
		}
	}
	select {
	case s.stationRefreshed <- struct{}{}:
	default:
	}
}

var compass16 = []string{"N", "NNE", "NE", "ENE", "E", "ESE", "SE", "SSE", "S", "SSW", "SW", "WSW", "W", "WNW", "NW", "NNW"}

func compassName(az float64) string { return compass16[int(math.Round(az/22.5))%16] }

// sectors summarises the mask in 16 compass sectors of 22.5°.
func sectors(hz *rfpath.Horizon) []sector {
	var out []sector
	for k := 0; k < 16; k++ {
		c := float64(k) * 22.5
		sc := sector{Name: compass16[k], From: int(math.Mod(c-11.25+360, 360) + 0.5), To: int(math.Mod(c+11.25, 360) + 0.5), MinEl: 90, MaxEl: -90}
		var sum float64
		var n int
		for d := -11; d <= 11; d++ {
			az := (int(c) + d + 360) % 360
			e := hz.ElDeg[az]
			sum += e
			n++
			sc.MinEl = math.Min(sc.MinEl, e)
			if e > sc.MaxEl {
				sc.MaxEl, sc.AtKm = e, hz.DistKm[az]
			}
		}
		sc.Mean = math.Round(sum/float64(n)*100) / 100
		out = append(out, sc)
	}
	return out
}

func (s *linkSvc) needStation(w http.ResponseWriter) *linkStation {
	st := s.station()
	if st == nil {
		http.Error(w, "station position or terrain not known yet", http.StatusServiceUnavailable)
		return nil
	}
	return st
}

func qfloat(r *http.Request, k string) (float64, bool) {
	v, err := strconv.ParseFloat(r.URL.Query().Get(k), 64)
	return v, err == nil && !math.IsNaN(v) && !math.IsInf(v, 0)
}

func r1(v float64) float64 { return math.Round(v*10) / 10 }
func r2(v float64) float64 { return math.Round(v*100) / 100 }

// finite keeps ±Inf and NaN out of JSON.
func finite(v float64) *float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}
	v = r2(v)
	return &v
}

func (s *linkSvc) routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/link/station", func(w http.ResponseWriter, _ *http.Request) {
		st := s.station()
		if st == nil {
			http.Error(w, "station position not known yet", http.StatusServiceUnavailable)
			return
		}
		s.mu.Lock()
		busy := s.horizonBusy
		s.mu.Unlock()
		writeJSON(w, map[string]any{"station": st, "computing": busy, "model": terrainNote,
			"horizon_note": fmt.Sprintf("Highest apparent ground angle per degree of azimuth out to %d km, 4/3 earth, from the antenna %.1f m above the DEM ground.", horizonKm, s.rxAGL),
			"dem":          terrain.Attribution})
	})
	mux.HandleFunc("GET /api/link/path", s.handlePath)
	mux.HandleFunc("GET /api/link/pass", s.handlePass)
	mux.HandleFunc("GET /api/link/passes", s.handlePasses)
	mux.HandleFunc("GET /api/link/signal", s.handleSignal)
	mux.HandleFunc("GET /api/link/calibration", s.handleCalibration)
	mux.HandleFunc("GET /api/link/aircraft", s.handleAircraft)
	mux.HandleFunc("GET /api/link/coverage", s.handleCoverage)
	mux.HandleFunc("GET /api/link/transmitters", s.handleTransmitters)
	mux.HandleFunc("GET /api/terrain/grid", s.handleGrid)
}

// ---------------------------------------------------------------- paths

// pathOut is one terrain path from the station (x = 0) to a far end.
type pathOut struct {
	Status       string                `json:"status"` // known | unknown
	Reason       string                `json:"reason,omitempty"`
	DistKm       float64               `json:"dist_km"`
	BearingDeg   float64               `json:"bearing_deg"`
	FreqHz       float64               `json:"freq_hz"`
	StationAMSL  float64               `json:"station_amsl_m"`
	FarGroundM   float64               `json:"far_ground_m"`
	FarAMSL      float64               `json:"far_amsl_m"`
	FarHeight    string                `json:"far_height"` // how the far antenna height was set
	FSPLdB       float64               `json:"fspl_db"`
	DiffractionB float64               `json:"diffraction_db"`
	PathLossDB   float64               `json:"path_loss_db"`
	LineOfSight  bool                  `json:"line_of_sight"`
	Clearance    *float64              `json:"min_clearance_zones"` // (LOS − terrain) / F1 at the worst point
	WorstKm      float64               `json:"worst_at_km"`         // from the station
	Edges        int                   `json:"edges"`
	Verdict      string                `json:"verdict"`
	FresnelMidM  float64               `json:"fresnel_mid_m"`
	Points       []rfpath.ProfilePoint `json:"points,omitempty"`
	Coarse       bool                  `json:"coarse_far_terrain,omitempty"` // part of the path is on zoom-8 terrain
	Short        bool                  `json:"short,omitempty"`              // under ~3 DEM pixels: terrain says little
	// ITM is the Longley–Rice prediction for the same profile, kept beside
	// the default (free space + Deygout) so the two can be compared; see
	// The math, "Longley–Rice (ITM)". path_loss_db stays Deygout unless the
	// request asks for model=itm.
	ITM   *itmOut `json:"itm,omitempty"`
	Model string  `json:"model"` // deygout | itm: which one path_loss_db is
}

func verdictFor(clear float64) string {
	switch {
	case clear >= 1:
		return "clear path"
	case clear >= 0.6:
		return "clear enough (60% of the zone)"
	case clear >= 0:
		return "grazing: inside the Fresnel zone"
	}
	return "blocked by terrain"
}

// farHeight sets the far antenna (m AMSL) from the profile, station first,
// and says how.
type farHeight func(p rfpath.Profile) (float64, string)

func aboveGround(agl float64) farHeight {
	return func(p rfpath.Profile) (float64, string) {
		return p.ElevM[len(p.ElevM)-1] + agl, fmt.Sprintf("DEM ground + %.1f m", agl)
	}
}

func amslGiven(v float64, how string) farHeight {
	return func(rfpath.Profile) (float64, string) { return v, how }
}

// haatAbove puts a broadcast antenna at its FCC HAAT over the mean ground
// 3–16 km from it along this radial (the FCC's own definition), never
// less than 10 m over its own ground.
func haatAbove(haat float64) farHeight {
	return func(p rfpath.Profile) (float64, string) {
		n := len(p.DistKm)
		D, own := p.DistKm[n-1], p.ElevM[n-1]
		var sum float64
		var k int
		for i, d := range p.DistKm {
			if fromTx := D - d; fromTx >= 3 && fromTx <= 16 {
				sum += p.ElevM[i]
				k++
			}
		}
		if k == 0 {
			return own + math.Max(haat, 10), fmt.Sprintf("DEM ground + %.0f m (path too short for HAAT)", math.Max(haat, 10))
		}
		v := sum/float64(k) + haat
		if v < own+10 {
			return own + 10, fmt.Sprintf("HAAT %.0f m put it underground on this radial; DEM ground + 10 m", haat)
		}
		return v, fmt.Sprintf("FCC HAAT %.0f m over the mean ground 3–16 km out on this radial (%.0f m)", haat, sum/float64(k))
	}
}

// path builds the profile station → (lat, lon) with the far antenna set by far.
func (s *linkSvc) path(ctx context.Context, st *linkStation, lat, lon, freqHz float64, far farHeight, keepPoints bool) pathOut {
	a, b := rfpath.Point{Lat: st.Lat, Lon: st.Lon}, rfpath.Point{Lat: lat, Lon: lon}
	out := pathOut{DistKm: r2(rfpath.DistanceKm(a, b)), BearingDeg: r1(rfpath.BearingDeg(a, b)), FreqHz: freqHz, StationAMSL: st.EyeAMSL}
	if st.HorizonErr != "" && st.EyeAMSL == 0 {
		out.Status, out.Reason = "unknown", st.HorizonErr
		return out
	}
	if out.DistKm < 0.02 {
		out.Status, out.Reason = "unknown", "at the station"
		return out
	}
	step := max(0.045, out.DistKm/1200)
	prof, err := rfpath.TerrainProfile(ctx, s.elev(a), a, b, step)
	if err != nil {
		out.Status, out.Reason = "unknown", "no elevation data for this path: "+err.Error()
		out.FSPLdB = r1(rfpath.FSPL(freqHz, out.DistKm))
		return out
	}
	n := len(prof.ElevM)
	out.FarGroundM = r1(prof.ElevM[n-1])
	out.FarAMSL, out.FarHeight = far(prof)
	res := rfpath.Analyse(prof, st.EyeAMSL, out.FarAMSL, freqHz)
	out.Model = "deygout"
	if im, err := rfpath.ITMPath(prof, st.EyeAMSL, out.FarAMSL, freqHz, itmParams(freqHz)); err == nil {
		out.ITM = newITMOut(im)
	}
	out.Status = "known"
	out.FSPLdB, out.DiffractionB = r1(res.FSPLdB), r1(res.DiffractionDB)
	out.PathLossDB = r1(res.FSPLdB + res.DiffractionDB)
	out.LineOfSight, out.Clearance, out.WorstKm, out.Edges = res.LineOfSight, finite(res.MinClearance), r2(res.WorstAtKm), res.Obstructions
	out.FresnelMidM = r1(res.FresnelRadiusM)
	out.FarAMSL = r1(out.FarAMSL)
	out.Coarse = out.DistKm > nearKm
	out.Short = out.DistKm < 0.15
	out.Verdict = "unknown"
	if out.Clearance != nil {
		out.Verdict = verdictFor(*out.Clearance)
	}
	if keepPoints {
		pts := rfpath.Points(prof, st.EyeAMSL, out.FarAMSL, freqHz)
		// ≤ 600 points on the wire; keep the worst point exactly.
		if len(pts) > 600 {
			k := (len(pts) + 599) / 600
			var thin []rfpath.ProfilePoint
			for i := 0; i < len(pts); i++ {
				if i%k == 0 || i == len(pts)-1 || math.Abs(pts[i].DistKm-res.WorstAtKm) < step/2 {
					thin = append(thin, pts[i])
				}
			}
			pts = thin
		}
		for i := range pts {
			p := &pts[i]
			p.DistKm, p.GroundM, p.BulgeM, p.LOSM, p.F1M = math.Round(p.DistKm*1000)/1000, r1(p.GroundM), r2(p.BulgeM), r1(p.LOSM), r1(p.F1M)
		}
		out.Points = pts
	}
	return out
}

// GET /api/link/path?lat=&lon=&freq_hz=[&agl_m=1.5|&amsl_m=][&model=itm]
func (s *linkSvc) handlePath(w http.ResponseWriter, r *http.Request) {
	st := s.needStation(w)
	if st == nil {
		return
	}
	lat, ok1 := qfloat(r, "lat")
	lon, ok2 := qfloat(r, "lon")
	f, ok3 := qfloat(r, "freq_hz")
	if !ok1 || !ok2 || !ok3 || f < 1e5 || f > 1e11 || math.Abs(lat) > 90 || math.Abs(lon) > 180 {
		http.Error(w, "lat, lon and freq_hz are required", http.StatusBadRequest)
		return
	}
	far := aboveGround(1.5)
	if agl, ok := qfloat(r, "agl_m"); ok && agl >= 0 && agl < 30000 {
		far = aboveGround(agl)
	}
	if amsl, ok := qfloat(r, "amsl_m"); ok && amsl > -500 && amsl < 40000 {
		far = amslGiven(amsl, "given, m AMSL")
	}
	p := s.path(r.Context(), st, lat, lon, f, far, true)
	if r.URL.Query().Get("model") == "itm" && p.ITM != nil {
		p.PathLossDB, p.Model = p.ITM.LossDB, "itm"
	}
	writeJSON(w, p)
}

// ---------------------------------------------------------------- stats

func median(xs []float64) float64 { return pct(xs, 50) }

// pct is the p-th percentile (linear between ranks) of a copy of xs.
func pct(xs []float64, p float64) float64 {
	if len(xs) == 0 {
		return math.NaN()
	}
	c := append([]float64(nil), xs...)
	sort.Float64s(c)
	x := p / 100 * float64(len(c)-1)
	i := int(math.Floor(x))
	if i >= len(c)-1 {
		return c[len(c)-1]
	}
	return c[i] + (c[i+1]-c[i])*(x-float64(i))
}
