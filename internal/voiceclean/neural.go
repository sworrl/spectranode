package voiceclean

// Neural noise suppression, as external FOSS binaries (like whisper.cpp):
//
//   - DeepFilterNet 3 (Schröter et al. 2023, "DeepFilterNet: perceptually
//     motivated real-time speech enhancement", Interspeech;
//     arXiv:2305.08227; MIT/Apache-2.0): `deep-filter`, the project's
//     static Rust binary with the DFN3 model built in, 48 kHz WAV in/out.
//     -a limits the attenuation (dB), which keeps some of the noise.
//   - RNNoise (Valin 2018, "A hybrid DSP/deep learning approach to
//     real-time full-band speech enhancement", MMSP; arXiv:1709.08243; BSD):
//     `rnnoise_demo`, raw s16le 48 kHz mono in and out.
//
// Both run at 48 kHz; the clips are 16 kHz, so audio goes up and back down
// by 3 (windowed-sinc). Paths come from VOICECLEAN_DFN / VOICECLEAN_RNNOISE.

import (
	"context"
	"encoding/binary"
	"errors"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

// Up3 / Down3 change 16 ↔ 48 kHz with a ±24-tap Blackman sinc at 7.6 kHz.
func Up3(x []float32) []float32 {
	z := make([]float32, 3*len(x))
	for i, v := range x {
		z[3*i] = 3 * v
	}
	return firLP(z, 7_600.0/48_000)
}

func Down3(x []float32) []float32 {
	y := firLP(x, 7_600.0/48_000)
	out := make([]float32, len(y)/3)
	for i := range out {
		out[i] = y[3*i]
	}
	return out
}

// firLP is a zero-phase windowed-sinc low-pass, fc in cycles per sample.
func firLP(x []float32, fc float64) []float32 {
	const half = 72
	h := make([]float64, 2*half+1)
	var sum float64
	for i := range h {
		d := float64(i - half)
		s := 2 * fc
		if d != 0 {
			s = math.Sin(2*math.Pi*fc*d) / (math.Pi * d)
		}
		w := 0.42 + 0.5*math.Cos(math.Pi*d/half) + 0.08*math.Cos(2*math.Pi*d/half)
		h[i] = s * w
		sum += h[i]
	}
	out := make([]float32, len(x))
	for n := range x {
		var acc float64
		for k := -half; k <= half; k++ {
			if j := n + k; j >= 0 && j < len(x) {
				acc += float64(x[j]) * h[k+half]
			}
		}
		out[n] = float32(acc / sum)
	}
	return out
}

// DeepFilter runs DeepFilterNet 3 on 16 kHz audio, attenuation limited to
// attenDB (0 = the binary's default, no limit).
func DeepFilter(ctx context.Context, x []float32, attenDB float64) ([]float32, error) {
	bin := os.Getenv("VOICECLEAN_DFN")
	if bin == "" {
		return nil, errors.New("VOICECLEAN_DFN not set")
	}
	dir, err := os.MkdirTemp("", "dfn")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	in := filepath.Join(dir, "in.wav")
	if err := os.WriteFile(in, EncodeWAV(Up3(x), 48_000), 0o644); err != nil {
		return nil, err
	}
	args := []string{"-D", "-o", filepath.Join(dir, "out")}
	if attenDB > 0 {
		args = append(args, "-a", ftoa(attenDB))
	}
	args = append(args, in)
	if err := runNice(ctx, bin, args, nil, nil); err != nil {
		return nil, err
	}
	y, _, err := ReadWAV(filepath.Join(dir, "out", "in.wav"))
	if err != nil {
		return nil, err
	}
	return fit(Down3(y), len(x)), nil
}

// RNNoise runs rnnoise_demo on 16 kHz audio.
func RNNoise(ctx context.Context, x []float32) ([]float32, error) {
	bin := os.Getenv("VOICECLEAN_RNNOISE")
	if bin == "" {
		return nil, errors.New("VOICECLEAN_RNNOISE not set")
	}
	dir, err := os.MkdirTemp("", "rnn")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	u := Up3(x)
	raw := make([]byte, 2*len(u))
	for i, v := range u {
		f := math.Max(-1, math.Min(1, float64(v)))
		binary.LittleEndian.PutUint16(raw[2*i:], uint16(int16(f*32767)))
	}
	in, out := filepath.Join(dir, "in.raw"), filepath.Join(dir, "out.raw")
	if err := os.WriteFile(in, raw, 0o644); err != nil {
		return nil, err
	}
	if err := runNice(ctx, bin, []string{in, out}, nil, nil); err != nil {
		return nil, err
	}
	b, err := os.ReadFile(out)
	if err != nil {
		return nil, err
	}
	y := make([]float32, len(b)/2)
	for i := range y {
		y[i] = float32(int16(binary.LittleEndian.Uint16(b[2*i:]))) / 32768
	}
	return fit(Down3(y), len(x)), nil
}

func runNice(ctx context.Context, bin string, args []string, _, _ any) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "nice", append([]string{"-n", "19", bin}, args...)...)
	cmd.Env = append(os.Environ(), "RAYON_NUM_THREADS=1", "OMP_NUM_THREADS=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		return errors.New(bin + ": " + err.Error() + ": " + string(out[:min(len(out), 300)]))
	}
	return nil
}

func fit(y []float32, n int) []float32 {
	if len(y) >= n {
		return y[:n]
	}
	return append(y, make([]float32, n-len(y))...)
}

func ftoa(v float64) string {
	b := []byte{}
	iv := int(math.Round(v))
	if iv == 0 {
		return "0"
	}
	for iv > 0 {
		b = append([]byte{byte('0' + iv%10)}, b...)
		iv /= 10
	}
	return string(b)
}
