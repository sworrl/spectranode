package main

// Measurements on real captures (rtl_sdr u8 IQ, e.g. from POST
// /api/scanner/iqsnap). Skipped unless SN_IQ names a file:
//
//	SN_IQ=f.cu8 SN_RATE=2400000 go test -run RealMultitaper -v ./cmd/scanner/
//	SN_IQ=f.cu8 SN_RATE=2400000 SN_OFF=-125000 go test -run RealClassify -v ./cmd/scanner/

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"math"
	"os"
	"sort"
	"strconv"
	"testing"

	"github.com/sworrl/spectranode/internal/dsp"
)

func realIQ(t *testing.T) ([]complex64, float64) {
	p := os.Getenv("SN_IQ")
	if p == "" {
		t.Skip("SN_IQ not set")
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	rate, _ := strconv.ParseFloat(os.Getenv("SN_RATE"), 64)
	if rate == 0 {
		rate = 2_400_000
	}
	if os.Getenv("SN_FMT") == "cs16" { // GNU Radio interleaved int16
		x := make([]complex64, 0, len(b)/4)
		for i := 0; i+3 < len(b); i += 4 {
			re := int16(binary.LittleEndian.Uint16(b[i:]))
			im := int16(binary.LittleEndian.Uint16(b[i+2:]))
			x = append(x, complex(float32(re)/32768, float32(im)/32768))
		}
		return x, rate
	}
	return dsp.U8ToIQ(b, make([]complex64, 0, len(b)/2)), rate
}

// The hop measurement takes 6 × 4096 samples. Compare the Blackman-Harris
// average it uses with a 5-taper multitaper estimate of the same samples:
// scatter of the per-bin level around the long-run mean, and the spread of
// channelSNR on 12.5 kHz "channels" that hold nothing (the squelch's false
// alarm tail).
func TestRealMultitaper(t *testing.T) {
	iq, rate := realIQ(t)
	n, k := hopFFT, hopFFTs
	hop := n * k
	nb := len(iq) / hop
	if nb < 20 {
		t.Fatal("capture too short")
	}
	mt := dsp.NewMultitaper(n, 3, 5)
	var bhRows, mtRows [][]float64
	for b := 0; b < nb; b++ {
		x := iq[b*hop : (b+1)*hop]
		bh := dsp.NewSpectrum(n, dsp.BlackmanHarris)
		for j := 0; j < k; j++ {
			bh.Alpha = 1 / float64(j+1)
			bh.Add(x[j*n : (j+1)*n])
		}
		mt.Reset()
		for j := 0; j < k; j++ {
			mt.Add(x[j*n : (j+1)*n])
		}
		ms := dsp.NewSpectrum(n, dsp.BlackmanHarris)
		ms.LoadLinear(mt.Linear())
		bhRows = append(bhRows, append([]float64(nil), bh.Linear()...))
		mtRows = append(mtRows, append([]float64(nil), ms.Linear()...))
	}
	// long-run mean per bin, the "truth"
	mean := make([]float64, n)
	for _, r := range bhRows {
		for i, v := range r {
			mean[i] += v / float64(nb)
		}
	}
	scatter := func(rows [][]float64) float64 {
		var s2 float64
		var c int
		for _, r := range rows {
			for i := n / 10; i < n-n/10; i++ {
				if i > n/2-8 && i < n/2+8 {
					continue
				}
				d := dsp.DB(r[i]) - dsp.DB(mean[i])
				s2 += d * d
				c++
			}
		}
		return math.Sqrt(s2 / float64(c))
	}
	// empty channels: 12.5 kHz slots whose long-run mean is within 1 dB of
	// the long-run floor
	fl := noiseFloor(mean)
	var slots []int64
	binHz := rate / float64(n)
	for off := -0.4 * rate; off < 0.4*rate; off += 12_500 {
		if math.Abs(off) < 30_000 {
			continue
		}
		c := channel{FreqHz: int64(off), BW: 12_500}
		if channelSNR(mean, fl, 0, rate, c) < 1 {
			slots = append(slots, int64(off))
		}
	}
	tail := func(rows [][]float64) (p99, p999, mx float64) {
		var v []float64
		for _, r := range rows {
			f := noiseFloor(r)
			for _, off := range slots {
				v = append(v, channelSNR(r, f, 0, rate, channel{FreqHz: off, BW: 12_500}))
			}
		}
		sort.Float64s(v)
		return v[len(v)*99/100], v[len(v)*999/1000], v[len(v)-1]
	}
	b99, b999, bmx := tail(bhRows)
	m99, m999, mmx := tail(mtRows)
	t.Logf("%d hop blocks, %d empty 12.5 kHz slots, bin %.0f Hz; multitaper W = ±%.0f Hz", nb, len(slots), binHz, mt.HalfBandwidthHz(rate))
	t.Logf("per-bin scatter: Blackman-Harris ×6 %.2f dB, multitaper 5 tapers ×6 %.2f dB", scatter(bhRows), scatter(mtRows))
	t.Logf("empty-channel SNR, Blackman-Harris: p99 %.2f, p99.9 %.2f, max %.2f dB", b99, b999, bmx)
	t.Logf("empty-channel SNR, multitaper:      p99 %.2f, p99.9 %.2f, max %.2f dB", m99, m999, mmx)
}

// Classify one channel of a real capture with the scanner's own code.
func TestRealClassify(t *testing.T) {
	iq, rate := realIQ(t)
	off, _ := strconv.ParseFloat(os.Getenv("SN_OFF"), 64)
	{ // where is the signal? averaged spectrum of the capture
		sp := dsp.NewSpectrum(1024, dsp.BlackmanHarris)
		acc := make([]float64, 1024)
		for i := 0; i+1024 <= len(iq); i += 1024 {
			sp.Reset()
			sp.Add(iq[i : i+1024])
			for j, v := range sp.Linear() {
				acc[j] += v
			}
		}
		fl := noiseFloor(acc)
		b := dsp.Band(acc, rate/1024, fl, 0, 1024)
		t.Logf("capture: %.0f S/s, %.1f s; signal centroid %+.0f Hz, 99%% OBW %.0f Hz, peak %+.0f Hz, excess %.1f dB", rate, float64(len(iq))/rate, b.CentroidHz, b.OBWHz, b.PeakHz, b.ExcessDB)
	}
	dsp.NewNCO(off, rate).Mix(iq)
	var y []complex64
	if dec := int(rate / digiRate); float64(dec)*digiRate == rate {
		y = dsp.NewDecimator(dec, 8_000, rate, 8*dec+1).Process(iq, nil)
	} else { // rational resample to 32 kS/s
		a, b := int(digiRate), int(rate)
		for b != 0 {
			a, b = b, a%b
		}
		y = dsp.NewResampler(int(digiRate)/a, int(rate)/a, 8_000, rate, 16).Process(iq, nil)
	}
	digiDebug = func(m string) { t.Log(m) }
	defer func() { digiDebug = nil }()
	r := analyseTap(y, 0, os.Getenv("SN_CAT"))
	b, _ := json.MarshalIndent(r.dig, "", " ")
	t.Logf("ctcss %.1f Hz, dtmf %q, digital: %s", r.ctcss, r.dtmf, b)
}

// The whole pipeline on a real capture: classify, then the upstream
// decoder on the 48 kHz discriminator (run inside the scanner image).
func TestRealDecode(t *testing.T) {
	iq, rate := realIQ(t)
	if os.Getenv("SN_DECODE") == "" {
		t.Skip("SN_DECODE not set")
	}
	a, b := int(digiRate), int(rate)
	for b != 0 {
		a, b = b, a%b
	}
	y := dsp.NewResampler(int(digiRate)/a, int(rate)/a, 8_000, rate, 16).Process(iq, nil)
	r := analyseTap(y, 451_000_000, "business")
	if r.dig == nil {
		t.Fatal("not classified as digital")
	}
	disc := discAt48k(y)
	calls, mode, voice, tool, err := decodeVoiceDigital(context.Background(), disc, 451_000_000, t.TempDir(), "x", dsdHint(r.dig.Family, r.dig.SymbolRate))
	js, _ := json.Marshal(calls)
	t.Logf("classified %s (%s, %.2f); decoder %s: mode %q, %d calls, voice %q, err %v\n%s", r.dig.Family, r.dig.Label, r.dig.Confidence, tool, mode, len(calls), voice, err, js)
}
