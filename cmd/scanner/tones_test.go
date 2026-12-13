package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/rand"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/sworrl/spectranode/internal/dsp"
	"github.com/sworrl/spectranode/internal/repeaters"
)

// toneFMIQ is a 32 kS/s FM channel carrying audio a (1.0 = 5 kHz), at cnr dB
// in the ±8 kHz channel, then noise only for tail seconds.
func toneFMIQ(a []float32, cnrDB, tail float64, seed int64) []complex64 {
	r := rand.New(rand.NewSource(seed))
	sigma := math.Sqrt(math.Pow(10, -cnrDB/10) / 2)
	n := len(a) + int(tail*digiRate)
	out := make([]complex64, n)
	ph := 0.0
	ch := dsp.NewDecimator(1, 8_000, digiRate, 65)
	for i := range out {
		v := complex(r.NormFloat64()*sigma, r.NormFloat64()*sigma)
		if i < len(a) {
			ph += 2 * math.Pi * float64(a[i]) * 5_000 / digiRate
			v += complex(math.Cos(ph), math.Sin(ph))
		}
		out[i] = complex64(v)
	}
	return ch.Process(out, nil)
}

// A weak key-up (about 6 dB of quieting) with 123.0 Hz and a reverse
// burst, through the tap path: the tone, its deviation and the tail.
func TestTonesFromTap(t *testing.T) {
	n := int(3 * digiRate)
	a := make([]float32, n)
	for i := range a {
		tt := float64(i) / digiRate
		p := 0.0
		if tt > 2.82 {
			p = math.Pi
		}
		a[i] = float32(0.12 * math.Sin(2*math.Pi*123*tt+p))
	}
	iq := toneFMIQ(a, 9, 0.4, 1)
	s := &service{cfg: config{DataDir: t.TempDir()}}
	toneDir.mu.Lock()
	toneDir.list = []dirRepeater{{Call: "KD8FDD", City: "Grafton", OutputHz: 147_330_000, DistKm: 22.8, ToneEncode: &repeaters.Tone{Kind: "ctcss", Hz: 123}}}
	toneDir.mu.Unlock()
	defer func() { toneDir.mu.Lock(); toneDir.list = nil; toneDir.mu.Unlock() }()
	h := Hit{ID: "x", FreqHz: 147_330_000, Mode: "NFM", Category: "ham_repeater", VAD: &vadSummary{Verdict: "voice"}}
	out, err := s.analyseTones(h, iq, false)
	if err != nil {
		t.Fatal(err)
	}
	out.apply(&h)
	b, _ := json.Marshal(h.Tones)
	t.Logf("%s tail=%q", b, h.Tail)
	if h.CTCSSHz != 123 || h.Tones.ListedCheck != "matches" || !strings.HasPrefix(h.Tail, "reverse burst") {
		t.Fatalf("ctcss %.1f listed %q tail %q", h.CTCSSHz, h.Tones.ListedCheck, h.Tail)
	}
	if h.VAD.Verdict != "kerchunk" {
		t.Fatalf("verdict %q", h.VAD.Verdict)
	}
}

// Real clips: SN_TONES_DATA=/data go test -run RealTones -v ./cmd/scanner/
func TestRealTones(t *testing.T) {
	dir := os.Getenv("SN_TONES_DATA")
	if dir == "" {
		t.Skip("SN_TONES_DATA not set")
	}
	s := &service{cfg: config{DataDir: dir, TripURL: os.Getenv("SN_TRIP")}, hits: newHitStore(dir+"/scanner", 1_000_000)}
	if p, ok := loadPos(dir); ok {
		s.lat, s.lon = p[0], p[1]
	}
	if hs := s.hits.list(1, time.Time{}); len(hs) > 0 && s.lat == 0 {
		s.lat, s.lon = hs[0].Lat, hs[0].Lon
	}
	s.refreshToneDir(context.Background())
	toneDir.mu.Lock()
	t.Logf("directory: %d repeaters with tones (%s)", len(toneDir.list), toneDir.err)
	toneDir.mu.Unlock()
	only := os.Getenv("SN_TONES_ONLY")
	type row struct{ cat, old, new string }
	var rows []row
	counts := map[string]int{}
	for _, h := range s.hits.list(0, time.Time{}) {
		if h.Audio == "" || !toneEligible(h) || (only != "" && !matchOnly(only, h)) {
			continue
		}
		out, err := s.analyseTones(h, nil, false)
		if err != nil {
			continue
		}
		old := ""
		if h.DCS != "" {
			old = h.DCS
		} else if h.CTCSSHz > 0 {
			old = fmt.Sprintf("%.1f", h.CTCSSHz)
		}
		nh := h
		out.apply(&nh)
		ti := nh.Tones
		var det []string
		if c := out.sub.CTCSS; c != nil {
			det = append(det, fmt.Sprintf("ctcss %.2f snr %.1f/%.1f conf %.2f dev %.0f", c.MeasuredHz, c.SNRdB, c.ThresholdDB, c.Conf, c.DevHz))
		}
		if out.sub.DCSComb {
			det = append(det, fmt.Sprintf("dcs comb %d lines", out.sub.CombLines))
		}
		if l := out.sub.Listed; l != nil {
			det = append(det, fmt.Sprintf("listed-test %.1f snr %.1f", l.Hz, l.SNRdB))
		}
		if d := out.sub.DCS; d != nil {
			det = append(det, fmt.Sprintf("dcs %s %v %d/%d coh %.2f", d.Code, d.Also, d.Segments, d.Of, d.Coherence))
		}
		var sig []string
		for _, e := range nh.Signalling {
			sig = append(sig, e.Label)
		}
		verdict := ""
		if h.VAD != nil {
			verdict = h.VAD.Verdict
		}
		fmt.Printf("%s %-12s %-8s %4.1fs %-10s old=%-6s new=%-12q %s | %s | tail=%q | %s | %s\n", h.ID, h.Category, verdict, h.DurationS, ti.Source[:4],
			old, ti.Label, strings.Join(det, "; "), ti.ListedNote, nh.Tail, strings.Join(sig, ", "), ti.Note)
		key := h.Category + " " + fmt.Sprint(h.FreqHz/1000)
		rows = append(rows, row{key, old, ti.Label})
		counts[key+" | "+old+" -> "+ti.Label]++
	}
	var ks []string
	for k := range counts {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	for _, k := range ks {
		fmt.Printf("%4d  %s\n", counts[k], k)
	}
	_ = rows
}

func matchOnly(only string, h Hit) bool {
	for _, o := range strings.Split(only, ",") {
		if strings.Contains(h.ID, o) || h.Category == o {
			return true
		}
	}
	return false
}
