package fm

// VocalLift makes music easier for whisper to hear words in, cheaply.
//
// Lead vocals are almost always mixed to the centre, so they are in the
// mid signal (L+R)/2 and absent from the side (L−R)/2, while much of the
// band is panned and shows up in both. Per STFT bin, the mid is turned
// down by how much of it the side accounts for (a magnitude subtraction,
// floored so it never mutes a bin outright), and the result is weighted to
// the voice band (about 150 Hz – 5 kHz). In mono there is no side and
// only the band weighting applies. 512-point frames, half overlap,
// square-root Hann for analysis and synthesis so the frames add back
// exactly. It is not source separation; it lifts the voice a few dB over
// the band, which is all whisper needs to have a chance.

import (
	"math"

	"github.com/sworrl/spectranode/internal/dsp"
)

const (
	vlN   = 512
	vlHop = vlN / 2
)

// VocalLift takes interleaved stereo at AudioRate and gives mono at MonoRate.
type VocalLift struct {
	decM, decS *dsp.RealDecimator
	m16, s16   []float32
	bufM, bufS []float32
	tail       []float64 // overlap carried to the next frame
	win        []float64
	gainBand   []float64
	fft        *dsp.FFT
	fm, fs     []complex128
	tm, ts     []float32
}

// NewVocalLift makes one.
func NewVocalLift() *VocalLift {
	v := &VocalLift{decM: dsp.NewRealDecimator(2, 7_000, AudioRate, 63), decS: dsp.NewRealDecimator(2, 7_000, AudioRate, 63),
		tail: make([]float64, vlHop), win: make([]float64, vlN), gainBand: make([]float64, vlN/2+1),
		fft: dsp.NewFFT(vlN), fm: make([]complex128, vlN), fs: make([]complex128, vlN)}
	for i := range v.win {
		v.win[i] = math.Sqrt(0.5 - 0.5*math.Cos(2*math.Pi*float64(i)/vlN))
	}
	for k := range v.gainBand {
		hz := float64(k) * MonoRate / vlN
		switch {
		case hz < 100:
			v.gainBand[k] = 0.1
		case hz < 150:
			v.gainBand[k] = 0.4
		case hz <= 5000:
			v.gainBand[k] = 1
		default:
			v.gainBand[k] = 0.3
		}
	}
	return v
}

// Process consumes interleaved stereo and returns what is ready.
func (v *VocalLift) Process(st []float32) []float32 {
	v.tm, v.ts = v.tm[:0], v.ts[:0]
	for i := 0; i+1 < len(st); i += 2 {
		v.tm = append(v.tm, (st[i]+st[i+1])/2)
		v.ts = append(v.ts, (st[i]-st[i+1])/2)
	}
	v.m16 = v.decM.Process(v.tm, v.m16[:0])
	v.s16 = v.decS.Process(v.ts, v.s16[:0])
	v.bufM = append(v.bufM, v.m16...)
	v.bufS = append(v.bufS, v.s16...)
	var out []float32
	for len(v.bufM) >= vlN && len(v.bufS) >= vlN {
		out = append(out, v.frame()...)
		v.bufM = v.bufM[vlHop:]
		v.bufS = v.bufS[vlHop:]
	}
	return out
}

func (v *VocalLift) frame() []float32 {
	for i := 0; i < vlN; i++ {
		v.fm[i] = complex(float64(v.bufM[i])*v.win[i], 0)
		v.fs[i] = complex(float64(v.bufS[i])*v.win[i], 0)
	}
	v.fft.Transform(v.fm)
	v.fft.Transform(v.fs)
	for k := 0; k <= vlN/2; k++ {
		m := cmplxAbs(v.fm[k])
		g := v.gainBand[k]
		if m > 1e-9 {
			g *= math.Max(0.15, 1-cmplxAbs(v.fs[k])/m)
		}
		v.fm[k] *= complex(g, 0)
		if k > 0 && k < vlN/2 {
			v.fm[vlN-k] = complex(real(v.fm[k]), -imag(v.fm[k]))
		}
	}
	// Inverse by conjugation: ifft(X) = conj(fft(conj(X)))/N.
	for i := range v.fm {
		v.fm[i] = complex(real(v.fm[i]), -imag(v.fm[i]))
	}
	v.fft.Transform(v.fm)
	out := make([]float32, vlHop)
	for i := 0; i < vlN; i++ {
		y := real(v.fm[i]) / vlN * v.win[i]
		if i < vlHop {
			out[i] = float32(v.tail[i] + y)
		} else {
			v.tail[i-vlHop] = y
		}
	}
	return out
}

func cmplxAbs(c complex128) float64 { return math.Hypot(real(c), imag(c)) }
