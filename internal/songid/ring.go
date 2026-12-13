package songid

import (
	"math"
	"sync"
)

// RingSeconds is how much audio a Ring keeps: what Shazam wants.
const RingSeconds = 12

// Ring keeps the last RingSeconds of demodulated audio as 16 kHz mono
// 16-bit, which is what both fingerprinters start from (Chromaprint
// resamples it to 11025 Hz). Nothing is kept beyond the ring and nothing
// leaves the station unless an identification is asked for.
//
// Offer is cheap enough to call from the demodulator for every block: it
// averages input samples into 1/16000 s bins (integrate and dump, a crude
// low-pass that leaves the 250 Hz to 5.5 kHz the fingerprints use
// intact), or interpolates linearly when the input rate is below 16 kHz.
// A Ring is safe for concurrent use.
type Ring struct {
	mu   sync.Mutex
	buf  []int16
	pos  int // next write
	fill int

	rate  int     // input rate the converter state belongs to
	acc   float64 // sum of input samples in the current output bin
	accN  int
	phase float64 // output time minus input time, in output samples
	last  float32 // previous input sample (interpolation)
}

// NewRing makes an empty ring.
func NewRing() *Ring {
	return &Ring{buf: make([]int16, ShazamRate*RingSeconds)}
}

// Offer appends mono samples in -1..1 at rate Hz.
func (r *Ring) Offer(samples []float32, rate int) {
	if rate <= 0 || len(samples) == 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if rate != r.rate {
		r.rate, r.acc, r.accN, r.phase = rate, 0, 0, 0
	}
	switch {
	case rate == ShazamRate:
		for _, s := range samples {
			r.put(s)
		}
	case rate > ShazamRate:
		// Each input sample covers ShazamRate/rate of an output sample.
		step := float64(ShazamRate) / float64(rate)
		for _, s := range samples {
			r.acc += float64(s)
			r.accN++
			r.phase += step
			if r.phase >= 1 {
				r.phase--
				r.put(float32(r.acc / float64(r.accN)))
				r.acc, r.accN = 0, 0
			}
		}
	default:
		// Upsample: emit output points between the previous and this sample.
		step := float64(rate) / float64(ShazamRate) // input samples per output sample
		for _, s := range samples {
			for r.phase < 1 {
				r.put(r.last + float32(r.phase)*(s-r.last))
				r.phase += step
			}
			r.phase--
			r.last = s
		}
	}
}

// OfferInt16 appends mono 16-bit samples at rate Hz. At 16 kHz the
// samples are stored unchanged.
func (r *Ring) OfferInt16(samples []int16, rate int) {
	if rate == ShazamRate {
		r.mu.Lock()
		for _, s := range samples {
			r.putRaw(s)
		}
		r.mu.Unlock()
		return
	}
	f := make([]float32, len(samples))
	for i, s := range samples {
		f[i] = float32(s) / 32768
	}
	r.Offer(f, rate)
}

func (r *Ring) put(s float32) {
	v := math.Round(float64(s) * 32768)
	if v > 32767 {
		v = 32767
	} else if v < -32768 {
		v = -32768
	}
	r.putRaw(int16(v))
}

func (r *Ring) putRaw(v int16) {
	r.buf[r.pos] = v
	r.pos++
	if r.pos == len(r.buf) {
		r.pos = 0
	}
	if r.fill < len(r.buf) {
		r.fill++
	}
}

// Snapshot returns the buffered audio, oldest first, at 16 kHz.
func (r *Ring) Snapshot() []int16 {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]int16, r.fill)
	start := r.pos - r.fill
	if start < 0 {
		start += len(r.buf)
	}
	n := copy(out, r.buf[start:min(len(r.buf), start+r.fill)])
	copy(out[n:], r.buf[:r.fill-n])
	return out
}

// Seconds is how much audio is buffered.
func (r *Ring) Seconds() float64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return float64(r.fill) / ShazamRate
}

// Clear forgets the buffered audio. Call it on every retune so a match
// is never of the previous station.
func (r *Ring) Clear() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pos, r.fill = 0, 0
	r.acc, r.accN, r.phase, r.last = 0, 0, 0, 0
}
