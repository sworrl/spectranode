package trackdb

import (
	"bufio"
	"compress/gzip"
	"encoding/json"
	"math"
	"math/rand"
	"os"
	"reflect"
	"sort"
	"testing"
)

// testdata/hub-2026-10-23.jsonl.gz is five minutes of the hub readsb's
// --net-json-port stream at the test station (real aircraft over WV).
func loadRecords(t *testing.T) []Record {
	f, err := os.Open("testdata/hub-2026-10-23.jsonl.gz")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	var out []Record
	sc := bufio.NewScanner(z)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		if r, err := ParseRecord(sc.Bytes()); err == nil {
			out = append(out, r)
		}
	}
	return out
}

func sparseEqual(a, b map[string]json.RawMessage) bool {
	norm := func(m map[string]json.RawMessage) map[string]string {
		o := map[string]string{}
		for k, v := range m {
			if string(v) != "null" {
				o[k] = string(v)
			}
		}
		return o
	}
	return reflect.DeepEqual(norm(a), norm(b))
}

func TestRealRoundTrip(t *testing.T) {
	recs := loadRecords(t)
	if len(recs) < 50 {
		t.Fatalf("only %d records in the fixture", len(recs))
	}
	by := map[string]*Builder{}
	orig := map[string][]Record{}
	raw := 0
	for _, r := range recs {
		if by[r.Hex] == nil {
			by[r.Hex] = NewBuilder(r.Hex)
		}
		by[r.Hex].Add(r)
		orig[r.Hex] = append(orig[r.Hex], r)
	}
	f, _ := os.Stat("testdata/hub-2026-10-23.jsonl.gz")
	enc := 0
	for hex, b := range by {
		data, err := Encode(b.Track)
		if err != nil {
			t.Fatal(err)
		}
		enc += len(data)
		tr, err := Decode(hex, data)
		if err != nil {
			t.Fatal(hex, err)
		}
		if !reflect.DeepEqual(tr.Points, b.Points) {
			t.Fatalf("%s: points differ after round trip", hex)
		}
		for i, r := range orig[hex] { // in time order already in this capture
			if !sparseEqual(tr.State(i), r.Sparse) {
				t.Fatalf("%s point %d: state %v, want %v", hex, i, tr.State(i), r.Sparse)
			}
		}
		raw += len(orig[hex])
	}
	t.Logf("%d records, %d aircraft: %d bytes encoded = %.1f B/record (gzip of the raw JSON: %.1f B/record)",
		raw, len(by), enc, float64(enc)/float64(raw), float64(f.Size())/float64(raw))
}

// A two-hour synthetic flight with irregular message timing, CPR-like
// position noise, climbs, turns and a few field changes: checks exact
// round trip and reports bytes per point for a long track.
func TestLongTrack(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	b := NewBuilder("a12345")
	lat, lon := 39.7, -80.00
	alt, gs, trk := 0.0, 0.0, 90.0
	tms := int64(1792790000000)
	sq := "1200"
	for i := 0; i < 14000; i++ { // ~2 h at ~2 positions/s
		tms += 300 + rng.Int63n(500)
		phase := float64(i) / 14000
		switch {
		case phase < 0.15:
			alt += 6 + rng.Float64()
			gs = math.Min(450, gs+0.4)
		case phase > 0.85:
			alt = math.Max(0, alt-6)
			gs = math.Max(150, gs-0.3)
		}
		if i%2000 == 0 {
			trk = math.Mod(trk+30, 360)
			sq = []string{"1200", "4523", "4523", "2311", "7000", "1200", "4523", "1200"}[i/2000]
		}
		d := gs * 0.514 * 0.55 / 111_000
		lat += d * math.Cos(trk*math.Pi/180)
		lon += d * math.Sin(trk*math.Pi/180) / math.Cos(lat*math.Pi/180)
		noise := func() float64 { return (rng.Float64() - 0.5) * 5e-5 } // ±2.5 m
		p := Point{T: tms, Lat: int32(math.Round((lat + noise()) * 1e6)), Lon: int32(math.Round((lon + noise()) * 1e6)),
			Alt: int32(math.Round(alt/25) * 25), Geom: int32(math.Round(alt/25)*25 + 975), GS: int32(gs * 10), Track: int32(trk * 100),
			Rate: int32(math.Round(rng.NormFloat64()*2) * 64), RSSI: int32(-150 - rng.Intn(80)),
			Present: hasAlt | hasGeom | hasGS | hasTrack | hasRate | hasRSSI}
		sp := map[string]json.RawMessage{"flight": json.RawMessage(`"TEST123 "`), "squawk": json.RawMessage(`"` + sq + `"`), "category": json.RawMessage(`"A3"`)}
		b.Add(Record{Hex: "a12345", Point: p, Sparse: sp})
	}
	data, err := Encode(b.Track)
	if err != nil {
		t.Fatal(err)
	}
	tr, err := Decode("a12345", data)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(tr.Points, b.Points) || !reflect.DeepEqual(tr.Events, b.Events) {
		t.Fatal("long track differs after round trip")
	}
	bpp := float64(len(data)) / float64(len(tr.Points))
	t.Logf("%d points → %d bytes = %.2f B/point (%d events)", len(tr.Points), len(data), bpp, len(tr.Events))
	if bpp > 12 {
		t.Errorf("%.1f B/point: compression is not working", bpp)
	}
}

func TestOutOfOrderInsert(t *testing.T) {
	b := NewBuilder("abc123")
	add := func(ms int64, sq string) {
		b.Add(Record{Hex: "abc123", Point: Point{T: ms, Lat: int32(ms), Lon: 1}, Sparse: map[string]json.RawMessage{"squawk": json.RawMessage(`"` + sq + `"`)}})
	}
	add(1000, "1200")
	add(2000, "1200")
	add(4000, "4523")
	add(3000, "7700") // late MLAT record
	data, _ := Encode(b.Track)
	tr, err := Decode("abc123", data)
	if err != nil {
		t.Fatal(err)
	}
	var ts []int64
	var sqs []string
	for i, p := range tr.Points {
		ts = append(ts, p.T)
		sqs = append(sqs, string(tr.State(i)["squawk"]))
	}
	if !sort.SliceIsSorted(ts, func(i, j int) bool { return ts[i] < ts[j] }) {
		t.Errorf("times %v", ts)
	}
	want := []string{`"1200"`, `"1200"`, `"7700"`, `"4523"`}
	if !reflect.DeepEqual(sqs, want) {
		t.Errorf("squawks %v, want %v", sqs, want)
	}
}
