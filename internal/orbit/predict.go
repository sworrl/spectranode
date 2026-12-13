package orbit

import (
	"errors"
	"math"
	"time"

	satellite "github.com/joshuaferrara/go-satellite"
)

// Observer is a ground station location.
type Observer struct {
	LatDeg float64 `json:"lat"`
	LonDeg float64 `json:"lon"`
	AltM   float64 `json:"alt_m"`
}

// Look is the satellite as seen from the observer at one instant.
type Look struct {
	Time    time.Time `json:"time"`
	AzDeg   float64   `json:"az_deg"`
	ElDeg   float64   `json:"el_deg"`
	RangeKm float64   `json:"range_km"`
	SubLat  float64   `json:"sub_lat"`
	SubLon  float64   `json:"sub_lon"`
	AltKm   float64   `json:"alt_km"`
}

// Pass is one visibility window above the horizon mask.
type Pass struct {
	AOS      time.Time `json:"aos"`
	TCA      time.Time `json:"tca"`
	LOS      time.Time `json:"los"`
	MaxElDeg float64   `json:"max_el_deg"`
	AOSAzDeg float64   `json:"aos_az_deg"`
	LOSAzDeg float64   `json:"los_az_deg"`
}

func (p Pass) Duration() time.Duration { return p.LOS.Sub(p.AOS) }

// Predictor evaluates one satellite for one observer.
type Predictor struct {
	TLE TLE
	Obs Observer
	sat satellite.Satellite
}

func NewPredictor(t TLE, obs Observer) (*Predictor, error) {
	sat := satellite.TLEToSat(t.Line1, t.Line2, satellite.GravityWGS72)
	p := &Predictor{TLE: t, Obs: obs, sat: sat}
	// Propagate once so a decayed / corrupt element set fails loudly here.
	if _, err := p.LookAt(t.Epoch); err != nil {
		return nil, err
	}
	return p, nil
}

// julian returns the Julian date of t including sub-second precision
// (go-satellite's JDay only takes whole seconds).
func julian(t time.Time) float64 {
	t = t.UTC()
	return satellite.JDay(t.Year(), int(t.Month()), t.Day(), t.Hour(), t.Minute(), t.Second()) +
		float64(t.Nanosecond())/1e9/86400
}

// LookAt computes azimuth/elevation/range and the sub-satellite point.
func (p *Predictor) LookAt(t time.Time) (Look, error) {
	t = t.UTC()
	// Propagate takes whole seconds; at ~7.7 km/s that is ≤ 0.3° of
	// elevation error for a LEO, well inside what an omni antenna cares about.
	pos, _ := satellite.Propagate(p.sat, t.Year(), int(t.Month()), t.Day(), t.Hour(), t.Minute(), t.Second())
	if math.IsNaN(pos.X) || (pos.X == 0 && pos.Y == 0 && pos.Z == 0) {
		return Look{}, errors.New("SGP4 propagation failed (stale or decayed TLE?)")
	}
	jd := julian(t.Truncate(time.Second))
	obs := satellite.LatLong{Latitude: p.Obs.LatDeg * math.Pi / 180, Longitude: p.Obs.LonDeg * math.Pi / 180}
	la := satellite.ECIToLookAngles(pos, obs, p.Obs.AltM/1000, jd)
	alt, _, ll := satellite.ECIToLLA(pos, satellite.ThetaG_JD(jd))
	ll = satellite.LatLongDeg(ll)
	lon := ll.Longitude
	if lon > 180 {
		lon -= 360
	}
	return Look{
		Time:    t,
		AzDeg:   la.Az * 180 / math.Pi,
		ElDeg:   la.El * 180 / math.Pi,
		RangeKm: la.Rg,
		SubLat:  ll.Latitude,
		SubLon:  lon,
		AltKm:   alt,
	}, nil
}

func (p *Predictor) el(t time.Time) float64 {
	l, err := p.LookAt(t)
	if err != nil {
		return math.Inf(-1)
	}
	return l.ElDeg
}

// Passes returns every pass whose elevation rises above maskDeg between
// from and from+window. A pass already in progress at from is included
// with AOS clamped to from.
func (p *Predictor) Passes(from time.Time, window time.Duration, maskDeg float64) []Pass {
	const step = 20 * time.Second // ISS passes above 0° last ≥ ~2 min
	end := from.Add(window)
	var out []Pass
	var cur *Pass
	prev := p.el(from)
	if prev >= maskDeg {
		cur = &Pass{AOS: from}
	}
	for t := from.Add(step); !t.After(end); t = t.Add(step) {
		e := p.el(t)
		switch {
		case cur == nil && e >= maskDeg && prev < maskDeg:
			cur = &Pass{AOS: p.crossing(t.Add(-step), t, maskDeg, true)}
		case cur != nil && e < maskDeg && prev >= maskDeg:
			cur.LOS = p.crossing(t.Add(-step), t, maskDeg, false)
			out = append(out, p.finish(*cur))
			cur = nil
		}
		prev = e
	}
	return out
}

// crossing bisects [a,b] to 1 s for the moment elevation crosses mask.
func (p *Predictor) crossing(a, b time.Time, mask float64, rising bool) time.Time {
	for b.Sub(a) > time.Second {
		m := a.Add(b.Sub(a) / 2)
		if (p.el(m) >= mask) == rising {
			b = m
		} else {
			a = m
		}
	}
	return b.Truncate(time.Second)
}

// finish fills TCA / max elevation (golden-section search) and azimuths.
func (p *Predictor) finish(ps Pass) Pass {
	a, b := ps.AOS, ps.LOS
	const g = 0.6180339887
	for b.Sub(a) > time.Second {
		d := time.Duration(float64(b.Sub(a)) * g)
		x1, x2 := b.Add(-d), a.Add(d)
		if p.el(x1) < p.el(x2) {
			a = x1
		} else {
			b = x2
		}
	}
	ps.TCA = a.Add(b.Sub(a) / 2).Truncate(time.Second)
	if l, err := p.LookAt(ps.TCA); err == nil {
		ps.MaxElDeg = math.Round(l.ElDeg*10) / 10
	}
	if l, err := p.LookAt(ps.AOS); err == nil {
		ps.AOSAzDeg = math.Round(l.AzDeg)
	}
	if l, err := p.LookAt(ps.LOS); err == nil {
		ps.LOSAzDeg = math.Round(l.AzDeg)
	}
	return ps
}
