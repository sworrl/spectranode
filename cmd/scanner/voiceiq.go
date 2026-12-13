package main

// Channel IQ for weak voice openings, so a clip can be demodulated again
// offline with better (slower) methods than the live discriminator: a
// narrower channel filter, a PLL or FM-feedback demodulator, click
// removal (internal/dsp fmthresh.go, cleanup.go here).
//
// While a watched channel is open (candidate, locked or data), every
// block of its channel-filtered complex baseband (the ±8 kHz NFM filter's
// output at 32 kS/s, the discriminator's input) is kept in memory as
// int16 I/Q. FM is constant-envelope, so one scale set on the first block
// (RMS at −15 dBFS, 14 dB of headroom for noise peaks) holds for the whole
// opening. When the turn ends as voice, tone or kerchunk with the median
// quieting under VOICE_IQ_MAXQ (12 dB: a weak, noisy signal; strong ones
// gain nothing from re-demodulation) and at least 2 s long, it is written
// next to nothing else as a stereo WAV (I left, Q right, 32 kHz) under
// scanner/voiceiq/, then FLAC-compressed (lossless) at low priority.
// Its first sample lines up with the clip's first audio sample.
//
// Cost: 128 kB/s per open channel in memory (capped at VOICE_IQ_MAX_S),
// about 100 kB/s on disk after FLAC. Kept VOICE_IQ_KEEP (14 days), the
// folder capped at VOICE_IQ_MAX_MB (1500), never past the clip's own
// audio, starred clips' IQ kept as long as the clip.
//
//	VOICE_IQ=weak (default) | all | off

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/sworrl/spectranode/internal/env"
	"github.com/sworrl/spectranode/internal/lossless"
)

const voiceIQRate = watchOut // 32 kS/s complex

// voiceIQ is one opening's channel IQ.
type voiceIQ struct {
	start time.Time
	scale float64
	data  []int16 // I, Q, I, Q ...
	sat   int     // samples that hit full scale
	full  bool
	lastY []complex64 // this block's channel IQ, for the live cleaner (livecleanup.go)
	live  *liveClean
}

// voiceIQMeta is the sidecar next to the IQ file.
type voiceIQMeta struct {
	ID         string    `json:"id"`
	FreqHz     int64     `json:"freq_hz"`
	Name       string    `json:"name,omitempty"`
	Start      time.Time `json:"start"`
	RateHz     int       `json:"rate_hz"`
	Samples    int       `json:"samples"`
	Scale      float64   `json:"scale"`       // int16 = round(iq·scale)
	Saturated  int       `json:"saturated"`   // samples clipped at full scale
	Filter     string    `json:"filter"`      // what the IQ already went through
	QuietingDB float64   `json:"quieting_db"` // median, from the voice lock
	SNRdB      float64   `json:"peak_snr_db"` // squelch-filter peak
	Verdict    string    `json:"verdict"`     // voice tone kerchunk
	ToneHz     float64   `json:"tone_hz,omitempty"`
	Truncated  bool      `json:"truncated,omitempty"` // hit VOICE_IQ_MAX_S
	File       string    `json:"file"`
}

func voiceIQDir(s *service) string { return filepath.Join(s.cfg.DataDir, "scanner", "voiceiq") }

func voiceIQMode() string { return strings.ToLower(env.String("VOICE_IQ", "weak")) }

// iqKeep adds one block of channel IQ while the channel is open. A new
// opening (c.start moved) starts a new buffer.
func (c *wchan) iqKeep(y []complex64) {
	c.iqr.lastY = y
	if len(y) == 0 || voiceIQOff {
		return
	}
	r := &c.iqr
	if !r.start.Equal(c.start) {
		if cap(r.data) > 8<<20 { // don't hold on to a long opening's memory
			r.data = nil
		}
		r.start, r.data, r.sat, r.full, r.scale = c.start, r.data[:0], 0, false, 0
	}
	if r.full {
		return
	}
	if r.scale == 0 {
		var p float64
		for _, v := range y {
			p += float64(real(v))*float64(real(v)) + float64(imag(v))*float64(imag(v))
		}
		rms := math.Sqrt(p / float64(len(y)))
		if rms <= 0 {
			return
		}
		r.scale = 5800 / rms // −15 dBFS RMS
	}
	if len(r.data)/2 >= voiceIQMaxS*voiceIQRate {
		r.full = true
		return
	}
	for _, v := range y {
		r.data = append(r.data, q16(float64(real(v))*r.scale, &r.sat), q16(float64(imag(v))*r.scale, &r.sat))
	}
}

func q16(x float64, sat *int) int16 {
	switch {
	case x >= 32767:
		*sat++
		return 32767
	case x <= -32767:
		*sat++
		return -32767
	}
	return int16(math.Round(x))
}

var (
	voiceIQOff  = voiceIQMode() == "off"
	voiceIQMaxS = viqInt("VOICE_IQ_MAX_S", 150)
)

// iqSave writes the opening's IQ when it is worth keeping (see the top).
// Called by endTurn while c.rec is still the clip; audio is the clip's
// length in 16 kHz samples, so the IQ is cut to the same span (the tail
// the lock trimmed off the audio goes too).
func (e *engine) iqSave(c *wchan, vs *vadSummary) {
	r := &c.iqr
	if voiceIQOff || c.rec == nil || vs == nil || !r.start.Equal(c.start) || len(r.data) == 0 {
		return
	}
	weakQ := viqFloat("VOICE_IQ_MAXQ", 12)
	if vs.Verdict == "data" || (voiceIQMode() != "all" && vs.QuietingDB >= weakQ) {
		return
	}
	n := int(c.rec.n) // IQ samples: two per 16 kHz audio sample (2 bytes each)
	if n < 2*voiceIQRate {
		return // under 2 s
	}
	n = min(n, len(r.data)/2)
	data := make([]int16, 2*n)
	copy(data, r.data[:2*n])
	meta := voiceIQMeta{ID: c.rec.id, FreqHz: c.c.FreqHz, Name: c.c.Name, Start: c.rec.start, RateHz: voiceIQRate, Samples: n, Scale: r.scale,
		Saturated: r.sat, Filter: "PFB bank channel, fine mixer and AFC, ±8 kHz NFM channel FIR (65 taps, Blackman)",
		QuietingDB: vs.QuietingDB, SNRdB: math.Round(c.peak*10) / 10, Verdict: vs.Verdict, ToneHz: vs.ToneHz, Truncated: r.full}
	r.data = r.data[:0]
	r.start = time.Time{}
	dir := voiceIQDir(e.s)
	go func() {
		if err := writeVoiceIQ(dir, meta, data); err != nil {
			e.s.log.Warn("voice iq", "id", meta.ID, "err", err)
		}
	}()
}

func viqInt(k string, def int) int {
	if v, err := env.Int(k, def); err == nil {
		return v
	}
	return def
}

func viqFloat(k string, def float64) float64 {
	if v, err := env.Float(k, def); err == nil {
		return v
	}
	return def
}

// writeVoiceIQ writes <id>.iq.wav and <id>.iq.json, then replaces the WAV
// with a verified FLAC at low priority.
func writeVoiceIQ(dir string, meta voiceIQMeta, data []int16) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	wav := filepath.Join(dir, meta.ID+".iq.wav")
	if err := os.WriteFile(wav, stereoWAV(data, meta.RateHz), 0o644); err != nil {
		return err
	}
	meta.File = filepath.Base(wav)
	writeIQMeta(dir, meta)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	fl := strings.TrimSuffix(wav, ".wav") + ".flac"
	if _, err := lossless.EncodeFLAC(ctx, wav, fl); err == nil {
		os.Remove(wav)
		meta.File = filepath.Base(fl)
		writeIQMeta(dir, meta)
	}
	return nil
}

func writeIQMeta(dir string, meta voiceIQMeta) {
	b, _ := json.MarshalIndent(meta, "", " ")
	tmp := filepath.Join(dir, meta.ID+".iq.json.tmp")
	if os.WriteFile(tmp, b, 0o644) == nil {
		os.Rename(tmp, filepath.Join(dir, meta.ID+".iq.json"))
	}
}

// stereoWAV is a 16-bit two-channel WAV of interleaved samples.
func stereoWAV(data []int16, rate int) []byte {
	n := len(data) * 2
	b := make([]byte, 44+n)
	copy(b, "RIFF")
	binary.LittleEndian.PutUint32(b[4:], uint32(36+n))
	copy(b[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(b[16:], 16)
	binary.LittleEndian.PutUint16(b[20:], 1)
	binary.LittleEndian.PutUint16(b[22:], 2)
	binary.LittleEndian.PutUint32(b[24:], uint32(rate))
	binary.LittleEndian.PutUint32(b[28:], uint32(rate*4))
	binary.LittleEndian.PutUint16(b[32:], 4)
	binary.LittleEndian.PutUint16(b[34:], 16)
	copy(b[36:], "data")
	binary.LittleEndian.PutUint32(b[40:], uint32(n))
	for i, v := range data {
		binary.LittleEndian.PutUint16(b[44+2*i:], uint16(v))
	}
	return b
}

// readVoiceIQ loads an opening's IQ as complex samples (unscaled back to
// the channel filter's units) with its sidecar.
func readVoiceIQ(dir, id string) ([]complex64, voiceIQMeta, error) {
	var meta voiceIQMeta
	b, err := os.ReadFile(filepath.Join(dir, id+".iq.json"))
	if err != nil {
		return nil, meta, err
	}
	if err := json.Unmarshal(b, &meta); err != nil {
		return nil, meta, err
	}
	p := filepath.Join(dir, meta.File)
	var raw []byte
	if strings.HasSuffix(p, ".flac") {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		rc, err := lossless.DecodeFLAC(ctx, p)
		if err != nil {
			return nil, meta, err
		}
		defer rc.Close()
		var buf []byte
		tmp := make([]byte, 1<<16)
		for {
			k, err := rc.Read(tmp)
			buf = append(buf, tmp[:k]...)
			if err != nil {
				break
			}
		}
		raw = buf
	} else if raw, err = os.ReadFile(p); err != nil {
		return nil, meta, err
	}
	if len(raw) < 44 {
		return nil, meta, os.ErrInvalid
	}
	pcm := raw[44:]
	out := make([]complex64, len(pcm)/4)
	inv := 1 / meta.Scale
	for i := range out {
		re := int16(binary.LittleEndian.Uint16(pcm[4*i:]))
		im := int16(binary.LittleEndian.Uint16(pcm[4*i+2:]))
		out[i] = complex(float32(float64(re)*inv), float32(float64(im)*inv))
	}
	return out, meta, nil
}

// pruneVoiceIQ: IQ goes after VOICE_IQ_KEEP or with its clip's audio,
// oldest first over VOICE_IQ_MAX_MB; starred clips keep theirs.
func (s *service) pruneVoiceIQ() {
	dir := voiceIQDir(s)
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	keep := envDur("VOICE_IQ_KEEP", 14*24*time.Hour)
	maxB := int64(viqInt("VOICE_IQ_MAX_MB", 1500)) << 20
	type item struct {
		id    string
		files []string
		bytes int64
		mod   time.Time
	}
	by := map[string]*item{}
	for _, e := range ents {
		n := e.Name()
		i := strings.Index(n, ".iq.")
		if e.IsDir() || i < 0 {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			continue
		}
		id := n[:i]
		it := by[id]
		if it == nil {
			it = &item{id: id, mod: fi.ModTime()}
			by[id] = it
		}
		it.files = append(it.files, n)
		it.bytes += fi.Size()
	}
	var items []*item
	var total int64
	for _, it := range by {
		items = append(items, it)
		total += it.bytes
	}
	sort.Slice(items, func(a, b int) bool { return items[a].id < items[b].id })
	now := time.Now()
	for _, it := range items {
		starred := s.keep.has(it.id)
		h, inLog := s.hits.get(it.id)
		gone := inLog && h.Audio == "" && h.AudioRemoved != ""
		old := now.Sub(it.mod) > keep && !starred
		over := total > maxB && !starred
		if !(gone || old || over) || now.Sub(it.mod) < 10*time.Minute {
			continue
		}
		for _, f := range it.files {
			os.Remove(filepath.Join(dir, f))
		}
		total -= it.bytes
	}
}

// runVoiceIQ prunes the IQ folder every 10 minutes.
func (s *service) runVoiceIQ(ctx context.Context) {
	t := time.NewTicker(10 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.pruneVoiceIQ()
		}
	}
}
