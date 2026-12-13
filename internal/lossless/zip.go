package lossless

import (
	"archive/zip"
	"context"
	"fmt"
	"io"
	"os"

	"github.com/klauspost/compress/zstd"
)

// Downloaded zip archives (the FCC's ULS dumps) are kept as zip files but
// with every member re-compressed by zstd (zip method 93, as WinZip and
// 7-Zip write it). On the weekly amateur dump that is about a third
// smaller than the FCC's DEFLATE. Readers open them with OpenZip.

// OpenZip opens a zip archive that may hold zstd members.
func OpenZip(path string) (*zip.ReadCloser, error) {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return nil, err
	}
	zr.RegisterDecompressor(zstd.ZipMethodWinZip, zstd.ZipDecompressor(zstd.WithDecoderConcurrency(1), zstd.WithDecoderLowmem(true)))
	return zr, nil
}

// RepackZip rewrites a zip with zstd members, checks every member decodes
// to the same bytes as the original, and replaces the file (keeping its
// mtime, which downloaders use for freshness).
func RepackZip(ctx context.Context, path string, level zstd.EncoderLevel, throttle func() error) (Result, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return Result{}, err
	}
	res := Result{Path: path, Method: "kept", Before: fi.Size(), After: fi.Size()}
	src, err := OpenZip(path)
	if err != nil {
		return res, nil // not a zip we can read: leave it
	}
	defer src.Close()
	allZstd := true
	for _, f := range src.File {
		if f.Method != zstd.ZipMethodWinZip && f.UncompressedSize64 > 0 {
			allZstd = false
		}
	}
	if allZstd {
		return res, nil
	}
	cand := tmpName(path + ".cand")
	defer os.Remove(cand)
	out, err := os.Create(cand)
	if err != nil {
		return res, err
	}
	zw := zip.NewWriter(out)
	zw.RegisterCompressor(zstd.ZipMethodWinZip, zstd.ZipCompressor(zstd.WithEncoderLevel(level), zstd.WithEncoderConcurrency(1)))
	if c := src.Comment; c != "" {
		zw.SetComment(c)
	}
	copyOne := func(f *zip.File) error {
		h := f.FileHeader
		h.Method = zstd.ZipMethodWinZip
		h.CompressedSize64, h.UncompressedSize64, h.CRC32 = 0, 0, 0
		h.Extra = dropZip64(h.Extra) // the writer adds its own when needed
		if f.FileInfo().IsDir() || f.UncompressedSize64 == 0 {
			h.Method = zip.Store
		}
		w, err := zw.CreateHeader(&h)
		if err != nil {
			return err
		}
		r, err := f.Open()
		if err != nil {
			return err
		}
		defer r.Close()
		buf := make([]byte, 4<<20)
		for {
			n, rerr := io.ReadFull(r, buf)
			if n > 0 {
				if _, err := w.Write(buf[:n]); err != nil {
					return err
				}
				if throttle != nil {
					if err := throttle(); err != nil {
						return err
					}
				}
			}
			if rerr == io.EOF || rerr == io.ErrUnexpectedEOF {
				return nil
			}
			if rerr != nil {
				return rerr
			}
		}
	}
	for _, f := range src.File {
		if err := copyOne(f); err != nil {
			zw.Close()
			out.Close()
			return res, err
		}
	}
	if err := zw.Close(); err != nil {
		out.Close()
		return res, err
	}
	if err := out.Close(); err != nil {
		return res, err
	}
	cfi, err := os.Stat(cand)
	if err != nil {
		return res, err
	}
	if float64(cfi.Size()) > (1-MinGain)*float64(fi.Size()) {
		return res, nil
	}
	// Verify: same members, same order, same bytes.
	got, err := OpenZip(cand)
	if err != nil {
		return res, err
	}
	defer got.Close()
	if len(got.File) != len(src.File) {
		return res, fmt.Errorf("%w: %d members, want %d", ErrMismatch, len(got.File), len(src.File))
	}
	for i, f := range src.File {
		g := got.File[i]
		if g.Name != f.Name || g.UncompressedSize64 != f.UncompressedSize64 || g.CRC32 != f.CRC32 {
			return res, fmt.Errorf("%w: member %s", ErrMismatch, f.Name)
		}
		a, err := f.Open()
		if err != nil {
			return res, err
		}
		b, err := g.Open()
		if err != nil {
			a.Close()
			return res, err
		}
		err = SameStream(a, b)
		a.Close()
		b.Close()
		if err != nil {
			return res, fmt.Errorf("%s: %w", f.Name, err)
		}
		if ctx.Err() != nil {
			return res, ErrPaused
		}
	}
	if now, err := os.Stat(path); err != nil || now.Size() != fi.Size() || !now.ModTime().Equal(fi.ModTime()) {
		return res, fmt.Errorf("%s changed while repacking", path)
	}
	if err := replace(fi, cand, path); err != nil {
		return res, err
	}
	res.Method, res.After = "zip+zstd", cfi.Size()
	return res, nil
}

// dropZip64 removes zip64 extended-information fields (tag 1) from a
// header's extra data, keeping every other field.
func dropZip64(extra []byte) []byte {
	var out []byte
	for len(extra) >= 4 {
		tag := int(extra[0]) | int(extra[1])<<8
		n := int(extra[2]) | int(extra[3])<<8
		if 4+n > len(extra) {
			break
		}
		if tag != 1 {
			out = append(out, extra[:4+n]...)
		}
		extra = extra[4+n:]
	}
	return out
}
