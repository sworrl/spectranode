package voiceclean

// Hand-run evaluations (skipped unless SN_CLEAN_DIR is set):
//
//	SN_CLEAN_DIR=/data  with clean/*.wav (strong clips: ground truth) and
//	                    buried/*.wav (the weak repeater clips)
//	SN_CLEAN_OUT=/data/ab  where listening files are written
//
// TestSimMethods: each clean clip is turned back into channel IQ
// (SimulateIQ), noise is added at a range of CNRs, and every demodulator
// and post-processing chain is scored against the noiseless chain output
// with STOI and segmental SNR. TestBuriedAB writes the A/B files.

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/sworrl/spectranode/internal/dsp"
)

type method struct {
	name string
	run  func(x []complex64) []float32 // full IQ → 16 kHz WAV-unit audio
}

func simMethods() []method {
	if os.Getenv("SN_SIM_SET") == "2" {
		return simMethods2()
	}
	if os.Getenv("SN_SIM_SET") == "3" {
		return simMethods3()
	}
	disc := func(y []complex64) []float32 { return dsp.Discriminate(y, DiscRate, DevHz) }
	post := func(o Options) func([]float32) []float32 {
		return func(a []float32) []float32 { y, _ := Clean(a, AudioRate, o); return y }
	}
	live := func(x []complex64) []float32 { return AudioChain(disc(LiveChannel(x))) }
	ms := []method{
		{"live discriminator ±8k", live},
	}
	for _, h := range []float64{4_000, 5_000, 6_000, 7_000} {
		h := h
		ms = append(ms, method{fmt.Sprintf("discriminator ±%.0fk", h/1000), func(x []complex64) []float32 {
			return AudioChain(disc(ChannelFilterPad(x, h)))
		}})
	}
	ms = append(ms,
		method{"IQ click removal", func(x []complex64) []float32 {
			y := LiveChannel(x)
			d, _ := dsp.ClicksIQ(y, disc(y), DiscRate, DevHz)
			return AudioChain(d)
		}},
		method{"PLL fn=3k", func(x []complex64) []float32 { return AudioChain(dsp.PLLDemod(LiveChannel(x), DiscRate, DevHz, 3_000)) }},
		method{"PLL fn=6k", func(x []complex64) []float32 { return AudioChain(dsp.PLLDemod(LiveChannel(x), DiscRate, DevHz, 6_000)) }},
		method{"FMFB K=2 if=5k", func(x []complex64) []float32 {
			return AudioChain(dsp.FMFBDemod(LiveChannel(x), DiscRate, DevHz, 2, 5_000, 4_000))
		}},
		method{"FMFB K=4 if=3.5k", func(x []complex64) []float32 {
			return AudioChain(dsp.FMFBDemod(LiveChannel(x), DiscRate, DevHz, 4, 3_500, 4_000))
		}},
		method{"audio: template clicks", func(x []complex64) []float32 { return post(Options{Clicks: true})(live(x)) }},
		method{"audio: OM-LSA only", func(x []complex64) []float32 { return post(Options{OMLSA: true})(live(x)) }},
		method{"audio: log-MMSE only (enhance.go)", func(x []complex64) []float32 { return dsp.DefaultLogMMSE().Process(live(x)) }},
		method{"audio: clicks + OM-LSA", func(x []complex64) []float32 { return post(Options{Clicks: true, OMLSA: true})(live(x)) }},
		method{"audio: clicks + OM-LSA −10 dB floor", func(x []complex64) []float32 {
			return post(Options{Clicks: true, OMLSA: true, GminDB: -10})(live(x))
		}},
		method{"audio: clicks + OM-LSA −20 dB floor", func(x []complex64) []float32 {
			return post(Options{Clicks: true, OMLSA: true, GminDB: -20})(live(x))
		}},
		method{"IQ clicks + template clicks + OM-LSA", func(x []complex64) []float32 {
			y := LiveChannel(x)
			d, _ := dsp.ClicksIQ(y, disc(y), DiscRate, DevHz)
			return post(Options{Clicks: true, OMLSA: true})(AudioChain(d))
		}},
		method{"±6k + template clicks + OM-LSA", func(x []complex64) []float32 {
			return post(Options{Clicks: true, OMLSA: true})(AudioChain(disc(ChannelFilterPad(x, 6_000))))
		}},
	)
	return ms
}

// ChannelFilterPad is ChannelFilter at the bank rate with the live filter's length.
func ChannelFilterPad(x []complex64, half float64) []complex64 {
	return dsp.ChannelFilter(x, DiscRate, half, 65)
}

func cleanClips(t *testing.T) []string {
	dir := os.Getenv("SN_CLEAN_DIR")
	if dir == "" {
		t.Skip("SN_CLEAN_DIR not set")
	}
	fs, _ := filepath.Glob(filepath.Join(dir, "clean", "*.wav"))
	sort.Strings(fs)
	return fs
}

func TestSimMethods(t *testing.T) {
	files := cleanClips(t)
	cnrs := []float64{3, 4, 5, 6, 8, 10}
	if v := os.Getenv("SN_CNRS"); v != "" {
		cnrs = nil
		for _, f := range strings.Split(v, ",") {
			c, _ := strconv.ParseFloat(f, 64)
			cnrs = append(cnrs, c)
		}
	}
	ms := simMethods()
	devScale := 3.0 // the clean clips are FRS (±2.5 kHz class, ~250 Hz RMS in band); a ham repeater runs about 3× that
	if v, err := strconv.ParseFloat(os.Getenv("SN_DEVSCALE"), 64); err == nil {
		devScale = v
	}
	type acc struct {
		stoi, seg float64
		n         int
	}
	res := map[string]map[float64]*acc{}
	clickRate := map[float64][]float64{}
	for _, f := range files {
		c, _, err := ReadWAV(f)
		if err != nil || len(c) < 3*AudioRate {
			continue
		}
		ref := AudioChain(dsp.Discriminate(LiveChannel(SimulateIQ(c, devScale, math.Inf(1), 0)), DiscRate, DevHz))
		for _, cnr := range cnrs {
			x := SimulateIQ(c, devScale, cnr, int64(cnr*100)+int64(len(c)))
			for _, m := range ms {
				a := m.run(x)
				a, _ = Align(ref, a, 300)
				st := dsp.STOI(ref, a, AudioRate)
				sg := dsp.SegSNR(ref, GainMatch(ref, a), AudioRate)
				if res[m.name] == nil {
					res[m.name] = map[float64]*acc{}
				}
				r := res[m.name][cnr]
				if r == nil {
					r = &acc{}
					res[m.name][cnr] = r
				}
				if !math.IsNaN(st) {
					r.stoi += st
					r.seg += sg
					r.n++
				}
				if m.name == "live discriminator ±8k" {
					_, cl := dsp.RemoveClicks(a, StationClickTemplate(), dsp.DefaultClickOpts())
					clickRate[cnr] = append(clickRate[cnr], float64(len(cl))/(float64(len(a))/AudioRate))
				}
			}
		}
	}
	fmt.Printf("\nsimulated: %d clean clips, CNR in 16 kHz\n%-40s", len(files), "clicks/s found (live)")
	for _, c := range cnrs {
		fmt.Printf("  %6.0f", median(clickRate[c]))
	}
	fmt.Printf("\n%-40s", "STOI   method \\ CNR dB")
	for _, c := range cnrs {
		fmt.Printf("  %6.0f", c)
	}
	fmt.Println()
	for _, m := range ms {
		fmt.Printf("%-40s", m.name)
		for _, c := range cnrs {
			r := res[m.name][c]
			fmt.Printf("  %6.3f", r.stoi/float64(max(1, r.n)))
		}
		fmt.Println()
	}
	fmt.Printf("\n%-40s\n", "segSNR dB")
	for _, m := range ms {
		fmt.Printf("%-40s", m.name)
		for _, c := range cnrs {
			r := res[m.name][c]
			fmt.Printf("  %6.1f", r.seg/float64(max(1, r.n)))
		}
		fmt.Println()
	}
}

// TestDetectCalibrate prints the buried-speech measures on: carrier and
// noise only (simulated, no speech), simulated speech at the same CNRs,
// the clean clips and the real buried clips.
func TestDetectCalibrate(t *testing.T) {
	files := cleanClips(t)
	dir := os.Getenv("SN_CLEAN_DIR")
	show := func(label string, x []float32) {
		y, cl := dsp.RemoveClicks(x, StationClickTemplate(), dsp.DefaultClickOpts())
		e, _ := Post(y, AudioRate, Options{OMLSA: true})
		ev := Detect(y, e, AudioRate, DefaultThresholds)
		fmt.Printf("%-48s clicks/s %5.0f  sohn %5.1f%%  spp %5.1f%%  syl %.3f  pitchrun %5.1f%%  score %.2f %s\n", label,
			float64(len(cl))/(float64(len(x))/AudioRate), ev.SohnPct, ev.SPPPct, ev.Syllabic, ev.PitchRunPct, ev.Score, ev.Verdict)
	}
	for i, f := range files {
		c, _, _ := ReadWAV(f)
		if len(c) < 3*AudioRate {
			continue
		}
		show("clean "+filepath.Base(f), c)
		for _, cnr := range []float64{4, 6, 8} {
			live := func(x []complex64) []float32 { return AudioChain(dsp.Discriminate(LiveChannel(x), DiscRate, DevHz)) }
			show(fmt.Sprintf("  sim speech  CNR %v", cnr), live(SimulateIQ(c, 3, cnr, int64(i))))
			show(fmt.Sprintf("  sim NO speech CNR %v", cnr), live(SimulateIQ(make([]float32, len(c)), 3, cnr, int64(i+50))))
		}
	}
	bs, _ := filepath.Glob(filepath.Join(dir, "buried", "*.wav"))
	sort.Strings(bs)
	for _, f := range bs {
		x, _, _ := ReadWAV(f)
		if len(x) >= 2*AudioRate {
			show("buried "+filepath.Base(f), x)
		}
	}
}

func simMethods2() []method {
	disc := func(y []complex64) []float32 { return dsp.Discriminate(y, DiscRate, DevHz) }
	live := func(x []complex64) []float32 { return AudioChain(disc(LiveChannel(x))) }
	clk := func(fit float64) func([]float32) []float32 {
		return func(a []float32) []float32 {
			o := dsp.DefaultClickOpts()
			o.MinFit = fit
			y, _ := dsp.RemoveClicks(a, StationClickTemplate(), o)
			return y
		}
	}
	nar := func(h float64) func(x []complex64) []float32 {
		return func(x []complex64) []float32 { return AudioChain(disc(ChannelFilterPad(x, h))) }
	}
	return []method{
		{"live discriminator ±8k", live},
		{"template clicks fit 0.4", func(x []complex64) []float32 { return clk(0.4)(live(x)) }},
		{"template clicks fit 0.55", func(x []complex64) []float32 { return clk(0.55)(live(x)) }},
		{"template clicks fit 0.7", func(x []complex64) []float32 { return clk(0.7)(live(x)) }},
		{"±5k + clicks 0.55", func(x []complex64) []float32 { return clk(0.55)(nar(5_000)(x)) }},
		{"±4k + clicks 0.55", func(x []complex64) []float32 { return clk(0.55)(nar(4_000)(x)) }},
		{"±4.5k + clicks 0.55", func(x []complex64) []float32 { return clk(0.55)(nar(4_500)(x)) }},
		{"±5k + clicks 0.55 + OM-LSA −12", func(x []complex64) []float32 {
			y, _ := Post(clk(0.55)(nar(5_000)(x)), AudioRate, Options{OMLSA: true, GminDB: -12})
			return y
		}},
		{"clicks 0.55 + OM-LSA −12", func(x []complex64) []float32 {
			y, _ := Post(clk(0.55)(live(x)), AudioRate, Options{OMLSA: true, GminDB: -12})
			return y
		}},
	}
}

func simMethods3() []method {
	disc := func(y []complex64) []float32 { return dsp.Discriminate(y, DiscRate, DevHz) }
	live := func(x []complex64) []float32 { return AudioChain(disc(LiveChannel(x))) }
	clk := func(a []float32) []float32 {
		y, _ := dsp.RemoveClicks(a, StationClickTemplate(), dsp.DefaultClickOpts())
		return y
	}
	ctx := context.Background()
	dfn := func(att float64) func([]float32) []float32 {
		return func(a []float32) []float32 {
			y, err := DeepFilter(ctx, a, att)
			if err != nil {
				panic(err)
			}
			return y
		}
	}
	rnn := func(a []float32) []float32 {
		y, err := RNNoise(ctx, a)
		if err != nil {
			panic(err)
		}
		return y
	}
	oml := func(a []float32) []float32 { y, _ := Post(a, AudioRate, Options{OMLSA: true, GminDB: -12}); return y }
	return []method{
		{"live discriminator ±8k", live},
		{"clicks", func(x []complex64) []float32 { return clk(live(x)) }},
		{"clicks + OM-LSA −12", func(x []complex64) []float32 { return oml(clk(live(x))) }},
		{"DFN3 alone (no declick)", func(x []complex64) []float32 { return dfn(0)(live(x)) }},
		{"clicks + DFN3", func(x []complex64) []float32 { return dfn(0)(clk(live(x))) }},
		{"clicks + DFN3 limit 18 dB", func(x []complex64) []float32 { return dfn(18)(clk(live(x))) }},
		{"clicks + DFN3 limit 12 dB", func(x []complex64) []float32 { return dfn(12)(clk(live(x))) }},
		{"clicks + RNNoise", func(x []complex64) []float32 { return rnn(clk(live(x))) }},
		{"±5k + clicks + DFN3 limit 18", func(x []complex64) []float32 {
			return dfn(18)(clk(AudioChain(disc(ChannelFilterPad(x, 5_000)))))
		}},
	}
}
