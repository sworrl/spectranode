package main

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sworrl/spectranode/internal/asr"
	"github.com/sworrl/spectranode/internal/env"
	"github.com/sworrl/spectranode/internal/wx"
)

// transcriber posts finished clips to a whisper.cpp server (upstream
// `whisper-server`, POST /inference) one at a time, and cleans up what
// comes back (internal/asr; docs/research/signal-math.md has the numbers):
//
//   - the reply is verbose_json, so each segment carries whisper's own
//     no-speech probability and average log-probability;
//
//   - segments whisper itself calls silence, decoder loops and stock
//     phrases ("thank you", "thanks for watching") are dropped and listed;
//
//   - what is left gets a confidence (geometric mean of word probabilities)
//     and the words whisper was unsure of, shown in the console;
//
//   - a call sign one character off the known call on the frequency
//     (KWM35 for KWN35) is set right, and the fix is listed.
//
//   - NWR place names misheard ("Clark's Berg") are set right against the
//     station's place lexicon (places.go, internal/places), and listed;
//
//     WHISPER_PROMPT_NWR=1   previous-broadcast prompt on NOAA Weather Radio
//     WHISPER_PROMPT_NWR=names  the transmitter's place names as the prompt
//     WHISPER_DEEMPH_US=0    de-emphasis applied before whisper (0 = none)
type transcriber struct {
	s      *service
	queue  chan job
	client *asr.Client
	th     asr.Thresholds
	nwrPr  string // "", "1" (previous broadcast) or "names"
	prep   asr.Prep
}

type job struct {
	id, path string
	remove   bool // delete the audio afterwards (recording is off)
}

func newTranscriber(s *service) *transcriber {
	t := &transcriber{s: s, queue: make(chan job, 200), client: &asr.Client{URL: s.cfg.WhisperURL, HTTP: &http.Client{Timeout: 5 * time.Minute}},
		th: asr.DefaultThresholds}
	if p := env.String("WHISPER_PROMPT_NWR", whisperPromptNWRDefault); p == "1" || p == "names" {
		t.nwrPr = p
	}
	if us, err := env.Float("WHISPER_DEEMPH_US", whisperDeemphDefault); err == nil && us > 0 {
		t.prep = asr.Prep{DeemphUS: us, HighPassHz: 250}
	}
	return t
}

// Defaults, as measured on the station's NOAA clips (see the research doc).
const (
	whisperPromptNWRDefault = "0"
	whisperDeemphDefault    = 0.0
)

func (t *transcriber) enqueue(id, path string, remove bool) {
	select {
	case t.queue <- job{id, path, remove}:
	default:
		t.s.hits.update(id, func(h *Hit) { h.TxStatus = "dropped: queue full" })
		if remove {
			os.Remove(path)
		}
	}
}

// get returns a stored hit without changing it.
func (hs *hitStore) get(id string) (Hit, bool) {
	hs.mu.Lock()
	defer hs.mu.Unlock()
	for i := len(hs.hits) - 1; i >= 0; i-- {
		if hs.hits[i].ID == id {
			return hs.hits[i], true
		}
	}
	return Hit{}, false
}

func (t *transcriber) run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case j := <-t.queue:
			meta, _ := t.s.hits.get(j.id)
			out, err := t.transcribe(ctx, j.path, meta)
			h, ok := t.s.hits.update(j.id, func(h *Hit) {
				if j.remove {
					h.Audio = "" // deleted below, transcribed or not
				}
				if err != nil {
					h.TxStatus = "failed: " + err.Error()
					return
				}
				h.Transcript, h.TxStatus = out.text, "done"
				h.TxQuality, h.TxFixes, h.TxRaw, h.TxLex = &out.q, out.fixes, out.raw, out.lex
				h.Calls = out.calls
				if out.q.Verdict == "dropped" {
					h.TxStatus = "done: nothing but " + strings.SplitN(out.q.Dropped[0], ":", 2)[0]
				}
			})
			if j.remove {
				t.s.spk.extractNow(j.id, j.path) // speakers.go keeps the features, not the audio
				os.Remove(j.path)
			}
			if err == nil && ok {
				t.s.scan.noteTranscript(h.FreqHz, h.Transcript)
				t.s.wx.ingest(h)
				t.s.alerts.onTranscript(h) // an alert's recorded message (wxalert.go)
			}
			if err != nil {
				t.s.log.Warn("transcription failed", "clip", j.id, "err", err)
			} else if ok {
				t.s.publish("scanner/transcript", false, map[string]any{"id": h.ID, "freq_hz": h.FreqHz, "name": h.Name, "start": h.Start, "text": h.Transcript,
					"confidence": out.q.Confidence})
			}
		}
	}
}

type txOut struct {
	text  string
	q     asr.Quality
	fixes []asr.Fix
	raw   string // before the fixes, when there were any
	lex   string // place lexicon version used
	calls []heardCall // call signs heard (ham channels; hamcalls.go)
}

func (t *transcriber) transcribe(ctx context.Context, path string, h Hit) (txOut, error) {
	wav, err := os.ReadFile(path)
	if err != nil {
		return txOut{}, err
	}
	var req asr.Request
	nwr := isNWR(h)
	switch {
	case nwr && t.nwrPr == "1":
		req.Prompt = nwrPromptFor(h)
	case nwr && t.nwrPr == "names":
		req.Prompt = asr.NWRNamesPrompt(t.s.places.promptNames(h))
	}
	if req.Prompt == "" && isHam(h.Category) {
		req.Prompt = t.s.hamPrompt(h) // the repeater and the licensees near it (hamcalls.go)
	}
	if !t.prep.Zero() && h.Mode != "WFM" && h.Mode != "AM" && h.Mode != "USB" && h.Mode != "LSB" && h.Mode != "CW" {
		if x, rate, err := asr.DecodeWAV(wav); err == nil {
			wav = asr.EncodeWAV(t.prep.Apply(x, rate), rate)
		}
	}
	res, err := t.client.Transcribe(ctx, filepath.Base(path), wav, req)
	if err != nil {
		return txOut{}, err
	}
	text, q := asr.Filter(res, t.th)
	out := txOut{q: q}
	raw := text
	out.calls = t.s.heardCalls(h, raw, keptWords(res, t.th, raw))
	t.s.places.learnText(raw)
	text, out.fixes = postFix(h, text)
	if nwr {
		var pf []asr.Fix
		text, pf, out.lex = t.s.places.fix(h, text, true)
		out.fixes = append(out.fixes, pf...)
	}
	out.text = text
	if len(out.fixes) > 0 {
		out.raw = raw
	}
	return out, nil
}

// postFix is the fixed corrections after the filter: a call sign one
// character off the known one, the NWR voice's wording, phonetic call
// signs. (Place names come after, against the lexicon.)
func postFix(h Hit, text string) (string, []asr.Fix) {
	var out, fx []asr.Fix
	if h.Match != nil && h.Match.Callsign != "" {
		text, fx = asr.Callsigns(text, []string{h.Match.Callsign})
		out = append(out, fx...)
	}
	if isNWR(h) {
		// the weather parser's fixes for the NWR voice (internal/wx):
		// measured 9.5% → 8.1% WER on the NOAA clips, so the shown text
		// gets them too
		if n := wx.Normalize(text); n != text {
			out = append(out, wordFixes(text, n, "NWR wording")...)
			text = n
		}
	}
	if isHam(h.Category) {
		text, fx = asr.Phonetics(text)
		out = append(out, fx...)
	}
	return text, out
}

// wordFixes lists the runs of words that differ between a and b.
func wordFixes(a, b, why string) []asr.Fix {
	aw, bw := strings.Fields(a), strings.Fields(b)
	_, ops := asr.Align(bw, aw)
	var out []asr.Fix
	var from, to []string
	flush := func() {
		if len(from) > 0 || len(to) > 0 {
			out = append(out, asr.Fix{From: strings.Join(from, " "), To: strings.Join(to, " "), Why: why})
		}
		from, to = nil, nil
	}
	for _, o := range ops {
		if o.Ref == o.Hyp {
			flush()
			continue
		}
		if o.Hyp != "" {
			from = append(from, o.Hyp)
		}
		if o.Ref != "" {
			to = append(to, o.Ref)
		}
	}
	flush()
	return out
}

func isHam(cat string) bool { return strings.HasPrefix(cat, "ham") }

// nwrPromptFor builds the NWR prompt from the matched transmitter: its call
// sign and the place in its name ("NOAA Weather Radio Morgantown").
func nwrPromptFor(h Hit) string {
	var call string
	var places []string
	if h.Match != nil {
		call = h.Match.Callsign
		if p := strings.TrimSpace(strings.TrimPrefix(h.Match.Name, "NOAA Weather Radio")); p != "" && p != h.Match.Name {
			places = append(places, p)
		}
	}
	return asr.NWRPrompt(call, places)
}

// cleanTranscript drops whisper's non-speech tags ([BLANK_AUDIO], [Applause],
// (static), *music*...), which it emits for noise.
func cleanTranscript(s string) string { return asr.CleanTags(s) }
