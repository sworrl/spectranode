package asr

import (
	"math"

	"github.com/sworrl/spectranode/internal/dsp"
)

// Prep is what is done to a clip's audio before whisper sees it. The
// stored clip is never changed.
type Prep struct {
	// DeemphUS is the FM de-emphasis time constant in µs (0 = none). Land
	// mobile, amateur and NOAA transmitters pre-emphasise voice at
	// 6 dB/octave from about 200–300 Hz (TIA-603; the Nautel NWR
	// transmitter spec gives 200 Hz–5 kHz), which is a 530–750 µs
	// network; the scanner's NFM path doesn't undo it.
	DeemphUS float64
	// HighPassHz removes CTCSS tones and hum below the voice band (0 = off).
	HighPassHz float64
	// Enhance runs log-MMSE noise reduction (dsp.LogMMSE).
	Enhance bool
}

// Apply returns the processed audio, peak-normalised to −3 dBFS.
func (p Prep) Apply(x []float32, rate int) []float32 {
	y := append([]float32(nil), x...)
	fs := float64(rate)
	if p.DeemphUS > 0 {
		d := dsp.NewDeemphasis(p.DeemphUS*1e-6, fs)
		d.Process(y)
	}
	if p.HighPassHz > 0 {
		dsp.NewHighPass2(p.HighPassHz, fs).Process(y)
		dsp.NewHighPass2(p.HighPassHz, fs).Process(y) // 4th order
	}
	if p.Enhance {
		y = dsp.DefaultLogMMSE().Process(y)
	}
	var pk float64
	for _, v := range y {
		pk = math.Max(pk, math.Abs(float64(v)))
	}
	if pk > 0 {
		g := float32(0.708 / pk)
		for i := range y {
			y[i] *= g
		}
	}
	return y
}

// Zero reports whether Apply would change nothing but the level.
func (p Prep) Zero() bool { return p.DeemphUS == 0 && p.HighPassHz == 0 && !p.Enhance }
