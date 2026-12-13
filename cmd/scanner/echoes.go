package main

// Echoes: the places a strong real signal shows up where it isn't.
//
// A handheld keyed next to the antenna (the T801 at 16:38, FRS 7, peak SNR
// 64.9 dB, 82.8% of samples clipped) is one real transmission, but the
// receiver sees copies of it:
//
//	image     the RTL's I and Q paths aren't perfectly matched, so every
//	          signal has a faint mirror copy at 2·centre − f (25–40 dB
//	          down). Our receiver makes it.
//	if_image  the R820T mixes to a 3.57 MHz IF with its oscillator above
//	          the tuning, so a strong signal 7.14 MHz above where we're
//	          tuned leaks in at 2·(centre + IF) − f. Our receiver.
//	imd3      two strong signals at f1 and f2 mix in an overdriven mixer or
//	          ADC and make 2·f1 − f2 and 2·f2 − f1. Our receiver (unless
//	          the two transmitters sit next to each other).
//	harmonic  2f, 3f: made by the transmitter's power amplifier. Only
//	          another dongle that happens to be tuned there can see it; we
//	          never retune a busy radio to look.
//	skirt     within 30 kHz: the transmitter's splatter, or our own
//	          oscillator noise smearing a strong signal sideways
//	          (reciprocal mixing). Usually the transmitter.
//	overload  the ADC clipping makes junk everywhere in the window.
//
// The ghost rule (ghostCause in chanwatch.go) uses these to name what it
// dropped and why; the registry of strong signals here feeds the predicted
// marks on the spectrum, the passive harmonic check, and the "how clean is
// your radio" readout on a strong signal's hit.

import (
	"fmt"
	"math"
	"net/http"
	"sort"
	"sync"
	"time"

	"github.com/sworrl/spectranode/internal/dsp"
)

const (
	r820tIF   = 3_570_000 // librtlsdr's R82XX_IF_FREQ; the LO sits this far above the tuning
	echoTolHz = 5_000     // how close a channel must sit to a predicted product
	strongDB  = 30        // a signal this far over the floor makes echoes worth naming
)

// echoCause says what made an opening that wasn't its own transmission.
type echoCause struct {
	Kind      string  `json:"kind"` // image if_image imd3 harmonic skirt overload
	ParentHz  int64   `json:"parent_hz"`
	Parent2Hz int64   `json:"parent2_hz,omitempty"`
	ParentSNR float64 `json:"parent_snr_db"`
	BelowDB   float64 `json:"below_db"` // how far under the parent it was
	Side      string  `json:"side"`     // receiver, transmitter, either
	Text      string  `json:"text"`
}

func mhz(f int64) string { return fmt.Sprintf("%.4f", float64(f)/1e6) }

// product is one place a strong signal makes an echo.
type product struct {
	Kind      string `json:"kind"`
	FreqHz    int64  `json:"freq_hz"`
	ParentHz  int64  `json:"parent_hz"`
	Parent2Hz int64  `json:"parent2_hz,omitempty"`
	N         int    `json:"n,omitempty"`
	Side      string `json:"side"`
	Label     string `json:"label"`
	InSpan    bool   `json:"in_span"`
}

// products lists the echoes of strong signals (Hz) for a dongle tuned to
// centre at rate: the mirror image and pairwise third-order intermod of
// the ones in the window, the R820T image of any (seen by any dongle) that
// sit ~7.14 MHz above, and the 2nd and 3rd harmonics of each.
func products(center int64, rate float64, strong []int64) []product {
	half := int64(rate * 0.48)
	in := func(f int64) bool { return f > center-half && f < center+half }
	var out []product
	for _, s := range strong {
		if in(s) {
			if m := 2*center - s; abs(s-center) > 20_000 {
				out = append(out, product{Kind: "image", FreqHz: m, ParentHz: s, Side: "receiver", Label: "mirror of " + mhz(s), InSpan: in(m)})
			}
		}
		if m := 2*(center+r820tIF) - s; in(m) {
			out = append(out, product{Kind: "if_image", FreqHz: m, ParentHz: s, Side: "receiver", Label: "tuner image of " + mhz(s), InSpan: true})
		}
		for n := 2; n <= 3; n++ {
			f := int64(n) * s
			out = append(out, product{Kind: "harmonic", FreqHz: f, ParentHz: s, N: n, Side: "transmitter",
				Label: fmt.Sprintf("%s harmonic of %s", ordinal(n), mhz(s)), InSpan: in(f)})
		}
	}
	for _, a := range strong {
		for _, b := range strong {
			if a == b || !in(a) || !in(b) {
				continue
			}
			if f := 2*a - b; in(f) {
				out = append(out, product{Kind: "imd3", FreqHz: f, ParentHz: a, Parent2Hz: b, Side: "receiver",
					Label: fmt.Sprintf("intermod 2×%s − %s", mhz(a), mhz(b)), InSpan: true})
			}
		}
	}
	return out
}

func ordinal(n int) string {
	return map[int]string{2: "2nd", 3: "3rd"}[n]
}

// sig is a strong signal for the ghost arithmetic.
type sig struct {
	f   int64
	snr float64
}

// productOf finds which strong signal (if any) channel f at snr is the
// mirror image, tuner image or 3rd-order intermod of, needing it to be at
// least margin dB under the parent(s). For a 2.4 MS/s window centred on
// 146.015 MHz, 146.760's mirror is exactly 145.270, a channel in the same
// window; the FRS window's 3rd-order products land on FRS channels.
func productOf(f int64, snr float64, center int64, strong, far []sig, margin float64) *echoCause {
	for _, s := range strong {
		if s.f == f || snr > s.snr-margin {
			continue
		}
		if abs(2*center-s.f-f) <= echoTolHz && abs(s.f-center) > 20_000 {
			return &echoCause{Kind: "image", ParentHz: s.f, ParentSNR: s.snr, BelowDB: s.snr - snr, Side: "receiver",
				Text: fmt.Sprintf("Mirror image of %s MHz, %.0f dB weaker. The dongle's I and Q paths aren't perfectly matched, so a strong signal leaves a faint flipped copy the same distance on the other side of the tuning centre (%s MHz). Our receiver made this; nobody transmitted here.", mhz(s.f), s.snr-snr, mhz(center))}
		}
	}
	for _, s := range far {
		if s.f == f || snr > s.snr-margin {
			continue
		}
		if abs(2*(center+r820tIF)-s.f-f) <= echoTolHz {
			return &echoCause{Kind: "if_image", ParentHz: s.f, ParentSNR: s.snr, BelowDB: s.snr - snr, Side: "receiver",
				Text: fmt.Sprintf("Tuner image of %s MHz. The R820T tuner converts to a 3.57 MHz IF with its oscillator above the tuning, so a strong signal 7.14 MHz above leaks in at a mirrored spot. Our receiver made this.", mhz(s.f))}
		}
	}
	for _, a := range strong {
		for _, b := range strong {
			if a.f == b.f || a.f == f || b.f == f || snr > math.Min(a.snr, b.snr)-margin {
				continue
			}
			if abs(2*a.f-b.f-f) <= echoTolHz {
				return &echoCause{Kind: "imd3", ParentHz: a.f, Parent2Hz: b.f, ParentSNR: math.Max(a.snr, b.snr), BelowDB: math.Min(a.snr, b.snr) - snr, Side: "receiver",
					Text: fmt.Sprintf("Third-order intermod of %s and %s MHz (2×%s − %s). Two strong signals mixing in an overdriven receiver make new ones at that spacing. Almost certainly our dongle, not a third radio.", mhz(a.f), mhz(b.f), mhz(a.f), mhz(b.f))}
			}
		}
	}
	return nil
}

// ---------------------------------------------------------------- the log of echoes

// echoEvent is one suppressed or suspicious opening and what made it.
type echoEvent struct {
	T        time.Time `json:"t"`
	Last     time.Time `json:"last"`
	Device   string    `json:"device"`
	CenterHz int64     `json:"center_hz"`
	FreqHz   int64     `json:"freq_hz"`
	Name     string    `json:"name"`
	SNRdB    float64   `json:"snr_db"`
	Count    int       `json:"count"`
	Action   string    `json:"action"` // kept closed, dropped before recording, recorded then thrown away, kept (suspicious)
	echoCause
}

// strongSig is a strong signal one of the dongles is hearing.
type strongSig struct {
	FreqHz   int64              `json:"freq_hz"`
	SNRdB    float64            `json:"snr_db"`
	Device   string             `json:"device"`
	CenterHz int64              `json:"center_hz"`
	RateHz   float64            `json:"fs_hz"`
	First    time.Time          `json:"first"`
	Last     time.Time          `json:"last"`
	Harm     map[int]*harmCheck `json:"-"`
}

// harmCheck is what another dongle saw at a harmonic of a strong signal.
type harmCheck struct {
	N           int     `json:"n"`
	FreqHz      int64   `json:"freq_hz"`
	Seen        bool    `json:"seen"` // some dongle was tuned there while it was up
	Device      string  `json:"device,omitempty"`
	OverFloorDB float64 `json:"over_floor_db"`
	Text        string  `json:"text"`
}

type echoStore struct {
	mu     sync.Mutex
	events []*echoEvent
	strong map[string]*strongSig // device|freq
}

var echoes = &echoStore{strong: map[string]*strongSig{}}

// note records an opening the ghost rule handled, merging repeats (the
// same channel, cause and parent within 5 s) into one event.
func (s *echoStore) note(dev string, center int64, c channel, snr float64, cause *echoCause, action string) {
	if cause == nil {
		return
	}
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := len(s.events) - 1; i >= 0 && i >= len(s.events)-30; i-- {
		e := s.events[i]
		if e.Device == dev && e.FreqHz == c.FreqHz && e.Kind == cause.Kind && e.ParentHz == cause.ParentHz && now.Sub(e.Last) < 5*time.Second {
			e.Last, e.Count, e.SNRdB = now, e.Count+1, math.Max(e.SNRdB, math.Round(snr*10)/10)
			if rank(action) > rank(e.Action) {
				e.Action = action
			}
			return
		}
	}
	cc := *cause
	cc.ParentSNR, cc.BelowDB = math.Round(cc.ParentSNR*10)/10, math.Round(cc.BelowDB*10)/10
	s.events = append(s.events, &echoEvent{T: now, Last: now, Device: dev, CenterHz: center, FreqHz: c.FreqHz, Name: c.Name,
		SNRdB: math.Round(snr*10) / 10, Count: 1, Action: action, echoCause: cc})
	if len(s.events) > 300 {
		s.events = s.events[len(s.events)-300:]
	}
}

func rank(a string) int {
	return map[string]int{"kept closed": 0, "dropped before recording": 1, "recorded, then thrown away": 2}[a]
}

// saw registers strong signals a dongle hears in one block.
func (s *echoStore) saw(dev string, center int64, rate float64, ss []sig) {
	if len(ss) == 0 {
		return
	}
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, x := range ss {
		k := dev + "|" + mhz(x.f)
		g := s.strong[k]
		if g == nil || now.Sub(g.Last) > 5*time.Second {
			g = &strongSig{FreqHz: x.f, Device: dev, First: now, Harm: map[int]*harmCheck{}}
			s.strong[k] = g
		}
		g.SNRdB, g.CenterHz, g.RateHz, g.Last = math.Max(g.SNRdB, math.Round(x.snr*10)/10), center, rate, now
		if now.Sub(g.First) > time.Minute { // a long carrier: keep the peak recent
			g.SNRdB = math.Round(x.snr*10) / 10
		}
	}
	for k, g := range s.strong {
		if now.Sub(g.Last) > 2*time.Minute {
			delete(s.strong, k)
		}
	}
}

// recent is every strong signal heard in the last d, any dongle but skip.
func (s *echoStore) recent(d time.Duration, skip string) []sig {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []sig
	for _, g := range s.strong {
		if g.Device != skip && time.Since(g.Last) <= d {
			out = append(out, sig{g.FreqHz, g.SNRdB})
		}
	}
	return out
}

// tap looks, passively, at every spectrum any dongle's own task computes
// (specHub.tap): if one happens to cover the 2nd or 3rd harmonic of a
// strong signal another dongle is hearing right now, note what it saw
// there. Nothing is ever retuned for this.
func (s *echoStore) tap(dev string, center int64, rate float64, spec *dsp.Spectrum) {
	s.mu.Lock()
	var want []*strongSig
	for _, g := range s.strong {
		if g.Device != dev && time.Since(g.Last) < time.Second && g.SNRdB >= 40 {
			want = append(want, g)
		}
	}
	s.mu.Unlock()
	if len(want) == 0 {
		return
	}
	lin := spec.Linear()
	n := len(lin)
	bin := rate / float64(n)
	var floor float64
	for _, g := range want {
		for h := 2; h <= 3; h++ {
			f := int64(h) * g.FreqHz
			if abs(f-center) > int64(0.45*rate) {
				continue
			}
			if floor == 0 {
				floor = noiseFloor(lin)
			}
			mid := n/2 + int(float64(f-center)/bin)
			w := int(10_000/bin) + 1
			pk := 0.0
			for i := max(0, mid-w); i <= min(n-1, mid+w); i++ {
				pk = math.Max(pk, lin[i])
			}
			over := math.Round((dsp.DB(pk)-dsp.DB(floor))*10) / 10
			s.mu.Lock()
			hc := g.Harm[h]
			if hc == nil || over > hc.OverFloorDB {
				g.Harm[h] = &harmCheck{N: h, FreqHz: f, Seen: true, Device: dev, OverFloorDB: over}
			}
			s.mu.Unlock()
		}
	}
}

// harmonics reports the harmonic checks for a strong signal on dev.
func (s *echoStore) harmonics(dev string, f int64) []harmCheck {
	s.mu.Lock()
	g := s.strong[dev+"|"+mhz(f)]
	var got map[int]harmCheck
	if g != nil {
		got = map[int]harmCheck{}
		for k, v := range g.Harm {
			got[k] = *v
		}
	}
	s.mu.Unlock()
	var out []harmCheck
	for h := 2; h <= 3; h++ {
		hc, ok := got[h]
		if !ok {
			hc = harmCheck{N: h, FreqHz: int64(h) * f}
		}
		switch {
		case !hc.Seen:
			hc.Text = fmt.Sprintf("Not checked: no other dongle happened to be tuned to %s MHz while you transmitted. We don't pull the ISS or ADS-B radios off their jobs to look.", mhz(hc.FreqHz))
		case hc.OverFloorDB >= 10:
			hc.Text = fmt.Sprintf("Dongle %s was tuned there and saw something %.0f dB over its noise floor at %s MHz. Harmonics come from the transmitter's power amplifier, so this is most likely your radio (unless %s was overloaded too). It's a different dongle at a different gain, so this isn't a dB-below-carrier number.", hc.Device, hc.OverFloorDB, mhz(hc.FreqHz), hc.Device)
		default:
			hc.Text = fmt.Sprintf("Dongle %s was tuned there and saw nothing over its noise floor at %s MHz. Good: whatever your radio puts out there is under what that dongle can hear.", hc.Device, mhz(hc.FreqHz))
		}
		out = append(out, hc)
	}
	return out
}

// forParent is the echoes a strong signal on dev made between from and to.
func (s *echoStore) forParent(dev string, f int64, from, to time.Time) []echoEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []echoEvent
	for _, e := range s.events {
		if e.Device == dev && (e.ParentHz == f || e.Parent2Hz == f) && !e.Last.Before(from) && !e.T.After(to) {
			out = append(out, *e)
		}
	}
	return out
}

// ---------------------------------------------------------------- how clean is your radio

// cleanMeter measures, on the window's own spectrum, how far under a
// strong carrier its mirror image, its neighbouring channels and any
// intermod sit, while it's locked.
type cleanMeter struct {
	f        int64
	frames   int
	carrier  []float64 // dB re the ADC's full scale, roughly
	floorDBc []float64
	clipMax  float64
	prods    map[string]*cleanProduct
	order    []string
}

// cleanProduct is one measured product on a strong signal's hit.
type cleanProduct struct {
	Kind    string  `json:"kind"`
	FreqHz  int64   `json:"freq_hz"`
	Label   string  `json:"label"`
	DBc     float64 `json:"dbc"`      // median level under the carrier
	AtFloor bool    `json:"at_floor"` // no better than our noise: the real value is lower
	Side    string  `json:"side"`
	Text    string  `json:"text"`
	vals    []float64
}

// cleanReport is the "how clean is your radio" readout on a strong hit.
type cleanReport struct {
	Frames      int            `json:"frames"`
	CarrierDBFS float64        `json:"carrier_dbfs"`
	FloorDBc    float64        `json:"floor_dbc"` // the deepest we could see under this carrier
	ClipPct     float64        `json:"clip_pct"`
	Overloaded  bool           `json:"overloaded"` // our ADC clipped: the numbers are our limit, not the radio's
	Products    []cleanProduct `json:"products"`
	Harmonics   []harmCheck    `json:"harmonics"`
	Summary     string         `json:"summary"`
}

// bandPow sums linear bins within ±w Hz of f.
func bandPow(lin []float64, center int64, rate float64, f int64, w float64) (float64, bool) {
	n := len(lin)
	bin := rate / float64(n)
	mid := float64(n)/2 + float64(f-center)/bin
	a, b := int(math.Round(mid-w/bin)), int(math.Round(mid+w/bin))
	if a < n/40 || b >= n-n/40 { // off the edge (or in the anti-alias roll-off)
		return 0, false
	}
	p := 0.0
	for i := a; i <= b; i++ {
		p += lin[i]
	}
	return p, true
}

// add measures one spectrum frame (linear, DC centred) of the window.
func (m *cleanMeter) add(lin []float64, center int64, rate float64, clip float64, others []int64) {
	pc, ok := bandPow(lin, center, rate, m.f, 6_000)
	if !ok || pc <= 0 {
		return
	}
	if m.prods == nil {
		m.prods = map[string]*cleanProduct{}
	}
	m.frames++
	m.clipMax = math.Max(m.clipMax, clip)
	n := len(lin)
	m.carrier = append(m.carrier, dsp.DB(pc)-dsp.DB(2.0)) // the window reads a full-scale tone as 0 dB; a band sum counts its ~2-bin ENBW
	bin := rate / float64(n)
	fl := noiseFloor(lin) * (8_000/bin + 1) // the noise in a ±4 kHz slot
	m.floorDBc = append(m.floorDBc, dsp.DB(fl)-dsp.DB(pc))
	put := func(key, kind, label, side string, f int64) {
		p, ok := bandPow(lin, center, rate, f, 4_000)
		if !ok {
			return
		}
		cp := m.prods[key]
		if cp == nil {
			cp = &cleanProduct{Kind: kind, FreqHz: f, Label: label, Side: side}
			m.prods[key] = cp
			m.order = append(m.order, key)
		}
		if len(cp.vals) < 600 {
			cp.vals = append(cp.vals, dsp.DB(p)-dsp.DB(pc))
		}
	}
	if abs(m.f-center) > 20_000 {
		put("image", "image", "mirror image", "receiver", 2*center-m.f)
	}
	for _, d := range []int64{-25_000, -12_500, 12_500, 25_000} {
		put(fmt.Sprintf("adj%+d", d), "skirt", fmt.Sprintf("%+.1f kHz", float64(d)/1e3), "either", m.f+d)
	}
	for _, o := range others {
		if o != m.f {
			put("imd"+mhz(o), "imd3", "intermod with "+mhz(o), "receiver", 2*m.f-o)
		}
	}
}

// report turns the measurements into the readout, in plain words.
func (m *cleanMeter) report(harm []harmCheck) *cleanReport {
	if m == nil || m.frames < 4 {
		return nil
	}
	r := &cleanReport{Frames: m.frames, CarrierDBFS: math.Round(median(m.carrier)*10) / 10, FloorDBc: math.Round(median(m.floorDBc)*10) / 10,
		ClipPct: math.Round(m.clipMax*1000) / 10, Harmonics: harm}
	r.Overloaded = m.clipMax > 0.01
	worst := ""
	worstDB := -200.0
	for _, k := range m.order {
		cp := *m.prods[k]
		v := median(cp.vals)
		cp.DBc = math.Round(v*10) / 10
		cp.AtFloor = v <= r.FloorDBc+3
		cp.vals = nil
		lvl := fmt.Sprintf("%.0f dB under the carrier", -cp.DBc)
		if cp.AtFloor {
			lvl = fmt.Sprintf("down in our noise, at least %.0f dB under", -r.FloorDBc)
		}
		switch cp.Kind {
		case "image":
			cp.Text = fmt.Sprintf("Mirror image at %s MHz: %s. That's our dongle, not your radio: its I and Q paths aren't perfectly matched, so every strong signal leaves a flipped copy around the tuning centre. 25 to 40 dB down is normal for an RTL-SDR.", mhz(cp.FreqHz), lvl)
		case "skirt":
			cp.Text = fmt.Sprintf("%s from the carrier (%s MHz): %s. That's mostly your radio's splatter, its modulation and noise spilling into the next channel, plus a little of our receiver's own oscillator noise (reciprocal mixing).", cp.Label, mhz(cp.FreqHz), lvl)
		case "imd3":
			cp.Text = fmt.Sprintf("Intermod at %s MHz: %s. Two strong signals mixing in our receiver make this; neither radio transmits it.", mhz(cp.FreqHz), lvl)
		}
		if r.Overloaded && !cp.AtFloor {
			cp.Text += " Our ADC was clipping, so this number is our receiver's limit at that distance."
		}
		if cp.Kind == "skirt" && !cp.AtFloor && cp.DBc > worstDB {
			worst, worstDB = cp.Label, cp.DBc
		}
		r.Products = append(r.Products, cp)
	}
	switch {
	case r.Overloaded:
		r.Summary = fmt.Sprintf("Our dongle was overloaded: %.1f%% of its samples were at full scale, so it was making spurs of its own. Treat everything below as the limit of our receiver at that distance, not a measurement of your radio. Move the radio a few metres away or switch it to low power, and try again until clipping reads 0.", r.ClipPct)
	case worst != "" && worstDB > -30:
		r.Summary = fmt.Sprintf("The channel %s away was only %.0f dB down. That's a lot of splatter for an FM handheld: check the radio is on narrowband and not over-deviating (talking too loud and too close to the mic does it).", worst, -worstDB)
	case worst != "":
		r.Summary = fmt.Sprintf("Looks clean from here. The worst we saw was %.0f dB down at %s; we can see about %.0f dB under a signal this strong, and the image and intermod are our receiver's, not your radio's.", -worstDB, worst, -r.FloorDBc)
	default:
		r.Summary = fmt.Sprintf("Clean as far as this receiver can tell: everything we looked for was down in our noise, at least %.0f dB under the carrier. An 8-bit dongle can't see deeper than that.", -r.FloorDBc)
	}
	return r
}

func median(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	t := append([]float64(nil), v...)
	sort.Float64s(t)
	return t[len(t)/2]
}

// ---------------------------------------------------------------- HTTP

// registerEchoes serves GET /api/scanner/echoes: recent suppressed or
// suspicious openings with their cause, the strong signals being heard
// now, and where each one's products land (for marks on the spectrum).
func (s *service) registerEchoes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/scanner/echoes", func(w http.ResponseWriter, r *http.Request) {
		dev := r.URL.Query().Get("device")
		echoes.mu.Lock()
		evs := []echoEvent{}
		for i := len(echoes.events) - 1; i >= 0 && len(evs) < 100; i-- {
			if e := echoes.events[i]; dev == "" || e.Device == dev {
				evs = append(evs, *e)
			}
		}
		type win struct {
			Device   string    `json:"device"`
			CenterHz int64     `json:"center_hz"`
			RateHz   float64   `json:"fs_hz"`
			Strong   []int64   `json:"strong_hz"`
			Products []product `json:"products"`
		}
		strong := []strongSig{}
		byWin := map[string]*win{}
		for _, g := range echoes.strong {
			if time.Since(g.Last) > 5*time.Second || (dev != "" && g.Device != dev) {
				continue
			}
			strong = append(strong, *g)
			k := g.Device + "|" + mhz(g.CenterHz)
			if byWin[k] == nil {
				byWin[k] = &win{Device: g.Device, CenterHz: g.CenterHz, RateHz: g.RateHz}
			}
			byWin[k].Strong = append(byWin[k].Strong, g.FreqHz)
		}
		echoes.mu.Unlock()
		sort.Slice(strong, func(i, j int) bool { return strong[i].SNRdB > strong[j].SNRdB })
		wins := []*win{}
		for _, x := range byWin {
			sort.Slice(x.Strong, func(i, j int) bool { return x.Strong[i] < x.Strong[j] })
			x.Products = products(x.CenterHz, x.RateHz, x.Strong)
			wins = append(wins, x)
		}
		sort.Slice(wins, func(i, j int) bool {
			return wins[i].Device+mhz(wins[i].CenterHz) < wins[j].Device+mhz(wins[j].CenterHz)
		})
		writeJSON(w, map[string]any{"events": evs, "strong": strong, "windows": wins})
	})
}
