package trackdb

import (
	"bufio"
	"compress/gzip"
	"os"
	"reflect"
	"testing"
	"time"
)

func fixtureLines(t *testing.T) [][]byte {
	f, err := os.Open("testdata/hub-2026-10-23.jsonl.gz")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	z, _ := gzip.NewReader(f)
	var out [][]byte
	sc := bufio.NewScanner(z)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		out = append(out, append([]byte(nil), sc.Bytes()...))
	}
	return out
}

func TestStoreWALSealQuery(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	lines := fixtureLines(t)
	for _, l := range lines {
		if err := s.Add(l); err != nil {
			t.Fatal(err)
		}
	}
	s.Close()

	// Restart: the open hour comes back from the WAL.
	s, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	from, to := time.Date(2026, 10, 22, 0, 0, 0, 0, time.UTC), time.Now().Add(time.Hour)
	live := s.Live(from)
	if len(live) != 10 {
		t.Fatalf("%d aircraft after WAL replay, want 10", len(live))
	}
	var hex string
	for h := range live {
		hex = h
		break
	}
	before, err := s.Track(hex, from, to)
	if err != nil {
		t.Fatal(err)
	}

	// Seal the hour (as on the hour) and query it back from the block.
	s.mu.Lock()
	h := s.hour
	if err := s.seal(h, s.cur); err != nil {
		t.Fatal(err)
	}
	s.cur = map[string]*Builder{}
	s.mu.Unlock()
	// The fixture's records are from 2026-10-23, earlier than the WAL's
	// hour: the catalog holds them under the hour they were sealed in.
	after, err := s.Track(hex, from, to)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before.Points, after.Points) || len(after.Points) == 0 {
		t.Fatalf("%s: %d points before sealing, %d after", hex, len(before.Points), len(after.Points))
	}
	if ac := s.Aircraft(from, to, "", 0); len(ac) != 10 {
		t.Errorf("catalog lists %d aircraft, want 10", len(ac))
	}
	st := s.Stats()
	if st.Points != int64(len(lines)) || st.Files != 1 {
		t.Errorf("stats %+v (want %d points, 1 file)", st, len(lines))
	}
	t.Logf("%d records → %d bytes on disk (%.1f B/point)", st.Points, st.Bytes, st.BytesPerPoint)

	// Retention removes the hour and its catalog entries.
	s.removeHour(s.blockPath(h))
	if ac := s.Aircraft(from, to, "", 0); len(ac) != 0 {
		t.Errorf("%d aircraft left after removing the hour", len(ac))
	}
	s.Close()
}

func TestThinKeepsShape(t *testing.T) {
	b := NewBuilder("abc")
	for i := 0; i < 1000; i++ { // straight line, then a turn
		lat, lon := int32(39_000_000+i*100), int32(-80_000_000)
		if i > 500 {
			lon += int32((i - 500) * 100)
			lat = 39_050_000
		}
		b.Points = append(b.Points, Point{T: int64(i) * 500, Lat: lat, Lon: lon, Alt: 30000, Present: hasAlt})
	}
	th := Thin(b.Track, 10)
	if len(th.Points) > 10 || len(th.Points) < 3 {
		t.Errorf("thinned to %d points", len(th.Points))
	}
}
