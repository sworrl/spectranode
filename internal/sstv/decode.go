// Package sstv decodes Robot 36 and PD-family SSTV images (as transmitted
// by ARISS from the ISS) from a recorded audio file, in pure Go.
//
// Rather than trusting the VIS header — usually the first casualty of a
// fading satellite pass — images are found from the sync pulses alone:
// every mode has a distinct sync period, so chains of pulses spaced by
// a whole number of periods identify both the mode and the image, and a
// least-squares fit over the chain gives the exact line timing, which
// also corrects slant from sound-card clock error.
package sstv

import (
	"fmt"
	"image"
	"image/color"
	"io"
	"math"
	"sort"
	"time"
)

// Image is one decoded picture.
type Image struct {
	Mode    Mode
	Start   time.Duration // offset of the first line into the recording
	Lines   int           // sync pulses actually detected
	Quality float64       // detected pulses / lines in a full image, 0..1
	Img     *image.RGBA
}

// Options tunes the decoder; the zero value is sensible.
type Options struct {
	// Modes restricts the search; nil means all modes.
	Modes []Mode
	// MinQuality is the minimum fraction of a full image's sync pulses
	// that must be detected for an image to be emitted. Default 0.15.
	MinQuality float64
}

// DecodeWAV decodes every image found in a WAV stream.
func DecodeWAV(r io.Reader, opt Options) ([]Image, error) {
	wr, err := NewWAVReader(r)
	if err != nil {
		return nil, err
	}
	ft, err := Demodulate(wr)
	if err != nil {
		return nil, err
	}
	return Decode(ft, opt), nil
}

// Decode finds and renders images in a frequency track.
func Decode(ft *FreqTrack, opt Options) []Image {
	modes := opt.Modes
	if len(modes) == 0 {
		modes = Modes
	}
	minQ := opt.MinQuality
	if minQ == 0 {
		minQ = 0.15
	}
	pulses := map[float64][]float64{} // by sync length
	var cands []grid
	for _, m := range modes {
		p, ok := pulses[m.SyncSec()]
		if !ok {
			p = findSyncs(ft, m.SyncSec())
			pulses[m.SyncSec()] = p
		}
		for _, c := range chains(p, m.LineSec()) {
			if g, ok := fitGrid(c, m); ok && float64(len(g.members)) >= minQ*float64(m.Lines()) {
				cands = append(cands, g)
			}
		}
	}
	// Strongest chain wins wherever candidates from different modes overlap.
	sort.Slice(cands, func(i, j int) bool { return len(cands[i].members) > len(cands[j].members) })
	var picked []grid
	for _, g := range cands {
		g.extend(ft)
		overlap := false
		for _, p := range picked {
			if g.startSec() < p.endSec() && p.startSec() < g.endSec() {
				overlap = true
				break
			}
		}
		if !overlap {
			picked = append(picked, g)
		}
	}
	sort.Slice(picked, func(i, j int) bool { return picked[i].startSec() < picked[j].startSec() })

	out := make([]Image, 0, len(picked))
	for _, g := range picked {
		out = append(out, Image{
			Mode:    g.mode,
			Start:   time.Duration(g.startSec() * float64(time.Second)),
			Lines:   len(g.members),
			Quality: math.Min(1, float64(len(g.members))/float64(g.mode.Lines())),
			Img:     render(ft, g),
		})
	}
	return out
}

func (i Image) String() string {
	return fmt.Sprintf("%s at %s (%.0f%% sync)", i.Mode.Name, i.Start.Round(time.Second), i.Quality*100)
}

// findSyncs returns the start time (s) of every run of 1200 Hz about
// sync seconds long.
func findSyncs(ft *FreqTrack, sync float64) []float64 {
	win := int(ft.Rate * 0.001) // 1 ms moving average
	if win < 1 {
		win = 1
	}
	var pulses []float64
	var acc float64
	runStart, gap := -1, 0
	maxGap := win
	minLen, maxLen := int(ft.Rate*sync*0.7), int(ft.Rate*sync*1.5)
	for i := range ft.Hz {
		acc += float64(ft.Hz[i])
		if i >= win {
			acc -= float64(ft.Hz[i-win])
		}
		if i < win {
			continue
		}
		f := acc / float64(win)
		c := i - win/2 // centre of the averaging window
		low := f > 1000 && f < 1350
		switch {
		case low && runStart < 0:
			runStart, gap = c, 0
		case low:
			gap = 0
		case runStart >= 0:
			gap++
			if gap > maxGap {
				end := c - gap
				if l := end - runStart; l >= minLen && l <= maxLen {
					// Use the run centre: edges smear with noise, the centre doesn't.
					centre := float64(runStart+end) / 2 / ft.Rate
					pulses = append(pulses, centre-sync/2)
				}
				runStart = -1
			}
		}
	}
	return pulses
}

const maxSkip = 6 // tolerate up to 5 consecutive missed sync pulses

func tolerance(period float64, k int) float64 {
	return 0.004 + 0.002*period*float64(k)
}

// chains groups pulses that sit on a common grid of the given period.
func chains(p []float64, period float64) [][]float64 {
	parent := make([]int, len(p))
	for i := range parent {
		parent[i] = i
	}
	var find func(int) int
	find = func(i int) int {
		if parent[i] != i {
			parent[i] = find(parent[i])
		}
		return parent[i]
	}
	for i := range p {
		for j := i + 1; j < len(p) && p[j]-p[i] < (maxSkip+0.5)*period; j++ {
			d := p[j] - p[i]
			k := int(math.Round(d / period))
			if k >= 1 && math.Abs(d-float64(k)*period) < tolerance(period, k) {
				parent[find(j)] = find(i)
			}
		}
	}
	groups := map[int][]float64{}
	for i := range p {
		r := find(i)
		groups[r] = append(groups[r], p[i])
	}
	out := make([][]float64, 0, len(groups))
	for _, g := range groups {
		if len(g) >= 4 {
			out = append(out, g)
		}
	}
	return out
}

// grid is a fitted line timing: sync n starts at a + b*n seconds.
type grid struct {
	mode       Mode
	a, b       float64
	members    []float64
	nMin, nMax int
	first      int // first line of the rendered image
}

func (g grid) startSec() float64 { return g.a + g.b*float64(g.first) }
func (g grid) endSec() float64   { return g.a + g.b*float64(g.first+g.mode.Lines()) }

// fitGrid assigns line numbers to a sorted chain and least-squares fits
// the timing, discarding outliers.
func fitGrid(c []float64, m Mode) (grid, bool) {
	sort.Float64s(c)
	period := m.LineSec()
	n := make([]float64, len(c))
	for i := 1; i < len(c); i++ {
		n[i] = n[i-1] + math.Round((c[i]-c[i-1])/period)
	}
	keep := make([]bool, len(c))
	for i := range keep {
		keep[i] = true
	}
	var a, b float64
	for iter := 0; iter < 4; iter++ {
		var sn, st, snn, snt, cnt float64
		for i := range c {
			if keep[i] {
				sn += n[i]
				st += c[i]
				snn += n[i] * n[i]
				snt += n[i] * c[i]
				cnt++
			}
		}
		den := cnt*snn - sn*sn
		if cnt < 4 || den == 0 {
			return grid{}, false
		}
		b = (cnt*snt - sn*st) / den
		a = (st - b*sn) / cnt
		for i := range c {
			keep[i] = math.Abs(c[i]-(a+b*n[i])) < tolerance(period, 1)
		}
	}
	// Real sound cards are within a fraction of a percent; anything
	// further off is a coincidental chain from another mode.
	if math.Abs(b/period-1) > 0.005 {
		return grid{}, false
	}
	g := grid{mode: m, a: a, b: b, nMin: math.MaxInt, nMax: math.MinInt}
	for i := range c {
		if keep[i] {
			g.members = append(g.members, c[i])
			g.nMin = min(g.nMin, int(n[i]))
			g.nMax = max(g.nMax, int(n[i]))
		}
	}
	// A chain longer than one image means two transmissions merged; keep
	// the first image's worth and let the caller live with it.
	if g.nMax-g.nMin+1 > m.Lines() {
		g.nMax = g.nMin + m.Lines() - 1
	}
	g.first = g.nMin
	return g, true
}

// extend decides where the image really starts. A VIS header ending on a
// grid line pins line 0 exactly; failing that, walk back from the first
// detected sync while the audio still looks like a sync pulse, so a faded
// opening isn't cropped off the top.
func (g *grid) extend(ft *FreqTrack) {
	room := g.mode.Lines() - (g.nMax - g.nMin + 1)
	for n := g.first; n >= g.first-room; n-- {
		if code, ok := visEndingAt(ft, g.a+g.b*float64(n)); ok && code == g.mode.VIS {
			g.first = n
			return
		}
	}
	for ; room > 0; room-- {
		t := g.a + g.b*float64(g.first-1)
		if t < 0 {
			break
		}
		f := ft.mean(t+0.002, t+g.mode.SyncSec()-0.002)
		if math.IsNaN(f) || f > 1400 {
			break
		}
		g.first--
	}
}

// visEndingAt checks for a VIS header whose stop bit ends at t (s):
// 300 ms 1900 Hz leader, 30 ms 1200 Hz start bit, 7 data bits LSB first
// (1100 Hz = 1, 1300 Hz = 0), even parity, 30 ms 1200 Hz stop bit.
func visEndingAt(ft *FreqTrack, t float64) (int, bool) {
	near := func(t0, t1, hz float64) bool {
		f := ft.mean(t0, t1)
		return !math.IsNaN(f) && math.Abs(f-hz) < 70
	}
	if !near(t-0.58, t-0.32, 1900) || !near(t-0.295, t-0.275, 1200) || !near(t-0.025, t-0.005, 1200) {
		return 0, false
	}
	code, parity := 0, 0
	for i := 0; i < 8; i++ {
		b0 := t - 0.27 + 0.03*float64(i)
		f := ft.mean(b0+0.005, b0+0.025)
		if math.IsNaN(f) || f < 1000 || f > 1400 {
			return 0, false
		}
		bit := 0
		if f < 1200 {
			bit = 1
		}
		if i < 7 {
			code |= bit << i
		}
		parity ^= bit
	}
	return code, parity == 0
}

// pixel maps the mean frequency over [t0, t0+dur) to 0..255.
func pixel(ft *FreqTrack, t0, dur float64) float64 {
	f := ft.mean(t0, t0+dur)
	if math.IsNaN(f) {
		return 0
	}
	return math.Max(0, math.Min(255, (f-1500)/800*255))
}

func render(ft *FreqTrack, g grid) *image.RGBA {
	if g.mode.Family == FamilyRobot36 {
		return renderRobot36(ft, g)
	}
	m := g.mode
	img := image.NewRGBA(image.Rect(0, 0, m.Width, m.Height))
	scale := g.b / m.LineSec() // slant correction
	comp := float64(m.Width) * m.PixelSec
	val := func(t0 float64) float64 { return pixel(ft, t0, m.PixelSec*scale) }
	for line := 0; line < m.Lines(); line++ {
		t := g.a + g.b*float64(g.first+line) + (syncSec+porchSec)*scale
		for x := 0; x < m.Width; x++ {
			px := float64(x) * m.PixelSec * scale
			y0 := val(t + px)
			cr := val(t + comp*scale + px)
			cb := val(t + 2*comp*scale + px)
			y1 := val(t + 3*comp*scale + px)
			img.SetRGBA(x, 2*line, ycc(y0, cr, cb))
			img.SetRGBA(x, 2*line+1, ycc(y1, cr, cb))
		}
	}
	return img
}

// renderRobot36 decodes one row per line. Each line's separator tone says
// whether its chroma is R-Y (1500 Hz) or B-Y (2300 Hz); a row borrows the
// missing component from its neighbour.
func renderRobot36(ft *FreqTrack, g grid) *image.RGBA {
	m := g.mode
	n := m.Lines()
	scale := g.b / m.LineSec()
	ySec := m.PixelSec * scale
	cSec := robotChromaSec / float64(m.Width) * scale
	luma := make([][]float64, n)
	chroma := make([][]float64, n)
	vote := 0
	for line := 0; line < n; line++ {
		t := g.a + g.b*float64(g.first+line) + (robotSyncSec+robotPorchSec)*scale
		luma[line] = make([]float64, m.Width)
		chroma[line] = make([]float64, m.Width)
		ct := t + float64(m.Width)*ySec + (robotSepSec+robotSepPorchSec)*scale
		for x := 0; x < m.Width; x++ {
			luma[line][x] = pixel(ft, t+float64(x)*ySec, ySec)
			chroma[line][x] = pixel(ft, ct+float64(x)*cSec, cSec)
		}
		st := t + float64(m.Width)*ySec
		if f := ft.mean(st+0.0005, st+robotSepSec*scale-0.0005); !math.IsNaN(f) {
			if (f < 1900) == (line%2 == 0) {
				vote++
			} else {
				vote--
			}
		}
	}
	crEven := vote >= 0
	isCr := func(l int) bool { return (l%2 == 0) == crEven }
	near := func(l int, wantCr bool) int {
		if isCr(l) == wantCr {
			return l
		}
		if l > 0 {
			return l - 1
		}
		return min(l+1, n-1)
	}
	img := image.NewRGBA(image.Rect(0, 0, m.Width, m.Height))
	for line := 0; line < n; line++ {
		cr, cb := chroma[near(line, true)], chroma[near(line, false)]
		for x := 0; x < m.Width; x++ {
			img.SetRGBA(x, line, ycc(luma[line][x], cr[x], cb[x]))
		}
	}
	return img
}

// ycc converts Y / R-Y / B-Y Y / R-Y / B-Y (same coefficients as slowrx).
func ycc(y, cr, cb float64) color.RGBA {
	clamp := func(v float64) uint8 { return uint8(math.Max(0, math.Min(255, math.Round(v)))) }
	return color.RGBA{
		R: clamp(y + 1.40*(cr-127.5)),
		G: clamp(y - 0.71*(cr-127.5) - 0.33*(cb-127.5)),
		B: clamp(y + 1.78*(cb-127.5)),
		A: 255,
	}
}
