package asr

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
)

// Client talks to an upstream whisper.cpp `whisper-server` (POST /inference).
type Client struct {
	URL  string
	HTTP *http.Client
}

// Request is the per-clip decoding setup.
type Request struct {
	Prompt   string // initial prompt: text the clip plausibly follows
	BeamSize int    // 0 = the server's default (greedy, best of 2)
}

// Word is one decoded token-word with its probability.
type Word struct {
	Word  string  `json:"word"`
	Start float64 `json:"start"`
	End   float64 `json:"end"`
	P     float64 `json:"probability"`
}

// Segment is one whisper segment with the decoder's own statistics.
type Segment struct {
	ID           int     `json:"id"`
	Text         string  `json:"text"`
	Start        float64 `json:"start"`
	End          float64 `json:"end"`
	Words        []Word  `json:"words"`
	Temperature  float64 `json:"temperature"`
	AvgLogprob   float64 `json:"avg_logprob"`
	NoSpeechProb float64 `json:"no_speech_prob"`
}

// Result is the server's verbose_json reply.
type Result struct {
	Text     string    `json:"text"`
	Duration float64   `json:"duration"`
	Segments []Segment `json:"segments"`
	Error    string    `json:"error,omitempty"`
}

// Transcribe sends one WAV.
func (c *Client) Transcribe(ctx context.Context, name string, wav []byte, r Request) (Result, error) {
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("file", name)
	if err != nil {
		return Result{}, err
	}
	fw.Write(wav)
	mw.WriteField("temperature", "0.0")
	mw.WriteField("response_format", "verbose_json")
	mw.WriteField("no_language_probabilities", "true")
	if r.Prompt != "" {
		mw.WriteField("prompt", r.Prompt)
	}
	if r.BeamSize > 1 {
		mw.WriteField("beam_size", strconv.Itoa(r.BeamSize))
	}
	mw.Close()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.URL, "/")+"/inference", &body)
	if err != nil {
		return Result{}, err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	hc := c.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return Result{}, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode != http.StatusOK {
		return Result{}, fmt.Errorf("whisper: %s %s", resp.Status, strings.TrimSpace(string(b[:min(len(b), 300)])))
	}
	var out Result
	if err := json.Unmarshal(b, &out); err != nil {
		return Result{}, fmt.Errorf("whisper reply: %w", err)
	}
	if out.Error != "" {
		return Result{}, fmt.Errorf("whisper: %s", out.Error)
	}
	return out, nil
}
