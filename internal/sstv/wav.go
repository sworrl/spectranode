package sstv

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
)

// WAVReader streams 16-bit PCM samples (downmixed to mono) from a RIFF file.
type WAVReader struct {
	r        *bufio.Reader
	Rate     int
	channels int
	left     int64 // bytes remaining in the data chunk
}

// NewWAVReader parses headers up to the data chunk.
func NewWAVReader(r io.Reader) (*WAVReader, error) {
	br := bufio.NewReaderSize(r, 64<<10)
	var hdr [12]byte
	if _, err := io.ReadFull(br, hdr[:]); err != nil {
		return nil, fmt.Errorf("wav header: %w", err)
	}
	if string(hdr[0:4]) != "RIFF" || string(hdr[8:12]) != "WAVE" {
		return nil, errors.New("not a RIFF/WAVE file")
	}
	w := &WAVReader{r: br}
	gotFmt := false
	for {
		var ch [8]byte
		if _, err := io.ReadFull(br, ch[:]); err != nil {
			return nil, fmt.Errorf("wav chunk: %w", err)
		}
		id, size := string(ch[0:4]), int64(binary.LittleEndian.Uint32(ch[4:8]))
		switch id {
		case "fmt ":
			buf := make([]byte, size)
			if _, err := io.ReadFull(br, buf); err != nil {
				return nil, err
			}
			if size < 16 {
				return nil, errors.New("short fmt chunk")
			}
			format := binary.LittleEndian.Uint16(buf[0:2])
			w.channels = int(binary.LittleEndian.Uint16(buf[2:4]))
			w.Rate = int(binary.LittleEndian.Uint32(buf[4:8]))
			bits := binary.LittleEndian.Uint16(buf[14:16])
			// 0xFFFE = WAVE_FORMAT_EXTENSIBLE; we still require 16-bit PCM.
			if (format != 1 && format != 0xFFFE) || bits != 16 || w.channels < 1 {
				return nil, fmt.Errorf("unsupported wav: format %d, %d bits, %d ch (need 16-bit PCM)", format, bits, w.channels)
			}
			gotFmt = true
		case "data":
			if !gotFmt {
				return nil, errors.New("data chunk before fmt chunk")
			}
			w.left = size
			// Recorders killed mid-write leave size 0 or 0xFFFFFFFF; read to EOF.
			if size == 0 || size == 0xFFFFFFFF {
				w.left = 1<<62 - 1
			}
			return w, nil
		default:
			if _, err := br.Discard(int(size + size&1)); err != nil {
				return nil, err
			}
		}
	}
}

// Read fills dst with mono samples in [-1,1). Returns io.EOF at the end.
func (w *WAVReader) Read(dst []float32) (int, error) {
	frame := 2 * w.channels
	n := 0
	var buf [16]byte
	for n < len(dst) && w.left >= int64(frame) {
		b := buf[:frame]
		if frame > len(buf) {
			b = make([]byte, frame)
		}
		if _, err := io.ReadFull(w.r, b); err != nil {
			w.left = 0
			if n > 0 {
				return n, nil
			}
			return 0, io.EOF
		}
		w.left -= int64(frame)
		var s int32
		for c := 0; c < w.channels; c++ {
			s += int32(int16(binary.LittleEndian.Uint16(b[2*c:])))
		}
		dst[n] = float32(s) / float32(w.channels) / 32768
		n++
	}
	if n == 0 {
		return 0, io.EOF
	}
	return n, nil
}

// WAVWriter writes 16-bit mono PCM, patching sizes on Close so a file
// from a crashed recording is still readable (sizes left as 0).
type WAVWriter struct {
	f    *os.File
	bw   *bufio.Writer
	data uint32
}

func CreateWAV(path string, rate int) (*WAVWriter, error) {
	f, err := os.Create(path)
	if err != nil {
		return nil, err
	}
	w := &WAVWriter{f: f, bw: bufio.NewWriterSize(f, 64<<10)}
	h := make([]byte, 44)
	copy(h[0:], "RIFF")
	copy(h[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(h[16:], 16)
	binary.LittleEndian.PutUint16(h[20:], 1) // PCM
	binary.LittleEndian.PutUint16(h[22:], 1) // mono
	binary.LittleEndian.PutUint32(h[24:], uint32(rate))
	binary.LittleEndian.PutUint32(h[28:], uint32(rate*2))
	binary.LittleEndian.PutUint16(h[32:], 2)
	binary.LittleEndian.PutUint16(h[34:], 16)
	copy(h[36:], "data")
	if _, err := w.bw.Write(h); err != nil {
		f.Close()
		return nil, err
	}
	return w, nil
}

// Write appends raw little-endian S16 mono bytes (rtl_fm's output format).
func (w *WAVWriter) Write(p []byte) (int, error) {
	n, err := w.bw.Write(p)
	w.data += uint32(n)
	return n, err
}

func (w *WAVWriter) Close() error {
	if err := w.bw.Flush(); err != nil {
		w.f.Close()
		return err
	}
	var b [4]byte
	binary.LittleEndian.PutUint32(b[:], 36+w.data)
	if _, err := w.f.WriteAt(b[:], 4); err != nil {
		w.f.Close()
		return err
	}
	binary.LittleEndian.PutUint32(b[:], w.data)
	if _, err := w.f.WriteAt(b[:], 40); err != nil {
		w.f.Close()
		return err
	}
	return w.f.Close()
}
