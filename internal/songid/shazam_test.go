package songid

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// shazamStub answers like amp.shazam.com and checks the request the way
// the HioneOS radio sends it.
func shazamStub(t *testing.T, reply []byte, status int, hits *int32) *httptest.Server {
	uuidUpper := `[0-9A-F]{8}-[0-9A-F]{4}-4[0-9A-F]{3}-[89AB][0-9A-F]{3}-[0-9A-F]{12}`
	uuidLower := `[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}`
	path := regexp.MustCompile(`^/discovery/v5/en/US/android/-/tag/` + uuidUpper + `/` + uuidLower + `$`)
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(hits, 1)
		if r.Method != http.MethodPost || !path.MatchString(r.URL.Path) {
			t.Errorf("request %s %s", r.Method, r.URL.Path)
		}
		if r.URL.RawQuery != strings.TrimPrefix(shazamQuery, "?") {
			t.Errorf("query %q", r.URL.RawQuery)
		}
		for h, v := range map[string]string{"Content-Type": "application/json", "Content-Language": "en_US", "User-Agent": "Dalvik/2.1.0 (Linux; U; Android 14)"} {
			if r.Header.Get(h) != v {
				t.Errorf("header %s = %q", h, r.Header.Get(h))
			}
		}
		var body struct {
			Timezone  string `json:"timezone"`
			Signature struct {
				URI      string `json:"uri"`
				SampleMS int64  `json:"samplems"`
			} `json:"signature"`
			Timestamp   int64          `json:"timestamp"`
			Context     map[string]any `json:"context"`
			Geolocation map[string]any `json:"geolocation"`
		}
		b, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(b, &body); err != nil {
			t.Errorf("body: %v", err)
		}
		const prefix = "data:audio/vnd.shazam.sig;base64,"
		if !strings.HasPrefix(body.Signature.URI, prefix) {
			t.Errorf("uri %q", body.Signature.URI[:min(40, len(body.Signature.URI))])
		}
		sig, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(body.Signature.URI, prefix))
		if err != nil {
			t.Errorf("signature base64: %v", err)
		} else if _, err := decodeSignature(sig); err != nil {
			t.Errorf("signature: %v", err)
		}
		if body.Signature.SampleMS != 12000 || body.Timezone == "" || body.Context == nil || body.Geolocation == nil ||
			time.Since(time.UnixMilli(body.Timestamp)) > time.Minute {
			t.Errorf("body fields %+v", body)
		}
		// Only the fingerprint goes out: the body is far smaller than 12 s
		// of 16-bit audio (384 kB).
		if len(b) > 64<<10 {
			t.Errorf("request body %d bytes", len(b))
		}
		w.WriteHeader(status)
		w.Write(reply)
	}))
}

// testdata/shazam_response.json is the real answer to the one live
// request made while writing this (TestShazamLive on 12 s of Kevin
// MacLeod's "Carefree", CC BY 3.0), trimmed to the fields read here.

func TestShazamRequestAndParse(t *testing.T) {
	var hits int32
	srv := shazamStub(t, mustRead(t, "testdata/shazam_response.json"), 200, &hits)
	defer srv.Close()
	c := ShazamClient{Endpoint: srv.URL + "/discovery/v5/en/US/android/-/tag/", Timezone: "America/Chicago"}
	m, err := c.Identify(context.Background(), synthMusic(12, 16000))
	if err != nil {
		t.Fatal(err)
	}
	if m.Title != "Música Alegre de Fondo" || m.Artist != "Musica para Videos y Presentaciones" || m.Source != SourceShazam ||
		!strings.HasPrefix(m.URL, "https://www.shazam.com/track/566579524/") {
		t.Fatalf("%+v", m)
	}
}

func TestShazamAlbumAndCover(t *testing.T) {
	m, err := parseShazam([]byte(`{"track":{"title":"T","subtitle":"A","images":{"coverart":"c1","coverarthq":"c2"},
		"sections":[{"metadata":[{"title":"Album","text":"The Album"},{"title":"Label","text":"L"}]}]}}`))
	if err != nil || m.Album != "The Album" || m.CoverURL != "c2" {
		t.Fatalf("%+v %v", m, err)
	}
}

func TestShazamNoMatch(t *testing.T) {
	var hits int32
	srv := shazamStub(t, []byte(`{"matches":[],"timestamp":1,"timezone":"UTC","tagid":"X","retryms":12000}`), 200, &hits)
	defer srv.Close()
	c := ShazamClient{Endpoint: srv.URL + "/discovery/v5/en/US/android/-/tag/"}
	if _, err := c.Identify(context.Background(), synthMusic(12, 16000)); !errors.Is(err, ErrNoMatch) {
		t.Fatalf("err %v", err)
	}
}

func TestShazamHTTPErrorIsNotNoMatch(t *testing.T) {
	var hits int32
	srv := shazamStub(t, []byte(`nope`), 429, &hits)
	defer srv.Close()
	c := ShazamClient{Endpoint: srv.URL + "/discovery/v5/en/US/android/-/tag/", Cache: NewCache(4, time.Hour)}
	_, err := c.Identify(context.Background(), synthMusic(12, 16000))
	if err == nil || errors.Is(err, ErrNoMatch) || !strings.Contains(err.Error(), "429") {
		t.Fatalf("err %v", err)
	}
	// Failures are not cached: a second press asks again.
	c.Identify(context.Background(), synthMusic(12, 16000))
	if hits != 2 {
		t.Fatalf("%d requests, want 2", hits)
	}
}

func TestShazamCacheMakesRepeatFree(t *testing.T) {
	var hits int32
	srv := shazamStub(t, mustRead(t, "testdata/shazam_response.json"), 200, &hits)
	defer srv.Close()
	c := ShazamClient{Endpoint: srv.URL + "/discovery/v5/en/US/android/-/tag/", Cache: NewCache(4, time.Hour)}
	pcm := synthMusic(12, 16000)
	a, err1 := c.Identify(context.Background(), pcm)
	b, err2 := c.Identify(context.Background(), pcm)
	if err1 != nil || err2 != nil || a.Title != b.Title || hits != 1 {
		t.Fatalf("hits %d, %v %v", hits, err1, err2)
	}
}

func TestShazamTooShortSendsNothing(t *testing.T) {
	c := ShazamClient{Endpoint: "http://127.0.0.1:1/never/"}
	if _, err := c.Identify(context.Background(), make([]int16, 2*ShazamRate)); !errors.Is(err, ErrTooShort) {
		t.Fatalf("err %v", err)
	}
}

func TestShazamBadJSON(t *testing.T) {
	if _, err := parseShazam([]byte(`<html>`)); err == nil || errors.Is(err, ErrNoMatch) {
		t.Fatalf("err %v", err)
	}
}

func TestUUID4(t *testing.T) {
	re := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	a, b := uuid4(), uuid4()
	if !re.MatchString(a) || a == b {
		t.Fatal(a, b)
	}
}

func TestShazamDocSaysUnofficial(t *testing.T) {
	// The exported function's comment must keep saying what the service
	// is; this guards against it being edited away.
	src := string(mustRead(t, "shazam.go"))
	for _, s := range []string{"unofficial third-party service", "no public API contract", "never the audio", "needs the network"} {
		if !strings.Contains(src, s) {
			t.Errorf("shazam.go no longer says %q", s)
		}
	}
}
