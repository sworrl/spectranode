package main

// Numbers drawn on top of every spectrum chart in the console: the noise
// floor, the line a signal has to cross to count, the peak and how far it
// stands over the floor, the share of bins over that line, and ADC
// clipping. They are worked out here on the full-resolution frame, once per
// frame and only when a viewer asks, because the browser only sees bins
// already reduced to the screen width by taking the maximum of each group,
// which reads the floor several dB high.
//
// The floor is the one the scanner itself squelches against, so the line
// on the chart is the real rule and not a look-alike:
//   - FFT frames (live view, scanner hops, the voice watch): noiseFloor, the
//     median bin of the central 80 % of the frame, one level per frame.
//     The threshold is that plus the scanner's squelch margin (SCANNER_
//     SQUELCH_DB, or what the console set it to).
//   - rtl_power sweeps (mapping, sweep mode): localFloor, a running median
//     over ±20 bins, because the floor across 24–1700 MHz is not one level.
//     The threshold is that plus DUTY_HEARD_DB, what the mapping sweep
//     counts as heard.

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/sworrl/spectranode/internal/dsp"
)

// frameStats is sent on the spectrum stream as {"type":"stats"} and folded
// into /api/spectrum/peek.
type frameStats struct {
	Type      string    `json:"type"` // "stats"
	Seq       uint32    `json:"seq"`
	Source    string    `json:"source"`
	Device    string    `json:"device,omitempty"`
	StartHz   int64     `json:"start_hz"`
	StopHz    int64     `json:"stop_hz"`
	FloorDB   float64   `json:"floor_db"`            // flat floor, or the median of the per-bin one
	FloorRow  []float64 `json:"floor_row,omitempty"` // sweeps: per display bin, dB
	FloorHow  string    `json:"floor_how"`
	MarginDB  float64   `json:"margin_db"` // threshold = floor + this
	MarginWhy string    `json:"margin_why"`
	PeakDB    float64   `json:"peak_db"`
	PeakHz    float64   `json:"peak_hz"`
	SNRdB     float64   `json:"snr_db"`  // peak over the floor under it
	OccPct    float64   `json:"occ_pct"` // bins over the threshold, of the bins the floor uses
	OccBins   int       `json:"occ_bins"`
	RBWHz     float64   `json:"rbw_hz,omitempty"`
	ClipPct   *float64  `json:"clip_pct,omitempty"`
	ClipHow   string    `json:"clip_how,omitempty"`
	AgeMs     int64     `json:"age_ms"`

	floorLin []float64 // per full-resolution bin, sweeps only
}

const (
	floorHowFFT   = "median bin of the central 80% of the frame (the scanner's squelch floor)"
	floorHowSweep = "running median over ±20 bins (the mapping sweep's local floor)"
)

// clipNow is the live view's ADC clipping, per dongle (an EMA of the share
// of 8-bit samples at 0 or 255).
var clipNow = struct {
	sync.Mutex
	m map[string]clipRec
}{m: map[string]clipRec{}}

type clipRec struct {
	ema float64
	t   time.Time
}

func noteClip(dev string, raw []byte) {
	c := clipFraction(raw)
	clipNow.Lock()
	r := clipNow.m[dev]
	if time.Since(r.t) > 2*time.Second {
		r.ema = c
	} else {
		r.ema += (c - r.ema) * 0.1
	}
	r.t = time.Now()
	clipNow.m[dev] = r
	clipNow.Unlock()
}

// clipFor is the freshest clipping figure there is for a dongle tuned to
// center: the live view's own count, else the voice watch's per-window
// EMA, else its dongle-wide one. ok is false when nothing measures it
// (scanner hops and rtl_power don't look at the raw samples).
func clipFor(dev string, center int64) (pct float64, how string, ok bool) {
	clipNow.Lock()
	r, have := clipNow.m[dev]
	clipNow.Unlock()
	if have && time.Since(r.t) < 3*time.Second {
		return r.ema * 100, "share of 8-bit I/Q samples at 0 or 255, live view", true
	}
	if g := gains.forDev(dev); g != nil {
		g.mu.Lock()
		defer g.mu.Unlock()
		if v, ok := g.byWin[center]; ok && center != 0 {
			return v * 100, "voice watch, this window's running average of samples at 0 or 255", true
		}
		return g.clipEMA * 100, "voice watch, the dongle's running average of samples at 0 or 255", true
	}
	return 0, "", false
}

func (e *engine) squelch() float64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.squelchDB
}

// stats works out (once) the numbers for a frame.
func (h *specHub) stats(f *specFrame) *frameStats {
	f.stOnce.Do(func() { f.st = h.computeStats(f) })
	return f.st
}

func (h *specHub) computeStats(f *specFrame) *frameStats {
	m, lin := f.meta, f.lin
	n := len(lin)
	st := &frameStats{Type: "stats", Seq: f.seq, Source: m.Source, Device: m.Device, StartHz: m.StartHz, StopHz: m.StopHz}
	if n < 8 {
		return st
	}
	sweep := m.Window == "rtl_power"
	a, b := n/10, n-n/10
	if sweep {
		a, b = 0, n
		db := make([]float64, n)
		for i, v := range lin {
			if v > 0 {
				db[i] = dsp.DB(v)
			} else {
				db[i] = math.NaN()
			}
		}
		fl := localFloor(db, 20)
		st.floorLin = make([]float64, n)
		var all []float64
		for i, v := range fl {
			if !math.IsNaN(v) {
				st.floorLin[i] = math.Pow(10, v/10)
				all = append(all, v)
			}
		}
		if len(all) > 0 {
			st.FloorDB = r1(dsp.Median(all))
		}
		st.FloorHow, st.MarginDB, st.MarginWhy = floorHowSweep, h.s.cfg.HeardDB, "DUTY_HEARD_DB: what a mapping sweep counts as heard"
	} else {
		st.FloorDB = r1(dsp.DB(noiseFloor(lin)))
		st.FloorHow, st.MarginDB, st.MarginWhy = floorHowFFT, h.s.scan.squelch(), "the scanner's squelch: channel power this far over the floor opens a capture"
		if m.Window == dsp.Hann || m.Window == dsp.BlackmanHarris {
			st.RBWHz = r1(m.BinHz * dsp.Window(m.Window, m.FFT).ENBWBins)
		}
	}
	k := math.Pow(10, st.MarginDB/10)
	flat := math.Pow(10, st.FloorDB/10)
	over, used := 0, 0
	for i := a; i < b; i++ {
		fl := flat
		if st.floorLin != nil {
			fl = st.floorLin[i]
		}
		if fl <= 0 || lin[i] <= 0 {
			continue
		}
		used++
		if lin[i] >= fl*k {
			over++
		}
	}
	if used > 0 {
		st.OccPct = math.Round(1000*float64(over)/float64(used)) / 10
	}
	st.OccBins = used
	pa, pb := n/20, n-n/20
	if sweep {
		pa, pb = 0, n
	}
	pos, pdb := dsp.PeakInterp(lin, pa, pb)
	if !math.IsNaN(pos) {
		st.PeakDB = r1(pdb)
		st.PeakHz = math.Round(float64(m.StartHz) + (pos+binMid(m.Window))*m.BinHz)
		under := st.FloorDB
		if st.floorLin != nil {
			if i := int(math.Round(pos)); i >= 0 && i < n && st.floorLin[i] > 0 {
				under = dsp.DB(st.floorLin[i])
			}
		}
		st.SNRdB = r1(pdb - under)
	}
	if !sweep {
		if c, how, ok := clipFor(m.Device, m.CenterHz); ok {
			v := math.Round(c*1000) / 1000
			st.ClipPct, st.ClipHow = &v, how
		}
	}
	return st
}

// forBins is a copy for one stream: the per-bin floor (sweeps) reduced to
// the client's bin count, and the frame's age.
func (st *frameStats) forBins(bins int, t time.Time) frameStats {
	out := *st
	out.AgeMs = time.Since(t).Milliseconds()
	if st.floorLin != nil && bins > 0 {
		out.FloorRow = make([]float64, bins)
		n := len(st.floorLin)
		for j := range out.FloorRow {
			i := min(n-1, (2*j+1)*n/(2*bins))
			if st.floorLin[i] > 0 {
				out.FloorRow[j] = r1(dsp.DB(st.floorLin[i]))
			} else {
				out.FloorRow[j] = math.NaN()
			}
		}
		// JSON has no NaN: carry the neighbour's value instead
		last := out.FloorDB
		for j, v := range out.FloorRow {
			if math.IsNaN(v) {
				out.FloorRow[j] = last
			} else {
				last = v
			}
		}
	}
	return out
}

// excessHist counts the bins of lin[a:b] by how far they stand over a flat
// floor, in 0.5 dB steps, so the share over any margin can be read later
// without keeping the full-resolution frame (the radio cards' peek).
func excessHist(lin []float64, floor float64, a, b int) (h [128]int32, n int) {
	if floor <= 0 {
		return h, 0
	}
	for i := max(0, a); i < min(len(lin), b); i++ {
		n++
		if lin[i] < floor {
			continue
		}
		k := int(2 * dsp.DB(lin[i]/floor))
		if k >= len(h) {
			k = len(h) - 1
		}
		h[k]++
	}
	return h, n
}

func occFromHist(h *[128]int32, n int, margin float64) float64 {
	if n == 0 {
		return 0
	}
	over := 0
	for k := max(0, int(math.Ceil(2*margin))); k < len(h); k++ {
		over += int(h[k])
	}
	return math.Round(1000*float64(over)/float64(n)) / 10
}

// peekStats is what /api/spectrum/peek adds for one spectrum: the squelch
// line, the share of bins over it and the clipping.
func (s *service) peekStats(dev string, center int64, h *[128]int32, n int) map[string]any {
	margin := s.scan.squelch()
	out := map[string]any{"margin_db": margin, "margin_why": "the scanner's squelch: channel power this far over the floor opens a capture",
		"occ_pct": occFromHist(h, n, margin), "occ_bins": n, "floor_how": floorHowFFT}
	if c, how, ok := clipFor(dev, center); ok {
		out["clip_pct"], out["clip_how"] = math.Round(c*1000)/1000, how
	}
	return out
}

// ---------------------------------------------------------------- latest sweep

// latest is the newest mapping sweep row on disk (today's file, else
// yesterday's).
func (ms *mapStore) latest() (mapRow, bool) {
	now := time.Now().UTC()
	for _, d := range []time.Time{now, now.Add(-24 * time.Hour)} {
		f, err := os.Open(filepath.Join(ms.dir, "rows-"+d.Format("20060102")+".jsonl"))
		if err != nil {
			continue
		}
		var last []byte
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 1<<20), 4<<20)
		for sc.Scan() {
			if b := sc.Bytes(); len(b) > 0 {
				last = append(last[:0], b...)
			}
		}
		f.Close()
		var r mapRow
		if last != nil && json.Unmarshal(last, &r) == nil {
			return r, true
		}
	}
	return mapRow{}, false
}

// registerSpecStats serves GET /api/mapping/latest: the newest mapping
// sweep with its local floor, the heard line, the share of bins over it and
// the strongest carriers, for the sweep chart on the Scanner page.
func (s *service) registerSpecStats(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/mapping/latest", func(w http.ResponseWriter, r *http.Request) {
		row, ok := s.scan.maps.latest()
		if !ok {
			writeJSON(w, map[string]any{"none": true})
			return
		}
		raw, err := base64.StdEncoding.DecodeString(row.Data)
		if err != nil || len(raw) < 8 {
			writeJSON(w, map[string]any{"none": true})
			return
		}
		n := len(raw)
		db := make([]float64, n)
		for i, b := range raw {
			if b == 0 {
				db[i] = math.NaN()
			} else {
				db[i] = row.DBMin + float64(b)*row.DBStep
			}
		}
		fl := localFloor(db, 20)
		heard, busy := s.cfg.HeardDB, 10.0
		var all []float64
		used, overH, overB, pk := 0, 0, 0, -1
		for i, v := range db {
			if math.IsNaN(v) || math.IsNaN(fl[i]) {
				continue
			}
			all = append(all, fl[i])
			used++
			if v-fl[i] >= heard {
				overH++
			}
			if v-fl[i] >= busy {
				overB++
			}
			if pk < 0 || v > db[pk] {
				pk = i
			}
		}
		bins := int(qf(r, "bins", 1024))
		if bins < 64 || bins > 4096 {
			bins = 1024
		}
		red := reduceRow(row, 0, 0, bins)
		nb := red.Bins
		floorRow := make([]float64, nb)
		for j := range floorRow {
			a, b := j*n/nb, max((j+1)*n/nb, j*n/nb+1)
			sum, k := 0.0, 0
			for _, v := range fl[a:min(b, n)] {
				if !math.IsNaN(v) {
					sum += v
					k++
				}
			}
			floorRow[j] = math.NaN()
			if k > 0 {
				floorRow[j] = r1(sum / float64(k))
			}
		}
		last := 0.0
		if len(all) > 0 {
			last = r1(dsp.Median(all))
		}
		floorDB := last
		for j, v := range floorRow { // JSON has no NaN: carry the neighbour's value
			if math.IsNaN(v) {
				floorRow[j] = last
			} else {
				last = v
			}
		}
		// the strongest separate carriers over the heard line (local maxima, 1 MHz apart)
		type carrier struct {
			FreqHz int64   `json:"freq_hz"`
			DB     float64 `json:"db"`
			SNRdB  float64 `json:"snr_db"`
		}
		var cs []carrier
		for i := 1; i+1 < n; i++ {
			v := db[i]
			if math.IsNaN(v) || math.IsNaN(fl[i]) || v-fl[i] < heard || v < db[i-1] || v < db[i+1] {
				continue
			}
			cs = append(cs, carrier{row.StartHz + int64(i)*row.BinHz + row.BinHz/2, r1(v), r1(v - fl[i])})
		}
		sort.Slice(cs, func(a, b int) bool { return cs[a].SNRdB > cs[b].SNRdB })
		var top []carrier
		for _, c := range cs {
			near := false
			for _, t := range top {
				if abs64(t.FreqHz-c.FreqHz) < 1_000_000 {
					near = true
					break
				}
			}
			if !near {
				top = append(top, c)
			}
			if len(top) == 8 {
				break
			}
		}
		out := map[string]any{"t": row.T, "age_s": math.Round(time.Since(row.T).Seconds()), "start_hz": red.StartHz, "stop_hz": red.StopHz,
			"src_bin_hz": row.BinHz, "src_bins": n, "bins": nb, "db_min": red.DBMin, "db_step": red.DBStep, "data": red.Data,
			"floor_row": floorRow, "floor_db": floorDB, "floor_how": floorHowSweep, "margin_db": heard,
			"margin_why": "DUTY_HEARD_DB: what a mapping sweep counts as heard", "busy_db": busy,
			"occ_pct": 0.0, "busy_pct": 0.0, "used_bins": used, "carriers": top, "units": "rtl_power dB, uncalibrated"}
		if used > 0 {
			out["occ_pct"] = math.Round(1000*float64(overH)/float64(used)) / 10
			out["busy_pct"] = math.Round(1000*float64(overB)/float64(used)) / 10
		}
		if pk >= 0 {
			out["peak_db"], out["peak_hz"], out["snr_db"] = r1(db[pk]), row.StartHz+int64(pk)*row.BinHz+row.BinHz/2, r1(db[pk]-fl[pk])
		}
		writeJSON(w, out)
	})
}
