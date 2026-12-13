# Weak FM voice: clearing and extracting speech below the FM threshold

The case: the KD8FDD Grafton repeater (147.330 MHz, PL 123.0) reaches the
station at 5.5–6.5 dB of FM quieting, at or under the FM threshold. The
operator can almost make out the conversation on headphones; the live
voicing rule reported 0–0.6% voiced and whisper returned nothing. This is
what was measured and built on 24 Oct 2026 (the Saturday-evening net).

Code: `internal/dsp/clicks.go`, `omlsa.go`, `stoi.go`, `fmthresh.go`;
`internal/voiceclean/` (pipeline, detector, simulator, evaluations);
`cmd/scanner/voiceiq.go` (channel IQ kept for weak openings),
`cmd/scanner/cleanup.go` (the worker and API); console
`web/cleanup.js` / `cleanup.css`. Callsigns: `internal/hamdb/recognise.go`,
`cmd/scanner/hamcalls.go`, `speakercalls.go`, `web/hamcalls.js`.

## 1. What the static is: Rice clicks

Below threshold the noise phasor occasionally encircles the origin and the
discriminator's phase jumps a full ±2π: an impulse of area exactly one
cycle (Rice 1963, "Noise in FM receivers", in *Time Series Analysis*,
Wiley, ch. 25; Taub & Schilling, *Principles of Communication Systems*,
§10.11). The rate grows like erfc(√CNR), which is why 2–3 dB of carrier
turns a crackle into "frying".

Because every click has the same area and is far shorter than anything the
audio chain passes, every click leaves the station's chain (3.8 kHz
low-pass, 120 Hz DC block, 300–3600 Hz band-pass, ×0.6) as the same
waveform: the chain's impulse response × fs/dev = 6.4. That makes it a
known template that can be fitted and subtracted (CLEAN-style greedy
least squares with a derivative term for sub-sample shifts; Högbom 1974,
A&AS 15) instead of blanking and interpolating (Vaseghi & Rayner 1990,
IEE Proc. I 137(1)).

Measured on the 25 recorded 147.330 clips (`TestProbeClicks`):

| | 147.330 clips | strong FRS clips |
|---|---|---|
| clicks found | 150–252 per second | 0–0.7 per second |
| median fitted amplitude | 0.81–0.92 of a full 2π click | — |
| sign | 45–64% positive (50/50 expected) | — |
| share of the clip's energy that was clicks | 35–64% | 0–11% |
| empirical click (average of fitted ones) vs the model | r = 0.993–0.998 | — |

So the "static" on these clips is mostly clicks, and they match the theory
almost exactly.

## 2. Channel IQ for re-demodulation

The voice watch now keeps each opening's channel IQ (the ±8 kHz channel
filter's output, 32 kS/s, int16 I/Q, one scale per opening since FM is
constant-envelope) while a channel is open, and writes it for weak
openings only (verdict voice/tone/kerchunk, median quieting < 12 dB,
≥ 2 s) to `scanner/voiceiq/<id>.iq.flac` + `.iq.json`, FLAC-compressed:
60 s of IQ is 4.3 MB (56% of raw; the audio clip is 1.9 MB). Kept 14
days, folder capped at 1.5 GB, never past the clip's audio, starred clips
kept. `VOICE_IQ=weak|all|off`.

Check: the kept IQ demodulated through the live chain offline reproduces
the recorded clip at r = 0.998–0.9995, lag 0 (`TestRealIQ`, six real
openings from the net).

## 3. Demodulation below threshold (IQ)

Two ways of scoring. **Simulation with ground truth**
(`TestSimMethods`): the strong FRS clips are turned back into FM (their
deviation ×3, ~±3 kHz peaks, to look like a ham repeater), complex
Gaussian noise is added at a CNR measured in 16 kHz, and each method's
output is scored against the noiseless chain output with STOI (Taal et al.
2011, IEEE TASLP 19(7), implemented in `dsp/stoi.go`) and segmental SNR.
The simulated click rate matches the real clips (130/s at 3 dB, 69/s at
4 dB), so **the repeater sits at about 2–3 dB CNR**. **Real IQ** from the
net, scored by the clicks left and the speech evidence (§5).

STOI (11 clips; higher is better; 0.45 barely intelligible, 0.75 easy):

| method \ CNR | 3 dB | 4 dB | 5 dB | 6 dB | 8 dB | 10 dB |
|---|---|---|---|---|---|---|
| live discriminator ±8 kHz | 0.702 | 0.700 | 0.707 | 0.730 | 0.848 | 0.886 |
| channel filter ±7 kHz | 0.706 | 0.698 | 0.715 | 0.754 | 0.863 | 0.885 |
| ±6 kHz | 0.708 | 0.711 | 0.738 | 0.786 | 0.864 | 0.885 |
| ±5 kHz | 0.721 | 0.733 | 0.772 | 0.818 | 0.860 | 0.882 |
| ±4 kHz | **0.738** | **0.772** | **0.798** | **0.822** | 0.848 | 0.871 |
| IQ click detection (dip + 1-cycle area, median fill) | 0.708 | 0.711 | 0.731 | 0.762 | 0.855 | 0.885 |
| PLL, fn 3 kHz (2nd order, atan2 PD) | 0.703 | 0.697 | 0.697 | 0.723 | 0.843 | 0.885 |
| PLL, fn 6 kHz | 0.674 | 0.671 | 0.672 | 0.678 | 0.677 | 0.677 |
| FMFB K=2, 5 kHz in-loop | 0.580 | 0.614 | 0.656 | 0.759 | 0.866 | 0.886 |
| FMFB K=4, 3.5 kHz in-loop | 0.600 | 0.566 | 0.549 | 0.594 | 0.833 | 0.883 |
| audio: template click subtraction | **0.735** | 0.756 | 0.772 | 0.787 | 0.809 | 0.830 |
| audio: OM-LSA only | 0.691 | 0.689 | 0.696 | 0.718 | 0.838 | 0.874 |
| audio: log-MMSE only (enhance.go) | 0.703 | 0.702 | 0.702 | 0.718 | 0.826 | 0.856 |
| audio: clicks + OM-LSA (−15 dB floor) | 0.715 | 0.738 | 0.760 | 0.779 | 0.803 | 0.823 |
| ±6 kHz + clicks + OM-LSA | 0.732 | 0.752 | 0.770 | 0.787 | 0.807 | 0.825 |

Combinations and the click gate (second run, `SN_SIM_SET=2`):

| method \ CNR | 2 dB | 3 dB | 4 dB | 10 dB |
|---|---|---|---|---|
| live discriminator ±8 kHz | 0.705 | 0.702 | 0.700 | 0.886 |
| template clicks, fit ≥ 0.40 (the default) | 0.713 | 0.735 | 0.756 | 0.830 |
| template clicks, fit ≥ 0.55 | 0.689 | 0.700 | 0.730 | 0.863 |
| template clicks, fit ≥ 0.70 | 0.694 | 0.696 | 0.719 | 0.883 |
| ±5 kHz + clicks 0.55 | 0.724 | 0.750 | 0.773 | 0.867 |
| ±4.5 kHz + clicks 0.55 | 0.730 | 0.753 | 0.777 | 0.864 |
| ±4 kHz + clicks 0.55 | 0.738 | 0.762 | 0.784 | 0.862 |
| ±5 kHz + clicks 0.55 + OM-LSA −12 dB | 0.710 | 0.738 | 0.762 | 0.859 |

A stricter fit gate protects strong audio but gives up the gain where it
matters; 0.40 stays, and the clean-up only runs on weak openings.

Real IQ (six openings, template clicks per second left after each demod):
live 154–202 → ±7k 139–183 → ±6k 118–162 → **±5k 94–137** → ±4k 67–104,
with the speech evidence unchanged or better (steady-pitch share up from
4–10% to 6–13% at ±5k). PLL 3 kHz left more clicks (174–225/s); PLL 6 kHz
and FMFB lose the speech.

What helps, honestly:

- **A narrower channel filter is the best demodulator change.** ±4–5 kHz
  instead of ±8 kHz: +0.03–0.07 STOI at 3–5 dB CNR, a third to half of
  the clicks gone on the real IQ. It costs a little at high CNR (±4k:
  0.871 vs 0.886 at 10 dB) because it clips the loudest deviation, so the
  re-demodulation from IQ uses ±5 kHz, and the live filter is left alone
  (a live change would affect strong signals and every other channel; worth
  doing per channel later, by measured deviation).
- **Template click subtraction is the best audio-only step**: +0.03–0.06
  STOI at 3–4 dB, and the only one that works on clips with no IQ (every
  clip before tonight). Above 8 dB CNR it costs 0.04 (it mistakes some
  sharp speech transients for clicks), so it only runs on weak openings.
- **PLL and FM feedback did not help** at this CNR and these loop designs.
  The textbook 2–3 dB threshold extension needs the loop narrower than the
  IF while still following ±5 kHz of speech; at 32 kS/s a 6 kHz loop is
  past the discrete loop's stability (it lost lock entirely) and FMFB's
  in-loop filter delay costs more than the compression gains. Not used.
- **IQ click detection** (envelope dip + 1-cycle phase excursion) found
  fewer clicks than the template fit and gained less; not used.
- **OM-LSA / log-MMSE do not raise STOI** here (they never do much on
  STOI; it is an intelligibility index that penalises suppression), but
  OM-LSA raises segmental SNR by 1–3 dB, which is what a listener hears as
  "less static". It is in the listening version, not in what whisper reads.
- **Coherent averaging**: nothing within one transmission repeats, so it
  doesn't apply (the CTCSS tone is already removed by the 300 Hz high-pass).
  **Future:** if a second radio (the Pi node) hears the same transmission,
  maximal-ratio combining of the two channel IQs, co-phased and weighted by
  each one's SNR, adds their CNRs: 2–3 dB from two similar receivers, enough
  to move this repeater out of the click region. The kept IQ makes it
  possible offline.

## 4. After demodulation (audio)

The listening chain (`voiceclean.Listen`): template clicks out → OM-LSA
with IMCRA noise tracking (Cohen & Berdugo 2001, Signal Processing 81(11);
Cohen 2002, IEEE SPL 9(4); Cohen 2003, IEEE TSAP 11(5)), decision-directed
a = 0.98 and a −12 dB floor so the residual stays a smooth hiss rather than
musical tones (Cappé 1994, IEEE TSAP 2(2); the floor made no STOI
difference between −10 and −20 dB) → 750 µs de-emphasis (land-mobile
pre-emphasis, TIA-603; the NFM path never de-emphasised, so the stored
clips are tilted up 6 dB/octave and their noise with them) → 300–3000 Hz
(4th order each side) → level −20 dBFS. "Boost" adds a slow AGC (10 ms
attack, 400 ms release, +24 dB max so pauses don't pump), 3:1 soft knee and
a peak limiter.

Not built: a pitch-guided comb filter. YIN-style pitch on the declicked
audio is still unreliable at this SNR (steady-pitch runs cover only 6–13%
of frames), and a comb tuned to a wrong pitch removes the speech. RNNoise
was not added: the click template already removes the dominant impulsive
part, and RNNoise is trained on stationary noise at much higher SNRs.

## 5. Detecting buried speech

The live voicing rule needs clean harmonics in single 20 ms frames, which
sub-threshold FM never has. With the clicks removed the evidence
accumulates over the clip (`voiceclean.Detect`): the Sohn et al. 1999
likelihood-ratio VAD (vadstat.go), the share of the envelope's modulation
at the 2–8 Hz syllable rate (Houtgast & Steeneken 1985; Drullman et al.
1994) and the share of frames in steady-pitch runs ≥ 80 ms. Calibration
(`TestDetectCalibrate`):

| | Sohn | 2–8 Hz modulation | steady pitch |
|---|---|---|---|
| simulated carrier + noise, no speech (CNR 4–8 dB) | 0–1.2% | 0.10–0.17 | 0% |
| simulated speech, same CNRs | 4–69% | 0.23–0.57 | 3–50% |
| real 147.330, long clips (15–60 s) | 24–45% | 0.44–0.59 | 6–12% |
| real 147.330, short clips (2–9 s) | 0–18% | 0.09–0.44 | 0–3% |

OM-LSA's speech-presence probability is reported but not scored: 28–42% on
pure noise and ~100% on short clips. Score = mean of the three mapped onto
0–1 (Sohn 1.5→20%, modulation 0.20→0.42, pitch 0.5→8%); "speech" ≥ 0.6,
"likely" ≥ 0.3. A hit whose live verdict had < 5% voiced but scores
speech/likely is marked **"speech likely, buried in noise"**, and a
kerchunk verdict is lifted to a transmission. The long clips all score
"speech" (0.72–1.0); the 2–3 s ones mostly "unclear", as expected for
short IDs and acknowledgements.

## 6. Whisper

Whisper on the hub is `base.en`. On the real clips (`TestBuriedAB`):

| clip | original | declicked (+ de-emphasis, band) |
|---|---|---|
| 000143309Z, 29 s | "the" | "the purpose of this [net] is to … goodwill … community … radio operators to share … We would also like to hear information about …" (conf 0.86) |
| 000223367Z, 40 s | "(indistinct radio chatter)" | "… Do we have any mobile [stations] on the roadways? … check … please call. Thank you." (conf 0.44) |
| 005231119Z, 60 s (from IQ) | (empty) | "… definitely check in, typically it's for a run, longer than 30 minutes …" (conf 0.60) |
| 000101576Z, 6.6 s | "the" | "… Please call the crew." |

Declicking is what makes whisper hear the speech at all. The OM-LSA
version read worse for whisper on short clips (enhancement artefacts hurt
recognisers more than residual noise; Iwamoto et al. 2022), so whisper gets
the "plain" (declicked + de-emphasis + band) and "declicked" variants, two
runs at most and only when the detector says speech; the variant with the
best average log-probability wins if it is credible (≥ 3 words,
confidence ≥ 0.5, avg logprob > −0.8). A credible result fills an empty
transcript (marked "from the cleaned audio"); otherwise the original
result stands. The prompt is the repeater's call plus the nearest ~25
active licensees (hamcalls.go). The transcripts are still rough: `base.en`
is a small model, and a larger one (`small.en`, ~3× the CPU) is the next
step worth measuring.

First night live (21:15–21:35): nine 147.330 openings cleaned so far,
eight marked buried speech; two got a credible
transcript from the cleaned audio where the original had none (61.5 s:
"…maybe we can, uh, catch up with the player, and then, uh, maybe…";
21.7 s: "I think you're here in the equation there, I apologize, I'll move
around here…"). Rough, but it is the conversation.

## 7. Live

Automatic for voice-watch openings under 12 dB quieting and ≥ 4 s
(`CLEANUP_MAXQ`, `CLEANUP_MIN_S`), one clip at a time on a nice-19 thread,
a rest after each (at least 90 s, `CLEANUP_GAP`), nothing within 15 min of
a pass. Cost: the DSP is ~1–2 s per minute of audio; whisper dominates
(two runs). On the Pi profile (`CLEANUP_PROFILE=light`, default on ARM)
whisper gets one variant. `CLEANUP=auto|manual|off`. Derived files in
`scanner/cleaned/` go with the clip's audio.

## 8. Phase 2 (25 Oct, 00:00–00:35)

### Live listening

`/api/audio/live` now plays a weak opening cleaned (cmd/scanner
livecleanup.go): the heard channel is demodulated a second time through a
±5 kHz filter, and the clicks left are fitted and subtracted as they
arrive (`dsp.ClickStream`, 3 ms look-ahead). Weak = quieting averaged over
the opening's first 200 ms under 12 dB; strong openings pass through with
the same delay. Added latency ≈ 4 ms. Cost, measured: 180–230 µs per 20 ms
block (about 1% of a core), no allocation per block (allocation-free
copies of the three filters in `dsp/streamfir.go`, bit-identical output).
A 3 dB-CNR test tone: 450 clicks in 5 s raw → 13 cleaned. Toggle: "Clean
live audio" in the Listen dock (`POST /api/scanner/liveclean`), default on.

### Neural noise suppression: not adopted

DeepFilterNet 3 (`deep-filter` 0.5.6, static binary, model built in;
Schröter et al. 2023) and RNNoise (Valin 2018, built from xiph master) on
the declicked audio, 16 → 48 → 16 kHz:

| STOI \ CNR | 2 dB | 3 dB | 4 dB | 10 dB |
|---|---|---|---|---|
| clicks only | 0.713 | 0.735 | 0.756 | 0.830 |
| clicks + OM-LSA −12 dB | 0.700 | 0.718 | 0.740 | 0.823 |
| DFN3 alone (no declick) | 0.640 | 0.647 | 0.634 | 0.717 |
| clicks + DFN3 | 0.623 | 0.618 | 0.606 | 0.621 |
| clicks + DFN3, attenuation limit 18 dB | 0.714 | 0.735 | 0.754 | 0.819 |
| clicks + DFN3, limit 12 dB | 0.713 | 0.735 | 0.755 | 0.825 |
| clicks + RNNoise | 0.240 | 0.171 | 0.168 | 0.215 |
| ±5 kHz + clicks + DFN3 limit 18 | 0.741 | 0.752 | 0.767 | 0.822 |

On the 14 real buried clips DFN3 unlimited took 31–60 dB out of the clip
(it gates the speech with the noise), limited to 18 dB it turned
everything down ~18 dB with an erratic speech/pause gain (−1 to +25 dB),
and RNNoise ranged from −14 to +64 dB. Both networks were trained on far
cleaner speech than 2–4 dB-CNR FM and treat this voice as noise. Listening
files `*-5-declicked-dfn3-18dB`, `*-6-declicked-dfn3-full`,
`*-7-declicked-rnnoise` are kept for the comparison.

### Listening comfort

Saved files are now normalised to −18 LUFS (ITU-R BS.1770-4), and "boost"
is speech-aware (`voiceclean.SpeechBoost`): the Sohn VAD marks speech, the
make-up gain comes from speech frames alone, pauses get 8 dB less, a
+3 dB presence peak at 2 kHz, 2:1 compression above −26 dBFS, a soft
−1 dBFS ceiling. On the 14 clips (`TestComfort`):

| version | loudness | speech over pauses |
|---|---|---|
| original | −14.3 LUFS ± 0.7 (the clicks are loud) | +4.3 dB |
| cleaned (old −20 dBFS RMS level) | −25.7 ± 2.4 | +2.0 dB |
| old boost (plain AGC) | −30.4 ± 0.5 | −6.2 dB (it lifted the hiss) |
| speech boost + EQ + LUFS | **−18.1 ± 0.1** | **+5.0 dB** |

### Whisper model

Cleaned ("plain": declicked + de-emphasis + band) audio, beam 5, prompted
with the repeater and nearby licensee calls:

| clip | base.en | small.en |
|---|---|---|
| 000143309Z 29 s | "The purpose of this man is to follow your good will in the security of the community … radio operators to share knowledge …" | "the purpose of this is to foster goodwill in the amateur radio community, promoting amateur radio and allowing amateur radio operators to share knowledge … help others learn about the [hobby] and generate interest. We would also like you to share information from local clubs …" |
| 000223367Z 40 s | "At this time we're going to look for mobile space … Please call." | "ARA has many repeaters linked together, both full-time and [on]-demand … This is the ARA, we are on [AllStar] node 2198, EchoLink node 4112 … At this time, we're going to look for a mobile station." |
| 000703687Z 31 s | (nothing) | "I'll be coming back to you … with your call sign …" |
| 005231119Z 60 s | a decoder loop ("We're going to take a look at what we're going to do" ×8) | "… definitely checking in. Typically it's for about longer than 30 minutes …" |

small.en on the uncleaned audio looped or hallucinated ("It's been a long
week" ×16) and took up to 211 s for a 29 s clip; on the cleaned audio it
took 24–87 s (1.5 cores). medium.en was not tried: the VM has 5.9 GB with
~2.6 GB free and small.en already runs near real time on its CPU share.

Live: a `whisper-clean` service (small.en, 1.5 CPUs, low shares, port
8179) serves only the clean-up re-transcription (`CLEANUP_WHISPER_URL`,
beam `CLEANUP_BEAM`=5), when the live transcription queue is empty and not
within 15 min of a pass; live traffic stays on base.en. If 8179 is down the
clean-up falls back to the live server.
