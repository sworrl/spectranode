package sstv

import (
	"io"
	"math"
)

const (
	mixHz    = 1700.0 // centre of the 1100–2300 Hz SSTV band
	cutoffHz = 1300.0 // passes ~400–3000 Hz after mixing
	trackHz  = 12000  // target rate of the frequency track
)

// FreqTrack is the instantaneous audio frequency, in Hz, sampled at Rate.
type FreqTrack struct {
	Rate float64
	Hz   []float32
}

// Demodulate streams r through a complex mixer, windowed-sinc low-pass and
// decimator, then differentiates phase to get instantaneous frequency.
// Memory is ~4 bytes per output sample (≈29 MB for a 10-minute pass),
// independent of the input rate, so it is fine on a Raspberry Pi.
func Demodulate(r *WAVReader) (*FreqTrack, error) {
	fs := float64(r.Rate)
	dec := r.Rate / trackHz
	if dec < 1 {
		dec = 1
	}
	taps := int(fs*0.003) | 1
	h := make([]float64, taps)
	mid := taps / 2
	var sum float64
	for i := range h {
		x := float64(i - mid)
		s := 2 * cutoffHz / fs
		if x != 0 {
			s = math.Sin(2*math.Pi*cutoffHz/fs*x) / (math.Pi * x)
		}
		h[i] = s * (0.54 - 0.46*math.Cos(2*math.Pi*float64(i)/float64(taps-1)))
		sum += h[i]
	}
	for i := range h {
		h[i] /= sum
	}

	// Ring buffers of mixed I/Q, doubled so the FIR reads a contiguous slice.
	bi := make([]float64, 2*taps)
	bq := make([]float64, 2*taps)
	pos := 0
	w := 2 * math.Pi * mixHz / fs
	ph := 0.0
	var n int64
	out := &FreqTrack{Rate: fs / float64(dec)}
	var pi, pq float64
	buf := make([]float32, 8192)
	for {
		k, err := r.Read(buf)
		for _, s := range buf[:k] {
			c, sn := math.Cos(ph), math.Sin(ph)
			ph += w
			if ph > 2*math.Pi {
				ph -= 2 * math.Pi
			}
			bi[pos], bi[pos+taps] = float64(s)*c, float64(s)*c
			bq[pos], bq[pos+taps] = -float64(s)*sn, -float64(s)*sn
			pos = (pos + 1) % taps
			n++
			if n%int64(dec) != 0 {
				continue
			}
			var i, q float64
			wi, wq := bi[pos:pos+taps], bq[pos:pos+taps]
			for j, hj := range h {
				i += hj * wi[j]
				q += hj * wq[j]
			}
			// Phase step between successive decimated outputs.
			d := math.Atan2(q*pi-i*pq, i*pi+q*pq)
			pi, pq = i, q
			out.Hz = append(out.Hz, float32(mixHz+d*out.Rate/(2*math.Pi)))
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	// Remove FIR group delay so index i corresponds to input time i/Rate.
	delay := mid / dec
	if delay < len(out.Hz) {
		out.Hz = out.Hz[delay:]
	}
	return out, nil
}

// at returns the mean frequency over [t0, t1) seconds, with fractional
// edges, or NaN if outside the track.
func (f *FreqTrack) mean(t0, t1 float64) float64 {
	a, b := t0*f.Rate, t1*f.Rate
	if a < 0 || b >= float64(len(f.Hz)-1) || b <= a {
		return math.NaN()
	}
	ia, ib := int(a), int(b)
	if ia == ib {
		return float64(f.Hz[ia])
	}
	sum := float64(f.Hz[ia]) * (float64(ia+1) - a)
	for i := ia + 1; i < ib; i++ {
		sum += float64(f.Hz[i])
	}
	sum += float64(f.Hz[ib]) * (b - float64(ib))
	return sum / (b - a)
}
