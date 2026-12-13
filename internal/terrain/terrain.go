// Package terrain looks up ground elevation from the public AWS Terrain
// Tiles ("terrarium" PNGs, SRTM/NED/GMTED derived, ~60 m per pixel at zoom
// 11 here), fetching each tile once and caching it on disk so RF path work
// keeps going offline. Prefetch fills the cache for an area before a trip.
//
// Nothing here invents ground: a point whose tile is neither cached nor
// fetchable is an error (ErrNotCached offline), never a guess.
package terrain

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image/png"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const tileURL = "https://s3.amazonaws.com/elevation-tiles-prod/terrarium/%d/%d/%d.png"

// Attribution is what the Terrain Tiles licence asks us to show. The tiles
// are free to use with attribution to their sources (tilezen/joerd
// docs/attribution.md); in the US the source at these zooms is USGS 3DEP/NED
// (public domain), elsewhere SRTM, GMTED2010 and ETOPO1.
const Attribution = "Elevation: AWS Terrain Tiles (Mapzen/Tilezen terrarium; USGS 3DEP/NED, NASA SRTM, USGS GMTED2010, NOAA ETOPO1 — see github.com/tilezen/joerd/blob/master/docs/attribution.md)"

// AltFetch, when set, is tried before the AWS tiles: the console points it at
// atlas (USGS 3DEP 1/3" and 1" terrarium where built, the same global tiles
// elsewhere). Any error falls back to AWS.
var AltFetch func(ctx context.Context, z, x, y int) ([]byte, error)

// ErrNotCached is returned for a tile that is not on disk while Offline.
var ErrNotCached = errors.New("terrain tile not cached (offline)")

// DEM answers elevation queries in metres above mean sea level.
type DEM struct {
	Dir      string // tile cache
	Zoom     int    // 11 ≈ 60 m/px at 40° latitude
	Client   *http.Client
	Offline  bool // never fetch; missing tiles are ErrNotCached
	MaxTiles int  // decoded tiles kept in memory (128 KB each); 0 = 512

	mu    sync.Mutex
	tiles map[[2]int]*tileEntry
	tick  uint64
	fails map[[2]int]time.Time // recent fetch failures, so one dead tile is not retried per sample
}

type tileEntry struct {
	g    *Grid
	used uint64
}

func New(dir string) *DEM {
	return &DEM{Dir: dir, Zoom: 11, Client: &http.Client{Timeout: 30 * time.Second},
		tiles: map[[2]int]*tileEntry{}, fails: map[[2]int]time.Time{}}
}

// Grid is a block of terrarium pixels at one zoom, its top-left at global
// pixel (X0, Y0). A whole tile is a 256×256 Grid; a test fixture is a small
// crop of a real one.
type Grid struct {
	Zoom   int
	X0, Y0 int
	W, H   int
	M      []int16 // metres, row-major; 1 m steps are finer than the DEM is accurate
}

// At returns the height of global pixel (gx, gy), false outside the grid.
func (g *Grid) At(gx, gy int) (float64, bool) {
	x, y := gx-g.X0, gy-g.Y0
	if x < 0 || y < 0 || x >= g.W || y >= g.H {
		return 0, false
	}
	return float64(g.M[y*g.W+x]), true
}

// Elevation bilinearly interpolates within the grid; false when the four
// surrounding pixels are not all inside it.
func (g *Grid) Elevation(lat, lon float64) (float64, bool) {
	px, py := GlobalPixel(g.Zoom, lat, lon)
	x0, y0 := math.Floor(px-0.5), math.Floor(py-0.5)
	fx, fy := px-0.5-x0, py-0.5-y0
	var v [4]float64
	for i, o := range [4][2]int{{0, 0}, {1, 0}, {0, 1}, {1, 1}} {
		e, ok := g.At(int(x0)+o[0], int(y0)+o[1])
		if !ok {
			return 0, false
		}
		v[i] = e
	}
	return v[0]*(1-fx)*(1-fy) + v[1]*fx*(1-fy) + v[2]*(1-fx)*fy + v[3]*fx*fy, true
}

// DecodeTerrarium turns a terrarium PNG into a Grid with its origin at
// global pixel (x0, y0). Height = R·256 + G + B/256 − 32768.
func DecodeTerrarium(b []byte, zoom, x0, y0 int) (*Grid, error) {
	img, err := png.Decode(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	r := img.Bounds()
	g := &Grid{Zoom: zoom, X0: x0, Y0: y0, W: r.Dx(), H: r.Dy(), M: make([]int16, r.Dx()*r.Dy())}
	for y := 0; y < g.H; y++ {
		for x := 0; x < g.W; x++ {
			cr, cg, cb, _ := img.At(r.Min.X+x, r.Min.Y+y).RGBA()
			m := float64(cr>>8)*256 + float64(cg>>8) + float64(cb>>8)/256 - 32768
			g.M[y*g.W+x] = int16(math.Round(max(-32768, min(32767, m))))
		}
	}
	return g, nil
}

// GlobalPixel is the Web Mercator pixel position of lat, lon at zoom.
func GlobalPixel(zoom int, lat, lon float64) (float64, float64) {
	n := float64(int(1)<<zoom) * 256
	lr := lat * math.Pi / 180
	return (lon + 180) / 360 * n, (1 - math.Log(math.Tan(lr)+1/math.Cos(lr))/math.Pi) / 2 * n
}

// Elevation returns the bilinearly interpolated ground height at lat, lon.
func (d *DEM) Elevation(ctx context.Context, lat, lon float64) (float64, error) {
	return d.elevation(ctx, lat, lon, d.Offline)
}

func (d *DEM) elevation(ctx context.Context, lat, lon float64, offline bool) (float64, error) {
	px, py := GlobalPixel(d.Zoom, lat, lon)
	x0, y0 := math.Floor(px-0.5), math.Floor(py-0.5)
	fx, fy := px-0.5-x0, py-0.5-y0
	var v [4]float64
	for i, o := range [4][2]float64{{0, 0}, {1, 0}, {0, 1}, {1, 1}} {
		e, err := d.pixel(ctx, int(x0+o[0]), int(y0+o[1]), offline)
		if err != nil {
			return 0, err
		}
		v[i] = e
	}
	return v[0]*(1-fx)*(1-fy) + v[1]*fx*(1-fy) + v[2]*(1-fx)*fy + v[3]*fx*fy, nil
}

// ElevationCached is Elevation from tiles already on disk or in memory,
// whatever Offline says: ErrNotCached for anything else.
func (d *DEM) ElevationCached(ctx context.Context, lat, lon float64) (float64, error) {
	return d.elevation(ctx, lat, lon, true)
}

func (d *DEM) pixel(ctx context.Context, gx, gy int, offline bool) (float64, error) {
	n := 256 << d.Zoom
	gx = ((gx % n) + n) % n
	gy = max(0, min(n-1, gy))
	t, err := d.tileOpt(ctx, gx/256, gy/256, offline)
	if err != nil {
		return 0, err
	}
	e, _ := t.At(gx, gy)
	return e, nil
}

func (d *DEM) path(tx, ty int) string {
	return filepath.Join(d.Dir, fmt.Sprint(d.Zoom), fmt.Sprint(tx), fmt.Sprintf("%d.png", ty))
}

func (d *DEM) tile(ctx context.Context, tx, ty int) (*Grid, error) {
	return d.tileOpt(ctx, tx, ty, d.Offline)
}

func (d *DEM) tileOpt(ctx context.Context, tx, ty int, offline bool) (*Grid, error) {
	key := [2]int{tx, ty}
	d.mu.Lock()
	if d.tiles == nil {
		d.tiles, d.fails = map[[2]int]*tileEntry{}, map[[2]int]time.Time{}
	}
	d.tick++
	if t, ok := d.tiles[key]; ok {
		t.used = d.tick
		d.mu.Unlock()
		return t.g, nil
	}
	if at, ok := d.fails[key]; ok && !offline && time.Since(at) < time.Minute {
		d.mu.Unlock()
		return nil, fmt.Errorf("terrain tile %d/%d/%d: failed recently", d.Zoom, tx, ty)
	}
	d.mu.Unlock()
	b, err := os.ReadFile(d.path(tx, ty))
	if err != nil {
		if offline {
			return nil, fmt.Errorf("%w: %d/%d/%d", ErrNotCached, d.Zoom, tx, ty)
		}
		if b, err = d.fetch(ctx, tx, ty); err != nil {
			d.mu.Lock()
			d.fails[key] = time.Now()
			d.mu.Unlock()
			return nil, err
		}
	}
	g, err := DecodeTerrarium(b, d.Zoom, tx*256, ty*256)
	if err != nil {
		return nil, fmt.Errorf("terrain tile %d/%d/%d: %w", d.Zoom, tx, ty, err)
	}
	d.mu.Lock()
	d.tiles[key] = &tileEntry{g: g, used: d.tick}
	d.evictLocked()
	d.mu.Unlock()
	return g, nil
}

// evictLocked drops the least recently used tiles past MaxTiles.
func (d *DEM) evictLocked() {
	limit := d.MaxTiles
	if limit <= 0 {
		limit = 512
	}
	for len(d.tiles) > limit {
		var oldest [2]int
		var ou uint64 = math.MaxUint64
		for k, t := range d.tiles {
			if t.used < ou {
				oldest, ou = k, t.used
			}
		}
		delete(d.tiles, oldest)
	}
}

func (d *DEM) fetch(ctx context.Context, tx, ty int) ([]byte, error) {
	if AltFetch != nil {
		if b, err := AltFetch(ctx, d.Zoom, tx, ty); err == nil {
			if _, err := png.DecodeConfig(bytes.NewReader(b)); err == nil {
				d.store(tx, ty, b)
				return b, nil
			}
		}
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf(tileURL, d.Zoom, tx, ty), nil)
	req.Header.Set("User-Agent", "SpectraNode/1.0 (+https://github.com/sworrl/spectranode)")
	c := d.Client
	if c == nil {
		c = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	resp.Body.Close()
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("terrain tile %d/%d/%d: %s", d.Zoom, tx, ty, resp.Status)
	}
	// Decode before caching, so a truncated or HTML reply never lands on disk.
	if _, err := png.DecodeConfig(bytes.NewReader(b)); err != nil {
		return nil, fmt.Errorf("terrain tile %d/%d/%d: %w", d.Zoom, tx, ty, err)
	}
	d.store(tx, ty, b)
	return b, nil
}

func (d *DEM) store(tx, ty int, b []byte) {
	p := d.path(tx, ty)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err == nil {
		tmp := p + ".part"
		if os.WriteFile(tmp, b, 0o644) == nil {
			os.Rename(tmp, p)
		}
	}
}

// TileRange is the inclusive tile span covering a bounding box.
func (d *DEM) TileRange(minLat, minLon, maxLat, maxLon float64) (x0, y0, x1, y1 int) {
	ax, ay := GlobalPixel(d.Zoom, maxLat, minLon)
	bx, by := GlobalPixel(d.Zoom, minLat, maxLon)
	return int(ax) / 256, int(ay) / 256, int(bx) / 256, int(by) / 256
}

// PrefetchStats reports a Prefetch.
type PrefetchStats struct {
	Tiles   int    `json:"tiles"`
	Cached  int    `json:"cached"`  // already on disk
	Fetched int    `json:"fetched"` // downloaded now
	Failed  int    `json:"failed"`
	Bytes   int64  `json:"bytes"` // on disk for this area
	Error   string `json:"error,omitempty"`
}

// Prefetch downloads every tile covering the box (one pixel of margin, so
// bilinear sampling at the edge stays inside the cache). progress, when set,
// is called after each tile.
func (d *DEM) Prefetch(ctx context.Context, minLat, minLon, maxLat, maxLon float64, maxTiles int, progress func(PrefetchStats)) (PrefetchStats, error) {
	x0, y0, x1, y1 := d.TileRange(minLat, minLon, maxLat, maxLon)
	var st PrefetchStats
	st.Tiles = (x1 - x0 + 1) * (y1 - y0 + 1)
	if maxTiles > 0 && st.Tiles > maxTiles {
		return st, fmt.Errorf("area needs %d terrain tiles at zoom %d, over the %d limit", st.Tiles, d.Zoom, maxTiles)
	}
	for tx := x0; tx <= x1; tx++ {
		for ty := y0; ty <= y1; ty++ {
			if err := ctx.Err(); err != nil {
				return st, err
			}
			p := d.path(tx, ty)
			if fi, err := os.Stat(p); err == nil && fi.Size() > 0 {
				st.Cached++
				st.Bytes += fi.Size()
			} else if d.Offline {
				st.Failed++
			} else if b, err := d.fetch(ctx, tx, ty); err != nil {
				st.Failed++
				st.Error = err.Error()
			} else {
				st.Fetched++
				st.Bytes += int64(len(b))
			}
			if progress != nil {
				progress(st)
			}
		}
	}
	return st, nil
}

// Covered reports how many of the box's tiles are on disk.
func (d *DEM) Covered(minLat, minLon, maxLat, maxLon float64) (have, need int) {
	x0, y0, x1, y1 := d.TileRange(minLat, minLon, maxLat, maxLon)
	for tx := x0; tx <= x1; tx++ {
		for ty := y0; ty <= y1; ty++ {
			need++
			if fi, err := os.Stat(d.path(tx, ty)); err == nil && fi.Size() > 0 {
				have++
			}
		}
	}
	return have, need
}

// DiskBytes is the size of the tile cache at this zoom.
func (d *DEM) DiskBytes() (n int64, files int) {
	filepath.WalkDir(filepath.Join(d.Dir, fmt.Sprint(d.Zoom)), func(_ string, e os.DirEntry, err error) error {
		if err == nil && !e.IsDir() {
			if fi, err := e.Info(); err == nil {
				n += fi.Size()
				files++
			}
		}
		return nil
	})
	return n, files
}

// Elevator answers ground height queries (DEM, or a Grid fixture via GridElevator).
type Elevator interface {
	Elevation(ctx context.Context, lat, lon float64) (float64, error)
}

// GridElevator serves a single Grid; points outside it are an error.
type GridElevator struct{ G *Grid }

func (e GridElevator) Elevation(_ context.Context, lat, lon float64) (float64, error) {
	if v, ok := e.G.Elevation(lat, lon); ok {
		return v, nil
	}
	return 0, fmt.Errorf("%.5f,%.5f is outside the terrain grid", lat, lon)
}

// Sample is one point of a terrain profile.
type Sample struct {
	DistM   float64 `json:"dist_m"`
	Lat     float64 `json:"lat"`
	Lon     float64 `json:"lon"`
	GroundM float64 `json:"ground_m"`
}

// Profile samples the ground at n points (≥ 3) on the great circle from a
// to b, a first. Any missing elevation fails the whole profile: half a
// profile would look like a valley where the data simply stops.
func Profile(ctx context.Context, e Elevator, aLat, aLon, bLat, bLon float64, n int) ([]Sample, error) {
	n = max(3, n)
	total := HaversineM(aLat, aLon, bLat, bLon)
	out := make([]Sample, n)
	for i := 0; i < n; i++ {
		f := float64(i) / float64(n-1)
		lat, lon := Interpolate(aLat, aLon, bLat, bLon, f)
		g, err := e.Elevation(ctx, lat, lon)
		if err != nil {
			return nil, err
		}
		out[i] = Sample{DistM: total * f, Lat: lat, Lon: lon, GroundM: g}
	}
	return out, nil
}

const earthR = 6_371_000.0

// HaversineM is the great-circle distance in metres.
func HaversineM(aLat, aLon, bLat, bLon float64) float64 {
	r := math.Pi / 180
	dLat, dLon := (bLat-aLat)*r, (bLon-aLon)*r
	h := math.Sin(dLat/2)*math.Sin(dLat/2) + math.Cos(aLat*r)*math.Cos(bLat*r)*math.Sin(dLon/2)*math.Sin(dLon/2)
	return 2 * earthR * math.Asin(math.Min(1, math.Sqrt(h)))
}

// Interpolate is the point a fraction f of the way along the great circle,
// so a long path does not drift off the real line.
func Interpolate(aLat, aLon, bLat, bLon, f float64) (float64, float64) {
	r := math.Pi / 180
	p1, l1, p2, l2 := aLat*r, aLon*r, bLat*r, bLon*r
	s1, s2 := math.Sin((p2-p1)/2), math.Sin((l2-l1)/2)
	d := 2 * math.Asin(math.Sqrt(s1*s1+math.Cos(p1)*math.Cos(p2)*s2*s2))
	if d == 0 {
		return aLat, aLon
	}
	A, B := math.Sin((1-f)*d)/math.Sin(d), math.Sin(f*d)/math.Sin(d)
	x := A*math.Cos(p1)*math.Cos(l1) + B*math.Cos(p2)*math.Cos(l2)
	y := A*math.Cos(p1)*math.Sin(l1) + B*math.Cos(p2)*math.Sin(l2)
	z := A*math.Sin(p1) + B*math.Sin(p2)
	return math.Atan2(z, math.Sqrt(x*x+y*y)) / r, math.Atan2(y, x) / r
}
