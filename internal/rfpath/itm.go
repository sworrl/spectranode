package rfpath

// The Longley–Rice Irregular Terrain Model (ITM), point-to-point mode.
//
// A Go port of NTIA/ITS's reference C++ implementation, version 1.4
// (github.com/NTIA/itm, public domain under 15 U.S.C. §105), itself
// functionally identical to the FORTRAN ITM 1.2.2 (Hufford 1995, "The ITS
// Irregular Terrain Model, version 1.2.2: the algorithm"). The model is
// Longley & Rice 1968, ESSA Tech. Rep. ERL 79-ITS 67
// (doi:10.70220/d3k87mv1). Modified for SpectraNode, Oct 2026: ported to
// Go, structure and names kept so it can be checked line by line against
// the original; area mode left out. Tested against NTIA's own p2p.csv /
// pfls.csv cases (itm_test.go).
//
// What it adds over a single knife edge: effective antenna heights from a
// least-squares fit of the terrain under each end, the terrain
// irregularity Δh, two-ray ground reflection in line of sight, a weighted
// blend of rounded-earth (Vogler 3-radii) and double knife-edge
// diffraction past the horizon, troposcatter far out, and the time /
// location / situation variability of the result.

import (
	"errors"
	"math"
	"math/cmplx"
	"sort"
)

const (
	itmA0     = 6370e3
	itmA9000  = 9000e3
	itmThird  = 1.0 / 3.0
	modeP2P   = 0
	propLOS   = 1
	propDiff  = 2
	propTropo = 3
)

// ITMParams are the model's inputs besides the path.
type ITMParams struct {
	Climate   int     // 1 equatorial … 5 continental temperate … 7 maritime temperate over sea
	N0        float64 // surface refractivity, N-units (301 typical)
	Pol       int     // 0 horizontal, 1 vertical
	Epsilon   float64 // ground relative permittivity (15 average ground)
	Sigma     float64 // ground conductivity, S/m (0.005 average ground)
	MDVar     int     // mode of variability: 0 single message, 1 accidental, 2 mobile, 3 broadcast (+10/+20 per the model)
	Time      float64 // % of time
	Location  float64 // % of locations
	Situation float64 // % of situations
}

// DefaultITM: continental temperate, average ground, vertical
// polarization, broadcast variability, medians (50/50/50).
func DefaultITM() ITMParams {
	return ITMParams{Climate: 5, N0: 301, Pol: 1, Epsilon: 15, Sigma: 0.005, MDVar: 3, Time: 50, Location: 50, Situation: 50}
}

// ITMResult is the basic transmission loss and the model's intermediate values.
type ITMResult struct {
	LossDB      float64    `json:"loss_db"` // basic transmission loss
	FreeSpaceDB float64    `json:"free_space_db"`
	ExcessDB    float64    `json:"excess_db"`  // over free space, after variability
	RefDB       float64    `json:"ref_db"`     // reference attenuation (median)
	Mode        string     `json:"mode"`       // line of sight | diffraction | troposcatter
	DeltaHm     float64    `json:"delta_h_m"`  // terrain irregularity
	HeM         [2]float64 `json:"he_m"`       // effective heights, tx, rx
	HznKm       [2]float64 `json:"horizon_km"` // horizon distances
	ThetaHzn    [2]float64 `json:"theta_hzn"`  // horizon angles, rad
	Ns          float64    `json:"ns"`
	Warnings    uint32     `json:"warnings,omitempty"`
}

// ITMProfile turns a profile (equal steps, transmitter first) into the
// model's pfl array.
func ITMProfile(p Profile) []float64 {
	n := len(p.ElevM)
	pfl := make([]float64, n+2)
	pfl[0] = float64(n - 1)
	pfl[1] = p.DistKm[n-1] * 1000 / float64(n-1)
	copy(pfl[2:], p.ElevM)
	return pfl
}

// ITMP2P runs point-to-point mode: structural heights above ground (m),
// pfl = [intervals, step m, elevations...], frequency MHz.
func ITMP2P(hTx, hRx float64, pfl []float64, fMHz float64, par ITMParams) (ITMResult, error) {
	var r ITMResult
	if err := itmValidate(hTx, hRx, fMHz, par); err != nil {
		return r, err
	}
	np := int(pfl[0])
	if np < 2 || len(pfl) < np+3 {
		return r, errors.New("itm: profile too short")
	}
	p10 := int(0.1 * float64(np))
	var hSys float64
	for i := p10; i <= np-p10; i++ {
		hSys += pfl[i+2]
	}
	hSys /= float64(np - 2*p10 + 1)
	zg, gammaE, ns := itmInitP2P(fMHz, hSys, par.N0, par.Pol, par.Epsilon, par.Sigma)
	h := [2]float64{hTx, hRx}
	theta, dHzn, he, dh, d := itmQuickPfl(pfl, gammaE, h)
	var warn uint32
	aref, mode, err := itmLongleyRice(theta, fMHz, zg, dHzn, he, gammaE, ns, dh, h, d, modeP2P, &warn)
	if err != nil {
		return r, err
	}
	afs := itmFreeSpace(d, fMHz)
	v := itmVariability(par.Time, par.Location, par.Situation, he, dh, fMHz, d, aref, par.Climate, par.MDVar, &warn)
	r = ITMResult{LossDB: v + afs, FreeSpaceDB: afs, ExcessDB: v, RefDB: aref, DeltaHm: dh, HeM: he, Ns: ns, ThetaHzn: theta, Warnings: warn,
		HznKm: [2]float64{dHzn[0] / 1000, dHzn[1] / 1000}}
	r.Mode = [...]string{"", "line of sight", "diffraction", "troposcatter"}[mode]
	return r, nil
}

func itmValidate(hTx, hRx, f float64, p ITMParams) error {
	switch {
	case hTx < 0.5 || hTx > 3000 || hRx < 0.5 || hRx > 3000:
		return errors.New("itm: terminal height must be 0.5–3000 m")
	case p.Climate < 1 || p.Climate > 7:
		return errors.New("itm: climate must be 1–7")
	case p.N0 < 250 || p.N0 > 400:
		return errors.New("itm: N0 must be 250–400")
	case f < 20 || f > 20000:
		return errors.New("itm: frequency must be 20–20000 MHz")
	case p.Pol != 0 && p.Pol != 1:
		return errors.New("itm: polarization must be 0 or 1")
	case p.Epsilon < 1 || p.Sigma <= 0:
		return errors.New("itm: bad ground constants")
	case p.Time <= 0 || p.Time >= 100 || p.Location <= 0 || p.Location >= 100 || p.Situation <= 0 || p.Situation >= 100:
		return errors.New("itm: time, location and situation must be in (0, 100)")
	}
	m := p.MDVar % 10
	if p.MDVar < 0 || p.MDVar > 33 || m > 3 {
		return errors.New("itm: bad mdvar")
	}
	return nil
}

func itmInitP2P(f, hSys, n0 float64, pol int, eps, sigma float64) (complex128, float64, float64) {
	const gammaA = 157e-9
	ns := n0
	if hSys != 0 {
		ns = n0 * math.Exp(-hSys/9460.0)
	}
	gammaE := gammaA * (1.0 - 0.04665*math.Exp(ns/179.3))
	epR := complex(eps, 18000*sigma/f)
	zg := cmplx.Sqrt(epR - 1.0)
	if pol == 1 {
		zg = zg / epR
	}
	return zg, gammaE, ns
}

func itmQuickPfl(pfl []float64, gammaE float64, h [2]float64) (theta, dHzn, he [2]float64, dh, d float64) {
	d = pfl[0] * pfl[1]
	np := int(pfl[0])
	ae := 1 / gammaE
	theta, dHzn = itmFindHorizons(pfl, ae, h)
	dStart := math.Min(15.0*h[0], 0.1*dHzn[0])
	dEnd := d - math.Min(15.0*h[1], 0.1*dHzn[1])
	dh = itmDeltaH(pfl, dStart, dEnd)
	if dHzn[0]+dHzn[1] > 1.5*d {
		fitTx, fitRx := itmLSQ(pfl, dStart, dEnd)
		he[0] = h[0] + math.Max(pfl[2]-fitTx, 0)
		he[1] = h[1] + math.Max(pfl[np+2]-fitRx, 0)
		for i := 0; i < 2; i++ {
			dHzn[i] = math.Sqrt(2.0*he[i]*ae) * math.Exp(-0.07*math.Sqrt(dh/math.Max(he[i], 5.0)))
		}
		if comb := dHzn[0] + dHzn[1]; comb <= d {
			q := math.Pow(d/comb, 2)
			for i := 0; i < 2; i++ {
				he[i] *= q
				dHzn[i] = math.Sqrt(2.0*he[i]*ae) * math.Exp(-0.07*math.Sqrt(dh/math.Max(he[i], 5.0)))
			}
		}
		for i := 0; i < 2; i++ {
			q := math.Sqrt(2.0 * he[i] * ae)
			theta[i] = (0.65*dh*(q/dHzn[i]-1.0) - 2.0*he[i]) / q
		}
	} else {
		fitTx, _ := itmLSQ(pfl, dStart, 0.9*dHzn[0])
		he[0] = h[0] + math.Max(pfl[2]-fitTx, 0)
		_, fitRx := itmLSQ(pfl, d-0.9*dHzn[1], dEnd)
		he[1] = h[1] + math.Max(pfl[np+2]-fitRx, 0)
	}
	return
}

func itmFindHorizons(pfl []float64, ae float64, h [2]float64) (theta, dHzn [2]float64) {
	np := int(pfl[0])
	xi := pfl[1]
	d := pfl[0] * pfl[1]
	zTx := pfl[2] + h[0]
	zRx := pfl[np+2] + h[1]
	theta[0] = (zRx-zTx)/d - d/(2*ae)
	theta[1] = -(zRx-zTx)/d - d/(2*ae)
	dHzn[0], dHzn[1] = d, d
	dTx, dRx := 0.0, d
	for i := 1; i < np; i++ {
		dTx += xi
		dRx -= xi
		tTx := (pfl[i+2]-zTx)/dTx - dTx/(2*ae)
		tRx := -(zRx-pfl[i+2])/dRx - dRx/(2*ae)
		if tTx > theta[0] {
			theta[0], dHzn[0] = tTx, dTx
		}
		if tRx > theta[1] {
			theta[1], dHzn[1] = tRx, dRx
		}
	}
	return
}

func itmDeltaH(pfl []float64, dStart, dEnd float64) float64 {
	np := int(pfl[0])
	xStart := dStart / pfl[1]
	xEnd := dEnd / pfl[1]
	if xEnd-xStart < 2.0 {
		return 0
	}
	p10 := int(0.1 * (xEnd - xStart + 8.0))
	p10 = min(max(4, p10), 25)
	n := 10*p10 - 5
	p90 := n - p10
	npS := float64(n - 1)
	s := make([]float64, n+2)
	s[0], s[1] = npS, 1.0
	xEnd = (xEnd - xStart) / npS
	i := int(xStart)
	xStart -= float64(float32(float64(i) + 1.0))
	for j := 0; j < n; j++ {
		for xStart > 0.0 && i+1 < np {
			xStart--
			i++
		}
		s[j+2] = pfl[i+3] + (pfl[i+3]-pfl[i+2])*xStart
		xStart += xEnd
	}
	y1, y2 := itmLSQ(s, 0.0, npS)
	y2 = (y2 - y1) / npS
	diffs := make([]float64, n)
	for j := 0; j < n; j++ {
		diffs[j] = s[j+2] - y1
		y1 += y2
	}
	sort.Sort(sort.Reverse(sort.Float64Slice(diffs)))
	q10, q90 := diffs[p10-1], diffs[p90]
	dhd := q10 - q90
	return dhd / (1.0 - 0.8*math.Exp(-(dEnd-dStart)/50e3))
}

func fdim(a, b float64) float64 {
	if a > b {
		return a - b
	}
	return 0
}

func itmLSQ(pfl []float64, dStart, dEnd float64) (fitY1, fitY2 float64) {
	np := int(pfl[0])
	iStart := int(fdim(dStart/pfl[1], 0.0))
	iEnd := np - int(fdim(float64(np), dEnd/pfl[1]))
	if iEnd <= iStart {
		iStart = int(fdim(float64(iStart), 1.0))
		iEnd = np - int(fdim(float64(np), float64(iEnd)+1.0))
	}
	xLen := float64(iEnd - iStart)
	mid := -0.5 * xLen
	midEnd := float64(iEnd) + mid
	sumY := 0.5 * (pfl[iStart+2] + pfl[iEnd+2])
	scaled := 0.5 * (pfl[iStart+2] - pfl[iEnd+2]) * mid
	for i := 2; float64(i) <= xLen; i++ {
		iStart++
		mid++
		sumY += pfl[iStart+2]
		scaled += pfl[iStart+2] * mid
	}
	sumY /= xLen
	scaled = scaled * 12.0 / ((xLen*xLen + 2.0) * xLen)
	fitY1 = sumY - scaled*midEnd
	fitY2 = sumY + scaled*(float64(np)-midEnd)
	return
}

func itmFreeSpace(d, f float64) float64 {
	return 32.45 + 20.0*math.Log10(f) + 20.0*math.Log10(d/1000.0)
}

func itmLongleyRice(theta [2]float64, f float64, zg complex128, dHzn, he [2]float64, gammaE, ns, dh float64, h [2]float64, d float64, mode int, warn *uint32) (float64, int, error) {
	ae := 1 / gammaE
	var dHznS [2]float64
	for i := 0; i < 2; i++ {
		dHznS[i] = math.Sqrt(2.0 * he[i] * ae)
	}
	dsML := dHznS[0] + dHznS[1]
	dML := dHzn[0] + dHzn[1]
	thetaLOS := -math.Max(theta[0]+theta[1], -dML/ae)
	if math.Abs(theta[0]) > 200e-3 || math.Abs(theta[1]) > 200e-3 {
		*warn |= 1 // horizon angle
	}
	if dHzn[0] < 0.1*dHznS[0] || dHzn[1] < 0.1*dHznS[1] || dHzn[0] > 3.0*dHznS[0] || dHzn[1] > 3.0*dHznS[1] {
		*warn |= 2 // horizon distance
	}
	if ns < 150 || ns > 400 {
		return 0, 0, errors.New("itm: surface refractivity out of range")
	}
	if ae < 4000000 || ae > 13333333 {
		return 0, 0, errors.New("itm: effective earth radius out of range")
	}
	if real(zg) <= math.Abs(imag(zg)) {
		return 0, 0, errors.New("itm: ground impedance out of range")
	}
	k := math.Pow(ae*ae/f, 1.0/3.0)
	d3 := math.Max(dsML, dML+5.0*k)
	d4 := d3 + 10.0*k
	a3 := itmDiffraction(d3, dHzn, he, zg, ae, dh, h, mode, thetaLOS, dsML, f)
	a4 := itmDiffraction(d4, dHzn, he, zg, ae, dh, h, mode, thetaLOS, dsML, f)
	md := (a4 - a3) / (d4 - d3)
	ad0 := a3 - md*d3
	if d < math.Abs(he[0]-he[1])/200e-3 || d < 1e3 || d > 1000e3 {
		*warn |= 4 // path distance
	}
	var aref float64
	var prop int
	if d < dsML {
		asML := dsML*md + ad0
		d0 := 0.04 * f * he[0] * he[1]
		var d1 float64
		if ad0 >= 0.0 {
			d0 = math.Min(d0, 0.5*dML)
			d1 = d0 + 0.25*(dML-d0)
		} else {
			d1 = math.Max(-ad0/md, 0.25*dML)
		}
		a1 := itmLOS(d1, he, zg, dh, md, ad0, dsML, f)
		flag := false
		var k1, k2 float64
		if d0 < d1 {
			a0 := itmLOS(d0, he, zg, dh, md, ad0, dsML, f)
			q := math.Log(dsML / d0)
			k2 = math.Max(0.0, ((dsML-d0)*(a1-a0)-(d1-d0)*(asML-a0))/((dsML-d0)*math.Log(d1/d0)-(d1-d0)*q))
			flag = ad0 > 0.0 || k2 > 0.0
			if flag {
				k1 = (asML - a0 - k2*q) / (dsML - d0)
				if k1 < 0.0 {
					k1 = 0.0
					k2 = fdim(asML, a0) / q
					if k2 == 0.0 {
						k1 = md
					}
				}
			}
		}
		if !flag {
			k1 = fdim(asML, a1) / (dsML - d1)
			k2 = 0.0
			if k1 == 0.0 {
				k1 = md
			}
		}
		ao := asML - k1*dsML - k2*math.Log(dsML)
		aref = ao + k1*d + k2*math.Log(d)
		prop = propLOS
	} else {
		d5 := dML + 200e3
		d6 := dML + 400e3
		h0 := -1.0
		a6 := itmTropo(d6, theta, dHzn, he, ae, ns, f, thetaLOS, &h0)
		a5 := itmTropo(d5, theta, dHzn, he, ae, ns, f, thetaLOS, &h0)
		var ms, as0, dx float64
		if a5 < 1000.0 {
			ms = (a6 - a5) / 200e3
			dx = math.Max(math.Max(dsML, dML+1.088*k*math.Log(f)), (a5-ad0-ms*d5)/(md-ms))
			as0 = (md-ms)*dx + ad0
		} else {
			ms, as0, dx = md, ad0, 10e6
		}
		if d > dx {
			aref, prop = ms*d+as0, propTropo
		} else {
			aref, prop = md*d+ad0, propDiff
		}
	}
	return math.Max(aref, 0.0), prop, nil
}

func itmDiffraction(d float64, dHzn, he [2]float64, zg complex128, ae, dh float64, h [2]float64, mode int, thetaLOS, dsML, f float64) float64 {
	ak := itmKnifeEdge(d, f, ae, thetaLOS, dHzn)
	ase := itmSmoothEarth(d, f, ae, thetaLOS, dHzn, he, zg)
	sigH := itmSigmaH(itmRough(dsML, dh))
	afo := math.Min(15.0, 5*math.Log10(1.0+1e-5*h[0]*h[1]*f*sigH))
	dhd := itmRough(d, dh)
	q := h[0] * h[1]
	qk := he[0]*he[1] - q
	if mode == modeP2P {
		q += 10.0
	}
	term1 := math.Sqrt(1.0 + qk/q)
	dML := dHzn[0] + dHzn[1]
	q = (term1 + (-thetaLOS*ae+dML)/d) * math.Min(dhd*f/47.7, 6283.2)
	w := 25.1 / (25.1 + math.Sqrt(q))
	return w*ase + (1.0-w)*ak + afo
}

func itmFresnel(v2 float64) float64 {
	if v2 < 5.76 {
		return 6.02 + 9.11*math.Sqrt(v2) - 1.27*v2
	}
	return 12.953 + 10*math.Log10(v2)
}

func itmKnifeEdge(d, f, ae, thetaLOS float64, dHzn [2]float64) float64 {
	dML := dHzn[0] + dHzn[1]
	thNLOS := d/ae - thetaLOS
	dNLOS := d - dML
	v1 := 0.0795775 * (f / 47.7) * thNLOS * thNLOS * dHzn[0] * dNLOS / (dNLOS + dHzn[0])
	v2 := 0.0795775 * (f / 47.7) * thNLOS * thNLOS * dHzn[1] * dNLOS / (dNLOS + dHzn[1])
	return itmFresnel(v1) + itmFresnel(v2)
}

func itmSmoothEarth(d, f, ae, thetaLOS float64, dHzn, he [2]float64, zg complex128) float64 {
	var a, dk, K, B0, x, C0 [3]float64
	thNLOS := d/ae - thetaLOS
	dML := dHzn[0] + dHzn[1]
	a[0] = (d - dML) / (d/ae - thetaLOS)
	a[1] = 0.5 * dHzn[0] * dHzn[0] / he[0]
	a[2] = 0.5 * dHzn[1] * dHzn[1] / he[1]
	dk[0] = a[0] * thNLOS / 1000.0
	dk[1] = dHzn[0] / 1000.0
	dk[2] = dHzn[1] / 1000.0
	for i := 0; i < 3; i++ {
		C0[i] = math.Pow((4.0/3.0)*itmA0/a[i], itmThird)
		K[i] = 0.017778 * C0[i] * math.Pow(f, -itmThird) / cmplx.Abs(zg)
		B0[i] = 1.607 - K[i]
	}
	x[1] = B0[1] * C0[1] * C0[1] * math.Pow(f, itmThird) * dk[1]
	x[2] = B0[2] * C0[2] * C0[2] * math.Pow(f, itmThird) * dk[2]
	x[0] = B0[0]*C0[0]*C0[0]*math.Pow(f, itmThird)*dk[0] + x[1] + x[2]
	f0 := itmHeightFn(x[1], K[1])
	f1 := itmHeightFn(x[2], K[2])
	g := 0.05751*x[0] - 10.0*math.Log10(x[0])
	return g - f0 - f1 - 20
}

func itmHeightFn(x, K float64) float64 {
	var r float64
	if x < 200.0 {
		w := -math.Log(K)
		if K < 1e-5 || x*w*w*w > 5495.0 {
			r = -117.0
			if x > 1.0 {
				r = 17.372*math.Log(x) + r
			}
		} else {
			r = 2.5e-5*x*x/K - 8.686*w - 15.0
		}
	} else {
		r = 0.05751*x - 4.343*math.Log(x)
		if x < 2000 {
			w := 0.0134 * x * math.Exp(-0.005*x)
			r = (1.0-w)*r + w*(17.372*math.Log(x)-117.0)
		}
	}
	return r
}

func itmRough(d, dh float64) float64 { return dh * (1.0 - 0.8*math.Exp(-d/50e3)) }

func itmSigmaH(dh float64) float64 { return 0.78 * dh * math.Exp(-0.5*math.Pow(dh, 0.25)) }

func itmLOS(d float64, he [2]float64, zg complex128, dh, md, ad0, dsML, f float64) float64 {
	sigH := itmSigmaH(itmRough(d, dh))
	wn := f / 47.7
	sinPsi := (he[0] + he[1]) / math.Sqrt(d*d+(he[0]+he[1])*(he[0]+he[1]))
	re := (complex(sinPsi, 0) - zg) / (complex(sinPsi, 0) + zg) * complex(math.Exp(-math.Min(10.0, wn*sigH*sinPsi)), 0)
	q := real(re)*real(re) + imag(re)*imag(re)
	if q < 0.25 || q < sinPsi {
		re = re * complex(math.Sqrt(sinPsi/q), 0)
	}
	dphi := wn * 2.0 * he[0] * he[1] / d
	if dphi > math.Pi/2.0 {
		dphi = math.Pi - (math.Pi/2.0)*(math.Pi/2.0)/dphi
	}
	rr := complex(math.Cos(dphi), -math.Sin(dphi)) + re
	at := -10 * math.Log10(real(rr)*real(rr)+imag(rr)*imag(rr))
	ad := md*d + ad0
	w := 1 / (1 + f*dh/math.Max(10e3, dsML))
	return w*at + (1-w)*ad
}

func itmFFn(td float64) float64 {
	a := [3]float64{133.4, 104.6, 71.8}
	b := [3]float64{0.332e-3, 0.212e-3, 0.157e-3}
	c := [3]float64{-10, -2.5, 5}
	i := 2
	if td <= 10e3 {
		i = 0
	} else if td <= 70e3 {
		i = 1
	}
	return a[i] + b[i]*td + c[i]*math.Log10(td)
}

func itmH0Curve(j int, r float64) float64 {
	a := [5]float64{25.0, 80.0, 177.0, 395.0, 705.0}
	b := [5]float64{24.0, 45.0, 68.0, 80.0, 105.0}
	return 10 * math.Log10(1+a[j]*math.Pow(1/r, 4)+b[j]*math.Pow(1.0/r, 2))
}

func itmH0(r, etaS float64) float64 {
	etaS = math.Min(math.Max(etaS, 1), 5)
	i := int(etaS)
	q := etaS - float64(i)
	res := itmH0Curve(i-1, r)
	if q != 0.0 {
		res = (1.0-q)*res + q*itmH0Curve(i, r)
	}
	return res
}

func itmTropo(d float64, theta, dHzn, he [2]float64, ae, ns, f, thetaLOS float64, h0 *float64) float64 {
	var H0 float64
	wn := f / 47.7
	if *h0 > 15.0 {
		H0 = *h0
	} else {
		ad := dHzn[0] - dHzn[1]
		rr := he[1] / he[0]
		if ad < 0.0 {
			ad = -ad
			rr = 1.0 / rr
		}
		th := theta[0] + theta[1] + d/ae
		r1 := 2.0 * wn * th * he[0]
		r2 := 2.0 * wn * th * he[1]
		if r1 < 0.2 && r2 < 0.2 {
			return 1001
		}
		s := (d - ad) / (d + ad)
		q := math.Min(math.Max(0.1, rr/s), 10.0)
		s = math.Max(0.1, s)
		h0m := (d - ad) * (d + ad) * th * 0.25 / d
		const z0, z1 = 1.7556e3, 8.0e3
		etaS := (h0m / z0) * (1.0 + (0.031-ns*2.32e-3+ns*ns*5.67e-6)*math.Exp(-math.Pow(math.Min(1.7, h0m/z1), 6)))
		h00 := (itmH0(r1, etaS) + itmH0(r2, etaS)) / 2
		dH0 := math.Min(h00, 6.0*(0.6-math.Log10(math.Max(etaS, 1.0)))*math.Log10(s)*math.Log10(q))
		H0 = math.Max(h00+dH0, 0.0)
		if etaS < 1.0 {
			H0 = etaS*H0 + (1.0-etaS)*10*math.Log10(math.Pow((1.0+math.Sqrt2/r1)*(1.0+math.Sqrt2/r2), 2)*(r1+r2)/(r1+r2+2*math.Sqrt2))
		}
		if H0 > 15.0 && *h0 >= 0.0 {
			H0 = *h0
		}
	}
	*h0 = H0
	th := d/ae - thetaLOS
	const d0, hm = 40e3, 47.7
	return itmFFn(th*d) + 10*math.Log10(wn*hm*math.Pow(th, 4)) - 0.1*(ns-301.0)*math.Exp(-th*d/d0) + H0
}

func itmInvQ(q float64) float64 {
	const c0, c1, c2 = 2.515516, 0.802853, 0.010328
	const d1, d2, d3 = 1.432788, 0.189269, 0.001308
	x := q
	if q > 0.5 {
		x = 1.0 - x
	}
	tx := math.Sqrt(-2.0 * math.Log(x))
	zeta := ((c2*tx+c1)*tx + c0) / (((d3*tx+d2)*tx+d1)*tx + 1.0)
	r := tx - zeta
	if q > 0.5 {
		r = -r
	}
	return r
}

func itmCurve(c1, c2, x1, x2, x3, de float64) float64 {
	return (c1 + c2/(1.0+math.Pow((de-x2)/x3, 2))) * (math.Pow(de/x1, 2)) / (1.0 + math.Pow(de/x1, 2))
}

func itmVariability(tm, loc, sit float64, he [2]float64, dh, f, d, aref float64, climate, mdvar int, warn *uint32) float64 {
	allYear := [5][7]float64{
		{-9.67, -0.62, 1.26, -9.21, -0.62, -0.39, 3.15},
		{12.7, 9.19, 15.5, 9.05, 9.19, 2.86, 857.9},
		{144.9e3, 228.9e3, 262.6e3, 84.1e3, 228.9e3, 141.7e3, 2222.e3},
		{190.3e3, 205.2e3, 185.2e3, 101.1e3, 205.2e3, 315.9e3, 164.8e3},
		{133.8e3, 143.6e3, 99.8e3, 98.6e3, 143.6e3, 167.4e3, 116.3e3},
	}
	bsm1 := [7]float64{2.13, 2.66, 6.11, 1.98, 2.68, 6.86, 8.51}
	bsm2 := [7]float64{159.5, 7.67, 6.65, 13.11, 7.16, 10.38, 169.8}
	xsm1 := [7]float64{762.2e3, 100.4e3, 138.2e3, 139.1e3, 93.7e3, 187.8e3, 609.8e3}
	xsm2 := [7]float64{123.6e3, 172.5e3, 242.2e3, 132.7e3, 186.8e3, 169.6e3, 119.9e3}
	xsm3 := [7]float64{94.5e3, 136.4e3, 178.6e3, 193.5e3, 133.5e3, 108.9e3, 106.6e3}
	bsp1 := [7]float64{2.11, 6.87, 10.08, 3.68, 4.75, 8.58, 8.43}
	bsp2 := [7]float64{102.3, 15.53, 9.60, 159.3, 8.12, 13.97, 8.19}
	xsp1 := [7]float64{636.9e3, 138.7e3, 165.3e3, 464.4e3, 93.2e3, 216.0e3, 136.2e3}
	xsp2 := [7]float64{134.8e3, 143.7e3, 225.7e3, 93.1e3, 135.9e3, 152.0e3, 188.5e3}
	xsp3 := [7]float64{95.6e3, 98.6e3, 129.7e3, 94.2e3, 113.4e3, 122.7e3, 122.9e3}
	cD := [7]float64{1.224, 0.801, 1.380, 1.000, 1.224, 1.518, 1.518}
	zD := [7]float64{1.282, 2.161, 1.282, 20.0, 1.282, 1.282, 1.282}
	bfm1 := [7]float64{1.0, 1.0, 1.0, 1.0, 0.92, 1.0, 1.0}
	bfm2 := [7]float64{0.0, 0.0, 0.0, 0.0, 0.25, 0.0, 0.0}
	bfm3 := [7]float64{0.0, 0.0, 0.0, 0.0, 1.77, 0.0, 0.0}
	bfp1 := [7]float64{1.0, 0.93, 1.0, 0.93, 0.93, 1.0, 1.0}
	bfp2 := [7]float64{0.0, 0.31, 0.0, 0.19, 0.31, 0.0, 0.0}
	bfp3 := [7]float64{0.0, 2.00, 0.0, 1.79, 2.00, 0.0, 0.0}

	zT := itmInvQ(tm / 100)
	zL := itmInvQ(loc / 100)
	zS := itmInvQ(sit / 100)
	c := climate - 1
	wn := f / 47.7
	dex := math.Sqrt(2*itmA9000*he[0]) + math.Sqrt(2*itmA9000*he[1]) + math.Pow(575.7e12/wn, itmThird)
	var de float64
	if d < dex {
		de = 130e3 * d / dex
	} else {
		de = 130e3 + d - dex
	}
	m := mdvar
	plus20 := m >= 20
	if plus20 {
		m -= 20
	}
	sigS := 0.0
	if !plus20 {
		sigS = 5.0 + 3.0*math.Exp(-de/100e3)
	}
	plus10 := m >= 10
	if plus10 {
		m -= 10
	}
	vmed := itmCurve(allYear[0][c], allYear[1][c], allYear[2][c], allYear[3][c], allYear[4][c], de)
	switch m {
	case 0:
		zT, zL = zS, zS
	case 1:
		zL = zS
	case 2:
		zL = zT
	}
	if math.Abs(zT) > 3.10 || math.Abs(zL) > 3.10 || math.Abs(zS) > 3.10 {
		*warn |= 8
	}
	sigL := 0.0
	if !plus10 {
		dhd := itmRough(d, dh)
		sigL = 10.0 * wn * dhd / (wn*dhd + 13.0)
	}
	yL := sigL * zL
	q := math.Log(0.133 * wn)
	gm := bfm1[c] + bfm2[c]/(math.Pow(bfm3[c]*q, 2)+1.0)
	gp := bfp1[c] + bfp2[c]/(math.Pow(bfp3[c]*q, 2)+1.0)
	sigTm := itmCurve(bsm1[c], bsm2[c], xsm1[c], xsm2[c], xsm3[c], de) * gm
	sigTp := itmCurve(bsp1[c], bsp2[c], xsp1[c], xsp2[c], xsp3[c], de) * gp
	sigTD := cD[c] * sigTp
	tgtd := (sigTp - sigTD) * zD[c]
	var sigT float64
	switch {
	case zT < 0.0:
		sigT = sigTm
	case zT <= zD[c]:
		sigT = sigTp
	default:
		sigT = sigTD + tgtd/zT
	}
	yT := sigT * zT
	ysTmp := sigS*sigS + yT*yT/(7.8+zS*zS) + yL*yL/(24.0+zS*zS)
	var yR, yS float64
	switch m {
	case 0:
		yR, yS = 0, math.Sqrt(sigT*sigT+sigL*sigL+ysTmp)*zS
	case 1:
		yR, yS = yT, math.Sqrt(sigL*sigL+ysTmp)*zS
	case 2:
		yR, yS = math.Sqrt(sigT*sigT+sigL*sigL)*zT, math.Sqrt(ysTmp)*zS
	default:
		yR, yS = yT+yL, math.Sqrt(ysTmp)*zS
	}
	res := aref - vmed - yR - yS
	if res < 0.0 {
		res = res * (29.0 - res) / (29.0 - 10.0*res)
	}
	return res
}

// ITMPath runs ITM on a profile from Analyse's conventions: antenna
// heights in m AMSL at the profile's first and last points. Heights under
// 0.5 m above the DEM ground are raised to 0.5 m (the model's floor).
func ITMPath(p Profile, aAMSL, bAMSL, freqHz float64, par ITMParams) (ITMResult, error) {
	n := len(p.ElevM)
	if n < 3 {
		return ITMResult{}, errors.New("itm: profile too short")
	}
	ha := math.Max(aAMSL-p.ElevM[0], 0.5)
	hb := math.Max(bAMSL-p.ElevM[n-1], 0.5)
	return ITMP2P(ha, hb, ITMProfile(p), freqHz/1e6, par)
}
