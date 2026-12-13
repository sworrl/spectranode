package main

import (
	"bufio"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sworrl/spectranode/internal/dsp"
	"github.com/sworrl/spectranode/internal/orbit"
	"github.com/sworrl/spectranode/internal/sstv"
)

// Doppler-tracked SSTV. rtl_fm cannot retune during a pass, so the old path
// opened a 64 kHz channel wide enough for ±10 kHz of 70 cm Doppler. Here the
// pass is recorded as raw IQ and demodulated afterwards with the channel
// steered along the predicted Doppler curve, so it can be ~16 kHz: the same
// signal with a quarter of the noise, about 6 dB more CNR.

const (
	iqAudioRate = 50_000 // baseband and audio rate (IQ rate / 5): room for a 48 kHz channel
	afcFFT      = 1024   // ≈ 49 Hz bins at the baseband rate
	afcSearchHz = 12_000 // residual error searched for, after Doppler and ppm correction
	// The dongle is tuned below the downlink so the signal and its Doppler
	// swing sit well clear of the DC spike at the centre of the IQ.
	sstvTuneOffset = 75_000
)

// sstvCentre is where rtl_sdr is tuned for a downlink at f.
func sstvCentre(f int64) int64 { return f - sstvTuneOffset }

// demodResult describes one demodulation of a recorded pass.
type demodResult struct {
	ChannelHz float64
	AFCHz     float64 // residual carrier offset removed (dongle error + TLE)
	Seconds   float64
}

// dopplerWAV demodulates iqPath (rtl_sdr u8 IQ at rate, tuned to centre,
// started at start) into an FM audio WAV (pred nil: no Doppler, for bench
// tests on terrestrial signals), steering a channelHz-wide
// channel along f0's Doppler curve plus afcHz. It returns the residual
// carrier offset measured from the spectrum of the strongest tenth of the
// pass (see spectralAFC), which is the correction for the next run.
func dopplerWAV(ctx context.Context, iqPath, wavPath string, start time.Time, pred *orbit.Predictor,
	f0, centre int64, rate int, channelHz, afcHz float64) (float64, error) {
	if rate%iqAudioRate != 0 {
		return 0, fmt.Errorf("IQ rate %d is not a multiple of %d", rate, iqAudioRate)
	}
	in, err := os.Open(iqPath)
	if err != nil {
		return 0, err
	}
	defer in.Close()
	w, err := sstv.CreateWAV(wavPath, iqAudioRate)
	if err != nil {
		return 0, err
	}
	defer w.Close()
	bw := bufio.NewWriterSize(w, 1<<16)
	defer bw.Flush()

	fs := float64(rate)
	nco := dsp.NewNCO(0, fs)
	dec := dsp.NewDecimator(rate/iqAudioRate, channelHz/2, fs, 129)
	const dev = 5000.0 // ±1.0 audio at 5 kHz deviation
	fm := dsp.NewFMDemod(iqAudioRate, dev)
	dc := dsp.NewDCBlock(30, iqAudioRate)

	chunk := rate / 10 // 100 ms
	buf := make([]byte, 2*chunk)
	var iq, base []complex64
	var audio []float32
	pcm := make([]byte, 0, 2*iqAudioRate/10)
	spec := dsp.NewSpectrum(afcFFT, "hann")
	spec.Alpha = 1
	var blocks []afcBlock
	rr, rrSec := 0.0, int64(math.MinInt64)
	for n := 0; ; n++ {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		k, rerr := io.ReadFull(in, buf)
		if k < 2 {
			break
		}
		t := start.Add(time.Duration(float64(n) * 0.1 * float64(time.Second)))
		if sec := t.Unix(); pred != nil && sec != rrSec {
			if v, err := pred.RangeRate(t); err == nil {
				rr = v
			}
			rrSec = sec
		}
		nco.SetShift(orbit.Doppler(float64(f0), rr)-float64(centre)+afcHz, fs)
		iq = dsp.U8ToIQ(buf[:k&^1], iq[:0])
		nco.Mix(iq)
		base = dec.Process(iq, base[:0])
		audio = fm.Process(base, audio[:0])
		blocks = append(blocks, blockSpectrum(spec, base))
		dc.Process(audio)
		pcm = pcm[:0]
		for _, v := range audio {
			x := math.Max(-1, math.Min(1, float64(v)*0.9))
			pcm = binary.LittleEndian.AppendUint16(pcm, uint16(int16(x*32767)))
		}
		if _, err := bw.Write(pcm); err != nil {
			return 0, err
		}
		if rerr != nil {
			break
		}
	}
	if len(blocks) == 0 {
		return 0, fmt.Errorf("%s: no IQ", iqPath)
	}
	return spectralAFC(blocks, math.Min(afcSearchHz, channelHz*0.4)), nil
}

// afcBlock is the averaged power spectrum of one 100 ms block (DC centred)
// and its power within the AFC search band.
type afcBlock struct {
	spec []float32
	pow  float64
}

func blockSpectrum(spec *dsp.Spectrum, x []complex64) afcBlock {
	n := spec.Size()
	acc := make([]float32, n)
	k := 0
	for i := 0; i+n <= len(x); i += n {
		spec.Reset()
		spec.Add(x[i : i+n])
		for j, v := range spec.Linear() {
			acc[j] += float32(v)
		}
		k++
	}
	b := afcBlock{spec: acc}
	binHz := float64(iqAudioRate) / float64(n)
	for j, v := range acc {
		if math.Abs(float64(j-n/2)*binHz) <= afcSearchHz {
			b.pow += float64(v)
		}
	}
	return b
}

// spectralAFC averages the spectra of the strongest tenth of the blocks,
// takes the noise floor from outside ±searchHz, and returns the
// power-weighted centre of everything 3 dB above it inside ±searchHz. The
// FM discriminator's mean can't do this job: noise drags it toward zero on
// a weak signal, and a neighbouring carrier drags it sideways.
func spectralAFC(blocks []afcBlock, searchHz float64) float64 {
	sort.Slice(blocks, func(i, j int) bool { return blocks[i].pow > blocks[j].pow })
	top := blocks[:max(1, len(blocks)/10)]
	n := len(top[0].spec)
	avg := make([]float64, n)
	for _, b := range top {
		for j, v := range b.spec {
			avg[j] += float64(v)
		}
	}
	binHz := float64(iqAudioRate) / float64(n)
	var outside []float64
	for j, v := range avg {
		if f := math.Abs(float64(j-n/2) * binHz); f > searchHz+2000 && f < float64(iqAudioRate)*0.4 {
			outside = append(outside, v)
		}
	}
	if len(outside) == 0 {
		return 0
	}
	sort.Float64s(outside)
	floor := outside[len(outside)/2]
	var wsum, fsum float64
	for j, v := range avg {
		f := float64(j-n/2) * binHz
		if math.Abs(f) <= searchHz && v > 2*floor {
			wsum += v - floor
			fsum += (v - floor) * f
		}
	}
	if wsum == 0 {
		return 0
	}
	return fsum / wsum
}

// decodeDoppler runs the Doppler-tracked demodulator over a recorded pass
// at each configured channel width, two passes each (the second with AFC),
// and decodes the audio; it stops at the first width that yields images.
// Only one demod is kept: the one that decoded, or else the first width
// (the one the carrier check ran on). The others were only tries.
func (s *service) decodeDoppler(ctx context.Context, iq string, start time.Time, p Planned) {
	s.mu.Lock()
	pred := s.preds[p.NORAD]
	s.mu.Unlock()
	if pred == nil {
		s.log.Error("doppler decode: no orbit for", "norad", p.NORAD)
		return
	}
	base := strings.Replace(strings.TrimSuffix(iq, filepath.Ext(iq)),
		string(filepath.Separator)+"iq"+string(filepath.Separator), string(filepath.Separator)+"audio"+string(filepath.Separator), 1)
	os.MkdirAll(filepath.Dir(base), 0o755)
	// A generic dongle can be off by tens of ppm, ~12 kHz at 437 MHz: more
	// than a narrow channel can see. Measure the offset in a wide pass first.
	wide := base + "-afc.wav"
	afc, err := dopplerWAV(ctx, iq, wide, start, pred, p.FreqHz, sstvCentre(p.FreqHz), s.cfg.SSTVIQRate, 48000, 0)
	os.Remove(wide)
	if err != nil {
		s.log.Error("doppler AFC pass failed", "err", err)
		return
	}
	s.log.Info("doppler AFC", "offset_hz", math.Round(afc))
	found := 0
	var tried []string
	used := ""
	for _, ch := range s.cfg.SSTVChannels {
		wav := fmt.Sprintf("%s-%dk.wav", base, int(ch/1000))
		tried = append(tried, wav)
		t0 := time.Now()
		resid, err := dopplerWAV(ctx, iq, wav, start, pred, p.FreqHz, sstvCentre(p.FreqHz), s.cfg.SSTVIQRate, ch, afc)
		if err == nil && math.Abs(resid) > 300 {
			// Still off by more than a fraction of the channel: refine.
			_, err = dopplerWAV(ctx, iq, wav, start, pred, p.FreqHz, sstvCentre(p.FreqHz), s.cfg.SSTVIQRate, ch, afc+resid)
			afc += resid
		}
		if err != nil {
			s.log.Error("doppler demod failed", "channel_hz", ch, "err", err)
			continue
		}
		s.log.Info("doppler demod", "channel_hz", ch, "afc_hz", math.Round(afc), "took", time.Since(t0).Round(time.Second), "wav", wav)
		if used == "" {
			used = wav // the first width that demodulated
		}
		if ch == s.cfg.SSTVChannels[0] {
			if hs, _, err := quieting(wav, 0.06, 15); err == nil {
				s.log.Info("carrier heard", "windows", len(hs), "detail", fmt.Sprint(hs))
				s.updateRecording(p.Key(), func(r *Recording) { r.Heard, r.HeardChecked = hs, true })
			}
		}
		found = s.decode(wav, p)
		if found > 0 {
			used = wav
			break
		}
	}
	for _, w := range tried {
		if w != used {
			os.Remove(w)
		}
	}
	s.log.Info("doppler decode finished", "images", found, "kept", filepath.Base(used))
	if !s.cfg.KeepAudio {
		os.Remove(iq)
	}
}

func demodCmd(a []string) error {
	var v [3]float64
	for i, x := range a[2:] {
		f, err := strconv.ParseFloat(x, 64)
		if err != nil {
			return fmt.Errorf("demod: %q: %w", x, err)
		}
		v[i] = f
	}
	rate := 250_000
	if r := os.Getenv("SSTV_IQ_RATE"); r != "" {
		rate, _ = strconv.Atoi(r)
	}
	afc, err := dopplerWAV(context.Background(), a[0], a[1], time.Now(), nil, int64(v[0]), int64(v[1]), rate, 48000, 0)
	if err == nil {
		fmt.Fprintf(os.Stderr, "AFC (48 kHz pass): %.0f Hz\n", afc)
		var resid float64
		resid, err = dopplerWAV(context.Background(), a[0], a[1], time.Now(), nil, int64(v[0]), int64(v[1]), rate, v[2], afc)
		afc += resid
	}
	fmt.Fprintf(os.Stderr, "carrier offset %.0f Hz\n", afc)
	return err
}
