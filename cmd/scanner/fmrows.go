package main

// The FM screen's live rows: the RF spectrum around the station and the
// MPX spectrum, about 20 a second, so the signal waterfalls scroll as
// smoothly as the audio one (which the browser draws from the audio
// itself). One endless chunked response of newline-separated JSON, like
// the audio streams (no WebSocket: Caddy's HTTP/2 stalls them). Each row
// is 512 bins quantised to bytes over the lo..hi dB range it states.
//
// Also here: the extra measurements for the signal panel that come from
// the capture spectrum (occupied bandwidth, adjacent channels) and the
// receiver's housekeeping (sample rate actually delivered, dropped
// samples, decode CPU).

import (
	"encoding/base64"
	"encoding/json"
	"math"
	"net/http"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/sworrl/spectranode/internal/fm"
)

type fmRow struct {
	T     int64   `json:"t"` // unix ms
	Seq   uint64  `json:"seq"`
	RF    string  `json:"rf"` // base64 of 512 bytes, 0 = rf_lo dB, 255 = rf_hi dB
	RFLo  float64 `json:"rf_lo"`
	RFHi  float64 `json:"rf_hi"`
	MPX   string  `json:"mpx,omitempty"` // 0–100 kHz, same encoding
	MPXLo float64 `json:"mpx_lo,omitempty"`
	MPXHi float64 `json:"mpx_hi,omitempty"`
	// a few live numbers, so a strip can draw a signal bar without polling state
	RSSI   float64 `json:"rssi_dbfs"`
	SNR    float64 `json:"snr_db"`
	Stereo bool    `json:"stereo"`
	RDSOK  float64 `json:"rds_ok_pct"`
	Class  string  `json:"class,omitempty"`
}

type fmRowHub struct {
	mu   sync.Mutex
	row  *fmRow
	seq  uint64
	wake chan struct{}
}

func newFMRowHub() *fmRowHub { return &fmRowHub{wake: make(chan struct{})} }

func (h *fmRowHub) publish(r fmRow) {
	h.mu.Lock()
	h.seq++
	r.Seq = h.seq
	h.row = &r
	close(h.wake)
	h.wake = make(chan struct{})
	h.mu.Unlock()
}

func (h *fmRowHub) clear() {
	h.mu.Lock()
	h.row = nil
	h.mu.Unlock()
}

func (h *fmRowHub) latest() (*fmRow, chan struct{}) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.row, h.wake
}

// quantise maps dB values onto bytes between lo and hi.
func quantise(db []float64, lo, hi float64) string {
	b := make([]byte, len(db))
	for i, v := range db {
		x := (v - lo) / (hi - lo) * 255
		b[i] = byte(math.Max(0, math.Min(255, math.Round(x))))
	}
	return base64.StdEncoding.EncodeToString(b)
}

// rangeFor picks a display range: from a little under the 10th
// percentile to 80 dB above it (RF) or 70 (MPX).
func rangeFor(db []float64, span float64) (float64, float64) {
	s := append([]float64(nil), db...)
	sort.Float64s(s)
	lo := math.Floor(s[len(s)/10]/5)*5 - 5
	return lo, lo + span
}

// serve streams rows until the client leaves; fps 5–30 (default 20).
func (h *fmRowHub) serve(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	fps, _ := strconv.Atoi(r.URL.Query().Get("fps"))
	if fps < 5 || fps > 30 {
		fps = 20
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	enc := json.NewEncoder(w)
	every := time.Second / time.Duration(fps)
	var last uint64
	var sent time.Time
	keep := time.NewTicker(2 * time.Second)
	defer keep.Stop()
	for {
		row, wake := h.latest()
		if row != nil && row.Seq != last {
			last = row.Seq
			if enc.Encode(row) != nil {
				return
			}
			fl.Flush()
			if wait := every - time.Since(sent); wait > 0 {
				select {
				case <-r.Context().Done():
					return
				case <-time.After(wait):
				}
			}
			sent = time.Now()
			continue
		}
		select {
		case <-r.Context().Done():
			return
		case <-wake:
		case <-keep.C:
			if _, err := w.Write([]byte("{}\n")); err != nil { // keeps proxies from timing the stream out
				return
			}
			fl.Flush()
		}
	}
}

// ---------------------------------------------------------------- spectrum measurements

// fmRFStats are the signal-panel numbers taken from the capture spectrum.
type fmRFStats struct {
	CNRdB  float64          `json:"cnr_db"`  // channel power over the noise in the same 200 kHz (the RF signal-to-noise)
	OBWkHz *float64         `json:"obw_khz"` // 99% occupied bandwidth
	Adj    map[string]fmAdj `json:"adjacent"`
	Note   string           `json:"adjacent_note,omitempty"`
}

type fmAdj struct {
	DBc    *float64 `json:"dbc"`    // relative to our channel
	SNRdB  *float64 `json:"snr_db"` // over the floor
	InView bool     `json:"in_view"`
}

// rfStats measures around the station in the DC-centred capture spectrum
// (lin, IQRate wide, LO = freq − Offset).
func rfStats(lin []float64, floor float64) fmRFStats {
	n := len(lin)
	binHz := float64(fm.IQRate) / float64(n)
	mid := float64(n)/2 + fm.Offset/binHz
	pow := func(off, half float64) (float64, bool) {
		a, b := int(mid+(off-half)/binHz), int(mid+(off+half)/binHz)
		if a < 1 || b >= n-1 {
			return 0, false
		}
		var s float64
		for i := a; i <= b; i++ {
			s += lin[i]
		}
		return s / float64(b-a+1), true
	}
	db := func(v float64) float64 { return math.Round(10*math.Log10(v+1e-30)*10) / 10 }
	st := fmRFStats{Adj: map[string]fmAdj{}}
	ch, _ := pow(0, 80_000)
	st.CNRdB = db(ch) - db(floor)
	for _, off := range []float64{-400_000, -200_000, 200_000, 400_000} {
		k := strconv.Itoa(int(off/1000)) + "k"
		if off > 0 {
			k = "+" + k
		}
		p, ok := pow(off, 50_000)
		if !ok {
			st.Adj[k] = fmAdj{}
			continue
		}
		c, s := db(p)-db(ch), db(p)-db(floor)
		st.Adj[k] = fmAdj{DBc: &c, SNRdB: &s, InView: true}
	}
	st.Note = "neighbours measured over their centre ±50 kHz; the capture is 1.024 MHz wide with the station 256 kHz above its centre, so +400 kHz is outside it and +200 kHz sits near the edge, where the dongle's own filter starts to roll off"
	// 99% occupied bandwidth within ±150 kHz, floor removed.
	a, b := int(mid-150_000/binHz), int(mid+150_000/binHz)
	if a >= 0 && b < n {
		var tot float64
		ps := make([]float64, b-a+1)
		for i := a; i <= b; i++ {
			ps[i-a] = math.Max(0, lin[i]-floor)
			tot += ps[i-a]
		}
		if tot > 0 {
			var acc float64
			lo, hi := 0, len(ps)-1
			for i, v := range ps {
				acc += v
				if acc >= 0.005*tot {
					lo = i
					break
				}
			}
			acc = 0
			for i := len(ps) - 1; i >= 0; i-- {
				acc += ps[i]
				if acc >= 0.005*tot {
					hi = i
					break
				}
			}
			v := math.Round(float64(hi-lo+1)*binHz/100) / 10
			st.OBWkHz = &v
		}
	}
	return st
}

// fmHousekeeping: what the dongle actually delivered and what decoding cost.
type fmHousekeeping struct {
	RateSps    float64 `json:"rate_sps"`       // samples a second actually received, last 5 s
	NominalSps int     `json:"nominal_sps"`    // what was asked for
	DropPct    float64 `json:"drop_pct"`       // shortfall against the wall clock (USB overruns, a stalled reader)
	CPUPct     float64 `json:"decode_cpu_pct"` // decode time as a share of one core
	Blocks     int64   `json:"blocks"`
}

type hkMeter struct {
	t0      time.Time
	samples int64
	busy    time.Duration
	blocks  int64
	last    fmHousekeeping
}

func (m *hkMeter) add(samples int, busy time.Duration) {
	if m.t0.IsZero() {
		m.t0 = time.Now()
	}
	m.samples += int64(samples)
	m.busy += busy
	m.blocks++
	if el := time.Since(m.t0); el >= 5*time.Second {
		rate := float64(m.samples) / el.Seconds()
		m.last = fmHousekeeping{RateSps: math.Round(rate), NominalSps: fm.IQRate,
			DropPct: math.Round(math.Max(0, 1-rate/fm.IQRate)*1000) / 10,
			CPUPct:  math.Round(m.busy.Seconds()/el.Seconds()*1000) / 10,
			Blocks:  m.last.Blocks + m.blocks}
		m.t0, m.samples, m.busy, m.blocks = time.Now(), 0, 0, 0
	}
}
