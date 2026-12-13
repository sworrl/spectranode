package main

// Speakers: who is talking in the voice watch's conversations, how many
// different people there were, and whether we've heard them before.
//
// After a clip is saved (never on the DSP path), a background worker at
// the lowest CPU and disk priority:
//
//  1. takes the clip's speech frames and turns them into features
//     (internal/voiceid: band-limited MFCCs, pitch, formants, long-term
//     spectrum) plus the radio's own fingerprint (speakerradio.go). A
//     clip is one turn, unless BIC finds a speaker change inside it;
//  2. once a conversation has been quiet for a while, groups its turns by
//     voice (bottom-up clustering, stopped when the calibrated odds say
//     "different people"), which says how many people took part;
//  3. links each group to a known speaker if one matches well enough,
//     or starts a new "Unknown N" speaker if none does. Nothing is ever
//     given a name automatically; the owner names speakers, marks
//     "this is me", merges and splits, and every such label feeds back
//     into the models and the calibration.
//
// Speaker data stays on this station. It is never published on MQTT,
// never part of a hit (hits are published), and only served to the
// local network (speakerhttp.go). Features are kept compactly (about
// 2.4 KB per second of speech) and outlive the audio, whose retention
// is unchanged (AUDIO_KEEP).

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/sworrl/spectranode/internal/asr"
	"github.com/sworrl/spectranode/internal/lossless"
	"github.com/sworrl/spectranode/internal/voiceid"
)

// Kinds of speaker.
const (
	kindMe      = "me"
	kindKnown   = "known"
	kindUnknown = "unknown"
	kindIgnore  = "ignore"
)

// How a turn got its speaker.
const (
	byAuto  = "auto"  // matched an existing speaker
	byNew   = "new"   // started a new unknown speaker
	byOwner = "owner" // the owner said so
	byEcho  = "echo"  // an echo of another channel's transmission: same speaker
)

type spkProfile struct {
	ID         string     `json:"id"`
	Label      string     `json:"label,omitempty"` // the owner's name for them; "" shows "Unknown N"
	Kind       string     `json:"kind"`
	Notes      string     `json:"notes,omitempty"`
	Seq        int        `json:"seq"`
	Created    time.Time  `json:"created"`
	Picture    string     `json:"picture,omitempty"` // file under speakers/pics
	PicVer     int64      `json:"pic_ver,omitempty"`
	MergedInto string     `json:"merged_into,omitempty"`
	Similar    []spkSugg  `json:"similar,omitempty"` // closest other speakers (merge candidates)
	Updated    *time.Time `json:"updated,omitempty"`
}

func (p *spkProfile) name() string {
	if p.Label != "" {
		return p.Label
	}
	if p.Kind == kindMe {
		return "Me"
	}
	return fmt.Sprintf("Unknown %d", p.Seq)
}

// spkSugg is one candidate speaker for a turn, best first.
type spkSugg struct {
	ID    string  `json:"id"`
	P     float64 `json:"p"`        // probability it's them (voice and radio together)
	Voice float64 `json:"voice_lo"` // log odds from the voice alone
	Radio float64 `json:"radio_lo"` // log likelihood ratio from the radio alone
	// SameRadio: heard on what looks like the same transmitter (radio log
	// LR ≥ 2), whatever the voice says. On the station's own tests one
	// person on one radio but a different spot came out as two voices.
	SameRadio bool `json:"same_radio,omitempty"`
}

// spkTurn is one person's stretch of one transmission.
type spkTurn struct {
	Key      string          `json:"key"` // hit id, or "<hit id>#2" for a second speaker inside the clip
	Hit      string          `json:"hit"`
	Seg      int             `json:"seg"`
	T0       float64         `json:"t0"` // seconds into the clip
	T1       float64         `json:"t1"`
	Start    time.Time       `json:"start"` // the hit's start
	FreqHz   int64           `json:"freq_hz"`
	Conv     string          `json:"conv"`
	Frames   int             `json:"frames"` // 10 ms speech frames kept
	Speaker  string          `json:"speaker,omitempty"`
	By       string          `json:"by,omitempty"`
	P        float64         `json:"p,omitempty"` // for auto: the match probability
	Voice    float64         `json:"voice_lo,omitempty"`
	RadioLO  float64         `json:"radio_lo,omitempty"`
	Sugg     []spkSugg       `json:"sugg,omitempty"`
	EchoOf   string          `json:"echo_of,omitempty"` // turn key of the transmission this is an echo of
	NotVoice bool            `json:"not_voice,omitempty"`
	Reviewed bool            `json:"reviewed,omitempty"` // the owner looked and left it unassigned ("unknown")
	Not      []string        `json:"not,omitempty"`      // speakers the owner said this isn't
	Done     bool            `json:"clustered,omitempty"`
	Pros     voiceid.Prosody `json:"pros"`
	LTAS     []float64       `json:"ltas,omitempty"`
	Print    radioPrint      `json:"radio"`
}

func (t *spkTurn) speechS() float64 { return float64(t.Frames) * voiceid.Hop / voiceid.Rate }

func (t *spkTurn) rejects(id string) bool {
	for _, n := range t.Not {
		if n == id {
			return true
		}
	}
	return false
}

// inQueue: the owner should have a look (no speaker, or a weak match).
func (t *spkTurn) inQueue() bool {
	if t.NotVoice || t.EchoOf != "" || t.By == byOwner || t.Reviewed || !t.Done {
		return false
	}
	return t.Speaker == "" || t.By == byAuto && t.P < 0.75
}

// spkSelfRadio is one of the owner's own radio setups (a hint, never a
// label): transmissions on this frequency with this tone are suggested as
// "probably you".
type spkSelfRadio struct {
	FreqHz int64  `json:"freq_hz"`
	Tone   string `json:"tone"` // "D654N", "PL 110.9", or "" for any
	Note   string `json:"note,omitempty"`
}

type spkState struct {
	Seq      int               `json:"seq"`
	Profiles []*spkProfile     `json:"profiles"`
	Turns    []*spkTurn        `json:"turns"`
	Done     map[string]string `json:"done"` // hit id → "" (turned into turns) or why it was skipped
	Self     []spkSelfRadio    `json:"self_radios"`
	SelfHits []string          `json:"self_hits"` // transmissions the owner says were theirs (hints)
	Calib    voiceid.Calib     `json:"calib"`
	UBM      spkUBMInfo        `json:"ubm"`
}

type spkUBMInfo struct {
	K       int       `json:"k"`
	Frames  int       `json:"frames"`
	Turns   int       `json:"turns"`
	Trained time.Time `json:"trained"`
	Ms      int64     `json:"train_ms"`
}

// spkHub owns the speaker state. HTTP handlers change it under mu and
// kick the worker; the worker does all the number crunching.
type spkHub struct {
	s    *service
	dir  string
	mu   sync.Mutex
	st   spkState
	byID map[string]*spkProfile
	byK  map[string]*spkTurn
	kick chan struct{}
	dirt bool

	// worker-owned models (guarded by mm, never held across mu)
	mm      sync.Mutex
	ubm     *voiceid.GMM
	sc      *voiceid.Scorer
	cohortK []string                // turn keys of the cohort
	tstat   map[string]*spkTurnStat // per turn: Gaussian and UBM stats
	prof    map[string]*voiceid.Prepared
	profFor map[string]int // turns in the profile when its model was built

	// work flags (under mu)
	reprofile map[string]bool // speakers whose model needs rebuilding
	resuggest bool
	recalib   bool
	recluster bool
	undo      []spkUndo
	busy      string
	lastStep  time.Time
	backlog   int
	lastErr   string
	extractMs float64 // per second of audio, running average
	stepCount int64
	hintTest  []string // hit ids from the transmit test log (radiotest.go)
}

type spkTurnStat struct {
	G  voiceid.Gauss
	St voiceid.Stats
}

func newSpkHub(s *service) *spkHub {
	sp := &spkHub{s: s, dir: filepath.Join(s.cfg.DataDir, "scanner", "speakers"), kick: make(chan struct{}, 1),
		tstat: map[string]*spkTurnStat{}, prof: map[string]*voiceid.Prepared{}, profFor: map[string]int{}, reprofile: map[string]bool{}}
	sp.load()
	return sp
}

func (sp *spkHub) statePath() string { return filepath.Join(sp.dir, "speakers.json") }
func (sp *spkHub) featPath(key string) string {
	return filepath.Join(sp.dir, "feat", strings.ReplaceAll(key, "#", "_")+".vf")
}

func (sp *spkHub) load() {
	sp.st = spkState{Done: map[string]string{}, Calib: voiceid.DefaultCalib}
	if b, err := os.ReadFile(sp.statePath()); err == nil {
		if err := json.Unmarshal(b, &sp.st); err != nil {
			sp.s.log.Warn("speakers: state unreadable, starting over", "err", err)
			os.Rename(sp.statePath(), sp.statePath()+".bad")
			sp.st = spkState{Done: map[string]string{}, Calib: voiceid.DefaultCalib}
		}
	}
	if sp.st.Done == nil {
		sp.st.Done = map[string]string{}
	}
	if sp.st.Calib.A == 0 {
		sp.st.Calib = voiceid.DefaultCalib
	}
	sp.index()
}

func (sp *spkHub) index() {
	sp.byID = map[string]*spkProfile{}
	for _, p := range sp.st.Profiles {
		sp.byID[p.ID] = p
	}
	sp.byK = map[string]*spkTurn{}
	for _, t := range sp.st.Turns {
		sp.byK[t.Key] = t
	}
}

// saveLocked writes the state (caller holds mu): temp file, then rename.
func (sp *spkHub) saveLocked() {
	if err := os.MkdirAll(sp.dir, 0o755); err != nil {
		return
	}
	b, err := json.Marshal(&sp.st)
	if err != nil {
		return
	}
	tmp := sp.statePath() + ".tmp"
	if os.WriteFile(tmp, b, 0o644) == nil && os.Rename(tmp, sp.statePath()) == nil {
		sp.dirt = false
	}
}

func (sp *spkHub) poke() {
	select {
	case sp.kick <- struct{}{}:
	default:
	}
}

// ---------------------------------------------------------------- worker

func (sp *spkHub) run(ctx context.Context) {
	runtime.LockOSThread() // the nice value is per thread on Linux
	lowerSpkThread()
	t := time.NewTicker(15 * time.Second)
	defer t.Stop()
	select { // let the scanner start first
	case <-ctx.Done():
		return
	case <-time.After(20 * time.Second):
	}
	for {
		sp.step(ctx)
		select {
		case <-ctx.Done():
			sp.mu.Lock()
			sp.saveLocked()
			sp.mu.Unlock()
			return
		case <-t.C:
		case <-sp.kick:
		}
	}
}

func (sp *spkHub) setBusy(s string) {
	sp.mu.Lock()
	sp.busy = s
	sp.mu.Unlock()
}

func (sp *spkHub) step(ctx context.Context) {
	defer func() {
		if r := recover(); r != nil { // a bad clip must not take the scanner down
			sp.mu.Lock()
			sp.lastErr = fmt.Sprint("panic: ", r)
			sp.mu.Unlock()
			sp.s.log.Error("speakers: step panicked", "err", r)
		}
		sp.setBusy("")
	}()
	sp.mu.Lock()
	sp.lastStep = time.Now()
	sp.stepCount++
	sp.mu.Unlock()
	sp.mm.Lock()
	noUBM := sp.ubm == nil
	sp.mm.Unlock()
	if noUBM {
		sp.loadUBM()
	}
	// 1. new clips → turns (a few per step, so a backfill paces itself)
	todo := sp.pending()
	sp.mu.Lock()
	sp.backlog = len(todo)
	sp.mu.Unlock()
	for i, h := range todo {
		if i >= 25 || ctx.Err() != nil {
			break
		}
		sp.setBusy("reading " + h.ID)
		reason, err := sp.ingest(h)
		sp.mu.Lock()
		sp.st.Done[h.ID] = reason
		if err != nil {
			sp.lastErr = h.ID + ": " + err.Error()
		}
		sp.dirt = true
		sp.mu.Unlock()
		time.Sleep(20 * time.Millisecond)
	}
	// 2. the background model, once there's enough speech and as it grows
	if sp.wantUBM() {
		sp.setBusy("training the background model")
		sp.trainUBM()
	}
	sp.mm.Lock()
	ready := sp.ubm != nil && sp.sc != nil
	sp.mm.Unlock()
	if ready {
		sp.rebuildProfiles()
		// 3. conversations that have gone quiet
		for _, conv := range sp.quietConvs() {
			if ctx.Err() != nil {
				break
			}
			sp.setBusy("conversation " + conv)
			sp.diarize(conv)
		}
		sp.resolveEchoes()
		sp.followUps()
	}
	sp.mu.Lock()
	if sp.dirt {
		sp.saveLocked()
	}
	sp.mu.Unlock()
}

// voice-like services: anything a person talks on
var spkSkipCats = map[string]bool{"nwr": true, "broadcast_fm": true, "broadcast_am": true, "satellite": true, "adsb": true,
	"ais": true, "aprs": true, "pager": true}

// spkEligible says whether a hit could hold a person talking.
func spkEligible(h Hit) (bool, string) {
	switch {
	case spkSkipCats[h.Category] || h.Match != nil && spkSkipCats[h.Match.Category]:
		return false, "not a two-way voice service"
	case h.Digital != nil && h.Digital.Family != "dtmf":
		return false, "digital"
	case h.Mode == "WFM" || h.Mode == "USB" || h.Mode == "LSB" || h.Mode == "CW":
		return false, "not narrowband voice"
	case strings.HasPrefix(h.TxStatus, "not speech"):
		return false, "not speech"
	case h.VAD != nil && (h.VAD.Verdict == "data" || h.VAD.Verdict == "tone") && h.Transcript == "":
		return false, "the voice watch heard a tone or data, not a voice"
	case h.DurationS < 1:
		return false, "too short"
	case h.Source == "duty:weather":
		return false, "weather broadcast"
	}
	return true, ""
}

// pending lists hits not yet looked at, oldest first, that have settled
// (the clip is closed and whisper has had it).
func (sp *spkHub) pending() []Hit {
	hits := sp.s.hits.list(0, time.Time{})
	sp.mu.Lock()
	defer sp.mu.Unlock()
	var out []Hit
	for i := len(hits) - 1; i >= 0; i-- {
		h := hits[i]
		if _, ok := sp.st.Done[h.ID]; ok {
			continue
		}
		if h.TxStatus == "queued" || time.Since(h.End) < 8*time.Second {
			continue
		}
		if ok, why := spkEligible(h); !ok {
			sp.st.Done[h.ID] = why
			sp.dirt = true
			continue
		}
		if h.Audio == "" { // the link may have been dropped while the file stayed
			if _, ok := lossless.FindAudio(filepath.Join(sp.s.cfg.DataDir, "scanner", "audio"), h.ID+".wav"); !ok {
				sp.st.Done[h.ID] = "no audio kept"
				sp.dirt = true
				continue
			}
			h.Audio = h.ID + ".wav"
		}
		out = append(out, h)
	}
	return out
}

// readClip returns a stored clip's samples in whatever form it's kept
// (WAV, FLAC or zstd, lossless.go).
func (sp *spkHub) readClip(name string) ([]float32, error) {
	p, ok := lossless.FindAudio(filepath.Join(sp.s.cfg.DataDir, "scanner", "audio"), name)
	if !ok {
		return nil, errors.New("audio file gone")
	}
	return readWAVFile(p)
}

func readWAVFile(p string) ([]float32, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	rc, err := lossless.OpenAudio(ctx, p)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	b, err := io.ReadAll(io.LimitReader(rc, 64<<20))
	if err != nil {
		return nil, err
	}
	x, rate, err := asr.DecodeWAV(b)
	if err != nil {
		return nil, err
	}
	if rate != voiceid.Rate {
		return nil, fmt.Errorf("clip is %d Hz, want %d", rate, voiceid.Rate)
	}
	return x, nil
}

// extractNow takes the turns out of a clip that is about to be deleted
// (recording off: the transcriber removes the WAV after whisper).
func (sp *spkHub) extractNow(id, path string) {
	if sp == nil {
		return
	}
	h, ok := sp.s.hits.get(id)
	if !ok {
		return
	}
	if ok, why := spkEligible(h); !ok {
		sp.mu.Lock()
		sp.st.Done[id] = why
		sp.mu.Unlock()
		return
	}
	x, err := readWAVFile(path)
	if err != nil {
		return
	}
	reason, _ := sp.ingestSamples(h, x)
	sp.mu.Lock()
	sp.st.Done[id] = reason
	sp.dirt = true
	sp.mu.Unlock()
}

// ingest turns one hit into turns. The reason is "" when it produced any.
func (sp *spkHub) ingest(h Hit) (string, error) {
	x, err := sp.readClip(h.Audio)
	if err != nil {
		return "audio unreadable", err
	}
	return sp.ingestSamples(h, x)
}

func (sp *spkHub) ingestSamples(h Hit, x []float32) (string, error) {
	if len(x) > 5*60*voiceid.Rate {
		x = x[:5*60*voiceid.Rate]
	}
	t0 := time.Now()
	f := voiceid.Extract(x)
	ms := float64(time.Since(t0).Milliseconds()) / math.Max(0.1, float64(len(x))/voiceid.Rate)
	sp.mu.Lock()
	sp.extractMs = 0.9*sp.extractMs + 0.1*ms
	if sp.extractMs == 0.1*ms {
		sp.extractMs = ms
	}
	sp.mu.Unlock()
	if len(f.Frames) == 0 {
		return fmt.Sprintf("too little speech (%.1f s)", f.Pros.Speech), nil
	}
	// a steady tone or carrier is periodic, so it passes the voicing gate:
	// speech never holds its pitch dead still
	if f.Pros.Voiced > 0.8*f.Pros.Speech && f.Pros.F0IQR < 2 && f.Pros.Speech > 1 {
		return "a steady tone, not a voice", nil
	}
	rp := radioPrintOf(h, x, f)
	// one speaker per transmission is the rule; BIC looks for the exception
	var cuts []int
	if f.Pros.Speech >= 4 {
		cuts = sp.confirmCuts(f.Frames, voiceid.Changes(f.Frames))
	}
	bounds := append(append([]int{0}, cuts...), len(f.Frames))
	conv := h.Conv
	if conv == "" {
		conv = h.ID
	}
	if err := os.MkdirAll(filepath.Join(sp.dir, "feat"), 0o755); err != nil {
		return "can't store features", err
	}
	var made []*spkTurn
	for i := 0; i+1 < len(bounds); i++ {
		a, b := bounds[i], bounds[i+1]
		key := h.ID
		if i > 0 {
			key = fmt.Sprintf("%s#%d", h.ID, i+1)
		}
		if err := os.WriteFile(sp.featPath(key), voiceid.Encode(f.Frames[a:b]), 0o644); err != nil {
			return "can't store features", err
		}
		t := &spkTurn{Key: key, Hit: h.ID, Seg: i, Start: h.Start, FreqHz: h.FreqHz, Conv: conv, Frames: b - a,
			T0: math.Max(0, float64(f.Times[a])-0.0125), T1: float64(f.Times[b-1]) + 0.0125,
			Pros: f.Pros, LTAS: f.LTAS, Print: rp}
		made = append(made, t)
	}
	sp.mu.Lock()
	for _, t := range made {
		if old := sp.byK[t.Key]; old != nil { // reprocessing: keep the owner's word
			t.Speaker, t.By, t.Not, t.NotVoice, t.Reviewed = old.Speaker, old.By, old.Not, old.NotVoice, old.Reviewed
			if old.By != byOwner {
				t.Speaker, t.By = "", ""
			}
			*old = *t
			continue
		}
		sp.st.Turns = append(sp.st.Turns, t)
		sp.byK[t.Key] = t
	}
	sp.dirt = true
	sp.mu.Unlock()
	for _, t := range made {
		sp.statTurn(t.Key) // a no-op until there's a background model
	}
	return "", nil
}

// spkSamePrior is the log prior odds that two stretches of one
// transmission are one person: push-to-talk means they nearly always are.
const spkSamePrior = 4.0

// confirmCuts keeps a BIC change only where the speaker scores agree the
// two sides are different people, against the strong one-transmission,
// one-speaker prior. Without a background model yet, a clip stays whole.
func (sp *spkHub) confirmCuts(fr [][]float32, cuts []int) []int {
	if len(cuts) == 0 {
		return nil
	}
	sp.mm.Lock()
	defer sp.mm.Unlock()
	if sp.ubm == nil || sp.sc == nil {
		return nil
	}
	var out []int
	start := 0
	for i, c := range cuts {
		end := len(fr)
		if i+1 < len(cuts) {
			end = cuts[i+1]
		}
		a := sp.sc.Prepare(sp.ubm.NewModel(fr[start:c]), nil)
		b := sp.sc.Prepare(sp.ubm.NewModel(fr[c:end]), nil)
		if sp.sc.Compare(a, b).LogOdds+spkSamePrior < 0 {
			out = append(out, c)
			start = c
		}
	}
	return out
}

// frames of a stored turn
func (sp *spkHub) frames(key string) ([][]float32, error) {
	b, err := os.ReadFile(sp.featPath(key))
	if err != nil {
		return nil, err
	}
	return voiceid.Decode(b)
}

// quietConvs are conversations with turns not yet grouped whose last
// transmission ended over 20 s ago (VOICE_CONV_GAP is 10 s).
func (sp *spkHub) quietConvs() []string {
	ends := map[string]time.Time{}
	for _, h := range sp.s.hits.list(0, time.Time{}) {
		c := h.Conv
		if c == "" {
			c = h.ID
		}
		if h.End.After(ends[c]) {
			ends[c] = h.End
		}
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	want := map[string]bool{}
	for _, t := range sp.st.Turns {
		if t.Done && !sp.recluster {
			continue
		}
		if e, ok := ends[t.Conv]; ok && time.Since(e) < 20*time.Second {
			continue
		}
		want[t.Conv] = true
	}
	sp.recluster = false
	out := make([]string, 0, len(want))
	for c := range want {
		out = append(out, c)
	}
	sort.Strings(out) // conversation ids start with the time: oldest first
	if len(out) > 40 {
		out = out[:40]
	}
	return out
}

// selfHint says whether a turn looks like the owner's own transmission:
// one of the owner's radio setups, a transmission they pointed at, or
// a transmit test. Only ever a suggestion.
func (sp *spkHub) selfHintLocked(t *spkTurn) string {
	for _, id := range sp.st.SelfHits {
		if id == t.Hit {
			return "you said this transmission was yours"
		}
	}
	for _, id := range sp.hintTest {
		if id == t.Hit {
			return "heard during one of your transmit tests"
		}
	}
	for _, r := range sp.st.Self {
		if r.FreqHz == t.FreqHz && (r.Tone == "" || r.Tone == t.Print.Tone) {
			return fmt.Sprintf("%s with %s, the setup you test with", fmtMHz(r.FreqHz), orAny(r.Tone))
		}
	}
	return ""
}

func orAny(s string) string {
	if s == "" {
		return "any tone"
	}
	return s
}

func fmtMHz(f int64) string { return fmt.Sprintf("%.4f MHz", float64(f)/1e6) }

// noteTestHits remembers the hits of the transmit test log (radiotest.go)
// as "probably you" hints.
func (sp *spkHub) noteTestHits() {
	if sp.s.tests == nil {
		return
	}
	sp.s.tests.mu.Lock()
	rt := sp.s.tests.cur
	if rt == nil {
		rt = sp.s.tests.last
	}
	sp.s.tests.mu.Unlock()
	if rt == nil { // the saved test log
		var saved radioTest
		if b, err := os.ReadFile(sp.s.tests.path); err != nil || json.Unmarshal(b, &saved) != nil {
			return
		}
		rt = &saved
	}
	var ids []string
	for _, h := range sp.s.tests.hits(rt) {
		ids = append(ids, h.ID)
	}
	sp.mu.Lock()
	sp.hintTest = ids
	sp.mu.Unlock()
}

// jsonClone deep-copies through JSON (for undo snapshots).
func jsonClone[T any](v T) T {
	var out T
	b, _ := json.Marshal(v)
	json.NewDecoder(bytes.NewReader(b)).Decode(&out)
	return out
}
