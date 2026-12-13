package main

// Regression tests on real voice-watch clips (testdata/voice, 16 kHz WAVs
// as the scanner saved them, Motorola T801 on FRS, 24 Oct 2026).

import (
	"io"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"testing"

	"github.com/sworrl/spectranode/internal/dsp"
	"github.com/sworrl/spectranode/internal/sstv"
)

func readWAV(t *testing.T, name string) []float32 {
	f, err := os.Open(filepath.Join("testdata", "voice", name+".wav"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	r, err := sstv.NewWAVReader(f)
	if err != nil {
		t.Fatal(err)
	}
	var out []float32
	buf := make([]float32, 4096)
	for {
		n, err := r.Read(buf)
		out = append(out, buf[:n]...)
		if err == io.EOF || n == 0 || err != nil {
			break
		}
	}
	return out
}

// vadOf runs the voice watch's per-block voice features over a clip.
func vadOf(a []float32) (voicedPct, flat, syll float64) {
	var f lockFSM
	f.reset()
	blk := audioRate / 50
	for b := 0; (b+1)*blk <= len(a); b++ {
		x := a[b*blk : (b+1)*blk]
		f.feed(x, make([]float32, 2*blk))
	}
	s := f.summary("", "", 0)
	return s.VoicedPct, s.Flatness, s.Syllabic
}

func TestRealClipsLab(t *testing.T) {
	es, _ := os.ReadDir(filepath.Join("testdata", "voice"))
	for _, e := range es {
		name := e.Name()[:len(e.Name())-4]
		a := readWAV(t, name)
		v, fl, sy := vadOf(a)
		low := dsp.NewRealDecimator(16, 300, audioRate, 129).Process(a, nil) // 1 kHz
		var pl, pt float64
		for _, x := range low {
			pl += float64(x) * float64(x)
		}
		for _, x := range a {
			pt += float64(x) * float64(x)
		}
		hz, snr := dsp.SubTone(low[:min(len(low), 2000)], 1000)
		t.Logf("%s %.1f s: voiced %.1f%% flat %.2f syll %.2f; below 300 Hz %.1f dB of total; subtone %.1f Hz (%.1f dB)",
			name, float64(len(a))/audioRate, v, fl, sy, dsp.DB(pl/float64(len(low)))-dsp.DB(pt/float64(len(a))), hz, snr)
	}
	_ = math.Pi
}

// The real voice clips must read as voice and the overload / intermod
// clips as not voice, from the audio alone.
func TestRealClipsVoiceVerdict(t *testing.T) {
	voice := []string{"20261024T184347063Z-462712500", "20261024T184342189Z-462712500", "20261024T182532472Z-462712500", "20261024T182417015Z-462550000"}
	junk := []string{"20261024T184202735Z-462625000", "20261024T184202735Z-462712500", "20261024T182532490Z-462662500"}
	for _, n := range voice {
		v, fl, sy := vadOf(readWAV(t, n))
		t.Logf("voice %s: voiced %.1f%% flatness %.2f syllabic %.2f", n, v, fl, sy)
		if v < 5 || fl > 0.36 || sy < 0.25 {
			t.Errorf("%s doesn't read as voice", n)
		}
	}
	for _, n := range junk {
		v, fl, _ := vadOf(readWAV(t, n))
		t.Logf("overload/intermod %s: voiced %.1f%% flatness %.2f", n, v, fl)
		if v > 3 || fl < 0.45 {
			t.Errorf("%s reads as voice", n)
		}
	}
}

// The ghost rule on the real events' numbers (from the hit log).
func TestGhostRuleRealEvents(t *testing.T) {
	ch := func(f int64, snr, q, tone float64) *wchan {
		w := &wchan{c: channel{FreqHz: f}, snr: snr}
		w.q, w.tone = q, tone
		return w
	}
	// 14:24: a T801 on 462.5625 at 61 dB, ADC clipping 74%; intermod on
	// 462.6375 (75 kHz away) at 17 dB with 20 dB quieting and a fake 179.9 Hz tone
	lead := ch(462_562_500, 61.3, 56.6, 0)
	if !isGhost(ch(462_637_500, 17.1, 19.7, 179.9), lead, false, true) || !isGhost(ch(462_550_000, 33.3, 59, 67), lead, false, true) {
		t.Fatal("14:24 intermod not suppressed")
	}
	// 14:25: 462.7125 at 60 dB, clipping 88%; 462.65 and 462.6625 at 7–9 dB
	lead = ch(462_712_500, 59.8, 49.1, 82.5)
	if !isGhost(ch(462_650_000, 6.7, 5, 69.3), lead, false, true) || !isGhost(ch(462_662_500, 8.9, 4.5, 118.8), lead, false, true) {
		t.Fatal("14:25 ghosts not suppressed")
	}
	// 14:42: 15 channels quieted at once: a mass opening, everyone but the leader
	if !isGhost(ch(462_625_000, 15.1, 33.7, 67), ch(462_562_500, 16.5, 26.6, 79.7), true, false) {
		t.Fatal("14:42 mass opening not suppressed")
	}
	// two real radios far apart, no clipping: both kept
	if isGhost(ch(462_725_000, 30, 40, 100), ch(462_550_000, 45, 50, 67), false, false) {
		t.Fatal("a separate radio 175 kHz away was suppressed")
	}
	// a neighbour 25 kHz away, 22 dB weaker but with its own quieting and its own tone: kept
	if isGhost(ch(462_587_500, 30, 25, 100), ch(462_562_500, 52, 55, 67), false, false) {
		t.Fatal("an independent neighbour was suppressed")
	}
}

// The 14:43 T801 speech was called "P25 Phase 2" from features: 4 levels
// at ±262 Hz and a cyclic line at 6002 Hz. That is no real mode.
func TestClassifierRejectsImplausibleDeviation(t *testing.T) {
	r := rand.New(rand.NewSource(71))
	f := symbols(r, 4*32_000, 6000, []float64{-262, -87, 87, 262})
	d := &Digital{}
	var ev []string
	classifyFSK(d, f, dsp.Line{Hz: 6002, SNRdB: 25}, "cyclic", true, 14, 3, &ev)
	if d.Family != "" {
		t.Fatalf("classified as %s (%s)", d.Family, d.Label)
	}
	f = symbols(r, 4*32_000, 4800, []float64{-262, -87, 87, 262})
	d = &Digital{}
	classifyFSK(d, f, dsp.Line{Hz: 4800, SNRdB: 25}, "cyclic", false, 0, 0, &ev)
	if d.Family != "" {
		t.Fatalf("±262 Hz 4FSK classified as %s (%s)", d.Family, d.Label)
	}
}
