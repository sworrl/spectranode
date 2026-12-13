package trip

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sworrl/spectranode/internal/freqdb"
	"github.com/sworrl/spectranode/internal/hamdb"
	"github.com/sworrl/spectranode/internal/reach"
	"github.com/sworrl/spectranode/internal/repeaters"
	"github.com/sworrl/spectranode/internal/terrain"
)

// Config is where the service keeps its data and how it may fetch more.
type Config struct {
	Dir       string // e.g. /data/trip: hamdb/, repeaters/, terrain/, nwr/
	UserAgent string
	Offline   bool          // never download; serve what is on disk
	Refresh   time.Duration // re-import sources this often (default 7 days)
	NoHamDB   bool          // skip the ~200 MB licence download

	RepeaterBookToken  string
	RepeaterBookUA     string   // as registered with the token; must carry an email
	RepeaterBookStates []string // always fetched (trip prefetches add their own states)
	Log                *slog.Logger
}

// Service owns the trip planner's data and serves its API.
type Service struct {
	cfg     Config
	log     *slog.Logger
	ham     atomic.Pointer[hamdb.DB]
	hamErr  atomic.Value // string
	rpt     *repeaters.Store
	dem     *terrain.DEM
	nwr     atomic.Pointer[[]freqdb.Signal]
	planner *Planner

	refreshMu sync.Mutex // one import at a time
	jobMu     sync.Mutex
	job       *Job
}

// New opens what is on disk; Run fills in the rest.
func New(cfg Config) (*Service, error) {
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	if cfg.Refresh <= 0 {
		cfg.Refresh = 7 * 24 * time.Hour
	}
	if cfg.UserAgent == "" {
		cfg.UserAgent = "SpectraNode/1.0 (+https://github.com/sworrl/spectranode)"
	}
	st, err := repeaters.Open(filepath.Join(cfg.Dir, "repeaters", "repeaters.json.gz"))
	if err != nil {
		return nil, err
	}
	dem := terrain.New(filepath.Join(cfg.Dir, "terrain"))
	dem.Offline = cfg.Offline
	s := &Service{cfg: cfg, log: cfg.Log, rpt: st, dem: dem}
	s.hamErr.Store("")
	empty := []freqdb.Signal{}
	s.nwr.Store(&empty)
	s.planner = &Planner{Repeaters: st, DEM: dem, NWR: func() []freqdb.Signal { return *s.nwr.Load() }, StateBounds: s.stateBounds, Budget: reach.DefaultBudget()}
	return s, nil
}

// Planner exposes the planner (the CLI plans without HTTP).
func (s *Service) Planner() *Planner { return s.planner }

// HamDB is the loaded licence database, or nil.
func (s *Service) HamDB() *hamdb.DB { return s.ham.Load() }

func (s *Service) stateBounds(st string) ([4]float64, bool) {
	if db := s.ham.Load(); db != nil {
		if b, ok := db.StateBounds(st); ok {
			return b, true
		}
	}
	// Without the licence database, the extent of the state's repeaters.
	hits := s.rpt.Search(repeaters.Query{State: st})
	if len(hits) < 5 {
		return [4]float64{}, false
	}
	b := [4]float64{90, 180, -90, -180}
	for _, h := range hits {
		if h.HasLoc {
			b[0], b[1], b[2], b[3] = math.Min(b[0], h.Lat), math.Min(b[1], h.Lon), math.Max(b[2], h.Lat), math.Max(b[3], h.Lon)
		}
	}
	return b, true
}

func (s *Service) repFetcher() repeaters.Fetcher {
	return repeaters.Fetcher{CacheDir: filepath.Join(s.cfg.Dir, "repeaters", "raw"), UserAgent: s.cfg.UserAgent, Offline: s.cfg.Offline,
		MaxAge: s.cfg.Refresh, Log: func(f string, a ...any) { s.log.Info(fmt.Sprintf(f, a...)) }}
}

func (s *Service) hamFetcher() hamdb.Fetcher {
	return hamdb.Fetcher{Dir: filepath.Join(s.cfg.Dir, "hamdb"), UserAgent: s.cfg.UserAgent, Offline: s.cfg.Offline, MaxAge: s.cfg.Refresh,
		Log: func(f string, a ...any) { s.log.Info(fmt.Sprintf(f, a...)) }}
}

// Run loads or builds every dataset, then refreshes them on schedule.
func (s *Service) Run(ctx context.Context) {
	s.LoadNWR(ctx)
	if !s.cfg.NoHamDB {
		hf := s.hamFetcher()
		if db, err := hamdb.Load(hf.SnapshotPath()); err == nil {
			s.ham.Store(db)
			s.log.Info("hamdb loaded", "licences", db.Meta().Records, "built", db.Meta().Built)
		}
	}
	for {
		s.RefreshRepeaters(ctx, nil, false)
		if !s.cfg.NoHamDB {
			s.RefreshHamDB(ctx, false)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(24 * time.Hour): // each refresh is a no-op until its files age out
		}
	}
}

// LoadNWR reads NOAA Weather Radio transmitters through freqdb's importer
// (NWS station list, public domain), falling back to the cached copy.
func (s *Service) LoadNWR(ctx context.Context) {
	im := freqdb.Importer{CacheDir: filepath.Join(s.cfg.Dir, "nwr"), UserAgent: s.cfg.UserAgent, Offline: s.cfg.Offline, MaxAge: s.cfg.Refresh}
	rows, _, err := im.NWR(ctx)
	if err != nil && !s.cfg.Offline {
		im.Offline = true
		rows, _, err = im.NWR(ctx)
	}
	if err != nil {
		s.log.Warn("nwr", "err", err)
		return
	}
	s.nwr.Store(&rows)
}

// RefreshHamDB rebuilds the licence database when its source files have
// aged out (or always, with force).
func (s *Service) RefreshHamDB(ctx context.Context, force bool) error {
	s.refreshMu.Lock()
	defer s.refreshMu.Unlock()
	hf := s.hamFetcher()
	if db := s.ham.Load(); db != nil && !force && time.Since(db.Meta().Built) < 20*time.Hour {
		return nil
	}
	if force {
		hf.MaxAge = time.Minute
	}
	db, err := hf.Run(ctx, hamdb.ImportOptions{})
	if err != nil {
		s.hamErr.Store(err.Error())
		s.log.Warn("hamdb", "err", err)
		return err
	}
	if err := db.Save(hf.SnapshotPath()); err != nil {
		s.log.Warn("hamdb save", "err", err)
	}
	s.ham.Store(db)
	s.hamErr.Store("")
	return nil
}

// RefreshRepeaters re-imports every repeater source (files younger than
// the refresh period are reused). extraStates are RepeaterBook states a
// trip needs beyond the configured ones.
func (s *Service) RefreshRepeaters(ctx context.Context, extraStates []string, force bool) map[string]error {
	s.refreshMu.Lock()
	defer s.refreshMu.Unlock()
	f := s.repFetcher()
	if force {
		f.MaxAge = time.Minute
	}
	states := append([]string{}, s.cfg.RepeaterBookStates...)
	seen := map[string]bool{}
	for _, st := range states {
		seen[repeaters.StateAbbr(st)] = true
	}
	for _, st := range extraStates {
		if a := repeaters.StateAbbr(st); a != "" && !seen[a] {
			seen[a] = true
			states = append(states, a)
		}
	}
	rb := repeaters.RepeaterBook{Token: s.cfg.RepeaterBookToken, UserAgent: s.cfg.RepeaterBookUA}
	errs := repeaters.RunAll(ctx, s.rpt, f, rb, states)
	if force {
		s.LoadNWR(ctx)
	}
	return errs
}

// ---------------------------------------------------------------- prefetch

// Job is a prefetch in progress or finished.
type Job struct {
	Running   bool                  `json:"running"`
	Started   time.Time             `json:"started"`
	Finished  time.Time             `json:"finished,omitzero"`
	Area      Area                  `json:"area"`
	BBox      [4]float64            `json:"bbox"`
	Step      string                `json:"step"`
	Terrain   terrain.PrefetchStats `json:"terrain"`
	States    []string              `json:"states"`
	Repeaters map[string]string     `json:"repeaters"`
	Error     string                `json:"error,omitempty"`
	done      chan struct{}
}

func (s *Service) snapshotJob() *Job {
	s.jobMu.Lock()
	defer s.jobMu.Unlock()
	if s.job == nil {
		return nil
	}
	j := *s.job
	j.Repeaters = map[string]string{}
	for k, v := range s.job.Repeaters {
		j.Repeaters[k] = v
	}
	return &j
}

// statesIn lists the states whose licensee extent overlaps the box.
func (s *Service) statesIn(b [4]float64) []string {
	var out []string
	for _, st := range repeaters.States {
		sb, ok := s.stateBounds(st.Abbr)
		if ok && sb[0] <= b[2] && sb[2] >= b[0] && sb[1] <= b[3] && sb[3] >= b[1] {
			out = append(out, st.Abbr)
		}
	}
	return out
}

// Prefetch starts downloading what a trip area needs: every DEM tile over
// it and the repeater sources (RepeaterBook for its states, with a token).
func (s *Service) Prefetch(a Area, maxTiles int, refresh bool) (*Job, error) {
	ar, err := a.parse()
	if err != nil {
		return nil, err
	}
	if ar.kind == "state" {
		b, ok := s.stateBounds(ar.state)
		if !ok {
			return nil, fmt.Errorf("no extent known for %s yet", ar.state)
		}
		ar.bbox = b
	}
	s.jobMu.Lock()
	if s.job != nil && s.job.Running {
		s.jobMu.Unlock()
		return nil, errors.New("a prefetch is already running")
	}
	box := ar.grown(5) // paths to repeaters on the edge stay inside
	j := &Job{Running: true, Started: time.Now().UTC(), Area: a, BBox: box, Step: "terrain", Repeaters: map[string]string{}, done: make(chan struct{})}
	j.States = s.statesIn(box)
	s.job = j
	s.jobMu.Unlock()
	go func() {
		defer close(j.done)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Hour)
		defer cancel()
		st, err := s.dem.Prefetch(ctx, box[0], box[1], box[2], box[3], maxTiles, func(p terrain.PrefetchStats) {
			s.jobMu.Lock()
			j.Terrain = p
			s.jobMu.Unlock()
		})
		s.jobMu.Lock()
		j.Terrain = st
		if err != nil {
			j.Error = "terrain: " + err.Error()
		}
		j.Step = "repeaters"
		s.jobMu.Unlock()
		var errs map[string]error
		if refresh || s.rpt.Stats().Input == 0 || s.cfg.RepeaterBookToken != "" {
			errs = s.RefreshRepeaters(ctx, j.States, refresh)
		}
		s.jobMu.Lock()
		for name, info := range s.rpt.Sources() {
			v := fmt.Sprintf("%d rows", info.Count)
			if e, ok := errs[name]; ok {
				v += "; " + e.Error()
			}
			j.Repeaters[name] = v
		}
		j.Running, j.Finished, j.Step = false, time.Now().UTC(), "done"
		s.jobMu.Unlock()
	}()
	return s.snapshotJob(), nil
}

// ---------------------------------------------------------------- HTTP

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func httpErr(w http.ResponseWriter, code int, err error) {
	writeJSON(w, code, map[string]string{"error": err.Error()})
}

func qf(r *http.Request, k string, def float64) float64 {
	if v, err := strconv.ParseFloat(r.URL.Query().Get(k), 64); err == nil && !math.IsNaN(v) && !math.IsInf(v, 0) {
		return v
	}
	return def
}

// parsePoints reads "lat,lon;lat,lon;…".
func parsePoints(s string) ([][]float64, error) {
	var out [][]float64
	for _, p := range strings.Split(s, ";") {
		if p = strings.TrimSpace(p); p == "" {
			continue
		}
		ll := strings.Split(p, ",")
		if len(ll) != 2 {
			return nil, fmt.Errorf("point %q: want lat,lon", p)
		}
		la, e1 := strconv.ParseFloat(strings.TrimSpace(ll[0]), 64)
		lo, e2 := strconv.ParseFloat(strings.TrimSpace(ll[1]), 64)
		if e1 != nil || e2 != nil {
			return nil, fmt.Errorf("point %q: not numbers", p)
		}
		out = append(out, []float64{la, lo})
	}
	return out, nil
}

// areaFromQuery: lat, lon, radius_km | polygon=… | route=…, corridor_km | state.
func areaFromQuery(r *http.Request) (Area, error) {
	q := r.URL.Query()
	var a Area
	switch {
	case q.Get("polygon") != "":
		p, err := parsePoints(q.Get("polygon"))
		if err != nil {
			return a, err
		}
		a.Polygon = p
	case q.Get("route") != "":
		p, err := parsePoints(q.Get("route"))
		if err != nil {
			return a, err
		}
		a.Route, a.CorridorKm = p, qf(r, "corridor_km", 25)
	case q.Get("state") != "":
		a.State = q.Get("state")
	default:
		if q.Get("lat") == "" || q.Get("lon") == "" {
			return a, errors.New("give lat, lon and radius_km; or polygon=lat,lon;…; or route=lat,lon;…&corridor_km; or state")
		}
		a.Center, a.RadiusKm = []float64{qf(r, "lat", 0), qf(r, "lon", 0)}, qf(r, "radius_km", 50)
	}
	return a, nil
}

var bandsByName = map[string][2]float64{"10m": {28, 29.7}, "6m": {50, 54}, "2m": {144, 148}, "1.25m": {219, 225}, "220": {219, 225},
	"70cm": {420, 450}, "33cm": {902, 928}, "23cm": {1240, 1300}}

func page(r *http.Request, def, maxN int) (int, int) {
	limit := int(qf(r, "limit", float64(def)))
	if limit <= 0 {
		limit = def
	}
	return max(0, int(qf(r, "offset", 0))), min(limit, maxN)
}

// Routes mounts the API.
func (s *Service) Routes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/trip/plan", func(w http.ResponseWriter, r *http.Request) {
		var req Request
		dec := json.NewDecoder(io.LimitReader(r.Body, 4<<20))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			httpErr(w, http.StatusBadRequest, err)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
		defer cancel()
		p, err := s.planner.Plan(ctx, req)
		if err != nil {
			httpErr(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, http.StatusOK, p)
	})
	mux.HandleFunc("GET /api/trip/area/prefetch", func(w http.ResponseWriter, r *http.Request) {
		a, err := areaFromQuery(r)
		if err != nil {
			httpErr(w, http.StatusBadRequest, err)
			return
		}
		j, err := s.Prefetch(a, int(qf(r, "max_tiles", 3000)), r.URL.Query().Get("refresh") == "1")
		if err != nil {
			httpErr(w, http.StatusConflict, err)
			return
		}
		if r.URL.Query().Get("wait") == "1" {
			s.jobMu.Lock()
			done := s.job.done
			s.jobMu.Unlock()
			select {
			case <-done:
			case <-r.Context().Done():
			}
			writeJSON(w, http.StatusOK, s.snapshotJob())
			return
		}
		writeJSON(w, http.StatusAccepted, j)
	})
	mux.HandleFunc("GET /api/trip/area/prefetch/status", func(w http.ResponseWriter, _ *http.Request) {
		j := s.snapshotJob()
		if j == nil {
			writeJSON(w, http.StatusOK, map[string]any{"running": false, "step": "none"})
			return
		}
		writeJSON(w, http.StatusOK, j)
	})
	mux.HandleFunc("GET /api/trip/radios", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, http.StatusOK, Models()) })
	mux.HandleFunc("GET /api/trip/status", func(w http.ResponseWriter, _ *http.Request) {
		bytes, files := s.dem.DiskBytes()
		out := map[string]any{
			"repeaters": map[string]any{"sources": s.rpt.Sources(), "merge": s.rpt.Stats()},
			"terrain":   map[string]any{"tiles": files, "bytes": bytes, "zoom": s.dem.Zoom, "attribution": terrain.Attribution},
			"nwr":       len(*s.nwr.Load()),
			"offline":   s.cfg.Offline,
		}
		if db := s.ham.Load(); db != nil {
			out["hamdb"] = db.Meta()
		} else {
			out["hamdb"] = map[string]any{"loaded": false, "error": s.hamErr.Load()}
		}
		writeJSON(w, http.StatusOK, out)
	})

	// ---- licences
	ham := func(w http.ResponseWriter) *hamdb.DB {
		db := s.ham.Load()
		if db == nil {
			msg := "licence database not loaded yet"
			if e, _ := s.hamErr.Load().(string); e != "" {
				msg += ": " + e
			}
			httpErr(w, http.StatusServiceUnavailable, errors.New(msg))
		}
		return db
	}
	mux.HandleFunc("GET /api/hamdb/call/{call}", func(w http.ResponseWriter, r *http.Request) {
		db := ham(w)
		if db == nil {
			return
		}
		l, ok := db.Call(r.PathValue("call"))
		if !ok {
			httpErr(w, http.StatusNotFound, fmt.Errorf("%s: no active licence", hamdb.NormalizeCall(r.PathValue("call"))))
			return
		}
		writeJSON(w, http.StatusOK, l)
	})
	mux.HandleFunc("GET /api/hamdb/near", func(w http.ResponseWriter, r *http.Request) {
		db := ham(w)
		if db == nil {
			return
		}
		lat, lon := qf(r, "lat", math.NaN()), qf(r, "lon", math.NaN())
		if math.IsNaN(lat) || math.IsNaN(lon) {
			httpErr(w, http.StatusBadRequest, errors.New("lat and lon required"))
			return
		}
		rad := math.Min(math.Max(qf(r, "radius_km", 25), 0.1), 100)
		off, lim := page(r, 100, hamdb.MaxPage)
		total, hits := db.Near(lat, lon, rad, hamdb.Page{Offset: off, Limit: lim})
		if hits == nil {
			hits = []hamdb.Hit{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"total": total, "offset": off, "limit": lim, "radius_km": rad, "results": hits,
			"note": "positions are the ZIP-code point of each licensee's mailing address (loc_precision zip), not station locations"})
	})
	mux.HandleFunc("GET /api/hamdb/search", func(w http.ResponseWriter, r *http.Request) {
		db := ham(w)
		if db == nil {
			return
		}
		q := r.URL.Query()
		off, lim := page(r, 100, hamdb.MaxPage)
		total, ls, err := db.Find(hamdb.Filter{ZIP: q.Get("zip"), City: q.Get("city"), State: q.Get("state")}, hamdb.Page{Offset: off, Limit: lim})
		if err != nil {
			httpErr(w, http.StatusBadRequest, err)
			return
		}
		if ls == nil {
			ls = []hamdb.License{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"total": total, "offset": off, "limit": lim, "results": ls})
	})
	mux.HandleFunc("GET /api/hamdb/status", func(w http.ResponseWriter, _ *http.Request) {
		db := ham(w)
		if db == nil {
			return
		}
		writeJSON(w, http.StatusOK, db.Stats())
	})
	mux.HandleFunc("POST /api/hamdb/refresh", func(w http.ResponseWriter, _ *http.Request) {
		go s.RefreshHamDB(context.Background(), true)
		writeJSON(w, http.StatusAccepted, map[string]string{"status": "refreshing"})
	})

	// ---- repeaters
	mux.HandleFunc("GET /api/repeaters/near", func(w http.ResponseWriter, r *http.Request) {
		lat, lon := qf(r, "lat", math.NaN()), qf(r, "lon", math.NaN())
		if math.IsNaN(lat) || math.IsNaN(lon) {
			httpErr(w, http.StatusBadRequest, errors.New("lat and lon required"))
			return
		}
		q := r.URL.Query()
		rq := repeaters.Query{Lat: lat, Lon: lon, RadiusKm: math.Min(math.Max(qf(r, "radius_km", 50), 1), 300),
			Analog: q.Get("analog") == "1", Open: q.Get("open") == "1", OnAir: q.Get("on_air") == "1"}
		for _, b := range strings.Split(q.Get("band"), ",") {
			if bb, ok := bandsByName[strings.ToLower(strings.TrimSpace(b))]; ok {
				rq.Bands = append(rq.Bands, [2]int64{int64(bb[0] * 1e6), int64(bb[1] * 1e6)})
			}
		}
		if lo, hi := qf(r, "min_mhz", 0), qf(r, "max_mhz", 0); hi > lo {
			rq.Bands = append(rq.Bands, [2]int64{int64(lo * 1e6), int64(hi * 1e6)})
		}
		all := s.rpt.Search(rq)
		off, lim := page(r, 100, 500)
		total := len(all)
		all = all[min(off, len(all)):]
		if len(all) > lim {
			all = all[:lim]
		}
		type row struct {
			repeaters.Hit
			Reach *reach.Result `json:"reach,omitempty"`
		}
		out := make([]row, 0, len(all))
		for _, h := range all {
			rw := row{Hit: h}
			if q.Get("reach") == "1" {
				res := reach.Assess(r.Context(), demView{s.dem, true}, lat, lon, stationOf(h.Repeater), reach.DefaultBudget())
				rw.Reach = &res
			}
			out = append(out, rw)
		}
		writeJSON(w, http.StatusOK, map[string]any{"total": total, "offset": off, "limit": lim, "results": out})
	})
	mux.HandleFunc("GET /api/repeaters/id/{id}", func(w http.ResponseWriter, r *http.Request) {
		rp, ok := s.rpt.Get(r.PathValue("id"))
		if !ok {
			httpErr(w, http.StatusNotFound, fmt.Errorf("no repeater %q", r.PathValue("id")))
			return
		}
		out := map[string]any{"repeater": rp}
		if lat, lon := qf(r, "lat", math.NaN()), qf(r, "lon", math.NaN()); !math.IsNaN(lat) && !math.IsNaN(lon) {
			// The path drawn to scale needs the samples, not just the verdict.
			prof, res, _ := reach.PathProfile(r.Context(), demView{s.dem, r.URL.Query().Get("fetch") != "1"}, lat, lon, stationOf(rp), reach.DefaultBudget())
			out["reach"] = res
			if len(prof.Points) > 0 {
				out["profile"] = prof
			}
		}
		writeJSON(w, http.StatusOK, out)
	})
	mux.HandleFunc("GET /api/repeaters/status", func(w http.ResponseWriter, _ *http.Request) {
		src := s.rpt.Sources()
		names := make([]string, 0, len(src))
		for k := range src {
			names = append(names, k)
		}
		sort.Strings(names)
		writeJSON(w, http.StatusOK, map[string]any{"sources": src, "order": names, "merge": s.rpt.Stats()})
	})
	mux.HandleFunc("POST /api/repeaters/refresh", func(w http.ResponseWriter, _ *http.Request) {
		go s.RefreshRepeaters(context.Background(), nil, true)
		writeJSON(w, http.StatusAccepted, map[string]string{"status": "refreshing"})
	})
}

func stationOf(r repeaters.Repeater) reach.Station {
	return reach.Station{Lat: r.Lat, Lon: r.Lon, FreqHz: float64(r.OutputHz), InputHz: float64(r.InputHz),
		AntennaAGL: r.AntennaAGLm, AntennaAMSL: r.AntennaAMSLm, ERPW: r.ERPW, Approx: r.LocPrecision != "site"}
}

// DataDirBytes is the size of everything under the service's directory.
func (s *Service) DataDirBytes() map[string]int64 {
	out := map[string]int64{}
	for _, sub := range []string{"hamdb", "repeaters", "terrain", "nwr"} {
		var n int64
		filepath.WalkDir(filepath.Join(s.cfg.Dir, sub), func(_ string, e os.DirEntry, err error) error {
			if err == nil && !e.IsDir() {
				if fi, err := e.Info(); err == nil {
					n += fi.Size()
				}
			}
			return nil
		})
		out[sub] = n
	}
	return out
}

// Job returns the current or last prefetch (nil if none ran).
func (s *Service) Job() *Job { return s.snapshotJob() }
