package voiceclean

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/sworrl/spectranode/internal/asr"
)

// TestBuriedAB writes listening files for the buried clips (SN_CLEAN_OUT)
// and, with SN_WHISPER set, transcribes each variant.
//
//	SN_CLEAN_ONLY=id1,id2   limit to these clips
//	SN_PROMPT="..."         whisper prompt
func TestBuriedAB(t *testing.T) {
	dir, out := os.Getenv("SN_CLEAN_DIR"), os.Getenv("SN_CLEAN_OUT")
	if dir == "" || out == "" {
		t.Skip("SN_CLEAN_DIR / SN_CLEAN_OUT not set")
	}
	os.MkdirAll(out, 0o755)
	fs, _ := filepath.Glob(filepath.Join(dir, "buried", "*.wav"))
	sort.Strings(fs)
	only := os.Getenv("SN_CLEAN_ONLY")
	var wc *asr.Client
	if u := os.Getenv("SN_WHISPER"); u != "" {
		wc = &asr.Client{URL: u, HTTP: &http.Client{Timeout: 5 * time.Minute}}
	}
	prompt := os.Getenv("SN_PROMPT")
	for _, f := range fs {
		id := strings.TrimSuffix(filepath.Base(f), ".wav")
		if only != "" && !strings.Contains(only, id) {
			continue
		}
		x, _, err := ReadWAV(f)
		if err != nil || len(x) < 4*AudioRate {
			continue
		}
		clean, rep := Clean(x, AudioRate, Listen())
		boost, _ := Post(rep.Declicked, AudioRate, withBoost(Listen()))
		vs := []struct {
			name string
			y    []float32
		}{
			{"0-original", Normalize(x, AudioRate, -20)},
			{"1-declicked", Normalize(rep.Declicked, AudioRate, -20)},
			{"2-declicked-deemph-band", func() []float32 { y, _ := Post(rep.Declicked, AudioRate, Options{DeemphUS: 750, Band: true}); return y }()},
			{"3-cleaned", clean},
			{"4-cleaned-boost", boost},
		}
		if os.Getenv("SN_NEURAL") != "" {
			if y, err := DeepFilter(context.Background(), rep.Declicked, 18); err == nil {
				vs = append(vs, struct {
					name string
					y    []float32
				}{"5-declicked-dfn3-18dB", Normalize(y, AudioRate, -20)})
			} else {
				t.Log(err)
			}
			if y, err := DeepFilter(context.Background(), rep.Declicked, 0); err == nil {
				vs = append(vs, struct {
					name string
					y    []float32
				}{"6-declicked-dfn3-full", Normalize(y, AudioRate, -20)})
			}
			if y, err := RNNoise(context.Background(), rep.Declicked); err == nil {
				vs = append(vs, struct {
					name string
					y    []float32
				}{"7-declicked-rnnoise", Normalize(y, AudioRate, -20)})
			} else {
				t.Log(err)
			}
		}
		fmt.Printf("%s %.1fs clicks/s %.0f click energy %.0f%%\n", id, float64(len(x))/AudioRate, rep.ClicksPerSec, rep.ClickEnergy)
		for _, v := range vs {
			b := EncodeWAV(v.y, AudioRate)
			os.WriteFile(filepath.Join(out, id+"-"+v.name+".wav"), b, 0o644)
			if wc == nil {
				continue
			}
			r, err := wc.Transcribe(context.Background(), id+".wav", b, asr.Request{Prompt: prompt})
			if err != nil {
				fmt.Printf("   %-26s whisper error %v\n", v.name, err)
				continue
			}
			text, q := asr.Filter(r, asr.DefaultThresholds)
			raw := ""
			for _, s := range r.Segments {
				raw += s.Text
			}
			fmt.Printf("   %-26s conf %.2f logp %5.2f nosp %.2f %-7s | %s || raw: %s\n", v.name, q.Confidence, q.AvgLogprob, q.NoSpeech, q.Verdict, text, strings.TrimSpace(raw))
		}
	}
}

func withBoost(o Options) Options { o.Boost = true; return o }

// TestComfort: the listening versions' level and speech-over-pause
// contrast on the buried clips, and their listening files.
func TestComfort(t *testing.T) {
	dir, out := os.Getenv("SN_CLEAN_DIR"), os.Getenv("SN_CLEAN_OUT")
	if dir == "" || out == "" {
		t.Skip("SN_CLEAN_DIR / SN_CLEAN_OUT not set")
	}
	fs, _ := filepath.Glob(filepath.Join(dir, "buried", "*.wav"))
	sort.Strings(fs)
	type acc struct{ l, c []float64 }
	res := map[string]*acc{}
	names := []string{"original", "cleaned (−20 dBFS RMS)", "old boost (AGC)", "speech boost + EQ + LUFS"}
	for _, f := range fs {
		x, _, _ := ReadWAV(f)
		if len(x) < 8*AudioRate {
			continue
		}
		id := strings.TrimSuffix(filepath.Base(f), ".wav")
		clean, rep := Clean(x, AudioRate, Listen())
		old, _ := Post(rep.Declicked, AudioRate, withBoost(Listen()))
		sb := SpeechBoost(clean, rep.Declicked, AudioRate)
		for i, y := range [][]float32{x, clean, old, sb} {
			a := res[names[i]]
			if a == nil {
				a = &acc{}
				res[names[i]] = a
			}
			a.l = append(a.l, LUFS(y, AudioRate))
			a.c = append(a.c, PauseContrast(y, rep.Declicked, AudioRate))
		}
		os.WriteFile(filepath.Join(out, id+"-8-speechboost.wav"), EncodeWAV(sb, AudioRate), 0o644)
		if os.Getenv("SN_NEURAL") != "" {
			for _, att := range []float64{0, 18} {
				if y, err := DeepFilter(context.Background(), rep.Declicked, att); err == nil {
					fmt.Printf("  %s DFN3 limit %.0f: output/input energy %.1f dB, contrast %+.1f dB\n", id, att, 10*math.Log10(energy(y)/energy(rep.Declicked)), PauseContrast(y, rep.Declicked, AudioRate))
				}
			}
			if y, err := RNNoise(context.Background(), rep.Declicked); err == nil {
				fmt.Printf("  %s RNNoise: output/input energy %.1f dB, contrast %+.1f dB\n", id, 10*math.Log10(energy(y)/energy(rep.Declicked)+1e-12), PauseContrast(y, rep.Declicked, AudioRate))
			}
		}
	}
	for _, n := range names {
		a := res[n]
		var m, s, c float64
		for _, v := range a.l {
			m += v
		}
		m /= float64(len(a.l))
		for _, v := range a.l {
			s += (v - m) * (v - m)
		}
		cn := 0
		for _, v := range a.c {
			if !math.IsNaN(v) {
				c += v
				cn++
			}
		}
		fmt.Printf("%-28s loudness %6.1f LUFS ± %.1f   speech over pauses %+5.1f dB  (%d clips)\n", n, m, math.Sqrt(s/float64(len(a.l))), c/float64(max(1, cn)), len(a.l))
	}
}
