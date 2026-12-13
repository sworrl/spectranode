package songid

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// testdata/acoustid_lookup.json is the meta=recordings+releasegroups+compress
// example response from https://acoustid.org/webservice.

func TestAcoustIDNeverCalledWithoutKey(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { atomic.AddInt32(&hits, 1) }))
	defer srv.Close()
	for _, a := range []*AcoustID{nil, {}, {Key: "  ", Endpoint: srv.URL}} {
		if a.Enabled() {
			t.Fatal("enabled without a key")
		}
		if _, err := a.Lookup(context.Background(), "AQAA", 12); !errors.Is(err, ErrNoKey) {
			t.Fatalf("Lookup: %v", err)
		}
		if _, err := a.IdentifyPCM(context.Background(), synthMusic(12, 16000), 16000); !errors.Is(err, ErrNoKey) {
			t.Fatalf("IdentifyPCM: %v", err)
		}
	}
	if hits != 0 {
		t.Fatalf("%d requests without a key", hits)
	}
}

func TestAcoustIDParseDocsExample(t *testing.T) {
	m, err := parseAcoustID(mustRead(t, "testdata/acoustid_lookup.json"), 0.5)
	if err != nil {
		t.Fatal(err)
	}
	want := Match{Title: "Lower Your Eyelids to Die With the Sun", Artist: "M83", Album: "Before the Dawn Heals Us",
		Source: SourceAcoustID, MBID: "cd2e7c47-16f5-46c6-a37c-a1eb7bf599ff",
		URL: "https://musicbrainz.org/recording/cd2e7c47-16f5-46c6-a37c-a1eb7bf599ff", Score: 1}
	m.At = time.Time{}
	if m != want {
		t.Fatalf("got  %+v\nwant %+v", m, want)
	}
}

func TestAcoustIDParseCases(t *testing.T) {
	cases := []struct {
		name, body string
		title      string
		err        error
	}{
		{"no results", `{"status":"ok","results":[]}`, "", ErrNoMatch},
		{"id only", `{"status":"ok","results":[{"id":"x","score":0.9}]}`, "", ErrNoMatch},
		{"low score", `{"status":"ok","results":[{"id":"x","score":0.2,"recordings":[{"id":"r","title":"T"}]}]}`, "", ErrNoMatch},
		{"best score wins", `{"status":"ok","results":[
			{"id":"a","score":0.6,"recordings":[{"id":"r1","title":"Second"}]},
			{"id":"b","score":0.9,"recordings":[{"id":"r2","title":"First","artists":[{"name":"A","joinphrase":" feat. "},{"name":"B"}]}]}]}`, "First", nil},
		{"api error", `{"status":"error","error":{"code":4,"message":"invalid API key"}}`, "", nil},
	}
	for _, c := range cases {
		m, err := parseAcoustID([]byte(c.body), 0.5)
		switch {
		case c.name == "api error":
			if err == nil || !strings.Contains(err.Error(), "invalid API key") {
				t.Errorf("%s: %v", c.name, err)
			}
		case c.err != nil:
			if !errors.Is(err, c.err) {
				t.Errorf("%s: %v", c.name, err)
			}
		default:
			if err != nil || m.Title != c.title {
				t.Errorf("%s: %+v %v", c.name, m, err)
			}
			if c.title == "First" && m.Artist != "A feat. B" {
				t.Errorf("artist %q", m.Artist)
			}
		}
	}
}

func TestAcoustIDRequest(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
			t.Errorf("%s %s", r.Method, r.Header.Get("Content-Type"))
		}
		if err := r.ParseForm(); err != nil {
			t.Error(err)
		}
		f := r.PostForm
		if f.Get("client") != "testkey" || f.Get("duration") != "12" || f.Get("meta") != "recordings releasegroups compress" || f.Get("format") != "json" {
			t.Errorf("form %v", f)
		}
		raw, algo, err := DecodeFingerprint(f.Get("fingerprint"))
		if err != nil || algo != 1 || len(raw) < 50 {
			t.Errorf("fingerprint: %v algo %d len %d", err, algo, len(raw))
		}
		w.Write(mustRead(t, "testdata/acoustid_lookup.json"))
	}))
	defer srv.Close()
	a := &AcoustID{Key: "testkey", Endpoint: srv.URL, Cache: NewCache(8, time.Hour)}
	pcm := synthMusic(12, 16000)
	m, err := a.IdentifyPCM(context.Background(), pcm, 16000)
	if err != nil || m.Artist != "M83" {
		t.Fatalf("%+v %v", m, err)
	}
	if _, err := a.IdentifyPCM(context.Background(), pcm, 16000); err != nil || hits != 1 {
		t.Fatalf("repeat: %v, %d requests", err, hits)
	}
}

func TestAcoustIDTooShort(t *testing.T) {
	a := &AcoustID{Key: "k", Endpoint: "http://127.0.0.1:1/"}
	if _, err := a.IdentifyPCM(context.Background(), make([]int16, 16000), 16000); !errors.Is(err, ErrTooShort) {
		t.Fatalf("err %v", err)
	}
}
