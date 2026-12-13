// Package trackdb stores every aircraft position we receive, losslessly
// and compactly, for as long as the user wants.
//
// readsb's JSON position stream gives one record per decoded position with
// the aircraft's full state. A record is split in two:
//
//   - dense fields that change at every position (time, lat, lon, baro and
//     geometric altitude, ground speed, track, vertical rate, RSSI) are kept
//     as integers at exactly the precision readsb prints, in columns;
//   - everything else (callsign, squawk, category, the nav/autopilot
//     settings, NIC/NAC/SIL, emergency, the source type...) is kept only
//     when it changes, as (point index, field, raw JSON value).
//
// Each column is predicted from what came before and only the error is
// stored, zigzag varint coded. Position uses a time-scaled straight-line
// prediction: an aircraft flying straight costs about a byte per axis per
// position however irregularly the positions arrive. The other columns
// store deltas, which are mostly zero. Each column is then DEFLATE
// compressed separately, so like values sit together. Hour blocks written
// since version 2 keep the columns raw and compress the whole block with
// zstd instead (about 20% smaller on real tracks); version 1 blocks and
// tracks still read.
//
// Nothing is rounded or dropped: decoding gives back exactly what was
// received (fields readsb derives per receiver, like range/bearing and
// message counters, are not stored; they can be recomputed).
package trackdb

import (
	"bytes"
	"compress/flate"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"math"
	"sort"
)

// Point is one received position.
type Point struct {
	T       int64  // unix ms
	Lat     int32  // 1e-6 degrees
	Lon     int32  // 1e-6 degrees
	Alt     int32  // baro altitude, ft (AltGround on the ground)
	Geom    int32  // geometric altitude, ft
	GS      int32  // 0.1 kt
	Track   int32  // 0.01 degrees
	Rate    int32  // baro vertical rate, ft/min
	RSSI    int32  // 0.1 dBFS
	Present uint16 // which optional fields are set (has*)
}

// Optional field bits.
const (
	hasAlt uint16 = 1 << iota
	hasGeom
	hasGS
	hasTrack
	hasRate
	hasRSSI
	onGround
)

// AltGround marks a position reported on the ground.
const AltGround = math.MinInt32

// Event is a sparse field change taking effect at point Index.
type Event struct {
	Index int             `json:"i"`
	Field string          `json:"f"`
	Value json.RawMessage `json:"v"`
}

// Track is one aircraft's points in time order plus its field changes.
type Track struct {
	Hex    string
	Points []Point
	Events []Event
}

// dense and derived keys of a readsb record; every other key is sparse.
var denseKeys = map[string]bool{"now": true, "hex": true, "lat": true, "lon": true, "alt_baro": true, "alt_geom": true,
	"gs": true, "track": true, "baro_rate": true, "rssi": true,
	// derived per receiver or per poll, recomputable: not stored
	"seen": true, "seen_pos": true, "messages": true, "r_dst": true, "r_dir": true}

func scaled(v any, scale float64) (int32, bool) {
	f, ok := v.(float64)
	if !ok {
		return 0, false
	}
	return int32(math.Round(f * scale)), true
}

// Record is one decoded readsb JSON position record.
type Record struct {
	Hex    string
	Point  Point
	Sparse map[string]json.RawMessage
}

// ParseRecord reads one line of readsb's --net-json-port stream. Records
// without a position are rejected.
func ParseRecord(line []byte) (Record, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(line, &m); err != nil {
		return Record{}, err
	}
	get := func(k string) any {
		var v any
		if raw, ok := m[k]; ok {
			json.Unmarshal(raw, &v)
		}
		return v
	}
	r := Record{Sparse: map[string]json.RawMessage{}}
	hex, _ := get("hex").(string)
	if hex == "" {
		return r, errors.New("no hex")
	}
	r.Hex = hex
	now, ok := get("now").(float64)
	lat, ok1 := scaled(get("lat"), 1e6)
	lon, ok2 := scaled(get("lon"), 1e6)
	if !ok || !ok1 || !ok2 {
		return r, errors.New("no position")
	}
	p := Point{T: int64(math.Round(now * 1000)), Lat: lat, Lon: lon}
	switch a := get("alt_baro").(type) {
	case float64:
		p.Alt, p.Present = int32(math.Round(a)), p.Present|hasAlt
	case string:
		if a == "ground" {
			p.Alt, p.Present = AltGround, p.Present|hasAlt|onGround
		}
	}
	set := func(k string, scale float64, bit uint16, dst *int32) {
		if v, ok := scaled(get(k), scale); ok {
			*dst = v
			p.Present |= bit
		}
	}
	set("alt_geom", 1, hasGeom, &p.Geom)
	set("gs", 10, hasGS, &p.GS)
	set("track", 100, hasTrack, &p.Track)
	p.Track %= 36000 // 359.999° prints as 360.00
	set("baro_rate", 1, hasRate, &p.Rate)
	set("rssi", 10, hasRSSI, &p.RSSI)
	r.Point = p
	for k, v := range m {
		if !denseKeys[k] {
			r.Sparse[k] = v
		}
	}
	return r, nil
}

// ---------------------------------------------------------------- encode

func zz(v int64) uint64   { return uint64((v << 1) ^ (v >> 63)) }
func unzz(u uint64) int64 { return int64(u>>1) ^ -int64(u&1) }

type col struct{ b []byte }

func (c *col) put(v int64)   { c.b = binary.AppendUvarint(c.b, zz(v)) }
func (c *col) putU(v uint64) { c.b = binary.AppendUvarint(c.b, v) }

// predict extrapolates a straight line through (t0,v0),(t1,v1) to t2.
func predict(v0, v1 int64, t0, t1, t2 int64) int64 {
	dt := t1 - t0
	if dt <= 0 {
		return v1
	}
	n := (v1 - v0) * (t2 - t1)
	// round half away from zero, identically on both sides
	if n >= 0 {
		return v1 + (n+dt/2)/dt
	}
	return v1 - (-n+dt/2)/dt
}

// ncols is the number of columns in an encoded track.
const ncols = 11

// Encode packs a track (points must be in time order), each column
// DEFLATE compressed (version 1, readable on its own).
func Encode(tr Track) ([]byte, error) { return encode(tr, true) }

// encodeRaw packs a track with its columns left uncompressed (version 2):
// blocks written since the lossless pass compress all their tracks
// together with zstd, which on the station's own tracks is about 20%
// smaller than DEFLATE per column (small columns pay DEFLATE's and
// zstd's per-stream costs every time).
func encodeRaw(tr Track) ([]byte, error) { return encode(tr, false) }

func encode(tr Track, compress bool) ([]byte, error) {
	var c [ncols]col
	const (
		cT = iota
		cLat
		cLon
		cPres
		cAlt
		cGeom
		cGS
		cTrk
		cRate
		cRSSI
		cEvt
	)
	var prev Point
	var lastAlt, lastGeomDiff, lastGS, lastTrk, lastRate, lastRSSI int64
	var t0, t1, la0, la1, lo0, lo1 int64
	var dt0 int64
	for i, p := range tr.Points {
		switch i {
		case 0:
			c[cT].put(p.T)
			c[cLat].put(int64(p.Lat))
			c[cLon].put(int64(p.Lon))
		case 1:
			dt := p.T - t1
			c[cT].put(dt)
			c[cLat].put(int64(p.Lat) - la1)
			c[cLon].put(int64(p.Lon) - lo1)
			dt0 = dt
		default:
			dt := p.T - t1
			c[cT].put(dt - dt0)
			dt0 = dt
			c[cLat].put(int64(p.Lat) - predict(la0, la1, t0, t1, p.T))
			c[cLon].put(int64(p.Lon) - predict(lo0, lo1, t0, t1, p.T))
		}
		t0, t1 = t1, p.T
		la0, la1 = la1, int64(p.Lat)
		lo0, lo1 = lo1, int64(p.Lon)
		c[cPres].putU(uint64(p.Present ^ prev.Present))
		if p.Present&hasAlt != 0 && p.Present&onGround == 0 {
			c[cAlt].put(int64(p.Alt) - lastAlt)
			lastAlt = int64(p.Alt)
		}
		if p.Present&hasGeom != 0 {
			// geometric minus baro altitude drifts slowly
			d := int64(p.Geom) - lastAlt
			c[cGeom].put(d - lastGeomDiff)
			lastGeomDiff = d
		}
		if p.Present&hasGS != 0 {
			c[cGS].put(int64(p.GS) - lastGS)
			lastGS = int64(p.GS)
		}
		if p.Present&hasTrack != 0 {
			d := int64(p.Track) - lastTrk
			if d > 18000 { // shortest way round
				d -= 36000
			} else if d < -18000 {
				d += 36000
			}
			c[cTrk].put(d)
			lastTrk = int64(p.Track)
		}
		if p.Present&hasRate != 0 {
			c[cRate].put(int64(p.Rate) - lastRate)
			lastRate = int64(p.Rate)
		}
		if p.Present&hasRSSI != 0 {
			c[cRSSI].put(int64(p.RSSI) - lastRSSI)
			lastRSSI = int64(p.RSSI)
		}
		prev = p
	}
	// Events: field names once, then (index delta, field id, value).
	names := map[string]int{}
	var nameList []string
	lastIdx := 0
	for _, e := range tr.Events {
		id, ok := names[e.Field]
		if !ok {
			id = len(nameList)
			names[e.Field] = id
			nameList = append(nameList, e.Field)
		}
		c[cEvt].putU(uint64(e.Index - lastIdx))
		lastIdx = e.Index
		c[cEvt].putU(uint64(id))
		c[cEvt].putU(uint64(len(e.Value)))
		c[cEvt].b = append(c[cEvt].b, e.Value...)
	}
	var out bytes.Buffer
	if compress {
		out.WriteByte(1) // version: DEFLATE columns
	} else {
		out.WriteByte(2) // version: raw columns, the block is compressed
	}
	writeUvarint(&out, uint64(len(tr.Points)))
	writeUvarint(&out, uint64(len(tr.Events)))
	writeUvarint(&out, uint64(len(nameList)))
	for _, n := range nameList {
		writeUvarint(&out, uint64(len(n)))
		out.WriteString(n)
	}
	for i := range c {
		z := c[i].b
		if compress {
			var err error
			if z, err = deflate(c[i].b); err != nil {
				return nil, err
			}
		}
		writeUvarint(&out, uint64(len(z)))
		out.Write(z)
	}
	return out.Bytes(), nil
}

func writeUvarint(w *bytes.Buffer, v uint64) {
	var b [binary.MaxVarintLen64]byte
	w.Write(b[:binary.PutUvarint(b[:], v)])
}

func deflate(b []byte) ([]byte, error) {
	if len(b) == 0 {
		return nil, nil
	}
	var buf bytes.Buffer
	w, _ := flate.NewWriter(&buf, flate.BestCompression)
	if _, err := w.Write(b); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func inflate(b []byte) ([]byte, error) {
	if len(b) == 0 {
		return nil, nil
	}
	return io.ReadAll(flate.NewReader(bytes.NewReader(b)))
}

// ---------------------------------------------------------------- decode

type rd struct {
	b   []byte
	err error
}

func (r *rd) u() uint64 {
	if r.err != nil {
		return 0
	}
	v, n := binary.Uvarint(r.b)
	if n <= 0 {
		r.err = errors.New("trackdb: truncated column")
		return 0
	}
	r.b = r.b[n:]
	return v
}

func (r *rd) s() int64 { return unzz(r.u()) }

// Decode unpacks a track encoded by Encode.
func Decode(hex string, data []byte) (Track, error) {
	tr := Track{Hex: hex}
	hdr := &rd{b: data}
	if len(data) == 0 || (data[0] != 1 && data[0] != 2) {
		return tr, errors.New("trackdb: unknown track version")
	}
	raw := data[0] == 2
	hdr.b = hdr.b[1:]
	np, ne, nn := int(hdr.u()), int(hdr.u()), int(hdr.u())
	names := make([]string, nn)
	for i := range names {
		l := int(hdr.u())
		if hdr.err != nil || l > len(hdr.b) {
			return tr, errors.New("trackdb: bad field names")
		}
		names[i], hdr.b = string(hdr.b[:l]), hdr.b[l:]
	}
	var c [ncols]*rd
	for i := range c {
		l := int(hdr.u())
		if hdr.err != nil || l > len(hdr.b) {
			return tr, errors.New("trackdb: bad column")
		}
		col := hdr.b[:l]
		if !raw {
			var err error
			if col, err = inflate(col); err != nil {
				return tr, err
			}
		}
		c[i], hdr.b = &rd{b: col}, hdr.b[l:]
	}
	const (
		cT = iota
		cLat
		cLon
		cPres
		cAlt
		cGeom
		cGS
		cTrk
		cRate
		cRSSI
		cEvt
	)
	tr.Points = make([]Point, np)
	var pres uint16
	var lastAlt, lastGeomDiff, lastGS, lastTrk, lastRate, lastRSSI int64
	var t0, t1, la0, la1, lo0, lo1, dt0 int64
	for i := range tr.Points {
		p := &tr.Points[i]
		switch i {
		case 0:
			p.T, p.Lat, p.Lon = c[cT].s(), int32(c[cLat].s()), int32(c[cLon].s())
		case 1:
			dt := c[cT].s()
			p.T = t1 + dt
			dt0 = dt
			p.Lat, p.Lon = int32(la1+c[cLat].s()), int32(lo1+c[cLon].s())
		default:
			dt := dt0 + c[cT].s()
			p.T = t1 + dt
			dt0 = dt
			p.Lat = int32(predict(la0, la1, t0, t1, p.T) + c[cLat].s())
			p.Lon = int32(predict(lo0, lo1, t0, t1, p.T) + c[cLon].s())
		}
		t0, t1 = t1, p.T
		la0, la1 = la1, int64(p.Lat)
		lo0, lo1 = lo1, int64(p.Lon)
		pres ^= uint16(c[cPres].u())
		p.Present = pres
		if pres&hasAlt != 0 {
			if pres&onGround != 0 {
				p.Alt = AltGround
			} else {
				lastAlt += c[cAlt].s()
				p.Alt = int32(lastAlt)
			}
		}
		if pres&hasGeom != 0 {
			lastGeomDiff += c[cGeom].s()
			p.Geom = int32(lastAlt + lastGeomDiff)
		}
		if pres&hasGS != 0 {
			lastGS += c[cGS].s()
			p.GS = int32(lastGS)
		}
		if pres&hasTrack != 0 {
			lastTrk = (lastTrk + c[cTrk].s() + 36000) % 36000
			p.Track = int32(lastTrk)
		}
		if pres&hasRate != 0 {
			lastRate += c[cRate].s()
			p.Rate = int32(lastRate)
		}
		if pres&hasRSSI != 0 {
			lastRSSI += c[cRSSI].s()
			p.RSSI = int32(lastRSSI)
		}
	}
	idx := 0
	for i := 0; i < ne; i++ {
		idx += int(c[cEvt].u())
		id := int(c[cEvt].u())
		l := int(c[cEvt].u())
		if c[cEvt].err != nil || id >= len(names) || l > len(c[cEvt].b) {
			return tr, errors.New("trackdb: bad event")
		}
		v := append(json.RawMessage(nil), c[cEvt].b[:l]...)
		c[cEvt].b = c[cEvt].b[l:]
		tr.Events = append(tr.Events, Event{Index: idx, Field: names[id], Value: v})
	}
	for _, r := range c {
		if r.err != nil {
			return tr, r.err
		}
	}
	return tr, nil
}

// ---------------------------------------------------------------- building

// Builder accumulates one aircraft's records into a Track, turning the
// sparse fields into change events.
type Builder struct {
	Track
	last map[string]string
}

// NewBuilder starts a track.
func NewBuilder(hex string) *Builder {
	return &Builder{Track: Track{Hex: hex}, last: map[string]string{}}
}

// Add appends a record (records must arrive in time order; an older one
// is inserted in place).
func (b *Builder) Add(r Record) {
	if n := len(b.Points); n > 0 && r.Point.T < b.Points[n-1].T {
		b.insert(r)
		return
	}
	i := len(b.Points)
	b.Points = append(b.Points, r.Point)
	b.addEvents(i, r.Sparse)
}

func (b *Builder) addEvents(i int, sparse map[string]json.RawMessage) {
	keys := make([]string, 0, len(sparse))
	for k := range sparse {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := string(sparse[k])
		if b.last[k] == v {
			continue
		}
		b.last[k] = v
		b.Events = append(b.Events, Event{Index: i, Field: k, Value: json.RawMessage(v)})
	}
	// A field that disappears is recorded as null.
	for k, v := range b.last {
		if _, ok := sparse[k]; !ok && v != "null" {
			b.last[k] = "null"
			b.Events = append(b.Events, Event{Index: i, Field: k, Value: json.RawMessage("null")})
		}
	}
}

// insert places an out-of-order record (rare: MLAT results arrive late).
// Its sparse fields take effect at its index and the previous values are
// restored at the next point, so later points keep the state they had.
func (b *Builder) insert(r Record) {
	i := sort.Search(len(b.Points), func(i int) bool { return b.Points[i].T > r.Point.T })
	before := b.Track.State(i - 1)
	b.Points = append(b.Points, Point{})
	copy(b.Points[i+1:], b.Points[i:])
	b.Points[i] = r.Point
	var head, tail []Event
	for _, e := range b.Events {
		if e.Index >= i {
			e.Index++
			tail = append(tail, e)
		} else {
			head = append(head, e)
		}
	}
	keys := map[string]bool{}
	for k := range r.Sparse {
		keys[k] = true
	}
	for k := range before {
		keys[k] = true
	}
	names := make([]string, 0, len(keys))
	for k := range keys {
		names = append(names, k)
	}
	sort.Strings(names)
	var add, restore []Event
	for _, k := range names {
		now, ok := r.Sparse[k]
		if !ok {
			now = json.RawMessage("null")
		}
		old, had := before[k]
		if !had {
			old = json.RawMessage("null")
		}
		if string(now) == string(old) {
			continue
		}
		add = append(add, Event{Index: i, Field: k, Value: now})
		restore = append(restore, Event{Index: i + 1, Field: k, Value: old})
	}
	b.Events = append(append(append(head, add...), restore...), tail...)
}

// State is the full field set in force at point i, for display.
func (tr Track) State(i int) map[string]json.RawMessage {
	st := map[string]json.RawMessage{}
	for _, e := range tr.Events {
		if e.Index > i {
			break
		}
		if string(e.Value) == "null" {
			delete(st, e.Field)
		} else {
			st[e.Field] = e.Value
		}
	}
	return st
}

// JSON renders a point as [t_ms, lat, lon, alt|"ground"|null, gs, track,
// rate, geom, rssi] with nulls for absent fields.
func (p Point) JSON() []any {
	f := func(bit uint16, v int32, scale float64) any {
		if p.Present&bit == 0 {
			return nil
		}
		if scale == 1 {
			return v
		}
		return float64(v) / scale
	}
	var alt any
	switch {
	case p.Present&onGround != 0:
		alt = "ground"
	case p.Present&hasAlt != 0:
		alt = p.Alt
	}
	return []any{p.T, float64(p.Lat) / 1e6, float64(p.Lon) / 1e6, alt,
		f(hasGS, p.GS, 10), f(hasTrack, p.Track, 100), f(hasRate, p.Rate, 1), f(hasGeom, p.Geom, 1), f(hasRSSI, p.RSSI, 10)}
}

// Field names a column of Point.JSON, for API consumers.
var Fields = []string{"t_ms", "lat", "lon", "alt_baro", "gs", "track", "baro_rate", "alt_geom", "rssi"}

func (p Point) String() string {
	b, _ := json.Marshal(p.JSON())
	return string(b)
}
