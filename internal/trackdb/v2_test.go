package trackdb

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// Blocks are written as version 2 (raw columns, whole block zstd) and
// every track decodes exactly as it went in; version 1 tracks still read.
func TestBlockV2RoundTrip(t *testing.T) {
	tr := Track{Hex: "a1b2c3"}
	for i := 0; i < 500; i++ {
		tr.Points = append(tr.Points, Point{T: int64(1_700_000_000_000 + i*1000), Lat: int32(39_700_000 + i*37), Lon: int32(-80_068_000 + i*51),
			Alt: int32(30_000 + i), GS: 4500, Track: 9000, RSSI: -150, Present: hasAlt | hasGS | hasTrack | hasRSSI})
	}
	s := &Store{dir: t.TempDir()}
	if _, err := s.writeBlock(480_000, []Track{tr}, false); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(s.blockPath(480_000))
	if err != nil || b[4] != 2 {
		t.Fatalf("not a v2 block: %v %v", err, b[:5])
	}
	blk, err := readBlock(s.blockPath(480_000))
	if err != nil {
		t.Fatal(err)
	}
	got, ok, err := blk.track(tr.Hex)
	if !ok || err != nil || !reflect.DeepEqual(got.Points, tr.Points) {
		t.Fatalf("v2 track differs: %v %v", ok, err)
	}
	v1, err := Encode(tr)
	if err != nil || v1[0] != 1 {
		t.Fatal("Encode no longer writes version 1")
	}
	back, err := Decode(tr.Hex, v1)
	if err != nil || !reflect.DeepEqual(back.Points, tr.Points) {
		t.Fatal("v1 decode differs")
	}
}

// Real blocks from the station (TRACKDB_REAL=dir): every v1 track rewritten
// into a v2 block decodes to the same track.
func TestRealBlocksV2(t *testing.T) {
	dir := os.Getenv("TRACKDB_REAL")
	if dir == "" {
		t.Skip("TRACKDB_REAL not set")
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*", "*", "*", "*.trk"))
	var before, after int64
	for i, f := range files {
		blk, err := readBlock(f)
		if err != nil {
			t.Fatal(err)
		}
		var trs []Track
		for _, e := range blk.entries {
			tr, _, err := blk.track(e.Hex)
			if err != nil {
				t.Fatal(err)
			}
			trs = append(trs, tr)
		}
		s := &Store{dir: t.TempDir()}
		if _, err := s.writeBlock(int64(i), trs, blk.thinned); err != nil {
			t.Fatal(err)
		}
		nb, err := readBlock(s.blockPath(int64(i)))
		if err != nil {
			t.Fatal(err)
		}
		for _, tr := range trs {
			got, _, err := nb.track(tr.Hex)
			if err != nil || !reflect.DeepEqual(got, tr) {
				t.Fatalf("%s %s differs", f, tr.Hex)
			}
		}
		fi, _ := os.Stat(f)
		ni, _ := os.Stat(s.blockPath(int64(i)))
		before += fi.Size()
		after += ni.Size()
	}
	t.Logf("%d blocks: v1 %d bytes, v2 %d bytes (%.1f%%)", len(files), before, after, 100*float64(after)/float64(max(1, before)))
}
