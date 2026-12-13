package dsp

// Measurements on spectra and raw IQ: what a window costs you, where the
// floor and the carrier are, how wide a signal is, how far off frequency it
// is, and how clean the dongle's IQ is. Everything is relative to full
// scale (dBFS); nothing here is calibrated to dBm.

import (
	"math"
	"math/cmplx"
	"sort"
)

// WindowInfo describes what a window does to a spectrum of size N.
type WindowInfo struct {
	Name         string  `json:"name"`
	N            int     `json:"n"`
	CoherentGain float64 `json:"coherent_gain"` // Σw/N: amplitude gain on a bin-centred tone
	ENBWBins     float64 `json:"enbw_bins"`     // N·Σw²/(Σw)²: noise bandwidth of one bin, in bins
	ScallopDB    float64 `json:"scallop_db"`    // loss for a tone halfway between two bins
}

// Window measures the window MakeWindow builds. MakeWindow normalises
// the sum to 1; these use the raw coefficients, as the textbooks quote them.
func Window(kind string, n int) WindowInfo {
	var s1, s2 float64
	var half complex128
	for i := 0; i < n; i++ {
		x := 2 * math.Pi * float64(i) / float64(n)
		var v float64
		if kind == Hann {
			v = 0.5 - 0.5*math.Cos(x)
		} else {
			v = 0.35875 - 0.48829*math.Cos(x) + 0.14128*math.Cos(2*x) - 0.01168*math.Cos(3*x)
		}
		s1 += v
		s2 += v * v
		half += complex(v, 0) * cmplx.Exp(complex(0, -math.Pi*float64(i)/float64(n)))
	}
	return WindowInfo{Name: kind, N: n, CoherentGain: s1 / float64(n),
		ENBWBins: float64(n) * s2 / (s1 * s1), ScallopDB: -20 * math.Log10(cmplx.Abs(half)/s1)}
}

// ProcessingGainDB is how far a bin-centred tone stands above the noise
// floor per bin, compared with the same SNR measured over the whole band.
// For complex IQ the noise spreads over all N bins, so it is 10·log10(N);
// for a real signal it is 10·log10(N/2). The window takes back ENBW of it.
func ProcessingGainDB(n int, complexIQ bool) float64 {
	if complexIQ {
		return 10 * math.Log10(float64(n))
	}
	return 10 * math.Log10(float64(n)/2)
}

// Median of a copy of x.
func Median(x []float64) float64 {
	if len(x) == 0 {
		return math.NaN()
	}
	t := append([]float64(nil), x...)
	sort.Float64s(t)
	return t[len(t)/2]
}

// DB is 10·log10 with a floor so zero power doesn't become -Inf.
func DB(p float64) float64 { return 10 * math.Log10(p+1e-20) }

// PeakInterp returns the interpolated position of the largest bin in
// lin[a:b] (fractional bin index into lin) and its power in dB, fitting a
// parabola through the dB values of the peak and its neighbours.
func PeakInterp(lin []float64, a, b int) (pos, db float64) {
	if a < 0 {
		a = 0
	}
	if b > len(lin) {
		b = len(lin)
	}
	if b <= a {
		return math.NaN(), math.NaN()
	}
	k := a
	for i := a; i < b; i++ {
		if lin[i] > lin[k] {
			k = i
		}
	}
	if k == 0 || k == len(lin)-1 {
		return float64(k), DB(lin[k])
	}
	y0, y1, y2 := DB(lin[k-1]), DB(lin[k]), DB(lin[k+1])
	den := y0 - 2*y1 + y2
	if den == 0 {
		return float64(k), y1
	}
	d := 0.5 * (y0 - y2) / den
	return float64(k) + d, y1 - 0.25*(y0-y2)*d
}

// BandStats is a measurement of one band of a DC-centred spectrum.
type BandStats struct {
	PowerDB    float64 `json:"power_db"`    // total power in the band, dBFS
	ExcessDB   float64 `json:"excess_db"`   // band power over the same band of floor (in-band SNR)
	OBWHz      float64 `json:"obw_hz"`      // occupied bandwidth: 99 % of the power above the floor
	CentroidHz float64 `json:"centroid_hz"` // power-weighted mean frequency of the excess, relative to DC
	PeakHz     float64 `json:"peak_hz"`     // interpolated peak, relative to DC
	PeakDB     float64 `json:"peak_db"`     // peak bin, dBFS
}

// Band measures lin[a:b] (bins of binHz, DC at len(lin)/2) against a
// per-bin noise floor (linear).
func Band(lin []float64, binHz, floor float64, a, b int) BandStats {
	if a < 0 {
		a = 0
	}
	if b > len(lin) {
		b = len(lin)
	}
	n := len(lin)
	var st BandStats
	if b <= a {
		return BandStats{PowerDB: math.NaN(), ExcessDB: math.NaN(), OBWHz: math.NaN(), CentroidHz: math.NaN(), PeakHz: math.NaN(), PeakDB: math.NaN()}
	}
	var tot, ex, mom float64
	exc := make([]float64, b-a)
	for i := a; i < b; i++ {
		tot += lin[i]
		e := lin[i] - floor
		if e < 0 {
			e = 0
		}
		exc[i-a] = e
		ex += e
		mom += e * (float64(i) - float64(n/2))
	}
	st.PowerDB = DB(tot)
	st.ExcessDB = DB(tot) - DB(floor*float64(b-a))
	pos, pdb := PeakInterp(lin, a, b)
	st.PeakHz, st.PeakDB = (pos-float64(n/2))*binHz, pdb
	if ex <= 0 {
		st.OBWHz, st.CentroidHz = 0, math.NaN()
		return st
	}
	st.CentroidHz = mom / ex * binHz
	st.OBWHz = occupied(exc, 0.99) * binHz
	return st
}

// occupied is the width in bins holding frac of the power, cutting
// (1-frac)/2 off each end, with linear interpolation inside the edge bins.
func occupied(p []float64, frac float64) float64 {
	var tot float64
	for _, v := range p {
		tot += v
	}
	cut := tot * (1 - frac) / 2
	edge := func(get func(int) float64) float64 {
		var acc float64
		for i := 0; i < len(p); i++ {
			v := get(i)
			if acc+v >= cut {
				if v == 0 {
					return float64(i)
				}
				return float64(i) + (cut-acc)/v
			}
			acc += v
		}
		return float64(len(p))
	}
	lo := edge(func(i int) float64 { return p[i] })
	hi := float64(len(p)) - edge(func(i int) float64 { return p[len(p)-1-i] })
	if hi < lo {
		return 0
	}
	return hi - lo
}

// ---------------------------------------------------------------- raw IQ

// IQAccum gathers statistics of rtl-sdr u8 IQ: clipping, DC offset and the
// I/Q amplitude and phase imbalance that sets the image rejection.
type IQAccum struct {
	n, clip               int64
	si, sq, sii, sqq, siq float64
}

// AddU8 adds interleaved u8 IQ.
func (a *IQAccum) AddU8(b []byte) {
	var si, sq, sii, sqq, siq float64
	var clip int64
	for i := 0; i+1 < len(b); i += 2 {
		bi, bq := b[i], b[i+1]
		if bi == 0 || bi == 255 || bq == 0 || bq == 255 {
			clip++
		}
		x, y := (float64(bi)-127.5)/128, (float64(bq)-127.5)/128
		si += x
		sq += y
		sii += x * x
		sqq += y * y
		siq += x * y
	}
	a.n += int64(len(b) / 2)
	a.clip += clip
	a.si += si
	a.sq += sq
	a.sii += sii
	a.sqq += sqq
	a.siq += siq
}

// AddIQ adds complex samples already scaled to ±1 (used by tests).
func (a *IQAccum) AddIQ(x []complex64) {
	for _, v := range x {
		i, q := float64(real(v)), float64(imag(v))
		a.si += i
		a.sq += q
		a.sii += i * i
		a.sqq += q * q
		a.siq += i * q
		if math.Abs(i) >= 0.996 || math.Abs(q) >= 0.996 {
			a.clip++
		}
	}
	a.n += int64(len(x))
}

// IQStats is the result.
type IQStats struct {
	Samples      int64   `json:"samples"`
	ClipPct      float64 `json:"clip_pct"`         // samples with I or Q at the ADC's end stops
	DCI          float64 `json:"dc_i"`             // mean of I, full scale = 1
	DCQ          float64 `json:"dc_q"`             // mean of Q
	RMSdBFS      float64 `json:"rms_dbfs"`         // total input power after DC removal
	GainImbDB    float64 `json:"gain_imb_db"`      // 20·log10(σI/σQ)
	PhaseImbDeg  float64 `json:"phase_imb_deg"`    // asin(cov(I,Q)/(σI σQ))
	ImageRejDB   float64 `json:"image_rej_db"`     // what that imbalance allows: a tone's image sits this far down
	ImageRejCapd bool    `json:"image_rej_capped"` // better than 80 dB, shown as the cap
}

// Stats estimates imbalance blind, from the second-order statistics of
// whatever the dongle sees (noise and signals are circular when the IQ is
// balanced, so any I/Q power difference or correlation is the hardware's).
func (a *IQAccum) Stats() IQStats {
	if a.n == 0 {
		return IQStats{}
	}
	n := float64(a.n)
	mi, mq := a.si/n, a.sq/n
	vi, vq := a.sii/n-mi*mi, a.sqq/n-mq*mq
	cov := a.siq/n - mi*mq
	st := IQStats{Samples: a.n, ClipPct: 100 * float64(a.clip) / n, DCI: mi, DCQ: mq, RMSdBFS: DB(vi + vq)}
	if vi <= 0 || vq <= 0 {
		return st
	}
	g := math.Sqrt(vq / vi)
	phi := math.Asin(math.Max(-1, math.Min(1, cov/math.Sqrt(vi*vq))))
	st.GainImbDB = -20 * math.Log10(g)
	st.PhaseImbDeg = phi * 180 / math.Pi
	st.ImageRejDB, st.ImageRejCapd = ImageRejection(g, phi)
	return st
}

// ImageRejection for amplitude ratio g and phase error phi (radians):
// IRR = (1 + 2g·cos φ + g²) / (1 − 2g·cos φ + g²), capped at 80 dB.
func ImageRejection(g, phi float64) (float64, bool) {
	num := 1 + 2*g*math.Cos(phi) + g*g
	den := 1 - 2*g*math.Cos(phi) + g*g
	if den <= num*1e-8 {
		return 80, true
	}
	v := 10 * math.Log10(num/den)
	if v > 80 {
		return 80, true
	}
	return v, false
}

// ---------------------------------------------------------------- FM

// FreqHist accumulates instantaneous frequency (from a phase-difference
// discriminator) in fixed buckets, so a capture of any length gives a mean
// carrier offset and deviation percentiles without keeping samples.
type FreqHist struct {
	Step   float64 // Hz per bucket
	Span   float64 // ± Hz covered
	counts []int64
	n      int64
	sum    float64
	prev   complex64
	have   bool
}

// NewFreqHist covers ±span Hz in step-Hz buckets.
func NewFreqHist(step, span float64) *FreqHist {
	return &FreqHist{Step: step, Span: span, counts: make([]int64, int(2*span/step)+1)}
}

// Add discriminates x at rate fs, adding offsetHz (the mixer's own shift)
// to every reading so the histogram is in absolute offset from nominal.
func (f *FreqHist) Add(x []complex64, fs, offsetHz float64) {
	k := fs / (2 * math.Pi)
	for _, v := range x {
		if f.have {
			p := v * complex(real(f.prev), -imag(f.prev))
			hz := math.Atan2(float64(imag(p)), float64(real(p)))*k + offsetHz
			f.sum += hz
			f.n++
			b := int(math.Round((hz + f.Span) / f.Step))
			if b < 0 {
				b = 0
			} else if b >= len(f.counts) {
				b = len(f.counts) - 1
			}
			f.counts[b]++
		}
		f.prev, f.have = v, true
	}
}

// Reset forgets the previous sample (call after a gap in the stream).
func (f *FreqHist) Reset() { f.have = false }

// N is the number of readings.
func (f *FreqHist) N() int64 { return f.n }

// Mean is the average frequency: the carrier offset for FM and AM.
func (f *FreqHist) Mean() float64 {
	if f.n == 0 {
		return math.NaN()
	}
	return f.sum / float64(f.n)
}

// Deviation returns the RMS and the q-quantile (e.g. 0.99) of |f − mean|.
func (f *FreqHist) Deviation(q float64) (rms, pk float64) {
	if f.n == 0 {
		return math.NaN(), math.NaN()
	}
	m := f.Mean()
	var ss float64
	type bd struct {
		d float64
		c int64
	}
	ds := make([]bd, 0, len(f.counts))
	for i, c := range f.counts {
		if c == 0 {
			continue
		}
		hz := float64(i)*f.Step - f.Span
		d := math.Abs(hz - m)
		ss += d * d * float64(c)
		ds = append(ds, bd{d, c})
	}
	sort.Slice(ds, func(i, j int) bool { return ds[i].d < ds[j].d })
	want := int64(math.Ceil(q * float64(f.n)))
	var acc int64
	for _, x := range ds {
		acc += x.c
		if acc >= want {
			pk = x.d
			break
		}
	}
	return math.Sqrt(ss / float64(f.n)), pk
}

// ---------------------------------------------------------------- packing

// Quantize packs dB values into bytes over [lo, hi]; v = lo + b·step.
func Quantize(db []float64, lo, hi float64) ([]byte, float64) {
	if hi <= lo {
		hi = lo + 1
	}
	step := (hi - lo) / 255
	out := make([]byte, len(db))
	for i, v := range db {
		q := (v - lo) / step
		if math.IsNaN(q) || q < 0 {
			q = 0
		} else if q > 255 {
			q = 255
		}
		out[i] = byte(q + 0.5)
	}
	return out, step
}

// ReduceMean averages linear power bins into len(out) groups (for noise
// and wide signals, where the mean is the honest summary; DecimateMaxDB is
// for keeping narrow carriers visible).
func ReduceMean(lin, out []float64) {
	n, m := len(lin), len(out)
	for j := 0; j < m; j++ {
		a, b := j*n/m, (j+1)*n/m
		if b <= a {
			b = a + 1
		}
		var s float64
		for _, v := range lin[a:b] {
			s += v
		}
		out[j] = s / float64(b-a)
	}
}
