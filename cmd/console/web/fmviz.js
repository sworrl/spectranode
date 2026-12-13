'use strict';
// FM screen pictures (fm.js): the tuning dial, the MPX and RF spectrum
// plots and the audio waterfall. Everything reads theme tokens at draw time
// (css() from gfx.js), so a skin or light/dark change re-colours it on the
// next frame; fmvRecolor() forces that redraw.

const FMV = {
  LO: 87900, HI: 107900,          // US FM band, kHz
  dials: new Set(), plots: new Set(),
};
// snap a kHz value onto the US grid (odd tenths, 200 kHz) or the fine 100 kHz grid
function fmSnap(khz, fine) {
  khz = Math.max(FMV.LO, Math.min(FMV.HI, khz));
  return fine ? Math.round(khz / 100) * 100 : FMV.LO + Math.round((khz - FMV.LO) / 200) * 200;
}
const fmMHz = (khz) => (khz / 1000).toFixed(1);
// a token, with a fallback when the page is between stylesheets
const fmTok = (n, d) => (typeof css === 'function' ? css(n) : '') || d || '';
// a token colour string as rgba with alpha a (canvas fills)
function fmAlpha(col, a) {
  const c = document.createElement('canvas').getContext('2d');
  c.fillStyle = col; const s = c.fillStyle;           // normalised #rrggbb or rgba()
  if (s[0] === '#') { const n = parseInt(s.slice(1), 16); return `rgba(${n >> 16 & 255},${n >> 8 & 255},${n & 255},${a})`; }
  return s.replace(/rgba?\(([^)]+)\)/, (m, p) => { const q = p.split(',').slice(0, 3); return `rgba(${q.join(',')},${a})`; });
}
// var(--x) → the token's value now (marker colours are stored as var() strings)
const fmCol = (v) => { const m = /^var\((--[\w-]+)\)$/.exec(v || ''); return m ? fmTok(m[1], '#888') : v || fmTok('--muted'); };

// ---------------------------------------------------------------- the dial
// Two strips: the whole band (tap or drag to jump) and a zoomed dial under a
// fixed needle (drag to tune, tap a spot to go there). Station marks come in
// as [{khz, color, label, kind:'cat'|'seek'}].
class FMDial {
  constructor(host, { onChange } = {}) {
    this.onChange = onChange || (() => { });
    this.khz = 101900; this.fine = false; this.marks = [];
    this.band = h('canvas', { class: 'fm-band', 'aria-hidden': 'true' });
    this.zoom = h('canvas', { class: 'fm-zoom', 'aria-hidden': 'true' });
    this.el = h('div', { class: 'fm-dialw', tabindex: '0', role: 'slider', 'aria-label': 'Tuning dial', 'aria-valuemin': fmMHz(FMV.LO), 'aria-valuemax': fmMHz(FMV.HI) }, this.band, this.zoom);
    host.replaceChildren(this.el);
    this.drag(this.band, true); this.drag(this.zoom, false);
    this.el.addEventListener('keydown', (e) => {
      const st = this.fine ? 100 : 200, k = { ArrowRight: st, ArrowUp: st, ArrowLeft: -st, ArrowDown: -st, PageUp: 1000, PageDown: -1000 }[e.key];
      if (k != null) { e.preventDefault(); this.move(this.khz + k, true); }
      else if (e.key === 'Home') { e.preventDefault(); this.move(FMV.LO, true); }
      else if (e.key === 'End') { e.preventDefault(); this.move(FMV.HI, true); }
    });
    this.zoom.addEventListener('wheel', (e) => { e.preventDefault(); this.move(this.khz + (e.deltaY > 0 || e.deltaX > 0 ? 1 : -1) * (this.fine ? 100 : 200), true); }, { passive: false });
    new ResizeObserver(() => this.draw()).observe(this.el);
    FMV.dials.add(this);
  }
  set(khz) { if (this.dragging) return; this.khz = khz; this.draw(); }
  setMarks(m) { this.marks = m || []; this.draw(); }
  move(khz, final) {
    const k = fmSnap(khz, this.fine);
    const changed = k !== this.khz;
    this.khz = k; this.draw();
    if (changed || final) this.onChange(k, final);
  }
  pxPerKhz() { return 14 / 100 * Math.min(1.6, Math.max(1, (this.zoom.clientWidth || 320) / 600)); } // ~14 px per 100 kHz
  drag(cv, whole) {
    let x0 = 0, k0 = 0, moved = false;
    const at = (ev) => {
      const r = cv.getBoundingClientRect(), x = ev.clientX - r.left;
      if (whole) return FMV.LO + (x / r.width) * (FMV.HI - FMV.LO);
      return this.khz + (x - r.width / 2) / this.pxPerKhz();
    };
    cv.addEventListener('pointerdown', (ev) => {
      if (ev.button > 0) return;
      cv.setPointerCapture(ev.pointerId); this.dragging = true; moved = false;
      x0 = ev.clientX; k0 = this.khz;
      if (whole) this.move(at(ev), false);
    });
    cv.addEventListener('pointermove', (ev) => {
      if (!this.dragging || !cv.hasPointerCapture(ev.pointerId)) return;
      if (Math.abs(ev.clientX - x0) > 4) moved = true;
      if (whole) this.move(at(ev), false);
      else if (moved) this.move(k0 - (ev.clientX - x0) / this.pxPerKhz(), false);
    });
    const up = (ev) => {
      if (!this.dragging) return;
      this.dragging = false;
      if (!whole && !moved) { this.move(at(ev), true); return; }  // a tap on the zoomed dial: go there
      this.move(this.khz, true);
    };
    cv.addEventListener('pointerup', up);
    cv.addEventListener('pointercancel', () => { this.dragging = false; });
  }
  draw() {
    if (!this.el.isConnected) return;
    this.el.setAttribute('aria-valuenow', fmMHz(this.khz));
    this.el.setAttribute('aria-valuetext', fmMHz(this.khz) + ' MHz');
    const dpr = Math.min(2, devicePixelRatio || 1);
    const fg = fmTok('--fg'), mut = fmTok('--muted'), line = fmTok('--line-2'), acc = fmTok('--accent'), font = fmTok('--mono', 'monospace'), ok = fmTok('--ok');
    // whole band
    {
      const c = this.band; fitCanvas(c, dpr);
      const g = c.getContext('2d'), W = c.width, H = c.height, X = (k) => (k - FMV.LO) / (FMV.HI - FMV.LO) * W;
      g.clearRect(0, 0, W, H);
      g.fillStyle = fmAlpha(line, 0.35); g.fillRect(0, H * 0.45, W, 1 * dpr);
      for (let k = 88000; k <= 107000; k += 1000) {
        const x = Math.round(X(k)) + 0.5, big = k % 2000 === 0;
        g.fillStyle = mut; g.fillRect(x, H * (big ? 0.3 : 0.38), 1, H * (big ? 0.3 : 0.14));
        if (big && W / dpr > 280) { g.font = `${9 * dpr}px ${font}`; g.textAlign = 'center'; g.fillText(String(k / 1000), x, H - 2 * dpr); }
      }
      for (const m of this.marks) {
        const x = X(m.khz);
        g.fillStyle = fmCol(m.color);
        if (m.kind === 'seek') g.fillRect(x - dpr, H * 0.05, 2 * dpr, H * 0.22);
        else g.fillRect(x - 0.75 * dpr, H * 0.25, 1.5 * dpr, H * 0.35);
      }
      const nx = X(this.khz);
      g.fillStyle = acc; g.fillRect(nx - dpr, 0, 2 * dpr, H * 0.7);
    }
    // zoomed dial under a fixed needle
    {
      const c = this.zoom; fitCanvas(c, dpr);
      const g = c.getContext('2d'), W = c.width, H = c.height, ppk = this.pxPerKhz() * dpr, X = (k) => W / 2 + (k - this.khz) * ppk;
      const span = W / ppk / 2, k0 = Math.max(FMV.LO - 200, this.khz - span - 100), k1 = Math.min(FMV.HI + 200, this.khz + span + 100);
      g.clearRect(0, 0, W, H);
      // out of band shading
      g.fillStyle = fmAlpha(mut, 0.12);
      if (X(FMV.LO) > 0) g.fillRect(0, 0, X(FMV.LO - 100), H);
      if (X(FMV.HI) < W) g.fillRect(X(FMV.HI + 100), 0, W - X(FMV.HI + 100), H);
      g.font = `${10 * dpr}px ${font}`; g.textAlign = 'center';
      for (let k = Math.ceil(k0 / 100) * 100; k <= k1; k += 100) {
        if (k < FMV.LO - 100 || k > FMV.HI + 100) continue;
        const x = Math.round(X(k)) + 0.5, mhz = k % 1000 === 0, odd = (k / 100) % 2 === 1;
        const len = mhz ? 0.34 : odd ? 0.2 : 0.11;
        g.fillStyle = mhz ? fg : mut; g.globalAlpha = mhz || odd ? 1 : 0.6;
        g.fillRect(x, 0, 1, H * len);
        g.globalAlpha = 1;
        if (mhz) { g.fillStyle = fg; g.fillText(String(k / 1000), x, H * 0.34 + 11 * dpr); }
      }
      // station marks: catalogue stems at the bottom, soft-seek dots above
      const used = [];
      for (const m of this.marks) {
        if (m.khz < k0 || m.khz > k1) continue;
        const x = X(m.khz), col = fmCol(m.color);
        if (m.kind === 'seek') {
          g.fillStyle = col; g.beginPath(); g.arc(x, H * 0.62, 3 * dpr, 0, Math.PI * 2); g.fill();
          continue;
        }
        g.fillStyle = col; g.fillRect(x - dpr, H * 0.7, 2 * dpr, H * 0.3);
        if (m.label && !used.some(u => Math.abs(u - x) < 46 * dpr)) {
          used.push(x);
          g.font = `${9 * dpr}px ${font}`; g.fillStyle = col; g.fillText(m.label, x, H * 0.7 - 3 * dpr);
        }
      }
      // needle
      g.fillStyle = acc; g.fillRect(W / 2 - dpr, 0, 2 * dpr, H);
      g.beginPath(); g.moveTo(W / 2 - 6 * dpr, 0); g.lineTo(W / 2 + 6 * dpr, 0); g.lineTo(W / 2, 7 * dpr); g.closePath(); g.fill();
    }
  }
}

// ---------------------------------------------------------------- spectrum plots
// fmPlot draws one spectrum: db[] spread evenly over x0..x1 (Hz), shaded
// regions [{a, b, label, color}] and point marks [{x, label, color}]. xFmt
// labels the axis. Returns nothing; draws at the canvas's CSS size.
function fmPlot(cv, { db, x0, x1, regions = [], marks = [], xFmt = (x) => (x / 1000).toFixed(0), xTicks = 5, floor = null, range = null }) {
  if (!cv.isConnected) return;
  const dpr = Math.min(2, devicePixelRatio || 1);
  fitCanvas(cv, dpr);
  const g = cv.getContext('2d'), W = cv.width, H = cv.height;
  const font = fmTok('--mono', 'monospace'), mut = fmTok('--muted'), line = fmTok('--line'), acc = fmTok('--accent'), bg = fmTok('--screen-bg', fmTok('--panel'));
  g.fillStyle = bg; g.fillRect(0, 0, W, H);
  if (!db?.length) return;
  const pad = { l: 30 * dpr, r: 6 * dpr, t: 18 * dpr, b: 16 * dpr };
  let lo = Infinity, hi = -Infinity;
  for (const v of db) if (Number.isFinite(v)) { if (v < lo) lo = v; if (v > hi) hi = v; }
  if (!Number.isFinite(lo)) return;
  if (floor != null && Number.isFinite(floor)) lo = Math.min(lo, floor);
  lo = Math.floor((lo - 3) / 10) * 10; hi = Math.ceil((hi + 3) / 10) * 10; if (hi - lo < 20) hi = lo + 20;
  if (range) { lo = Math.floor(range[0] / 10) * 10; hi = Math.ceil(range[1] / 10) * 10; if (hi - lo < 20) hi = lo + 20; }
  const X = (x) => pad.l + (x - x0) / (x1 - x0) * (W - pad.l - pad.r), Y = (v) => pad.t + (hi - v) / (hi - lo) * (H - pad.t - pad.b);
  // regions behind everything, labels staggered on two rows
  g.font = `${9 * dpr}px ${font}`; g.textBaseline = 'alphabetic';
  regions.forEach((r, i) => {
    const a = X(Math.max(x0, r.a)), b = X(Math.min(x1, r.b)), col = fmCol(r.color);
    if (b <= a) return;
    g.fillStyle = fmAlpha(col, 0.16); g.fillRect(a, pad.t, Math.max(dpr, b - a), H - pad.t - pad.b);
    g.fillStyle = col; g.textAlign = 'center';
    g.fillText(r.label, Math.max(pad.l + 14 * dpr, Math.min(W - 14 * dpr, (a + b) / 2)), (i % 2 ? 16 : 8) * dpr + 1);
  });
  // grid
  g.strokeStyle = line; g.lineWidth = 1; g.fillStyle = mut; g.textAlign = 'right';
  for (let v = lo; v <= hi; v += 10) {
    const y = Math.round(Y(v)) + 0.5;
    g.globalAlpha = 0.6; g.beginPath(); g.moveTo(pad.l, y); g.lineTo(W - pad.r, y); g.stroke(); g.globalAlpha = 1;
    if ((v - lo) % 20 === 0) g.fillText(String(v), pad.l - 3 * dpr, y + 3 * dpr);
  }
  g.textAlign = 'center';
  for (let i = 0; i <= xTicks; i++) { const x = x0 + (x1 - x0) * i / xTicks; g.textAlign = i === 0 ? 'left' : i === xTicks ? 'right' : 'center'; g.fillText(xFmt(x), X(x), H - 4 * dpr); }
  // trace
  const n = db.length, step = (x1 - x0) / n;
  g.beginPath();
  for (let i = 0; i < n; i++) { const v = Number.isFinite(db[i]) ? db[i] : lo; const x = X(x0 + (i + 0.5) * step), y = Y(v); i ? g.lineTo(x, y) : g.moveTo(x, y); }
  g.strokeStyle = acc; g.lineWidth = 1.25 * dpr; g.stroke();
  g.lineTo(X(x1), Y(lo)); g.lineTo(X(x0), Y(lo)); g.closePath(); g.fillStyle = fmAlpha(acc, 0.14); g.fill();
  for (const m of marks) {
    const x = X(m.x); if (x < pad.l || x > W - pad.r) continue;
    g.strokeStyle = fmCol(m.color); g.setLineDash([3 * dpr, 3 * dpr]); g.beginPath(); g.moveTo(x, pad.t); g.lineTo(x, H - pad.b); g.stroke(); g.setLineDash([]);
  }
}

// ---------------------------------------------------------------- audio waterfall
// A scrolling picture of the FM audio from an AnalyserNode: newest slice at
// the top, pitch left to right (0 to half the stream rate), brighter is
// louder. Uses the console's waterfall palette (WF_LUT32, gfx.js).
class FMWaterfall {
  constructor(cv, spec) { this.cv = cv; this.spec = spec; this.an = null; this.raf = 0; this.last = 0; this.buf = null; }
  attach(an) { this.an = an; this.buf = new Float32Array(an.frequencyBinCount); this.start(); }
  detach() { this.an = null; this.stop(); }
  start() {
    if (this.raf) return;
    const tick = (t) => {
      this.raf = 0;
      if (!this.an || !this.cv.isConnected) return;
      const slow = typeof GFX !== 'undefined' && !GFX.motion; // reduced motion: fewer, steadier frames
      if (!document.hidden && t - this.last >= (slow ? 125 : 33)) { this.last = t; this.row(); }
      this.raf = requestAnimationFrame(tick);
    };
    this.raf = requestAnimationFrame(tick);
  }
  stop() { if (this.raf) cancelAnimationFrame(this.raf); this.raf = 0; }
  row() {
    const cv = this.cv, dpr = Math.min(2, devicePixelRatio || 1);
    if (fitCanvas(cv, dpr)) { const g = cv.getContext('2d'); g.fillStyle = fmTok('--screen-bg'); g.fillRect(0, 0, cv.width, cv.height); this.img = null; }
    const g = cv.getContext('2d'), W = cv.width, H = cv.height;
    this.an.getFloatFrequencyData(this.buf);
    const nb = this.buf.length;
    if (!this.img || this.img.width !== W) { this.img = g.createImageData(W, Math.max(1, Math.round(dpr))); this.px = new Uint32Array(this.img.data.buffer); }
    g.drawImage(cv, 0, 0, W, H - this.img.height, 0, this.img.height, W, H - this.img.height);
    const lut = typeof WF_LUT32 !== 'undefined' ? WF_LUT32 : null, lo = -100, hi = -25, rows = this.img.height;
    for (let x = 0; x < W; x++) {
      const b0 = Math.floor(x / W * nb), b1 = Math.max(b0 + 1, Math.floor((x + 1) / W * nb));
      let m = -200; for (let b = b0; b < b1; b++) if (this.buf[b] > m) m = this.buf[b];
      const i = Math.max(0, Math.min(255, ((m - lo) / (hi - lo) * 255) | 0));
      const c = lut ? lut[i] : (0xff000000 | (i << 16) | (i << 8) | i);
      for (let r = 0; r < rows; r++) this.px[r * W + x] = c;
    }
    g.putImageData(this.img, 0, 0);
    if (this.spec) this.drawSpec();
  }
  drawSpec() {
    const cv = this.spec, dpr = Math.min(2, devicePixelRatio || 1);
    fitCanvas(cv, dpr);
    const g = cv.getContext('2d'), W = cv.width, H = cv.height, nb = this.buf.length;
    g.clearRect(0, 0, W, H);
    g.beginPath();
    for (let x = 0; x < W; x++) {
      const b = Math.floor(x / W * nb), v = Math.max(0, Math.min(1, (this.buf[b] + 100) / 75));
      const y = H - v * H; x ? g.lineTo(x, y) : g.moveTo(x, y);
    }
    g.strokeStyle = fmTok('--accent'); g.lineWidth = dpr; g.stroke();
  }
}

// skins and light/dark: redraw what's on screen
function fmvRecolor() { for (const d of FMV.dials) d.draw(); for (const f of FMV.plots) f(); }
addEventListener('sn-look', () => requestAnimationFrame(fmvRecolor));
new MutationObserver(() => requestAnimationFrame(fmvRecolor)).observe(document.documentElement, { attributes: true, attributeFilter: ['data-theme', 'data-skin'] });
matchMedia('(prefers-color-scheme: dark)').addEventListener?.('change', () => requestAnimationFrame(fmvRecolor));

// ---------------------------------------------------------------- live rows
// FMS: one shared reader of api/scanner/fm/stream (NDJSON, ~20 rows a
// second while listening). Open only while something on screen wants it:
// sub(fn) adds a listener and opens the stream, the returned function
// removes it and closes the stream when nobody is left. Each message is
// {t, seq, rf, rf_lo, rf_hi, mpx, mpx_lo, mpx_hi, rssi_dbfs, snr_db, stereo,
// rds_ok_pct, class}; rf and mpx arrive decoded to Uint8Array.
const FMS = {
  subs: new Set(), ac: null, status: 'closed', err: '', rate: 0, n: 0, t0: 0, last: null,
  sub(fn) {
    this.subs.add(fn);
    if (!this.ac) this.open();
    return () => { this.subs.delete(fn); if (!this.subs.size) this.close(); };
  },
  b64(s) { const r = atob(s || ''), u = new Uint8Array(r.length); for (let i = 0; i < r.length; i++) u[i] = r.charCodeAt(i); return u; },
  async open() {
    const ac = this.ac = new AbortController();
    this.status = 'connecting'; this.err = '';
    try {
      const r = await fetch('api/scanner/fm/stream?fps=20', { signal: ac.signal, cache: 'no-store' });
      if (!r.ok) throw new Error(r.status === 404 ? 'the live stream isn’t available on this hub yet' : 'HTTP ' + r.status);
      this.status = 'open';
      const rd = r.body.getReader(), dec = new TextDecoder();
      let buf = '';
      for (;;) {
        const { value, done } = await rd.read();
        if (done) throw new Error('the stream ended');
        buf += dec.decode(value, { stream: true });
        let i;
        while ((i = buf.indexOf('\n')) >= 0) {
          const line = buf.slice(0, i).trim(); buf = buf.slice(i + 1);
          if (!line) continue;
          let m; try { m = JSON.parse(line); } catch { continue; }
          if (m.seq == null) continue;                 // keep-alive
          if (m.rf) m.rf = this.b64(m.rf);
          if (m.mpx) m.mpx = this.b64(m.mpx);
          const now = performance.now();
          if (!this.t0 || now - this.t0 > 2000) { this.rate = this.t0 ? this.n / ((now - this.t0) / 1000) : 0; this.t0 = now; this.n = 0; }
          this.n++; this.last = m; this.lastAt = Date.now();
          for (const fn of this.subs) { try { fn(m); } catch { } }
        }
      }
    } catch (e) {
      if (ac.signal.aborted) return;
      this.status = 'error'; this.err = e.message || String(e);
      for (const fn of this.subs) { try { fn(null); } catch { } }
      this.ac = null;
      setTimeout(() => { if (this.subs.size && !this.ac) this.open(); }, 2500);
    }
  },
  close() { this.ac?.abort(); this.ac = null; this.status = 'closed'; this.rate = 0; this.t0 = 0; this.n = 0; },
};
// bytes (0–255 over lo..hi dB) → dB array
function fmRowDb(u, lo, hi) { const d = new Float32Array(u.length), k = (hi - lo) / 255; for (let i = 0; i < u.length; i++) d[i] = lo + u[i] * k; return d; }

// FMRowFall: a waterfall fed one row per stream message, newest at the top.
// Rows are queued and drawn on the next animation frame (several at once
// with reduced motion), so the picture scrolls at the stream's own pace.
// The colour range follows the stream's lo/hi slowly so it doesn't flicker.
class FMRowFall {
  constructor(cv) { this.cv = cv; this.q = []; this.raf = 0; this.lo = null; this.hi = null; this.last = 0; }
  push(u, lo, hi) {
    if (!u?.length) return;
    if (this.lo == null) { this.lo = lo; this.hi = hi; } else { this.lo += (lo - this.lo) * 0.05; this.hi += (hi - this.hi) * 0.05; }
    this.q.push([u, lo, hi]); if (this.q.length > 60) this.q.splice(0, this.q.length - 60);
    if (!this.raf) this.raf = requestAnimationFrame((t) => this.flush(t));
  }
  clear() { this.q = []; const c = this.cv; if (c.width) { const g = c.getContext('2d'); g.fillStyle = fmTok('--screen-bg'); g.fillRect(0, 0, c.width, c.height); } }
  flush(t) {
    this.raf = 0;
    const slow = typeof GFX !== 'undefined' && !GFX.motion;
    if (slow && t - this.last < 125) { this.raf = requestAnimationFrame((x) => this.flush(x)); return; }
    this.last = t;
    const cv = this.cv; if (!cv.isConnected || !cv.clientWidth) { this.q = []; return; }
    const dpr = Math.min(2, devicePixelRatio || 1);
    if (fitCanvas(cv, dpr)) { this.img = null; this.clear(); }
    const g = cv.getContext('2d'), W = cv.width, H = cv.height, rh = Math.max(1, Math.round(dpr));
    if (!this.img || this.img.width !== W) { this.img = g.createImageData(W, rh); this.px = new Uint32Array(this.img.data.buffer); }
    const rows = this.q.splice(0), lut = typeof WF_LUT32 !== 'undefined' ? WF_LUT32 : null;
    const sh = rows.length * rh;
    if (sh < H) g.drawImage(cv, 0, 0, W, H - sh, 0, sh, W, H - sh);
    rows.forEach(([u, lo, hi], ri) => {
      const n = u.length, span = (this.hi - this.lo) || 1, k = (hi - lo) / 255;
      for (let x = 0; x < W; x++) {
        const b0 = Math.floor(x / W * n), b1 = Math.max(b0 + 1, Math.floor((x + 1) / W * n));
        let m = 0; for (let b = b0; b < b1; b++) if (u[b] > m) m = u[b];
        const i = Math.max(0, Math.min(255, (((lo + m * k) - this.lo) / span * 255) | 0));
        const c = lut ? lut[i] : (0xff000000 | (i << 16) | (i << 8) | i);
        for (let r = 0; r < rh; r++) this.px[r * W + x] = c;
      }
      g.putImageData(this.img, 0, (rows.length - 1 - ri) * rh);
    });
  }
}
