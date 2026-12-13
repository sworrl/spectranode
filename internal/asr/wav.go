// Package asr is everything around the speech recognizer: the whisper.cpp
// server client, what to send it (audio prep, a domain prompt), and what to
// do with what comes back (hallucination filtering, a confidence score,
// call-sign and weather-vocabulary post-correction), plus the word error
// rate used to measure all of it. See docs/research/signal-math.md.
package asr

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
)

// DecodeWAV reads 16-bit PCM WAV (mono, or the first channel) as floats in
// −1..1 and returns the sample rate.
func DecodeWAV(b []byte) ([]float32, int, error) {
	if len(b) < 12 || string(b[:4]) != "RIFF" || string(b[8:12]) != "WAVE" {
		return nil, 0, errors.New("not a WAV file")
	}
	var rate, ch, bits int
	off := 12
	for off+8 <= len(b) {
		id, n := string(b[off:off+4]), int(binary.LittleEndian.Uint32(b[off+4:]))
		body := off + 8
		switch id {
		case "fmt ":
			if body+16 > len(b) {
				return nil, 0, errors.New("short fmt chunk")
			}
			if f := binary.LittleEndian.Uint16(b[body:]); f != 1 {
				return nil, 0, errors.New("not PCM")
			}
			ch = int(binary.LittleEndian.Uint16(b[body+2:]))
			rate = int(binary.LittleEndian.Uint32(b[body+4:]))
			bits = int(binary.LittleEndian.Uint16(b[body+14:]))
		case "data":
			if bits != 16 || ch < 1 {
				return nil, 0, errors.New("want 16-bit PCM")
			}
			end := min(len(b), body+n)
			if n == 0 || n > len(b)-body { // header never patched (live clip)
				end = len(b)
			}
			step := 2 * ch
			out := make([]float32, 0, (end-body)/step)
			for i := body; i+1 < end; i += step {
				out = append(out, float32(int16(binary.LittleEndian.Uint16(b[i:])))/32768)
			}
			return out, rate, nil
		}
		off = body + n + n%2
	}
	return nil, 0, errors.New("no data chunk")
}

// EncodeWAV writes mono 16-bit PCM, clipping at full scale.
func EncodeWAV(x []float32, rate int) []byte {
	var buf bytes.Buffer
	n := len(x) * 2
	buf.WriteString("RIFF")
	binary.Write(&buf, binary.LittleEndian, uint32(36+n))
	buf.WriteString("WAVEfmt ")
	for _, v := range []any{uint32(16), uint16(1), uint16(1), uint32(rate), uint32(rate * 2), uint16(2), uint16(16)} {
		binary.Write(&buf, binary.LittleEndian, v)
	}
	buf.WriteString("data")
	binary.Write(&buf, binary.LittleEndian, uint32(n))
	s := make([]byte, 2)
	for _, v := range x {
		f := math.Max(-1, math.Min(1, float64(v)))
		binary.LittleEndian.PutUint16(s, uint16(int16(math.Round(f*32767))))
		buf.Write(s)
	}
	return buf.Bytes()
}
