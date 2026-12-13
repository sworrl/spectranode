package main

// Aircraft: line of sight over terrain from the station to each aircraft,
// and the terrain-limited coverage outline for a few altitudes, set next
// to the outline readsb measured (its outline.json, last 24 h).

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sworrl/spectranode/internal/rfpath"
)

const (
	adsbHz   = 1090e6
	ftToM    = 0.3048
	covMaxKm = 470 // past the 4/3-earth horizon of FL450 seen from the valley floor
)

var defaultCovAlts = []float64{2000, 10000, 35000} // ft AMSL, as aircraft report

type coverage struct {
	At       rfpath.Point
	Eye      float64
	Radials  []rfpath.Radial // one per degree
	Computed time.Time
	Took     time.Duration
}

func (s *linkSvc) computeCoverage(ctx context.Context, st *linkStation) (*coverage, error) {
	t0 := time.Now()
	at := rfpath.Point{Lat: st.Lat, Lon: st.Lon}
	el := s.elev(at)
	c := &coverage{At: at, Eye: st.EyeAMSL, Radials: make([]rfpath.Radial, 360)}
	var wg sync.WaitGroup
	errs := make(chan error, 360)
	sem := make(chan struct{}, 4)
	for b := 0; b < 360; b++ {
		wg.Add(1)
		go func(b int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			r, err := rfpath.TerrainRadial(ctx, el, at, st.EyeAMSL, float64(b), covMaxKm)
			if err != nil {
				errs <- err
			}
			c.Radials[b] = r
		}(b)
	}
	wg.Wait()
	close(errs)
	if err := <-errs; err != nil {
		return nil, err
	}
	c.Computed, c.Took = time.Now(), time.Since(t0)
	return c, nil
}

// coverageNow returns the radials, computing them once per station spot.
// nil while they are being worked out.
func (s *linkSvc) coverageNow(st *linkStation) *coverage {
	s.mu.Lock()
	c, busy := s.cov, s.covBusy
	if c == nil && !busy && st.EyeAMSL != 0 {
		s.covBusy = true
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer cancel()
			nc, err := s.computeCoverage(ctx, st)
			s.mu.Lock()
			if err == nil && s.st == st {
				s.cov = nc
			}
			s.covBusy = false
			s.mu.Unlock()
			if err != nil {
				s.log.Warn("coverage", "err", err)
			} else {
				s.log.Info("coverage radials", "took", nc.Took.Round(time.Millisecond))
			}
		}()
	}
	s.mu.Unlock()
	return c
}

type outlinePt struct {
	BearingDeg float64 `json:"bearing_deg"`
	Lat        float64 `json:"lat"`
	Lon        float64 `json:"lon"`
	Km         float64 `json:"km"`
	Capped     bool    `json:"capped,omitempty"` // terrain data ran out before anything blocked
}

type readsbPt struct {
	Lat        float64 `json:"lat"`
	Lon        float64 `json:"lon"`
	AltFt      float64 `json:"alt_ft"`
	Km         float64 `json:"km"`
	BearingDeg float64 `json:"bearing_deg"`
	PredKm     float64 `json:"predicted_km"`
	Ratio      float64 `json:"ratio"`
	Capped     bool    `json:"capped,omitempty"`
}

// readsbOutline reads ultrafeeder's outline.json (readsb's furthest
// position per bearing bin).
func (s *linkSvc) readsbOutline(ctx context.Context) ([][3]float64, string, error) {
	u := s.cfg.AircraftURL
	if i := strings.LastIndex(u, "/"); i >= 0 {
		u = u[:i] + "/outline.json"
	}
	var o struct {
		ActualRange map[string]struct {
			Points [][3]float64 `json:"points"`
		} `json:"actualRange"`
	}
	if err := s.getJSON(ctx, u, &o); err != nil {
		return nil, u, err
	}
	for _, k := range []string{"last24h", "alltime"} {
		if p, ok := o.ActualRange[k]; ok && len(p.Points) > 0 {
			return p.Points, k, nil
		}
	}
	return nil, u, fmt.Errorf("outline.json has no actualRange points")
}

// GET /api/link/coverage[?alts=2000,10000,35000]
func (s *linkSvc) handleCoverage(w http.ResponseWriter, r *http.Request) {
	st := s.needStation(w)
	if st == nil {
		return
	}
	c := s.coverageNow(st)
	if c == nil {
		writeJSON(w, map[string]any{"computing": true})
		return
	}
	alts := defaultCovAlts
	if q := r.URL.Query().Get("alts"); q != "" {
		alts = nil
		for _, f := range strings.Split(q, ",") {
			if v, err := strconv.ParseFloat(strings.TrimSpace(f), 64); err == nil && v > 0 && v < 60000 && len(alts) < 6 {
				alts = append(alts, v)
			}
		}
	}
	type outline struct {
		AltFt    float64     `json:"alt_ft"`
		Points   []outlinePt `json:"points"`
		MedianKm float64     `json:"median_km"`
		MaxKm    float64     `json:"max_km"`
		Capped   int         `json:"capped_bearings"`
		Horizon  float64     `json:"smooth_earth_km"`
	}
	var outs []outline
	for _, a := range alts {
		h := a * ftToM
		o := outline{AltFt: a, Horizon: r1(rfpath.RadioHorizonKm(h-st.GroundM) + rfpath.RadioHorizonKm(st.AntennaAGL))}
		var ks []float64
		for _, rd := range c.Radials {
			km, capped := rd.MaxRangeKm(h, c.Eye)
			p := rfpath.Destination(c.At, rd.BearingDeg, km)
			o.Points = append(o.Points, outlinePt{BearingDeg: rd.BearingDeg, Lat: math.Round(p.Lat*1e4) / 1e4, Lon: math.Round(p.Lon*1e4) / 1e4, Km: r1(km), Capped: capped && rd.Partial})
			if capped && rd.Partial {
				o.Capped++
			}
			ks = append(ks, km)
			o.MaxKm = math.Max(o.MaxKm, r1(km))
		}
		o.MedianKm = r1(median(ks))
		outs = append(outs, o)
	}
	res := map[string]any{"station": map[string]float64{"lat": st.Lat, "lon": st.Lon, "antenna_amsl_m": st.EyeAMSL}, "outlines": outs, "computed": c.Computed,
		"model":         "Per degree of bearing, the furthest distance at which a target at the altitude still sits above every bit of ground between it and the antenna (apparent angles, 4/3 earth). Line of sight only: no receiver sensitivity, so this is where 1090 MHz can reach, not where it will decode.",
		"altitude_note": "Altitudes are feet above mean sea level, as aircraft report them. The station ground is " + fmt.Sprintf("%.0f ft", st.GroundM/ftToM) + "."}
	pts, src, err := s.readsbOutline(r.Context())
	if err != nil {
		res["readsb_error"] = err.Error()
	} else {
		var cmp []readsbPt
		var ratios []float64
		beyond := 0
		for _, p := range pts {
			q := readsbPt{Lat: p[0], Lon: p[1], AltFt: p[2]}
			a, b := c.At, rfpath.Point{Lat: p[0], Lon: p[1]}
			q.Km, q.BearingDeg = r1(rfpath.DistanceKm(a, b)), r1(rfpath.BearingDeg(a, b))
			rd := c.Radials[int(math.Round(q.BearingDeg))%360]
			km, capped := rd.MaxRangeKm(p[2]*ftToM, c.Eye)
			q.PredKm, q.Capped = r1(km), capped && rd.Partial
			if km > 0 {
				q.Ratio = r2(q.Km / km)
				ratios = append(ratios, q.Ratio)
				if q.Ratio > 1.05 {
					beyond++
				}
			}
			cmp = append(cmp, q)
		}
		sort.Slice(cmp, func(i, j int) bool { return cmp[i].BearingDeg < cmp[j].BearingDeg })
		res["readsb"] = map[string]any{"source": "readsb outline.json, " + src, "points": cmp, "n": len(cmp),
			"median_ratio": finite(median(ratios)), "p90_ratio": finite(pct(ratios, 90)), "beyond_prediction": beyond,
			"note": "Ratio = measured distance ÷ predicted line-of-sight range at that bearing for that point's altitude. Under 1 is normal (readsb only logs aircraft that flew there); over 1 means it heard past the terrain model (refraction above 4/3, DEM detail, or altitude error)."}
	}
	writeJSON(w, res)
}

// GET /api/link/aircraft?lat=&lon=&alt_ft=[&alt_src=geom|baro]
func (s *linkSvc) handleAircraft(w http.ResponseWriter, r *http.Request) {
	st := s.needStation(w)
	if st == nil {
		return
	}
	lat, ok1 := qfloat(r, "lat")
	lon, ok2 := qfloat(r, "lon")
	alt, ok3 := qfloat(r, "alt_ft")
	if !ok1 || !ok2 || !ok3 || alt < -1500 || alt > 70000 {
		http.Error(w, "lat, lon and alt_ft are required", http.StatusBadRequest)
		return
	}
	h := alt * ftToM
	a, b := rfpath.Point{Lat: st.Lat, Lon: st.Lon}, rfpath.Point{Lat: lat, Lon: lon}
	d := rfpath.DistanceKm(a, b)
	brg := rfpath.BearingDeg(a, b)
	slant := math.Hypot(d*1000, h-st.EyeAMSL+rfpath.DropM(d)) / 1000
	out := map[string]any{"dist_km": r1(d), "bearing_deg": r1(brg), "alt_m": r1(h), "slant_km": r1(slant),
		"fspl_db": r1(rfpath.FSPL(adsbHz, math.Max(slant, 0.01))), "el_deg": r2(rfpath.ApparentElDeg(d, h, st.EyeAMSL)),
		"smooth_earth_km": r1(rfpath.RadioHorizonKm(h-st.GroundM) + rfpath.RadioHorizonKm(st.AntennaAGL)),
		"model":           "Line of sight: the aircraft's apparent elevation against the highest ground between it and the antenna, 4/3 earth. Fresnel and diffraction at 1090 MHz on the terrain profile to the point under it."}
	rd, err := rfpath.TerrainRadial(r.Context(), s.elev(a), a, st.EyeAMSL, brg, math.Min(covMaxKm, math.Max(d+5, rfpath.RadioHorizonKm(h)+60)))
	if err == nil {
		vis, mask, known := rd.Visible(d, h, st.EyeAMSL)
		km, capped := rd.MaxRangeKm(h, st.EyeAMSL)
		out["terrain_known"] = known
		if known {
			out["visible"] = vis
			out["mask_el_deg"] = finite(mask)
		}
		out["max_range_km"], out["max_range_capped"] = r1(km), capped && rd.Partial
	}
	if d >= 0.2 && d <= 450 {
		p := s.path(r.Context(), st, lat, lon, adsbHz, amslGiven(h, "aircraft altitude"), r.URL.Query().Get("profile") == "1")
		out["path"] = p
	}
	writeJSON(w, out)
}
