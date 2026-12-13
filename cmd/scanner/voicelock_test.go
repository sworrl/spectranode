package main

import (
	"math"
	"math/rand"
	"testing"
	"time"

	"github.com/sworrl/spectranode/internal/dsp"
)

// The 14:16 Baofeng test on FRS 7: strong FM voice with a 69.3 Hz CTCSS
// tone was cut into 0.5 s pieces by false reverse-burst detections. Here:
// 3 s of speech over a wandering 69.3 Hz tone (±0.4 Hz drift) must never
// flag a reverse burst; the real one (180° for 180 ms after the talking,
// then the carrier drops) must, and the trim must cut it off the clip.
func TestReverseBurstOnlyAtUnkey(t *testing.T) {
	r := rand.New(rand.NewSource(51))
	talk := 3 * int(digiRate)
	burst := int(0.18 * digiRate)
	// a radio band-limits its mic to 300–3000 Hz before the modulator,
	// which is what leaves the CTCSS band to the tone
	v32 := make([]float32, talk)
	for i, v := range speechLike(r, talk) {
		v32[i] = float32(v)
	}
	vf := dsp.NewBandPass(300, 3_000, digiRate, 255).Process(v32, nil)
	voice := make([]float64, talk)
	for i := range vf {
		voice[i] = float64(vf[i])
	}
	pcm := make([]float32, talk+burst)
	var ph float64
	for i := range pcm {
		tt := float64(i) / digiRate
		f := 69.3 + 0.4*math.Sin(2*math.Pi*0.3*tt)
		ph += 2 * math.Pi * f / digiRate
		tone := math.Sin(ph)
		v := 0.0
		if i < talk {
			v = voice[i]
		} else {
			tone = math.Sin(ph + math.Pi) // the reverse burst
		}
		pcm[i] = float32((v + 500*tone) / 5_000)
	}
	var f lockFSM
	f.reset()
	aud := dsp.NewRealDecimator(2, 3_800, digiRate, 63)
	hp := speechFilter()
	blk := int(digiRate / 50)
	falseRev, revBlock := 0, -1
	for b := 0; (b+1)*blk <= len(pcm); b++ {
		p := pcm[b*blk : (b+1)*blk]
		af := hp.Process(aud.Process(p, nil), nil)
		f.q = 40
		f.pend = append(f.pend, pendBlock{af, 40})
		rev := f.feed(af, p)
		if rev && b*blk < talk {
			falseRev++
		}
		if rev && b*blk >= talk && revBlock < 0 {
			revBlock = b
			f.revAt = max(0, len(f.pend)-5)
		}
	}
	if f.tone != 69.3 {
		t.Fatalf("tone %v", f.tone)
	}
	if falseRev > 0 || revBlock < 0 {
		t.Fatalf("%d false reverse bursts during speech; real one at block %d", falseRev, revBlock)
	}
	before := len(f.pend)
	trimmed := f.trimTail()
	t.Logf("tone %.1f Hz; no false reversals in 3 s of speech; unkey burst flagged %d ms after the talking stopped; trim cut %d of %d blocks",
		f.tone, (revBlock*blk-talk)*1000/int(digiRate), trimmed, before)
	if trimmed < 5 || trimmed > 14 {
		t.Fatalf("trimmed %d blocks", trimmed)
	}
}

// Clipping over 0.5% for 300 ms steps the gain down one R820T notch (at
// most once a second) while each step helps; quiet brings it back, never
// past the configured gain.
func TestGainControl(t *testing.T) {
	g := &gainCtl{conf: 280, cur: 280}
	now := time.Now()
	steps := []int{}
	clip := 0.02
	for b := 0; b < 200; b++ { // 4 s of clipping that halves with every step
		now = now.Add(watchBlock)
		if v, ch := g.block(clip, now); ch {
			steps = append(steps, v)
			clip /= 1.5
		}
	}
	if len(steps) < 3 || steps[0] != 254 || steps[1] != 229 {
		t.Fatalf("down steps %v", steps)
	}
	low := g.cur
	for b := 0; b < 3*60*50+10; b++ { // 3 min quiet
		now = now.Add(watchBlock)
		g.block(0, now)
	}
	if g.cur != 280 {
		t.Fatalf("no recovery: %d → %d", low, g.cur)
	}
	t.Logf("clipping: %v over 4 s; after 3 quiet minutes %d → %d tenths dB", steps, low, g.cur)
}

// The 16:38 T801 test: a handheld beside the antenna clips ~88% at any
// gain. The old rule walked down to 1.4 dB, then needed one clean
// 3-minute stretch per notch to climb back, and any block with a little
// clipping (0.05–0.5%) restarted the clock. Now it stops after two steps
// that don't help, sporadic light clipping doesn't reset the recovery,
// and a 5 s overload is fully undone within about a minute.
func TestGainRecoversAfterShortOverload(t *testing.T) {
	g := &gainCtl{conf: 280, cur: 280}
	now := time.Now()
	var downs, ups []int
	run := func(n int, clip func(b int) float64) {
		for b := 0; b < n; b++ {
			now = now.Add(watchBlock)
			if v, ch := g.block(clip(b), now); ch {
				if v < g.conf && (len(ups) == 0 && (len(downs) == 0 || v < downs[len(downs)-1])) {
					downs = append(downs, v)
				} else {
					ups = append(ups, v)
				}
			}
		}
	}
	run(5*50, func(int) float64 { return 0.88 }) // 5 s keyed at point-blank range
	if len(downs) != 2 || !g.holding {
		t.Fatalf("expected two steps then a hold, got %v holding=%v", downs, g.holding)
	}
	held := g.cur
	// Then quiet, but every 2 s one block has 0.1% clipping (a retune
	// transient on one window): the old controller never recovered.
	start := now
	run(120*50, func(b int) float64 {
		if b%100 == 0 {
			return 0.001
		}
		return 0
	})
	if g.cur != 280 {
		t.Fatalf("held at %d, after 2 min still %d (ups %v)", held, g.cur, ups)
	}
	var back time.Time
	for _, e := range g.Events {
		if e.Dir == "up" {
			back = e.T
		}
	}
	if d := back.Sub(start); d > 90*time.Second {
		t.Fatalf("took %v to recover", d)
	}
	t.Logf("88%% clipping for 5 s: down %v then held at %d; up %v, back at 28 dB %v after it stopped", downs, held, ups, back.Sub(start).Round(time.Second))
	for _, e := range g.Events {
		if e.Dir == "" || e.Why == "" {
			t.Fatalf("event without direction or reason: %+v", e)
		}
	}
	// a second key-up starts a fresh episode: it steps down again
	n := len(g.Events)
	run(2*50, func(int) float64 { return 0.88 })
	if g.cur >= 280 || len(g.Events) == n {
		t.Fatalf("second overload ignored: %d", g.cur)
	}
}
