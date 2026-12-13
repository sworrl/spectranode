package lossless

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"sync"
	"time"
)

// A Migrator converts a service's existing files to their lossless
// compressed form in the background: one file at a time, at nice 19 and
// idle I/O priority, working at most Duty of the wall clock, paused while
// Busy says so (satellite passes, decodes), resumable (finished files have
// changed name or are in the journal), and reporting what it saved.

// Task is one file to convert.
type Task struct {
	Category string
	Path     string
	Size     int64
	// Run converts the file. throttle must be called between chunks of a
	// long job: it sleeps for the duty cycle and returns ErrPaused when
	// the job should stop (temporary files are the task's to remove).
	Run func(ctx context.Context, throttle func() error) (Result, error)
}

// Category is one kind of data in the Storage view.
type Category struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	What  string `json:"what"` // format chosen, in a few words
}

// Config sets up a Migrator.
type Config struct {
	Service    string
	StateDir   string // journal and status file
	DataDir    string // filesystem checked for free space
	Categories []Category
	// Plan lists the work still to do. It runs on the migrator goroutine
	// before each round; Size is used for ordering and the disk check.
	Plan func(j *Journal) []Task
	// Busy returns why the migrator must wait now ("" to go ahead).
	Busy func() string
	// Prune, when set, runs at the start of every round on the same
	// low-priority thread, once Busy has cleared: retention (deleting
	// what the policy says to) never overlaps a compression or a pass.
	// It must return promptly when busy() reports a reason.
	Prune func(ctx context.Context, busy func() string)
	Every time.Duration // pause between rounds (default 15 min)
	Duty  float64       // share of wall time spent working (default 0.25)
	// MaxUsed is the highest disk use a large job may push the
	// filesystem to while both copies exist (default 0.85).
	MaxUsed float64
	Log     *slog.Logger
}

// CatStatus is one category's progress.
type CatStatus struct {
	Category
	Converted    int            `json:"converted"`     // files now smaller
	Before       int64          `json:"before_bytes"`  // their size before
	After        int64          `json:"after_bytes"`   // their size now
	Kept         int            `json:"kept"`          // checked, already as small as it gets
	PendingFiles int            `json:"pending_files"` // still to do
	PendingBytes int64          `json:"pending_bytes"`
	Errors       int            `json:"errors"`
	LastError    string         `json:"last_error,omitempty"`
	Methods      map[string]int `json:"methods,omitempty"`
}

// Status is what the Storage view shows for one service.
type Status struct {
	Service   string      `json:"service"`
	State     string      `json:"state"` // working | paused | idle | starting
	Reason    string      `json:"reason,omitempty"`
	Current   string      `json:"current,omitempty"`
	CurBytes  int64       `json:"current_bytes,omitempty"`
	LastRound time.Time   `json:"last_round,omitempty"`
	Saved     int64       `json:"saved_bytes"`
	Cats      []CatStatus `json:"categories"`
	Tools     []string    `json:"tools"`
}

// ErrPaused stops a job early; it is retried in a later round.
var ErrPaused = errors.New("lossless: paused")

// Migrator runs the conversions; see Config.
type Migrator struct {
	cfg  Config
	j    *Journal
	kick chan struct{}
	mu   sync.Mutex
	st   Status
}

// New creates a migrator and loads its saved progress.
func New(cfg Config) *Migrator {
	if cfg.Every <= 0 {
		cfg.Every = 15 * time.Minute
	}
	if cfg.Duty <= 0 || cfg.Duty > 1 {
		cfg.Duty = 0.25
	}
	if cfg.MaxUsed <= 0 {
		cfg.MaxUsed = 0.85
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	if cfg.Busy == nil {
		cfg.Busy = func() string { return "" }
	}
	os.MkdirAll(cfg.StateDir, 0o755)
	m := &Migrator{cfg: cfg, j: OpenJournal(filepath.Join(cfg.StateDir, "lossless.journal")), kick: make(chan struct{}, 1)}
	m.st = Status{Service: cfg.Service, State: "starting"}
	var saved Status
	if b, err := os.ReadFile(m.statusPath()); err == nil {
		json.Unmarshal(b, &saved)
	}
	for _, c := range cfg.Categories {
		cs := CatStatus{Category: c, Methods: map[string]int{}}
		for _, o := range saved.Cats {
			if o.ID == c.ID {
				cs.Converted, cs.Before, cs.After, cs.Kept, cs.Errors, cs.LastError = o.Converted, o.Before, o.After, o.Kept, o.Errors, o.LastError
				for k, v := range o.Methods {
					cs.Methods[k] = v
				}
			}
		}
		m.st.Cats = append(m.st.Cats, cs)
	}
	for _, t := range []string{"flac", "oxipng", "cwebp", "dwebp", "jpegtran"} {
		if Have(t) {
			m.st.Tools = append(m.st.Tools, t)
		}
	}
	m.st.Tools = append(m.st.Tools, "zstd (Go)")
	return m
}

func (m *Migrator) statusPath() string { return filepath.Join(m.cfg.StateDir, "lossless-status.json") }

// Journal is the migrator's record of handled files.
func (m *Migrator) Journal() *Journal { return m.j }

// Kick starts a round now (a writer just finished a file).
func (m *Migrator) Kick() {
	select {
	case m.kick <- struct{}{}:
	default:
	}
}

// Status returns a copy of the current progress.
func (m *Migrator) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.st
	st.Cats = append([]CatStatus(nil), m.st.Cats...)
	st.Saved = 0
	for _, c := range st.Cats {
		st.Saved += c.Before - c.After
	}
	return st
}

// ServeHTTP answers GET /api/lossless.
func (m *Migrator) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(m.Status())
}

func (m *Migrator) set(f func(*Status)) {
	m.mu.Lock()
	f(&m.st)
	m.mu.Unlock()
}

func (m *Migrator) cat(st *Status, id string) *CatStatus {
	for i := range st.Cats {
		if st.Cats[i].ID == id {
			return &st.Cats[i]
		}
	}
	st.Cats = append(st.Cats, CatStatus{Category: Category{ID: id, Label: id}, Methods: map[string]int{}})
	return &st.Cats[len(st.Cats)-1]
}

func (m *Migrator) save() {
	m.mu.Lock()
	b, _ := json.Marshal(m.st)
	m.mu.Unlock()
	tmp := m.statusPath() + ".tmp"
	if os.WriteFile(tmp, b, 0o644) == nil {
		os.Rename(tmp, m.statusPath())
	}
}

// Run converts until ctx ends. Everything happens on one OS thread at
// background priority.
func (m *Migrator) Run(ctx context.Context) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	lowerThread()
	// Let the service settle after a (re)start before touching its files.
	if !m.sleep(ctx, 2*time.Minute) {
		return
	}
	for ctx.Err() == nil {
		if m.cfg.Prune != nil && m.waitIdle(ctx) {
			m.set(func(s *Status) { s.State, s.Reason = "working", "retention check" })
			m.cfg.Prune(ctx, m.cfg.Busy)
		}
		m.round(ctx)
		m.set(func(s *Status) { s.State, s.Reason, s.Current, s.CurBytes, s.LastRound = "idle", "", "", 0, time.Now() })
		m.save()
		select {
		case <-ctx.Done():
			return
		case <-m.kick:
		case <-time.After(m.cfg.Every):
		}
	}
}

func (m *Migrator) sleep(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

// waitIdle blocks while Busy reports a reason; false when ctx ended.
func (m *Migrator) waitIdle(ctx context.Context) bool {
	for {
		why := m.cfg.Busy()
		if why == "" {
			return true
		}
		m.set(func(s *Status) { s.State, s.Reason = "paused", why })
		if !m.sleep(ctx, 30*time.Second) {
			return false
		}
	}
}

func (m *Migrator) round(ctx context.Context) {
	tasks := m.cfg.Plan(m.j)
	sort.SliceStable(tasks, func(i, k int) bool { return tasks[i].Size < tasks[k].Size })
	m.set(func(s *Status) {
		for i := range s.Cats {
			s.Cats[i].PendingFiles, s.Cats[i].PendingBytes = 0, 0
		}
		for _, t := range tasks {
			c := m.cat(s, t.Category)
			c.PendingFiles++
			c.PendingBytes += t.Size
		}
	})
	lastSave := time.Now()
	done := func(t Task) {
		m.set(func(s *Status) {
			c := m.cat(s, t.Category)
			c.PendingFiles = max(0, c.PendingFiles-1)
			c.PendingBytes = max(0, c.PendingBytes-t.Size)
		})
	}
	for len(tasks) > 0 && ctx.Err() == nil {
		t := tasks[0]
		tasks = tasks[1:]
		if !m.waitIdle(ctx) {
			return
		}
		if why := m.diskCheck(t.Size); why != "" {
			m.set(func(s *Status) { s.Reason = why })
			continue // stays pending: tried again next round
		}
		fi, err := os.Stat(t.Path)
		if err != nil {
			done(t)
			continue // gone (pruned) since the plan
		}
		m.set(func(s *Status) {
			s.State, s.Reason, s.Current, s.CurBytes = "working", "", filepath.Base(t.Path), fi.Size()
		})
		res, err := m.do(ctx, t)
		m.set(func(s *Status) {
			c := m.cat(s, t.Category)
			switch {
			case errors.Is(err, ErrPaused) || ctx.Err() != nil:
				// retried next round
			case err != nil:
				c.Errors++
				c.LastError = filepath.Base(t.Path) + ": " + err.Error()
			case res.Method == "kept":
				c.Kept++
			default:
				c.Converted++
				c.Before += res.Before
				c.After += res.After
				c.Methods[res.Method]++
			}
		})
		switch {
		case errors.Is(err, ErrPaused) || ctx.Err() != nil:
		case err != nil:
			m.cfg.Log.Warn("lossless: left as is", "file", t.Path, "err", err)
			m.j.Mark(t.Path) // don't retry a file that failed verification every round
		case res.Method == "kept":
			m.j.Mark(t.Path)
		default:
			m.j.Mark(res.Path)
			lvl := slog.LevelDebug // thousands of map tiles: only big files are worth a line
			if res.Before >= 1<<20 {
				lvl = slog.LevelInfo
			}
			m.cfg.Log.Log(ctx, lvl, "lossless: compressed", "file", filepath.Base(res.Path), "method", res.Method,
				"before", res.Before, "after", res.After, "ratio", float64(res.After)/float64(max(1, res.Before)))
		}
		done(t)
		if time.Since(lastSave) > 30*time.Second {
			m.save()
			lastSave = time.Now()
		}
	}
}

// do runs one task with the duty-cycle throttle.
func (m *Migrator) do(ctx context.Context, t Task) (Result, error) {
	last := time.Now()
	idle := 1/m.cfg.Duty - 1
	throttle := func() error {
		worked := time.Since(last)
		if !m.sleep(ctx, time.Duration(float64(worked)*idle)) {
			return ErrPaused
		}
		if m.cfg.Busy() != "" {
			return ErrPaused
		}
		last = time.Now()
		return nil
	}
	res, err := t.Run(ctx, throttle)
	if err == nil {
		throttle() // rest after the last chunk too
	}
	return res, err
}

// diskCheck refuses a job whose temporary copy (up to the file's size)
// would push the disk past MaxUsed, or more than 1% past where it already
// is when it is fuller than that (converting is what frees space, so a
// full disk must not stop it; it only must not get much fuller). At
// least 1 GB stays free whatever the size.
func (m *Migrator) diskCheck(size int64) string {
	avail, total, ok := diskFree(m.cfg.DataDir)
	if !ok || total == 0 {
		return ""
	}
	if int64(avail)-size < 1<<30 {
		return "waiting for disk space"
	}
	now := float64(total-avail) / float64(total)
	peak := float64(total-avail+uint64(size)) / float64(total)
	if peak > max(m.cfg.MaxUsed, now+0.01) {
		return "a large file waits until the disk has room for its temporary copy"
	}
	return ""
}
