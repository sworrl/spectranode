// "The math": plain notes on the signal processing the scanner runs, what
// each piece costs and what it bought on this station's hardware. Shown as
// a card on the Scanner page and as "?" buttons next to the numbers they
// explain (mathHelp(key) → openDetail('math', key)).
const MATH_NOTES = {
  pfb: {
    title: 'Polyphase filter bank (channelizer)',
    what: 'One FFT per output sample splits the dongle\'s whole band into equally spaced channels, each already mixed down, filtered and decimated. The voice watch parks on the 462 MHz FRS/GMRS window and watches all 15 channels at once instead of hopping between them.',
    math: 'y_k[n] = Σ_l h[l]·x[nD − l]·e^(−j2πk(nD − l)/M). Fold the L = P·M filter taps into M bins by sample number mod M, then one M-point FFT gives every channel k at once.',
    why: 'A hop scanner spends about 169 ms retuning for 10 ms of looking, so it sees about 6% of the time on any window and misses short keyups. The bank sees 100% of every channel in the window, opens squelch on each one separately, and records several at once if they overlap.',
    cost: '128 channels at 1.024 MS/s cost 9% of one VM core (benchmark), versus 67% for 15 separate mixer and filter chains doing the same job. With the 15 squelch filters on top it measured 15% of a core. A 2.4 MS/s window with 256 channels costs about 25%.',
    here: 'Voice watch (FRS/GMRS windows get every other visit, repeater windows take turns, a busy window gets a longer stay), and the hop scanner when it lands on a window with 3 or more channels. Test: noise reads 0.6 dB at most over 15 channels × 1 s, a 20 dB signal reads 21.2 dB against 21.2 expected, and its 12.5 kHz neighbors read 0.0 dB.',
  },
  stack: {
    title: 'Doppler-tracked stacking (satellites)',
    what: 'Follows the satellite instead of waiting for it to get loud. The ISS downlink slides about 20 kHz across a pass, but the TLE says where it is to within a few tens of Hz, so every slice of the recording is shifted to put the signal in the same place and about 600 FFTs (10 s) are averaged on top of each other.',
    math: 'Averaging K spectra leaves the floor\'s level alone and cuts its scatter by √K, worth about 5·log10(K) dB of detection (about 14 dB at K = 610). A pure tone in one N-point FFT gets 10·log10(N), but the ISS signal is FM, so band power is what gets stacked.',
    why: 'The RTL-SDR floor isn\'t flat. The IF filter ripple and steady spurs don\'t average away, so the pattern is learned from the same recording and divided out first; without that everything "detects".',
    cost: 'About 0.1 CPU core per second of recording, run after the pass on the saved IQ (cmd/satstack). Offline for now: the recorder deletes its IQ after decoding.',
    here: 'On the 24 Oct ISS passes it found the ISS everywhere FM quieting did except the faintest dip (−0.08 dB), plus stretches quieting missed, down to about 14 dB below the noise in an 8 kHz band. The residual offset came out 0 ± 61 Hz, so dongle plus TLE are good to 0.14 ppm. The mirrored Doppler curve finds nothing, which is the check that it really is the ISS.',
  },
  cyclo: {
    title: 'Cyclostationary detection (symbol-rate lines)',
    what: 'Noise has the same statistics all the time. A digital signal repeats its statistics once per symbol, because every symbol is the same pulse shape carrying a different value. Multiplying the signal by a delayed copy of itself turns that repetition into a spectral line at the symbol rate.',
    math: 'R_x^α(τ) = ⟨x[n]·x*[n − τ]·e^(−j2παn)⟩. For noise this averages to zero at every α ≠ 0, however strong the noise, so the line stands out of a floor that keeps falling as 1/N.',
    why: 'Energy detection has to know the noise level to a fraction of a dB. Cyclic detection only needs time. It also hands over the symbol rate (4800 for DMR/P25/YSF/D-STAR, 2400 for NXDN48/dPMR, 1200 for POCSAG/APRS, 6000 for P25 Phase 2), which is most of the way to naming the mode. Squaring the signal (x², x⁴) does the same job for BPSK/QPSK carriers.',
    cost: 'Four FFTs of up to 8 s of channel IQ per capture, well under 100 ms of CPU, run once when the clip closes.',
    here: 'Every NFM capture. Measured on a DMR-like 4FSK test signal with 4 s of IQ: the cyclic line clears 13 dB down to +3 dB in-band SNR and still reads 11 dB at −3 dB, where a channel only rises 1.8 dB above the noise. The discriminator line gives out below about +6 dB, and the 10 dB squelch needs 10 dB.',
  },
  multitaper: {
    title: 'Multitaper spectrum (Thomson, DPSS tapers)',
    what: 'One windowed FFT of noise scatters by about ±5.6 dB per bin. Averaging more FFTs needs more samples. The multitaper estimate gets more averages out of the same samples: it multiplies the block by K different tapers that are orthogonal to each other, takes K spectra and averages them.',
    math: 'S(f) = (1/K)·Σ_k |FFT(v_k·x)|². The tapers v_k are the Slepian sequences, the eigenvectors of a tridiagonal matrix. They are as concentrated as a taper can be inside ±W = NW/N of each bin, so the variance drops by about K for a resolution of 2W.',
    why: 'Floors decide squelch. A floor or a channel level that wobbles less can sit closer to the noise with the same false-trigger rate.',
    cost: 'K FFTs instead of one per block (K = 5 here). On the hop measurement that is 30 FFTs of 4096 points per hop, a few ms per second at 5.5 hops/s.',
    here: 'Test: one block of white noise scatters 5.31 dB with Blackman-Harris and 1.88 dB with 5 tapers. On real ISSRX IQ (250 kS/s, 1220 hop-sized blocks of 6 × 4096) the per-bin scatter went from 2.34 dB to 1.50 dB, and the SNR of empty 12.5 kHz channels from p99.9 1.49 dB / max 1.96 dB to 1.03 / 1.51 dB. That is about 0.5 dB off a noise tail that already sits 3 dB or more under the voice watch\'s 5 dB quieting threshold, so it isn\'t wired into the squelch: the false openings here came from glitches and carriers, not from noise. It is in the library (dsp.Multitaper, Spectrum.LoadLinear) for floors where it does matter.',
  },
  goertzel: {
    title: 'Goertzel tone decoding (CTCSS, DTMF)',
    what: 'The Goertzel algorithm is one DFT bin computed as a two-pole resonator, so checking 50 sub-audible tones or 8 DTMF tones costs 50 or 8 multiply-adds per audio sample, and the bin sits exactly on 67.0 or 1209 Hz instead of the nearest FFT bin.',
    math: 's[n] = x[n] + 2cos(2πf/fs)·s[n−1] − s[n−2];  |X(f)|² = s₁² + s₂² − 2cos(2πf/fs)·s₁·s₂.',
    why: 'The CTCSS tone says which group or repeater you heard (FRS "privacy codes" are CTCSS), and DTMF shows up in repeater control and paging. Both are cheap enough to run on every clip.',
    cost: 'Negligible: under a millisecond per clip.',
    here: 'Every NFM capture: the hit shows the tone (ctcss_hz) and any DTMF digits. Test: 100.0 Hz under voice and noise is found and not confused with 103.5 Hz, and noise alone finds no tone.',
  },
  kurtosis: {
    title: 'Spectral kurtosis (impulse flag)',
    what: 'How peaky each frequency bin is over time. Gaussian noise reads 0, a steady carrier about −1, and impulsive interference (ignition, switching supplies, lightning) reads well above 0.',
    math: 'SK(f) = E|X(f)|⁴ / (E|X(f)|²)² − 2 over short FFT frames.',
    why: 'Tells an RF click storm from a real signal before it costs a capture.',
    cost: 'One pass of short FFTs over the data already in hand.',
    here: 'In the DSP library (dsp.SpectralKurtosis) with tests; not yet wired into a squelch decision.',
  },
  classify: {
    title: 'Digital mode classifier',
    what: 'When a capture ends, its channel IQ (32 kS/s) is checked for a symbol-rate line (cyclic and discriminator), the discriminator is sampled at that rate and fit with 2 and 4 levels (2FSK/GMSK vs 4FSK), the power envelope is checked for 30 ms TDMA bursts (DMR mobiles), and the audio for AFSK pairs (APRS, NOAA SAME), keyed tones (CW IDs) and DTMF.',
    math: 'Family from symbol rate, level count, outer deviation and TDMA, e.g. 4FSK 4800 with a 16.7 Hz burst line → DMR; 2-level 4800 under ±2 kHz → D-STAR; 2-level 512/1200/2400 over ±2.5 kHz → POCSAG.',
    why: 'Names the mode before a decoder runs, picks the right decoder, and keeps digital hits away from whisper (which would only hallucinate on them).',
    cost: 'Under 100 ms per clip. The decoder (dsd-fme, multimon-ng or direwolf\'s atest) then runs as a subprocess on a queue, one at a time.',
    here: 'Confidence is the classifier\'s until a decoder finds frame sync, then 0.99. Encryption is reported (ALG ID, key ID) and never decrypted.',
  },
  vad: {
    title: 'Noise squelch and voice check',
    what: 'With no carrier, an FM discriminator puts out pure noise spread evenly to half the sample rate. Any carrier quiets it, because the discriminator follows the carrier instead. The voice watch measures the discriminator\'s power in 4 to 6 kHz (above speech, inside the channel) against what pure noise gives there, and opens on the drop, like a real FM radio. Then it checks the audio for voice: pitch (a normalized autocorrelation peak at 80 to 400 Hz), a peaky spectrum (low spectral flatness, where hiss and data are flat), syllables (loudness swinging 2 to 8 times a second) or a CTCSS tone.',
    math: 'quieting = 10·log10(P_noise,4–6k / P_measured,4–6k); voiced frame = max over τ of r(τ) ≥ 0.5 with flatness = geomean(P)/mean(P) ≤ 0.3; lock when 3 of the last 15 frames (300 ms) are voiced, or a CTCSS tone stands 12 dB over the others.',
    why: 'A power squelch can\'t tell a carrier from a glitch. On this station a dropped USB transfer is a step in the IQ stream whose energy falls off as 1/f² from DC, and it opened every FRS channel near the tuning at once: 60 false 2 s "voice" hits in an hour, 54 of them identical. A glitch doesn\'t quiet a discriminator, and it isn\'t voiced.',
    cost: 'A 63-tap band-pass and the discriminator on every watched channel, all the time (about 32k samples/s each); the voice features run only on channels that have opened.',
    here: 'Test: 10 s of noise on 15 channels peaks at 1.8 dB of quieting (opens at 5 dB, holds down to 2.5 dB); voice reads 5.9 dB at CNR 5 dB and 11.7 dB at CNR 10 dB; a voiced transmission opens in 40 ms and is confirmed 40 ms later. A synthetic stream glitch is caught by the wideband guard (many channels up in one 20 ms block).',
  },
  lock: {
    title: 'Lock and release (state machine)',
    what: 'Each channel goes idle → candidate (noise squelch open) → locked (voice or tone confirmed within 300 ms) → hang (carrier gone; keep listening 1.5 s for the reply or the repeater tail) → idle. A candidate that never sounds like voice becomes "data" and goes to the digital classifier; if it isn\'t digital either, it\'s dropped and counted.',
    math: 'A turn ends after 300 ms below 2.5 dB of quieting. The last 400 ms of audio are held back, so the end of the clip can be cut at the last quieted block (the unkey noise burst never makes it in). A CTCSS reverse burst, a 120 to 180° phase flip of the tone that radios send at unkey, is caught with a 100 ms phase tracker and ends the turn at once.',
    why: 'Clips start with the first word and end at the last one, one per turn, with the turns of a conversation grouped (same channel, gaps under the hang time). Only voice goes to whisper.',
    cost: 'Bookkeeping per 20 ms block, plus the voice features while a channel is open.',
    here: 'Hits carry a "vad" record (verdict, lock time, voiced share, flatness, syllabic share, quieting, tone, what ended it, how much tail was cut) and a conversation id.',
  },
  retune: {
    title: 'Marked retunes',
    what: 'After a retune, the samples from the old frequency keep arriving for a while through the USB and TCP buffers. The scanner used to throw away a fixed amount (two 256 KiB transfers plus 60 ms). Now each retune is wrapped in the RTL2832U\'s test mode, which puts a byte counter into the stream exactly where the retune happened, so everything after the counter is on the new frequency.',
    math: 'test mode on → set frequency → test mode off; discard up to the end of the counter run (48+ bytes counting up by one, which real IQ never does) plus 3 ms for the PLL.',
    why: 'The discard is exact instead of a guess: never too short (old-frequency samples triggering the squelch) and no longer than it has to be.',
    cost: 'Two extra commands per retune and a byte compare on the first few hundred kB.',
    here: 'Measured on VOICERX: the dead time is mostly rtl_tcp\'s 256 KiB transfers in flight, so it scales with 1/sample rate. The live medians per rate are on the Voice watch card.',
  },
  schedule: {
    title: 'Activity-weighted revisits',
    what: 'The 462 MHz FRS/GMRS window gets every other visit (10 s). The other windows share the rest: each has an activity score (+1 per kept transmission, halving every 15 minutes), and the next one visited is the most overdue against a target revisit time that shrinks with activity, from 60 s for a quiet window down to 10 s for a busy one, with a longer stay (2 s up to 8 s) for busy ones.',
    math: 'next = argmax_w (time since last visit) / max(10 s, 60 s / (1 + score_w)).',
    why: 'Busy repeaters get looked at more often without starving the quiet ones, and the main FRS/GMRS window keeps about 85% of the time.',
    cost: 'Nothing measurable.',
    here: 'The Voice watch card shows, per window, the visits, the average and longest revisit, and the share of time it was being listened to.',
  },
  autolock: {
    title: 'Automatic lockouts',
    what: 'A channel that keeps opening without voice or data (a birdie, a dead carrier, an impulsive interferer) is locked out for 30 minutes, doubling each time up to 4 hours. Six such openings in 30 minutes, or a minute of carrier with no voice in 10 minutes, trips it. Spectral kurtosis tags impulsive ones.',
    math: 'SK(f) = E|X|⁴ / (E|X|²)² − 2: about 0 for noise, −1 for a steady carrier, well above 0 for clicks.',
    why: 'Keeps a stuck carrier from holding the dongle.',
    cost: 'Only on openings that were rejected.',
    here: 'Listed on the Voice watch card with a Clear button.',
  },
  overload: {
    title: 'Overload, ghosts and gain',
    what: 'An RTL-SDR has an 8-bit ADC. A 2 W handheld near the antenna drives it into clipping, and clipping makes intermodulation everywhere in the window: at 14:42 a T801 quieted all 15 FRS/GMRS channels at once for 29 s, each with a different fake tone, and at 14:24 its intermod opened a channel 75 kHz away. Now a mass opening (a third of the channels or 4+ quieted together) is one transmission on the strongest channel; while the ADC clips, anything 25 dB under the strongest channel is dropped; a neighbour within 30 kHz 20 dB under it is dropped unless its own quieting and its own different CTCSS/DCS code say it is a separate radio. The gain steps down one R820T notch after 300 ms over 0.5% clipping, but stops after two steps that don\'t cut the clipping (a radio centimetres away overloads the tuner ahead of the gain stage, and at 16:44 the old rule walked down to 1.4 dB with clipping still at 85%). It comes back once the band is clean for twice as long as the overload lasted (20 s to 3 min), then one notch every 10 clean seconds. A little clipping (0.05 to 0.5%) pauses that clock instead of restarting it; before, a single such block on any of the six windows restarted 3 minutes, one notch at a time, so a 5-second key-up could leave the radio 12 dB deaf for 18 minutes or more.',
    math: 'clip = share of u8 samples at 0 or 255; ghost(c) = mass ∨ (clipping ∧ SNR_c < SNR_lead − 25) ∨ (|Δf| ≤ 30 kHz ∧ SNR_c < SNR_lead − 20 ∧ ¬independent).',
    why: 'The real close-range T801 transmissions measured 73 to 88% clipping; their ghosts were what the hit list filled up with.',
    cost: 'A byte compare per sample and a few comparisons per block.',
    here: 'Tested on the real events\' numbers from the hit log. Gain changes are logged and shown on the Voice watch card.',
  },
  echoes: {
    title: 'Echoes: images, intermod, harmonics, splatter',
    what: 'One strong real signal shows up in places it isn\'t. Our receiver makes most of these: the mirror image (I/Q mismatch, at 2 × centre − f), the tuner image (the R820T\'s 3.57 MHz IF, from a signal 7.14 MHz above the tuning), intermod (two strong signals mixing, at 2f1 − f2) and clipping junk. The transmitter makes its harmonics (2f, 3f) and most of its splatter into the next channels. The voice watch names each opening it sets aside, with the signal that made it, and marks on the spectrum where the strong signal\'s echoes should land.',
    math: 'image = 2·fc − f; tuner image = 2·(fc + 3.57 MHz) − f; IMD3 = 2·f1 − f2; harmonics n·f. An opening within 5 kHz of one, 20 dB or more under its parent, is set aside unless it carries its own different CTCSS/DCS code (then it\'s kept and flagged). On a strong hit the readout measures each spot as dB under the carrier on the window\'s own 4096-point spectrum; anything within 3 dB of our noise reads as "at least this far down".',
    why: 'The 2.4 MS/s window at 146.015 MHz puts 146.760\'s mirror exactly on 145.270, a channel it also watches. FRS windows are tuned below the channel cluster, so their mirrors land off every channel. With clipping, the readout says the numbers are our receiver\'s limit, not the radio\'s.',
    cost: 'A few comparisons per block; the readout is a band sum per product four times a second while a strong signal is locked.',
    here: 'Hit badges and detail, the Echoes card on the Scanner page, dashed lines on the spectrum, and the readout on strong transmit-test catches. Harmonics are only checked passively, if another dongle happens to be tuned there.',
  },
  dcs: {
    title: 'CTCSS vs DCS',
    what: 'CTCSS is one steady tone (67.0 to 254.1 Hz); DCS sends a 23-bit Golay codeword over and over at 134.4 bit/s in the same band. The bottom CTCSS tones are only 2.3 Hz apart, so the tone check now looks at 1 s (a Hann window resolves ±2 Hz), needs the tone to hold 40% of the 60 to 260 Hz band (a DCS bit stream spreads over it), and needs the same tone in 5 checks 100 ms apart. DCS is sliced into bits and matched against the 104 standard codes.',
    math: 'DCS: bit = sign(x[t]) at t = (k + ½)/134.4 s; a code needs ≥ 4 matching 23-bit windows in 2 s; cyclic shifts mean some codes also read as others (D023 = D340 = D766).',
    why: 'The 0.4 s look read Motorola\'s 67.0 Hz as 69.3 Hz, which isn\'t one of its 38 codes.',
    cost: 'Goertzel bank once per 100 ms, DCS slicing once per 200 ms, only on open channels.',
    here: 'The tone fix is tested on synthetic 67.0/69.3/71.9 Hz tones and a DCS stream. DCS decoding is self-consistent on synthetic codewords but not yet checked against a real DCS radio (the saved WAVs are band-passed above 300 Hz, so the next T801 test with a privacy code 39 to 121 will tell).',
  },
  bocpd: {
    title: 'Change points on the mapping sweeps (BOCPD)',
    what: 'The occupancy map says how busy a slice is by hour. This says when something changed for good: a carrier that came up and stayed, or one that went quiet. For every 100 kHz bin that ever stood 10 dB over the floor, it keeps a running guess of how many sweeps ago the bin\'s current level started, and flags the sweep where a new level began.',
    math: 'P(r_t = r+1) ∝ P(r_{t−1} = r)·π(x_t | that stretch)·(1 − 1/λ);  P(r_t = 0) ∝ π₀(x_t)/λ. π is a Student-t from a Normal–Gamma stretch, λ = 1000 sweeps. A change counts when, 3 sweeps later, the chance a stretch began there is over 60%.',
    why: 'A plain "last 3 sweeps vs the 10 before" test fires every time an intermittent channel keys up. Bayesian online change-point detection (Adams & MacKay 2007) only fires when the level settles somewhere new.',
    cost: '2.7 s over 112 full sweeps (202 candidate bins), recomputed only when a new sweep lands.',
    here: 'On the 23–24 Oct sweeps: 26 changes. Twelve of them are the 23 Oct 09:03–09:29 move of the antenna outside (NOAA 162.550 down 9 dB, two FM stations up out of the floor). The 24/7 FM carriers showed no change. The plain detector fired 42 on/off changes where this fired 7. Shown under "Changes over time" on the Scanner page.',
  },
  whisper: {
    title: 'Whisper: hallucination filter, confidence, call-sign fixes',
    what: 'Whisper writes fluent text even when there\'s no speech. The scanner now asks whisper for its own per-segment numbers and uses them: segments it thinks are silence, loops where it repeats itself, and stock phrases it makes up on noise ("thank you", "thanks for watching") get dropped, and what\'s left gets a confidence score. A call sign one character off the one the database has for that frequency gets fixed (KWM35 to KWN35).',
    math: 'Drop if p(no speech) > 0.6 and mean log p < −1; deloop if len(text)/len(zlib(text)) > 2.4; confidence = exp(mean over words of log p(word)), words under 35% are underlined.',
    why: 'Whisper\'s own numbers were already in the reply. The scanner also now runs the weather parser\'s fixes for the NWR voice ("Eyes in the mid 60s", "winds surround", "2.38" for dew point 38) on the shown NWR transcript, not just on what it parses, and lists each change.',
    cost: 'Nothing on the whisper server (it already computes these, the scanner was throwing them away). Microseconds in Go.',
    here: 'Measured on 30 NOAA clips against the NWS forecast text they read (1952 words): WER 9.5% today, 8.1% with the NWR wording fixes (13 clips better, 0 worse). The filter dropped nothing from real speech, and caught 1 decoder loop in the 534 stored transcripts ("And then, the sun is coming." six times). The station ID came out KWM35 in 8 of 8 announcements; now KWN35 in 8 of 8. The confidence is a soft hint: underlined words were wrong 41% of the time against 9.5% overall, but they are only 4% of the mistakes. A domain prompt made it worse (+3.7 points, 15 clips worse, 5 better), so it is off.',
  },
  itm: {
    title: 'Longley–Rice (ITM), checked against Deygout',
    what: 'The NTIA Irregular Terrain Model, the FCC and NTIA workhorse for VHF/UHF coverage, ported from NTIA\'s public-domain code. It works out effective antenna heights from the terrain under each end, how rough the terrain is, ground reflection when the path is clear, a blend of round-earth and knife-edge diffraction past the horizon, and troposcatter far out.',
    math: 'Loss = free space + A_ref(d) − variability; A_ref is two-ray (line of sight), w·A_smooth-earth + (1 − w)·A_knife-edge (diffraction) or the troposcatter line, joined where they cross.',
    why: 'It is the standard model, so it was worth checking whether it beats free space + Deygout here. It matches NTIA\'s own test cases to 0.01 dB.',
    cost: 'Under a millisecond per path.',
    here: 'It doesn\'t beat Deygout at this site. On the 23 Oct outdoor FM survey (24 stations) the measured minus predicted spread, 10th to 90th percentile, was 26.8 dB with Deygout and 68.9 dB with ITM; on the WV FM survey 27.4 vs 72.0 dB. The station\'s horizon is 2–8° up a nearby slope, outside the geometry ITM was fitted on, and it puts 32–47 dB too much loss on the Pittsburgh stations. So Deygout stays the default. ITM shows next to it on every path and its spread is listed on every calibration group, in case a new spot changes that.',
  },
  locate: {
    title: 'Placing sensors from signal strength',
    what: 'A meter or weather station doesn\'t move, so every time the station hears it from a different spot, its signal strength says roughly how far away it is. Enough spots and the rings cross. The fit gives a best guess and a 95% ellipse, and both are labeled as an estimate.',
    math: 'RSSI = P0 − 10·n·log10(d) + noise, n = 3, one P0 per dongle; grid search then Gauss–Newton; the ellipse is the spread of the likelihood surface around the best fit.',
    why: 'The local Gauss–Newton ellipse is overconfident: a straight drive past a meter fits it on either side of the road. On a synthetic drive the local ellipse said 68 × 53 m for a fit that was 291 m off (the mirror image). The likelihood-surface ellipse said 516 × 71 m and held the truth in 50 of 50 drives.',
    cost: 'About 0.2 s per sensor, cached until a new sighting arrives.',
    here: 'No estimates yet: every sighting so far is from one spot, and rtlamr (the meter decoder) doesn\'t report a signal level, only rtl_433 does. Each sensor\'s detail says which one is missing. If you pin a sensor, the estimate is checked against your pin.',
  },
  vadstat: {
    title: 'Statistical voice detectors (staged, not live)',
    what: 'Two detectors from the speech literature, benchmarked against the voice watch\'s voiced/flatness rule on the station\'s clips: Sohn\'s likelihood ratio with an HMM hangover, and long-term spectral divergence (LTSD). Both compare each frame\'s spectrum to a tracked noise spectrum.',
    math: 'Sohn: Λ_k = exp(γ_k·ξ_k/(1+ξ_k))/(1+ξ_k), geometric mean over bins, L_t = (a01 + a11·L_{t−1})/(a00 + a10·L_{t−1})·Λ_t. LTSD = 10·log10(mean_k max_{±6 frames}|X_k|² / N_k²).',
    why: 'At the same 4% false alarms on data bursts, the rule caught 22% of NOAA speech frames, Sohn 40% and LTSD 49%, and both told every NOAA clip from every data clip (the rule missed 5%). Sohn costs 52 µs a frame against 335 µs for the rule\'s autocorrelation.',
    cost: 'One 512-point FFT per 20 ms frame per channel.',
    here: 'Not wired in yet: they detect "signal over noise", not "voice", so on their own they pass FSK data. The plan is to keep the voicing rule as the gate and let Sohn fill the frames it misses. The speech set is one synthetic voice at high SNR; FRS thresholds need labeled clips first.',
  },
  enhance: {
    title: 'De-emphasis and noise reduction before whisper (tested)',
    what: 'NFM transmitters boost highs at 6 dB per octave and the scanner\'s NFM path doesn\'t undo it, so clips are tilted bright. Tested: a 750 µs de-emphasis with a 250 Hz high-pass in front of whisper, and log-MMSE noise reduction (Ephraim & Malah).',
    math: 'De-emphasis: y[n] = y[n−1] + (x[n] − y[n−1])·(1 − e^(−1/(τ·fs))). Log-MMSE: G = ξ/(1+ξ)·exp(½·E1(ξγ/(1+ξ))).',
    why: 'Speech enhancement is supposed to help on noisy audio, but recognizers are thrown off by its artifacts more than by the noise it removes (Iwamoto 2022). Worth checking on this station rather than assuming.',
    cost: 'A few ms per clip for de-emphasis, about 0.6 s of one core per minute of audio for log-MMSE (benchmark, VM under load).',
    here: 'Neither helped on the NOAA clips: de-emphasis 9.53% to 9.38% WER (within noise: 9 clips better, 4 worse), log-MMSE 9.53% to 10.30% (worse). Not used. De-emphasis can be turned on with WHISPER_DEEMPH_US=750 to try on weak handhelds, which have no reference text to measure against yet.',
  },
  skipped: {
    title: 'Left out, and why',
    what: 'Sequential squelch (SPRT, CUSUM) and eigenvalue sensing: both need raw IQ or the 32 kS/s discriminator, and the station keeps neither, so there was nothing real to test them on. Bandit scheduling for the hop scanner: scoring a new policy needs to know what the windows had while the scanner was elsewhere, which the hits can\'t say. Compressed sensing: needs a sub-Nyquist front end, the dongle samples at Nyquist. IMM tracking for aircraft: readsb already sanity-checks positions and they arrive about twice a second. ML modulation classifiers: the published ones are trained on synthetic RadioML data at fixed SNRs and want a Python/ONNX runtime. They can\'t be verified here on real captures any better than the frame-sync check the decoders already do, so they don\'t earn their place. Kalman carrier tracking: the capture AFC already holds NFM carriers to a few Hz, and the satellite track comes from the TLE. LoRa: its 125 kHz chirps are wider than the 32 kS/s channel this classifier sees; the LoRa node (Meshtastic) decodes them with real hardware.',
    math: '', why: '', cost: '', here: '',
  },
};

function mathHelp(key) {
  return h('button', { class: 'mhelp', title: (MATH_NOTES[key] || {}).title || 'how this works', onclick: (e) => { e.stopPropagation(); openDetail('math', key); } }, '?');
}

function mathNoteEl(k, n) {
  const row = (label, text) => text ? h('div', { class: 'mn-row' }, h('b', {}, label), h('span', {}, text)) : '';
  return h('div', { class: 'mn' },
    h('h3', {}, n.title),
    h('p', {}, n.what),
    n.math ? h('div', { class: 'mn-math mono small' }, n.math) : '',
    row('Why it helps', n.why), row('Cost', n.cost), row('Here', n.here));
}

DETAIL.math = async (key) => {
  const keys = key && MATH_NOTES[key] ? [key] : Object.keys(MATH_NOTES);
  $('d-title').replaceChildren(keys.length === 1 ? MATH_NOTES[keys[0]].title : 'The math');
  $('d-body').replaceChildren(h('div', { class: 'mn-list' }, ...keys.map(k => mathNoteEl(k, MATH_NOTES[k]))),
    keys.length === 1 ? h('p', { class: 'small' }, h('a', { href: '#', onclick: (e) => { e.preventDefault(); openDetail('math', 'all'); } }, 'All the notes')) : '');
};

// The Scanner page card: one line per technique, click for the note.
function renderMathCard() {
  const el = $('sc-math'); if (!el || el.dataset.done) return;
  el.dataset.done = '1';
  el.replaceChildren(h('h2', {}, 'The math'),
    h('p', { class: 'small muted' }, 'What the scanner\'s signal processing does, what it costs and what it measured on this hardware.'),
    h('div', { class: 'mn-index' }, ...Object.entries(MATH_NOTES).map(([k, n]) =>
      h('button', { class: 'mn-item', onclick: () => openDetail('math', k) }, h('b', {}, n.title), h('span', { class: 'small muted' }, n.what.split('. ')[0] + '.')))));
}
