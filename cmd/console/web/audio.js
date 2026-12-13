'use strict';
// Listening: live demodulated audio from every radio, recorded clips and
// pass recordings, all from a dock that stays put across views.
//
// Live audio is /api/audio/live?device=…, an endless s16le 16 kHz mono
// body read with fetch() (not a WebSocket: those stall HTTP/2 through Caddy,
// see feed.go) and scheduled into Web Audio with a ~300 ms jitter buffer.
// Browsers only start audio after a user gesture, so the AudioContext is
// created or resumed inside click handlers.

const AUDIO = {
  ctx: null, master: null, streams: new Map(), now: [], open: false, picks: null,
  clip: new Audio(), clipInfo: null,

  // ---------- context (gesture-gated) ----------
  ensure() {
    if (!this.ctx) {
      const AC = window.AudioContext || window.webkitAudioContext;
      if (!AC) { this.msg('This browser has no Web Audio.'); return null; }
      this.ctx = new AC();
      this.master = this.ctx.createGain();
      this.master.gain.value = +($('au-master')?.value ?? 0.9);
      this.master.connect(this.ctx.destination);
    }
    if (this.ctx.state === 'suspended') this.ctx.resume();
    return this.ctx;
  },
  blocked() { return !this.ctx || this.ctx.state !== 'running'; },

  // ---------- live streams ----------
  // jitter: how far behind live to play (s); the home screen's auto listen
  // asks for less than the dock's default
  async start(dev, { jitter = 0.3 } = {}) {
    if (!this.ensure()) return;
    if (this.streams.has(dev)) return;
    const st = { dev, gain: this.ctx.createGain(), an: this.ctx.createAnalyser(), ac: new AbortController(), next: 0, left: null, bytes: 0, err: '', jit: jitter };
    st.gain.gain.value = this.vol(dev);
    st.an.fftSize = 512; st.an.smoothingTimeConstant = 0.6;
    st.gain.connect(st.an); st.an.connect(this.master);
    this.streams.set(dev, st);
    this.renderDock();
    this.loop();
    if (typeof LV !== 'undefined') LV.onStart(dev);
    const run = async () => {
      try {
        const r = await fetch('api/audio/live?device=' + encodeURIComponent(dev), { signal: st.ac.signal, cache: 'no-store' });
        if (!r.ok) throw new Error((await r.text()).trim() || 'HTTP ' + r.status);
        const rate = +(r.headers.get('X-Audio-Rate') || 16000);
        const rd = r.body.getReader();
        st.err = '';
        for (;;) {
          const { value, done } = await rd.read();
          if (done) throw new Error('stream ended');
          this.feed(st, value, rate);
        }
      } catch (e) {
        if (st.ac.signal.aborted) return;
        st.err = e.message || String(e);
        this.renderDock();
        // reconnect while the user still wants this radio
        setTimeout(() => { if (this.streams.get(dev) === st) { st.ac = new AbortController(); run(); } }, 3000);
      }
    };
    run();
  },
  feed(st, chunk, rate) {
    // join with a left-over odd byte from the previous chunk
    let b = chunk;
    if (st.left) { b = new Uint8Array(st.left.length + chunk.length); b.set(st.left); b.set(chunk, st.left.length); st.left = null; }
    const n = b.length >> 1;
    if (b.length & 1) st.left = b.slice(b.length - 1);
    if (!n) return;
    st.bytes += b.length;
    // not unlocked yet (no tap): drop it, or sources pile up on a stopped clock
    if (this.ctx.state !== 'running') return;
    const dv = new DataView(b.buffer, b.byteOffset, n * 2);
    const buf = this.ctx.createBuffer(1, n, rate), out = buf.getChannelData(0);
    for (let i = 0; i < n; i++) out[i] = dv.getInt16(i * 2, true) / 32768;
    const src = this.ctx.createBufferSource();
    src.buffer = buf; src.connect(st.gain);
    if (st.tap) src.connect(st.tap); // the Listen dock's waterfall (listenviz.js), before the volume
    const t = this.ctx.currentTime;
    // Jitter buffer: stay st.jit (~300 ms) behind live; re-anchor after an
    // underrun and drop ahead if we drift more than ~a second behind.
    if (st.next < t + 0.05 || st.next > t + st.jit + 0.9) st.next = t + st.jit;
    src.start(st.next);
    st.next += buf.duration;
  },
  stop(dev) {
    const st = this.streams.get(dev); if (!st) return;
    st.ac.abort(); st.gain.disconnect(); st.an.disconnect();
    this.streams.delete(dev);
    this.renderDock();
    if (typeof LV !== 'undefined') LV.onStop(dev);
  },
  vol(dev) { try { return +(localStorage.getItem('sn_vol_' + dev) ?? 1); } catch { return 1; } },
  setVol(dev, v) {
    try { localStorage.setItem('sn_vol_' + dev, v); } catch { }
    const st = this.streams.get(dev); if (st) st.gain.gain.value = v;
  },

  // ---------- tune and listen ----------
  async hold(freqHz, mode) {
    this.ensure(); // inside the click: unlock audio now
    this.msg(`Parking a scanner radio on ${fmtF(freqHz)}…`);
    try {
      await api('api/scanner/control', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ action: 'hold', freq_hz: Math.round(freqHz), ...(mode ? { mode } : {}) }) });
    } catch (e) { this.msg('Hold refused: ' + e.message); return; }
    // the holding dongle shows up in /api/audio/now within a hop or two
    for (let i = 0; i < 20; i++) {
      await this.poll();
      const hit = this.now.find(x => x.open && Math.abs(x.freq_hz - freqHz) < 5000);
      if (hit) { this.start(hit.device); this.msg(`Listening on ${fmtF(hit.freq_hz)} ${hit.mode} (${hit.device}).`); return; }
      await new Promise(r => setTimeout(r, 700));
    }
    this.msg('Holding, but no radio has opened the channel yet (a pass or another task may have it).');
  },
  async release() {
    try { await api('api/scanner/control', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: '{"action":"resume"}' }); this.msg('Released: the scanner resumes its rotation.'); }
    catch (e) { this.msg('Release failed: ' + e.message); }
    this.poll();
  },
  async poll() {
    try { this.now = await api('api/audio/now'); this.nowErr = null; } catch (e) { this.now = []; this.nowErr = e.message; }
    this.renderDock();
  },
  async loadPicks() {
    if (this.picks) return;
    try {
      const rows = await api('api/freqdb/search?cat=nwr,ham_repeater,aviation,marine,broadcast_fm&radius_km=120&receivable=1&sort=distance&limit=400');
      // favor what this station actually hears
      const heard = rows.filter(s => s.heard && s.heard.best_snr_db >= 8).sort((a, b) => b.heard.best_snr_db - a.heard.best_snr_db);
      const by = {};
      for (const s of heard) { const c = s.category; (by[c] ||= []); if (by[c].length < 6 && !by[c].some(x => x.freq_hz === s.freq_hz)) by[c].push(s); }
      this.picks = by;
    } catch { this.picks = {}; }
    this.renderDock();
  },

  // ---------- recorded audio ----------
  // playClip plays one file in the dock's clip player; markers are
  // [{from, to, label}] in seconds of that file (heard windows).
  playClip(url, title, markers = []) {
    this.ensure();
    if (this.clipInfo?.url === url && !this.clip.paused) { this.clip.pause(); this.renderClip(); return; }
    if (this.clipInfo?.url !== url) { this.clip.src = url; this.clip.preload = 'none'; }
    this.clipInfo = { url, title, markers };
    if (typeof LV !== 'undefined') LV.onClip(); // routes the clip through Web Audio for the waterfall
    this.clip.play().catch(e => this.msg('Couldn’t play: ' + e.message));
    this.setOpen(true);
    this.renderClip();
  },
  playing(url) { return this.clipInfo?.url === url && !this.clip.paused; },

  // ---------- UI ----------
  msg(t) { const el = $('au-msg'); if (el) el.textContent = t; },
  setOpen(v) { this.open = v; $('au-dock').classList.toggle('open', v); $('tab-listen')?.setAttribute('aria-expanded', String(v)); $('tab-listen')?.classList.toggle('on', v); if (v) { this.loadPicks(); this.poll(); } this.renderDock(); },
  // the dock button and the phone tab bar both show when anything is playing
  markLive() { const on = this.streams.size > 0 || !this.clip.paused; $('au-dock').classList.toggle('live', on); $('tab-listen')?.classList.toggle('live', on); },
  init() {
    const dock = h('aside', { class: 'au-dock', id: 'au-dock', 'aria-label': 'Listen' },
      h('button', { class: 'au-fab', type: 'button', title: 'Listen to the radios', onclick: () => this.setOpen(!this.open) },
        h('span', { class: 'au-eq' }, h('i'), h('i'), h('i'), h('i')), h('b', {}, 'Listen')),
      h('div', { class: 'au-panel' },
        h('div', { class: 'au-head' }, h('b', {}, 'Listen'),
          h('label', { class: 'au-mv', title: 'Master volume' }, h('span', { class: 'au-mvl' }, 'VOL'), h('input', { id: 'au-master', type: 'range', min: 0, max: 1.5, step: 0.05, value: 0.9, oninput: (e) => { if (this.master) this.master.gain.value = +e.target.value; } })),
          h('button', { class: 'au-x', type: 'button', 'aria-label': 'Close', onclick: () => this.setOpen(false) }, '✕')),
        h('div', { id: 'au-unlock' }),
        h('div', { id: 'au-lv', class: 'au-lv' }),
        h('div', { id: 'au-radios', class: 'au-radios' }),
        h('form', { class: 'au-tune', onsubmit: (e) => { e.preventDefault(); const f = parseFloat($('au-f').value); if (f > 0) this.hold(f * 1e6, $('au-mode').value || undefined); } },
          h('input', { id: 'au-f', inputmode: 'decimal', placeholder: 'MHz e.g. 162.475', autocomplete: 'off' }),
          h('select', { id: 'au-mode' }, ...['', 'NFM', 'WFM', 'AM', 'USB', 'LSB'].map(m => h('option', { value: m }, m || 'mode: auto'))),
          h('button', { class: 'btn primary', type: 'submit' }, 'Listen'),
          h('button', { class: 'btn', type: 'button', onclick: () => this.release() }, 'Release')),
        h('div', { id: 'au-picks', class: 'au-picks' }),
        h('div', { id: 'au-clip', class: 'au-clip' }),
        h('div', { id: 'au-msg', class: 'small muted au-msg' })));
    document.body.append(dock);
    if (typeof LV !== 'undefined') LV.init(); // now playing, waterfall, spectrogram (listenviz.js)
    for (const ev of ['play', 'pause', 'ended', 'timeupdate', 'loadedmetadata', 'error']) this.clip.addEventListener(ev, () => this.renderClip());
    this.clip.addEventListener('error', () => this.msg('That recording couldn’t be loaded. The file may have been pruned from the node.'));
    setInterval(() => { if (this.open || this.streams.size) this.poll(); }, 5000);
  },
  renderDock() {
    const host = $('au-radios'); if (!host) return;
    this.markLive();
    const ds = LIVE.sdr?.dongles?.length ? LIVE.sdr.dongles.map(d => d.id) : [...new Set(this.now.map(n => n.device))];
    for (const dev of this.streams.keys()) if (!ds.includes(dev)) ds.push(dev);
    $('au-unlock').replaceChildren(this.streams.size && this.blocked() ? h('button', { class: 'btn primary au-unlockbtn', onclick: () => { this.ensure(); this.renderDock(); } }, 'Tap to start audio') : '');
    host.replaceChildren(
      h('div', { class: 'au-row-h' }, h('span', { class: 'small muted' }, 'Live from the radios'),
        h('button', { class: 'linkbtn', type: 'button', onclick: () => { const all = ds.every(d => this.streams.has(d)); for (const d of ds) all ? this.stop(d) : this.start(d); } }, ds.length && ds.every(d => this.streams.has(d)) ? 'stop all' : 'play all')),
      ...(ds.length ? ds.map(dev => {
        const n = this.now.find(x => x.device === dev && x.open), st = this.streams.get(dev);
        return h('div', { class: 'au-row' + (st ? ' on' : ''), id: 'au-r-' + dev },
          h('button', { class: 'au-play', type: 'button', 'aria-label': st ? 'Stop' : 'Play', onclick: () => st ? this.stop(dev) : this.start(dev) }, st ? '■' : '▶︎'),
          h('div', { class: 'au-what' },
            h('div', {}, h('b', {}, dev), ' ', n ? h('span', { class: 'mono' }, `${fmtF(n.freq_hz)} ${n.mode}`) : h('span', { class: 'muted small' }, 'not demodulating')),
            h('div', { class: 'small muted ell' }, n ? `${n.name || ''}${n.source ? ' · ' + n.source.replace('duty:', '') : ''}` : 'hopping, mapping or on a pass: silence until it opens a channel'),
            st?.err ? h('div', { class: 'small', style: 'color:var(--bad)' }, st.err) : ''),
          h('canvas', { class: 'au-spec', width: 96, height: 28 }),
          h('div', { class: 'au-vu' }, h('i')),
          h('input', { class: 'au-vol', type: 'range', min: 0, max: 2, step: 0.05, value: this.vol(dev), title: 'Volume', oninput: (e) => this.setVol(dev, +e.target.value) }));
      }) : [h('div', { class: 'small muted' }, this.nowErr ? 'Audio unavailable: ' + this.nowErr : 'No radios reported.')]));
    const p = this.picks;
    $('au-picks').replaceChildren(...(p ? Object.entries(p).filter(([, l]) => l.length).map(([c, l]) => h('div', { class: 'au-pk' }, h('span', { class: 'small muted' }, c.replace(/_/g, ' ')),
      ...l.map(s => h('button', { class: 'chip au-pick', type: 'button', style: `--c:${FDB_CAT[c] || '#6b7280'}`, title: `${s.name || ''} · best ${s.heard.best_snr_db.toFixed(0)} dB here`, onclick: () => { $('au-f').value = (s.freq_hz / 1e6).toFixed(4); this.hold(s.freq_hz, s.mode === 'FM' ? 'WFM' : undefined); } },
        (s.freq_hz / 1e6).toFixed(3), ' ', (s.callsign || s.name || '').slice(0, 18))))) : []));
    this.renderClip();
  },
  renderClip() {
    const el = $('au-clip'); if (!el) return;
    this.markLive();
    const c = this.clipInfo;
    const sync = () => document.querySelectorAll('.playbtn').forEach(b => { const on = this.playing(b.dataset.url); b.classList.toggle('on', on); b.textContent = on ? '❚❚' : '▶︎'; });
    if (typeof LV !== 'undefined' && LV.renderClip(el)) { sync(); return; }
    if (!c) { el.replaceChildren(); return; }
    const a = this.clip, dur = isFinite(a.duration) ? a.duration : 0, f = dur ? a.currentTime / dur : 0;
    const bar = h('div', { class: 'au-seek', onclick: (e) => { const r = e.currentTarget.getBoundingClientRect(); if (dur) a.currentTime = (e.clientX - r.left) / r.width * dur; } },
      ...(dur ? c.markers.map(m => h('i', { class: 'au-mk', title: m.label || '', style: `left:${m.from / dur * 100}%;width:${Math.max(0.6, (m.to - m.from) / dur * 100)}%` })) : []),
      h('b', { style: `width:${f * 100}%` }));
    const mmss = (s) => `${Math.floor(s / 60)}:${String(Math.floor(s % 60)).padStart(2, '0')}`;
    el.replaceChildren(h('div', { class: 'au-row-h' }, h('span', { class: 'small muted' }, 'Recording'), h('span', { class: 'small mono' }, dur ? `${mmss(a.currentTime)} / ${mmss(dur)}` : a.error ? 'error' : a.paused ? '' : 'loading…')),
      h('div', { class: 'au-cliprow' }, h('button', { class: 'au-play', type: 'button', onclick: () => a.paused ? a.play() : a.pause() }, a.paused ? '▶︎' : '❚❚'), h('div', { class: 'ell small' }, c.title)),
      bar);
    document.querySelectorAll('.playbtn').forEach(b => { const on = this.playing(b.dataset.url); b.classList.toggle('on', on); b.textContent = on ? '❚❚' : '▶︎'; });
  },
  // VU meters and tiny spectra, ~20 fps while anything plays
  loop() {
    if (this.raf) return;
    const fbuf = new Float32Array(512), sbuf = new Uint8Array(256);
    const tick = () => {
      if (!this.streams.size) { this.raf = 0; return; }
      for (const [dev, st] of this.streams) {
        const row = $('au-r-' + dev); if (!row) continue;
        st.an.getFloatTimeDomainData(fbuf);
        let s = 0; for (const v of fbuf) s += v * v;
        const db = 20 * Math.log10(Math.sqrt(s / fbuf.length) + 1e-6);
        row.querySelector('.au-vu i').style.width = Math.max(0, Math.min(100, (db + 60) / 60 * 100)) + '%';
        const cv = row.querySelector('.au-spec'), g = cv.getContext('2d');
        st.an.getByteFrequencyData(sbuf);
        g.clearRect(0, 0, cv.width, cv.height);
        // 16 kHz stream: bins up to 8 kHz; draw the voice band (first half)
        const n = 48, gr = g.createLinearGradient(0, cv.height, 0, 0);
        gr.addColorStop(0, '#a65d00'); gr.addColorStop(1, '#f2a33a');
        g.fillStyle = gr;
        for (let i = 0; i < n; i++) { const v = sbuf[Math.floor(i * 128 / n)] / 255; g.fillRect(i * 2, cv.height * (1 - v), 1.5, cv.height * v); }
      }
      this.raf = setTimeout(() => requestAnimationFrame(tick), 50);
    };
    this.raf = requestAnimationFrame(tick);
  },
};
// ▶ button for any recorded file (clips, pass recordings)
function playBtn(url, title, markers) {
  return h('button', { class: 'playbtn' + (AUDIO.playing(url) ? ' on' : ''), type: 'button', 'data-url': url, title: 'Play ' + title, onclick: (e) => { e.stopPropagation(); AUDIO.playClip(url, title, markers); } }, AUDIO.playing(url) ? '❚❚' : '▶︎');
}
