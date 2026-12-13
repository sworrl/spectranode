package main

// Tones and signalling, worked out after a clip is saved (off the
// capture loop, one clip at a time):
//
//   - CTCSS, DCS and how the transmission ended, on the whole clip at
//     once (internal/dsp subaudible.go). The live voice-lock detector has
//     to decide in one-second looks while the channel is open, and on a
//     weak key-up (6 dB of quieting, 3 s) it missed tones that the whole
//     clip shows plainly;
//   - DTMF, 1750 Hz bursts, 2-tone pages, selcall, MDC-1200 and other
//     1200 baud FFSK in the audio band (internal/dsp signalling.go);
//   - against what the repeater directory lists for the channel: "matches
//     listed PL 123.0" or "differs from listed" (repeaters change tones,
//     and when two repeaters share a frequency the tone says which one).
//
// A fresh clip is analysed from the channel IQ the digital tap kept
// (the discriminator, sub-audible band intact, the unkey tail included).
// Stored clips (the backfill) only have their audio: the channelized
// watch writes 300–3600 Hz audio, so the tones are 15–40 dB down in it;
// the analysis undoes the filters for the level, and keeps the live
// detector's answer when the stored audio is too thin to say.
//
//	GET  /api/scanner/hits/{id}/subaudible   spectrum 0–300 Hz + what was found
//	POST /api/scanner/tones/backfill         {"force":true} re-does analysed clips too
//	GET  /api/scanner/tones/backfill         progress and counts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/sworrl/spectranode/internal/dsp"
	"github.com/sworrl/spectranode/internal/lossless"
	"github.com/sworrl/spectranode/internal/repeaters"
)

const toneVersion = 1

var toneIDRe = regexp.MustCompile(`^[0-9TZ]+-[0-9]+$`)

// listedTone is what a directory says the channel carries.
type listedTone struct {
	Label   string  `json:"label"` // "PL 123.0", "DCS 023N"
	Hz      float64 `json:"hz,omitempty"`
	DCS     string  `json:"dcs,omitempty"` // "D023N"
	Station string  `json:"station,omitempty"`
	From    string  `json:"from,omitempty"`
	DistKm  float64 `json:"dist_km,omitempty"`
}

// toneInfo rides on a hit (Hit.Tones): the details behind ctcss_hz, dcs,
// tone_conf, tone_err_hz, tone_level_db and tail.
type toneInfo struct {
	V           int             `json:"v"`
	At          time.Time       `json:"at"`
	Source      string          `json:"source"` // discriminator | clip audio
	Seconds     float64         `json:"seconds"`
	CTCSS       *dsp.ToneDetect `json:"ctcss,omitempty"`
	DCS         *dsp.DCSDetect  `json:"dcs,omitempty"`
	Listed      *listedTone     `json:"listed,omitempty"`
	ListedCheck string          `json:"listed_check,omitempty"` // matches | differs | not heard
	ListedNote  string          `json:"listed_note,omitempty"`
	Label       string          `json:"label,omitempty"` // "PL 123.0", "DCS 654N", "tone 131.2 Hz (non-standard)"
	Live        string          `json:"live,omitempty"`  // what the hit said before, when this differs
	Orig        string          `json:"orig,omitempty"`  // what the hit said before any analysis
	TailMs      float64         `json:"tail_ms,omitempty"`
	Hum         bool            `json:"hum,omitempty"`
	DCSComb     bool            `json:"dcs_comb,omitempty"` // a DCS code is there (its line comb), the code not readable in this audio
	Note        string          `json:"note,omitempty"`
}

// ---------------------------------------------------------------- listed tones

type dirRepeater struct {
	ID         string          `json:"id"`
	Call       string          `json:"call"`
	City       string          `json:"city"`
	OutputHz   int64           `json:"output_hz"`
	DistKm     float64         `json:"dist_km"`
	ToneEncode *repeaters.Tone `json:"tone_encode"`
	ToneDecode *repeaters.Tone `json:"tone_decode"`
	Sources    []struct {
		Source string `json:"source"`
	} `json:"sources"`
}

var toneDir struct {
	mu   sync.Mutex
	list []dirRepeater
	at   time.Time
	err  string
}

func (s *service) toneDirPath() string {
	return filepath.Join(s.cfg.DataDir, "scanner", "tones-repeaters.json")
}

// refreshToneDir fetches the repeaters within 150 km with their tones
// from the hub (every 6 hours), keeping the last good list on disk.
func (s *service) refreshToneDir(ctx context.Context) {
	toneDir.mu.Lock()
	if toneDir.list == nil {
		if b, err := os.ReadFile(s.toneDirPath()); err == nil {
			json.Unmarshal(b, &toneDir.list)
		}
	}
	fresh := time.Since(toneDir.at) < 6*time.Hour
	toneDir.mu.Unlock()
	if fresh || s.cfg.TripURL == "" {
		return
	}
	lat, lon := s.position()
	err := func() error {
		cx, cancel := context.WithTimeout(ctx, 60*time.Second)
		defer cancel()
		u := fmt.Sprintf("%s/api/repeaters/near?lat=%.5f&lon=%.5f&radius_km=150&limit=3000", s.cfg.TripURL, lat, lon)
		req, _ := http.NewRequestWithContext(cx, http.MethodGet, u, nil)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			return err
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			return errors.New(res.Status)
		}
		var page struct {
			Results []dirRepeater `json:"results"`
		}
		if err := json.NewDecoder(res.Body).Decode(&page); err != nil {
			return err
		}
		var keep []dirRepeater
		for _, r := range page.Results {
			if r.ToneEncode != nil || r.ToneDecode != nil {
				keep = append(keep, r)
			}
		}
		toneDir.mu.Lock()
		toneDir.list, toneDir.at, toneDir.err = keep, time.Now(), ""
		toneDir.mu.Unlock()
		if b, err := json.Marshal(keep); err == nil {
			os.WriteFile(s.toneDirPath(), b, 0o644)
		}
		return nil
	}()
	if err != nil {
		toneDir.mu.Lock()
		toneDir.err, toneDir.at = err.Error(), time.Now().Add(-5*time.Hour) // retry in an hour
		toneDir.mu.Unlock()
	}
}

func toneOf(t *repeaters.Tone) (float64, string) {
	if t == nil {
		return 0, ""
	}
	if t.Kind == "dcs" {
		pol := t.Polarity
		if pol == "" {
			pol = "N"
		}
		return 0, "D" + t.Code + pol
	}
	return t.Hz, ""
}

func (l *listedTone) fill() {
	if l.DCS != "" {
		l.Label = "DCS " + strings.TrimPrefix(l.DCS, "D")
	} else {
		l.Label = fmt.Sprintf("PL %.1f", l.Hz)
	}
}

// listedFor is every listed tone for the channel, nearest station first:
// the repeater directory (what the repeater sends, else the tone it
// wants, which most repeaters also send), then the frequency database.
func listedFor(h Hit) []listedTone {
	var out []listedTone
	toneDir.mu.Lock()
	var cands []dirRepeater
	for _, r := range toneDir.list {
		if d := r.OutputHz - h.FreqHz; d >= -1500 && d <= 1500 && r.DistKm <= 250 {
			cands = append(cands, r)
		}
	}
	toneDir.mu.Unlock()
	sort.Slice(cands, func(i, j int) bool { return cands[i].DistKm < cands[j].DistKm })
	for _, r := range cands {
		t := r.ToneDecode
		if t == nil {
			t = r.ToneEncode
		}
		hz, dcs := toneOf(t)
		if hz == 0 && dcs == "" {
			continue
		}
		name := strings.TrimSpace(r.Call + " " + r.City)
		from := ""
		if len(r.Sources) > 0 {
			from = r.Sources[0].Source
		}
		l := listedTone{Hz: hz, DCS: dcs, Station: name, From: from, DistKm: math.Round(r.DistKm*10) / 10}
		l.fill()
		out = append(out, l)
	}
	if h.Match != nil && h.Match.Tone != "" {
		if t, ok := repeaters.ParseTone(h.Match.Tone); ok && t != nil {
			hz, dcs := toneOf(t)
			l := listedTone{Hz: hz, DCS: dcs, Station: h.Match.Name, From: "frequency database"}
			l.fill()
			out = append(out, l)
		}
	}
	return out
}

// checkListed compares what was heard with what is listed.
func checkListed(ti *toneInfo, listed []listedTone) {
	if len(listed) == 0 {
		return
	}
	heardHz, heardDCS := 0.0, ""
	if ti.CTCSS != nil && !ti.CTCSS.NonStandard {
		heardHz = ti.CTCSS.Hz
	}
	if ti.DCS != nil {
		heardDCS = ti.DCS.Code
	}
	same := func(l listedTone) bool {
		if l.DCS != "" && ti.DCS != nil {
			for _, c := range append([]string{ti.DCS.Code}, ti.DCS.Also...) {
				if c == l.DCS || strings.TrimRight(c, "NI") == strings.TrimRight(l.DCS, "NI") && len(l.DCS) == 4 {
					return true
				}
			}
		}
		return l.Hz > 0 && l.Hz == heardHz
	}
	for _, l := range listed {
		if same(l) {
			lc := l
			ti.Listed, ti.ListedCheck = &lc, "matches"
			ti.ListedNote = "matches listed " + l.Label
			if l.Station != "" {
				ti.ListedNote += " (" + l.Station + ")"
			}
			return
		}
	}
	l := listed[0]
	ti.Listed = &l
	who := ""
	if l.Station != "" {
		who = " (" + l.Station + ")"
	}
	switch {
	case heardHz > 0 || heardDCS != "":
		ti.ListedCheck = "differs"
		ti.ListedNote = fmt.Sprintf("differs from listed %s%s: heard %s", l.Label, who, ti.Label)
	case ti.CTCSS != nil && ti.CTCSS.NonStandard:
		ti.ListedCheck = "differs"
		ti.ListedNote = fmt.Sprintf("differs from listed %s%s: heard %s", l.Label, who, ti.Label)
	default:
		ti.ListedCheck = "not heard"
		ti.ListedNote = fmt.Sprintf("listed %s%s not heard (a repeater may not send its input tone)", l.Label, who)
	}
}

// ---------------------------------------------------------------- analysis

// toneEligible: analog FM with audio worth looking at.
func toneEligible(h Hit) bool {
	switch h.Mode {
	case "NFM", "FM", "":
	default:
		return false
	}
	return h.Digital == nil || h.Digital.Family == "dtmf"
}

// clipResp is the response the stored clip's audio went through: the
// 120 Hz DC block, and for the channelized watch the 300–3600 Hz speech
// filter as well.
func clipResp(channelized bool) func(float64) float64 {
	sf := speechFilter()
	cache := map[float64]float64{}
	var mu sync.Mutex
	return func(f float64) float64 {
		k := math.Round(f*20) / 20
		mu.Lock()
		defer mu.Unlock()
		if v, ok := cache[k]; ok {
			return v
		}
		v := dsp.DCBlockResponse(120, audioRate, k)
		if channelized {
			v *= sf.Response(k, audioRate)
		}
		cache[k] = v
		return v
	}
}

// tapOn is the carrier, per 20 ms block of the discriminator at 32 kS/s,
// from the noise squelch's quieting (as the live watch measures it).
func tapOn(disc []float32) []bool {
	const n = int(digiRate / 50)
	ns := dsp.NewNoiseSquelch(digiRate, 5_000, 4_000, 6_000)
	var on []bool
	prev := 0.0
	for i := 0; i+n <= len(disc); i += n {
		q := ns.Block(disc[i:i+n], false)
		on = append(on, (q+prev)/2 >= voiceCloseQ)
		prev = q
	}
	return on
}

// hopOn gates a hop-captured clip, which keeps the squelch hang: blocks
// whose 3–3.7 kHz hiss is 10 dB over the clip's median are the noise.
func hopOn(x []float32) []bool {
	const n = audioRate / 50
	bp := dsp.NewBandPass(3_000, 3_700, audioRate, 63)
	y := bp.Process(x, nil)
	var ps []float64
	for i := 0; i+n <= len(y); i += n {
		var p float64
		for _, v := range y[i : i+n] {
			p += float64(v) * float64(v)
		}
		ps = append(ps, p/n)
	}
	if len(ps) == 0 {
		return nil
	}
	med := dsp.Median(ps)
	on := make([]bool, len(ps))
	for i, p := range ps {
		on[i] = p < 10*med
	}
	return on
}

type toneOut struct {
	listed []listedTone
	info   *toneInfo
	sub    dsp.SubResult
	sig    []dsp.SigEvent
	dtmf   string
}

// analyseTones works out the tones of hit h from the tap's channel IQ
// (32 kS/s) when there is one, else from its stored audio.
func (s *service) analyseTones(h Hit, iq []complex64, capped bool) (toneOut, error) {
	var out toneOut
	listed := listedFor(h)
	out.listed = listed
	o := dsp.SubOpts{}
	for _, l := range listed {
		if l.Hz > 0 && o.ListedHz == 0 && o.ListedDCS == "" {
			o.ListedHz = l.Hz
		}
		if l.DCS != "" && o.ListedHz == 0 && o.ListedDCS == "" {
			o.ListedDCS = l.DCS
		}
	}
	hintLive := false
	if h.VAD != nil {
		if o.ListedHz == 0 && o.ListedDCS == "" && h.VAD.ToneHz > 0 {
			o.ListedHz, hintLive = h.VAD.ToneHz, true // test the live detector's tone on its own too
		}
		if o.ListedDCS == "" && h.VAD.DCS != "" {
			o.ListedDCS = h.VAD.DCS // breaks a tie between codes that look alike on the air
		}
	}
	ti := &toneInfo{V: toneVersion, At: time.Now().UTC()}
	var audio []float32
	if len(iq) >= int(0.5*digiRate) {
		disc := dsp.NewFMDemod(digiRate, 5_000).Process(iq, nil)
		on := tapOn(disc)
		nOn, lastOn := 0, -1
		for i, v := range on {
			if v {
				nOn++
				lastOn = i
			}
		}
		if nOn < len(on)/4 { // the quieting never read right: take it all
			for i := range on {
				on[i] = true
			}
			lastOn = len(on) - 1
		}
		o.On, o.Scale = on, 1
		o.CarrierEnd = !capped && lastOn >= 0 && len(on)-1-lastOn >= 5
		out.sub = dsp.AnalyseSubAudible(disc, digiRate, o)
		audio = dsp.NewRealDecimator(2, 3_800, digiRate, 63).Process(disc, nil)
		for b, v := range on { // silence the noise: nothing to find in it
			if !v {
				for i := b * 320; i < min(len(audio), (b+1)*320); i++ {
					audio[i] = 0
				}
			}
		}
		ti.Source = "discriminator"
	} else {
		if h.Audio == "" {
			return out, errors.New("no audio")
		}
		p, ok := lossless.FindAudio(filepath.Join(s.cfg.DataDir, "scanner", "audio"), h.Audio)
		if !ok {
			return out, errors.New("audio file gone")
		}
		x, err := readWAVFile(p)
		if err != nil {
			return out, err
		}
		o.Scale, o.Resp = 0.6, clipResp(h.VAD != nil)
		if h.VAD == nil {
			o.On = hopOn(x)
		}
		out.sub = dsp.AnalyseSubAudible(x, audioRate, o)
		audio = x
		ti.Source = "clip audio"
		if h.VAD != nil {
			ti.Note = "from the stored clip, whose audio was filtered to 300–3600 Hz: the sub-audible band is 15–40 dB down in it"
		}
	}
	ti.Seconds, ti.Hum, ti.TailMs = out.sub.Seconds, out.sub.Hum, out.sub.TailMs
	ti.CTCSS, ti.DCS = out.sub.CTCSS, out.sub.DCS
	ti.DCSComb = out.sub.DCSComb
	if ti.CTCSS != nil && ti.CTCSS.ByListed && hintLive {
		ti.CTCSS.ByListed = false
		ti.CTCSS.Note = "confirmed at the tone the live detector heard (one tone tested on its own, so a lower threshold)"
	}
	if out.sub.Note != "" && ti.Note == "" {
		ti.Note = out.sub.Note
	}
	switch {
	case ti.DCS != nil:
		ti.Label = "DCS " + strings.TrimPrefix(ti.DCS.Code, "D")
	case ti.CTCSS != nil && ti.CTCSS.NonStandard:
		ti.Label = fmt.Sprintf("tone %.1f Hz (non-standard)", ti.CTCSS.MeasuredHz)
	case ti.CTCSS != nil:
		ti.Label = fmt.Sprintf("PL %.1f", ti.CTCSS.Hz)
	case ti.DCSComb:
		ti.Label = "DCS (code not read)"
	}
	checkListed(ti, listed)
	out.info = ti
	if len(audio) > 5*60*audioRate {
		audio = audio[:5*60*audioRate]
	}
	out.sig = dsp.Signalling(audio, audioRate, h.Category)
	if d := dsp.DTMF(audio, audioRate); d != "" {
		out.dtmf = d
	}
	return out, nil
}

// apply writes an analysis onto the hit, keeping the old fields'
// meaning (ctcss_hz is a standard tone, dcs "D023N").
func (t toneOut) apply(h *Hit) {
	ti := t.info
	// what the hit said before any analysis: the voice watch's live
	// detector (kept in its lock summary), or for a hop capture the old
	// quick check, remembered on the first analysis
	orig := ""
	if h.Tones != nil {
		orig = h.Tones.Orig
	} else if h.DCS != "" {
		orig = "DCS " + strings.TrimPrefix(h.DCS, "D")
	} else if h.CTCSSHz > 0 {
		orig = fmt.Sprintf("PL %.1f", h.CTCSSHz)
	}
	ti.Orig = orig
	liveDCS, liveHz := "", 0.0
	if h.VAD != nil {
		liveDCS, liveHz = h.VAD.DCS, h.VAD.ToneHz
	}
	live := ""
	switch {
	case liveDCS != "":
		live = "DCS " + strings.TrimPrefix(liveDCS, "D")
	case liveHz > 0:
		live = fmt.Sprintf("PL %.1f", liveHz)
	}
	h.ToneConf, h.ToneErrHz, h.ToneLevelDB = 0, nil, nil
	switch {
	case ti.DCS != nil:
		h.DCS, h.CTCSSHz = ti.DCS.Code, 0
		h.ToneConf = ti.DCS.Conf
	case ti.CTCSS != nil:
		if ti.CTCSS.NonStandard {
			h.CTCSSHz = 0
		} else {
			h.CTCSSHz = ti.CTCSS.Hz
		}
		h.DCS = ""
		h.ToneConf = ti.CTCSS.Conf
		e, l := ti.CTCSS.ErrHz, ti.CTCSS.LevelDB
		h.ToneErrHz, h.ToneLevelDB = &e, &l
	case live != "":
		// the voice watch's live detector heard it (five agreeing looks
		// at the discriminator) and this look can't say: keep its word
		switch {
		case liveDCS == "" && ti.DCSComb:
			// the live detector said CTCSS, but the audio carries a DCS
			// code's comb: the comb is the stronger evidence
			ti.Note = "the live detector said " + live + ", but the audio carries a DCS code (its 5.84 Hz line comb)"
			ti.Label, live = "DCS (code not read)", ""
			liveHz = 0
		case liveDCS != "" && ti.DCSComb:
			ti.Note = "the DCS code's line comb is in the stored audio; the code is the live detector's (the stored audio is filtered too much to read it)"
			h.ToneConf = 0.8
		case ti.Source == "clip audio":
			ti.Note = "the live detector's " + live + ", not confirmed in the stored audio (it was filtered to 300–3600 Hz)"
			h.ToneConf = 0.3
		default:
			ti.Note = "the live detector's " + live + "; the whole-clip look didn't find it"
			h.ToneConf = 0.3
		}
		h.DCS, h.CTCSSHz = liveDCS, liveHz
		ti.Label = live
		tmp := *ti
		tmp.Listed, tmp.ListedCheck, tmp.ListedNote = nil, "", ""
		if liveDCS != "" {
			tmp.DCS = &dsp.DCSDetect{Code: liveDCS}
		} else {
			tmp.CTCSS = &dsp.ToneDetect{Hz: liveHz}
		}
		checkListed(&tmp, t.listed)
		ti.Listed, ti.ListedCheck, ti.ListedNote = tmp.Listed, tmp.ListedCheck, tmp.ListedNote
	default:
		h.CTCSSHz, h.DCS = 0, ""
	}
	if orig != "" && orig != ti.Label {
		ti.Live = orig
	}
	h.Tail = t.sub.Tail
	if h.Tail == "" && h.VAD != nil && strings.Contains(h.VAD.EndBy, "reverse burst") {
		h.Tail = "reverse burst (seen live)"
	}
	h.Signalling = t.sig
	if t.dtmf != "" && h.DTMF == "" {
		h.DTMF = t.dtmf
	}
	if len(h.Signalling) == 0 && h.DTMF != "" {
		h.Signalling = []dsp.SigEvent{{Kind: "dtmf", Label: "DTMF " + h.DTMF, Value: h.DTMF}}
	} else if h.DTMF != "" {
		h.Signalling = append([]dsp.SigEvent{{Kind: "dtmf", Label: "DTMF " + h.DTMF, Value: h.DTMF}}, h.Signalling...)
	}
	// a key-up with no speech at all and a code: a kerchunk (the live
	// verdict only knew about the tones it had found itself)
	if h.VAD != nil && h.VAD.VoicedPct == 0 && (h.VAD.Verdict == "voice" || h.VAD.Verdict == "tone") && ti.Label != "" {
		v := *h.VAD
		v.Verdict = "kerchunk"
		h.VAD = &v
	}
	h.Tones = ti
}

// ---------------------------------------------------------------- spectrum sidecar

type subSidecar struct {
	ID       string          `json:"id"`
	Source   string          `json:"source"`
	Spec     []float32       `json:"spec"`
	StepHz   float64         `json:"step_hz"`
	FloorDB  float64         `json:"floor_db"`
	CTCSS    *dsp.ToneDetect `json:"ctcss,omitempty"`
	DCS      *dsp.DCSDetect  `json:"dcs,omitempty"`
	Listed   *listedTone     `json:"listed,omitempty"`
	Tail     string          `json:"tail,omitempty"`
	Note     string          `json:"note,omitempty"`
	Seconds  float64         `json:"seconds"`
	Measured time.Time       `json:"at"`
}

func (s *service) toneDirOf() string { return filepath.Join(s.cfg.DataDir, "scanner", "tones") }

func (s *service) saveSidecar(id string, t toneOut) {
	if len(t.sub.Spec) == 0 {
		return
	}
	dir := s.toneDirOf()
	if os.MkdirAll(dir, 0o755) != nil {
		return
	}
	sc := subSidecar{ID: id, Source: t.info.Source, Spec: t.sub.Spec, StepHz: t.sub.SpecStep, FloorDB: t.sub.FloorDB,
		CTCSS: t.sub.CTCSS, DCS: t.sub.DCS, Listed: t.info.Listed, Tail: t.sub.Tail, Note: t.info.Note, Seconds: t.sub.Seconds, Measured: t.info.At}
	b, err := json.Marshal(sc)
	if err != nil {
		return
	}
	tmp := filepath.Join(dir, id+".json.tmp")
	if os.WriteFile(tmp, b, 0o644) == nil {
		os.Rename(tmp, filepath.Join(dir, id+".json"))
	}
}

// pruneSidecars keeps the newest 5000 spectra.
func (s *service) pruneSidecars() {
	ents, err := os.ReadDir(s.toneDirOf())
	if err != nil || len(ents) <= 5000 {
		return
	}
	sort.Slice(ents, func(i, j int) bool { return ents[i].Name() < ents[j].Name() }) // ids start with the time
	for _, e := range ents[:len(ents)-5000] {
		os.Remove(filepath.Join(s.toneDirOf(), e.Name()))
	}
}

// ---------------------------------------------------------------- the worker

type toneJob struct {
	id     string
	iq     []complex64
	capped bool
}

var tonesQ = make(chan toneJob, 8) // up to 30 s of IQ each (7.7 MB)

// queueTones hands a just-saved hit to the tone worker (never blocks;
// a full queue leaves the hit for the backfill).
func (s *service) queueTones(h Hit, tap *digiTap) {
	if !toneEligible(h) {
		return
	}
	j := toneJob{id: h.ID}
	if tap != nil {
		j.iq, j.capped = tap.iq, len(tap.iq) >= tap.max
	}
	select {
	case tonesQ <- j:
	default:
	}
}

func (s *service) runToneJob(j toneJob) error {
	h, ok := s.hits.get(j.id)
	if !ok {
		return errors.New("hit gone")
	}
	t, err := s.analyseTones(h, j.iq, j.capped)
	if err != nil {
		return err
	}
	nh, ok := s.hits.update(j.id, func(x *Hit) { t.apply(x) })
	if !ok {
		return errors.New("hit gone")
	}
	s.saveSidecar(j.id, t)
	s.publish("scanner/hit", false, nh)
	return nil
}

func (s *service) toneWorker(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case j := <-tonesQ:
			if err := s.runToneJob(j); err != nil {
				s.log.Debug("tones", "id", j.id, "err", err)
			}
		}
	}
}

// ---------------------------------------------------------------- backfill

type toneBackfill struct {
	mu sync.Mutex
	st toneBFStats
}

type toneBFStats struct {
	Running  bool           `json:"running"`
	Started  time.Time      `json:"started,omitempty"`
	Finished time.Time      `json:"finished,omitempty"`
	Total    int            `json:"total"`
	Done     int            `json:"done"`
	Failed   int            `json:"failed"`
	CTCSS    int            `json:"ctcss"`
	DCS      int            `json:"dcs"`
	NonStd   int            `json:"nonstandard"`
	KeptLive int            `json:"kept_live"`
	Cleared  int            `json:"cleared"` // an old tone the analysis didn't confirm
	Matches  int            `json:"listed_matches"`
	Differs  int            `json:"listed_differs"`
	NotHeard int            `json:"listed_not_heard"`
	Signals  int            `json:"signalling"`
	Tails    map[string]int `json:"tails"`
	Errors   []string       `json:"errors,omitempty"`
}

var toneBF = &toneBackfill{}

func (b *toneBackfill) snapshot() map[string]any {
	b.mu.Lock()
	defer b.mu.Unlock()
	raw, _ := json.Marshal(b.st)
	var m map[string]any
	json.Unmarshal(raw, &m)
	return m
}

// backfillTones analyses every stored hit with audio (force: ones done
// before too), one at a time with a pause between, waiting out passes.
func (s *service) backfillTones(ctx context.Context, force bool) {
	b := toneBF
	b.mu.Lock()
	if b.st.Running {
		b.mu.Unlock()
		return
	}
	b.st = toneBFStats{Running: true, Started: time.Now().UTC(), Tails: map[string]int{}}
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		b.st.Running, b.st.Finished = false, time.Now().UTC()
		b.mu.Unlock()
		s.pruneSidecars()
	}()
	var todo []Hit
	for _, h := range s.hits.list(0, time.Time{}) {
		if h.Audio == "" || !toneEligible(h) || (!force && h.Tones != nil && h.Tones.V >= toneVersion) {
			continue
		}
		todo = append(todo, h)
	}
	b.mu.Lock()
	b.st.Total = len(todo)
	b.mu.Unlock()
	for _, h := range todo {
		for {
			if ctx.Err() != nil {
				return
			}
			// stay out of the way of a pass (15 min before it until it's
			// over) and of a busy machine (1-minute load over 1.5 per CPU)
			nb := s.guard.NextBlock(time.Now())
			if (nb.IsZero() || time.Until(nb) > 15*time.Minute) && loadPerCPU() < 1.5 {
				break
			}
			time.Sleep(30 * time.Second)
		}
		hadTone := h.CTCSSHz > 0 || h.DCS != ""
		t0 := time.Now()
		t, err := s.analyseTones(h, nil, false)
		rest := max(time.Second, 3*time.Since(t0)) // at most a quarter of one core
		b.mu.Lock()
		b.st.Done++
		if err != nil {
			b.st.Failed++
			if len(b.st.Errors) < 20 {
				b.st.Errors = append(b.st.Errors, h.ID+": "+err.Error())
			}
			b.mu.Unlock()
			continue
		}
		b.mu.Unlock()
		nh, ok := s.hits.update(h.ID, func(x *Hit) { t.apply(x) })
		if !ok {
			continue
		}
		s.saveSidecar(h.ID, t)
		b.mu.Lock()
		ti := nh.Tones
		switch {
		case ti.DCS != nil:
			b.st.DCS++
		case ti.CTCSS != nil && ti.CTCSS.NonStandard:
			b.st.NonStd++
		case ti.CTCSS != nil:
			b.st.CTCSS++
		case nh.CTCSSHz > 0 || nh.DCS != "":
			b.st.KeptLive++
		case hadTone:
			b.st.Cleared++
		}
		switch ti.ListedCheck {
		case "matches":
			b.st.Matches++
		case "differs":
			b.st.Differs++
		case "not heard":
			b.st.NotHeard++
		}
		if len(nh.Signalling) > 0 {
			b.st.Signals++
		}
		if nh.Tail != "" {
			b.st.Tails[nh.Tail]++
		}
		b.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-time.After(rest):
		}
	}
	s.log.Info("tone backfill done", "total", b.st.Total, "ctcss", b.st.CTCSS, "dcs", b.st.DCS, "kept_live", b.st.KeptLive, "cleared", b.st.Cleared)
}

// loadPerCPU is the 1-minute load average over the CPU count (0 when
// it can't be read).
func loadPerCPU() float64 {
	b, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return 0
	}
	f := strings.Fields(string(b))
	if len(f) == 0 {
		return 0
	}
	var l float64
	fmt.Sscan(f[0], &l)
	return l / float64(runtime.NumCPU())
}

func (s *service) registerTones(mux *http.ServeMux) {
	ctx := context.Background()
	go func() {
		s.refreshToneDir(ctx)
		for range time.Tick(time.Hour) {
			s.refreshToneDir(ctx)
		}
	}()
	go s.toneWorker(ctx)
	go func() { // clips from before this analysis existed
		time.Sleep(3 * time.Minute)
		if envBool("TONE_BACKFILL", true) {
			s.backfillTones(ctx, false)
		}
	}()
	mux.HandleFunc("GET /api/scanner/hits/{id}/subaudible", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if !toneIDRe.MatchString(id) {
			http.NotFound(w, r)
			return
		}
		b, err := os.ReadFile(filepath.Join(s.toneDirOf(), id+".json"))
		if err != nil {
			http.Error(w, "no sub-audible analysis for this clip", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "max-age=60")
		w.Write(b)
	})
	mux.HandleFunc("GET /api/scanner/tones/backfill", func(w http.ResponseWriter, _ *http.Request) {
		m := toneBF.snapshot()
		toneDir.mu.Lock()
		m["directory_repeaters_with_tones"] = len(toneDir.list)
		if toneDir.err != "" {
			m["directory_error"] = toneDir.err
		}
		toneDir.mu.Unlock()
		writeJSON(w, m)
	})
	mux.HandleFunc("POST /api/scanner/tones/backfill", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Force bool `json:"force"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		go s.backfillTones(ctx, req.Force)
		w.WriteHeader(http.StatusAccepted)
		writeJSON(w, toneBF.snapshot())
	})
}
