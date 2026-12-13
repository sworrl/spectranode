package main

// Channelized watching: sit on one tuning and watch every channel in it at
// once with a polyphase filter bank (internal/dsp pfb.go), instead of
// hopping channel to channel. A hop scanner spends ~170 ms retuning for
// ~10 ms of looking, so it sees about 6% of the time on any one window and
// misses short transmissions; the bank sees 100% of every channel in the
// window, opens squelch on each independently, and demodulates and
// records every one that opens, several at a time if need be.
//
// Per channel: bank output k (the nearest bank channel, 32 kS/s) → fine
// mixer for the residual offset and the AFC → a ±5 kHz filter for the
// squelch, measured against the noise floor (median of all bank channels,
// scaled by the two filters' noise bandwidths) → when open, the ±8 kHz NFM
// channel filter, the discriminator, 16 kHz audio, a clip, the digital
// tap and the FFT snapshot, exactly as a hop capture produces.

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"os"
	"sort"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/sworrl/spectranode/internal/dsp"
	"github.com/sworrl/spectranode/internal/rtltcp"
	"github.com/sworrl/spectranode/internal/sdrpool"
)

const (
	watchOut   = 32_000 // every bank channel's output rate
	watchBlock = 20 * time.Millisecond
)

// watchPlan is one channelized tuning.
type watchPlan struct {
	Center int64   `json:"center_hz"`
	Rate   int     `json:"fs_hz"`
	M      int     `json:"channels_in_bank"`
	D      int     `json:"decimation"`
	PassHz float64 `json:"pass_hz"`
	StopHz float64 `json:"stop_hz"`
	Chans  []int   `json:"channels"`
}

// planWatch picks the cheapest bank for a window: 1.024 MS/s with 128
// channels of 8 kHz when the channels fit in ~300 kHz (all of FRS/GMRS on
// 462 MHz does), else the scanner's 2.4 MS/s with 256 channels of 9.375 kHz.
// Either way each bank channel comes out at 32 kS/s, and its prototype
// passes ±(spacing/2 + 8 kHz) so a channel anywhere between two bank
// centres still fits whole, and stops at 32 kHz minus that, so nothing
// aliases into the passband when decimating.
func planWatch(w window, chans []channel, rate int) watchPlan {
	lo, hi := int64(math.MaxInt64), int64(math.MinInt64)
	for _, k := range w.Chans {
		lo = min(lo, chans[k].FreqHz-int64(chans[k].BW/2))
		hi = max(hi, chans[k].FreqHz+int64(chans[k].BW/2))
	}
	p := watchPlan{Chans: w.Chans}
	if hi-lo <= 300_000 {
		// Tune well below the lowest channel, so everything sits on one
		// side of the DC spike and away from it: a glitch in the sample
		// stream (a dropped USB transfer) is a step, whose energy falls
		// as 1/f² from DC, and at 60 kHz it opened every FRS channel at
		// once. 150 kHz (when the cluster fits) is 8 dB further down.
		off := min(150_000, int64(0.38*1_024_000)-(hi-lo))
		p.Rate, p.M, p.D, p.Center = 1_024_000, 128, 32, lo-max(60_000, off)
	} else {
		p.Rate, p.M, p.D, p.Center = rate, 256, rate/watchOut, w.Center
		for p.M*2 <= rate/9_000 { // keep the spacing ≤ ~9.4 kHz at other rates
			p.M *= 2
		}
	}
	sp := float64(p.Rate) / float64(p.M)
	p.PassHz = sp/2 + 8_000
	p.StopHz = float64(p.Rate)/float64(p.D) - p.PassHz
	return p
}

// wchan is one watched channel.
type wchan struct {
	c         channel
	k         int
	resid     float64
	nco       *dsp.NCO
	sq        *dsp.Decimator // ±5 kHz power-squelch filter at 32 kS/s (wideband guard, SNR display)
	ch        *dsp.Decimator // ±8 kHz NFM channel filter
	nb        *dsp.NoiseBlanker
	nbEnabled bool
	prevBSmp  int64
	prevBImp  int64
	fm        *dsp.FMDemod
	aud       *dsp.RealDecimator
	dc        *dsp.DCBlock
	hpf       *dsp.FIR // 300–3600 Hz: CTCSS out of the speech, as a radio's speaker path does
	afc       float64
	buf       []complex64
	y         []complex64
	prevP     float64
	snr       float64
	peak      float64
	start     time.Time
	rec       *clip
	tap       *digiTap
	cs        *chanSpec
	dm        *demod      // carries tmp1/tmp2/afc for the FFT snapshot code
	skipped   bool        // locked out, cooling down or captured by another dongle
	ghost     bool        // this opening is intermod / a neighbour's skirt: drop it at the end
	center    int64       // the window's tuning
	cause     *echoCause  // why it's a ghost (echoes.go)
	suspect   *echoCause  // kept, but it sits where a stronger signal makes echoes
	clean     *cleanMeter // a strong signal's image and splatter levels while locked
	clipped   bool        // locked while the ADC clipped hard: the voice check couldn't judge it
	iqr       voiceIQ     // this opening's channel IQ, for re-demodulating weak clips (voiceiq.go)
	lockFSM
}

func newWchan(c channel, bank *dsp.Channelizer, center int64) *wchan {
	k, resid := bank.Bin(float64(c.FreqHz - center))
	w := &wchan{c: c, k: k, resid: resid, center: center, nco: dsp.NewNCO(resid, watchOut),
		sq: dsp.NewDecimator(1, 5_000, watchOut, 63), ch: dsp.NewDecimator(1, math.Max(8_000, float64(c.BW)/2), watchOut, 65),
		nb: dsp.NewNoiseBlanker(6.0), nbEnabled: true,
		fm: dsp.NewFMDemod(watchOut, 5_000), aud: dsp.NewRealDecimator(2, 3_800, watchOut, 63), dc: dsp.NewDCBlock(120, audioRate)}
	w.ns = dsp.NewNoiseSquelch(watchOut, 5_000, 4_000, 6_000)
	w.hpf = speechFilter()
	w.dm = &demod{mode: "NFM", fm: w.fm}
	return w
}

// watchStats are counters for /api/scanner/channelizer.
var watchCPU struct {
	ns, samples, streamNs, blocks atomic.Int64
}

// watchOpts shape a channelized watch.
type watchOpts struct {
	listenOpts
	dwell    time.Duration // minimum time on the window
	untilQ   bool          // after dwell, stay while anything is open, then return
	scanOnly bool          // stop when the scanner and duty cycle are both off
}

// watchWindow runs the bank on one window until the dwell is over and
// every channel is idle (or the context ends). It returns how many
// transmissions it recorded.
func (e *engine) watchWindow(ctx context.Context, lease *sdrpool.Lease, conn *rtltcp.Conn, w window, chans []channel, o watchOpts) (int, error) {
	dev := lease.Dev.ID
	cnt := counters(dev)
	p := planWatch(w, chans, e.s.cfg.Rate)
	if conn.Rate() != p.Rate {
		if err := conn.SetRate(p.Rate); err != nil {
			return 0, err
		}
	}
	have, _, err := e.retuneMarked(conn, p.Center)
	if err != nil {
		if have, err = nil, conn.Discard(e.settleBytes(p.Rate)); err != nil {
			return 0, err
		}
	}
	conf := e.s.cfg.Gain
	if a := e.s.tasks.get(lease.Dev); a.GainDB != nil {
		conf = e.s.tasks.gainTenths(a)
	}
	g := gains.attach(dev, conf)
	g.at(p.Center)
	if g.cur != conf {
		if err := conn.SetGain(g.cur); err != nil {
			return 0, err
		}
	}
	bank := dsp.NewChannelizer(float64(p.Rate), p.M, p.D, p.PassHz, p.StopHz, 60)
	useIQCorr := envBool("DSP_IQ_CORR", true)
	useBlanker := envBool("DSP_NOISE_BLANKER", true)
	iqc := dsp.NewIQCorrector()
	spurs := dsp.NewSpurTracker(p.Center, float64(p.Rate), 4096)
	var ws []*wchan
	rules := e.s.tasks.get(lease.Dev)
	for _, k := range p.Chans {
		if rules.denies(chans[k].Category) {
			continue // this radio must never tune it (radiorules.go)
		}
		wc := newWchan(chans[k], bank, p.Center)
		wc.nbEnabled = useBlanker
		ws = append(ws, wc)
	}
	if len(ws) == 0 {
		return 0, nil
	}
	wb := newWatchBank(bank, ws)
	wb.setSpurFilter(p.Center, func(f float64) bool { return spurs.IsSpurHz(f, float64(p.Rate)/4096*2) })
	e.mu.Lock()
	record, transcribe := e.record, e.transcribe
	e.mu.Unlock()
	record = record || o.forceRec
	transcribe = transcribe || o.transcribe
	maxDur := e.s.cfg.MaxCapture
	if o.maxDur > 0 {
		maxDur = o.maxDur
	}
	hang := envDur("VOICE_HANG", 1500*time.Millisecond)
	lockWin := envDur("VOICE_LOCK_MS", 300*time.Millisecond)
	readN := int(float64(p.Rate) * watchBlock.Seconds())
	raw := make([]byte, 2*readN)
	iq := make([]complex64, 0, readN)
	spec := dsp.NewSpectrum(4096, dsp.BlackmanHarris)
	lastSpec := time.Time{}
	t0 := time.Now()
	recorded := 0
	wideFor := 0
	var heard *wchan            // the channel the live audio follows (live.go)
	var strongNow, farNow []sig // strong signals in this window, and any dongle's (echoes.go)
	defer func() {
		for _, c := range ws {
			switch c.st {
			case stLocked:
				e.endTurn(c, dev, o, record, transcribe, "dongle needed elsewhere")
			case stData:
				e.endData(c, dev, o, record)
			}
			e.release(c, dev)
		}
		e.s.live.stop(dev)
	}()
	for {
		if ctx.Err() != nil {
			return recorded, nil
		}
		if o.scanOnly && !e.active() {
			return recorded, nil
		}
		busy := false
		for _, c := range ws {
			busy = busy || (c.st != stIdle && c.st != stHang)
		}
		if el := time.Since(t0); el >= o.dwell && (!busy || !o.untilQ) {
			return recorded, nil
		}
		if nb := e.s.guard.NextBlock(time.Now()); !nb.IsZero() && time.Until(nb) < 10*time.Second {
			return recorded, nil // a pass needs the dongle
		}
		if have, err = readAfter(conn, raw, have); err != nil {
			return recorded, err
		}
		tc := time.Now()
		clip := clipFraction(raw)
		iq = dsp.U8ToIQ(raw, iq[:0])
		if useIQCorr {
			iqc.Process(iq, clip)
		}
		if time.Since(lastSpec) > 250*time.Millisecond { // radio cards / follow view
			spec.Reset()
			spec.Add(iq[:4096])
			spurs.Add(spec.Linear())
			if e.s.diag != nil {
				e.s.diag.noteDSP(dev, p.Center, float64(p.Rate), iqc.Stats(), spurs.Spurs(), wb.floor, clip)
			}
			e.s.spec.tap(dev, o.source, p.Center, float64(p.Rate), spec)
			lastSpec = time.Now()
			var others []int64
			for _, x := range strongNow {
				others = append(others, x.f)
			}
			for _, c := range ws {
				if c.st == stLocked && c.snr >= 35 {
					if c.clean == nil {
						c.clean = &cleanMeter{f: c.c.FreqHz}
					}
					c.clean.add(spec.Linear(), p.Center, float64(p.Rate), clip, others)
				}
			}
		}
		if !wb.measure(iq) {
			continue
		}
		now := time.Now()
		e.mu.Lock()
		for _, c := range ws {
			f := c.c.FreqHz
			c.skipped = c.st == stIdle && (e.lockouts[f] || (e.capturing[f] != "" && e.capturing[f] != dev) || now.Before(e.cooldown[f]))
		}
		e.mu.Unlock()
		// Demodulate every channel first, so the overload and ghost
		// decisions below see the whole window at once.
		type dem struct {
			y     []complex64
			pcm   []float32
			af    []float32
			ghost bool
			cause *echoCause
		}
		ds := make([]dem, len(ws))
		var bSmp, bImp int64
		for i, c := range ws {
			ds[i].y, ds[i].pcm, ds[i].af = c.demodBlock()
			if c.nb != nil {
				st := c.nb.Stats()
				bSmp += st.Samples - c.prevBSmp
				bImp += st.Impulses - c.prevBImp
				c.prevBSmp, c.prevBImp = st.Samples, st.Impulses
			}
		}
		if e.s.diag != nil && bSmp > 0 {
			e.s.diag.noteBlanker(dev, bSmp, bImp)
		}
		if g := gains.forDev(dev); g != nil {
			if t, changed := g.block(clip, now); changed {
				if err := conn.SetGain(t); err != nil {
					return recorded, err
				}
				cnt.GainSteps.Add(1)
				e.s.log.Info("voice gain", "device", dev, "gain_db", float64(t)/10, "clip_pct", math.Round(clip*1000)/10, "why", g.lastWhy())
			}
		}
		// Overload and ghosts. An 8-bit ADC driven into clipping by a
		// nearby handheld makes intermod everywhere in the window: at
		// 14:42 a T801 quieted all 15 FRS/GMRS channels at once for 29 s,
		// each with a different fake tone. Treat that as one transmission
		// on the strongest channel. The old guard counted power-squelch
		// jumps on idle channels in one block; it never tripped there
		// because the floor (median of the bank) rose with everything and
		// the channels crossed the line at different moments.
		var leader *wchan
		nq := 0
		for _, c := range ws {
			if c.q >= voiceOpenQ || c.st == stCand || c.st == stLocked || c.st == stData {
				nq++
				if leader == nil || c.snr > leader.snr {
					leader = c
				}
			}
		}
		mass := nq >= max(4, len(ws)/3)
		clipping := g0clip(dev, clip)
		heavy := g0heavy(dev)
		if mass && wideFor == 0 {
			cnt.Overloads.Add(1)
		}
		if mass {
			wideFor = 3
		} else if wideFor > 0 {
			wideFor--
		}
		strongNow = strongNow[:0]
		for _, c := range ws {
			if c.snr >= strongDB && (c.q >= voiceOpenQ || c.st == stCand || c.st == stLocked || c.st == stData) {
				strongNow = append(strongNow, sig{c.c.FreqHz, c.snr})
			}
		}
		echoes.saw(dev, p.Center, float64(p.Rate), strongNow)
		if leader != nil {
			farNow = echoes.recent(3*time.Second, "")
		}
		for i, c := range ws {
			if c == leader || leader == nil {
				continue
			}
			ds[i].cause = ghostCause(c, leader, strongNow, farNow, p.Center, mass || wideFor > 0, clipping, heavy)
			ds[i].ghost = ds[i].cause != nil
		}
		var focus *wchan
		var focusAF, heardAF []float32
		for i, c := range ws {
			y, pcm, af := ds[i].y, ds[i].pcm, ds[i].af
			if ds[i].ghost {
				switch c.st {
				case stIdle, stHang:
					if c.q >= voiceOpenQ && !c.skipped {
						echoes.note(dev, p.Center, c.c, c.snr, ds[i].cause, "kept closed")
					}
					continue // a ghost doesn't open
				case stCand:
					cnt.Ghosts.Add(1)
					echoes.note(dev, p.Center, c.c, c.peak, ds[i].cause, "dropped before recording")
					onair.reject(c, ds[i].cause.short())
					e.release(c, dev)
					continue
				default:
					c.ghost = true // finish the clip, then throw it away
					if c.cause == nil {
						c.cause = ds[i].cause
					}
				}
			}
			switch c.st {
			case stIdle, stHang:
				if c.st == stHang && now.Sub(c.hangAt) > hang {
					c.st = stIdle // the conversation is over
				}
				if c.q >= voiceOpenQ && !c.skipped && !autolocks.locked(c.c.FreqHz) && !e.strongerNeighbour(c, ws) {
					cnt.Candidates.Add(1)
					c.reset()
					c.st, c.candAt, c.start, c.peak, c.afc = stCand, now, now.Add(-2*watchBlock), c.snr, 0
					c.tap = newDigiTap()
					c.cause, c.clean, c.suspect, c.clipped = nil, nil, suspectOf(c, strongNow, farNow, p.Center), false
					e.mu.Lock()
					e.capturing[c.c.FreqHz] = dev
					e.mu.Unlock()
				}
				if c.st == stIdle || c.st == stHang {
					continue
				}
			}
			// candidate, locked, data
			c.peak = math.Max(c.peak, c.snr)
			if off := dsp.Mean(pcm) * 5_000; len(pcm) > 0 { // AFC, as the hop capture does
				c.afc = math.Max(-4_000, math.Min(4_000, c.afc+0.3*off))
			}
			c.tap.add(y)
			c.iqKeep(y) // voiceiq.go
			reversed := c.feed(af, pcm)
			c.pend = append(c.pend, pendBlock{af, c.q})
			c.dm.tmp1, c.dm.tmp2, c.dm.afcHz = y, y, c.afc
			if c.rec != nil {
				c.cs.block(e, dev, c.rec, raw, nil, c.dm, c.q >= voiceCloseQ)
			}
			voiced := c.voicedRecent() >= 3 || c.tone > 0 || c.dcs != ""
			switch c.st {
			case stCand:
				switch {
				case e.strongerNeighbour(c, ws):
					cnt.Bursts.Add(1) // the skirt of a stronger signal next door
					onair.reject(c, "the edge of a stronger signal next door")
					e.release(c, dev)
				case voiced:
					if err := e.lockOn(c, dev, conn.PPM(), stLocked); err != nil {
						return recorded, err
					}
				case c.lowFor >= 2:
					cnt.Bursts.Add(1) // quieted for a moment, never sounded like anything
					onair.reject(c, "a short burst that never sounded like anything")
					e.release(c, dev)
				case now.Sub(c.candAt) >= lockWin && heavy && c == leader:
					// Clipped audio can't be trusted to sound like voice (or
					// not): the strongest copy of a point-blank handheld is
					// recorded as a transmission, never sent to the data check.
					c.clipped = true
					if err := e.lockOn(c, dev, conn.PPM(), stLocked); err != nil {
						return recorded, err
					}
				case now.Sub(c.candAt) >= lockWin:
					cnt.DataOpens.Add(1)
					if err := e.lockOn(c, dev, conn.PPM(), stData); err != nil {
						return recorded, err
					}
				}
			case stData:
				switch {
				case voiced: // keyed up silent, then talked
					c.st = stLocked
					c.lockMs = float64(now.Sub(c.candAt).Milliseconds())
					cnt.VoiceLocks.Add(1)
					cnt.DataOpens.Add(-1)
				case c.lowFor >= voiceEndBlk || now.Sub(c.candAt) > envDur("VOICE_DATA_MAX", 6*time.Second):
					e.endData(c, dev, o, record)
					e.release(c, dev)
				}
			case stLocked:
				if reversed && c.revAt < 0 {
					// mark where the unkey began (up to 100 ms back: the
					// tracker's window); the turn ends when the carrier does
					c.revAt = max(0, len(c.pend)-5)
				} else if !reversed && c.lowFor == 0 && c.revAt >= 0 && len(c.pend) > 0 && c.revAt < len(c.pend)-10 {
					c.revAt = -1 // carrier stayed up 200 ms past it: it wasn't an unkey
				}
				switch {
				case c.lowFor >= voiceEndBlk:
					why := "carrier dropped"
					if c.revAt >= 0 {
						why = "CTCSS reverse burst, then carrier dropped"
						cnt.ReverseBursts.Add(1)
					}
					e.endTurn(c, dev, o, record, transcribe, why)
					recorded++
				case now.Sub(c.start) > maxDur:
					e.endTurn(c, dev, o, record, transcribe, "max duration")
					recorded++
					if !o.noCooldown {
						e.mu.Lock()
						e.cooldown[c.c.FreqHz] = time.Now().Add(e.s.cfg.Cooldown)
						e.mu.Unlock()
					}
				}
			}
			onair.block(dev, o.source, c, af) // the console's live card (onair.go)
			// write what's older than the delay line
			if c.rec != nil && len(c.pend) > voicePend {
				drop := len(c.pend) - voicePend
				for _, b := range c.pend[:drop] {
					c.rec.write(b.af)
				}
				c.pend = append(c.pend[:0], c.pend[drop:]...)
				if c.revAt >= 0 {
					c.revAt = max(0, c.revAt-drop)
				}
			}
			if c.st == stLocked && (focus == nil || c.snr > focus.snr) {
				focus, focusAF = c, af
			}
			if c == heard {
				heardAF = af
			}
		}
		// Live audio stays on one channel while it's locked (the strongest
		// when it picks), and goes quiet while its carrier isn't quieted,
		// so the unkey noise burst isn't played.
		if heard == nil || heard.st != stLocked {
			heard, heardAF = focus, focusAF
		}
		if heard != nil && heard.q >= voiceCloseQ {
			e.s.live.write(dev, heard.c, o.source, true, heard.snr, heard.liveAudio(heardAF)) // weak openings cleaned (livecleanup.go)
		} else {
			e.s.live.quiet(dev)
		}
		watchCPU.ns.Add(int64(time.Since(tc)))
		watchCPU.samples.Add(int64(readN))
		watchCPU.streamNs.Add(int64(watchBlock))
		watchCPU.blocks.Add(1)
	}
}

// demodBlock runs one block of a channel (already mixed onto DC by the
// bank) through the NFM filter and discriminator, updates the noise
// squelch's quieting c.q (a 2-block average) and returns the channel IQ,
// the discriminator output and 16 kHz audio.
func (c *wchan) demodBlock() (y []complex64, pcm, af []float32) {
	y = c.ch.Process(c.buf, nil)
	if c.nbEnabled && c.nb != nil {
		c.nb.Process(y)
	}
	pcm = c.fm.Process(y, nil)
	idle := (c.st == stIdle || c.st == stHang) && c.snr < 3
	qb := c.ns.Block(pcm, idle)
	c.q = (qb + c.prevQ) / 2
	c.prevQ = qb
	af = c.aud.Process(pcm, nil)
	c.dc.Process(af)
	af = c.hpf.Process(af, nil)
	if c.q >= voiceCloseQ {
		c.lowFor = 0
	} else {
		c.lowFor++
	}
	c.buf = c.buf[:0]
	return y, pcm, af
}

// speechFilter is the voice band, 300–3600 Hz at 16 kHz.
func speechFilter() *dsp.FIR { return dsp.NewBandPass(300, 3_600, audioRate, 127) }

// lockOn starts a clip for a channel that is now locked (voice) or data.
func (e *engine) lockOn(c *wchan, dev string, ppm int, st chState) error {
	now := time.Now()
	c.st = st
	c.lockMs = float64(now.Sub(c.candAt).Milliseconds())
	c.conv = convs.get(c.c.FreqHz, now)
	var err error
	if c.rec, err = e.newClip(c.c, dev, c.start); err != nil {
		return err
	}
	if c.conv == "" {
		c.conv = c.rec.id
	}
	c.rec.tap = c.tap
	c.cs = newChanSpecFs(c.c, ppm, watchOut)
	if st == stLocked {
		if (c.tone > 0 || c.dcs != "") && c.voicedRecent() < 3 {
			counters(dev).ToneLocks.Add(1)
		} else {
			counters(dev).VoiceLocks.Add(1)
		}
	}
	e.setWorker(dev, func(ws *workerState) {
		cc := c.c
		ws.State, ws.Channel, ws.SNR, ws.FreqHz = "capturing", &cc, math.Round(c.snr*10)/10, c.c.FreqHz
	})
	return nil
}

// endTurn closes a locked clip: trims the squelch tail (and extra blocks
// after a reverse burst), writes the rest and hands it to finish.
func (e *engine) endTurn(c *wchan, dev string, o watchOpts, record, transcribe bool, why string) {
	if c.ghost {
		e.dropGhost(c, dev)
		return
	}
	trimmed := c.trimTail()
	for _, b := range c.pend {
		c.rec.write(b.af)
	}
	verdict := "voice"
	if c.voiced*10 < c.frames && (c.tone > 0 || c.dcs != "") {
		verdict = "tone" // keyed up with a valid CTCSS/DCS code, little speech
		if c.voiced == 0 && !c.clipped && time.Duration(c.frames)*watchBlock < 5*time.Second {
			// A short key-up with no speech at all (a kerchunk or an ID
			// tail): keep it as activity, skip whisper. Longer ones may be
			// speech buried in noise the voicing rule can't see, so they
			// still go to whisper.
			verdict, transcribe = "kerchunk", false
		}
	}
	if c.clipped && verdict == "voice" && c.voiced*10 < c.frames {
		verdict = "voice, unchecked: our ADC was clipping hard" // recorded as a transmission; the clipped audio couldn't be judged
	}
	lo := o.listenOpts
	lo.conv, lo.vad = c.conv, c.summary(verdict, why, trimmed)
	e.echoOpts(c, dev, &lo)
	e.iqSave(c, lo.vad) // voiceiq.go: weak openings keep their IQ
	onair.done(c, why)
	rec, snr, peak := c.rec, c.snr, c.peak
	go e.finish(rec, lo, dev, c.c, snr, peak, why, record, transcribe)
	c.rec, c.pend = nil, nil
	c.st, c.hangAt, c.convAt = stHang, time.Now(), time.Now()
	convs.set(c.c.FreqHz, c.conv, time.Now())
	e.mu.Lock()
	if e.capturing[c.c.FreqHz] == dev {
		delete(e.capturing, c.c.FreqHz)
	}
	e.mu.Unlock()
}

// endData closes an opening that never sounded like voice: the digital
// classifier decides whether it was data (kept as a digital hit) or a
// carrier, birdie or tone (dropped, counted toward an autolock).
func (e *engine) endData(c *wchan, dev string, o watchOpts, record bool) {
	if c.ghost {
		e.dropGhost(c, dev)
		return
	}
	trimmed := c.trimTail()
	for _, b := range c.pend {
		c.rec.write(b.af)
	}
	lo := o.listenOpts
	lo.conv, lo.vad = c.conv, c.summary("data", "carrier dropped", trimmed)
	e.echoOpts(c, dev, &lo)
	onair.end(c, "checking", "")
	rec, snr, peak, ch, dur := c.rec, c.snr, c.peak, c.c, time.Since(c.candAt)
	cnt := counters(dev)
	c.rec, c.pend = nil, nil
	go func() {
		tr := analyseTap(rec.tap.iq, ch.FreqHz, ch.Category)
		if tr.dig != nil {
			cnt.DataDigital.Add(1)
			onair.settle(rec.id, "done", tr.dig.Label)
			e.finish(rec, lo, dev, ch, snr, peak, "carrier dropped", record, false)
			return
		}
		cnt.DataCarrier.Add(1)
		onair.settle(rec.id, "rejected", "a plain carrier, no voice or data")
		rec.close()
		os.Remove(rec.path)
		sk := dsp.Median(dsp.SpectralKurtosis(rec.tap.iq, 256))
		if peak >= 8 && autolocks.nonVoice(ch, dur, sk > 1) {
			cnt.Autolocks.Add(1)
			e.s.log.Info("autolock", "freq_mhz", float64(ch.FreqHz)/1e6, "name", ch.Name)
		}
	}()
}

// ghostCause decides whether channel c's opening is a product of a
// stronger signal, and names it (echoes.go). The original rule, measured
// on the real T801 events: every channel but the leader (the strongest
// quieted channel in the window) during a mass opening; anything 25 dB
// under it while the ADC clips (intermod lands anywhere in the window); a
// neighbour within 30 kHz 20 dB under it, unless its own quieting and its
// own, different CTCSS/DCS code say it is a separate radio. Added: a
// channel 20 dB under a strong signal (strong: this window's, far: any
// dongle's, for the tuner image) at its mirror image, tuner image or
// 3rd-order intermod spot is a ghost even without clipping, unless it has
// its own different code. The specific name wins when both apply. And
// with the ADC clipping hard (heavy: over 20% of samples), the same
// transmission lands on 2–4 FRS channels at near the same level (5 of 29
// clips the classifier called data were such copies of voice, at 74–88%
// clipping), so every quieted channel weaker than the leader is its copy
// unless it has its own different code.
func ghostCause(c, leader *wchan, strong, far []sig, center int64, mass, clipping, heavy bool) *echoCause {
	if c == leader || leader == nil {
		return nil
	}
	independent := c.q >= 20 && (c.tone > 0 || c.dcs != "") && (leader.tone > 0 || leader.dcs != "") &&
		(c.tone != leader.tone || c.dcs != leader.dcs)
	near := abs(c.c.FreqHz-leader.c.FreqHz) <= 30_000
	below := leader.snr - c.snr
	copied := heavy && below >= 0 && !independent
	generic := mass || copied || (clipping && below > 25) || (near && below > 20 && !independent)
	if center != 0 && (!independent || mass) {
		if p := productOf(c.c.FreqHz, c.snr, center, strong, far, 20); p != nil {
			return p
		}
	}
	if !generic {
		return nil
	}
	lc := &echoCause{ParentHz: leader.c.FreqHz, ParentSNR: leader.snr, BelowDB: below}
	switch {
	case mass:
		lc.Kind, lc.Side = "overload", "receiver"
		lc.Text = fmt.Sprintf("Opened together with a big share of the window's channels. A strong signal (the loudest was %s MHz) pushed our receiver's 8-bit ADC into clipping, and clipping sprays fake signals across the whole window, each with its own made-up tone. Our receiver made this; there was one real transmission.", mhz(leader.c.FreqHz))
	case copied && below <= 25:
		lc.Kind, lc.Side = "overload", "receiver"
		lc.Text = fmt.Sprintf("A copy of %s MHz, only %.0f dB weaker. Our ADC was clipping hard (over a fifth of its samples at full scale), and that copies one strong transmission onto several channels at nearly the same level. The strongest copy is the real one; this was our receiver.", mhz(leader.c.FreqHz), below)
	case clipping && below > 25:
		lc.Kind, lc.Side = "overload", "receiver"
		lc.Text = fmt.Sprintf("%.0f dB under %s MHz while our ADC was clipping on it. When the ADC clips, the overload makes intermod anywhere in the window, so anything this far under the real signal is treated as the overload's doing.", below, mhz(leader.c.FreqHz))
	default:
		lc.Kind, lc.Side = "skirt", "either"
		lc.Text = fmt.Sprintf("%.1f kHz from %s MHz and %.0f dB weaker, with no code of its own. Either that radio is splattering into the next channel (its modulation and noise spilling sideways), or our receiver's oscillator noise is smearing the strong signal over (reciprocal mixing). On a handheld this close it's mostly the transmitter.", float64(abs(c.c.FreqHz-leader.c.FreqHz))/1e3, mhz(leader.c.FreqHz), below)
	}
	return lc
}

// isGhost is ghostCause as a yes or no, on the leader alone.
func isGhost(c, leader *wchan, mass, clipping bool) bool {
	return ghostCause(c, leader, nil, nil, 0, mass, clipping, false) != nil
}

// suspectOf: an opening kept as real (its own code, or not far enough
// under) that still sits at a stronger signal's product spot or skirt.
func suspectOf(c *wchan, strong, far []sig, center int64) *echoCause {
	if p := productOf(c.c.FreqHz, c.snr, center, strong, far, 10); p != nil {
		p.Text = "Kept, but check it: " + p.Text
		return p
	}
	for _, s := range strong {
		if s.f != c.c.FreqHz && abs(s.f-c.c.FreqHz) <= 30_000 && s.snr >= c.snr+15 {
			return &echoCause{Kind: "skirt", ParentHz: s.f, ParentSNR: s.snr, BelowDB: s.snr - c.snr, Side: "either",
				Text: fmt.Sprintf("Kept, but check it: %.1f kHz from a much stronger signal on %s MHz (%.0f dB stronger). Its own tone or quieting said it's a separate radio, but splatter from the strong one can look like that.", float64(abs(s.f-c.c.FreqHz))/1e3, mhz(s.f), s.snr-c.snr)}
		}
	}
	return nil
}

// short is the cause in a few words, for the listening-now card.
func (ec *echoCause) short() string {
	if ec == nil {
		return "a ghost of a stronger signal (intermod or overload)"
	}
	return map[string]string{"image": "a mirror image of ", "if_image": "a tuner image of ", "imd3": "intermod of ",
		"skirt": "splatter from ", "overload": "overload from ", "harmonic": "a harmonic of "}[ec.Kind] + mhz(ec.ParentHz) + " MHz"
}

// echoOpts hands a finished turn's echo findings to its hit.
func (e *engine) echoOpts(c *wchan, dev string, lo *listenOpts) {
	if c.suspect != nil {
		echoes.note(dev, c.center, c.c, c.peak, c.suspect, "kept (suspicious)")
	}
	lo.echo, c.suspect = c.suspect, nil
	if c.clean != nil {
		lo.clean = c.clean.report(echoes.harmonics(dev, c.c.FreqHz))
		c.clean = nil
	}
}

// dropGhost throws away a clip that turned out to be intermod or the skirt
// of a stronger signal.
func (e *engine) dropGhost(c *wchan, dev string) {
	counters(dev).Ghosts.Add(1)
	echoes.note(dev, c.center, c.c, c.peak, c.cause, "recorded, then thrown away")
	onair.reject(c, c.cause.short()+", thrown away")
	c.cause, c.clean, c.suspect = nil, nil, nil
	if c.rec != nil {
		c.rec.close()
		os.Remove(c.rec.path)
	}
	c.rec, c.pend, c.ghost = nil, nil, false
	c.st = stIdle
	e.mu.Lock()
	if e.capturing[c.c.FreqHz] == dev {
		delete(e.capturing, c.c.FreqHz)
	}
	e.mu.Unlock()
}

// release returns a channel to idle (or hang) and frees it for other dongles.
func (e *engine) release(c *wchan, dev string) {
	if c.st == stCand || c.st == stData || c.st == stLocked {
		if c.convAt.IsZero() || time.Since(c.convAt) > envDur("VOICE_HANG", 1500*time.Millisecond) {
			c.st = stIdle
		} else {
			c.st = stHang
		}
	}
	e.mu.Lock()
	if e.capturing[c.c.FreqHz] == dev {
		delete(e.capturing, c.c.FreqHz)
	}
	e.mu.Unlock()
}

// watchBank is the bank plus its watched channels and the noise floor.
type watchBank struct {
	bank   *dsp.Channelizer
	ws     []*wchan
	binPow []float64
	usable []int
	scale  float64
	floor  float64 // per-channel noise power behind the squelch filter
	center int64
	isSpur func(float64) bool
}

func newWatchBank(bank *dsp.Channelizer, ws []*wchan) *watchBank {
	// noise calibration: an empty bank channel holds N0·ENBW_bank; the
	// squelch filter after it passes N0·ENBW_sq
	sqBW := dsp.FIRNoiseBW(dsp.LowPass(5_000, watchOut, 63), watchOut)
	wb := &watchBank{bank: bank, ws: ws, binPow: make([]float64, bank.M), scale: sqBW / bank.ENBWHz}
	for k := 0; k < bank.M; k++ {
		f := bank.BinHz(k)
		if math.Abs(f) > 1.5*bank.Spacing() && math.Abs(f) < 0.4*bank.Fs {
			wb.usable = append(wb.usable, k)
		}
	}
	return wb
}

func (wb *watchBank) setSpurFilter(center int64, fn func(float64) bool) {
	wb.center = center
	wb.isSpur = fn
}

// measure runs one block through the bank: every watched channel gets its
// samples (mixed onto DC, in c.buf) and its squelch SNR (c.snr, a 2-block
// average over the floor). False if the block was too short for a frame.
func (wb *watchBank) measure(iq []complex64) bool {
	for k := range wb.binPow {
		wb.binPow[k] = 0
	}
	frames := 0
	wb.bank.Process(iq, func(fr []complex128) {
		for k, v := range fr {
			wb.binPow[k] += real(v)*real(v) + imag(v)*imag(v)
		}
		for _, c := range wb.ws {
			c.buf = append(c.buf, complex64(fr[c.k]))
		}
		frames++
	})
	if frames == 0 {
		return false
	}
	up := make([]float64, 0, len(wb.usable))
	for _, k := range wb.usable {
		if wb.isSpur != nil && wb.center != 0 && wb.isSpur(float64(wb.center)+wb.bank.BinHz(k)) {
			continue
		}
		up = append(up, wb.binPow[k]/float64(frames))
	}
	if len(up) == 0 {
		up = make([]float64, len(wb.usable))
		for i, k := range wb.usable {
			up[i] = wb.binPow[k] / float64(frames)
		}
	}
	sort.Float64s(up)
	// the median of a mean of many exponentials sits close to its mean
	wb.floor = up[len(up)/2] * wb.scale
	for _, c := range wb.ws {
		c.nco.SetShift(c.resid+c.afc, watchOut)
		c.nco.Mix(c.buf)
		q := c.sq.Process(c.buf, c.y[:0])
		pw := dsp.Power(q)
		c.y = q
		ps := (pw + c.prevP) / 2
		if c.prevP == 0 {
			ps = pw
		}
		c.prevP = pw
		c.snr = dsp.DB(ps) - dsp.DB(wb.floor)
	}
	return true
}

// strongerNeighbour: a channel doesn't open on the skirt of an active
// signal 20 dB stronger within 30 kHz. FRS/GMRS channels are 12.5 kHz
// apart, and a strong handheld 25 kHz away quieted its neighbour by 5–8 dB
// and leaked its CTCSS tone into it (14:16, 462.7125 into 462.6875).
func (e *engine) strongerNeighbour(c *wchan, ws []*wchan) bool {
	for _, o := range ws {
		if o != c && abs(o.c.FreqHz-c.c.FreqHz) <= 30_000 && o.snr >= c.snr+20 && (o.st != stIdle || o.q >= voiceOpenQ) {
			return true
		}
	}
	return false
}

// newChanSpecFs is newChanSpec for a channel stream at fs (the bank's
// 32 kS/s outputs rather than the capture's 128 kS/s stage).
func newChanSpecFs(c channel, ppm int, fs float64) *chanSpec {
	cs := newChanSpec(c, ppm)
	bw := float64(c.BW)
	if bw <= 0 {
		bw = 12_500
	}
	half := math.Max(5_000, math.Min(1.25*bw, 0.4*fs))
	cs.fs, cs.bin = fs, fs/scopeFFT
	cs.span = int(half / cs.bin)
	cs.frame, cs.row = make([]float64, 2*cs.span+1), make([]float64, 2*cs.span+1)
	return cs
}

// ---------------------------------------------------------------- voice watch scheduling

// voiceDwell: VOICE_PRIMARY_DWELL on the FRS/GMRS windows, VOICE_DWELL on
// the others, longer for a window that was busy in the last two minutes.
func envDur(k string, def time.Duration) time.Duration {
	if v, err := time.ParseDuration(os.Getenv(k)); err == nil && v > 0 {
		return v
	}
	return def
}

func envBool(k string, def bool) bool {
	if v, err := strconv.ParseBool(os.Getenv(k)); err == nil {
		return v
	}
	return def
}

// registerWatch serves GET /api/scanner/channelizer: each voice radio's
// channelized windows, what the bank costs, the voice-lock counters (the
// false-trigger numbers), revisit times, retune dead time and autolocks.
func (s *service) registerWatch(mux *http.ServeMux) {
	s.registerAutolock(mux)
	s.registerEchoes(mux) // GET /api/scanner/echoes (echoes.go)
	s.registerOnAir(mux)  // GET /api/scanner/live (onair.go)
	mux.HandleFunc("GET /api/scanner/channelizer", func(w http.ResponseWriter, _ *http.Request) {
		type win struct {
			watchPlan
			SpacingHz float64  `json:"spacing_hz"`
			OutHz     float64  `json:"out_rate_hz"`
			Taps      int      `json:"taps"`
			Freqs     []int64  `json:"freqs_hz"`
			Names     []string `json:"names"`
		}
		out := map[string]any{}
		devs := map[string]any{}
		for _, a := range s.tasks.list() {
			v := s.scan.voiceListFor(a.Device)
			v.mu.Lock()
			chans, wins := v.chans, v.wins
			v.mu.Unlock()
			if a.Idle != "voice" && len(wins) == 0 {
				continue
			}
			var ws []win
			for _, wd := range wins {
				p := planWatch(wd, chans, s.cfg.Rate)
				x := win{watchPlan: p, SpacingHz: float64(p.Rate) / float64(p.M), OutHz: float64(p.Rate) / float64(p.D),
					Taps: len(dsp.KaiserLowPass(p.PassHz, p.StopHz, float64(p.Rate), 60))}
				for _, k := range p.Chans {
					x.Freqs = append(x.Freqs, chans[k].FreqHz)
					x.Names = append(x.Names, chans[k].Name)
				}
				ws = append(ws, x)
			}
			d := map[string]any{"enabled": envBool("VOICE_CHANNELIZE", true), "windows": ws,
				"primary_dwell_s": envDur("VOICE_PRIMARY_DWELL", 3*time.Second).Seconds(), "dwell_s": envDur("VOICE_DWELL", 1500*time.Millisecond).Seconds(),
				"max_revisit_s": envDur("VOICE_MAX_REVISIT", 25*time.Second).Seconds(), "hang_s": envDur("VOICE_HANG", 1500*time.Millisecond).Seconds(),
				"lock_ms": envDur("VOICE_LOCK_MS", 300*time.Millisecond).Milliseconds(), "counters": counters(a.Device).json(),
				"conversation_gap_s": envDur("VOICE_CONV_GAP", 10*time.Second).Seconds()}
			if g := gains.forDev(a.Device); g != nil {
				d["gain"] = g.json()
			}
			voiceScheds.mu.Lock()
			if vs := voiceScheds.m[a.Device]; vs != nil {
				d["schedule"] = vs.report(wins, chans)
			}
			voiceScheds.mu.Unlock()
			devs[a.Device] = d
		}
		out["devices"] = devs
		if st := watchCPU.streamNs.Load(); st > 0 {
			out["cpu_pct_of_one_core"] = math.Round(1000*float64(watchCPU.ns.Load())/float64(st)) / 10
			out["stream_s"] = math.Round(float64(st) / 1e9)
		}
		out["retune"] = retunes.snapshot()
		out["autolocks"] = autolocks.list()
		out["scanner_channelize"] = envBool("SCANNER_CHANNELIZE", true)
		writeJSON(w, out)
	})
}
