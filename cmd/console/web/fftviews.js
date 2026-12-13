'use strict';
// FFT displays and the numbers behind them, added to existing views:
// hit detail (RF snapshot, waterfall, wide view, audio spectrogram), the
// Tests screen (live channel FFT, a spectrum per catch), radio cards (a
// live strip), the live spectrum and scanner views (FFT and hop math),
// pass detail (Doppler shift and rate against the heard windows) and
// signal detail (path loss). Each wraps the original function and adds to
// what it drew, so the original files stay as they were.

const UNCAL = 'Levels are dBFS: relative to the dongle’s full scale at the gain in use. Not calibrated to dBm.';
const BH = { name: 'Blackman-Harris 4-term', enbw: 2.0044, scallop: 0.83 }; // checked in internal/dsp tests

// ---------- snapshots ----------
const SNAP = new Map();
function hitSnapshot(id) {
  if (!SNAP.has(id)) SNAP.set(id, api('api/scanner/hits/' + encodeURIComponent(id) + '/spectrum').catch((e) => { SNAP.delete(id); throw e; }));
  return SNAP.get(id);
}

// snapOverlay: the chart overlay for a catch's channel spectrum (specov.js).
// The floor is the snapshot's own (from the 1 MHz around the channel, per
// channel bin); the threshold is the scanner's squelch margin now.
function snapOverlay(sn, avg, { compact = false } = {}) {
  if (typeof SOV !== 'object') return null;
  const s = sn.stats || {}, f0 = sn.freq_hz, span = sn.stop_hz - sn.start_hz;
  const occ = () => { const m = SOV.cfg().squelch; if (m == null || s.floor_dbfs == null) return null; let k = 0; for (const v of avg) if (v >= s.floor_dbfs + m) k++; return 100 * k / avg.length; };
  return {
    floor: s.floor_dbfs, get margin() { return SOV.cfg().squelch; }, marginName: 'squelch', compact,
    peakHz: s.peak_offset_hz != null ? f0 + s.peak_offset_hz : null, peakDb: s.peak_dbfs, snr: s.snr_db, chans: true,
    get stats() {
      const m = SOV.cfg().squelch, o = occ();
      return compact ? [] : [
        ['floor', fx(s.floor_dbfs, 1) + ' dBFS', 'Per channel bin, from the median of the 1 MHz the dongle saw around the channel.'],
        m != null ? ['threshold', `+${m} dB`, 'The scanner’s squelch margin: channel power this far over the floor opens a capture.'] : null,
        ['peak', fx(s.peak_dbfs, 1) + ' dBFS', 'Strongest averaged bin in the channel.'],
        ['SNR', fx(s.snr_db, 1) + ' dB', 'Peak bin over the floor.'], ['ch SNR', fx(s.chan_snr_db, 1) + ' dB', 'Mean channel power over the floor: what the squelch compares.'],
        o != null ? ['over', fx(o, 1) + '%', `Share of the ${avg.length} display bins (each the mean of several FFT bins) over the threshold.`] : null,
        ['RBW', `${SOV.fmtHz(s.rbw_hz)} / ${SOV.fmtHz(s.bin_hz)} bin`, 'Resolution bandwidth and FFT bin width.'], ['FFT', s.fft, `${s.frames} frames averaged (${s.signal_s} s of signal).`],
        ['window', 'BH4', BH.name], ['span', SOV.fmtHz(span), ''], ['clip', fx(s.clip_pct, 3) + '%', 'Samples with I or Q at 0 or 255 while it was up.'],
      ];
    },
  };
}

function rfPlots(sn, x) {
  const s = sn.stats || {}, f0 = sn.freq_hz, sp = sn.spectrum;
  const marks = [{ x: f0, w: sn.bw_hz, label: `channel ${(sn.bw_hz / 1e3).toFixed(1)} kHz`, color: css('--accent-2') }];
  if (s.offset_hz != null) marks.push({ x: f0 + s.offset_hz, label: `carrier ${fxs(s.offset_hz, 0)} Hz`, color: css('--ok'), row: 1 });
  const avg = snapDB(sp);
  const out = [section('RF spectrum while it was up',
    typeof SOV === 'object' ? SOV.legend() : '',
    spectrumPlot([{ db: snapDB(sp, 'peak'), color: css('--accent-2'), alpha: 0.75, width: 1, kind: 'hold' }, { db: avg, color: css('--accent'), fill: true, kind: 'avg' }],
      { x0: sn.start_hz, x1: sn.stop_hz, rel: f0, marks, overlay: snapOverlay(sn, avg) }),
    h('p', { class: 'small muted' }, `Average of ${s.frames} FFTs (${s.signal_s} s of signal), peak hold in blue. Axis is offset from ${fmtF(f0)}. ${sp.bins} display bins from ${s.fft}-point FFTs at ${(s.fs_hz / 1e3).toFixed(0)} kS/s.`))];
  const wf = sn.waterfall;
  if (wf) {
    const img = heatImage(snapDB(wf), wf.rows, wf.bins, wf.db_min + 8, wf.db_min + 255 * wf.db_step);
    const dur = wf.rows * wf.row_s;
    out.push(section('RF waterfall', heatPlot(img, { x0: sn.start_hz, x1: sn.stop_hz, rel: f0, height: Math.min(220, 40 + wf.rows * 4), yTicks: [{ y: 0, label: '0 s' }, { y: 1, label: dur.toFixed(dur < 10 ? 1 : 0) + ' s' }], vmarks: [{ x: f0 }] }),
      h('p', { class: 'small muted' }, `Top is when squelch opened. ${wf.rows} rows of ${wf.row_s >= 1 ? wf.row_s.toFixed(1) : Math.round(wf.row_s * 1000) + ' ms'} each, ${wf.bins} bins.`)));
  }
  const wd = sn.wide;
  if (wd) {
    const wdb = snapDB(wd);
    out.push(section('What the dongle saw',
      spectrumPlot([{ db: wdb, color: css('--accent'), fill: true }], { x0: wd.start_hz, x1: wd.stop_hz,
        marks: [{ x: wd.channel_hz, label: 'channel', color: css('--accent-2') }, { x: (wd.start_hz + wd.stop_hz) / 2, label: 'LO / DC', color: css('--muted'), row: 1 }, { x: wd.image_hz, label: 'image', color: css('--bad') }],
        overlay: wideOverlay(sn, wdb) }),
      h('p', { class: 'small muted' }, `The full ${((wd.stop_hz - wd.start_hz) / 1e6).toFixed(3)} MHz the dongle sampled. The channel sits ${((wd.channel_hz - (wd.start_hz + wd.stop_hz) / 2) / 1e3).toFixed(0)} kHz above the LO to keep it clear of the DC spike; its mirror across DC is where an IQ imbalance image would land.`)));
  }
  return out;
}

// wideOverlay: the 1 MHz around a catch. Its floor is the snapshot's
// density (dBFS/Hz) times the squelch FFT's noise bandwidth; the peak is the
// strongest of the 256 mean-reduced display bins, since the snapshot keeps
// no full-resolution peak for this view.
function wideOverlay(sn, wdb) {
  if (typeof SOV !== 'object') return null;
  const s = sn.stats || {}, wd = sn.wide;
  const floor = () => { const b = SOV.cfg().sqBinHz; return b && s.floor_dbfs_hz != null ? s.floor_dbfs_hz + 10 * Math.log10(BH.enbw * b) : null; };
  let k = 0; for (let i = 1; i < wdb.length; i++) if (wdb[i] > wdb[k]) k = i;
  const pkHz = wd.start_hz + (k + 0.5) / wdb.length * (wd.stop_hz - wd.start_hz);
  return {
    get floor() { return floor(); }, get margin() { return SOV.cfg().squelch; }, marginName: 'squelch', chans: true,
    peakHz: pkHz, peakDb: wdb[k], get snr() { const f = floor(); return f == null ? null : wdb[k] - f; },
    get stats() {
      const f = floor();
      return [['floor', f != null ? fx(f, 1) + ' dBFS' : null, 'Median bin of the 1 MHz, per squelch-FFT bin.'], ['peak', fx(wdb[k], 1) + ' dBFS', 'Strongest of the 256 display bins (each a mean of several FFT bins).'],
        ['span', SOV.fmtHz(wd.stop_hz - wd.start_hz), ''], ['DC spike', fx(s.dc_spike_db, 1) + ' dB', 'LO bin over the floor.'], ['clip', fx(s.clip_pct, 3) + '%', 'Samples at 0 or 255 while it was up.']];
    },
  };
}

function rfStats(s, x) {
  const mhz = x.freq_hz / 1e6, lam = wavelengthM(x.freq_hz), m = x.match;
  const iq = s.iq || {};
  const carson = s.dev_pk_hz != null && x.mode === 'NFM' ? 2 * (s.dev_pk_hz + 3000) : null;
  const rows = [
    ['FFT size N', s.fft, '', 'Points per FFT. Bigger N gives finer bins and slower updates.'],
    ['Sample rate fs', fx(s.fs_hz / 1e3, 0), 'kS/s', 'Rate of the IQ going into the FFT: the channel after the first decimation stage (1.024 MS/s ÷ 8, or ÷ 4 for WFM).'],
    ['Bin width fs/N', fx(s.bin_hz, 1), 'Hz', 'Spacing between FFT bins.'],
    ['RBW', fx(s.rbw_hz, 1), 'Hz', `Resolution bandwidth = bin width × the window’s equivalent noise bandwidth (${BH.enbw.toFixed(2)} bins for ${BH.name}).`],
    ['Window', 'BH4', '', `${BH.name}: −92 dB sidelobes, ENBW ${BH.enbw.toFixed(2)} bins, scalloping loss ${BH.scallop} dB for a tone halfway between bins.`],
    ['FFT gain', fx(10 * Math.log10(s.fft), 1), 'dB', `10·log10(N) for complex IQ: noise spreads over all N bins, a carrier stays in one. The window takes back ${fx(10 * Math.log10(BH.enbw), 1)} dB.`],
    ['Noise floor', fx(s.floor_dbfs_hz, 1), 'dBFS/Hz', 'Median of the 1 MHz the dongle saw, as a density. Per channel bin: ' + fx(s.floor_dbfs, 1) + ' dBFS.'],
    ['Peak', fx(s.peak_dbfs, 1), 'dBFS', 'Strongest averaged bin in the channel.'],
    ['Peak SNR', fx(s.snr_db, 1), 'dB', 'Peak bin over the noise floor in the same bin width.'],
    ['Channel SNR', fx(s.chan_snr_db, 1), 'dB', 'Mean power across the channel over the floor. The same measure the squelch uses.'],
    ['Occupied BW', s.obw_hz ? fx(s.obw_hz / 1e3, 2) : null, 'kHz', '99 % of the power above the floor sits inside this width (0.5 % cut off each side).' + (carson ? ` Carson’s rule from the measured deviation and a 3 kHz voice top: ${fx(carson / 1e3, 1)} kHz.` : '')],
    ['Carrier offset', fxs(s.offset_hz, 0), 'Hz', 'Mean carrier frequency minus the nominal one, from an FM discriminator on the channel (AFC steering added back). The transmitter and the dongle both contribute; one capture can’t split them.'],
    ['Offset', fxs(s.offset_ppm, 1), 'ppm', `Offset ÷ ${fx(mhz, 4)} MHz. The dongle had ${s.ppm_applied} ppm correction applied, so this is what’s left after it.`],
    ['Peak deviation', s.dev_pk_hz != null ? fx(s.dev_pk_hz / 1e3, 2) : null, 'kHz', '99th percentile of |f − carrier|. Estimate: noise clicks pull it up when the SNR is low. Narrowband FM is ±2.5 kHz, wide ±5 kHz.'],
    ['RMS deviation', s.dev_rms_hz != null ? fx(s.dev_rms_hz / 1e3, 2) : null, 'kHz', 'RMS of the instantaneous frequency around the carrier.'],
    ['Peak bin offset', fxs(s.peak_offset_hz, 0), 'Hz', 'Where the strongest bin sits. On FM that’s usually a sideband, not the carrier.'],
    ['DC spike', fx(s.dc_spike_db, 1), 'dB', 'The LO bin over the floor. The tuner leaks its LO into the ADC; the channel is placed 256 kHz away from it.'],
    ['Image', s.image_db != null ? (s.image_db_is_min ? '≥ ' : '') + fx(s.image_db, 1) : null, 'dB', 'Channel power over the power at its mirror across DC.' + (s.image_db_is_min ? ' The mirror showed only noise, so the real figure is at least this.' : '')],
    ['IQ image limit', iq.image_rej_db != null ? (iq.image_rej_capped ? '> ' : '') + fx(iq.image_rej_db, 1) : null, 'dB', `What the measured IQ imbalance allows: ${fx(iq.gain_imb_db, 2)} dB gain and ${fx(iq.phase_imb_deg, 2)}° phase between I and Q. IRR = (1+2g·cosφ+g²)/(1−2g·cosφ+g²). On an RTL-SDR the RTL2832U splits I and Q digitally, so this is normally near perfect; images you do see come from the tuner’s IF stage.`],
    ['ADC clipping', fx(s.clip_pct, 3), '%', 'Samples with I or Q at 0 or 255. Anything above a few hundredths of a percent means the gain is too high for what’s on the air.'],
    ['Input level', fx(iq.rms_dbfs, 1), 'dBFS', 'Total power at the ADC across the whole 1 MHz, DC removed. An ideal 8-bit ADC has 6.02·8 + 1.76 = 49.9 dB from a full-scale sine to its quantising noise.'],
    ['DC offset', iq.dc_i != null ? `${fx(iq.dc_i * 128, 2)} / ${fx(iq.dc_q * 128, 2)}` : null, 'LSB', 'Mean of I and Q in ADC steps.'],
    ['Wavelength λ', ...fmtLen(lam), `c ÷ f at ${fx(mhz, 4)} MHz.`],
    ['λ/4 whip', ...fmtLen(lam / 4), 'Electrical quarter wave. A real whip is cut a few percent shorter for end effect.'],
  ];
  if (m?.dist_km) {
    rows.push(['Distance', fx(m.dist_km, 1), 'km', `To ${m.callsign || m.name || 'the listed transmitter'}, from the database.`],
      ['Free-space loss', fx(fsplDB(m.dist_km, mhz), 1), 'dB', 'FSPL = 20·log10(d km) + 20·log10(f MHz) + 32.44. No terrain, no earth curvature.'],
      ['Fresnel radius', ...fmtLen(fresnelM(m.dist_km, x.freq_hz)), 'First Fresnel zone at the midpoint: √(λ·d/4). Keep it about 60 % clear for free-space loss to hold.']);
  }
  return section('Measurements', nerdGrid(rows), h('p', { class: 'small muted' }, UNCAL + ' Hover or tap a tile for what it means.'));
}

// ---------- audio spectrogram ----------
const AUDIO_MARKS = {
  sstv: [{ hz: 1200, label: '1200 sync', color: '#ef5b4c' }, { hz: 1500, label: '1500 black', color: '#8ec5ff' }, { hz: 1900, label: '1900 leader', color: '#e8b339' }, { hz: 2300, label: '2300 white', color: '#ebe6dc' }],
  nwr: [{ hz: 1050, label: '1050 WAT', color: '#ef5b4c' }, { hz: 1562.5, label: '1562.5 SAME space', color: '#8ec5ff' }, { hz: 2083.3, label: '2083.3 SAME mark', color: '#e8b339' }],
};
async function audioAnalysis(url, { kind, fmax, tone, heard } = {}) {
  const wrap = h('div', { class: 'fx-audio' }, h('div', { class: 'empty' }, 'Reading the audio and running the FFT…'));
  (async () => {
    const r = await fetch(url, { cache: 'force-cache' });
    if (!r.ok) throw new Error('HTTP ' + r.status);
    const dec = await audioDecode(await r.arrayBuffer()); // WAV or FLAC
    const dur = dec.samples.length / dec.rate;
    const n = dec.rate >= 32000 ? 2048 : 1024;
    await new Promise(requestAnimationFrame);
    const st = stft(dec.samples, dec.rate, { n, scale: dec.scale, maxCols: Math.min(1200, Math.max(200, Math.round(dur * 8))) });
    const as = audioStats(dec, st);
    const marks = AUDIO_MARKS[kind] || [];
    const plot = spectrogramPlot(st, { fmax: fmax || Math.min(dec.rate / 2, 4000), hmarks: marks });
    const sub = as.sub;
    const toneRow = sub ? ['Sub-audible tone', sub.ctcss ? fx(sub.ctcss, 1) : 'none', sub.ctcss ? 'Hz' : '',
      sub.ctcss ? `Strongest line 60–260 Hz is ${fx(sub.hz, 2)} Hz, ${fx(sub.over_db, 1)} dB over that band’s median, on the CTCSS table.${tone ? ` The database lists ${tone}.` : ''} ${sub.n}-point FFT, ${fx(sub.bin_hz, 2)} Hz bins, ${sub.frames} averaged. The scanner’s 120 Hz DC block takes a few dB off it.`
        : `Nothing in 60–260 Hz stands 10 dB clear on a CTCSS frequency (best ${fx(sub.hz, 1)} Hz at ${fx(sub.over_db, 1)} dB).${tone ? ` The database lists ${tone}.` : ''}`] : null;
    const heardBar = heard?.length ? h('div', { class: 'fx-heard' }, h('div', { class: 'fx-heard-t' }, ...heard.map(w => h('i', { style: `left:${w.start_s / dur * 100}%;width:${Math.max(0.4, (w.end_s - w.start_s) / dur * 100)}%`, title: `carrier ${w.start_s}–${w.end_s} s` }))),
      h('div', { class: 'small muted' }, 'Green: where the recorder heard the carrier (FM quieting), same time axis.')) : '';
    wrap.replaceChildren(plot, heardBar,
      nerdGrid([
        ['Sample rate', fx(dec.rate / 1e3, 1), 'kHz', `${dec.bits}-bit, ${dec.channels} channel${dec.codec ? `, stored as ${dec.codec} (lossless)` : ''}. Nyquist ${fx(dec.rate / 2e3, 1)} kHz.`],
        ['Length', fx(dur, 1), 's', ''],
        ['FFT size N', st.n, '', `${st.cols} columns, each the average of up to 4 FFTs (50 % overlap) over ${fx(st.colS * 1000, 0)} ms.`],
        ['Bin width', fx(st.binHz, 2), 'Hz', 'fs/N.'],
        ['RBW', fx(st.binHz * FFTM.HANN_ENBW, 2), 'Hz', `Bin width × 1.5, the Hann window’s ENBW. Scalloping loss ${FFTM.HANN_SCALLOP_DB} dB.`],
        ['FFT gain', fx(10 * Math.log10(st.n / 2), 1), 'dB', '10·log10(N/2) for a real signal: how far a steady tone climbs out of white noise in one bin.'],
        ['RMS level', fx(as.rms_dbfs, 1), 'dBFS', 'AES17: a full-scale sine reads 0.'],
        ['Peak', fx(as.peak_dbfs, 1), 'dBFS', ''],
        ['Crest factor', fx(as.crest_db, 1), 'dB', 'Peak over RMS. A sine is 3 dB, speech runs 12 to 20 dB, clipped or compressed audio less.'],
        ['Strongest tone', fx(as.tone_hz, 1), 'Hz', 'Peak of the average spectrum, interpolated between bins.'],
        ['Voice band', fx(as.voice_pct, 0), '%', 'Share of the audio power between 300 Hz and 3 kHz.'],
        ['Clipping', fx(as.clip_pct, 3), '%', 'Samples at full scale. The scanner soft-limits, so this is normally 0.'],
        toneRow,
      ]),
      marks.length ? h('p', { class: 'small muted' }, `Guides: ${marks.map(m => m.label).join(', ')} Hz.`) : '');
  })().catch((e) => wrap.replaceChildren(h('div', { class: 'empty' }, 'Couldn’t analyse the audio: ' + e.message)));
  return wrap;
}

// ---------- hit detail ----------
{
  const orig = DETAIL.hit;
  DETAIL.hit = async (id) => {
    await orig(id);
    const x = (LIVE.hits || []).find(y => y.id === id);
    if (!x) return;
    const body = $('d-body'), slot = h('div', { class: 'fx-slot' });
    body.append(slot);
    let snap = null;
    try { snap = await hitSnapshot(id); } catch { }
    if (!body.isConnected || !slot.isConnected) return;
    const kids = [];
    if (snap) kids.push(...rfPlots(snap, x), rfStats(snap.stats, x));
    else kids.push(section('RF spectrum', h('p', { class: 'muted small' }, x.scope ? 'The snapshot file for this capture is gone (pruned).' : 'No FFT snapshot: this capture is from before the scanner kept them, or it was under half a second.')));
    if (x.audio) kids.push(section('Audio spectrogram', await audioAnalysis('api/scanner/audio/' + encodeURIComponent(x.audio), { kind: x.category === 'nwr' ? 'nwr' : '', tone: x.match?.tone })));
    slot.replaceChildren(...kids);
  };
}

// recorded pass audio: #d/audiofft/<file>
DETAIL.audiofft = async (file) => {
  if (!LIVE.recs?.length) { try { LIVE.recs = await api('api/rec/recordings'); } catch { } }
  const r = (LIVE.recs || []).find(x => (x.audio || []).includes(file) || x.file === file);
  $('d-title').replaceChildren(`Audio FFT · ${r ? r.name + ' ' + fmtDT(r.aos) : file}`);
  const url = 'api/rec/audio/' + encodeURIComponent(file);
  let size = null;
  try { const hd = await fetch(url, { method: 'HEAD' }); size = +hd.headers.get('content-length') || null; } catch { }
  const go = h('button', { class: 'btn primary', type: 'button' }, `Load and analyse${size ? ' (' + fmtBytes(size) + ')' : ''}`);
  const host = h('div', {}, go, h('p', { class: 'small muted' }, 'The whole file is read into the browser and transformed here. Pass recordings are tens of MB, so on a phone this is best done on Wi-Fi.'));
  go.onclick = async () => {
    go.disabled = true;
    host.replaceChildren(await audioAnalysis(url, { kind: r?.kind === 'sstv' ? 'sstv' : '', fmax: r?.kind === 'sstv' ? 3000 : 4000, heard: r?.heard }));
  };
  $('d-body').replaceChildren(section('Recording', dl([['File', file], ['Pass', r ? link(`${r.name} ${fmtDT(r.aos)} · max ${r.max_el_deg}°`, 'pass', r.norad, r.aos) : null], ['Downlink', r ? fmtF(r.freq_hz) : null]])),
    section('Spectrogram', host));
};
// a spectrogram link next to each recorded file on the Passes view
{
  const orig = VIEWS.passes.recs;
  VIEWS.passes.recs = function () {
    orig.call(this);
    for (const el of document.querySelectorAll('#ps-recs .recfile')) {
      const url = el.querySelector('.playbtn')?.dataset.url;
      if (!url || el.querySelector('.fx-link')) continue;
      const file = decodeURIComponent(url.split('/').pop());
      el.append(h('a', { class: 'small fx-link', href: '#d/audiofft/' + encodeURIComponent(file), onclick: (e) => { e.preventDefault(); openDetail('audiofft', file); } }, 'spectrogram'));
    }
  };
}
// weather items: link each source clip to its measurements
{
  const orig = sourceClips;
  sourceClips = function (hits) {
    const el = orig(hits);
    const rows = el.querySelectorAll?.('.src-clip') || [];
    hits.filter(x => !x.missing).forEach((x, i) => rows[i]?.append(h('a', { class: 'small', href: '#d/hit/' + encodeURIComponent(x.id), onclick: (e) => { e.preventDefault(); openDetail('hit', x.id); } }, 'spectrum and measurements')));
    return el;
  };
}

// ---------- pass detail: Doppler ----------
{
  const orig = DETAIL.pass;
  DETAIL.pass = async (norad, aos) => {
    await orig(norad, aos);
    const body = $('d-body');
    let d;
    try { d = await api(`api/sats/${+norad}/pass?aos=${encodeURIComponent(aos)}`); } catch { return; }
    const smp = d.samples || [], dlk = d.downlinks || [];
    if (smp.length < 3 || !dlk.length || !body.isConnected) return;
    const f0 = dlk[0].hz, t = smp.map(s => +new Date(s.t));
    const shift = smp.map(s => (s.hz?.[0] ?? doppler(f0, s.range_rate_kms)) - f0);
    const rate = shift.map((v, i) => { const a = Math.max(0, i - 1), b = Math.min(shift.length - 1, i + 1); return (shift[b] - shift[a]) / ((t[b] - t[a]) / 1000); });
    let kmax = 0; rate.forEach((v, i) => { if (Math.abs(v) > Math.abs(rate[kmax])) kmax = i; });
    const rng = smp.map(s => s.range_km), rmin = Math.min(...rng), lam = wavelengthM(f0);
    // heard windows from the recorder, if it recorded this pass
    if (!LIVE.recs?.length) { try { LIVE.recs = await api('api/rec/recordings'); } catch { } }
    const A = +new Date(d.pass.aos);
    const rec = (LIVE.recs || []).find(r => r.norad === +norad && Math.abs(new Date(r.aos) - A) < 180e3);
    const t0 = rec ? +new Date(rec.started || rec.aos) : 0;
    const heard = (rec?.heard || []).map(w => ({ from: t0 + w.start_s * 1000, to: t0 + w.end_s * 1000, color: 'color-mix(in srgb, var(--ok) 22%, transparent)' }));
    const sec = section(`Doppler on ${fmtF(f0)}`,
      lineChart([{ name: 'shift', color: 'var(--accent)', pts: t.map((x, i) => [x, shift[i] / 1000]) }], { bands: heard, yLabel: 'predicted shift, kHz' + (heard.length ? ' · green: carrier heard by the recorder' : ''), yFmt: v => v.toFixed(2) + ' kHz' }),
      lineChart([{ name: 'rate', color: 'var(--accent-2)', pts: t.map((x, i) => [x, rate[i]]) }], { bands: heard, yLabel: 'rate of change, Hz/s', yFmt: v => Math.round(v) + ' Hz/s', height: 130 }),
      nerdGrid([
        ['Shift at AOS', fxs(shift[0] / 1e3, 2), 'kHz', 'f·(−v/c), v = range rate. Positive while the satellite is coming toward you.'],
        ['Shift at LOS', fxs(shift.at(-1) / 1e3, 2), 'kHz', ''],
        ['Total swing', fx((shift[0] - shift.at(-1)) / 1e3, 2), 'kHz', 'What the receiver has to track across the pass.'],
        ['Max rate', fx(rate[kmax], 0), 'Hz/s', `Steepest at ${fmtTimeS(t[kmax])}, near closest approach.`],
        ['Range rate', fx(Math.max(...smp.map(s => Math.abs(s.range_rate_kms))), 2), 'km/s', 'Largest closing or opening speed in the pass.'],
        ['FSPL at closest', fx(fsplDB(rmin, f0 / 1e6), 1), 'dB', `${Math.round(rmin)} km slant range. FSPL = 20·log10(d km) + 20·log10(f MHz) + 32.44.`],
        ['FSPL at AOS', fx(fsplDB(rng[0], f0 / 1e6), 1), 'dB', `${Math.round(rng[0])} km. The difference from closest is how much the signal climbs during the pass: ${fx(fsplDB(rng[0], f0 / 1e6) - fsplDB(rmin, f0 / 1e6), 1)} dB.`],
        ['Wavelength λ', ...fmtLen(lam), ''],
        ['λ/4 whip', ...fmtLen(lam / 4), ''],
        heard.length ? ['Heard', Math.round(heard.reduce((s, w) => s + (w.to - w.from), 0) / 1000), 's', `${heard.length} window${heard.length > 1 ? 's' : ''} of FM quieting in the recording.`] : null,
      ]),
      h('p', { class: 'small muted' }, rec ? 'The recorder logs where it heard the carrier, but not the carrier offset it measured, so only the predicted curve is drawn.' : 'No recording of this pass, so only the prediction is shown.'));
    const raw = [...body.querySelectorAll('.d-sec')].find(s => s.querySelector('h3')?.textContent === 'Raw samples');
    body.insertBefore(sec, raw || null);
  };
}

// ---------- signal detail: path math ----------
{
  const orig = DETAIL.signal;
  DETAIL.signal = async (id) => {
    await orig(id);
    let s;
    try { s = await api('api/freqdb/signal?id=' + encodeURIComponent(id)); } catch { return; }
    const sig = s.signal || s, home = homePos();
    const km = sig.dist_km ?? (home && sig.has_loc ? distKm(home[0], home[1], sig.lat, sig.lon) : null);
    if (!sig.freq_hz) return;
    const mhz = sig.freq_hz / 1e6, lam = wavelengthM(sig.freq_hz);
    const rows = [['Wavelength λ', ...fmtLen(lam), `c ÷ f at ${fx(mhz, 4)} MHz.`], ['λ/4 whip', ...fmtLen(lam / 4), 'Electrical quarter wave.']];
    if (km) {
      const L = fsplDB(km, mhz);
      rows.push(['Distance', fx(km, 1), 'km', ''], ['Free-space loss', fx(L, 1), 'dB', 'FSPL = 20·log10(d km) + 20·log10(f MHz) + 32.44. No terrain, no earth curvature.'],
        ['Fresnel radius', ...fmtLen(fresnelM(km, sig.freq_hz)), 'First Fresnel zone at the midpoint, √(λ·d/4).']);
      if (sig.erp_kw) rows.push(['Free-space level', fx(10 * Math.log10(sig.erp_kw * 1e6) + 2.15 - L, 1), 'dBm', `At an isotropic antenna: ERP ${sig.erp_kw} kW (+2.15 dB to EIRP) minus FSPL. An upper bound; terrain and buildings only take away. The scanner reads dBFS, so this isn’t compared with what it heard.`]);
    }
    $('d-body').append(section('Path math', nerdGrid(rows)));
  };
}

// ---------- live strips (radio cards, Tests) ----------
// One poller per dongle; draws only when new data arrives and the canvas is on screen.
class PeekStrip {
  constructor({ height = 70, rows = 0, channel = false } = {}) {
    this.channel = channel; this.rowsMax = rows; this.rows = [];
    this.el = h('div', { class: 'fx-strip' });
    this.cv = h('canvas', { class: 'fx-cv fx-live', style: `height:${height}px`, role: 'img', 'aria-label': 'live spectrum' });
    this.wf = rows ? h('canvas', { class: 'fx-cv fx-heat', style: 'height:120px', role: 'img', 'aria-label': 'live waterfall' }) : null;
    this.cap = h('div', { class: 'small muted fx-cap' });
    this.tip = h('div', { class: 'wf-tip sov-tip', hidden: true });
    this.box = h('div', { class: 'sov-box' }, this.cv, this.tip);
    this.el.append(this.box, ...(this.wf ? [this.wf] : []), this.cap);
    this.G = {}; this.o = { chans: null };
    this.redraw = () => { if (!this.rafP) this.rafP = requestAnimationFrame(() => { this.rafP = 0; this.draw(); }); };
    const move = (e) => { const r = this.cv.getBoundingClientRect(); this.hx = Math.max(0, Math.min(1, (e.clientX - r.left) / (r.width || 1))); this.hpx = e.clientX - r.left; this.hpy = e.clientY - r.top; this.redraw(); };
    this.cv.addEventListener('pointermove', move); this.cv.addEventListener('pointerdown', move);
    this.cv.addEventListener('pointerleave', () => { this.hx = null; this.tip.hidden = true; this.redraw(); });
    this.onSov = () => { if (this.el.isConnected) this.redraw(); };
    addEventListener('sov-change', this.onSov);
    this.visible = true;
    this.io = new IntersectionObserver((es) => { this.visible = es.some(e => e.isIntersecting); });
    this.io.observe(this.el);
  }
  set(p, note) {
    this.p = p; this.note = note;
    if (p?.spectrum) {
      this.db = snapDB(p.spectrum);
      if (this.rowsMax && p.t !== this.lastT) { this.lastT = p.t; this.rows.unshift(this.db); if (this.rows.length > this.rowsMax) this.rows.pop(); }
      // average and peak hold across polls, started over when the view moves
      const n = this.db.length, key = p.start_hz + '|' + p.stop_hz + '|' + n;
      if (key !== this.avgKey) { this.avgKey = key; this.avg = Float32Array.from(this.db); this.hold = Float32Array.from(this.db); }
      else for (let i = 0; i < n; i++) { this.avg[i] += (this.db[i] - this.avg[i]) * 0.3; this.hold[i] = Math.max(this.db[i], this.hold[i] - 0.5); }
    }
    if (this.visible && !document.hidden) requestAnimationFrame(() => this.draw());
  }
  draw() {
    const p = this.p, c = this.cv;
    if (!c.isConnected) return;
    const s = Math.min(2, devicePixelRatio || 1);
    fitCanvas(c, s);
    const g = c.getContext('2d'), W = c.width, H = c.height;
    g.clearRect(0, 0, W, H);
    if (!p?.spectrum) { this.cap.textContent = this.note || ''; return; }
    const ov = typeof SOV === 'object', db = ov && SOV.on('avg') && this.avg ? this.avg : this.db;
    const lo = p.floor_dbfs - 8, hi = Math.max(p.peak_dbfs + 4, p.floor_dbfs + 30, p.floor_dbfs + (p.margin_db || 0) + 4);
    const Y = (v) => H - (Math.max(lo, v) - lo) / (hi - lo) * H;
    const G = this.G, o = this.o, pal = ov ? SOV.pal(c) : null;
    if (ov) {
      G.L = 0; G.R = W; G.T = 0; G.B = H; G.f0 = p.start_hz; G.f1 = p.stop_hz; G.d0 = lo; G.d1 = hi; G.s = s;
      if (o.f0 !== p.start_hz || o.f1 !== p.stop_hz || o.gen !== SOV.chanGen) { o.f0 = p.start_hz; o.f1 = p.stop_hz; o.gen = SOV.chanGen; o.chans = SOV.chans(p.start_hz, p.stop_hz); }
      o.floor = p.floor_dbfs; o.margin = p.margin_db; o.marginName = 'squelch'; o.snr = p.snr_db; o.peakDb = p.peak_dbfs;
      o.peakHz = p.peak_hz ?? (p.peak_offset_hz != null ? p.freq_hz + p.peak_offset_hz : null);
      o.row = db; o.n = db.length; o.rowA = 0; o.rowB = 1; o.compact = H / s < 90;
    }
    g.font = `${9 * s}px ${css('--mono')}`;
    g.strokeStyle = css('--line'); g.lineWidth = 1;
    for (let d = Math.ceil(lo / 10) * 10; d < hi; d += 10) { g.beginPath(); g.moveTo(0, Y(d)); g.lineTo(W, Y(d)); g.stroke(); }
    if (this.channel && p.bw_hz) { // channel edges
      const span = p.stop_hz - p.start_hz, x = (f) => (f - p.start_hz) / span * W;
      g.fillStyle = css('--accent-2'); g.globalAlpha = 0.1; g.fillRect(x(p.freq_hz - p.bw_hz / 2), 0, x(p.freq_hz + p.bw_hz / 2) - x(p.freq_hz - p.bw_hz / 2), H); g.globalAlpha = 1;
    }
    if (ov) SOV.under(g, G, o, pal);
    g.beginPath();
    for (let i = 0; i < db.length; i++) { const x = (i + 0.5) / db.length * W; i ? g.lineTo(x, Y(db[i])) : g.moveTo(x, Y(db[i])); }
    const acc = css('--accent');
    g.strokeStyle = acc; g.lineWidth = 1.3 * s; g.stroke();
    g.lineTo(W, H); g.lineTo(0, H); g.closePath(); g.fillStyle = acc; g.globalAlpha = 0.12; g.fill(); g.globalAlpha = 1;
    if (ov && SOV.on('hold') && this.hold) {
      g.beginPath();
      for (let i = 0; i < this.hold.length; i++) { const x = (i + 0.5) / this.hold.length * W; i ? g.lineTo(x, Y(this.hold[i])) : g.moveTo(x, Y(this.hold[i])); }
      g.strokeStyle = pal.hold; g.globalAlpha = 0.7; g.lineWidth = 1 * s; g.stroke(); g.globalAlpha = 1;
    }
    if (ov) {
      SOV.over(g, G, o, pal);
      if (this.hx != null) {
        const i = Math.min(db.length - 1, Math.floor(this.hx * db.length)), hz = p.start_hz + this.hx * (p.stop_hz - p.start_hz);
        SOV.cross(g, G, this.hx * W, db[i], pal);
        this.tip.textContent = SOV.tipText(G, o, hz, db[i], 'dBFS'); this.tip.hidden = false;
        this.tip.style.left = Math.max(0, Math.min(this.hpx + 12, c.clientWidth - this.tip.offsetWidth - 4)) + 'px';
        this.tip.style.top = Math.max(2, Math.min(this.hpy + 12, c.clientHeight - this.tip.offsetHeight - 2)) + 'px';
      }
    } else { g.strokeStyle = css('--muted'); g.setLineDash([3 * s, 3 * s]); g.beginPath(); g.moveTo(0, Y(p.floor_dbfs)); g.lineTo(W, Y(p.floor_dbfs)); g.stroke(); g.setLineDash([]); }
    g.fillStyle = css('--muted');
    const l = this.channel ? `${fxs((p.start_hz - p.freq_hz) / 1e3, 1)} kHz` : fmtF(p.start_hz), r = this.channel ? `${fxs((p.stop_hz - p.freq_hz) / 1e3, 1)} kHz` : fmtF(p.stop_hz);
    g.fillText(l, 3 * s, H - 3 * s); g.fillText(r, W - g.measureText(r).width - 3 * s, H - 3 * s);
    if (this.wf && this.rows.length && (fitCanvas(this.wf, 1) | (this.wfT !== this.lastT))) { // a hover redraw leaves the waterfall alone
      this.wfT = this.lastT;
      const bins = this.rows[0].length, img = new Float32Array(this.rowsMax * bins).fill(lo);
      this.rows.forEach((row, j) => img.set(row.length === bins ? row : row.slice(0, bins), j * bins));
      const wg = this.wf.getContext('2d');
      wg.imageSmoothingEnabled = true;
      wg.drawImage(heatImage(img, this.rowsMax, bins, p.floor_dbfs - 4, hi), 0, 0, this.wf.width, this.wf.height);
    }
    this.cap.textContent = this.note || '';
  }
}
// the overlay's extra numbers on a strip (cmd/scanner/specstats.go): threshold, bins over it, clipping
const peekExtra = (p) => (typeof SOV === 'object' && !SOV.on('stats')) ? '' : [p.margin_db != null && `threshold +${p.margin_db} dB`, p.occ_pct != null && `${fx(p.occ_pct, 1)}% of bins over it`,
  p.clip_pct != null && `clip ${fx(p.clip_pct, p.clip_pct < 1 ? 2 : 1)}%`].filter(Boolean).map(t => ' · ' + t).join('');
const peekNote = (p, ch) => ch
  ? `${fmtF(p.freq_hz)} ${p.mode} · ${p.fft}-pt FFT at ${fx(p.fs_hz / 1e3, 0)} kS/s · ${fx(p.bin_hz, 1)} Hz bins, RBW ${fx(p.bin_hz * BH.enbw, 0)} Hz · BH4 · floor ${fx(p.floor_dbfs, 1)} · peak ${fx(p.peak_dbfs, 1)} dBFS · SNR ${fx(p.snr_db, 1)} dB${peekExtra(p)} · AFC ${fxs(p.afc_hz, 0)} Hz${p.open ? ' · squelch open' : ''}`
  : `${{ scanner: 'hopping', capture: 'locked on', updating: 'database check', spectrum: 'live spectrum' }[p.what] || p.what} · ${fmtF(p.start_hz)}–${fmtF(p.stop_hz)} · ${p.fft}-pt ${p.window?.name === 'hann' ? 'Hann' : 'BH4'} · ${fx(p.bin_hz, 0)} Hz bins, RBW ${fx(p.bin_hz * (p.window?.enbw_bins || BH.enbw), 0)} Hz · floor ${fx(p.floor_dbfs, 1)} · peak ${fx(p.peak_dbfs, 1)} dBFS at ${fmtF(p.peak_hz)} · SNR ${fx(p.snr_db, 1)} dB${peekExtra(p)} · ${Math.round(p.age_ms)} ms old`;

// radio cards
{
  const R = VIEWS.radios, origUpdate = R.rtlUpdate, origEnter = R.enter;
  R.strips = new Map();
  R.rtlUpdate = function (el, d) {
    origUpdate.call(this, el, d);
    let st = this.strips.get(d.id);
    if (!st || !st.el.isConnected) {
      st = new PeekStrip({ height: 64 });
      this.strips.set(d.id, st);
      el.querySelector('.rc-fft')?.remove();
      const box = h('div', { class: 'rc-fft' }, h('div', { class: 'lc-sub' }, 'Spectrum'), st.el);
      el.querySelector('.rc-mini').before(box);
    }
    st.dev = d.id; st.duty = d.duty; st.tuned = d.worker?.freq_hz;
  };
  R.enter = function () {
    origEnter.call(this);
    const tick = async () => {
      for (const [dev, st] of this.strips) {
        if (!st.el.isConnected || !st.visible || document.hidden) continue;
        try {
          const p = await api('api/spectrum/peek/' + encodeURIComponent(dev) + '?bins=256');
          const lam = st.tuned ? wavelengthM(st.tuned) : null;
          const tail = lam ? ` · λ ${fmtLen(lam).join(' ')}, λ/4 ${fmtLen(lam / 4).join(' ')}` : '';
          if (p.wide) st.set(p.wide, peekNote(p.wide) + tail);
          else st.set(null, `No IQ through the scanner right now (${dutyName(st.duty)}${['adsb', 'uat', 'adsb+uat', 'sensors', 'pass', 'weather'].includes(st.duty) ? ', which runs in its own decoder' : ''}).` + tail);
        } catch (e) { st.set(null, 'Spectrum unavailable: ' + e.message); }
      }
    };
    tick();
    this.timers.push(setInterval(tick, 1500));
  };
}

// Tests: live channel FFT while a test runs
const TTFFT = { strip: null, dev: null };
function ttLiveFFT(a) {
  if (!TTFFT.strip) TTFFT.strip = new PeekStrip({ height: 110, rows: 60, channel: true });
  TTFFT.dev = a.device;
  const box = h('div', { class: 'tt-fft' }, h('div', { class: 'lc-sub' }, 'Live FFT on this radio'), TTFFT.strip.el, typeof SOV === 'object' ? SOV.legend() : '',
    h('p', { class: 'small muted' }, 'While the scanner is locked on, this is the channel itself at about 62 Hz per bin, with the last 15 s of waterfall under it. While it hops, it’s the 2.4 MHz window it’s checking. ' + UNCAL));
  return box;
}
{
  const T = VIEWS.tests, origEnter = T.enter;
  T.enter = function () {
    origEnter.call(this);
    const tick = async () => {
      const a = TT.data?.active, st = TTFFT.strip;
      if (!a || !st || !st.el.isConnected || !st.visible) return;
      try {
        const p = await api('api/spectrum/peek/' + encodeURIComponent(a.device) + '?bins=256');
        st.channel = !!p.channel;
        if (p.channel) st.set(p.channel, peekNote(p.channel, true));
        else if (p.wide) st.set(p.wide, peekNote(p.wide));
        else st.set(null, 'Waiting for the scanner to hand over a spectrum…');
      } catch (e) { st.set(null, 'Spectrum unavailable: ' + e.message); }
    };
    this.timers.push(setInterval(() => { if (!document.hidden) tick(); }, 250));
  };
}
// one catch: a small spectrum from its snapshot and the key numbers
const TTHIT = new Map(); // built once per catch; the Tests screen redraws every 2 s
function ttHitFFT(x) {
  const s = x.scope;
  if (!s) return '';
  if (TTHIT.has(x.id)) return TTHIT.get(x.id);
  const host = h('div', { class: 'tt-hitfft' });
  hitSnapshot(x.id).then((sn) => {
    const avg = snapDB(sn.spectrum);
    host.replaceChildren(spectrumPlot([{ db: snapDB(sn.spectrum, 'peak'), color: css('--accent-2'), alpha: 0.7, width: 1, kind: 'hold' }, { db: avg, color: css('--accent'), fill: true, kind: 'avg' }],
      { x0: sn.start_hz, x1: sn.stop_hz, rel: sn.freq_hz, height: 90, marks: [{ x: sn.freq_hz, w: sn.bw_hz }, ...(s.offset_hz != null ? [{ x: sn.freq_hz + s.offset_hz, color: css('--ok') }] : [])],
        overlay: snapOverlay(sn, avg, { compact: true }) }));
  }).catch(() => host.remove());
  const bits = [s.offset_hz != null && `offset ${fxs(s.offset_hz, 0)} Hz (${fxs(s.offset_ppm, 1)} ppm)`, s.dev_pk_hz != null && `deviation ${fx(s.dev_pk_hz / 1e3, 2)} kHz`,
    s.obw_hz && `${fx(s.obw_hz / 1e3, 1)} kHz wide`, `peak SNR ${fx(s.snr_db, 0)} dB`, s.clip_pct > 0.01 && `clipping ${fx(s.clip_pct, 2)} %`].filter(Boolean);
  const el = h('div', {}, host, h('div', { class: 'small mono tt-nerd' }, bits.join(' · ')));
  TTHIT.set(x.id, el);
  return el;
}

// ---------- live spectrum: FFT bookkeeping ----------
{
  const V = VIEWS.spectrum, origEnter = V.enter;
  V.enter = function () {
    origEnter.call(this);
    let el = $('lv-nerd');
    if (!el) { el = h('div', { id: 'lv-nerd' }); $('lv-wf').after(el); }
    this.every(async () => {
      let s;
      try { s = await api('api/spectrum/stats'); } catch { return; }
      if (s.none) { el.replaceChildren(); return; }
      const w = s.window || {}, sweep = w.name === 'rtl_power';
      el.replaceChildren(nerdGrid([
        ['FFT size N', s.fft, sweep ? 'bins' : '', sweep ? 'Bins across the sweep, one per rtl_power bin.' : 'Points per FFT.'],
        ['Sample rate', s.fs_hz ? fx(s.fs_hz / 1e3, 1) : null, 'kS/s', 'After any zoom decimation.'],
        ['Bin width', ...fmtHzU(s.bin_hz), 'fs/N.'],
        ['RBW', s.rbw_hz ? fmtHzU(s.rbw_hz)[0] : null, s.rbw_hz ? fmtHzU(s.rbw_hz)[1] : '', `Bin width × ENBW (${fx(w.enbw_bins, 2)} bins for ${w.name}).`],
        ['Window', w.name, '', w.scallop_db != null ? `ENBW ${fx(w.enbw_bins, 2)} bins, scalloping ${fx(w.scallop_db, 2)} dB, coherent gain ${fx(w.coherent_gain, 3)}.` : 'rtl_power does its own windowing.'],
        ['FFT gain', fx(w.processing_gain_db, 1), 'dB', `10·log10(N) for complex IQ. ${fx(w.processing_gain_net_db, 1)} dB after the window’s ENBW.`],
        ['Floor', fx(s.floor_db, 1), sweep ? 'dB' : 'dBFS', 'Median bin.' + (s.floor_dbfs_hz != null ? ` As a density: ${fx(s.floor_dbfs_hz, 1)} dBFS/Hz.` : '') + (sweep ? ' rtl_power’s own uncalibrated dB.' : '')],
        ['Peak', fx(s.peak_db, 1), sweep ? 'dB' : 'dBFS', `At ${fmtF(s.peak_hz)}, interpolated between bins.`],
        ['Peak over floor', fx(s.snr_db, 1), 'dB', 'The view’s dynamic range right now.'],
        ['DC spike', fx(s.dc_spike_db, 1), 'dB', 'Centre bin over the floor: LO leakage. Zoomed spans are tuned off to one side to dodge it.'],
        ['Averaging', s.avg, 'FFTs', 'Exponential average weight 2/(n+1).'],
        ['Threshold', s.overlay?.margin_db != null ? '+' + s.overlay.margin_db : null, 'dB', s.overlay ? `Over the floor: ${s.overlay.margin_why}. The short-dashed line on the chart.` : ''],
        ['Over threshold', fx(s.overlay?.occ_pct, 1), '%', s.overlay ? `Share of the ${s.overlay.occ_bins} bins the floor is taken from (${s.overlay.floor_how}) that sit over the threshold.` : ''],
        ['ADC clipping', s.overlay?.clip_pct != null ? fx(s.overlay.clip_pct, 3) : null, '%', s.overlay?.clip_how ? 'Share of ' + s.overlay.clip_how + '.' : ''],
      ]), h('p', { class: 'small muted' }, UNCAL, ' ', typeof mathHelp === 'function' ? mathHelp('specov') : ''));
    }, 2000);
  };
}

// ---------- scanner: hop math ----------
{
  const V = VIEWS.scanner, origEnter = V.enter;
  V.enter = function () {
    origEnter.call(this);
    let el = $('sc-dsp');
    if (!el) { el = h('div', { class: 'card', id: 'sc-dsp' }); $('sc-workers').closest('.card').after(el); }
    this.every(async () => {
      let d;
      try { d = await api('api/scanner/dsp'); } catch { return; }
      const hp = d.hop, cp = d.capture, ws = (d.workers || []).filter(w => w.dwell_ms);
      el.replaceChildren(h('h2', {}, 'Hop math'),
        nerdGrid([
          ['Hop FFT', `${hp.fft} × ${hp.ffts_per_hop}`, '', `${hp.ffts_per_hop} FFTs of ${hp.fft} points are averaged at each stop.`],
          ['Sample rate', fx(hp.fs_hz / 1e6, 3), 'MS/s', `${fx(hp.usable_span_hz / 1e6, 2)} MHz of each window is used; the edges roll off in the tuner’s filter.`],
          ['Bin / RBW', `${fx(hp.bin_hz, 0)} / ${fx(hp.rbw_hz, 0)}`, 'Hz', 'fs/N, then × the Blackman-Harris ENBW.'],
          ['Settle', fx(hp.discard_ms, 1), 'ms', `Thrown away after each retune: two 256 KiB rtl_tcp transfers still from the last frequency plus ${hp.settle_ms} ms for the PLL.`],
          ['Measure', fx(hp.measure_ms, 1), 'ms', 'Samples that reach the FFT at each stop.'],
          ['Best dwell', fx(hp.min_dwell_ms, 1), 'ms', `Settle + measure. At best ${fx(hp.best_case_analysed_pct, 1)} % of the time is spent on samples that get analysed.`],
          ...ws.flatMap(w => [
            [`SDR ${w.device} dwell`, fx(w.dwell_ms, 1), 'ms', `Measured: 1 ÷ ${fx(w.hops_per_s, 1)} hops/s. ${fx(w.overhead_ms, 1)} ms per hop goes to USB, retune commands and the Go side beyond settle and measure.`],
            [`SDR ${w.device} analysed`, fx(w.analysed_pct, 1), '%', 'Share of wall time whose samples reached an FFT. The rest is dead time: anything transmitted then is only caught on a later visit.'],
          ]),
          ['Capture FFT', `${cp.squelch_fft} / ${cp.channel_fft}`, '', `Squelch: ${cp.squelch_fft} points over ${fx(cp.fs_hz / 1e6, 3)} MS/s (${fx(cp.squelch_bin_hz, 0)} Hz bins). Channel picture: ${cp.channel_fft} points at ${fx(cp.channel_fs_hz / 1e3, 0)} kS/s (${fx(cp.channel_bin_hz, 1)} Hz bins).`],
        ]));
    }, 5000);
  };
}

// ---------- scanner: the latest mapping sweep, with its floor and heard line ----------
{
  const V = VIEWS.scanner, orig = V.loadMaps;
  V.loadMaps = async function () {
    await orig.call(this);
    const note = $('sc-rows-note');
    if (!note) return;
    if (typeof mathHelp === 'function') $('sc-occ-note')?.append(' Busy means 10 dB over the local floor. ', mathHelp('specov'));
    let d;
    try { d = await api('api/mapping/latest?bins=1024'); } catch { return; }
    let el = $('sc-sweep');
    if (!el) { el = h('div', { id: 'sc-sweep', class: 'sc-sweep' }); note.after(el); }
    if (d.none || !d.data) { el.replaceChildren(); return; }
    const raw = atob(d.data), n = raw.length, fr = Float32Array.from(d.floor_row || []), db = new Float32Array(n);
    for (let i = 0; i < n; i++) { const b = raw.charCodeAt(i); db[i] = b ? d.db_min + b * d.db_step : (fr[i] ?? d.floor_db); } // 0 = no reading in that bin
    const ov = typeof SOV === 'object' ? {
      floor: d.floor_db, floorRow: fr.length === n ? fr : null, margin: d.margin_db, marginName: 'heard', unit: 'dB',
      peakHz: d.peak_hz, peakDb: d.peak_db, snr: d.snr_db, chans: true,
      stats: [
        ['floor', fx(d.floor_db, 1) + ' dB', `Median of the local floor: ${d.floor_how}. The long-dashed line follows it bin by bin.`],
        ['threshold', `+${d.margin_db} dB`, `Over the local floor: ${d.margin_why}.`],
        ['peak', `${fx(d.peak_db, 1)} at ${fmtF(d.peak_hz)}`, 'Strongest bin of the sweep.'], ['SNR', fx(d.snr_db, 1) + ' dB', 'Peak over the local floor under it.'],
        ['over', fx(d.occ_pct, 1) + '%', `Share of the ${d.used_bins} bins over the heard line.`], ['busy', fx(d.busy_pct, 1) + '%', 'Share 10 dB or more over the local floor: what the occupancy map counts as busy.'],
        ['bins', `${d.src_bins} × ${SOV.fmtHz(d.src_bin_hz)}`, `rtl_power bins; the chart shows ${d.bins}, each the loudest of its group.`],
        ['span', SOV.fmtHz(d.stop_hz - d.start_hz), ''], ['age', d.age_s < 120 ? Math.round(d.age_s) + ' s' : Math.round(d.age_s / 60) + ' min', fmtDT(d.t)],
      ],
    } : null;
    const top = (d.carriers || []).map(c => `${fmtF(c.freq_hz)} +${fx(c.snr_db, 0)}`).join(' · ');
    el.replaceChildren(h('div', { class: 'lc-sub' }, 'Latest sweep'), ov ? SOV.legend(['floor', 'thr', 'peak', 'chan', 'occ', 'stats']) : '',
      spectrumPlot([{ db, color: css('--accent'), fill: true }], { x0: d.start_hz, x1: d.stop_hz, yLabel: 'dB', overlay: ov }),
      h('p', { class: 'small muted' }, `${d.units}. `, top ? `Strongest over the heard line (1 MHz apart, dB over the local floor): ${top}.` : 'Nothing over the heard line.'));
  };
}
