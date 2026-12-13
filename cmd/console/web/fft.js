'use strict';
// FFT math and drawing for the console: a radix-2 FFT, WAV decoding and a
// short-time FFT for recorded audio, and 2D-canvas plots for spectra,
// spectrograms and waterfalls (no WebGL needed, so they look the same on
// every machine). Server snapshots arrive as uint8 rows: dB = db_min + b·db_step.

const FFTM = (() => {
  const plans = new Map();
  function plan(n) {
    if (plans.has(n)) return plans.get(n);
    if (n < 2 || n & (n - 1)) throw new Error('FFT size must be a power of two');
    const lg = Math.log2(n), rev = new Uint32Array(n), cos = new Float64Array(n / 2), sin = new Float64Array(n / 2);
    for (let i = 0; i < n; i++) { let r = 0; for (let b = 0; b < lg; b++) r |= ((i >> b) & 1) << (lg - 1 - b); rev[i] = r; }
    for (let i = 0; i < n / 2; i++) { cos[i] = Math.cos(-2 * Math.PI * i / n); sin[i] = Math.sin(-2 * Math.PI * i / n); }
    const p = { n, rev, cos, sin };
    plans.set(n, p);
    return p;
  }
  // in-place forward transform of (re, im)
  function fft(p, re, im) {
    const n = p.n, rev = p.rev;
    for (let i = 0; i < n; i++) { const j = rev[i]; if (i < j) { let t = re[i]; re[i] = re[j]; re[j] = t; t = im[i]; im[i] = im[j]; im[j] = t; } }
    for (let size = 2; size <= n; size <<= 1) {
      const half = size >> 1, step = n / size;
      for (let s = 0; s < n; s += size) for (let k = 0; k < half; k++) {
        const c = p.cos[k * step], si = p.sin[k * step], a = s + k, b = a + half;
        const tr = c * re[b] - si * im[b], ti = c * im[b] + si * re[b];
        re[b] = re[a] - tr; im[b] = im[a] - ti; re[a] += tr; im[a] += ti;
      }
    }
  }
  // Hann, scaled so a full-scale real sine reads 0 dBFS in its bin
  const wins = new Map();
  function hann(n) {
    if (wins.has(n)) return wins.get(n);
    const w = new Float64Array(n); let s = 0;
    for (let i = 0; i < n; i++) { w[i] = 0.5 - 0.5 * Math.cos(2 * Math.PI * i / n); s += w[i]; }
    for (let i = 0; i < n; i++) w[i] *= 2 / s;
    wins.set(n, w);
    return w;
  }
  return { plan, fft, hann, HANN_ENBW: 1.5, HANN_SCALLOP_DB: 1.42 };
})();

// ---------- WAV ----------
function wavDecode(buf) {
  const v = new DataView(buf);
  const tag = (o) => String.fromCharCode(v.getUint8(o), v.getUint8(o + 1), v.getUint8(o + 2), v.getUint8(o + 3));
  if (buf.byteLength < 44 || tag(0) !== 'RIFF' || tag(8) !== 'WAVE') throw new Error('not a WAV file');
  let o = 12, fmt = null, data = null;
  while (o + 8 <= buf.byteLength) {
    const id = tag(o), len = v.getUint32(o + 4, true);
    if (id === 'fmt ') fmt = { format: v.getUint16(o + 8, true), ch: v.getUint16(o + 10, true), rate: v.getUint32(o + 12, true), bits: v.getUint16(o + 22, true) };
    if (id === 'data') { data = [o + 8, Math.min(len, buf.byteLength - o - 8)]; break; }
    o += 8 + len + (len & 1);
  }
  if (!fmt || !data) throw new Error('WAV has no fmt or data chunk');
  const bps = fmt.bits / 8, frames = Math.floor(data[1] / (bps * fmt.ch));
  // big 16-bit mono files (pass recordings) are used in place, not copied
  if (fmt.format === 1 && fmt.bits === 16 && fmt.ch === 1 && data[0] % 2 === 0) return { rate: fmt.rate, channels: 1, bits: 16, samples: new Int16Array(buf, data[0], frames), scale: 1 / 32768 };
  const out = new Float32Array(frames);
  for (let i = 0, p = data[0]; i < frames; i++, p += bps * fmt.ch) {
    out[i] = fmt.format === 3 ? v.getFloat32(p, true) : fmt.bits === 16 ? v.getInt16(p, true) / 32768 : fmt.bits === 8 ? (v.getUint8(p) - 128) / 128 : v.getInt32(p, true) / 2147483648;
  }
  return { rate: fmt.rate, channels: fmt.ch, bits: fmt.bits, samples: out, scale: 1 };
}

// audioDecode: WAV parsed here; FLAC (how recordings are stored now, see
// internal/lossless) decoded by the browser at its own sample rate, so the
// samples are the recorded ones, not resampled.
async function audioDecode(buf) {
  const b = new Uint8Array(buf, 0, Math.min(buf.byteLength, 26));
  if (!(b[0] === 0x66 && b[1] === 0x4c && b[2] === 0x61 && b[3] === 0x43)) return wavDecode(buf); // 'fLaC'
  if (b.length < 22) throw new Error('short FLAC file');
  const rate = (b[18] << 12) | (b[19] << 4) | (b[20] >> 4), channels = ((b[20] >> 1) & 7) + 1, bits = (((b[20] & 1) << 4) | (b[21] >> 4)) + 1;
  const OAC = window.OfflineAudioContext || window.webkitOfflineAudioContext;
  if (!OAC) throw new Error('this browser can’t decode FLAC here');
  const ctx = new OAC(1, 1, rate);
  const ab = await new Promise((ok, bad) => { const p = ctx.decodeAudioData(buf, ok, bad); if (p?.then) p.then(ok, bad); });
  let samples = ab.getChannelData(0);
  if (ab.numberOfChannels > 1) { samples = Float32Array.from(samples); for (let c = 1; c < ab.numberOfChannels; c++) { const d = ab.getChannelData(c); for (let i = 0; i < samples.length; i++) samples[i] += d[i]; } for (let i = 0; i < samples.length; i++) samples[i] /= ab.numberOfChannels; }
  return { rate: ab.sampleRate, channels, bits, samples, scale: 1, codec: 'FLAC' };
}

// stft: columns of averaged power spectra (dB). Long files average several
// FFTs per column (Welch) so every sample counts and the canvas stays small.
function stft(x, rate, { n = 1024, maxCols = 1200, maxAvg = 4, scale = 1 } = {}) {
  const p = FFTM.plan(n), w = FFTM.hann(n), bins = n / 2 + 1;
  const hop0 = n / 2, total = Math.max(1, Math.floor((x.length - n) / hop0) + 1);
  const cols = Math.min(maxCols, total), per = total / cols;
  const data = new Float32Array(cols * bins), mean = new Float64Array(bins);
  const re = new Float64Array(n), im = new Float64Array(n);
  for (let c = 0; c < cols; c++) {
    const a = Math.floor(c * per), b = Math.max(a + 1, Math.floor((c + 1) * per));
    const k = Math.min(maxAvg, b - a), acc = new Float64Array(bins);
    for (let j = 0; j < k; j++) {
      const f = a + Math.floor(j * (b - a) / k), off = f * hop0;
      for (let i = 0; i < n; i++) { re[i] = (x[off + i] || 0) * scale * w[i]; im[i] = 0; }
      FFTM.fft(p, re, im);
      for (let i = 0; i < bins; i++) acc[i] += re[i] * re[i] + im[i] * im[i];
    }
    for (let i = 0; i < bins; i++) { const pw = acc[i] / k; mean[i] += pw; data[c * bins + i] = 10 * Math.log10(pw + 1e-20); }
  }
  for (let i = 0; i < bins; i++) mean[i] /= cols;
  return { n, rate, bins, cols, binHz: rate / n, colS: per * hop0 / rate, data, mean };
}

// One long FFT for a fine look at low frequencies (sub-audible tones).
function longSpectrum(x, rate, n = 16384, maxFrames = 24, scale = 1) {
  if (x.length < n) n = 1 << Math.floor(Math.log2(Math.max(2, x.length)));
  const p = FFTM.plan(n), w = FFTM.hann(n), bins = n / 2 + 1, acc = new Float64Array(bins), re = new Float64Array(n), im = new Float64Array(n);
  const frames = Math.max(1, Math.min(maxFrames, Math.floor((x.length - n) / (n / 2)) + 1));
  for (let f = 0; f < frames; f++) {
    const off = Math.floor(f * (x.length - n) / Math.max(1, frames - 1)) || 0;
    for (let i = 0; i < n; i++) { re[i] = x[off + i] * scale * w[i]; im[i] = 0; }
    FFTM.fft(p, re, im);
    for (let i = 0; i < bins; i++) acc[i] += re[i] * re[i] + im[i] * im[i];
  }
  for (let i = 0; i < bins; i++) acc[i] /= frames;
  return { n, rate, binHz: rate / n, lin: acc, frames };
}

const CTCSS = [67.0, 69.3, 71.9, 74.4, 77.0, 79.7, 82.5, 85.4, 88.5, 91.5, 94.8, 97.4, 100.0, 103.5, 107.2, 110.9, 114.8, 118.8, 123.0, 127.3, 131.8, 136.5, 141.3, 146.2, 151.4, 156.7, 159.8, 162.2, 165.5, 167.9, 171.3, 173.8, 177.3, 179.9, 183.5, 186.2, 189.9, 192.8, 196.6, 199.5, 203.5, 206.5, 210.7, 218.1, 225.7, 229.1, 233.6, 241.8, 250.3, 254.1];

// parabolic peak interpolation on dB of three bins
function peakInterp(db, k) {
  if (k <= 0 || k >= db.length - 1) return { pos: k, db: db[k] };
  const a = db[k - 1], b = db[k], c = db[k + 1], den = a - 2 * b + c;
  if (!den) return { pos: k, db: b };
  const d = 0.5 * (a - c) / den;
  return { pos: k + d, db: b - 0.25 * (a - c) * d };
}
const median = (arr) => { const t = Array.from(arr).sort((a, b) => a - b); return t[t.length >> 1]; };
const dB = (p) => 10 * Math.log10(p + 1e-20);

// audioStats: level, crest, dominant tone, voice-band share and a
// sub-audible (CTCSS) tone if one stands clear of its neighbours.
function audioStats(dec, st) {
  const x = dec.samples, n = x.length, sc = dec.scale || 1;
  let ss = 0, pk = 0, clip = 0;
  for (let i = 0; i < n; i++) { const v = x[i] * sc, a = Math.abs(v); ss += v * v; if (a > pk) pk = a; if (a >= 0.999) clip++; }
  const rms = Math.sqrt(ss / Math.max(1, n));
  const m = st.mean, mdb = Array.from(m, dB);
  let k = 1; for (let i = 2; i < m.length; i++) if (m[i] > m[k]) k = i;
  const pkI = peakInterp(mdb, k);
  const band = (lo, hi) => { let s = 0; for (let i = Math.ceil(lo / st.binHz); i <= Math.min(m.length - 1, Math.floor(hi / st.binHz)); i++) s += m[i]; return s; };
  const all = band(st.binHz, dec.rate / 2);
  const out = { rms_dbfs: 20 * Math.log10(rms * Math.SQRT2 + 1e-12), peak_dbfs: 20 * Math.log10(pk + 1e-12), crest_db: 20 * Math.log10((pk + 1e-12) / (rms + 1e-12)),
    clip_pct: 100 * clip / Math.max(1, n), tone_hz: pkI.pos * st.binHz, tone_db: pkI.db, voice_pct: all ? 100 * band(300, 3000) / all : null };
  // sub-audible tone: long FFT, 60–260 Hz, must sit 10 dB over the band's median and on a CTCSS frequency
  if (dec.rate <= 48000 && n > dec.rate * 1.5 && n < dec.rate * 600) {
    const ls = longSpectrum(x, dec.rate, 16384, 24, sc), a = Math.ceil(60 / ls.binHz), b = Math.floor(260 / ls.binHz);
    const seg = Array.from(ls.lin.slice(a, b + 1), dB);
    let j = 0; for (let i = 1; i < seg.length; i++) if (seg[i] > seg[j]) j = i;
    const pi = peakInterp(seg, j), f = (a + pi.pos) * ls.binHz, over = pi.db - median(seg);
    const std = CTCSS.reduce((best, c) => Math.abs(c - f) < Math.abs(best - f) ? c : best, CTCSS[0]);
    out.sub = { hz: f, over_db: over, bin_hz: ls.binHz, n: ls.n, frames: ls.frames, ctcss: over >= 10 && Math.abs(std - f) <= 1.0 ? std : null };
  }
  return out;
}

// ---------- drawing ----------
function snapDB(p, which = 'data') { const b = atob(p[which] || ''), a = new Float32Array(b.length); for (let i = 0; i < b.length; i++) a[i] = p.db_min + b.charCodeAt(i) * p.db_step; return a; }

function plotCanvas(cls, h0) {
  const c = h('canvas', { class: 'fx-cv ' + (cls || ''), style: h0 ? `height:${h0}px` : null, role: 'img' });
  return c;
}
// redraw on resize (and so on theme change once the box moves); stop when detached
function autoDraw(c, draw) {
  const go = () => { if (!c.isConnected) { ro.disconnect(); return; } fitCanvas(c, Math.min(2, devicePixelRatio || 1)); draw(c.getContext('2d'), c.width, c.height, c.width / (c.clientWidth || 1)); };
  const ro = new ResizeObserver(() => requestAnimationFrame(go));
  requestAnimationFrame(() => { ro.observe(c); go(); });
  c.redraw = () => requestAnimationFrame(go);
  return c;
}
function niceStep(span, target) {
  const raw = span / target, p = 10 ** Math.floor(Math.log10(raw)), m = raw / p;
  return p * (m < 1.5 ? 1 : m < 3.5 ? 2 : m < 7.5 ? 5 : 10);
}
const fmtHzAxis = (hz, step) => Math.abs(step) >= 1e6 ? (hz / 1e6).toFixed(step >= 1e7 ? 0 : 1) : Math.abs(step) >= 1e3 ? (hz / 1e3).toFixed(step >= 1e4 ? 0 : 1) + 'k' : Math.round(hz) + '';

// spectrumPlot: traces [{db: Float32Array, color, fill, kind: 'avg'|'hold'}],
// x from x0 to x1 (Hz, or Hz offset when rel is set), marks [{x, label,
// color, w (Hz band)}]. overlay {floor, floorRow, margin, marginName,
// peakHz, peakDb, snr, chans: true, stats: [[label, value, tip]], unit}
// adds the floor, threshold, peak, channels, readout and a hover crosshair
// (specov.js); the plot then comes back wrapped in a box.
function spectrumPlot(traces, { x0, x1, rel = 0, marks = [], height = 170, yLabel = 'dBFS', dbMin, dbMax, overlay } = {}) {
  const c = plotCanvas('', height);
  c.setAttribute('aria-label', `spectrum ${fmtHzAxis(x0 - rel, x1 - x0)} to ${fmtHzAxis(x1 - rel, x1 - x0)} Hz`);
  const ov = overlay && typeof SOV === 'object' ? overlay : null, G = {};
  let hx = null;
  if (ov) {
    if (ov.chans === true) ov.chans = SOV.chans(x0, x1);
    const avgT = traces.find(t => t.kind === 'avg') || traces.at(-1);
    ov.row = avgT.db; ov.n = avgT.db.length; ov.rowA = 0; ov.rowB = 1;
  }
  autoDraw(c, (g, W, H, s) => {
    const all = traces.flatMap(t => Array.from(t.db)).filter(Number.isFinite);
    if (!all.length) return;
    let lo = dbMin ?? Math.min(...all), hi = dbMax ?? Math.max(...all);
    if (ov && Number.isFinite(ov.floor)) { lo = Math.min(lo, ov.floor - 4); if (Number.isFinite(ov.margin)) hi = Math.max(hi, ov.floor + ov.margin + 2); }
    lo = Math.floor(lo / 10) * 10; hi = Math.ceil((hi + 2) / 10) * 10;
    const pl = 38 * s, pb = 16 * s, pt = 6 * s, X = (f) => pl + (f - x0) / (x1 - x0) * (W - pl), Y = (d) => pt + (hi - d) / (hi - lo) * (H - pt - pb);
    g.clearRect(0, 0, W, H);
    g.font = `${10 * s}px ${css('--mono')}`; g.lineWidth = 1;
    const line = css('--line'), muted = css('--muted');
    for (let d = lo; d <= hi; d += 10) { g.strokeStyle = line; g.beginPath(); g.moveTo(pl, Y(d)); g.lineTo(W, Y(d)); g.stroke(); g.fillStyle = muted; g.fillText(String(d), 2 * s, Y(d) + 3 * s); }
    const step = niceStep(x1 - x0, W / s < 420 ? 4 : 7);
    for (let f = Math.ceil((x0 - rel) / step) * step + rel; f <= x1; f += step) { const x = X(f); g.strokeStyle = line; g.globalAlpha = 0.6; g.beginPath(); g.moveTo(x, pt); g.lineTo(x, H - pb); g.stroke(); g.globalAlpha = 1; g.fillStyle = muted; g.fillText(fmtHzAxis(f - rel, step), x + 2 * s, H - 4 * s); }
    for (const m of marks) {
      const col = m.color || css('--accent-2');
      if (m.w) { g.fillStyle = col; g.globalAlpha = 0.09; g.fillRect(X(m.x - m.w / 2), pt, X(m.x + m.w / 2) - X(m.x - m.w / 2), H - pt - pb); g.globalAlpha = 1; }
      g.strokeStyle = col; g.setLineDash([3 * s, 3 * s]); g.beginPath(); g.moveTo(X(m.x), pt); g.lineTo(X(m.x), H - pb); g.stroke(); g.setLineDash([]);
      if (m.label) { g.fillStyle = col; g.fillText(m.label, Math.min(W - g.measureText(m.label).width - 2 * s, X(m.x) + 3 * s), pt + 10 * s + (m.row || 0) * 11 * s); }
    }
    const p = ov ? SOV.pal(c) : null;
    if (ov) {
      G.L = pl; G.R = W; G.T = pt; G.B = H - pb; G.f0 = x0; G.f1 = x1; G.d0 = lo; G.d1 = hi; G.s = s;
      ov.labelRow = marks.length ? Math.max(...marks.map(m => (m.row || 0) + 1)) : 0;
      SOV.under(g, G, ov, p);
    }
    for (const t of traces) {
      if (ov && t.kind && !SOV.on(t.kind)) continue;
      const n = t.db.length, xs = (i) => X(x0 + (i + 0.5) / n * (x1 - x0));
      g.beginPath();
      for (let i = 0; i < n; i++) { const y = Y(Math.max(lo, t.db[i])); i ? g.lineTo(xs(i), y) : g.moveTo(xs(i), y); }
      g.strokeStyle = t.color; g.lineWidth = (t.width || 1.4) * s; g.globalAlpha = t.alpha ?? 1; g.stroke(); g.globalAlpha = 1;
      if (t.fill) { g.lineTo(xs(n - 1), H - pb); g.lineTo(xs(0), H - pb); g.closePath(); g.fillStyle = t.color; g.globalAlpha = 0.12; g.fill(); g.globalAlpha = 1; }
    }
    g.fillStyle = muted; g.fillText(yLabel, pl + 4 * s, pt + 10 * s);
    if (ov) {
      SOV.over(g, G, ov, p);
      if (hx != null) { const i = Math.min(ov.n - 1, Math.max(0, Math.floor((hx.hz - x0) / (x1 - x0) * ov.n))); SOV.cross(g, G, SOV.X(G, hx.hz), ov.row[i], p); }
    }
  });
  if (!ov) return c;
  // the box: readout, hover read-out and redraw when a toggle changes
  const tip = h('div', { class: 'wf-tip sov-tip', hidden: true }), read = h('div', { class: 'sov-read' });
  const box = h('div', { class: 'sov-box' }, c, tip, read);
  const paint = () => { SOV.readout(read, ov.stats || []); read.classList.toggle('left', (ov.peakHz - x0) / (x1 - x0) > 0.55); };
  const onSov = () => { if (!c.isConnected && box.dataset.seen) { removeEventListener('sov-change', onSov); return; } if (c.isConnected) box.dataset.seen = '1'; paint(); c.redraw(); };
  addEventListener('sov-change', onSov);
  const move = (e) => {
    const r = c.getBoundingClientRect(), s = c.width / (r.width || 1), x = (e.clientX - r.left) * s;
    if (!G.R || x < G.L) { hx = null; tip.hidden = true; c.redraw(); return; }
    const hz = x0 + (x - G.L) / (G.R - G.L) * (x1 - x0), i = Math.min(ov.n - 1, Math.max(0, Math.floor((hz - x0) / (x1 - x0) * ov.n)));
    hx = { hz };
    tip.textContent = SOV.tipText(G, ov, hz, ov.row[i], ov.unit || 'dBFS');
    tip.hidden = false;
    tip.style.left = Math.max(0, Math.min(e.clientX - r.left + 12, r.width - tip.offsetWidth - 4)) + 'px';
    tip.style.top = Math.max(2, Math.min(e.clientY - r.top + 14, r.height - tip.offsetHeight - 2)) + 'px';
    c.redraw();
  };
  c.addEventListener('pointermove', move); c.addEventListener('pointerdown', move);
  c.addEventListener('pointerleave', () => { hx = null; tip.hidden = true; c.redraw(); });
  paint();
  return box;
}

// heat: a rows × bins grid of dB values (Float32Array, row-major, row 0 at
// the top) drawn through the waterfall palette over [lo, hi].
function heatImage(data, rows, bins, lo, hi) {
  const off = document.createElement('canvas'); off.width = bins; off.height = rows;
  const g = off.getContext('2d'), img = g.createImageData(bins, rows), px = new Uint32Array(img.data.buffer), k = 255 / (hi - lo || 1);
  for (let i = 0; i < rows * bins; i++) px[i] = WF_LUT32[Math.max(0, Math.min(255, Math.round((data[i] - lo) * k)))];
  g.putImageData(img, 0, 0);
  return off;
}
// heatPlot: x axis in Hz (or offset), y axis labelled by yTicks [{y: 0..1, label}]
function heatPlot(off, { x0, x1, rel = 0, height = 150, yTicks = [], hmarks = [], vmarks = [], smooth = false } = {}) {
  const c = plotCanvas('fx-heat', height);
  return autoDraw(c, (g, W, H, s) => {
    const pl = 38 * s, pb = 16 * s;
    g.clearRect(0, 0, W, H);
    g.imageSmoothingEnabled = smooth;
    g.drawImage(off, pl, 0, W - pl, H - pb);
    g.font = `${10 * s}px ${css('--mono')}`;
    const muted = css('--muted');
    g.fillStyle = muted;
    for (const t of yTicks) g.fillText(t.label, 2 * s, Math.max(10 * s, t.y * (H - pb) + 3 * s));
    const step = niceStep(x1 - x0, W / s < 420 ? 4 : 7), X = (f) => pl + (f - x0) / (x1 - x0) * (W - pl);
    for (let f = Math.ceil((x0 - rel) / step) * step + rel; f <= x1; f += step) g.fillText(fmtHzAxis(f - rel, step), X(f) + 2 * s, H - 4 * s);
    for (const m of vmarks) { g.strokeStyle = m.color || '#ffffff'; g.globalAlpha = 0.55; g.setLineDash([3 * s, 4 * s]); g.beginPath(); g.moveTo(X(m.x), 0); g.lineTo(X(m.x), H - pb); g.stroke(); g.setLineDash([]); g.globalAlpha = 1; }
    for (const m of hmarks) { // horizontal guides for an audio spectrogram (frequency on y)
      const y = (1 - m.y) * (H - pb);
      g.strokeStyle = m.color || '#ffffff'; g.globalAlpha = 0.5; g.setLineDash([2 * s, 4 * s]); g.beginPath(); g.moveTo(pl, y); g.lineTo(W, y); g.stroke(); g.setLineDash([]); g.globalAlpha = 1;
      g.fillStyle = '#0b0c0e'; const tw = g.measureText(m.label).width; g.globalAlpha = 0.7; g.fillRect(W - tw - 8 * s, y - 11 * s, tw + 6 * s, 12 * s); g.globalAlpha = 1;
      g.fillStyle = m.color || '#ffffff'; g.fillText(m.label, W - tw - 5 * s, y - 2 * s);
    }
  });
}

// spectrogram of decoded audio: time on x, frequency (0..fmax) on y
function spectrogramPlot(st, { fmax, hmarks = [], height = 200 } = {}) {
  fmax = Math.min(fmax || st.rate / 2, st.rate / 2);
  const nb = Math.min(st.bins, Math.ceil(fmax / st.binHz) + 1), cols = st.cols;
  const vals = [];
  for (let i = 0; i < st.data.length; i += 7) vals.push(st.data[i]);
  vals.sort((a, b) => a - b);
  const lo = vals[Math.floor(vals.length * 0.08)], hi = vals[Math.floor(vals.length * 0.998)];
  // transpose: rows = frequency (high at top), cols = time
  const img = new Float32Array(nb * cols);
  for (let c = 0; c < cols; c++) for (let b = 0; b < nb; b++) img[(nb - 1 - b) * cols + c] = st.data[c * st.bins + b];
  const off = heatImage(img, nb, cols, lo, hi);
  const dur = st.cols * st.colS, c = plotCanvas('fx-heat', height);
  c.setAttribute('aria-label', `audio spectrogram, 0 to ${Math.round(fmax)} Hz over ${dur.toFixed(1)} s`);
  return autoDraw(c, (g, W, H, s) => {
    const pl = 38 * s, pb = 16 * s;
    g.clearRect(0, 0, W, H);
    g.imageSmoothingEnabled = true;
    g.drawImage(off, pl, 0, W - pl, H - pb);
    g.font = `${10 * s}px ${css('--mono')}`; g.fillStyle = css('--muted');
    const fs = niceStep(fmax, 4);
    for (let f = 0; f <= fmax; f += fs) g.fillText(fmtHzAxis(f, fs), 2 * s, Math.max(10 * s, (1 - f / fmax) * (H - pb) + 3 * s));
    const ts = niceStep(dur, W / s < 420 ? 4 : 8);
    for (let t = 0; t <= dur; t += ts) g.fillText((dur > 120 ? Math.round(t / 60) + 'm' : t.toFixed(ts < 1 ? 1 : 0) + 's'), pl + t / dur * (W - pl) + 2 * s, H - 4 * s);
    for (const m of hmarks) {
      if (m.hz > fmax) continue;
      const y = (1 - m.hz / fmax) * (H - pb), col = m.color || '#ffffff';
      g.strokeStyle = col; g.globalAlpha = 0.55; g.setLineDash([2 * s, 4 * s]); g.beginPath(); g.moveTo(pl, y); g.lineTo(W, y); g.stroke(); g.setLineDash([]); g.globalAlpha = 1;
      const tw = g.measureText(m.label).width;
      g.fillStyle = '#0b0c0e'; g.globalAlpha = 0.72; g.fillRect(W - tw - 8 * s, y - 12 * s, tw + 6 * s, 12 * s); g.globalAlpha = 1;
      g.fillStyle = col; g.fillText(m.label, W - tw - 5 * s, y - 3 * s);
    }
  });
}

// ---------- stat tiles ----------
// nerdGrid([[label, value, unit, explanation], ...]); null values are left out
function nerdGrid(rows) {
  return h('div', { class: 'nerd' }, ...rows.filter(r => r && r[1] != null && r[1] !== '' && !(typeof r[1] === 'number' && !Number.isFinite(r[1]))).map(([k, v, u, tip]) =>
    h('div', { class: 'nd', title: tip || null, tabindex: tip ? 0 : null }, h('div', { class: 'k' }, k), h('div', { class: 'v' }, String(v), u ? h('span', {}, ' ' + u) : ''), tip ? h('div', { class: 'tip' }, tip) : '')));
}
const fx = (v, d = 1) => v == null || !Number.isFinite(+v) ? null : (+v).toFixed(d);
const fxs = (v, d = 1) => v == null || !Number.isFinite(+v) ? null : (v > 0 ? '+' : v < 0 ? '−' : '') + Math.abs(v).toFixed(d);
const fmtHzU = (hz) => hz == null ? null : Math.abs(hz) >= 1e6 ? [fx(hz / 1e6, 3), 'MHz'] : Math.abs(hz) >= 1e3 ? [fx(hz / 1e3, Math.abs(hz) >= 1e5 ? 0 : 2), 'kHz'] : [fx(hz, hz % 1 ? 1 : 0), 'Hz'];

// ---------- radio math ----------
const C_MS = 299792458;
const wavelengthM = (hz) => C_MS / hz;
const fsplDB = (km, mhz) => 20 * Math.log10(km) + 20 * Math.log10(mhz) + 32.44;
const fresnelM = (km, hz) => { const d = km * 1000, l = C_MS / hz; return Math.sqrt(l * (d / 2) * (d / 2) / d); }; // first zone at the midpoint
const fmtLen = (m) => m >= 1 ? [fx(m, m >= 10 ? 1 : 2), 'm'] : [fx(m * 100, 1), 'cm'];
