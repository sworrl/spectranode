'use strict';
// Graphics for the console. Every heavy visual (backdrop, waterfall, globe)
// has a WebGL renderer and a Canvas 2D renderer drawing the same thing;
// feature detection picks one, and the badge in the top bar shows which.
// The Canvas path is not a degraded mode: it is what a machine without GPU
// acceleration sees, so it gets the same look.

const GFX = (() => {
  let forced = 'auto';
  try { forced = localStorage.getItem('sn_gfx') || 'auto'; } catch { }
  let motion = true;
  try { motion = localStorage.getItem('sn_motion') !== 'off'; } catch { }
  let glOK = false, gl2 = false;
  try {
    const c = document.createElement('canvas');
    const g = c.getContext('webgl2') || c.getContext('webgl') || c.getContext('experimental-webgl');
    glOK = !!g; gl2 = !!g && typeof WebGL2RenderingContext !== 'undefined' && g instanceof WebGL2RenderingContext;
    g?.getExtension('WEBGL_lose_context')?.loseContext();
  } catch { }
  const reduced = matchMedia('(prefers-reduced-motion: reduce)');
  return {
    get gl() { return glOK && forced !== 'canvas'; },
    available: glOK, gl2,
    get forced() { return forced; },
    set forced(v) { forced = v; try { localStorage.setItem('sn_gfx', v); } catch { } },
    get motion() { return motion && !reduced.matches; },
    set motion(v) { motion = v; try { localStorage.setItem('sn_motion', v ? 'on' : 'off'); } catch { } },
    reduced,
    label() { return this.gl ? (gl2 ? 'WebGL 2' : 'WebGL') : 'Canvas 2D'; },
  };
})();

const css = (n) => getComputedStyle(document.documentElement).getPropertyValue(n).trim();
function hexRGB(c) {
  c = c.trim();
  if (c.startsWith('#')) {
    if (c.length === 4) c = '#' + [...c.slice(1)].map(x => x + x).join('');
    const n = parseInt(c.slice(1, 7), 16);
    return [(n >> 16) & 255, (n >> 8) & 255, n & 255];
  }
  const m = c.match(/[\d.]+/g);
  return m ? m.slice(0, 3).map(Number) : [128, 128, 128];
}

// ---------- WebGL plumbing ----------
function glProgram(gl, vs, fs) {
  const sh = (type, src) => {
    const s = gl.createShader(type);
    gl.shaderSource(s, src); gl.compileShader(s);
    if (!gl.getShaderParameter(s, gl.COMPILE_STATUS)) throw new Error(gl.getShaderInfoLog(s));
    return s;
  };
  const p = gl.createProgram();
  gl.attachShader(p, sh(gl.VERTEX_SHADER, vs)); gl.attachShader(p, sh(gl.FRAGMENT_SHADER, fs));
  gl.linkProgram(p);
  if (!gl.getProgramParameter(p, gl.LINK_STATUS)) throw new Error(gl.getProgramInfoLog(p));
  return p;
}
const QUAD_VS = 'attribute vec2 a;varying vec2 uv;void main(){uv=a*.5+.5;gl_Position=vec4(a,0.,1.);}';
function glQuad(gl, prog) {
  const b = gl.createBuffer();
  gl.bindBuffer(gl.ARRAY_BUFFER, b);
  gl.bufferData(gl.ARRAY_BUFFER, new Float32Array([-1, -1, 1, -1, -1, 1, 1, 1]), gl.STATIC_DRAW);
  const loc = gl.getAttribLocation(prog, 'a');
  gl.enableVertexAttribArray(loc);
  gl.vertexAttribPointer(loc, 2, gl.FLOAT, false, 0, 0);
}
function glContext(canvas) {
  if (!GFX.gl) return null;
  try { return canvas.getContext('webgl2', { antialias: false, premultipliedAlpha: false }) || canvas.getContext('webgl', { antialias: false, premultipliedAlpha: false }); }
  catch { return null; }
}
// fitCanvas sizes a canvas's backing store to its CSS box × scale.
function fitCanvas(c, scale = devicePixelRatio || 1, maxW = 4096) {
  const w = Math.max(1, Math.min(maxW, Math.round(c.clientWidth * scale))), hh = Math.max(1, Math.round(c.clientHeight * scale));
  if (c.width !== w || c.height !== hh) { c.width = w; c.height = hh; return true; }
  return false;
}

function themeDark() {
  const t = document.documentElement.dataset.theme;
  return t ? t === 'dark' : matchMedia('(prefers-color-scheme: dark)').matches;
}

// ---------- color maps ----------
// Waterfall palette: near-black → deep teal → ice → amber → white, so a
// carrier reads as heat against a cool floor.
const WF_STOPS = [[0, [9, 10, 12]], [0.2, [16, 34, 44]], [0.38, [26, 78, 96]], [0.52, [54, 142, 160]], [0.64, [142, 197, 255]], [0.78, [242, 163, 58]], [0.9, [239, 91, 76]], [1, [255, 246, 228]]];
const WF_LUT = (() => {
  const lut = new Uint8Array(256 * 4);
  for (let i = 0; i < 256; i++) {
    const x = i / 255;
    let k = 0; while (k < WF_STOPS.length - 2 && x > WF_STOPS[k + 1][0]) k++;
    const [a, ca] = WF_STOPS[k], [b, cb] = WF_STOPS[k + 1], f = (x - a) / (b - a);
    for (let j = 0; j < 3; j++) lut[i * 4 + j] = Math.round(ca[j] + (cb[j] - ca[j]) * f);
    lut[i * 4 + 3] = 255;
  }
  return lut;
})();
const WF_LUT32 = new Uint32Array(WF_LUT.buffer);
// wfRetint rebuilds the palette in place from the skin's --wf-stops
// ("pos #rrggbb, ..."; theme-pack.css), or the default stops above. Every
// view shares WF_LUT/WF_LUT32, so the next row drawn anywhere uses it; GL
// waterfalls re-upload their copy on the sn-look event (theme.js).
function wfRetint() {
  let stops = WF_STOPS;
  const raw = getComputedStyle(document.documentElement).getPropertyValue('--wf-stops').trim();
  if (raw) {
    const p = raw.split(',').map((x) => x.trim().split(/\s+/)).filter((a) => a.length === 2 && /^#[0-9a-f]{6}$/i.test(a[1]))
      .map(([q, c]) => [parseFloat(q), [1, 3, 5].map((i) => parseInt(c.slice(i, i + 2), 16))]).filter((a) => a[0] >= 0 && a[0] <= 1);
    if (p.length >= 2) stops = p.sort((a, b) => a[0] - b[0]);
  }
  for (let i = 0; i < 256; i++) {
    const x = i / 255;
    let k = 0; while (k < stops.length - 2 && x > stops[k + 1][0]) k++;
    const [a, ca] = stops[k], [b, cb] = stops[k + 1], f = b > a ? Math.max(0, Math.min(1, (x - a) / (b - a))) : 0;
    for (let j = 0; j < 3; j++) WF_LUT[i * 4 + j] = Math.round(ca[j] + (cb[j] - ca[j]) * f);
    WF_LUT[i * 4 + 3] = 255;
  }
}
wfRetint();

// ---------- waterfall + spectrum ----------
// Draws the scanner's spectrum WebSocket (header JSON + 16-byte-headed
// uint8 rows). The waterfall is a ring-buffer texture (WebGL) or a ring of
// ImageData rows (Canvas); the trace above it is 2D in both.
// A radio's own feed can hop: the voice watch dwells on six windows in
// turn (146.0, 147.2, 441.8, 443.8, 462.4, 467.4 MHz), so one picture of
// "whatever it's tuned to" lurched every few seconds. Each window now
// keeps its own trace and waterfall history; a strip of tabs shows which
// one is live (dot) and when the others are due back, and only the live
// window's waterfall advances. "Busiest" holds the window the radio spends
// most time on, "All" shows every window side by side, and a tab pins one.
// This is display only: the radio's hop schedule doesn't change.
class Waterfall {
  constructor(host, { rows = 384, compact = false } = {}) {
    this.host = host; this.rows = rows; this.compact = compact;
    host.classList.add('wf');
    this.specC = h('canvas', { class: 'wf-spec' });
    this.fallC = h('canvas', { class: 'wf-fall' });
    this.tip = h('div', { class: 'wf-tip', hidden: true });
    this.status = h('div', { class: 'wf-status' }, 'connecting…');
    this.read = h('div', { class: 'sov-read', hidden: true }); // floor, peak, SNR… (specov.js)
    host.replaceChildren(this.specC, this.fallC, this.tip, this.status, this.read);
    this.strip = h('div', { class: 'wf-wins', hidden: true, role: 'tablist', 'aria-label': 'Windows this radio visits' });
    this.legend = h('div', { class: 'wf-legend small muted', hidden: true });
    host.before(this.strip);
    host.after(this.legend);
    if (typeof SOV === 'object') { // overlay toggles, shared by every chart
      this.sovLeg = SOV.legend();
      host.before(this.sovLeg); // between the window tabs and the chart
      this.onSov = () => { this.dirty = true; this.readSig = ''; this.updRead(); };
      addEventListener('sov-change', this.onSov); addEventListener('sov-chans', this.onSov);
    }
    this.gl = glContext(this.fallC);
    if (this.gl) { try { this.setupGL(); } catch (e) { console.warn('waterfall GL', e); this.gl = null; } }
    if (!this.gl) { this.fctx = this.fallC.getContext('2d'); }
    this.sctx = this.specC.getContext('2d');
    this.bins = 0; this.meta = null; this.last = null; this.peak = null; this.avg = null; this.dirty = false;
    this.wins = new Map(); this.liveKey = null; this.marks = [];
    try { this.view = localStorage.getItem('wf-view') || 'busiest'; } catch { this.view = 'busiest'; }
    this.frames = 0; this.fps = 0; this.fpsT = performance.now(); this.stripT = 0;
    this.onmeta = null;
    for (const c of [this.specC, this.fallC]) {
      c.addEventListener('mousemove', (e) => this.hover(e));
      c.addEventListener('mouseleave', () => { this.tip.hidden = true; this.hx = null; this.dirty = true; });
      c.addEventListener('click', (e) => this.onclick?.(this.freqAt(e)));
    }
    this.ro = new ResizeObserver(() => { this.resized = true; this.dirty = true; });
    this.ro.observe(host);
  }
  setupGL() {
    const gl = this.gl, two = GFX.gl2 && gl instanceof WebGL2RenderingContext;
    this.two = two;
    const fs = `precision mediump float;varying vec2 uv;uniform sampler2D data,lut;uniform float head,rows;
void main(){float y=fract((head+(1.-uv.y)*rows)/rows);float v=texture2D(data,vec2(uv.x,y)).r;gl_FragColor=texture2D(lut,vec2(v*255./256.+.5/256.,.5));}`;
    this.prog = glProgram(gl, QUAD_VS, fs);
    gl.useProgram(this.prog);
    glQuad(gl, this.prog);
    this.u = { head: gl.getUniformLocation(this.prog, 'head'), rows: gl.getUniformLocation(this.prog, 'rows'), data: gl.getUniformLocation(this.prog, 'data'), lut: gl.getUniformLocation(this.prog, 'lut') };
    gl.pixelStorei(gl.UNPACK_ALIGNMENT, 1);
    this.lutTex = gl.createTexture();
    gl.activeTexture(gl.TEXTURE1); gl.bindTexture(gl.TEXTURE_2D, this.lutTex);
    gl.texImage2D(gl.TEXTURE_2D, 0, gl.RGBA, 256, 1, 0, gl.RGBA, gl.UNSIGNED_BYTE, WF_LUT);
    for (const [k, v] of [[gl.TEXTURE_MIN_FILTER, gl.LINEAR], [gl.TEXTURE_MAG_FILTER, gl.LINEAR], [gl.TEXTURE_WRAP_S, gl.CLAMP_TO_EDGE], [gl.TEXTURE_WRAP_T, gl.CLAMP_TO_EDGE]]) gl.texParameteri(gl.TEXTURE_2D, k, v);
    gl.uniform1i(this.u.data, 0); gl.uniform1i(this.u.lut, 1);
    addEventListener('sn-look', () => { // a new skin: re-upload the palette
      try { gl.activeTexture(gl.TEXTURE1); gl.bindTexture(gl.TEXTURE_2D, this.lutTex); gl.texImage2D(gl.TEXTURE_2D, 0, gl.RGBA, 256, 1, 0, gl.RGBA, gl.UNSIGNED_BYTE, WF_LUT); this.dirty = true; } catch { /* context gone */ }
    });
    this.maxTex = gl.getParameter(gl.MAX_TEXTURE_SIZE);
  }
  // allocate drops every window's history and starts over at this bin count.
  allocate(bins) {
    for (const w of this.wins.values()) if (w.tex) this.gl?.deleteTexture(w.tex);
    this.wins.clear(); this.liveKey = null;
    this.bins = bins;
    this.avg = new Float32Array(bins); this.peak = new Float32Array(bins); this.last = null;
  }
  // one window's buffers: its own ring of rows (a texture or a canvas), trace and peak hold
  newWin(key, meta) {
    const bins = this.bins, w = { key, meta, head: 0, avg: new Float32Array(bins), peak: new Float32Array(bins), last: null, serverPeak: null,
      visits: 0, lastStart: 0, lastSeen: 0, period: 0, liveMs: 0, rowsIn: 0 };
    if (this.gl) {
      const gl = this.gl;
      w.tex = gl.createTexture();
      gl.activeTexture(gl.TEXTURE0); gl.bindTexture(gl.TEXTURE_2D, w.tex);
      const fmt = this.two ? gl.R8 : gl.LUMINANCE, src = this.two ? gl.RED : gl.LUMINANCE;
      gl.texImage2D(gl.TEXTURE_2D, 0, fmt, bins, this.rows, 0, src, gl.UNSIGNED_BYTE, new Uint8Array(bins * this.rows));
      for (const [k, v] of [[gl.TEXTURE_MIN_FILTER, gl.NEAREST], [gl.TEXTURE_MAG_FILTER, gl.NEAREST], [gl.TEXTURE_WRAP_S, gl.CLAMP_TO_EDGE], [gl.TEXTURE_WRAP_T, gl.CLAMP_TO_EDGE]]) gl.texParameteri(gl.TEXTURE_2D, k, v);
    } else {
      w.off = document.createElement('canvas'); w.off.width = bins; w.off.height = this.rows;
      w.octx = w.off.getContext('2d');
      w.octx.fillStyle = `rgb(${WF_LUT[0]},${WF_LUT[1]},${WF_LUT[2]})`; w.octx.fillRect(0, 0, bins, this.rows);
      w.rowImg = w.octx.createImageData(bins, 1);
      w.row32 = new Uint32Array(w.rowImg.data.buffer);
    }
    this.wins.set(key, w);
    if (this.wins.size > 10) { // a radio that wandered: forget the window seen longest ago
      const old = [...this.wins.values()].filter(x => x.key !== key).sort((a, b) => a.lastSeen - b.lastSeen)[0];
      if (old.tex) this.gl.deleteTexture(old.tex);
      this.wins.delete(old.key);
    }
    return w;
  }
  // which window a header belongs to: one per tuning for a radio's own
  // feed (or follow mode); a live view or a sweep is one picture that
  // starts over when it's retuned, as before
  winKey(m) {
    const k = (m.source || '').split(':')[0];
    return k === 'radio' || (k === 'follow' && m.source !== 'follow:mapping') ? `${m.device || ''}|${m.start_hz}|${m.stop_hz}` : 'single';
  }
  get multi() { return this.wins.size > 1; }
  // the windows on screen: one (pinned, or the busiest) or all of them in frequency order
  shown() {
    const ws = [...this.wins.values()];
    if (ws.length <= 1) return ws;
    if (this.view === 'all') return ws.sort((a, b) => a.meta.start_hz - b.meta.start_hz);
    const pin = this.wins.get(this.view);
    if (pin) return [pin];
    let best = this.wins.get(this.busiest) || ws[0];
    for (const w of ws) if (w.liveMs > best.liveMs * 1.25) best = w; // hysteresis: a near tie doesn't flip it
    this.busiest = best.key;
    return [best];
  }
  setView(v) {
    this.view = v;
    try { localStorage.setItem('wf-view', v); } catch { }
    this.stripSig = ''; this.renderStrip(); this.syncShown(); this.dirty = true;
  }
  // keep the old single-window fields pointing at what's shown (labels, hover, lora.js)
  syncShown() {
    const s = this.shown();
    const w = s.length === 1 ? s[0] : this.wins.get(this.liveKey);
    if (!w) return;
    this.avg = w.avg; this.peak = w.peak; this.last = w.last;
    if (this.multi && this.shownKey !== (s.length === 1 ? w.key : 'all')) {
      this.shownKey = s.length === 1 ? w.key : 'all';
      this.onmeta?.(w.meta);
    }
  }
  wantBins() {
    const w = Math.round((this.host.clientWidth || 800) * Math.min(2, devicePixelRatio || 1));
    return Math.max(256, Math.min(this.maxTex || 4096, 4096, w));
  }
  // The stream is a fetch() body (see cmd/console/feed.go): frames of
  // [kind u8][len u32 LE][body], kind 0 = JSON header, 1 = scanner row.
  connect(opts = {}) {
    this.close();
    this.closed = false;
    this.opts = { fps: 20, dbMin: -110, dbMax: -20, ...this.opts, ...opts };
    const o = this.opts;
    if (this.bins) this.allocate(this.bins); // new radio or dB range: the old rows don't apply
    this.stripSig = ''; this.renderStrip();
    const q = new URLSearchParams({ bins: this.wantBins(), fps: o.fps, db_min: o.dbMin, db_max: o.dbMax, peak: '1' });
    if (o.device) q.set('device', o.device);   // a radio's own feed ("auto": whichever is producing)
    const ac = this.ac = new AbortController();
    this.setStatus(this.bins ? '' : 'connecting…');
    (async () => {
      const r = await fetch('api/spectrum/feed?' + q, { signal: ac.signal, cache: 'no-store' });
      if (!r.ok) throw new Error((await r.text()).trim() || r.status);
      if (!this.bins) this.setStatus('waiting for spectrum…');
      const rd = r.body.getReader();
      let buf = new Uint8Array(0);
      for (;;) {
        const { value, done } = await rd.read();
        if (done) break;
        const nb = new Uint8Array(buf.length + value.length); nb.set(buf); nb.set(value, buf.length); buf = nb;
        let off = 0;
        while (buf.length - off >= 5) {
          const n = buf[off + 1] | (buf[off + 2] << 8) | (buf[off + 3] << 16) | (buf[off + 4] << 24);
          if (buf.length - off - 5 < n) break;
          this.message(buf[off], buf.subarray(off + 5, off + 5 + n));
          off += 5 + n;
        }
        buf = buf.slice(off);
      }
      throw new Error('stream ended');
    })().catch((e) => {
      if (this.closed) return;
      this.setStatus('spectrum: ' + (e.message || e) + ', retrying');
      this.retry = setTimeout(() => this.connect(), 4000);
    });
    this.loop();
    this.pollMarks();
  }
  message(kind, body) {
    if (kind === 2) { if (!this.bins) this.setStatus('waiting for spectrum… (the radio may be on a mapping sweep or a pass, which have no live view)'); return; }
    if (kind === 0) {
      const hd = JSON.parse(new TextDecoder().decode(body));
      if (hd.type === 'header') {
        if (hd.bins !== this.bins) this.allocate(hd.bins);
        this.meta = hd;
        const key = this.winKey(hd), now = performance.now();
        if ((key === 'single') !== this.wins.has('single') && this.wins.size) this.allocate(hd.bins); // radio feed ↔ live view
        let w = this.wins.get(key);
        if (key === 'single' && w && (w.meta.start_hz !== hd.start_hz || w.meta.stop_hz !== hd.stop_hz)) { this.allocate(hd.bins); w = null; }
        if (!w) w = this.newWin(key, hd);
        w.meta = hd;
        if (this.liveKey !== key) { // the radio hopped here
          if (w.lastStart) w.period = w.period ? w.period * 0.6 + (now - w.lastStart) * 0.4 : now - w.lastStart;
          w.lastStart = now; w.visits++;
          this.liveKey = key;
          this.stripSig = '';
        }
        this.setStatus('');
        if (!this.multi) this.onmeta?.(hd);
        this.syncShown();
        this.dirty = true;
      } else if (hd.type === 'stats') this.stats(hd);
      return;
    }
    if (body.length < 16 || !this.bins) return;
    const row = body.subarray(16, 16 + this.bins);
    const w = this.wins.get(this.liveKey);
    if (body[0] === 1) { if (w) w.serverPeak = row.slice(); this.serverPeak = row.slice(); return; }
    this.push(row);
  }
  close() {
    this.closed = true;
    clearTimeout(this.retry); clearTimeout(this.marksT);
    try { this.ac?.abort(); } catch { }
    cancelAnimationFrame(this.raf);
  }
  destroy() {
    this.close(); this.ro.disconnect(); this.strip.remove(); this.legend.remove(); this.sovLeg?.remove();
    if (this.onSov) { removeEventListener('sov-change', this.onSov); removeEventListener('sov-chans', this.onSov); }
  }
  setStatus(t) { this.status.textContent = t; this.status.hidden = !t; }
  setRange(dbMin, dbMax) {
    clearTimeout(this.rangeT);
    this.rangeT = setTimeout(() => this.connect({ dbMin, dbMax }), 250);
  }
  // push adds a row to the live window (lora.js calls it directly, with no header)
  push(row) {
    let w = this.wins.get(this.liveKey);
    if (!w) { if (!this.bins) return; w = this.newWin('single', this.meta || {}); this.liveKey = 'single'; }
    if (this.liveKey === 'single' && this.meta) w.meta = this.meta;
    const now = performance.now();
    if (w.lastSeen && now - w.lastSeen < 2000) w.liveMs += now - w.lastSeen;
    w.lastSeen = now; w.last = row; w.rowsIn++;
    for (let i = 0; i < this.bins; i++) {
      const v = row[i];
      w.avg[i] += (v - w.avg[i]) * 0.35;
      w.peak[i] = Math.max(v, w.peak[i] - 0.4);
    }
    w.head = (w.head - 1 + this.rows) % this.rows;
    if (this.gl) {
      const gl = this.gl;
      gl.activeTexture(gl.TEXTURE0); gl.bindTexture(gl.TEXTURE_2D, w.tex);
      gl.texSubImage2D(gl.TEXTURE_2D, 0, 0, w.head, this.bins, 1, this.two ? gl.RED : gl.LUMINANCE, gl.UNSIGNED_BYTE, row);
    } else {
      const r32 = w.row32;
      for (let i = 0; i < this.bins; i++) r32[i] = WF_LUT32[row[i]];
      w.octx.putImageData(w.rowImg, 0, w.head);
    }
    this.frames++;
    this.syncShown();
    // only what's on screen needs a redraw: a hidden window filling up doesn't move the picture
    if (this.shown().includes(w)) this.dirty = true;
  }
  loop() {
    cancelAnimationFrame(this.raf);
    const tick = (now) => {
      if (now - this.fpsT > 1000) { this.fps = this.frames * 1000 / (now - this.fpsT); this.frames = 0; this.fpsT = now; }
      if (now - this.stripT > 1000) { this.stripT = now; this.renderStrip(); }
      if (now - (this.readT || 0) > 500) { this.readT = now; this.updRead(); }
      if (this.dirty && !document.hidden) { this.dirty = false; this.draw(); }
      this.raf = requestAnimationFrame(tick);
    };
    this.raf = requestAnimationFrame(tick);
  }
  // columns for the shown windows, in canvas pixels: [x0, width] each
  cols(W) {
    const s = this.shown(), gap = s.length > 1 ? 3 : 0;
    const w = (W - gap * (s.length - 1)) / Math.max(1, s.length);
    return s.map((win, i) => ({ win, x: Math.round(i * (w + gap)), w: Math.max(1, Math.round(w)) }));
  }
  draw() {
    const dpr = Math.min(2, devicePixelRatio || 1);
    fitCanvas(this.specC, dpr); fitCanvas(this.fallC, this.gl ? 1 : dpr);
    this.drawSpec(dpr);
    if (!this.bins || !this.wins.size) return;
    const c = this.fallC, cols = this.cols(c.width);
    if (this.gl) {
      const gl = this.gl;
      gl.viewport(0, 0, c.width, c.height);
      gl.clearColor(0, 0, 0, 0); gl.clear(gl.COLOR_BUFFER_BIT);
      gl.uniform1f(this.u.rows, this.rows);
      for (const { win, x, w } of cols) {
        gl.viewport(x, 0, w, c.height);
        gl.uniform1f(this.u.head, win.head);
        gl.activeTexture(gl.TEXTURE0); gl.bindTexture(gl.TEXTURE_2D, win.tex);
        gl.drawArrays(gl.TRIANGLE_STRIP, 0, 4);
      }
    } else {
      const g = this.fctx, H = c.height, R = this.rows;
      g.clearRect(0, 0, c.width, H);
      g.imageSmoothingEnabled = true;
      for (const { win, x, w } of cols) {
        const top = R - win.head;
        g.drawImage(win.off, 0, win.head, this.bins, top, x, 0, w, top * H / R);
        if (win.head) g.drawImage(win.off, 0, 0, this.bins, win.head, x, top * H / R, w, win.head * H / R);
      }
    }
  }
  dbOf(v, m = this.meta) { return m ? m.db_min + v / 255 * (m.db_max - m.db_min) : v; }
  // the window and the fraction across it under a pointer
  at(e) {
    const r = e.target.getBoundingClientRect(), fx = (e.clientX - r.left) / r.width;
    const cols = this.cols(1000);
    for (const c of cols) if (fx * 1000 >= c.x && fx * 1000 <= c.x + c.w + 3) return { win: c.win, x: Math.min(1, Math.max(0, (fx * 1000 - c.x) / c.w)), px: e.clientX - r.left };
    return null;
  }
  freqAt(e) {
    const a = this.at(e), m = a?.win.meta;
    if (!m) return null;
    return m.start_hz + a.x * (m.stop_hz - m.start_hz);
  }
  hover(e) {
    const a = this.at(e), m = a?.win.meta;
    if (!m || !a.win.last) return;
    const i = Math.min(this.bins - 1, Math.max(0, Math.floor(a.x * this.bins)));
    this.hx = { win: a.win, x: a.x };
    const f = m.start_hz + a.x * (m.stop_hz - m.start_hz);
    const mk = this.marks.find(k => k.center_hz === m.center_hz && Math.abs(k.freq_hz - f) < (m.stop_hz - m.start_hz) / 150);
    const lvl = this.dbOf((typeof SOV !== 'object' || SOV.on('avg') ? a.win.avg : a.win.last)[i], m);
    const head = typeof SOV === 'object' && a.win.G && a.win.ov ? SOV.tipText(a.win.G, a.win.ov, f, lvl)
      : `${(f / 1e6).toFixed(m.stop_hz - m.start_hz < 2e6 ? 4 : 3)} MHz · ${lvl.toFixed(1)} dB`;
    this.tip.textContent = `${head}${mk ? ' · ' + mk.label : ''}${a.win.key !== this.liveKey && this.multi ? ' · last look ' + Math.round((performance.now() - a.win.lastSeen) / 1000) + ' s ago' : ''}`;
    this.tip.hidden = false;
    const hr = this.host.getBoundingClientRect();
    this.tip.style.left = Math.max(0, Math.min(e.clientX - hr.left + 12, this.host.clientWidth - this.tip.offsetWidth - 4)) + 'px';
    this.tip.style.top = Math.max(2, Math.min(e.clientY - hr.top + 14, this.host.clientHeight - this.tip.offsetHeight - 4)) + 'px'; // under the pointer, clear of the readout
    this.dirty = true;
  }
  drawSpec(dpr) {
    const c = this.specC, g = this.sctx, W = c.width, H = c.height;
    g.setTransform(1, 0, 0, 1, 0, 0);
    g.clearRect(0, 0, W, H);
    if (!this.wins.size) { if (this.meta) this.drawPanel(g, { meta: this.meta }, W, H, dpr, false); return; }
    const cols = this.cols(W), many = cols.length > 1;
    for (const { win, x, w } of cols) {
      g.save();
      g.beginPath(); g.rect(x, 0, w, H); g.clip();
      g.translate(x, 0);
      this.drawPanel(g, win, w, H, dpr, many);
      g.restore();
      if (many && x > 0) { g.fillStyle = css('--line-2'); g.fillRect(x - 2, 0, 1, H); }
    }
  }
  // one window's trace, grid, echo marks and (side by side) its label
  drawPanel(g, win, W, H, dpr, many) {
    const m = win.meta, line = css('--line'), muted = css('--muted'), acc = css('--accent'), warn = css('--accent-2');
    g.font = `${10 * dpr}px ${css('--mono')}`;
    g.lineWidth = 1;
    if (!m || m.db_min == null) return;
    for (let db = Math.ceil(m.db_min / 10) * 10; db <= m.db_max; db += 10) {
      const y = H - (db - m.db_min) / (m.db_max - m.db_min) * H;
      g.strokeStyle = line; g.globalAlpha = 0.5; g.beginPath(); g.moveTo(0, y); g.lineTo(W, y); g.stroke(); g.globalAlpha = 1;
      if (!this.compact && !many) { g.fillStyle = muted; g.fillText(db + '', 4 * dpr, y - 3 * dpr); }
    }
    const span = m.stop_hz - m.start_hz;
    const want = many ? Math.max(1, Math.floor(W / (70 * dpr))) : this.compact ? 6 : 10;
    const step = [1e3, 2e3, 5e3, 1e4, 2e4, 5e4, 1e5, 2e5, 5e5, 1e6, 2e6, 5e6, 1e7, 2e7, 5e7, 1e8, 2e8].find(s => span / s <= want) || 2e8;
    g.fillStyle = muted;
    for (let f = Math.ceil(m.start_hz / step) * step; f <= m.stop_hz; f += step) {
      const x = (f - m.start_hz) / span * W;
      g.strokeStyle = line; g.globalAlpha = 0.35; g.beginPath(); g.moveTo(x, 0); g.lineTo(x, H); g.stroke(); g.globalAlpha = 1;
      const t = (f / 1e6).toFixed(step < 1e4 ? 3 : step < 1e6 ? 2 : step < 1e7 ? 1 : 0);
      g.fillText(t, x + 3 * dpr, H - 4 * dpr);
    }
    // where a strong signal makes echoes (the scanner's /api/scanner/echoes)
    for (const k of this.marks) {
      if (k.center_hz !== m.center_hz || k.freq_hz < m.start_hz || k.freq_hz > m.stop_hz) continue;
      const x = (k.freq_hz - m.start_hz) / span * W;
      g.strokeStyle = k.side === 'transmitter' ? css('--info') : css('--bad');
      g.setLineDash([3 * dpr, 3 * dpr]); g.globalAlpha = 0.85;
      g.beginPath(); g.moveTo(x, 0); g.lineTo(x, H); g.stroke();
      g.setLineDash([]); g.globalAlpha = 1;
      if (!this.compact && !many) { g.fillStyle = g.strokeStyle; g.fillText(k.short, x + 3 * dpr, 12 * dpr); }
    }
    const live = win.key === this.liveKey;
    if (many) { // which window this column is
      g.fillStyle = live ? css('--ok') : muted;
      g.fillText(`${live ? '● ' : ''}${(m.center_hz / 1e6).toFixed(2)}`, 4 * dpr, 12 * dpr);
    }
    const n = this.bins, avg = win.avg, peak = win.peak;
    if (!n || !win.last || !avg) return;
    const X = (i) => i / (n - 1) * W, Y = (v) => H - v / 255 * H;
    // floor, threshold, peak, channels (specov.js): one geometry and one
    // overlay object per window, refilled in place
    const ov = typeof SOV === 'object', G = win.G || (win.G = {}), o = win.ov || (win.ov = { floor: NaN, floorRow: null, margin: null });
    const showAvg = !ov || SOV.on('avg'), main = showAvg ? avg : win.last;
    if (ov) {
      G.L = 0; G.R = W; G.T = 0; G.B = H; G.f0 = m.start_hz; G.f1 = m.stop_hz; G.d0 = m.db_min; G.d1 = m.db_max; G.s = dpr;
      if (win.chGen !== SOV.chanGen || win.chF0 !== m.start_hz || win.chF1 !== m.stop_hz) { win.chGen = SOV.chanGen; win.chF0 = m.start_hz; win.chF1 = m.stop_hz; o.chans = SOV.chans(m.start_hz, m.stop_hz); }
      o.row = main; o.n = n; o.rowA = m.db_min; o.rowB = (m.db_max - m.db_min) / 255; o.compact = this.compact || many; o.labelRow = this.marks.length ? 1 : 0;
      SOV.under(g, G, o, SOV.pal(this.host));
    }
    const gr = g.createLinearGradient(0, 0, 0, H);
    gr.addColorStop(0, acc + 'cc'); gr.addColorStop(1, acc + '08');
    g.globalAlpha = live || !this.multi ? 1 : 0.6; // a window the radio isn't on now is its last look
    const a0 = g.globalAlpha;
    g.beginPath(); g.moveTo(0, H);
    for (let i = 0; i < n; i++) g.lineTo(X(i), Y(main[i]));
    g.lineTo(W, H); g.closePath();
    g.fillStyle = gr; g.globalAlpha = 0.55 * a0; g.fill(); g.globalAlpha = a0;
    g.beginPath();
    for (let i = 0; i < n; i++) i ? g.lineTo(X(i), Y(main[i])) : g.moveTo(0, Y(main[i]));
    g.strokeStyle = acc; g.lineWidth = (showAvg ? 1.2 : 1) * dpr; g.stroke();
    if (!ov || SOV.on('hold')) {
      g.beginPath();
      for (let i = 0; i < n; i++) i ? g.lineTo(X(i), Y(peak[i])) : g.moveTo(0, Y(peak[i]));
      g.strokeStyle = warn; g.globalAlpha = 0.7 * a0; g.lineWidth = 1 * dpr; g.stroke();
    }
    g.globalAlpha = 1;
    if (ov) SOV.over(g, G, o, SOV.pal(this.host));
    if (this.hx && this.hx.win === win) {
      if (ov) {
        const i = Math.min(n - 1, Math.max(0, Math.floor(this.hx.x * n)));
        SOV.cross(g, G, this.hx.x * W, this.dbOf(main[i], m), SOV.pal(this.host));
      } else { g.strokeStyle = css('--fg'); g.globalAlpha = 0.5; g.beginPath(); g.moveTo(this.hx.x * W, 0); g.lineTo(this.hx.x * W, H); g.stroke(); g.globalAlpha = 1; }
    }
  }
  // stats: the scanner's floor, threshold, peak and occupancy for the frame
  // it just sent ({"type":"stats"} on the stream, cmd/scanner/specstats.go)
  stats(st) {
    let w = this.wins.get(this.winKey(st));
    if (!w || w.meta.start_hz !== st.start_hz || w.meta.stop_hz !== st.stop_hz) w = this.wins.get(this.liveKey);
    if (!w || w.meta.start_hz !== st.start_hz || w.meta.stop_hz !== st.stop_hz) return;
    w.stats = st;
    const o = w.ov || (w.ov = {});
    o.floor = st.floor_db; o.margin = st.margin_db; o.marginName = (st.source || '').includes('mapping') || st.source === 'sweep' ? 'heard' : 'squelch';
    o.floorRow = st.floor_row?.length ? Float32Array.from(st.floor_row) : null;
    o.peakHz = st.peak_hz; o.peakDb = st.peak_db; o.snr = st.snr_db;
    if (this.shown().includes(w)) this.dirty = true;
  }
  // updRead fills the readout box for the window on screen (or the live one in All)
  updRead() {
    if (typeof SOV !== 'object') return;
    const s = this.shown(), w = s.length === 1 ? s[0] : this.wins.get(this.liveKey);
    const st = w?.stats, m = w?.meta;
    if (!st || !m || m.db_min == null) { SOV.readout(this.read, []); return; }
    const sweep = m.window === 'rtl_power', u = sweep ? 'dB' : 'dBFS', narrow = this.compact || this.host.clientWidth < 560;
    const age = st.age_ms > 2000 ? ` (${Math.round(st.age_ms / 1000)} s old)` : '';
    this.read.classList.toggle('left', (st.peak_hz - m.start_hz) / (m.stop_hz - m.start_hz) > 0.55); // keep clear of the peak's label
    SOV.readout(this.read, [
      ['floor', st.floor_db?.toFixed(1) + ' ' + u, 'Noise floor: ' + st.floor_how + '.'],
      narrow ? null : ['threshold', `+${st.margin_db} dB`, 'Floor plus ' + st.margin_why + '.'],
      ['peak', `${st.peak_db?.toFixed(1)}${narrow ? '' : ' at ' + SOV.fmtMHz(st.peak_hz, m.stop_hz - m.start_hz) + ' MHz'}`, 'Strongest bin, interpolated between bins.'],
      ['SNR', st.snr_db?.toFixed(1) + ' dB', 'Peak over the floor under it.'],
      ['over', st.occ_pct?.toFixed(1) + '%', `Share of the ${st.occ_bins} bins the floor is taken from that sit over the threshold.`],
      narrow ? null : ['RBW', st.rbw_hz ? SOV.fmtHz(st.rbw_hz) + ' / ' + SOV.fmtHz(m.bin_hz) + ' bin' : SOV.fmtHz(m.bin_hz) + ' bins', 'Resolution bandwidth (bin width × the window’s noise bandwidth) and the bin width.'],
      narrow ? null : ['FFT', sweep ? m.fft + ' bins' : m.fft, sweep ? 'Bins across the rtl_power sweep.' : 'Points per FFT.'],
      narrow ? null : ['window', m.window, 'FFT window.'],
      narrow ? null : ['span', SOV.fmtHz(m.stop_hz - m.start_hz), ''],
      narrow ? null : ['rate', this.fps ? this.fps.toFixed(0) + ' rows/s' + age : '', 'Rows arriving per second in this browser.'],
      st.clip_pct != null ? ['clip', st.clip_pct.toFixed(st.clip_pct < 1 ? 2 : 1) + '%', 'ADC clipping: ' + st.clip_how + '. Over a few hundredths of a percent means the gain is too high.'] : narrow ? null : ['clip', 'n/a', 'Not measured on this feed: only the live view and the voice watch read the raw samples.'],
    ]);
  }
  // the window tabs: live dot, and when each other window is due back
  renderStrip() {
    const ws = [...this.wins.values()].filter(w => w.key !== 'single').sort((a, b) => a.meta.start_hz - b.meta.start_hz);
    if (ws.length < 2) { if (!this.strip.hidden) { this.strip.hidden = true; this.strip.replaceChildren(); } return; }
    const now = performance.now(), shown = new Set(this.shown().map(w => w.key));
    const due = (w) => {
      if (w.key === this.liveKey) return 'live';
      if (!w.period) return Math.round((now - w.lastSeen) / 1000) + ' s ago';
      const s = Math.round((w.lastStart + w.period - now) / 1000);
      return s > 0 ? `back in ~${s} s` : 'due now';
    };
    const sig = this.view + '|' + this.liveKey + '|' + ws.map(w => w.key + due(w)).join();
    if (sig === this.stripSig) return;
    this.stripSig = sig;
    const btn = (key, label, sub, title, on, live) => h('button', { type: 'button', role: 'tab', 'aria-selected': on ? 'true' : 'false', class: 'wf-win' + (on ? ' on' : '') + (live ? ' live' : ''), title,
      onclick: () => this.setView(key) }, h('b', {}, live ? h('i', { class: 'wf-dot', 'aria-label': 'live' }) : '', label), h('span', {}, sub));
    const name = (w) => this.names?.get(w.meta.center_hz) || '';
    this.strip.hidden = false;
    this.strip.replaceChildren(
      btn('busiest', 'Busiest', 'hold one', 'Show the window this radio spends the most time on, and hold it while the radio is elsewhere', this.view === 'busiest', false),
      btn('all', 'All', 'side by side', 'Every window side by side; only the live one moves', this.view === 'all', false),
      ...ws.map(w => {
        const b = btn(w.key, (w.meta.center_hz / 1e6).toFixed(2), due(w), `${name(w) || 'window'} · ${(w.meta.start_hz / 1e6).toFixed(3)}–${(w.meta.stop_hz / 1e6).toFixed(3)} MHz · ${w.visits} visits seen${w.period ? ', about every ' + Math.round(w.period / 1000) + ' s' : ''}. Tap to hold this one.`,
          this.view === w.key, w.key === this.liveKey);
        if (this.view === 'busiest' && shown.has(w.key)) b.classList.add('shown'); // what Busiest is holding
        return b;
      }));
  }
  // the predicted echo frequencies of whatever strong signal this radio hears, every 3 s
  async pollMarks() {
    clearTimeout(this.marksT);
    if (this.closed || typeof api !== 'function') return;
    const dev = this.opts?.device;
    if (!document.hidden && typeof SOV === 'object') for (const w of this.shown()) SOV.refreshChans(w.meta.start_hz, w.meta.stop_hz);
    if (!document.hidden) {
      try {
        const q = dev && dev !== 'auto' ? '?device=' + encodeURIComponent(dev) : '';
        const [ex, cz] = await Promise.all([api('api/scanner/echoes' + q),
          !this.namesAt || Date.now() - this.namesAt > 60000 ? api('api/scanner/channelizer').catch(() => null) : null]);
        if (cz) {
          this.namesAt = Date.now(); this.names = new Map();
          for (const d of Object.values(cz.devices || {})) for (const w of d.windows || []) {
            const ns = w.names || [];
            this.names.set(w.center_hz, ns.length ? (ns.length > 1 ? `${ns[0]} … ${ns[ns.length - 1]}` : ns[0]) + ` (${ns.length} ch)` : '');
          }
        }
        const marks = [];
        for (const w of ex.windows || []) for (const p of w.products || []) {
          if (!p.in_span) continue;
          const short = { image: 'image', if_image: 'tuner image', imd3: 'intermod', harmonic: p.n + 'f' }[p.kind] || p.kind;
          marks.push({ device: w.device, center_hz: w.center_hz, freq_hz: p.freq_hz, side: p.side, kind: p.kind, label: p.label, short });
        }
        const sig = marks.map(k => k.freq_hz).join();
        if (sig !== this.marksSig) { this.marksSig = sig; this.marks = marks; this.dirty = true; this.renderLegend(ex); }
      } catch { }
    }
    this.marksT = setTimeout(() => this.pollMarks(), 3000);
  }
  renderLegend(ex) {
    const st = (ex.strong || [])[0];
    if (!this.marks.length || !st) { this.legend.hidden = true; return; }
    this.legend.hidden = false;
    this.legend.replaceChildren(
      h('span', { class: 'wf-key bad' }), ' made by our receiver ',
      h('span', { class: 'wf-key info' }), ' the transmitter’s own · ',
      `Dashed lines are where the strong signal on ${(st.freq_hz / 1e6).toFixed(4)} MHz (${Math.round(st.snr_db)} dB) should leave echoes. Anything that shows up there is probably not a second radio. `,
      typeof mathHelp === 'function' ? mathHelp('echoes') : '');
  }
}

// ---------- globe ----------
// Orthographic Earth with day/night shading, satellites, tracks and the
// station. WebGL ray-casts the sphere in a fragment shader; Canvas 2D does
// the same inverse projection per pixel at a modest resolution. Overlays
// are a 2D canvas on top in both cases.
const Earth = {
  img: null, data: null, W: 1024, H: 512, p: null,
  load() {
    return this.p ||= (async () => {
      // z2 imagery tiles from the local cache, reprojected Mercator → equirectangular.
      const z = 2, n = 4, mos = document.createElement('canvas');
      mos.width = mos.height = 256 * n;
      const mg = mos.getContext('2d');
      await Promise.all([...Array(n * n)].map((_, k) => new Promise((res) => {
        const x = k % n, y = Math.floor(k / n), im = new Image();
        im.onload = () => { mg.drawImage(im, x * 256, y * 256); res(); };
        im.onerror = res;
        im.src = `tiles/esri_imagery/${z}/${x}/${y}`;
      })));
      const out = document.createElement('canvas');
      out.width = this.W; out.height = this.H;
      const og = out.getContext('2d');
      og.fillStyle = '#0b1a33'; og.fillRect(0, 0, this.W, this.H);
      for (let y = 0; y < this.H; y++) {
        const lat = 90 - (y + 0.5) / this.H * 180;
        if (Math.abs(lat) > 85.05) continue;
        const r = lat * Math.PI / 180;
        const my = (1 - Math.log(Math.tan(r) + 1 / Math.cos(r)) / Math.PI) / 2 * mos.height;
        og.drawImage(mos, 0, Math.floor(my), mos.width, 1, 0, y, this.W, 1);
      }
      this.img = out;
      this.data = new Uint32Array(og.getImageData(0, 0, this.W, this.H).data.buffer);
      return this;
    })();
  },
};
// Subsolar point, good to a fraction of a degree.
function subsolar(t = new Date()) {
  const d = (t - Date.UTC(2000, 0, 1, 12)) / 864e5;
  const g = (357.529 + 0.98560028 * d) * Math.PI / 180, q = 280.459 + 0.98564736 * d;
  const L = (q + 1.915 * Math.sin(g) + 0.020 * Math.sin(2 * g)) * Math.PI / 180, e = (23.439 - 0.00000036 * d) * Math.PI / 180;
  const dec = Math.asin(Math.sin(e) * Math.sin(L));
  const ra = Math.atan2(Math.cos(e) * Math.sin(L), Math.cos(L)) * 180 / Math.PI;
  const gmst = (18.697374558 + 24.06570982441908 * d) % 24 * 15;
  let lon = ra - gmst; lon = ((lon + 540) % 360) - 180;
  return [dec * 180 / Math.PI, lon];
}

// The globe lives in globe.js.

// ---------- small SVG charts ----------
function sparkline(values, { w = 120, h: hh = 32, color = 'var(--accent)', min, max } = {}) {
  const el = svg('svg', { viewBox: `0 0 ${w} ${hh}`, class: 'spark', preserveAspectRatio: 'none', 'aria-hidden': 'true' });
  const v = values.filter(x => x != null && isFinite(x));
  if (v.length < 2) return el;
  const lo = min ?? Math.min(...v), hi = max ?? Math.max(...v), span = hi - lo || 1;
  const pts = values.map((x, i) => [i / (values.length - 1) * w, hh - 2 - ((x ?? lo) - lo) / span * (hh - 4)]);
  const id = 'sg' + Math.random().toString(36).slice(2, 8);
  el.append(svg('defs', {}, svg('linearGradient', { id, x1: 0, y1: 0, x2: 0, y2: 1 },
    svg('stop', { offset: '0%', 'stop-color': color, 'stop-opacity': '.45' }), svg('stop', { offset: '100%', 'stop-color': color, 'stop-opacity': '0' }))));
  const d = pts.map((p, i) => (i ? 'L' : 'M') + p[0].toFixed(1) + ' ' + p[1].toFixed(1)).join('');
  el.append(svg('path', { d: d + `L${w} ${hh}L0 ${hh}Z`, fill: `url(#${id})` }));
  el.append(svg('path', { d, fill: 'none', stroke: color, 'stroke-width': 1.6, 'vector-effect': 'non-scaling-stroke', 'stroke-linejoin': 'round' }));
  const last = pts.at(-1);
  el.append(svg('circle', { cx: last[0], cy: last[1], r: 2.4, fill: color }));
  return el;
}
// ring gauge: frac 0..1
function ring(frac, { size = 64, stroke = 7, color = 'var(--accent)', label = '', sub = '' } = {}) {
  const r = (size - stroke) / 2, C = 2 * Math.PI * r, f = Math.max(0, Math.min(1, frac || 0));
  return svg('svg', { viewBox: `0 0 ${size} ${size}`, class: 'ring', width: size, height: size, role: 'img', 'aria-label': `${label} ${sub}` },
    svg('circle', { cx: size / 2, cy: size / 2, r, fill: 'none', stroke: 'var(--line)', 'stroke-width': stroke, opacity: '.6' }),
    svg('circle', { cx: size / 2, cy: size / 2, r, fill: 'none', stroke: color, 'stroke-width': stroke, 'stroke-linecap': 'round',
      'stroke-dasharray': `${C * f} ${C}`, transform: `rotate(-90 ${size / 2} ${size / 2})`, class: 'ring-arc' }),
    svg('text', { x: size / 2, y: size / 2 + (sub ? -1 : 4), 'text-anchor': 'middle', class: 'ring-v' }, label),
    sub ? svg('text', { x: size / 2, y: size / 2 + 12, 'text-anchor': 'middle', class: 'ring-s' }, sub) : '');
}

// ---------- treemap (windirstat cushions) ----------
// Squarified layout (Bruls et al.) + cushion shading (van Wijk & van de
// Wetering), the look windirstat made famous, rendered per pixel in 2D.
function squarify(items, x, y, w, hh) {
  // items: [{size, ...}] sorted desc; returns [{item, x, y, w, h}]
  const out = [], total = items.reduce((s, i) => s + i.size, 0);
  if (total <= 0 || w <= 0 || hh <= 0) return out;
  const scale = (w * hh) / total;
  let rest = items.map(i => ({ item: i, a: i.size * scale })).filter(r => r.a > 0);
  while (rest.length) {
    const short = Math.min(w, hh);
    let row = [], best = Infinity, sum = 0;
    for (const r of rest) {
      const s2 = sum + r.a, rowMax = Math.max(r.a, ...row.map(q => q.a)), rowMin = Math.min(r.a, ...row.map(q => q.a));
      const worst = Math.max(short * short * rowMax / (s2 * s2), (s2 * s2) / (short * short * rowMin));
      if (worst > best) break;
      best = worst; row.push(r); sum = s2;
    }
    rest = rest.slice(row.length);
    const thick = sum / short;
    let off = 0;
    for (const r of row) {
      const len = r.a / thick;
      if (w >= hh) out.push({ item: r.item, x, y: y + off, w: thick, h: len });
      else out.push({ item: r.item, x: x + off, y, w: len, h: thick });
      off += len;
    }
    if (w >= hh) { x += thick; w -= thick; } else { y += thick; hh -= thick; }
  }
  return out;
}

class Treemap {
  constructor(canvas) {
    this.c = canvas; this.g = canvas.getContext('2d'); this.rects = [];
  }
  // colorOf(node, path) → [r,g,b]
  render(root, colorOf) {
    const dpr = Math.min(2, devicePixelRatio || 1);
    fitCanvas(this.c, dpr);
    const W = this.c.width, H = this.c.height;
    const img = this.g.createImageData(W, H), px = new Uint32Array(img.data.buffer);
    this.rects = []; this.dpr = dpr;
    const Hh = 0.45, F = 0.78, Ia = 0.16, Is = 0.84;
    const L = [-1, -1, 10], Ln = Math.hypot(...L), lx = L[0] / Ln, ly = L[1] / Ln, lz = L[2] / Ln;
    const ridge = (x1, x2, hgt, s) => { s[0] += 4 * hgt * (x2 + x1) / (x2 - x1); s[1] -= 4 * hgt / (x2 - x1); };
    const leaf = (r, s, rgb) => {
      const x0 = Math.round(r.x), y0 = Math.round(r.y), x1 = Math.round(r.x + r.w), y1 = Math.round(r.y + r.h);
      for (let y = y0; y < y1; y++) {
        const ny = -(2 * s[3] * (y + 0.5) + s[2]);
        for (let x = x0; x < x1; x++) {
          const nx = -(2 * s[1] * (x + 0.5) + s[0]);
          const cos = (nx * lx + ny * ly + lz) / Math.sqrt(nx * nx + ny * ny + 1);
          const k = Ia + Math.max(0, Is * cos);
          px[y * W + x] = (255 << 24) | (Math.min(255, rgb[2] * k) << 16) | (Math.min(255, rgb[1] * k) << 8) | Math.min(255, rgb[0] * k);
        }
      }
    };
    const walk = (node, rect, path, s, hgt, depth) => {
      const sx = [...s];
      if (rect.w > 0 && rect.h > 0) {
        const t = [sx[0], sx[1]]; ridge(rect.x, rect.x + rect.w, hgt, t); sx[0] = t[0]; sx[1] = t[1];
        const u = [sx[2], sx[3]]; ridge(rect.y, rect.y + rect.h, hgt, u); sx[2] = u[0]; sx[3] = u[1];
      }
      const kids = node.children?.filter(c => c.size > 0) || [];
      if (!kids.length || rect.w * rect.h < 30 * dpr * dpr) {
        leaf(rect, sx, colorOf(node, path));
        this.rects.push({ ...rect, node, path, depth });
        return;
      }
      for (const r of squarify(kids, rect.x, rect.y, rect.w, rect.h)) walk(r.item, r, [...path, r.item], sx, hgt * F, depth + 1);
    };
    walk(root, { x: 0, y: 0, w: W, h: H }, [root], [0, 0, 0, 0], Hh, 0);
    this.g.putImageData(img, 0, 0);
    this.base = img;
  }
  // hit returns the leaf under a CSS-pixel point
  hit(cx, cy) {
    const x = cx * this.dpr, y = cy * this.dpr;
    for (let i = this.rects.length - 1; i >= 0; i--) {
      const r = this.rects[i];
      if (x >= r.x && x < r.x + r.w && y >= r.y && y < r.y + r.h) return r;
    }
    return null;
  }
  highlight(rect) {
    if (!this.base) return;
    this.g.putImageData(this.base, 0, 0);
    if (!rect) return;
    this.g.strokeStyle = '#fff'; this.g.lineWidth = 2 * this.dpr;
    this.g.strokeRect(rect.x + 1, rect.y + 1, rect.w - 2, rect.h - 2);
  }
}

// ---------- renderer badge ----------
function initGfxBadge() {
  const b = $('gfxbadge');
  if (!b) return;
  const menu = h('div', { class: 'gfx-menu', hidden: true });
  const paint = () => {
    b.querySelector('span').textContent = GFX.label();
    b.classList.toggle('gl', GFX.gl);
    menu.replaceChildren(
      h('div', { class: 'gfx-h' }, 'Renderer'),
      h('p', { class: 'small muted' }, GFX.available ? 'WebGL is available in this browser.' : 'This browser has no WebGL, so every visual uses the Canvas 2D renderer.'),
      ...['auto', 'canvas'].map(v => h('button', { class: 'base-item' + (GFX.forced === v ? ' on' : ''), disabled: v === 'auto' ? null : null, onclick: () => { GFX.forced = v; location.reload(); } },
        v === 'auto' ? `Auto (${GFX.available ? 'WebGL' : 'Canvas 2D'})` : 'Always Canvas 2D')),
      h('div', { class: 'gfx-h' }, 'Motion'),
      h('label', { class: 'base-ov' }, h('input', { type: 'checkbox', checked: GFX.motion, disabled: GFX.reduced.matches, onchange: (e) => { GFX.motion = e.target.checked; paint(); } }),
        GFX.reduced.matches ? 'Reduced by your system setting' : 'Globe spin and animations'));
  };
  const show = (v) => { menu.hidden = !v; b.setAttribute('aria-expanded', String(v)); };
  b.onclick = (e) => { e.stopPropagation(); show(menu.hidden); };
  document.addEventListener('click', (e) => { if (!menu.contains(e.target)) show(false); });
  document.addEventListener('keydown', (e) => { if (e.key === 'Escape' && !menu.hidden) { show(false); b.focus(); } });
  b.after(menu);
  paint();
}
