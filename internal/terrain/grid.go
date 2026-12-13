package terrain

import (
	"compress/gzip"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// On disk a Grid is gzip of: "SNDEM1", then zoom, x0, y0, w, h as int32
// little-endian, then w·h int16 metres row-major. Used for small committed
// crops of real tiles (test fixtures), never for synthesized ground.

const gridMagic = "SNDEM1"

// WriteGrid serialises g.
func WriteGrid(w io.Writer, g *Grid) error {
	zw := gzip.NewWriter(w)
	zw.Write([]byte(gridMagic))
	for _, v := range []int32{int32(g.Zoom), int32(g.X0), int32(g.Y0), int32(g.W), int32(g.H)} {
		binary.Write(zw, binary.LittleEndian, v)
	}
	if err := binary.Write(zw, binary.LittleEndian, g.M); err != nil {
		return err
	}
	return zw.Close()
}

// ReadGrid parses what WriteGrid wrote.
func ReadGrid(r io.Reader) (*Grid, error) {
	zr, err := gzip.NewReader(r)
	if err != nil {
		return nil, err
	}
	magic := make([]byte, len(gridMagic))
	if _, err := io.ReadFull(zr, magic); err != nil || string(magic) != gridMagic {
		return nil, errors.New("not a SpectraNode DEM grid")
	}
	var h [5]int32
	if err := binary.Read(zr, binary.LittleEndian, &h); err != nil {
		return nil, err
	}
	if h[3] <= 0 || h[4] <= 0 || int64(h[3])*int64(h[4]) > 1<<24 {
		return nil, fmt.Errorf("grid size %d×%d", h[3], h[4])
	}
	g := &Grid{Zoom: int(h[0]), X0: int(h[1]), Y0: int(h[2]), W: int(h[3]), H: int(h[4])}
	g.M = make([]int16, g.W*g.H)
	if err := binary.Read(zr, binary.LittleEndian, g.M); err != nil {
		return nil, err
	}
	return g, nil
}

// Crop copies the pixels covering a lat/lon box (plus one pixel of margin
// for bilinear sampling) out of the DEM into a Grid.
func (d *DEM) Crop(ctx context.Context, minLat, minLon, maxLat, maxLon float64) (*Grid, error) {
	ax, ay := GlobalPixel(d.Zoom, maxLat, minLon)
	bx, by := GlobalPixel(d.Zoom, minLat, maxLon)
	x0, y0 := int(ax)-2, int(ay)-2
	x1, y1 := int(bx)+2, int(by)+2
	g := &Grid{Zoom: d.Zoom, X0: x0, Y0: y0, W: x1 - x0 + 1, H: y1 - y0 + 1}
	g.M = make([]int16, g.W*g.H)
	for y := y0; y <= y1; y++ {
		for x := x0; x <= x1; x++ {
			t, err := d.tile(ctx, x/256, y/256)
			if err != nil {
				return nil, err
			}
			v, _ := t.At(x, y)
			g.M[(y-y0)*g.W+(x-x0)] = int16(v)
		}
	}
	return g, nil
}
