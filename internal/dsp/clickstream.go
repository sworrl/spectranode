package dsp

// ClickStream is RemoveClicks (clicks.go) block by block, for live audio:
// the same template fit, with a delay of one template length (48 samples,
// 3 ms at 16 kHz) so a click is only fitted once all of it has arrived. No
// allocation after the first blocks of a given size.

import (
	"cmp"
	"math"
	"slices"
)

type ClickStream struct {
	ct     *ClickTemplate
	o      ClickOpts
	buf    []float64 // carried tail + new block
	m      []float64
	cand   []streamCand
	On     bool // subtract (false: pass through with the same delay)
	Clicks int  // removed since the last Reset
}

type streamCand struct {
	n int
	a float64
}

// NewClickStream with the template and options (Passes is capped at 2 live).
func NewClickStream(ct *ClickTemplate, o ClickOpts) *ClickStream {
	o.Passes = min(max(1, o.Passes), 2)
	s := &ClickStream{ct: ct, o: o, On: true}
	s.Reset()
	return s
}

// Delay is the added latency in samples.
func (s *ClickStream) Delay() int { return len(s.ct.T) }

// Reset starts a new opening (the tail is silence).
func (s *ClickStream) Reset() {
	s.buf = append(s.buf[:0], make([]float64, len(s.ct.T))...)
	s.Clicks = 0
}

// Process appends len(in) delayed, cleaned samples to out.
func (s *ClickStream) Process(in []float32, out []float32) []float32 {
	L, c := len(s.ct.T), s.ct.Center
	for _, v := range in {
		s.buf = append(s.buf, float64(v))
	}
	y := s.buf
	if s.On {
		lo, hi := c, len(y)-(L-c) // centres whose template has fully arrived
		for pass := 0; pass < s.o.Passes && hi > lo; pass++ {
			if cap(s.m) < len(y) {
				s.m = make([]float64, len(y))
			}
			m := s.m[:len(y)]
			for n := lo; n < hi; n++ {
				st := n - c
				var acc float64
				for k := 0; k < L; k++ {
					acc += y[st+k] * s.ct.T[k]
				}
				m[n] = acc / s.ct.et
			}
			s.cand = s.cand[:0]
			for n := lo + 1; n < hi-1; n++ {
				a := math.Abs(m[n])
				if a >= s.o.MinAmp && a >= math.Abs(m[n-1]) && a >= math.Abs(m[n+1]) {
					s.cand = append(s.cand, streamCand{n, a})
				}
			}
			if len(s.cand) == 0 {
				break
			}
			slices.SortFunc(s.cand, func(p, q streamCand) int { return cmp.Compare(q.a, p.a) })
			found := 0
			for _, cd := range s.cand {
				st := cd.n - c
				var xt, xd, xx float64
				for k := 0; k < L; k++ {
					v := y[st+k]
					xt += v * s.ct.T[k]
					xd += v * s.ct.D[k]
					xx += v * v
				}
				if xx <= 0 {
					continue
				}
				a, b := xt/s.ct.et, xd/math.Max(s.ct.ed, 1e-12)
				fit := (a*a*s.ct.et + b*b*s.ct.ed) / xx
				if math.Abs(a) < s.o.MinAmp || math.Abs(a) > s.o.MaxAmp || fit < s.o.MinFit {
					continue
				}
				for k := 0; k < L; k++ {
					y[st+k] -= a*s.ct.T[k] + b*s.ct.D[k]
				}
				found++
			}
			s.Clicks += found
			if found == 0 {
				break
			}
		}
	}
	n := len(y) - L // final: no later click can reach them
	for _, v := range y[:n] {
		out = append(out, float32(v))
	}
	copy(s.buf, y[n:])
	s.buf = s.buf[:L]
	return out
}
