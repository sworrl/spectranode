package voiceclean

import "github.com/sworrl/spectranode/internal/dsp"

// FromIQ demodulates a kept opening's channel IQ (cmd/scanner voiceiq.go:
// already through the live ±8 kHz filter, 32 kS/s) again through a
// ±5 kHz channel filter, into the same 16 kHz WAV units the live chain
// writes. On the real 147.330 IQ that cut the clicks from 150–200 to
// 95–135 a second with no loss of speech evidence, and in simulation it
// raised STOI by 0.02–0.04 at the CNR these clips sit at (eval_test.go);
// ±4 kHz removes more clicks but starts to clip a loud voice's deviation.
// The PLL, FM-feedback and IQ click detection did no better than the
// plain discriminator and the template click subtraction after it.
func FromIQ(iq []complex64) []float32 {
	return AudioChain(dsp.Discriminate(dsp.ChannelFilter(iq, DiscRate, IQHalfHz, 65), DiscRate, DevHz))
}

// IQHalfHz is FromIQ's channel filter half-width.
const IQHalfHz = 5_000

// Describe is the method in words, for the console.
func Describe(fromIQ bool) string {
	s := "FM clicks subtracted (each 2π phase-wrap click fitted with the receiver's own impulse response and removed), " +
		"OM-LSA noise suppression with IMCRA noise tracking (Cohen 2001/2003; −15 dB floor, so a little hiss stays rather than warble), " +
		"750 µs de-emphasis and a 300–3000 Hz voice band, played at a fixed loudness (−18 LUFS); boost lifts the speech, not the pauses"
	if fromIQ {
		s = "Demodulated again from the channel IQ through a narrower ±5 kHz filter (fewer clicks), then " + s
	}
	return s
}
