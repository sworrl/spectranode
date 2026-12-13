package voiceclean

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/sworrl/spectranode/internal/dsp"
)

// readIQWAV loads a voice-watch IQ file (decoded to WAV) with its sidecar scale.
func readIQWAV(wav, js string) ([]complex64, error) {
	var meta struct {
		Scale float64 `json:"scale"`
	}
	b, err := os.ReadFile(js)
	if err != nil {
		return nil, err
	}
	json.Unmarshal(b, &meta)
	raw, err := os.ReadFile(wav)
	if err != nil {
		return nil, err
	}
	pcm := raw[44:]
	out := make([]complex64, len(pcm)/4)
	for i := range out {
		re := int16(binary.LittleEndian.Uint16(pcm[4*i:]))
		im := int16(binary.LittleEndian.Uint16(pcm[4*i+2:]))
		out[i] = complex(float32(float64(re)/meta.Scale), float32(float64(im)/meta.Scale))
	}
	return out, nil
}

// TestRealIQ: the kept IQ of real weak openings, demodulated every way.
func TestRealIQ(t *testing.T) {
	dir, out := os.Getenv("SN_CLEAN_DIR"), os.Getenv("SN_CLEAN_OUT")
	if dir == "" {
		t.Skip("SN_CLEAN_DIR not set")
	}
	fs, _ := filepath.Glob(filepath.Join(dir, "iq", "*.iq.wav"))
	sort.Strings(fs)
	disc := func(y []complex64) []float32 { return dsp.Discriminate(y, DiscRate, DevHz) }
	type m struct {
		name string
		run  func(y []complex64) []float32
	}
	ms := []m{
		{"live (re-run)", func(y []complex64) []float32 { return AudioChain(disc(y)) }},
		{"±7k", func(y []complex64) []float32 { return AudioChain(disc(dsp.ChannelFilter(y, DiscRate, 7_000, 65))) }},
		{"±6k", func(y []complex64) []float32 { return AudioChain(disc(dsp.ChannelFilter(y, DiscRate, 6_000, 65))) }},
		{"±5k", func(y []complex64) []float32 { return AudioChain(disc(dsp.ChannelFilter(y, DiscRate, 5_000, 65))) }},
		{"±4k", func(y []complex64) []float32 { return AudioChain(disc(dsp.ChannelFilter(y, DiscRate, 4_000, 65))) }},
		{"IQ clicks", func(y []complex64) []float32 { d, _ := dsp.ClicksIQ(y, disc(y), DiscRate, DevHz); return AudioChain(d) }},
		{"PLL 3k", func(y []complex64) []float32 { return AudioChain(dsp.PLLDemod(y, DiscRate, DevHz, 3_000)) }},
		{"PLL 6k", func(y []complex64) []float32 { return AudioChain(dsp.PLLDemod(y, DiscRate, DevHz, 6_000)) }},
		{"FMFB K=2", func(y []complex64) []float32 { return AudioChain(dsp.FMFBDemod(y, DiscRate, DevHz, 2, 5_000, 4_000)) }},
	}
	for _, f := range fs {
		id := strings.TrimSuffix(filepath.Base(f), ".iq.wav")
		y, err := readIQWAV(f, strings.TrimSuffix(f, ".wav")+".json")
		if err != nil {
			t.Fatal(err)
		}
		rec, _, _ := ReadWAV(filepath.Join(dir, "iqaudio", id+".wav"))
		occ := dsp.OccupiedHz(y, DiscRate, 0.99)
		fmt.Printf("%s %.1fs 99%% occupied %.1f kHz (incl. noise)\n", id, float64(len(y))/DiscRate, occ/1000)
		for _, mm := range ms {
			a := mm.run(y)
			corr := math.NaN()
			if mm.name == "live (re-run)" && rec != nil {
				al, lag := Align(rec, a, 400)
				var xy, xx, yy float64
				for i := range rec {
					xy += float64(rec[i]) * float64(al[i])
					xx += float64(rec[i]) * float64(rec[i])
					yy += float64(al[i]) * float64(al[i])
				}
				corr = xy / math.Sqrt(xx*yy)
				fmt.Printf("   live re-run vs recorded clip: r=%.4f at lag %d\n", corr, lag)
			}
			dc, cl := dsp.RemoveClicks(a, StationClickTemplate(), dsp.DefaultClickOpts())
			e, _ := Post(dc, AudioRate, Options{OMLSA: true})
			ev := Detect(dc, e, AudioRate, DefaultThresholds)
			fmt.Printf("   %-14s template clicks/s %5.0f  click energy %4.0f%%  sohn %5.1f%%  syl %.3f  pitch %4.1f%%  score %.2f\n", mm.name,
				float64(len(cl))/(float64(len(a))/AudioRate), 100*(1-energy(dc)/energy(a)), ev.SohnPct, ev.Syllabic, ev.PitchRunPct, ev.Score)
			if out != "" && (mm.name == "live (re-run)" || mm.name == "IQ clicks" || mm.name == "±6k" || mm.name == "PLL 3k") {
				c, _ := Clean(a, AudioRate, Listen())
				os.WriteFile(filepath.Join(out, id+"-iq-"+strings.NewReplacer(" ", "", "±", "w", "(", "", ")", "").Replace(mm.name)+"-cleaned.wav"), EncodeWAV(c, AudioRate), 0o644)
			}
		}
	}
}
