// Package hop timeshares one RTL-SDR between frequencies (1090 MHz Mode S
// and 978 MHz UAT) by retuning a running rtl_tcp stream and cutting the
// stream back into one continuous stream per band.
//
// The hard part is knowing which samples were taken after a retune: the
// stream reaches us through USB and TCP buffers, so the time a command is
// sent says little about where in the stream it took effect. Each retune
// is therefore wrapped in the RTL2832U's test mode, which replaces the
// samples with a byte counter while it is on:
//
//	test mode on → set frequency → test mode off
//
// The counter is unmistakable in the stream, and everything after it is
// on the new frequency. (On VM 150's passed-through USB a 1090↔978 retune
// shows up as a ~55 ms counter run; a bare test-mode pulse as ~5 ms.)
//
// Each band's output is padded with silence for the time it was not on
// air, so its sample clock keeps pace with the wall clock and decoders
// timestamp messages correctly.
package hop

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"
)

// Tuner is the part of an rtl_tcp connection the hopper needs.
type Tuner interface {
	SetFreq(hz int64) error
	SetTestMode(on bool) error
	Read(b []byte) error
}

// Band is one frequency in the rotation.
type Band struct {
	Name  string
	Hz    int64
	Dwell time.Duration // time on this frequency per cycle
	// Out receives the band's stream as rtl-sdr u8 IQ, silence while the
	// dongle is elsewhere. It must not block for long: a slow consumer
	// loses data rather than stalling the dongle.
	Out func([]byte)
}

// Stats describes the hopping so far.
type Stats struct {
	Switches   int64              `json:"switches"`
	SwitchMs   float64            `json:"switch_ms"`  // mean dead time per retune
	UsablePct  float64            `json:"usable_pct"` // share of samples on a settled frequency
	BandPct    map[string]float64 `json:"band_pct"`
	Unexpected int64              `json:"unexpected_markers"`
}

// Hopper runs the rotation.
type Hopper struct {
	Bands []Band
	Rate  int // samples per second
	// Settle drops this much after each marker, for PLL lock and the
	// tuner's AGC to come back.
	Settle time.Duration

	mu        sync.Mutex
	switches  int64
	deadBytes int64
	totBytes  int64
	bandBytes []int64
	unexp     int64
	// Retunes are a handshake: the next is sent only once the reader has
	// seen the last one's marker, so a lost marker can mislabel at most
	// one dwell instead of shifting every band from then on.
	pending atomic.Bool
	target  atomic.Int32 // band the last retune went to
}

// silence is u8 IQ zero (127.5 rounds to alternating 127/128 so the DC
// level stays at zero).
var silence = func() []byte {
	b := make([]byte, 1<<16)
	for i := range b {
		b[i] = 127 + byte(i&1)
	}
	return b
}()

func pad(out func([]byte), n int) {
	for n > 0 {
		k := min(n, len(silence))
		out(silence[:k])
		n -= k
	}
}

// Run hops until ctx ends or the stream fails. The tuner must already be
// on Bands[0] with test mode off.
func (h *Hopper) Run(ctx context.Context, t Tuner) error {
	if len(h.Bands) < 2 {
		return errors.New("hop: need at least two bands")
	}
	h.mu.Lock()
	h.bandBytes = make([]int64, len(h.Bands))
	h.mu.Unlock()
	h.pending.Store(false)
	h.target.Store(0)
	errc := make(chan error, 2)
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		i := 0
		for {
			select {
			case <-cctx.Done():
				errc <- nil
				return
			case <-time.After(h.Bands[i].Dwell):
			}
			for wait := time.Now(); h.pending.Load(); {
				if time.Since(wait) > 2*time.Second {
					h.pending.Store(false) // marker lost: carry on
					break
				}
				select {
				case <-cctx.Done():
					errc <- nil
					return
				case <-time.After(5 * time.Millisecond):
				}
			}
			i = (i + 1) % len(h.Bands)
			h.target.Store(int32(i))
			h.pending.Store(true)
			if err := retune(t, h.Bands[i].Hz); err != nil {
				errc <- err
				return
			}
		}
	}()
	go func() { errc <- h.read(cctx, t) }()
	err := <-errc
	cancel()
	return err
}

func retune(t Tuner, hz int64) error {
	if err := t.SetTestMode(true); err != nil {
		return err
	}
	if err := t.SetFreq(hz); err != nil {
		return err
	}
	return t.SetTestMode(false)
}

// markerMin is how many consecutive counter bytes make a marker: real IQ
// never counts up 48 times in a row.
const markerMin = 48

func (h *Hopper) read(ctx context.Context, t Tuner) error {
	buf := make([]byte, 1<<16)
	band := 0     // band the current data belongs to
	run := 0      // consecutive +1 steps
	var prev byte // last byte
	inMark := false
	settle := int(h.Settle.Seconds()*float64(h.Rate)) * 2
	skip := 0 // bytes still to drop after a marker
	for ctx.Err() == nil {
		if err := t.Read(buf); err != nil {
			return err
		}
		// Walk the block, cutting it into data runs for the current band
		// and counter/settle runs that every band receives as silence.
		start := 0
		emit := func(end int) {
			if end <= start {
				return
			}
			h.Bands[band].Out(buf[start:end])
			for i := range h.Bands {
				if i != band {
					pad(h.Bands[i].Out, end-start)
				}
			}
			h.mu.Lock()
			h.bandBytes[band] += int64(end - start)
			h.mu.Unlock()
		}
		dead := func(n int) {
			for i := range h.Bands {
				pad(h.Bands[i].Out, n)
			}
			h.mu.Lock()
			h.deadBytes += int64(n)
			h.mu.Unlock()
		}
		for k := 0; k < len(buf); k++ {
			b := buf[k]
			if b == prev+1 {
				run++
			} else {
				run = 0
			}
			prev = b
			if skip > 0 {
				skip--
				if skip == 0 {
					dead(k + 1 - start)
					start = k + 1
				}
				continue
			}
			if !inMark && run == markerMin {
				// The marker began markerMin bytes ago; those bytes went
				// out as data only if they were before this block.
				ms := max(start, k-markerMin)
				emit(ms)
				start = ms
				inMark = true
				continue
			}
			if inMark {
				if run > 0 {
					continue
				}
				// Counter ended: the new frequency starts here.
				inMark = false
				if h.pending.Load() {
					band = int(h.target.Load())
					h.pending.Store(false)
				} else {
					h.mu.Lock()
					h.unexp++
					h.mu.Unlock()
				}
				h.mu.Lock()
				h.switches++
				h.mu.Unlock()
				if settle > 0 {
					skip = settle
					continue
				}
				dead(k - start)
				start = k
			}
		}
		if inMark || skip > 0 {
			dead(len(buf) - start)
		} else {
			emit(len(buf))
		}
		h.mu.Lock()
		h.totBytes += int64(len(buf))
		h.mu.Unlock()
	}
	return ctx.Err()
}

// Stats reports the hopping so far.
func (h *Hopper) Stats() Stats {
	h.mu.Lock()
	defer h.mu.Unlock()
	s := Stats{Switches: h.switches, Unexpected: h.unexp, BandPct: map[string]float64{}}
	if h.totBytes > 0 {
		var used int64
		for i, b := range h.bandBytes {
			used += b
			s.BandPct[h.Bands[i].Name] = 100 * float64(b) / float64(h.totBytes)
		}
		s.UsablePct = 100 * float64(used) / float64(h.totBytes)
	}
	if h.switches > 0 {
		s.SwitchMs = float64(h.deadBytes) / 2 / float64(h.Rate) * 1000 / float64(h.switches)
	}
	return s
}
