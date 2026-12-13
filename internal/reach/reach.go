package reach

import (
	"context"
	"fmt"
	"math"

	"github.com/sworrl/spectranode/internal/terrain"
)

// THE PATH LOSS, as the FM radio's FmReach: Egli's empirical VHF/UHF
// formula (a plain-terrain fit that already carries more loss than free
// space) plus ~0.35 dB/km past the radio horizon; and with the real
// terrain, the worse of Egli and free space plus the terrain's diffraction
// loss. Diffraction in ITU-R P.526 is relative to free space, so adding it
// on top of Egli would count the same hill twice. It is meant to be right
// about "next valley over" versus "two ridges away", not to the decibel.
//
// The loss is reciprocal, so one figure serves both directions; what
// differs is power, antennas and receivers, which is why a repeater you
// hear fine can still be deaf to a 5 W handheld.

// Station describes the repeater end. Zero values mean "not in any source"
// and are replaced by the stated defaults.
type Station struct {
	Lat, Lon    float64
	FreqHz      float64 // the frequency the handheld listens on (repeater output)
	InputHz     float64 // what the handheld transmits on; 0 = FreqHz
	AntennaAGL  float64 // m above ground
	AntennaAMSL float64 // m above sea level
	ERPW        float64 // effective radiated power, W
	Approx      bool    // the listed position is approximate (city, not site)
}

// Budget is everything the link budget assumes. DefaultBudget states it.
type Budget struct {
	RepeaterERPdBm   float64 `json:"repeater_erp_dbm"`    // used when the source gives no ERP
	RepeaterRxGainDB float64 `json:"repeater_rx_gain_db"` // antenna gain less feedline and duplexer loss
	RepeaterSensDBm  float64 `json:"repeater_sens_dbm"`   // 12 dB SINAD
	RepeaterAGLm     float64 `json:"repeater_agl_m"`      // used when the source gives no height
	HandheldTxDBm    float64 `json:"handheld_tx_dbm"`
	HandheldGainDBi  float64 `json:"handheld_gain_dbi"`
	HandheldSensDBm  float64 `json:"handheld_sens_dbm"` // 12 dB SINAD
	HandheldHeightM  float64 `json:"handheld_height_m"`
	LowPowerDBm      float64 `json:"low_power_dbm"` // the radio's low setting, for the power suggestion
}

// DefaultBudget: a typical amateur repeater and a Baofeng UV-5R on high
// power with its stock rubber duck, held at head height.
//
//   - Repeater: 50 W into a 6 dBi collinear through ~3 dB of feedline and
//     duplexer = 50 dBm ERP-ish; the same antenna and losses on receive
//     (+3 dB); receiver 0.25 µV for 12 dB SINAD (−119 dBm). 30 m above
//     ground when no source gives the height (the FM radio's default HAAT).
//   - UV-5R: 5 W high (37 dBm), 1 W low (30 dBm), stock antenna −3 dBi,
//     sensitivity 0.2 µV (−121 dBm, the published spec), 1.5 m above ground.
//
// None of it has been calibrated against readings on this radio; the
// margins are a ranking, not a promise.
func DefaultBudget() Budget {
	return Budget{RepeaterERPdBm: 50, RepeaterRxGainDB: 3, RepeaterSensDBm: -119, RepeaterAGLm: 30,
		HandheldTxDBm: 37, HandheldGainDBi: -3, HandheldSensDBm: -121, HandheldHeightM: HandheldHeightM, LowPowerDBm: 30}
}

// Margins below these are "marginal" and "unlikely". Ten dB of fade margin
// is the usual allowance for a handheld moving about; zero is the 12 dB
// SINAD point itself.
const (
	LikelyDB   = 10.0
	MarginalDB = 0.0
)

// Result is one repeater assessed from one position.
type Result struct {
	Status string `json:"status"` // "known" or "unknown"
	Reason string `json:"reason,omitempty"`

	DistKm      float64 `json:"dist_km"`
	FreqMHz     float64 `json:"freq_mhz"`
	Terrain     string  `json:"terrain,omitempty"` // clear path / clear enough / grazing the ridge / behind a ridge
	Blocked     bool    `json:"blocked"`
	WorstPct    float64 `json:"worst_fresnel_pct"` // clearance at the worst point, % of the first zone
	WorstKm     float64 `json:"worst_at_km"`       // from the handheld
	WorstGround float64 `json:"worst_ground_m"`
	WorstSight  float64 `json:"worst_sight_m"`

	DiffractionV  float64 `json:"diffraction_v"`
	DiffractionDB float64 `json:"diffraction_db"`
	FreeSpaceDB   float64 `json:"free_space_db"`
	EgliDB        float64 `json:"egli_db"`
	PathLossDB    float64 `json:"path_loss_db"`
	LossModel     string  `json:"loss_model"` // which of the two set the loss

	RepeaterAntennaM float64 `json:"repeater_antenna_amsl_m"`
	RepeaterHAATm    float64 `json:"repeater_haat_m"` // on this radial, from the DEM
	HandheldAntennaM float64 `json:"handheld_antenna_amsl_m"`

	DownDBm      float64 `json:"down_dbm"`       // repeater → handheld at the handheld's receiver
	DownMarginDB float64 `json:"down_margin_db"` // can I hear it
	UpDBm        float64 `json:"up_dbm"`         // handheld → repeater at the repeater's receiver
	UpMarginDB   float64 `json:"up_margin_db"`   // can it hear me
	Hear         string  `json:"hear"`           // likely / marginal / unlikely
	Talk         string  `json:"talk"`
	Verdict      string  `json:"verdict"`      // the worse of the two
	LowPowerOK   bool    `json:"low_power_ok"` // talk-in still ≥ LikelyDB on low power

	Assumptions []string `json:"assumptions,omitempty"`
}

// Unknown is the honest answer when the terrain cannot be had.
func Unknown(distKm float64, why string) Result {
	return Result{Status: "unknown", Reason: why, DistKm: math.Round(distKm*10) / 10, Verdict: "unknown", Hear: "unknown", Talk: "unknown"}
}

func verdict(m float64) string {
	switch {
	case m >= LikelyDB:
		return "likely"
	case m >= MarginalDB:
		return "marginal"
	}
	return "unlikely"
}

// HorizonKm is the radio horizon for two antenna heights, 4/3 earth.
func HorizonKm(txM, rxM float64) float64 { return 4.12 * (math.Sqrt(txM) + math.Sqrt(rxM)) }

// EgliDB is Egli's median path loss: 20 log f + 40 log d − 20 log hb +
// 76.3 − 10 log hm (f MHz, d km, h m; hm < 10 m), plus 0.35 dB per km
// beyond the radio horizon, as FmReach does.
func EgliDB(fMHz, dKm, hbM, hmM float64) float64 {
	d := max(dKm, 0.5)
	hb := max(hbM, 10)
	l := 20*math.Log10(fMHz) + 40*math.Log10(d) - 20*math.Log10(hb) + 76.3 - 10*math.Log10(hmM)
	if h := HorizonKm(hb, hmM); d > h {
		l += 0.35 * (d - h)
	}
	return l
}

// FreeSpaceDB is 32.45 + 20 log f(MHz) + 20 log d(km).
func FreeSpaceDB(fMHz, dKm float64) float64 {
	return 32.45 + 20*math.Log10(fMHz) + 20*math.Log10(max(dKm, 0.001))
}

// Assess builds the path from the handheld at (lat, lon) to the repeater
// over real terrain and runs the budget both ways.
func Assess(ctx context.Context, e terrain.Elevator, lat, lon float64, st Station, b Budget) Result {
	totalM := terrain.HaversineM(lat, lon, st.Lat, st.Lon)
	if totalM < 50 {
		return Unknown(totalM/1000, "within 50 m of the listed repeater position")
	}
	s, err := terrain.Profile(ctx, e, lat, lon, st.Lat, st.Lon, SamplesFor(totalM))
	if err != nil {
		return Unknown(totalM/1000, "no elevation data for this path: "+err.Error())
	}
	return Evaluate(s, st, b)
}

// Evaluate is Assess on samples already in hand (handheld first).
func Evaluate(s []terrain.Sample, st Station, b Budget) Result {
	var as []string
	agl := st.AntennaAGL
	if agl <= 0 && st.AntennaAMSL <= 0 {
		agl = b.RepeaterAGLm
		as = append(as, fmt.Sprintf("repeater antenna %.0f m above ground (no height in any source)", agl))
	}
	txAnt, how := AntennaAMSL(s[len(s)-1].GroundM, st.AntennaAMSL, agl)
	if how == "ground + AGL" && st.AntennaAMSL > 0 {
		as = append(as, fmt.Sprintf("source AMSL %.0f m disagrees with the DEM ground %.0f m; used ground + %.0f m", st.AntennaAMSL, s[len(s)-1].GroundM, agl))
	}
	rxAnt := s[0].GroundM + b.HandheldHeightM
	p := Build(s, rxAnt, txAnt, st.FreqHz)
	r := Result{Status: "known", DistKm: p.DistanceKm(), FreqMHz: st.FreqHz / 1e6, Terrain: p.Verdict(), Blocked: p.Blocked(),
		RepeaterAntennaM: txAnt, HandheldAntennaM: rxAnt}
	if w, ok := p.Worst(); ok {
		r.WorstPct, r.WorstKm, r.WorstGround, r.WorstSight = w.FresnelFraction()*100, w.DistM/1000, w.GroundM, w.SightM
	}
	r.DiffractionV, r.DiffractionDB = p.Diffraction()
	if math.IsInf(r.DiffractionV, 0) {
		r.DiffractionV = 0
	}

	// Egli wants the base station's effective height. Over a long enough
	// radial that is its HAAT on this path, measured from the DEM (mean
	// ground 3–16 km out, the FCC's definition); on a short path, its
	// height above its own ground.
	r.RepeaterHAATm = txAnt - p.TxGroundM
	var sum float64
	var n int
	total := s[len(s)-1].DistM
	for _, q := range s {
		if fromTx := total - q.DistM; fromTx >= 3000 && fromTx <= 16000 {
			sum += q.GroundM
			n++
		}
	}
	if n > 0 {
		r.RepeaterHAATm = txAnt - sum/float64(n)
	}

	f := st.FreqHz / 1e6
	r.EgliDB = EgliDB(f, r.DistKm, r.RepeaterHAATm, b.HandheldHeightM)
	r.FreeSpaceDB = FreeSpaceDB(f, r.DistKm)
	r.PathLossDB, r.LossModel = r.EgliDB, "egli"
	if fs := r.FreeSpaceDB + r.DiffractionDB; fs > r.PathLossDB {
		r.PathLossDB, r.LossModel = fs, "free space + diffraction"
	}
	// The uplink is on the input frequency: a few MHz off, so the loss is
	// scaled by 20 log of the frequency ratio (both models go as 20 log f).
	upLoss := r.PathLossDB
	if st.InputHz > 0 {
		upLoss += 20 * math.Log10(st.InputHz/st.FreqHz)
	}

	erp := b.RepeaterERPdBm
	if st.ERPW > 0 {
		erp = 10 * math.Log10(st.ERPW*1000)
	} else {
		as = append(as, fmt.Sprintf("repeater %.0f dBm ERP (no power in any source)", erp))
	}
	r.DownDBm = erp - r.PathLossDB + b.HandheldGainDBi
	r.DownMarginDB = r.DownDBm - b.HandheldSensDBm
	r.UpDBm = b.HandheldTxDBm + b.HandheldGainDBi - upLoss + b.RepeaterRxGainDB
	r.UpMarginDB = r.UpDBm - b.RepeaterSensDBm
	r.Hear, r.Talk = verdict(r.DownMarginDB), verdict(r.UpMarginDB)
	r.Verdict = verdict(min(r.DownMarginDB, r.UpMarginDB))
	r.LowPowerOK = r.UpMarginDB-(b.HandheldTxDBm-b.LowPowerDBm) >= LikelyDB
	if st.Approx {
		as = append(as, "repeater position is approximate in its source (often the city, not the site): the terrain is to the listed point")
	}
	r.Assumptions = as
	r.round()
	return r
}

func (r *Result) round() {
	for _, p := range []*float64{&r.DistKm, &r.WorstPct, &r.WorstKm, &r.WorstGround, &r.WorstSight, &r.DiffractionDB, &r.FreeSpaceDB,
		&r.EgliDB, &r.PathLossDB, &r.RepeaterAntennaM, &r.RepeaterHAATm, &r.HandheldAntennaM, &r.DownDBm, &r.DownMarginDB, &r.UpDBm, &r.UpMarginDB} {
		*p = math.Round(*p*10) / 10
	}
	r.DiffractionV = math.Round(r.DiffractionV*100) / 100
}

// PathProfile returns the geometry for drawing (the FM radio's profile
// view): the same samples Assess uses.
func PathProfile(ctx context.Context, e terrain.Elevator, lat, lon float64, st Station, b Budget) (Profile, Result, error) {
	totalM := terrain.HaversineM(lat, lon, st.Lat, st.Lon)
	if totalM < 50 {
		return Profile{}, Unknown(totalM/1000, "within 50 m of the listed repeater position"), nil
	}
	s, err := terrain.Profile(ctx, e, lat, lon, st.Lat, st.Lon, SamplesFor(totalM))
	if err != nil {
		return Profile{}, Unknown(totalM/1000, "no elevation data for this path: "+err.Error()), err
	}
	r := Evaluate(s, st, b)
	agl := st.AntennaAGL
	if agl <= 0 && st.AntennaAMSL <= 0 {
		agl = b.RepeaterAGLm
	}
	txAnt, _ := AntennaAMSL(s[len(s)-1].GroundM, st.AntennaAMSL, agl)
	return Build(s, s[0].GroundM+b.HandheldHeightM, txAnt, st.FreqHz), r, nil
}
