package same

import (
	"bytes"
	"math"
	"math/rand"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

const tor = "ZCZC-WXR-TOR-054061-154077-042059+0045-2972310-KPBZ/NWS-"

func TestParse(t *testing.T) {
	heard := time.Date(2026, 10, 24, 23, 11, 0, 0, time.UTC)
	h, err := Parse(tor+"x7#", heard)
	if err != nil {
		t.Fatal(err)
	}
	if h.Raw != tor {
		t.Errorf("raw %q", h.Raw)
	}
	if h.Originator != "WXR" || h.EventName != "Tornado Warning" || h.Level != "warning" || h.Station != "KPBZ/NWS" {
		t.Errorf("fields %+v", h)
	}
	if want := time.Date(2026, 10, 24, 23, 10, 0, 0, time.UTC); !h.Issued.Equal(want) {
		t.Errorf("issued %v, want %v", h.Issued, want)
	}
	if !h.Expires.Equal(h.Issued.Add(45 * time.Minute)) {
		t.Errorf("expires %v", h.Expires)
	}
	if len(h.Locations) != 3 || h.Locations[0].Name != "Monongalia County, WV" || h.Locations[1].Part != "northwest" ||
		!strings.HasPrefix(h.Locations[1].Name, "Northwest part of Preston County") || h.Locations[2].State != "PA" {
		t.Errorf("locations %+v", h.Locations)
	}
	if !h.Locations[0].Matches("54061") || h.Locations[0].Matches("54077") {
		t.Error("matching")
	}
	for _, bad := range []string{
		"ZCZC-WXR-TOR-054061+0045-2972310-KPBZ/NW",  // cut short
		"ZCZC-WX1-TOR-054061+0045-2972310-KPBZ/NWS-", // originator
		"ZCZC-WXR-TOR-05406X+0045-2972310-KPBZ/NWS-", // location
		"ZCZC-WXR-TOR-054061+0075-2972310-KPBZ/NWS-", // minutes
		"ZCZC-WXR-TOR-054061+0045-3972310-KPBZ/NWS-", // day
	} {
		if _, err := Parse(bad, heard); err == nil {
			t.Errorf("parsed %q", bad)
		}
	}
	// Julian day across new year: day 365 heard on 2 January
	h, err = Parse("ZCZC-WXR-RWT-054000+0015-3651700-KWN35   -", time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC))
	if err != nil || h.Issued.Year() != 2026 || !h.Test() || !h.Locations[0].WholeState {
		t.Errorf("year rollover %v %v %+v", h.Issued, err, h.Locations)
	}
}

func TestEventCodes(t *testing.T) {
	for _, c := range []string{"TOR", "SVR", "FFW", "FLW", "WSW", "BZW", "EWW", "SPS", "RWT", "RMT", "DMO", "NPT", "SQW", "TOE", "MEP"} {
		if n, _ := EventInfo(c); strings.HasPrefix(n, "Unlisted") {
			t.Errorf("%s not listed", c)
		}
	}
	if _, l := EventInfo("XYW"); l != "warning" {
		t.Error("suffix rule")
	}
}

func TestNearby(t *testing.T) {
	cs := Nearby(39.6295, -79.9559, 45) // Morgantown, WV
	if len(cs) < 3 || cs[0].FIPS != "54061" {
		t.Fatalf("nearby %+v", cs)
	}
	names := ""
	for _, c := range cs {
		names += c.Name + "; "
	}
	for _, want := range []string{"Preston", "Marion", "Greene", "Fayette"} {
		if !strings.Contains(names, want) {
			t.Errorf("no %s in %s", want, names)
		}
	}
}

func decodeAll(fs int, audio []float32, block int) []Event {
	d := NewDecoder(fs)
	t0 := time.Date(2026, 10, 24, 23, 10, 5, 0, time.UTC)
	var evs []Event
	for i := 0; i < len(audio); i += block {
		j := min(i+block, len(audio))
		ts := time.Time{}
		if i == 0 {
			ts = t0
		}
		evs = append(evs, d.Feed(audio[i:j], ts)...)
	}
	return append(evs, d.Flush()...)
}

func kinds(evs []Event) string {
	var k []string
	for _, e := range evs {
		k = append(k, e.Kind)
	}
	return strings.Join(k, ",")
}

func TestDecodeClean(t *testing.T) {
	for _, fs := range []int{16000, 22050, 8000} {
		a := SynthAlert(tor, 9, 5, fs, 0.5)
		evs := decodeAll(fs, a, 16384)
		if kinds(evs) != "header,tone,eom" {
			t.Fatalf("%d Hz: events %s %+v", fs, kinds(evs), evs)
		}
		if evs[0].Raw != tor || evs[0].Confidence != "high" || len(evs[0].Bursts) != 3 {
			t.Errorf("%d Hz: header %+v", fs, evs[0])
		}
		if math.Abs(evs[1].ToneS-9) > 0.3 {
			t.Errorf("%d Hz: tone %.1f s", fs, evs[1].ToneS)
		}
		if d := evs[0].Start.Sub(time.Date(2026, 10, 24, 23, 10, 5, 0, time.UTC)); d < 300*time.Millisecond || d > 700*time.Millisecond {
			t.Errorf("%d Hz: header starts %v in", fs, d)
		}
	}
}

// Each burst gets different characters wrecked; the bit vote puts them right.
func TestVoteRepairs(t *testing.T) {
	fs := 16000
	corrupt := func(s string, at ...int) string {
		b := []byte(s)
		for _, i := range at {
			b[i] ^= 0x14
		}
		return string(b)
	}
	bursts := []string{corrupt(tor, 9, 30), corrupt(tor, 15, 41), corrupt(tor, 22, 50)}
	var a []float32
	for _, b := range bursts {
		a = append(a, SynthBurst(b, fs, 0.5)...)
		a = append(a, make([]float32, fs)...)
	}
	evs := decodeAll(fs, a, 4096)
	if len(evs) != 1 || evs[0].Raw != tor || evs[0].Confidence != "medium" || evs[0].Corrected != 2 {
		t.Fatalf("events %+v", evs)
	}
	if Vote(bursts) != tor {
		t.Error("vote")
	}
}

func addNoise(a []float32, sigma float64, seed int64) []float32 {
	r := rand.New(rand.NewSource(seed))
	out := make([]float32, len(a))
	for i, v := range a {
		out[i] = v + float32(r.NormFloat64()*sigma)
	}
	return out
}

// Noise with as much power as the tones across the whole audio band (a
// weak, hissy NWR station) still decodes; the sweep logs where it stops.
func TestDecodeNoisy(t *testing.T) {
	fs := 16000
	a := addNoise(SynthAlert(tor, 9, 3, fs, 0.3), 0.3/math.Sqrt2, 7)
	evs := decodeAll(fs, a, 16384)
	if !strings.HasPrefix(kinds(evs), "header") || evs[0].Raw != tor {
		t.Fatalf("events %s %+v", kinds(evs), evs)
	}
	for _, snr := range []float64{6, 0, -3, -6, -9, -12} {
		sigma := 0.3 / math.Sqrt2 / math.Pow(10, snr/20)
		got := map[string]int{}
		for seed := int64(0); seed < 5; seed++ {
			for _, e := range decodeAll(fs, addNoise(SynthAlert(tor, 9, 1, fs, 0.3), sigma, seed), 16384) {
				if e.Kind != "header" || e.Raw == tor {
					got[e.Kind+":"+e.Confidence]++
				} else if e.Header == nil {
					got["unreadable"]++
				} else {
					got["wrong header"]++
					t.Logf("wrong: %q err=%q conf=%s bursts=%q", e.Raw, e.Err, e.Confidence, e.Bursts)
				}
			}
		}
		t.Logf("SNR %+3.0f dB (whole band): %v", snr, got)
		if snr >= -3 && got["wrong header"] > 0 {
			t.Errorf("wrong header decoded at %v dB", snr)
		}
	}
}

// Ten minutes of noise, tones that aren't 1050 Hz and chirps: nothing.
func TestNoFalseAlerts(t *testing.T) {
	fs := 16000
	a := addNoise(make([]float32, 600*fs), 0.2, 3)
	for i := range a {
		s := float64(i) / float64(fs)
		switch {
		case s > 100 && s < 112: // 1000 Hz tone, 12 s
			a[i] += float32(0.5 * math.Sin(2*math.Pi*1000*s))
		case s > 200 && s < 230: // a voice-band chirp
			a[i] += float32(0.5 * math.Sin(2*math.Pi*(300+40*(s-200))*s))
		case s > 300 && s < 302: // 2 s of 1050 Hz: too short
			a[i] += float32(0.5 * math.Sin(2*math.Pi*1050*s))
		}
	}
	if evs := decodeAll(fs, a, 16384); len(evs) != 0 {
		t.Fatalf("false events %+v", evs)
	}
}

func TestResample(t *testing.T) {
	in := SynthTone(1, 16000, 0.5)
	out := NewLinear(16000, 22050).Process(in, nil)
	if n := len(out); n < 22040 || n > 22060 {
		t.Fatalf("got %d samples", n)
	}
	evs := decodeAll(22050, NewLinear(16000, 22050).Process(SynthAlert(tor, 9, 1, 16000, 0.5), nil), 8192)
	if kinds(evs) != "header,tone,eom" || evs[0].Raw != tor {
		t.Fatalf("resampled: %s %+v", kinds(evs), evs)
	}
}

// Cross-check with multimon-ng's EAS decoder on the same audio, where it
// is installed (the scanner image has it).
func TestMultimonAgrees(t *testing.T) {
	if _, err := exec.LookPath("multimon-ng"); err != nil {
		t.Skip("multimon-ng not installed")
	}
	a := addNoise(SynthAlert(tor, 9, 2, 16000, 0.3), 0.15, 11)
	pcm := S16(NewLinear(16000, 22050).Process(a, nil), nil)
	if p := os.Getenv("SAME_WRITE_RAW"); p != "" {
		os.WriteFile(p, pcm, 0o644)
	}
	cmd := exec.Command("multimon-ng", "-q", "-c", "-a", "EAS", "-t", "raw", "-")
	cmd.Stdin = bytes.NewReader(pcm)
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "EAS: "+tor) {
		t.Fatalf("multimon-ng said %q", out)
	}
	evs := decodeAll(16000, a, 16384)
	if len(evs) == 0 || evs[0].Raw != tor {
		t.Fatalf("ours: %+v", evs)
	}
	// the same noisy audio through both, at falling SNR
	for _, snr := range []float64{6, 0, -3, -6} {
		sigma := 0.3 / math.Sqrt2 / math.Pow(10, snr/20)
		ours, theirs, oursWrong, theirsWrong := 0, 0, 0, 0
		for seed := int64(0); seed < 10; seed++ {
			a := addNoise(SynthAlert(tor, 9, 1, 16000, 0.3), sigma, seed)
			for _, e := range decodeAll(16000, a, 16384) {
				if e.Kind == "header" && e.Header != nil {
					if e.Raw == tor {
						ours++
					} else {
						oursWrong++
					}
				}
			}
			cmd := exec.Command("multimon-ng", "-q", "-c", "-a", "EAS", "-t", "raw", "-")
			cmd.Stdin = bytes.NewReader(S16(NewLinear(16000, 22050).Process(a, nil), nil))
			out, _ := cmd.Output()
			for _, l := range strings.Split(string(out), "\n") {
				if strings.HasPrefix(l, "EAS: ZCZC") {
					if strings.TrimPrefix(l, "EAS: ") == tor {
						theirs++
					} else {
						theirsWrong++
					}
				}
			}
		}
		t.Logf("SNR %+3.0f dB, 10 alerts: ours %d right %d wrong; multimon-ng %d right %d wrong", snr, ours, oursWrong, theirs, theirsWrong)
	}
}

func BenchmarkDecoder(b *testing.B) {
	a := addNoise(make([]float32, 16000), 0.2, 1)
	d := NewDecoder(16000)
	b.SetBytes(int64(len(a)) * 4)
	for i := 0; i < b.N; i++ {
		d.Feed(a, time.Time{})
	}
}
