package rfpath

import (
	"context"
	"math"
)

// Station-centred geometry: the skyline a satellite has to clear, the
// terrain radial an aircraft has to clear, and drawable path profiles.
//
// Heights are "apparent": the 4/3-earth drop d²/(2·k·R) is taken off a
// point d km out, so straight rays from the antenna can be compared by
// angle alone (the parabolic approximation behind TerrainHorizon). k = 4/3
// is the median refractivity gradient for a standard atmosphere, ITU-R
// P.453 / P.834; the knife edge is ITU-R P.526 J(v).

// FresnelRadiusM is the first Fresnel zone radius d1, d2 metres from the
// ends: √(λ·d1·d2/(d1+d2)). With the far end at infinity (a satellite) it
// tends to √(λ·d1).
func FresnelRadiusM(freqHz, d1, d2 float64) float64 {
	if d1 <= 0 || d2 <= 0 {
		return 0
	}
	return math.Sqrt(cMps / freqHz * d1 * d2 / (d1 + d2))
}

// DropM is how far the 4/3 earth falls away below a level line d km out.
func DropM(dKm float64) float64 { return dKm * dKm / (2 * kFactor * earthKm) * 1000 }

// ApparentElDeg is the elevation angle from an eye at eyeAMSL to a point
// hAMSL high, dKm away along the ground, with refraction.
func ApparentElDeg(dKm, hAMSL, eyeAMSL float64) float64 {
	return math.Atan2(hAMSL-eyeAMSL-DropM(dKm), dKm*1000) * 180 / math.Pi
}

// RadioHorizonKm is the smooth 4/3-earth horizon for an antenna hM above
// the surface it looks across: √(2·k·R·h).
func RadioHorizonKm(hM float64) float64 {
	if hM <= 0 {
		return 0
	}
	return math.Sqrt(2 * kFactor * earthKm * hM / 1000)
}

// At is the mask at a fractional azimuth: elevation interpolated between
// the whole degrees either side, the ridge distance of the nearer one.
func (h *Horizon) At(az float64) (elDeg, distKm float64) {
	az = math.Mod(math.Mod(az, 360)+360, 360)
	i := int(math.Floor(az))
	j := (i + 1) % 360
	f := az - float64(i)
	el := h.ElDeg[i%360]*(1-f) + h.ElDeg[j]*f
	if f < 0.5 {
		return el, h.DistKm[i%360]
	}
	return el, h.DistKm[j]
}

// SkyEdge is a satellite ray against the ridge that forms the skyline.
type SkyEdge struct {
	RidgeElDeg  float64 `json:"ridge_el_deg"`
	RidgeKm     float64 `json:"ridge_km"`
	Clear       bool    `json:"clear"`        // the ray passes above the ridge top
	ClearanceM  float64 `json:"clearance_m"`  // ray height above the ridge top at the ridge; < 0 = below it
	ZoneM       float64 `json:"zone_m"`       // first Fresnel radius at the ridge, √(λ·d)
	Zones       float64 `json:"zones"`        // ClearanceM / ZoneM
	V           float64 `json:"v"`            // Fresnel–Kirchhoff parameter, −√2·Zones
	LossDB      float64 `json:"loss_db"`      // J(v)
	SixtyPctMet bool    `json:"sixty_pct_ok"` // ≥ 0.6 of the zone clear: free space holds
}

// Sky works out the edge for a satellite at elDeg with the ridge at
// ridgeElDeg, ridgeKm away. The far end is at infinity, so the zone radius
// at the ridge is √(λ·d) and v = h·√(2/(λ·d)).
func Sky(elDeg, ridgeElDeg, ridgeKm, freqHz float64) SkyEdge {
	e := SkyEdge{RidgeElDeg: ridgeElDeg, RidgeKm: ridgeKm, Clear: elDeg > ridgeElDeg}
	if ridgeKm <= 0 {
		e.Clear, e.Zones, e.V, e.SixtyPctMet = true, math.Inf(1), math.Inf(-1), true
		return e
	}
	lambda := cMps / freqHz
	d := ridgeKm * 1000
	e.ClearanceM = d * (math.Tan(elDeg*math.Pi/180) - math.Tan(ridgeElDeg*math.Pi/180))
	e.ZoneM = math.Sqrt(lambda * d)
	e.Zones = e.ClearanceM / e.ZoneM
	e.V = -e.ClearanceM * math.Sqrt(2/(lambda*d))
	e.LossDB = KnifeEdgeLoss(e.V)
	e.SixtyPctMet = e.Zones >= 0.6
	return e
}

// ProfilePoint is one drawable sample of a path profile, from end A.
type ProfilePoint struct {
	DistKm  float64 `json:"d"`
	GroundM float64 `json:"g"`   // DEM, m AMSL
	BulgeM  float64 `json:"b"`   // 4/3-earth bulge here; drawn terrain is GroundM + BulgeM
	LOSM    float64 `json:"los"` // straight line between the antennas, m AMSL
	F1M     float64 `json:"f1"`  // first Fresnel radius here
}

// Points is the profile in drawable form (the same bulge Analyse uses).
func Points(p Profile, aAMSL, bAMSL, freqHz float64) []ProfilePoint {
	n := len(p.DistKm)
	if n == 0 {
		return nil
	}
	D := p.DistKm[n-1]
	out := make([]ProfilePoint, n)
	for i, d := range p.DistKm {
		los := aAMSL
		if D > 0 {
			los += (bAMSL - aAMSL) * d / D
		}
		out[i] = ProfilePoint{DistKm: d, GroundM: p.ElevM[i], BulgeM: bulge(d, D-d), LOSM: los, F1M: FresnelRadiusM(freqHz, d*1000, (D-d)*1000)}
	}
	return out
}

// Radial is the terrain mask along one bearing from the station: at each
// distance, the highest apparent elevation of any ground up to there.
type Radial struct {
	BearingDeg float64   `json:"bearing_deg"`
	DistKm     []float64 `json:"-"`
	MaskDeg    []float64 `json:"-"`
	EndKm      float64   `json:"end_km"`  // last distance with terrain
	Partial    bool      `json:"partial"` // terrain stopped before maxKm (no DEM there)
}

// RadialStep is the sampling: 60 m (about one DEM pixel at zoom 11) out to
// 7.5 km, then growing 0.8 % a step, at most 1 km.
func RadialStep(d float64) float64 { return min(1, max(0.06, d*0.008)) }

// TerrainRadial walks out along a bearing to maxKm. A point with no DEM
// ends the radial there (Partial), it is never filled in.
func TerrainRadial(ctx context.Context, dem Elevator, at Point, eyeAMSL, bearing, maxKm float64) (Radial, error) {
	r := Radial{BearingDeg: bearing}
	mask := math.Inf(-1)
	for d := 0.06; d <= maxKm; d += RadialStep(d) {
		if err := ctx.Err(); err != nil {
			return r, err
		}
		q := Destination(at, bearing, d)
		e, err := dem.Elevation(ctx, q.Lat, q.Lon)
		if err != nil {
			r.Partial = true
			break
		}
		mask = max(mask, ApparentElDeg(d, e, eyeAMSL))
		r.DistKm = append(r.DistKm, d)
		r.MaskDeg = append(r.MaskDeg, mask)
		r.EndKm = d
	}
	return r, nil
}

// MaxRangeKm is how far out a target at hAMSL stays in sight along the
// radial: the first distance where the ground up to there rises to the
// target's own elevation angle. capped is true when the answer is the end
// of the terrain data rather than a ridge or the curve of the earth.
func (r Radial) MaxRangeKm(hAMSL, eyeAMSL float64) (km float64, capped bool) {
	last := 0.0
	for i, d := range r.DistKm {
		if ApparentElDeg(d, hAMSL, eyeAMSL) <= r.MaskDeg[i] {
			return last, false
		}
		last = d
	}
	return last, true
}

// Visible says whether a target hAMSL high, dKm out, clears the radial's
// terrain, with the mask angle it has to beat.
func (r Radial) Visible(dKm, hAMSL, eyeAMSL float64) (bool, float64, bool) {
	mask := math.Inf(-1)
	for i, d := range r.DistKm {
		if d >= dKm {
			break
		}
		mask = r.MaskDeg[i]
	}
	known := r.EndKm >= dKm-RadialStep(dKm)
	return ApparentElDeg(dKm, hAMSL, eyeAMSL) > mask, mask, known
}

// Tiered serves elevations from Near within NearKm of Center and from Far
// (a coarser zoom of the same tiles) beyond, or where Near has no tile.
type Tiered struct {
	Near, Far Elevator
	Center    Point
	NearKm    float64
}

func (t Tiered) Elevation(ctx context.Context, lat, lon float64) (float64, error) {
	if t.Near != nil && (t.Far == nil || DistanceKm(t.Center, Point{lat, lon}) <= t.NearKm) {
		e, err := t.Near.Elevation(ctx, lat, lon)
		if err == nil || t.Far == nil {
			return e, err
		}
	}
	return t.Far.Elevation(ctx, lat, lon)
}
