package main

// Upstream digital decoders, run as unmodified subprocesses on audio the
// scanner already demodulated (docker/scanner/Dockerfile builds them):
//
//	dsd-fme      DMR, P25 Phase 1/2, NXDN, dPMR, YSF, D-STAR, M17 metadata
//	             (and vocoder audio, see the policy below)
//	multimon-ng  POCSAG 512/1200/2400, FLEX, EAS/SAME, DTMF, AFSK1200, selcall
//	atest        Dire Wolf's file decoder for AFSK1200 AX.25 / APRS
//
// Every function takes flat FM discriminator output at 48 kHz (1.0 = 5 kHz
// deviation, no de-emphasis, no DC block) and returns the contract types
// in digitaltypes.go. A missing binary returns an error wrapping
// exec.ErrNotFound, so the scanner keeps running outside its container.
//
// Nothing is ever decrypted: no key options are passed to dsd-fme, and an
// encrypted call is reported (algorithm and key id) with no audio kept.
//
// Vocoder policy. mbelib implements three DVSI codecs. The IMBE patents
// (P25 Phase 1, YSF VW full rate) and the original AMBE ones used by
// D-STAR (e.g. US 6,199,037, expired 2017-12-04) have run out; the AMBE+2
// half-rate vocoder (DMR, NXDN, dPMR, YSF DN, P25 Phase 2) is still covered
// by US 8,359,197, adjusted expiry 2028-05-20. So decoded voice is kept
// for IMBE and D-STAR only; AMBE+2 modes are metadata only unless
// DIGITAL_AMBE2_AUDIO=1. dsd-fme has no switch that skips synthesis
// (-o null and -V 0 only stop playback), so the metadata pass runs with no
// audio output at all and a second pass with -w is made only when the
// policy allows the audio. M17 uses Codec2, which this build doesn't link.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/sworrl/spectranode/internal/dsp"
)

// Versions of the pinned builds (keep in step with docker/scanner/Dockerfile).
const (
	dsdfmeVersion   = "dsd-fme 587181f (mbelib 1.3.4 ambe_tones)"
	direwolfVersion = "direwolf atest 1.8.1"
	multimonDefault = "multimon-ng 1.6.1"
	discRate        = 48_000
	decodeTimeout   = 2 * time.Minute
)

func toolPath(name string) (string, error) {
	p, err := exec.LookPath(name)
	if err != nil {
		return "", fmt.Errorf("%s: %w", name, exec.ErrNotFound)
	}
	return p, nil
}

// writeWAV16 saves mono 16-bit PCM, scaling v by gain and clipping.
func writeWAV16(path string, rate int, x []float32, gain float64) error {
	b := make([]byte, 44+2*len(x))
	copy(b, "RIFF")
	binary.LittleEndian.PutUint32(b[4:], uint32(36+2*len(x)))
	copy(b[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(b[16:], 16)
	binary.LittleEndian.PutUint16(b[20:], 1)
	binary.LittleEndian.PutUint16(b[22:], 1)
	binary.LittleEndian.PutUint32(b[24:], uint32(rate))
	binary.LittleEndian.PutUint32(b[28:], uint32(2*rate))
	binary.LittleEndian.PutUint16(b[32:], 2)
	binary.LittleEndian.PutUint16(b[34:], 16)
	copy(b[36:], "data")
	binary.LittleEndian.PutUint32(b[40:], uint32(2*len(x)))
	for i, v := range x {
		binary.LittleEndian.PutUint16(b[44+2*i:], uint16(pcm16(float64(v)*gain)))
	}
	return os.WriteFile(path, b, 0o644)
}

func pcm16(v float64) int16 {
	v = math.Max(-1, math.Min(1, v))
	return int16(math.Round(v * 32767))
}

// hamBand: US amateur allocations the receiver covers (MHz).
func hamBand(f int64) bool {
	mhz := float64(f) / 1e6
	for _, b := range [][2]float64{{28, 29.7}, {50, 54}, {144, 148}, {222, 225}, {420, 450}, {902, 928}, {1240, 1300}} {
		if mhz >= b[0] && mhz <= b[1] {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------- dsd-fme

// Algorithm ids as dsd-fme reports them. DMR values are dsd-fme's
// normalised ones (it maps Motorola's PI header ALG to 0x2X); P25 are
// TIA-102 ALGIDs; NXDN is the cipher type, printed in decimal.
var dmrAlgs = map[int]string{
	0x21: "RC4/ARC4 (Motorola Enhanced Privacy)",
	0x22: "DES",
	0x24: "AES-128",
	0x25: "AES-256",
	0x26: "Caltta Basic Privacy",
}

var p25Algs = map[int]string{
	0x80: "clear",
	0x81: "DES-OFB",
	0x83: "Triple DES",
	0x84: "AES-256",
	0x85: "AES-128 (ECB)",
	0x89: "AES-128",
	0x9F: "Motorola DES-XL",
	0xA0: "Motorola DVI-XL",
	0xA1: "Motorola DVP-XL",
	0xAA: "Motorola ADP (RC4, 40-bit)",
}

var nxdnAlgs = map[int]string{1: "NXDN scrambler", 2: "DES", 3: "AES-256"}

func algName(mode string, id int) string {
	var m map[int]string
	switch {
	case strings.HasPrefix(mode, "DMR"):
		m = dmrAlgs
	case strings.HasPrefix(mode, "P25"):
		m = p25Algs
	case strings.HasPrefix(mode, "NXDN"):
		m = nxdnAlgs
	}
	if n, ok := m[id]; ok {
		return n
	}
	return fmt.Sprintf("unknown algorithm %d", id)
}

// dsdRun is one dsd-fme invocation.
type dsdRun struct {
	events []string
	stderr string
}

func runDSD(ctx context.Context, bin, wav, dir string, args ...string) (dsdRun, error) {
	ev, err := os.CreateTemp(dir, "dsd-events-*.txt")
	if err != nil {
		return dsdRun{}, err
	}
	evPath := ev.Name()
	ev.Close()
	defer os.Remove(evPath)
	ctx, cancel := context.WithTimeout(ctx, decodeTimeout)
	defer cancel()
	full := append([]string{"-i", wav, "-o", "null", "-J", evPath}, args...)
	cmd := exec.CommandContext(ctx, bin, full...)
	cmd.Dir = dir
	var se bytes.Buffer
	cmd.Stderr, cmd.Stdout = &se, &se
	runErr := cmd.Run()
	b, _ := os.ReadFile(evPath)
	r := dsdRun{stderr: se.String()}
	for _, l := range strings.Split(string(b), "\n") {
		r.events = append(r.events, strings.TrimRight(l, "\r"))
	}
	if ctx.Err() != nil {
		return r, ctx.Err()
	}
	if runErr != nil && !strings.Contains(r.stderr, "Exiting") {
		return r, fmt.Errorf("dsd-fme: %v", runErr)
	}
	return r, nil
}

// dsdAttempts are the decoder selections tried for a classifier hint: the
// default auto-detects DMR, P25, YSF and D-STAR; NXDN, dPMR and M17 have
// to be asked for, and NXDN / dPMR may be inverted.
func dsdAttempts(hint string) [][]string {
	auto := []string{}
	switch strings.ToLower(hint) {
	case "nxdn96":
		return [][]string{{"-fn"}, {"-fn", "-xn"}}
	case "nxdn48":
		return [][]string{{"-fi"}, {"-fi", "-xn"}}
	case "dpmr":
		return [][]string{{"-fm"}, {"-fm", "-xd"}}
	case "m17":
		return [][]string{{"-fz"}}
	case "2400": // 4FSK at 2400 sym/s: NXDN48 or dPMR
		return [][]string{{"-fi"}, {"-fm"}, {"-fi", "-xn"}, {"-fm", "-xd"}}
	case "4800": // 4FSK/GMSK at 4800: DMR, P25, YSF, D-STAR, NXDN96, M17
		return [][]string{auto, {"-fn"}, {"-fz"}, {"-fs", "-xr"}}
	case "dmr":
		return [][]string{auto, {"-fs", "-xr"}}
	default:
		return [][]string{auto}
	}
}

// decodeVoiceDigital runs dsd-fme over discriminator audio (48 kHz) and
// returns the calls it decoded, the mode it synced to ("" = no sync), the
// path of the decoded voice WAV when the vocoder policy allows keeping it
// (dir/id-voice.wav), and the decoder's name and version. hint narrows the
// modes tried: "", "4800", "2400", "dmr", "nxdn96", "nxdn48", "dpmr", "m17".
func decodeVoiceDigital(ctx context.Context, disc []float32, freqHz int64, dir, id, hint string) (calls []DigiCall, mode, voiceWav, tool string, err error) {
	tool = dsdfmeVersion
	bin, err := toolPath("dsd-fme")
	if err != nil {
		return nil, "", "", tool, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, "", "", tool, err
	}
	wav := filepath.Join(dir, id+"-disc48k.wav")
	if err := writeWAV16(wav, discRate, disc, 0.5); err != nil {
		return nil, "", "", tool, err
	}
	defer os.Remove(wav)
	var run dsdRun
	var args []string
	// Stop at the first selection that yields calls. A bare sync with no
	// calls (auto mode can sync on an NXDN signal as "YSF" and decode
	// nothing) is kept only as a fallback.
	for _, a := range dsdAttempts(hint) {
		r, rerr := runDSD(ctx, bin, wav, dir, a...)
		if rerr != nil {
			return nil, "", "", tool, rerr
		}
		c, m := parseDSD(r)
		if m != "" && len(c) > 0 {
			calls, mode, run, args = c, m, r, a
			break
		}
		if m != "" && mode == "" {
			mode, run, args = m, r, a
		}
	}
	if mode == "" {
		return nil, "", "", tool, nil
	}
	if voiceAllowed(mode, run.stderr, calls) {
		out := filepath.Join(dir, id+"-voice.wav")
		if _, rerr := runDSD(ctx, bin, wav, dir, append(append([]string{}, args...), "-w", out)...); rerr == nil {
			if fi, serr := os.Stat(out); serr == nil && fi.Size() > 44+1600 {
				voiceWav = out
			} else {
				os.Remove(out)
			}
		}
	}
	return calls, mode, voiceWav, tool, nil
}

// voiceAllowed applies the vocoder policy: never for encrypted calls;
// IMBE (P25 Phase 1, YSF VW full rate) and D-STAR AMBE always; AMBE+2
// modes only with DIGITAL_AMBE2_AUDIO=1.
func voiceAllowed(mode, stderr string, calls []DigiCall) bool {
	for _, c := range calls {
		if c.Enc {
			return false
		}
	}
	switch mode {
	case "P25P1", "DSTAR":
		return true
	case "YSF":
		if strings.Contains(stderr, "VWFR") && !strings.Contains(stderr, "V/D1") && !strings.Contains(stderr, "V/D2") {
			return true
		}
	case "M17":
		return false // Codec2 not linked in this build
	}
	return os.Getenv("DIGITAL_AMBE2_AUDIO") == "1"
}

var (
	reEvent   = regexp.MustCompile(`^\d{4}-\d\d-\d\d \d\d:\d\d:\d\d (P25p1|P25p2|DMR|NXDN|dPMR|YSF|DSTAR|M17|X2TDMA VOICE|X2TDMA DATA|EDACS/PV|DIGITAL) (.*)$`)
	reField   = regexp.MustCompile(`\b(TGT|SRC|CC|NAC|RAN|ALG|KID|CAN|SYS): ([^;]*);`)
	reStrPair = regexp.MustCompile(`TGT: (.*?) SRC: (.*?)\s*(?:CAN: (\d+);)?\s*$`)
	reAlias   = regexp.MustCompile(`^\s*Talker Alias: (.*?);?\s*$`)
	reDMRSlot = regexp.MustCompile(`SLOT (\d) TGT=(\d+) SRC=(\d+)`)
	reP25Id   = regexp.MustCompile(`Group (\d+) Source (\d+)`)
	reNXDNId  = regexp.MustCompile(`Src=(\d+) - Dst/TG=(\d+)`)
	reP25Alg  = regexp.MustCompile(`ALG ID: 0x([0-9A-Fa-f]{2}) KEY ID: 0x([0-9A-Fa-f]{4})`)
	reDMRPI   = regexp.MustCompile(`DMR PI H- ALG ID: ([0-9A-Fa-f]{2}); KEY ID: ([0-9A-Fa-f]{2});`)
	reSync    = regexp.MustCompile(`Sync: [+-]?(P25p1|P25p2|DMR|NXDN48|NXDN96|NXDN|dPMR|YSF|DSTAR|D-STAR|M17|X2-TDMA|EDACS)`)
)

func modeName(sys, stderr string) string {
	switch sys {
	case "P25p1":
		return "P25P1"
	case "P25p2":
		return "P25P2"
	case "NXDN", "NXDN48", "NXDN96":
		if strings.Contains(stderr, "NXDN48") {
			return "NXDN48"
		}
		return "NXDN96"
	case "DSTAR", "D-STAR":
		return "DSTAR"
	case "X2TDMA VOICE", "X2TDMA DATA", "X2-TDMA":
		return "X2TDMA"
	case "EDACS/PV", "EDACS":
		return "EDACS"
	}
	return sys
}

func trimID(s string) string {
	s = strings.TrimSpace(s)
	if s == "" || strings.Trim(s, "0123456789") != "" {
		return s // not a zero-padded number (a callsign, a hex id)
	}
	if t := strings.TrimLeft(s, "0"); t != "" {
		return t
	}
	return "0"
}

// parseDSD turns one run's event log and console into calls, merging
// repeated events of the same call. The mode is "" when nothing synced.
func parseDSD(r dsdRun) ([]DigiCall, string) {
	type key struct{ mode, tg, src string }
	byKey := map[key]*DigiCall{}
	var order []key
	var last *DigiCall
	mode := ""
	for _, l := range r.events {
		if m := reAlias.FindStringSubmatch(l); m != nil && last != nil {
			last.Text = strings.TrimSpace(m[1])
			continue
		}
		m := reEvent.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		md, rest := modeName(m[1], r.stderr), m[2]
		if md == "DIGITAL" {
			continue
		}
		mode = md
		c := DigiCall{Mode: md}
		fields := map[string]string{}
		for _, f := range reField.FindAllStringSubmatch(rest, -1) {
			fields[f[1]] = strings.TrimSpace(f[2])
		}
		switch md {
		case "YSF", "DSTAR", "M17":
			if p := reStrPair.FindStringSubmatch(rest); p != nil {
				c.TG, c.Src = strings.TrimSpace(p[1]), strings.TrimSpace(p[2])
			}
		case "dPMR":
			c.TG, c.Src = trimID(fields["TGT"]), trimID(fields["SRC"])
		default:
			c.TG, c.Src = trimID(fields["TGT"]), trimID(fields["SRC"])
		}
		if v, ok := fields["CC"]; ok {
			if n, err := strconv.Atoi(v); err == nil {
				c.CC = &n
			}
		}
		if v, ok := fields["RAN"]; ok {
			if n, err := strconv.Atoi(v); err == nil {
				c.RAN = &n
			}
		}
		if v, ok := fields["NAC"]; ok {
			c.NAC = strings.ToUpper(v)
		}
		switch {
		case strings.Contains(rest, "Private;"):
			c.Type = "private"
		case strings.Contains(rest, "Group;"):
			c.Type = "group"
		}
		if strings.Contains(rest, "Emergency;") {
			c.Type = strings.TrimSpace(c.Type + " emergency")
		}
		c.Enc = strings.Contains(rest, "ENC;") || strings.Contains(rest, "Scrambler Enc;")
		if a, ok := fields["ALG"]; ok {
			base := 16
			if strings.HasPrefix(md, "NXDN") {
				base = 10
			}
			if n, err := strconv.ParseInt(a, base, 32); err == nil && n != 0 && n != 0x80 {
				c.Enc = true
				c.AlgID = fmt.Sprintf("0x%02X", n)
				c.AlgName = algName(md, int(n))
			}
		}
		if k, ok := fields["KID"]; ok && c.Enc {
			c.KeyID = "0x" + strings.ToUpper(k)
		}
		if c.Enc && c.AlgID == "" {
			switch {
			case md == "DMR":
				c.AlgName = "Basic Privacy or a vendor scrambler (no algorithm id sent)"
			case md == "dPMR":
				c.AlgName = "dPMR scrambler"
			}
		}
		k := key{md, c.TG, c.Src}
		if p := byKey[k]; p != nil {
			p.Frames++
			if c.Enc && !p.Enc {
				p.Enc, p.AlgID, p.AlgName, p.KeyID = true, c.AlgID, c.AlgName, c.KeyID
			}
			last = p
			continue
		}
		c.Frames = 1
		cp := c
		byKey[k] = &cp
		order = append(order, k)
		last = &cp
	}
	if mode == "" {
		if m := reSync.FindStringSubmatch(r.stderr); m != nil {
			mode = modeName(m[1], r.stderr)
		} else {
			return nil, ""
		}
	}
	// The console has one identity line per voice frame or superframe:
	// count those (and pick up DMR slots and P25 / DMR encryption headers
	// the event log can miss on a late entry).
	frames := map[[2]string]int{}
	slots := map[[2]string]int{}
	sc := bufio.NewScanner(strings.NewReader(r.stderr))
	sc.Buffer(make([]byte, 1<<16), 1<<20)
	var p25Alg, p25Key, dmrAlg, dmrKey string
	for sc.Scan() {
		l := sc.Text()
		if m := reDMRSlot.FindStringSubmatch(l); m != nil {
			k := [2]string{m[2], m[3]}
			frames[k]++
			slots[k], _ = strconv.Atoi(m[1])
		} else if m := reP25Id.FindStringSubmatch(l); m != nil {
			frames[[2]string{m[1], m[2]}]++
		} else if m := reNXDNId.FindStringSubmatch(l); m != nil {
			frames[[2]string{m[2], m[1]}]++
		}
		if m := reP25Alg.FindStringSubmatch(l); m != nil && !strings.EqualFold(m[1], "80") && m[1] != "00" {
			p25Alg, p25Key = m[1], m[2]
		}
		if m := reDMRPI.FindStringSubmatch(l); m != nil {
			dmrAlg, dmrKey = m[1], m[2]
		}
	}
	out := make([]DigiCall, 0, len(order))
	for _, k := range order {
		c := *byKey[k]
		if n := frames[[2]string{c.TG, c.Src}]; n > 0 {
			c.Frames = n
		}
		if s := slots[[2]string{c.TG, c.Src}]; s > 0 {
			c.Slot = s
		}
		if !c.Enc && c.Mode == "P25P1" && p25Alg != "" {
			n, _ := strconv.ParseInt(p25Alg, 16, 32)
			c.Enc, c.AlgID, c.AlgName, c.KeyID = true, fmt.Sprintf("0x%02X", n), algName(c.Mode, int(n)), "0x"+strings.ToUpper(p25Key)
		}
		if c.Mode == "DMR" && dmrAlg != "" && c.AlgID == "" && c.Enc {
			n, _ := strconv.ParseInt(dmrAlg, 16, 32)
			c.AlgID, c.AlgName, c.KeyID = fmt.Sprintf("0x%02X", n), algName(c.Mode, int(n|0x20)), "0x"+strings.ToUpper(dmrKey)
		}
		if c.Enc {
			c.Text = "" // an alias or message on an encrypted call is not ours to keep
		}
		out = append(out, c)
	}
	return out, mode
}

// ---------------------------------------------------------------- multimon-ng

// to22050 resamples 48 kHz discriminator audio to multimon-ng's 22 050 Hz
// (147/320) with the polyphase resampler.
func to22050(disc []float32) []float32 {
	r := dsp.NewResampler(147, 320, 9_500, discRate, 16)
	in := make([]complex64, len(disc))
	for i, v := range disc {
		in[i] = complex(v, 0)
	}
	out := r.Process(in, make([]complex64, 0, len(disc)*147/320+16))
	y := make([]float32, len(out))
	for i, v := range out {
		y[i] = real(v)
	}
	return y
}

var defaultMultimon = []string{"POCSAG512", "POCSAG1200", "POCSAG2400", "FLEX", "EAS", "DTMF", "AFSK1200"}

// decodeMultimon feeds discriminator audio (48 kHz) to multimon-ng with the
// given demodulators (nil: pagers, EAS, DTMF and AFSK1200) and parses what
// it prints. Pager content is kept only on amateur bands; elsewhere the
// capcode, function and length are kept and the text is withheld.
func decodeMultimon(ctx context.Context, disc []float32, freqHz int64, modes []string) ([]DigiMsg, string, error) {
	bin, err := toolPath("multimon-ng")
	if err != nil {
		return nil, multimonDefault, err
	}
	if len(modes) == 0 {
		modes = defaultMultimon
	}
	a := to22050(disc)
	raw := make([]byte, 2*len(a))
	for i, v := range a {
		binary.LittleEndian.PutUint16(raw[2*i:], uint16(pcm16(float64(v)*0.5)))
	}
	// Two runs: in 1.6.1 both -A (APRS/TNC2 output) and -u (prune unlikely
	// POCSAG) make POCSAG2400 miss messages, so AFSK gets its own run.
	var afsk, rest []string
	for _, m := range modes {
		if strings.HasPrefix(m, "AFSK") {
			afsk = append(afsk, m)
		} else {
			rest = append(rest, m)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, decodeTimeout)
	defer cancel()
	tool := multimonDefault
	var out strings.Builder
	for _, set := range [][]string{rest, afsk} {
		if len(set) == 0 {
			continue
		}
		args := []string{"-t", "raw", "--json", "-e"}
		if len(afsk) > 0 && set[0] == afsk[0] {
			args = []string{"-t", "raw", "-A"}
		}
		for _, m := range set {
			args = append(args, "-a", m)
		}
		cmd := exec.CommandContext(ctx, bin, append(args, "-")...)
		cmd.Stdin = bytes.NewReader(raw)
		var so, se bytes.Buffer
		cmd.Stdout, cmd.Stderr = &so, &se
		runErr := cmd.Run()
		if m := reMultimonVer.FindStringSubmatch(se.String()); m != nil {
			tool = "multimon-ng " + m[1]
		}
		if ctx.Err() != nil {
			return nil, tool, ctx.Err()
		}
		if runErr != nil {
			return nil, tool, fmt.Errorf("multimon-ng: %v: %s", runErr, strings.TrimSpace(lastLine(se.String())))
		}
		out.WriteString(so.String())
	}
	return parseMultimon(out.String(), freqHz), tool, nil
}

var reMultimonVer = regexp.MustCompile(`multimon-ng (\d+\.\d+(?:\.\d+)?)`)

func lastLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		return s[i+1:]
	}
	return s
}

var reCtrl = regexp.MustCompile(`<(NUL|SOH|STX|ETX|EOT|ENQ|ACK|BEL|BS|HT|LF|VT|FF|CR|SO|SI|DLE|DC[1-4]|NAK|SYN|ETB|CAN|EM|SUB|ESC|FS|GS|RS|US|DEL)>`)

func cleanPagerText(s string) string {
	return strings.TrimSpace(reCtrl.ReplaceAllString(s, ""))
}

// pagerMsg applies the content policy (ECPA, 18 USC 2510(16)(D): display
// pager traffic is protected; amateur paging such as DAPNET is not).
func pagerMsg(kind, addr, fn, text string, freqHz int64) DigiMsg {
	text = cleanPagerText(text)
	m := DigiMsg{Kind: kind, Addr: addr, Func: fn, Len: len([]rune(text))}
	if text == "" {
		return m
	}
	if hamBand(freqHz) {
		m.Text = text
	} else {
		m.Held = true
	}
	return m
}

// parseMultimon reads multimon-ng's output (JSON lines for POCSAG, FLEX,
// EAS, DTMF; TNC2 "APRS:" lines with -A; plain lines for the rest).
func parseMultimon(out string, freqHz int64) []DigiMsg {
	var msgs []DigiMsg
	var dtmf, sel strings.Builder
	selKind := ""
	flushSel := func() {
		if sel.Len() > 0 {
			msgs = append(msgs, DigiMsg{Kind: selKind, Addr: sel.String(), Len: sel.Len()})
			sel.Reset()
		}
	}
	for _, l := range strings.Split(out, "\n") {
		l = strings.TrimRight(l, "\r ")
		if l == "" || strings.HasPrefix(l, "Enabled demodulators") {
			continue
		}
		if strings.HasPrefix(l, "{") {
			var j map[string]any
			if json.Unmarshal([]byte(l), &j) != nil {
				continue
			}
			name, _ := j["demod_name"].(string)
			str := func(k string) string {
				switch v := j[k].(type) {
				case string:
					return v
				case float64:
					return strconv.FormatInt(int64(v), 10)
				}
				return ""
			}
			switch {
			case strings.HasPrefix(name, "POCSAG"):
				text := str("alpha")
				if text == "" {
					text = str("numeric")
				}
				msgs = append(msgs, pagerMsg(strings.ToLower(name), str("address"), str("function"), text, freqHz))
			case strings.HasPrefix(name, "flex"):
				fn := strings.TrimPrefix(name, "flex_")
				msgs = append(msgs, pagerMsg("flex", str("capcode"), fn, str("message"), freqHz))
			case name == "DTMF":
				dtmf.WriteString(str("digit"))
			case name == "EAS":
				if h := str("last_message"); h != "" {
					msgs = append(msgs, DigiMsg{Kind: "eas", Addr: str("header_begin"), Text: h, Len: len(h)})
				}
			}
			continue
		}
		switch {
		case strings.HasPrefix(l, "APRS: "):
			msgs = append(msgs, ax25Msg(strings.TrimPrefix(l, "APRS: ")))
		case strings.HasPrefix(l, "ZVEI") || strings.HasPrefix(l, "EIA") || strings.HasPrefix(l, "CCIR") || strings.HasPrefix(l, "EEA") || strings.HasPrefix(l, "DZVEI") || strings.HasPrefix(l, "PZVEI"):
			if i := strings.Index(l, ": "); i > 0 {
				if k := strings.ToLower(l[:i]); selKind != k {
					flushSel()
					selKind = k
				}
				sel.WriteString(strings.TrimSpace(l[i+2:]))
			}
		case strings.HasPrefix(l, "MORSE_CW: "):
			t := strings.TrimSpace(strings.TrimPrefix(l, "MORSE_CW: "))
			if t != "" {
				msgs = append(msgs, DigiMsg{Kind: "cw", Text: t, Len: len(t)})
			}
		}
	}
	flushSel()
	if dtmf.Len() > 0 {
		msgs = append(msgs, DigiMsg{Kind: "dtmf", Text: dtmf.String(), Len: dtmf.Len()})
	}
	return msgs
}

// ---------------------------------------------------------------- AX.25 / APRS

var (
	reANSI    = regexp.MustCompile(`\x1b\[[0-9;]*[A-Za-z]`)
	reAtest   = regexp.MustCompile(`^\[\d+(?:\.\d+)?\] (\S+>\S*?:.*)$`)
	reAPRSPos = regexp.MustCompile(`^[!=/@*](?:\d{6}[hz/])?(\d{2})(\d{2}\.\d{2})([NS]).(\d{3})(\d{2}\.\d{2})([EW])`)
)

// decodeAX25 runs Dire Wolf's atest over discriminator audio (48 kHz) and
// returns the AX.25 frames it decoded, with APRS positions parsed.
func decodeAX25(ctx context.Context, disc []float32, freqHz int64, dir, id string) ([]DigiMsg, string, error) {
	bin, err := toolPath("atest")
	if err != nil {
		return nil, direwolfVersion, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, direwolfVersion, err
	}
	wav := filepath.Join(dir, id+"-afsk48k.wav")
	if err := writeWAV16(wav, discRate, disc, 0.5); err != nil {
		return nil, direwolfVersion, err
	}
	defer os.Remove(wav)
	ctx, cancel := context.WithTimeout(ctx, decodeTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "-B", "1200", "-F", "1", wav)
	out, runErr := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return nil, direwolfVersion, ctx.Err()
	}
	msgs := parseAtest(string(out))
	if runErr != nil && len(msgs) == 0 && !strings.Contains(string(out), "packets decoded") {
		return nil, direwolfVersion, fmt.Errorf("atest: %v: %s", runErr, lastLine(reANSI.ReplaceAllString(string(out), "")))
	}
	return msgs, direwolfVersion, nil
}

// parseAtest picks the "[0] SRC>DST,PATH:info" lines out of atest output.
func parseAtest(out string) []DigiMsg {
	var msgs []DigiMsg
	for _, l := range strings.Split(reANSI.ReplaceAllString(out, ""), "\n") {
		l = strings.TrimRight(l, "\r ")
		if m := reAtest.FindStringSubmatch(l); m != nil {
			msgs = append(msgs, ax25Msg(m[1]))
		}
	}
	return msgs
}

// ax25Msg splits a TNC2 monitor line into address and info, and parses an
// uncompressed APRS position when there is one. Amateur packet is in the
// clear by rule (47 CFR 97.113), so the text is kept.
func ax25Msg(tnc2 string) DigiMsg {
	tnc2 = strings.ReplaceAll(tnc2, "<0x0a>", "")
	tnc2 = strings.ReplaceAll(tnc2, "<0x0d>", "")
	i := strings.IndexByte(tnc2, ':')
	if i < 0 {
		return DigiMsg{Kind: "ax25", Text: tnc2, Len: len(tnc2)}
	}
	addr, info := tnc2[:i], strings.TrimRight(tnc2[i+1:], "\r\n")
	m := DigiMsg{Kind: "ax25", Addr: addr, Text: info, Len: len(info)}
	if info != "" && strings.ContainsRune("!=/@;)`'>:T_{$", rune(info[0])) {
		m.Kind = "aprs"
	}
	if p := reAPRSPos.FindStringSubmatch(info); p != nil {
		la, _ := strconv.ParseFloat(p[1], 64)
		lam, _ := strconv.ParseFloat(p[2], 64)
		lo, _ := strconv.ParseFloat(p[4], 64)
		lom, _ := strconv.ParseFloat(p[5], 64)
		lat, lon := la+lam/60, lo+lom/60
		if p[3] == "S" {
			lat = -lat
		}
		if p[6] == "W" {
			lon = -lon
		}
		if lat >= -90 && lat <= 90 && lon >= -180 && lon <= 180 {
			lat, lon = math.Round(lat*1e5)/1e5, math.Round(lon*1e5)/1e5
			m.Lat, m.Lon = &lat, &lon
		}
	}
	return m
}

// mergeMsgs drops duplicate packets (multimon-ng and atest often both
// decode the same frame), keeping the first.
func mergeMsgs(a ...[]DigiMsg) []DigiMsg {
	seen := map[string]bool{}
	var out []DigiMsg
	for _, l := range a {
		for _, m := range l {
			kind := m.Kind
			if kind == "aprs" {
				kind = "ax25" // the same frame, whichever tool named it
			}
			k := kind + "|" + m.Addr + "|" + m.Text
			if seen[k] {
				continue
			}
			seen[k] = true
			out = append(out, m)
		}
	}
	return out
}
