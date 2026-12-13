package main

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/sworrl/spectranode/internal/asr"
	"github.com/sworrl/spectranode/internal/dsp"
	"github.com/sworrl/spectranode/internal/freqdb"
	"github.com/sworrl/spectranode/internal/rtltcp"
	"github.com/sworrl/spectranode/internal/sdrpool"
)

const (
	capRate    = 1_024_000 // capture sample rate
	capOffset  = 256_000   // channel sits this far above the LO, clear of DC
	audioRate  = 16_000    // what whisper.cpp wants
	capBlock   = 16_384    // samples per read (16 ms)
	squelchFFT = 2048
)

// Hit is one capture: something broke squelch.
type Hit struct {
	ID             string        `json:"id"`
	Start          time.Time     `json:"start"`
	End            time.Time     `json:"end"`
	DurationS      float64       `json:"duration_s"`
	Device         string        `json:"device"`
	FreqHz         int64         `json:"freq_hz"`
	Mode           string        `json:"mode"`
	Category       string        `json:"category"`
	Name           string        `json:"name"`
	SNRdB          float64       `json:"snr_db"`
	PeakSNRdB      float64       `json:"peak_snr_db"`
	Match          *freqdb.Hit   `json:"match,omitempty"`
	Audio          string        `json:"audio,omitempty"` // file under /api/scanner/audio/
	AudioKept      bool          `json:"audio_kept"`
	Keep           bool          `json:"keep,omitempty"`          // starred by the owner: the audio is never deleted (retention.go)
	AudioRemoved   string        `json:"audio_removed,omitempty"` // why retention deleted the audio; the rest of the hit stays
	AudioRemovedAt *time.Time    `json:"audio_removed_at,omitempty"`
	Transcript     string        `json:"transcript,omitempty"`
	TxStatus       string        `json:"transcript_status,omitempty"`  // queued done failed off
	TxQuality      *asr.Quality  `json:"transcript_quality,omitempty"` // confidence, uncertain words, what the hallucination filter dropped (transcribe.go)
	TxFixes        []asr.Fix     `json:"transcript_fixes,omitempty"`   // call-sign and vocabulary corrections made
	TxRaw          string        `json:"transcript_raw,omitempty"`     // the transcript before those corrections
	TxLex          string        `json:"transcript_lexicon,omitempty"` // place lexicon version its names were corrected with (places.go)
	EndReason      string        `json:"end_reason"`
	Source         string        `json:"source"` // scanner, hold, duty:listening, duty:transcribing
	Lat            float64       `json:"lat"`
	Lon            float64       `json:"lon"`
	Scope          *scopeSummary `json:"scope,omitempty"`        // FFT measurements (fftstats.go)
	Digital        *Digital      `json:"digital,omitempty"`      // not analog voice: what it is (digital.go)
	CTCSSHz        float64       `json:"ctcss_hz,omitempty"`     // sub-audible tone heard (Goertzel bank)
	DCS            string        `json:"dcs,omitempty"`          // DCS code heard, e.g. D023N
	DTMF           string        `json:"dtmf,omitempty"`         // DTMF digits heard
	Conv           string        `json:"conversation,omitempty"` // turns on one channel less than VOICE_HANG apart share this (the first turn's id)
	VAD            *vadSummary   `json:"vad,omitempty"`          // the voice watch's lock decision (voicelock.go)
	EchoOf         *echoCause    `json:"echo_of,omitempty"`      // might be a product of a stronger signal (echoes.go)
	Echoes         []echoEvent   `json:"echoes,omitempty"`       // the echoes this signal made: images, intermod, splatter it caused
	Clean          *cleanReport  `json:"clean,omitempty"`        // how clean the transmitter looked from here, for strong signals
	Cleanup        *cleanupResult `json:"cleanup,omitempty"`     // weak clips: cleaned audio, buried-speech evidence (cleanup.go)
	Calls          []heardCall    `json:"callsigns,omitempty"`   // ham calls recognised in the transcript (hamcalls.go)
	// whole-clip tone analysis after the clip is saved (tones.go)
	ToneConf    float64        `json:"tone_conf,omitempty"`     // 0–1, for ctcss_hz or dcs
	ToneErrHz   *float64       `json:"tone_err_hz,omitempty"`   // measured CTCSS minus the standard tone
	ToneLevelDB *float64       `json:"tone_level_db,omitempty"` // CTCSS level re 5 kHz deviation
	Tail        string         `json:"tail,omitempty"`          // how it ended: reverse burst 180°, DCS turn-off code, tone stopped first, …
	Signalling  []dsp.SigEvent `json:"signalling,omitempty"`    // DTMF, 1750 Hz, 2-tone, selcall, MDC-1200, FFSK
	Tones       *toneInfo      `json:"tones,omitempty"`         // the details behind those
}

// demod turns capture-rate IQ (channel already at DC) into 16 kHz audio.
type demod struct {
	mode      string
	nco       *dsp.NCO
	d1, d2    *dsp.Decimator
	nb        *dsp.NoiseBlanker
	nbEnabled bool
	fm        *dsp.FMDemod
	am        *dsp.AMDemod
	ssb       *dsp.NCO
	audio     *dsp.RealDecimator
	deemph    *dsp.Deemphasis
	dc        *dsp.DCBlock
	afcHz     float64 // automatic frequency control: tuning error being corrected
	tmp1      []complex64
	tmp2      []complex64
	af        []float32
}

func newDemod(mode string, bw int) *demod {
	d := &demod{mode: mode, nco: dsp.NewNCO(capOffset, capRate), nb: dsp.NewNoiseBlanker(6.0), nbEnabled: envBool("DSP_NOISE_BLANKER", true), dc: dsp.NewDCBlock(120, audioRate)}
	half := float64(bw) / 2
	switch mode {
	case "WFM":
		d.d1 = dsp.NewDecimator(4, 100_000, capRate, 33) // → 256 k
		d.fm = dsp.NewFMDemod(256_000, 75_000)
		d.deemph = dsp.NewDeemphasis(75e-6, 256_000)
		d.audio = dsp.NewRealDecimator(16, 7_000, 256_000, 129) // → 16 k
	case "AM":
		d.d1 = dsp.NewDecimator(8, 40_000, capRate, 33)                // → 128 k
		d.d2 = dsp.NewDecimator(8, math.Max(3_000, half), 128_000, 65) // → 16 k
		d.am = &dsp.AMDemod{}
	case "USB", "LSB", "CW":
		d.d1 = dsp.NewDecimator(8, 40_000, capRate, 33)
		d.d2 = dsp.NewDecimator(8, 3_000, 128_000, 65)
		off := -1_500.0 // move the 0–3 kHz sideband onto DC ±1.5 kHz, then take the real part
		if mode == "LSB" {
			off = 1_500
		}
		d.ssb = dsp.NewNCO(off, audioRate)
	default: // NFM and anything else voice-like
		// Scale for ±5 kHz deviation (NWR, amateur, most land mobile); a
		// true narrowband ±2.5 kHz signal simply comes out 6 dB quieter,
		// which is far better than clipping. The channel filter has to
		// pass Carson's bandwidth (2×(5+3) kHz), wider than the raster.
		d.d1 = dsp.NewDecimator(8, 40_000, capRate, 33)                // → 128 k
		d.d2 = dsp.NewDecimator(4, math.Max(8_000, half), 128_000, 65) // → 32 k
		d.fm = dsp.NewFMDemod(32_000, 5_000)
		d.audio = dsp.NewRealDecimator(2, 3_800, 32_000, 63) // → 16 k
	}
	return d
}

// process consumes IQ at capRate (channel at +capOffset) and returns audio.
func (d *demod) process(iq []complex64) []float32 {
	d.nco.Mix(iq)
	d.tmp1 = d.d1.Process(iq, d.tmp1[:0])
	d.af = d.af[:0]
	switch d.mode {
	case "WFM":
		pcm := d.fm.Process(d.tmp1, nil)
		d.deemph.Process(pcm)
		d.af = d.audio.Process(pcm, d.af)
	case "AM":
		d.tmp2 = d.d2.Process(d.tmp1, d.tmp2[:0])
		if d.nbEnabled && d.nb != nil {
			d.nb.Process(d.tmp2)
		}
		d.af = d.am.Process(d.tmp2, d.af)
	case "USB", "LSB", "CW":
		d.tmp2 = d.d2.Process(d.tmp1, d.tmp2[:0])
		d.ssb.Mix(d.tmp2)
		for _, v := range d.tmp2 {
			d.af = append(d.af, real(v)*4)
		}
	default:
		d.tmp2 = d.d2.Process(d.tmp1, d.tmp2[:0])
		if d.nbEnabled && d.nb != nil {
			d.nb.Process(d.tmp2)
		}
		pcm := d.fm.Process(d.tmp2, nil)
		// AFC: the discriminator's mean is the carrier's offset (in units
		// of the 5 kHz deviation). Steer the mixer onto it, a little at a
		// time; dongles are commonly 10–60 ppm off.
		if off := dsp.Mean(pcm) * 5_000; len(pcm) > 0 {
			d.afcHz = math.Max(-15_000, math.Min(15_000, d.afcHz+0.3*off))
			d.nco.SetShift(capOffset+d.afcHz, capRate)
		}
		d.af = d.audio.Process(pcm, d.af)
	}
	if d.mode != "USB" && d.mode != "LSB" && d.mode != "CW" {
		d.dc.Process(d.af)
	}
	return d.af
}

// listenOpts shape a capture.
type listenOpts struct {
	holding    bool            // park here, one clip per transmission
	maxDur     time.Duration   // 0 = SCANNER_MAX_CAPTURE
	source     string          // scanner, hold, duty:listening, duty:transcribing
	noCooldown bool            // don't rest a channel that hits maxDur
	forceRec   bool            // keep the audio regardless of SCANNER_RECORD
	transcribe bool            // transcribe regardless of the scanner setting (voice watch)
	onHit      func(id string) // told the id of each clip saved
	conv       string          // conversation id (channelized watch)
	vad        *vadSummary     // lock decision (channelized watch)
	echo       *echoCause      // kept, but where a stronger signal makes echoes (echoes.go)
	clean      *cleanReport    // a strong signal's image and splatter levels (echoes.go)
	alertOnly  bool            // NOAA alert watch: decode SAME only, keep no clip (the alert hub records an alert's message)
}

// hold parks the dongle on one frequency, saving a clip each time squelch opens.
func (e *engine) hold(ctx context.Context, lease *sdrpool.Lease, conn *rtltcp.Conn, f int64) error {
	c := channel{FreqHz: f, BW: 12_500, Mode: "NFM", Category: "hold", Name: "Hold"}
	lat, lon := e.s.position()
	if m, ok := e.s.db.Nearest(f, 5_000, lat, lon); ok {
		c.Mode, c.Category, c.Name = m.Mode, m.Category, m.Name
		if m.BandwidthHz > 0 && m.BandwidthHz <= 250_000 {
			c.BW = m.BandwidthHz
		}
	}
	e.mu.Lock()
	if e.holdMode != "" { // the listener chose the demodulator
		c.Mode = e.holdMode
		c.BW = map[string]int{"WFM": 200_000, "AM": 10_000, "NFM": 12_500, "USB": 3_000, "LSB": 3_000}[c.Mode]
	}
	e.mu.Unlock()
	err := e.listen(ctx, lease, conn, c, 0, listenOpts{holding: true, source: "hold"})
	if err == nil {
		if err := setup(conn, e.s.cfg.Rate, e.s.gainFor(lease.Dev), e.s.ppmFor(lease.Dev)); err != nil {
			return err
		}
	}
	return err
}

// listen locks onto c until it goes quiet, records it and queues it for
// transcription. The rest of the dongles keep working meanwhile.
func (e *engine) listen(ctx context.Context, lease *sdrpool.Lease, conn *rtltcp.Conn, c channel, snr float64, o listenOpts) error {
	holding := o.holding
	dev := lease.Dev.ID
	lease.SetPriority(sdrpool.PrioLock)
	defer lease.SetPriority(sdrpool.PrioHop)
	cc := c
	e.setWorker(dev, func(w *workerState) {
		w.State, w.Since, w.Channel, w.SNR, w.FreqHz = "capturing", time.Now(), &cc, math.Round(snr*10)/10, c.FreqHz
	})
	if holding {
		e.setWorker(dev, func(w *workerState) { w.State = "holding" })
	}
	if err := conn.SetRate(capRate); err != nil {
		return err
	}
	lo := c.FreqHz - capOffset
	if err := conn.SetFreq(lo); err != nil {
		return err
	}
	if err := conn.Discard(e.settleBytes(capRate)); err != nil {
		return err
	}

	e.mu.Lock()
	sq, record, transcribe := e.squelchDB, e.record, e.transcribe
	e.mu.Unlock()
	transcribe = transcribe || o.transcribe
	hang, maxDur := e.s.cfg.Hang, e.s.cfg.MaxCapture
	if o.maxDur > 0 {
		maxDur = o.maxDur
	}
	if nb := e.s.guard.NextBlock(time.Now()); !nb.IsZero() {
		if left := time.Until(nb) - 10*time.Second; left < maxDur {
			maxDur = left
		}
	}
	if maxDur < 2*time.Second && !holding {
		return nil // a pass is about to need the dongle
	}

	dm := newDemod(c.Mode, c.BW)
	cs := newChanSpec(c, conn.PPM())
	defer e.s.live.stop(dev)
	spec := dsp.NewSpectrum(squelchFFT, dsp.BlackmanHarris)
	spec.Alpha = 0.5
	useIQCorr := envBool("DSP_IQ_CORR", true)
	iqc := dsp.NewIQCorrector()
	var diagBlocks int
	var prevBSmp, prevBImp int64
	raw := make([]byte, capBlock*2)
	iq := make([]complex64, 0, capBlock)
	sqIQ := make([]complex64, squelchFFT)

	var rec *clip
	var curSNR, peak float64 = snr, snr
	start := time.Now()
	lastOpen := start
	// A hop capture must see the carrier again within half a second of
	// retuning, or it was a noise burst and nothing is saved.
	open := false
	confirmBy := start.Add(500 * time.Millisecond)
	reason := "quiet"
	for {
		if ctx.Err() != nil {
			reason = "dongle needed elsewhere"
			break
		}
		e.mu.Lock()
		stillActive, stillHold := e.running || e.dutyOn, e.holdHz
		e.mu.Unlock()
		if !stillActive {
			reason = "scanner stopped"
			break
		}
		if holding && stillHold != c.FreqHz {
			reason = "hold released"
			break
		}
		if err := conn.Read(raw); err != nil {
			if rec != nil {
				e.finish(rec, o, dev, c, curSNR, peak, "dongle error", record, transcribe)
			}
			return err
		}
		clipFrac := clipFraction(raw)
		iq = dsp.U8ToIQ(raw, iq[:0])
		if useIQCorr {
			iqc.Process(iq, clipFrac)
		}

		// Squelch from an FFT of the raw block: channel power over the floor,
		// measured exactly as during hopping.
		copy(sqIQ, iq[:squelchFFT])
		spec.Add(sqIQ)
		lin := spec.Linear()
		curSNR = channelSNR(lin, noiseFloor(lin), lo, capRate, c)
		e.s.spec.tap(dev, "capture", lo, capRate, spec)
		if curSNR >= sq-3 { // a little hysteresis
			lastOpen = time.Now()
			if curSNR > peak {
				peak = curSNR
			}
			if !open {
				open = true
				start = time.Now()
			}
		}
		if !holding && !open && time.Now().After(confirmBy) {
			e.setWorker(dev, func(w *workerState) { w.FalseTriggers++ })
			return nil
		}
		af := dm.process(iq)
		diagBlocks++
		if diagBlocks%16 == 0 && e.s.diag != nil {
			e.s.diag.noteDSP(dev, lo, capRate, iqc.Stats(), nil, 0, clipFrac)
			if dm.nb != nil {
				bs := dm.nb.Stats()
				if ds := bs.Samples - prevBSmp; ds > 0 {
					e.s.diag.noteBlanker(dev, ds, bs.Impulses-prevBImp)
					prevBSmp, prevBImp = bs.Samples, bs.Impulses
				}
			}
		}
		cs.block(e, dev, rec, raw, lin, dm, curSNR >= sq-3)
		e.s.live.write(dev, c, o.source, open, curSNR, af)
		if c.Category == freqdb.CatNWR {
			e.s.alerts.feed(dev, c, af, curSNR, o.source) // SAME alerts (wxalert.go)
		}
		if open && !o.alertOnly {
			if rec == nil {
				var err error
				rec, err = e.newClip(c, dev, start)
				if err != nil {
					return err
				}
			}
			rec.write(af)
			if dm.fm != nil && dm.mode != "WFM" { // NFM: tmp2 is the channel at 32 kS/s
				if rec.tap == nil {
					rec.tap = newDigiTap()
				}
				rec.tap.add(dm.tmp2)
			}
		}
		quiet := time.Since(lastOpen) > hang
		if open && quiet {
			if !holding {
				reason = "quiet"
				break
			}
			e.finish(rec, o, dev, c, curSNR, peak, "quiet", record, transcribe)
			rec, open, peak = nil, false, 0
		}
		if open && time.Since(start) > maxDur {
			reason = "max duration"
			if !holding {
				// A carrier that never drops (broadcast, NWR, a stuck mic):
				// rest it so the scan keeps moving.
				if !o.noCooldown {
					e.mu.Lock()
					e.cooldown[c.FreqHz] = time.Now().Add(e.s.cfg.Cooldown)
					e.mu.Unlock()
				}
				break
			}
			e.finish(rec, o, dev, c, curSNR, peak, reason, record, transcribe)
			rec, open, peak = nil, false, 0
		}
	}
	if rec != nil {
		e.finish(rec, o, dev, c, curSNR, peak, reason, record, transcribe)
	}
	if c.SignalID != "" && peak > 0 {
		lat, lon := e.s.position()
		via := o.source
		if via == "" {
			via = "listen"
		}
		e.heard.observe(c.SignalID, c.FreqHz, peak, open && peak >= e.s.cfg.HeardDB, lat, lon, via)
		e.heard.flush()
	}
	return nil
}

// ---------------------------------------------------------------- clips

type clip struct {
	id    string
	path  string
	f     *os.File
	w     *bufio.Writer
	n     int64
	start time.Time
	sc    *hitScope // FFT picture of this clip (fftstats.go)
	tap   *digiTap  // channel IQ for the digital classifier (digital.go)
}

func (e *engine) newClip(c channel, dev string, start time.Time) (*clip, error) {
	dir := filepath.Join(e.s.cfg.DataDir, "scanner", "audio")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	id := clipID(start, c.FreqHz) // onair.go
	path := filepath.Join(dir, id+".wav")
	f, err := os.Create(path)
	if err != nil {
		return nil, err
	}
	cl := &clip{id: id, path: path, f: f, w: bufio.NewWriterSize(f, 64<<10), start: start}
	cl.w.Write(make([]byte, 44)) // header patched on close
	return cl, nil
}

func (cl *clip) write(af []float32) {
	var b [2]byte
	for _, v := range af {
		v *= 0.6
		if v > 0.95 || v < -0.95 { // soft limit instead of hard clipping
			v = float32(math.Tanh(float64(v)))
		}
		binary.LittleEndian.PutUint16(b[:], uint16(int16(v*32767)))
		cl.w.Write(b[:])
		cl.n += 2
	}
}

func (cl *clip) close() error {
	if err := cl.w.Flush(); err != nil {
		cl.f.Close()
		return err
	}
	hdr := make([]byte, 44)
	copy(hdr, "RIFF")
	binary.LittleEndian.PutUint32(hdr[4:], uint32(36+cl.n))
	copy(hdr[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(hdr[16:], 16)
	binary.LittleEndian.PutUint16(hdr[20:], 1)
	binary.LittleEndian.PutUint16(hdr[22:], 1)
	binary.LittleEndian.PutUint32(hdr[24:], audioRate)
	binary.LittleEndian.PutUint32(hdr[28:], audioRate*2)
	binary.LittleEndian.PutUint16(hdr[32:], 2)
	binary.LittleEndian.PutUint16(hdr[34:], 16)
	copy(hdr[36:], "data")
	binary.LittleEndian.PutUint32(hdr[40:], uint32(cl.n))
	if _, err := cl.f.WriteAt(hdr, 0); err != nil {
		cl.f.Close()
		return err
	}
	return cl.f.Close()
}

func (e *engine) finish(cl *clip, o listenOpts, dev string, c channel, snr, peak float64, reason string, record, transcribe bool) {
	record = record || o.forceRec
	if cl == nil {
		return
	}
	if err := cl.close(); err != nil {
		e.s.log.Error("clip", "err", err)
	}
	dur := float64(cl.n/2) / audioRate
	h := Hit{ID: cl.id, Start: cl.start, End: time.Now(), DurationS: math.Round(dur*10) / 10, Device: dev,
		FreqHz: c.FreqHz, Mode: c.Mode, Category: c.Category, Name: c.Name,
		SNRdB: math.Round(snr*10) / 10, PeakSNRdB: math.Round(peak*10) / 10, EndReason: reason, Source: o.source, Conv: o.conv, VAD: o.vad,
		EchoOf: o.echo, Clean: o.clean}
	h.Echoes = echoes.forParent(dev, c.FreqHz, cl.start, h.End.Add(2*time.Second))
	h.Lat, h.Lon = e.s.position()
	if dur >= 0.5 {
		h.Scope = e.saveScope(cl, h.ID)
	}
	if m, ok := e.s.db.Nearest(c.FreqHz, 2_500, h.Lat, h.Lon); ok {
		h.Match = &m
	}
	var tr tapResult
	switch {
	case o.vad != nil && o.vad.Verdict != "data":
		// The voice watch confirmed voice or a valid CTCSS/DCS code on a
		// quieted carrier: that is analog voice, whatever the symbol-line
		// features say (they called a T801's speech P25 Phase 2).
		h.CTCSSHz, h.DCS = o.vad.ToneHz, o.vad.DCS
		if cl.tap != nil {
			h.DTMF = analyseTap(cl.tap.iq, c.FreqHz, c.Category).dtmf
		}
	case cl.tap != nil:
		tr = analyseTap(cl.tap.iq, c.FreqHz, c.Category)
		h.Digital, h.CTCSSHz, h.DTMF = tr.dig, tr.ctcss, tr.dtmf
	}
	long := time.Duration(dur*float64(time.Second)) >= e.s.cfg.MinCapture
	digital := h.Digital != nil && h.Digital.Family != "dtmf"
	wantText := transcribe && e.s.cfg.WhisperURL != "" && long && !digital
	switch {
	case !long:
		os.Remove(cl.path)
	case record || wantText:
		h.Audio, h.AudioKept = filepath.Base(cl.path), record
	default:
		os.Remove(cl.path)
	}
	switch {
	case wantText:
		h.TxStatus = "queued"
	case !transcribe:
		h.TxStatus = "off"
	case e.s.cfg.WhisperURL == "":
		h.TxStatus = "no transcriber configured"
	}
	if digital {
		h.TxStatus = "not speech: " + h.Digital.Label
	}
	if !long {
		h.TxStatus = "too short"
	}
	e.s.hits.add(h)
	e.s.queueTones(h, cl.tap) // CTCSS/DCS/signalling on the whole clip, off this loop (tones.go)
	if digital && cl.tap != nil {
		if !digi.enqueue(e.s, digiJob{id: h.ID, freq: c.FreqHz, family: h.Digital.Family, rate: h.Digital.SymbolRate, iq: cl.tap.iq}) {
			h.Digital.DecodeNote = "decoder queue full"
		}
	}
	if o.onHit != nil {
		o.onHit(h.ID)
	}
	e.s.publish("scanner/hit", false, h)
	e.s.log.Info("hit", "freq_mhz", float64(c.FreqHz)/1e6, "name", c.Name, "seconds", h.DurationS, "snr", h.PeakSNRdB, "end", reason)
	if wantText {
		e.s.trans.enqueue(h.ID, cl.path, !record)
	}
}

// ---------------------------------------------------------------- hit store

type hitStore struct {
	mu   sync.Mutex
	dir  string
	max  int
	hits []Hit
}

func newHitStore(dir string, max int) *hitStore {
	hs := &hitStore{dir: dir, max: max}
	if f, err := os.Open(filepath.Join(dir, "hits.jsonl")); err == nil {
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		byID := map[string]int{}
		for sc.Scan() {
			var h Hit
			if json.Unmarshal(sc.Bytes(), &h) == nil {
				if i, ok := byID[h.ID]; ok {
					hs.hits[i] = h // later lines are updates (transcripts)
					continue
				}
				byID[h.ID] = len(hs.hits)
				hs.hits = append(hs.hits, h)
			}
		}
		f.Close()
		if len(hs.hits) > max {
			hs.hits = hs.hits[len(hs.hits)-max:]
		}
	}
	return hs
}

func (hs *hitStore) append(h Hit) {
	os.MkdirAll(hs.dir, 0o755)
	f, err := os.OpenFile(filepath.Join(hs.dir, "hits.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	b, _ := json.Marshal(h)
	f.Write(append(b, '\n'))
	f.Close()
}

func (hs *hitStore) add(h Hit) {
	hs.mu.Lock()
	hs.hits = append(hs.hits, h)
	if len(hs.hits) > hs.max {
		hs.hits = hs.hits[len(hs.hits)-hs.max:]
	}
	hs.mu.Unlock()
	hs.append(h)
}

// update changes a stored hit (transcript arrived) and returns the result.
// linkAudio points clips at their files when the file exists (clips
// recorded before audio was kept had their link dropped after
// transcription) and unlinks files that are gone.
func (hs *hitStore) linkAudio(have map[string]bool) {
	hs.mu.Lock()
	defer hs.mu.Unlock()
	for i := range hs.hits {
		h := &hs.hits[i]
		name := storedAudioName(have, h.ID+".wav") // .wav, .flac or .wav.zst (lossless.go)
		switch {
		case h.Audio == "" && name != "":
			h.Audio, h.AudioKept = name, true
		case h.Audio != "" && !have[h.Audio]:
			if alt := storedAudioName(have, h.Audio); alt != "" {
				h.Audio = alt // compressed since
			} else {
				h.Audio, h.AudioKept = "", false
			}
		}
	}
}

// forgetAudio clears the audio of clips whose files were pruned.
func (hs *hitStore) forgetAudio(gone map[string]bool) {
	hs.mu.Lock()
	defer hs.mu.Unlock()
	for i := range hs.hits {
		if gone[hs.hits[i].Audio] {
			hs.hits[i].Audio, hs.hits[i].AudioKept = "", false
		}
	}
}

func (hs *hitStore) update(id string, f func(*Hit)) (Hit, bool) {
	hs.mu.Lock()
	var out Hit
	found := false
	for i := len(hs.hits) - 1; i >= 0; i-- {
		if hs.hits[i].ID == id {
			f(&hs.hits[i])
			out, found = hs.hits[i], true
			break
		}
	}
	hs.mu.Unlock()
	if found {
		hs.append(out)
	}
	return out, found
}

func (hs *hitStore) list(limit int, since time.Time) []Hit {
	hs.mu.Lock()
	defer hs.mu.Unlock()
	out := []Hit{}
	for i := len(hs.hits) - 1; i >= 0 && (limit <= 0 || len(out) < limit); i-- {
		if !since.IsZero() && !hs.hits[i].Start.After(since) {
			break
		}
		out = append(out, hs.hits[i])
	}
	return out
}
