package asr

import (
	"bytes"
	"compress/zlib"
	"math"
	"regexp"
	"strings"
)

// Hallucination filtering and confidence.
//
// Whisper is a language model with ears: on noise, data bursts or a dead
// carrier it still writes fluent text. Three signals catch most of it
// (Radford et al. 2022, arXiv:2212.04356, the reference decoder's
// fallback rules; Barański et al. 2025, arXiv:2501.11378):
//
//   - no-speech probability with a low average log-probability: the
//     decoder itself thinks the segment is silence (OpenAI: p > 0.6 and
//     avg logprob < −1);
//   - compression ratio: a looping decoder repeats itself, and repeated
//     text compresses well (zlib ratio > 2.4);
//   - a bag of stock phrases that whisper produces on non-speech audio
//     ("thank you", "thanks for watching", "you", "so"...).
//
// What is left gets a confidence: the geometric mean of the word
// probabilities, and the words the decoder was unsure of.

// Thresholds. The defaults are the reference decoder's; Uncertain and Low
// were set on this station's clips (docs/research/signal-math.md).
type Thresholds struct {
	NoSpeech    float64 // drop a segment above this no-speech probability...
	LogProb     float64 // ...when its average log-probability is also below this
	Compression float64 // deloop a segment whose zlib ratio is above this
	Uncertain   float64 // a word below this probability is listed as uncertain
	Low         float64 // a clip whose confidence is below this is marked "low"
	StockLogP   float64 // a stock phrase alone is dropped when its avg logprob is below this
}

var DefaultThresholds = Thresholds{NoSpeech: 0.6, LogProb: -1, Compression: 2.4, Uncertain: 0.35, Low: 0.5, StockLogP: -0.4}

// Quality describes one transcript.
type Quality struct {
	Confidence  float64  `json:"confidence"`        // geometric mean of kept word probabilities, 0–1
	AvgLogprob  float64  `json:"avg_logprob"`       // duration-weighted, kept segments
	NoSpeech    float64  `json:"no_speech"`         // largest no-speech probability among kept segments
	Compression float64  `json:"compression_ratio"` // of the raw text
	Words       int      `json:"words"`
	Uncertain   []string `json:"uncertain,omitempty"` // kept words under Thresholds.Uncertain
	Dropped     []string `json:"dropped,omitempty"`   // "reason: text"
	Verdict     string   `json:"verdict"`             // ok | low | empty | dropped
}

var tagRe = regexp.MustCompile(`\[[^\]]*\]|\([^)]*\)|\*[^*]*\*|♪|\[|\]`)

// CleanTags drops whisper's non-speech tags ([BLANK_AUDIO], (static),
// *music*...) and stray brackets.
func CleanTags(s string) string {
	return strings.Join(strings.Fields(tagRe.ReplaceAllString(s, " ")), " ")
}

// stockPhrases is the bag of hallucinations: what whisper writes on audio
// with no speech in it. From Barański et al. 2025 (Table III, the most
// frequent on non-speech audio) plus the YouTube-caption phrases noted by
// Koenecke et al. 2024 (doi:10.1145/3630106.3658996).
var stockPhrases = map[string]bool{
	"thank you": true, "thanks for watching": true, "thank you for watching": true, "so": true, "the": true,
	"you": true, "oh": true, "okay": true, "i m sorry": true, "oh my god": true, "bye": true, "uh": true, "um": true,
	"meow": true, "subtitles by the amara org community": true, "thank you very much": true, "thanks": true,
	"please subscribe": true, "like and subscribe": true, "see you next time": true, "bye bye": true, "hmm": true,
}

// alwaysStock are never plausible as a whole radio transmission.
var alwaysStock = map[string]bool{
	"thanks for watching": true, "thank you for watching": true, "subtitles by the amara org community": true,
	"please subscribe": true, "like and subscribe": true, "see you next time": true, "meow": true,
}

// CompressionRatio is len(text)/len(zlib(text)).
func CompressionRatio(s string) float64 {
	if s == "" {
		return 0
	}
	var b bytes.Buffer
	w := zlib.NewWriter(&b)
	w.Write([]byte(s))
	w.Close()
	return float64(len(s)) / float64(b.Len())
}

// Deloop collapses three or more back-to-back repeats of the same 1–8
// word phrase into one ("all stations, all stations, all stations").
func Deloop(s string) string {
	w := strings.Fields(s)
	key := func(x string) string { return strings.ToLower(strings.Trim(x, ".,;:!?")) }
	for n := 8; n >= 1; n-- {
		var out []string
		for i := 0; i < len(w); {
			reps := 1
			for i+(reps+1)*n <= len(w) && sameRun(w[i:i+n], w[i+reps*n:i+(reps+1)*n], key) {
				reps++
			}
			if reps >= 3 {
				out = append(out, w[i:i+n]...)
				i += reps * n
				continue
			}
			out = append(out, w[i])
			i++
		}
		w = out
	}
	return strings.Join(w, " ")
}

func sameRun(a, b []string, key func(string) string) bool {
	for i := range a {
		if key(a[i]) != key(b[i]) {
			return false
		}
	}
	return true
}

// mergeWords joins whisper.cpp's sub-word tokens into words (a token that
// starts with a space starts a word); a word's probability is its weakest
// token's.
func mergeWords(ws []Word) []Word {
	var out []Word
	for _, w := range ws {
		t := w.Word
		if strings.HasPrefix(t, "[") || strings.HasPrefix(t, "<|") {
			continue
		}
		punct := strings.Trim(t, ".,;:!?-'\" ") == ""
		if len(out) == 0 || strings.HasPrefix(t, " ") {
			if punct {
				continue
			}
			out = append(out, Word{Word: strings.TrimSpace(t), Start: w.Start, End: w.End, P: w.P})
			continue
		}
		if punct {
			continue
		}
		last := &out[len(out)-1]
		last.Word += t
		last.End = w.End
		last.P = math.Min(last.P, w.P)
	}
	return out
}

// Filter applies the hallucination rules and scores what is left.
func Filter(res Result, th Thresholds) (string, Quality) {
	q := Quality{Compression: CompressionRatio(strings.TrimSpace(res.Text))}
	type kept struct {
		text  string
		seg   Segment
		words []Word
	}
	var ks []kept
	segs := res.Segments
	if len(segs) == 0 && strings.TrimSpace(res.Text) != "" { // plain json reply: no statistics
		segs = []Segment{{Text: res.Text}}
	}
	for _, sg := range segs {
		t := CleanTags(sg.Text)
		if t == "" {
			continue
		}
		if sg.NoSpeechProb > th.NoSpeech && sg.AvgLogprob < th.LogProb {
			q.Dropped = append(q.Dropped, "no speech: "+t)
			continue
		}
		if CompressionRatio(t) > th.Compression {
			if d := Deloop(t); d != t {
				q.Dropped = append(q.Dropped, "repetition: "+t)
				t = d
			}
		}
		ks = append(ks, kept{t, sg, mergeWords(sg.Words)})
	}
	// A stock phrase standing alone, with the decoder unsure of it, is the
	// classic non-speech hallucination.
	if len(ks) > 0 {
		var all []string
		var logp, dur float64
		for _, k := range ks {
			all = append(all, k.text)
			d := math.Max(k.seg.End-k.seg.Start, 0.01)
			logp += k.seg.AvgLogprob * d
			dur += d
		}
		joined := strings.Join(all, " ")
		n := Normalize(joined)
		if alwaysStock[n] || stockPhrases[n] && logp/dur < th.StockLogP {
			q.Dropped = append(q.Dropped, "stock phrase: "+joined)
			ks = nil
		}
	}
	var texts []string
	var sumLog, logp, dur float64
	var nw int
	for _, k := range ks {
		texts = append(texts, k.text)
		d := math.Max(k.seg.End-k.seg.Start, 0.01)
		logp += k.seg.AvgLogprob * d
		dur += d
		q.NoSpeech = math.Max(q.NoSpeech, k.seg.NoSpeechProb)
		for _, w := range k.words {
			p := math.Max(w.P, 1e-6)
			sumLog += math.Log(p)
			nw++
			if p < th.Uncertain {
				q.Uncertain = append(q.Uncertain, strings.Trim(w.Word, ".,;:!?"))
			}
		}
	}
	text := strings.Join(texts, " ")
	q.Words = len(strings.Fields(text))
	switch {
	case len(ks) == 0 && len(q.Dropped) > 0:
		q.Verdict = "dropped"
	case text == "":
		q.Verdict = "empty"
	default:
		q.Verdict = "ok"
		if dur > 0 {
			q.AvgLogprob = round3(logp / dur)
		}
		if nw > 0 {
			q.Confidence = round3(math.Exp(sumLog / float64(nw)))
		} else {
			q.Confidence = round3(math.Exp(q.AvgLogprob))
		}
		if q.Confidence < th.Low {
			q.Verdict = "low"
		}
	}
	q.Compression = round3(q.Compression)
	q.NoSpeech = round3(q.NoSpeech)
	return text, q
}

func round3(v float64) float64 { return math.Round(v*1000) / 1000 }
