package songid

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
)

// The references in testdata come from fpcalc 1.6.0 (Alpine 3.23,
// chromaprint with FFmpeg 8) run on synthMusic written as WAV:
//
//	fpcalc -raw -json synth_11025.wav > synth_11025.fpcalc-raw.json
//	fpcalc -json      synth_11025.wav > synth_11025.fpcalc.json
//	fpcalc -raw -json synth_16000.wav > synth_16000.fpcalc-raw.json

type fpcalcRaw struct {
	Duration    float64  `json:"duration"`
	Fingerprint []uint32 `json:"fingerprint"`
}

func loadRaw(t *testing.T, name string) []uint32 {
	t.Helper()
	var r fpcalcRaw
	if err := json.Unmarshal(mustRead(t, "testdata/"+name), &r); err != nil {
		t.Fatal(err)
	}
	return r.Fingerprint
}

func TestChromaprintMatchesFpcalcBitForBit(t *testing.T) {
	want := loadRaw(t, "synth_11025.fpcalc-raw.json")
	got := Chromaprint(synthMusic(20, 11025), 11025)
	if len(got) != len(want) {
		t.Fatalf("%d sub-fingerprints, fpcalc has %d", len(got), len(want))
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("sub-fingerprint %d: %08x, fpcalc %08x (BER %.4f)", i, got[i], want[i], HammingBER(got, want))
		}
	}
}

func TestChromaprintFrom16kHzIsNearFpcalc(t *testing.T) {
	// fpcalc resamples with FFmpeg's swresample, this with its own filter,
	// so a few bits may differ; on real recordings the bit error rate
	// against fpcalc was 0 to 0.0014.
	want := loadRaw(t, "synth_16000.fpcalc-raw.json")
	got := Chromaprint(synthMusic(12, 16000), 16000)
	if len(got) != len(want) {
		t.Fatalf("%d sub-fingerprints, fpcalc has %d", len(got), len(want))
	}
	if ber := HammingBER(got, want); ber > 0.01 {
		t.Fatalf("BER %.4f against fpcalc", ber)
	}
}

func TestEncodeFingerprintMatchesFpcalcString(t *testing.T) {
	var r struct {
		Fingerprint string `json:"fingerprint"`
	}
	if err := json.Unmarshal(mustRead(t, "testdata/synth_11025.fpcalc.json"), &r); err != nil {
		t.Fatal(err)
	}
	raw := loadRaw(t, "synth_11025.fpcalc-raw.json")
	if got := EncodeFingerprint(raw, ChromaprintAlgorithm); got != r.Fingerprint {
		t.Fatalf("encoded\n%s\nfpcalc\n%s", got, r.Fingerprint)
	}
	if got := EncodeFingerprint(Chromaprint(synthMusic(20, 11025), 11025), ChromaprintAlgorithm); got != r.Fingerprint {
		t.Fatal("fingerprint string of our own raw fingerprint differs from fpcalc's")
	}
}

func TestDecodeFingerprintRoundTrip(t *testing.T) {
	// The example fingerprint from the AcoustID web service documentation.
	doc := strings.TrimSpace(string(mustRead(t, "testdata/acoustid_docs_fingerprint.txt")))
	raw, algo, err := DecodeFingerprint(doc)
	if err != nil {
		t.Fatal(err)
	}
	if algo != 1 || len(raw) < 100 {
		t.Fatalf("algorithm %d, %d sub-fingerprints", algo, len(raw))
	}
	if again := EncodeFingerprint(raw, algo); again != doc {
		t.Fatal("decode then encode changed the documentation fingerprint")
	}
	own := Chromaprint(synthMusic(20, 11025), 11025)
	back, _, err := DecodeFingerprint(EncodeFingerprint(own, 1))
	if err != nil || len(back) != len(own) {
		t.Fatalf("round trip: %v, %d of %d", err, len(back), len(own))
	}
	for i := range own {
		if back[i] != own[i] {
			t.Fatalf("round trip differs at %d", i)
		}
	}
}

func TestDecodeFingerprintRejectsJunk(t *testing.T) {
	for _, s := range []string{"", "AQ", "AQAAjEoS", "!!!!"} {
		if _, _, err := DecodeFingerprint(s); err == nil && s != "" {
			t.Errorf("%q decoded", s)
		}
	}
}

func TestChromaprintShortAndSilent(t *testing.T) {
	if fp := Chromaprint(make([]int16, 11025), 11025); len(fp) != 0 {
		t.Fatalf("1 s gave %d sub-fingerprints, want none", len(fp))
	}
	// Silence is normalised to zero vectors; the fingerprint is still
	// produced (fpcalc does the same) and is constant.
	fp := Chromaprint(make([]int16, 10*11025), 11025)
	if len(fp) == 0 {
		t.Fatal("no fingerprint for 10 s of silence")
	}
	for _, x := range fp {
		if x != fp[0] {
			t.Fatal("silence fingerprint is not constant")
		}
	}
}

func TestChromaprintCount(t *testing.T) {
	// frames = (n-4096)/1365+1, minus 4 for the chroma filter and 15 for
	// the widest classifier.
	n := 12 * 11025
	want := (n-4096)/1365 + 1 - 4 - 15
	if got := len(Chromaprint(synthMusic(12, 11025), 11025)); got != want {
		t.Fatalf("%d sub-fingerprints, want %d", got, want)
	}
}

func TestHammingBER(t *testing.T) {
	a := []uint32{0, 0xffffffff}
	if HammingBER(a, a) != 0 {
		t.Fatal("identical not 0")
	}
	if got := HammingBER(a, []uint32{0xffffffff, 0}); got != 1 {
		t.Fatalf("inverted %v", got)
	}
	if HammingBER(nil, a) != 1 {
		t.Fatal("empty should be 1")
	}
}

func TestResampleKeepsToneAndLength(t *testing.T) {
	in := make([]int16, 16000)
	for i := range in {
		in[i] = int16(16000 * math.Sin(2*math.Pi*1000*float64(i)/16000))
	}
	out := resampleInt16(in, 16000, 11025)
	if len(out) != 11025 {
		t.Fatalf("len %d", len(out))
	}
	// Amplitude in the middle should be close to 16000.
	peak := 0
	for _, v := range out[2000:9000] {
		peak = max(peak, int(v))
	}
	if peak < 15500 || peak > 16500 {
		t.Fatalf("peak %d after resampling", peak)
	}
}
