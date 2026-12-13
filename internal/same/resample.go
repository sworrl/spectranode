package same

// Linear is a streaming linear-interpolation resampler, enough to hand
// our 16 kHz audio to multimon-ng, which wants 22050 Hz: the SAME tones
// sit at 1.5 to 2.1 kHz, far below where interpolation images land.
type Linear struct {
	step float64 // input samples per output sample
	pos  float64 // position of the next output sample, relative to prev
	prev float32
	have bool
}

// NewLinear resamples from → to samples per second.
func NewLinear(from, to int) *Linear { return &Linear{step: float64(from) / float64(to)} }

// Process appends the resampled block to out.
func (l *Linear) Process(in []float32, out []float32) []float32 {
	for _, x := range in {
		if !l.have {
			l.prev, l.have = x, true
			continue
		}
		// output samples between prev (0) and x (1)
		for l.pos < 1 {
			out = append(out, l.prev+(x-l.prev)*float32(l.pos))
			l.pos += l.step
		}
		l.pos--
		l.prev = x
	}
	return out
}

// S16 converts to signed 16-bit little-endian PCM.
func S16(in []float32, out []byte) []byte {
	for _, v := range in {
		if v > 1 {
			v = 1
		} else if v < -1 {
			v = -1
		}
		s := int16(v * 32767)
		out = append(out, byte(s), byte(uint16(s)>>8))
	}
	return out
}
