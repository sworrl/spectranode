// Package orbit predicts satellite passes from TLEs using SGP4
// (github.com/joshuaferrara/go-satellite, a pure-Go port of satellite.js).
package orbit

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// TLE is a validated two-line element set with an optional name line.
type TLE struct {
	Name  string    `json:"name"`
	Line1 string    `json:"line1"`
	Line2 string    `json:"line2"`
	Epoch time.Time `json:"epoch"`
}

// ParseTLE extracts the first valid element set from r. It accepts both
// 2-line and 3-line (named) formats, as served by Celestrak.
func ParseTLE(r io.Reader) (TLE, error) {
	var lines []string
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		if l := strings.TrimRight(sc.Text(), " \r\t"); l != "" {
			lines = append(lines, l)
		}
	}
	if err := sc.Err(); err != nil {
		return TLE{}, err
	}
	for i := 0; i+1 < len(lines); i++ {
		l1, l2 := lines[i], lines[i+1]
		if !strings.HasPrefix(l1, "1 ") || !strings.HasPrefix(l2, "2 ") {
			continue
		}
		if err := checkLine(l1); err != nil {
			return TLE{}, fmt.Errorf("line 1: %w", err)
		}
		if err := checkLine(l2); err != nil {
			return TLE{}, fmt.Errorf("line 2: %w", err)
		}
		t := TLE{Line1: l1, Line2: l2}
		if i > 0 && !strings.HasPrefix(lines[i-1], "2 ") {
			t.Name = strings.TrimSpace(strings.TrimPrefix(lines[i-1], "0 "))
		}
		ep, err := epoch(l1)
		if err != nil {
			return TLE{}, err
		}
		t.Epoch = ep
		return t, nil
	}
	return TLE{}, errors.New("no TLE element set found")
}

// checkLine verifies length and the modulo-10 checksum; go-satellite
// does not validate input and silently produces garbage on bad lines.
func checkLine(l string) error {
	if len(l) != 69 {
		return fmt.Errorf("length %d, want 69", len(l))
	}
	sum := 0
	for _, c := range l[:68] {
		switch {
		case c >= '0' && c <= '9':
			sum += int(c - '0')
		case c == '-':
			sum++
		}
	}
	if want := int(l[68] - '0'); sum%10 != want {
		return fmt.Errorf("checksum %d, want %d", sum%10, want)
	}
	return nil
}

func epoch(l1 string) (time.Time, error) {
	var yy int
	var day float64
	if _, err := fmt.Sscanf(strings.TrimSpace(l1[18:20]), "%d", &yy); err != nil {
		return time.Time{}, fmt.Errorf("epoch year: %w", err)
	}
	if _, err := fmt.Sscanf(strings.TrimSpace(l1[20:32]), "%f", &day); err != nil {
		return time.Time{}, fmt.Errorf("epoch day: %w", err)
	}
	year := 2000 + yy
	if yy >= 57 {
		year = 1900 + yy
	}
	start := time.Date(year, 1, 1, 0, 0, 0, 0, time.UTC)
	return start.Add(time.Duration((day - 1) * float64(24*time.Hour))), nil
}

// Source fetches a TLE from a URL and caches it on disk so the service
// keeps predicting passes when offline (field deployments).
type Source struct {
	URL       string // e.g. Celestrak gp.php?CATNR=25544&FORMAT=TLE
	CachePath string
	Client    *http.Client
}

// Load tries the network first, then the cache.
func (s Source) Load(ctx context.Context) (TLE, error) {
	t, netErr := s.fetch(ctx)
	if netErr == nil {
		if s.CachePath != "" {
			if err := s.writeCache(t); err != nil {
				return t, fmt.Errorf("fetched TLE but cache write failed: %w", err)
			}
		}
		return t, nil
	}
	if s.CachePath == "" {
		return TLE{}, netErr
	}
	f, err := os.Open(s.CachePath)
	if err != nil {
		return TLE{}, fmt.Errorf("fetch: %v; cache: %w", netErr, err)
	}
	defer f.Close()
	t, err = ParseTLE(f)
	if err != nil {
		return TLE{}, fmt.Errorf("fetch: %v; cache: %w", netErr, err)
	}
	return t, fmt.Errorf("using cached TLE (epoch %s): %w", t.Epoch.Format(time.RFC3339), ErrStale{netErr})
}

// ErrStale wraps a fetch error when Load fell back to the cache.
type ErrStale struct{ Err error }

func (e ErrStale) Error() string { return "network fetch failed: " + e.Err.Error() }
func (e ErrStale) Unwrap() error { return e.Err }

func (s Source) fetch(ctx context.Context) (TLE, error) {
	if s.URL == "" {
		return TLE{}, errors.New("no TLE URL configured")
	}
	if strings.HasPrefix(s.URL, "file://") {
		f, err := os.Open(strings.TrimPrefix(s.URL, "file://"))
		if err != nil {
			return TLE{}, err
		}
		defer f.Close()
		return ParseTLE(f)
	}
	c := s.Client
	if c == nil {
		c = &http.Client{Timeout: 30 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.URL, nil)
	if err != nil {
		return TLE{}, err
	}
	req.Header.Set("User-Agent", "SpectraNode/0.1 (+https://github.com/sworrl/spectranode)")
	resp, err := c.Do(req)
	if err != nil {
		return TLE{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return TLE{}, fmt.Errorf("GET %s: %s", s.URL, resp.Status)
	}
	return ParseTLE(io.LimitReader(resp.Body, 64<<10))
}

func (s Source) writeCache(t TLE) error {
	if err := os.MkdirAll(filepath.Dir(s.CachePath), 0o755); err != nil {
		return err
	}
	tmp := s.CachePath + ".tmp"
	body := fmt.Sprintf("%s\n%s\n%s\n", t.Name, t.Line1, t.Line2)
	if err := os.WriteFile(tmp, []byte(body), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, s.CachePath)
}
