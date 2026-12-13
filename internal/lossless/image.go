package lossless

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"os"
	"strconv"
	"strings"
)

// PNGInfo is what a PNG holds besides pixels.
type PNGInfo struct {
	Width, Height int
	BitDepth      int
	ColorType     int
	Chunks        []string // in file order, IDAT once
}

// ReadPNGInfo parses a PNG's chunk list.
func ReadPNGInfo(path string) (PNGInfo, error) {
	f, err := os.Open(path)
	if err != nil {
		return PNGInfo{}, err
	}
	defer f.Close()
	br := bufio.NewReader(f)
	var sig [8]byte
	if _, err := io.ReadFull(br, sig[:]); err != nil || string(sig[:]) != "\x89PNG\r\n\x1a\n" {
		return PNGInfo{}, errors.New("not a PNG")
	}
	var info PNGInfo
	for {
		var h [8]byte
		if _, err := io.ReadFull(br, h[:]); err != nil {
			return info, err
		}
		n, typ := int64(binary.BigEndian.Uint32(h[:4])), string(h[4:])
		if typ == "IHDR" {
			var b [13]byte
			if _, err := io.ReadFull(br, b[:]); err != nil {
				return info, err
			}
			info.Width, info.Height = int(binary.BigEndian.Uint32(b[0:])), int(binary.BigEndian.Uint32(b[4:]))
			info.BitDepth, info.ColorType = int(b[8]), int(b[9])
			n -= 13
		}
		if _, err := br.Discard(int(n + 4)); err != nil {
			return info, err
		}
		if typ != "IDAT" || len(info.Chunks) == 0 || info.Chunks[len(info.Chunks)-1] != "IDAT" {
			info.Chunks = append(info.Chunks, typ)
		}
		if typ == "IEND" {
			return info, nil
		}
	}
}

// WebPSafe reports whether lossless WebP can hold everything in the PNG:
// 8 bits or fewer per channel and no chunk besides the image data,
// palette and transparency (gamma, ICC, text and the like would be lost).
func (i PNGInfo) WebPSafe() bool {
	if i.BitDepth > 8 || i.Width > 16383 || i.Height > 16383 {
		return false
	}
	for _, c := range i.Chunks {
		switch c {
		case "IHDR", "PLTE", "tRNS", "IDAT", "IEND":
		default:
			return false
		}
	}
	return true
}

func decodeFile(path string, dec func(io.Reader) (image.Image, error)) (image.Image, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return dec(bufio.NewReader(f))
}

// SamePixels fails unless a and b have the same bounds and every pixel is
// equal at 16 bits per channel, non-premultiplied (exact for 8- and 16-bit
// sources whatever color model each decoder picked).
func SamePixels(a, b image.Image) error {
	if a.Bounds() != b.Bounds() {
		return fmt.Errorf("%w: size %v vs %v", ErrMismatch, a.Bounds(), b.Bounds())
	}
	// Fast path: identical concrete types with comparable pixel buffers.
	switch x := a.(type) {
	case *image.YCbCr:
		if y, ok := b.(*image.YCbCr); ok && x.SubsampleRatio == y.SubsampleRatio {
			if bytes.Equal(x.Y, y.Y) && bytes.Equal(x.Cb, y.Cb) && bytes.Equal(x.Cr, y.Cr) && x.YStride == y.YStride && x.CStride == y.CStride {
				return nil
			}
		}
	case *image.Gray:
		if y, ok := b.(*image.Gray); ok && bytes.Equal(x.Pix, y.Pix) && x.Stride == y.Stride {
			return nil
		}
	case *image.CMYK:
		if y, ok := b.(*image.CMYK); ok && bytes.Equal(x.Pix, y.Pix) && x.Stride == y.Stride {
			return nil
		}
	}
	r := a.Bounds()
	m := color.NRGBA64Model
	for yy := r.Min.Y; yy < r.Max.Y; yy++ {
		for xx := r.Min.X; xx < r.Max.X; xx++ {
			if m.Convert(a.At(xx, yy)) != m.Convert(b.At(xx, yy)) {
				return fmt.Errorf("%w: pixel %d,%d", ErrMismatch, xx, yy)
			}
		}
	}
	return nil
}

// OptimizePNG re-packs a PNG in place with oxipng (all chunks kept) when
// that makes it smaller, after checking every pixel decodes the same.
func OptimizePNG(ctx context.Context, path string, level string) (Result, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return Result{}, err
	}
	res := Result{Path: path, Method: "kept", Before: fi.Size(), After: fi.Size()}
	tmp := tmpName(path)
	defer os.Remove(tmp)
	args := []string{"-q", "-t", "1", "-o", level, "--out", tmp}
	if level == "max" {
		args = append(args, "-Z")
	}
	if err := run(ctx, nil, nil, "oxipng", append(args, path)...); err != nil {
		return res, err
	}
	nfi, err := os.Stat(tmp)
	if err != nil || nfi.Size() >= fi.Size() {
		return res, nil // oxipng writes nothing smaller when it can't win
	}
	a, err := decodeFile(path, png.Decode)
	if err != nil {
		return res, nil // not a PNG Go can read: leave it
	}
	b, err := decodeFile(tmp, png.Decode)
	if err != nil {
		return res, err
	}
	if err := SamePixels(a, b); err != nil {
		return res, err
	}
	if err := replace(fi, tmp, path); err != nil {
		return res, err
	}
	res.Method, res.After = "oxipng", nfi.Size()
	return res, nil
}

// replace puts the verified tmp over path, keeping path's mode and mtime.
func replace(fi os.FileInfo, tmp, path string) error {
	if err := syncPath(tmp); err != nil {
		return err
	}
	os.Chmod(tmp, fi.Mode().Perm())
	keepTimes(fi, tmp)
	return os.Rename(tmp, path)
}

// EncodeWebP writes png as lossless WebP (cwebp -lossless -z 9 -exact, so
// colour under transparent pixels is kept too) to dst, then decodes it
// with dwebp and compares every pixel with the PNG.
func EncodeWebP(ctx context.Context, pngPath, dst string) (int64, error) {
	tmp := tmpName(dst)
	defer os.Remove(tmp)
	if err := run(ctx, nil, nil, "cwebp", "-quiet", "-lossless", "-z", "9", "-exact", "-metadata", "all", pngPath, "-o", tmp); err != nil {
		return 0, err
	}
	a, err := decodeFile(pngPath, png.Decode)
	if err != nil {
		return 0, err
	}
	var pam bytes.Buffer
	if err := run(ctx, nil, &pam, "dwebp", "-quiet", "-pam", tmp, "-o", "-"); err != nil {
		return 0, err
	}
	b, err := decodePAM(pam.Bytes())
	if err != nil {
		return 0, err
	}
	if err := SamePixels(a, b); err != nil {
		return 0, err
	}
	fi, err := os.Stat(tmp)
	if err != nil {
		return 0, err
	}
	if err := syncPath(tmp); err != nil {
		return 0, err
	}
	return fi.Size(), os.Rename(tmp, dst)
}

// decodePAM reads dwebp's P7 RGB_ALPHA output.
func decodePAM(b []byte) (image.Image, error) {
	hdrEnd := bytes.Index(b, []byte("ENDHDR\n"))
	if !bytes.HasPrefix(b, []byte("P7\n")) || hdrEnd < 0 {
		return nil, errors.New("lossless: not a PAM")
	}
	var w, h, depth int
	for _, l := range strings.Split(string(b[3:hdrEnd]), "\n") {
		f := strings.Fields(l)
		if len(f) != 2 {
			continue
		}
		v, _ := strconv.Atoi(f[1])
		switch f[0] {
		case "WIDTH":
			w = v
		case "HEIGHT":
			h = v
		case "DEPTH":
			depth = v
		}
	}
	pix := b[hdrEnd+7:]
	if depth != 4 || w <= 0 || h <= 0 || len(pix) < w*h*4 {
		return nil, fmt.Errorf("lossless: PAM %dx%dx%d with %d bytes", w, h, depth, len(pix))
	}
	return &image.NRGBA{Pix: pix[:w*h*4], Stride: w * 4, Rect: image.Rect(0, 0, w, h)}, nil
}

// CompressPNG keeps a PNG product in its smallest verified form: lossless
// WebP (only when the PNG holds nothing WebP can't carry) or the PNG
// re-packed by oxipng. It returns the path now holding the image; when
// that is a .webp, the .png is gone.
func CompressPNG(ctx context.Context, path string, allowWebP bool) (Result, error) {
	info, err := ReadPNGInfo(path)
	if err != nil {
		return Result{Path: path, Method: "kept"}, nil
	}
	opt := Result{Path: path, Method: "kept"}
	if Have("oxipng") {
		if opt, err = OptimizePNG(ctx, path, "4"); err != nil {
			return opt, err
		}
	} else if fi, err := os.Stat(path); err == nil {
		opt.Before, opt.After = fi.Size(), fi.Size()
	}
	if !allowWebP || !info.WebPSafe() || !Have("cwebp") || !Have("dwebp") {
		return opt, nil
	}
	dst := strings.TrimSuffix(path, ".png") + ".webp"
	cand := tmpName(dst + ".cand")
	defer os.Remove(cand)
	n, err := EncodeWebP(ctx, path, cand)
	if err != nil {
		return opt, nil // keep the PNG; the WebP didn't check out
	}
	if float64(n) > (1-MinGain)*float64(opt.After) {
		return opt, nil
	}
	fi, err := os.Stat(path)
	if err != nil {
		return opt, err
	}
	keepTimes(fi, cand)
	if err := os.Rename(cand, dst); err != nil {
		return opt, err
	}
	if err := os.Remove(path); err != nil {
		return opt, err
	}
	return Result{Path: dst, Method: "webp", Before: opt.Before, After: n}, nil
}

// OptimizeJPEG re-packs a JPEG's Huffman coding in place (jpegtran
// -optimize -copy all; progressive when that is smaller). The DCT
// coefficients and every marker are untouched; the decoded pixels are
// compared anyway before the file is replaced.
func OptimizeJPEG(ctx context.Context, path string) (Result, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return Result{}, err
	}
	res := Result{Path: path, Method: "kept", Before: fi.Size(), After: fi.Size()}
	orig, err := os.ReadFile(path)
	if err != nil {
		return res, err
	}
	if !bytes.HasPrefix(orig, []byte{0xff, 0xd8}) {
		return res, nil
	}
	var best []byte
	for _, extra := range [][]string{nil, {"-progressive"}} {
		var out bytes.Buffer
		args := append([]string{"-optimize", "-copy", "all"}, extra...)
		if err := run(ctx, bytes.NewReader(orig), &out, "jpegtran", args...); err != nil {
			return res, err
		}
		if out.Len() > 0 && (best == nil || out.Len() < len(best)) {
			best = append([]byte(nil), out.Bytes()...)
		}
	}
	if best == nil || len(best) >= len(orig) {
		return res, nil
	}
	a, err := jpeg.Decode(bytes.NewReader(orig))
	if err != nil {
		return res, nil // a JPEG Go can't decode (arithmetic, 12-bit): leave it
	}
	b, err := jpeg.Decode(bytes.NewReader(best))
	if err != nil {
		return res, err
	}
	if err := SamePixels(a, b); err != nil {
		return res, err
	}
	tmp := tmpName(path)
	if err := os.WriteFile(tmp, best, fi.Mode().Perm()); err != nil {
		os.Remove(tmp)
		return res, err
	}
	if err := replace(fi, tmp, path); err != nil {
		os.Remove(tmp)
		return res, err
	}
	res.Method, res.After = "jpegtran", int64(len(best))
	return res, nil
}

// OptimizeImage optimizes a cached image in place, keeping its format
// (map tiles, aircraft photos, terrain tiles): PNG by oxipng, JPEG by
// jpegtran, anything else left alone.
func OptimizeImage(ctx context.Context, path, pngLevel string) (Result, error) {
	f, err := os.Open(path)
	if err != nil {
		return Result{}, err
	}
	var magic [8]byte
	n, _ := io.ReadFull(f, magic[:])
	f.Close()
	switch {
	case n >= 8 && string(magic[:]) == "\x89PNG\r\n\x1a\n":
		return OptimizePNG(ctx, path, pngLevel)
	case n >= 2 && magic[0] == 0xff && magic[1] == 0xd8:
		return OptimizeJPEG(ctx, path)
	}
	fi, err := os.Stat(path)
	if err != nil {
		return Result{}, err
	}
	return Result{Path: path, Method: "kept", Before: fi.Size(), After: fi.Size()}, nil
}
