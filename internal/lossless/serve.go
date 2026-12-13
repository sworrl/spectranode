package lossless

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// ServeAudio answers a request for a recording stored in any form. FLAC
// goes out as audio/flac (every current browser plays it, with Range for
// seeking); a .wav.zst is decoded frame by frame from its seek table and
// goes out as the original audio/wav, Range included; a WAV as it is.
// X-Storage tells the console how the file is kept.
func ServeAudio(w http.ResponseWriter, r *http.Request, path string) {
	serveStored(w, r, path, map[string]string{FLACExt: "audio/flac", WAVExt: "audio/wav", WAVZstExt: "audio/wav"})
}

// ServeImage answers a request for an image stored as PNG, WebP or JPEG.
func ServeImage(w http.ResponseWriter, r *http.Request, path string) {
	serveStored(w, r, path, map[string]string{".png": "image/png", ".webp": "image/webp", ".jpg": "image/jpeg", ".jpeg": "image/jpeg"})
}

func serveStored(w http.ResponseWriter, r *http.Request, path string, types map[string]string) {
	f, err := os.Open(path)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		http.NotFound(w, r)
		return
	}
	name := filepath.Base(path)
	ext := strings.ToLower(filepath.Ext(name))
	if strings.HasSuffix(name, WAVZstExt) {
		ext = WAVZstExt
	}
	if ct := types[ext]; ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	w.Header().Set("X-Storage", StorageOf(name))
	if ext == ZstdExt || ext == WAVZstExt {
		s, err := newSeekable(f)
		if err != nil {
			// zstd without a seek table: stream it, no Range.
			f.Seek(0, io.SeekStart)
			zr, zerr := NewReader(f)
			if zerr != nil {
				http.Error(w, zerr.Error(), http.StatusInternalServerError)
				return
			}
			defer zr.Close()
			io.Copy(w, zr)
			return
		}
		http.ServeContent(w, r, strings.TrimSuffix(name, ZstdExt), fi.ModTime(), io.NewSectionReader(s, 0, s.Size()))
		return
	}
	http.ServeContent(w, r, name, fi.ModTime(), f)
}

// StorageOf describes how a file is kept, for the UI.
func StorageOf(name string) string {
	switch {
	case strings.HasSuffix(name, WAVZstExt):
		return "wav+zstd lossless"
	case strings.HasSuffix(name, FLACExt):
		return "flac lossless"
	case strings.HasSuffix(name, ".webp"):
		return "webp lossless"
	case strings.HasSuffix(name, ZstdExt):
		return "zstd lossless"
	case strings.HasSuffix(name, WAVExt):
		return "wav uncompressed"
	case strings.HasSuffix(name, ".png"):
		return "png lossless"
	case strings.HasSuffix(name, ".jpg"), strings.HasSuffix(name, ".jpeg"):
		return "jpeg as received"
	}
	return "as is"
}

// FindImage returns the stored file for a product named x.png or x.webp,
// whichever form exists now.
func FindImage(dir, name string) (string, bool) {
	if strings.ContainsAny(name, `/\`) || strings.HasPrefix(name, ".") {
		return "", false
	}
	ext := strings.ToLower(filepath.Ext(name))
	if ext != ".png" && ext != ".webp" {
		return "", false
	}
	stem := strings.TrimSuffix(name, filepath.Ext(name))
	for _, c := range []string{name, stem + ".webp", stem + ".png"} {
		p := filepath.Join(dir, c)
		if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() {
			return p, true
		}
	}
	return "", false
}
