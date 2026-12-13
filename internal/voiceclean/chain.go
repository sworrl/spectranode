// Package voiceclean cleans up weak NFM voice clips offline: click
// removal (internal/dsp clicks.go), re-demodulation from channel IQ when
// it was kept (fmthresh.go), noise suppression (OM-LSA with IMCRA noise
// tracking, omlsa.go), de-emphasis, band-limiting and a gentle AGC, plus a
// buried-speech detector and an intelligibility measure (STOI). The
// scanner runs it at low priority on openings with poor quieting
// (cmd/scanner cleanup.go); docs/research/signal-math.md §10 has the
// measurements.
package voiceclean

import (
	"sync"

	"github.com/sworrl/spectranode/internal/dsp"
)

// The voice watch's audio chain (cmd/scanner chanwatch.go demodBlock and
// capture.go clip.write): discriminator at 32 kS/s scaled ±5 kHz = ±1,
// 3.8 kHz low-pass and decimation by 2, a 120 Hz DC block, the 300–3600 Hz
// speech band-pass, then ×0.6 into the WAV.
const (
	DiscRate  = 32_000
	AudioRate = 16_000
	DevHz     = 5_000
	clipGain  = 0.6
)

// ChainImpulse is the chain's response, at 16 kHz in WAV units, to one
// discriminator sample of value 1 at the given 32 kHz phase (0 or 1).
func ChainImpulse(phase int) []float64 {
	aud := dsp.NewRealDecimator(2, 3_800, DiscRate, 63)
	dc := dsp.NewDCBlock(120, AudioRate)
	bp := dsp.NewBandPass(300, 3_600, AudioRate, 127)
	in := make([]float32, 1024)
	in[64+phase] = 1
	a := aud.Process(in, nil)
	dc.Process(a)
	a = bp.Process(a, nil)
	out := make([]float64, len(a))
	for i, v := range a {
		out[i] = float64(v) * clipGain
	}
	return out
}

var (
	tmplOnce sync.Once
	tmpl     *dsp.ClickTemplate
)

// StationClickTemplate is one +1-cycle click as it lands in a voice-watch
// WAV: the chain's impulse response times fs/dev = 6.4.
func StationClickTemplate() *dsp.ClickTemplate {
	tmplOnce.Do(func() { tmpl = dsp.NewClickTemplate(ChainImpulse(0), DiscRate/DevHz) })
	return tmpl
}
