package voiceclean

// Speech under the noise. The voice watch's live rule wants clean
// harmonics (pitch autocorrelation ≥ 0.5, flatness ≤ 0.3 in a 20 ms
// block), which sub-threshold FM never shows: the clicks are broadband
// and dominate every frame. With the clicks subtracted (clicks.go) the
// residual noise is close to stationary, and speech shows up as
// evidence accumulated over time rather than in single frames:
//
//   - Sohn et al. 1999's likelihood-ratio VAD with HMM hangover (vadstat.go);
//   - OM-LSA's speech presence probability (omlsa.go);
//   - the envelope's modulation spectrum: speech puts its loudness
//     changes at the 2–8 Hz syllable rate (Houtgast & Steeneken 1985,
//     JASA 77(3), the STI; Drullman, Festen & Plomp 1994, JASA 95(5)),
//     stationary noise doesn't;
//   - pitch continuity: runs of 80 ms or more whose pitch moves less than
//     12% a frame (noise gives isolated, jumping pitch picks), on the
//     enhanced audio.
//
// Each is compared with what the same measure gives on carrier-plus-noise
// with no speech at the same click rate (the calibration in eval_test.go).

import (
	"math"

	"github.com/sworrl/spectranode/internal/dsp"
)

// Evidence is the buried-speech measurement of one clip.
type Evidence struct {
	SohnPct     float64 `json:"sohn_pct"`      // frames the Sohn VAD calls speech
	SPPPct      float64 `json:"spp_pct"`       // frames with OM-LSA speech presence > 0.5
	Syllabic    float64 `json:"syllabic"`      // share of envelope modulation at 2–8 Hz
	PitchRunPct float64 `json:"pitch_run_pct"` // frames inside steady-pitch runs ≥ 80 ms
	Score       float64 `json:"score"`         // 0–1
	Verdict     string  `json:"verdict"`       // speech, likely, unclear, none
}

// Thresholds: the no-speech level and the clear-speech level of each
// measure (score 0 and 1 for that measure), set on the station's clips.
type Thresholds struct {
	Sohn, SPP, Syl, Pitch [2]float64
}

// DefaultThresholds, from eval_test.go TestDetectCalibrate: on simulated
// carrier-and-noise with no speech (CNR 4–8 dB, clicks removed) the Sohn
// VAD fired on 0–1.2% of frames, the 2–8 Hz modulation share was
// 0.10–0.17 and there were no steady-pitch runs; the long buried 147.330
// clips gave 24–45%, 0.44–0.59 and 6–12%. OM-LSA's speech presence is
// reported but not scored: it sat at 28–42% on pure noise and near 100% on
// clips too short for its noise tracker to settle.
var DefaultThresholds = Thresholds{Sohn: [2]float64{1.5, 20}, SPP: [2]float64{0, 0}, Syl: [2]float64{0.20, 0.42}, Pitch: [2]float64{0.5, 8}}

// Detect measures declicked audio y (16 kHz) and its enhanced version e.
func Detect(y, e []float32, fs float64, th Thresholds) Evidence {
	var ev Evidence
	// Sohn
	sv := dsp.NewSohnVAD(fs, int(0.02*fs))
	fr := sv.Process(y)
	n := 0
	for _, f := range fr {
		if f.LogL > dsp.SohnThreshold {
			n++
		}
	}
	if len(fr) > 0 {
		ev.SohnPct = round1(100 * float64(n) / float64(len(fr)))
	}
	// OM-LSA presence
	_, st := dsp.DefaultOMLSA(fs).Process(y)
	n = 0
	for _, p := range st.SpeechProb {
		if p > 0.5 {
			n++
		}
	}
	if len(st.SpeechProb) > 0 {
		ev.SPPPct = round1(100 * float64(n) / float64(len(st.SpeechProb)))
	}
	// envelope modulation and pitch runs on the enhanced audio
	fl := int(0.02 * fs)
	vf := dsp.NewVoiceFeatures(fs)
	var env []float64
	var pitch []float64
	for s := 0; s+fl <= len(e); s += fl {
		f := vf.Frame(e[s : s+fl])
		env = append(env, f.Energy)
		p := 0.0
		if f.Harmonic >= 0.4 && f.PitchHz >= 80 && f.PitchHz <= 320 {
			p = f.PitchHz
		}
		pitch = append(pitch, p)
	}
	ev.Syllabic = math.Round(dsp.SyllabicShare(env, fs/float64(fl))*1000) / 1000
	inRun, run := 0, 0
	for i := range pitch {
		steady := pitch[i] > 0 && i > 0 && pitch[i-1] > 0 && math.Abs(pitch[i]-pitch[i-1]) <= 0.12*pitch[i-1]
		if steady {
			run++
		} else {
			if run+1 >= 4 {
				inRun += run + 1
			}
			run = 0
		}
	}
	if run+1 >= 4 {
		inRun += run + 1
	}
	if len(pitch) > 0 {
		ev.PitchRunPct = round1(100 * float64(inRun) / float64(len(pitch)))
	}
	lin := func(v float64, r [2]float64) float64 { return math.Max(0, math.Min(1, (v-r[0])/(r[1]-r[0]))) }
	syl := lin(ev.Syllabic, th.Syl)
	if float64(len(env)) < 2*fs/float64(fl) {
		syl *= 0.5 // under 2 s the modulation spectrum has two or three syllables to go on
	}
	ev.Score = math.Round(100*(lin(ev.SohnPct, th.Sohn)+syl+lin(ev.PitchRunPct, th.Pitch))/3) / 100
	switch {
	case ev.Score >= 0.6:
		ev.Verdict = "speech"
	case ev.Score >= 0.3:
		ev.Verdict = "likely"
	case ev.Score >= 0.12:
		ev.Verdict = "unclear"
	default:
		ev.Verdict = "none"
	}
	return ev
}
