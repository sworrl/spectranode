package dsp

// Resampler changes the rate of complex samples by L/M with a polyphase
// FIR (the 1090/978 hopper uses 125/144 to take 2.4 MS/s down to the
// 2.083333 MS/s that UAT decoders expect).
type Resampler struct {
	l, m  int
	tpp   int         // taps per phase
	poly  [][]float32 // poly[p][k] = h[p + k·L]·L
	hist  []complex64 // last tpp-1 inputs
	t     int         // next output position in input·L units, relative to the start of buf
	inBuf []complex64
}

// NewResampler makes an L/M resampler whose anti-alias filter passes
// fc Hz at input rate fs, with tpp taps per phase.
func NewResampler(l, m int, fc, fs float64, tpp int) *Resampler {
	h := LowPass(fc, fs*float64(l), l*tpp-1)
	poly := make([][]float32, l)
	for p := range poly {
		poly[p] = make([]float32, tpp)
		for k := 0; k < tpp; k++ {
			if i := p + k*l; i < len(h) {
				poly[p][k] = h[i] * float32(l)
			}
		}
	}
	return &Resampler{l: l, m: m, tpp: tpp, poly: poly, hist: make([]complex64, tpp-1), t: (tpp - 1) * l}
}

// Process appends the resampled output for in to out.
func (r *Resampler) Process(in, out []complex64) []complex64 {
	r.inBuf = append(append(r.inBuf[:0], r.hist...), in...)
	buf := r.inBuf
	for {
		i, p := r.t/r.l, r.t%r.l
		if i >= len(buf) {
			break
		}
		var re, im float32
		for k, c := range r.poly[p] {
			v := buf[i-k]
			re += real(v) * c
			im += imag(v) * c
		}
		out = append(out, complex(re, im))
		r.t += r.m
	}
	keep := len(buf) - (r.tpp - 1)
	r.t -= keep * r.l
	r.hist = append(r.hist[:0], buf[keep:]...)
	return out
}
