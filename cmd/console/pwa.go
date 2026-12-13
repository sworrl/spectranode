package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"mime"
	"net/http"
)

func init() {
	// Not in Go's built-in table, and the container has no mime.types.
	_ = mime.AddExtensionType(".webmanifest", "application/manifest+json")
}

// webBuild hashes every embedded web file, so it changes whenever the console does.
func webBuild(web fs.FS) string {
	h := sha256.New()
	_ = fs.WalkDir(web, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		b, err := fs.ReadFile(web, p)
		if err != nil {
			return nil
		}
		h.Write([]byte(p))
		h.Write(b)
		return nil
	})
	return hex.EncodeToString(h.Sum(nil))[:12]
}

// swHandler serves sw.js with its cache name stamped from webBuild, never
// cached by the browser, so a deploy reaches installed copies on next load.
func swHandler(web fs.FS) http.HandlerFunc {
	src, _ := fs.ReadFile(web, "sw.js")
	body := bytes.ReplaceAll(src, []byte("__BUILD__"), []byte(webBuild(web)))
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Service-Worker-Allowed", "/")
		w.Write(body)
	}
}
