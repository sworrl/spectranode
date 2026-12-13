package dsp

// Doppler-aware stacking: find a weak satellite downlink by following the
// frequency the orbit says it is on, instead of waiting for it to be loud
// enough to see in one FFT.
//
// A pass recording is IQ at a fixed tuning. The satellite's carrier moves
// along a Doppler curve (±10 kHz at 70 cm for the ISS) that the TLE
// predicts to a few tens of Hz. StackFrontEnd mixes every block by the
// predicted offset (a phase-continuous NCO re-steered every few ms), so the
// carrier sits still at baseband, decimates, and cuts the result into FFT
// frames. In that de-Dopplered frame the signal stays in the same bins for
// the whole pass, so frames can be added:
//
//   - incoherent stacking (StackAccum): average the power spectra of K
//     frames. The noise floor's mean stays put but its scatter falls by
//     √K, so a band that is a fraction of a dB above the floor becomes a
//     many-sigma detection. Gain for a fixed false-alarm rate ≈ 5·log10(K)
//     dB. This is the one that works for FM: an FM carrier's power is
//     spread over its deviation and comes and goes with the modulation,
//     so the statistic is band power (±a few kHz) over the floor.
//   - coherent (a long FFT, StackFrontEnd with a large size): an N-point
//     FFT puts all of a steady tone into one bin while the noise spreads
//     over N, a 10·log10(N) gain. It only applies to an unmodulated
//     carrier whose residual drift stays inside one bin for the frame.
//
// StackDetect then searches a residual offset range (TLE error plus the
// dongle's ppm error) for the band with the most excess power.

import (
	"math"
	"sort"
)

// DopplerTrack is an expected carrier offset (Hz from the tuned centre)
// sampled every Step seconds from the start of a recording, linearly
// interpolated in between.
type DopplerTrack struct {
	Step float64
	Hz   []float64
}

// At is the offset t seconds into the recording (held at the ends).
func (d *DopplerTrack) At(t float64) float64 {
	if d == nil || len(d.Hz) == 0 {
		return 0
	}
	x := t / d.Step
	if x <= 0 {
		return d.Hz[0]
	}
	i := int(x)
	if i >= len(d.Hz)-1 {
		return d.Hz[len(d.Hz)-1]
	}
	f := x - float64(i)
	return d.Hz[i]*(1-f) + d.Hz[i+1]*f
}

// StackFrame is one de-Dopplered power spectrum: DC (the predicted
// carrier) at index len/2, linear power, T = centre time in seconds.
type StackFrame struct {
	T     float64
	Power []float64
}

// StackFrontEnd mixes IQ along a track, decimates and makes FFT frames.
type StackFrontEnd struct {
	Rate    float64 // input rate
	OutRate float64 // after decimation
	track   func(t float64) float64
	dec     *Decimator
	fft     *FFT
	win     []float64
	buf     []complex128
	pend    []complex64
	base    []complex64
	in      int64     // input samples consumed
	out     int64     // decimated samples framed so far
	phase   float64   // NCO phase, radians
	sub     int       // input samples per NCO re-steer
	shape   []float64 // decimator's noise response per bin (aliases folded in), mean 1
}

// NewStackFrontEnd follows track (nil: no Doppler correction) at input
// rate, decimates by decim with a cutoff (Hz) and frames fftN points.
func NewStackFrontEnd(rate float64, decim int, cutoff float64, fftN int, track func(t float64) float64) *StackFrontEnd {
	if decim < 1 {
		decim = 1
	}
	s := &StackFrontEnd{Rate: rate, OutRate: rate / float64(decim), track: track,
		fft: NewFFT(fftN), win: MakeWindow(Hann, fftN), buf: make([]complex128, fftN), sub: int(rate / 1000)}
	if s.sub < 1 {
		s.sub = 1
	}
	if decim > 1 {
		s.dec = NewDecimator(decim, cutoff, rate, 16*decim+1)
		s.shape = noiseShape(s.dec.h, decim, fftN)
	}
	return s
}

// noiseShape is what white input noise looks like after the decimator, per
// output FFT bin (DC centred): Σ over the decim aliases of |H(f)|²,
// normalised to a mean of 1 over the middle half. Frames are divided by it
// so the floor is flat and a median over most of the band is honest.
func noiseShape(h []float32, decim, n int) []float64 {
	sh := make([]float64, n)
	for j := 0; j < n; j++ {
		f := float64(j-n/2) / float64(n) / float64(decim) // cycles per input sample
		for m := 0; m < decim; m++ {
			fm := f + float64(m)/float64(decim)
			var re, im float64
			for k, c := range h {
				s, co := math.Sincos(-2 * math.Pi * fm * float64(k))
				re += float64(c) * co
				im += float64(c) * s
			}
			sh[j] += re*re + im*im
		}
	}
	var mean float64
	for _, v := range sh[n/4 : 3*n/4] {
		mean += v
	}
	mean /= float64(n / 2)
	for j := range sh {
		sh[j] /= mean
	}
	return sh
}

// BinHz is the frame's bin spacing.
func (s *StackFrontEnd) BinHz() float64 { return s.OutRate / float64(s.fft.Len()) }

// Process consumes IQ (modified in place) and calls emit for each frame.
func (s *StackFrontEnd) Process(iq []complex64, emit func(StackFrame)) {
	for a := 0; a < len(iq); a += s.sub {
		b := min(a+s.sub, len(iq))
		f := 0.0
		if s.track != nil {
			f = s.track((float64(s.in) + float64(b-a)/2) / s.Rate)
		}
		step := -2 * math.Pi * f / s.Rate
		ph := complex(math.Cos(s.phase), math.Sin(s.phase))
		rot := complex(math.Cos(step), math.Sin(step))
		for i := a; i < b; i++ {
			iq[i] *= complex64(ph)
			ph *= rot
		}
		s.phase = math.Remainder(s.phase+step*float64(b-a), 2*math.Pi)
		s.in += int64(b - a)
	}
	if s.dec != nil {
		s.base = s.dec.Process(iq, s.base[:0])
		s.pend = append(s.pend, s.base...)
	} else {
		s.pend = append(s.pend, iq...)
	}
	n := s.fft.Len()
	k := 0
	for ; k+n <= len(s.pend); k += n {
		for i := 0; i < n; i++ {
			v := s.pend[k+i]
			s.buf[i] = complex(float64(real(v))*s.win[i], float64(imag(v))*s.win[i])
		}
		s.fft.Transform(s.buf)
		p := make([]float64, n)
		for i := 0; i < n; i++ {
			v := s.buf[(i+n/2)%n]
			p[i] = real(v)*real(v) + imag(v)*imag(v)
			if s.shape != nil {
				p[i] /= s.shape[i]
			}
		}
		t := (float64(s.out) + float64(n)/2) / s.OutRate
		s.out += int64(n)
		emit(StackFrame{T: t, Power: p})
	}
	s.pend = append(s.pend[:0], s.pend[k:]...)
}

// StackAccum is a sliding incoherent average of the last K frames.
type StackAccum struct {
	K    int
	ring [][]float64
	sum  []float64
	n    int
}

// NewStackAccum averages k frames.
func NewStackAccum(k int) *StackAccum {
	if k < 1 {
		k = 1
	}
	return &StackAccum{K: k}
}

// Add puts a frame in and returns the current average and how many
// frames it holds (up to K). The returned slice is reused; copy to keep.
func (a *StackAccum) Add(p []float64) ([]float64, int) {
	if a.sum == nil {
		a.sum = make([]float64, len(p))
		a.ring = make([][]float64, a.K)
	}
	slot := a.n % a.K
	if old := a.ring[slot]; old != nil {
		for i, v := range old {
			a.sum[i] -= v
		}
	}
	a.ring[slot] = append(a.ring[slot][:0], p...)
	for i, v := range p {
		a.sum[i] += v
	}
	a.n++
	k := min(a.n, a.K)
	avg := make([]float64, len(p))
	for i, v := range a.sum {
		avg[i] = v / float64(k)
	}
	return avg, k
}

// StackDetection is the result of searching one stacked spectrum.
type StackDetection struct {
	SNRdB    float64 `json:"snr_db"`    // best band's mean power over the floor
	Z        float64 `json:"z"`         // that excess in floor standard deviations
	OffsetHz float64 `json:"offset_hz"` // band centre relative to the predicted carrier
	WidthHz  float64 `json:"width_hz"`  // 99 % occupied width of the excess around it
	FloorDB  float64 `json:"floor_db"`  // per-bin floor, dB
	SigmaDB  float64 `json:"sigma_db"`  // the band statistic's 1σ under noise only, dB
}

// StackSearch says where and how to look in a stacked spectrum.
type StackSearch struct {
	SearchHz float64 // band centres tried: ±SearchHz around the predicted carrier
	BandHz   float64 // detection band (rounded to whole bins)
	// RefHz > 0: the floor is local (cell-averaging CFAR): the median of
	// a RefHz band on each side of the detection band, GuardHz clear of
	// it, averaged. A real receiver's floor is not flat (IF filter slope,
	// ripple, nearby carriers), and a global median turns that shape into
	// false detections. RefHz = 0: one global floor, the median over the
	// middle 80 % of the spectrum (fine for white noise).
	RefHz   float64
	GuardHz float64
}

// StackDetect looks for the band whose mean power stands highest above
// the floor, centred within ±SearchHz of the predicted carrier (index
// len/2). k is the number of frames averaged into stacked. Medians are
// corrected to means for a chi-square of 2k degrees of freedom. Under
// noise alone the band mean's relative spread is 1/√(k·bins/1.5) (Hann
// bins overlap by about 1.5), and a median floor over n bins adds
// (π/2)/(k·n/1.5) to the variance.
func StackDetect(stacked []float64, binHz float64, k int, q StackSearch) StackDetection {
	n := len(stacked)
	kk := float64(max(k, 1))
	medCorr := math.Pow(1-1/(9*kk), 3)
	bins := max(1, int(math.Round(q.BandHz/binHz)))
	pre := make([]float64, n+1)
	for i, v := range stacked {
		pre[i+1] = pre[i] + v
	}
	eff := func(b int) float64 {
		if b == 1 {
			return 1
		}
		return math.Max(1, float64(b)/1.5)
	}
	var global float64
	var gN int
	if q.RefHz <= 0 {
		mid := append([]float64(nil), stacked[n/10:n-n/10]...)
		sort.Float64s(mid)
		global, gN = mid[len(mid)/2]/medCorr, len(mid)
	}
	ref := int(math.Round(q.RefHz / binHz))
	guard := int(math.Round(q.GuardHz / binHz))
	tmp := make([]float64, 0, 2*ref)
	floorAt := func(a, b int) (float64, int) {
		if ref <= 0 {
			return global, gN
		}
		med := func(x []float64) float64 {
			tmp = append(tmp[:0], x...)
			sort.Float64s(tmp)
			return tmp[len(tmp)/2]
		}
		lo0, hi1 := a-guard-ref, b+guard+ref
		var fs []float64
		if lo0 >= 0 {
			fs = append(fs, med(stacked[lo0:a-guard]))
		}
		if hi1 <= n {
			fs = append(fs, med(stacked[b+guard:hi1]))
		}
		if len(fs) == 0 {
			return math.NaN(), 0
		}
		var m float64
		for _, v := range fs {
			m += v
		}
		return m / float64(len(fs)) / medCorr, ref * len(fs)
	}
	search := int(q.SearchHz / binHz)
	bestR, bestC, bestF, bestNF := math.Inf(-1), n/2, math.NaN(), 0
	for c := n/2 - search; c <= n/2+search; c++ {
		a := c - bins/2
		b := a + bins
		if a < 0 || b > n {
			continue
		}
		fl, nf := floorAt(a, b)
		if nf == 0 || fl <= 0 {
			continue
		}
		if r := (pre[b] - pre[a]) / float64(bins) / fl; r > bestR {
			bestR, bestC, bestF, bestNF = r, c, fl, nf
		}
	}
	if bestNF == 0 {
		return StackDetection{SNRdB: math.NaN(), Z: math.NaN(), OffsetHz: math.NaN(), WidthHz: math.NaN(), FloorDB: math.NaN(), SigmaDB: math.NaN()}
	}
	sigma := math.Sqrt(1/(kk*eff(bins)) + math.Pi/2/(kk*eff(bestNF)))
	d := StackDetection{SNRdB: DB(bestR - 1), Z: (bestR - 1) / sigma, OffsetHz: float64(bestC-n/2) * binHz,
		FloorDB: DB(bestF), SigmaDB: DB(1+sigma) - DB(1)}
	if bestR <= 1 {
		d.SNRdB = math.Inf(-1)
	}
	a := max(0, bestC-bins)
	b := min(n, bestC+bins+1)
	d.WidthHz = Band(stacked, binHz, bestF, a, b).OBWHz
	return d
}

// StackShape is the receiver's fixed-pattern floor: the per-bin median of
// spectra taken in the tuned frame (no Doppler correction). Stacking
// shrinks random scatter by √K but leaves anything steady (IF filter
// ripple, spurs, terrestrial carriers) untouched, so at long integrations
// that pattern, not noise, sets the false alarms. In the tuned frame the
// pattern stays put while a satellite sweeps through, so a median over a
// pass learns the pattern and not the satellite.
func StackShape(frames [][]float64) []float64 {
	if len(frames) == 0 {
		return nil
	}
	n := len(frames[0])
	out := make([]float64, n)
	col := make([]float64, len(frames))
	for j := 0; j < n; j++ {
		for i, f := range frames {
			col[i] = f[j]
		}
		sort.Float64s(col)
		out[j] = col[len(col)/2]
	}
	var mean float64
	for _, v := range out[n/4 : 3*n/4] {
		mean += v
	}
	mean /= float64(n / 2)
	for j := range out {
		out[j] /= mean
	}
	return out
}

// StackWhiten divides a de-Dopplered frame by the tuned-frame shape, read
// shiftBins bins along (the predicted offset of the frame's centre from
// the shape's centre, in bins), interpolating and holding at the edges.
func StackWhiten(frame, shape []float64, shiftBins float64) []float64 {
	n := len(frame)
	out := make([]float64, n)
	for j := range frame {
		x := float64(j) + shiftBins
		i := int(math.Floor(x))
		var s float64
		switch {
		case i < 0:
			s = shape[0]
		case i >= len(shape)-1:
			s = shape[len(shape)-1]
		default:
			f := x - float64(i)
			s = shape[i]*(1-f) + shape[i+1]*f
		}
		if s <= 0 {
			s = 1e-30
		}
		out[j] = frame[j] / s
	}
	return out
}
