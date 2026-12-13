package main

// Clean-up of weak voice clips (internal/voiceclean): openings the voice
// watch recorded with poor quieting (median under CLEANUP_MAXQ, 12 dB:
// the repeater is at or under the FM threshold here) and at least
// CLEANUP_MIN_S long get, at low priority and off the radio's hot path:
//
//   - a cleaned copy: FM clicks subtracted (the 2π phase-wrap impulses
//     that make sub-threshold "frying" static), OM-LSA noise suppression
//     with IMCRA noise tracking, 750 µs de-emphasis, 300–3000 Hz;
//   - a boosted copy for listening: the same plus a gentle AGC;
//   - from channel IQ when the opening kept it (voiceiq.go): demodulated
//     again first (the method in voiceclean.FromIQ);
//   - a buried-speech measurement (voiceclean.Detect): when the live
//     voicing rule saw nothing but the evidence says speech, the hit is
//     marked "speech likely, buried in noise";
//   - whisper on the cleaned variants, prompted with the repeater's and
//     nearby licensees' calls (hamcalls.go); the variant whisper itself is
//     most confident in wins, and only a credible transcript fills an empty
//     one (the original result is kept otherwise).
//
// Derived files live in scanner/cleaned/ (the original clip is never
// touched) and go when the clip's audio goes.
//
//	GET  /api/scanner/cleanup/{id}           the result
//	GET  /api/scanner/cleanup/{id}/{variant} clean | boost (WAV)
//	POST /api/scanner/cleanup/{id}           run now (any clip with audio)
//	CLEANUP=auto (default) | manual | off; CLEANUP_PROFILE=full | light (Pi: light, no extra whisper runs)

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/sworrl/spectranode/internal/asr"
	"github.com/sworrl/spectranode/internal/env"
	"github.com/sworrl/spectranode/internal/lossless"
	"github.com/sworrl/spectranode/internal/voiceclean"
)

// cleanupResult rides on the hit.
type cleanupResult struct {
	At           time.Time            `json:"at"`
	Status       string               `json:"status"` // done | failed: ... | skipped: ...
	Source       string               `json:"source"` // audio | iq
	Method       string               `json:"method"` // in words, for the console
	Steps        []string             `json:"steps"`
	Files        map[string]string    `json:"files,omitempty"` // variant → file under /api/scanner/cleanup/{id}/
	Clicks       int                  `json:"clicks"`
	ClicksPerSec float64              `json:"clicks_per_s"`
	ClickEnergy  float64              `json:"click_energy_pct"`
	Evidence     *voiceclean.Evidence `json:"evidence,omitempty"`
	Buried       bool                 `json:"buried"` // the voicing rule missed it; the evidence says speech
	Variants     []cleanTx            `json:"variants,omitempty"`
	Chosen       string               `json:"chosen,omitempty"`
	Transcript   string               `json:"transcript,omitempty"` // credible text from the cleaned audio
	UsedText     bool                 `json:"used_text,omitempty"`  // it filled the hit's empty transcript
	Prompt       string               `json:"prompt,omitempty"`
	Whisper      string               `json:"whisper,omitempty"` // which server read it
	CPUms        int64                `json:"cpu_ms"`
	Profile      string               `json:"profile"`
}

// cleanTx is whisper's reading of one variant.
type cleanTx struct {
	Variant    string  `json:"variant"`
	Text       string  `json:"text"`
	Confidence float64 `json:"confidence"`
	AvgLogprob float64 `json:"avg_logprob"`
	NoSpeech   float64 `json:"no_speech"`
	Words      int     `json:"words"`
	Verdict    string  `json:"verdict"`
	Credible   bool    `json:"credible"`
}

type cleaner struct {
	s       *service
	mu      sync.Mutex
	pending map[string]bool
	now     chan string
	client  *asr.Client
}

func cleanupDir(s *service) string { return filepath.Join(s.cfg.DataDir, "scanner", "cleaned") }

func cleanupProfile() string {
	if p := env.String("CLEANUP_PROFILE", ""); p != "" {
		return p
	}
	if runtime.GOARCH == "arm64" || runtime.GOARCH == "arm" {
		return "light"
	}
	return "full"
}

var cleanIDRe = regexp.MustCompile(`^[0-9TZ]+-[0-9]+$`)

func newCleaner(s *service) *cleaner {
	// CLEANUP_WHISPER_URL: a separate (larger-model) whisper server for the
	// re-transcription of cleaned clips; the live traffic keeps WHISPER_URL
	u := env.String("CLEANUP_WHISPER_URL", s.cfg.WhisperURL)
	return &cleaner{s: s, pending: map[string]bool{}, now: make(chan string, 16),
		client: &asr.Client{URL: u, HTTP: &http.Client{Timeout: 10 * time.Minute}}}
}

// wants: a weak, long voice-watch opening that hasn't been cleaned.
func (cl *cleaner) wants(h Hit) bool {
	if h.Cleanup != nil || h.Audio == "" || h.VAD == nil || h.VAD.Verdict == "data" || h.Digital != nil && h.Digital.Family != "dtmf" {
		return false
	}
	return h.VAD.QuietingDB < viqFloat("CLEANUP_MAXQ", 12) && h.DurationS >= viqFloat("CLEANUP_MIN_S", 4) &&
		time.Since(h.End) > 20*time.Second // let the normal transcription go first
}

func (cl *cleaner) run(ctx context.Context) {
	mode := env.String("CLEANUP", "auto")
	if mode == "off" {
		return
	}
	runtime.LockOSThread() // nice 19 + idle I/O for this thread (speakers_prio_linux.go)
	lowerSpkThread()
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	var pruned time.Time
	for {
		if time.Since(pruned) > 10*time.Minute {
			cl.prune()
			pruned = time.Now()
		}
		var id string
		select {
		case <-ctx.Done():
			return
		case id = <-cl.now:
		case <-t.C:
			if mode != "auto" {
				continue
			}
			for _, h := range cl.s.hits.list(400, time.Now().Add(-6*time.Hour)) {
				if cl.wants(h) {
					id = h.ID
					break
				}
			}
		}
		if id == "" {
			continue
		}
		if len(cl.s.trans.queue) > 0 {
			continue // live transcriptions first
		}
		if nb := cl.s.guard.NextBlock(time.Now()); !nb.IsZero() && time.Until(nb) < 15*time.Minute {
			continue // a pass is close or on: nothing in its way (the start is in the past during one)
		}
		t0 := time.Now()
		cl.one(ctx, id)
		// one clip at a time with a rest after it, as long as the job took
		// and at least CLEANUP_GAP (90 s): whisper and the CPU are shared
		select {
		case <-ctx.Done():
			return
		case <-time.After(max(envDur("CLEANUP_GAP", 90*time.Second), time.Since(t0))):
		}
	}
}

// one cleans one clip and stores the result on its hit.
func (cl *cleaner) one(ctx context.Context, id string) {
	h, ok := cl.s.hits.get(id)
	if !ok {
		return
	}
	t0 := time.Now()
	res := cl.process(ctx, h)
	res.At, res.CPUms, res.Profile = time.Now(), time.Since(t0).Milliseconds(), cleanupProfile()
	var calls []heardCall
	if res.Transcript != "" && len(h.Calls) == 0 && isHam(h.Category) {
		calls = cl.s.heardCalls(h, res.Transcript, nil) // hamcalls.go
	}
	cl.s.hits.update(id, func(x *Hit) {
		x.Cleanup = &res
		if res.UsedText && x.Transcript == "" {
			x.Transcript = res.Transcript
			x.TxStatus = "done (from the cleaned audio)"
		}
		if len(calls) > 0 && len(x.Calls) == 0 {
			x.Calls = calls
		}
		if res.Buried && x.VAD != nil && x.VAD.Verdict == "kerchunk" {
			x.VAD.Verdict = "tone" // shown as a transmission, not a key-up (the original verdict stays in vad.end_by history)
		}
	})
	if hh, ok := cl.s.hits.get(id); ok {
		cl.s.publish("scanner/hit", false, hh)
	}
	cl.s.log.Info("cleanup", "id", id, "status", res.Status, "source", res.Source, "clicks_per_s", res.ClicksPerSec, "buried", res.Buried,
		"chosen", res.Chosen, "text", res.Transcript != "", "ms", res.CPUms)
}

func (cl *cleaner) process(ctx context.Context, h Hit) cleanupResult {
	res := cleanupResult{Status: "done", Source: "audio"}
	path := filepath.Join(cl.s.cfg.DataDir, "scanner", "audio", h.Audio)
	p, ok := lossless.FindAudio(filepath.Dir(path), h.Audio)
	if !ok {
		res.Status = "skipped: the audio is gone"
		return res
	}
	rc, err := lossless.OpenAudio(ctx, p)
	if err != nil {
		res.Status = "failed: " + err.Error()
		return res
	}
	b, err := io.ReadAll(rc)
	rc.Close()
	if err != nil {
		res.Status = "failed: " + err.Error()
		return res
	}
	orig, rate, err := voiceclean.DecodeWAV(b)
	if err != nil || rate != voiceclean.AudioRate {
		res.Status = "failed: not a 16 kHz voice clip"
		return res
	}
	in := orig
	if iq, _, err := readVoiceIQ(voiceIQDir(cl.s), h.ID); err == nil && len(iq) > 0 {
		in = voiceclean.FromIQ(iq)
		res.Source = "iq"
	}
	out, rep := voiceclean.Clean(in, voiceclean.AudioRate, voiceclean.Listen())
	declicked := rep.Declicked
	// listening files at one loudness (BS.1770, −18 LUFS); boost raises the
	// speech and not the pauses (voiceclean.SpeechBoost)
	boost := voiceclean.SpeechBoost(out, declicked, voiceclean.AudioRate)
	res.Clicks, res.ClicksPerSec, res.ClickEnergy, res.Steps = rep.Clicks, rep.ClicksPerSec, rep.ClickEnergy, rep.Steps
	res.Method = voiceclean.Describe(res.Source == "iq")
	enh, _ := voiceclean.Post(declicked, voiceclean.AudioRate, voiceclean.Options{OMLSA: true})
	ev := voiceclean.Detect(declicked, enh, voiceclean.AudioRate, voiceclean.DefaultThresholds)
	res.Evidence = &ev
	lowVoiced := h.VAD != nil && h.VAD.VoicedPct < 5
	res.Buried = lowVoiced && (ev.Verdict == "speech" || ev.Verdict == "likely")
	dir := cleanupDir(cl.s)
	os.MkdirAll(dir, 0o755)
	res.Files = map[string]string{}
	for v, x := range map[string][]float32{"clean": voiceclean.NormalizeLUFS(out, voiceclean.AudioRate, voiceclean.TargetLUFS), "boost": boost} {
		name := h.ID + "-" + v + ".wav"
		if os.WriteFile(filepath.Join(dir, name), voiceclean.EncodeWAV(x, voiceclean.AudioRate), 0o644) == nil {
			res.Files[v] = name
		}
	}
	if cl.s.cfg.WhisperURL == "" {
		return res
	}
	_ = out
	res.Prompt = cl.s.hamPrompt(h)
	plain, _ := voiceclean.Post(declicked, voiceclean.AudioRate, voiceclean.Options{DeemphUS: 750, Band: true})
	type variant struct {
		name string
		x    []float32
	}
	// On the 147.330 clips whisper (base.en) read real sentences from the
	// declicked audio where the original gave nothing; the noise
	// suppressor's version is for listening and only sometimes read better.
	// whisper is shared with the live transcriber: two runs at most, and
	// only when the evidence says there is speech to read
	variants := []variant{{"plain", plain}, {"declicked", voiceclean.Normalize(declicked, voiceclean.AudioRate, -20)}}
	if cleanupProfile() != "full" {
		variants = variants[:1]
	}
	if (ev.Verdict != "speech" && ev.Verdict != "likely") || env.String("CLEANUP_WHISPER", "1") == "0" {
		variants = nil
	}
	for _, v := range variants {
		if ctx.Err() != nil {
			break
		}
		// beam search on the larger model (CLEANUP_WHISPER_URL); the live
		// server takes over if that one is down
		req := asr.Request{Prompt: res.Prompt, BeamSize: viqInt("CLEANUP_BEAM", 5)}
		wav := voiceclean.EncodeWAV(v.x, voiceclean.AudioRate)
		r, err := cl.client.Transcribe(ctx, h.ID+"-"+v.name+".wav", wav, req)
		if err != nil && cl.client.URL != cl.s.cfg.WhisperURL {
			res.Whisper = "live server (the clean-up one failed: " + err.Error() + ")"
			r, err = (&asr.Client{URL: cl.s.cfg.WhisperURL, HTTP: cl.client.HTTP}).Transcribe(ctx, h.ID+"-"+v.name+".wav", wav, asr.Request{Prompt: res.Prompt})
		} else if err == nil {
			res.Whisper = cl.client.URL
		}
		if err != nil {
			res.Variants = append(res.Variants, cleanTx{Variant: v.name, Verdict: "failed: " + err.Error()})
			continue
		}
		text, q := asr.Filter(r, asr.DefaultThresholds)
		text = asr.CleanTags(text)
		text = promptEcho(text, res.Prompt)
		ct := cleanTx{Variant: v.name, Text: text, Confidence: q.Confidence, AvgLogprob: q.AvgLogprob, NoSpeech: q.NoSpeech, Words: q.Words, Verdict: q.Verdict}
		// asr.Filter has already dropped the segments whisper itself called
		// silence (no-speech > 0.6 with avg logprob < −1), so the kept text is
		// judged on its own confidence and log-probability
		ct.Credible = text != "" && q.Words >= 3 && q.Confidence >= viqFloat("CLEANUP_MIN_CONF", 0.5) && q.AvgLogprob > viqFloat("CLEANUP_MIN_LOGP", -0.8)
		res.Variants = append(res.Variants, ct)
	}
	best := -1
	for i, v := range res.Variants {
		if v.Credible && (best < 0 || v.AvgLogprob > res.Variants[best].AvgLogprob) {
			best = i
		}
	}
	if best >= 0 {
		res.Chosen, res.Transcript = res.Variants[best].Variant, res.Variants[best].Text
		res.UsedText = h.Transcript == ""
	}
	return res
}

// promptEcho drops a transcript that only repeats the prompt back (whisper
// does that on noise): when every word of it is in the prompt.
func promptEcho(text, prompt string) string {
	if prompt == "" || text == "" {
		return text
	}
	in := map[string]bool{}
	for _, w := range strings.Fields(strings.ToLower(prompt)) {
		in[strings.Trim(w, ".,!?;:")] = true
	}
	for _, w := range strings.Fields(strings.ToLower(text)) {
		if !in[strings.Trim(w, ".,!?;:")] {
			return text
		}
	}
	return ""
}

// prune removes derived files whose clip audio is gone.
func (cl *cleaner) prune() {
	dir := cleanupDir(cl.s)
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		n := e.Name()
		i := strings.LastIndex(n, "-")
		if i < 0 {
			continue
		}
		h, ok := cl.s.hits.get(n[:i])
		if (ok && h.Audio == "" && h.AudioRemoved != "") || (!ok && time.Since(fileMod(filepath.Join(dir, n))) > 31*24*time.Hour) {
			os.Remove(filepath.Join(dir, n))
		}
	}
}

func fileMod(p string) time.Time {
	if fi, err := os.Stat(p); err == nil {
		return fi.ModTime()
	}
	return time.Time{}
}

func (cl *cleaner) routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/scanner/cleanup/{id}", func(w http.ResponseWriter, r *http.Request) {
		h, ok := cl.s.hits.get(r.PathValue("id"))
		if !ok {
			http.NotFound(w, r)
			return
		}
		writeJSON(w, map[string]any{"id": h.ID, "cleanup": h.Cleanup, "eligible": cl.wants(h), "pending": cl.isPending(h.ID)})
	})
	mux.HandleFunc("POST /api/scanner/cleanup/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		h, ok := cl.s.hits.get(id)
		if !ok || h.Audio == "" {
			http.Error(w, "no such clip with audio", http.StatusNotFound)
			return
		}
		cl.mu.Lock()
		cl.pending[id] = true
		cl.mu.Unlock()
		cl.s.hits.update(id, func(x *Hit) { x.Cleanup = nil })
		select {
		case cl.now <- id:
			writeJSON(w, map[string]any{"queued": true})
		default:
			http.Error(w, "busy, try again shortly", http.StatusServiceUnavailable)
		}
	})
	mux.HandleFunc("GET /api/scanner/cleanup/{id}/{variant}", func(w http.ResponseWriter, r *http.Request) {
		id, v := r.PathValue("id"), r.PathValue("variant")
		if !cleanIDRe.MatchString(id) || (v != "clean" && v != "boost") {
			http.NotFound(w, r)
			return
		}
		p := filepath.Join(cleanupDir(cl.s), id+"-"+v+".wav")
		w.Header().Set("Content-Type", "audio/wav")
		w.Header().Set("Cache-Control", "no-cache")
		http.ServeFile(w, r, p)
	})
}

func (cl *cleaner) isPending(id string) bool {
	cl.mu.Lock()
	defer cl.mu.Unlock()
	if h, ok := cl.s.hits.get(id); ok && h.Cleanup != nil {
		delete(cl.pending, id)
	}
	return cl.pending[id]
}
