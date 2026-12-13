package main

// Live transcription on FM, driven by the music/speech classifier
// (internal/fm/classify.go). Two toggles on the FM screen, both off by
// default:
//
//   - captions: talk (DJ, ads, news, weather, traffic, station IDs) is sent
//     to whisper in chunks of about 5 s as it happens and shown as a live
//     caption. When the talk ends (2 s of music or silence) the chunks make
//     one segment, which is read for its kind (fmextract.go), checked
//     against RDS, kept in DATA_DIR/scanner/fm/talk.jsonl and added to the
//     codex under the station's name.
//   - lyrics: during music, 10 s of a vocal-lifted mix (internal/fm/
//     vocal.go: mid minus side per bin, voice band) goes to whisper now and
//     then, and what comes back is kept as "lyrics as heard": machine-heard,
//     low confidence, never fetched from anywhere. Attached to the song
//     playing when one is identified.
//
// Every second's verdict also goes on a timeline (music / talk / silence,
// relabelled ad / news / ... once a talk segment is read), for the bar on
// the FM screen.
//
// CPU. One whisper request at a time from FM, captions before lyrics, and
// only while the scanner's own transcription queue is empty (the voice
// watch comes first). Lyrics at most one chunk per 30 s: a 10 s chunk
// took whisper about 7.5 s on the station, so lyrics alone keep it busy
// a quarter of the time. The whisper server's own thread limit (2 cores
// on the VM) caps the rest.

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/sworrl/spectranode/internal/asr"
	"github.com/sworrl/spectranode/internal/fm"
	"github.com/sworrl/spectranode/internal/wx"
)

const (
	fmCaptionChunk = 5 * time.Second
	fmTalkGap      = 2 * time.Second
	fmTalkPreroll  = 2 * time.Second
	fmLyricChunk   = 10 * time.Second
	fmLyricEvery   = 30 * time.Second
	fmTalkKeep     = 2000
	fmTimelineN    = 3600 // one hour of seconds
)

// fmLiveSettings are the FM screen's toggles, kept across restarts.
type fmLiveSettings struct {
	Captions bool   `json:"captions"`  // live transcription of talk
	Lyrics   bool   `json:"lyrics"`    // best-effort lyrics during music
	SongAuto string `json:"song_auto"` // automatic song ID during music: off, acoustid, shazam (shazam means AcoustID first if a key is set, then Shazam)
}

type fmTalkSeg struct {
	ID        string    `json:"id"`
	Start     time.Time `json:"start"`
	End       time.Time `json:"end"`
	FreqHz    int64     `json:"freq_hz"`
	Call      string    `json:"call,omitempty"`
	PS        string    `json:"ps,omitempty"`
	Kind      string    `json:"kind"` // talk (DJ talk), station_id, song_announce, ad, news, weather, traffic, eas
	Text      string    `json:"text"`
	Found     fmFound   `json:"found"`
	RDSAgrees *bool     `json:"rds_agrees,omitempty"`
	Conf      float64   `json:"confidence,omitempty"`
	Chunks    int       `json:"chunks"`
	TookS     float64   `json:"took_s"`
}

type fmCaption struct {
	ID    string    `json:"id"`
	Seg   string    `json:"seg"`
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
	Text  string    `json:"text"`
	Conf  float64   `json:"confidence"`
	Kind  string    `json:"kind,omitempty"` // filled when the segment is read
	TookS float64   `json:"took_s"`
}

type fmLyric struct {
	ID     string    `json:"id"`
	Start  time.Time `json:"start"`
	End    time.Time `json:"end"`
	FreqHz int64     `json:"freq_hz"`
	Call   string    `json:"call,omitempty"`
	SongID string    `json:"song_id,omitempty"` // played-songs log entry, when the song was known
	Title  string    `json:"title,omitempty"`
	Artist string    `json:"artist,omitempty"`
	Text   string    `json:"text"`
	Conf   float64   `json:"confidence"`
	Note   string    `json:"note"`
}

type fmTick struct {
	T int64  `json:"t"` // unix seconds
	C string `json:"c"` // music speech mixed silence
	K string `json:"k,omitempty"`
}

type fmSegState struct {
	id       string
	start    time.Time
	freq     int64
	rds      fm.RDSState
	pending  int
	closed   bool
	caps     []fmCaption
	took     time.Duration
	lastConf float64
}

type fmWhisperJob struct {
	kind  string // caption lyric
	seg   *fmSegState
	start time.Time
	end   time.Time
	pcm   []float32
	freq  int64
}

type fmTalk struct {
	h      *fmHub
	client *asr.Client
	dir    string

	mu       sync.Mutex
	set      fmLiveSettings
	freq     int64
	cls      fm.Class
	pre      []float32
	chunk    []float32
	chunkAt  time.Time
	seg      *fmSegState
	quiet    time.Duration
	vl       *fm.VocalLift
	lyr      []float32
	lyrAt    time.Time
	lastLyr  time.Time
	timeline []fmTick
	caps     []fmCaption
	lyrics   []fmLyric
	segs     []fmTalkSeg
	busy     string
	lastTook float64
	capQ     chan fmWhisperJob
	lyrQ     chan fmWhisperJob
}

func newFMTalk(h *fmHub) *fmTalk {
	t := &fmTalk{h: h, dir: filepath.Join(h.s.cfg.DataDir, "scanner", "fm"), vl: fm.NewVocalLift(),
		set: fmLiveSettings{SongAuto: "acoustid"}, capQ: make(chan fmWhisperJob, 4), lyrQ: make(chan fmWhisperJob, 1)}
	if h.s.trans != nil {
		t.client = h.s.trans.client
	}
	if b, err := os.ReadFile(filepath.Join(t.dir, "live.json")); err == nil {
		json.Unmarshal(b, &t.set)
	}
	t.segs = loadJSONL[fmTalkSeg](filepath.Join(t.dir, "talk.jsonl"), fmTalkKeep)
	t.lyrics = loadJSONL[fmLyric](filepath.Join(t.dir, "lyrics.jsonl"), 500)
	return t
}

func loadJSONL[T any](path string, keep int) []T {
	var out []T
	f, err := os.Open(path)
	if err != nil {
		return out
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var v T
		if json.Unmarshal(sc.Bytes(), &v) == nil {
			out = append(out, v)
		}
	}
	if len(out) > keep {
		out = out[len(out)-keep:]
	}
	return out
}

func (t *fmTalk) settings() fmLiveSettings {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.set
}

func (t *fmTalk) setSettings(s fmLiveSettings) (fmLiveSettings, error) {
	switch s.SongAuto {
	case "", "off", "acoustid", "shazam":
	default:
		return t.settings(), fmt.Errorf("song_auto must be off, acoustid or shazam")
	}
	if s.SongAuto == "" {
		s.SongAuto = "off"
	}
	t.mu.Lock()
	t.set = s
	if !s.Captions {
		t.chunk, t.seg = nil, nil
	}
	if !s.Lyrics {
		t.lyr = nil
	}
	t.mu.Unlock()
	os.MkdirAll(t.dir, 0o755)
	b, _ := json.Marshal(s)
	return s, writeFileAtomic(filepath.Join(t.dir, "live.json"), b)
}

func (t *fmTalk) onTune(f int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.closeSegLocked()
	t.freq, t.pre, t.chunk, t.lyr, t.cls = f, nil, nil, nil, fm.Class{}
	t.vl = fm.NewVocalLift()
}

// verdict is called once a second with the classifier's verdict.
func (t *fmTalk) verdict(c fm.Class) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.cls = c
	t.timeline = append(t.timeline, fmTick{T: time.Now().Unix(), C: c.Class})
	if len(t.timeline) > fmTimelineN {
		t.timeline = t.timeline[len(t.timeline)-fmTimelineN:]
	}
}

func talky(c string) bool { return c == "speech" || c == "mixed" }

// feed takes every block of audio (16 kHz mono, 32 kHz stereo).
func (t *fmTalk) feed(mono, stereo []float32, c fm.Class) {
	if t.client == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	blk := time.Duration(len(mono)) * time.Second / fm.MonoRate
	now := time.Now()
	if t.set.Captions {
		switch {
		case talky(c.Class):
			if t.seg == nil {
				t.seg = &fmSegState{id: fmt.Sprintf("fmtalk-%s-%d", now.Format("20060102-150405"), t.freq/100_000),
					start: now.Add(-fmTalkPreroll), freq: t.freq, rds: t.rdsLocked()}
				t.chunk = append([]float32(nil), t.pre...)
				t.chunkAt = t.seg.start
			}
			t.chunk = append(t.chunk, mono...)
			t.quiet = 0
		case t.seg != nil:
			t.chunk = append(t.chunk, mono...)
			t.quiet += blk
			if t.quiet >= fmTalkGap {
				t.flushChunkLocked(now, true)
				t.closeSegLocked()
			}
		}
		if t.seg != nil && time.Duration(len(t.chunk))*time.Second/fm.MonoRate >= fmCaptionChunk {
			t.flushChunkLocked(now, false)
		}
	}
	t.pre = append(t.pre, mono...)
	if n := int(fmTalkPreroll.Seconds() * fm.MonoRate); len(t.pre) > n {
		t.pre = append(t.pre[:0], t.pre[len(t.pre)-n:]...)
	}
	if t.set.Lyrics && c.Class == "music" && now.Sub(t.lastLyr) >= fmLyricEvery {
		if len(t.lyr) == 0 {
			t.lyrAt = now
		}
		t.lyr = append(t.lyr, t.vl.Process(stereo)...)
		if time.Duration(len(t.lyr))*time.Second/fm.MonoRate >= fmLyricChunk {
			job := fmWhisperJob{kind: "lyric", start: t.lyrAt, end: now, pcm: t.lyr, freq: t.freq}
			t.lyr, t.lastLyr = nil, now
			select {
			case t.lyrQ <- job:
			default: // one waiting already: skip this one, lyrics are best effort
			}
		}
	} else if len(t.lyr) > 0 && c.Class != "music" {
		t.lyr = nil
	}
}

func (t *fmTalk) rdsLocked() fm.RDSState {
	t.h.mu.Lock()
	defer t.h.mu.Unlock()
	if t.h.rds != nil {
		return t.h.rds.RDSState
	}
	return fm.RDSState{}
}

// flushChunkLocked sends what is buffered as one caption chunk (keeping a
// quarter second of overlap so a word on the boundary is in both).
func (t *fmTalk) flushChunkLocked(now time.Time, last bool) {
	if t.seg == nil || len(t.chunk) < fm.MonoRate*3/2 {
		if last {
			t.chunk = nil
		}
		return
	}
	job := fmWhisperJob{kind: "caption", seg: t.seg, start: t.chunkAt, end: now, pcm: t.chunk, freq: t.freq}
	select {
	case t.capQ <- job:
		t.seg.pending++
	default:
		// whisper is behind by three chunks: drop this one rather than fall further behind live
	}
	ov := fm.MonoRate / 4
	if last || len(t.chunk) < ov {
		t.chunk = nil
	} else {
		t.chunk = append([]float32(nil), t.chunk[len(t.chunk)-ov:]...)
		t.chunkAt = now.Add(-time.Second / 4)
	}
}

func (t *fmTalk) closeSegLocked() {
	if t.seg == nil {
		return
	}
	s := t.seg
	t.seg, t.chunk = nil, nil
	s.closed = true
	if s.pending == 0 {
		go t.finish(s)
	}
}

func (t *fmTalk) run(ctx context.Context) {
	for ctx.Err() == nil {
		// The voice watch's clips go first.
		if t.client == nil || len(t.h.s.trans.queue) > 0 {
			if !sleepCtx(ctx, time.Second) {
				return
			}
			continue
		}
		select {
		case <-ctx.Done():
			return
		case j := <-t.capQ:
			t.caption(ctx, j)
			continue
		default:
		}
		select {
		case <-ctx.Done():
			return
		case j := <-t.capQ:
			t.caption(ctx, j)
		case j := <-t.lyrQ:
			t.lyric(ctx, j)
		case <-time.After(time.Second):
		}
	}
}

var reNonWords = regexp.MustCompile(`(?i)\[(?:music|applause|laughter|blank_audio|silence|inaudible)[^\]]*\]|\((?:music|singing|upbeat music|soft music)[^)]*\)|[♪♫]+`)

func (t *fmTalk) whisper(ctx context.Context, kind, name string, pcm []float32) (string, float64, time.Duration, error) {
	t.mu.Lock()
	t.busy = kind
	t.mu.Unlock()
	defer func() {
		t.mu.Lock()
		t.busy = ""
		t.mu.Unlock()
	}()
	t0 := time.Now()
	cctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	res, err := t.client.Transcribe(cctx, name, asr.EncodeWAV(pcm, fm.MonoRate), asr.Request{})
	took := time.Since(t0)
	t.mu.Lock()
	t.lastTook = took.Seconds()
	t.mu.Unlock()
	if err != nil {
		return "", 0, took, err
	}
	text, q := asr.Filter(res, t.h.s.trans.th)
	if q.Verdict == "dropped" {
		text = ""
	}
	text = strings.Join(strings.Fields(reNonWords.ReplaceAllString(text, " ")), " ")
	return text, q.Confidence, took, nil
}

func (t *fmTalk) caption(ctx context.Context, j fmWhisperJob) {
	text, conf, took, err := t.whisper(ctx, "caption", j.seg.id+".wav", j.pcm)
	if err != nil {
		t.h.s.log.Warn("fm caption transcription failed", "err", err)
	}
	t.mu.Lock()
	s := j.seg
	s.pending--
	s.took += took
	if text != "" {
		c := fmCaption{ID: fmt.Sprintf("%s-%d", s.id, len(s.caps)), Seg: s.id, Start: j.start, End: j.end, Text: text,
			Conf: conf, TookS: took.Seconds()}
		s.caps = append(s.caps, c)
		t.caps = append(t.caps, c)
		if len(t.caps) > 300 {
			t.caps = t.caps[len(t.caps)-300:]
		}
	}
	done := s.closed && s.pending == 0
	t.mu.Unlock()
	if done {
		t.finish(s)
	}
}

// finish reads a whole talk segment and files it.
func (t *fmTalk) finish(s *fmSegState) {
	t.mu.Lock()
	var parts []string
	var conf float64
	for _, c := range s.caps {
		parts = append(parts, c.Text)
		conf += c.Conf
	}
	t.mu.Unlock()
	text := strings.Join(parts, " ")
	if strings.TrimSpace(text) == "" {
		return
	}
	end := time.Now()
	if n := len(s.caps); n > 0 {
		end = s.caps[n-1].End
		conf /= float64(n)
	}
	seg := fmTalkSeg{ID: s.id, Start: s.start, End: end, FreqHz: s.freq, Text: text, Conf: conf, Chunks: len(s.caps), TookS: s.took.Seconds(),
		PS: strings.TrimSpace(s.rds.PS)}
	stationCall := t.h.extra.callFor(seg.FreqHz, s.rds.PICode)
	seg.Call = stationCall
	seg.Kind, seg.Found = classifyTalk(text, seg.Start, t.h.extra.knownCall)
	if seg.Found.Callsign != "" && (stationCall != "" || seg.PS != "") {
		ok := stationCall != "" && strings.HasPrefix(seg.Found.Callsign, strings.TrimSuffix(stationCall, "-FM")) ||
			strings.Contains(strings.ToUpper(seg.PS), seg.Found.Callsign)
		seg.RDSAgrees = &ok
	}
	if seg.Found.Title != "" {
		if np := t.h.extra.nowPlaying(seg.FreqHz, s.rds); np != nil {
			ok := fuzzyEq(np.Title, seg.Found.Title) || fuzzyEq(np.Artist, seg.Found.Artist)
			seg.RDSAgrees = &ok
		}
		t.h.extra.logDJSong(seg)
	}
	t.mu.Lock()
	for i := range t.caps {
		if t.caps[i].Seg == seg.ID {
			t.caps[i].Kind = seg.Kind
		}
	}
	for i := range t.timeline {
		if tt := time.Unix(t.timeline[i].T, 0); !tt.Before(seg.Start) && !tt.After(seg.End.Add(time.Second)) && talky(t.timeline[i].C) {
			t.timeline[i].K = seg.Kind
		}
	}
	t.segs = append(t.segs, seg)
	if len(t.segs) > fmTalkKeep {
		t.segs = t.segs[len(t.segs)-fmTalkKeep:]
	}
	t.mu.Unlock()
	fmAppendJSONL(filepath.Join(t.dir, "talk.jsonl"), seg)
	name := fmt.Sprintf("FM %.1f", float64(seg.FreqHz)/1e6)
	if seg.Call != "" {
		name += " " + seg.Call
	}
	t.h.s.wx.addFMLine(wx.Line{ID: seg.ID, Start: seg.Start.In(time.Local), FreqHz: seg.FreqHz, Name: name, Category: "broadcast_fm",
		Text: "[" + fmKindWords[seg.Kind] + "] " + seg.Text})
	t.h.s.publish("scanner/fm/talk", false, seg)
}

// fmKindWords are the segment kinds as the codex and console say them.
var fmKindWords = map[string]string{"talk": "DJ talk", "station_id": "station ID", "song_announce": "DJ: song", "ad": "ad",
	"news": "news", "weather": "weather", "traffic": "traffic", "eas": "emergency alert"}

func (t *fmTalk) lyric(ctx context.Context, j fmWhisperJob) {
	text, conf, _, err := t.whisper(ctx, "lyric", fmt.Sprintf("fmlyric-%d.wav", j.start.Unix()), j.pcm)
	if err != nil || len(strings.Fields(text)) < 3 {
		return // nothing that reads as words
	}
	l := fmLyric{ID: fmt.Sprintf("fmlyric-%s-%d", j.start.Format("20060102-150405"), j.freq/100_000), Start: j.start, End: j.end,
		FreqHz: j.freq, Text: text, Conf: conf, Note: "machine-heard over music, low confidence; not from any lyrics source"}
	rs := t.rdsLocked()
	l.Call = t.h.extra.callFor(j.freq, rs.PICode)
	if id, np := t.h.extra.song.current(); np != nil && np.At.Before(j.end) {
		l.SongID, l.Title, l.Artist = id, np.Title, np.Artist
	}
	t.mu.Lock()
	t.lyrics = append(t.lyrics, l)
	if len(t.lyrics) > 500 {
		t.lyrics = t.lyrics[len(t.lyrics)-500:]
	}
	t.mu.Unlock()
	fmAppendJSONL(filepath.Join(t.dir, "lyrics.jsonl"), l)
}

func fmAppendJSONL(path string, v any) {
	os.MkdirAll(filepath.Dir(path), 0o755)
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	f.Write(append(b, '\n'))
	f.Close()
	if fi, err := os.Stat(path); err == nil && fi.Size() > 8<<20 {
		os.Rename(path, path+".old")
	}
}

// fmLiveView is GET /api/scanner/fm/live.
type fmLiveView struct {
	Settings  fmLiveSettings `json:"settings"`
	Class     fm.Class       `json:"class"`
	Timeline  []fmTick       `json:"timeline"`
	Captions  []fmCaption    `json:"captions"`
	Talking   bool           `json:"talking"` // a talk segment is open now
	Lyrics    []fmLyric      `json:"lyrics"`
	Whisper   map[string]any `json:"whisper"`
	Available bool           `json:"available"` // a whisper server is configured
}

func (t *fmTalk) view(sinceSec int64, freq int64) fmLiveView {
	t.mu.Lock()
	defer t.mu.Unlock()
	v := fmLiveView{Settings: t.set, Class: t.cls, Talking: t.seg != nil, Available: t.client != nil,
		Timeline: []fmTick{}, Captions: []fmCaption{}, Lyrics: []fmLyric{}}
	for _, k := range t.timeline {
		if k.T > sinceSec {
			v.Timeline = append(v.Timeline, k)
		}
	}
	for _, c := range t.caps {
		if c.End.Unix() > sinceSec || len(t.caps) <= 50 {
			v.Captions = append(v.Captions, c)
		}
	}
	if len(v.Captions) > 50 {
		v.Captions = v.Captions[len(v.Captions)-50:]
	}
	for i := len(t.lyrics) - 1; i >= 0 && len(v.Lyrics) < 20; i-- {
		if freq == 0 || t.lyrics[i].FreqHz == freq {
			v.Lyrics = append(v.Lyrics, t.lyrics[i])
		}
	}
	v.Whisper = map[string]any{"busy": t.busy, "caption_queue": len(t.capQ), "lyric_queue": len(t.lyrQ),
		"last_took_s": t.lastTook, "voice_queue": len(t.h.s.trans.queue)}
	return v
}

func (t *fmTalk) lyricsFor(songID string) []fmLyric {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := []fmLyric{}
	for _, l := range t.lyrics {
		if l.SongID == songID {
			out = append(out, l)
		}
	}
	return out
}

func (t *fmTalk) list(call, kind string, freq int64, limit int) []fmTalkSeg {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := []fmTalkSeg{}
	for i := len(t.segs) - 1; i >= 0 && len(out) < limit; i-- {
		s := t.segs[i]
		if (call == "" || strings.EqualFold(s.Call, call)) && (kind == "" || s.Kind == kind) && (freq == 0 || s.FreqHz == freq) {
			out = append(out, s)
		}
	}
	return out
}

// addFMLine puts an FM talk segment in the codex.
func (h *wxHub) addFMLine(l wx.Line) {
	h.codex.Add(l, nil)
	h.mu.Lock()
	h.dirty = true
	h.mu.Unlock()
}

// fuzzyEq compares song titles loosely: case, punctuation and a leading
// "the" do not matter.
func fuzzyEq(a, b string) bool {
	norm := func(s string) string {
		s = strings.ToLower(s)
		var sb strings.Builder
		for _, r := range s {
			if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
				sb.WriteRune(r)
			}
		}
		return strings.TrimPrefix(sb.String(), "the")
	}
	na, nb := norm(a), norm(b)
	return na != "" && nb != "" && (na == nb || strings.Contains(na, nb) || strings.Contains(nb, na))
}
