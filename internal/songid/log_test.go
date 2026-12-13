package songid

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLogAddDedupeList(t *testing.T) {
	dir := t.TempDir()
	l, err := OpenLog(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)
	add := func(call string, freq int64, m Match, at time.Time) (Entry, bool) {
		t.Helper()
		m.At = at
		e, added, err := l.Add(freq, call, m)
		if err != nil {
			t.Fatal(err)
		}
		return e, added
	}
	song := Match{Title: "Get Lucky", Artist: "Daft Punk", Source: SourceRT}
	first, added := add("KXYZ", 101_500_000, song, t0)
	if !added || first.ID == "" || first.Call != "KXYZ" || first.FreqHz != 101_500_000 {
		t.Fatalf("%+v %v", first, added)
	}
	// The same song again on the same station within 10 minutes: not added,
	// but the better source's details are filled in.
	again, added := add("kxyz", 101_500_000, Match{Title: "GET LUCKY", Artist: "daft punk", Album: "Random Access Memories",
		Source: SourceShazam, URL: "https://www.shazam.com/track/1"}, t0.Add(4*time.Minute))
	if added || again.ID != first.ID || again.Album != "Random Access Memories" || again.URL == "" || again.Source != SourceRT {
		t.Fatalf("dedupe: %+v %v", again, added)
	}
	// RT+ sent only the title: still the same play.
	if _, added := add("KXYZ", 0, Match{Title: "Get Lucky", Source: SourceRTPlus}, t0.Add(6*time.Minute)); added {
		t.Fatal("title-only repeat was added")
	}
	// Same song on another station, and later than the window: both new.
	if _, added := add("KABC", 98_100_000, song, t0.Add(time.Minute)); !added {
		t.Fatal("other station deduped")
	}
	if _, added := add("KXYZ", 101_500_000, song, t0.Add(11*time.Minute)); !added {
		t.Fatal("after the window not added")
	}
	add("KXYZ", 101_500_000, Match{Title: "One", Artist: "U2", Source: SourceRT}, t0.Add(12*time.Minute))
	// No call sign: logged by frequency.
	add("", 88_300_000, Match{Title: "Hello", Artist: "Adele", Source: SourceShazam}, t0)

	got := l.List("KXYZ", 0)
	if len(got) != 3 || got[0].Title != "One" || got[2].ID != first.ID {
		t.Fatalf("list %+v", got)
	}
	if got := l.List("KXYZ", 2); len(got) != 2 {
		t.Fatalf("limit: %d", len(got))
	}
	if got := l.List("", 0); len(got) != 5 {
		t.Fatalf("all stations: %d", len(got))
	}
	if got := l.ListFreq(88_300_000, 0); len(got) != 1 || got[0].Title != "Hello" {
		t.Fatalf("by freq: %+v", got)
	}
	if _, _, err := l.Add(1, "X", Match{Title: "  "}); err == nil {
		t.Fatal("empty title accepted")
	}

	// Likes persist, and everything survives reopening.
	if e, err := l.SetLiked(first.ID, true); err != nil || !e.Liked {
		t.Fatal(e, err)
	}
	if _, err := l.SetLiked("nope", true); err == nil {
		t.Fatal("unknown id accepted")
	}
	l2, err := OpenLog(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	got = l2.List("KXYZ", 0)
	if len(got) != 3 || !got[2].Liked || got[2].Album != "Random Access Memories" {
		t.Fatalf("after reopen %+v", got)
	}
	// The file is JSON lines with the documented field names.
	f, _ := os.Open(filepath.Join(dir, "KXYZ.jsonl"))
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Scan()
	var raw map[string]any
	if err := json.Unmarshal(sc.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"id", "at", "freq_hz", "call", "title", "artist", "album", "source", "mbid", "url", "liked"} {
		if _, ok := raw[k]; !ok {
			t.Errorf("field %q missing", k)
		}
	}
}

func TestLogIsBoundedAndKeepsLikes(t *testing.T) {
	dir := t.TempDir()
	l, _ := OpenLog(dir, 5)
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var firstID string
	for i := 0; i < 20; i++ {
		e, _, err := l.Add(1, "KXYZ", Match{Title: "Song " + string(rune('A'+i)), Artist: "X", At: t0.Add(time.Duration(i) * time.Hour)})
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			firstID = e.ID
			l.SetLiked(e.ID, true)
		}
	}
	got := l.List("KXYZ", 0)
	if len(got) != 6 { // 5 unliked + the liked first one
		t.Fatalf("%d entries kept", len(got))
	}
	if got[len(got)-1].ID != firstID || got[0].Title != "Song T" {
		t.Fatalf("kept %+v", got)
	}
	l2, _ := OpenLog(dir, 5)
	if n := len(l2.List("KXYZ", 0)); n != 6 {
		t.Fatalf("reopened with %d", n)
	}
	if _, err := l2.SetLiked(firstID, false); err != nil {
		t.Fatal(err)
	}
	if n := len(l2.List("KXYZ", 0)); n != 5 {
		t.Fatalf("after unlike %d", n)
	}
}

func TestLogSkipsTornLine(t *testing.T) {
	dir := t.TempDir()
	line := `{"id":"a1","at":"2026-10-24T12:00:00Z","freq_hz":1,"call":"KXYZ","title":"T","artist":"A","album":"","source":"rt","mbid":"","url":"","liked":false}`
	os.WriteFile(filepath.Join(dir, "KXYZ.jsonl"), []byte(line+"\n{\"id\":\"b2\",\"at\":\"20"), 0o644)
	l, err := OpenLog(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := l.List("KXYZ", 0); len(got) != 1 || got[0].ID != "a1" {
		t.Fatalf("%+v", got)
	}
	// Appending after a torn line still yields readable lines.
	l.Add(1, "KXYZ", Match{Title: "New", Artist: "B", At: time.Date(2026, 10, 24, 13, 0, 0, 0, time.UTC)})
	l2, _ := OpenLog(dir, 0)
	if n := len(l2.List("KXYZ", 0)); n != 2 {
		t.Fatalf("%d after reopen", n)
	}
}
