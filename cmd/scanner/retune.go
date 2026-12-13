package main

// Marked retunes. The fixed discard after a retune (two 256 KiB rtl_tcp
// transfers plus SCANNER_SETTLE: 169 ms at 2.4 MS/s) is a guess at how
// long the old frequency's samples keep arriving through USB and TCP.
// Wrapping the retune in the RTL2832U's test mode (as internal/hop does)
// puts a byte counter into the stream exactly where the retune happened:
//
//	test mode on → set frequency → test mode off
//
// so everything after the counter is on the new frequency, and the only
// guess left is the tuner's PLL lock (a few ms; VOICE_SETTLE_MARGIN).

import (
	"errors"
	"math"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/sworrl/spectranode/internal/rtltcp"
)

type retuneStat struct {
	mu        sync.Mutex
	n         int64
	fallbacks int64
	sumMs     float64
	maxMs     float64
	minMs     float64
	last      []float64
	fixedMs   float64 // what the old fixed discard would have cost at this rate
}

// retunes is per sample rate: the dead time is mostly rtl_tcp's 256 KiB
// USB transfers still in flight, so it scales with 1/rate.
var retunes = &retuneRates{m: map[int]*retuneStat{}}

type retuneRates struct {
	mu sync.Mutex
	m  map[int]*retuneStat
}

func (rr *retuneRates) at(rate int, fixedMs float64) *retuneStat {
	rr.mu.Lock()
	defer rr.mu.Unlock()
	r := rr.m[rate]
	if r == nil {
		r = &retuneStat{minMs: math.Inf(1), fixedMs: fixedMs}
		rr.m[rate] = r
	}
	return r
}

func (rr *retuneRates) snapshot() map[string]any {
	rr.mu.Lock()
	defer rr.mu.Unlock()
	out := map[string]any{}
	for rate, r := range rr.m {
		out[strconv.Itoa(rate)] = r.snapshot()
	}
	return out
}

func (r *retuneStat) add(ms float64, fell bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if fell {
		r.fallbacks++
		return
	}
	r.n++
	r.sumMs += ms
	r.maxMs = math.Max(r.maxMs, ms)
	r.minMs = math.Min(r.minMs, ms)
	r.last = append(r.last, ms)
	if len(r.last) > 200 {
		r.last = r.last[1:]
	}
}

func (r *retuneStat) snapshot() map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := map[string]any{"retunes": r.n, "fallbacks": r.fallbacks, "fixed_discard_ms": math.Round(r.fixedMs*10) / 10}
	if r.n > 0 {
		s := append([]float64(nil), r.last...)
		sort.Float64s(s)
		out["mean_dead_ms"] = math.Round(r.sumMs/float64(r.n)*10) / 10
		out["min_dead_ms"] = math.Round(r.minMs*10) / 10
		out["max_dead_ms"] = math.Round(r.maxMs*10) / 10
		out["p50_dead_ms"] = math.Round(s[len(s)/2]*10) / 10
		out["p95_dead_ms"] = math.Round(s[len(s)*95/100]*10) / 10
	}
	return out
}

// retuneMarked tunes to freq and drops exactly the samples that predate
// the retune, plus the PLL margin. It returns the first good bytes it
// already read (to be used before reading more) and the dead time.
func (e *engine) retuneMarked(conn *rtltcp.Conn, freq int64) ([]byte, float64, error) {
	rate := conn.Rate()
	margin := envDur("VOICE_SETTLE_MARGIN", 3*time.Millisecond)
	if !envBool("SCANNER_MARKED_RETUNE", true) {
		if err := conn.SetFreq(freq); err != nil {
			return nil, 0, err
		}
		n := e.settleBytes(rate)
		return nil, float64(n/2) / float64(rate) * 1000, conn.Discard(n)
	}
	if err := conn.SetTestMode(true); err != nil {
		return nil, 0, err
	}
	if err := conn.SetFreq(freq); err != nil {
		return nil, 0, err
	}
	if err := conn.SetTestMode(false); err != nil {
		return nil, 0, err
	}
	stat := retunes.at(rate, float64(e.settleBytes(rate)/2)/float64(rate)*1000)
	buf := make([]byte, 32<<10)
	limit := 2 * rate // give up after 1 s of samples without a marker
	seen := 0
	run := 0
	var prev byte
	inMark := false
	for seen < limit {
		if err := conn.Read(buf); err != nil {
			return nil, 0, err
		}
		for k, b := range buf {
			if b == prev+1 {
				run++
			} else {
				run = 0
			}
			prev = b
			if !inMark && run >= 48 { // real IQ never counts up 48 times in a row
				inMark = true
				continue
			}
			if inMark && run == 0 {
				// Counter ended at seen+k: the new frequency starts here.
				skip := int(margin.Seconds()*float64(rate)) * 2
				if k%2 == 1 { // the stream started I/Q-aligned; stay aligned
					skip++
				}
				deadBytes := seen + k + skip
				ms := float64(deadBytes/2) / float64(rate) * 1000
				rest := buf[k:]
				stat.add(ms, false)
				if skip >= len(rest) {
					return nil, ms, conn.Discard(skip - len(rest))
				}
				out := append([]byte(nil), rest[skip:]...)
				return out, ms, nil
			}
		}
		seen += len(buf)
	}
	stat.add(0, true)
	return nil, float64(seen/2) / float64(rate) * 1000, errors.New("no test-mode marker after a retune")
}

// readAfter fills raw, starting with the bytes retuneMarked already had.
func readAfter(conn *rtltcp.Conn, raw, have []byte) ([]byte, error) {
	n := copy(raw, have)
	if n < len(raw) {
		if err := conn.Read(raw[n:]); err != nil {
			return nil, err
		}
	}
	return have[n:], nil
}
