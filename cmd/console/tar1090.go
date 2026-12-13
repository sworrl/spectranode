package main

// The Aircraft tab's map is tar1090 (wiedehopf, GPL-2.0-or-later), served by
// the console at /tar1090/ so it shares our origin: the page can load our
// shared scripts (acclass.js, aircraftSvgs.js), our /tiles cache and post
// clicks to the console. The static files are the pinned upstream webroot
// with SpectraNode's small patch set and overlay applied at image build
// (deploy/hub/tar1090/build.sh). Data paths are passed through to the hub
// ultrafeeder untouched, so live data, history chunks, heatmaps and replay
// come from its readsb exactly as on its own page.

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// tar1090Data are the ultrafeeder paths tar1090 reads (see its nginx config).
var tar1090Data = []string{"/data/", "/chunks/", "/globe_history/", "/aircraft_sil/", "/upintheair.json"}

func tar1090Routes(mux *http.ServeMux, webDir, upstream string) {
	fi, err := os.Stat(filepath.Join(webDir, "index.html"))
	if err != nil || fi.IsDir() {
		mux.HandleFunc("GET /tar1090/", func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "tar1090 web files not installed ("+webDir+")", http.StatusNotFound)
		})
		return
	}
	if rp := reverse(upstream); rp != nil {
		for _, p := range tar1090Data {
			pattern := "GET /tar1090" + p
			mux.Handle(pattern, http.StripPrefix("/tar1090", rp))
		}
	}
	// The console's tile layers, for sn-early.js (one list, in tiles.go).
	mux.HandleFunc("GET /tar1090/spectranode/sources.js", func(w http.ResponseWriter, _ *http.Request) {
		b, _ := json.Marshal(mapSources())
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Write([]byte("window.SN_TILE_SOURCES = "))
		w.Write(b)
		w.Write([]byte(";\n"))
	})
	// The console's design tokens and skin map for the overlay's theming (tar1090_look.go).
	tar1090LookRoutes(mux)
	mux.Handle("GET /tar1090", http.RedirectHandler("tar1090/", http.StatusMovedPermanently))
	files := http.FileServer(http.Dir(webDir))
	mux.Handle("GET /tar1090/", http.StripPrefix("/tar1090", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		// Upstream ships pre-gzipped JSON under db-*/ (named .js); tell the browser.
		if strings.HasPrefix(p, "/db-") && strings.HasSuffix(p, ".js") {
			w.Header().Set("Content-Encoding", "gzip")
			w.Header().Set("Content-Type", "application/javascript")
			w.Header().Set("Cache-Control", "public, max-age=1209600")
		} else if strings.HasPrefix(p, "/libs/") || strings.HasPrefix(p, "/flags/") || strings.HasPrefix(p, "/images/") {
			w.Header().Set("Cache-Control", "public, max-age=1209600")
		} else {
			// index.html, config.js, the patched scripts and our overlay:
			// always revalidate so a console deploy shows up on next load.
			w.Header().Set("Cache-Control", "no-cache")
		}
		files.ServeHTTP(w, r)
	})))
}

// tar1090Base turns AIRCRAFT_URL (http://ultrafeeder/data/aircraft.json)
// into the ultrafeeder web root.
func tar1090Base(aircraftURL string) string {
	if i := strings.Index(aircraftURL, "/data/"); i > 0 {
		return aircraftURL[:i]
	}
	return "http://ultrafeeder"
}
