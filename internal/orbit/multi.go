package orbit

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	earthRadiusKm = 6371.0
	lightKmS      = 299792.458
)

// NORAD returns the catalogue number from line 1.
func (t TLE) NORAD() int {
	n, _ := strconv.Atoi(strings.TrimSpace(t.Line1[2:7]))
	return n
}

// ParseTLEs returns every valid element set in r, skipping ones that fail
// their checksum. Celestrak GP groups are 3-line sets.
func ParseTLEs(r io.Reader) ([]TLE, error) {
	var lines []string
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 1024), 1<<20)
	for sc.Scan() {
		if l := strings.TrimRight(sc.Text(), " \r\t"); l != "" {
			lines = append(lines, l)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	var out []TLE
	for i := 0; i+1 < len(lines); i++ {
		l1, l2 := lines[i], lines[i+1]
		if !strings.HasPrefix(l1, "1 ") || !strings.HasPrefix(l2, "2 ") {
			continue
		}
		if checkLine(l1) != nil || checkLine(l2) != nil {
			continue
		}
		t := TLE{Line1: l1, Line2: l2}
		if i > 0 && !strings.HasPrefix(lines[i-1], "1 ") && !strings.HasPrefix(lines[i-1], "2 ") {
			t.Name = strings.TrimSpace(strings.TrimPrefix(lines[i-1], "0 "))
		}
		ep, err := epoch(l1)
		if err != nil {
			continue
		}
		t.Epoch = ep
		out = append(out, t)
		i++
	}
	if len(out) == 0 {
		return nil, errors.New("no TLE element sets found")
	}
	return out, nil
}

// LoadAll is Load for a multi-satellite feed (a Celestrak GP group): it
// fetches every element set, caches the raw text, and falls back to the
// cache when offline, wrapping the fetch error in ErrStale.
func (s Source) LoadAll(ctx context.Context) ([]TLE, error) {
	body, netErr := s.fetchBody(ctx)
	if netErr == nil {
		ts, err := ParseTLEs(bytes.NewReader(body))
		if err == nil {
			if s.CachePath != "" {
				if err := writeFileAtomic(s.CachePath, body); err != nil {
					return ts, fmt.Errorf("fetched TLEs but cache write failed: %w", err)
				}
			}
			return ts, nil
		}
		netErr = err
	}
	if s.CachePath == "" {
		return nil, netErr
	}
	b, err := os.ReadFile(s.CachePath)
	if err != nil {
		return nil, fmt.Errorf("fetch: %v; cache: %w", netErr, err)
	}
	ts, err := ParseTLEs(bytes.NewReader(b))
	if err != nil {
		return nil, fmt.Errorf("fetch: %v; cache: %w", netErr, err)
	}
	return ts, ErrStale{netErr}
}

func (s Source) fetchBody(ctx context.Context) ([]byte, error) {
	if s.URL == "" {
		return nil, errors.New("no TLE URL configured")
	}
	if strings.HasPrefix(s.URL, "file://") {
		return os.ReadFile(strings.TrimPrefix(s.URL, "file://"))
	}
	c := s.Client
	if c == nil {
		c = &http.Client{Timeout: 60 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.URL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "SpectraNode/0.1 (+https://github.com/sworrl/spectranode)")
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: %s", s.URL, resp.Status)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 8<<20))
}

func writeFileAtomic(path string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// RangeRate is d(range)/dt in km/s at t: negative while the satellite
// approaches, positive while it recedes. It differences the range two
// seconds either side, which is plenty for Doppler on an FM channel.
func (p *Predictor) RangeRate(t time.Time) (float64, error) {
	t = t.Truncate(time.Second)
	a, err := p.LookAt(t.Add(-2 * time.Second))
	if err != nil {
		return 0, err
	}
	b, err := p.LookAt(t.Add(2 * time.Second))
	if err != nil {
		return 0, err
	}
	return (b.RangeKm - a.RangeKm) / 4, nil
}

// Doppler is the frequency heard on the ground for a transmitter on hz
// whose range rate is rrKmS: higher while it approaches.
func Doppler(hz, rrKmS float64) float64 { return hz * (1 - rrKmS/lightKmS) }

// FootprintKm is the ground radius (great-circle km) of the area that can
// see a satellite at altKm above the 0° horizon.
func FootprintKm(altKm float64) float64 {
	if altKm <= 0 {
		return 0
	}
	return earthRadiusKm * math.Acos(earthRadiusKm/(earthRadiusKm+altKm))
}
