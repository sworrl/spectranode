# Signal math: what the literature offers this station, and what it measured

October 2026. Every technique below was checked against what SpectraNode
actually runs on: three 8-bit RTL-SDR dongles (R820T, 2.4 MS/s), whisper.cpp
`base.en` on a shared 4 vCPU VM, and the recordings the station already
keeps. Numbers are from the station's own clips, sweeps and surveys unless
a line says "synthetic". When something didn't beat what's there, it says
so and it isn't wired in.

Where the data came from:

- 1595 hits in `scanner/hits.jsonl`, 405 kept clips (262 NOAA Weather Radio
  KWN35 at 162.475 MHz, 143 FRS/GMRS, aviation, marine, CB, of which 29 are
  clips the digital classifier called data: P25, NXDN, 4–9 kS/s bursts).
- NWS zone forecasts (ZFP) for Monongalia, WVZ509, 22–24 Oct, 29 issuances,
  from api.weather.gov. NWR's synthetic voice reads them almost word for
  word, so they are the reference text for word error rate.
- 112 mapping sweeps (24–1700 MHz, 100 kHz bins) from 23–24 Oct.
- The 23 Oct FM and NOAA surveys behind the link calibration.
- 4771 sensor sightings in `sensors.json`.

Harnesses (all Go, all skipped unless pointed at the data):

| What | Where | Run |
|---|---|---|
| Place names: lexicon build, correction, names prompt | `internal/places`, `internal/asr/places_eval_test.go` | see 1f |
| Whisper variants, WER, hallucinations, confidence | `internal/asr/eval_test.go` | `SN_ASR_EVAL=/data SN_ASR_REF=… SN_WHISPER=… SN_ASR_CACHE=… go test -run RealClips ./internal/asr` |
| VAD on real clips | `internal/dsp/vadbench_test.go` | `SN_VAD_EVAL=/data SN_VAD_WORDS=<cache>/base go test -run VADReal ./internal/dsp` |
| Change points on sweeps | `cmd/scanner/mapchange_test.go` | `SN_MAP_EVAL=/data/mapping go test -run MapChangesReal ./cmd/scanner` |
| Sensor placement | `cmd/scanner/sensorlocate_test.go` | `SN_SENSOR_EVAL=/data/scanner/sensors go test -run SensorLocateReal ./cmd/scanner` |
| ITM vs Deygout on surveys | `cmd/rfpath` | `rfpath stations -survey <id> -model itm` and `-model deygout` |

---

## 1. Transcription

### 1a. Hallucination filtering and confidence: wired in

Papers:
- Radford, Kim, Xu, Brockman, McLeavey, Sutskever 2022, "Robust Speech
  Recognition via Large-Scale Weak Supervision", arXiv:2212.04356 (ICML
  2023). The reference decoder's fallback rules: compression ratio > 2.4,
  average log-probability < −1, no-speech probability > 0.6.
- Barański, Jasiński, Bartolewska, Kacprzak, Witkowski, Kowalczyk 2025,
  "Investigation of Whisper ASR Hallucinations Induced by Non-Speech
  Audio", ICASSP 2025, arXiv:2501.11378. A "bag of hallucinations": on
  non-speech audio 24.8% of outputs were "thank you", 10.3% "thanks for
  watching", then "so", "the", "you"... Delooping plus BoH removal cut WER
  on their non-speech set from 104.8% to 17.1%.
- Koenecke, Choi, Mei, Schellmann, Sloane 2024, "Careless Whisper:
  Speech-to-Text Hallucination Harms", FAccT 2024,
  doi:10.1145/3630106.3658996. About 1% of transcripts had invented whole
  phrases, more where there were long non-speech stretches.

Math: per segment, drop if `p_nospeech > 0.6 ∧ avg_logprob < −1`;
deloop if `len(text)/len(zlib(text)) > 2.4`; drop a whole transcript that
is only a stock phrase when its `avg_logprob < −0.4` (always for "thanks
for watching" and the like). Confidence = geometric mean of the kept word
probabilities, `exp(mean log p_w)`; words under 0.35 are listed.

Why it fits: whisper.cpp's server already returns these numbers in
`verbose_json`; the scanner was asking for plain `json` and throwing them
away. Cost: nothing extra on the server, microseconds in Go.

Measured: see section 1e.

### 1b. Domain prompt: see 1e for the decision

Paper: Wang et al. 2025, "Improving Rare-Word Recognition of Whisper in
Zero-Shot Settings", arXiv:2502.11572. A biasing prompt cut rare-word
error from 23.7% to 18.0% averaged over 11 sets, but raised overall WER
on 6 of 11, because whisper's prompt slot was trained on the previous
segment's transcript, not on word lists. So the prompt here is written as
a previous NWR broadcast ("This is NOAA Weather Radio, KWN35. For
Morgantown ... dew point 38 ... Wind calm."), built from the matched
transmitter's call sign and name.

### 1c. Pre-processing: FM de-emphasis, log-MMSE: see 1e

- FM pre-emphasis: land mobile, amateur and NWR transmitters boost voice at
  6 dB/octave from about 200–300 Hz (TIA-603; Nautel's NG300 NWR
  transmitter sheet: 200 Hz–5 kHz), a 530–750 µs network. The scanner's NFM
  path has no de-emphasis (capture.go only de-emphasises WFM), so stored
  clips are tilted up 6 dB/octave. Tested: one-pole 750 µs de-emphasis plus
  a 4th-order 250 Hz high-pass (CTCSS out), applied only to what whisper
  gets.
- Log-spectral MMSE: Ephraim & Malah 1984, IEEE TASSP 32(6),
  doi:10.1109/TASSP.1984.1164453 (MMSE-STSA and the decision-directed ξ);
  Ephraim & Malah 1985, IEEE TASSP 33(2), doi:10.1109/TASSP.1985.1164550
  (log-MMSE). `G = ξ/(1+ξ)·exp(½E1(v))`, `v = ξγ/(1+ξ)`. Noise PSD from a
  low quantile of each bin over the clip (Stahl, Fischer & Bippus 2000,
  ICASSP pp. 1875–1878, the offline cousin of Martin's minimum statistics,
  doi:10.1109/89.928915). Gain floor −15 dB and 20% of the input added back,
  because Iwamoto et al. 2022 (Interspeech, arXiv:2201.06685) found
  enhancement artifacts, not residual noise, are what hurt recognizers.
  Test (synthetic harmonic syllables, no input added back): SNR 5.6 → 15.3 dB, noise-only
  stretches down 14.2 dB.

### 1d. Call-sign and vocabulary post-correction: wired in

- A call-sign-shaped token one character off the call sign the database
  has for the frequency (Levenshtein distance 1) becomes that call sign;
  a spacing-only difference ("KD8 ABC") is joined. Nothing is invented: no
  known call within one edit, no change. Every fix is listed on the hit
  with the raw transcript kept.
- NATO phonetic runs of 3+ words that spell a US ham or NWR call shape
  become the call sign, on ham channels only.
- NWR wording: the weather view already had a list of the NWR voice's
  steady whisper errors ("Eyes in the mid 60s", "winds surround", "2.38"
  for "dew point 38", in `internal/wx/normalize.go`) but only used it for
  parsing; the shown transcript kept the errors. It now runs on NWR
  transcripts too, and each changed run of words is listed as a fix. A
  separate rule list built from the 23 Oct errors was dropped as a
  duplicate of it.
- Measured: the NWR station ID ("This is NOAA Weather Radio, KWM35,
  operating on 162.475 MHz") is the only call-sign traffic in the data;
  see 1e for the before/after. There is no phonetic-alphabet traffic in
  the 1595 hits, so the phonetic rule is unit-tested only.

### 1e. Measured on 30 NOAA clips against the NWS forecast text

Setup: 30 NOAA clips (≤ 65 s, spread evenly over 23–24 Oct), each matched
to the WVZ509 forecast issued before it that it aligns with best; 1952
forecast words scored. Both sides normalized ("5 mph" = "five miles an
hour", "mid 60s" = "mid sixties"). The scored stretch of forecast is the
union of what any variant aligned to, so every variant is scored on the
same words. Δ is against today's pipeline (stored WAV, plain request),
with a paired bootstrap over clips (2000 resamples). Whisper `base.en`,
temperature 0, on the station's hub-whisper.

| Variant | WER | Δ vs today | 95% CI | clips better / worse |
|---|---|---|---|---|
| today (stored WAV, no prompt) | 9.53% | | | |
| + hallucination filter | 9.53% | 0.00 | 0 … 0 | 0 / 0 |
| + call-sign fix | 9.53% | 0.00 | 0 … 0 | 0 / 0 (no station IDs inside the forecast text) |
| + NWR wording fixes (internal/wx normalizer, on the shown text) | 8.09% | −1.40 | −2.22 … −0.73 | 13 / 0 |
| 750 µs de-emphasis + 250 Hz high-pass | 9.38% | −0.18 | −0.77 … +0.55 | 9 / 4 |
| NWR prompt | 13.42% | +3.73 | +1.02 … +7.32 | 5 / 15 |
| de-emphasis + prompt | 12.55% | +2.99 | +0.73 … +5.85 | 7 / 14 |
| log-MMSE | 10.30% | +0.71 | −0.22 … +1.91 | 5 / 7 |

Other measurements:

- Hallucination filter on speech: nothing dropped from any of the 150
  transcripts (30 clips × 5 decodings). On the stored corpus (534
  non-empty transcripts) it finds 1 decoder loop, on a NOAA clip: "And
  then, the sun is coming." six times in a row, collapsed to one. No
  transcript was a lone stock phrase.
- On the 29 clips the digital classifier called data, whisper wrote only
  tags ("(audience applauding)", "(crowd cheering)", "[MUSIC PLAYING]"),
  which the old tag cleanup already removed, on 24 of them. The other 5
  are real speech ("Dogs cats playing together in the streets is
  pandemonium.", "Operation Chicken Scratch is now in effect.", a "10-10 I
  got bacon" exchange on two channels at once), all with the dongle's IQ
  clipping at 74–88%. The classifier is calling overloaded FM voice
  "data" or "P25 Phase 2", and the same transmission lands on 2–4 FRS
  channels at once. That's for the voice-watch work; the filter kept all
  five, correctly.
- Call sign: of the 8 NOAA station IDs ("This is NOAA Weather Radio, …,
  operating on 162.475") in the stored transcripts, whisper wrote KWN35
  right in 0 (KWM35 every time). After the fix: 8 of 8.
- Confidence: the clip score didn't track the clip's WER on this voice
  (Pearson −0.07 over 30 clips). Word level: words under 35% were wrong
  41% of the time (7 of 17) against 9.5% for all words, but they were only
  4% of the errors (7 of 181). So it's shown as "read these words with
  care", not as a grade.
- With the prompt the errors moved: fewer misspelled place names, more
  dropped and swapped words, the same way Wang et al. 2025 saw overall WER
  rise. With log-MMSE the clean NOAA audio lost a little, in line with
  Iwamoto et al. 2022. Neither is used. De-emphasis made no measurable
  difference; it stays available (`WHISPER_DEEMPH_US=750`) for weak NFM
  clips, which have no reference text to measure on yet.

Decision: wired in the hallucination filter, the confidence and uncertain
words, the call-sign fix, and the NWR wording fixes on the shown text. Not
wired: prompt (`WHISPER_PROMPT_NWR=1` turns it on), de-emphasis, log-MMSE.

### 1f. Place names: wired in

Whisper writes the names it doesn't know the way they sound: "Clark's
Berg", "Othew and" (Oakland), "Menonga Hill River", "Catanning"
(Kittanning), "Willing" (Wheeling). `internal/places` is a lexicon of
every name the station can hear on NWR, built once and kept on disk;
`cmd/scanner/places.go` corrects each NWR transcript against it.

Sources, all US federal works (public domain), fetched once into
`DATA_DIR/places/raw` (zip as fetched, the rest zstd) and reused for
180 days; the built lexicon is `DATA_DIR/places/lexicon.json.zst`
(21,262 names, 364 KB). It is built around the station (everything
within 200 km, towns over 10,000 and observation sites to 420 km) and
rebuilt when the station moves 60 km out of it, from the cached files
when offline (8 s).

| Source | What it gives |
|---|---|
| Census 2024 Gazetteer, places and counties | incorporated places, CDPs, counties, positions |
| Census Vintage 2024 population estimates | population (a small prior) |
| USGS GNIS Domestic Names, per state | rivers, creeks, runs, forks, lakes, reservoirs, summits, ridges, communities |
| NWS API forecast zones | zone names ("Eastern Tucker"), ids, offices, observation stations |
| NWS zone forecasts (ZFP), last 8 per office | "Including the cities of ...": the towns the zone header reads |
| NCEI ISD station history + NWS station metadata | ASOS/AWOS sites and the town each goes by |
| NWS NWPS gauges | river forecast points: "Cheat River at Parsons" (river and town, NWS id) |
| frequency database | NWR transmitter sites |

Matching: a name is compared by spelling and by a rough phoneme string
(vowel runs collapse, ph/f, c/k/s, silent e and gh, voiced/voiceless
pairs cost half), plus spoken forms for the abbreviations (St., Mt., Ft.,
Pt.) and the names said far from how they are spelled (Youghiogheny,
Allegheny, Monongahela, Chartiers). Only words in a place slot of NWR's
script are looked at: the round-up ("Clarksburg, clear, 43", "in
Clarksburg, 43 under clear skies"), the hourly report ("at Morgantown,
it was"), county and community lists, "X River/Creek/Lake", "the stage at
X was", "X was 4.2 feet", "X County", and capitalized non-ordinary words
after at/in/near. Each slot only takes the kinds it can hold (a round-up
slot takes observation sites; another town only on a 0.93 match), an
ordinary word (learned from the station's own transcripts: written in
lower case mid-sentence) only in a round-up slot on a 0.8 match, and a
right name anywhere in a slot leaves it alone. Two things are learned
per transmitter from its own past broadcasts, before correction: which
names it reads right (they get the observation-site prior), and the
round-up order. A slot between two names read right takes the name the
order puts there on a loose match (Hagerstown, "Othew and", Cumberland →
Oakland), and overrides a real town the round-up has never read there
only when that order is seen 5+ times at a 90% share. Every change is
listed on the hit ("place name (round-up, obs, 0.95)") and the raw text
is kept; stored transcripts are corrected again from it when the
lexicon or the rules change, the weather picture is parsed again (older
history kept), and codex sentences are corrected in place with
`orig_text` kept. The weather gazetteer and the river grid use the same
lexicon: a gauge reading takes the NWS forecast point's name, river and
id, and one that matches no gauge near the station is dropped.

Measured on every stored NWR transcript (526; KWN35 and KXI73, 22–24
Oct), against hand labels of every misheard name
(`internal/asr/testdata/nwr-place-labels.txt`, 234 phrases, judged by the
round-up's fixed order, the zone header, the river report's gauges and
the station ID). The corrector learns in time order, as the station
does, so each transcript is corrected only with what came before it.
Place-name error = name words in the reference not right in the text.

| | raw whisper | shown before this | + lexicon |
|---|---|---|---|
| KWN35 Morgantown (3759 name words) | 11.9% | 10.2% | 2.5% |
| KXI73 Backbone Mountain (609) | 33.2% | 32.2% | 17.7% |
| all (4368) | 14.9% | 13.3% | 4.6% |

Other word errors against the same references went down, 2137 → 1897
(the shown text before this already had the NWR wording fixes); in 6
transcripts they went up, all alignment shifts or right fixes of
mishearings the labels missed. Caveats: the rules were developed looking
at these same transcripts, and the labels cover what I could judge, so
this is not a held-out number. On the 7 NWR transcripts that came in
after deployment, all 5 place fixes were right. KXI73 stays worse: its
audio is noisier, its transcripts are often unpunctuated, and the station
has only 127 of them to learn its round-up order from. Left wrong:
"Otheland"/"Othewen" outside a learnable position, "Endrelsburg" (and
Rowlesburg), "Dole is" (Dulles), Ombrite (Albright), and anything split
by a comma ("Clark's, Burd").

Names-only prompt (`WHISPER_PROMPT_NWR=names`): the transmitter's learned
names and its zone's towns and counties (94 words). On 30 KWN35 clips
with names (330 name words): place-name error 10.3% without the prompt
and 10.6% with it; after the lexicon 2.4% without and 6.1% with (the
prompt changes how names are misheard into forms the corrector reaches
less often). On the 30 WVZ509 forecast clips (1923 words, 84 forecasts
from api.weather.gov): WER 8.16% → 9.20% raw (Δ +0.98, 95% CI −0.47 …
+2.76; 6 clips better, 10 worse), 6.76% → 7.80% with the wording fixes.
Like the full NWR prompt in 1e, it doesn't pay: not wired (off by
default, available).

Run: `SN_PLACES=<dir> go test -run BuildReal ./internal/places` (build),
`SN_ASR_EVAL=/data SN_PLACES=<dir>/lexicon.json.zst go test -run
RealPlaces ./internal/asr` (stored transcripts), and with `SN_WHISPER`,
`SN_ASR_CACHE`, `SN_ASR_WAVDIR`, `SN_ASR_GAP=25s` and
`SN_ASR_SCHEDULE=http://…:8081/api/schedule` (one clip at a time, none
near a pass) `-run RealPlacesPrompt`.

---

## 2. Voice activity detection: staged for the voice-watch swap-in

Papers:
- Sohn, Kim & Sung 1999, "A statistical model-based voice activity
  detector", IEEE Signal Processing Letters 6(1),
  doi:10.1109/97.736233. Per-bin likelihood ratio
  `Λ_k = exp(γ_kξ_k/(1+ξ_k))/(1+ξ_k)`, geometric mean over bins, with an
  HMM hangover `L_t = (a01 + a11 L_{t−1})/(a00 + a10 L_{t−1})·Λ_t`.
- Ramírez, Segura, Benítez, de la Torre & Rubio 2004, "Efficient voice
  activity detection algorithms using long-term speech information",
  Speech Communication 42(3–4), doi:10.1016/j.specom.2003.10.002.
  `LTSD = 10 log10(mean_k LTSE²(k)/N²(k))`, LTSE the max over ±N frames.
- Martin 2001, "Noise power spectral density estimation based on optimal
  smoothing and minimum statistics", IEEE TSAP 9(5),
  doi:10.1109/89.928915. Here simplified: α = 0.7 smoothing, minimum over
  8 × 0.25 s, bias 2.9 (measured on noise: the tracker's mean is 0.346 of
  the true noise). At α = 0.85 the smoothed periodogram was still at 9% of
  a word's level 300 ms into a pause and the "noise" rode on the speech.

Code: `internal/dsp/vadstat.go` (`SohnVAD`, `LTSD`, `NoiseTracker`). Not
wired: `vad.go`, `voicelock.go` and `chanwatch.go` belong to the voice-watch
work.

Measured (`vadbench_test.go`): 68 NOAA clips with whisper word timestamps
as frame labels (a 20 ms frame inside a word is speech, ≥ 250 ms from any
word is a pause), 29 data clips (all non-speech). Same 300–3600 Hz audio
the voice watch sees. Each continuous detector's threshold is set so it
flags the same share of data frames as the vad.go rule (4.0%):

| Detector | speech frames | NOAA pause frames | data frames | frame AUC speech vs data | clip AUC NOAA vs data |
|---|---|---|---|---|---|
| voiced + flatness (vad.go rule) | 22.3% | 10.3% | 4.0% | 0.592 (binary) | 0.950 |
| Sohn LR + HMM | 39.6% | 19.2% | 4.0% | 0.735 | 1.000 |
| Sohn LR, no hangover | 39.6% | 19.2% | 4.0% | 0.733 | 1.000 |
| LTSD, N = 6 | 49.3% | 24.0% | 4.0% | 0.793 | 1.000 |

CPU per 20 ms frame (`BenchmarkVADFrame`, VM under load): vad.go features
335 µs (the 80–400 Hz autocorrelation over 640 samples), Sohn 52 µs.

What it means: at the same false-alarm rate on data, LTSD finds 2.2× the
speech frames and Sohn 1.8×, and both separate whole NOAA clips from data
clips perfectly where the rule misses 5% (on clip AUC; 5 of the 29 "data"
clips turned out to hold overloaded FM voice, see 1e, so every detector is
charged a little for flagging real speech there). The catch: Sohn and LTSD measure
"signal over noise", not "voice". At Sohn's own default threshold
(`SohnThreshold` 1.5) it flagged 41.6% of data frames, because an FSK burst
is a strong signal. On this data the thresholds that match 4% sit at
log L ≈ 85 and LTSD ≈ 29 dB, which only hold for strong signals like
these NOAA clips. The speech set is also one synthetic voice at high SNR,
and no FRS clip has a label.

Integration note for the voice watch:
1. Keep the voiced/flatness rule as the "is it voice" gate (it is what
   rejects data); use `SohnVAD` as the "is anything there" detector in
   its place for the frames the rule misses: speech = voiced-in-ring OR
   (Sohn log L over its threshold AND the ring had a voiced frame in the
   last 300 ms). That keeps data out and fills the unvoiced consonants
   and weak syllables.
2. Run `SohnVAD` per channel on the same 20 ms blocks
   (`NewSohnVAD(16000, 320)`, `Process(block)`), and let its
   `NoiseTracker` run while the channel is idle so the noise is known
   before the squelch opens (the tracker's first 0.25 s is a plain mean).
3. It costs about a sixth of the current per-frame features, so the
   autocorrelation could run every other block once Sohn is in.
4. Set the threshold on labelled FRS clips before switching (none exist
   yet); the NOAA numbers above don't transfer to weak handhelds.

---

## 3. Detection and squelch: evaluated, not built

- CFAR: Rohling 1983, "Radar CFAR thresholding in clutter and multiple
  target situations", IEEE TAES 19(4) pp. 608–621 (OS-CFAR). The mapping
  detector (`localFloor`: running median over ±20 bins, then a fixed 10 or
  15 dB over it) already is an ordered-statistic CFAR with the median as
  the order statistic. What CFAR theory would add is a threshold from a
  target false-alarm rate instead of a fixed dB; rtl_power's bins are
  averages of many FFTs, so the floor's scatter, not its distribution
  shape, sets that, and the fixed offset is easier to reason about.
  No change.
- SNR wall: Tandra & Sahai 2008, "SNR walls for signal detection", IEEE
  JSTSP 2(1), doi:10.1109/JSTSP.2007.914879. With noise uncertainty x dB an
  energy detector can't go below `SNR_wall = 10 log10(10^(x/10) − 10^(−x/10))`;
  0.5 dB of dongle gain drift gives −6.4 dB. This is why the station
  already leans on FM quieting (a relative measure) and cyclostationary
  lines (no noise level needed) rather than raw energy.
- Eigenvalue sensing (Zeng & Liang 2009, IEEE Trans. Commun. 57(6)
  pp. 1784–1793, arXiv:0804.2960): beats energy detection under noise
  uncertainty when the signal is correlated across samples. Needs raw IQ
  to evaluate; the station keeps none (`scanner/iq` is empty, the
  recorder deletes pass IQ after decoding). Not evaluated.
- Sequential detection for squelch opening (Wald 1945 SPRT, Ann. Math.
  Stat. 16(2), doi:10.1214/aoms/1177731118; Page 1954 CUSUM, Biometrika
  41(1/2), doi:10.1093/biomet/41.1-2.100): would bound the false-open rate
  per hour at a given opening delay. Needs the discriminator's 4–6 kHz
  band (32 kS/s), which isn't stored; clips are 16 kHz audio after a
  3.8 kHz low-pass. Not evaluated; a CUSUM over the noise-squelch quieting
  would be the first thing to try once a day of quieting values is logged.

## 4. Scanning schedule: not built

Restless bandits (Whittle 1988, J. Appl. Prob. 25A, doi:10.2307/3214163)
and Thompson sampling (Thompson 1933, Biometrika 25(3/4),
doi:10.1093/biomet/25.3-4.285; Agrawal & Goyal 2012, arXiv:1111.1797) fit
"which window next" on paper. Evaluating one needs counterfactual data:
what a window had while the scanner was elsewhere. The hits only exist
where the scanner was listening, so a replay can't score a new policy
without a model of the unseen windows. The voice watch's activity-weighted
revisits already behave like a greedy bandit. Compressed-sensing wideband
sensing (Tian & Giannakis 2007, ICASSP) needs sub-Nyquist front ends; the
dongle samples 2.4 MHz at Nyquist, so it buys nothing here.

---

## 5. Change points on the mapping sweeps: wired in

Paper: Adams & MacKay 2007, "Bayesian Online Changepoint Detection",
arXiv:0710.3742. Run-length posterior with constant hazard H = 1/λ:

```
P(r_t = r+1, x_1:t) = P(r_{t−1} = r, x_1:t−1) · π(x_t | stretch) · (1 − H)
P(r_t = 0,   x_1:t) = π₀(x_t) · H
```

π is the Student-t predictive of a Normal–Gamma stretch, π₀ the prior's.

Per 100 kHz bin, x = level over the local floor in each sweep; only bins
over 10 dB in at least 2 sweeps are run. λ = 1000 sweeps, prior μ 0,
κ 0.01, α 1, β 4. A change is reported when, 3 sweeps later, the
posterior of a stretch starting there is over 0.6. Neighbouring bins that
changed the same way in the same sweep merge into one emitter. Sweeps
where more than half of the standing-out bins moved ≥ 6 dB together are
left out as receiver changes.

Measured on 112 sweeps, 23–24 Oct: 202 candidate bins, 26 changes
(4 appeared, 3 gone, 9 stronger, 10 weaker), 2.7 s. Twelve of them land at
13:03–13:29 UTC on 23 Oct, which is when the antenna went outside for the
"out-fm"/"out-full" surveys: 162.550 MHz NOAA down 9 dB, 93.25 and
95.75 MHz FM coming up out of the floor. The aviation channels 126.05 and
127.95 MHz go up in the morning and down in the evening. No one has
labelled the emitters, so the false-alarm check is the 24/7 FM carriers:
on the 2 bins that stood ≥ 15 dB over the floor in 90% of sweeps, zero
changes, same as a plain detector (mean of the next 3 sweeps vs the last
10 crossing the on/off levels). Over all candidates the plain detector
fired 42 on/off changes against BOCPD's 7: it trips every time an
intermittent channel keys up, which the hour-of-day occupancy already
shows.

In the console: Scanner page, "Changes over time" under the mapping
cards (`GET /api/mapping/changes?days=7`).

---

## 6. Propagation: Longley–Rice ITM: built, not the default

Longley & Rice 1968, ESSA Tech. Rep. ERL 79-ITS 67
(doi:10.70220/d3k87mv1); Hufford 1995, "The ITS Irregular Terrain Model,
version 1.2.2: the algorithm". Ported to Go from NTIA/ITS's public-domain
C++ reference (github.com/NTIA/itm, v1.4) in `internal/rfpath/itm.go`,
point-to-point mode: least-squares effective heights, terrain irregularity
Δh, two-ray line of sight, Vogler 3-radii smooth-earth blended with double
knife edge, troposcatter, and the time/location/situation variability. It
matches NTIA's own `p2p.csv` cases to 0.01 dB (230–8800 MHz, 7.8–368 km,
line of sight, diffraction and troposcatter).

Measured against the station's surveys (`rfpath stations`, same dominant
stations for both, measured − predicted after each model's own median
offset):

| Survey | stations | Deygout r | Deygout 10–90% | ITM r | ITM 10–90% |
|---|---|---|---|---|---|
| out-fm (23 Oct, antenna outside) | 24 | 0.69 | −15.6 … +11.2 (26.8 dB) | 0.62 | −29.0 … +39.9 (68.9 dB) |
| wv-fm | 33 | 0.62 | −17.6 … +9.8 (27.4 dB) | 0.59 | −47.3 … +24.7 (72.0 dB) |
| out-noaa | 3 | 0.95 | −6.9 … +3.0 | 0.88 | −9.9 … +28.5 |
| wv-noaa-wide | 4 | 0.80 | −13.8 … +2.1 | 0.71 | −54.6 … +1.6 |

Why it loses here: the receive horizon is 2–8° up a nearby slope (ITM
horizon angles 37–142 mrad), outside the small-angle geometry ITM's
horizon and effective-height terms were fitted on, and ITM put 32–47 dB
too much loss on the 75–100 km Pittsburgh paths. Deygout stays the
default. ITM is computed beside it on every link path
(`/api/link/path` has an `itm` block; `&model=itm` makes it the path loss),
shows as a "Longley–Rice (ITM)" tile with its own warnings, and every
calibration group reports its spread under both models so the comparison
keeps running on new surveys. If the RV parks somewhere open, ITM may win
there; the table will say.

---

## 7. Sensor placement from RSSI: wired in, waiting on data

Rappaport, "Wireless Communications", §4.9 (log-distance, log-normal
shadowing); Patwari, Ash, Kyperountas, Hero, Moses & Correal 2005,
"Locating the nodes", IEEE Signal Processing Magazine 22(4),
doi:10.1109/MSP.2005.1458287.

`RSSI_i = P0_dev − 10·n·log10(d_i) + ε`, n = 3, one P0 per dongle.
Grid search (P0 linear given position) then Gauss–Newton. The 95% ellipse
comes from the second moment of the likelihood surface about the best fit,
not the local Gauss–Newton covariance: a straight drive past a meter fits
it on either side of the road, and the local covariance said 68 × 53 m
for a fit that was 291 m off (the mirror image). From the likelihood
surface: 516 × 71 m, truth inside in 50 of 50 synthetic drives (6 dB
shadowing); a drive that turns the corner: 12 m off.

Real data: no estimate is possible yet. All 4771 sightings are from one
spot (40.4406, −79.9959), and of the 78 meters only the few decoded by
rtl_433 carry a signal level; rtlamr doesn't report one. The sensor detail
says which of the two is missing; once the RV moves, the estimate and its
dashed ellipse appear on the sensor detail and the Ham map, labelled as an
estimate. A user pin, when set, is compared with the estimate (distance,
inside or outside the ellipse), which is the real-data check this needs.

## 8. Aircraft tracking: not built

IMM filtering (Blom & Bar-Shalom 1988, IEEE TAC 33(8),
doi:10.1109/9.1299) smooths and predicts between position reports.
readsb already does CPR decoding with its own speed/position sanity
checks, positions arrive at about 2 Hz per aircraft in range, and the map
draws stored tracks losslessly. There's no gap long enough on this
station's tracks for prediction to show, so no change.

---

## Files

New: `internal/asr/` (whisper client, filter, WER, corrections, prompt,
prep, real-clip eval), `internal/changepoint/`, `internal/locate/`,
`internal/rfpath/itm.go` (+ NTIA test data), `internal/dsp/enhance.go`,
`internal/dsp/vadstat.go`, `internal/dsp/vadbench_test.go`,
`cmd/scanner/mapchange.go`, `cmd/scanner/sensorlocate.go` (each with a test),
`cmd/scanner/transcribe_test.go`,
`cmd/console/linkitm.go`.

Changed: `cmd/scanner/transcribe.go`, `capture.go` (three Hit fields),
`http.go` (two route registrations), `cmd/console/linkmath.go`,
`linkcal.go`, `cmd/rfpath/main.go` (`-model`), console web: `views.js`,
`linkmath.js`, `sensors.js`, `hammap.js`, `mathnotes.js`, `index.html`,
`app.css`.

## Weak FM voice (below threshold)

Click removal, re-demodulation from kept IQ, OM-LSA, buried-speech detection and
whisper on cleaned audio, with the measurements: [weak-fm-voice.md](weak-fm-voice.md).
