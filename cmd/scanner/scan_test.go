package main

import (
	"encoding/base64"
	"testing"
	"time"
)

func encodeRow(row []float64) string { return base64.StdEncoding.EncodeToString(quantRow(row)) }
func decodeRow(s string) []byte {
	b, _ := base64.StdEncoding.DecodeString(s)
	return b
}

func TestMakeWindowsGroupsAndAvoidsDC(t *testing.T) {
	chans := []channel{
		{FreqHz: 146_520_000, BW: 12_500}, {FreqHz: 146_940_000, BW: 12_500}, {FreqHz: 147_315_000, BW: 12_500},
		{FreqHz: 162_550_000, BW: 12_500},
		{FreqHz: 446_000_000, BW: 12_500},
	}
	w := makeWindows(chans, 2_400_000)
	if len(w) != 3 || len(w[0].Chans) != 3 {
		t.Fatalf("windows %+v", w)
	}
	for _, win := range w {
		for _, k := range win.Chans {
			d := chans[k].FreqHz - win.Center
			if d < 0 {
				d = -d
			}
			if d < 20_000 {
				t.Errorf("channel %d on DC of window %d", chans[k].FreqHz, win.Center)
			}
			if d > 960_000 {
				t.Errorf("channel %d outside usable span of %d", chans[k].FreqHz, win.Center)
			}
		}
	}
}

func TestChannelSNR(t *testing.T) {
	lin := make([]float64, 4096)
	for i := range lin {
		lin[i] = 1
	}
	// A 12.5 kHz signal 20 dB up, 500 kHz above centre at 2.4 MS/s.
	binHz := 2_400_000.0 / 4096
	mid := 2048 + int(500_000/binHz)
	for i := mid - 10; i <= mid+10; i++ {
		lin[i] = 100
	}
	c := channel{FreqHz: 100_500_000, BW: 12_500}
	if snr := channelSNR(lin, noiseFloor(lin), 100_000_000, 2_400_000, c); snr < 19 || snr > 21 {
		t.Errorf("snr %.1f", snr)
	}
	if snr := channelSNR(lin, noiseFloor(lin), 100_000_000, 2_400_000, channel{FreqHz: 99_700_000, BW: 12_500}); snr > 0.5 {
		t.Errorf("empty channel snr %.1f", snr)
	}
}

func TestLiveRate(t *testing.T) {
	for _, tc := range []struct {
		span        int64
		rate, decim int
	}{{2_400_000, 2_400_000, 1}, {1_200_000, 1_200_000, 1}, {200_000, 256_000, 1}, {10_000, 256_000, 16}, {500, 256_000, 512}} {
		r, d := liveRate(tc.span)
		if r != tc.rate || d != tc.decim {
			t.Errorf("span %d: rate %d decim %d, want %d %d", tc.span, r, d, tc.rate, tc.decim)
		}
	}
}

func TestPickDutyRotatesAndSkips(t *testing.T) {
	s := &service{cfg: config{MapEvery: 10 * time.Minute, HeardDB: 8}}
	e := &engine{s: s, dutyOn: true, rot: map[string]int{}, heard: &heardStore{m: map[string]*heardInfo{}},
		weights: map[string]int{"mapping": 1, "updating": 1, "transcribing": 1, "listening": 2}}
	got := map[string]int{}
	for i := 0; i < 10; i++ {
		d, _, user := e.pickDuty("0")
		if user {
			t.Fatal("duty cycle reported as user scanning")
		}
		got[d]++
	}
	// Mapping only once per MapEvery; no windows to verify and nothing heard
	// to clip, so the rest is listening.
	if got["mapping"] != 1 || got["updating"] != 0 || got["transcribing"] != 0 || got["listening"] != 9 {
		t.Fatalf("%v", got)
	}
	e.running = true
	if d, _, user := e.pickDuty("0"); d != "listening" || !user {
		t.Fatal("user scanning must win the rotation")
	}
}

func TestReduceRowKeepsPeaks(t *testing.T) {
	row := make([]float64, 1000)
	for i := range row {
		row[i] = -30
	}
	row[517] = 10
	r := mapRow{StartHz: 0, StopHz: 100_000_000, BinHz: 100_000}
	r.Data = encodeRow(row)
	red := reduceRow(r, 0, 0, 100)
	raw := decodeRow(red.Data)
	if len(raw) != 100 || raw[51] <= raw[50] {
		t.Fatalf("peak lost in reduction: %v", raw[45:56])
	}
	if !spurSuspect(144_050_000) || spurSuspect(162_550_000) {
		t.Error("spur check")
	}
}

func TestCleanTranscript(t *testing.T) {
	for in, want := range map[string]string{
		" [Applause]":                    "",
		"[BLANK_AUDIO] (static) ♪":       "",
		" This is NOAA Weather Radio. ":  "This is NOAA Weather Radio.",
		"WX3 [music] forecast for today": "WX3 forecast for today",
	} {
		if got := cleanTranscript(in); got != want {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
	}
}
