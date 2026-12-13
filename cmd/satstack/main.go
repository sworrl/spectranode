// Command satstack looks for a satellite downlink in a recorded pass by
// stacking FFT frames along the TLE-predicted Doppler curve (see
// internal/dsp/stack.go). It streams rtl_sdr u8 IQ once, keeps one
// averaged spectrum per second per view, and then works in memory. It
// prints a CSV timeline (one row per second) on stdout and a JSON summary
// on stderr.
//
//	satstack -iq pass.cu8 -rate 250000 -centre 437475000 -f0 437550000 \
//	         -start 2026-10-24T13:11:05.485Z -tle iss.tle -T 10s
//
// Views: "track" (de-Dopplered along the predicted curve), and two
// controls that should NOT line up with a satellite: "none" (no Doppler
// correction, the tuned frame) and "flip" (the curve mirrored, wrong
// sign). Every view is whitened by the receiver's fixed-pattern floor,
// learned as the per-bin median of the "none" view over the pass. A fixed
// band far from the carrier checks that the claimed σ holds on this
// recording. A coherent long-FFT tone search runs alongside for
// unmodulated carrier periods.
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/sworrl/spectranode/internal/dsp"
	"github.com/sworrl/spectranode/internal/orbit"
)

// view is one front end and its one-second averaged frames.
type view struct {
	name   string
	fe     *dsp.StackFrontEnd
	in     chan []complex64
	sec    [][]float64 // per-second mean power
	cnt    []int       // FFT frames in each second
	sum    []float64
	n      int
	cur    int
	tone   bool
	toneD  []dsp.StackDetection // coherent: best frame detection per second
	search float64
}

func (v *view) frame(fr dsp.StackFrame) {
	s := int(fr.T)
	for s > v.cur {
		v.flush()
	}
	if v.tone {
		d := dsp.StackDetect(fr.Power, v.fe.BinHz(), 1, dsp.StackSearch{SearchHz: v.search, BandHz: v.fe.BinHz(),
			RefHz: 50 * v.fe.BinHz(), GuardHz: 3 * v.fe.BinHz()})
		for len(v.toneD) <= s {
			v.toneD = append(v.toneD, dsp.StackDetection{Z: math.Inf(-1)})
		}
		if d.Z > v.toneD[s].Z {
			v.toneD[s] = d
		}
		return
	}
	if v.sum == nil {
		v.sum = make([]float64, len(fr.Power))
	}
	for i, p := range fr.Power {
		v.sum[i] += p
	}
	v.n++
}

func (v *view) flush() {
	if v.tone {
		v.cur++
		return
	}
	var m []float64
	if v.n > 0 {
		m = make([]float64, len(v.sum))
		for i := range m {
			m[i] = v.sum[i] / float64(v.n)
			v.sum[i] = 0
		}
	}
	v.sec = append(v.sec, m)
	v.cnt = append(v.cnt, v.n)
	v.n = 0
	v.cur++
}

type rng struct {
	FromS     float64 `json:"from_s"`
	ToS       float64 `json:"to_s"`
	FromUTC   string  `json:"from_utc"`
	ToUTC     string  `json:"to_utc"`
	PeakZ     float64 `json:"peak_z"`
	PeakSNR   float64 `json:"peak_snr_db"`
	MedOffHz  float64 `json:"median_offset_hz"`
	SpreadHz  float64 `json:"offset_spread_hz"` // 10–90 % of the offsets inside the range
	PeakElDeg float64 `json:"peak_el_deg"`
	offs      []float64
}

func main() {
	iqPath := flag.String("iq", "", "rtl_sdr u8 IQ file")
	rate := flag.Float64("rate", 250_000, "IQ sample rate")
	centre := flag.Float64("centre", 437_475_000, "tuned centre, Hz")
	f0 := flag.Float64("f0", 437_550_000, "downlink, Hz")
	startS := flag.String("start", "", "UTC time of the first sample, RFC3339")
	tlePath := flag.String("tle", "", "TLE file (name + 2 lines)")
	lat := flag.Float64("lat", 40.4406, "observer latitude")
	lon := flag.Float64("lon", -79.9959, "observer longitude")
	alt := flag.Float64("alt", 324, "observer altitude, m")
	T := flag.Duration("T", 10*time.Second, "incoherent integration time (whole seconds)")
	band := flag.Float64("band", 8_000, "detection band for the FM carrier, Hz")
	search := flag.Float64("search", 12_000, "residual offset searched, ±Hz (TLE + dongle ppm)")
	refHz := flag.Float64("ref", 0, "CFAR reference band each side, Hz (0: one floor for the whitened spectrum)")
	guardHz := flag.Float64("guard", 1_000, "CFAR guard, Hz")
	decim := flag.Int("decim", 2, "decimation before the FFT")
	nfft := flag.Int("fft", 2048, "incoherent FFT size")
	cohFFT := flag.Int("coh-fft", 16384, "coherent FFT size (at rate/25)")
	pfa := flag.Float64("pfa", 1e-3, "false-alarm probability per step for the summary")
	fixedHz := flag.Float64("fixed", 250, "matched stage: ±Hz searched around the pass's residual offset")
	fixedOut := flag.String("fixed-csv", "fixed.csv", "matched-stage timeline CSV")
	noWhiten := flag.Bool("no-whiten", false, "skip the fixed-pattern whitening (to see what it does)")
	flag.Parse()
	if *iqPath == "" || *startS == "" || *tlePath == "" {
		flag.Usage()
		os.Exit(2)
	}
	start, err := time.Parse(time.RFC3339Nano, *startS)
	must(err)
	tf, err := os.Open(*tlePath)
	must(err)
	tle, err := orbit.ParseTLE(tf)
	must(err)
	tf.Close()
	pred, err := orbit.NewPredictor(tle, orbit.Observer{LatDeg: *lat, LonDeg: *lon, AltM: *alt})
	must(err)
	fi, err := os.Stat(*iqPath)
	must(err)
	dur := float64(fi.Size()) / 2 / *rate

	// Predicted offset from the tuned centre, once a second.
	base := start.Truncate(time.Second)
	frac := start.Sub(base).Seconds()
	var hz, el []float64
	for i := 0; float64(i) <= dur+3; i++ {
		t := base.Add(time.Duration(i) * time.Second)
		rr, err := pred.RangeRate(t)
		must(err)
		hz = append(hz, orbit.Doppler(*f0, rr)-*centre)
		lk, _ := pred.LookAt(t)
		el = append(el, lk.ElDeg)
	}
	tr := &dsp.DopplerTrack{Step: 1, Hz: hz}
	nominal := *f0 - *centre
	track := func(t float64) float64 { return tr.At(t + frac) }
	flip := func(t float64) float64 { return 2*nominal - tr.At(t+frac) }
	none := func(float64) float64 { return nominal }

	outRate := *rate / float64(*decim)
	mk := func(name string, f func(float64) float64, tone bool) *view {
		v := &view{name: name, in: make(chan []complex64, 4), tone: tone, search: *search}
		if tone {
			v.fe = dsp.NewStackFrontEnd(*rate, 25, *rate/25*0.4, *cohFFT, f)
		} else {
			v.fe = dsp.NewStackFrontEnd(*rate, *decim, outRate*0.4, *nfft, f)
		}
		return v
	}
	views := []*view{mk("track", track, false), mk("none", none, false), mk("flip", flip, false), mk("tone", track, true)}

	t0 := time.Now()
	var wg sync.WaitGroup
	for _, v := range views {
		wg.Add(1)
		go func(v *view) {
			defer wg.Done()
			for iq := range v.in {
				v.fe.Process(iq, v.frame)
			}
			v.flush()
		}(v)
	}
	f, err := os.Open(*iqPath)
	must(err)
	rd := bufio.NewReaderSize(f, 1<<20)
	chunk := make([]byte, int(*rate)/10*2)
	for {
		n, rerr := io.ReadFull(rd, chunk)
		if n >= 2 {
			iq := dsp.U8ToIQ(chunk[:n&^1], nil)
			for i, v := range views {
				if i == len(views)-1 {
					v.in <- iq
				} else {
					v.in <- append([]complex64(nil), iq...)
				}
			}
		}
		if rerr != nil {
			break
		}
	}
	for _, v := range views {
		close(v.in)
	}
	wg.Wait()

	// Fixed-pattern floor from the tuned-frame view, then whiten every
	// second of every view by it, shifted to where that view's centre was.
	bin := views[0].fe.BinHz()
	var good [][]float64
	for _, s := range views[1].sec {
		if s != nil {
			good = append(good, s)
		}
	}
	shape := dsp.StackShape(good)
	whiten := func(v *view, shift func(t float64) float64) {
		for i, s := range v.sec {
			if s == nil || *noWhiten {
				continue
			}
			v.sec[i] = dsp.StackWhiten(s, shape, shift(float64(i)+0.5)/bin)
		}
	}
	whiten(views[0], func(t float64) float64 { return track(t) - nominal })
	whiten(views[1], func(float64) float64 { return 0 })
	whiten(views[2], func(t float64) float64 { return flip(t) - nominal })

	Ts := int(math.Round(T.Seconds()))
	q := dsp.StackSearch{SearchHz: *search, BandHz: *band, RefHz: *refHz, GuardHz: *guardHz}
	stackAt := func(v *view, i int) ([]float64, int) {
		if i+1 < Ts || i >= len(v.sec) {
			return nil, 0
		}
		var acc []float64
		k := 0
		for j := i + 1 - Ts; j <= i; j++ {
			s := v.sec[j]
			if s == nil {
				continue
			}
			if acc == nil {
				acc = make([]float64, len(s))
			}
			for b, p := range s {
				acc[b] += p * float64(v.cnt[j])
			}
			k += v.cnt[j]
		}
		if k == 0 {
			return nil, 0
		}
		for b := range acc {
			acc[b] /= float64(k)
		}
		return acc, k
	}

	m := math.Max(1, 2**search / *band)
	zThr := zFor(*pfa / m)
	tb := views[3].fe.BinHz()
	toneThr := math.Log(2 * *search / tb / *pfa)

	w := bufio.NewWriter(os.Stdout)
	fmt.Fprintln(w, "t_s,utc,el_deg,doppler_hz,track_z,track_snr_db,track_off_hz,track_width_hz,none_z,none_off_hz,flip_z,flip_off_hz,noise_band_z,tone_z,tone_snr_db,tone_off_hz")
	var ranges []rng
	var cur *rng
	type stk struct {
		ts     float64
		a      []float64
		k      int
		el     float64
		bn, bf []float64
	}
	var stacks []stk
	var ctrlZ, noneZ, flipZ, trackZ []float64
	best := dsp.StackDetection{Z: math.Inf(-1)}
	bestNone, bestFlip, bestTone := best, best, best
	detected, toneHits, noneOver, flipOver := 0, 0, 0, 0
	for i := Ts - 1; i < len(views[0].sec); i++ {
		ts := float64(i + 1) // stack ends at the close of second i
		a, k := stackAt(views[0], i)
		bn, kn := stackAt(views[1], i)
		bf, kf := stackAt(views[2], i)
		if a == nil || bn == nil || bf == nil {
			continue
		}
		d := dsp.StackDetect(a, bin, k, q)
		dn := dsp.StackDetect(bn, bin, kn, q)
		df := dsp.StackDetect(bf, bin, kf, q)
		off := int(0.3 * float64(len(a)))
		rot := append(append([]float64(nil), a[off:]...), a[:off]...)
		cq := q
		cq.SearchHz = 0
		c := dsp.StackDetect(rot, bin, k, cq)
		dt := dsp.StackDetection{Z: math.NaN(), SNRdB: math.NaN(), OffsetHz: math.NaN()}
		for j := i + 1 - Ts; j <= i && j < len(views[3].toneD); j++ {
			if j >= 0 && (math.IsNaN(dt.Z) || views[3].toneD[j].Z > dt.Z) {
				dt = views[3].toneD[j]
			}
		}
		stacks = append(stacks, stk{ts: ts, a: a, k: k, bn: bn, bf: bf, el: el[max(0, min(int(ts-T.Seconds()/2+frac), len(el)-1))]})
		ctrlZ, noneZ, flipZ, trackZ = append(ctrlZ, c.Z), append(noneZ, dn.Z), append(flipZ, df.Z), append(trackZ, d.Z)
		sec := min(int(ts-T.Seconds()/2+frac), len(el)-1)
		e := el[max(0, sec)]
		fmt.Fprintf(w, "%.0f,%s,%.1f,%.0f,%.2f,%.2f,%.0f,%.0f,%.2f,%.0f,%.2f,%.0f,%.2f,%.2f,%.2f,%.1f\n", ts, start.Add(time.Duration(ts*1e9)).UTC().Format("15:04:05"),
			e, tr.At(ts+frac), d.Z, d.SNRdB, d.OffsetHz, d.WidthHz, dn.Z, dn.OffsetHz, df.Z, df.OffsetHz, c.Z, dt.Z, dt.SNRdB, dt.OffsetHz)
		if d.Z > best.Z {
			best = d
		}
		if dn.Z > bestNone.Z {
			bestNone = dn
		}
		if df.Z > bestFlip.Z {
			bestFlip = df
		}
		if dt.Z > bestTone.Z {
			bestTone = dt
		}
		if dt.Z > toneThr {
			toneHits++
		}
		if dn.Z > zThr {
			noneOver++
		}
		if df.Z > zThr {
			flipOver++
		}
		if d.Z > zThr {
			detected++
			if cur == nil || ts-cur.ToS > 1.5 {
				ranges = append(ranges, rng{FromS: ts - T.Seconds(), ToS: ts})
				cur = &ranges[len(ranges)-1]
			}
			cur.ToS = ts
			cur.offs = append(cur.offs, d.OffsetHz)
			if d.Z > cur.PeakZ {
				cur.PeakZ, cur.PeakSNR, cur.PeakElDeg = d.Z, d.SNRdB, e
			}
		}
	}
	w.Flush()

	// Second stage, matched: the residual offset (TLE error + dongle ppm)
	// is one number for the whole pass, so find it from the strongest
	// stack and measure band power there only (±fixedHz). One look per
	// step, normalised by the far noise band's own distribution on this
	// recording (its median and robust σ), not by theory.
	ns := stats(ctrlZ)
	resid := best.OffsetHz
	q2 := q
	q2.SearchHz = *fixedHz
	q2.RefHz = 0
	type fixedRow struct {
		TS    float64 `json:"t_s"`
		Z     float64 `json:"z_emp"`
		SNR   float64 `json:"snr_db"`
		OffHz float64 `json:"offset_hz"`
	}
	thr := zFor(*pfa)
	var fixed []rng
	var fc *rng
	fixedSteps := 0
	var fixedZ []float64
	fw, ferr := os.Create(*fixedOut)
	if ferr == nil {
		fmt.Fprintln(fw, "t_s,utc,el_deg,fixed_z_emp,fixed_snr_db,fixed_off_hz")
	}
	at := func(x []float64, k int) dsp.StackDetection {
		sh := int(math.Round(resid / bin))
		n := len(x)
		rot := make([]float64, n)
		for j := range rot {
			rot[j] = x[(j+sh+n)%n]
		}
		return dsp.StackDetect(rot, bin, k, q2)
	}
	// The null is the matched statistic's own distribution over the pass
	// (median, 1.4826·MAD): the satellite is up for a small part of it, so
	// a robust spread over time is a fair noise-only reference, and it
	// holds even when the far noise band has an interferer in it.
	var raw []float64
	for _, st := range stacks {
		raw = append(raw, at(st.a, st.k).Z)
	}
	ns = stats(raw)
	ctrlOver := map[string]int{"none": 0, "flip": 0}
	var ctrlAt []float64
	for _, st := range stacks {
		d := at(st.a, st.k)
		ze := (d.Z - ns["median"]) / ns["robust_sigma"]
		if (at(st.bn, st.k).Z-ns["median"])/ns["robust_sigma"] > zFor(*pfa) {
			ctrlOver["none"]++
			ctrlAt = append(ctrlAt, st.ts)
		}
		if (at(st.bf, st.k).Z-ns["median"])/ns["robust_sigma"] > zFor(*pfa) {
			ctrlOver["flip"]++
		}
		fixedZ = append(fixedZ, ze)
		if fw != nil {
			fmt.Fprintf(fw, "%.0f,%s,%.1f,%.2f,%.2f,%.0f\n", st.ts, start.Add(time.Duration(st.ts*1e9)).UTC().Format("15:04:05"), st.el, ze, d.SNRdB, d.OffsetHz+resid)
		}
		if ze > thr {
			fixedSteps++
			if fc == nil || st.ts-fc.ToS > 1.5 {
				fixed = append(fixed, rng{FromS: st.ts - T.Seconds(), ToS: st.ts})
				fc = &fixed[len(fixed)-1]
			}
			fc.ToS = st.ts
			fc.offs = append(fc.offs, d.OffsetHz+resid)
			if ze > fc.PeakZ {
				fc.PeakZ, fc.PeakSNR, fc.PeakElDeg = ze, d.SNRdB, st.el
			}
		}
	}
	if fw != nil {
		fw.Close()
	}
	for i := range fixed {
		o := append([]float64(nil), fixed[i].offs...)
		sort.Float64s(o)
		fixed[i].MedOffHz = o[len(o)/2]
		fixed[i].SpreadHz = o[len(o)*9/10] - o[len(o)/10]
		fixed[i].FromUTC = start.Add(time.Duration(fixed[i].FromS * 1e9)).UTC().Format("15:04:05")
		fixed[i].ToUTC = start.Add(time.Duration(fixed[i].ToS * 1e9)).UTC().Format("15:04:05")
	}
	for i := range ranges {
		o := append([]float64(nil), ranges[i].offs...)
		sort.Float64s(o)
		ranges[i].MedOffHz = o[len(o)/2]
		ranges[i].SpreadHz = o[len(o)*9/10] - o[len(o)/10]
		ranges[i].FromUTC = start.Add(time.Duration(ranges[i].FromS * 1e9)).UTC().Format("15:04:05")
		ranges[i].ToUTC = start.Add(time.Duration(ranges[i].ToS * 1e9)).UTC().Format("15:04:05")
	}
	sum := map[string]any{
		"file": *iqPath, "seconds": math.Round(dur), "tle_epoch": tle.Epoch, "T_s": Ts, "fft": *nfft,
		"bin_hz": bin, "band_hz": *band, "search_hz": *search, "z_threshold": round2(zThr), "pfa": *pfa, "whitened": !*noWhiten,
		"detected_steps": detected, "ranges": ranges, "steps_over_threshold": map[string]int{"track": detected, "none": noneOver, "flip": flipOver},
		"best_track": clean(best), "best_no_doppler": clean(bestNone), "best_flipped": clean(bestFlip),
		"z_stats":     map[string]any{"noise_band": stats(ctrlZ), "track": stats(trackZ), "none": stats(noneZ), "flip": stats(flipZ)},
		"tone":        map[string]any{"bin_hz": tb, "threshold_z": round2(toneThr), "best": clean(bestTone), "steps_over": toneHits},
		"implied_ppm": round2(best.OffsetHz / *f0 * 1e6),
		"matched": map[string]any{"residual_hz": resid, "window_hz": *fixedHz, "z_threshold": round2(thr), "steps_over": fixedSteps, "controls_steps_over": ctrlOver, "none_over_at_s": ctrlAt, "far_band_null": stats(ctrlZ),
			"ranges": fixed, "z_stats": stats(fixedZ), "null": ns},
		"wall_s": round2(time.Since(t0).Seconds()), "cpu_s": cpuSeconds(),
	}
	b, _ := json.MarshalIndent(sum, "", " ")
	fmt.Fprintln(os.Stderr, string(b))
}

// clean makes a detection JSON-safe (no NaN or Inf).
func clean(d dsp.StackDetection) map[string]any {
	out := map[string]any{}
	for k, v := range map[string]float64{"snr_db": d.SNRdB, "z": d.Z, "offset_hz": d.OffsetHz, "width_hz": d.WidthHz, "floor_db": d.FloorDB, "sigma_db": d.SigmaDB} {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			out[k] = nil
		} else {
			out[k] = math.Round(v*1000) / 1000
		}
	}
	return out
}

// stats are the median, a robust σ (1.4826·MAD) and the max of zs.
func stats(zs []float64) map[string]float64 {
	if len(zs) == 0 {
		return nil
	}
	s := append([]float64(nil), zs...)
	sort.Float64s(s)
	med := s[len(s)/2]
	dev := make([]float64, len(s))
	for i, v := range s {
		dev[i] = math.Abs(v - med)
	}
	sort.Float64s(dev)
	return map[string]float64{"median": round2(med), "robust_sigma": round2(1.4826 * dev[len(dev)/2]), "max": round2(s[len(s)-1])}
}

func cpuSeconds() float64 {
	b, err := os.ReadFile("/proc/self/stat")
	if err != nil {
		return math.NaN()
	}
	f := strings.Fields(string(b))
	if len(f) < 15 {
		return math.NaN()
	}
	var u, s float64
	fmt.Sscan(f[13], &u)
	fmt.Sscan(f[14], &s)
	return round2((u + s) / 100)
}

func round2(v float64) float64 { return math.Round(v*100) / 100 }

// zFor is the one-sided Gaussian z with tail probability p.
func zFor(p float64) float64 {
	lo, hi := 0.0, 40.0
	for i := 0; i < 100; i++ {
		m := (lo + hi) / 2
		if 0.5*math.Erfc(m/math.Sqrt2) > p {
			lo = m
		} else {
			hi = m
		}
	}
	return lo
}

func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "satstack:", err)
		os.Exit(1)
	}
}
