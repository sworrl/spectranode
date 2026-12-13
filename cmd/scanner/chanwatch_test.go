package main

import (
	"math"
	"math/rand"
	"testing"
	"time"

	"github.com/sworrl/spectranode/internal/dsp"
)

// The 15 FRS/GMRS channels on 462 MHz.
func frs462() ([]channel, window) {
	var cs []channel
	var w window
	for i := 0; i < 15; i++ {
		f := int64(462_550_000 + i*12_500)
		cat := "gmrs"
		if i%2 == 1 {
			cat = "frs"
		}
		cs = append(cs, channel{FreqHz: f, BW: 12_500, Mode: "NFM", Category: cat})
		w.Chans = append(w.Chans, i)
	}
	w.Center = 462_637_500 + 25_000
	return cs, w
}

// iqBlock synthesises 1.024 MS/s dongle IQ: complex noise of density n0
// and an FM carrier (1 kHz tone, ±2.5 kHz) at offHz with power ps, then
// rounds to 8 bits like an RTL-SDR.
type synth struct {
	r     *rand.Rand
	fs    float64
	n0    float64
	off   float64
	ps    float64
	ph    float64
	tn    float64
	tstep float64
}

func (s *synth) block(n int) []complex64 {
	out := make([]complex64, n)
	sig := math.Sqrt(s.n0 * s.fs / 2)
	a := math.Sqrt(s.ps)
	for i := range out {
		s.tn += s.tstep
		f := s.off + 2_500*math.Sin(2*math.Pi*1_000*s.tn)
		s.ph += 2 * math.Pi * f / s.fs
		re := s.r.NormFloat64()*sig + a*math.Cos(s.ph)
		im := s.r.NormFloat64()*sig + a*math.Sin(s.ph)
		q := func(v float64) float32 { return float32(math.Round(v*128-0.5)+0.5) / 128 }
		out[i] = complex(q(re), q(im))
	}
	return out
}

func TestWatchSquelchAllChannels(t *testing.T) {
	cs, w := frs462()
	p := planWatch(w, cs, 2_400_000)
	if p.Rate != 1_024_000 || p.M != 128 || p.D != 32 || p.Center != 462_550_000-6_250-150_000 {
		t.Fatalf("plan %+v", p)
	}
	bank := dsp.NewChannelizer(float64(p.Rate), p.M, p.D, p.PassHz, p.StopHz, 60)
	var ws []*wchan
	for _, k := range p.Chans {
		ws = append(ws, newWchan(cs[k], bank, p.Center))
	}
	wb := newWatchBank(bank, ws)
	// noise ~ 20 dB above the 8-bit step, signal on FRS 4 (462.6375) at
	// 20 dB in-band SNR (12.5 kHz)
	n0 := 2e-3 / float64(p.Rate) * 50
	target := 7
	sy := &synth{r: rand.New(rand.NewSource(11)), fs: float64(p.Rate), n0: n0, tstep: 1 / float64(p.Rate),
		off: float64(cs[target].FreqHz - p.Center), ps: 0}
	n := int(float64(p.Rate) * watchBlock.Seconds())
	maxNoise := -99.0
	for b := 0; b < 50; b++ { // 1 s of noise only
		wb.measure(sy.block(n))
		for _, c := range ws {
			c.buf = c.buf[:0]
			if b > 2 {
				maxNoise = math.Max(maxNoise, c.snr)
			}
		}
	}
	if maxNoise > 4 {
		t.Fatalf("noise alone reads up to %.1f dB on some channel", maxNoise)
	}
	sy.ps = n0 * 12_500 * 100 // 20 dB in 12.5 kHz
	snr := make([]float64, len(ws))
	for b := 0; b < 25; b++ {
		wb.measure(sy.block(n))
		for i, c := range ws {
			c.buf = c.buf[:0]
			if b > 3 {
				snr[i] += c.snr / 21
			}
		}
	}
	sqBW := dsp.FIRNoiseBW(dsp.LowPass(5_000, watchOut, 63), watchOut)
	want := 20 + 10*math.Log10(12_500/sqBW)
	if math.Abs(snr[target]-want) > 1.5 {
		t.Fatalf("target reads %.1f dB, want %.1f", snr[target], want)
	}
	for i, v := range snr {
		d := abs(int64(i - target))
		if d >= 2 && v > 6 {
			t.Fatalf("channel %d (%d away) reads %.1f dB", i, d, v)
		}
		if d == 1 && !(e0().strongerNeighbour(ws[i], ws) || v < 10) {
			t.Fatalf("neighbour %d would open at %.1f dB", i, v)
		}
	}
	t.Logf("noise-only max %.1f dB over 15 channels × 1 s; signal %.1f dB (expected %.1f); neighbours %.1f / %.1f dB; 2 away %.1f / %.1f dB",
		maxNoise, snr[target], want, snr[target-1], snr[target+1], snr[target-2], snr[target+2])
}

func e0() *engine { return &engine{} }

func BenchmarkWatch15(b *testing.B) {
	cs, w := frs462()
	p := planWatch(w, cs, 2_400_000)
	bank := dsp.NewChannelizer(float64(p.Rate), p.M, p.D, p.PassHz, p.StopHz, 60)
	var ws []*wchan
	for _, k := range p.Chans {
		ws = append(ws, newWchan(cs[k], bank, p.Center))
	}
	wb := newWatchBank(bank, ws)
	sy := &synth{r: rand.New(rand.NewSource(1)), fs: float64(p.Rate), n0: 1e-7, tstep: 1 / float64(p.Rate)}
	n := int(float64(p.Rate) * watchBlock.Seconds())
	blk := sy.block(n)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		wb.measure(blk)
		for _, c := range ws {
			c.buf = c.buf[:0]
		}
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/float64(watchBlock.Nanoseconds())*100, "%core")
}

var _ = time.Second

// The voice-lock front end on the 462 window: noise never opens the noise
// squelch; a stream glitch (what opened every FRS channel at once on the
// station) jumps the power squelch but not the noise squelch; a voiced FM
// transmission opens within 40 ms and is confirmed as voice within 300 ms.
func TestVoiceLockFrontEnd(t *testing.T) {
	cs, w := frs462()
	p := planWatch(w, cs, 2_400_000)
	bank := dsp.NewChannelizer(float64(p.Rate), p.M, p.D, p.PassHz, p.StopHz, 60)
	var ws []*wchan
	for _, k := range p.Chans {
		ws = append(ws, newWchan(cs[k], bank, p.Center))
	}
	wb := newWatchBank(bank, ws)
	n0 := 2e-3 / float64(p.Rate) * 50
	sy := &synth{r: rand.New(rand.NewSource(41)), fs: float64(p.Rate), n0: n0, tstep: 1 / float64(p.Rate)}
	n := int(float64(p.Rate) * watchBlock.Seconds())
	step := func(blk []complex64) {
		wb.measure(blk)
		for _, c := range ws {
			c.demodBlock()
		}
	}
	// 1. 10 s of noise (after 1 s for the idle reference to settle)
	maxQ := -99.0
	for b := 0; b < 550; b++ {
		step(sy.block(n))
		if b >= 50 {
			for _, c := range ws {
				maxQ = math.Max(maxQ, c.q)
			}
		}
	}
	// 2. a glitch: 30 ms of the stream missing and a DC jump, as a dropped
	// USB transfer looks
	glitch := sy.block(n)
	for i := 0; i < n*3/2 && i < len(glitch); i++ {
		glitch[i] = complex(0.3, -0.2)
	}
	maxSNR, maxQg := -99.0, -99.0
	guard := false
	for b := 0; b < 3; b++ {
		if b == 0 {
			step(glitch)
		} else {
			step(sy.block(n))
		}
		jumped := 0
		for _, c := range ws {
			maxSNR, maxQg = math.Max(maxSNR, c.snr), math.Max(maxQg, c.q)
			if c.snr >= 10 {
				jumped++
			}
		}
		// the watch's wideband guard: many channels up in one block
		guard = guard || jumped >= max(4, len(ws)/2)
	}
	// 3. voice on FRS 4 at CNR 10 dB: a 140 Hz voiced "ah" at ±2.5 kHz
	target := ws[7]
	sy.off, sy.ps = float64(target.c.FreqHz-p.Center), n0*12_500*10
	vt := 0.0
	openAt, voiceAt := -1, -1
	for b := 0; b < 30; b++ {
		blk := make([]complex64, n)
		sig := math.Sqrt(n0 * sy.fs / 2)
		a := math.Sqrt(sy.ps)
		for i := range blk {
			vt += 1 / sy.fs
			var v float64
			for h := 1; h <= 12; h++ {
				v += math.Sin(2*math.Pi*140*float64(h)*vt) / float64(h)
			}
			sy.ph += 2 * math.Pi * (sy.off + 1_500*v) / sy.fs
			blk[i] = complex64(complex(sy.r.NormFloat64()*sig+a*math.Cos(sy.ph), sy.r.NormFloat64()*sig+a*math.Sin(sy.ph)))
		}
		wb.measure(blk)
		for _, c := range ws {
			_, pcm, af := c.demodBlock()
			if c == target {
				if openAt < 0 && c.q >= voiceOpenQ {
					openAt = b
					c.reset()
				}
				if openAt >= 0 {
					c.feed(af, pcm)
					if voiceAt < 0 && c.voicedRecent() >= 3 {
						voiceAt = b
					}
				}
			}
		}
	}
	t.Logf("noise: max quieting %.2f dB over 15 ch × 10 s (opens at %.1f); glitch: power SNR up to %.1f dB, quieting up to %.2f dB, wideband guard %v; voice: open after %d blocks (%d ms), voice confirmed %d ms after open",
		maxQ, voiceOpenQ, maxSNR, maxQg, guard, openAt+1, (openAt+1)*20, (voiceAt-openAt)*20)
	if maxQ >= voiceOpenQ || (maxQg >= voiceOpenQ && !guard) || openAt < 0 || openAt > 2 || voiceAt < 0 || voiceAt-openAt > 15 {
		t.Fatal("voice lock front end out of spec")
	}
}
