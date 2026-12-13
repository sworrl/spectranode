package main

// Satellites against the station's skyline: when a pass is really clear
// of the terrain (not just above 0°), what the ridge costs near the
// skyline, and a link budget where the downlink power is published.

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/sworrl/spectranode/internal/rfpath"
)

// downlinkModel is what is published about one downlink. EIRP is toward
// the station with the spacecraft antenna taken as 0 dBi unless the
// source gives an EIRP itself.
type downlinkModel struct {
	NORAD     int     `json:"norad"`
	Hz        int64   `json:"hz"`
	Kind      string  `json:"kind"` // sstv | fm | lrpt
	EIRPdBm   float64 `json:"eirp_dbm"`
	Known     bool    `json:"known"`
	Source    string  `json:"source"`
	SourceURL string  `json:"source_url,omitempty"`
	Note      string  `json:"note,omitempty"`
	NoiseBW   float64 `json:"noise_bw_hz"`
	BWNote    string  `json:"noise_bw_note"`
	Threshold float64 `json:"threshold_cn_db,omitempty"` // reference line; 0 = none drawn
}

var downlinkModels = []downlinkModel{
	{NORAD: 25544, Hz: 437_550_000, Kind: "sstv", EIRPdBm: 40, Known: true,
		Source: "ARISS, 2026-05-08 SSTV event: 10 W on 437.55 MHz, Robot 36", SourceURL: "https://www.ariss.org/press-releases/may-08th-2026",
		Note:    "Power is set per event: 25 W for earlier SSTV events, 5 W for the Fram2Ham test. ISS antenna taken as 0 dBi.",
		NoiseBW: 16_000, BWNote: "the recorder's Doppler-tracked SSTV channel (~16 kHz, cmd/iss-sstv/doppler.go)", Threshold: 10},
	{NORAD: 27607, Hz: 436_795_000, Kind: "fm", EIRPdBm: 24, Known: true,
		Source: "AMSAT-UK: 250 mW UHF transmitter into a quarter-wave", SourceURL: "https://amsat-uk.org/tag/so-50/page/2/",
		Note:    "Quarter-wave taken as 0 dBi. Only on while the repeater is in use.",
		NoiseBW: 64_000, BWNote: "the recorder's rtl_fm channel on 70 cm (64 kHz, covers Doppler without retuning)", Threshold: 10},
	{NORAD: 43017, Hz: 145_960_000, Kind: "fm", EIRPdBm: 26, Known: true,
		Source: "AMSAT ANS-330 (2017) Fox-1B fact sheet: 400 mW minimum", SourceURL: "https://mailman.amsat.org/hyperkitty/list/ans@amsat.org/thread/IC5M3ZJXRBCHEJAAIRUBS4I3AUHAKFLD",
		Note:    "Launch-era figure. The battery has degraded (daylight only since 2025), so the real output is likely lower.",
		NoiseBW: 48_000, BWNote: "the recorder's rtl_fm channel on 2 m (48 kHz)", Threshold: 10},
	{NORAD: 57166, Hz: 137_900_000, Kind: "lrpt", EIRPdBm: 33.2, Known: true,
		Source: "LRPT EIRP 3.2 to 8.0 dBW (Wikipedia, Low-rate picture transmission, from the LRPT specification); the low end is used", SourceURL: "https://en.wikipedia.org/wiki/Low-rate_picture_transmission",
		Note:    "Best case is 4.8 dB higher. C/N is in the 72 kBd symbol bandwidth, so it reads as Es/N0.",
		NoiseBW: 72_000, BWNote: "72 kBd symbol rate"},
	{NORAD: 59051, Hz: 137_900_000, Kind: "lrpt", EIRPdBm: 33.2, Known: true,
		Source: "LRPT EIRP 3.2 to 8.0 dBW (Wikipedia, Low-rate picture transmission, from the LRPT specification); the low end is used", SourceURL: "https://en.wikipedia.org/wiki/Low-rate_picture_transmission",
		Note:    "Best case is 4.8 dB higher. C/N is in the 72 kBd symbol bandwidth, so it reads as Es/N0.",
		NoiseBW: 72_000, BWNote: "72 kBd symbol rate"},
}

func modelFor(norad int, hz int64) (downlinkModel, bool) {
	for _, m := range downlinkModels {
		d := m.Hz - hz
		if d < 0 {
			d = -d
		}
		// Meteor moves between 137.100 and 137.900; same transmitter.
		if m.NORAD == norad && (d < 1000 || (m.Kind == "lrpt" && d <= 1_000_000)) {
			return m, true
		}
	}
	return downlinkModel{NORAD: norad, Hz: hz, Note: "No published downlink power found for this one: path loss only, relative to its best point."}, false
}

type tpSample struct {
	T       time.Time `json:"t"`
	Az      float64   `json:"az"`
	El      float64   `json:"el"`
	RangeKm float64   `json:"range_km"`
}

type tpPass struct {
	NORAD int    `json:"norad"`
	Name  string `json:"name"`
	Pass  struct {
		AOS   time.Time `json:"aos"`
		TCA   time.Time `json:"tca"`
		LOS   time.Time `json:"los"`
		MaxEl float64   `json:"max_el_deg"`
	} `json:"pass"`
	Downlinks []struct {
		Hz   int64  `json:"hz"`
		Mode string `json:"mode"`
	} `json:"downlinks"`
	Samples []tpSample `json:"samples"`
}

type skySample struct {
	T         time.Time `json:"t"`
	Az        float64   `json:"az"`
	El        float64   `json:"el"`
	RangeKm   float64   `json:"range_km"`
	HorizonEl float64   `json:"horizon_el"`
	RidgeKm   float64   `json:"ridge_km"`
	Clear     bool      `json:"clear"`
	Zones     *float64  `json:"zones"` // ray clearance over the ridge, in first-zone radii
	TerrainDB float64   `json:"terrain_db"`
	FSPLdB    float64   `json:"fspl_db"`
	AntDB     float64   `json:"antenna_dbi"`
	RxDBm     *float64  `json:"rx_dbm,omitempty"`
	CN        *float64  `json:"cn_db,omitempty"`
	RelDB     float64   `json:"rel_db"` // received level relative to the pass's best sample
}

type span struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
}

type passSummary struct {
	NORAD      int        `json:"norad"`
	Name       string     `json:"name"`
	FreqHz     int64      `json:"freq_hz"`
	AOS        time.Time  `json:"aos"`
	TCA        time.Time  `json:"tca"`
	LOS        time.Time  `json:"los"`
	MaxEl      float64    `json:"max_el_deg"`
	TerrainAOS *time.Time `json:"terrain_aos,omitempty"`
	TerrainLOS *time.Time `json:"terrain_los,omitempty"`
	GeoMin     float64    `json:"geometric_min"`
	ClearMin   float64    `json:"clear_min"` // minutes above the skyline
	Clear      []span     `json:"clear_spans"`
	NeverClear bool       `json:"never_clear,omitempty"`
	PeakCN     *float64   `json:"peak_cn_db,omitempty"`
	MinAbove   *float64   `json:"min_above_threshold,omitempty"`
	Known      bool       `json:"eirp_known"`
}

// whipGain is the station antenna: a short vertical whip, −2 dBi at the
// horizon, cos² toward zenith (null overhead), floored at −25 dB.
func whipGain(elDeg float64) float64 {
	c := math.Cos(elDeg * math.Pi / 180)
	return -2 + 10*math.Log10(math.Max(c*c, 0.003))
}

func noiseDBm(bw, nf float64) float64 { return -174 + 10*math.Log10(bw) + nf }

// skyPath runs the budget over a pass's samples.
func (s *linkSvc) skyPath(st *linkStation, p *tpPass, m downlinkModel, known bool) ([]skySample, passSummary) {
	f := float64(m.Hz)
	out := make([]skySample, 0, len(p.Samples))
	sum := passSummary{NORAD: p.NORAD, Name: p.Name, FreqHz: m.Hz, AOS: p.Pass.AOS, TCA: p.Pass.TCA, LOS: p.Pass.LOS, MaxEl: p.Pass.MaxEl, Known: known,
		GeoMin: r1(p.Pass.LOS.Sub(p.Pass.AOS).Minutes())}
	best := math.Inf(-1)
	for _, q := range p.Samples {
		hzEl, hzKm := st.Horizon.At(q.Az)
		e := rfpath.Sky(q.El, hzEl, hzKm, f)
		sm := skySample{T: q.T, Az: q.Az, El: q.El, RangeKm: q.RangeKm, HorizonEl: r2(hzEl), RidgeKm: hzKm, Clear: e.Clear,
			Zones: finite(e.Zones), TerrainDB: r1(e.LossDB), FSPLdB: r1(rfpath.FSPL(f, math.Max(q.RangeKm, 1))), AntDB: r1(whipGain(q.El))}
		rx := -sm.FSPLdB - e.LossDB + sm.AntDB - s.pol - s.extra
		if known {
			rx += m.EIRPdBm
			v, cn := r1(rx), r1(rx-noiseDBm(m.NoiseBW, s.nf))
			sm.RxDBm, sm.CN = &v, &cn
		}
		sm.RelDB = rx
		best = math.Max(best, rx)
		out = append(out, sm)
	}
	for i := range out {
		out[i].RelDB = r1(out[i].RelDB - best)
	}
	// Clear spans, with the crossings interpolated between samples.
	cross := func(a, b skySample) time.Time {
		ma, mb := a.El-a.HorizonEl, b.El-b.HorizonEl
		if ma == mb {
			return b.T
		}
		return a.T.Add(time.Duration(float64(b.T.Sub(a.T)) * ma / (ma - mb))).Round(time.Second)
	}
	var open *time.Time
	for i, q := range out {
		switch {
		case q.Clear && open == nil:
			t := q.T
			if i > 0 {
				t = cross(out[i-1], q)
			}
			open = &t
		case !q.Clear && open != nil:
			sum.Clear = append(sum.Clear, span{*open, cross(out[i-1], q)})
			open = nil
		}
	}
	if open != nil {
		sum.Clear = append(sum.Clear, span{*open, out[len(out)-1].T})
	}
	for _, c := range sum.Clear {
		sum.ClearMin += c.To.Sub(c.From).Minutes()
	}
	sum.ClearMin = r1(sum.ClearMin)
	if n := len(sum.Clear); n > 0 {
		a, b := sum.Clear[0].From, sum.Clear[n-1].To
		sum.TerrainAOS, sum.TerrainLOS = &a, &b
	} else {
		sum.NeverClear = true
	}
	if known {
		pk, above := math.Inf(-1), 0.0
		for i, q := range out {
			pk = math.Max(pk, *q.CN)
			if m.Threshold > 0 && i > 0 && *q.CN >= m.Threshold {
				above += q.T.Sub(out[i-1].T).Minutes()
			}
		}
		sum.PeakCN = finite(pk)
		if m.Threshold > 0 {
			sum.MinAbove = finite(above)
		}
	}
	return out, sum
}

func (s *linkSvc) fetchPass(ctx context.Context, norad int, aos string, step string) (*tpPass, error) {
	var p tpPass
	u := fmt.Sprintf("%s/api/sats/%d/pass?aos=%s&step=%s", s.cfg.SatsURL, norad, url.QueryEscape(aos), step)
	if err := s.getJSON(ctx, u, &p); err != nil {
		return nil, err
	}
	if len(p.Samples) == 0 {
		return nil, fmt.Errorf("sat-tracker returned no samples for that pass")
	}
	return &p, nil
}

func pickDownlink(p *tpPass, want int64) (downlinkModel, bool) {
	if want > 0 {
		return modelFor(p.NORAD, want)
	}
	for _, d := range p.Downlinks {
		if m, ok := modelFor(p.NORAD, d.Hz); ok {
			return m, true
		}
	}
	if len(p.Downlinks) > 0 {
		return modelFor(p.NORAD, p.Downlinks[0].Hz)
	}
	return downlinkModel{NORAD: p.NORAD}, false
}

type heardWindow struct {
	From      time.Time `json:"from"`
	To        time.Time `json:"to"`
	DropDB    float64   `json:"drop_db"`
	ClearPct  float64   `json:"clear_pct"`   // share of the window inside a terrain-clear span
	MeanCN    *float64  `json:"mean_cn_db"`  // predicted, over the window
	MeanRelDB float64   `json:"mean_rel_db"` // predicted level relative to the pass's best
	MinZones  *float64  `json:"min_zones,omitempty"`
}

// heard finds the recorder's FM-quieting windows for this pass.
func (s *linkSvc) heard(ctx context.Context, norad int, aos time.Time, smp []skySample, clear []span) (key string, out []heardWindow, err error) {
	var recs []struct {
		Key     string    `json:"key"`
		NORAD   int       `json:"norad"`
		AOS     time.Time `json:"aos"`
		Started time.Time `json:"started"`
		Heard   []struct {
			StartS float64 `json:"start_s"`
			EndS   float64 `json:"end_s"`
			DropDB float64 `json:"drop_db"`
		} `json:"heard"`
	}
	if err := s.getJSON(ctx, s.cfg.ISSURL+"/api/recordings", &recs); err != nil {
		return "", nil, err
	}
	for _, r := range recs {
		if r.NORAD != norad || math.Abs(r.AOS.Sub(aos).Seconds()) > 180 {
			continue
		}
		t0 := r.Started
		if t0.IsZero() {
			t0 = r.AOS
		}
		for _, h := range r.Heard {
			w := heardWindow{From: t0.Add(time.Duration(h.StartS * float64(time.Second))), To: t0.Add(time.Duration(h.EndS * float64(time.Second))), DropDB: h.DropDB}
			dur := w.To.Sub(w.From).Seconds()
			var in float64
			for _, c := range clear {
				a, b := maxT(w.From, c.From), minT(w.To, c.To)
				if b.After(a) {
					in += b.Sub(a).Seconds()
				}
			}
			if dur > 0 {
				w.ClearPct = r1(in / dur * 100)
			}
			var cn, rel float64
			var n int
			mz := math.Inf(1)
			for _, q := range smp {
				if !q.T.Before(w.From) && !q.T.After(w.To) {
					if q.CN != nil {
						cn += *q.CN
					}
					rel += q.RelDB
					n++
					if q.Zones != nil {
						mz = math.Min(mz, *q.Zones)
					}
				}
			}
			if n > 0 {
				if smp[0].CN != nil {
					w.MeanCN = finite(cn / float64(n))
				}
				w.MeanRelDB = r1(rel / float64(n))
				w.MinZones = finite(mz)
			}
			out = append(out, w)
		}
		return r.Key, out, nil
	}
	return "", nil, nil
}

func maxT(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}
func minT(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

// GET /api/link/pass?norad=&aos=RFC3339[&hz=]
func (s *linkSvc) handlePass(w http.ResponseWriter, r *http.Request) {
	st := s.needStation(w)
	if st == nil {
		return
	}
	if st.Horizon == nil {
		http.Error(w, "no terrain horizon: "+st.HorizonErr, http.StatusServiceUnavailable)
		return
	}
	norad, err := strconv.Atoi(r.URL.Query().Get("norad"))
	if err != nil {
		http.Error(w, "norad is required", http.StatusBadRequest)
		return
	}
	p, err := s.fetchPass(r.Context(), norad, r.URL.Query().Get("aos"), "5s")
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	hz, _ := strconv.ParseInt(r.URL.Query().Get("hz"), 10, 64)
	m, known := pickDownlink(p, hz)
	smp, sum := s.skyPath(st, p, m, known)
	out := map[string]any{"summary": sum, "samples": smp, "downlink": m,
		"receiver": map[string]any{"antenna": "short vertical whip: −2 dBi at the horizon, cos² toward zenith", "antenna_amsl_m": st.EyeAMSL,
			"noise_figure_db": s.nf, "polarization_db": s.pol, "other_loss_db": s.extra, "noise_dbm": finite(noiseDBm(math.Max(m.NoiseBW, 1), s.nf))},
		"model": "Terrain: the skyline ridge at this azimuth as one knife edge, first zone at the ridge r = √(λ·d), v = −√2·(clearance / r), J(v) per ITU-R P.526. Free-space loss on the slant range. No atmospheric or ionospheric loss (well under 1 dB at VHF/UHF above a few degrees).",
	}
	if key, hw, err := s.heard(r.Context(), norad, p.Pass.AOS, smp, sum.Clear); err != nil {
		out["heard_error"] = err.Error()
	} else if key != "" {
		out["recording"], out["heard"] = key, hw
	}
	writeJSON(w, out)
}

// GET /api/link/passes?hours=24: terrain-clear windows for every upcoming
// pass, for the pass list and anything that wants them (information only;
// the recorder schedules on its own).
func (s *linkSvc) handlePasses(w http.ResponseWriter, r *http.Request) {
	st := s.needStation(w)
	if st == nil {
		return
	}
	if st.Horizon == nil {
		http.Error(w, "no terrain horizon: "+st.HorizonErr, http.StatusServiceUnavailable)
		return
	}
	hours, ok := qfloat(r, "hours")
	if !ok || hours <= 0 || hours > 48 {
		hours = 24
	}
	var list []struct {
		NORAD int       `json:"norad"`
		AOS   time.Time `json:"aos"`
		LOS   time.Time `json:"los"`
	}
	if err := s.getJSON(r.Context(), fmt.Sprintf("%s/api/passes?hours=%g", s.cfg.SatsURL, hours), &list); err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	if len(list) > 150 {
		list = list[:150]
	}
	out := make([]passSummary, len(list))
	errs := make([]string, len(list))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for i, p := range list {
		key := fmt.Sprintf("%d@%d", p.NORAD, p.AOS.Unix())
		s.mu.Lock()
		c, ok := s.passes[key]
		s.mu.Unlock()
		if ok {
			out[i] = c
			continue
		}
		wg.Add(1)
		go func(i int, norad int, aos time.Time, key string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			tp, err := s.fetchPass(r.Context(), norad, aos.Format(time.RFC3339), "10s")
			if err != nil {
				errs[i] = err.Error()
				return
			}
			m, known := pickDownlink(tp, 0)
			_, sum := s.skyPath(st, tp, m, known)
			out[i] = sum
			s.mu.Lock()
			s.passes[key] = sum
			s.mu.Unlock()
		}(i, p.NORAD, p.AOS, key)
	}
	wg.Wait()
	res := out[:0]
	for i := range out {
		if errs[i] == "" && out[i].NORAD != 0 {
			res = append(res, out[i])
		}
	}
	writeJSON(w, res)
}
