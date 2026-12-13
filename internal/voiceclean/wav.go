package voiceclean

import (
	"encoding/binary"
	"errors"
	"math"
	"os"
)

// ReadWAV reads a 16-bit PCM WAV (mono, or the first channel) as floats in ±1.
func ReadWAV(path string) ([]float32, int, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, 0, err
	}
	return DecodeWAV(b)
}

// DecodeWAV parses a 16-bit PCM WAV.
func DecodeWAV(b []byte) ([]float32, int, error) {
	if len(b) < 44 || string(b[:4]) != "RIFF" || string(b[8:12]) != "WAVE" {
		return nil, 0, errors.New("not a WAV")
	}
	var rate, ch int
	p := 12
	for p+8 <= len(b) {
		id, sz := string(b[p:p+4]), int(binary.LittleEndian.Uint32(b[p+4:]))
		body := b[p+8:]
		if sz > len(body) {
			sz = len(body)
		}
		switch id {
		case "fmt ":
			ch = int(binary.LittleEndian.Uint16(body[2:]))
			rate = int(binary.LittleEndian.Uint32(body[4:]))
		case "data":
			if ch == 0 {
				return nil, 0, errors.New("WAV: data before fmt")
			}
			n := sz / (2 * ch)
			out := make([]float32, n)
			for i := range out {
				out[i] = float32(int16(binary.LittleEndian.Uint16(body[2*ch*i:]))) / 32768
			}
			return out, rate, nil
		}
		p += 8 + sz + sz&1
	}
	return nil, 0, errors.New("WAV: no data")
}

// EncodeWAV writes mono 16-bit PCM, soft-limiting anything past ±0.98.
func EncodeWAV(x []float32, rate int) []byte {
	n := len(x) * 2
	b := make([]byte, 44+n)
	copy(b, "RIFF")
	binary.LittleEndian.PutUint32(b[4:], uint32(36+n))
	copy(b[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(b[16:], 16)
	binary.LittleEndian.PutUint16(b[20:], 1)
	binary.LittleEndian.PutUint16(b[22:], 1)
	binary.LittleEndian.PutUint32(b[24:], uint32(rate))
	binary.LittleEndian.PutUint32(b[28:], uint32(rate*2))
	binary.LittleEndian.PutUint16(b[32:], 2)
	binary.LittleEndian.PutUint16(b[34:], 16)
	copy(b[36:], "data")
	binary.LittleEndian.PutUint32(b[40:], uint32(n))
	for i, v := range x {
		f := float64(v)
		if f > 0.98 || f < -0.98 {
			f = softLimit(f)
		}
		binary.LittleEndian.PutUint16(b[44+2*i:], uint16(int16(f*32767)))
	}
	return b
}

func softLimit(f float64) float64 {
	s := 1.0
	if f < 0 {
		s, f = -1, -f
	}
	// 0.98 + 0.02·tanh((f−0.98)/0.02): continuous, never past 1
	return s * (0.98 + 0.02*math.Tanh((f-0.98)/0.02))
}
