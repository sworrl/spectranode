package dsp

import (
	"math"
	"math/rand"
	"strings"
	"testing"
)

// fmAudio is 16 kHz "discriminator" audio: a sub-audible part, speech-band
// noise standing in for voice, and white noise (1.0 = 5 kHz deviation).
func fmAudio(seconds float64, sub func(t float64) float64, voice, noise float64, seed int64) []float32 {
	r := rand.New(rand.NewSource(seed))
	n := int(seconds * 16000)
	x := make([]float32, n)
	bp := NewBandPass(300, 3000, 16000, 127)
	v := make([]float32, n)
	for i := range v {
		v[i] = float32(r.NormFloat64() * voice)
	}
	v = bp.Process(v, nil)
	for i := range x {
		t := float64(i) / 16000
		s := 0.0
		if sub != nil {
			s = sub(t)
		}
		vv := float32(0)
		if i < len(v) {
			vv = v[i]
		}
		x[i] = float32(s+r.NormFloat64()*noise) + vv
	}
	return x
}

func sine(f, a float64) func(float64) float64 {
	return func(t float64) float64 { return a * math.Sin(2*math.Pi*f*t+0.3) }
}

func TestSubAudibleCTCSS(t *testing.T) {
	// 123.0 Hz at 600 Hz deviation (0.12), 3 s, with noise that puts the
	// tone about 15 dB over the floor per resolution bin
	x := fmAudio(3, sine(123.0, 0.12), 0.3, 0.6, 1)
	r := AnalyseSubAudible(x, 16000, SubOpts{})
	if r.CTCSS == nil || r.CTCSS.Hz != 123.0 {
		t.Fatalf("want 123.0, got %+v", r.CTCSS)
	}
	if math.Abs(r.CTCSS.ErrHz) > 0.1 || math.Abs(r.CTCSS.DevHz-600) > 60 {
		t.Fatalf("err %.2f Hz, deviation %.0f Hz", r.CTCSS.ErrHz, r.CTCSS.DevHz)
	}
	t.Logf("%+v", *r.CTCSS)
}

func TestSubAudibleAdjacent(t *testing.T) {
	for _, f := range []float64{150.0, 151.4, 67.0, 69.3, 123.0, 127.3, 159.8, 162.2} {
		x := fmAudio(3, sine(f, 0.1), 0.3, 0.3, 2)
		r := AnalyseSubAudible(x, 16000, SubOpts{})
		if r.CTCSS == nil || r.CTCSS.Hz != f {
			t.Errorf("%.1f: got %+v", f, r.CTCSS)
		}
	}
}

func TestSubAudibleNoFalseTone(t *testing.T) {
	fa := 0
	for seed := int64(0); seed < 40; seed++ {
		x := fmAudio(2+float64(seed%5), nil, 0.5, 0.6, 100+seed)
		r := AnalyseSubAudible(x, 16000, SubOpts{})
		if r.CTCSS != nil || r.DCS != nil {
			fa++
			t.Logf("seed %d: %+v %+v", seed, r.CTCSS, r.DCS)
		}
	}
	if fa > 1 {
		t.Fatalf("%d false detections in 40 noise clips", fa)
	}
}

func TestSubAudibleListed(t *testing.T) {
	// weak: found with the listed tone's lower threshold
	hits, blind := 0, 0
	for seed := int64(0); seed < 20; seed++ {
		x := fmAudio(3, sine(123.0, 0.02), 0.2, 0.6, 300+seed)
		if r := AnalyseSubAudible(x, 16000, SubOpts{}); r.CTCSS != nil && r.CTCSS.Hz == 123 {
			blind++
		}
		if r := AnalyseSubAudible(x, 16000, SubOpts{ListedHz: 123}); r.CTCSS != nil && r.CTCSS.Hz == 123 {
			hits++
		}
	}
	t.Logf("weak 123.0: blind %d/20, with the listed tone %d/20", blind, hits)
	if hits < blind {
		t.Fatal("the listed tone made it worse")
	}
}

func TestSubAudibleDCS(t *testing.T) {
	for _, c := range []struct {
		code int
		inv  bool
	}{{0o654, false}, {0o023, false}, {0o411, true}} {
		w := DCSWave(c.code, c.inv, 4, 16000, 0.15)
		x := fmAudio(4, func(tt float64) float64 { return float64(w[min(len(w)-1, int(tt*16000))]) }, 0.3, 0.4, 7)
		r := AnalyseSubAudible(x, 16000, SubOpts{})
		want := DCSResult{Code: c.code, Inverted: c.inv}.String()
		if r.DCS == nil {
			t.Errorf("%s: nothing", want)
			continue
		}
		got := append([]string{r.DCS.Code}, r.DCS.Also...)
		if !strings.Contains(strings.Join(got, ","), want) {
			t.Errorf("%s: got %+v", want, r.DCS)
		}
		if r.CTCSS != nil {
			t.Errorf("%s: also read a CTCSS tone %+v", want, r.CTCSS)
		}
		t.Logf("%s → %+v", want, *r.DCS)
	}
}

func TestSubAudibleReverseBurst(t *testing.T) {
	const T = 3.0
	sub := func(tt float64) float64 {
		ph := 0.0
		if tt > T-0.18 {
			ph = math.Pi
		}
		return 0.12 * math.Sin(2*math.Pi*123*tt+ph)
	}
	x := fmAudio(T, sub, 0.2, 0.3, 9)
	r := AnalyseSubAudible(x, 16000, SubOpts{CarrierEnd: true})
	if r.CTCSS == nil || !strings.HasPrefix(r.Tail, "reverse burst 180") {
		t.Fatalf("tail %q (%+v)", r.Tail, r.CTCSS)
	}
	// and without one
	x = fmAudio(T, sine(123, 0.12), 0.2, 0.3, 9)
	r = AnalyseSubAudible(x, 16000, SubOpts{CarrierEnd: true})
	if strings.HasPrefix(r.Tail, "reverse") {
		t.Fatalf("steady tone read as %q", r.Tail)
	}
	t.Log(r.Tail)
}

func TestSubAudibleDCSTurnOff(t *testing.T) {
	w := DCSWave(0o654, false, 3, 16000, 0.15)
	sub := func(tt float64) float64 {
		if tt > 2.82 {
			return 0.15 * math.Copysign(1, math.Sin(2*math.Pi*134.4*tt))
		}
		return float64(w[min(len(w)-1, int(tt*16000))])
	}
	x := fmAudio(3, sub, 0.2, 0.2, 11)
	r := AnalyseSubAudible(x, 16000, SubOpts{CarrierEnd: true})
	if r.DCS == nil || r.Tail != "DCS turn-off code" {
		t.Fatalf("dcs %+v tail %q", r.DCS, r.Tail)
	}
}

func TestMDC1200(t *testing.T) {
	blk := MDCEncode(0x01, 0x80, 0x1234)
	for _, noise := range []float64{0, 0.05} {
		w := MDCWave([][]byte{blk}, 16000, 0.3)
		x := append(make([]float32, 3000), w...)
		x = append(x, make([]float32, 3000)...)
		r := rand.New(rand.NewSource(3))
		for i := range x {
			x[i] += float32(r.NormFloat64() * noise)
		}
		ps := MDC1200(x, 16000)
		if len(ps) != 1 || ps[0].Unit != 0x1234 || ps[0].Op != 1 || ps[0].Arg != 0x80 {
			t.Fatalf("noise %.2f: %+v", noise, ps)
		}
		ev := ps[0].Event()
		if ev.Label != "MDC-1200 ID 1234 (PTT ID, at key-up)" {
			t.Fatal(ev.Label)
		}
	}
	// one bit flipped on the air: the parity puts it back
	bad := append([]byte(nil), blk...)
	bad[37] ^= 1
	ps := MDC1200(append(MDCWave([][]byte{bad}, 16000, 0.3), make([]float32, 2000)...), 16000)
	if len(ps) != 1 || ps[0].Unit != 0x1234 || !ps[0].Fixed {
		t.Fatalf("corrected: %+v", ps)
	}
	// inverted audio (the other discriminator polarity)
	w := MDCWave([][]byte{blk}, 16000, 0.3)
	for i := range w {
		w[i] = -w[i]
	}
	if ps := MDC1200(append(w, make([]float32, 2000)...), 16000); len(ps) != 1 || ps[0].Unit != 0x1234 {
		t.Fatalf("inverted: %+v", ps)
	}
}

func tones(seq [][2]float64, amp float64) []float32 {
	var x []float32
	ph := 0.0
	for _, s := range seq {
		n := int(s[1] * 16000)
		for i := 0; i < n; i++ {
			v := 0.0
			if s[0] > 0 {
				v = amp * math.Sin(ph)
				ph += 2 * math.Pi * s[0] / 16000
			}
			x = append(x, float32(v))
		}
	}
	return x
}

func TestSignallingTones(t *testing.T) {
	r := rand.New(rand.NewSource(5))
	noisy := func(x []float32) []float32 {
		for i := range x {
			x[i] += float32(r.NormFloat64() * 0.01)
		}
		return x
	}
	cases := []struct {
		seq  [][2]float64
		kind string
		val  string
	}{
		{[][2]float64{{0, 0.3}, {1750, 0.6}, {0, 0.3}}, "tone_1750", ""},
		{[][2]float64{{0, 0.2}, {1124, 0.1}, {1197, 0.1}, {1275, 0.1}, {1358, 0.1}, {1446, 0.1}, {0, 0.3}}, "selcall", "12345"},
		{[][2]float64{{0, 0.2}, {1060, 0.07}, {2600, 0.07}, {1270, 0.07}, {1400, 0.07}, {1530, 0.07}, {0, 0.3}}, "selcall", "11345"},
		{[][2]float64{{0, 0.2}, {1063.0, 1.0}, {1225.0, 3.0}, {0, 0.3}}, "two_tone", "1063.0/1225.0"},
	}
	for _, c := range cases {
		ev := Signalling(noisy(tones(c.seq, 0.3)), 16000, "")
		found := false
		for _, e := range ev {
			if e.Kind == c.kind && (c.val == "" || e.Value == c.val) {
				found = true
			}
		}
		if !found {
			t.Errorf("%s %s: got %+v", c.kind, c.val, ev)
		}
	}
	// speech-like noise makes nothing
	x := fmAudio(5, nil, 0.4, 0.05, 6)
	if ev := Signalling(x, 16000, ""); len(ev) != 0 {
		t.Errorf("noise: %+v", ev)
	}
}

// A DCS code in a stored clip's audio (120 Hz DC block, 300–3600 Hz
// speech filter): the code can't be read, but its 5.84 Hz line comb must
// not be taken for a CTCSS tone (a T801 on D654N read as "PL 88.5").
func TestSubAudibleDCSCombNotCTCSS(t *testing.T) {
	w := DCSWave(0o654, false, 5, 16000, 0.15)
	x := fmAudio(5, func(tt float64) float64 { return float64(w[min(len(w)-1, int(tt*16000))]) }, 0.3, 0.05, 12)
	NewDCBlock(120, 16000).Process(x)
	bp := NewBandPass(300, 3600, 16000, 127)
	y := bp.Process(x, nil)
	resp := func(f float64) float64 { return DCBlockResponse(120, 16000, f) * bp.Response(f, 16000) }
	r := AnalyseSubAudible(y, 16000, SubOpts{Resp: resp})
	if r.CTCSS != nil {
		t.Fatalf("read the comb as %+v", r.CTCSS)
	}
	t.Logf("dcs %+v comb %v (%d lines)", r.DCS, r.DCSComb, r.CombLines)
	if r.DCS == nil && !r.DCSComb {
		t.Fatal("neither the code nor its comb")
	}
	// and a real 123.0 tone through the same filters is still found
	x = fmAudio(3, sine(123, 0.12), 0.3, 0.05, 13)
	NewDCBlock(120, 16000).Process(x)
	y = NewBandPass(300, 3600, 16000, 127).Process(x, nil)
	r = AnalyseSubAudible(y, 16000, SubOpts{Resp: resp})
	if r.CTCSS == nil || r.CTCSS.Hz != 123 || math.Abs(r.CTCSS.DevHz-600) > 90 {
		t.Fatalf("123.0 through the clip filters: %+v", r.CTCSS)
	}
}
