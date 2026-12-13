package songid

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// These compare against reference outputs made outside the repo, on real
// recordings that are not checked in. They run only when pointed at them:
//
//	SONGID_FPCALC_DIR=dir: dir/fp/NAME.wav and dir/ref/NAME.raw.json
//	  (`fpcalc -raw -json NAME.wav`) and dir/ref/NAME.fp.json (`fpcalc -json`)
//	SONGID_SIG_REF=file: lines "path.s16 base64-signature" from the
//	  shazamio-core oracle, with path.s16 raw s16le 16 kHz mono

func TestAgainstFpcalcFiles(t *testing.T) {
	dir := os.Getenv("SONGID_FPCALC_DIR")
	if dir == "" {
		t.Skip("SONGID_FPCALC_DIR not set")
	}
	wavs, _ := filepath.Glob(filepath.Join(dir, "fp", "*.wav"))
	for _, w := range wavs {
		name := strings.TrimSuffix(filepath.Base(w), ".wav")
		var ref struct {
			Duration    float64  `json:"duration"`
			Fingerprint []uint32 `json:"fingerprint"`
		}
		if err := json.Unmarshal(mustRead(t, filepath.Join(dir, "ref", name+".raw.json")), &ref); err != nil {
			t.Fatal(err)
		}
		var refFP struct {
			Fingerprint string `json:"fingerprint"`
		}
		_ = json.Unmarshal(mustRead(t, filepath.Join(dir, "ref", name+".fp.json")), &refFP)
		pcm, rate, err := readWAV16(w)
		if err != nil {
			t.Fatal(err)
		}
		got := Chromaprint(pcm, rate)
		exact := 0
		for i := 0; i < min(len(got), len(ref.Fingerprint)); i++ {
			if got[i] == ref.Fingerprint[i] {
				exact++
			}
		}
		strOK := EncodeFingerprint(ref.Fingerprint, 1) == refFP.Fingerprint
		t.Logf("%-18s rate %5d  subfp got %4d ref %4d  identical %4d  BER %.5f  encode(ref)==fpcalc string: %v  encode(got)==fpcalc string: %v",
			name, rate, len(got), len(ref.Fingerprint), exact, HammingBER(got, ref.Fingerprint), strOK,
			EncodeFingerprint(got, 1) == refFP.Fingerprint)
	}
}

func TestAgainstShazamioCore(t *testing.T) {
	file := os.Getenv("SONGID_SIG_REF")
	if file == "" {
		t.Skip("SONGID_SIG_REF not set")
	}
	sc := bufio.NewScanner(bytes.NewReader(mustRead(t, file)))
	sc.Buffer(nil, 16<<20)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) != 2 {
			continue
		}
		want, err := base64.StdEncoding.DecodeString(f[1])
		if err != nil {
			t.Fatal(err)
		}
		raw := mustRead(t, filepath.Join(filepath.Dir(file), filepath.Base(f[0])))
		pcm := make([]int16, len(raw)/2)
		for i := range pcm {
			pcm[i] = int16(uint16(raw[2*i]) | uint16(raw[2*i+1])<<8)
		}
		got := Signature(pcm)
		gp, _ := decodeSignature(got)
		wp, _ := decodeSignature(want)
		t.Logf("%-28s bytes got %6d want %6d identical: %v  peaks got %d want %d  differing peaks %d",
			filepath.Base(f[0]), len(got), len(want), bytes.Equal(got, want), countPeaks(gp), countPeaks(wp), peakDiff(gp, wp))
	}
}
