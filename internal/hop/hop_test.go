package hop

import (
	"context"
	"sync"
	"testing"
	"time"
)

// fakeTuner streams IQ whose byte values say which band produced them,
// applies each command a fixed number of bytes after it is sent (the USB
// and TCP lag), and holds test mode for a while around a retune, as the
// real dongle does.
type fakeTuner struct {
	mu     sync.Mutex
	pos    int64
	events []event
	freq   int64
	test   bool
	ctr    byte
	lag    int64
	retune int64 // extra bytes the counter runs for a frequency change
	paced  time.Time
}

type event struct {
	at   int64
	freq int64
	test int // -1 none, 0 off, 1 on
}

func (f *fakeTuner) SetFreq(hz int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, event{at: f.pos + f.lag, freq: hz, test: -1})
	return nil
}

func (f *fakeTuner) SetTestMode(on bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	at := f.pos + f.lag
	if !on {
		at += f.retune
	}
	t := 0
	if on {
		t = 1
	}
	f.events = append(f.events, event{at: at, test: t})
	return nil
}

func (f *fakeTuner) Read(b []byte) error {
	// 2 bytes per sample at 2.4 MS/s: pace the stream like the dongle.
	if f.paced.IsZero() {
		f.paced = time.Now()
	}
	f.paced = f.paced.Add(time.Duration(float64(len(b)) / 4.8e6 * float64(time.Second)))
	time.Sleep(time.Until(f.paced))
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range b {
		for len(f.events) > 0 && f.events[0].at <= f.pos {
			e := f.events[0]
			f.events = f.events[1:]
			if e.freq != 0 {
				f.freq = e.freq
			}
			if e.test >= 0 {
				f.test = e.test == 1
			}
		}
		if f.test {
			f.ctr++
			b[i] = f.ctr
		} else if f.freq == 1090e6 {
			b[i] = []byte{10, 30}[f.pos&1] // never a +1 step
		} else {
			b[i] = []byte{200, 220}[f.pos&1]
		}
		f.pos++
	}
	return nil
}

func TestHopperSplitsBands(t *testing.T) {
	ft := &fakeTuner{freq: 1090e6, lag: 300_000, retune: 120_000}
	var mu sync.Mutex
	got := map[string][]byte{}
	sink := func(name string) func([]byte) {
		return func(b []byte) {
			mu.Lock()
			got[name] = append(got[name], b...)
			mu.Unlock()
		}
	}
	h := &Hopper{Rate: 2_400_000, Settle: time.Millisecond, Bands: []Band{
		{Name: "1090", Hz: 1090e6, Dwell: 150 * time.Millisecond, Out: sink("1090")},
		{Name: "978", Hz: 978e6, Dwell: 100 * time.Millisecond, Out: sink("978")},
	}}
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	h.Run(ctx, ft)

	mu.Lock()
	defer mu.Unlock()
	if len(got["1090"]) != len(got["978"]) {
		t.Fatalf("band streams differ in length: %d vs %d", len(got["1090"]), len(got["978"]))
	}
	count := func(b []byte, ok func(byte) bool) (data, bad int) {
		for _, v := range b {
			switch {
			case v == 127 || v == 128:
			case ok(v):
				data++
			default:
				bad++
			}
		}
		return
	}
	d1, bad1 := count(got["1090"], func(v byte) bool { return v == 10 || v == 30 })
	d2, bad2 := count(got["978"], func(v byte) bool { return v == 200 || v == 220 })
	// A marker's first 48 counter bytes can leak when it straddles a read.
	if bad1 > 200 || bad2 > 200 {
		t.Errorf("wrong-band or counter bytes leaked: 1090 %d, 978 %d", bad1, bad2)
	}
	if d1 == 0 || d2 == 0 {
		t.Fatalf("a band got no data: 1090 %d, 978 %d", d1, d2)
	}
	st := h.Stats()
	if st.Switches < 4 || st.Unexpected != 0 {
		t.Errorf("stats %+v", st)
	}
	if st.SwitchMs < 20 || st.SwitchMs > 40 {
		t.Errorf("dead time %.1f ms per switch, want ≈26 (25 ms counter + 1 ms settle)", st.SwitchMs)
	}
	t.Logf("%+v", st)
}
