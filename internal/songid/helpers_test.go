package songid

import (
	"encoding/binary"
	"errors"
	"os"
	"testing"
)

// readWAV16 reads a 16-bit PCM WAV (first channel) and its rate.
func readWAV16(path string) ([]int16, int, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, 0, err
	}
	if len(b) < 12 || string(b[:4]) != "RIFF" || string(b[8:12]) != "WAVE" {
		return nil, 0, errors.New("not a WAV file")
	}
	var rate, ch, bits int
	for off := 12; off+8 <= len(b); {
		id, n := string(b[off:off+4]), int(binary.LittleEndian.Uint32(b[off+4:]))
		body := off + 8
		switch id {
		case "fmt ":
			ch = int(binary.LittleEndian.Uint16(b[body+2:]))
			rate = int(binary.LittleEndian.Uint32(b[body+4:]))
			bits = int(binary.LittleEndian.Uint16(b[body+14:]))
		case "data":
			if bits != 16 || ch < 1 {
				return nil, 0, errors.New("want 16-bit PCM")
			}
			end := min(len(b), body+n)
			out := make([]int16, 0, (end-body)/(2*ch))
			for i := body; i+1 < end; i += 2 * ch {
				out = append(out, int16(binary.LittleEndian.Uint16(b[i:])))
			}
			return out, rate, nil
		}
		off = body + n + n&1
	}
	return nil, 0, errors.New("no data chunk")
}

// writeWAV16 writes mono 16-bit PCM.
func writeWAV16(path string, pcm []int16, rate int) error {
	le := binary.LittleEndian
	b := make([]byte, 44, 44+2*len(pcm))
	copy(b, "RIFF")
	le.PutUint32(b[4:], uint32(36+2*len(pcm)))
	copy(b[8:], "WAVEfmt ")
	le.PutUint32(b[16:], 16)
	le.PutUint16(b[20:], 1)
	le.PutUint16(b[22:], 1)
	le.PutUint32(b[24:], uint32(rate))
	le.PutUint32(b[28:], uint32(2*rate))
	le.PutUint16(b[32:], 2)
	le.PutUint16(b[34:], 16)
	copy(b[36:], "data")
	le.PutUint32(b[40:], uint32(2*len(pcm)))
	for _, s := range pcm {
		b = le.AppendUint16(b, uint16(s))
	}
	return os.WriteFile(path, b, 0o644)
}

// synthMusic makes deterministic music-like audio with integer arithmetic
// only (so it is identical on every platform): a chord progression of
// harmonic-rich triangle and pulse voices, a bass line, a noise hi-hat
// and a slow amplitude envelope. The test vectors in testdata were made
// by running fpcalc and shazamio-core on exactly these samples.
func synthMusic(seconds, rate int) []int16 {
	// Note frequencies in millihertz (A3 = 220 Hz, equal temperament,
	// rounded), chords of a I-vi-IV-V style progression.
	chords := [][3]uint64{
		{261626, 329628, 391995}, // C E G
		{220000, 261626, 329628}, // A C E
		{174614, 220000, 261626}, // F A C
		{195998, 246942, 293665}, // G B D
		{293665, 369994, 440000}, // D F# A
		{164814, 207652, 246942}, // E G# B
	}
	bass := []uint64{65406, 55000, 87307, 97999, 73416, 82407}
	n := seconds * rate
	out := make([]int16, n)
	var ph [4]uint32
	lfsr := uint32(0xACE1)
	beat := rate / 2 // a chord change every half second
	for i := 0; i < n; i++ {
		c := (i / beat) % len(chords)
		pos := i % beat // position in the beat, for the envelope
		var acc int64
		for v := 0; v < 3; v++ {
			inc := uint32((chords[c][v] << 32) / uint64(rate*1000))
			ph[v] += inc
			p := int64(ph[v] >> 16) // 0..65535
			tri := p*2 - 65536
			if tri < 0 {
				tri = -tri
			}
			tri = tri*2 - 65536 // triangle -65536..65536
			pulse := int64(-20000)
			if p < 16384 {
				pulse = 20000
			}
			acc += tri/4 + pulse/3
		}
		ph[3] += uint32((bass[c] << 32) / uint64(rate*1000))
		saw := int64(ph[3]>>16) - 32768
		acc += saw
		// 16-bit Galois LFSR noise as a hi-hat on every quarter beat.
		lsb := lfsr & 1
		lfsr >>= 1
		if lsb != 0 {
			lfsr ^= 0xB400
		}
		if pos%(beat/2) < rate/50 {
			acc += int64(lfsr&0x1fff) - 0x1000
		}
		env := int64(beat-pos) + int64(beat) // decays over the beat, never to zero
		acc = acc * env / int64(2*beat) / 6
		if acc > 32767 {
			acc = 32767
		} else if acc < -32768 {
			acc = -32768
		}
		out[i] = int16(acc)
	}
	return out
}

func mustRead(t testing.TB, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
