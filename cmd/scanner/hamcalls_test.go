package main

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sworrl/spectranode/internal/asr"
	"github.com/sworrl/spectranode/internal/hamdb"
)

// fakeHub serves the console's licence and repeater endpoints with a
// handful of real-looking rows around Grafton WV.
func fakeHub(t *testing.T, delay time.Duration) *httptest.Server {
	lics := []map[string]any{
		{"call": "KD8FDD", "name": "Hatfield, Jason C", "class_name": "General", "city": "FAIRMONT", "state": "WV", "status": "A", "lat": 39.4654, "lon": -80.1098},
		{"call": "AF4SY", "name": "Moore, John T", "class_name": "Amateur Extra", "city": "GRAFTON", "state": "WV", "status": "A", "lat": 39.354, "lon": -80.0187},
		{"call": "K8LEB", "name": "Shingleton, Caleb", "class_name": "General", "city": "GRAFTON", "state": "WV", "status": "A", "lat": 39.354, "lon": -80.0187},
		{"call": "K8MOC", "name": "Harrison, John D", "class_name": "General", "city": "GRAFTON", "state": "WV", "status": "A", "lat": 39.354, "lon": -80.0187},
		{"call": "KD8FBD", "name": "Example, Far", "class_name": "Technician", "city": "WESTON", "state": "WV", "status": "A", "lat": 39.04, "lon": -80.47},
	}
	for _, c := range []string{"N8AAA", "N8BBB", "KC8CCC", "KE8DDD", "W8EEE", "KB8FFF", "WV8GG", "KF8HHH", "AB8II", "K8JJJ", "N8KKK", "KD8LLL", "KC8MMM", "W8NNN",
		"KE8OOO", "K8PPP", "N8QQQ", "KD8RRR", "W8SSS", "KC8TTT", "KB8UUU", "N8VVV", "KD8WWW", "K8XXX", "W8YYY", "KE8ZZZ", "KF8ABA", "N8ABB", "W8ABD", "K8ABE", "KC8ABF", "KD8ABG"} {
		lics = append(lics, map[string]any{"call": c, "name": "Ham, " + c, "city": "MORGANTOWN", "state": "WV", "status": "A", "lat": 39.63, "lon": -79.95})
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/hamdb/near", func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(delay)
		json.NewEncoder(w).Encode(map[string]any{"total": len(lics), "results": lics})
	})
	mux.HandleFunc("GET /api/hamdb/call/{call}", func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(delay)
		if r.PathValue("call") == "W1AW" {
			json.NewEncoder(w).Encode(map[string]any{"call": "W1AW", "name": "ARRL HQ", "city": "NEWINGTON", "state": "CT", "status": "A", "lat": 41.7, "lon": -72.7})
			return
		}
		http.Error(w, `{"error":"no active licence"}`, http.StatusNotFound)
	})
	mux.HandleFunc("GET /api/repeaters/near", func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(delay)
		json.NewEncoder(w).Encode(map[string]any{"results": []map[string]any{{"call": "KD8FDD", "output_hz": 147330000, "lat": 39.405132, "lon": -80.071689, "has_loc": true}}})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func testHamService(t *testing.T, trip string) *service {
	return &service{cfg: config{DataDir: t.TempDir(), TripURL: trip}, log: slog.New(slog.NewTextHandler(io.Discard, nil)), lat: 40.4406, lon: -79.9959}
}

var grafton = Hit{ID: "h1", Category: "ham_repeater", Name: "KD8FDD Grafton", FreqHz: 147330000, Mode: "NFM"}

// whisper.cpp's verbose_json words are sub-word tokens; a word starts
// with a space
func pieces(text string, p float64) []asr.Word {
	var out []asr.Word
	at := 0.0
	for _, w := range strings.Fields(text) {
		out = append(out, asr.Word{Word: " " + w, Start: at, End: at + 0.3, P: p})
		at += 0.35
	}
	return out
}

func TestHamPromptAndHeardCalls(t *testing.T) {
	srv := fakeHub(t, 0)
	s := testHamService(t, srv.URL)
	// the first call warms the cache (it may wait up to hamWaitFirst)
	pr := s.hamPrompt(grafton)
	time.Sleep(200 * time.Millisecond)
	pr = s.hamPrompt(grafton)
	if !strings.HasPrefix(pr, "KD8FDD repeater.") || !strings.Contains(pr, "AF4SY") || !strings.Contains(pr, "K8MOC") {
		t.Fatalf("prompt: %q", pr)
	}
	tok := 0
	for _, w := range strings.Fields(pr) {
		tok += estTokens(strings.Trim(w, ".,:"))
	}
	if tok > 160 {
		t.Fatalf("prompt too long (~%d tokens): %q", tok, pr)
	}
	t.Logf("prompt (~%d tokens, %d chars): %s", tok, len(pr), pr)

	text := "This is kilowatt delta eight fox trot delta delta, Grafton"
	calls := s.heardCalls(grafton, text, pieces(text, 0.55))
	if len(calls) == 0 || calls[0].Call != "KD8FDD" || calls[0].Name != "Hatfield, Jason C" || !calls[0].Licensed || calls[0].AtS == nil {
		t.Fatalf("heard: %+v", calls)
	}
	b, _ := json.Marshal(calls)
	t.Logf("heard: %s", b)

	// no word probabilities: the text alone
	calls = s.heardCalls(grafton, "AF4SY this is K8MOC", nil)
	if len(calls) != 2 {
		t.Fatalf("two calls: %+v", calls)
	}
	for _, c := range calls {
		if c.Call == "K8MOC" && c.Role != "own" || c.Call == "AF4SY" && c.Role != "called" || c.City != "GRAFTON" {
			t.Fatalf("roles/details: %+v", calls)
		}
	}

	// an exact call from far away, found by the single-call lookup
	calls = s.heardCalls(grafton, "W1AW W1AW this is W1AW", nil)
	if len(calls) == 0 || calls[0].Call != "W1AW" || !calls[0].Licensed || calls[0].State != "CT" {
		t.Fatalf("W1AW: %+v", calls)
	}

	// not ham
	if s.hamPrompt(Hit{Category: "nwr"}) != "" || s.heardCalls(Hit{Category: "frs"}, "KD8FDD", nil) != nil {
		t.Fatal("non-ham hit got calls")
	}
}

func TestHamCallsHubDown(t *testing.T) {
	srv := fakeHub(t, 4*time.Second) // a hub that hangs
	for _, trip := range []string{"", srv.URL, "http://127.0.0.1:1"} {
		s := testHamService(t, trip)
		t0 := time.Now()
		pr := s.hamPrompt(grafton)
		calls := s.heardCalls(grafton, "N8XYZ this is K8QQQ", nil)
		if el := time.Since(t0); el > 5*time.Second {
			t.Fatalf("%q: took %v", trip, el)
		}
		// the repeater's call is still known from the channel name
		if pr != "KD8FDD repeater. This is KD8FDD." {
			t.Errorf("%q: prompt %q", trip, pr)
		}
		if len(calls) != 2 || calls[0].Licensed || calls[1].Licensed {
			t.Errorf("%q: calls %+v", trip, calls)
		}
		t.Logf("%q: %v, %+v", trip, time.Since(t0).Round(time.Millisecond), calls)
		// the next clip doesn't wait again
		t1 := time.Now()
		s.hamPrompt(grafton)
		s.heardCalls(grafton, "W8ABC this is K8QQQ", nil)
		if el := time.Since(t1); el > 300*time.Millisecond {
			t.Errorf("%q: second clip waited %v", trip, el)
		}
	}
}

// TestHamCallsLive runs against the real console when HAMCALLS_TRIP is
// set (e.g. http://192.0.2.10:8090): the real list's size and speed.
func TestHamCallsLive(t *testing.T) {
	trip := os.Getenv("HAMCALLS_TRIP")
	if trip == "" {
		t.Skip("HAMCALLS_TRIP not set")
	}
	s := testHamService(t, trip)
	s.hamPrompt(grafton)
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		_, list, key := s.hamCalls().nearList(grafton, false)
		if key.va > 0 && key.vb > 0 {
			t.Logf("licensees %d (areas %s, %s)", len(list), key.a, key.b)
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Logf("prompt: %s", s.hamPrompt(grafton))
	for _, text := range []string{
		"KD8FDD repeater",
		"This is kilowatt delta eight fox trot delta delta",
		"the eight F D D",
		"K B eight F T D, mobile",
		"Good evening, this is AF4SY in Grafton",
		"K8 L E B",
	} {
		t0 := time.Now()
		calls := s.heardCalls(grafton, text, pieces(text, 0.5))
		b, _ := json.Marshal(calls)
		t.Logf("%-50q %v %s", text, time.Since(t0).Round(time.Millisecond), b)
	}
}

func TestPromptEcho(t *testing.T) {
	pr := buildHamPrompt("KD8FDD", []string{"AF4SY", "K8LEB", "K8MOC", "N8AAA", "N8BBB", "KC8CCC"})
	if !callPromptEcho(hamdb.Tokens("Checking in K8MOC, N8AAA, N8BBB, KC8CCC."), pr) {
		t.Fatalf("echo not caught: %q", pr)
	}
	if callPromptEcho(hamdb.Tokens("AF4SY this is K8MOC"), pr) {
		t.Fatal("two calls flagged as an echo")
	}
}

func TestSpeakerCallHint(t *testing.T) {
	at := 3.0
	h := Hit{ID: "h", Calls: []heardCall{
		{Call: "KD8FDD", Confidence: 0.95, Role: "repeater", Licensed: true},
		{Call: "AF4SY", Confidence: 0.9, Role: "called", Licensed: true},
		{Call: "K8MOC", Confidence: 0.8, Role: "own", Licensed: true, Name: "Harrison, John D", AtS: &at},
	}}
	c := callHintForTurn(&spkTurn{T0: 0, T1: 10}, h, 1)
	if c == nil || c.Call != "K8MOC" || c.Confidence != 0.8 {
		t.Fatalf("%+v", c)
	}
	// a second voice in the clip, after the call was said: not theirs
	if c := callHintForTurn(&spkTurn{T0: 5, T1: 10}, h, 2); c != nil {
		t.Fatalf("other turn: %+v", c)
	}
	// only the repeater and the called station: no hint
	h.Calls = h.Calls[:2]
	if c := callHintForTurn(&spkTurn{T0: 0, T1: 10}, h, 1); c != nil {
		t.Fatalf("no own call: %+v", c)
	}
}
