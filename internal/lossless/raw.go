package lossless

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/klauspost/compress/zstd"
)

// Auto picks the zstd level per file (see pickLevel).
const Auto zstd.EncoderLevel = -1

// IQLevel is the zstd level for raw IQ. Measured on the station's passes:
// klauspost's two fast levels store 8-bit IQ uncompressed (their literal
// heuristic gives up on noise), "better" gets 0.695 on Meteor at 146 MB/s,
// and "best" gains another 10% only on quiet IQ (SSTV, 0.433 to 0.393) at
// 2 MB/s. Auto measures both on a sample of each file and keeps the winner.
const IQLevel = Auto

// pickLevel compresses an 8 MB sample from the middle of path at "better"
// and "best" and returns best only when it is 3% smaller.
func pickLevel(path string) zstd.EncoderLevel {
	f, err := os.Open(path)
	if err != nil {
		return zstd.SpeedBetterCompression
	}
	defer f.Close()
	fi, _ := f.Stat()
	buf := make([]byte, 8<<20)
	off := int64(0)
	if fi != nil && fi.Size() > 3*int64(len(buf)) {
		off = fi.Size() / 2
	}
	n, _ := f.ReadAt(buf, off)
	if n < 64<<10 {
		return zstd.SpeedBestCompression
	}
	better := len(encoder(zstd.SpeedBetterCompression).EncodeAll(buf[:n], nil))
	best := len(encoder(zstd.SpeedBestCompression).EncodeAll(buf[:n], nil))
	if float64(best) < 0.97*float64(better) {
		return zstd.SpeedBestCompression
	}
	return zstd.SpeedBetterCompression
}

// CompressRaw replaces path with path.zst (seekable zstd), verified by
// decoding it and comparing every byte. A file that doesn't shrink by
// MinGain is left alone.
func CompressRaw(ctx context.Context, path string, level zstd.EncoderLevel, throttle func() error) (Result, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return Result{}, err
	}
	res := Result{Path: path, Method: "kept", Before: fi.Size(), After: fi.Size()}
	if level == Auto {
		level = pickLevel(path)
	}
	dst := path + ZstdExt
	cand := tmpName(dst + ".cand")
	defer os.Remove(cand)
	n, err := CompressFile(path, cand, level, throttle)
	if err != nil {
		return res, err
	}
	if ctx.Err() != nil {
		return res, ErrPaused
	}
	if float64(n) > (1-MinGain)*float64(fi.Size()) {
		return res, nil
	}
	if err := VerifyZstd(path, cand); err != nil {
		return res, err
	}
	// The file must not have changed while it was being compressed.
	if now, err := os.Stat(path); err != nil || now.Size() != fi.Size() || !now.ModTime().Equal(fi.ModTime()) {
		return res, fmt.Errorf("%s changed while compressing", path)
	}
	keepTimes(fi, cand)
	if err := os.Rename(cand, dst); err != nil {
		return res, err
	}
	if err := os.Remove(path); err != nil {
		return res, err
	}
	res.Path, res.Method, res.After = dst, "zstd", n
	return res, nil
}

// DecompressTo writes the original bytes of a .zst file to dst (for tools
// such as SatDump that need the raw file back).
func DecompressTo(src, dst string) error {
	r, err := OpenDecompressed(src)
	if err != nil {
		return err
	}
	defer r.Close()
	tmp := tmpName(dst)
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dst)
}

// RecompressGzip turns x.gz into x.zst: the gzip stream is decoded, the
// content compressed with zstd, and the new file decoded again and
// compared with the gzip content before x.gz is removed.
func RecompressGzip(ctx context.Context, path string, level zstd.EncoderLevel, throttle func() error) (Result, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return Result{}, err
	}
	res := Result{Path: path, Method: "kept", Before: fi.Size(), After: fi.Size()}
	gz := func() (io.ReadCloser, error) {
		f, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		zr, err := gzip.NewReader(f)
		if err != nil {
			f.Close()
			return nil, err
		}
		return readCloser{io.NopCloser(zr), f}, nil
	}
	dst := strings.TrimSuffix(path, ".gz") + ZstdExt
	cand := tmpName(dst + ".cand")
	defer os.Remove(cand)
	in, err := gz()
	if err != nil {
		return res, err
	}
	out, err := os.Create(cand)
	if err != nil {
		in.Close()
		return res, err
	}
	_, n, err := WriteSeekable(out, in, level, throttle)
	in.Close()
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return res, err
	}
	if float64(n) > (1-MinGain)*float64(fi.Size()) {
		return res, nil
	}
	a, err := gz()
	if err != nil {
		return res, err
	}
	defer a.Close()
	bf, err := os.Open(cand)
	if err != nil {
		return res, err
	}
	defer bf.Close()
	b, err := NewReader(bf)
	if err != nil {
		return res, err
	}
	defer b.Close()
	if err := SameStream(a, b); err != nil {
		return res, err
	}
	if err := syncPath(cand); err != nil {
		return res, err
	}
	keepTimes(fi, cand)
	if err := os.Rename(cand, dst); err != nil {
		return res, err
	}
	if err := os.Remove(path); err != nil {
		return res, err
	}
	res.Path, res.Method, res.After = dst, "zstd", n
	return res, nil
}

// UpdateSidecar points an image's metadata JSON at its new file name and
// records how it is stored. Unknown fields are kept as they are.
func UpdateSidecar(jsonPath, newFile string) error {
	b, err := os.ReadFile(jsonPath)
	if err != nil {
		return err
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}
	var old string
	json.Unmarshal(m["file"], &old)
	set := func(k string, v any) {
		j, _ := json.Marshal(v)
		m[k] = j
	}
	set("file", newFile)
	var u string
	if json.Unmarshal(m["url"], &u) == nil && u != "" && old != "" && strings.HasSuffix(u, old) {
		set("url", strings.TrimSuffix(u, old)+newFile)
	}
	ext := strings.TrimPrefix(strings.ToLower(newFile[strings.LastIndex(newFile, ".")+1:]), ".")
	set("format", ext)
	set("lossless", true)
	out, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	tmp := tmpName(jsonPath)
	if err := os.WriteFile(tmp, out, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, jsonPath)
}

// IQFLACExt is raw 8-bit IQ kept as FLAC (I and Q as two 8-bit channels).
const IQFLACExt = ".flac"

var iqRaw = []string{"--force-raw-format", "--endian=little", "--sign=unsigned"}

// CompressIQ keeps raw u8 IQ in its smallest verified form. FLAC, with I
// and Q as two unsigned 8-bit channels, beat every zstd and xz setting on
// the station's passes (Meteor 0.695, quiet SSTV 0.381 of the original;
// zstd's best was 0.699 and 0.372 only at 0.3 MB/s with --long). Without
// the flac tool, or when it does worse, seekable zstd is used.
func CompressIQ(ctx context.Context, path string, throttle func() error) (Result, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return Result{}, err
	}
	if !Have("flac") || fi.Size()%2 != 0 || fi.Size() == 0 {
		return CompressRaw(ctx, path, IQLevel, throttle)
	}
	res := Result{Path: path, Method: "kept", Before: fi.Size(), After: fi.Size()}
	dst := path + IQFLACExt
	cand := tmpName(dst + ".cand")
	defer os.Remove(cand)
	args := append(append([]string{"-8", "--no-padding", "-s", "-f"}, iqRaw...),
		"--channels=2", "--bps=8", "--sample-rate=96000", "-o", cand, path)
	if err := run(ctx, nil, nil, "flac", args...); err != nil {
		return CompressRaw(ctx, path, IQLevel, throttle)
	}
	if throttle != nil {
		if err := throttle(); err != nil {
			return res, err
		}
	}
	cfi, err := os.Stat(cand)
	if err != nil {
		return res, err
	}
	if float64(cfi.Size()) > (1-MinGain)*float64(fi.Size()) {
		return res, nil
	}
	r, err := decodeIQFLAC(ctx, cand)
	if err != nil {
		return res, err
	}
	err = SameFile(path, r)
	r.Close()
	if err != nil {
		return res, err
	}
	if now, err := os.Stat(path); err != nil || now.Size() != fi.Size() || !now.ModTime().Equal(fi.ModTime()) {
		return res, fmt.Errorf("%s changed while compressing", path)
	}
	if err := syncPath(cand); err != nil {
		return res, err
	}
	keepTimes(fi, cand)
	if err := os.Rename(cand, dst); err != nil {
		return res, err
	}
	if err := os.Remove(path); err != nil {
		return res, err
	}
	res.Path, res.Method, res.After = dst, "flac", cfi.Size()
	return res, nil
}

func decodeIQFLAC(ctx context.Context, p string) (io.ReadCloser, error) {
	if !Have("flac") {
		return nil, fmt.Errorf("%w: flac", ErrNoTool)
	}
	ctx, cancel := context.WithCancel(ctx)
	pr, pw := io.Pipe()
	go func() {
		pw.CloseWithError(run(ctx, nil, pw, "flac", append(append([]string{"-d", "-c", "-s"}, iqRaw...), p)...))
	}()
	return cancelCloser{pr, cancel}, nil
}

// OpenIQ returns the original bytes of IQ kept as x.cu8, x.cu8.flac or
// x.cu8.zst.
func OpenIQ(ctx context.Context, p string) (io.ReadCloser, error) {
	switch {
	case strings.HasSuffix(p, IQFLACExt):
		return decodeIQFLAC(ctx, p)
	case strings.HasSuffix(p, ZstdExt):
		return OpenDecompressed(p)
	}
	return os.Open(p)
}

// RestoreIQ writes a compressed pass's raw IQ back to dst (for SatDump or
// the demod bench command).
func RestoreIQ(ctx context.Context, src, dst string) error {
	r, err := OpenIQ(ctx, src)
	if err != nil {
		return err
	}
	defer r.Close()
	tmp := tmpName(dst)
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dst)
}
