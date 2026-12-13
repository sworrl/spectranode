package lossless

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"
)

// PassGuard keeps background compression clear of satellite passes. It
// polls the pass recorder (iss-sstv /api/status and /api/schedule) and is
// busy from Margin before each chosen pass's start to Margin after its
// stop, while anything is recording, and whenever the recorder can't be
// reached (the safe default).
type PassGuard struct {
	URL    string
	Margin time.Duration

	mu     sync.Mutex
	wins   []passWindow
	state  string
	polled time.Time
	err    error
}

type passWindow struct {
	Name        string
	Start, Stop time.Time
}

// NewPassGuard watches the recorder at url (e.g. http://iss-sstv:8080).
func NewPassGuard(url string) *PassGuard { return &PassGuard{URL: url, Margin: 10 * time.Minute} }

// Run polls until ctx ends.
func (g *PassGuard) Run(ctx context.Context) {
	c := &http.Client{Timeout: 10 * time.Second}
	for {
		g.poll(ctx, c)
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Minute):
		}
	}
}

func (g *PassGuard) poll(ctx context.Context, c *http.Client) {
	var st struct {
		State string `json:"state"`
	}
	var sched []struct {
		Name   string    `json:"name"`
		Start  time.Time `json:"start"`
		Stop   time.Time `json:"stop"`
		AOS    time.Time `json:"aos"`
		LOS    time.Time `json:"los"`
		Chosen bool      `json:"chosen"`
		Status string    `json:"status"`
	}
	err := getJSON(ctx, c, g.URL+"/api/status", &st)
	if err == nil {
		err = getJSON(ctx, c, g.URL+"/api/schedule", &sched)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.err = err
	if err != nil {
		return
	}
	g.state, g.polled, g.wins = st.State, time.Now(), nil
	for _, p := range sched {
		if !p.Chosen && p.Status != "recording" {
			continue
		}
		w := passWindow{Name: p.Name, Start: p.Start, Stop: p.Stop}
		if w.Start.IsZero() {
			w.Start, w.Stop = p.AOS, p.LOS
		}
		g.wins = append(g.wins, w)
	}
}

func getJSON(ctx context.Context, c *http.Client, url string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", url, resp.Status)
	}
	return json.NewDecoder(resp.Body).Decode(v)
}

// Busy returns why work must wait now, or "".
func (g *PassGuard) Busy() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.polled.IsZero() || time.Since(g.polled) > 5*time.Minute {
		return "waiting to hear from the pass recorder"
	}
	return PassBusy(g.state, g.wins, time.Now(), g.Margin)
}

// PassBusy is the shared rule: recording now, or within margin of a pass.
func PassBusy(state string, wins []passWindow, now time.Time, margin time.Duration) string {
	if state == "recording" {
		return "satellite pass recording"
	}
	for _, w := range wins {
		if now.After(w.Start.Add(-margin)) && now.Before(w.Stop.Add(margin)) {
			return fmt.Sprintf("%s pass at %s", w.Name, w.Start.Local().Format("15:04"))
		}
	}
	return ""
}

// PassWindow is exported for the recorder's own guard.
type PassWindow = passWindow

// Window makes a PassWindow.
func Window(name string, start, stop time.Time) PassWindow {
	return passWindow{Name: name, Start: start, Stop: stop}
}
