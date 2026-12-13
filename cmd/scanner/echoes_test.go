package main

import (
	"math"
	"strings"
	"testing"
	"time"
)

// Where the real stations' echoes land, on the voice watch's real windows
// (GET /api/scanner/channelizer, 24 Oct): the 2.4 MS/s window at 146.015
// puts 146.760's mirror exactly on 145.270, a channel it also watches;
// the 16:38 T801 on FRS 7 (462.7125) in the 462.39375 window mirrors to
// 462.075, off every watched channel (the window is tuned below the
// cluster for that reason); its harmonics are 925.425 and 1388.1375.
func TestEchoProductsRealWindows(t *testing.T) {
	find := func(ps []product, kind string, f int64) *product {
		for i := range ps {
			if ps[i].Kind == kind && abs(ps[i].FreqHz-f) <= echoTolHz {
				return &ps[i]
			}
		}
		return nil
	}
	ps := products(146_015_000, 2_400_000, []int64{146_760_000})
	if p := find(ps, "image", 145_270_000); p == nil || !p.InSpan || p.Side != "receiver" {
		t.Fatalf("146.760 mirror: %+v", ps)
	}
	ps = products(462_393_750, 1_024_000, []int64{462_712_500})
	if p := find(ps, "image", 462_075_000); p == nil || !p.InSpan {
		t.Fatalf("FRS 7 mirror: %+v", ps)
	}
	if p := find(ps, "harmonic", 925_425_000); p == nil || p.InSpan || p.Side != "transmitter" {
		t.Fatalf("2nd harmonic: %+v", ps)
	}
	if find(ps, "harmonic", 1_388_137_500) == nil {
		t.Fatal("3rd harmonic missing")
	}
	// FRS 1 and FRS 7 keyed together: 2×462.5625 − 462.7125 = 462.4125
	ps = products(462_393_750, 1_024_000, []int64{462_562_500, 462_712_500})
	if find(ps, "imd3", 462_412_500) == nil || find(ps, "imd3", 462_862_500) == nil {
		t.Fatalf("intermod: %+v", ps)
	}
	// a strong 153.5 MHz signal, about 7.14 MHz above the 146.015 tuning, leaks in at 2·(146.015 + 3.57) − 153.5 = 145.67
	ps = products(146_015_000, 2_400_000, []int64{153_500_000})
	if find(ps, "if_image", 2*(146_015_000+r820tIF)-153_500_000) == nil {
		t.Fatalf("tuner image: %+v", ps)
	}
}

// The ghost rule now says why. The real 14:24 and 14:42 events keep their
// verdicts, now named; a mirror-image opening is caught even without
// clipping; a radio with its own different tone at a product spot is
// kept but flagged.
func TestGhostCauseNamesTheProduct(t *testing.T) {
	ch := func(f int64, snr, q, tone float64) *wchan {
		w := &wchan{c: channel{FreqHz: f}, snr: snr}
		w.q, w.tone = q, tone
		return w
	}
	// 14:24: T801 on 462.5625 at 61 dB, clipping: intermod 75 kHz away
	lead := ch(462_562_500, 61.3, 56.6, 0)
	c := ghostCause(ch(462_637_500, 17.1, 19.7, 179.9), lead, []sig{{lead.c.FreqHz, lead.snr}}, nil, 462_393_750, false, true, false)
	if c == nil || c.Kind != "overload" || c.ParentHz != 462_562_500 || c.Side != "receiver" {
		t.Fatalf("14:24: %+v", c)
	}
	// 14:24 again: 462.550 at 61.3 dB, the same level as 462.5625, while
	// clipping 74%: a copy, not a second radio
	c = ghostCause(ch(462_550_000, 61.3, 59, 67), lead, nil, nil, 462_393_750, false, true, true)
	if c == nil || c.Kind != "overload" || !strings.Contains(c.Text, "copy") {
		t.Fatalf("copy: %+v", c)
	}
	// 14:42 mass opening
	c = ghostCause(ch(462_625_000, 15.1, 33.7, 67), ch(462_562_500, 16.5, 26.6, 79.7), nil, nil, 462_393_750, true, false, false)
	if c == nil || c.Kind != "overload" || !strings.Contains(c.Text, "one real transmission") {
		t.Fatalf("14:42: %+v", c)
	}
	// 146.760 repeater at 50 dB, no clipping: 145.270 opening at 18 dB is its mirror
	rpt := ch(146_760_000, 50, 60, 100)
	c = ghostCause(ch(145_270_000, 18, 15, 0), rpt, []sig{{146_760_000, 50}}, nil, 146_015_000, false, false, false)
	if c == nil || c.Kind != "image" || c.ParentHz != 146_760_000 {
		t.Fatalf("mirror: %+v", c)
	}
	// the old rule alone would have let it through
	if isGhost(ch(145_270_000, 18, 15, 0), rpt, false, false) {
		t.Fatal("old rule changed")
	}
	// intermod spot of two strong FRS radios, no clipping
	a, b := ch(462_562_500, 55, 50, 0), ch(462_587_500, 52, 50, 0)
	c = ghostCause(ch(462_612_500, 20, 12, 0), a, []sig{{a.c.FreqHz, a.snr}, {b.c.FreqHz, b.snr}}, nil, 462_393_750, false, false, false)
	if c == nil || c.Kind != "imd3" || c.Parent2Hz == 0 {
		t.Fatalf("intermod: %+v", c)
	}
	// a skirt: 12.5 kHz from the T801, same (no) tone
	c = ghostCause(ch(462_700_000, 30, 10, 0), ch(462_712_500, 62, 55, 0), nil, nil, 462_393_750, false, false, false)
	if c == nil || c.Kind != "skirt" || c.Side != "either" {
		t.Fatalf("skirt: %+v", c)
	}
	// its own different tone at the mirror spot: kept, flagged
	own := ch(145_270_000, 25, 30, 136.5)
	if ghostCause(own, rpt, []sig{{146_760_000, 50}}, nil, 146_015_000, false, false, false) != nil {
		t.Fatal("independent radio at the mirror spot suppressed")
	}
	if s := suspectOf(own, []sig{{146_760_000, 50}}, nil, 146_015_000); s == nil || s.Kind != "image" || !strings.HasPrefix(s.Text, "Kept") {
		t.Fatalf("not flagged: %+v", s)
	}
}

// The readout on a strong signal's hit, on a spectrum with a carrier, its
// mirror 35 dB down and clean neighbours: the image is named as ours, the
// neighbours as at our floor; with clipping it says the receiver is the
// limit.
func TestCleanReport(t *testing.T) {
	const n, rate, center = 4096, 1_024_000.0, int64(462_393_750)
	f := int64(462_712_500)
	lin := make([]float64, n)
	for i := range lin {
		lin[i] = 1e-9
	}
	put := func(fr int64, p float64) {
		k := n/2 + int(float64(fr-center)/(rate/n))
		for i := k - 8; i <= k+8; i++ {
			lin[i] += p / 17
		}
	}
	put(f, 1e-2)
	put(2*center-f, 1e-2*math.Pow(10, -3.5))
	m := &cleanMeter{f: f}
	for i := 0; i < 10; i++ {
		m.add(lin, center, rate, 0, nil)
	}
	r := m.report(echoes.harmonics("nobody", f))
	if r == nil || r.Overloaded {
		t.Fatalf("report %+v", r)
	}
	var img *cleanProduct
	for i := range r.Products {
		p := &r.Products[i]
		if p.Kind == "image" {
			img = p
		}
		if p.Kind == "skirt" && !p.AtFloor {
			t.Fatalf("neighbour not at floor: %+v", p)
		}
	}
	if img == nil || math.Abs(img.DBc+35) > 1 || !strings.Contains(img.Text, "our dongle") {
		t.Fatalf("image %+v", img)
	}
	if len(r.Harmonics) != 2 || r.Harmonics[0].Seen || !strings.Contains(r.Harmonics[0].Text, "Not checked") {
		t.Fatalf("harmonics %+v", r.Harmonics)
	}
	m = &cleanMeter{f: f}
	for i := 0; i < 10; i++ {
		m.add(lin, center, rate, 0.828, nil)
	}
	if r = m.report(nil); !r.Overloaded || !strings.Contains(r.Summary, "overloaded") {
		t.Fatalf("clipping not called out: %+v", r)
	}
	t.Logf("image %.1f dBc, floor %.1f dBc; overloaded: %s", img.DBc, r.FloorDBc, r.Summary)
}

// A harmonic another dongle happened to be tuned to gets reported; one
// nobody was on says so.
func TestEchoHarmonicTap(t *testing.T) {
	s := &echoStore{strong: map[string]*strongSig{}}
	s.saw("VOICERX", 462_393_750, 1_024_000, []sig{{462_712_500, 64.9}})
	if hs := s.harmonics("VOICERX", 462_712_500); hs[0].Seen {
		t.Fatal("seen before any tap")
	}
	s.mu.Lock()
	g := s.strong["VOICERX|"+mhz(462_712_500)]
	g.Harm[2] = &harmCheck{N: 2, FreqHz: 925_425_000, Seen: true, Device: "SENSORS", OverFloorDB: 22}
	g.Last = time.Now()
	s.mu.Unlock()
	hs := s.harmonics("VOICERX", 462_712_500)
	if !hs[0].Seen || !strings.Contains(hs[0].Text, "SENSORS") || hs[1].Seen {
		t.Fatalf("%+v", hs)
	}
}
