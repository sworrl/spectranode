package main

import (
	"context"
	"encoding/binary"
	"errors"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sworrl/spectranode/internal/dsp"
)

// Fixtures in testdata/decoders are real output of the pinned tools:
//   - dmr_1 / p25_1 / nxdn96_1: dsd-fme 587181f run as decodeVoiceDigital
//     runs it (-i x.wav -o null -J events) on the 48 kHz discriminator
//     recordings in github.com/szechyjs/dsd-samples (console capped at 6 kB);
//   - multimon_default.out: multimon-ng 1.6.1 on gen-ng POCSAG/FLEX/DTMF
//     signals plus Dire Wolf gen_packets AFSK1200 and EAS;
//   - atest_*.txt: Dire Wolf 1.8.1 atest on gen_packets WAVs.

func decFixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "decoders", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func dsdFixture(t *testing.T, base string) dsdRun {
	return dsdRun{events: strings.Split(decFixture(t, base+".events"), "\n"), stderr: decFixture(t, base+".err")}
}

func TestParseDSDRealDMR(t *testing.T) {
	calls, mode := parseDSD(dsdFixture(t, "dmr_1.auto"))
	if mode != "DMR" || len(calls) != 1 {
		t.Fatalf("mode %q calls %+v", mode, calls)
	}
	c := calls[0]
	if c.TG != "1" || c.Src != "1" || c.CC == nil || *c.CC != 0 || c.Slot != 1 || c.Type != "group" || c.Enc || c.Frames != 51 {
		t.Fatalf("%+v", c)
	}
}

func TestParseDSDRealP25(t *testing.T) {
	r := dsdFixture(t, "p25_1.auto")
	calls, mode := parseDSD(r)
	if mode != "P25P1" || len(calls) != 1 {
		t.Fatalf("mode %q calls %+v", mode, calls)
	}
	c := calls[0]
	if c.NAC != "293" || c.TG != "1" || c.Src != "1" || c.Enc || c.Frames != 26 {
		t.Fatalf("%+v", c)
	}
	if !voiceAllowed(mode, r.stderr, calls) {
		t.Fatal("IMBE (P25 Phase 1) voice should be kept")
	}
}

func TestParseDSDRealNXDN(t *testing.T) {
	calls, mode := parseDSD(dsdFixture(t, "nxdn96_1.fn"))
	if mode != "NXDN96" || len(calls) != 1 {
		t.Fatalf("mode %q calls %+v", mode, calls)
	}
	c := calls[0]
	if c.Src != "1203" || c.TG != "0" || c.RAN == nil || *c.RAN != 40 || c.Text != "WM 3" || c.Frames != 31 {
		t.Fatalf("%+v", c)
	}
	t.Setenv("DIGITAL_AMBE2_AUDIO", "")
	if voiceAllowed(mode, "", calls) {
		t.Fatal("AMBE+2 voice kept without DIGITAL_AMBE2_AUDIO=1")
	}
	t.Setenv("DIGITAL_AMBE2_AUDIO", "1")
	if !voiceAllowed(mode, "", calls) {
		t.Fatal("DIGITAL_AMBE2_AUDIO=1 should allow AMBE+2 voice")
	}
}

// Encrypted lines are built from dsd-fme's own format strings
// (src/dsd_events.c, src/p25p1_hdu.c, src/dmr_pi.c at 587181f): no
// encrypted sample recording was available to capture.
func TestParseDSDEncrypted(t *testing.T) {
	r := dsdRun{events: []string{
		"2026-10-24 17:00:01 P25p1 TGT: 00001234; SRC: 00654321; NAC: 3A1; ENC; ALG: 84; KID: 0042; Group; ",
		"2026-10-24 17:01:01 DMR TGT: 00009990; SRC: 03100001; CC: 01; ENC; ALG: 21; KID: 01; Group; ",
		"2026-10-24 17:02:01 DMR TGT: 00000002; SRC: 00000007; CC: 03; ENC; Private; ",
		"2026-10-24 17:03:01 NXDN TGT: 00000010; SRC: 00000020; RAN: 01; ENC; ALG: 1; KID: 00; Group; ",
		" Talker Alias: SECRET;",
	}}
	calls, _ := parseDSD(r)
	if len(calls) != 4 {
		t.Fatalf("%+v", calls)
	}
	want := []struct{ alg, name, key string }{
		{"0x84", "AES-256", "0x0042"},
		{"0x21", "RC4/ARC4 (Motorola Enhanced Privacy)", "0x01"},
		{"", "Basic Privacy or a vendor scrambler (no algorithm id sent)", ""},
		{"0x01", "NXDN scrambler", "0x00"},
	}
	for i, w := range want {
		c := calls[i]
		if !c.Enc || c.AlgID != w.alg || c.AlgName != w.name || c.KeyID != w.key {
			t.Errorf("%d: %+v", i, c)
		}
	}
	if calls[3].Text != "" {
		t.Error("kept an alias on an encrypted call")
	}
	if voiceAllowed("P25P1", "", calls[:1]) {
		t.Error("audio allowed for an encrypted call")
	}
}

func TestParseDSDStringModes(t *testing.T) {
	r := dsdRun{events: []string{
		"2026-10-24 17:00:01 DSTAR TGT: CQCQCQ   SRC: KD8ABC   ",
		"2026-10-24 17:00:02 M17 TGT: BROADCAST SRC: KD8ABC CAN: 00;",
		"2026-10-24 17:00:03 YSF TGT: ALL SRC: N0CALL ",
	}}
	calls, _ := parseDSD(r)
	if len(calls) != 3 || calls[0].TG != "CQCQCQ" || calls[0].Src != "KD8ABC" || calls[1].TG != "BROADCAST" || calls[2].Src != "N0CALL" {
		t.Fatalf("%+v", calls)
	}
	if voiceAllowed("YSF", "Sync: +YSF  V/D2 ", nil) && os.Getenv("DIGITAL_AMBE2_AUDIO") != "1" {
		t.Error("YSF DN (AMBE+2) voice allowed")
	}
	if !voiceAllowed("YSF", "Sync: +YSF  VWFR ", nil) || !voiceAllowed("DSTAR", "", nil) {
		t.Error("IMBE / D-STAR voice refused")
	}
}

func TestParseDSDNoSync(t *testing.T) {
	r := dsdRun{events: []string{"2026-10-24 16:57:42 DSD-FME Started and Event History Initialized; "}, stderr: "Audio In Device: x.wav\n\nEnd of x.wav\n"}
	if calls, mode := parseDSD(r); mode != "" || calls != nil {
		t.Fatalf("%q %+v", mode, calls)
	}
}

func TestParseMultimonReal(t *testing.T) {
	out := decFixture(t, "multimon_default.out")
	msgs := parseMultimon(out, 152_007_500) // a commercial paging channel
	kinds := map[string]DigiMsg{}
	for _, m := range msgs {
		kinds[m.Kind] = m
	}
	p := kinds["pocsag1200"]
	if p.Addr != "1234567" || p.Func != "3" || p.Len != len("KD8ABC net tonight 2000") || p.Text != "" || !p.Held {
		t.Fatalf("non-ham pager content must be withheld: %+v", p)
	}
	if f := kinds["flex"]; f.Addr != "1234567" || f.Func != "alphanumeric" || !f.Held || f.Text != "" {
		t.Fatalf("%+v", f)
	}
	if d := kinds["dtmf"]; d.Text != "123A456#" {
		t.Fatalf("%+v", d)
	}
	if e := kinds["eas"]; !strings.HasPrefix(e.Text, "-WXR-RWT-033019") {
		t.Fatalf("%+v", e)
	}
	if a := kinds["aprs"]; a.Addr != "N0CALL>APRS" || a.Lat == nil || math.Abs(*a.Lat-40.44067) > 1e-4 || math.Abs(*a.Lon+79.9958) > 1e-4 {
		t.Fatalf("%+v", a)
	}
	// The same message on a ham band (DAPNET is on 439.9875 MHz) is kept.
	for _, m := range parseMultimon(out, 439_987_500) {
		if m.Kind == "pocsag1200" && (m.Text != "KD8ABC net tonight 2000" || m.Held) {
			t.Fatalf("ham pager text: %+v", m)
		}
		if m.Kind == "pocsag512" && m.Text != "12345" {
			t.Fatalf("%+v", m)
		}
	}
	if z := parseMultimon(decFixture(t, "multimon_zvei.out"), 0); len(z) != 1 || z[0].Kind != "zvei1" || z[0].Addr != "12345" {
		t.Fatalf("%+v", z)
	}
}

func TestParseAtestReal(t *testing.T) {
	msgs := parseAtest(decFixture(t, "atest_aprs.txt"))
	if len(msgs) != 2 {
		t.Fatalf("%+v", msgs)
	}
	m := msgs[0]
	if m.Kind != "aprs" || m.Addr != "KD8ABC-9>APDW18,WIDE1-1,WIDE2-1" || m.Text != "!4026.44N/07959.75W>Mobile 146.52" || m.Lat == nil || *m.Lat != 40.44067 || *m.Lon != -79.99583 {
		t.Fatalf("%+v lat %v lon %v", m, deref(m.Lat), deref(m.Lon))
	}
	if n := parseAtest(decFixture(t, "atest_noisy.txt")); len(n) != 14 || n[0].Kind != "ax25" || n[0].Addr != "WB2OSZ-15>TEST" {
		t.Fatalf("%d %+v", len(n), n)
	}
	both := mergeMsgs(msgs, parseMultimon(decFixture(t, "multimon_default.out"), 144_390_000))
	aprs := 0
	for _, x := range both {
		if x.Kind == "aprs" {
			aprs++
		}
	}
	if aprs != 2 {
		t.Fatalf("duplicates across tools not merged: %d", aprs)
	}
}

func deref(p *float64) float64 {
	if p == nil {
		return math.NaN()
	}
	return *p
}

func TestHamBand(t *testing.T) {
	for f, want := range map[int64]bool{144_390_000: true, 439_987_500: true, 146_520_000: true, 152_007_500: false, 929_612_500: false, 462_562_500: false, 927_000_000: true} {
		if hamBand(f) != want {
			t.Errorf("%d: %v", f, !want)
		}
	}
}

func TestTo22050(t *testing.T) {
	x := make([]float32, discRate) // 1 s of 1 kHz
	for i := range x {
		x[i] = float32(0.8 * math.Sin(2*math.Pi*1000*float64(i)/discRate))
	}
	y := to22050(x)
	if n := len(y); n < 22000 || n > 22100 {
		t.Fatalf("length %d", n)
	}
	cross := 0
	for i := 2000; i < len(y)-2000; i++ {
		if y[i-1] < 0 && y[i] >= 0 {
			cross++
		}
	}
	if hz := float64(cross) / (float64(len(y)-4000) / 22050); math.Abs(hz-1000) > 5 {
		t.Fatalf("tone at %.1f Hz", hz)
	}
}

func TestMissingBinary(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	if _, _, _, _, err := decodeVoiceDigital(context.Background(), nil, 0, t.TempDir(), "x", ""); !errors.Is(err, exec.ErrNotFound) {
		t.Fatal(err)
	}
	if _, _, err := decodeMultimon(context.Background(), nil, 0, nil); !errors.Is(err, exec.ErrNotFound) {
		t.Fatal(err)
	}
	if _, _, err := decodeAX25(context.Background(), nil, 0, t.TempDir(), "x"); !errors.Is(err, exec.ErrNotFound) {
		t.Fatal(err)
	}
}

// TestDecodersEndToEnd runs the real tools (inside the scanner image) on
// recordings in DECODER_E2E_DIR: dsd-samples' 48 kHz raw files and
// gen_packets / gen-ng output. Skipped unless the directory is given.
func TestDecodersEndToEnd(t *testing.T) {
	dir := os.Getenv("DECODER_E2E_DIR")
	if dir == "" {
		t.Skip("DECODER_E2E_DIR not set")
	}
	read16 := func(name string, skip int) []float32 {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		b = b[skip:]
		x := make([]float32, len(b)/2)
		for i := range x {
			x[i] = float32(int16(binary.LittleEndian.Uint16(b[2*i:]))) / 32768 * 2 // undo writeWAV16's 0.5
		}
		return x
	}
	out := t.TempDir()
	ctx := context.Background()
	for _, c := range []struct{ file, hint, mode string }{
		{"dmr_1_48000.raw", "", "DMR"}, {"p25_1_48000.raw", "", "P25P1"}, {"nxdn96_1_48000.raw", "4800", "NXDN96"},
	} {
		calls, mode, voice, tool, err := decodeVoiceDigital(ctx, read16(c.file, 0), 446_000_000, out, strings.TrimSuffix(c.file, ".raw"), c.hint)
		t.Logf("%s: mode %s calls %+v voice %q (%s)", c.file, mode, calls, voice, tool)
		if err != nil || mode != c.mode || len(calls) == 0 {
			t.Errorf("%s: %v mode %q", c.file, err, mode)
		}
		if (voice != "") != (c.mode == "P25P1" || os.Getenv("DIGITAL_AMBE2_AUDIO") == "1") {
			t.Errorf("%s: voice %q against the vocoder policy", c.file, voice)
		}
	}
	msgs, tool, err := decodeAX25(ctx, read16("aprs48.wav", 44), 144_390_000, out, "aprs")
	t.Logf("atest: %+v (%s)", msgs, tool)
	if err != nil || len(msgs) != 2 || msgs[0].Lat == nil {
		t.Errorf("atest: %v %d", err, len(msgs))
	}
	msgs, tool, err = decodeMultimon(ctx, read16("aprs48.wav", 44), 144_390_000, nil)
	t.Logf("multimon: %+v (%s)", msgs, tool)
	if err != nil || len(msgs) != 2 || msgs[0].Kind != "aprs" {
		t.Errorf("multimon afsk: %v %+v", err, msgs)
	}
	// gen-ng writes 22 050 Hz: bring it up to 48 k, then decodeMultimon
	// takes it back down, so both resampling directions are exercised.
	for _, f := range []string{"p512.raw", "p1200.raw", "p2400.raw", "flex.raw", "dtmf.raw"} {
		lo := read16(f, 0)
		r := dsp.NewResampler(320, 147, 10_000, 22_050, 16)
		in := make([]complex64, len(lo))
		for i, v := range lo {
			in[i] = complex(v, 0)
		}
		up := r.Process(append(in, make([]complex64, 22_050)...), nil)
		x := make([]float32, len(up))
		for i, v := range up {
			x[i] = real(v)
		}
		msgs, _, err = decodeMultimon(ctx, x, 439_987_500, nil)
		t.Logf("multimon %s: %+v", f, msgs)
		if err != nil || len(msgs) == 0 || (msgs[0].Text == "" && msgs[0].Kind != "flex") {
			t.Errorf("%s: %v %+v", f, err, msgs)
		}
	}
}
