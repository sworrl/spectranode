package main

import (
	"strings"
	"testing"
)

func TestParseRTLPower(t *testing.T) {
	// Two sweeps of two hops, 4 bins of 100 kHz each, as rtl_power writes them.
	csv := `2026-10-22, 21:10:01, 100000000, 100400000, 100000.00, 2048, -30.0, -20.0, -10.0, -40.0
2026-10-22, 21:10:01, 100400000, 100800000, 100000.00, 2048, -50.0, -50.0, -50.0, -50.0
2026-10-22, 21:10:11, 100000000, 100400000, 100000.00, 2048, -32.0, -22.0, -6.0, -40.0
2026-10-22, 21:10:11, 100400000, 100800000, 100000.00, 2048, -50.0, -48.0, nan, -50.0
`
	a, err := parseRTLPower(strings.NewReader(csv), 100000)
	if err != nil {
		t.Fatal(err)
	}
	if a.sweeps != 2 || len(a.freqs) != 8 {
		t.Fatalf("sweeps %d bins %d, want 2 and 8", a.sweeps, len(a.freqs))
	}
	// Bin 3 of the first hop: centre 100.25 MHz, mean of -10 and -6, peak -6.
	if a.freqs[2] != 100250000 || a.mean[2] != -8 || a.max[2] != -6 {
		t.Errorf("bin 2 = %d Hz mean %.1f max %.1f", a.freqs[2], a.mean[2], a.max[2])
	}
	// NaN samples are skipped, not averaged in.
	if a.mean[6] != -50 {
		t.Errorf("bin 6 mean %.1f, want -50", a.mean[6])
	}
}
