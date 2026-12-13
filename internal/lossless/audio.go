package lossless

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
)

// Audio extensions, best first when looking a recording up by name.
const (
	FLACExt   = ".flac"
	WAVExt    = ".wav"
	WAVZstExt = ".wav.zst"
)

// AudioStem strips any of the audio extensions from name.
func AudioStem(name string) string {
	for _, e := range []string{WAVZstExt, FLACExt, WAVExt} {
		if strings.HasSuffix(name, e) {
			return strings.TrimSuffix(name, e)
		}
	}
	return name
}

// IsAudio reports whether name has one of the audio extensions.
func IsAudio(name string) bool { return AudioStem(name) != name }

// FindAudio returns the existing file for a recording named in any of its
// forms (x.wav, x.flac, x.wav.zst), preferring the exact name.
func FindAudio(dir, name string) (string, bool) {
	if !IsAudio(name) || strings.ContainsAny(name, `/\`) || strings.HasPrefix(name, ".") {
		return "", false
	}
	cands := []string{name}
	stem := AudioStem(name)
	for _, e := range []string{FLACExt, WAVZstExt, WAVExt} {
		if stem+e != name {
			cands = append(cands, stem+e)
		}
	}
	for _, c := range cands {
		p := dir + string(os.PathSeparator) + c
		if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() {
			return p, true
		}
	}
	return "", false
}

// FLACOK reports whether a WAV's header is one the flac tool turns back
// into the identical file: canonical 44-byte PCM (16-bit, ≤ 2 channels)
// with the sizes filled in and nothing after the data chunk.
func FLACOK(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return false
	}
	var h [44]byte
	if _, err := io.ReadFull(f, h[:]); err != nil {
		return false
	}
	le32 := func(b []byte) int64 { return int64(b[0]) | int64(b[1])<<8 | int64(b[2])<<16 | int64(b[3])<<24 }
	le16 := func(b []byte) int { return int(b[0]) | int(b[1])<<8 }
	data := le32(h[40:])
	return string(h[0:4]) == "RIFF" && string(h[8:16]) == "WAVEfmt " && le32(h[16:]) == 16 &&
		le16(h[20:]) == 1 && le16(h[22:]) >= 1 && le16(h[22:]) <= 2 && le16(h[34:]) == 16 &&
		string(h[36:40]) == "data" && data > 0 && data%int64(2*le16(h[22:])) == 0 &&
		44+data == fi.Size() && le32(h[4:]) == 36+data
}

// EncodeFLAC writes wav as FLAC to dst (flac -8, no padding, flac's own
// --verify) and then decodes the result and compares it with the WAV,
// byte for byte. dst is only left behind when it matches.
func EncodeFLAC(ctx context.Context, wav, dst string) (int64, error) {
	tmp := tmpName(dst)
	defer os.Remove(tmp)
	if err := run(ctx, nil, nil, "flac", "-8", "--verify", "--no-padding", "-s", "-f", "-o", tmp, wav); err != nil {
		return 0, err
	}
	if err := VerifyFLAC(ctx, wav, tmp); err != nil {
		return 0, err
	}
	fi, err := os.Stat(tmp)
	if err != nil {
		return 0, err
	}
	return fi.Size(), os.Rename(tmp, dst)
}

// VerifyFLAC decodes flacPath with the flac tool and compares the WAV it
// gives with original.
func VerifyFLAC(ctx context.Context, original, flacPath string) error {
	r, err := DecodeFLAC(ctx, flacPath)
	if err != nil {
		return err
	}
	defer r.Close()
	return SameFile(original, r)
}

// DecodeFLAC streams the WAV a FLAC file decodes to.
func DecodeFLAC(ctx context.Context, flacPath string) (io.ReadCloser, error) {
	if !Have("flac") {
		return nil, fmt.Errorf("%w: flac", ErrNoTool)
	}
	ctx, cancel := context.WithCancel(ctx)
	pr, pw := io.Pipe()
	go func() {
		pw.CloseWithError(run(ctx, nil, pw, "flac", "-d", "-c", "-s", flacPath))
	}()
	return cancelCloser{pr, cancel}, nil
}

type cancelCloser struct {
	*io.PipeReader
	cancel context.CancelFunc
}

func (c cancelCloser) Close() error {
	c.cancel()
	return c.PipeReader.Close()
}

// OpenAudio opens a recording in any of its stored forms and returns its
// original WAV bytes (for whisper, the SSTV decoder, or a download).
func OpenAudio(ctx context.Context, path string) (io.ReadCloser, error) {
	switch {
	case strings.HasSuffix(path, FLACExt):
		return DecodeFLAC(ctx, path)
	case strings.HasSuffix(path, ZstdExt):
		return OpenDecompressed(path)
	}
	return os.Open(path)
}

// Result is what one conversion did.
type Result struct {
	Path   string `json:"path"`   // the file now holding the data
	Method string `json:"method"` // flac | zstd | webp | oxipng | jpegtran | kept
	Before int64  `json:"before"`
	After  int64  `json:"after"`
	Note   string `json:"note,omitempty"`
}

// MinGain is the smallest saving worth a format change (1%).
const MinGain = 0.01

// CompressAudio replaces a finished WAV with the smaller of FLAC and
// seekable zstd, each verified by decoding it again. A WAV that neither
// shrinks by MinGain is left alone (Method "kept"). Non-canonical WAVs
// (a clip whose header was never written) go to zstd, which keeps every
// byte as it is.
func CompressAudio(ctx context.Context, wav string, throttle func() error) (Result, error) {
	fi, err := os.Stat(wav)
	if err != nil {
		return Result{}, err
	}
	res := Result{Path: wav, Method: "kept", Before: fi.Size(), After: fi.Size()}
	stem := strings.TrimSuffix(wav, WAVExt)
	best, bestSize, method := "", fi.Size(), ""
	var notes []string
	if FLACOK(wav) && Have("flac") {
		dst := tmpName(stem + FLACExt + ".cand")
		n, err := EncodeFLAC(ctx, wav, dst)
		defer os.Remove(dst)
		switch {
		case err != nil:
			notes = append(notes, "flac: "+err.Error())
		case n < bestSize:
			best, bestSize, method = dst, n, "flac"
		}
	}
	if throttle != nil {
		if err := throttle(); err != nil {
			return res, err
		}
	}
	// zstd only where FLAC did poorly: it wins on clipped FM noise only.
	if method == "" || float64(bestSize) > 0.90*float64(fi.Size()) {
		dst := tmpName(stem + WAVZstExt + ".cand")
		defer os.Remove(dst)
		n, err := CompressFile(wav, dst, pickLevel(wav), throttle)
		if err == nil {
			err = VerifyZstd(wav, dst)
		}
		switch {
		case err != nil:
			notes = append(notes, "zstd: "+err.Error())
		case n < bestSize:
			best, bestSize, method = dst, n, "zstd"
		}
	}
	res.Note = strings.Join(notes, "; ")
	if method == "" || float64(bestSize) > (1-MinGain)*float64(fi.Size()) {
		if len(notes) > 0 && method == "" {
			return res, fmt.Errorf("%s", res.Note)
		}
		return res, nil
	}
	final := stem + FLACExt
	if method == "zstd" {
		final = stem + WAVZstExt
	}
	if err := syncPath(best); err != nil {
		return res, err
	}
	if err := os.Rename(best, final); err != nil {
		return res, err
	}
	keepTimes(fi, final)
	// The original goes only now, after the verified copy is in place.
	if err := os.Remove(wav); err != nil {
		return res, err
	}
	res.Path, res.Method, res.After = final, method, bestSize
	return res, nil
}
