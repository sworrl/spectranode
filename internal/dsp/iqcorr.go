package dsp

import (
	"math"
	"sort"
)

// IQCorrStats summarizes online complex DC-offset and blind I/Q imbalance
// compensation.
type IQCorrStats struct {
	Enabled             bool    `json:"enabled"`
	Active              bool    `json:"active"`
	Blocks              int64   `json:"blocks"`
	DCI                 float64 `json:"dc_i"`
	DCQ                 float64 `json:"dc_q"`
	GainImbDB           float64 `json:"gain_imb_db"`
	PhaseImbDeg         float64 `json:"phase_imb_deg"`
	EstImageRejBeforeDB float64 `json:"est_image_rej_before_db"`
}

// IQCorrector removes complex DC offset and compensates I/Q gain and phase
// imbalance in-place using blind second-order circularity estimation.
type IQCorrector struct {
	muI, muQ         float64
	pI, pQ, cIQ      float64
	blocks           int64
	imbBlocks        int64
	corrActive       bool
	gRatio           float64
	rho              float64
	invDenom         float64
	lastGainImbDB    float64
	lastPhaseImbDeg  float64
	lastImageRejDB   float64
}

// NewIQCorrector returns an initialized complex DC + I/Q imbalance compensator.
func NewIQCorrector() *IQCorrector {
	return &IQCorrector{
		gRatio:   1,
		invDenom: 1,
	}
}

// Process removes DC and applies guarded I/Q orthogonalization in-place.
// Imbalance adaptation pauses when ADC clipping exceeds 1% or blocks are tiny
// so clipped bursts or single short frames never skew the covariance matrix.
func (c *IQCorrector) Process(iq []complex64, clipFrac float64) {
	n := len(iq)
	if n == 0 {
		return
	}
	var sumI, sumQ float64
	for _, v := range iq {
		sumI += float64(real(v))
		sumQ += float64(imag(v))
	}
	fn := float64(n)
	mI, mQ := sumI/fn, sumQ/fn

	c.blocks++
	w := 0.05
	if c.blocks <= 20 {
		w = 1.0 / float64(c.blocks)
	}
	c.muI += w * (mI - c.muI)
	c.muQ += w * (mQ - c.muQ)

	// Remove DC from every sample before second-order statistics and output.
	var bPI, bPQ, bCIQ float64
	muI32, muQ32 := float32(c.muI), float32(c.muQ)
	adapt := clipFrac < 0.01 && n >= 256
	if adapt {
		for i, v := range iq {
			x := real(v) - muI32
			y := imag(v) - muQ32
			iq[i] = complex(x, y)
			fx, fy := float64(x), float64(y)
			bPI += fx * fx
			bPQ += fy * fy
			bCIQ += fx * fy
		}
		bPI /= fn
		bPQ /= fn
		bCIQ /= fn
		c.imbBlocks++
		wi := 0.05
		if c.imbBlocks <= 20 {
			wi = 1.0 / float64(c.imbBlocks)
		}
		c.pI += wi * (bPI - c.pI)
		c.pQ += wi * (bPQ - c.pQ)
		c.cIQ += wi * (bCIQ - c.cIQ)

		if c.pI > 1e-8 && c.pQ > 1e-8 {
			g := math.Sqrt(c.pI / c.pQ)
			rho := c.cIQ / math.Sqrt(c.pI*c.pQ)
			rho = math.Max(-0.99, math.Min(0.99, rho))
			phi := math.Asin(rho)
			c.lastGainImbDB = 10 * math.Log10(c.pI/c.pQ)
			c.lastPhaseImbDeg = phi * 180 / math.Pi
			c.lastImageRejDB, _ = ImageRejection(g, phi)
			// Guard against near-DC asymmetric signals collapsing a branch.
			if math.Abs(rho) < 0.25 && g >= 0.85 && g <= 1.18 {
				c.gRatio = g
				c.rho = rho
				c.invDenom = 1 / math.Sqrt(1-rho*rho)
				c.corrActive = true
			} else {
				c.gRatio = 1
				c.rho = 0
				c.invDenom = 1
				c.corrActive = false
			}
		}
	} else {
		for i, v := range iq {
			iq[i] = complex(real(v)-muI32, imag(v)-muQ32)
		}
	}

	if !c.corrActive {
		return
	}
	g := float32(c.gRatio)
	rho := float32(c.rho)
	inv := float32(c.invDenom)
	for i, v := range iq {
		x, y := real(v), imag(v)
		qOut := (g*y - rho*x) * inv
		iq[i] = complex(x, qOut)
	}
}

// Stats returns the current DC offset and imbalance measurements.
func (c *IQCorrector) Stats() IQCorrStats {
	return IQCorrStats{
		Enabled:             true,
		Active:              c.corrActive,
		Blocks:              c.blocks,
		DCI:                 c.muI,
		DCQ:                 c.muQ,
		GainImbDB:           c.lastGainImbDB,
		PhaseImbDeg:         c.lastPhaseImbDeg,
		EstImageRejBeforeDB: c.lastImageRejDB,
	}
}

// BlankerStats reports impulsive noise blanking counts.
type BlankerStats struct {
	Samples  int64   `json:"samples"`
	Impulses int64   `json:"impulses"`
	RatePct  float64 `json:"rate_pct"`
}

// NoiseBlanker suppresses short high-amplitude impulsive RFI spikes on complex
// baseband IQ prior to FM/AM demodulation using robust median/MAD thresholding.
type NoiseBlanker struct {
	kSigma   float64
	mag      []float64
	tmp      []float64
	spike    []bool
	samples  int64
	impulses int64
}

// NewNoiseBlanker builds a MAD-based complex impulse noise blanker.
func NewNoiseBlanker(kSigma float64) *NoiseBlanker {
	if kSigma <= 0 {
		kSigma = 6.0
	}
	return &NoiseBlanker{kSigma: kSigma}
}

// Process blanks isolated impulsive spikes in-place via linear complex
// interpolation across neighbors, returning the count of blanked samples.
func (nb *NoiseBlanker) Process(iq []complex64) int {
	n := len(iq)
	nb.samples += int64(n)
	if n < 16 {
		return 0
	}
	if cap(nb.mag) < n {
		nb.mag = make([]float64, n)
		nb.tmp = make([]float64, n)
		nb.spike = make([]bool, n)
	} else {
		nb.mag = nb.mag[:n]
		nb.tmp = nb.tmp[:n]
		nb.spike = nb.spike[:n]
	}

	for i, v := range iq {
		m := math.Hypot(float64(real(v)), float64(imag(v)))
		nb.mag[i] = m
		nb.tmp[i] = m
		nb.spike[i] = false
	}
	sort.Float64s(nb.tmp)
	med := nb.tmp[n/2]
	if med <= 1e-7 {
		return 0
	}
	for i, m := range nb.mag {
		nb.tmp[i] = math.Abs(m - med)
	}
	sort.Float64s(nb.tmp)
	mad := nb.tmp[n/2]
	// Clamp minimum sigma so clean constant-envelope FM carriers are untouched.
	sig := math.Max(1.4826*mad, 0.15*med)
	thr := math.Max(med+nb.kSigma*sig, 2.2*med)

	hits := 0
	for i, m := range nb.mag {
		if m > thr {
			nb.spike[i] = true
			hits++
		}
	}
	// Never blank sustained bursts (>10% of the block).
	if hits == 0 || hits*10 > n {
		return 0
	}

	blanked := 0
	for i := 0; i < n; {
		if !nb.spike[i] {
			i++
			continue
		}
		a := i
		for i < n && nb.spike[i] {
			i++
		}
		b := i // first clean index after run [a, b)
		var left, right complex64
		hasL, hasR := a > 0, b < n
		if hasL {
			left = iq[a-1]
		}
		if hasR {
			right = iq[b]
		}
		span := b - a
		for j := a; j < b; j++ {
			switch {
			case hasL && hasR:
				t := float32(j-a+1) / float32(span+1)
				iq[j] = complex(
					real(left)+(real(right)-real(left))*t,
					imag(left)+(imag(right)-imag(left))*t,
				)
			case hasL:
				iq[j] = left
			case hasR:
				iq[j] = right
			default:
				iq[j] = 0
			}
			blanked++
		}
	}
	nb.impulses += int64(blanked)
	return blanked
}

// Stats returns cumulative blanker counts.
func (nb *NoiseBlanker) Stats() BlankerStats {
	rate := 0.0
	if nb.samples > 0 {
		rate = 100 * float64(nb.impulses) / float64(nb.samples)
	}
	return BlankerStats{
		Samples:  nb.samples,
		Impulses: nb.impulses,
		RatePct:  rate,
	}
}

// Spur describes a persistent narrowband local interference spur / birdie.
type Spur struct {
	FreqHz   int64   `json:"freq_hz"`
	OffsetHz float64 `json:"offset_hz"`
	ExcessDB float64 `json:"excess_db"`
	DutyPct  float64 `json:"duty_pct"`
	WidthHz  float64 `json:"width_hz"`
	Frames   int     `json:"frames"`
}

// SpurTracker tracks persistent narrowband birdies/spurs across FFT frames
// while ignoring wideband modulated carriers.
type SpurTracker struct {
	centerHz  int64
	rate      float64
	bins      int
	frames    int
	hitCount  []int
	excessEMA []float64
	scratch   []float64
}

// NewSpurTracker builds a spur detector for FFT spectra centered at centerHz.
func NewSpurTracker(centerHz int64, rate float64, bins int) *SpurTracker {
	return &SpurTracker{
		centerHz:  centerHz,
		rate:      rate,
		bins:      bins,
		hitCount:  make([]int, bins),
		excessEMA: make([]float64, bins),
		scratch:   make([]float64, 34),
	}
}

// Add ingests a linear power spectrum frame and updates persistent spur stats.
func (st *SpurTracker) Add(lin []float64) {
	if len(lin) != st.bins || st.bins < 64 {
		return
	}
	lo := st.bins / 10
	hi := st.bins - st.bins/10
	dc := st.bins / 2
	st.frames++

	for i := lo; i < hi; i++ {
		if i >= dc-2 && i <= dc+2 {
			continue
		}
		// Local neighborhood median over +-16 bins, skipping +-2 around i so
		// a narrow spur cannot lift its own baseline.
		buf := st.scratch[:0]
		a := i - 16
		if a < 0 {
			a = 0
		}
		b := i + 16
		if b >= st.bins {
			b = st.bins - 1
		}
		for k := a; k <= b; k++ {
			if k >= i-2 && k <= i+2 {
				continue
			}
			buf = append(buf, lin[k])
		}
		if len(buf) == 0 {
			continue
		}
		sort.Float64s(buf)
		fl := buf[len(buf)/2]
		ex := DB(lin[i]) - DB(fl)
		if ex >= 8.0 {
			st.hitCount[i]++
			if st.excessEMA[i] == 0 {
				st.excessEMA[i] = ex
			} else {
				st.excessEMA[i] += 0.2 * (ex - st.excessEMA[i])
			}
		}
	}
}

// Spurs returns persistent narrowband birdies seen across >=85% of frames
// (after at least 12 frames), excluding wideband modulated signals (>4 bins).
func (st *SpurTracker) Spurs() []Spur {
	if st.frames < 12 || st.bins < 64 {
		return nil
	}
	binHz := st.rate / float64(st.bins)
	lo := st.bins / 10
	hi := st.bins - st.bins/10
	minHits := int(math.Ceil(0.85 * float64(st.frames)))
	isHot := func(i int) bool {
		return i >= lo && i < hi && st.hitCount[i] >= minHits && st.excessEMA[i] >= 8.0
	}

	var out []Spur
	for i := lo; i < hi; {
		if !isHot(i) {
			i++
			continue
		}
		a := i
		for i < hi && isHot(i) {
			i++
		}
		b := i
		width := b - a
		if width > 4 {
			continue // wideband carrier, not a narrowband birdie
		}
		bestK := a
		maxHits := st.hitCount[a]
		for k := a; k < b; k++ {
			if st.excessEMA[k] > st.excessEMA[bestK] {
				bestK = k
			}
			if st.hitCount[k] > maxHits {
				maxHits = st.hitCount[k]
			}
		}
		off := (float64(bestK) - float64(st.bins/2)) * binHz
		out = append(out, Spur{
			FreqHz:   st.centerHz + int64(math.Round(off)),
			OffsetHz: math.Round(off),
			ExcessDB: math.Round(st.excessEMA[bestK]*10) / 10,
			DutyPct:  math.Round(1000*float64(maxHits)/float64(st.frames)) / 10,
			WidthHz:  math.Round(float64(width)*binHz*10) / 10,
			Frames:   st.frames,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ExcessDB > out[j].ExcessDB })
	if len(out) > 12 {
		out = out[:12]
	}
	return out
}

// IsSpurHz reports whether freqHz falls within tolHz of a persistent birdie.
func (st *SpurTracker) IsSpurHz(freqHz, tolHz float64) bool {
	if st == nil || st.frames < 12 || st.bins < 64 {
		return false
	}
	binHz := st.rate / float64(st.bins)
	centerBin := float64(st.bins/2) + (freqHz-float64(st.centerHz))/binHz
	spanBins := int(math.Ceil(tolHz / binHz))
	if spanBins < 1 {
		spanBins = 1
	}
	minHits := int(math.Ceil(0.85 * float64(st.frames)))
	k0 := int(math.Round(centerBin))
	for k := max(st.bins/10, k0-spanBins); k <= min(st.bins-st.bins/10-1, k0+spanBins); k++ {
		if st.hitCount[k] >= minHits && st.excessEMA[k] >= 8.0 {
			// Ensure it is narrowband (not part of a >4-bin wide signal).
			run := 1
			for l := k - 1; l >= st.bins/10 && st.hitCount[l] >= minHits && st.excessEMA[l] >= 8.0 && run <= 5; l-- {
				run++
			}
			for r := k + 1; r < st.bins-st.bins/10 && st.hitCount[r] >= minHits && st.excessEMA[r] >= 8.0 && run <= 5; r++ {
				run++
			}
			if run <= 4 {
				return true
			}
		}
	}
	return false
}
