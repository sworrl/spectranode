package main

import (
	"encoding/json"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sworrl/spectranode/internal/dsp"
)

// An NFM transmitter 1.5 kHz high, a 1 kHz tone at 3 kHz deviation, fed as
// rtl-sdr u8 IQ through the same demodulator, squelch FFT and scope as a
// real capture. The scope must find the offset, the deviation and a
// Carson-sized occupied bandwidth, and write a small snapshot.
func TestHitScopeMeasuresNFM(t *testing.T) {
	dir := t.TempDir()
	e := &engine{s: &service{cfg: config{DataDir: dir}}}
	c := channel{FreqHz: 146_520_000, BW: 12_500, Mode: "NFM", Name: "test"}
	dm := newDemod(c.Mode, c.BW)
	cs := newChanSpec(c, 0)
	clk := time.Unix(1_800_000_000, 0)
	cs.clock = func() time.Time { return clk }
	spec := dsp.NewSpectrum(squelchFFT, dsp.BlackmanHarris)
	spec.Alpha = 0.5
	cl := &clip{}
	r := rand.New(rand.NewSource(7))
	const fs = float64(capRate)
	raw := make([]byte, capBlock*2)
	var ph float64
	n := 0
	for blk := 0; blk < 125; blk++ { // 2 s
		for i := 0; i < capBlock; i++ {
			tt := float64(n) / fs
			f := capOffset + 1500 + 3000*math.Sin(2*math.Pi*1000*tt)
			ph += 2 * math.Pi * f / fs
			I := 0.25*math.Cos(ph) + 0.02*r.NormFloat64()
			Q := 0.25*math.Sin(ph) + 0.02*r.NormFloat64()
			raw[2*i] = byte(math.Max(0, math.Min(255, math.Round(I*128+127.5))))
			raw[2*i+1] = byte(math.Max(0, math.Min(255, math.Round(Q*128+127.5))))
			n++
		}
		iq := dsp.U8ToIQ(raw, nil)
		spec.Add(iq[:squelchFFT])
		dm.process(iq)
		cs.block(e, "0", cl, raw, spec.Linear(), dm, blk > 5) // let the AFC settle first
		clk = clk.Add(time.Duration(capBlock) * time.Second / capRate)
	}
	st := e.saveScope(cl, "20261024T000000000Z-146520000")
	if st == nil {
		t.Fatal("no summary")
	}
	if st.OffsetHz == nil || math.Abs(*st.OffsetHz-1500) > 40 {
		t.Errorf("offset %v Hz, want 1500", st.OffsetHz)
	}
	if st.OffsetPPM == nil || math.Abs(*st.OffsetPPM-10.2) > 0.3 {
		t.Errorf("offset %v ppm, want 10.2", st.OffsetPPM)
	}
	if st.DevPkHz == nil || math.Abs(*st.DevPkHz-3000) > 200 {
		t.Errorf("peak deviation %v Hz, want 3000", st.DevPkHz)
	}
	// Carson: 2(Δf + fm) = 8 kHz holds ~98 %; the 99 % width is a little wider.
	if st.OBWHz < 6_500 || st.OBWHz > 10_500 {
		t.Errorf("occupied bandwidth %.0f Hz, want about 8 kHz", st.OBWHz)
	}
	if st.ClipPct != 0 {
		t.Errorf("clipping %.3f %%, want 0", st.ClipPct)
	}
	if st.IQ == nil || st.IQ.ImageRejDB < 30 {
		t.Errorf("balanced synthetic IQ should show high image rejection: %+v", st.IQ)
	}
	if st.ImageDB == nil || !st.ImageMin || *st.ImageDB < 20 {
		t.Errorf("the mirror holds only noise, so the image figure is a lower bound: %v %v", st.ImageDB, st.ImageMin)
	}
	if st.ChanSNRdB < 20 {
		t.Errorf("channel SNR %.1f dB", st.ChanSNRdB)
	}
	b, err := os.ReadFile(filepath.Join(dir, "scanner", "spectra", "20261024T000000000Z-146520000.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(b) > 14_000 {
		t.Errorf("snapshot is %d bytes, want a few KB", len(b))
	}
	var snap hitSnapshot
	if err := json.Unmarshal(b, &snap); err != nil || snap.Waterfall == nil || snap.Waterfall.Rows < 4 || snap.Wide == nil {
		t.Errorf("snapshot incomplete: %v %+v", err, snap.Waterfall)
	}
	t.Logf("summary %+v, snapshot %d bytes", *st, len(b))
}
