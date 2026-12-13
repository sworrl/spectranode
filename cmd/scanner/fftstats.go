package main

// FFT snapshots and measurements for the console.
//
//   - Every capture keeps a small picture of what it heard: the averaged
//     channel spectrum and its peak hold, a short waterfall, the 1 MHz the
//     dongle saw around it, and the numbers worked out from them (floor,
//     SNR, occupied bandwidth, carrier offset and ppm, FM deviation, DC
//     spike, image rejection, ADC clipping, IQ imbalance). The picture is a
//     few KB on disk under scanner/spectra; the numbers ride on the hit.
//   - /api/spectrum/peek/{device} is the latest spectrum one dongle
//     computed, whatever it was doing, for the radio cards and the live
//     view on the Tests screen. It costs nothing unless someone asks.
//   - /api/spectrum/stats and /api/scanner/dsp are the FFT and hop
//     bookkeeping behind the live spectrum and the scanner.
//
// Levels are dBFS (a full-scale tone reads 0 dB). Nothing is calibrated to
// dBm, and the console says so.

import (
	"encoding/base64"
	"encoding/json"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/sworrl/spectranode/internal/dsp"
)

const (
	scopeFFT     = 2048
	scopeBins    = 256 // averaged and peak spectrum in a snapshot
	scopeWFBins  = 128 // waterfall row width
	scopeWFRows  = 48  // waterfall rows kept per capture
	scopeRowDur  = 250 * time.Millisecond
	scopeMaxRows = 400 // before merging pairs of rows
	wideBins     = 256
	spectraKeep  = 1100 // snapshot files kept (the hit store holds 1000)
)

// scopeSummary is the part of a snapshot every hit carries.
type scopeSummary struct {
	FFT        int          `json:"fft"`
	RateHz     float64      `json:"fs_hz"`
	BinHz      float64      `json:"bin_hz"`
	RBWHz      float64      `json:"rbw_hz"`
	Window     string       `json:"window"`
	Frames     int          `json:"frames"`   // FFTs averaged while the signal was up
	SignalS    float64      `json:"signal_s"` // seconds of signal those frames cover
	FloorDBHz  float64      `json:"floor_dbfs_hz"`
	FloorDB    float64      `json:"floor_dbfs"` // per channel-spectrum bin
	PeakDB     float64      `json:"peak_dbfs"`
	SNRdB      float64      `json:"snr_db"`      // peak bin over the floor
	ChanSNRdB  float64      `json:"chan_snr_db"` // channel power over the floor in the same bandwidth
	OBWHz      float64      `json:"obw_hz"`
	OffsetHz   *float64     `json:"offset_hz,omitempty"` // mean carrier frequency minus nominal
	OffsetPPM  *float64     `json:"offset_ppm,omitempty"`
	PPMApplied int          `json:"ppm_applied"` // the dongle's correction while this was heard
	DevRMSHz   *float64     `json:"dev_rms_hz,omitempty"`
	DevPkHz    *float64     `json:"dev_pk_hz,omitempty"` // 99th percentile of |f − carrier|
	PeakOffHz  float64      `json:"peak_offset_hz"`
	DCSpikeDB  float64      `json:"dc_spike_db"`
	ImageDB    *float64     `json:"image_db,omitempty"` // channel power over its mirror across DC
	ImageMin   bool         `json:"image_db_is_min,omitempty"`
	ClipPct    float64      `json:"clip_pct"`
	IQ         *dsp.IQStats `json:"iq,omitempty"`
}

// chanSpec turns the demodulator's first decimated stage (the channel at
// DC, 128 kS/s, or 256 kS/s for WFM) into FFT frames on a fixed axis
// centred on the nominal frequency, undoing the AFC's moving mixer.
type chanSpec struct {
	c       channel
	ppm     int
	fs      float64
	bin     float64
	span    int // bins kept each side of the nominal frequency
	fft     *dsp.FFT
	win     []float64
	buf     []complex128
	pend    []complex64
	frame   []float64 // 2·span+1, linear, nominal axis
	row     []float64
	rowN    int
	rowT    time.Time
	lastPub time.Time
	clock   func() time.Time
}

func newChanSpec(c channel, ppm int) *chanSpec {
	fs := float64(capRate) / 8
	if c.Mode == "WFM" {
		fs = float64(capRate) / 4
	}
	bw := float64(c.BW)
	if bw <= 0 {
		bw = 12_500
	}
	half := math.Max(5_000, math.Min(1.25*bw, 0.4*fs))
	bin := fs / scopeFFT
	span := int(half / bin)
	return &chanSpec{c: c, ppm: ppm, fs: fs, bin: bin, span: span, fft: dsp.NewFFT(scopeFFT),
		win: dsp.MakeWindow(dsp.BlackmanHarris, scopeFFT), buf: make([]complex128, scopeFFT),
		frame: make([]float64, 2*span+1), row: make([]float64, 2*span+1), clock: time.Now}
}

// block is called once per capture read with everything the loop has.
func (cs *chanSpec) block(e *engine, dev string, rec *clip, raw []byte, wide []float64, dm *demod, sig bool) {
	want := peeks.wanted(dev)
	if rec == nil && !want {
		cs.pend = cs.pend[:0]
		return
	}
	if rec != nil && rec.sc == nil {
		rec.sc = newHitScope(cs)
	}
	sc := (*hitScope)(nil)
	if rec != nil {
		sc = rec.sc
	}
	if sc != nil {
		sc.wide(wide, sig)
		if sig {
			sc.iq.AddU8(raw)
		}
		sc.freq(dm, sig)
	}
	now := cs.clock()
	cs.pend = append(cs.pend, dm.tmp1...)
	shift := int(math.Round(dm.afcHz / cs.bin)) // mixer sits this many bins above nominal
	n := scopeFFT
	for len(cs.pend) >= n {
		for i := 0; i < n; i++ {
			v := cs.pend[i]
			cs.buf[i] = complex(float64(real(v))*cs.win[i], float64(imag(v))*cs.win[i])
		}
		cs.pend = cs.pend[n:]
		cs.fft.Transform(cs.buf)
		for j := -cs.span; j <= cs.span; j++ {
			k := j - shift // frame bin (relative to the mixer) that lands on nominal+j
			p := 1e-20
			if k > -n/2 && k < n/2 {
				v := cs.buf[(k+n)%n]
				p = real(v)*real(v) + imag(v)*imag(v)
			}
			cs.frame[j+cs.span] = p
		}
		if sc != nil {
			sc.add(cs.frame, sig, now)
		}
		for i, p := range cs.frame {
			cs.row[i] += p
		}
		cs.rowN++
	}
	if len(cs.pend) == 0 {
		cs.pend = cs.pend[:0:0]
	}
	if want && cs.rowN > 0 && now.Sub(cs.lastPub) >= scopeRowDur {
		avg := make([]float64, len(cs.row))
		for i := range cs.row {
			avg[i] = cs.row[i] / float64(cs.rowN)
			cs.row[i] = 0
		}
		cs.rowN = 0
		cs.lastPub = now
		peeks.channel(dev, &chanPeek{T: now, FreqHz: cs.c.FreqHz, Name: cs.c.Name, Mode: cs.c.Mode, BW: cs.c.BW,
			RateHz: cs.fs, FFT: scopeFFT, BinHz: cs.bin, AFCHz: dm.afcHz, Open: sig, lin: avg})
	} else if !want {
		for i := range cs.row {
			cs.row[i] = 0
		}
		cs.rowN = 0
	}
}

// hitScope accumulates one clip's picture and numbers.
type hitScope struct {
	cs      *chanSpec
	sum     []float64 // linear, frames while the signal was up
	peak    []float64
	nSig    int
	rows    [][]float64 // linear, scopeWFBins wide
	rowDur  time.Duration
	acc     []float64
	accN    int
	accT    time.Time
	wideSum []float64
	wideN   int
	fh      *dsp.FreqHist
	iq      dsp.IQAccum
}

func newHitScope(cs *chanSpec) *hitScope {
	n := 2*cs.span + 1
	sc := &hitScope{cs: cs, sum: make([]float64, n), peak: make([]float64, n), acc: make([]float64, n), rowDur: scopeRowDur}
	switch cs.c.Mode {
	case "USB", "LSB", "CW": // no carrier to measure
	default:
		sc.fh = dsp.NewFreqHist(25, 40_000)
	}
	return sc
}

func (sc *hitScope) add(frame []float64, sig bool, now time.Time) {
	if sig {
		for i, p := range frame {
			sc.sum[i] += p
			if p > sc.peak[i] {
				sc.peak[i] = p
			}
		}
		sc.nSig++
	}
	if sc.accT.IsZero() {
		sc.accT = now
	}
	for i, p := range frame {
		sc.acc[i] += p
	}
	sc.accN++
	if now.Sub(sc.accT) >= sc.rowDur {
		row := make([]float64, scopeWFBins)
		for i := range sc.acc {
			sc.acc[i] /= float64(sc.accN)
		}
		dsp.ReduceMean(sc.acc, row)
		sc.rows = append(sc.rows, row)
		for i := range sc.acc {
			sc.acc[i] = 0
		}
		sc.accN, sc.accT = 0, now
		if len(sc.rows) >= scopeMaxRows {
			sc.rows = mergeRows(sc.rows)
			sc.rowDur *= 2
		}
	}
}

func mergeRows(rows [][]float64) [][]float64 {
	out := make([][]float64, 0, (len(rows)+1)/2)
	for i := 0; i < len(rows); i += 2 {
		if i+1 == len(rows) {
			out = append(out, rows[i])
			break
		}
		r := make([]float64, len(rows[i]))
		for k := range r {
			r[k] = (rows[i][k] + rows[i+1][k]) / 2
		}
		out = append(out, r)
	}
	return out
}

func (sc *hitScope) wide(lin []float64, sig bool) {
	if !sig || len(lin) == 0 { // channelized captures have no wide view
		return
	}
	if sc.wideSum == nil {
		sc.wideSum = make([]float64, len(lin))
	}
	for i, v := range lin {
		sc.wideSum[i] += v
	}
	sc.wideN++
}

// freq feeds the discriminator histogram from the narrowest stage that
// still holds the whole signal (the channel filter for NFM and AM).
func (sc *hitScope) freq(dm *demod, sig bool) {
	if sc.fh == nil {
		return
	}
	if !sig {
		sc.fh.Reset()
		return
	}
	switch {
	case dm.mode == "AM":
		sc.fh.Add(dm.tmp2, audioRate, 0)
	case dm.mode == "WFM":
		sc.fh.Add(dm.tmp1, float64(capRate)/4, 0)
	default: // NFM: 32 kS/s after the channel filter; the mixer was steered by afcHz
		sc.fh.Add(dm.tmp2, 32_000, dm.afcHz)
	}
}

// ---------------------------------------------------------------- snapshot

type packed struct {
	Bins   int     `json:"bins"`
	DBMin  float64 `json:"db_min"`
	DBStep float64 `json:"db_step"`
	Data   string  `json:"data"`
	Peak   string  `json:"peak,omitempty"`
}

type hitSnapshot struct {
	ID        string  `json:"id"`
	FreqHz    int64   `json:"freq_hz"`
	Mode      string  `json:"mode"`
	BWHz      int     `json:"bw_hz"`
	StartHz   float64 `json:"start_hz"`
	StopHz    float64 `json:"stop_hz"`
	Spectrum  packed  `json:"spectrum"`
	Waterfall *struct {
		packed
		Rows int     `json:"rows"`
		RowS float64 `json:"row_s"`
	} `json:"waterfall,omitempty"`
	Wide *struct {
		packed
		StartHz   float64 `json:"start_hz"`
		StopHz    float64 `json:"stop_hz"`
		ChannelHz float64 `json:"channel_hz"`
		ImageHz   float64 `json:"image_hz"`
	} `json:"wide,omitempty"`
	Stats scopeSummary `json:"stats"`
}

func spectraDir(s *service) string { return filepath.Join(s.cfg.DataDir, "scanner", "spectra") }

func pack(db []float64, lo, hi float64) packed {
	b, step := dsp.Quantize(db, lo, hi)
	return packed{Bins: len(db), DBMin: math.Round(lo*100) / 100, DBStep: step, Data: base64.StdEncoding.EncodeToString(b)}
}

func toDB(lin []float64) []float64 {
	out := make([]float64, len(lin))
	for i, v := range lin {
		out[i] = dsp.DB(v)
	}
	return out
}

func r1(v float64) float64 { return math.Round(v*10) / 10 }
func r1p(v float64) *float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}
	x := r1(v)
	return &x
}

// saveScope works out a clip's numbers, writes its picture and returns the
// summary for the hit (nil when nothing was measured).
func (e *engine) saveScope(cl *clip, id string) *scopeSummary {
	sc := cl.sc
	if sc == nil || sc.nSig == 0 {
		return nil
	}
	cs := sc.cs
	n := len(sc.sum)
	avg := make([]float64, n)
	for i := range avg {
		avg[i] = sc.sum[i] / float64(sc.nSig)
	}
	bh := dsp.Window(dsp.BlackmanHarris, scopeFFT)
	st := scopeSummary{FFT: scopeFFT, RateHz: cs.fs, BinHz: cs.bin, RBWHz: r1(cs.bin * bh.ENBWBins), Window: dsp.BlackmanHarris,
		Frames: sc.nSig, SignalS: r1(float64(sc.nSig*scopeFFT) / cs.fs), PPMApplied: cs.ppm}

	// The floor comes from the wide view (1 MHz, mostly empty), as a
	// density, so it holds even when the signal fills the channel view.
	snap := hitSnapshot{ID: id, FreqHz: cs.c.FreqHz, Mode: cs.c.Mode, BWHz: cs.c.BW,
		StartHz: float64(cs.c.FreqHz) - float64(cs.span)*cs.bin, StopHz: float64(cs.c.FreqHz) + float64(cs.span)*cs.bin}
	floorCh := math.NaN()
	if sc.wideN > 0 {
		w := make([]float64, len(sc.wideSum))
		for i := range w {
			w[i] = sc.wideSum[i] / float64(sc.wideN)
		}
		wn := len(w)
		wBin := float64(capRate) / float64(wn)
		fl := noiseFloor(w)
		st.FloorDBHz = r1(dsp.DB(fl) - 10*math.Log10(bh.ENBWBins*wBin))
		floorCh = fl * cs.bin / wBin
		dc := math.Max(w[wn/2], math.Max(w[wn/2-1], w[wn/2+1]))
		st.DCSpikeDB = r1(dsp.DB(dc) - dsp.DB(fl))
		ch := wn/2 + int(math.Round(capOffset/wBin))
		im := wn/2 - int(math.Round(capOffset/wBin))
		hb := int(math.Max(1, float64(cs.c.BW)/2/wBin*0.8))
		var pc, pi float64
		for k := -hb; k <= hb; k++ {
			pc += w[ch+k]
			pi += w[im+k]
		}
		nb := float64(2*hb + 1)
		st.ChanSNRdB = r1(dsp.DB(pc/nb) - dsp.DB(fl))
		img := dsp.DB(pc) - dsp.DB(pi)
		st.ImageDB, st.ImageMin = r1p(img), pi < 1.5*fl*nb // mirror not above the floor: only a lower bound
		wdb := make([]float64, wideBins)
		dsp.ReduceMean(w, wdb)
		wdb = toDB(wdb)
		lo, hi := dsp.DB(fl)-10, maxOf(wdb)+3
		lo0 := float64(cs.c.FreqHz - capOffset)
		snap.Wide = &struct {
			packed
			StartHz   float64 `json:"start_hz"`
			StopHz    float64 `json:"stop_hz"`
			ChannelHz float64 `json:"channel_hz"`
			ImageHz   float64 `json:"image_hz"`
		}{pack(wdb, lo, hi), lo0 - capRate/2, lo0 + capRate/2, float64(cs.c.FreqHz), lo0 - capOffset}
	}
	if math.IsNaN(floorCh) {
		floorCh = noiseFloor(avg)
	}
	st.FloorDB = r1(dsp.DB(floorCh))
	half := int(math.Min(float64(cs.span), math.Ceil(0.75*float64(cs.c.BW)/cs.bin)))
	b := dsp.Band(avg, cs.bin, floorCh, n/2-half, n/2+half+1)
	st.PeakDB, st.PeakOffHz = r1(b.PeakDB), math.Round(b.PeakHz)
	st.SNRdB = r1(b.PeakDB - dsp.DB(floorCh))
	st.OBWHz = math.Round(b.OBWHz)
	if sc.fh != nil && sc.fh.N() > 0 {
		off := sc.fh.Mean()
		st.OffsetHz = r1p(math.Round(off))
		st.OffsetPPM = r1p(math.Round(off/float64(cs.c.FreqHz)*1e7) / 10)
		if cs.c.Mode != "AM" {
			rms, pk := sc.fh.Deviation(0.99)
			st.DevRMSHz, st.DevPkHz = r1p(math.Round(rms)), r1p(math.Round(pk))
		}
	}
	iq := sc.iq.Stats()
	if iq.Samples > 0 {
		iq.RMSdBFS, iq.GainImbDB, iq.PhaseImbDeg, iq.ImageRejDB = r1(iq.RMSdBFS), math.Round(iq.GainImbDB*100)/100, math.Round(iq.PhaseImbDeg*100)/100, r1(iq.ImageRejDB)
		iq.DCI, iq.DCQ = math.Round(iq.DCI*1e4)/1e4, math.Round(iq.DCQ*1e4)/1e4
		iq.ClipPct = math.Round(iq.ClipPct*1000) / 1000
		st.ClipPct = iq.ClipPct
		st.IQ = &iq
	}
	snap.Stats = st

	adb := make([]float64, scopeBins)
	dsp.ReduceMean(avg, adb)
	adb = toDB(adb)
	pdb := make([]float64, scopeBins)
	dsp.DecimateMaxDB(sc.peak, pdb)
	lo, hi := dsp.DB(floorCh)-10, math.Max(maxOf(pdb), maxOf(adb))+3
	snap.Spectrum = pack(adb, lo, hi)
	pb, _ := dsp.Quantize(pdb, lo, hi)
	snap.Spectrum.Peak = base64.StdEncoding.EncodeToString(pb)
	if sc.accN > 0 { // the part-filled last row
		row := make([]float64, scopeWFBins)
		for i := range sc.acc {
			sc.acc[i] /= float64(sc.accN)
		}
		dsp.ReduceMean(sc.acc, row)
		sc.rows = append(sc.rows, row)
	}
	rows, dur := sc.rows, sc.rowDur
	for len(rows) > scopeWFRows {
		rows = mergeRows(rows)
		dur *= 2
	}
	if len(rows) > 0 {
		flat := make([]float64, 0, len(rows)*scopeWFBins)
		for _, r := range rows {
			flat = append(flat, toDB(r)...)
		}
		snap.Waterfall = &struct {
			packed
			Rows int     `json:"rows"`
			RowS float64 `json:"row_s"`
		}{pack(flat, lo, hi), len(rows), dur.Seconds()}
		snap.Waterfall.Bins = scopeWFBins
	}
	dir := spectraDir(e.s)
	if err := os.MkdirAll(dir, 0o755); err == nil {
		if bts, err := json.Marshal(snap); err == nil {
			os.WriteFile(filepath.Join(dir, id+".json"), bts, 0o644)
			pruneSpectra(dir)
		}
	}
	return &st
}

func maxOf(x []float64) float64 {
	m := math.Inf(-1)
	for _, v := range x {
		if v > m {
			m = v
		}
	}
	return m
}

var pruneMu sync.Mutex

func pruneSpectra(dir string) {
	pruneMu.Lock()
	defer pruneMu.Unlock()
	es, err := os.ReadDir(dir)
	if err != nil || len(es) <= spectraKeep {
		return
	}
	names := make([]string, 0, len(es))
	for _, e := range es {
		if strings.HasSuffix(e.Name(), ".json") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names) // ids start with the UTC time
	for _, n := range names[:max(0, len(names)-spectraKeep)] {
		os.Remove(filepath.Join(dir, n))
	}
}

// ---------------------------------------------------------------- peek

type chanPeek struct {
	T      time.Time `json:"t"`
	FreqHz int64     `json:"freq_hz"`
	Name   string    `json:"name,omitempty"`
	Mode   string    `json:"mode"`
	BW     int       `json:"bw_hz"`
	RateHz float64   `json:"fs_hz"`
	FFT    int       `json:"fft"`
	BinHz  float64   `json:"bin_hz"`
	AFCHz  float64   `json:"afc_hz"`
	Open   bool      `json:"open"`
	lin    []float64
}

type widePeek struct {
	T         time.Time
	What      string
	CenterHz  int64
	Rate      float64
	FFT       int
	Window    string
	lin       []float64 // reduced by max to 1024 bins (linear)
	floor     float64   // median of the full-resolution bins
	peakPos   float64   // full-resolution interpolated bin
	peakDB    float64
	dcSpikeDB float64
	hist      [128]int32 // bins by excess over the floor (specstats.go)
	histN     int
}

type peekStore struct {
	mu   sync.Mutex
	want map[string]time.Time
	wide map[string]*widePeek
	ch   map[string]*chanPeek
}

var peeks = &peekStore{want: map[string]time.Time{}, wide: map[string]*widePeek{}, ch: map[string]*chanPeek{}}

func (p *peekStore) wanted(dev string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return time.Since(p.want[dev]) < 15*time.Second
}

// offer is called with every spectrum the scanner computes (see specHub.tap).
func (p *peekStore) offer(dev, what string, center int64, rate float64, spec *dsp.Spectrum) {
	p.mu.Lock()
	ok := time.Since(p.want[dev]) < 15*time.Second
	last := p.wide[dev]
	p.mu.Unlock()
	interval := 200 * time.Millisecond
	if !ok {
		interval = 2 * time.Second
	}
	if last != nil && time.Since(last.T) < interval {
		return
	}
	lin := spec.Linear()
	red := make([]float64, 1024)
	for j := range red {
		a, b := j*len(lin)/1024, (j+1)*len(lin)/1024
		for _, v := range lin[a:max(b, a+1)] {
			red[j] = math.Max(red[j], v)
		}
	}
	pos, pdb := dsp.PeakInterp(lin, len(lin)/20, len(lin)-len(lin)/20)
	fl := noiseFloor(lin)
	dcDB := 0.0
	if c := len(lin) / 2; c > 1 {
		dc := math.Max(lin[c], math.Max(lin[c-1], lin[c+1]))
		dcDB = r1(dsp.DB(dc) - dsp.DB(fl))
	}
	wp := &widePeek{T: time.Now(), What: what, CenterHz: center, Rate: rate, FFT: spec.Size(), Window: dsp.BlackmanHarris,
		lin: red, floor: fl, peakPos: pos, peakDB: pdb, dcSpikeDB: dcDB}
	wp.hist, wp.histN = excessHist(lin, wp.floor, len(lin)/10, len(lin)-len(lin)/10)
	p.mu.Lock()
	p.wide[dev] = wp
	p.mu.Unlock()
}

func (p *peekStore) channel(dev string, c *chanPeek) {
	p.mu.Lock()
	p.ch[dev] = c
	p.mu.Unlock()
}

// ---------------------------------------------------------------- HTTP

var spectrumID = regexp.MustCompile(`^[0-9TZ]+-[0-9]+$`)

func round2(v float64) float64 { return math.Round(v*100) / 100 }

func windowJSON(kind string, n int, complexIQ bool) map[string]any {
	w := dsp.Window(kind, n)
	return map[string]any{"name": kind, "enbw_bins": round2(w.ENBWBins), "coherent_gain": round2(w.CoherentGain),
		"scallop_db": round2(w.ScallopDB), "processing_gain_db": round2(dsp.ProcessingGainDB(n, complexIQ)),
		"processing_gain_net_db": round2(dsp.ProcessingGainDB(n, complexIQ) - 10*math.Log10(w.ENBWBins))}
}

func packLin(lin []float64, bins int, floorDB float64) packed {
	db := make([]float64, bins)
	dsp.DecimateMaxDB(lin, db)
	return pack(db, floorDB-12, math.Max(maxOf(db)+3, floorDB+30))
}

func (s *service) registerFFT(mux *http.ServeMux) {
	s.registerSpecStats(mux) // GET /api/mapping/latest (specstats.go)
	mux.HandleFunc("GET /api/scanner/hits/{id}/spectrum", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if !spectrumID.MatchString(id) {
			http.NotFound(w, r)
			return
		}
		b, err := os.ReadFile(filepath.Join(spectraDir(s), id+".json"))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "max-age=86400, immutable")
		w.Write(b)
	})

	mux.HandleFunc("GET /api/spectrum/peek/{device}", func(w http.ResponseWriter, r *http.Request) {
		dev := r.PathValue("device")
		bins := int(qf(r, "bins", 256))
		if bins < 32 || bins > 1024 {
			bins = 256
		}
		peeks.mu.Lock()
		peeks.want[dev] = time.Now()
		wp, cp := peeks.wide[dev], peeks.ch[dev]
		peeks.mu.Unlock()
		out := map[string]any{"device": dev}
		if wp != nil && time.Since(wp.T) < 8*time.Second {
			bin := wp.Rate / float64(wp.FFT)
			fl := dsp.DB(wp.floor)
			out["wide"] = map[string]any{"t": wp.T, "age_ms": time.Since(wp.T).Milliseconds(), "what": wp.What, "center_hz": wp.CenterHz,
				"start_hz": float64(wp.CenterHz) - wp.Rate/2, "stop_hz": float64(wp.CenterHz) + wp.Rate/2, "fs_hz": wp.Rate, "fft": wp.FFT,
				"bin_hz": bin, "window": windowJSON(wp.Window, wp.FFT, true), "floor_dbfs": r1(fl), "peak_dbfs": r1(wp.peakDB),
				"dc_spike_db": wp.dcSpikeDB,
				"peak_hz": math.Round(float64(wp.CenterHz) + (wp.peakPos-float64(wp.FFT/2))*bin), "snr_db": r1(wp.peakDB - fl),
				"spectrum": packLin(wp.lin, bins, fl)}
			for k, v := range s.peekStats(dev, wp.CenterHz, &wp.hist, wp.histN) {
				out["wide"].(map[string]any)[k] = v
			}
		} else if f := s.spec.liveFrame(dev); f != nil { // the live spectrum owns this dongle
			fl := dsp.DB(dsp.Median(f.lin))
			pos, pdb := dsp.PeakInterp(f.lin, len(f.lin)/20, len(f.lin)-len(f.lin)/20)
			out["wide"] = map[string]any{"t": f.t, "age_ms": time.Since(f.t).Milliseconds(), "what": "spectrum", "center_hz": f.meta.CenterHz,
				"start_hz": f.meta.StartHz, "stop_hz": f.meta.StopHz, "fs_hz": f.meta.SampleRate, "fft": f.meta.FFT, "bin_hz": f.meta.BinHz,
				"window": windowJSON(f.meta.Window, f.meta.FFT, true), "floor_dbfs": r1(fl), "peak_dbfs": r1(pdb),
				"peak_hz": math.Round(float64(f.meta.StartHz) + pos*f.meta.BinHz), "snr_db": r1(pdb - fl), "spectrum": packLin(f.lin, bins, fl)}
			st := s.spec.stats(f)
			wm := out["wide"].(map[string]any)
			wm["margin_db"], wm["margin_why"], wm["occ_pct"], wm["occ_bins"], wm["floor_how"] = st.MarginDB, st.MarginWhy, st.OccPct, st.OccBins, st.FloorHow
			wm["floor_dbfs"], wm["snr_db"] = st.FloorDB, st.SNRdB
			if st.ClipPct != nil {
				wm["clip_pct"], wm["clip_how"] = *st.ClipPct, st.ClipHow
			}
		}
		if cp != nil && time.Since(cp.T) < 3*time.Second {
			fl := dsp.DB(dsp.Median(cp.lin))
			pos, pdb := dsp.PeakInterp(cp.lin, 0, len(cp.lin))
			span := float64(len(cp.lin)/2) * cp.BinHz
			out["channel"] = map[string]any{"t": cp.T, "age_ms": time.Since(cp.T).Milliseconds(), "freq_hz": cp.FreqHz, "name": cp.Name, "mode": cp.Mode,
				"bw_hz": cp.BW, "fs_hz": cp.RateHz, "fft": cp.FFT, "bin_hz": cp.BinHz, "afc_hz": math.Round(cp.AFCHz), "open": cp.Open,
				"start_hz": float64(cp.FreqHz) - span, "stop_hz": float64(cp.FreqHz) + span,
				"window": windowJSON(dsp.BlackmanHarris, cp.FFT, true), "floor_dbfs": r1(fl), "peak_dbfs": r1(pdb),
				"peak_offset_hz": math.Round((pos - float64(len(cp.lin)/2)) * cp.BinHz), "snr_db": r1(pdb - fl),
				"spectrum": packLin(cp.lin, min(bins, len(cp.lin)), fl)}
			hh, hn := excessHist(cp.lin, dsp.Median(cp.lin), 0, len(cp.lin))
			for k, v := range s.peekStats(dev, 0, &hh, hn) {
				out["channel"].(map[string]any)[k] = v
			}
			out["channel"].(map[string]any)["floor_how"] = "median bin of the channel spectrum"
		}
		writeJSON(w, out)
	})

	mux.HandleFunc("GET /api/spectrum/stats", func(w http.ResponseWriter, _ *http.Request) {
		s.spec.mu.Lock()
		f := s.spec.frame
		s.spec.mu.Unlock()
		if f == nil {
			writeJSON(w, map[string]any{"none": true})
			return
		}
		m := f.meta
		n := len(f.lin)
		fl := dsp.Median(f.lin)
		pos, pdb := dsp.PeakInterp(f.lin, n/20, n-n/20)
		out := map[string]any{"source": m.Source, "device": m.Device, "t": f.t, "age_ms": time.Since(f.t).Milliseconds(),
			"fft": m.FFT, "fs_hz": m.SampleRate, "bin_hz": m.BinHz, "avg": m.Avg,
			"floor_db": r1(dsp.DB(fl)), "peak_db": r1(pdb), "peak_hz": math.Round(float64(m.StartHz) + (pos+binMid(m.Window))*m.BinHz), "snr_db": r1(pdb - dsp.DB(fl))}
		st := s.spec.stats(f) // the chart overlay's numbers (specstats.go)
		out["overlay"] = st.forBins(0, f.t)
		if m.Window == dsp.Hann || m.Window == dsp.BlackmanHarris {
			wi := dsp.Window(m.Window, m.FFT)
			out["window"] = windowJSON(m.Window, m.FFT, true)
			out["rbw_hz"] = r1(m.BinHz * wi.ENBWBins)
			out["floor_dbfs_hz"] = r1(dsp.DB(fl) - 10*math.Log10(m.BinHz*wi.ENBWBins))
			c := n / 2
			if !strings.HasPrefix(m.Source, "follow:mapping") && c > 2 {
				dc := math.Max(f.lin[c], math.Max(f.lin[c-1], f.lin[c+1]))
				out["dc_spike_db"] = r1(dsp.DB(dc) - dsp.DB(fl))
			}
		} else {
			out["window"] = map[string]any{"name": m.Window}
		}
		writeJSON(w, out)
	})

	mux.HandleFunc("GET /api/scanner/dsp", func(w http.ResponseWriter, _ *http.Request) {
		rate := float64(s.cfg.Rate)
		disc := float64(s.scan.settleBytes(s.cfg.Rate)) / 2
		meas := float64(hopFFT * hopFFTs)
		bh := dsp.Window(dsp.BlackmanHarris, hopFFT)
		st := s.scan.state()
		type wk struct {
			Device     string  `json:"device"`
			Duty       string  `json:"duty"`
			State      string  `json:"state"`
			HopsPerS   float64 `json:"hops_per_s"`
			DwellMs    float64 `json:"dwell_ms"`
			AnalysedPc float64 `json:"analysed_pct"` // share of wall time whose samples reach an FFT
			OverheadMs float64 `json:"overhead_ms"`  // per hop, beyond settling and measuring
		}
		var ws []wk
		for _, x := range st.Workers {
			k := wk{Device: x.Device, Duty: x.Duty, State: x.State, HopsPerS: x.HopRate}
			if x.HopRate > 0 && (x.State == "hopping" || x.Duty == "listening") {
				k.DwellMs = r1(1000 / x.HopRate)
				k.AnalysedPc = r1(100 * x.HopRate * meas / rate)
				k.OverheadMs = r1(1000/x.HopRate - 1000*(disc+meas)/rate)
			}
			ws = append(ws, k)
		}
		writeJSON(w, map[string]any{
			"hop": map[string]any{"fs_hz": rate, "fft": hopFFT, "ffts_per_hop": hopFFTs, "bin_hz": rate / hopFFT, "rbw_hz": r1(rate / hopFFT * bh.ENBWBins),
				"window": windowJSON(dsp.BlackmanHarris, hopFFT, true), "settle_ms": s.cfg.Settle.Milliseconds(),
				"discard_ms": r1(1000 * disc / rate), "measure_ms": r1(1000 * meas / rate), "min_dwell_ms": r1(1000 * (disc + meas) / rate),
				"best_case_analysed_pct": r1(100 * meas / (disc + meas)), "usable_span_hz": rate * 0.8},
			"capture": map[string]any{"fs_hz": capRate, "offset_hz": capOffset, "squelch_fft": squelchFFT, "squelch_bin_hz": float64(capRate) / squelchFFT,
				"channel_fft": scopeFFT, "channel_fs_hz": float64(capRate) / 8, "channel_bin_hz": float64(capRate) / 8 / scopeFFT},
			"workers": ws,
		})
	})
}

// liveFrame is the hub's current frame when it is live on this dongle.
func (h *specHub) liveFrame(dev string) *specFrame {
	h.mu.Lock()
	defer h.mu.Unlock()
	f := h.frame
	if f == nil || f.meta.Source != "live" || f.meta.Device != dev || time.Since(f.t) > 3*time.Second {
		return nil
	}
	return f
}

// binMid: rtl_power rows index bins by their low edge; FFT frames by centre.
func binMid(window string) float64 {
	if window == "rtl_power" {
		return 0.5
	}
	return 0
}
