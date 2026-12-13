package main

// Clean live audio: the voice watch's live stream (/api/audio/live) for a
// weak opening goes through the two steps that measured best on the
// 147.330 clips (internal/voiceclean, docs/research/weak-fm-voice.md):
// the channel is demodulated a second time through a ±5 kHz filter (a
// third of the FM clicks never happen), and the clicks that are left are
// fitted and subtracted as they arrive (dsp.ClickStream). Only the channel
// being heard is processed, with buffers kept between blocks.
//
// Weak: the opening's quieting (averaged over its first 200 ms, then
// followed slowly) under LIVE_CLEAN_MAXQ (12 dB). A strong opening passes
// through untouched but with the same 3 ms delay, so switching never
// jumps. Added latency: 3 ms for the click fit plus 1 ms of the extra
// filter. LIVE_CLEAN=1 (default) | 0; toggled from the console with
// POST /api/scanner/liveclean {"on":bool}.

import (
	"encoding/json"
	"math"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/sworrl/spectranode/internal/dsp"
	"github.com/sworrl/spectranode/internal/voiceclean"
)

var liveCleanOn atomic.Bool

func init() { liveCleanOn.Store(envBool("LIVE_CLEAN", true)) }

// liveClean is one channel's live cleaner.
type liveClean struct {
	start   time.Time
	blocks  int
	qAvg    float64
	weak    bool
	nar     *dsp.StreamDecimator
	fm      *dsp.FMDemod
	aud     *dsp.StreamRealFIR
	dc      *dsp.DCBlock
	bp      *dsp.StreamRealFIR
	cs      *dsp.ClickStream
	ybuf    []complex64
	pbuf    []float32
	abuf    []float32
	bbuf    []float32
	sbuf    []float32
	out     []float32
}

var liveCleanStats struct{ ns, blocks, weakBlocks atomic.Int64 }

func newLiveClean() *liveClean {
	return &liveClean{nar: dsp.NewStreamDecimator(1, voiceclean.IQHalfHz, watchOut, 65), fm: dsp.NewFMDemod(watchOut, 5_000),
		aud: dsp.NewStreamRealDecimator(2, 3_800, watchOut, 63), dc: dsp.NewDCBlock(120, audioRate), bp: dsp.NewStreamBandPass(300, 3_600, audioRate, 127),
		cs: dsp.NewClickStream(voiceclean.StationClickTemplate(), dsp.DefaultClickOpts())}
}

// liveAudio is what the live stream plays for this block of the channel:
// af as demodulated, or the cleaned version of the same block.
func (c *wchan) liveAudio(af []float32) []float32 {
	if !liveCleanOn.Load() {
		return af
	}
	t0 := time.Now()
	lc := c.iqr.live
	if lc == nil {
		lc = newLiveClean()
		c.iqr.live = lc
	}
	y := c.iqr.lastY
	if !lc.start.Equal(c.start) { // a new opening
		lc.start, lc.blocks, lc.qAvg, lc.weak = c.start, 0, 0, false
		lc.cs.Reset()
	}
	lc.blocks++
	if lc.blocks <= 10 {
		lc.qAvg += (c.q - lc.qAvg) / float64(lc.blocks)
	} else {
		lc.qAvg += (c.q - lc.qAvg) * 0.02
	}
	if lc.blocks == 10 {
		lc.weak = lc.qAvg < viqFloat("LIVE_CLEAN_MAXQ", 12)
	}
	var src []float32
	if lc.weak && len(y) > 0 {
		lc.ybuf = lc.nar.Process(y, lc.ybuf[:0])
		lc.pbuf = lc.fm.Process(lc.ybuf, lc.pbuf[:0])
		lc.abuf = lc.aud.Process(lc.pbuf, lc.abuf[:0])
		lc.dc.Process(lc.abuf)
		lc.bbuf = lc.bp.Process(lc.abuf, lc.bbuf[:0])
		src = lc.bbuf
		lc.cs.On = true
		liveCleanStats.weakBlocks.Add(1)
	} else {
		// keep the narrow chain's state warm so a switch is clean
		if len(y) > 0 {
			lc.ybuf = lc.nar.Process(y, lc.ybuf[:0])
			lc.pbuf = lc.fm.Process(lc.ybuf, lc.pbuf[:0])
			lc.abuf = lc.aud.Process(lc.pbuf, lc.abuf[:0])
			lc.dc.Process(lc.abuf)
			lc.bbuf = lc.bp.Process(lc.abuf, lc.bbuf[:0])
		}
		src = af
		lc.cs.On = false
	}
	// the click template is in WAV units (the clip writer's ×0.6)
	lc.sbuf = lc.sbuf[:0]
	for _, v := range src {
		lc.sbuf = append(lc.sbuf, v*0.6)
	}
	lc.out = lc.cs.Process(lc.sbuf, lc.out[:0])
	for i := range lc.out {
		lc.out[i] /= 0.6
	}
	d := time.Since(t0).Nanoseconds()
	liveCleanStats.ns.Add(d)
	liveCleanStats.blocks.Add(1)
	return lc.out
}

func (s *service) registerLiveClean(mux *http.ServeMux) {
	state := func() map[string]any {
		b := liveCleanStats.blocks.Load()
		us := 0.0
		if b > 0 {
			us = math.Round(float64(liveCleanStats.ns.Load())/float64(b)/100) / 10
		}
		return map[string]any{"on": liveCleanOn.Load(), "max_quieting_db": viqFloat("LIVE_CLEAN_MAXQ", 12), "latency_ms": 4,
			"blocks": b, "weak_blocks": liveCleanStats.weakBlocks.Load(), "us_per_block": us,
			"method": "±5 kHz re-demodulation and FM click subtraction, weak openings only"}
	}
	mux.HandleFunc("GET /api/scanner/liveclean", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, state()) })
	mux.HandleFunc("POST /api/scanner/liveclean", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			On *bool `json:"on"`
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil || req.On == nil {
			http.Error(w, `want {"on": true|false}`, http.StatusBadRequest)
			return
		}
		liveCleanOn.Store(*req.On)
		writeJSON(w, state())
	})
}
