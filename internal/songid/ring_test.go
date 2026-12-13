package songid

import (
	"math"
	"testing"
)

func TestRingKeeps16kHzUnchangedAndWraps(t *testing.T) {
	r := NewRing()
	pcm := synthMusic(15, 16000) // more than the ring holds
	for i := 0; i < len(pcm); i += 1000 {
		r.OfferInt16(pcm[i:min(len(pcm), i+1000)], 16000)
	}
	got := r.Snapshot()
	if len(got) != RingSeconds*ShazamRate || r.Seconds() != RingSeconds {
		t.Fatalf("%d samples, %.1f s", len(got), r.Seconds())
	}
	want := pcm[len(pcm)-len(got):]
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("sample %d: %d want %d (oldest first, newest last)", i, got[i], want[i])
		}
	}
}

func TestRingClear(t *testing.T) {
	r := NewRing()
	r.Offer(make([]float32, 48000), 48000)
	if r.Seconds() != 1 {
		t.Fatalf("%.3f s after 1 s at 48 kHz", r.Seconds())
	}
	r.Clear()
	if r.Seconds() != 0 || len(r.Snapshot()) != 0 {
		t.Fatal("not empty after Clear")
	}
}

// toneLevel measures the amplitude of a tone at f in 16 kHz samples by
// correlating with it (ignoring the first 1000 samples).
func toneLevel(x []int16, f float64) float64 {
	var re, im float64
	n := 0
	for i := 1000; i < len(x); i++ {
		s, c := math.Sincos(2 * math.Pi * f * float64(i) / ShazamRate)
		re += float64(x[i]) * c
		im += float64(x[i]) * s
		n++
	}
	return 2 * math.Hypot(re, im) / float64(n) / 32768
}

func TestRingRates(t *testing.T) {
	for _, rate := range []int{8000, 11025, 22050, 32000, 44100, 48000, 50000, 240000} {
		r := NewRing()
		const f = 1000.0
		in := make([]float32, 2*rate)
		for n := range in {
			in[n] = float32(0.5 * math.Sin(2*math.Pi*f*float64(n)/float64(rate)))
		}
		for i := 0; i < len(in); i += 997 { // odd-sized blocks
			r.Offer(in[i:min(len(in), i+997)], rate)
		}
		got := r.Snapshot()
		if d := len(got) - 2*ShazamRate; d < -2 || d > 2 {
			t.Errorf("%d Hz: %d samples for 2 s, want %d", rate, len(got), 2*ShazamRate)
		}
		// The averaging droops a little at 1 kHz; the tone must survive at
		// the right frequency.
		if lv := toneLevel(got, f); lv < 0.45 || lv > 0.51 {
			t.Errorf("%d Hz: 1 kHz tone level %.3f, want about 0.5", rate, lv)
		}
	}
}

func TestRingRateChangeAndJunk(t *testing.T) {
	r := NewRing()
	r.Offer(nil, 48000)
	r.Offer([]float32{1, 2, 3}, 0)
	r.Offer([]float32{2, -2}, 16000) // clipped, not wrapped
	s := r.Snapshot()
	if len(s) != 2 || s[0] != 32767 || s[1] != -32768 {
		t.Fatalf("%v", s)
	}
}
