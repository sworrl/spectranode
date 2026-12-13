// Package locate places a fixed transmitter (utility meter, weather
// station) from received signal strength heard at several station
// positions, as the RV moves.
//
// Model: log-distance path loss with log-normal shadowing (Rappaport,
// Wireless Communications, §4.9; Patwari et al. 2005, "Locating the
// nodes", IEEE Signal Processing Magazine 22(4), doi:10.1109/MSP.2005.1458287):
//
//	RSSI_i = P0_dev − 10·n·log10(d_i / 1 m) + ε_i,   ε ~ N(0, σ²)
//
// The unknowns are the transmitter's east/north position and one P0 per
// receiving dongle (each has its own gain); n is fixed (default 3, between
// free space and cluttered suburban), because with a few dozen sightings
// position and exponent trade off against each other. The fit is a grid
// search (P0 is linear given the position) refined by Gauss–Newton, and the
// uncertainty is the Gauss–Newton covariance σ̂²(JᵀJ)⁻¹, drawn as a 95%
// ellipse. It needs sightings from places well apart: from one spot the
// distance is a ring, not a point, and the result says so instead of
// guessing.
package locate

import (
	"errors"
	"math"
)

// Obs is one sighting.
type Obs struct {
	Lat, Lon float64
	RSSI     float64 // dB (any per-dongle scale)
	Dev      string
}

// Options for Fit.
type Options struct {
	Exponent  float64 // path-loss exponent n
	MinSpread float64 // station positions must span at least this, m
	MinSpots  int     // distinct station positions (10 m cells) needed
	GridKm    float64 // search ±GridKm around the sightings
}

// DefaultOptions: n = 3, three or more spots spanning 100 m, search ±3 km.
func DefaultOptions() Options { return Options{Exponent: 3, MinSpread: 100, MinSpots: 3, GridKm: 3} }

// Estimate is the fitted position with its uncertainty.
type Estimate struct {
	Lat        float64            `json:"lat"`
	Lon        float64            `json:"lon"`
	SemiMajorM float64            `json:"semi_major_m"` // 95% ellipse
	SemiMinorM float64            `json:"semi_minor_m"`
	AxisDeg    float64            `json:"axis_deg"` // major axis bearing, degrees from north
	SigmaDB    float64            `json:"sigma_db"` // RSSI scatter about the fit
	P0         map[string]float64 `json:"p0_db"`    // fitted level at 1 m, per dongle
	N          int                `json:"sightings"`
	Spots      int                `json:"spots"`
	SpreadM    float64            `json:"spread_m"`
	Exponent   float64            `json:"exponent"`
}

// ErrGeometry: the sightings don't pin a point down.
var ErrGeometry = errors.New("needs sightings from more places")

const earthM = 6371008.8

// Fit estimates the transmitter position.
func Fit(obs []Obs, o Options) (Estimate, error) {
	var ob []Obs
	for _, x := range obs {
		if x.RSSI != 0 && !(x.Lat == 0 && x.Lon == 0) && !math.IsNaN(x.RSSI) {
			ob = append(ob, x)
		}
	}
	if len(ob) < 3 {
		return Estimate{N: len(ob)}, ErrGeometry
	}
	// local tangent plane at the mean station position
	var la0, lo0 float64
	for _, x := range ob {
		la0 += x.Lat
		lo0 += x.Lon
	}
	la0 /= float64(len(ob))
	lo0 /= float64(len(ob))
	kx := earthM * math.Cos(la0*math.Pi/180) * math.Pi / 180
	ky := earthM * math.Pi / 180
	X := make([]float64, len(ob))
	Y := make([]float64, len(ob))
	cells := map[[2]int]bool{}
	devs := map[string]int{}
	var devNames []string
	for i, x := range ob {
		X[i], Y[i] = (x.Lon-lo0)*kx, (x.Lat-la0)*ky
		cells[[2]int{int(math.Floor(X[i] / 10)), int(math.Floor(Y[i] / 10))}] = true
		if _, ok := devs[x.Dev]; !ok {
			devs[x.Dev] = len(devNames)
			devNames = append(devNames, x.Dev)
		}
	}
	var spread float64
	for i := range X {
		for j := i + 1; j < len(X); j++ {
			spread = math.Max(spread, math.Hypot(X[i]-X[j], Y[i]-Y[j]))
		}
	}
	est := Estimate{N: len(ob), Spots: len(cells), SpreadM: math.Round(spread), Exponent: o.Exponent}
	if len(cells) < o.MinSpots || spread < o.MinSpread {
		return est, ErrGeometry
	}
	nd := len(devNames)
	dev := make([]int, len(ob))
	for i, x := range ob {
		dev[i] = devs[x.Dev]
	}
	n10 := 10 * o.Exponent
	// residuals at (ex, ny) with each P0 solved in closed form
	p0At := func(ex, ny float64) ([]float64, float64) {
		sum := make([]float64, nd)
		cnt := make([]float64, nd)
		g := make([]float64, len(ob))
		for i := range ob {
			d := math.Max(math.Hypot(X[i]-ex, Y[i]-ny), 1)
			g[i] = -n10 * math.Log10(d)
			sum[dev[i]] += ob[i].RSSI - g[i]
			cnt[dev[i]]++
		}
		for k := range sum {
			sum[k] /= cnt[k]
		}
		var ss float64
		for i := range ob {
			r := ob[i].RSSI - sum[dev[i]] - g[i]
			ss += r * r
		}
		return sum, ss
	}
	// grid search
	bx, by, bss := 0.0, 0.0, math.Inf(1)
	half := o.GridKm * 1000
	for _, step := range []float64{half / 30, half / 300} {
		cx, cy := bx, by
		span := half
		if step < half/100 {
			span = half / 10
		}
		for ex := cx - span; ex <= cx+span; ex += step {
			for ny := cy - span; ny <= cy+span; ny += step {
				if _, ss := p0At(ex, ny); ss < bss {
					bx, by, bss = ex, ny, ss
				}
			}
		}
	}
	// Gauss–Newton on (x, y, P0...)
	p0, _ := p0At(bx, by)
	theta := append([]float64{bx, by}, p0...)
	np := 2 + nd
	jac := func(th []float64) ([][]float64, []float64) {
		J := make([][]float64, len(ob))
		r := make([]float64, len(ob))
		for i := range ob {
			dx, dy := th[0]-X[i], th[1]-Y[i]
			d2 := math.Max(dx*dx+dy*dy, 1)
			pred := th[2+dev[i]] - n10*0.5*math.Log10(d2)
			r[i] = ob[i].RSSI - pred
			row := make([]float64, np)
			c := -n10 / math.Ln10 / d2 // ∂pred/∂x = c·dx
			row[0], row[1] = c*dx, c*dy
			row[2+dev[i]] = 1
			J[i] = row
		}
		return J, r
	}
	var JtJ [][]float64
	for it := 0; it < 30; it++ {
		J, r := jac(theta)
		JtJ = make([][]float64, np)
		Jtr := make([]float64, np)
		for a := 0; a < np; a++ {
			JtJ[a] = make([]float64, np)
			for i := range J {
				Jtr[a] += J[i][a] * r[i]
				for b := 0; b < np; b++ {
					JtJ[a][b] += J[i][a] * J[i][b]
				}
			}
		}
		step, ok := solve(JtJ, Jtr)
		if !ok {
			break
		}
		var mv float64
		for a := range theta {
			theta[a] += step[a]
			if a < 2 {
				mv = math.Max(mv, math.Abs(step[a]))
			}
		}
		if mv < 0.01 {
			break
		}
	}
	J, r := jac(theta)
	var ss float64
	for _, v := range r {
		ss += v * v
	}
	dof := float64(len(ob) - np)
	if dof < 1 {
		return est, ErrGeometry
	}
	s2 := ss / dof
	JtJ = make([][]float64, np)
	for a := 0; a < np; a++ {
		JtJ[a] = make([]float64, np)
		for i := range J {
			for b := 0; b < np; b++ {
				JtJ[a][b] += J[i][a] * J[i][b]
			}
		}
	}
	cov, ok := invert(JtJ)
	if !ok {
		return est, ErrGeometry
	}
	cxx, cyy, cxy := cov[0][0]*s2, cov[1][1]*s2, cov[0][1]*s2
	// The local (Gauss–Newton) covariance is overconfident when the
	// likelihood has more than one hump: a straight drive past a meter fits
	// it on either side of the road, and a few dozen sightings with 6 dB of
	// shadowing leave a banana, not an ellipse. So the ellipse is the second moment of
	// the grid likelihood about the best fit (P0 profiled out), plus the
	// local covariance for the grid spacing.
	const G = 60
	gs := half / G
	var W, mxx, myy, mxy float64
	for i := 0; i <= 2*G; i++ {
		for j := 0; j <= 2*G; j++ {
			dx, dy := float64(i-G)*gs, float64(j-G)*gs
			_, s := p0At(theta[0]+dx, theta[1]+dy)
			w := math.Exp(-math.Max(s-ss, 0) / (2 * s2))
			W += w
			mxx, myy, mxy = mxx+w*dx*dx, myy+w*dy*dy, mxy+w*dx*dy
		}
	}
	if W > 0 {
		cxx, cyy, cxy = cxx+mxx/W, cyy+myy/W, cxy+mxy/W
	}
	// 95% ellipse of a 2-D Gaussian: χ²₂(0.95) = 5.991
	tr, det := cxx+cyy, cxx*cyy-cxy*cxy
	l1 := tr/2 + math.Sqrt(math.Max(tr*tr/4-det, 0))
	l2 := tr/2 - math.Sqrt(math.Max(tr*tr/4-det, 0))
	ang := 0.5 * math.Atan2(2*cxy, cxx-cyy) // from east, counter-clockwise
	est.Lat = la0 + theta[1]/ky
	est.Lon = lo0 + theta[0]/kx
	est.SemiMajorM = math.Round(math.Sqrt(5.991 * math.Max(l1, 0)))
	est.SemiMinorM = math.Round(math.Sqrt(5.991 * math.Max(l2, 0)))
	est.AxisDeg = math.Round(math.Mod(90-ang*180/math.Pi+360, 180))
	est.SigmaDB = math.Round(math.Sqrt(s2)*10) / 10
	est.P0 = map[string]float64{}
	for k, nme := range devNames {
		est.P0[nme] = math.Round(theta[2+k]*10) / 10
	}
	return est, nil
}

// solve is Gaussian elimination with partial pivoting.
func solve(A [][]float64, b []float64) ([]float64, bool) {
	n := len(b)
	M := make([][]float64, n)
	for i := range A {
		M[i] = append(append([]float64(nil), A[i]...), b[i])
	}
	for c := 0; c < n; c++ {
		p := c
		for r := c + 1; r < n; r++ {
			if math.Abs(M[r][c]) > math.Abs(M[p][c]) {
				p = r
			}
		}
		if math.Abs(M[p][c]) < 1e-12 {
			return nil, false
		}
		M[c], M[p] = M[p], M[c]
		for r := c + 1; r < n; r++ {
			f := M[r][c] / M[c][c]
			for k := c; k <= n; k++ {
				M[r][k] -= f * M[c][k]
			}
		}
	}
	x := make([]float64, n)
	for r := n - 1; r >= 0; r-- {
		s := M[r][n]
		for k := r + 1; k < n; k++ {
			s -= M[r][k] * x[k]
		}
		x[r] = s / M[r][r]
	}
	return x, true
}

func invert(A [][]float64) ([][]float64, bool) {
	n := len(A)
	out := make([][]float64, n)
	for c := 0; c < n; c++ {
		e := make([]float64, n)
		e[c] = 1
		x, ok := solve(A, e)
		if !ok {
			return nil, false
		}
		for r := 0; r < n; r++ {
			if out[r] == nil {
				out[r] = make([]float64, n)
			}
			out[r][c] = x[r]
		}
	}
	return out, true
}

// Spots groups sightings by 10 m cell (for display).
func Spots(obs []Obs) int {
	if len(obs) == 0 {
		return 0
	}
	la0 := obs[0].Lat
	kx := earthM * math.Cos(la0*math.Pi/180) * math.Pi / 180
	ky := earthM * math.Pi / 180
	cells := map[[2]int]bool{}
	for _, x := range obs {
		cells[[2]int{int(math.Floor(x.Lon * kx / 10)), int(math.Floor(x.Lat * ky / 10))}] = true
	}
	return len(cells)
}
