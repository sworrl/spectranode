package same

import "math"

// Synth makes SAME audio for tests and for checking the decoder against
// another one (multimon-ng): never for anything that goes on the air or
// into the alert list.

// SynthBurst is one AFSK burst: the 16-byte preamble then text, phase
// continuous, at amplitude amp.
func SynthBurst(text string, fs int, amp float64) []float32 {
	bytes := make([]byte, 0, 16+len(text))
	for i := 0; i < 16; i++ {
		bytes = append(bytes, preamble)
	}
	bytes = append(bytes, text...)
	var out []float32
	ph, t := 0.0, 0.0
	spb := float64(fs) / Baud
	edge := 0.0
	for _, b := range bytes {
		for i := 0; i < 8; i++ {
			f := SpaceHz
			if b>>i&1 == 1 {
				f = MarkHz
			}
			edge += spb
			for t < edge {
				out = append(out, float32(amp*math.Sin(ph)))
				ph += 2 * math.Pi * f / float64(fs)
				t++
			}
		}
	}
	return out
}

// SynthTone is the 1050 Hz tone for sec seconds.
func SynthTone(sec float64, fs int, amp float64) []float32 {
	n := int(sec * float64(fs))
	out := make([]float32, n)
	for i := range out {
		out[i] = float32(amp * math.Sin(2*math.Pi*ToneHz*float64(i)/float64(fs)))
	}
	return out
}

// SynthAlert is a whole alert as NWR sends it: the header three times a
// second apart, a second of quiet, the tone, voice (here: silence of
// voiceS seconds), then NNNN three times.
func SynthAlert(header string, toneS, voiceS float64, fs int, amp float64) []float32 {
	quiet := func(s float64) []float32 { return make([]float32, int(s*float64(fs))) }
	var out []float32
	out = append(out, quiet(0.5)...)
	for i := 0; i < 3; i++ {
		out = append(out, SynthBurst(header, fs, amp)...)
		out = append(out, quiet(1)...)
	}
	if toneS > 0 {
		out = append(out, SynthTone(toneS, fs, amp)...)
		out = append(out, quiet(1)...)
	}
	out = append(out, quiet(voiceS)...)
	for i := 0; i < 3; i++ {
		out = append(out, SynthBurst("NNNN", fs, amp)...)
		out = append(out, quiet(1)...)
	}
	return out
}
