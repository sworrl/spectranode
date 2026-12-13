package main

// Fixed transmitters the station hears (FCC FM, NOAA Weather Radio): the
// level terrain says should arrive, next to what the dongles measured, and
// from the strong known stations an estimate of each measurement's
// dBFS→dBm offset. The offset lumps together antenna gain, feedline, the
// tuner gain setting and the measurement's bin width; it is an estimate
// with a spread, not a calibration.

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

const (
	calRadiusKm = 160
	calMinSNR   = 8 // dB over the survey floor to count as clearly heard
	calMaxAge   = 6 * time.Hour
	assumedAGL  = 30.0 // no height in the source: the trip planner's repeater default
)

type fdbSignal struct {
	ID       string  `json:"id"`
	FreqHz   int64   `json:"freq_hz"`
	Mode     string  `json:"mode"`
	Category string  `json:"category"`
	Callsign string  `json:"callsign"`
	Name     string  `json:"name"`
	City     string  `json:"city"`
	State    string  `json:"state"`
	Lat      float64 `json:"lat"`
	Lon      float64 `json:"lon"`
	HasLoc   bool    `json:"has_loc"`
	ERPkW    float64 `json:"erp_kw"`
	HAATm    float64 `json:"haat_m"`
	Heard    *struct {
		BestSNR float64 `json:"best_snr_db"`
		LastSNR float64 `json:"last_snr_db"`
		Heard   int     `json:"heard"`
		Checks  int     `json:"checks"`
	} `json:"heard"`
}

type surveyData struct {
	ID      string    `json:"id"`
	Label   string    `json:"label"`
	Gain    string    `json:"gain"`
	Started time.Time `json:"started"`
	StartHz int64     `json:"start_hz"`
	StopHz  int64     `json:"stop_hz"`
	StepHz  int64     `json:"step_hz"`
	Freqs   []int64   `json:"freqs"`
	Mean    []float64 `json:"mean"`
}

// levelAt is the strongest averaged bin within ±half of f, and how far it
// stands over the median of the surrounding ±1 MHz (outside ±guard).
func (s surveyData) levelAt(f, half, guard int64) (level, snr float64, ok bool) {
	i := sort.Search(len(s.Freqs), func(i int) bool { return s.Freqs[i] >= f-1_000_000 })
	var floor []float64
	level = math.Inf(-1)
	for ; i < len(s.Freqs) && i < len(s.Mean) && s.Freqs[i] <= f+1_000_000; i++ {
		d := s.Freqs[i] - f
		if d < 0 {
			d = -d
		}
		if d <= half {
			level = math.Max(level, s.Mean[i])
		} else if d > guard {
			floor = append(floor, s.Mean[i])
		}
	}
	if math.IsInf(level, -1) || len(floor) < 5 {
		return 0, 0, false
	}
	return level, level - median(floor), true
}

func channelFor(cat string) (half, guard int64) {
	if cat == "nwr" {
		return 6_000, 15_000
	}
	return 60_000, 150_000
}

type calStation struct {
	fdbSignal
	Path     pathOut  `json:"path"`
	PredDBm  *float64 `json:"predicted_dbm"` // into a 0 dBi antenna at the station
	Dominant bool     `json:"dominant"`      // strongest predicted on its channel
}

// calPoint is one measured level of one station in one measurement.
type calPoint struct {
	Group    string  `json:"group"`
	Measured float64 `json:"measured_db"` // dBFS-like, the measurement's own scale
	SNR      float64 `json:"snr_db"`
	Offset   float64 `json:"offset_db"` // measured − predicted dBm
	N        int     `json:"n,omitempty"`
	Used     bool    `json:"used"` // counted toward the group's estimate
}

// calGroup is one measurement scale: a survey (dongle, gain, bin width)
// or the scanner's hit snapshots on one dongle.
type calGroup struct {
	ID       string    `json:"id"`
	Kind     string    `json:"kind"` // survey | hits
	Label    string    `json:"label"`
	Device   string    `json:"device"`
	Gain     string    `json:"gain,omitempty"`
	When     time.Time `json:"when"`
	Measure  string    `json:"measure"`
	Stations int       `json:"stations"`
	Median   *float64  `json:"offset_median_db"`
	P10      *float64  `json:"offset_p10_db"`
	P90      *float64  `json:"offset_p90_db"`
	R        *float64  `json:"pearson_r,omitempty"` // predicted vs measured over the used stations
	ITM      *calStats `json:"itm,omitempty"`       // the same stations against Longley–Rice (linkitm.go)
}

type calibration struct {
	Computed time.Time             `json:"computed"`
	Took     string                `json:"took"`
	Stations []calStation          `json:"stations"`
	Groups   []calGroup            `json:"groups"`
	Points   map[string][]calPoint `json:"points"` // by signal id
	Surveys  []surveyData          `json:"-"`
	Errors   []string              `json:"errors,omitempty"`
	Note     string                `json:"note"`
}

func predictedDBm(erpKW, lossDB float64) float64 { return 10*math.Log10(erpKW*1e6) + 2.15 - lossDB } // ERP is over a dipole

func (s *linkSvc) txPath(ctx context.Context, st *linkStation, sig fdbSignal, keep bool) (pathOut, *float64) {
	far := aboveGround(assumedAGL)
	if sig.HAATm > 0 {
		far = haatAbove(sig.HAATm)
	}
	p := s.path(ctx, st, sig.Lat, sig.Lon, float64(sig.FreqHz), far, keep)
	if sig.HAATm <= 0 && p.Status == "known" {
		p.FarHeight += " (no antenna height in the source; assumed)"
	}
	if p.Status != "known" || sig.ERPkW <= 0 {
		return p, nil
	}
	v := r1(predictedDBm(sig.ERPkW, p.PathLossDB))
	return p, &v
}

type hitRec struct {
	ID     string    `json:"id"`
	Start  time.Time `json:"start"`
	Device string    `json:"device"`
	SNR    float64   `json:"snr_db"`
	Match  *struct {
		ID string `json:"id"`
	} `json:"match"`
	Scope *struct {
		Peak    *float64 `json:"peak_dbfs"`
		FloorHz float64  `json:"floor_dbfs_hz"`
		RBW     float64  `json:"rbw_hz"`
	} `json:"scope"`
}

func (s *linkSvc) computeCalibration(ctx context.Context, st *linkStation) *calibration {
	t0 := time.Now()
	c := &calibration{Computed: t0, Points: map[string][]calPoint{},
		Note: "Offset = measured level − predicted dBm into a 0 dBi antenna. It lumps antenna, feedline, tuner gain and the measurement's bin width into one number per measurement, fitted on clearly heard stations that are the strongest predicted on their channel. An estimate with its spread, not a calibration."}
	var sigs []fdbSignal
	q := url.Values{"cat": {"broadcast_fm,nwr"}, "radius_km": {fmt.Sprint(calRadiusKm)}, "limit": {"2000"}}
	if err := s.getJSON(ctx, s.cfg.ScannerURL+"/api/freqdb/search?"+q.Encode(), &sigs); err != nil {
		c.Errors = append(c.Errors, "frequency database: "+err.Error())
	}
	for _, sig := range sigs {
		if !sig.HasLoc || sig.ERPkW <= 0 {
			continue
		}
		p, pred := s.txPath(ctx, st, sig, false)
		c.Stations = append(c.Stations, calStation{fdbSignal: sig, Path: p, PredDBm: pred})
	}
	best := map[int64]int{}
	for i, cs := range c.Stations {
		if cs.PredDBm == nil {
			continue
		}
		if j, ok := best[cs.FreqHz]; !ok || *cs.PredDBm > *c.Stations[j].PredDBm {
			best[cs.FreqHz] = i
		}
	}
	for _, i := range best {
		c.Stations[i].Dominant = true
	}
	byID := map[string]*calStation{}
	for i := range c.Stations {
		byID[c.Stations[i].ID] = &c.Stations[i]
	}

	// Surveys: every recent one that covers FM or NOAA, each its own scale.
	var list []surveyData
	if err := s.getJSON(ctx, s.cfg.ISSURL+"/api/surveys", &list); err != nil {
		c.Errors = append(c.Errors, "surveys: "+err.Error())
	}
	for _, sv := range list {
		if time.Since(sv.Started) > 30*24*time.Hour || sv.StepHz > 100_000 || !(sv.StartHz < 108_000_000 && sv.StopHz > 88_000_000 || sv.StartHz < 162_550_000 && sv.StopHz > 162_400_000) {
			continue
		}
		var full surveyData
		if err := s.getJSON(ctx, s.cfg.ISSURL+"/api/surveys/"+url.PathEscape(sv.ID), &full); err != nil || len(full.Mean) == 0 {
			continue
		}
		c.Surveys = append(c.Surveys, full)
		g := calGroup{ID: "survey:" + full.ID, Kind: "survey", Label: full.Label, Device: "recorder dongle", Gain: full.Gain, When: full.Started,
			Measure: fmt.Sprintf("rtl_power mean, strongest %d kHz bin on the channel", full.StepHz/1000)}
		var itO, itX, itY []float64
		var offs, xs, ys []float64
		for i := range c.Stations {
			cs := &c.Stations[i]
			if cs.PredDBm == nil || cs.FreqHz < full.StartHz || cs.FreqHz > full.StopHz {
				continue
			}
			half, guard := channelFor(cs.Category)
			lvl, snr, ok := full.levelAt(cs.FreqHz, half, guard)
			if !ok {
				continue
			}
			pt := calPoint{Group: g.ID, Measured: r1(lvl), SNR: r1(snr), Offset: r1(lvl - *cs.PredDBm)}
			if cs.Dominant && snr >= calMinSNR {
				pt.Used = true
				offs = append(offs, lvl-*cs.PredDBm)
				xs, ys = append(xs, *cs.PredDBm), append(ys, lvl)
				if ip, ok := itmPred(cs); ok {
					itO, itX, itY = append(itO, lvl-ip), append(itX, ip), append(itY, lvl)
				}
			}
			if cs.Dominant {
				c.Points[cs.ID] = append(c.Points[cs.ID], pt)
			}
		}
		g.ITM = newCalStats(itO, itX, itY)
		g.fill(offs, xs, ys)
		c.Groups = append(c.Groups, g)
	}

	// Scanner hits: the peak bin of each capture of a located station.
	var hits []hitRec
	if err := s.getJSON(ctx, s.cfg.ScannerURL+"/api/scanner/hits?limit=1000", &hits); err != nil {
		c.Errors = append(c.Errors, "scanner hits: "+err.Error())
	}
	type acc struct {
		lv, snr []float64
		latest  time.Time
	}
	per := map[string]map[string]*acc{} // device → station → levels
	for _, h := range hits {
		if h.Match == nil || h.Scope == nil || h.Scope.Peak == nil || byID[h.Match.ID] == nil || byID[h.Match.ID].PredDBm == nil {
			continue
		}
		if per[h.Device] == nil {
			per[h.Device] = map[string]*acc{}
		}
		a := per[h.Device][h.Match.ID]
		if a == nil {
			a = &acc{}
			per[h.Device][h.Match.ID] = a
		}
		a.lv, a.snr = append(a.lv, *h.Scope.Peak), append(a.snr, h.SNR)
		if h.Start.After(a.latest) {
			a.latest = h.Start
		}
	}
	devs := make([]string, 0, len(per))
	for d := range per {
		devs = append(devs, d)
	}
	sort.Strings(devs)
	for _, d := range devs {
		g := calGroup{ID: "hits:" + d, Kind: "hits", Label: "scanner captures", Device: d, Measure: "FFT peak bin (dBFS, ~125 Hz RBW), median per station"}
		var itO, itX, itY []float64
		var offs, xs, ys []float64
		for id, a := range per[d] {
			cs := byID[id]
			lv := median(a.lv)
			pt := calPoint{Group: g.ID, Measured: r1(lv), SNR: r1(median(a.snr)), Offset: r1(lv - *cs.PredDBm), N: len(a.lv), Used: median(a.snr) >= calMinSNR}
			if pt.Used {
				offs, xs, ys = append(offs, lv-*cs.PredDBm), append(xs, *cs.PredDBm), append(ys, lv)
				if ip, ok := itmPred(cs); ok {
					itO, itX, itY = append(itO, lv-ip), append(itX, ip), append(itY, lv)
				}
			}
			if a.latest.After(g.When) {
				g.When = a.latest
			}
			c.Points[id] = append(c.Points[id], pt)
		}
		g.ITM = newCalStats(itO, itX, itY)
		g.fill(offs, xs, ys)
		c.Groups = append(c.Groups, g)
	}
	sort.SliceStable(c.Groups, func(i, j int) bool { return c.Groups[i].When.After(c.Groups[j].When) })
	c.Took = time.Since(t0).Round(time.Millisecond).String()
	return c
}

func (g *calGroup) fill(offs, xs, ys []float64) {
	g.Stations = len(offs)
	if len(offs) == 0 {
		return
	}
	g.Median, g.P10, g.P90 = finite(median(offs)), finite(pct(offs, 10)), finite(pct(offs, 90))
	if len(xs) >= 3 {
		g.R = finite(pearson(xs, ys))
	}
}

func pearson(x, y []float64) float64 {
	var mx, my float64
	for i := range x {
		mx += x[i]
		my += y[i]
	}
	mx /= float64(len(x))
	my /= float64(len(y))
	var sxy, sxx, syy float64
	for i := range x {
		sxy += (x[i] - mx) * (y[i] - my)
		sxx += (x[i] - mx) * (x[i] - mx)
		syy += (y[i] - my) * (y[i] - my)
	}
	return sxy / math.Sqrt(sxx*syy)
}

// calibrationNow returns the cached estimate, starting a refresh when it
// is missing or old. The first call after a move returns nil.
func (s *linkSvc) calibrationNow(st *linkStation) *calibration {
	s.mu.Lock()
	c, busy := s.cal, s.calBusy
	if (c == nil || time.Since(c.Computed) > calMaxAge) && !busy {
		s.calBusy = true
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer cancel()
			nc := s.computeCalibration(ctx, st)
			s.mu.Lock()
			if s.st == st {
				s.cal = nc
			}
			s.calBusy = false
			s.mu.Unlock()
			s.log.Info("link calibration", "stations", len(nc.Stations), "groups", len(nc.Groups), "took", nc.Took, "errors", strings.Join(nc.Errors, "; "))
		}()
	}
	s.mu.Unlock()
	return c
}

// GET /api/link/calibration
func (s *linkSvc) handleCalibration(w http.ResponseWriter, r *http.Request) {
	st := s.needStation(w)
	if st == nil {
		return
	}
	c := s.calibrationNow(st)
	if c == nil {
		writeJSON(w, map[string]any{"computing": true})
		return
	}
	if r.URL.Query().Get("stations") == "dominant" {
		cc := *c
		cc.Stations = nil
		for _, x := range c.Stations {
			if x.Dominant {
				cc.Stations = append(cc.Stations, x)
			}
		}
		c = &cc
	}
	writeJSON(w, c)
}

// GET /api/link/signal?id=: one transmitter, path and predicted vs measured.
func (s *linkSvc) handleSignal(w http.ResponseWriter, r *http.Request) {
	st := s.needStation(w)
	if st == nil {
		return
	}
	var raw struct {
		fdbSignal
		Signal *fdbSignal `json:"signal"`
	}
	if err := s.getJSON(r.Context(), s.cfg.ScannerURL+"/api/freqdb/signal?id="+url.QueryEscape(r.URL.Query().Get("id")), &raw); err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	sig := raw.fdbSignal
	if raw.Signal != nil {
		sig = *raw.Signal
	}
	if !sig.HasLoc {
		writeJSON(w, map[string]any{"status": "unknown", "reason": "no transmitter location in the database"})
		return
	}
	p, pred := s.txPath(r.Context(), st, sig, true)
	out := map[string]any{"path": p, "predicted_dbm": pred, "erp_kw": sig.ERPkW, "haat_m": sig.HAATm, "model": terrainNote, "callsign": sig.Callsign, "name": sig.Name,
		"predicted_note": "Into a 0 dBi antenna at the station: ERP + 2.15 dB (dipole to isotropic) − free-space loss − terrain diffraction."}
	c := s.calibrationNow(st)
	if c == nil {
		out["calibration"] = "computing"
	} else {
		type meas struct {
			calPoint
			Group    calGroup `json:"group_info"`
			Expected *float64 `json:"expected_db,omitempty"` // predicted + the group's median offset
			Resid    *float64 `json:"residual_db,omitempty"`
		}
		groups := map[string]calGroup{}
		for _, g := range c.Groups {
			groups[g.ID] = g
		}
		var ms []meas
		for _, pt := range c.Points[sig.ID] {
			m := meas{calPoint: pt, Group: groups[pt.Group]}
			if pred != nil && m.Group.Median != nil {
				e := r1(*pred + *m.Group.Median)
				d := r1(pt.Measured - e)
				m.Expected, m.Resid = &e, &d
			}
			ms = append(ms, m)
		}
		// A station that is not dominant still gets the surveys' reading of its channel, flagged.
		if len(ms) == 0 {
			for _, sv := range c.Surveys {
				if sig.FreqHz < sv.StartHz || sig.FreqHz > sv.StopHz {
					continue
				}
				half, guard := channelFor(sig.Category)
				if lvl, snr, ok := sv.levelAt(sig.FreqHz, half, guard); ok {
					ms = append(ms, meas{calPoint: calPoint{Group: "survey:" + sv.ID, Measured: r1(lvl), SNR: r1(snr)}, Group: groups["survey:"+sv.ID]})
				}
			}
			dom := false
			for _, x := range c.Stations {
				if x.ID == sig.ID {
					dom = x.Dominant
				}
			}
			if !dom && len(ms) > 0 {
				out["shared_channel"] = "Another station on this channel is predicted stronger here, so the reading is not this one alone."
			}
		}
		out["measured"], out["calibration_computed"] = ms, c.Computed
	}
	if sig.Heard != nil {
		out["heard"] = sig.Heard
	}
	writeJSON(w, out)
}
