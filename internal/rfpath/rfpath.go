// Package rfpath predicts received signal over real terrain: great-circle
// terrain profiles, earth bulge (k = 4/3), first-Fresnel-zone clearance,
// Deygout multiple knife-edge diffraction, and a terrain horizon mask for
// satellite work.
package rfpath

import (
	"context"
	"math"
)

const (
	earthKm = 6371.0
	kFactor = 4.0 / 3 // standard atmosphere refraction
	cMps    = 299792458.0
)

// Elevator returns ground height (m AMSL); terrain.DEM satisfies it.
type Elevator interface {
	Elevation(ctx context.Context, lat, lon float64) (float64, error)
}

type Point struct{ Lat, Lon float64 }

// DistanceKm is the great-circle distance.
func DistanceKm(a, b Point) float64 {
	r := math.Pi / 180
	x := math.Sin((b.Lat-a.Lat)*r/2)*math.Sin((b.Lat-a.Lat)*r/2) +
		math.Cos(a.Lat*r)*math.Cos(b.Lat*r)*math.Sin((b.Lon-a.Lon)*r/2)*math.Sin((b.Lon-a.Lon)*r/2)
	return 2 * earthKm * math.Asin(math.Sqrt(x))
}

// BearingDeg is the initial great-circle bearing from a to b.
func BearingDeg(a, b Point) float64 {
	r := math.Pi / 180
	y := math.Sin((b.Lon-a.Lon)*r) * math.Cos(b.Lat*r)
	x := math.Cos(a.Lat*r)*math.Sin(b.Lat*r) - math.Sin(a.Lat*r)*math.Cos(b.Lat*r)*math.Cos((b.Lon-a.Lon)*r)
	return math.Mod(math.Atan2(y, x)/r+360, 360)
}

// Destination walks distKm from p along bearing.
func Destination(p Point, bearingDeg, distKm float64) Point {
	r := math.Pi / 180
	d := distKm / earthKm
	b := bearingDeg * r
	la := math.Asin(math.Sin(p.Lat*r)*math.Cos(d) + math.Cos(p.Lat*r)*math.Sin(d)*math.Cos(b))
	lo := p.Lon*r + math.Atan2(math.Sin(b)*math.Sin(d)*math.Cos(p.Lat*r), math.Cos(d)-math.Sin(p.Lat*r)*math.Sin(la))
	return Point{la / r, math.Mod(lo/r+540, 360) - 180}
}

// Profile is terrain sampled along a path from A (index 0) to B.
type Profile struct {
	DistKm []float64
	ElevM  []float64
}

// TerrainProfile samples the ground every stepKm (at least 2 points).
func TerrainProfile(ctx context.Context, dem Elevator, a, b Point, stepKm float64) (Profile, error) {
	total := DistanceKm(a, b)
	n := max(2, int(math.Ceil(total/stepKm))+1)
	brg := BearingDeg(a, b)
	p := Profile{DistKm: make([]float64, n), ElevM: make([]float64, n)}
	for i := 0; i < n; i++ {
		d := total * float64(i) / float64(n-1)
		q := Destination(a, brg, d)
		e, err := dem.Elevation(ctx, q.Lat, q.Lon)
		if err != nil {
			return p, err
		}
		p.DistKm[i], p.ElevM[i] = d, e
	}
	return p, nil
}

// FSPL is free-space path loss in dB.
func FSPL(freqHz, distKm float64) float64 {
	return 20*math.Log10(distKm*1000) + 20*math.Log10(freqHz) - 147.55
}

// KnifeEdgeLoss is the ITU-R P.526 approximation J(v), dB (0 for v ≤ −0.78).
func KnifeEdgeLoss(v float64) float64 {
	if v <= -0.78 {
		return 0
	}
	return 6.9 + 20*math.Log10(math.Sqrt((v-0.1)*(v-0.1)+1)+v-0.1)
}

// Result describes one terrain path.
type Result struct {
	DistKm         float64 `json:"dist_km"`
	BearingDeg     float64 `json:"bearing_deg"` // from the receiver toward the transmitter
	FSPLdB         float64 `json:"fspl_db"`
	DiffractionDB  float64 `json:"diffraction_db"`
	MinClearance   float64 `json:"min_fresnel_clearance"` // (LOS − obstacle) / first Fresnel radius; <0 = blocked, <0.6 = partly obstructed
	WorstAtKm      float64 `json:"worst_at_km"`           // from the transmitter
	Obstructions   int     `json:"obstructions"`          // knife edges used
	TxAMSLm        float64 `json:"tx_amsl_m"`
	RxAMSLm        float64 `json:"rx_amsl_m"`
	LineOfSight    bool    `json:"line_of_sight"`
	FresnelRadiusM float64 `json:"fresnel_radius_mid_m"`
}

// bulge is the apparent rise of terrain at d1, d2 km from the ends, metres.
func bulge(d1, d2 float64) float64 { return d1 * d2 / (2 * kFactor * earthKm) * 1000 }

// Analyse computes Fresnel clearance and Deygout diffraction (up to three
// edges) for a profile running from the transmitter to the receiver.
func Analyse(p Profile, txAMSL, rxAMSL, freqHz float64) Result {
	n := len(p.DistKm)
	D := p.DistKm[n-1]
	lambda := cMps / freqHz
	r := Result{DistKm: D, FSPLdB: FSPL(freqHz, D), TxAMSLm: txAMSL, RxAMSLm: rxAMSL, MinClearance: math.Inf(1)}
	r.FresnelRadiusM = math.Sqrt(lambda * D * 1000 / 4)
	// Effective obstacle heights including earth bulge, against the straight line.
	h := make([]float64, n)
	for i := range p.DistKm {
		h[i] = p.ElevM[i] + bulge(p.DistKm[i], D-p.DistKm[i])
	}
	for i := 1; i < n-1; i++ {
		d1, d2 := p.DistKm[i]*1000, (D-p.DistKm[i])*1000
		los := txAMSL + (rxAMSL-txAMSL)*d1/(D*1000)
		f1 := math.Sqrt(lambda * d1 * d2 / (d1 + d2))
		if c := (los - h[i]) / f1; c < r.MinClearance {
			r.MinClearance, r.WorstAtKm = c, p.DistKm[i]
		}
	}
	r.LineOfSight = r.MinClearance > 0
	// One level of recursion: the main edge plus at most one secondary edge
	// each side, as ITU-R P.526 §4.5.2 (Deygout) has it. Two levels (up to
	// seven edges) stacked loss on long WV paths: against the 2026-10-23
	// outdoor FM survey (24 clearly heard stations) the measured − predicted
	// spread, 10th to 90th percentile, was 28.9 dB that way and 21.9 dB
	// this way; on NOAA (3 stations) 10.5 and 6.6 dB.
	r.DiffractionDB, r.Obstructions = deygout(p.DistKm, h, 0, n-1, txAMSL, rxAMSL, lambda, 1, -0.78)
	return r
}

// edgeGuardKm keeps knife edges off the ground right beside either antenna:
// that region is ground reflection, which a knife edge models badly.
const edgeGuardKm = 0.25

// deygout finds the dominant edge between i and j (end heights ha, hb), adds
// its loss, then recurses either side of it. Secondary edges count only when
// they actually cut the line between their neighbours (vmin 0).
func deygout(d, h []float64, i, j int, ha, hb, lambda float64, depth int, vmin float64) (float64, int) {
	if j-i < 2 {
		return 0, 0
	}
	best, bv := -1, math.Inf(-1)
	L := (d[j] - d[i]) * 1000
	for k := i + 1; k < j; k++ {
		if d[k] < edgeGuardKm || d[len(d)-1]-d[k] < edgeGuardKm {
			continue
		}
		d1, d2 := (d[k]-d[i])*1000, (d[j]-d[k])*1000
		los := ha + (hb-ha)*d1/L
		v := (h[k] - los) * math.Sqrt(2*L/(lambda*d1*d2))
		if v > bv {
			best, bv = k, v
		}
	}
	if best < 0 || bv <= vmin {
		return 0, 0
	}
	loss, edges := KnifeEdgeLoss(bv), 1
	if depth > 0 {
		l1, e1 := deygout(d, h, i, best, ha, h[best], lambda, depth-1, 0)
		l2, e2 := deygout(d, h, best, j, h[best], hb, lambda, depth-1, 0)
		loss, edges = loss+l1+l2, edges+e1+e2
	}
	return loss, edges
}

// HAATBase estimates the average terrain the FCC measures HAAT against:
// the mean ground height 3–16 km from the transmitter along this radial.
func HAATBase(p Profile) (float64, bool) {
	var s float64
	var n int
	for i, d := range p.DistKm {
		if d >= 3 && d <= 16 {
			s += p.ElevM[i]
			n++
		}
	}
	if n == 0 {
		return 0, false
	}
	return s / float64(n), true
}

// Horizon is the terrain elevation angle (degrees) seen from a point, per
// whole degree of azimuth, with the distance to the masking ridge.
type Horizon struct {
	ElDeg  [360]float64 `json:"el_deg"`
	DistKm [360]float64 `json:"dist_km"`
}

// TerrainHorizon marches out to maxKm along each azimuth.
func TerrainHorizon(ctx context.Context, dem Elevator, at Point, eyeAMSL, maxKm float64) (Horizon, error) {
	var hz Horizon
	for az := 0; az < 360; az++ {
		hz.ElDeg[az] = -90
		for d := 0.1; d <= maxKm; d *= 1.04 {
			q := Destination(at, float64(az), d)
			e, err := dem.Elevation(ctx, q.Lat, q.Lon)
			if err != nil {
				return hz, err
			}
			// Geometric drop of the earth plus standard refraction.
			ang := math.Atan2(e-eyeAMSL-d*d/(2*kFactor*earthKm)*1000, d*1000) * 180 / math.Pi
			if ang > hz.ElDeg[az] {
				hz.ElDeg[az], hz.DistKm[az] = ang, d
			}
		}
	}
	return hz, nil
}

// SatEdgeLoss is the knife-edge diffraction loss for a satellite seen at
// elevation elDeg past a ridge at ridgeElDeg, ridgeKm away.
func SatEdgeLoss(elDeg, ridgeElDeg, ridgeKm, freqHz float64) float64 {
	return Sky(elDeg, ridgeElDeg, ridgeKm, freqHz).LossDB
}
