package lossless

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
)

// ErrMismatch means a round trip did not give back the original.
var ErrMismatch = errors.New("lossless: round trip mismatch")

// SameStream reads both readers to the end and fails unless they hold
// exactly the same bytes.
func SameStream(a, b io.Reader) error {
	ba, bb := bufio.NewReaderSize(a, 1<<20), bufio.NewReaderSize(b, 1<<20)
	x, y := make([]byte, 1<<16), make([]byte, 1<<16)
	var off int64
	for {
		n, ea := io.ReadFull(ba, x)
		m, eb := io.ReadFull(bb, y[:n])
		if m != n || !bytes.Equal(x[:n], y[:m]) {
			return fmt.Errorf("%w at byte %d", ErrMismatch, off+int64(firstDiff(x[:n], y[:m])))
		}
		off += int64(n)
		endA := ea == io.EOF || ea == io.ErrUnexpectedEOF
		if ea != nil && !endA {
			return ea
		}
		if eb != nil && eb != io.EOF && eb != io.ErrUnexpectedEOF {
			return eb
		}
		if endA {
			// a ended: b must end too
			if _, err := bb.ReadByte(); err != io.EOF {
				return fmt.Errorf("%w: decoded copy is longer than the original (%d bytes)", ErrMismatch, off)
			}
			return nil
		}
	}
}

func firstDiff(a, b []byte) int {
	for i := range min(len(a), len(b)) {
		if a[i] != b[i] {
			return i
		}
	}
	return min(len(a), len(b))
}

// SameFile compares the file at path with r, byte for byte.
func SameFile(path string, r io.Reader) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return SameStream(f, r)
}

// VerifyZstd decodes the zstd file z and compares it with original.
func VerifyZstd(original, z string) error {
	f, err := os.Open(z)
	if err != nil {
		return err
	}
	defer f.Close()
	r, err := NewReader(bufio.NewReaderSize(f, 1<<20)) // by content: candidates aren't named .zst yet
	if err != nil {
		return err
	}
	defer r.Close()
	if err := SameFile(original, r); err != nil {
		return err
	}
	// The seek table must agree too, or Range reads would be wrong.
	s, err := OpenSeekable(z)
	if err != nil {
		return err
	}
	defer s.Close()
	fi, err := os.Stat(original)
	if err != nil {
		return err
	}
	if s.Size() != fi.Size() {
		return fmt.Errorf("%w: seek table says %d bytes, original is %d", ErrMismatch, s.Size(), fi.Size())
	}
	return nil
}
