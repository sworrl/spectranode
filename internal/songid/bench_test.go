package songid

import "testing"

// CPU cost of one identification's local work, for 12 s of audio (what
// the ring holds). Run with: go test -run x -bench . ./internal/songid/

func BenchmarkChromaprint12sFrom16kHz(b *testing.B) {
	pcm := synthMusic(12, 16000)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		Chromaprint(pcm, 16000)
	}
}

func BenchmarkChromaprint12sAt11025Hz(b *testing.B) {
	pcm := synthMusic(12, 11025)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		Chromaprint(pcm, 11025)
	}
}

func BenchmarkResample12s16kTo11025(b *testing.B) {
	pcm := synthMusic(12, 16000)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		resampleInt16(pcm, 16000, 11025)
	}
}

func BenchmarkShazamSignature12s(b *testing.B) {
	pcm := synthMusic(12, 16000)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		Signature(pcm)
	}
}

// The always-on part: feeding the ring from the demodulator, per second
// of 48 kHz audio.
func BenchmarkRingOffer1sAt48kHz(b *testing.B) {
	r := NewRing()
	block := make([]float32, 4800)
	for i := range block {
		block[i] = float32(i%100) / 200
	}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		for j := 0; j < 10; j++ {
			r.Offer(block, 48000)
		}
	}
}
