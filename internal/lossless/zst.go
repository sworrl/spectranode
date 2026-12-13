package lossless

import (
	"bufio"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"sync"

	"github.com/klauspost/compress/zstd"
)

// Seekable zstd: the input is cut into FrameSize pieces, each compressed as
// its own zstd frame, followed by a skippable frame holding the seek table
// (the layout of zstd's contrib/seekable_format). Any zstd decoder, the
// zstd CLI included, reads the file as one ordinary stream; ours can also
// jump to any offset by decoding a single frame, so a 70 MB .wav.zst still
// serves HTTP Range requests.

// FrameSize is the uncompressed size of each zstd frame.
const FrameSize = 4 << 20

const (
	skippableMagic = 0x184D2A5E
	seekableMagic  = 0x8F92EAB1
	footerSize     = 9
)

// ZstdExt is the suffix added to a file compressed with zstd.
const ZstdExt = ".zst"

var (
	encMu  sync.Mutex
	encs   = map[zstd.EncoderLevel]*zstd.Encoder{}
	decMu  sync.Mutex
	decOne *zstd.Decoder
)

// encoder returns a shared single-threaded encoder: EncodeAll runs on the
// calling goroutine, so the migrator's nice/ioprio thread does the work.
func encoder(level zstd.EncoderLevel) *zstd.Encoder {
	encMu.Lock()
	defer encMu.Unlock()
	if e := encs[level]; e != nil {
		return e
	}
	e, err := zstd.NewWriter(nil, zstd.WithEncoderLevel(level), zstd.WithEncoderConcurrency(1),
		zstd.WithWindowSize(FrameSize), zstd.WithEncoderCRC(true), zstd.WithZeroFrames(true))
	if err != nil {
		panic(err) // only on invalid options
	}
	encs[level] = e
	return e
}

func decoder() *zstd.Decoder {
	decMu.Lock()
	defer decMu.Unlock()
	if decOne == nil {
		d, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxWindow(1<<27), zstd.WithDecoderLowmem(true))
		if err != nil {
			panic(err)
		}
		decOne = d
	}
	return decOne
}

// Best is the strongest level klauspost/compress offers.
const Best = zstd.SpeedBestCompression

// Throttle is called after each unit of work with how long it took; a
// migrator uses it to sleep (duty cycle) and to check for pauses.
type Throttle func(worked int64) error

// WriteSeekable compresses r to w as seekable zstd and returns the bytes
// read and written. throttle may be nil.
func WriteSeekable(w io.Writer, r io.Reader, level zstd.EncoderLevel, throttle func() error) (in, out int64, err error) {
	enc := encoder(level)
	buf := make([]byte, FrameSize)
	var dst []byte
	var table []byte
	frames := uint32(0)
	for {
		n, rerr := io.ReadFull(r, buf)
		if n > 0 {
			dst = enc.EncodeAll(buf[:n], dst[:0])
			if _, err := w.Write(dst); err != nil {
				return in, out, err
			}
			in += int64(n)
			out += int64(len(dst))
			table = binary.LittleEndian.AppendUint32(table, uint32(len(dst)))
			table = binary.LittleEndian.AppendUint32(table, uint32(n))
			frames++
			if throttle != nil {
				if err := throttle(); err != nil {
					return in, out, err
				}
			}
		}
		if rerr == io.EOF || rerr == io.ErrUnexpectedEOF {
			break
		}
		if rerr != nil {
			return in, out, rerr
		}
	}
	if frames == 0 { // empty input: one empty frame keeps the file a valid zstd stream
		dst = enc.EncodeAll(nil, dst[:0])
		if _, err := w.Write(dst); err != nil {
			return in, out, err
		}
		out += int64(len(dst))
		table = binary.LittleEndian.AppendUint32(table, uint32(len(dst)))
		table = binary.LittleEndian.AppendUint32(table, 0)
		frames = 1
	}
	var hdr []byte
	hdr = binary.LittleEndian.AppendUint32(hdr, skippableMagic)
	hdr = binary.LittleEndian.AppendUint32(hdr, uint32(len(table)+footerSize))
	foot := binary.LittleEndian.AppendUint32(nil, frames)
	foot = append(foot, 0) // descriptor: no per-frame checksums (frames carry their own CRC)
	foot = binary.LittleEndian.AppendUint32(foot, seekableMagic)
	for _, b := range [][]byte{hdr, table, foot} {
		if _, err := w.Write(b); err != nil {
			return in, out, err
		}
		out += int64(len(b))
	}
	return in, out, nil
}

// CompressFile writes src to dst as seekable zstd (via a temporary file
// renamed into place) and returns the compressed size.
func CompressFile(src, dst string, level zstd.EncoderLevel, throttle func() error) (int64, error) {
	in, err := os.Open(src)
	if err != nil {
		return 0, err
	}
	defer in.Close()
	tmp := tmpName(dst)
	out, err := os.Create(tmp)
	if err != nil {
		return 0, err
	}
	bw := bufio.NewWriterSize(out, 1<<20)
	_, n, err := WriteSeekable(bw, bufio.NewReaderSize(in, 1<<20), level, throttle)
	if err == nil {
		err = bw.Flush()
	}
	if err == nil {
		err = out.Sync()
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(tmp)
		return 0, err
	}
	return n, os.Rename(tmp, dst)
}

// Seekable reads a seekable zstd file at any offset. It is safe for one
// goroutine at a time (http.ServeContent's use).
type Seekable struct {
	f      *os.File
	size   int64   // uncompressed
	cOff   []int64 // compressed start of frame i
	cLen   []int64
	uOff   []int64 // uncompressed start of frame i
	cur    int     // cached frame, -1 none
	curBuf []byte
	cbuf   []byte
}

// ErrNotSeekable means the file is zstd without a seek table.
var ErrNotSeekable = errors.New("lossless: zstd file has no seek table")

// OpenSeekable opens a file written by WriteSeekable.
func OpenSeekable(path string) (*Seekable, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	s, err := newSeekable(f)
	if err != nil {
		f.Close()
		return nil, err
	}
	return s, nil
}

func newSeekable(f *os.File) (*Seekable, error) {
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if fi.Size() < footerSize+8 {
		return nil, ErrNotSeekable
	}
	var foot [footerSize]byte
	if _, err := f.ReadAt(foot[:], fi.Size()-footerSize); err != nil {
		return nil, err
	}
	if binary.LittleEndian.Uint32(foot[5:]) != seekableMagic || foot[4]&0x7c != 0 {
		return nil, ErrNotSeekable
	}
	n := int64(binary.LittleEndian.Uint32(foot[0:]))
	entry := int64(8)
	if foot[4]&0x80 != 0 {
		entry = 12
	}
	tlen := n * entry
	start := fi.Size() - footerSize - tlen - 8
	if n == 0 || start < 0 {
		return nil, ErrNotSeekable
	}
	tb := make([]byte, tlen+8)
	if _, err := f.ReadAt(tb, start); err != nil {
		return nil, err
	}
	if binary.LittleEndian.Uint32(tb[0:]) != skippableMagic || int64(binary.LittleEndian.Uint32(tb[4:])) != tlen+footerSize {
		return nil, ErrNotSeekable
	}
	s := &Seekable{f: f, cur: -1}
	var c, u int64
	for i := int64(0); i < n; i++ {
		e := tb[8+i*entry:]
		cl, ul := int64(binary.LittleEndian.Uint32(e[0:])), int64(binary.LittleEndian.Uint32(e[4:]))
		s.cOff, s.cLen, s.uOff = append(s.cOff, c), append(s.cLen, cl), append(s.uOff, u)
		c += cl
		u += ul
	}
	if c != start {
		return nil, fmt.Errorf("lossless: seek table covers %d bytes, frames end at %d", c, start)
	}
	s.size = u
	return s, nil
}

// Size is the uncompressed length.
func (s *Seekable) Size() int64 { return s.size }

// Close closes the file.
func (s *Seekable) Close() error { return s.f.Close() }

func (s *Seekable) frame(i int) ([]byte, error) {
	if i == s.cur {
		return s.curBuf, nil
	}
	if int64(cap(s.cbuf)) < s.cLen[i] {
		s.cbuf = make([]byte, s.cLen[i])
	}
	cb := s.cbuf[:s.cLen[i]]
	if _, err := s.f.ReadAt(cb, s.cOff[i]); err != nil {
		return nil, err
	}
	out, err := decoder().DecodeAll(cb, s.curBuf[:0])
	if err != nil {
		s.cur = -1
		return nil, err
	}
	want := s.size - s.uOff[i]
	if i+1 < len(s.uOff) {
		want = s.uOff[i+1] - s.uOff[i]
	}
	if int64(len(out)) != want {
		return nil, fmt.Errorf("lossless: frame %d decoded to %d bytes, table says %d", i, len(out), want)
	}
	s.cur, s.curBuf = i, out
	return out, nil
}

// ReadAt implements io.ReaderAt over the uncompressed bytes.
func (s *Seekable) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, errors.New("lossless: negative offset")
	}
	n := 0
	for n < len(p) {
		if off >= s.size {
			return n, io.EOF
		}
		i := sort.Search(len(s.uOff), func(k int) bool { return s.uOff[k] > off }) - 1
		b, err := s.frame(i)
		if err != nil {
			return n, err
		}
		c := copy(p[n:], b[off-s.uOff[i]:])
		n += c
		off += int64(c)
	}
	return n, nil
}

// NewReader returns a streaming reader of any zstd file (seekable or not).
func NewReader(r io.Reader) (io.ReadCloser, error) {
	d, err := zstd.NewReader(r, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxWindow(1<<27), zstd.WithDecoderLowmem(true))
	if err != nil {
		return nil, err
	}
	return d.IOReadCloser(), nil
}

// OpenDecompressed opens path for reading its uncompressed bytes: a plain
// file as is, a .zst file through zstd.
func OpenDecompressed(path string) (io.ReadCloser, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	if len(path) < len(ZstdExt) || path[len(path)-len(ZstdExt):] != ZstdExt {
		return f, nil
	}
	zr, err := NewReader(bufio.NewReaderSize(f, 1<<20))
	if err != nil {
		f.Close()
		return nil, err
	}
	return readCloser{zr, f}, nil
}

type readCloser struct {
	io.ReadCloser
	f *os.File
}

func (r readCloser) Close() error {
	r.ReadCloser.Close()
	return r.f.Close()
}

// EncodeBytes compresses b as one zstd frame at level (small stores).
func EncodeBytes(b []byte, level zstd.EncoderLevel) []byte {
	return encoder(level).EncodeAll(b, nil)
}

// DecodeBytes reverses EncodeBytes (or any zstd stream held in memory).
func DecodeBytes(b []byte) ([]byte, error) { return decoder().DecodeAll(b, nil) }

// IsZstd reports whether b starts with a zstd frame.
func IsZstd(b []byte) bool {
	return len(b) >= 4 && binary.LittleEndian.Uint32(b) == 0xFD2FB528
}

// NewWriter is a streaming zstd encoder (single-threaded) for stores
// written in one go.
func NewWriter(w io.Writer, level zstd.EncoderLevel) (io.WriteCloser, error) {
	return zstd.NewWriter(w, zstd.WithEncoderLevel(level), zstd.WithEncoderConcurrency(1))
}

// Decompressing reads r through gzip or zstd when it starts with either's
// magic, and as is otherwise: readers of a store keep working whichever
// way an older version wrote it.
func Decompressing(r io.Reader) (io.ReadCloser, error) {
	br := bufio.NewReaderSize(r, 1<<16)
	m, _ := br.Peek(4)
	switch {
	case len(m) >= 2 && m[0] == 0x1f && m[1] == 0x8b:
		zr, err := gzip.NewReader(br)
		if err != nil {
			return nil, err
		}
		return zr, nil
	case IsZstd(m):
		return NewReader(br)
	}
	return io.NopCloser(br), nil
}
