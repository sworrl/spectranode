package main

// Longley–Rice (ITM) beside the default model. Measured on the station's
// own surveys (docs/research/signal-math.md): on the 23 Oct outdoor FM
// survey, measured − predicted spread 10–90% was 26.8 dB with free space +
// Deygout and 68.9 dB with ITM; on the WV FM survey 27.4 and 72.0 dB. The
// station's receive horizon is 2–8° up a nearby slope, outside the
// small-angle geometry ITM's horizon and effective-height terms assume, and
// ITM puts 32–47 dB too much loss on the 75–100 km Pittsburgh paths. So
// Deygout stays the default; ITM is shown next to it, selectable per path
// (model=itm), with its own warnings, and its spread is reported on every
// calibration group so the comparison keeps being made on new surveys.

import (
	"math"

	"github.com/sworrl/spectranode/internal/rfpath"
)

type itmOut struct {
	LossDB   float64   `json:"loss_db"`
	ExcessDB float64   `json:"excess_db"` // over free space
	Mode     string    `json:"mode"`
	DeltaHm  float64   `json:"delta_h_m"`
	HeM      []float64 `json:"effective_height_m"` // station, far end
	HznKm    []float64 `json:"horizon_km"`
	HznDeg   []float64 `json:"horizon_deg"`
	Warnings []string  `json:"warnings,omitempty"`
}

func newITMOut(r rfpath.ITMResult) *itmOut {
	o := &itmOut{LossDB: r1(r.LossDB), ExcessDB: r1(r.ExcessDB), Mode: r.Mode, DeltaHm: r1(r.DeltaHm),
		HeM: []float64{r1(r.HeM[0]), r1(r.HeM[1])}, HznKm: []float64{r2(r.HznKm[0]), r2(r.HznKm[1])},
		HznDeg: []float64{r2(r.ThetaHzn[0] * 180 / math.Pi), r2(r.ThetaHzn[1] * 180 / math.Pi)}}
	if r.Warnings&1 != 0 {
		o.Warnings = append(o.Warnings, "a horizon is more than 11° up: outside the model's small-angle geometry")
	}
	if r.Warnings&2 != 0 {
		o.Warnings = append(o.Warnings, "a horizon is far nearer or farther than smooth earth would put it (steep nearby terrain)")
	}
	if r.Warnings&4 != 0 {
		o.Warnings = append(o.Warnings, "path length outside 1–1000 km or too short for the height difference")
	}
	if r.Warnings&8 != 0 {
		o.Warnings = append(o.Warnings, "extreme variability percentages")
	}
	return o
}

// itmParams: continental temperate, average ground (ε 15, σ 0.005 S/m),
// N0 301, vertical polarization, broadcast variability at the medians.
func itmParams(freqHz float64) rfpath.ITMParams { return rfpath.DefaultITM() }

// calStats is one model's offset statistics for a calibration group.
type calStats struct {
	Stations int      `json:"stations"`
	Median   *float64 `json:"offset_median_db"`
	P10      *float64 `json:"offset_p10_db"`
	P90      *float64 `json:"offset_p90_db"`
	R        *float64 `json:"pearson_r,omitempty"`
}

func newCalStats(offs, xs, ys []float64) *calStats {
	c := &calStats{Stations: len(offs)}
	if len(offs) == 0 {
		return c
	}
	c.Median, c.P10, c.P90 = finite(median(offs)), finite(pct(offs, 10)), finite(pct(offs, 90))
	if len(xs) >= 3 {
		c.R = finite(pearson(xs, ys))
	}
	return c
}

// itmPred is a station's ITM prediction into a 0 dBi antenna.
func itmPred(cs *calStation) (float64, bool) {
	if cs.Path.ITM == nil || cs.ERPkW <= 0 {
		return 0, false
	}
	return predictedDBm(cs.ERPkW, cs.Path.ITM.LossDB), true
}
