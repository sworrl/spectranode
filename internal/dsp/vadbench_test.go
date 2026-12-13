package dsp

// VAD benchmark on the station's own clips, by hand:
//
//	SN_VAD_EVAL=/data SN_VAD_WORDS=/eval/cache/base go test -run VADReal -v ./internal/dsp
//
// Speech: NOAA Weather Radio clips (162.475 MHz) with whisper's word
// timestamps (the eval cache of internal/asr) as frame labels: a 20 ms
// frame is speech if it sits inside a word, non-speech if it is ≥ 250 ms
// from every word, otherwise not scored. Non-speech: every clip the
// digital classifier called data (P25, NXDN, 4–9 kS/s data bursts), all of
// it non-speech. Each detector runs on the audio the voice watch sees
// (300–3600 Hz band-pass of the stored clip).

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

type benchClip struct {
	id     string
	x      []float32
	speech bool
	labels []int8 // per 20 ms frame: 1 speech, 0 non-speech, -1 unscored
}

func readWAV16(path string) ([]float32, error) {
	b, err := os.ReadFile(path)
	if err != nil || len(b) < 44 {
		return nil, fmt.Errorf("read %s: %v", path, err)
	}
	b = b[44:]
	x := make([]float32, len(b)/2)
	for i := range x {
		x[i] = float32(int16(binary.LittleEndian.Uint16(b[2*i:]))) / 32768 / 0.6 // undo the clip writer's 0.6
	}
	return x, nil
}

func loadBench(t *testing.T) []benchClip {
	dir, words := os.Getenv("SN_VAD_EVAL"), os.Getenv("SN_VAD_WORDS")
	f, err := os.Open(filepath.Join(dir, "scanner", "hits.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	type hit struct {
		ID, Audio string
		FreqHz    int64   `json:"freq_hz"`
		DurationS float64 `json:"duration_s"`
		Digital   *struct {
			Family string `json:"family"`
		} `json:"digital"`
	}
	last := map[string]hit{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var h hit
		if json.Unmarshal(sc.Bytes(), &h) == nil {
			last[h.ID] = h
		}
	}
	var out []benchClip
	ids := make([]string, 0, len(last))
	for id := range last {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	bp := NewBandPass(300, 3600, 16000, 127)
	for _, id := range ids {
		h := last[id]
		if h.Audio == "" {
			continue
		}
		path := filepath.Join(dir, "scanner", "audio", h.Audio)
		var c benchClip
		switch {
		case h.Digital != nil && h.Digital.Family != "dtmf":
			c = benchClip{id: id}
		case h.FreqHz == 162475000:
			b, err := os.ReadFile(filepath.Join(words, id+".json"))
			if err != nil {
				continue
			}
			var r struct {
				Segments []struct {
					Words []struct {
						Word       string
						Start, End float64
					}
				}
			}
			if json.Unmarshal(b, &r) != nil {
				continue
			}
			c = benchClip{id: id, speech: true}
			x, err := readWAV16(path)
			if err != nil {
				continue
			}
			n := (len(x)-512)/320 + 1
			c.labels = make([]int8, max(n, 0))
			var spans [][2]float64
			for _, s := range r.Segments {
				for _, w := range s.Words {
					if strings.TrimSpace(strings.Trim(w.Word, ".,;:!?")) == "" || w.End <= w.Start {
						continue
					}
					spans = append(spans, [2]float64{w.Start, w.End})
				}
			}
			for i := range c.labels {
				tc := (float64(i)*320 + 256) / 16000
				c.labels[i] = 0
				near := math.Inf(1)
				for _, sp := range spans {
					if tc >= sp[0] && tc <= sp[1] {
						near = -1
						break
					}
					near = math.Min(near, math.Min(math.Abs(tc-sp[0]), math.Abs(tc-sp[1])))
				}
				switch {
				case near < 0:
					c.labels[i] = 1
				case near < 0.25:
					c.labels[i] = -1
				}
			}
		default:
			continue
		}
		x, err := readWAV16(path)
		if err != nil {
			continue
		}
		c.x = bp.Process(x, nil)
		bp = NewBandPass(300, 3600, 16000, 127)
		if !c.speech {
			c.labels = make([]int8, max((len(x)-512)/320+1, 0))
		}
		out = append(out, c)
	}
	return out
}

// scores runs a detector over a clip and returns a per-frame score
// (higher = more speech-like).
type detector struct {
	name string
	run  func(x []float32) []float64
}

func detectors() []detector {
	return []detector{
		{"voiced+flatness (vad.go rule)", func(x []float32) []float64 {
			vf := NewVoiceFeatures(16000)
			var out []float64
			// a frame is 320 new samples; align with the 512/320 STFT frames
			for i := 0; i+512 <= len(x); i += 320 {
				fr := vf.Frame(x[i+192 : i+512])
				v := 0.0
				if fr.Harmonic >= 0.5 && fr.Flatness <= 0.3 && fr.Energy > 1e-4 {
					v = 1
				}
				out = append(out, v)
			}
			return out
		}},
		{"Sohn LR + HMM hangover", func(x []float32) []float64 {
			var out []float64
			for _, f := range NewSohnVAD(16000, 320).Process(x) {
				out = append(out, f.LogL)
			}
			return out
		}},
		{"Sohn LR, no hangover", func(x []float32) []float64 {
			var out []float64
			for _, f := range NewSohnVAD(16000, 320).Process(x) {
				out = append(out, f.LogLR)
			}
			return out
		}},
		{"LTSD (N = 6)", func(x []float32) []float64 { return LTSD(x, 16000, 320, 6) }},
	}
}

func auc(pos, neg []float64) float64 {
	sort.Float64s(neg)
	var s float64
	for _, p := range pos {
		lo := sort.SearchFloat64s(neg, p)
		hi := lo
		for hi < len(neg) && neg[hi] == p {
			hi++
		}
		s += float64(lo) + 0.5*float64(hi-lo)
	}
	return s / float64(len(pos)) / float64(len(neg))
}

func TestVADReal(t *testing.T) {
	if os.Getenv("SN_VAD_EVAL") == "" || os.Getenv("SN_VAD_WORDS") == "" {
		t.Skip("set SN_VAD_EVAL and SN_VAD_WORDS")
	}
	clips := loadBench(t)
	var ns, nn int
	for _, c := range clips {
		if c.speech {
			ns++
		} else {
			nn++
		}
	}
	t.Logf("%d speech clips (NOAA, word-labelled), %d non-speech clips (digital)", ns, nn)
	var baseFA float64 // the vad.go rule's share of data frames flagged
	for _, d := range detectors() {
		var sp, gap, data []float64 // frame scores
		var clipS, clipN []float64  // per clip: share of frames over the operating threshold (set below)
		type cs struct {
			speech bool
			s      []float64
		}
		var per []cs
		for _, c := range clips {
			s := d.run(c.x)
			per = append(per, cs{c.speech, s})
			for i, v := range s {
				if i >= len(c.labels) {
					break
				}
				switch {
				case !c.speech:
					data = append(data, v)
				case c.labels[i] == 1:
					sp = append(sp, v)
				case c.labels[i] == 0:
					gap = append(gap, v)
				}
			}
		}
		// operating point: the threshold where the detector flags the same
		// share of data frames as the vad.go rule does (measured first)
		var thr float64
		if strings.HasPrefix(d.name, "voiced") {
			thr = 0.5
		} else {
			sd := append([]float64(nil), data...)
			sort.Float64s(sd)
			thr = sd[int((1-baseFA)*float64(len(sd)-1))]
		}
		rate := func(v []float64) float64 {
			n := 0
			for _, x := range v {
				if x > thr {
					n++
				}
			}
			return float64(n) / float64(max(len(v), 1))
		}
		if strings.HasPrefix(d.name, "voiced") {
			baseFA = rate(data)
		}
		for _, p := range per {
			r := rate(p.s)
			if p.speech {
				clipS = append(clipS, r)
			} else {
				clipN = append(clipN, r)
			}
		}
		t.Logf("%-30s thr %6.2f: speech frames %5.1f%%, NOAA pause frames %5.1f%%, data frames %5.1f%%; frame AUC speech vs data %.3f; clip AUC %.3f; data clips with >10%% flagged: %d/%d",
			d.name, thr, 100*rate(sp), 100*rate(gap), 100*rate(data), auc(sp, data), auc(clipS, clipN), countOver(clipN, 0.1), len(clipN))
	}
}

func countOver(v []float64, t float64) int {
	n := 0
	for _, x := range v {
		if x > t {
			n++
		}
	}
	return n
}
