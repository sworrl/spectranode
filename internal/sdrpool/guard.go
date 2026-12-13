package sdrpool

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Window is a span of time during which a dongle must be left alone.
type Window struct {
	Start  time.Time `json:"start"`
	End    time.Time `json:"end"`
	Reason string    `json:"reason"`
}

// ParseWindows reads "START/END,START/END" in RFC 3339.
func ParseWindows(s string) ([]Window, error) {
	var out []Window
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		a, b, ok := strings.Cut(part, "/")
		if !ok {
			return nil, fmt.Errorf("blackout %q: want START/END", part)
		}
		t0, err := time.Parse(time.RFC3339, strings.TrimSpace(a))
		if err != nil {
			return nil, err
		}
		t1, err := time.Parse(time.RFC3339, strings.TrimSpace(b))
		if err != nil {
			return nil, err
		}
		out = append(out, Window{Start: t0, End: t1, Reason: "blackout"})
	}
	return out, nil
}

// Guard keeps the pass recorder's dongle reserved whenever the recorder
// is recording, surveying, about to record, unreachable, or inside a
// configured blackout.
type Guard struct {
	Pool        *Pool
	DeviceID    string        // the recorder's dongle (change with SetDevice)
	RecorderURL string        // e.g. http://127.0.0.1:8081
	Lead        time.Duration // release this long before AOS
	Tail        time.Duration // and keep it this long after LOS
	Every       time.Duration
	Blackouts   []Window
	FailSafe    bool // reserve when the recorder can't be reached
	Client      *http.Client
	Log         func(string, ...any)

	mu       sync.Mutex
	upcoming []Window
	status   string
}

type recStatus struct {
	State     string `json:"state"`
	Recording *struct {
		AOS time.Time `json:"aos"`
		LOS time.Time `json:"los"`
	} `json:"recording"`
	NextPass *struct {
		AOS time.Time `json:"aos"`
		LOS time.Time `json:"los"`
	} `json:"next_pass"`
}

func (g *Guard) getJSON(ctx context.Context, path string, v any) (int, error) {
	c := g.Client
	if c == nil {
		c = &http.Client{Timeout: 4 * time.Second}
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(g.RecorderURL, "/")+path, nil)
	resp, err := c.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return resp.StatusCode, fmt.Errorf("%s: %s", path, resp.Status)
	}
	return resp.StatusCode, json.NewDecoder(resp.Body).Decode(v)
}

// schedule accepts the shapes a recorder might serve for /api/schedule:
// a list of passes or {"passes":[...]}, each with aos/los and optionally a
// flag saying it will not be recorded.
func decodeSchedule(raw json.RawMessage) []Window {
	var list []map[string]any
	if err := json.Unmarshal(raw, &list); err != nil {
		var obj map[string]json.RawMessage
		if json.Unmarshal(raw, &obj) != nil {
			return nil
		}
		for _, k := range []string{"passes", "schedule", "items"} {
			if v, ok := obj[k]; ok && json.Unmarshal(v, &list) == nil {
				break
			}
		}
	}
	var out []Window
	for _, p := range list {
		if skipped(p) {
			continue
		}
		a, _ := p["aos"].(string)
		b, _ := p["los"].(string)
		t0, e0 := time.Parse(time.RFC3339, a)
		t1, e1 := time.Parse(time.RFC3339, b)
		if e0 != nil || e1 != nil {
			continue
		}
		name, _ := p["name"].(string)
		if name == "" {
			name, _ = p["sat"].(string)
		}
		out = append(out, Window{Start: t0, End: t1, Reason: strings.TrimSpace("pass " + name)})
	}
	return out
}

func skipped(p map[string]any) bool {
	for _, k := range []string{"chosen", "selected", "record", "will_record"} {
		if v, ok := p[k].(bool); ok {
			return !v
		}
	}
	for _, k := range []string{"skipped", "skip"} {
		if v, ok := p[k].(bool); ok {
			return v
		}
	}
	if s, ok := p["status"].(string); ok {
		s = strings.ToLower(s)
		return strings.Contains(s, "skip") || s == "conflict" || s == "done" || s == "failed"
	}
	return false
}

// Status describes the last check, for the API.
func (g *Guard) Status() (string, []Window) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.status, append([]Window(nil), g.upcoming...)
}

// NextBlock is the start of the next window that will take the dongle
// (zero if none known). Long captures must end before it.
func (g *Guard) NextBlock(now time.Time) time.Time {
	g.mu.Lock()
	defer g.mu.Unlock()
	var best time.Time
	for _, w := range g.upcoming {
		s := w.Start.Add(-g.Lead)
		if w.End.Add(g.Tail).After(now) && (best.IsZero() || s.Before(best)) {
			best = s
		}
	}
	return best
}

// Run polls until ctx ends.
func (g *Guard) Run(ctx context.Context) {
	if g.Every <= 0 {
		g.Every = 10 * time.Second
	}
	for {
		g.check(ctx, time.Now())
		select {
		case <-ctx.Done():
			return
		case <-time.After(g.Every):
		}
	}
}

func (g *Guard) logf(f string, a ...any) {
	if g.Log != nil {
		g.Log(f, a...)
	}
}

func (g *Guard) check(ctx context.Context, now time.Time) {
	var until time.Time
	var reason string
	hold := func(t time.Time, why string) {
		if t.After(until) {
			until, reason = t, why
		}
	}
	upcoming := append([]Window(nil), g.Blackouts...)

	var st recStatus
	_, err := g.getJSON(ctx, "/api/status", &st)
	switch {
	case err != nil && g.FailSafe:
		hold(now.Add(3*g.Every), "recorder unreachable: "+err.Error())
	case err == nil:
		if st.Recording != nil || st.State == "recording" {
			end := now.Add(time.Minute)
			if st.Recording != nil && st.Recording.LOS.After(now) {
				end = st.Recording.LOS.Add(g.Tail)
			}
			hold(end, "recorder is recording")
		}
	}
	var raw json.RawMessage
	if code, err := g.getJSON(ctx, "/api/schedule", &raw); err == nil {
		sched := decodeSchedule(raw)
		upcoming = append(upcoming, sched...)
	} else {
		if code != 0 && code != http.StatusNotFound {
			g.logf("guard: schedule: %v", err)
		}
		if st.NextPass != nil {
			upcoming = append(upcoming, Window{Start: st.NextPass.AOS, End: st.NextPass.LOS, Reason: "next pass"})
		}
	}
	var sv struct {
		Finished *bool `json:"finished"`
	}
	if _, err := g.getJSON(ctx, "/api/survey", &sv); err == nil && sv.Finished != nil && !*sv.Finished {
		hold(now.Add(2*g.Every), "spectrum survey running")
	}
	for _, w := range upcoming {
		start, end := w.Start, w.End
		if w.Reason != "blackout" {
			start, end = start.Add(-g.Lead), end.Add(g.Tail)
		}
		if !now.Before(start) && now.Before(end) {
			hold(end, w.Reason)
		}
	}
	g.mu.Lock()
	dev := g.DeviceID
	if dev == "" {
		g.upcoming = nil
		g.status = "disabled"
		g.mu.Unlock()
		return
	}
	g.upcoming = upcoming
	if until.IsZero() {
		g.status = "free"
	} else {
		g.status = "reserved: " + reason
	}
	g.mu.Unlock()
	if until.IsZero() {
		g.Pool.Unreserve(dev)
		return
	}
	g.Pool.Reserve(dev, until, reason)
}

// SetDevice moves the reservations to another dongle.
func (g *Guard) SetDevice(id string) {
	g.mu.Lock()
	old := g.DeviceID
	g.DeviceID = id
	g.mu.Unlock()
	if old != id {
		g.Pool.Unreserve(old)
	}
}

// Device is the dongle being guarded.
func (g *Guard) Device() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.DeviceID
}
