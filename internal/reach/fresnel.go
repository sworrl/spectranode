// Package reach answers "will this repeater work from here, on this
// handheld": the terrain between the two antennas, then a link budget in
// both directions (can I hear it, can it hear me).
//
// It is a port of the FM radio's FmFresnel/FmReach (hione fmradio,
// com.caf.fmradio), kept faithful in the math and in its honesty rule:
//
// NOTHING HERE IS SYNTHESISED. With no elevation data for the path the
// answer is "unknown", never a straight-line guess, because a terrain plot
// invented from two points looks exactly as convincing as a real one and is
// worth nothing. A measured reading, when there ever is one, outranks all of
// this.
//
// The path: real elevations sampled along the great circle, the line of
// sight drawn with the 4/3-earth refraction allowance, and how much of the
// first Fresnel zone survives. The 60% rule is the convention: clearance
// below 0.6 of the first Fresnel radius starts costing signal, and ground
// that crosses the line itself is diffraction loss, taken as one Bullington
// equivalent knife edge (ITU-R P.526) rather than a sum over every hill —
// summing counts the same shadow several times and calls usable paths dead.
package reach

import (
	"math"

	"github.com/sworrl/spectranode/internal/rfpath"
	"github.com/sworrl/spectranode/internal/terrain"
)

const (
	cMps    = 299_792_458.0
	earthR  = 6_371_000.0
	kFactor = 4.0 / 3.0 // standard temperate-atmosphere refraction

	// HandheldHeightM is where a handheld's antenna is above the ground
	// its operator stands on.
	HandheldHeightM = 1.5
	// FresnelRule: clearance below this fraction of the first Fresnel
	// radius is where loss starts.
	FresnelRule = 0.6
)

// Point is one sample of the path, measured from the handheld (0) toward
// the repeater.
type Point struct {
	DistM      float64 `json:"dist_m"`
	Lat        float64 `json:"lat"`
	Lon        float64 `json:"lon"`
	GroundM    float64 `json:"ground_m"`    // real, from the DEM
	SightM     float64 `json:"sight_m"`     // straight line between the antennas, less the earth's bulge
	FresnelM   float64 `json:"fresnel_m"`   // first Fresnel zone radius here
	ClearanceM float64 `json:"clearance_m"` // SightM − GroundM; negative = ground above the line
}

// FresnelFraction is clearance as a fraction of the first Fresnel radius;
// 1.0 is a fully clear zone.
func (p Point) FresnelFraction() float64 {
	if p.FresnelM <= 0 {
		return 1
	}
	return p.ClearanceM / p.FresnelM
}

// Profile is the geometry of one path.
type Profile struct {
	Points     []Point `json:"points"`
	RxGroundM  float64 `json:"rx_ground_m"`  // under the handheld
	RxAntennaM float64 `json:"rx_antenna_m"` // handheld antenna, m AMSL
	TxGroundM  float64 `json:"tx_ground_m"`  // under the repeater
	TxAntennaM float64 `json:"tx_antenna_m"` // repeater antenna, m AMSL
	FreqHz     float64 `json:"freq_hz"`
}

// DistanceKm is the path length.
func (p Profile) DistanceKm() float64 {
	if len(p.Points) == 0 {
		return 0
	}
	return p.Points[len(p.Points)-1].DistM / 1000
}

// Worst is the point with the least Fresnel clearance: the one drawn and
// described. ok is false for an empty profile.
func (p Profile) Worst() (Point, bool) {
	best, ok := Point{}, false
	for i, q := range p.Points {
		if i == 0 || i == len(p.Points)-1 { // the antennas themselves
			continue
		}
		if !ok || q.FresnelFraction() < best.FresnelFraction() {
			best, ok = q, true
		}
	}
	return best, ok
}

// Blocked is true when ground actually crosses the line of sight, not
// just the zone.
func (p Profile) Blocked() bool {
	for _, q := range p.Points {
		if q.ClearanceM < 0 {
			return true
		}
	}
	return false
}

// Diffraction is the Bullington equivalent edge for the whole path: the
// Fresnel–Kirchhoff v and its loss in dB relative to free space.
func (p Profile) Diffraction() (v, lossDB float64) {
	d := make([]float64, len(p.Points))
	g := make([]float64, len(p.Points))
	for i, q := range p.Points {
		d[i], g[i] = q.DistM, q.GroundM
	}
	return Bullington(d, g, p.RxAntennaM, p.TxAntennaM, cMps/p.FreqHz)
}

// Verdict words the worst point, as the FM radio does.
func (p Profile) Verdict() string {
	w, ok := p.Worst()
	if !ok {
		return "unknown"
	}
	switch f := w.FresnelFraction(); {
	case f >= 1:
		return "clear path"
	case f >= FresnelRule:
		return "clear enough"
	case f >= 0:
		return "grazing the ridge"
	default:
		return "behind a ridge"
	}
}

// KnifeEdgeDB is ITU-R P.526 J(v), dB. Zero below v = −0.78. One copy of
// the formula serves the station-side path math too (internal/rfpath).
func KnifeEdgeDB(v float64) float64 { return max(0, rfpath.KnifeEdgeLoss(v)) }

// Bullington is the equivalent knife edge (ITU-R P.526-15 §4.5.1, without
// the smooth-earth term). distM runs from the handheld (0) to the repeater
// (last), groundM is the terrain there, rxAntM and txAntM are antenna
// heights above sea level. Returns (v, loss dB).
//
// If no terrain rises above the straight line, v is the largest along the
// path (the closest the ground comes to the line, in Fresnel terms).
// Otherwise the steepest ray from each end is found and v is taken where
// those two rays cross.
func Bullington(distM, groundM []float64, rxAntM, txAntM, lambdaM float64) (float64, float64) {
	n := len(distM)
	if n < 3 {
		return math.Inf(-1), 0
	}
	d := distM[n-1]
	if d <= 0 {
		return math.Inf(-1), 0
	}
	ce := 1 / (kFactor * earthR)
	// Terrain raised by the earth's bulge, so the ends join with straight lines.
	hEff := func(i int) float64 { return groundM[i] + ce*distM[i]*(d-distM[i])/2 }
	sLos := (txAntM - rxAntM) / d
	sRx := math.Inf(-1)
	for i := 1; i < n-1; i++ {
		sRx = max(sRx, (hEff(i)-rxAntM)/distM[i])
	}
	var v float64
	if sRx < sLos {
		vMax := math.Inf(-1)
		for i := 1; i < n-1; i++ {
			di := distM[i]
			dj := d - di
			h := hEff(i) - (rxAntM*dj+txAntM*di)/d
			vMax = max(vMax, h*math.Sqrt(2*d/(lambdaM*di*dj)))
		}
		v = vMax
	} else {
		sTx := math.Inf(-1)
		for i := 1; i < n-1; i++ {
			sTx = max(sTx, (hEff(i)-txAntM)/(d-distM[i]))
		}
		sum := max(sRx+sTx, 1e-9)
		db := min(max((txAntM-rxAntM+sTx*d)/sum, 1), d-1)
		h := rxAntM + sRx*db - (rxAntM*(d-db)+txAntM*db)/d
		v = h * math.Sqrt(2*d/(lambdaM*db*(d-db)))
	}
	return v, KnifeEdgeDB(v)
}

// FresnelRadiusM is the first Fresnel zone radius d1, d2 metres from the
// ends: √(λ·d1·d2/(d1+d2)).
func FresnelRadiusM(freqHz, d1, d2 float64) float64 { return rfpath.FresnelRadiusM(freqHz, d1, d2) }

// Build turns real ground samples (handheld first) into the path geometry.
// Pure, no I/O, so a fresh DEM read and the unit tests share it.
func Build(s []terrain.Sample, rxAntAMSL, txAntAMSL, freqHz float64) Profile {
	p := Profile{RxAntennaM: rxAntAMSL, TxAntennaM: txAntAMSL, FreqHz: freqHz}
	if len(s) == 0 {
		return p
	}
	p.RxGroundM, p.TxGroundM = s[0].GroundM, s[len(s)-1].GroundM
	total := s[len(s)-1].DistM
	p.Points = make([]Point, len(s))
	for i, q := range s {
		d1, d2 := q.DistM, total-q.DistM
		// Straight line between the two antennas, less the earth's bulge under it.
		bulge := d1 * d2 / (2 * kFactor * earthR)
		sight := rxAntAMSL + (txAntAMSL-rxAntAMSL)*(d1/total) - bulge
		p.Points[i] = Point{DistM: d1, Lat: q.Lat, Lon: q.Lon, GroundM: q.GroundM, SightM: sight,
			FresnelM: FresnelRadiusM(freqHz, d1, d2), ClearanceM: sight - q.GroundM}
	}
	return p
}

// SamplesFor is how many points a path gets: about one per 100 m. The FM
// radio used one per 150 m against a ~90 m elevation grid; the terrain
// tiles here are ~60 m, so the spacing keeps the same ratio. 60 to 1000.
func SamplesFor(totalM float64) int { return min(max(int(totalM/100), 60), 1000) }

// AntennaAMSL is the repeater antenna's height above sea level: the
// source's AMSL figure when it is present and sane for the ground the DEM
// reports there (as the FM radio treats RCAMSL), otherwise ground plus the
// height above ground (a stated default when the source has none).
func AntennaAMSL(groundM, amslM, aglM float64) (float64, string) {
	if amslM > 0 && amslM > groundM-60 && amslM < groundM+700 {
		return amslM, "source AMSL"
	}
	return groundM + aglM, "ground + AGL"
}
