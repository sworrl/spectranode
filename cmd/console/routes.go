package main

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"github.com/sworrl/spectranode/internal/env"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/sworrl/spectranode/internal/bus"
	"github.com/sworrl/spectranode/internal/lossless"
	"github.com/sworrl/spectranode/internal/trip"
)

//go:embed web
var webFS embed.FS

// JS8 calling frequencies (USB dial, Hz) offered in the UI.
var js8Bands = []struct {
	Band   string `json:"band"`
	FreqHz int64  `json:"freq_hz"`
}{
	{"80m", 3_578_000}, {"40m", 7_078_000}, {"30m", 10_130_000}, {"20m", 14_078_000},
	{"17m", 18_104_000}, {"15m", 21_078_000}, {"12m", 24_922_000}, {"10m", 28_078_000},
}

func routes(cfg config, st *store, arc *archive, b *bus.Bus, trk *tracker, photos *photoService, tsvc *trackService, ptr *pointerSvc, tp *trip.Service, lk *linkSvc) http.Handler {
	mux := http.NewServeMux()
	web, _ := fs.Sub(webFS, "web")
	mux.Handle("GET /", http.FileServerFS(web))
	mux.HandleFunc("GET /sw.js", swHandler(web)) // PWA (see pwa.go)
	if fi, err := os.Stat(cfg.GuideDir); err == nil && fi.IsDir() {
		mux.Handle("GET /guide/", http.StripPrefix("/guide/", http.FileServer(http.Dir(cfg.GuideDir))))
	}
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok\n")) })

	// Base maps through the local tile cache (see tiles.go).
	tc := newTileCache(cfg.DataDir)
	mux.HandleFunc("GET /tiles/{id}/{z}/{x}/{y}", tc.serve)
	// Precache the base layers around the station (TILE_PRECACHE="" turns it off).
	tileLayers := strings.Split(env.String("TILE_PRECACHE", "esri_dark,esri_dark_ref,esri_topo,esri_imagery,esri_places"), ",")
	tc.apiRoutes(mux, context.Background(), tileLayers, slog.Default())
	if len(tileLayers) > 0 && tileLayers[0] != "" && (cfg.StationLat != 0 || cfg.StationLon != 0) {
		go tc.precacheLoop(context.Background(), func() (float64, float64, bool) { return cfg.StationLat, cfg.StationLon, true }, tileLayers, slog.Default())
	}
	mux.HandleFunc("GET /api/map/sources", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, mapSources()) })
	// atlas, the LAN map server (atlas.go): /atlas/* proxy, status, POI push.
	atlasRoutes(mux, cfg.DataDir, cfg.StationLat, cfg.StationLon, slog.Default())

	mux.HandleFunc("GET /api/config", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"links": cfg.Links, "js8_bands": js8Bands})
	})
	mux.HandleFunc("GET /api/state", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, st.snapshot()) })
	mux.HandleFunc("GET /api/js8", func(w http.ResponseWriter, r *http.Request) {
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		if limit <= 0 || limit > js8Keep {
			limit = 500
		}
		msgs, spots := st.js8History(limit, 24*time.Hour)
		writeJSON(w, map[string]any{"messages": msgs, "spots": spots})
	})
	mux.HandleFunc("GET /api/events", func(w http.ResponseWriter, r *http.Request) { sse(w, r, st) })

	// ISS
	mux.HandleFunc("GET /api/iss/images", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, arc.list()) })
	// PNG or lossless WebP as stored; a .png link finds the WebP (lossless.go).
	mux.Handle("GET /images/", http.StripPrefix("/images/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !safeName.MatchString(r.URL.Path) {
			http.NotFound(w, r)
			return
		}
		p, ok := lossless.FindImage(arc.dir, r.URL.Path)
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "public, max-age=86400")
		lossless.ServeImage(w, r, p)
	})))
	losslessRoutes(mux, cfg)
	mux.HandleFunc("GET /api/iss/track", func(w http.ResponseWriter, r *http.Request) {
		proxyJSON(w, r, cfg.ISSURL+"/api/track?"+r.URL.RawQuery)
	})
	mux.HandleFunc("GET /api/iss/passes", func(w http.ResponseWriter, r *http.Request) {
		proxyJSON(w, r, cfg.ISSURL+"/api/passes")
	})
	mux.HandleFunc("POST /api/iss/enable", func(w http.ResponseWriter, r *http.Request) {
		v, err := strconv.ParseBool(r.URL.Query().Get("on"))
		if err != nil {
			http.Error(w, "on=true|false", http.StatusBadRequest)
			return
		}
		// Retained so the node re-reads the choice after a restart.
		b.Publish(cfg.Prefix+"/iss/cmd/enable", true, []byte(strconv.FormatBool(v)))
		writeJSON(w, map[string]bool{"enabled": v})
	})

	// Satellites: read-only proxy to sat-tracker (positions, tracks, passes).
	mux.HandleFunc("GET /api/sats", func(w http.ResponseWriter, r *http.Request) {
		proxyJSON(w, r, cfg.SatsURL+"/api/sats")
	})
	mux.HandleFunc("GET /api/sats/", func(w http.ResponseWriter, r *http.Request) {
		proxyJSON(w, r, cfg.SatsURL+r.URL.Path+"?"+r.URL.RawQuery)
	})
	mux.HandleFunc("GET /api/passes", func(w http.ResponseWriter, r *http.Request) {
		proxyJSON(w, r, cfg.SatsURL+"/api/passes?"+r.URL.RawQuery)
	})
	mux.HandleFunc("GET /api/sky/observer", func(w http.ResponseWriter, r *http.Request) {
		proxyJSON(w, r, cfg.SatsURL+"/api/observer")
	})

	// HF receiver tuning (RX only: this only moves the SDR's dial).
	mux.HandleFunc("POST /api/hf/freq", func(w http.ResponseWriter, r *http.Request) {
		hz, err := strconv.ParseInt(r.URL.Query().Get("hz"), 10, 64)
		if err != nil || hz < 500_000 || hz > 30_000_000 {
			http.Error(w, "hz must be 500000..30000000", http.StatusBadRequest)
			return
		}
		b.Publish(cfg.Prefix+"/hf/cmd/freq", true, []byte(strconv.FormatInt(hz, 10)))
		writeJSON(w, map[string]int64{"freq_hz": hz})
	})

	// JS8 transmit: forwarded to js8-bridge, which enforces JS8_TX_ENABLED,
	// the destination allowlist and the licensed frequency ranges. The
	// outcome arrives on js8/tx/result via /api/events.
	mux.HandleFunc("POST /api/js8/tx", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			To   string `json:"to"`
			Text string `json:"text"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil || strings.TrimSpace(req.Text) == "" {
			http.Error(w, `body must be {"to":"@GROUP or CALL","text":"..."}`, http.StatusBadRequest)
			return
		}
		b.PublishJSON(cfg.Prefix+"/js8/tx", false, req)
		writeJSON(w, map[string]string{"status": "submitted"})
	})

	// Spectrum surveys run on the node's ISS dongle (iss-sstv).
	mux.HandleFunc("POST /api/survey", func(w http.ResponseWriter, r *http.Request) {
		proxy(w, r, http.MethodPost, cfg.ISSURL+"/api/survey?"+r.URL.RawQuery)
	})
	mux.HandleFunc("GET /api/survey", func(w http.ResponseWriter, r *http.Request) { proxyJSON(w, r, cfg.ISSURL+"/api/survey") })
	mux.HandleFunc("GET /api/surveys", func(w http.ResponseWriter, r *http.Request) { proxyJSON(w, r, cfg.ISSURL+"/api/surveys") })
	mux.HandleFunc("GET /api/surveys/{id}", func(w http.ResponseWriter, r *http.Request) {
		proxyJSON(w, r, cfg.ISSURL+"/api/surveys/"+url.PathEscape(r.PathValue("id")))
	})

	// Scanner, SDR pool, live spectrum (WebSocket), mapping and the
	// frequency database: passed through whole, methods and upgrades included.
	mux.HandleFunc("GET /api/spectrum/feed", spectrumFeed(cfg.ScannerURL))
	if sc := reverse(cfg.ScannerURL); sc != nil {
		// Methods are spelled out: a method-less pattern would conflict with "GET /".
		for _, p := range []string{"/api/sdr", "/api/sdr/", "/api/scanner/", "/api/spectrum/", "/api/mapping/", "/api/freqdb/", "/api/weather", "/api/weather/", "/api/codex", "/api/codex/", "/api/audio/", "/api/sensors", "/api/sensors/", "/api/vehicles", "/api/vehicles/"} {
			for _, m := range []string{"GET", "POST", "PUT", "DELETE"} {
				mux.Handle(m+" "+p, sc)
			}
		}
	}

	// The node's pass recorder: schedule, recordings (with heard windows),
	// targets and its own image list.
	for _, p := range []string{"schedule", "recordings", "targets", "images", "status"} {
		mux.HandleFunc("GET /api/rec/"+p, func(w http.ResponseWriter, r *http.Request) {
			proxyJSON(w, r, cfg.ISSURL+"/api/"+p+"?"+r.URL.RawQuery)
		})
	}

	// Pass recording audio (60–85 MB WAVs): proxied with Range intact so the
	// browser can seek without downloading the whole file.
	if rp := reverse(cfg.ISSURL); rp != nil {
		mux.HandleFunc("GET /api/rec/audio/{file}", func(w http.ResponseWriter, r *http.Request) {
			f := r.PathValue("file")
			if !wavName.MatchString(f) {
				http.NotFound(w, r)
				return
			}
			r2 := r.Clone(r.Context())
			r2.URL.Path, r2.URL.RawPath, r2.URL.RawQuery = "/audio/"+f, "", ""
			rp.ServeHTTP(w, r2)
		})
	}

	// The Heltec LoRa board's bridge (cmd/loranode): status, packets, mesh
	// nodes, sweeps and commands.
	if lr := reverse(cfg.LoraURL); lr != nil {
		mux.Handle("GET /api/lora/", lr)
		mux.Handle("POST /api/lora/", lr)
		mux.Handle("DELETE /api/lora/", lr)
	}

	// Disk usage tree from the node-agent (windirstat view).
	mux.HandleFunc("GET /api/disk", func(w http.ResponseWriter, r *http.Request) {
		if cfg.DiskURL == "" {
			http.Error(w, "DISK_URL not set", http.StatusNotFound)
			return
		}
		proxyJSON(w, r, cfg.DiskURL+"/api/disk?"+r.URL.RawQuery)
	})

	// The Aircraft tab's tar1090 map, customized (tar1090.go).
	tar1090Routes(mux, env.String("TAR1090_WEB_DIR", "/usr/share/spectranode/tar1090-web"), env.String("TAR1090_URL", tar1090Base(cfg.AircraftURL)))
	// Aircraft: our own receivers, enriched offline (aircraft.go).
	trk.routes(mux, filepath.Join(cfg.AircraftDB, "flags"))
	photos.routes(mux)
	// Track history, network status, settings (tracks.go).
	tsvc.routes(mux)
	// Antenna pointer and direction finding (pointer.go).
	ptr.routes(mux)
	// Trip planner: /api/trip/*, /api/hamdb/*, /api/repeaters/* (trip.go).
	if tp != nil {
		tp.Routes(mux)
	}
	// Terrain link math from the station: /api/link/* (linkmath.go).
	if lk != nil {
		lk.routes(mux)
	}
	return securityHeaders(mux)
}

var proxyClient = &http.Client{Timeout: 5 * time.Second}

var wavName = regexp.MustCompile(`^[A-Za-z0-9._-]+\.(wav|flac|wav\.zst)$`) // pass audio as stored

// reverse proxies everything under a path to base; WebSocket upgrades pass
// through (httputil handles them), so the live waterfall works via Caddy.
func reverse(base string) http.Handler {
	u, err := url.Parse(base)
	if err != nil || u.Host == "" {
		return nil
	}
	rp := httputil.NewSingleHostReverseProxy(u)
	rp.FlushInterval = -1
	rp.ErrorHandler = func(w http.ResponseWriter, _ *http.Request, err error) {
		http.Error(w, "upstream unavailable: "+err.Error(), http.StatusBadGateway)
	}
	return rp
}

func proxyJSON(w http.ResponseWriter, r *http.Request, target string) {
	proxy(w, r, http.MethodGet, target)
}

func proxy(w http.ResponseWriter, r *http.Request, method, target string) {
	if _, err := url.Parse(target); err != nil {
		http.Error(w, "bad upstream url", http.StatusInternalServerError)
		return
	}
	req, _ := http.NewRequestWithContext(r.Context(), method, target, nil)
	resp, err := proxyClient.Do(req)
	if err != nil {
		http.Error(w, "upstream unavailable: "+err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(resp.StatusCode)
	io.Copy(w, io.LimitReader(resp.Body, 16<<20))
}

func sse(w http.ResponseWriter, r *http.Request, st *store) {
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	c, cancel := st.subscribe()
	defer cancel()
	ping := time.NewTicker(20 * time.Second)
	defer ping.Stop()
	fmt.Fprint(w, "retry: 3000\n\n")
	fl.Flush()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ping.C:
			fmt.Fprint(w, ": ping\n\n")
		case e := <-c:
			b, _ := json.Marshal(e)
			fmt.Fprintf(w, "data: %s\n\n", b)
		}
		fl.Flush()
	}
}

func securityHeaders(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "same-origin")
		if !strings.HasPrefix(r.URL.Path, "/api/events") {
			w.Header().Set("X-Frame-Options", "SAMEORIGIN")
		}
		h.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(v)
}
