// Command rfpath compares what the station hears with what terrain and
// Fresnel-zone physics say it should hear, and uses the same terrain to
// forecast satellite reception.
//
//	rfpath stations -survey <id>   FM/NOAA: predicted vs measured, per station
//	rfpath horizon                 terrain horizon mask around the station
//	rfpath iss [-hours 48]         ISS SSTV link budget for each pass
//
// Inputs come from the running services (scanner frequency DB, recorder
// surveys and observer, sat-tracker passes via the console); terrain comes
// from the public AWS Terrain Tiles, cached under -cache.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/sworrl/spectranode/internal/rfpath"
	"github.com/sworrl/spectranode/internal/terrain"
)

var (
	scannerURL  = flag.String("scanner", "http://127.0.0.1:8083", "scanner (frequency database)")
	recorderURL = flag.String("recorder", "http://127.0.0.1:8081", "pass recorder (surveys, observer)")
	consoleURL  = flag.String("console", "http://127.0.0.1:8090", "console (sat-tracker proxy)")
	cacheDir    = flag.String("cache", "/var/cache/spectranode/terrain", "terrain tile cache")
	rxAGL       = flag.Float64("rx-agl", 3, "receive antenna height above ground, m")
	jsonOut     = flag.String("json", "", "also write the full result as JSON here")
)

func main() {
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: rfpath [flags] stations -survey ID | horizon | iss")
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() == 0 {
		flag.Usage()
		os.Exit(2)
	}
	ctx := context.Background()
	dem := terrain.New(*cacheDir)
	obs, err := observer()
	if err != nil {
		fail(err)
	}
	rxGround, err := dem.Elevation(ctx, obs.Lat, obs.Lon)
	if err != nil {
		fail(err)
	}
	st := station{obs, rxGround + *rxAGL, rxGround}
	switch flag.Arg(0) {
	case "stations":
		err = cmdStations(ctx, dem, st, flag.Args()[1:])
	case "horizon":
		err = cmdHorizon(ctx, dem, st)
	case "iss":
		err = cmdISS(ctx, dem, st, flag.Args()[1:])
	default:
		flag.Usage()
		os.Exit(2)
	}
	if err != nil {
		fail(err)
	}
}

type station struct {
	pos      rfpath.Point
	eyeAMSL  float64
	groundAM float64
}

func fail(err error) { fmt.Fprintln(os.Stderr, "rfpath:", err); os.Exit(1) }

func getJSON(u string, v any) error {
	resp, err := (&http.Client{Timeout: 60 * time.Second}).Get(u)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		return fmt.Errorf("%s: %s %s", u, resp.Status, strings.TrimSpace(string(b)))
	}
	return json.NewDecoder(resp.Body).Decode(v)
}

func observer() (rfpath.Point, error) {
	var s struct {
		Observer struct{ Lat, Lon float64 } `json:"observer"`
	}
	if err := getJSON(*recorderURL+"/api/status", &s); err != nil {
		return rfpath.Point{}, err
	}
	if s.Observer.Lat == 0 && s.Observer.Lon == 0 {
		return rfpath.Point{}, fmt.Errorf("recorder has no station position")
	}
	return rfpath.Point{Lat: s.Observer.Lat, Lon: s.Observer.Lon}, nil
}

func writeJSON(v any) {
	if *jsonOut == "" {
		return
	}
	b, _ := json.MarshalIndent(v, "", "  ")
	if err := os.WriteFile(*jsonOut, b, 0o644); err != nil {
		fmt.Fprintln(os.Stderr, "rfpath:", err)
	}
}

// ---------------------------------------------------------------- stations

type survey struct {
	ID     string    `json:"id"`
	Label  string    `json:"label"`
	StepHz int64     `json:"step_hz"`
	Freqs  []int64   `json:"freqs"`
	Mean   []float64 `json:"mean"`
	Max    []float64 `json:"max"`
}

// snrAt is the strongest averaged bin within ±halfHz of f, above the median
// floor of the surrounding ±1 MHz (excluding ±guardHz around f).
func (s survey) snrAt(f, halfHz, guardHz int64) (snr, level float64, ok bool) {
	i := sort.Search(len(s.Freqs), func(i int) bool { return s.Freqs[i] >= f-1_000_000 })
	var floor []float64
	level = math.Inf(-1)
	for ; i < len(s.Freqs) && s.Freqs[i] <= f+1_000_000; i++ {
		d := s.Freqs[i] - f
		if d < 0 {
			d = -d
		}
		if d <= halfHz {
			level = math.Max(level, s.Mean[i])
		} else if d > guardHz {
			floor = append(floor, s.Mean[i])
		}
	}
	if math.IsInf(level, -1) || len(floor) < 5 {
		return 0, 0, false
	}
	sort.Float64s(floor)
	return level - floor[len(floor)/2], level, true
}

type dbSignal struct {
	ID       string  `json:"id"`
	FreqHz   int64   `json:"freq_hz"`
	Category string  `json:"category"`
	Callsign string  `json:"callsign"`
	Name     string  `json:"name"`
	City     string  `json:"city"`
	State    string  `json:"state"`
	Lat      float64 `json:"lat"`
	Lon      float64 `json:"lon"`
	ERPkW    float64 `json:"erp_kw"`
	HAATm    float64 `json:"haat_m"`
	DistKm   float64 `json:"dist_km"`
	Heard    *struct {
		Heard     int     `json:"heard"` // times heard
		BestSNR   float64 `json:"best_snr_db"`
		LastSNR   float64 `json:"last_snr_db"`
		LastHeard string  `json:"last_heard"`
	} `json:"heard"`
}

type stationResult struct {
	dbSignal
	Path       rfpath.Result     `json:"path"`
	PredDBm    float64           `json:"predicted_dbm"`   // into an isotropic antenna at the station
	MeasSNR    *float64          `json:"measured_snr_db"` // from the survey
	MeasLevel  *float64          `json:"measured_level_db"`
	Residual   *float64          `json:"residual_db"` // measured − predicted − calibration
	Dominant   bool              `json:"dominant"`    // strongest predicted on its channel
	ScannerSNR *float64          `json:"scanner_best_snr_db,omitempty"`
	ITM        *rfpath.ITMResult `json:"itm,omitempty"`
	dyPred     float64           // Deygout prediction: picks the dominant station on a channel for both models
}

func cmdStations(ctx context.Context, dem *terrain.DEM, st station, args []string) error {
	fs := flag.NewFlagSet("stations", flag.ExitOnError)
	surveyID := fs.String("survey", "", "recorder survey id to measure against")
	cats := fs.String("cats", "broadcast_fm,nwr", "frequency DB categories")
	radius := fs.Float64("radius", 160, "km")
	model := fs.String("model", "deygout", "path loss model: deygout (free space + Deygout knife edges) or itm (Longley–Rice)")
	fs.Parse(args)

	var sv survey
	if *surveyID != "" {
		if err := getJSON(*recorderURL+"/api/surveys/"+url.PathEscape(*surveyID), &sv); err != nil {
			return err
		}
	}
	var sigs []dbSignal
	q := url.Values{"cat": {*cats}, "radius_km": {fmt.Sprint(*radius)}, "limit": {"2000"}}
	if err := getJSON(*scannerURL+"/api/freqdb/search?"+q.Encode(), &sigs); err != nil {
		return err
	}

	var out []stationResult
	for _, s := range sigs {
		if s.ERPkW <= 0 || (s.Lat == 0 && s.Lon == 0) {
			continue
		}
		tx := rfpath.Point{Lat: s.Lat, Lon: s.Lon}
		prof, err := rfpath.TerrainProfile(ctx, dem, tx, st.pos, 0.09)
		if err != nil {
			return err
		}
		txAMSL := prof.ElevM[0] + math.Max(s.HAATm, 10)
		if base, ok := rfpath.HAATBase(prof); ok && s.HAATm > 0 {
			txAMSL = math.Max(base+s.HAATm, prof.ElevM[0]+10)
		}
		r := rfpath.Analyse(prof, txAMSL, st.eyeAMSL, float64(s.FreqHz))
		r.BearingDeg = rfpath.BearingDeg(st.pos, tx)
		erpDBm := 10*math.Log10(s.ERPkW*1e6) + 2.15 // ERP is relative to a dipole
		res := stationResult{dbSignal: s, Path: r, PredDBm: erpDBm - r.FSPLdB - r.DiffractionDB}
		res.dyPred = res.PredDBm
		if *model == "itm" {
			im, err := rfpath.ITMPath(prof, txAMSL, st.eyeAMSL, float64(s.FreqHz), rfpath.DefaultITM())
			if err != nil {
				continue
			}
			res.ITM = &im
			res.PredDBm = erpDBm - im.LossDB
		}
		if s.Heard != nil && s.Heard.BestSNR != 0 {
			v := s.Heard.BestSNR
			res.ScannerSNR = &v
		}
		out = append(out, res)
	}
	// Only the strongest predicted station on a channel can be compared.
	best := map[int64]int{}
	for i, r := range out {
		if j, ok := best[r.FreqHz]; !ok || r.dyPred > out[j].dyPred {
			best[r.FreqHz] = i
		}
	}
	for _, i := range best {
		out[i].Dominant = true
	}
	if sv.ID != "" {
		for i := range out {
			half, guard := int64(60_000), int64(150_000)
			if out[i].Category == "nwr" {
				half, guard = 6_000, 15_000
			}
			if snr, lvl, ok := sv.snrAt(out[i].FreqHz, half, guard); ok {
				out[i].MeasSNR, out[i].MeasLevel = &snr, &lvl
			}
		}
	}
	// Calibration: the station's antenna, window, cable and the dongle's dB
	// scale lumped into one offset, fitted on clearly heard dominant stations.
	var offs []float64
	for _, r := range out {
		if r.Dominant && r.MeasSNR != nil && *r.MeasSNR >= 8 {
			offs = append(offs, *r.MeasLevel-r.PredDBm)
		}
	}
	cal := math.NaN()
	if len(offs) > 0 {
		sort.Float64s(offs)
		cal = offs[len(offs)/2]
		for i := range out {
			if out[i].Dominant && out[i].MeasLevel != nil && *out[i].MeasSNR >= 8 {
				v := *out[i].MeasLevel - out[i].PredDBm - cal
				out[i].Residual = &v
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].PredDBm > out[j].PredDBm })

	fmt.Printf("Station %.4f, %.4f, ground %.0f m, antenna %.0f m AMSL; survey %q (%s)\n", st.pos.Lat, st.pos.Lon, st.groundAM, st.eyeAMSL, sv.Label, sv.ID)
	fmt.Printf("%-9s %-8s %-18s %6s %5s %6s %6s %6s %6s %7s %7s %7s\n", "call", "MHz", "city", "km", "brg", "ERPkW", "LOS", "Fres", "diff", "pred", "meas", "resid")
	for _, r := range out {
		if !r.Dominant {
			continue
		}
		meas, resid := "   —", "   —"
		if r.MeasSNR != nil {
			meas = fmt.Sprintf("%5.1f", *r.MeasSNR)
		}
		if r.Residual != nil {
			resid = fmt.Sprintf("%+5.1f", *r.Residual)
		}
		los := "blocked"
		if r.Path.LineOfSight {
			los = "clear"
		}
		fmt.Printf("%-9s %-8.3f %-18.18s %6.1f %5.0f %6.2f %6s %6.2f %6.1f %7.1f %7s %7s\n",
			r.Callsign, float64(r.FreqHz)/1e6, strings.TrimSpace(r.City+" "+r.State), r.Path.DistKm, r.Path.BearingDeg, r.ERPkW,
			los, r.Path.MinClearance, r.Path.DiffractionDB, r.PredDBm, meas, resid)
	}
	summarise(out, cal)
	writeJSON(map[string]any{"station": st.pos, "eye_amsl_m": st.eyeAMSL, "survey": sv.ID, "calibration_db": cal, "stations": out})
	return nil
}

func summarise(out []stationResult, cal float64) {
	var xs, ys []float64
	var res []float64
	missed := 0
	for _, r := range out {
		if !r.Dominant || r.MeasSNR == nil {
			continue
		}
		if *r.MeasSNR >= 8 {
			xs = append(xs, r.PredDBm)
			ys = append(ys, *r.MeasLevel)
			res = append(res, *r.Residual)
		} else if !math.IsNaN(cal) && r.PredDBm+cal > -999 {
			missed++
		}
	}
	fmt.Printf("\n%d dominant stations measured clearly (≥ 8 dB over the floor)\n", len(xs))
	if len(xs) < 3 {
		return
	}
	fmt.Printf("calibration (measured dB − predicted dBm), median: %.1f dB\n", cal)
	fmt.Printf("correlation predicted vs measured: r = %.2f\n", pearson(xs, ys))
	sort.Float64s(res)
	fmt.Printf("residual spread: median %+.1f, 10–90%% %+.1f … %+.1f dB\n", res[len(res)/2], res[len(res)/10], res[len(res)*9/10])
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

// ---------------------------------------------------------------- horizon

func cmdHorizon(ctx context.Context, dem *terrain.DEM, st station) error {
	hz, err := rfpath.TerrainHorizon(ctx, dem, st.pos, st.eyeAMSL, 60)
	if err != nil {
		return err
	}
	fmt.Printf("Terrain horizon from %.4f, %.4f (antenna %.0f m AMSL)\n", st.pos.Lat, st.pos.Lon, st.eyeAMSL)
	for az := 0; az < 360; az += 15 {
		fmt.Printf("%3d° %-3s  %5.1f°  ridge %5.1f km\n", az, compass(float64(az)), hz.ElDeg[az], hz.DistKm[az])
	}
	writeJSON(map[string]any{"station": st.pos, "eye_amsl_m": st.eyeAMSL, "horizon": hz})
	return nil
}

func compass(az float64) string {
	return []string{"N", "NNE", "NE", "ENE", "E", "ESE", "SE", "SSE", "S", "SSW", "SW", "WSW", "W", "WNW", "NW", "NNW"}[int(math.Round(az/22.5))%16]
}

// ---------------------------------------------------------------- ISS

type passSample struct {
	T       time.Time `json:"t"`
	Az      float64   `json:"az"`
	El      float64   `json:"el"`
	RangeKm float64   `json:"range_km"`
	RR      float64   `json:"range_rate_kms"`
}

type issSample struct {
	T         time.Time `json:"t"`
	Az, El    float64
	RangeKm   float64 `json:"range_km"`
	TerrainDB float64 `json:"terrain_db"`
	AntDB     float64 `json:"antenna_dbi"`
	RxDBm     float64 `json:"rx_dbm"`
	CNR64     float64 `json:"cnr_64k_db"` // in the recorder's current 64 kHz channel
	CNR16     float64 `json:"cnr_16k_db"` // with Doppler tracking and a 16 kHz channel
	Horizon   float64 `json:"horizon_el"`
}

func cmdISS(ctx context.Context, dem *terrain.DEM, st station, args []string) error {
	fs := flag.NewFlagSet("iss", flag.ExitOnError)
	hours := fs.Float64("hours", 48, "passes in the next N hours")
	txW := fs.Float64("tx-w", 10, "ISS transmit power, W (ARISS 2026 SSTV events: 10 W)")
	txGain := fs.Float64("tx-gain", 0, "ISS antenna gain toward us, dBi")
	nf := fs.Float64("nf", 6, "receiver noise figure incl. cable, dB")
	indoor := fs.Float64("indoor", 6, "window / wall / RV body loss, dB")
	polar := fs.Float64("pol", 3, "average polarization mismatch, dB (linear whip vs a tumbling ISS)")
	ant := fs.String("ant", "vertical", "whip orientation: vertical | horizontal")
	fs.Parse(args)

	hz, err := rfpath.TerrainHorizon(ctx, dem, st.pos, st.eyeAMSL, 60)
	if err != nil {
		return err
	}
	var passes []struct {
		AOS, LOS time.Time
		MaxEl    float64 `json:"max_el_deg"`
	}
	if err := getJSON(fmt.Sprintf("%s/api/sats/25544/passes?hours=%g", *consoleURL, *hours), &passes); err != nil {
		return err
	}
	const f = 437.55e6
	eirp := 10*math.Log10(*txW*1000) + *txGain
	noise := func(bw float64) float64 { return -174 + 10*math.Log10(bw) + *nf }
	gain := func(el float64) float64 {
		e := el * math.Pi / 180
		var g float64
		if *ant == "horizontal" {
			g = (1 + math.Sin(e)*math.Sin(e)) / 2 // averaged over the unknown axis direction
		} else {
			g = math.Cos(e) * math.Cos(e) // short vertical: null overhead
		}
		return -2 + 10*math.Log10(math.Max(g, 0.003)) // short, no ground plane: ≈ −2 dBi peak
	}
	fmt.Printf("ISS SSTV 437.550 MHz: EIRP %.1f dBm (%.0f W), NF %.0f dB, indoor %.0f dB, polarization %.0f dB, whip %s\n",
		eirp, *txW, *nf, *indoor, *polar, *ant)
	fmt.Printf("noise floor: %.1f dBm in 64 kHz (recorder now), %.1f dBm in 16 kHz (Doppler-tracked)\n", noise(64e3), noise(16e3))
	fmt.Println("CNR needed by Robot 36 over FM: ≈ 12 dB clean, 8 dB noisy, < 6 dB nothing usable")
	type passOut struct {
		AOS, LOS             time.Time
		MaxEl                float64
		PeakCNR64, PeakCNR16 float64
		Min12_64, Min8_64    float64
		Min12_16, Min8_16    float64
		Samples              []issSample
	}
	var outs []passOut
	for _, p := range passes {
		var d struct{ Samples []passSample }
		if err := getJSON(fmt.Sprintf("%s/api/sats/25544/pass?aos=%s", *consoleURL, url.QueryEscape(p.AOS.Format(time.RFC3339))), &d); err != nil {
			return err
		}
		po := passOut{AOS: p.AOS, LOS: p.LOS, MaxEl: p.MaxEl, PeakCNR64: math.Inf(-1), PeakCNR16: math.Inf(-1)}
		for i, s := range d.Samples {
			az := int(math.Round(s.Az)) % 360
			terr := 0.0
			if s.El < hz.ElDeg[az]+5 { // within reach of the ridge's Fresnel zone
				terr = rfpath.SatEdgeLoss(s.El, hz.ElDeg[az], hz.DistKm[az], f)
			}
			rx := eirp - rfpath.FSPL(f, s.RangeKm) - terr + gain(s.El) - *indoor - *polar
			smp := issSample{T: s.T, Az: s.Az, El: s.El, RangeKm: s.RangeKm, TerrainDB: terr, AntDB: gain(s.El), RxDBm: rx,
				CNR64: rx - noise(64e3), CNR16: rx - noise(16e3), Horizon: hz.ElDeg[az]}
			po.Samples = append(po.Samples, smp)
			po.PeakCNR64 = math.Max(po.PeakCNR64, smp.CNR64)
			po.PeakCNR16 = math.Max(po.PeakCNR16, smp.CNR16)
			if i > 0 {
				dt := s.T.Sub(d.Samples[i-1].T).Minutes()
				for _, c := range []struct {
					v, thr float64
					acc    *float64
				}{{smp.CNR64, 12, &po.Min12_64}, {smp.CNR64, 8, &po.Min8_64}, {smp.CNR16, 12, &po.Min12_16}, {smp.CNR16, 8, &po.Min8_16}} {
					if c.v >= c.thr {
						*c.acc += dt
					}
				}
			}
		}
		outs = append(outs, po)
	}
	fmt.Printf("\n%-16s %5s %7s %7s | %-27s | %-27s\n", "pass (local)", "maxel", "pk64", "pk16", "64 kHz: min ≥12 / ≥8 → imgs", "16 kHz: min ≥12 / ≥8 → imgs")
	for _, p := range outs {
		// One 36 s image every ~2.6 min: usable minutes / 2.6 is the expected image count.
		fmt.Printf("%-16s %4.0f° %6.1f %7.1f | %5.1f / %5.1f → %4.1f clean %4.1f any | %5.1f / %5.1f → %4.1f clean %4.1f any\n",
			p.AOS.Local().Format("Jan 02 15:04"), p.MaxEl, p.PeakCNR64, p.PeakCNR16,
			p.Min12_64, p.Min8_64, p.Min12_64/2.6, p.Min8_64/2.6, p.Min12_16, p.Min8_16, p.Min12_16/2.6, p.Min8_16/2.6)
	}
	writeJSON(map[string]any{"station": st.pos, "horizon": hz, "eirp_dbm": eirp, "passes": outs})
	return nil
}
