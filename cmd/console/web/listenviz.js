'use strict';
// Listen dock: what's playing, drawn while it plays. A scrolling waterfall
// and a spectrum line with peak hold come from an AnalyserNode on the
// playback graph (the clip's <audio> element is routed through Web Audio,
// a live stream's buffers are tapped as they're scheduled), so they show
// exactly what you hear. Recordings are also decoded once (fft.js
// audioDecode + stft) for a whole-clip spectrogram you can seek on, with
// voice regions, speaker turns and the sub-audible tone marked; a live
// stream grows its own spectrogram of the current transmission. "Now
// playing" carries the hit's facts, who's talking and the transcript
// following playback.
//
// Hooks in audio.js: init() mounts #au-lv and calls LV.init(); playClip
// calls LV.onClip() before play(); start/stop call LV.onStart/onStop;
// feed() connects each buffer to st.tap when set; renderClip hands the old
// clip row to LV.renderClip(). Drawing reuses preallocated buffers: the
// only allocations are on resize, scale change and a new clip.

const LV_FMIN = 50;           // log axis starts here (Hz)
// small inline icons (no emoji glyphs: they render as pictures on phones)
function lvIcon(d) {
  const ns = 'http://www.w3.org/2000/svg', s = document.createElementNS(ns, 'svg'), p = document.createElementNS(ns, 'path');
  s.setAttribute('viewBox', '0 0 24 24'); s.setAttribute('width', '14'); s.setAttribute('height', '14'); s.setAttribute('aria-hidden', 'true');
  p.setAttribute('d', d); p.setAttribute('fill', 'currentColor'); s.append(p);
  return s;
}
const LV_SPEEDS = [0.75, 1, 1.25, 1.5];
const lvGet = (k, d) => { try { return localStorage.getItem(k) ?? d; } catch { return d; } };
const lvSet = (k, v) => { try { localStorage.setItem(k, v); } catch { } };
const lvMMSS = (s) => { s = Math.max(0, s || 0); return `${Math.floor(s / 60)}:${String(Math.floor(s % 60)).padStart(2, '0')}`; };
// frequency at u (0..1 along the axis)
const lvF = (u, fmax, log) => log ? LV_FMIN * (fmax / LV_FMIN) ** u : fmax * u;
const lvU = (f, fmax, log) => log ? Math.log(Math.max(f, LV_FMIN) / LV_FMIN) / Math.log(fmax / LV_FMIN) : f / fmax;
// bin ranges [a, b) for n cells spread over 0..fmax (or FMIN..fmax log)
function lvMap(n, fmax, binHz, log, nb, a, b) {
  for (let i = 0; i < n; i++) {
    const f0 = lvF(i / n, fmax, log), f1 = lvF((i + 1) / n, fmax, log);
    let b0 = Math.min(nb - 1, Math.max(0, Math.round(f0 / binHz)));
    let b1 = Math.min(nb, Math.max(b0 + 1, Math.round(f1 / binHz)));
    a[i] = b0; b[i] = b1;
  }
}
// percentile from a 1 dB histogram over −200..0 dB
function lvPct(hist, total, p) {
  let acc = 0; const want = total * p;
  for (let i = 0; i < hist.length; i++) { acc += hist[i]; if (acc >= want) return i - 200; }
  return 0;
}

const LV = {
  FFT: 2048,
  an: null, sink: null, clipSrc: null, clipGain: null,
  fbuf: null, tbuf: null,
  pref: null, focus: null,      // 'clip' or a device id
  log: lvGet('sn_lv_log', '0') === '1',
  big: false, help: false,
  reduce: matchMedia('(prefers-reduced-motion: reduce)'),
  el: null, col: null, dirty: true,
  lo: -110, hi: -40, hist: new Uint32Array(201),
  wf: null, sp: null, mt: null, sg: null,
  clip: null, live: null, info: null, infoKey: '',
  raf: 0, lastT: 0, lastRow: 0, lastTxt: 0, lastPoll: 0,
  rmsDb: -120, pkDb: -120, pkHold: -120, pkT: 0,
  drag: false, hover: null,

  // ---------- audio graph ----------
  graph() {
    const ctx = AUDIO.ctx; if (!ctx) return false;
    if (!this.an) {
      this.an = ctx.createAnalyser(); this.an.fftSize = this.FFT; this.an.smoothingTimeConstant = 0.3;
      // an analyser has to reach the destination to be pulled everywhere;
      // a zero gain keeps it silent
      this.sink = ctx.createGain(); this.sink.gain.value = 0;
      this.an.connect(this.sink); this.sink.connect(ctx.destination);
      this.fbuf = new Float32Array(this.an.frequencyBinCount); this.tbuf = new Float32Array(this.FFT);
      this.dirty = true;
    }
    return true;
  },
  binHz() { return (AUDIO.ctx?.sampleRate || 48000) / this.FFT; },
  attachClip() {
    if (this.clipSrc || !this.graph()) return;
    try {
      this.clipSrc = AUDIO.ctx.createMediaElementSource(AUDIO.clip);
      this.clipGain = AUDIO.ctx.createGain(); this.clipGain.gain.value = +lvGet('sn_vol_clip', 1);
      this.clipSrc.connect(this.clipGain); this.clipGain.connect(AUDIO.master);
      this.clipSrc.connect(this.an); // before the volume: the picture doesn't fade with it
    } catch { this.clipSrc = null; }
  },
  tap(dev, on) { const st = AUDIO.streams.get(dev); if (st) st.tap = on && this.graph() ? this.an : null; },

  // ---------- hooks from audio.js ----------
  onClip() { this.attachClip(); this.pref = 'clip'; this.sync(); },
  onStart(dev) { if (AUDIO.clip.paused) this.pref = dev; this.sync(); },
  onStop() { this.sync(); },
  // renderClip: the dock's old clip row becomes this panel. True = handled.
  renderClip(el) {
    if (!this.el) return false;
    el.replaceChildren();
    this.sync();
    return true;
  },

  // ---------- focus ----------
  pick() {
    const a = AUDIO;
    if (a.clipInfo && !a.clip.paused) return 'clip';
    if (this.pref && this.pref !== 'clip' && a.streams.has(this.pref)) return this.pref;
    if (this.pref === 'clip' && a.clipInfo) return 'clip';
    const first = a.streams.keys().next();
    if (!first.done) return first.value;
    return a.clipInfo ? 'clip' : null;
  },
  sync() {
    if (!this.el) return;
    const f = this.pick();
    if (f !== this.focus) {
      if (this.focus && this.focus !== 'clip') this.tap(this.focus, false);
      this.focus = f;
      if (f && f !== 'clip') { this.tap(f, true); this.liveReset(f); this.pollLive(true); }
      this.resetWF();
      this.infoKey = '';
    }
    if (f === 'clip') this.clipLoad(AUDIO.clipInfo);
    this.el.root.hidden = !f;
    this.el.root.classList.toggle('is-live', !!f && f !== 'clip');
    if (f) { this.meta(); this.text(true); this.drawSG(); }
    this.kick();
  },

  // ---------- DOM ----------
  init() {
    const host = $('au-lv'); if (!host) return;
    const cv = (cls, label) => h('canvas', { class: cls, role: 'img', 'aria-label': label });
    const e = this.el = {};
    e.badge = h('span', { class: 'lv-badge' });
    e.title = h('b', { class: 'lv-title ell' });
    e.freq = h('span', { class: 'lv-freq mono small' });
    e.chips = h('div', { class: 'lv-chips' });
    e.spk = h('div', { class: 'lv-spk' });
    e.also = h('div', { class: 'lv-also small' });
    e.bigBtn = h('button', { class: 'lv-ib', type: 'button', title: 'Make the player bigger', 'aria-pressed': 'false', onclick: () => this.setBig(!this.big) }, 'Expand');
    e.helpBtn = h('button', { class: 'mhelp lv-hb', type: 'button', title: 'What these pictures show', 'aria-expanded': 'false', onclick: () => this.setHelp(!this.help) }, '?');
    e.help = h('div', { class: 'lv-help small', hidden: true },
      h('p', {}, h('b', {}, 'Waterfall'), ': the last few seconds of sound. The newest slice is at the top and older ones slide down. Left to right is pitch, low to high; brighter means louder at that pitch. A steady whistle draws a straight line, a voice draws stacked wavy bands (its harmonics).'),
      h('p', {}, h('b', {}, 'Spectrum line'), ': the same thing for this instant only, with a thin line holding the recent peaks so short sounds stay visible for a moment.'),
      h('p', {}, h('b', {}, 'Spectrogram'), ': the whole recording at once, time running left to right and pitch bottom to top. The bright line is where you are; tap or drag on it to jump. On a live radio it fills in as the transmission goes on.'),
      h('p', {}, 'Under the spectrogram, green marks stretches that sound like speech (worked out here from the energy in the voice band, so it can be fooled by loud noise) and the coloured bar shows which speaker the station thinks is talking. A sub-audible tone (CTCSS or DCS, the code many radios send under the voice) sits below about 260 Hz; switch to the log scale to see it. Levels are dBFS: 0 is the loudest the recording can hold, so −20 is loud and −60 is quiet. Picture colours are relative dB, scaled to what is playing.'));
    e.scaleBtn = h('button', { class: 'lv-ib', type: 'button', title: 'Switch between an even pitch scale and a log scale that spreads out the low end', onclick: () => this.setLog(!this.log) });
    e.range = h('span', { class: 'lv-range mono small' }, h('i', { class: 'lv-cbar', 'aria-hidden': 'true' }), h('span', {}));
    e.spec = cv('lv-spec', 'Spectrum of what is playing now');
    e.wf = cv('lv-wf', 'Waterfall: the last few seconds, newest at the top');
    e.meter = cv('lv-meter', 'Level meter');
    e.mtxt = h('span', { class: 'lv-mtxt mono small' });
    e.sgTitle = h('span', { class: 'small muted' });
    e.hover = h('span', { class: 'lv-hov mono small muted' });
    e.sg = cv('lv-sg', 'Spectrogram of the whole recording; tap to jump');
    e.sgNote = h('div', { class: 'lv-sgnote small muted' });
    e.t0 = h('span', { class: 'mono small muted' }, '0:00'); e.t1 = h('span', { class: 'mono small muted' });
    e.prev = h('button', { class: 'lv-cb', type: 'button', title: 'Previous recording in the list', 'aria-label': 'Previous recording', onclick: () => this.step(-1) }, lvIcon('M6 5h2v14H6zM20 5v14L9 12z'));
    e.play = h('button', { class: 'au-play lv-pp', type: 'button', onclick: () => this.toggle() });
    e.next = h('button', { class: 'lv-cb', type: 'button', title: 'Next recording in the list', 'aria-label': 'Next recording', onclick: () => this.step(1) }, lvIcon('M16 5h2v14h-2zM4 5v14l11-7z'));
    e.time = h('span', { class: 'lv-time mono small' });
    e.seek = h('input', { class: 'lv-seek', type: 'range', min: 0, max: 1000, step: 1, value: 0, 'aria-label': 'Position', oninput: (ev) => this.seekFrac(+ev.target.value / 1000) });
    e.speed = h('select', { class: 'lv-speed', 'aria-label': 'Playback speed', onchange: (ev) => { AUDIO.clip.playbackRate = +ev.target.value; lvSet('sn_lv_speed', ev.target.value); } },
      ...LV_SPEEDS.map(s => h('option', { value: s }, s + '×')));
    e.speed.value = lvGet('sn_lv_speed', '1');
    e.vol = h('input', { class: 'lv-vol', type: 'range', min: 0, max: 1.5, step: 0.05, 'aria-label': 'Volume', title: 'Volume', oninput: (ev) => this.setVol(+ev.target.value) });
    e.dl = h('a', { class: 'lv-dl small', download: '', title: 'Download this recording' }, 'Download');
    e.tx = h('div', { class: 'lv-tx' });
    e.txNote = h('div', { class: 'small muted lv-txnote' });
    e.root = h('section', { class: 'lv', hidden: true, 'aria-label': 'Now playing' },
      h('div', { class: 'lv-np' },
        h('div', { class: 'lv-top' }, e.badge, h('div', { class: 'lv-tt' }, e.title, e.freq), e.bigBtn, e.helpBtn),
        e.chips, e.spk, e.also),
      e.help,
      h('div', { class: 'lv-viz' },
        h('div', { class: 'lv-vh' }, h('span', { class: 'small muted' }, 'Playing now'), e.range, e.scaleBtn),
        e.spec, e.wf,
        h('div', { class: 'lv-mrow' }, e.meter, e.mtxt)),
      h('div', { class: 'lv-sgw' },
        h('div', { class: 'lv-vh' }, e.sgTitle, e.hover),
        e.sg, h('div', { class: 'lv-tax' }, e.t0, e.sgNote, e.t1)),
      h('div', { class: 'lv-ctl' }, e.prev, e.play, e.next, e.time, e.seek, h('label', { class: 'lv-lab small muted' }, 'Speed', e.speed), h('label', { class: 'lv-lab small muted' }, 'Volume', e.vol), e.dl),
      e.tx, e.txNote);
    host.replaceChildren(e.root);
    AUDIO.clip.playbackRate = +e.speed.value;
    AUDIO.clip.addEventListener('ratechange', () => { e.speed.value = String(AUDIO.clip.playbackRate); });
    AUDIO.clip.addEventListener('seeked', () => { this.text(true); this.drawSG(); });
    this.setLog(this.log, true);
    // sizes and theme
    const ro = new ResizeObserver(() => { this.dirty = true; this.kick(true); });
    for (const c of [e.spec, e.wf, e.meter, e.sg]) ro.observe(c);
    const recolor = () => { this.col = null; this.dirty = true; this.kick(true); };
    new MutationObserver(recolor).observe(document.documentElement, { attributes: true, attributeFilter: ['data-theme'] });
    matchMedia('(prefers-color-scheme: dark)').addEventListener?.('change', recolor);
    // seek on the spectrogram: tap or drag (vertical drags still scroll the sheet)
    e.sg.addEventListener('pointerdown', (ev) => {
      if (this.focus !== 'clip' || !this.dur()) return;
      this.drag = true; e.sg.setPointerCapture(ev.pointerId); this.seekAt(ev);
    });
    e.sg.addEventListener('pointermove', (ev) => { if (this.drag) this.seekAt(ev); this.hoverAt(ev); });
    const up = () => { this.drag = false; };
    e.sg.addEventListener('pointerup', up); e.sg.addEventListener('pointercancel', up);
    e.sg.addEventListener('pointerleave', () => { this.hover = null; e.hover.textContent = ''; this.drawSG(); });
    document.addEventListener('keydown', (ev) => this.key(ev));
    this.sync();
  },
  setBig(v) {
    this.big = v;
    $('au-dock').classList.toggle('lv-big', v);
    this.el.bigBtn.textContent = v ? 'Smaller' : 'Expand';
    this.el.bigBtn.setAttribute('aria-pressed', String(v));
  },
  setHelp(v) { this.help = v; this.el.help.hidden = !v; this.el.helpBtn.setAttribute('aria-expanded', String(v)); },
  setLog(v, quiet) {
    this.log = v; if (!quiet) lvSet('sn_lv_log', v ? '1' : '0');
    this.el.scaleBtn.textContent = v ? 'Log scale' : 'Even scale';
    this.el.scaleBtn.setAttribute('aria-pressed', String(v));
    this.dirty = true;
    if (this.clip) this.clip.offKey = '';
    if (this.live) this.live.offKey = '';
    this.resetWF();
    this.kick(true);
  },
  setVol(v) {
    if (this.focus === 'clip') { if (this.clipGain) this.clipGain.gain.value = v; else AUDIO.clip.volume = Math.min(1, v); lvSet('sn_vol_clip', v); }
    else if (this.focus) { AUDIO.setVol(this.focus, v); const r = document.querySelector(`#au-r-${CSS.escape(this.focus)} .au-vol`); if (r) r.value = v; }
  },
  toggle() {
    const a = AUDIO;
    if (this.focus === 'clip') { a.ensure(); this.attachClip(); a.clip.paused ? a.clip.play().catch(e => a.msg('Couldn’t play: ' + e.message)) : a.clip.pause(); }
    else if (this.focus) a.stop(this.focus);
  },
  // the list: every ▶ on the page in order, outside the dock
  list() {
    const seen = new Set(), out = [];
    for (const b of document.querySelectorAll('.playbtn')) {
      if (b.closest('#au-dock') || !b.dataset.url || seen.has(b.dataset.url) || !b.offsetParent) continue;
      seen.add(b.dataset.url); out.push(b);
    }
    return out;
  },
  step(d) {
    const l = this.list(), i = l.findIndex(b => b.dataset.url === AUDIO.clipInfo?.url);
    const b = l[i < 0 ? (d > 0 ? 0 : l.length - 1) : i + d];
    if (b) b.click();
  },
  key(ev) {
    if (!AUDIO.open || !this.focus || ev.ctrlKey || ev.metaKey || ev.altKey) return;
    const t = ev.target, inDock = t.closest?.('#au-dock');
    if (!inDock && t !== document.body && t !== document.documentElement) return;
    if (/^(INPUT|SELECT|TEXTAREA)$/.test(t.tagName) || t.isContentEditable) return;
    if (t.tagName === 'BUTTON' && (ev.key === ' ' || ev.key === 'Enter')) return;
    const a = AUDIO.clip, clip = this.focus === 'clip';
    if (ev.key === ' ') { ev.preventDefault(); this.toggle(); }
    else if (clip && (ev.key === 'ArrowLeft' || ev.key === 'ArrowRight')) { ev.preventDefault(); const d = this.dur(); if (d) a.currentTime = Math.max(0, Math.min(d, a.currentTime + (ev.key === 'ArrowLeft' ? -1 : 1) * (ev.shiftKey ? 1 : 5))); }
    else if (ev.key === 'ArrowUp' || ev.key === 'ArrowDown') { ev.preventDefault(); const v = Math.max(0, Math.min(1.5, +this.el.vol.value + (ev.key === 'ArrowUp' ? 0.05 : -0.05))); this.el.vol.value = v; this.setVol(v); }
  },
  dur() { const a = AUDIO.clip; return isFinite(a.duration) && a.duration > 0 ? a.duration : this.clip?.dur || 0; },
  seekFrac(f) { const d = this.dur(); if (d) { AUDIO.clip.currentTime = Math.max(0, Math.min(d - 0.01, f * d)); this.text(true); this.drawSG(); } },
  seekAt(ev) { const r = this.el.sg.getBoundingClientRect(); this.seekFrac((ev.clientX - r.left) / r.width); },
  hoverAt(ev) {
    const r = this.el.sg.getBoundingClientRect(), u = (ev.clientX - r.left) / r.width, v = (ev.clientY - r.top) / r.height;
    const g = this.sgGeom; if (!g) return;
    this.hover = { u, v };
    const fv = 1 - v * r.height * g.dpr / g.specH;
    const tS = this.focus === 'clip' ? u * this.dur() : u * (this.live?.n || 0) * 0.1;
    this.el.hover.textContent = fv >= 0 && fv <= 1 ? `${tS.toFixed(1)} s · ${Math.round(lvF(fv, this.fmax(), this.log))} Hz` : `${tS.toFixed(1)} s`;
    this.drawSG();
  },

  // ---------- data: recordings ----------
  hitCache: null, hitAt: 0,
  async findHit(url) {
    const m = /api\/scanner\/audio\/([^?#]+)/.exec(url); if (!m) return null;
    const file = decodeURIComponent(m[1]), id = file.replace(/\.(flac|wav)(\.zst)?$/i, '');
    const own = (l) => (l || []).find(x => x.audio === file || x.id === id);
    let x = own(LIVE.hits); if (x) return x;
    if (!this.hitCache || Date.now() - this.hitAt > 30000) { this.hitAt = Date.now(); this.hitCache = api('api/scanner/hits?limit=1000').catch(() => []); }
    return own(await this.hitCache) || null;
  },
  clipLoad(info) {
    if (!info) return;
    if (this.clip?.url === info.url) return;
    const c = this.clip = { url: info.url, info, status: 'loading', dur: 0, hit: null, turns: [], vad: [], words: [], wi: -1, ti: -2, offKey: '' };
    this.infoKey = '';
    this.findHit(info.url).then(async (x) => {
      if (this.clip !== c) return;
      c.hit = x; this.infoKey = ''; this.meta(); this.words();
      if (x?.id) {
        try { const d = await api('api/scanner/speakers/hits?ids=' + encodeURIComponent(x.id)); c.turns = (d[x.id] || []).sort((a, b) => a.t0 - b.t0); }
        catch { c.turns = []; c.noSpk = true; }
        if (this.clip !== c) return;
        this.infoKey = ''; this.meta(); this.words(); this.drawSG();
      }
    });
    (async () => {
      try {
        const r = await fetch(info.url, { cache: 'force-cache' });
        if (!r.ok) throw new Error('HTTP ' + r.status);
        const dec = await audioDecode(await r.arrayBuffer());
        if (this.clip !== c) return;
        await new Promise(requestAnimationFrame);
        const dur = dec.samples.length / dec.rate, n = dec.rate >= 32000 ? 2048 : 1024;
        const st = stft(dec.samples, dec.rate, { n, scale: dec.scale, maxCols: Math.min(1200, Math.max(120, Math.round(dur * 30))), maxAvg: 4 });
        if (this.clip !== c) return;
        c.rate = dec.rate; c.codec = dec.codec || 'WAV'; c.dur = dur; c.st = st; c.status = 'ready';
        c.vad = this.vadOf(st);
        this.infoKey = ''; this.meta(); this.words(); this.dirty = true; this.drawSG();
      } catch (e) { if (this.clip === c) { c.status = 'error'; c.err = e.message; this.drawSG(); } }
    })();
  },
  // speech-like stretches: voice-band (300–3000 Hz) power 10 dB over its
  // quiet level, gaps under 0.25 s bridged, blips under 0.15 s dropped
  vadOf(st) {
    const a = Math.max(1, Math.round(300 / st.binHz)), b = Math.min(st.bins - 1, Math.round(3000 / st.binHz));
    const e = new Float32Array(st.cols);
    for (let c = 0; c < st.cols; c++) { let s = 0; for (let i = a; i <= b; i++) s += 10 ** (st.data[c * st.bins + i] / 10); e[c] = 10 * Math.log10(s + 1e-20); }
    const sorted = Float32Array.from(e).sort(), floor = sorted[Math.floor(sorted.length * 0.15)], top = sorted[Math.floor(sorted.length * 0.95)];
    if (top - floor < 10) return [];
    const thr = floor + Math.min(10, (top - floor) * 0.5), out = [];
    let s0 = -1;
    for (let c = 0; c <= st.cols; c++) {
      const on = c < st.cols && e[c] > thr;
      if (on && s0 < 0) s0 = c;
      if (!on && s0 >= 0) { out.push([s0 * st.colS, c * st.colS]); s0 = -1; }
    }
    const m = [];
    for (const r of out) { const l = m[m.length - 1]; if (l && r[0] - l[1] < 0.25) l[1] = r[1]; else m.push(r); }
    return m.filter(r => r[1] - r[0] >= 0.15);
  },
  // transcript words with start times: whisper's own if the hit has them,
  // otherwise spread over the speech by word length
  words() {
    const c = this.clip, x = c?.hit, e = this.el;
    if (!c) return;
    const text = (x?.transcript || '').trim();
    c.words = []; c.wi = -1;
    if (!text) {
      e.tx.replaceChildren(x ? h('span', { class: 'muted small' }, x.transcript_status === 'pending' || x.transcript_status === 'queued' ? 'Transcript on its way.' : 'No transcript for this one.') : '');
      e.txNote.textContent = ''; return;
    }
    const unc = new Set((x.transcript_quality?.uncertain || []).map(w => w.toLowerCase()));
    const segs = x.segments || x.transcript_segments;
    let toks = [], timed = false;
    if (Array.isArray(segs) && segs.length && segs[0].start != null) {
      timed = true;
      for (const s of segs) {
        if (Array.isArray(s.words) && s.words.length) for (const w of s.words) toks.push({ w: String(w.word ?? w.text ?? '').trim(), a: +w.start, b: +w.end });
        else { const ws = String(s.text || '').trim().split(/\s+/).filter(Boolean), d = (s.end - s.start) / Math.max(1, ws.length); ws.forEach((w, i) => toks.push({ w, a: s.start + i * d, b: s.start + (i + 1) * d })); }
      }
    } else {
      const ws = text.split(/\s+/).filter(Boolean);
      const dur = c.dur || x.duration_s || 1;
      let spans = c.turns.length ? c.turns.map(t => [t.t0, t.t1]) : c.vad.length ? c.vad : [[0, dur]];
      spans = spans.filter(s => s[1] > s[0]);
      const total = spans.reduce((s, r) => s + r[1] - r[0], 0) || dur, wsum = ws.reduce((s, w) => s + w.length + 1, 0);
      let acc = 0;
      const at = (q) => { for (const s of spans) { const l = s[1] - s[0]; if (q <= l) return s[0] + q; q -= l; } return spans.length ? spans[spans.length - 1][1] : q; };
      for (const w of ws) { const a = acc / wsum * total; acc += w.length + 1; toks.push({ w, a: at(a), b: at(acc / wsum * total) }); }
    }
    c.words = toks.map(t => ({ ...t, el: h('span', { class: 'lv-w' + (unc.has(t.w.toLowerCase().replace(/[^\p{L}\p{N}']/gu, '')) ? ' lv-unc' : ''), title: unc.has(t.w.toLowerCase().replace(/[^\p{L}\p{N}']/gu, '')) ? 'The transcriber wasn’t sure of this word' : null }, t.w) }));
    for (const w of c.words) w.el.addEventListener('click', () => { if (this.dur()) { AUDIO.clip.currentTime = w.a; this.text(true); this.drawSG(); } });
    const parts = []; c.words.forEach((w, i) => { if (i) parts.push(' '); parts.push(w.el); });
    e.tx.replaceChildren(...parts);
    e.txNote.textContent = timed ? 'Words light up on the transcriber’s own timing. Tap a word to jump there.' : 'Words light up on estimated timing, spread over the speech. Tap a word to jump there.';
  },

  // ---------- data: live ----------
  async pollLive(force) {
    if (!force && Date.now() - this.lastPoll < 2000) return;
    this.lastPoll = Date.now();
    try { const d = await api('api/scanner/live'); this.liveData = d; this.liveSkew = Date.now() - Date.parse(d.now); }
    catch { this.liveData = null; }
    if (this.focus && this.focus !== 'clip') {
      const p = (this.liveData?.playing || []).find(x => x.device === this.focus);
      const key = p ? `${p.freq_hz}|${p.since}` : 'none';
      if (this.live && this.live.dev === this.focus && this.live.key && this.live.key !== key) this.liveReset(this.focus);
      if (this.live) this.live.key = key;
      this.infoKey = ''; this.meta();
    }
  },
  liveReset(dev) {
    const bh = this.binHz(), kb = Math.min(this.FFT / 2, Math.ceil(8000 / bh) + 1), max = 1200;
    const l = this.live;
    if (l && l.kb === kb) { l.dev = dev; l.n = 0; l.key = ''; l.offKey = ''; l.acc.fill(-200); l.accRms = 0; return; }
    this.live = { dev, key: '', n: 0, max, kb, data: new Float32Array(max * kb), rms: new Float32Array(max), acc: new Float32Array(kb).fill(-200), accRms: 0, last: 0, offKey: '' };
  },

  // ---------- now playing ----------
  fmax() {
    const r = this.focus === 'clip' ? (this.clip?.rate || 16000) : 16000;
    return Math.min(r / 2, 12000, (AUDIO.ctx?.sampleRate || 48000) / 2);
  },
  meta() {
    const e = this.el, f = this.focus; if (!e || !f) return;
    const chip = (t, title, cls) => h('span', { class: 'chip lv-chip' + (cls ? ' ' + cls : ''), title }, t);
    const cat = (c) => c ? h('span', { class: 'chip lv-chip', style: `--c:${FDB_CAT?.[c] || '#6b7280'}` }, c.replace(/_/g, ' ')) : '';
    const tone = (hz, dcs) => hz ? chip(`Tone ${(+hz).toFixed(1)} Hz`, 'CTCSS: a sub-audible tone the radio sends under the voice') : dcs ? chip(`DCS ${dcs}`, 'Digital-coded squelch: a slow code the radio sends under the voice') : '';
    const srcName = (s) => !s ? '' : s.startsWith('duty:') ? s.slice(5) + ' duty' : s === 'voice' ? 'voice watch' : s;
    if (f === 'clip') {
      const c = this.clip, x = c?.hit, k = `c|${c?.url}|${!!x}|${c?.turns.length}|${c?.status}|${x?.transcript_status}`;
      if (k === this.infoKey) return; this.infoKey = k;
      e.badge.textContent = 'Recording'; e.badge.className = 'lv-badge';
      e.title.textContent = x ? (x.name || x.match?.name || 'Unlisted channel') : (c?.info.title || 'Recording');
      e.freq.textContent = x ? `${fmtF(x.freq_hz)} ${x.mode || ''}` : '';
      const q = x?.vad;
      e.chips.replaceChildren(...(x ? [
        cat(x.category),
        chip(`${x.device}${x.source ? ' · ' + srcName(x.source) : ''}`, 'The radio that caught it'),
        chip(`${fmtDT(x.start)} · ${ago(x.start)}`, 'When it started'),
        chip(`${(x.duration_s || c.dur || 0).toFixed(1)} s long`, x.end_reason ? 'Ended: ' + x.end_reason : null),
        x.snr_db != null ? chip(`SNR ${Math.round(x.snr_db)} dB${x.peak_snr_db != null ? `, peak ${Math.round(x.peak_snr_db)}` : ''}`, 'Signal over the noise: average and the strongest moment') : '',
        tone(x.ctcss_hz || q?.tone_hz, x.dcs || q?.dcs),
        q ? chip(`Sounds like ${q.verdict === 'voice' ? 'a voice' : q.verdict}${q.voiced_pct != null ? `, ${Math.round(q.voiced_pct)}% speech` : ''}`, 'The voice watch’s verdict when it locked on', 'lv-vad-' + q.verdict) : '',
        typeof echoBadge === 'function' ? echoBadge(x) : x.echo_of ? chip('maybe an echo', x.echo_of.text, 'echo-chip') : '',
        c.status === 'ready' ? chip(`${c.codec} ${(c.rate / 1000).toFixed(c.rate % 1000 ? 1 : 0)} kHz`, 'How the file is stored') : '',
      ] : [c?.info.markers?.length ? chip('Pass recording') : chip('Recording'), c?.status === 'ready' ? chip(`${c.codec} ${(c.rate / 1000).toFixed(c.rate % 1000 ? 1 : 0)} kHz · ${lvMMSS(c.dur)}`) : '']));
      this.spkRow();
      e.also.replaceChildren();
      e.dl.href = c?.url || '#';
      e.dl.hidden = !c;
      const l = this.list(), i = l.findIndex(b => b.dataset.url === c?.url);
      e.prev.disabled = !l.length || i === 0; e.next.disabled = !l.length || i === l.length - 1;
      e.sgTitle.textContent = 'Whole recording';
      e.vol.value = this.clipGain ? this.clipGain.gain.value : +lvGet('sn_vol_clip', 1);
      if (!x) { e.tx.replaceChildren(); e.txNote.textContent = ''; }
    } else {
      const d = this.liveData, p = (d?.playing || []).find(x => x.device === f), o = (d?.open || []).find(x => x.device === f && !x.ended);
      const k = `l|${f}|${p?.freq_hz}|${p?.since}|${o?.state}|${o?.tone_hz}|${o?.dcs}|${Math.round(p?.snr_db || 0)}|${(d?.playing || []).length}|${(d?.open || []).length}`;
      if (k === this.infoKey) return; this.infoKey = k;
      e.badge.textContent = 'Live'; e.badge.className = 'lv-badge live';
      e.title.textContent = p ? (p.name || 'Unlisted channel') : f;
      e.freq.textContent = p ? `${fmtF(p.freq_hz)} ${p.mode || ''}` : 'not on a channel right now';
      const stName = { opening: 'opening', voice: 'a voice', data: 'data', checking: 'checking', done: 'finished' };
      e.chips.replaceChildren(...(p ? [
        cat(p.category),
        chip(`${f}${p.source ? ' · ' + srcName(p.source) : ''}`, 'The radio you are hearing'),
        p.since ? chip(`On since ${fmtTimeS(p.since)}`, 'When this radio settled on the channel') : '',
        p.snr_db != null ? chip(`SNR ${Math.round(p.snr_db)} dB${p.peak_db != null ? `, peak ${Math.round(p.peak_db)}` : ''}`, 'Signal over the noise now, and the strongest so far') : '',
        o ? tone(o.tone_hz, o.dcs) : '',
        o ? chip(`Sounds like ${stName[o.state] || o.state}${o.voiced != null ? ` · ${o.voiced} of 15 blocks speech` : ''}`, 'The voice watch’s view of this transmission so far', 'lv-vad-' + o.state) : '',
      ] : [chip(f), chip('Hopping, mapping or on a pass: silence until it opens a channel')]));
      e.spk.replaceChildren();
      const others = [...(d?.playing || []).filter(x => x.device !== f && x.open).map(x => ({ dev: x.device, f: x.freq_hz, n: x.name, st: 'playing' })),
        ...(d?.open || []).filter(x => x.device !== f && !x.ended && x.state !== 'rejected').map(x => ({ dev: x.device, f: x.freq_hz, n: x.name, st: x.state }))];
      const seen = new Set();
      e.also.replaceChildren(...(others.length ? [h('span', { class: 'muted' }, 'Also open: '), ...others.filter(x => { const k2 = x.dev + x.f; if (seen.has(k2)) return false; seen.add(k2); return true; }).slice(0, 6).map(x =>
        h('button', { class: 'chip lv-chip lv-also-b', type: 'button', title: `Listen to ${x.dev} instead`, onclick: () => { this.pref = x.dev; AUDIO.start(x.dev); this.sync(); } }, `${(x.f / 1e6).toFixed(4)} ${x.n || ''} · ${x.dev}`))] : []));
      e.dl.hidden = true; e.prev.disabled = e.next.disabled = true;
      e.sgTitle.textContent = 'This transmission so far';
      e.vol.value = AUDIO.vol(f);
      e.tx.replaceChildren(); e.txNote.textContent = '';
    }
  },
  spkRow() {
    const c = this.clip, e = this.el; if (!c) return;
    if (!c.turns.length) { e.spk.replaceChildren(); c.ti = -2; return; }
    const seen = new Map();
    for (const t of c.turns) { const id = t.speaker?.id || 'unk:' + t.key; if (!seen.has(id)) seen.set(id, t); }
    c.spkEls = [...seen.entries()].map(([id, t]) => {
      const el = h('span', { class: 'lv-sp', 'data-id': id, style: `--h:${spkHue(id)}` }, spkAvatar(t.speaker, 22), h('span', { class: 'small' }, t.speaker?.name || (t.pending ? 'not grouped yet' : 'unknown voice')));
      return el;
    });
    e.spk.replaceChildren(h('span', { class: 'small muted' }, c.turns.length > 1 ? `${c.turns.length} turns:` : 'Talking:'), ...c.spkEls);
    c.ti = -2;
  },

  // ---------- per-frame text (4 Hz) ----------
  text(force) {
    const e = this.el, f = this.focus; if (!e || !f) return;
    const now = performance.now();
    if (!force && now - this.lastTxt < 250) return;
    this.lastTxt = now;
    if (f === 'clip') {
      const a = AUDIO.clip, d = this.dur(), t = a.currentTime;
      e.time.textContent = `${lvMMSS(t)} / ${d ? lvMMSS(Math.round(d)) : '–:––'}`;
      e.t1.textContent = d ? lvMMSS(Math.round(d)) : ''; e.t0.textContent = '0:00';
      if (!this.drag && document.activeElement !== e.seek) e.seek.value = d ? Math.round(t / d * 1000) : 0;
      e.seek.disabled = !d;
      e.play.textContent = a.paused ? '▶︎' : '❚❚';
      e.play.setAttribute('aria-label', a.paused ? 'Play' : 'Pause');
      if (!a.paused) { e.badge.textContent = 'Recording'; e.badge.classList.remove('paused'); } else { e.badge.textContent = 'Paused'; e.badge.classList.add('paused'); }
      const c = this.clip;
      e.sgNote.textContent = c?.status === 'loading' ? 'reading the file…' : c?.status === 'error' ? 'couldn’t read the file' : '';
      // current speaker turn
      if (c?.turns.length && c.spkEls) {
        let ti = -1; for (let i = 0; i < c.turns.length; i++) if (t >= c.turns[i].t0 - 0.05 && t <= c.turns[i].t1 + 0.05) { ti = i; break; }
        if (ti !== c.ti) {
          c.ti = ti;
          const id = ti >= 0 ? (c.turns[ti].speaker?.id || 'unk:' + c.turns[ti].key) : null;
          for (const el of c.spkEls) el.classList.toggle('on', el.dataset.id === id);
        }
      }
    } else {
      const p = (this.liveData?.playing || []).find(x => x.device === f);
      const el = p?.since ? (Date.now() - (this.liveSkew || 0) - Date.parse(p.since)) / 1000 : 0;
      e.time.textContent = p?.since ? `live · ${lvMMSS(el)}` : 'live';
      e.play.textContent = '■'; e.play.setAttribute('aria-label', 'Stop this radio');
      e.t1.textContent = 'now'; e.t0.textContent = this.live?.n ? `${Math.round(this.live.n * 0.1)} s ago` : '';
      e.sgNote.textContent = this.live?.n ? 'since you started listening' : 'waiting for sound…';
      if (AUDIO.blocked()) e.sgNote.textContent = 'tap “Tap to start audio” above';
      this.pollLive();
    }
    e.mtxt.textContent = `RMS ${this.rmsDb > -119 ? this.rmsDb.toFixed(1) : '−∞'} · peak ${this.pkHold > -119 ? this.pkHold.toFixed(1) : '−∞'} dBFS`;
    e.range.lastChild.textContent = `${Math.round(this.lo)} to ${Math.round(this.hi)} dB`;
  },

  // ---------- canvases ----------
  colors() {
    if (this.col) return this.col;
    const cs = getComputedStyle(document.documentElement), v = (n, d) => cs.getPropertyValue(n).trim() || d;
    return this.col = { fg: v('--fg', '#ebe6dc'), muted: v('--muted', '#969188'), line: v('--line', '#2a2c32'), accent: v('--accent', '#f2a33a'), ok: v('--ok', '#4cc38a'), info: v('--accent-2', '#8ec5ff'), bad: v('--bad', '#ef5b4c'), warn: v('--warn', '#e8b339'), font: v('--mono', 'monospace') };
  },
  fit() {
    if (!this.dirty || !this.el) return;
    this.dirty = false;
    const dpr = Math.min(2, devicePixelRatio || 1), e = this.el, fm = this.fmax(), bh = this.binHz(), nb = this.FFT / 2;
    fitCanvas(e.spec, dpr); fitCanvas(e.wf, dpr); fitCanvas(e.meter, dpr); fitCanvas(e.sg, dpr);
    const W = e.wf.width, rows = Math.max(24, Math.round(e.wf.clientHeight || 100));
    const wf = this.wf;
    if (!wf || wf.W !== W || wf.rows !== rows) {
      const off = wf?.off || document.createElement('canvas');
      off.width = W; off.height = rows;
      const og = off.getContext('2d'), img = og.createImageData(W, 1);
      this.wf = { W, rows, off, og, img, px: new Uint32Array(img.data.buffer), ring: 0, a: new Uint16Array(W), b: new Uint16Array(W), row: new Float32Array(W).fill(-200), peak: new Float32Array(W).fill(-200), peakT: new Float32Array(W) };
      og.fillStyle = '#090a0c'; og.fillRect(0, 0, W, rows);
    }
    lvMap(W, fm, bh, this.log, nb, this.wf.a, this.wf.b);
    this.wf.fmax = fm; this.wf.dirty = true;
    // axis ticks (allocated here, not per frame)
    const ticks = [];
    if (this.log) { for (const t of [100, 200, 500, 1000, 2000, 5000, 10000]) if (t > LV_FMIN && t < fm) ticks.push(t); }
    else { const s = niceStep(fm, Math.max(3, (e.spec.clientWidth || 300) / 70)); for (let t = s; t < fm; t += s) ticks.push(t); }
    this.ticks = ticks.map(t => ({ u: lvU(t, fm, this.log), label: t >= 1000 ? (t / 1000) + 'k' : String(t) }));
    this.dpr = dpr;
  },
  resetWF() {
    const wf = this.wf; if (!wf) return;
    wf.og.fillStyle = '#090a0c'; wf.og.fillRect(0, 0, wf.W, wf.rows); wf.peak.fill(-200); wf.row.fill(-200); wf.dirty = true;
  },
  kick(redraw) {
    if (redraw) this.redraw = true;
    if (!this.raf) this.raf = requestAnimationFrame((t) => this.tick(t));
  },
  tick(t) {
    this.raf = 0;
    const f = this.focus;
    if (!f || !AUDIO.open || !this.el || this.el.root.hidden) return;
    const active = f === 'clip' ? !AUDIO.clip.paused : AUDIO.streams.has(f) && !AUDIO.blocked();
    if (this.redraw || t - this.lastT >= 30) {
      this.lastT = t;
      this.fit();
      if (active && this.an) this.sample(t);
      this.drawWF(); this.drawSpec(); this.drawMeter();
      if (active || this.redraw) this.drawSG();
      this.text();
      this.redraw = false;
    }
    if (active || this.drag) this.raf = requestAnimationFrame((t2) => this.tick(t2));
  },
  sample(t) {
    const an = this.an, wf = this.wf, fb = this.fbuf, tb = this.tbuf;
    an.getFloatFrequencyData(fb);
    an.getFloatTimeDomainData(tb);
    // levels
    let s = 0, pk = 0;
    for (let i = 0; i < tb.length; i++) { const v = tb[i]; s += v * v; const av = v < 0 ? -v : v; if (av > pk) pk = av; }
    this.rmsDb = Math.max(-120, 20 * Math.log10(Math.sqrt(s / tb.length) + 1e-9));
    this.pkDb = Math.max(-120, 20 * Math.log10(pk + 1e-9));
    if (this.pkDb >= this.pkHold || t - this.pkT > 1500) { if (this.pkDb >= this.pkHold) { this.pkHold = this.pkDb; this.pkT = t; } else this.pkHold = Math.max(this.pkDb, this.pkHold - 0.5); }
    // one value per pixel column: loudest bin in its range
    const hist = this.hist; hist.fill(0);
    let any = false;
    for (let x = 0; x < wf.W; x++) {
      let m = -200;
      for (let b = wf.a[x]; b < wf.b[x]; b++) { const v = fb[b]; if (v > m) m = v; }
      if (!(m > -200)) m = -200; else any = true;
      wf.row[x] = m;
      hist[Math.max(0, Math.min(200, Math.round(m) + 200))]++;
      if (m >= wf.peak[x]) { wf.peak[x] = m; wf.peakT[x] = t; } else if (t - wf.peakT[x] > 1000) wf.peak[x] = Math.max(m, wf.peak[x] - 0.6);
    }
    // the colour range follows the sound: floor near the quiet 15%, top at the loud end
    if (any && this.rmsDb > -110) {
      const lo = Math.max(-130, lvPct(hist, wf.W, 0.15) - 4), hi = Math.max(lo + 40, lvPct(hist, wf.W, 0.995) + 4);
      this.lo += (lo - this.lo) * 0.04; this.hi += (Math.min(0, hi) - this.hi) * 0.04;
    }
    // a waterfall row every 50 ms
    if (t - this.lastRow >= 50) {
      this.lastRow = t;
      const k = 255 / (this.hi - this.lo), px = wf.px, lut = WF_LUT32, lo = this.lo;
      for (let x = 0; x < wf.W; x++) { const i = (wf.row[x] - lo) * k; px[x] = lut[i < 0 ? 0 : i > 255 ? 255 : i | 0]; }
      wf.ring = (wf.ring - 1 + wf.rows) % wf.rows;
      wf.og.putImageData(wf.img, 0, wf.ring);
      wf.dirty = true;
    }
    // live: a spectrogram column every 100 ms, max-held over the interval
    const l = this.live;
    if (l && this.focus !== 'clip') {
      for (let b = 0; b < l.kb; b++) { const v = fb[b]; if (v > l.acc[b]) l.acc[b] = v; }
      if (this.rmsDb > l.accRms || !l.accRms) l.accRms = this.rmsDb;
      if (t - l.last >= 100) {
        l.last = t;
        if (l.n >= l.max) { const half = l.max >> 1; l.data.copyWithin(0, half * l.kb); l.rms.copyWithin(0, half); l.n = l.max - half; l.offKey = ''; }
        l.data.set(l.acc, l.n * l.kb); l.rms[l.n] = l.accRms; l.n++;
        l.acc.fill(-200); l.accRms = 0;
        this.liveCol(l.n - 1);
      }
    }
  },
  drawWF() {
    const wf = this.wf, c = this.el.wf; if (!wf || !wf.dirty) return;
    wf.dirty = false;
    const g = c.getContext('2d'), W = c.width, H = c.height, sc = H / wf.rows, top = wf.rows - wf.ring;
    g.imageSmoothingEnabled = false;
    g.drawImage(wf.off, 0, wf.ring, wf.W, top, 0, 0, W, top * sc);
    if (wf.ring) g.drawImage(wf.off, 0, 0, wf.W, wf.ring, 0, top * sc, W, wf.ring * sc);
    g.fillStyle = 'rgba(255,255,255,.10)';
    for (const tk of this.ticks || []) g.fillRect(Math.round(tk.u * W), 0, 1, H);
  },
  drawSpec() {
    const c = this.el.spec, wf = this.wf; if (!wf) return;
    const g = c.getContext('2d'), W = c.width, H = c.height, d = this.dpr || 1, col = this.colors();
    const axH = 13 * d, ph = H - axH, lo = this.lo, hi = this.hi, k = ph / (hi - lo);
    g.clearRect(0, 0, W, H);
    g.font = `${10 * d}px ${col.font}`; g.textBaseline = 'top';
    g.strokeStyle = col.line; g.lineWidth = 1; g.globalAlpha = 0.9;
    g.beginPath();
    let dStep = 10; for (const q of [10, 20, 30, 40, 60]) { dStep = q; if (q * k >= 18 * d) break; }
    for (let db = Math.ceil(lo / dStep) * dStep; db <= hi; db += dStep) { const y = Math.round((hi - db) * k) + 0.5; g.moveTo(0, y); g.lineTo(W, y); }
    for (const tk of this.ticks || []) { const x = Math.round(tk.u * W) + 0.5; g.moveTo(x, 0); g.lineTo(x, ph); }
    g.stroke(); g.globalAlpha = 1;
    g.fillStyle = col.muted;
    for (let db = Math.ceil(lo / dStep) * dStep; db <= hi; db += dStep) { const y = (hi - db) * k; if (y > 2 * d && y < ph - 10 * d) g.fillText(String(db), 2 * d, y + 1 * d); }
    g.textAlign = 'center';
    for (const tk of this.ticks || []) { const x = tk.u * W; if (x > 12 * d && x < W - 12 * d) g.fillText(tk.label, x, ph + 2 * d); }
    g.textAlign = 'right'; g.fillText('Hz', W - 1 * d, ph + 2 * d); g.textAlign = 'left';
    const step = Math.max(1, Math.round(d));
    const yOf = (v) => { const y = (hi - v) * k; return y < 0 ? 0 : y > ph ? ph : y; };
    // live line, filled
    g.beginPath(); g.moveTo(0, ph);
    for (let x = 0; x < W; x += step) g.lineTo(x, yOf(wf.row[x]));
    g.lineTo(W, ph); g.closePath();
    g.globalAlpha = 0.22; g.fillStyle = col.accent; g.fill(); g.globalAlpha = 1;
    g.beginPath();
    for (let x = 0; x < W; x += step) { const y = yOf(wf.row[x]); x ? g.lineTo(x, y) : g.moveTo(x, y); }
    g.strokeStyle = col.accent; g.lineWidth = 1.25 * d; g.stroke();
    // peak hold
    g.beginPath();
    for (let x = 0; x < W; x += step) { const y = yOf(wf.peak[x]); x ? g.lineTo(x, y) : g.moveTo(x, y); }
    g.strokeStyle = col.info; g.globalAlpha = 0.75; g.lineWidth = 1 * d; g.stroke(); g.globalAlpha = 1;
  },
  drawMeter() {
    const c = this.el.meter, g = c.getContext('2d'), W = c.width, H = c.height, col = this.colors(), d = this.dpr || 1;
    const u = (db) => Math.max(0, Math.min(1, (db + 60) / 60));
    g.clearRect(0, 0, W, H);
    g.fillStyle = col.line; g.fillRect(0, 0, W, H);
    const r = u(this.rmsDb) * W, p = u(this.pkDb) * W, ph = u(this.pkHold) * W;
    g.fillStyle = col.ok; g.fillRect(0, 0, Math.min(r, W * 0.7), H);
    if (r > W * 0.7) { g.fillStyle = col.warn; g.fillRect(W * 0.7, 0, Math.min(r, W * 0.9) - W * 0.7, H); }
    if (r > W * 0.9) { g.fillStyle = col.bad; g.fillRect(W * 0.9, 0, r - W * 0.9, H); }
    g.globalAlpha = 0.45; g.fillStyle = col.fg; g.fillRect(r, H * 0.3, Math.max(0, p - r), H * 0.4); g.globalAlpha = 1;
    g.fillStyle = col.fg; g.fillRect(Math.max(0, ph - d), 0, 2 * d, H);
    // −60 … 0 dBFS ticks every 10 dB
    g.fillStyle = 'rgba(0,0,0,.35)';
    for (let i = 1; i < 6; i++) g.fillRect(Math.round(i * W / 6), 0, 1, H);
  },
  // ---------- the spectrogram ----------
  // clip: rendered once into an offscreen canvas (cols × R), then scaled
  renderClipOff() {
    const c = this.clip, st = c?.st; if (!st) return null;
    const key = `${this.log}|${this.fmax()}`;
    if (c.offKey === key && c.off) return c.off;
    const R = 192, fm = this.fmax(), a = new Uint16Array(R), b = new Uint16Array(R);
    lvMap(R, fm, st.binHz, this.log, st.bins, a, b);
    // colour range from the clip itself
    const hist = new Uint32Array(201); let n = 0;
    const maxB = b[R - 1];
    for (let col = 0; col < st.cols; col++) for (let i = 0; i < maxB; i++) { hist[Math.max(0, Math.min(200, Math.round(st.data[col * st.bins + i]) + 200))]++; n++; }
    const lo = Math.max(-130, lvPct(hist, n, 0.3)), hi = Math.max(lo + 40, lvPct(hist, n, 0.999) + 2), k = 255 / (hi - lo);
    const off = c.off || document.createElement('canvas'); off.width = st.cols; off.height = R;
    const og = off.getContext('2d'), img = og.createImageData(st.cols, R), px = new Uint32Array(img.data.buffer);
    for (let col = 0; col < st.cols; col++) {
      const base = col * st.bins;
      for (let r = 0; r < R; r++) {
        let m = -200; for (let i = a[r]; i < b[r]; i++) { const v = st.data[base + i]; if (v > m) m = v; }
        const q = (m - lo) * k;
        px[(R - 1 - r) * st.cols + col] = WF_LUT32[q < 0 ? 0 : q > 255 ? 255 : q | 0];
      }
    }
    og.putImageData(img, 0, 0);
    c.off = off; c.offKey = key; c.lo = lo; c.hi = hi;
    return off;
  },
  liveOff() {
    const l = this.live; if (!l) return null;
    const R = 160, key = `${this.log}|${l.kb}`;
    if (!l.off) { l.off = document.createElement('canvas'); l.og = null; }
    if (l.offKey !== key) {
      l.off.width = l.max; l.off.height = R; l.og = l.off.getContext('2d');
      l.og.fillStyle = '#090a0c'; l.og.fillRect(0, 0, l.max, R);
      l.R = R; l.ra = new Uint16Array(R); l.rb = new Uint16Array(R);
      lvMap(R, Math.min(8000, this.fmax()), this.binHz(), this.log, l.kb, l.ra, l.rb);
      l.img = l.og.createImageData(1, R); l.px = new Uint32Array(l.img.data.buffer);
      l.offKey = key;
      for (let i = 0; i < l.n; i++) this.liveCol(i);
    }
    return l.off;
  },
  liveCol(i) {
    const l = this.live; if (!l?.og || l.offKey === '') { this.liveOff(); return; }
    const k = 255 / (this.hi - this.lo), lo = this.lo, base = i * l.kb;
    for (let r = 0; r < l.R; r++) {
      let m = -200; for (let j = l.ra[r]; j < l.rb[r]; j++) { const v = l.data[base + j]; if (v > m) m = v; }
      const q = (m - lo) * k; l.px[l.R - 1 - r] = WF_LUT32[q < 0 ? 0 : q > 255 ? 255 : q | 0];
    }
    l.og.putImageData(l.img, i, 0);
  },
  // text on the spectrogram, on a dark backing so it reads over bright pixels
  label(g, t, x, y, color, d) {
    const w = g.measureText(t).width;
    g.fillStyle = 'rgba(0,0,0,.62)'; g.fillRect(x - 2 * d, y - 11 * d, w + 4 * d, 12 * d);
    g.fillStyle = color; g.fillText(t, x, y);
  },
  drawSG() {
    const e = this.el; if (!e || !this.focus) return;
    if (this.dirty) this.fit();
    const c = e.sg, g = c.getContext('2d'), W = c.width, H = c.height, d = this.dpr || 1, col = this.colors();
    const clip = this.focus === 'clip', cl = this.clip, l = this.live;
    const lanes = clip ? [cl?.info.markers?.length ? 'mk' : null, cl?.vad.length ? 'vad' : null, cl?.turns.length ? 'spk' : null].filter(Boolean) : (l?.n ? ['vad'] : []);
    const laneH = 6 * d, specH = H - lanes.length * (laneH + 2 * d);
    this.sgGeom = { dpr: d, specH };
    g.fillStyle = '#090a0c'; g.fillRect(0, 0, W, H);
    const fm = clip ? this.fmax() : Math.min(8000, this.fmax());
    let span = 0; // seconds across the width
    if (clip) {
      const off = this.renderClipOff(), dur = this.dur();
      span = cl?.dur || dur;
      if (off) { g.imageSmoothingEnabled = true; g.drawImage(off, 0, 0, off.width, off.height, 0, 0, W, specH); }
      else {
        g.fillStyle = col.muted; g.font = `${11 * d}px ${col.font}`; g.textAlign = 'center'; g.textBaseline = 'middle';
        g.fillText(cl?.status === 'error' ? 'Couldn’t read this file for the picture' : 'Reading the recording…', W / 2, specH / 2); g.textAlign = 'left';
      }
    } else if (l) {
      const off = this.liveOff(); span = l.n * 0.1;
      if (off && l.n) { g.imageSmoothingEnabled = true; g.drawImage(off, 0, 0, l.n, off.height, 0, 0, W, specH); }
      else { g.fillStyle = col.muted; g.font = `${11 * d}px ${col.font}`; g.textAlign = 'center'; g.textBaseline = 'middle'; g.fillText('Waiting for sound…', W / 2, specH / 2); g.textAlign = 'left'; }
    }
    // tone band
    const x = clip ? cl?.hit : (this.liveData?.open || []).find(o => o.device === this.focus && !o.ended);
    const toneHz = clip ? (x?.ctcss_hz || x?.vad?.tone_hz) : x?.tone_hz, dcs = x?.dcs || x?.vad?.dcs;
    g.font = `${10 * d}px ${col.font}`; g.textBaseline = 'bottom';
    const yOfF = (f) => specH * (1 - lvU(f, fm, this.log));
    if (toneHz) {
      const y = Math.max(1, Math.min(specH - 1, yOfF(toneHz)));
      g.setLineDash([4 * d, 3 * d]); g.strokeStyle = col.warn; g.lineWidth = 1 * d; g.beginPath(); g.moveTo(0, y); g.lineTo(W, y); g.stroke(); g.setLineDash([]);
      this.label(g, `tone ${(+toneHz).toFixed(1)} Hz${this.log ? '' : ' (log scale shows it better)'}`, 3 * d, Math.max(12 * d, y - 2 * d), col.warn, d);
    } else if (dcs) {
      const y0 = yOfF(300), y1 = specH;
      g.fillStyle = col.warn; g.globalAlpha = 0.16; g.fillRect(0, y0, W, y1 - y0); g.globalAlpha = 1;
      this.label(g, `DCS ${dcs} lives in this band`, 3 * d, Math.max(12 * d, y0 - 2 * d), col.warn, d);
    }
    // lanes
    let ly = specH + 2 * d;
    const sx = (s) => span ? s / span * W : 0;
    for (const ln of lanes) {
      g.fillStyle = 'rgba(127,127,127,.18)'; g.fillRect(0, ly, W, laneH);
      if (ln === 'mk') { g.fillStyle = col.info; for (const m of cl.info.markers) g.fillRect(sx(m.from), ly, Math.max(1, sx(m.to) - sx(m.from)), laneH); }
      else if (ln === 'vad' && clip) { g.fillStyle = col.ok; for (const r of cl.vad) g.fillRect(sx(r[0]), ly, Math.max(1, sx(r[1]) - sx(r[0])), laneH); }
      else if (ln === 'vad') {
        let mn = 0; for (let i = 0; i < l.n; i++) if (l.rms[i] < mn) mn = l.rms[i];
        const thr = Math.max(mn + 12, -70); g.fillStyle = col.ok;
        const cw = W / l.n;
        for (let i = 0; i < l.n; i++) if (l.rms[i] > thr) g.fillRect(i * cw, ly, Math.ceil(cw), laneH);
      } else if (ln === 'spk') {
        for (const t of cl.turns) { g.fillStyle = `hsl(${spkHue(t.speaker?.id || 'unk:' + t.key)} 60% 55%)`; g.fillRect(sx(t.t0), ly, Math.max(2, sx(t.t1) - sx(t.t0)), laneH); }
      }
      ly += laneH + 2 * d;
    }
    // playhead
    if (clip && span) {
      const px = Math.round(AUDIO.clip.currentTime / span * W);
      g.fillStyle = 'rgba(0,0,0,.55)'; g.fillRect(px - 2 * d, 0, 4 * d, H);
      g.fillStyle = '#fff'; g.fillRect(px - d, 0, 2 * d, H);
    }
    if (this.hover && !this.reduce.matches) {
      g.fillStyle = 'rgba(255,255,255,.35)'; g.fillRect(Math.round(this.hover.u * W), 0, 1, specH);
    }
    // legend for the lanes (DOM, only when the set changes)
    const lk = lanes.join();
    if (lk !== this.laneKey) {
      this.laneKey = lk;
      e.sgNote.dataset.lanes = lk;
      e.sg.title = (clip ? 'Tap or drag to jump. ' : '') + lanes.map(n => ({ mk: 'Blue: where the recorder heard the carrier.', vad: 'Green: sounds like speech (estimated here).', spk: 'Coloured: who is talking.' })[n]).join(' ');
    }
    // the transcript follows playback
    if (clip && cl?.words.length) {
      const t = AUDIO.clip.currentTime; let wi = -1;
      for (let i = 0; i < cl.words.length; i++) { if (cl.words[i].a <= t) wi = i; else break; }
      if (wi >= 0 && t > cl.words[wi].b + 1.2) wi = -1; // in a gap: nothing lit
      if (wi !== cl.wi) {
        if (cl.wi >= 0) cl.words[cl.wi].el.classList.remove('on');
        const lit = wi >= 0 ? wi : cl.words.findIndex(w => w.a > t) < 0 ? cl.words.length : cl.words.findIndex(w => w.a > t);
        for (let i = 0; i < cl.words.length; i++) cl.words[i].el.classList.toggle('past', i < lit);
        cl.wi = wi;
        if (wi >= 0) {
          const w = cl.words[wi].el; w.classList.add('on');
          const box = e.tx; if (box.scrollHeight > box.clientHeight + 4) { const top = w.offsetTop; if (top < box.scrollTop || top > box.scrollTop + box.clientHeight - 20) box.scrollTop = top - 8; }
        }
      }
    }
  },
};
