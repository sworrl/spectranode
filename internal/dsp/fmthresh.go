package dsp

// FM demodulation near and below threshold, from channel IQ (offline).
//
// The plain discriminator's output SNR collapses ("threshold") once the
// carrier-to-noise ratio in the IF bandwidth falls under ~10 dB, because
// the noise phasor starts encircling the origin and each encirclement
// adds a 2π phase step, a click (Rice 1963; clicks.go). Three classic
// remedies, all tried here:
//
//   - A narrower channel filter: CNR rises by 10·log10(B_old/B_new). The
//     filter has to pass the signal's occupied band (Carson: 2(Δf + fm));
//     a voice repeater's deviation mostly sits well under its ±5 kHz peak,
//     so a filter cut toward the signal's measured 99% bandwidth trades a
//     little distortion on the loudest syllables for fewer clicks.
//
//   - A phase-locked loop (Klapper & Frankle 1972, Phase-Locked and
//     Frequency-Feedback Systems, Academic Press, ch. 5–6; Taub & Schilling
//     §10.13): the loop only has to follow the message, so its noise
//     bandwidth is narrower than the IF's, which moves the threshold down
//     by a few dB as long as it doesn't lose lock.
//
//   - Frequency feedback, FMFB (Chaffee 1939, BSTJ 18; Enloe 1962, Proc.
//     IRE 50(1), "Decreasing the threshold in FM by frequency feedback"):
//     a VCO driven by the output follows the carrier, which compresses the
//     deviation by 1+K so a narrower filter fits inside the loop.
//
// ClicksIQ removes clicks from the discriminator output using what the IQ
// shows directly: an envelope dip with a ±1-cycle phase excursion.

import "math"

// ChannelFilter low-passes complex baseband to ±halfHz (linear phase).
func ChannelFilter(x []complex64, fs, halfHz float64, taps int) []complex64 {
	d := NewDecimator(1, halfHz, fs, taps)
	y := d.Process(x, nil)
	// remove the group delay so the output lines up with the input
	g := (taps - 1) / 2
	out := make([]complex64, len(x))
	if len(y) > g {
		copy(out, y[g:])
	}
	return out
}

// Discriminate is the quadrature discriminator, ±dev Hz = ±1.
func Discriminate(x []complex64, fs, dev float64) []float32 {
	return NewFMDemod(fs, dev).Process(x, nil)
}

// ClickStats from ClicksIQ.
type ClickStats struct {
	Clicks  int
	PerSec  float64
	Samples int // discriminator samples replaced
}

// ClicksIQ finds clicks in disc (from x) and replaces them by the median
// track of the discriminator. A click: the 1-cycle area of the residual
// (disc minus its 9-sample running median) over ±3 samples is 0.55–1.6
// cycles while the envelope dips under 0.6 of its running median.
func ClicksIQ(x []complex64, disc []float32, fs, dev float64) ([]float32, ClickStats) {
	n := len(disc)
	out := append([]float32(nil), disc...)
	if n < 64 {
		return out, ClickStats{}
	}
	med := runMedian(disc, 9)
	env := make([]float32, n)
	for i, v := range x[:n] {
		env[i] = float32(math.Hypot(float64(real(v)), float64(imag(v))))
	}
	envMed := runMedian(env, 129)
	cyc := dev / fs // disc units → cycles per sample
	var st ClickStats
	for i := 3; i < n-3; {
		r := float64(disc[i] - med[i])
		if math.Abs(r)*cyc < 0.12 || float64(env[i]) > 0.6*float64(envMed[i]) {
			i++
			continue
		}
		var area float64
		minEnv := math.Inf(1)
		for k := i - 3; k <= i+3; k++ {
			area += float64(disc[k]-med[k]) * cyc
			minEnv = math.Min(minEnv, float64(env[k]))
		}
		if a := math.Abs(area); a < 0.55 || a > 1.6 || minEnv > 0.6*float64(envMed[i]) {
			i++
			continue
		}
		for k := i - 3; k <= i+3; k++ {
			out[k] = med[k]
		}
		st.Clicks++
		st.Samples += 7
		i += 4
	}
	st.PerSec = float64(st.Clicks) / (float64(n) / fs)
	return out, st
}

// runMedian is a centred running median over w samples (w odd). For long
// windows it is evaluated every w/8 samples and held in between.
func runMedian(x []float32, w int) []float32 {
	n := len(x)
	out := make([]float32, n)
	h := w / 2
	stride := max(1, w/8)
	win := make([]float32, 0, w)
	for i := 0; i < n; i += stride {
		win = win[:0]
		for k := max(0, i-h); k <= min(n-1, i+h); k++ {
			v := x[k]
			j := len(win)
			win = append(win, v)
			for j > 0 && win[j-1] > v { // insertion sort: w is small
				win[j] = win[j-1]
				j--
			}
			win[j] = v
		}
		m := win[len(win)/2]
		for k := i; k < min(n, i+stride); k++ {
			out[k] = m
		}
	}
	return out
}

// PLLDemod is a second-order (type 2) phase-locked loop with an atan2
// phase detector; its output is the loop's frequency, ±dev Hz = ±1.
// fn is the loop's natural frequency in Hz, damping 0.707.
func PLLDemod(x []complex64, fs, dev, fn float64) []float32 {
	wn := 2 * math.Pi * fn / fs
	kp, ki := 2*0.707*wn, wn*wn
	var th, w float64
	out := make([]float32, len(x))
	scale := fs / (2 * math.Pi * dev)
	for i, v := range x {
		s, c := math.Sincos(-th)
		re := float64(real(v))*c - float64(imag(v))*s
		im := float64(real(v))*s + float64(imag(v))*c
		e := math.Atan2(im, re)
		w += ki * e
		step := w + kp*e
		th += step
		if th > math.Pi {
			th -= 2 * math.Pi
		} else if th < -math.Pi {
			th += 2 * math.Pi
		}
		out[i] = float32(step * scale)
	}
	return out
}

// FMFBDemod is a frequency-feedback demodulator: the input is mixed with
// a VCO driven by K times the (audio-filtered) output, which compresses
// the deviation by 1+K; a two-pole low-pass at ifHz inside the loop then
// sees a narrower signal; its discriminator output times 1+K is the
// message. audioHz is the in-loop audio filter (one pole).
func FMFBDemod(x []complex64, fs, dev, K, ifHz, audioHz float64) []float32 {
	a := 1 - math.Exp(-2*math.Pi*ifHz/fs)
	b := 1 - math.Exp(-2*math.Pi*audioHz/fs)
	var th, e float64
	var z1, z2, prev complex128
	out := make([]float32, len(x))
	for i, v := range x {
		s, c := math.Sincos(-th)
		z := complex(float64(real(v))*c-float64(imag(v))*s, float64(real(v))*s+float64(imag(v))*c)
		z1 += complex(a, 0) * (z - z1)
		z2 += complex(a, 0) * (z1 - z2)
		p := z2 * complex(real(prev), -imag(prev))
		prev = z2
		inst := math.Atan2(imag(p), real(p)) * fs / (2 * math.Pi) // Hz of residual
		e += b * (inst - e)
		vco := K * e
		th += 2 * math.Pi * vco / fs
		th = math.Remainder(th, 2*math.Pi)
		out[i] = float32((inst + vco) / dev) // residual plus what the VCO took out
	}
	return out
}

// OccupiedHz is the two-sided bandwidth holding frac of x's power
// (Welch average, 1024-point Hann).
func OccupiedHz(x []complex64, fs, frac float64) float64 {
	const n = 1024
	if len(x) < n {
		return 0
	}
	fft := NewFFT(n)
	w := MakeWindow(Hann, n)
	acc := make([]float64, n)
	buf := make([]complex128, n)
	for s := 0; s+n <= len(x); s += n / 2 {
		for i := 0; i < n; i++ {
			buf[i] = complex(float64(real(x[s+i]))*w[i], float64(imag(x[s+i]))*w[i])
		}
		fft.Transform(buf)
		for k := range buf {
			acc[k] += real(buf[k])*real(buf[k]) + imag(buf[k])*imag(buf[k])
		}
	}
	return occupiedTwoSided(acc, fs, frac)
}

func occupiedTwoSided(p []float64, fs, frac float64) float64 {
	n := len(p)
	var tot float64
	for _, v := range p {
		tot += v
	}
	// grow symmetrically from DC
	acc := p[0]
	for h := 1; h < n/2; h++ {
		acc += p[h] + p[n-h]
		if acc >= frac*tot {
			return 2 * float64(h) * fs / float64(n)
		}
	}
	return fs
}

// FMModulate makes unit-amplitude FM at fs from a frequency track in Hz.
func FMModulate(freqHz []float64, fs float64) []complex64 {
	out := make([]complex64, len(freqHz))
	var ph float64
	for i, f := range freqHz {
		ph += 2 * math.Pi * f / fs
		ph = math.Remainder(ph, 2*math.Pi)
		s, c := math.Sincos(ph)
		out[i] = complex(float32(c), float32(s))
	}
	return out
}
