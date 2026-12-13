package dsp

// Allocation-free streaming filters for the live path: the same filters as
// Decimator, RealDecimator and FIR (same taps, same output), with one work
// buffer kept between calls instead of a fresh append each block.

// StreamDecimator is a complex FIR low-pass with decimation by m.
type StreamDecimator struct {
	h     []float32
	m     int
	buf   []complex64
	phase int
}

func NewStreamDecimator(m int, fc, fs float64, taps int) *StreamDecimator {
	h := LowPass(fc, fs, taps)
	return &StreamDecimator{h: h, m: m, buf: make([]complex64, len(h)-1)}
}

// Process appends the filtered, decimated output to out.
func (d *StreamDecimator) Process(in []complex64, out []complex64) []complex64 {
	d.buf = append(d.buf, in...)
	nt := len(d.h)
	i := d.phase
	for ; i+nt <= len(d.buf); i += d.m {
		var re, im float32
		for k, c := range d.h {
			v := d.buf[i+k]
			re += real(v) * c
			im += imag(v) * c
		}
		out = append(out, complex(re, im))
	}
	keep := len(d.buf) - (nt - 1)
	d.phase = max(0, i-keep)
	copy(d.buf, d.buf[keep:])
	d.buf = d.buf[:nt-1]
	return out
}

// StreamRealFIR is a real FIR, decimating by m (1 = none).
type StreamRealFIR struct {
	h     []float32
	m     int
	buf   []float32
	phase int
}

// NewStreamRealDecimator is RealDecimator's filter.
func NewStreamRealDecimator(m int, fc, fs float64, taps int) *StreamRealFIR {
	h := LowPass(fc, fs, taps)
	return &StreamRealFIR{h: h, m: m, buf: make([]float32, len(h)-1)}
}

// NewStreamBandPass is NewBandPass's filter.
func NewStreamBandPass(lo, hi, fs float64, taps int) *StreamRealFIR {
	a, b := LowPass(hi, fs, taps), LowPass(lo, fs, taps)
	h := make([]float32, len(a))
	for i := range h {
		h[i] = a[i] - b[i]
	}
	return &StreamRealFIR{h: h, m: 1, buf: make([]float32, len(h)-1)}
}

func (d *StreamRealFIR) Process(in, out []float32) []float32 {
	d.buf = append(d.buf, in...)
	nt := len(d.h)
	i := d.phase
	for ; i+nt <= len(d.buf); i += d.m {
		var acc float32
		for k, c := range d.h {
			acc += d.buf[i+k] * c
		}
		out = append(out, acc)
	}
	keep := len(d.buf) - (nt - 1)
	d.phase = max(0, i-keep)
	copy(d.buf, d.buf[keep:])
	d.buf = d.buf[:nt-1]
	return out
}
