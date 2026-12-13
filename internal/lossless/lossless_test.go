package lossless

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"math"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
)

func randBytes(n int, seed int64) []byte {
	r := rand.New(rand.NewSource(seed))
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(127 + r.NormFloat64()*12) // IQ-like: noise around the middle
	}
	return b
}

func TestSeekableRoundTrip(t *testing.T) {
	for _, n := range []int{0, 1, FrameSize - 1, FrameSize, 2*FrameSize + 12345} {
		src := randBytes(n, int64(n))
		var buf bytes.Buffer
		in, _, err := WriteSeekable(&buf, bytes.NewReader(src), zstd.SpeedDefault, nil)
		if err != nil || in != int64(n) {
			t.Fatalf("n=%d: %v (in %d)", n, err, in)
		}
		// whole stream through the plain decoder (the zstd CLI's view)
		got, err := DecodeBytes(buf.Bytes())
		if err != nil || !bytes.Equal(got, src) {
			t.Fatalf("n=%d: stream decode mismatch (%v)", n, err)
		}
		p := filepath.Join(t.TempDir(), "x.zst")
		os.WriteFile(p, buf.Bytes(), 0o644)
		s, err := OpenSeekable(p)
		if err != nil {
			t.Fatalf("n=%d: %v", n, err)
		}
		if s.Size() != int64(n) {
			t.Fatalf("size %d want %d", s.Size(), n)
		}
		r := rand.New(rand.NewSource(1))
		for k := 0; k < 50 && n > 0; k++ {
			off := r.Int63n(int64(n))
			l := min(int64(r.Intn(3*FrameSize/2)+1), int64(n)-off)
			b := make([]byte, l)
			if _, err := s.ReadAt(b, off); err != nil && err != io.EOF {
				t.Fatal(err)
			}
			if !bytes.Equal(b, src[off:off+l]) {
				t.Fatalf("ReadAt(%d, %d) mismatch", off, l)
			}
		}
		s.Close()
	}
}

func TestCompressRawVerifiesAndReplaces(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "pass.cu8")
	src := randBytes(3*FrameSize+77, 7)
	os.WriteFile(p, src, 0o644)
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	os.Chtimes(p, old, old)
	res, err := CompressRaw(context.Background(), p, IQLevel, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Method != "zstd" || res.Path != p+ZstdExt || res.After >= res.Before {
		t.Fatalf("%+v", res)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatal("original kept")
	}
	if fi, _ := os.Stat(res.Path); !fi.ModTime().Equal(old) {
		t.Fatal("mtime not kept")
	}
	out := filepath.Join(dir, "back.cu8")
	if err := DecompressTo(res.Path, out); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(out); !bytes.Equal(b, src) {
		t.Fatal("decompressed differs")
	}
}

func TestIncompressibleKept(t *testing.T) {
	p := filepath.Join(t.TempDir(), "r.cu8")
	b := make([]byte, 1<<20)
	rand.New(rand.NewSource(3)).Read(b)
	os.WriteFile(p, b, 0o644)
	res, err := CompressRaw(context.Background(), p, IQLevel, nil)
	if err != nil || res.Method != "kept" {
		t.Fatalf("%+v %v", res, err)
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatal("original removed")
	}
}

func TestSameStream(t *testing.T) {
	a := []byte("hello world")
	if err := SameStream(bytes.NewReader(a), bytes.NewReader(a)); err != nil {
		t.Fatal(err)
	}
	for _, b := range [][]byte{[]byte("hello worle"), []byte("hello worl"), []byte("hello world!")} {
		if err := SameStream(bytes.NewReader(a), bytes.NewReader(b)); err == nil {
			t.Fatalf("%q accepted", b)
		}
	}
}

func writeWAV(t *testing.T, p string, rate int, samples []int16, header bool) {
	var b bytes.Buffer
	h := make([]byte, 44)
	if header {
		copy(h, "RIFF")
		binary.LittleEndian.PutUint32(h[4:], uint32(36+2*len(samples)))
		copy(h[8:], "WAVEfmt ")
		binary.LittleEndian.PutUint32(h[16:], 16)
		binary.LittleEndian.PutUint16(h[20:], 1)
		binary.LittleEndian.PutUint16(h[22:], 1)
		binary.LittleEndian.PutUint32(h[24:], uint32(rate))
		binary.LittleEndian.PutUint32(h[28:], uint32(rate*2))
		binary.LittleEndian.PutUint16(h[32:], 2)
		binary.LittleEndian.PutUint16(h[34:], 16)
		copy(h[36:], "data")
		binary.LittleEndian.PutUint32(h[40:], uint32(2*len(samples)))
	}
	b.Write(h)
	for _, s := range samples {
		binary.Write(&b, binary.LittleEndian, s)
	}
	if err := os.WriteFile(p, b.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

func tone(n int, rate float64) []int16 {
	out := make([]int16, n)
	r := rand.New(rand.NewSource(5))
	for i := range out {
		out[i] = int16(8000*math.Sin(2*math.Pi*440*float64(i)/rate) + r.NormFloat64()*30)
	}
	return out
}

func TestCompressAudioFLAC(t *testing.T) {
	if !Have("flac") {
		t.Skip("flac not installed")
	}
	dir := t.TempDir()
	p := filepath.Join(dir, "20261024T000000000Z-162475000.wav")
	writeWAV(t, p, 16000, tone(16000*5, 16000), true)
	orig, _ := os.ReadFile(p)
	if !FLACOK(p) {
		t.Fatal("canonical WAV not FLACOK")
	}
	res, err := CompressAudio(context.Background(), p, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Method != "flac" || !strings.HasSuffix(res.Path, ".flac") {
		t.Fatalf("%+v", res)
	}
	r, err := OpenAudio(context.Background(), res.Path)
	if err != nil {
		t.Fatal(err)
	}
	back, _ := io.ReadAll(r)
	r.Close()
	if !bytes.Equal(back, orig) {
		t.Fatal("FLAC did not decode to the original WAV")
	}
	if got, ok := FindAudio(dir, filepath.Base(p)); !ok || got != res.Path {
		t.Fatalf("FindAudio(.wav) = %q %v", got, ok)
	}
	// served as audio/flac with Range
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { ServeAudio(w, r, res.Path) }))
	defer srv.Close()
	req, _ := http.NewRequest("GET", srv.URL, nil)
	req.Header.Set("Range", "bytes=0-3")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 206 || resp.Header.Get("Content-Type") != "audio/flac" || string(b) != "fLaC" {
		t.Fatalf("%d %s %q", resp.StatusCode, resp.Header.Get("Content-Type"), b)
	}
}

func TestCompressAudioOrphanGoesZstd(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "c.wav")
	writeWAV(t, p, 16000, tone(16000*3, 16000), false) // header never written
	orig, _ := os.ReadFile(p)
	if FLACOK(p) {
		t.Fatal("zero header accepted for FLAC")
	}
	res, err := CompressAudio(context.Background(), p, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Method != "zstd" || !strings.HasSuffix(res.Path, WAVZstExt) {
		t.Fatalf("%+v", res)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { ServeAudio(w, r, res.Path) }))
	defer srv.Close()
	req, _ := http.NewRequest("GET", srv.URL, nil)
	req.Header.Set("Range", "bytes=1000-1999")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 206 || resp.Header.Get("Content-Type") != "audio/wav" || !bytes.Equal(b, orig[1000:2000]) {
		t.Fatalf("range read: %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
}

func testImage() *image.NRGBA {
	m := image.NewNRGBA(image.Rect(0, 0, 320, 240))
	r := rand.New(rand.NewSource(9))
	for y := 0; y < 240; y++ {
		for x := 0; x < 320; x++ {
			m.SetNRGBA(x, y, color.NRGBA{uint8(x), uint8(y), uint8((x + y) / 3), 255})
			if r.Intn(50) == 0 {
				m.SetNRGBA(x, y, color.NRGBA{uint8(r.Intn(256)), 0, 0, 255})
			}
		}
	}
	return m
}

func TestCompressPNG(t *testing.T) {
	if !Have("cwebp") && !Have("oxipng") {
		t.Skip("no image tools")
	}
	dir := t.TempDir()
	p := filepath.Join(dir, "img.png")
	f, _ := os.Create(p)
	(&png.Encoder{CompressionLevel: png.NoCompression}).Encode(f, testImage())
	f.Close()
	res, err := CompressPNG(context.Background(), p, true)
	if err != nil {
		t.Fatal(err)
	}
	if res.After >= res.Before {
		t.Fatalf("not smaller: %+v", res)
	}
	got, ok := FindImage(dir, "img.png")
	if !ok || got != res.Path {
		t.Fatalf("FindImage %q %v, want %q", got, ok, res.Path)
	}
	if strings.HasSuffix(res.Path, ".webp") {
		var pam bytes.Buffer
		cmd := exec.Command("dwebp", "-quiet", "-pam", res.Path, "-o", "-")
		cmd.Stdout = &pam
		if err := cmd.Run(); err != nil {
			t.Fatal(err)
		}
		im, err := decodePAM(pam.Bytes())
		if err != nil {
			t.Fatal(err)
		}
		if err := SamePixels(testImage(), im); err != nil {
			t.Fatal(err)
		}
	}
}

func TestOptimizeJPEG(t *testing.T) {
	if !Have("jpegtran") {
		t.Skip("jpegtran not installed")
	}
	p := filepath.Join(t.TempDir(), "a.jpg")
	f, _ := os.Create(p)
	jpeg.Encode(f, testImage(), &jpeg.Options{Quality: 85})
	f.Close()
	a, _ := os.ReadFile(p)
	orig, _ := jpeg.Decode(bytes.NewReader(a))
	res, err := OptimizeJPEG(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	if res.Method != "jpegtran" || res.After >= res.Before {
		t.Fatalf("%+v", res)
	}
	b, _ := os.ReadFile(p)
	now, err := jpeg.Decode(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	if err := SamePixels(orig, now); err != nil {
		t.Fatal(err)
	}
}

func TestJournal(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "f")
	os.WriteFile(p, []byte("x"), 0o644)
	j := OpenJournal(filepath.Join(dir, "j"))
	fi, _ := os.Stat(p)
	if j.Done(p, fi) {
		t.Fatal("done before mark")
	}
	j.Mark(p)
	j2 := OpenJournal(filepath.Join(dir, "j"))
	if !j2.Done(p, fi) {
		t.Fatal("not done after reload")
	}
	os.WriteFile(p, []byte("xy"), 0o644)
	fi, _ = os.Stat(p)
	if j2.Done(p, fi) {
		t.Fatal("changed file counted as done")
	}
}

func TestPassBusy(t *testing.T) {
	now := time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)
	w := []PassWindow{Window("SO-50", now.Add(15*time.Minute), now.Add(30*time.Minute))}
	if PassBusy("waiting", w, now, 10*time.Minute) != "" {
		t.Fatal("busy 15 min before")
	}
	if PassBusy("waiting", w, now.Add(6*time.Minute), 10*time.Minute) == "" {
		t.Fatal("not busy 9 min before")
	}
	if PassBusy("waiting", w, now.Add(39*time.Minute), 10*time.Minute) == "" {
		t.Fatal("not busy 9 min after")
	}
	if PassBusy("recording", nil, now, 10*time.Minute) == "" {
		t.Fatal("not busy while recording")
	}
}

func TestUpdateSidecar(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a.json")
	os.WriteFile(p, []byte(`{"file":"a.png","url":"http://x/images/a.png","mode":"Robot36","quality":0.9}`), 0o644)
	if err := UpdateSidecar(p, "a.webp"); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(p)
	for _, want := range []string{`"file": "a.webp"`, `"url": "http://x/images/a.webp"`, `"format": "webp"`, `"lossless": true`, `"mode": "Robot36"`} {
		if !strings.Contains(string(b), want) {
			t.Fatalf("missing %s in %s", want, b)
		}
	}
}

func TestCompressIQFLAC(t *testing.T) {
	if !Have("flac") {
		t.Skip("flac not installed")
	}
	dir := t.TempDir()
	p := filepath.Join(dir, "pass.cu8")
	src := randBytes(2_000_000, 11)
	os.WriteFile(p, src, 0o644)
	res, err := CompressIQ(context.Background(), p, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Method != "flac" || res.Path != p+IQFLACExt || res.After >= res.Before {
		t.Fatalf("%+v", res)
	}
	out := filepath.Join(dir, "back.cu8")
	if err := RestoreIQ(context.Background(), res.Path, out); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(out); !bytes.Equal(b, src) {
		t.Fatal("restored IQ differs")
	}
}

func TestRepackZip(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "l_amat.zip")
	f, _ := os.Create(p)
	zw := zip.NewWriter(f)
	members := map[string][]byte{}
	for i, name := range []string{"counts", "EN.dat", "HD.dat", "empty.dat"} {
		var b bytes.Buffer
		for k := 0; k < 20000*(i%3); k++ {
			fmt.Fprintf(&b, "EN|%d|||K%dABC|L|L00%d|SMITH, JOHN|JOHN||SMITH|||||123 MAIN ST|WHEELING|WV|26003|\n", k, k%977, k%13)
		}
		members[name] = b.Bytes()
		w, _ := zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate, Modified: time.Date(2026, 10, 18, 13, 8, 0, 0, time.UTC)})
		w.Write(b.Bytes())
	}
	zw.Close()
	f.Close()
	old := time.Now().Add(-48 * time.Hour).Truncate(time.Second)
	os.Chtimes(p, old, old)
	res, err := RepackZip(context.Background(), p, zstd.SpeedBestCompression, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Method != "zip+zstd" || res.After >= res.Before {
		t.Fatalf("%+v", res)
	}
	if fi, _ := os.Stat(p); !fi.ModTime().Equal(old) {
		t.Fatal("mtime changed")
	}
	zr, err := OpenZip(p)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	for _, zf := range zr.File {
		r, err := zf.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(r)
		r.Close()
		if !bytes.Equal(b, members[zf.Name]) {
			t.Fatalf("%s differs", zf.Name)
		}
	}
	// a second pass leaves it alone
	if res, err := RepackZip(context.Background(), p, zstd.SpeedBestCompression, nil); err != nil || res.Method != "kept" {
		t.Fatalf("second pass: %+v %v", res, err)
	}
}
