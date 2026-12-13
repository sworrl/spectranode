package main

import (
	"encoding/binary"
	"testing"
)

func TestLiveRing(t *testing.T) {
	h := newLiveHub()
	c := channel{FreqHz: 462_562_500, Mode: "NFM"}
	block := make([]float32, 320)
	for i := range block {
		block[i] = 0.5
	}
	h.write("1", c, "voice", true, 20, block) // nobody listening: no ring
	if len(h.rings) != 0 {
		t.Fatal("ring without a listener")
	}
	ch, cur := h.subscribe("1")
	for range 3 {
		h.write("1", c, "voice", true, 20, block)
	}
	h.quiet("1")
	select {
	case <-ch:
	default:
		t.Fatal("listener not woken")
	}
	out := make([]byte, 2*liveRingN)
	n, cur := h.read("1", cur, out)
	if n != 2*3*320 {
		t.Fatalf("got %d bytes", n)
	}
	s := func(i int) int16 { return int16(binary.LittleEndian.Uint16(out[2*i:])) }
	// fades in from silence, plays at full level, fades out at the close
	if s(0) != 0 || s(400) != 16383 || s(3*320-1) != 0 || s(2*320+100) >= s(400) {
		t.Fatalf("ramp wrong: %d %d %d %d", s(0), s(400), s(3*320-1), s(2*320+100))
	}
	h.unsubscribe("1", ch)
	if len(h.rings) != 0 {
		t.Fatal("ring kept after the last listener left")
	}
	_ = cur
}
