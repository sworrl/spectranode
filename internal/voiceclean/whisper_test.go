package voiceclean

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/sworrl/spectranode/internal/asr"
)

// TestWhisperCompare: whisper models and settings on the buried clips,
// one request at a time with a rest between.
//
//	SN_WHISPER_RUNS="base=http://h:8178,small=http://h:8179"
//	SN_PROMPTS=/data/prompts.json   {"clip id": "prompt"}
//	SN_BEAM=5   SN_GAP=5s
func TestWhisperCompare(t *testing.T) {
	dir := os.Getenv("SN_CLEAN_DIR")
	runs := os.Getenv("SN_WHISPER_RUNS")
	if dir == "" || runs == "" {
		t.Skip("SN_CLEAN_DIR / SN_WHISPER_RUNS not set")
	}
	prompts := map[string]string{}
	if b, err := os.ReadFile(os.Getenv("SN_PROMPTS")); err == nil {
		json.Unmarshal(b, &prompts)
	}
	common := ""
	for _, p := range prompts {
		if len(p) > len(common) {
			common = p
		}
	}
	beam := 0
	fmt.Sscan(os.Getenv("SN_BEAM"), &beam)
	gap, _ := time.ParseDuration(os.Getenv("SN_GAP"))
	var ids []string
	for id := range prompts {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	only := os.Getenv("SN_CLEAN_ONLY")
	for _, id := range ids {
		if only != "" && !strings.Contains(only, id) {
			continue
		}
		var x []float32
		for _, sub := range []string{"buried", "iqaudio"} {
			if y, _, err := ReadWAV(filepath.Join(dir, sub, id+".wav")); err == nil {
				x = y
				break
			}
		}
		if x == nil {
			continue
		}
		_, rep := Clean(x, AudioRate, Listen())
		plain, _ := Post(rep.Declicked, AudioRate, Options{DeemphUS: 750, Band: true})
		fmt.Printf("\n%s %.0fs\n", id, float64(len(x))/AudioRate)
		for _, run := range strings.Split(runs, ",") {
			name, url, _ := strings.Cut(run, "=")
			wc := &asr.Client{URL: url, HTTP: &http.Client{Timeout: 10 * time.Minute}}
			for _, v := range []struct {
				n string
				y []float32
			}{{"original", Normalize(x, AudioRate, -20)}, {"plain", plain}} {
				if name == "base" && v.n == "original" {
					continue // the live result: empty or near-empty on all of these
				}
				t0 := time.Now()
				r, err := wc.Transcribe(context.Background(), id+".wav", EncodeWAV(v.y, AudioRate), asr.Request{Prompt: common, BeamSize: beam})
				el := time.Since(t0)
				if err != nil {
					fmt.Printf("  %-6s %-9s error %v\n", name, v.n, err)
					continue
				}
				text, q := asr.Filter(r, asr.DefaultThresholds)
				fmt.Printf("  %-6s %-9s %5.1fs conf %.2f logp %5.2f words %3d | %s\n", name, v.n, el.Seconds(), q.Confidence, q.AvgLogprob, q.Words, text)
				time.Sleep(gap)
			}
		}
	}
}
