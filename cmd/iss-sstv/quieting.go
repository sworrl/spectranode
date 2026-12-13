package main

import (
	"context"
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/sworrl/spectranode/internal/lossless"
	"github.com/sworrl/spectranode/internal/sstv"
)

// FM quieting: when any carrier sits in the channel, the discriminator's
// output noise drops, even far below the level a decoder needs. Finding
// those windows shows a satellite was heard when nothing decoded: ARISS
// SSTV shows up as ~36 s dips repeating every 2–3 minutes.

// Heard is one stretch of audio quieter than the pass's median noise.
type Heard struct {
	StartS float64 `json:"start_s"` // seconds into the recording
	EndS   float64 `json:"end_s"`
	DropDB float64 `json:"drop_db"` // deepest 5 s average drop in out-of-band noise
}

// quieting measures the high-frequency noise (first difference) of the
// audio each second and returns stretches of at least minS seconds whose
// 5 s average sits at least thrDB below the median.
func quieting(path string, thrDB, minS float64) ([]Heard, float64, error) {
	f, err := lossless.OpenAudio(context.Background(), path) // .wav, .flac or .wav.zst
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	r, err := sstv.NewWAVReader(f)
	if err != nil {
		return nil, 0, err
	}
	var hf []float64
	var acc float64
	var n, prev int
	buf := make([]float32, 4096)
	for {
		k, rerr := r.Read(buf)
		for _, v := range buf[:k] {
			x := int(v * 32767)
			d := float64(x - prev)
			prev = x
			acc += d * d
			if n++; n == r.Rate {
				hf = append(hf, acc/float64(n))
				acc, n = 0, 0
			}
		}
		if rerr != nil || k == 0 {
			break
		}
	}
	if len(hf) < 20 {
		return nil, 0, fmt.Errorf("%s: too short", path)
	}
	s := append([]float64(nil), hf...)
	sort.Float64s(s)
	med := s[len(s)/2]
	db := make([]float64, len(hf))
	for i := range hf {
		var sum float64
		lo, hi := max(0, i-2), min(len(hf), i+3)
		for _, v := range hf[lo:hi] {
			sum += v
		}
		db[i] = 10 * math.Log10(sum/float64(hi-lo)/med)
	}
	var out []Heard
	for i := 0; i < len(db); {
		if db[i] > -thrDB {
			i++
			continue
		}
		j, deep := i, 0.0
		for ; j < len(db) && db[j] <= -thrDB/2; j++ {
			deep = math.Min(deep, db[j])
		}
		if float64(j-i) >= minS {
			out = append(out, Heard{StartS: float64(i), EndS: float64(j), DropDB: math.Round(deep*100) / 100})
		}
		i = j
	}
	return out, float64(len(hf)), nil
}

func quietingCmd(path string, start time.Time) error {
	hs, dur, err := quieting(path, 0.06, 15)
	if err != nil {
		return err
	}
	fmt.Printf("%s: %.0f s, %d heard window(s)\n", path, dur, len(hs))
	for _, h := range hs {
		at := ""
		if !start.IsZero() {
			at = " at " + start.Add(time.Duration(h.StartS)*time.Second).Local().Format("15:04:05")
		}
		fmt.Printf("  %5.0f–%5.0f s%s  (%.0f s)  noise %+.2f dB\n", h.StartS, h.EndS, at, h.EndS-h.StartS, h.DropDB)
	}
	return nil
}
