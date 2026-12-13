package songid

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"os"
	"testing"
	"time"
)

// TestShazamLive makes one real request to the unofficial Shazam service.
// It runs only when SONGID_LIVE_SHAZAM names a 16 kHz mono WAV, and
// writes the raw response to SONGID_LIVE_OUT when that is set.
func TestShazamLive(t *testing.T) {
	path := os.Getenv("SONGID_LIVE_SHAZAM")
	if path == "" {
		t.Skip("SONGID_LIVE_SHAZAM not set (this test calls amp.shazam.com)")
	}
	pcm, rate, err := readWAV16(path)
	if err != nil {
		t.Fatal(err)
	}
	if rate != ShazamRate {
		t.Fatalf("want a 16 kHz WAV, got %d Hz", rate)
	}
	if len(pcm) > RingSeconds*ShazamRate {
		pcm = pcm[:RingSeconds*ShazamRate]
	}
	rec := &recorder{rt: http.DefaultTransport}
	c := ShazamClient{HTTP: &http.Client{Timeout: 20 * time.Second, Transport: rec}}
	t0 := time.Now()
	m, err := c.Identify(context.Background(), pcm)
	t.Logf("HTTP %d in %v, %d response bytes", rec.status, time.Since(t0).Round(time.Millisecond), len(rec.body))
	if out := os.Getenv("SONGID_LIVE_OUT"); out != "" {
		_ = os.WriteFile(out, rec.body, 0o644)
	}
	if err != nil {
		t.Fatalf("Shazam: %v", err)
	}
	t.Logf("match: %q by %q, album %q, url %s, cover %s", m.Title, m.Artist, m.Album, m.URL, m.CoverURL)
}

type recorder struct {
	rt     http.RoundTripper
	status int
	body   []byte
}

func (r *recorder) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := r.rt.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	r.status = resp.StatusCode
	r.body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(r.body))
	return resp, nil
}
