// Package fm is a broadcast FM receiver in Go: wideband FM demodulation,
// the multiplex (MPX) baseband, 19 kHz pilot detection and stereo decode,
// 75 µs de-emphasis, an RDS/RBDS decoder (rds.go) and a cheap music/speech
// classifier (classify.go). It takes rtl-sdr IQ and gives back audio and
// measurements; it knows nothing about dongles, HTTP or the console.
//
// The rates are chosen so every step is an integer decimation:
//
//	1.024 MS/s IQ, the station 256 kHz above the LO (clear of the DC spike)
//	  → mix to DC, /2 → 512 kS/s, /2 → 256 kS/s (channel ±100 kHz)
//	  → discriminator → MPX at 256 kS/s (0–128 kHz)
//	  → L+R and L−R (via the pilot PLL's 38 kHz) /4 → 64 k, /2 → 32 kS/s audio
//	  → RDS: mix 57 kHz to DC, /16 → 16 kS/s, ×19/16 → 19 kS/s = 16 samples a bit
package fm

import (
	"math"
	"sort"

	"github.com/sworrl/spectranode/internal/dsp"
)

// Rates.
const (
	IQRate     = 1_024_000
	Offset     = 256_000 // the station sits this far above the LO
	MPXRate    = 256_000
	AudioRate  = 32_000
	MonoRate   = 16_000 // the scanner's live audio and whisper rate
	Deviation  = 75_000 // US broadcast peak deviation, Hz
	PilotHz    = 19_000
	DeemphUS   = 75 // US de-emphasis time constant, µs
	mpxFFT     = 4096
	mpxBins    = 512
	mpxShownHz = 100_000
)

// Signal is what the receiver measured recently.
type Signal struct {
	RSSIdBFS     float64 `json:"rssi_dbfs"`     // channel power after the ±100 kHz filter, dB full scale
	Stereo       bool    `json:"stereo"`        // pilot locked and stereo being decoded
	PilotPct     float64 `json:"pilot_pct"`     // pilot injection, % of 75 kHz (8–10 is normal)
	PilotDB      float64 `json:"pilot_db"`      // pilot over the MPX floor beside it, dB
	Multipath    float64 `json:"multipath"`     // 0 clean .. 1 bad: envelope ripple of a signal that should have none
	DeviationKHz float64 `json:"deviation_khz"` // peak deviation over the last half second
	Blend        float64 `json:"blend"`         // share of L−R used, 0 (mono) .. 1 (full stereo)

	DeviationRMSKHz float64  `json:"deviation_rms_khz"` // RMS deviation over the last half second (includes pilot and RDS)
	OffsetHz        float64  `json:"offset_hz"`         // mean discriminator output: carrier minus where we tuned (transmitter and dongle together)
	AudioLdBFS      float64  `json:"audio_l_dbfs"`      // RMS of the decoded left channel, dB full scale
	AudioRdBFS      float64  `json:"audio_r_dbfs"`
	AudioLPeak      float64  `json:"audio_l_peak_dbfs"`
	AudioRPeak      float64  `json:"audio_r_peak_dbfs"`
	StereoContentDB *float64 `json:"stereo_content_db"` // L−R power relative to L+R after decoding: how much of the programme is stereo (nil in mono)
}

// Receiver demodulates one station. Not safe for concurrent use: one
// goroutine feeds it, others read its measurements through the snapshot
// methods only after Process returns (the caller serialises).
type Receiver struct {
	StereoOn bool // decode stereo when the pilot is there

	nco    phasor
	d1, d2 *dsp.Decimator
	disc   *dsp.FMDemod
	pll    pilotPLL

	sumA, sumB *dsp.RealDecimator // L+R: 256k → 64k → 32k
	difA, difB *dsp.RealDecimator // L−R
	deS, deD   *dsp.Deemphasis
	mono       *dsp.RealDecimator // 32k → 16k
	dcS, dcD   *dsp.DCBlock

	rds *RDS

	b512, b256       []complex64
	mpx, dif         []float32
	s64, d64         []float32
	s32, d32, stereo []float32
	mono16           []float32

	sig     Signal
	devPeak float64
	devSq   float64
	offSum  float64
	devN    int
	blend   float64
	mpxFFT  *dsp.FFT
	mpxWin  []float64
	mpxBuf  []complex128
	mpxPow  []float64 // 0..MPXRate/2, averaged
	mpxN    int
	mpxSkip int
}

// NewReceiver makes a receiver for IQ at IQRate with the station at +Offset.
func NewReceiver() *Receiver {
	return &Receiver{StereoOn: true,
		nco: newPhasor(Offset, IQRate),
		// Stage 1 only has to keep 402–512 kHz from folding into ±110 kHz.
		d1: dsp.NewDecimator(2, 250_000, IQRate, 21),
		// Stage 2 sets the channel: pass ±100 kHz, stop by ±156 kHz (the
		// next channel's centre is 200 kHz away).
		d2:   dsp.NewDecimator(2, 128_000, 512_000, 51),
		disc: dsp.NewFMDemod(MPXRate, 1), // output in Hz of deviation
		pll:  newPilotPLL(MPXRate),
		// 15 kHz audio: the first stage stops what would fold below 16 kHz
		// at 64 k, the second removes the pilot and everything above 16 kHz.
		sumA: dsp.NewRealDecimator(4, 31_000, MPXRate, 43),
		sumB: dsp.NewRealDecimator(2, 16_000, 64_000, 177),
		difA: dsp.NewRealDecimator(4, 31_000, MPXRate, 43),
		difB: dsp.NewRealDecimator(2, 16_000, 64_000, 177),
		deS:  dsp.NewDeemphasis(DeemphUS*1e-6, AudioRate),
		deD:  dsp.NewDeemphasis(DeemphUS*1e-6, AudioRate),
		mono: dsp.NewRealDecimator(2, 7_000, AudioRate, 63),
		dcS:  dsp.NewDCBlock(20, AudioRate),
		dcD:  dsp.NewDCBlock(20, AudioRate),
		rds:  NewRDS(MPXRate),

		mpxFFT: dsp.NewFFT(mpxFFT), mpxWin: dsp.MakeWindow(dsp.BlackmanHarris, mpxFFT),
		mpxBuf: make([]complex128, mpxFFT), mpxPow: make([]float64, mpxFFT/2),
	}
}

// RDS is the receiver's RDS decoder.
func (r *Receiver) RDS() *RDS { return r.rds }

// Signal returns the latest measurements.
func (r *Receiver) Signal() Signal { return r.sig }

// Out is one block's audio. Its slices are reused by the next Process.
type Out struct {
	Stereo []float32 // interleaved L, R at AudioRate, ±1
	Mono   []float32 // (L+R)/2 at MonoRate, ±1
}

// Process consumes IQ at IQRate (it is mixed in place) and returns the
// audio for it.
func (r *Receiver) Process(iq []complex64) Out {
	r.nco.mix(iq)
	r.b512 = r.d1.Process(iq, r.b512[:0])
	r.b256 = r.d2.Process(r.b512, r.b256[:0])
	r.measureEnvelope(r.b256)

	// Discriminator, then MPX normalised so 75 kHz deviation reads 1.
	r.mpx = r.disc.Process(r.b256, r.mpx[:0])
	pk := 0.0
	for i, v := range r.mpx {
		f := float64(v)
		if a := math.Abs(f); a > pk {
			pk = a
		}
		r.devSq += f * f
		r.offSum += f
		r.mpx[i] = v / Deviation
	}
	r.trackDeviation(pk, len(r.mpx))
	r.addMPXSpectrum(r.mpx)

	// Pilot PLL; it also makes the 38 kHz product for L−R.
	if cap(r.dif) < len(r.mpx) {
		r.dif = make([]float32, len(r.mpx))
	}
	r.dif = r.dif[:len(r.mpx)]
	r.pll.process(r.mpx, r.dif)
	r.rds.ProcessMPX(r.mpx)

	r.s64 = r.sumA.Process(r.mpx, r.s64[:0])
	r.s32 = r.sumB.Process(r.s64, r.s32[:0])
	r.d64 = r.difA.Process(r.dif, r.d64[:0])
	r.d32 = r.difB.Process(r.d64, r.d32[:0])
	r.deS.Process(r.s32)
	r.deD.Process(r.d32)
	r.dcS.Process(r.s32)
	r.dcD.Process(r.d32)

	// Stereo blend: full L−R only with a clean, locked pilot; it fades to
	// mono as the pilot gets noisy, which is where hiss lives.
	want := 0.0
	locked := r.pll.locked()
	if r.StereoOn && locked {
		want = math.Max(0, math.Min(1, (r.pll.snrDB()-10)/12))
	}
	n := min(len(r.s32), len(r.d32))
	r.stereo = r.stereo[:0]
	for i := 0; i < n; i++ {
		r.blend += (want - r.blend) * 0.0005
		// lowpass(m) = 0.45(L+R); lowpass(2·m·sin 2ωt) = 0.45(L−R)
		s, d := float64(r.s32[i])/0.9, float64(r.d32[i])*r.blend/0.9
		r.stereo = append(r.stereo, clip(s+d), clip(s-d))
	}
	r.mono16 = r.mono.Process(r.s32[:n], r.mono16[:0])
	for i, v := range r.mono16 {
		r.mono16[i] = clip(float64(v) / 0.9)
	}

	r.audioLevels()
	r.sig.Stereo = locked && r.blend > 0.2
	r.sig.Blend = math.Round(r.blend*100) / 100
	r.sig.PilotPct = math.Round(r.pll.amp*1000) / 10
	r.sig.PilotDB = math.Round(r.pll.snrDB()*10) / 10
	return Out{Stereo: r.stereo, Mono: r.mono16}
}

// audioLevels measures the decoded channels and, in stereo, how much
// difference signal there is.
func (r *Receiver) audioLevels() {
	if len(r.stereo) < 2 {
		return
	}
	var l2, r2, lp, rp, s2, d2 float64
	for i := 0; i+1 < len(r.stereo); i += 2 {
		l, rr := float64(r.stereo[i]), float64(r.stereo[i+1])
		l2 += l * l
		r2 += rr * rr
		lp = math.Max(lp, math.Abs(l))
		rp = math.Max(rp, math.Abs(rr))
		s2 += (l + rr) * (l + rr)
		d2 += (l - rr) * (l - rr)
	}
	n := float64(len(r.stereo) / 2)
	db := func(v float64) float64 { return math.Round(10*math.Log10(v+1e-12)*10) / 10 }
	sm := func(old, v float64) float64 {
		if old == 0 {
			return v
		}
		return math.Round((old*0.8+v*0.2)*10) / 10
	}
	r.sig.AudioLdBFS = sm(r.sig.AudioLdBFS, db(l2/n))
	r.sig.AudioRdBFS = sm(r.sig.AudioRdBFS, db(r2/n))
	r.sig.AudioLPeak = db(lp * lp)
	r.sig.AudioRPeak = db(rp * rp)
	if r.blend > 0.2 && s2 > 0 {
		v := db(d2 / s2)
		r.sig.StereoContentDB = &v
	} else {
		r.sig.StereoContentDB = nil
	}
}

func clip(v float64) float32 { return float32(math.Max(-1, math.Min(1, v))) }

// measureEnvelope: RSSI and the multipath estimate. A clean FM signal has
// a constant envelope; reflections arriving late beat with the direct
// path and ripple it. Noise ripples it too, so at low SNR this reads high
// for that reason: it is "multipath or noise", and the console says so.
func (r *Receiver) measureEnvelope(x []complex64) {
	if len(x) == 0 {
		return
	}
	var s, sq float64
	for _, v := range x {
		p := float64(real(v))*float64(real(v)) + float64(imag(v))*float64(imag(v))
		m := math.Sqrt(p)
		s += m
		sq += p
	}
	n := float64(len(x))
	mean, pow := s/n, sq/n
	cv := 0.0
	if mean > 1e-9 {
		cv = math.Sqrt(math.Max(0, pow-mean*mean)) / mean
	}
	rssi := 10 * math.Log10(pow+1e-20)
	mp := math.Max(0, math.Min(1, (cv-0.03)/0.3))
	r.sig.RSSIdBFS = math.Round((r.sig.RSSIdBFS*0.7+rssi*0.3)*10) / 10
	r.sig.Multipath = math.Round((r.sig.Multipath*0.8+mp*0.2)*100) / 100
}

func (r *Receiver) trackDeviation(pkHz float64, n int) {
	if pkHz > r.devPeak {
		r.devPeak = pkHz
	}
	r.devN += n
	if r.devN >= MPXRate/2 {
		n := float64(r.devN)
		mean := r.offSum / n
		r.sig.DeviationKHz = math.Round(r.devPeak/100) / 10
		r.sig.DeviationRMSKHz = math.Round(math.Sqrt(math.Max(0, r.devSq/n-mean*mean))/100) / 10
		r.sig.OffsetHz = math.Round(mean)
		r.devPeak, r.devN, r.devSq, r.offSum = 0, 0, 0, 0
	}
}

// addMPXSpectrum keeps an averaged spectrum of the MPX, one 4096-point FFT
// every other block (about 30 a second).
func (r *Receiver) addMPXSpectrum(mpx []float32) {
	r.mpxSkip++
	if len(mpx) < mpxFFT || r.mpxSkip%2 != 0 {
		return
	}
	for i := 0; i < mpxFFT; i++ {
		r.mpxBuf[i] = complex(float64(mpx[i])*r.mpxWin[i], 0)
	}
	r.mpxFFT.Transform(r.mpxBuf)
	a := 0.25
	if r.mpxN == 0 {
		a = 1
	}
	for k := range r.mpxPow {
		v := r.mpxBuf[k]
		// ×4: a real tone splits into ±f; count both halves.
		p := 4 * (real(v)*real(v) + imag(v)*imag(v))
		r.mpxPow[k] = r.mpxPow[k]*(1-a) + p*a
	}
	r.mpxN++
}

// MPX is the multiplex spectrum 0–100 kHz for the console, with the levels
// of each part of the signal.
type MPX struct {
	Rate    int       `json:"rate"`
	StartHz float64   `json:"start_hz"`
	StopHz  float64   `json:"stop_hz"`
	BinHz   float64   `json:"bin_hz"`
	DB      []float64 `json:"db"` // dB relative to full deviation
	Marks   MPXMarks  `json:"marks"`
}

// MPXMarks are levels in dB relative to 75 kHz deviation. Nil means not
// there (no more than 6 dB over the floor beside it).
type MPXMarks struct {
	PilotDB  *float64 `json:"pilot_db"`
	RDSDB    *float64 `json:"rds_db"`
	LRDB     *float64 `json:"lr_db"`  // L−R, 23–53 kHz
	LPRDB    *float64 `json:"lpr_db"` // L+R, 30 Hz–15 kHz
	SCA67DB  *float64 `json:"sca67_db"`
	SCA92DB  *float64 `json:"sca92_db"`
	NoiseDB  float64  `json:"noise_db"`
	LPRSNRdB *float64 `json:"lpr_snr_db"` // L+R band over the MPX floor at 60–90 kHz, per hertz: an audio SNR estimate (FM noise rises with frequency, so this is a lower bound before de-emphasis)
	HD       bool     `json:"hd"`         // filled by the caller from the RF spectrum
	HDNote   string   `json:"hd_note,omitempty"`
	Frames   int      `json:"frames"`
	Smoothed bool     `json:"smoothed"`
}

// MPXSpectrum returns the averaged MPX spectrum reduced to 512 bins.
func (r *Receiver) MPXSpectrum() (MPX, bool) {
	if r.mpxN == 0 {
		return MPX{}, false
	}
	binHz := float64(MPXRate) / mpxFFT
	shown := int(mpxShownHz / binHz) // 1600 bins
	out := make([]float64, mpxBins)
	for j := range out {
		a, b := j*shown/mpxBins, (j+1)*shown/mpxBins
		mx := 0.0
		for _, v := range r.mpxPow[a:b] {
			mx = math.Max(mx, v)
		}
		out[j] = math.Round(10*math.Log10(mx+1e-20)*10) / 10
	}
	band := func(lo, hi float64) (mean, peak float64) {
		a, b := int(lo/binHz), int(hi/binHz)
		var s float64
		for _, v := range r.mpxPow[a:b] {
			s += v
			peak = math.Max(peak, v)
		}
		return s / float64(b-a), peak
	}
	floorOf := func(ranges ...[2]float64) float64 {
		var xs []float64
		for _, rg := range ranges {
			xs = append(xs, r.mpxPow[int(rg[0]/binHz):int(rg[1]/binHz)]...)
		}
		sort.Float64s(xs)
		return xs[len(xs)/2]
	}
	db := func(v float64) float64 { return math.Round(10*math.Log10(v+1e-20)*10) / 10 }
	present := func(level, floor, minDB float64) *float64 {
		if db(level)-db(floor) < minDB {
			return nil
		}
		v := db(level)
		return &v
	}
	noise := floorOf([2]float64{60_500, 64_500}, [2]float64{75_000, 88_000})
	m := MPXMarks{NoiseDB: db(noise), Frames: r.mpxN, Smoothed: true}
	_, pilot := band(18_800, 19_200)
	m.PilotDB = present(pilot, floorOf([2]float64{16_500, 18_500}, [2]float64{19_500, 21_500}), 10)
	rds, _ := band(55_600, 58_400)
	m.RDSDB = present(rds, noise, 3)
	lr, _ := band(23_500, 52_500)
	m.LRDB = present(lr, noise, 3)
	lpr, _ := band(50, 15_000)
	m.LPRDB = present(lpr, noise, 3)
	if v := db(lpr) - db(noise); lpr > 0 {
		v = math.Round(v*10) / 10
		m.LPRSNRdB = &v
	}
	sca67m, _ := band(63_000, 71_000)
	m.SCA67DB = present(sca67m, noise, 6)
	sca92m, _ := band(88_000, 96_000)
	m.SCA92DB = present(sca92m, noise, 6)
	return MPX{Rate: MPXRate, StartHz: 0, StopHz: mpxShownHz, BinHz: math.Round(mpxShownHz/mpxBins*10) / 10, DB: out, Marks: m}, true
}

// ---------------------------------------------------------------- oscillator

// phasor is a mixer that rotates by complex multiplication rather than
// calling Sincos per sample (a million samples a second), renormalised
// every block so rounding never drifts the amplitude.
type phasor struct {
	p, step complex128
}

// newPhasor mixes a carrier at +offset Hz down to DC.
func newPhasor(offset, fs float64) phasor {
	s, c := math.Sincos(-2 * math.Pi * offset / fs)
	return phasor{p: 1, step: complex(c, s)}
}

func (o *phasor) mix(x []complex64) {
	p := o.p
	for i, v := range x {
		x[i] = v * complex64(p)
		p *= o.step
	}
	o.p = p / complex(math.Hypot(real(p), imag(p)), 0)
}

// ---------------------------------------------------------------- pilot

// pilotPLL locks to the 19 kHz pilot. With the input mixed by e^(−jθ) and
// the loop holding the baseband phase at zero, the pilot sin(ωt) equals
// cos θ, and the stereo subcarrier sin(2ωt) equals −sin 2θ.
type pilotPLL struct {
	fs           float64
	theta, w0, w float64 // phase and rad/sample
	kp, ki       float64
	i1, q1, i, q float64 // mixer outputs through two one-pole low-passes
	alpha        float64
	amp          float64 // pilot amplitude (fraction of 75 kHz)
	lockI        float64 // smoothed cos(phase error): 1 when locked
	acc          float64
}

func newPilotPLL(fs float64) pilotPLL {
	w0 := 2 * math.Pi * PilotHz / fs
	// Loop bandwidth about 10 Hz, damping 0.707. The arm filters (two
	// poles at 150 Hz) take the 0–15 kHz programme, mixed to 4–34 kHz,
	// down by 50 dB or more so it cannot pull the loop.
	bn := 10.0 / fs
	zeta := 0.707
	wn := 2 * math.Pi * bn / (zeta + 1/(4*zeta))
	return pilotPLL{fs: fs, w0: w0, w: w0, kp: 2 * zeta * wn, ki: wn * wn, alpha: 1 - math.Exp(-2*math.Pi*150/fs)}
}

// process runs the loop over mpx and writes 2·mpx·sin(2ωt) to dif.
func (p *pilotPLL) process(mpx, dif []float32) {
	var ampAcc, noiseAcc float64
	for n, v := range mpx {
		s, c := math.Sincos(p.theta)
		x := float64(v)
		p.i1 += (x*c - p.i1) * p.alpha
		p.q1 += (-x*s - p.q1) * p.alpha
		p.i += (p.i1 - p.i) * p.alpha
		p.q += (p.q1 - p.q) * p.alpha
		e := math.Atan2(p.q, p.i)
		p.acc += p.ki * e
		p.acc = math.Max(-0.002, math.Min(0.002, p.acc)) // ±60 Hz pull-in
		p.theta += p.w0 + p.acc + p.kp*e
		if p.theta > math.Pi {
			p.theta -= 2 * math.Pi
		}
		// sin 2θ = 2 sin θ cos θ; the subcarrier is −sin 2θ.
		dif[n] = float32(-2 * x * 2 * s * c)
		a := math.Hypot(p.i, p.q)
		ampAcc += a
		noiseAcc += math.Abs(e)
	}
	if k := float64(len(mpx)); k > 0 {
		// The mixer gives half the pilot amplitude.
		p.amp = p.amp*0.8 + 2*ampAcc/k*0.2
		p.lockI = p.lockI*0.8 + (1-math.Min(1, noiseAcc/k/(math.Pi/4)))*0.2
	}
}

// locked: the pilot is there (at least 3% injection) and the loop's
// phase error stays small.
func (p *pilotPLL) locked() bool { return p.amp > 0.03 && p.lockI > 0.7 }

// snrDB is a lock-quality number from the loop's phase jitter: 0 dB at
// random phase, about 30 dB on a clean pilot.
func (p *pilotPLL) snrDB() float64 {
	j := 1 - p.lockI // mean |phase error| as a fraction of π/4
	if j < 1e-4 {
		j = 1e-4
	}
	return math.Max(0, -20*math.Log10(j))
}
