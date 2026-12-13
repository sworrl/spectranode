package songid

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"math"
	"strconv"
	"strings"
	"testing"
)

// testdata/synth_16000.shazamio-core.sig.b64 is the signature that
// shazamio-core 2.0.0's SignatureGenerator::make_signature_from_buffer
// (its algorithm.rs, signature_format.rs and hanning.rs compiled
// unchanged, against musl, x86-64) produced for synthMusic(12, 16000).

func TestSignatureMatchesShazamioCoreBytes(t *testing.T) {
	want, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(mustRead(t, "testdata/synth_16000.shazamio-core.sig.b64"))))
	if err != nil {
		t.Fatal(err)
	}
	got := Signature(synthMusic(12, 16000))
	if !bytes.Equal(got, want) {
		gp, _ := decodeSignature(got)
		wp, _ := decodeSignature(want)
		t.Fatalf("signature differs: %d bytes vs %d, %d peaks vs %d, %d peaks differ",
			len(got), len(want), countPeaks(gp), countPeaks(wp), peakDiff(gp, wp))
	}
	bands, err := decodeSignature(got)
	if err != nil {
		t.Fatal(err)
	}
	for b, p := range bands {
		if len(p) == 0 {
			t.Errorf("band %d has no peaks; the test signal should fill all four", b)
		}
	}
}

func TestHannTableMatchesShazamioCore(t *testing.T) {
	// Entries of HANNING_WINDOW_2048_MULTIPLIERS as printed in
	// shazamio-core's hanning.rs, including the six that a plain
	// float64-then-round computation gets wrong (623, 744, 799, ...).
	want := map[int]string{
		0: "0.0000023508", 1: "0.0000094032", 2: "0.000021157", 623: "0.668", 744: "0.82732",
		799: "0.88613", 1023: "1.0", 1024: "1.0", 1248: "0.88613", 1303: "0.82732", 1424: "0.668", 2047: "0.0000023508",
	}
	for i, s := range want {
		f, _ := strconv.ParseFloat(s, 32)
		if shzHann[i] != float32(f) {
			t.Errorf("hann[%d] = %v, want %s", i, shzHann[i], s)
		}
	}
	// Symmetric, as numpy's window is.
	for i := 0; i < shzN/2; i++ {
		if shzHann[i] != shzHann[shzN-1-i] {
			t.Fatalf("hann not symmetric at %d", i)
		}
	}
}

func TestSignatureHeader(t *testing.T) {
	pcm := synthMusic(12, 16000)
	sig := Signature(pcm)
	le := binary.LittleEndian
	if le.Uint32(sig) != 0xcafe2580 || le.Uint32(sig[12:]) != 0x94119c00 {
		t.Fatal("magic")
	}
	if le.Uint32(sig[28:])>>27 != 3 {
		t.Fatal("sample rate id")
	}
	if got := le.Uint32(sig[40:]); got != uint32(len(pcm))+3840 {
		t.Fatalf("samples field %d", got)
	}
	if le.Uint32(sig[44:]) != 0x7c0000 {
		t.Fatalf("fixed field %x", le.Uint32(sig[44:]))
	}
	if _, err := decodeSignature(sig); err != nil {
		t.Fatal(err) // checks sizes and CRC
	}
	if !bytes.Equal(sig, Signature(pcm)) {
		t.Fatal("not deterministic")
	}
}

func TestSignatureOfSilenceAndShortInput(t *testing.T) {
	for _, n := range []int{0, 100, 16000 * 12} {
		sig := Signature(make([]int16, n))
		if len(sig) != 56 {
			t.Errorf("%d silent samples: %d bytes, want the 56-byte empty signature", n, len(sig))
		}
		if _, err := decodeSignature(sig); err != nil {
			t.Error(err)
		}
	}
}

func TestPassOffsetEscape(t *testing.T) {
	// A gap of 255 or more passes is written as 0xff and an absolute
	// u32 pass number.
	var bands [4][]shzPeak
	bands[1] = []shzPeak{{pass: 3, magnitude: 100, bin: 2000}, {pass: 400, magnitude: 200, bin: 3000}}
	sig := shzEncode(&bands, 16000)
	got, err := decodeSignature(sig)
	if err != nil {
		t.Fatal(err)
	}
	if len(got[1]) != 2 || got[1][1] != bands[1][1] || got[1][0] != bands[1][0] {
		t.Fatalf("decoded %+v", got[1])
	}
	if !bytes.Contains(sig, []byte{0xff, 0x90, 0x01, 0, 0, 0}) {
		t.Fatal("no 0xff escape for pass 400")
	}
}

func TestRustCasts(t *testing.T) {
	inf := float32(math.Inf(1))
	nan := float32(math.NaN())
	if rustI32(nan) != 0 || rustI32(inf) != math.MaxInt32 || rustI32(-inf) != math.MinInt32 || rustI32(-2.7) != -2 {
		t.Fatal("rustI32")
	}
	if rustU16(-1) != 0 || rustU16(70000) != 65535 || rustU16(12.9) != 12 {
		t.Fatal("rustU16")
	}
}

func TestFFT32AgainstFloat64(t *testing.T) {
	x := make([]float32, shzN)
	for i := range x {
		x[i] = float32(math.Sin(float64(i)*0.37) * 1000 * float64(shzHann[i]))
	}
	got := make([]float32, shzBins)
	newFFT32(shzN).power(x, got)
	want := make([]float64, shzBins)
	newRealFFT(shzN).power(x, want)
	peak := 0.0
	for _, v := range want {
		peak = math.Max(peak, v)
	}
	for k := range got {
		if d := math.Abs(float64(got[k]) - want[k]); d > 1e-6*peak+1e-4*want[k] {
			t.Fatalf("bin %d: %v vs %v", k, got[k], want[k])
		}
	}
}

func TestLogf32(t *testing.T) {
	for _, v := range []float32{1e-10, 0.015625, 0.5, 1, 1.0000001, 2, 3.14159, 1e6, 3.4e38} {
		want := math.Log(float64(v))
		got := float64(logf32(v))
		if math.Abs(got-want) > 2e-7*math.Max(1, math.Abs(want)) {
			t.Errorf("logf32(%v) = %v, want %v", v, got, want)
		}
	}
}

func TestTrig32(t *testing.T) {
	for x := float32(-1.6); x <= 1.6; x += 0.01 {
		if d := math.Abs(float64(cosf32(x)) - math.Cos(float64(x))); d > 1e-7 {
			t.Fatalf("cos(%v) off by %v", x, d)
		}
		if d := math.Abs(float64(sinf32(x)) - math.Sin(float64(x))); d > 1e-7 {
			t.Fatalf("sin(%v) off by %v", x, d)
		}
	}
}
