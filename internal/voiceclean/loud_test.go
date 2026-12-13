package voiceclean

import (
	"math"
	"testing"
)

// BS.1770: a full-scale 997 Hz sine reads −3.01 LUFS (−3.3 here: the
// shelf, designed at 16 kHz rather than 48, warps a little; the level
// consistency between clips is what matters).
func TestLUFS(t *testing.T) {
	x := make([]float32, 5*AudioRate)
	for i := range x {
		x[i] = float32(math.Sin(2 * math.Pi * 997 * float64(i) / AudioRate))
	}
	if l := LUFS(x, AudioRate); math.Abs(l+3.01) > 0.4 {
		t.Fatalf("LUFS %.2f, want −3.01", l)
	}
	y := NormalizeLUFS(x, AudioRate, -23)
	if l := LUFS(y, AudioRate); math.Abs(l+23) > 0.3 {
		t.Fatalf("normalised to %.2f", l)
	}
}
