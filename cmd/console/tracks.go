package main

// Aircraft track history (internal/trackdb), network status and settings.
//
// Every position the hub's readsb decodes arrives on its JSON position
// port (one line per position, full aircraft state) and goes into the
// track store, losslessly. History is kept as long as the retention
// settings allow — forever by default.
//
// Network status: the station works without the internet (all hard data
// is from our own radios); extras like aircraft photos are fetched only
// while it is online. Online means at least two of a few well-known
// public anycast addresses accept a TCP connection on 443 (DNS on port 53
// can't be trusted here: the router intercepts it).

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sworrl/spectranode/internal/trackdb"
)

type trackService struct {
	db     *trackdb.Store
	source string // host:port of readsb --net-json-port
	log    *slog.Logger
	dir    string

	mu        sync.Mutex
	connected bool
	lines     int64
	lastLine  time.Time
	net       netStatus
	extras    extras
}

type extras struct {
	Photos   string `json:"photos"`   // off | on view | precache
	Precache bool   `json:"precache"` // fetch for everything received
}

type probe struct {
	Target string `json:"target"`
	OK     bool   `json:"ok"`
	Ms     int64  `json:"ms,omitempty"`
	Err    string `json:"error,omitempty"`
}

type netStatus struct {
	Online  bool      `json:"online"`
	Checked time.Time `json:"checked"`
	Since   time.Time `json:"since"` // when Online last changed
	Probes  []probe   `json:"probes"`
}

// Anycast resolvers of four operators; TCP 443 to them works through the
// RV's DNS interception.
var probeTargets = []string{"1.1.1.1:443", "8.8.8.8:443", "9.9.9.9:443", "208.67.222.222:443"}

func newTrackService(dir, source string, log *slog.Logger) (*trackService, error) {
	db, err := trackdb.Open(dir)
	if err != nil {
		return nil, err
	}
	t := &trackService{db: db, source: source, log: log, dir: dir, extras: extras{Photos: "on view"}}
	if b, err := os.ReadFile(filepath.Join(dir, "extras.json")); err == nil {
		json.Unmarshal(b, &t.extras)
	}
	return t, nil
}

func (t *trackService) run(ctx context.Context) {
	go t.ingest(ctx)
	go t.probeLoop(ctx)
	flush := time.NewTicker(2 * time.Second)
	defer flush.Stop()
	jan := time.NewTicker(time.Hour)
	defer jan.Stop()
	t.db.Janitor(t.logf)
	for {
		select {
		case <-ctx.Done():
			t.db.Close()
			return
		case <-flush.C:
			if err := t.db.Flush(); err != nil {
				t.log.Warn("track store flush", "err", err)
			}
		case <-jan.C:
			t.db.Janitor(t.logf)
		}
	}
}

func (t *trackService) logf(msg string, a ...any) { t.log.Info(msg, a...) }

// ingest reads the position stream, reconnecting forever.
func (t *trackService) ingest(ctx context.Context) {
	for ctx.Err() == nil {
		c, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "tcp", t.source)
		if err != nil {
			select {
			case <-ctx.Done():
				return
			case <-time.After(5 * time.Second):
			}
			continue
		}
		t.setConnected(true)
		t.log.Info("track stream connected", "source", t.source)
		go func() { <-ctx.Done(); c.Close() }()
		sc := bufio.NewScanner(c)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		for sc.Scan() {
			line := sc.Bytes()
			if len(line) < 10 {
				continue
			}
			if err := t.db.Add(line); err == nil {
				t.mu.Lock()
				t.lines++
				t.lastLine = time.Now()
				t.mu.Unlock()
			}
		}
		c.Close()
		t.setConnected(false)
		if ctx.Err() == nil {
			t.log.Warn("track stream lost; reconnecting", "err", sc.Err())
			time.Sleep(2 * time.Second)
		}
	}
}

func (t *trackService) setConnected(v bool) {
	t.mu.Lock()
	t.connected = v
	t.mu.Unlock()
}

func (t *trackService) probeLoop(ctx context.Context) {
	for {
		var ps []probe
		var wg sync.WaitGroup
		var mu sync.Mutex
		for _, tg := range probeTargets {
			wg.Add(1)
			go func(tg string) {
				defer wg.Done()
				t0 := time.Now()
				c, err := (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "tcp", tg)
				p := probe{Target: tg, OK: err == nil}
				if err == nil {
					p.Ms = time.Since(t0).Milliseconds()
					c.Close()
				} else {
					p.Err = err.Error()
				}
				mu.Lock()
				ps = append(ps, p)
				mu.Unlock()
			}(tg)
		}
		wg.Wait()
		ok := 0
		for _, p := range ps {
			if p.OK {
				ok++
			}
		}
		online := ok >= 2
		t.mu.Lock()
		if online != t.net.Online || t.net.Since.IsZero() {
			t.net.Since = time.Now()
			t.log.Info("network status", "online", online, "probes_ok", ok)
		}
		t.net.Online, t.net.Checked, t.net.Probes = online, time.Now(), ps
		t.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-time.After(30 * time.Second):
		}
	}
}

func parseTime(s string, def time.Time) time.Time {
	if s == "" {
		return def
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t
	}
	if ms, err := strconv.ParseInt(s, 10, 64); err == nil {
		return time.UnixMilli(ms)
	}
	return def
}

func (t *trackService) routes(mux *http.ServeMux) {
	// Phones report sideways overflow here (web/overflowprobe.js); logged only.
	mux.HandleFunc("POST /api/debug/overflow", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(io.LimitReader(r.Body, 8<<10))
		slog.Info("overflow report", "from", r.RemoteAddr, "report", string(b))
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /api/net", func(w http.ResponseWriter, _ *http.Request) {
		t.mu.Lock()
		ns := t.net
		t.mu.Unlock()
		if ns.Probes == nil {
			ns.Probes = []probe{}
		}
		writeJSONResp(w, ns)
	})
	mux.HandleFunc("GET /api/settings", func(w http.ResponseWriter, _ *http.Request) {
		t.mu.Lock()
		ex := t.extras
		t.mu.Unlock()
		writeJSONResp(w, map[string]any{"tracks": t.db.Settings(), "extras": ex})
	})
	mux.HandleFunc("PUT /api/settings", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Tracks *trackdb.Settings `json:"tracks"`
			Extras *extras           `json:"extras"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&in); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if in.Tracks != nil {
			if err := t.db.SetSettings(*in.Tracks); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			go t.db.Janitor(t.logf)
		}
		if in.Extras != nil {
			switch in.Extras.Photos {
			case "off", "on view", "precache":
			default:
				http.Error(w, `extras.photos must be "off", "on view" or "precache"`, http.StatusBadRequest)
				return
			}
			b, _ := json.MarshalIndent(in.Extras, "", " ")
			if err := os.WriteFile(filepath.Join(t.dir, "extras.json"), b, 0o644); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			t.mu.Lock()
			t.extras = *in.Extras
			t.mu.Unlock()
		}
		t.mu.Lock()
		ex := t.extras
		t.mu.Unlock()
		writeJSONResp(w, map[string]any{"tracks": t.db.Settings(), "extras": ex})
	})
	mux.HandleFunc("GET /api/tracks/stats", func(w http.ResponseWriter, _ *http.Request) {
		st := t.db.Stats()
		t.mu.Lock()
		out := map[string]any{"store": st, "stream_connected": t.connected, "stream_source": t.source,
			"records_received": t.lines, "last_record": t.lastLine}
		t.mu.Unlock()
		// flatten the commonly used numbers for the UI
		out["points"], out["aircraft"], out["bytes"], out["bytes_per_point"] = st.Points+int64(st.LivePoints), st.Aircraft, st.Bytes, st.BytesPerPoint
		out["files"] = st.Files
		for k, v := range map[string]time.Time{"oldest": st.Oldest, "newest": st.Newest} {
			if v.IsZero() {
				out[k] = nil
			} else {
				out[k] = v
			}
		}
		writeJSONResp(w, out)
	})
	mux.HandleFunc("GET /api/tracks/live", func(w http.ResponseWriter, r *http.Request) {
		min, err := strconv.Atoi(r.URL.Query().Get("minutes"))
		if err != nil || min <= 0 || min > 24*60 {
			min = 120
		}
		live := t.db.Live(time.Now().Add(-time.Duration(min) * time.Minute))
		out := make(map[string][][4]any, len(live))
		for hex, ps := range live {
			arr := make([][4]any, len(ps))
			for i, p := range ps {
				j := p.JSON()
				arr[i] = [4]any{j[0], j[1], j[2], j[3]}
			}
			out[hex] = arr
		}
		writeJSONResp(w, out)
	})
	mux.HandleFunc("GET /api/tracks/aircraft", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		to := parseTime(q.Get("to"), time.Now())
		from := parseTime(q.Get("from"), to.Add(-24*time.Hour))
		limit, _ := strconv.Atoi(q.Get("limit"))
		if limit <= 0 || limit > 5000 {
			limit = 1000
		}
		writeJSONResp(w, t.db.Aircraft(from, to, q.Get("q"), limit))
	})
	mux.HandleFunc("GET /api/tracks/{hex}", func(w http.ResponseWriter, r *http.Request) {
		hex := strings.ToLower(r.PathValue("hex"))
		if len(hex) < 6 || len(hex) > 7 {
			http.Error(w, "bad hex", http.StatusBadRequest)
			return
		}
		q := r.URL.Query()
		to := parseTime(q.Get("to"), time.Now())
		from := parseTime(q.Get("from"), to.Add(-24*time.Hour))
		tr, err := t.db.Track(hex, from, to)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		pts := make([][]any, len(tr.Points))
		for i, p := range tr.Points {
			pts[i] = p.JSON()
		}
		events := tr.Events
		if events == nil {
			events = []trackdb.Event{}
		}
		writeJSONResp(w, map[string]any{"hex": hex, "fields": trackdb.Fields, "points": pts, "events": events})
	})
}

func writeJSONResp(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(v)
}
