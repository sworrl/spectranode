package sstv

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"math/rand"
	"os"
	"testing"
)

// synth builds a phase-continuous FSK audio signal sample by sample.
type synth struct {
	fs    float64
	skew  float64 // transmitter clock error: >1 means slow
	t     float64 // ideal time already emitted, s
	n     int
	phase float64
	out   []float64
}

func (s *synth) tone(hz, dur float64) {
	s.t += dur
	end := int(math.Round(s.t * s.skew * s.fs))
	for ; s.n < end; s.n++ {
		s.phase += 2 * math.Pi * hz / s.fs
		s.out = append(s.out, 0.5*math.Sin(s.phase))
	}
}

func (s *synth) vis(code int) {
	s.tone(1900, 0.3)
	s.tone(1200, 0.01)
	s.tone(1900, 0.3)
	s.tone(1200, 0.03)
	parity := 0
	for i := 0; i < 7; i++ {
		bit := code >> i & 1
		parity ^= bit
		s.tone(map[int]float64{0: 1300, 1: 1100}[bit], 0.03)
	}
	s.tone(map[int]float64{0: 1300, 1: 1100}[parity], 0.03)
	s.tone(1200, 0.03)
}

// pd encodes img in mode m, dropping the sync pulses in drop.
func (s *synth) pd(m Mode, img image.Image, drop map[int]bool) {
	s.vis(m.VIS)
	px := func(v float64) float64 { return 1500 + v/255*800 }
	for line := 0; line < m.Lines(); line++ {
		if drop[line] {
			s.tone(1500, syncSec) // faded: no sync
		} else {
			s.tone(1200, syncSec)
		}
		s.tone(1500, porchSec)
		var y0, y1, cr, cb []float64
		for x := 0; x < m.Width; x++ {
			r0, g0, b0 := rgb(img.At(x, 2*line))
			r1, g1, b1 := rgb(img.At(x, 2*line+1))
			ya := 0.299*r0 + 0.587*g0 + 0.114*b0
			yb := 0.299*r1 + 0.587*g1 + 0.114*b1
			r, b, yy := (r0+r1)/2, (b0+b1)/2, (ya+yb)/2
			y0 = append(y0, ya)
			y1 = append(y1, yb)
			cr = append(cr, (r-yy)/1.40+127.5)
			cb = append(cb, (b-yy)/1.78+127.5)
		}
		for _, row := range [][]float64{y0, cr, cb, y1} {
			for _, v := range row {
				s.tone(px(v), m.PixelSec)
			}
		}
	}
}

func rgb(c color.Color) (float64, float64, float64) {
	r, g, b, _ := c.RGBA()
	return float64(r >> 8), float64(g >> 8), float64(b >> 8)
}

func (s *synth) wav(noise float64, seed int64) []byte {
	rng := rand.New(rand.NewSource(seed))
	var buf bytes.Buffer
	data := make([]byte, 2*len(s.out))
	for i, v := range s.out {
		v += rng.NormFloat64() * noise
		binary.LittleEndian.PutUint16(data[2*i:], uint16(int16(math.Max(-1, math.Min(0.999, v))*32767)))
	}
	hdr := make([]byte, 44)
	copy(hdr, "RIFF")
	binary.LittleEndian.PutUint32(hdr[4:], uint32(36+len(data)))
	copy(hdr[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(hdr[16:], 16)
	binary.LittleEndian.PutUint16(hdr[20:], 1)
	binary.LittleEndian.PutUint16(hdr[22:], 1)
	binary.LittleEndian.PutUint32(hdr[24:], uint32(s.fs))
	binary.LittleEndian.PutUint32(hdr[28:], uint32(s.fs*2))
	binary.LittleEndian.PutUint16(hdr[32:], 2)
	binary.LittleEndian.PutUint16(hdr[34:], 16)
	copy(hdr[36:], "data")
	binary.LittleEndian.PutUint32(hdr[40:], uint32(len(data)))
	buf.Write(hdr)
	buf.Write(data)
	return buf.Bytes()
}

// testCard is smooth colour blocks plus gradients, so blur at block edges
// doesn't dominate the error metric.
func testCard(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	bars := []color.RGBA{{230, 230, 230, 255}, {220, 200, 30, 255}, {30, 200, 210, 255}, {40, 190, 40, 255}, {200, 40, 200, 255}, {210, 40, 40, 255}, {30, 30, 200, 255}, {20, 20, 20, 255}}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			if y < h/2 {
				img.Set(x, y, bars[x*len(bars)/w])
			} else {
				v := uint8(x * 255 / w)
				img.Set(x, y, color.RGBA{v, uint8(y * 255 / h), 255 - v, 255})
			}
		}
	}
	return img
}

// meanAbsErr compares interior pixels, skipping a margin at block edges.
func meanAbsErr(a, b image.Image) float64 {
	var sum, n float64
	bd := a.Bounds()
	for y := bd.Min.Y + 4; y < bd.Max.Y-4; y++ {
		for x := bd.Min.X + 4; x < bd.Max.X-4; x++ {
			r0, g0, b0 := rgb(a.At(x, y))
			r1, g1, b1 := rgb(b.At(x, y))
			sum += math.Abs(r0-r1) + math.Abs(g0-g1) + math.Abs(b0-b1)
			n += 3
		}
	}
	return sum / n
}

func TestDecodePD120RoundTrip(t *testing.T) {
	m, _ := ModeByName("PD120")
	card := testCard(m.Width, m.Height)
	s := &synth{fs: 48000, skew: 1.0008}
	s.tone(0, 2.5) // silence before the transmission
	// Drop a burst of syncs, including the first two, like a real fade.
	s.pd(m, card, map[int]bool{0: true, 1: true, 100: true, 101: true, 102: true, 103: true})
	s.tone(0, 1)

	// Noise σ is relative to a 0.5 amplitude tone over the full 24 kHz
	// band; 0.15 is ≈ 19 dB SNR in the SSTV passband, a mediocre pass.
	for _, tc := range []struct {
		noise, maxErr float64
	}{{0, 4}, {0.15, 30}} {
		imgs, err := DecodeWAV(bytes.NewReader(s.wav(tc.noise, 1)), Options{})
		if err != nil {
			t.Fatal(err)
		}
		if len(imgs) != 1 {
			t.Fatalf("noise %.2f: decoded %d images, want 1", tc.noise, len(imgs))
		}
		got := imgs[0]
		if got.Mode.Name != "PD120" {
			t.Fatalf("noise %.2f: mode %s, want PD120", tc.noise, got.Mode.Name)
		}
		if p := os.Getenv("SSTV_DUMP"); p != "" {
			f, _ := os.Create(fmt.Sprintf("%s-%.2f.png", p, tc.noise))
			png.Encode(f, got.Img)
			f.Close()
		}
		e := meanAbsErr(card, got.Img)
		t.Logf("noise %.2f: %s, mean abs error %.1f/255", tc.noise, got, e)
		if e > tc.maxErr {
			t.Errorf("noise %.2f: mean abs error %.1f/255, want ≤ %.0f", tc.noise, e, tc.maxErr)
		}
	}
}

func TestDecodeFindsTwoModes(t *testing.T) {
	pd90, _ := ModeByName("PD90")
	pd50, _ := ModeByName("PD50")
	s := &synth{fs: 44100, skew: 0.9995}
	s.tone(0, 1)
	s.pd(pd90, testCard(pd90.Width, pd90.Height), nil)
	s.tone(0, 20)
	s.pd(pd50, testCard(pd50.Width, pd50.Height), nil)
	s.tone(0, 1)

	imgs, err := DecodeWAV(bytes.NewReader(s.wav(0.05, 2)), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(imgs) != 2 || imgs[0].Mode.Name != "PD90" || imgs[1].Mode.Name != "PD50" {
		t.Fatalf("got %v, want [PD90 PD50]", imgs)
	}
	for _, im := range imgs {
		if e := meanAbsErr(testCard(im.Mode.Width, im.Mode.Height), im.Img); e > 20 {
			t.Errorf("%s: mean abs error %.1f", im.Mode.Name, e)
		}
	}
}

func TestNoiseOnlyDecodesNothing(t *testing.T) {
	s := &synth{fs: 48000, skew: 1}
	s.tone(0, 60)
	imgs, err := DecodeWAV(bytes.NewReader(s.wav(0.3, 3)), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(imgs) != 0 {
		t.Fatalf("decoded %d images from pure noise", len(imgs))
	}
}

// robot36 encodes img in Robot 36, dropping the sync pulses in drop.
func (s *synth) robot36(m Mode, img image.Image, drop map[int]bool) {
	s.vis(m.VIS)
	px := func(v float64) float64 { return 1500 + v/255*800 }
	for line := 0; line < m.Lines(); line++ {
		if drop[line] {
			s.tone(1500, robotSyncSec)
		} else {
			s.tone(1200, robotSyncSec)
		}
		s.tone(1500, robotPorchSec)
		even := line%2 == 0
		pair := line + 1
		if !even {
			pair = line - 1
		}
		for x := 0; x < m.Width; x++ {
			r, g, b := rgb(img.At(x, line))
			s.tone(px(0.299*r+0.587*g+0.114*b), m.PixelSec)
		}
		if even {
			s.tone(1500, robotSepSec)
		} else {
			s.tone(2300, robotSepSec)
		}
		s.tone(1900, robotSepPorchSec)
		for x := 0; x < m.Width; x++ {
			r0, g0, b0 := rgb(img.At(x, line))
			r1, g1, b1 := rgb(img.At(x, pair))
			r, g, b := (r0+r1)/2, (g0+g1)/2, (b0+b1)/2
			yy := 0.299*r + 0.587*g + 0.114*b
			c := (r-yy)/1.40 + 127.5
			if !even {
				c = (b-yy)/1.78 + 127.5
			}
			s.tone(px(c), robotChromaSec/float64(m.Width))
		}
	}
}

func TestDecodeRobot36RoundTrip(t *testing.T) {
	m, _ := ModeByName("Robot36")
	card := testCard(m.Width, m.Height)
	s := &synth{fs: 48000, skew: 0.9993}
	s.tone(0, 3)
	s.robot36(m, card, map[int]bool{0: true, 1: true, 2: true, 60: true, 61: true, 62: true, 63: true})
	s.tone(0, 2)
	// A second image right behind the first, as ARISS sends them.
	s.robot36(m, card, nil)
	s.tone(0, 1)
	for _, tc := range []struct{ noise, maxErr float64 }{{0, 8}, {0.15, 32}} {
		imgs, err := DecodeWAV(bytes.NewReader(s.wav(tc.noise, 4)), Options{})
		if err != nil {
			t.Fatal(err)
		}
		if len(imgs) != 2 {
			t.Fatalf("noise %.2f: decoded %v, want 2 images", tc.noise, imgs)
		}
		for i, got := range imgs {
			if got.Mode.Name != "Robot36" {
				t.Fatalf("noise %.2f: mode %s", tc.noise, got.Mode.Name)
			}
			if p := os.Getenv("SSTV_DUMP"); p != "" {
				f, _ := os.Create(fmt.Sprintf("%s-r36-%d-%.2f.png", p, i, tc.noise))
				png.Encode(f, got.Img)
				f.Close()
			}
			e := meanAbsErr(card, got.Img)
			t.Logf("noise %.2f: %s, mean abs error %.1f/255", tc.noise, got, e)
			if e > tc.maxErr {
				t.Errorf("noise %.2f image %d: mean abs error %.1f/255, want ≤ %.0f", tc.noise, i, e, tc.maxErr)
			}
		}
	}
}
