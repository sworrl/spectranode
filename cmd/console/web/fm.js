'use strict';
// FM: broadcast radio on one of the station's dongles. Tuner and dial,
// RDS now playing, the station from the offline catalogue, signal meter,
// MPX and RF spectra, stereo audio, the station list, song ID, a band scan
// (soft seek), clips and transcribed talk. API: api/scanner/fm/* on the
// node's scanner (proxied by the console). Nothing here is made up: a field
// the node doesn't send shows as unknown, an endpoint that isn't there says
// so in words.
//
// Polls only while the FM view is on screen: state at 1 Hz, the MPX and RF
// spectra at about 4 Hz and 1 Hz while the Signal panel is visible, the band
// scan while one runs. Stereo audio (api/audio/fm, s16le interleaved) plays
// through the Listen dock's AudioContext; the dock and FM never play at once.
// Leaving the FM screen while it plays hands the station to the dock (the
// 16 kHz mono feed carries it), and coming back takes it back in stereo.

const FM_API = 'api/scanner/fm/';
const fmGet = (k, d) => { try { return localStorage.getItem(k) ?? d; } catch { return d; } };
const fmSet = (k, v) => { try { localStorage.setItem(k, v); } catch { } };
const FM = {
  st: null, stAt: 0, errs: {}, khz: +fmGet('sn_fm_khz', 0) || null, userAt: 0, dev: fmGet('sn_fm_dev', ''),
  fine: fmGet('sn_fm_fine', '0') === '1', tab: fmGet('sn_fm_tab', 'now'), built: false, el: {},
  presets: null, editPresets: false, cat: null, list: null, filt: { q: '', reach: ['strong', 'listenable', 'fringe'], svc: [], genre: '', city: '' },
  scan: null, recvOnly: fmGet('sn_fm_recv', '1') === '1', songs: null, liked: false, cfg: null, idRes: null,
  clips: null, talk: null, talkKind: '', ptimers: [], handed: null, peak: {},
};
const FM_TABS = [['now', 'Now'], ['live', 'Live'], ['signal', 'Signal'], ['stations', 'Stations'], ['songs', 'Song ID'], ['scan', 'Scan'], ['clips', 'Clips'], ['talk', 'Talk']];

// ---------- requests ----------
function fmWhy(e) {
  const m = /^(\d{3})\s?([\s\S]*)$/.exec(e?.message || '');
  if (!m) return 'unreachable (the hub isn’t answering)';
  if (m[1] === '404') return 'not available on this hub yet';
  return `failing (HTTP ${m[1]}${m[2].trim() ? ': ' + m[2].trim().slice(0, 140) : ''})`;
}
// fmReq returns the JSON or null; the reason for a null is in FM.errs[key]
async function fmReq(key, path, opts) {
  try { const d = await api(FM_API + path, opts); delete FM.errs[key]; return d; }
  catch (e) { FM.errs[key] = fmWhy(e); return null; }
}
const fmJSON = (method, body) => ({ method, headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) });
const fmNo = (key, what) => h('div', { class: 'empty' }, FM.errs[key] ? `${what} is ${FM.errs[key]}.` : 'Loading…');

// ---------- words, colours ----------
const fmF = (hz) => hz ? (hz / 1e6).toFixed(1) : '—';
const fmNum = (v, d = 0, u = '') => v == null || !Number.isFinite(+v) ? null : (+v).toFixed(d) + u;
const fmChip = (text, color, title) => h('span', { class: 'chip', style: `--c:${color}`, title: title || null }, text);
// genre buckets (after HioneOS FmStationStyle.genreColor), on theme tokens
const FM_GENRES = [
  ['rock', 'Rock', 'var(--c-orange)', /rock|alternative|aaa|adult album/],
  ['country', 'Country', 'var(--c-yellow)', /country|bluegrass/],
  ['public', 'Public radio', 'var(--c-blue)', /public|npr|pbs/],
  ['christian', 'Christian', 'var(--cat-visual)', /christian|relig|gospel|worship|catholic/],
  ['pop', 'Top 40 and pop', 'var(--c-pink)', /top 40|pop|chr|hits|hot ac|adult contemporary|\bac\b/],
  ['news', 'News, talk, sports', 'var(--cat-other)', /news|talk|sport/],
  ['jazz', 'Jazz and classical', 'var(--c-green)', /jazz|classical|fine arts/],
  ['urban', 'Hip hop and R&B', 'var(--c-indigo)', /hip|urban|r&b|rhythm|soul/],
  ['college', 'College and variety', 'var(--cat-amateur)', /college|variety|free form|freeform|community|student/],
  ['oldies', 'Oldies and classic hits', 'var(--c-orange-2)', /oldies|classic|nostalgia|standards/],
  ['latin', 'Spanish and Latin', 'var(--c-red)', /spanish|latin|regional mexican|tejano/],
];
function fmGenre(g) {
  const s = String(g || '').toLowerCase();
  if (!s) return { key: '', label: 'Format unknown', color: 'var(--dim)' };
  for (const [key, label, color, re] of FM_GENRES) if (re.test(s)) return { key, label, color };
  return { key: 'other', label: 'Other', color: 'var(--muted)' };
}
const FM_REACH = { strong: ['Strong', 'var(--ok)'], listenable: ['Listenable', 'var(--info)'], fringe: ['Fringe', 'var(--warn)'], unlikely: ['Out of reach', 'var(--bad)'], unknown: ['Not rated', 'var(--dim)'] };
const FM_REACH_ORDER = { strong: 0, listenable: 1, fringe: 2, unknown: 3, unlikely: 4 };
const fmReach = (s) => FM_REACH[s?.reach?.verdict] ? s.reach.verdict : 'unknown';
const fmReachChip = (s) => { const v = fmReach(s); return fmChip(FM_REACH[v][0], FM_REACH[v][1], s?.reach?.predicted_dbuv != null ? `predicted ${s.reach.predicted_dbuv.toFixed(0)} dBµV here` : 'no prediction'); };
const FM_SVC = { FM: 'Full power', FX: 'Translator', FL: 'Low power', AM: 'AM' };
const fmKhz = (s) => s?.khz || (s?.freq_hz ? Math.round(s.freq_hz / 1000) : null);
const fmSort = (a, b) => (FM_REACH_ORDER[fmReach(a)] - FM_REACH_ORDER[fmReach(b)]) || ((a.distance_km ?? 1e9) - (b.distance_km ?? 1e9));
// the Wikipedia page a format came from (format_source is a title or a URL)
const fmWiki = (src) => !src ? null : /^https?:/i.test(src) ? src : 'https://en.wikipedia.org/wiki/' + encodeURIComponent(String(src).replace(/ /g, '_'));
const fmTerrain = (r) => {
  if (!r) return null;
  const bits = [];
  if (r.terrain) bits.push(r.terrain);
  if (r.fresnel != null) bits.push(`first Fresnel zone ${Math.round(r.fresnel * 100)}% clear`);
  if (r.terrain_loss_db != null) bits.push(`terrain costs ${r.terrain_loss_db.toFixed(1)} dB`);
  return bits.join(' · ') || null;
};
const FM_TALK = { talk: ['DJ talk', 'var(--c-green)'], station_id: ['Station ID', 'var(--accent)'], song_announce: ['DJ: song', 'var(--c-pink)'], ad: ['Ad', 'var(--c-orange)'], news: ['News', 'var(--c-azure)'], weather: ['Weather', 'var(--c-sky)'], traffic: ['Traffic', 'var(--c-yellow)'], eas: ['Emergency alert', 'var(--bad)'] };
const FM_SRC = { 'rt+': 'RadioText+', rt: 'RadioText', acoustid: 'AcoustID', shazam: 'Shazam', dj: 'the DJ (transcribed)', rds: 'RDS' };

// generated outline badge: the call letters in a frame tinted by genre. Not
// a logo (those are trademarks); just type and lines.
function fmBadge(s, size = 44) {
  const g = fmGenre(s?.genre || s?.format), call = String(s?.call || '').replace(/-(FM|LP|AM|FX)$/i, '') || '?';
  const fs = call.length <= 3 ? 21 : call.length === 4 ? 17 : 13;
  const el = svg('svg', { viewBox: '0 0 64 64', width: size, height: size, class: 'fm-badge', role: 'img', 'aria-label': `${call}, ${g.label}`, style: `--g:${g.color}` },
    svg('rect', { x: 3, y: 3, width: 58, height: 58, rx: 11, class: 'fm-b-frame' }),
    svg('path', { d: 'M44 13a10 10 0 0 1 7 7M44 8a15 15 0 0 1 12 12', class: 'fm-b-wave' }),
    svg('text', { x: 32, y: 39, 'text-anchor': 'middle', class: 'fm-b-call', style: `font-size:${fs}px` }, call),
    svg('text', { x: 32, y: 53, 'text-anchor': 'middle', class: 'fm-b-sub' }, fmKhz(s) ? fmMHz(fmKhz(s)) : g.key ? g.label.split(' ')[0] : 'FM'));
  return el;
}
function fmIcon(d, label) {
  const s = svg('svg', { viewBox: '0 0 24 24', width: 16, height: 16, 'aria-hidden': 'true', class: 'fm-ic' }, svg('path', { d }));
  return label ? [s, h('span', { class: 'fm-iclab' }, label)] : s;
}
const FM_IC = {
  seekL: 'M18 6v12l-8-6zM9 6v12H7V6z', seekR: 'M6 6v12l8-6zM15 6v12h2V6z', minus: 'M5 11h14v2H5z', plus: 'M11 5h2v6h6v2h-6v6h-2v-6H5v-2h6z',
  star: 'M12 3l2.7 5.6 6.1.9-4.4 4.3 1 6.1L12 17l-5.4 2.9 1-6.1-4.4-4.3 6.1-.9z',
  heart: 'M12 20s-7-4.4-7-10a4 4 0 0 1 7-2.6A4 4 0 0 1 19 10c0 5.6-7 10-7 10z',
  play: 'M7 5v14l12-7z', stop: 'M6 6h12v12H6z', mute: 'M4 9h4l5-4v14l-5-4H4zM16 9l5 6M21 9l-5 6', vol: 'M4 9h4l5-4v14l-5-4H4zM16 8a5 5 0 0 1 0 8M18.5 5.5a8.5 8.5 0 0 1 0 13',
};

// ---------- audio: stereo FM through Web Audio ----------
const FMA = {
  st: null, vol: +fmGet('sn_fm_vol', 0.9), muted: false, msg: '',
  playing() { return !!this.st; },
  async play(url, dev) {
    const ctx = AUDIO.ensure(); // inside the click: unlocks audio
    if (!ctx) { this.msg = 'This browser has no Web Audio.'; fmPaintAudio(); return; }
    this.stop();
    // never both: the dock goes quiet while FM plays
    this.quietDock();
    const st = { url, dev, ac: new AbortController(), gain: ctx.createGain(), an: ctx.createAnalyser(), split: ctx.createChannelSplitter(2), l: ctx.createAnalyser(), r: ctx.createAnalyser(), next: 0, left: null, rate: 32000, ch: 2, err: '', bytes: 0 };
    st.gain.gain.value = this.muted ? 0 : this.vol;
    st.gain.connect(ctx.destination);
    st.an.fftSize = 2048; st.an.smoothingTimeConstant = 0.25;
    st.l.fftSize = st.r.fftSize = 1024;
    st.split.connect(st.l, 0); st.split.connect(st.r, 1);
    this.st = st; this.msg = 'Connecting…';
    FM.wf?.attach(st.an);
    this.meters();
    fmPaintAudio();
    const run = async () => {
      try {
        const r = await fetch(url, { signal: st.ac.signal, cache: 'no-store' });
        if (!r.ok) throw new Error(r.status === 404 ? 'FM audio isn’t available on this hub yet' : ((await r.text()).trim() || 'HTTP ' + r.status));
        st.rate = +(r.headers.get('X-Audio-Rate') || FM.st?.audio?.rate || 32000);
        st.ch = Math.max(1, Math.min(2, +(r.headers.get('X-Audio-Channels') || FM.st?.audio?.channels || 2)));
        st.err = ''; this.msg = `Playing ${st.ch === 2 ? 'stereo' : 'mono'} at ${(st.rate / 1000).toFixed(0)} kHz`; fmPaintAudio();
        const rd = r.body.getReader();
        for (;;) { const { value, done } = await rd.read(); if (done) throw new Error('the stream ended'); this.feed(st, value); }
      } catch (e) {
        if (st.ac.signal.aborted || this.st !== st) return;
        st.err = e.message || String(e); this.msg = st.err + ' · retrying'; fmPaintAudio();
        setTimeout(() => { if (this.st === st) { st.ac = new AbortController(); run(); } }, 3000);
      }
    };
    run();
  },
  feed(st, chunk) {
    const ctx = AUDIO.ctx, fb = 2 * st.ch;          // bytes per frame
    let b = chunk;
    if (st.left) { b = new Uint8Array(st.left.length + chunk.length); b.set(st.left); b.set(chunk, st.left.length); st.left = null; }
    const n = Math.floor(b.length / fb);
    if (b.length % fb) st.left = b.slice(n * fb);
    if (!n || ctx.state !== 'running') return;
    st.bytes += n * fb;
    const dv = new DataView(b.buffer, b.byteOffset, n * fb), buf = ctx.createBuffer(st.ch, n, st.rate);
    const L = buf.getChannelData(0), R = st.ch === 2 ? buf.getChannelData(1) : null;
    for (let i = 0; i < n; i++) {
      L[i] = dv.getInt16(i * fb, true) / 32768;
      if (R) R[i] = dv.getInt16(i * fb + 2, true) / 32768;
    }
    const src = ctx.createBufferSource();
    src.buffer = buf; src.connect(st.gain); src.connect(st.an); src.connect(st.split); // pictures before the volume
    const t = ctx.currentTime;
    if (st.next < t + 0.05 || st.next > t + 1.2) st.next = t + 0.3; // ~300 ms jitter buffer, as the dock
    src.start(st.next); st.next += buf.duration;
  },
  stop() {
    const st = this.st; if (!st) return;
    this.st = null; st.ac.abort();
    try { st.gain.disconnect(); st.an.disconnect(); st.split.disconnect(); } catch { }
    FM.wf?.detach(); this.msg = '';
    fmPaintAudio();
  },
  quietDock() {
    for (const d of [...AUDIO.streams.keys()]) AUDIO.stop(d);
    if (!AUDIO.clip.paused) AUDIO.clip.pause();
  },
  setVol(v) { this.vol = v; fmSet('sn_fm_vol', v); if (this.st && !this.muted) this.st.gain.gain.value = v; },
  setMute(m) { this.muted = m; if (this.st) this.st.gain.gain.value = m ? 0 : this.vol; fmPaintAudio(); },
  // L and R level bars, ~15 fps while playing
  meters() {
    const buf = new Float32Array(1024);
    const lvl = (an) => { an.getFloatTimeDomainData(buf); let s = 0; for (const v of buf) s += v * v; return 20 * Math.log10(Math.sqrt(s / buf.length) + 1e-6); };
    const tick = () => {
      const st = this.st; if (!st) return;
      const bars = FM.el.lr;
      if (bars?.isConnected) for (const [i, an] of [st.l, st.r].entries()) {
        const db = lvl(an), w = Math.max(0, Math.min(100, (db + 60) / 60 * 100));
        bars.children[i].querySelector('i').style.width = w + '%';
        bars.children[i].querySelector('b').textContent = db > -90 ? db.toFixed(0) : 'off';
      }
      setTimeout(() => requestAnimationFrame(tick), 66);
    };
    requestAnimationFrame(tick);
  },
};
// the dock starting anything stops FM (and playing FM stops the dock, above)
{
  const start = AUDIO.start, playClip = AUDIO.playClip;
  AUDIO.start = function (...a) { if (FMA.st) FMA.stop(); return start.apply(this, a); };
  AUDIO.playClip = function (...a) { if (FMA.st) FMA.stop(); return playClip.apply(this, a); };
  AUDIO.clip.addEventListener('play', () => { if (FMA.st) FMA.stop(); });
}
const fmAudioURL = () => FM.st?.audio?.url || (FM.st?.device ? 'api/audio/fm?device=' + encodeURIComponent(FM.st.device) : null);

// ---------- tuning ----------
const fmShownKhz = () => {
  const live = FM.st?.freq_hz ? Math.round(FM.st.freq_hz / 1000) : null;
  if (FM.khz && (Date.now() - FM.userAt < 2500 || !live)) return FM.khz;
  return live || FM.khz || 101900;
};
let fmTuneT = 0;
function fmTune(khz, final = true) {
  khz = fmSnap(khz, FM.fine || khz % 200 !== 100);
  FM.khz = khz; FM.userAt = Date.now(); fmSet('sn_fm_khz', khz);
  FM.dial?.set(khz);
  fmPaintReadout();
  if (!final) return;
  clearTimeout(fmTuneT);
  fmTuneT = setTimeout(async () => {
    FM.userAt = Date.now();
    const d = await fmReq('tune', 'tune', fmJSON('POST', { freq_hz: khz * 1000, device: FM.dev || '' }));
    if (d) fmApply(d);
    fmPaintTuner();
  }, 220);
}
async function fmStop() {
  FMA.stop();
  const d = await fmReq('tune', 'stop', { method: 'POST' });
  if (d) fmApply(d);
  fmPaintTuner();
}
// seek: the next receivable station from the last band scan; without a scan,
// the catalogue's strong and listenable stations
function fmSeekList() {
  const rs = (FM.scan?.results || []).filter(r => r.receivable).map(r => Math.round(r.freq_hz / 1000));
  if (rs.length) return { src: 'scan', ks: [...new Set(rs)].sort((a, b) => a - b) };
  const cs = (FM.cat || []).filter(s => s.service !== 'AM' && ['strong', 'listenable'].includes(fmReach(s))).map(fmKhz).filter(Boolean);
  return { src: cs.length ? 'catalogue' : '', ks: [...new Set(cs)].sort((a, b) => a - b) };
}
function fmSeek(dir) {
  const { ks } = fmSeekList(); if (!ks.length) return;
  const cur = fmShownKhz();
  const next = dir > 0 ? (ks.find(k => k > cur) ?? ks[0]) : ([...ks].reverse().find(k => k < cur) ?? ks.at(-1));
  fmTune(next);
}
function fmApply(d) {
  if (!d || typeof d !== 'object') return;
  const prevDev = FM.st?.device;
  FM.st = d; FM.stAt = Date.now();
  // a retune can move the job to another radio; follow it with the audio
  if (FMA.st && d.device && prevDev && d.device !== prevDev) { const u = fmAudioURL(); if (u) FMA.play(u, d.device); }
  if (FMA.st && d.active === false) FMA.stop();
}

// ---------- the screen ----------
function fmBuild() {
  const host = $('fm-main'); if (!host) return;
  const e = FM.el;
  e.status = h('span', { class: 'fm-stat' });
  e.radio = h('select', { class: 'fm-in fm-radio', 'aria-label': 'Radio', onchange: (ev) => { FM.dev = ev.target.value; fmSet('sn_fm_dev', FM.dev); if (FM.st?.active) fmTune(fmShownKhz()); } });
  e.go = h('button', { class: 'btn primary fm-go', type: 'button', onclick: () => FM.st?.active ? fmStop() : fmTune(fmShownKhz()) }, 'Start');
  e.note = h('div', { class: 'fm-note small muted', role: 'status' });
  e.freq = h('button', { class: 'fm-freq', type: 'button', title: 'Type a frequency', onclick: () => fmTypeFreq() }, h('span', { class: 'fm-mhz' }), h('small', {}, 'MHz'));
  e.freqIn = h('input', { class: 'fm-in fm-freqin', inputmode: 'decimal', autocomplete: 'off', 'aria-label': 'Frequency in MHz', hidden: true,
    onkeydown: (ev) => { if (ev.key === 'Enter') { ev.preventDefault(); fmTypeDone(true); } if (ev.key === 'Escape') fmTypeDone(false); }, onblur: () => fmTypeDone(true) });
  e.id = h('div', { class: 'fm-id clickable', title: 'RDS details', onclick: () => openDetail('fmrds') });
  e.strip = h('div', { class: 'fm-strip' });
  e.dialHost = h('div', { class: 'fm-dialhost' });
  e.seekL = h('button', { class: 'btn fm-k', type: 'button', onclick: () => fmSeek(-1) }, ...fmIcon(FM_IC.seekL, 'Seek'));
  e.seekR = h('button', { class: 'btn fm-k', type: 'button', onclick: () => fmSeek(1) }, ...fmIcon(FM_IC.seekR, 'Seek'));
  e.fineB = h('button', { class: 'btn fm-k fm-fine', type: 'button', 'aria-pressed': String(FM.fine), title: 'Step 100 kHz instead of the US 200 kHz grid', onclick: () => { FM.fine = !FM.fine; fmSet('sn_fm_fine', FM.fine ? '1' : '0'); FM.dial.fine = FM.fine; fmPaintTuner(); } }, 'Fine');
  const stepB = (dir) => h('button', { class: 'btn fm-k', type: 'button', 'aria-label': dir > 0 ? 'Step up' : 'Step down', onclick: () => fmTune(fmShownKhz() + dir * (FM.fine ? 100 : 200)) }, fmIcon(dir > 0 ? FM_IC.plus : FM_IC.minus));
  e.seekNote = h('div', { class: 'small muted fm-seeknote' });
  e.presets = h('div', { class: 'fm-presets', role: 'group', 'aria-label': 'Presets' });
  e.tabs = h('div', { class: 'seg fm-tabs', role: 'tablist', 'aria-label': 'FM panels' },
    ...FM_TABS.map(([k, t]) => h('button', { type: 'button', role: 'tab', 'data-p': k, onclick: () => fmShowTab(k) }, t)));
  e.panes = {};
  for (const [k] of FM_TABS) e.panes[k] = h('div', { class: 'fm-pane', 'data-p': k, role: 'tabpanel', hidden: true });
  host.replaceChildren(
    h('div', { class: 'card fm-tuner' },
      h('div', { class: 'row between' }, h('h2', {}, 'FM tuner ', e.status), h('div', { class: 'row gap fm-tr' }, e.radio, e.go)),
      e.note,
      h('div', { class: 'fm-read' }, h('div', { class: 'fm-freqw' }, e.freq, e.freqIn), e.id),
      e.strip, e.dialHost,
      h('div', { class: 'fm-ctl' }, e.seekL, stepB(-1), e.fineB, stepB(1), e.seekR),
      e.seekNote, e.presets),
    e.tabs, ...Object.values(e.panes));
  FM.dial = new FMDial(e.dialHost, { onChange: (k, final) => fmTune(k, final) });
  FM.dial.fine = FM.fine;
  fmBuildPanes();
  FM.built = true;
}
function fmTypeFreq() {
  const e = FM.el; e.freqIn.value = fmMHz(fmShownKhz()); e.freqIn.hidden = false; e.freq.hidden = true; e.freqIn.focus(); e.freqIn.select();
}
function fmTypeDone(ok) {
  const e = FM.el; if (e.freqIn.hidden) return;
  const v = parseFloat(e.freqIn.value.replace(',', '.'));
  e.freqIn.hidden = true; e.freq.hidden = false;
  if (ok && v >= 87.5 && v <= 108.1) fmTune(Math.round(v * 10) * 100);
  else if (ok && e.freqIn.value.trim()) { FM.el.note.textContent = 'FM here runs 87.9 to 107.9 MHz.'; }
}
function fmShowTab(k) {
  if (!FM_TABS.some(t => t[0] === k)) k = 'now';
  FM.tab = k; fmSet('sn_fm_tab', k);
  for (const b of FM.el.tabs.children) { const on = b.dataset.p === k; b.classList.toggle('on', on); b.setAttribute('aria-selected', String(on)); }
  for (const [p, el] of Object.entries(FM.el.panes)) el.hidden = p !== k;
  fmPaneTimers();
  fmPaintPane(true);
}

// ---------- tuner paint ----------
function fmPaintReadout() {
  const e = FM.el; if (!e.freq) return;
  e.freq.querySelector('.fm-mhz').textContent = fmMHz(fmShownKhz());
}
const FM_STATUS = { listening: ['Listening', 'ok'], starting: ['Starting', 'info'], waiting: ['Waiting for a radio', 'warn'], stopped: ['Stopped', ''], error: ['Error', 'bad'] };
function fmPaintTuner() {
  const e = FM.el, st = FM.st; if (!FM.built) return;
  fmPaintReadout();
  const s = st ? FM_STATUS[st.status] || [st.status || 'unknown', ''] : FM.errs.state ? ['Offline', 'bad'] : ['Connecting', ''];
  e.status.replaceChildren(pill(s[0], s[1]));
  e.go.textContent = st?.active ? 'Stop' : 'Start';
  e.go.classList.toggle('primary', !st?.active);
  e.go.disabled = !st && !!FM.errs.state;
  // radio picker
  const rs = st?.radios || [], sig = JSON.stringify(rs) + FM.dev;
  if (e.radio._sig !== sig) {
    e.radio._sig = sig;
    e.radio.replaceChildren(h('option', { value: '' }, 'Auto: best free radio'),
      ...rs.map(r => h('option', { value: r.device, disabled: !r.usable && r.device !== FM.dev }, `${r.label || r.device}${r.usable ? (r.why ? ' · ' + r.why : '') : ' · unavailable: ' + (r.why || 'busy')}`)));
    if (FM.dev && !rs.some(r => r.device === FM.dev)) e.radio.append(h('option', { value: FM.dev }, FM.dev + ' · not reported'));
    e.radio.value = FM.dev;
  }
  // status words
  const notes = [];
  if (FM.errs.state) notes.push(`The FM service is ${FM.errs.state}.`);
  if (FM.errs.tune) notes.push(`Tuning failed: ${FM.errs.tune}.`);
  if (st?.error) notes.push(st.error);
  if (st?.active && st.device) notes.push(`On ${st.device}${st.since ? ' since ' + fmtTime(st.since) : ''}.`);
  if (st?.ends_at) notes.push(`A satellite pass takes this radio back at ${fmtTime(st.ends_at)} (${until(st.ends_at)}).`);
  const chosen = rs.find(r => r.device === FM.dev);
  if (chosen && !chosen.usable) notes.push(`${chosen.label || chosen.device} can’t be used now: ${chosen.why || 'busy'}.`);
  if (st?.recording) notes.push(`Recording a clip, ${st.recording.seconds_left ?? '?'} s left.`);
  e.note.textContent = notes.join(' ');
  // station id next to the frequency
  const r = st?.active ? st.rds || {} : {}, stn = st?.active ? st.station : null, np = st?.active ? st.now_playing : null;
  e.id.replaceChildren(
    h('div', { class: 'fm-ps' }, r.ps?.trim() || stn?.call || (st?.active ? 'No RDS yet' : '—')),
    h('div', { class: 'small muted ell' }, [r.pi_call || stn?.call, stn ? [stn.city, stn.state].filter(Boolean).join(', ') : null, r.pty_name].filter(Boolean).join(' · ') || (st?.active ? 'station not identified' : 'not listening')),
    np?.title ? h('div', { class: 'small ell fm-np' }, `${np.title}${np.artist ? ' · ' + np.artist : ''}`) : r.rt ? h('div', { class: 'small ell fm-np' }, r.rt) : '');
  // signal strip
  const g = st?.active ? st.signal || {} : {};
  e.strip.replaceChildren(...(st?.active ? [
    g.stereo == null ? fmChip('stereo ?', 'var(--dim)') : fmChip(g.stereo ? 'Stereo' : 'Mono', g.stereo ? 'var(--ok)' : 'var(--muted)'),
    g.snr_db != null ? fmChip(`SNR ${g.snr_db.toFixed(0)} dB`, g.snr_db >= 25 ? 'var(--ok)' : g.snr_db >= 12 ? 'var(--warn)' : 'var(--bad)') : null,
    g.rssi_dbfs != null ? fmChip(`${g.rssi_dbfs.toFixed(0)} dBFS`, 'var(--muted)') : null,
    g.rds_ok_pct != null ? fmChip(`RDS ${g.rds_ok_pct.toFixed(0)}%`, g.rds_ok_pct >= 80 ? 'var(--ok)' : 'var(--warn)') : null,
    st.speech?.class ? fmChip(st.speech.class, 'var(--info)') : null,
    FMA.st ? fmChip('playing here', 'var(--accent)') : null,
  ].filter(Boolean) : []));
  // dial marks: catalogue stations by reach, receivable soft-seek results
  const marks = [];
  for (const c of FM.cat || []) { const k = fmKhz(c); if (k && c.service !== 'AM' && fmReach(c) !== 'unlikely') marks.push({ khz: k, color: FM_REACH[fmReach(c)][1], label: c.call?.replace(/-FM$/, ''), kind: 'cat' }); }
  for (const x of FM.scan?.results || []) if (x.receivable) marks.push({ khz: Math.round(x.freq_hz / 1000), color: 'var(--accent-2)', kind: 'seek' });
  FM.dial.fine = FM.fine; FM.dial.setMarks(marks); FM.dial.set(fmShownKhz());
  e.fineB.setAttribute('aria-pressed', String(FM.fine)); e.fineB.classList.toggle('on', FM.fine);
  const sl = fmSeekList();
  e.seekL.disabled = e.seekR.disabled = !sl.ks.length;
  e.seekNote.textContent = !sl.ks.length ? 'Seek needs a band scan (Scan tab) or catalogue stations in reach.' : sl.src === 'scan' ? `Seek steps through the ${sl.ks.length} stations the last band scan could hear.` : `No band scan yet: seek uses the ${sl.ks.length} catalogue stations predicted to come in.`;
  fmPaintPresets();
}
function fmPaintPresets() {
  const e = FM.el, cur = fmShownKhz(), ps = FM.presets;
  const has = ps?.some(p => Math.round(p.freq_hz / 1000) === cur);
  const kids = [h('button', { class: 'fm-pstar' + (has ? ' on' : ''), type: 'button', disabled: !ps, 'aria-pressed': String(!!has), title: ps ? (has ? 'Remove this frequency from the presets' : 'Save this frequency as a preset') : `Presets: ${FM.errs.presets || 'loading'}`, onclick: () => fmPresetToggle(cur) }, fmIcon(FM_IC.star))];
  if (!ps) kids.push(h('span', { class: 'small muted' }, FM.errs.presets ? `Presets ${FM.errs.presets}.` : 'Loading presets…'));
  for (const [i, p] of (ps || []).entries()) {
    const k = Math.round(p.freq_hz / 1000);
    if (FM.editPresets) kids.push(h('span', { class: 'fm-pchip edit' },
      h('input', { class: 'fm-in fm-plab', value: p.label || '', placeholder: fmMHz(k), 'aria-label': `Label for ${fmMHz(k)}`, maxlength: 16, onchange: (ev) => { ps[i] = { ...p, label: ev.target.value.trim() }; fmPresetSave(ps); } }),
      h('button', { class: 'fm-px', type: 'button', 'aria-label': `Remove ${fmMHz(k)}`, onclick: () => fmPresetSave(ps.filter((_, j) => j !== i)) }, '×')));
    else kids.push(h('button', { class: 'fm-pchip' + (k === cur ? ' on' : ''), type: 'button', onclick: () => fmTune(k) }, h('b', {}, fmMHz(k)), p.label ? h('span', {}, p.label) : ''));
  }
  if (ps?.length) kids.push(h('button', { class: 'linkbtn', type: 'button', onclick: () => { FM.editPresets = !FM.editPresets; fmPaintPresets(); } }, FM.editPresets ? 'done' : 'edit'));
  // near you: what should come in here, best first, after the user's own
  const mine = new Set((ps || []).map(p => Math.round(p.freq_hz / 1000)));
  const near = (FM.cat || []).filter(s => s.service !== 'AM' && ['strong', 'listenable'].includes(fmReach(s)) && !mine.has(fmKhz(s))).sort(fmSort);
  const seen = new Set(), pick = [];
  for (const s of near) { const k = fmKhz(s); if (!seen.has(k)) { seen.add(k); pick.push(s); } if (pick.length >= 6) break; }
  if (pick.length && !FM.editPresets) {
    kids.push(h('span', { class: 'fm-pdiv small muted' }, 'near you'));
    for (const s of pick) kids.push(h('button', { class: 'fm-pchip near' + (fmKhz(s) === cur ? ' on' : ''), type: 'button', style: `--c:${FM_REACH[fmReach(s)][1]}`, title: `${s.call} ${s.city || ''} · ${FM_REACH[fmReach(s)][0]}`, onclick: () => fmTune(fmKhz(s)) }, h('b', {}, fmMHz(fmKhz(s))), h('span', {}, s.call?.replace(/-FM$/, '') || '')));
  }
  e.presets.replaceChildren(...kids);
}
async function fmPresetToggle(k) {
  const ps = FM.presets; if (!ps) return;
  const has = ps.some(p => Math.round(p.freq_hz / 1000) === k);
  const lab = FM.st?.rds?.ps?.trim() || FM.st?.station?.call || '';
  fmPresetSave(has ? ps.filter(p => Math.round(p.freq_hz / 1000) !== k) : [...ps, { freq_hz: k * 1000, label: lab }].sort((a, b) => a.freq_hz - b.freq_hz));
}
async function fmPresetSave(list) {
  const old = FM.presets; FM.presets = list; fmPaintPresets();
  const d = await fmReq('presetsPut', 'presets', fmJSON('PUT', list));
  if (d === null && FM.errs.presetsPut) { FM.presets = old; FM.el.note.textContent = `Couldn’t save the presets: ${FM.errs.presetsPut}.`; }
  else if (Array.isArray(d)) FM.presets = d;
  fmPaintPresets();
}

// ---------- panes ----------
function fmBuildPanes() {
  const P = FM.el.panes, e = FM.el;
  // now
  e.now = h('div', { class: 'card fm-nowc' });
  e.stn = h('div', { class: 'card fm-stnc' });
  e.lr = h('div', { class: 'fm-lr' }, ...['L', 'R'].map(c => h('div', { class: 'fm-lrb' }, h('span', {}, c), h('span', { class: 'fm-bar' }, h('i')), h('b', { class: 'mono' }, '—'))));
  e.wf = h('canvas', { class: 'fm-wf', role: 'img', 'aria-label': 'Audio waterfall: newest at the top, pitch left to right' });
  e.aspec = h('canvas', { class: 'fm-aspec', role: 'img', 'aria-label': 'Audio spectrum now' });
  e.audio = h('div', { class: 'fm-actl' });
  e.amsg = h('div', { class: 'small muted', role: 'status' });
  FM.wf = new FMWaterfall(e.wf, e.aspec);
  P.now.append(h('div', { class: 'fm-grid' }, e.now, e.stn,
    h('div', { class: 'card fm-audc' }, h('h2', {}, 'Audio ', h('span', { class: 'small muted' }, 'stereo, straight from the radio')), e.audio, e.lr,
      h('div', { class: 'fm-wfw' }, e.aspec, e.wf, h('div', { class: 'fm-wfax mono' }, ...['0', '4', '8', '12', '16 kHz'].map(t => h('span', {}, t)))), e.amsg,
      h('p', { class: 'small muted' }, 'The Listen dock goes quiet while this plays, and starting anything in the dock stops this. Leave the FM screen while it plays and the station carries on in the dock in mono.'))));
  // signal: grouped figures, then live RF and MPX waterfalls from the row stream
  e.meter = h('div', { class: 'fm-meter' });
  e.sNote = h('div', { class: 'small muted fm-snote', role: 'status' });
  e.rfLine = h('canvas', { class: 'fm-line', role: 'img', 'aria-label': 'RF spectrum now, 256 kHz either side of the station' });
  e.rfWf = h('canvas', { class: 'fm-rowwf', role: 'img', 'aria-label': 'RF waterfall, newest at the top' });
  e.rfLeg = h('div', { class: 'small muted' });
  e.mpxLine = h('canvas', { class: 'fm-line', role: 'img', 'aria-label': 'MPX spectrum now, 0 to 100 kHz' });
  e.mpxWf = h('canvas', { class: 'fm-rowwf', role: 'img', 'aria-label': 'MPX waterfall, newest at the top' });
  e.mpxLeg = h('div', { class: 'fm-leg' });
  FM.rfFall = new FMRowFall(e.rfWf); FM.mpxFall = new FMRowFall(e.mpxWf);
  P.signal.append(h('div', { class: 'card' }, h('div', { class: 'row between' }, h('h2', {}, 'Signal'), h('a', { href: '#d/fmrds', class: 'h2link', onclick: (ev) => { ev.preventDefault(); openDetail('fmrds'); } }, 'all figures →')), e.meter),
    e.sNote,
    h('div', { class: 'fm-grid' },
      h('div', { class: 'card' }, h('h2', {}, 'RF ', h('span', { class: 'small muted' }, '256 kHz either side; HD Radio rides 130 to 200 kHz out')), h('div', { class: 'fm-wfw' }, e.rfLine, e.rfWf), e.rfLeg),
      h('div', { class: 'card' }, h('h2', {}, 'MPX ', h('span', { class: 'small muted' }, 'what the station puts on the carrier, 0 to 100 kHz')), h('div', { class: 'fm-wfw' }, e.mpxLine, e.mpxWf), e.mpxLeg)));
  FMV.plots.add(() => { if (FMS.last) fmLines(FMS.last); });
  // live: captions, lyrics as heard, the music/talk timeline, settings
  e.liveSet = h('div', { class: 'fm-lset' });
  e.wh = h('div', { class: 'small muted fm-wh', role: 'status' });
  e.tl = h('canvas', { class: 'fm-tl', role: 'img', 'aria-label': 'Timeline of music and talk' });
  e.tlInfo = h('div', { class: 'small muted fm-tlinfo', role: 'status' });
  e.tlLeg = h('div', { class: 'fm-leg' });
  e.tlZoom = h('div', { class: 'seg', role: 'group', 'aria-label': 'Timeline span' }, ...[[600, '10 min'], [1800, '30 min'], [3600, '1 h']].map(([s, t]) => h('button', { type: 'button', 'data-s': s, onclick: () => { FM.tlWin = s; FM.tlPan = Math.min(FM.tlPan, 3600 - s); fmPaintTl(); } }, t)));
  e.caps = h('div', { class: 'fm-caps', 'aria-live': 'polite' });
  e.music = h('div', { class: 'fm-music' });
  P.live.append(h('div', { class: 'card' }, h('div', { class: 'row between' }, h('h2', {}, 'On air ', h('span', { class: 'small muted' }, 'music and talk, last hour')), e.tlZoom), e.tl, e.tlInfo, e.tlLeg),
    h('div', { class: 'fm-grid' },
      h('div', { class: 'card' }, h('h2', {}, 'Live captions'), e.caps),
      h('div', { class: 'card' }, h('h2', {}, 'Music'), e.music),
      h('div', { class: 'card' }, h('h2', {}, 'Transcription'), e.liveSet, e.wh)));
  fmTlDrag(e.tl);
  // stations
  e.q = h('input', { class: 'fm-in fm-q', type: 'search', placeholder: 'call, city, format, licensee…', 'aria-label': 'Search stations', value: FM.filt.q, oninput: (ev) => { FM.filt.q = ev.target.value; clearTimeout(e.q._t); e.q._t = setTimeout(fmLoadList, 300); } });
  e.fReach = h('div', { class: 'fm-chips', role: 'group', 'aria-label': 'Reach' });
  e.fSvc = h('div', { class: 'fm-chips', role: 'group', 'aria-label': 'Service' });
  e.fGenre = h('div', { class: 'fm-chips', role: 'group', 'aria-label': 'Genre' });
  e.fCity = h('select', { class: 'fm-in', 'aria-label': 'City', onchange: (ev) => { FM.filt.city = ev.target.value; fmPaintList(); } });
  e.list = h('div', { class: 'fm-list' });
  e.listMeta = h('div', { class: 'small muted' });
  P.stations.append(h('div', { class: 'card' }, h('div', { class: 'row between' }, h('h2', {}, 'Stations ', h('span', { class: 'small muted', role: 'status' })), e.q),
    e.fReach, e.fSvc, e.fGenre, h('div', { class: 'row gap wrap' }, h('span', { class: 'small muted' }, 'City'), e.fCity), e.list, e.listMeta));
  // songs
  e.idBox = h('div', { class: 'fm-idbox' });
  e.songs = h('div', { class: 'fm-list' });
  e.songSeg = h('div', { class: 'seg', role: 'group', 'aria-label': 'Which songs' },
    h('button', { type: 'button', 'data-l': '0', onclick: () => { FM.liked = false; fmPaintSongs(); } }, 'All'),
    h('button', { type: 'button', 'data-l': '1', onclick: () => { FM.liked = true; fmPaintSongs(); } }, 'Liked'));
  P.songs.append(h('div', { class: 'card' }, h('h2', {}, 'Song ID'), e.idBox),
    h('div', { class: 'card' }, h('div', { class: 'row between' }, h('h2', {}, 'Heard songs'), e.songSeg), e.songs));
  // scan
  e.scanBox = h('div', { class: 'fm-scanbox' });
  e.scanList = h('div', { class: 'fm-list' });
  P.scan.append(h('div', { class: 'card' }, h('h2', {}, 'Band scan ', h('span', { class: 'small muted' }, 'soft seek, one channel at a time')), e.scanBox, e.scanList));
  // clips
  e.recBox = h('div', { class: 'fm-recbox' });
  e.clips = h('div', { class: 'fm-list' });
  P.clips.append(h('div', { class: 'card' }, h('h2', {}, 'Record a clip'), e.recBox), h('div', { class: 'card' }, h('h2', {}, 'Clips'), e.clips));
  // talk
  e.talkK = h('div', { class: 'fm-chips', role: 'group', 'aria-label': 'Kind' });
  e.talk = h('div', { class: 'fm-list' });
  P.talk.append(h('div', { class: 'card' }, h('h2', {}, 'Talk ', h('span', { class: 'small muted' }, 'what was said between the songs, transcribed here')), e.talkK, e.talk));
}
function fmPaintPane(first) {
  switch (FM.tab) {
    case 'now': fmPaintNow(); fmPaintStation(); fmPaintAudio(); break;
    case 'live': fmPaintLive(); break;
    case 'signal': fmPaintMeter(); fmStreamNote(); if (first) fmMpxLegend(); break;
    case 'stations': if (first) fmLoadList(); else fmPaintList(); break;
    case 'songs': if (first) fmLoadSongs(); fmPaintId(); break;
    case 'scan': fmPaintScan(); break;
    case 'clips': if (first) fmLoadClips(); fmPaintRec(); break;
    case 'talk': if (first) fmLoadTalk(); break;
  }
}
// pane timers: only the visible pane polls; the row stream is open only
// while the Signal panel is up and the page is visible
function fmStreamOff() { FM.unsubS?.(); FM.unsubS = null; }
function fmStreamOn() { if (!FM.unsubS && VIEWS.fm?.on && FM.tab === 'signal' && !document.hidden) { FM.rfFall.clear(); FM.mpxFall.clear(); FM.unsubS = FMS.sub(fmOnRow); } }
document.addEventListener('visibilitychange', () => { if (document.hidden) fmStreamOff(); else fmStreamOn(); });
function fmPaneTimers() {
  FM.ptimers.forEach(clearInterval); FM.ptimers = [];
  fmStreamOff();
  if (!VIEWS.fm?.on) return;
  const every = (fn, ms) => FM.ptimers.push(setInterval(() => { if (!document.hidden) fn(); }, ms));
  if (FM.tab === 'signal') { fmStreamOn(); fmLoadMpx(); every(fmLoadMpx, 5000); every(fmStreamNote, 1000); }
  if (FM.tab === 'talk') every(fmLoadTalk, 15000);
  if (FM.tab === 'clips') every(fmLoadClips, 20000);
  if (FM.tab === 'songs') every(fmLoadSongs, 20000);
}

// ---------- now playing ----------
function fmPaintNow() {
  const el = FM.el.now, st = FM.st; if (!el) return;
  const head = h('h2', {}, 'Now playing', h('a', { href: '#d/fmrds', class: 'h2link', onclick: (ev) => { ev.preventDefault(); openDetail('fmrds'); } }, 'RDS details →'));
  if (!st) { el.replaceChildren(head, fmNo('state', 'The FM service')); return; }
  if (!st.active) { el.replaceChildren(head, h('div', { class: 'empty' }, 'Not listening. Pick a station on the dial or a preset and press Start.')); return; }
  const r = st.rds || {}, np = st.now_playing, rp = r.rt_plus || {};
  const chips = [r.pty_name ? fmChip(r.pty_name, 'var(--info)', `PTY ${r.pty}`) : null, r.tp ? fmChip('Traffic programme', 'var(--c-yellow)') : null, r.ta ? fmChip('Traffic announcement now', 'var(--bad)') : null,
    r.ms ? fmChip(r.ms, 'var(--muted)', 'RDS music/speech flag') : null, st.speech?.class ? fmChip(`sounds like ${st.speech.class}${st.speech.music_prob != null ? ' ' + Math.round(st.speech.music_prob * 100) + '% music' : ''}`, 'var(--accent-2)') : null].filter(Boolean);
  let ct = null;
  if (r.ct) { const off = (new Date(r.ct) - Date.now()) / 1000; ct = `${fmtTime(r.ct)} (station clock ${Math.abs(off) < 90 ? 'agrees with this one' : `${Math.round(Math.abs(off) / 60)} min ${off > 0 ? 'ahead' : 'behind'}`})`; }
  const af = (r.af || []).filter(Boolean);
  el.replaceChildren(head,
    h('div', { class: 'fm-ps big' }, r.ps?.trim() || 'No RDS name yet'),
    np?.title ? h('div', { class: 'fm-song' }, h('b', {}, np.title), np.artist ? h('span', {}, ' · ' + np.artist) : '', h('div', { class: 'small muted' }, `from ${FM_SRC[np.source] || np.source || 'unknown'}${np.at ? ' · ' + ago(np.at) : ''}`)) :
      rp.title ? h('div', { class: 'fm-song' }, h('b', {}, rp.title), rp.artist ? h('span', {}, ' · ' + rp.artist) : '', h('div', { class: 'small muted' }, 'from RadioText+')) : '',
    r.rt ? h('div', { class: 'fm-rt' }, r.rt) : h('div', { class: 'small muted' }, Object.keys(r).length ? 'No RadioText.' : 'No RDS decoded yet. A weak signal often carries audio without RDS.'),
    chips.length ? h('div', { class: 'chips fm-cr' }, ...chips) : '',
    kv([
      ['PI', r.pi ? h('span', { class: 'mono' }, r.pi + (r.pi_call ? ` · ${r.pi_call}` : '')) : null],
      ['Clock (CT)', ct],
      ['Name (PTYN)', r.ptyn || null],
      ['Album', rp.album || null],
      ['Alternatives', af.length ? h('span', { class: 'chips' }, ...af.map(f => h('button', { class: 'chip fm-af', type: 'button', title: 'Tune here', onclick: () => fmTune(Math.round(f / 1000)) }, fmF(f)))) : null],
    ]));
}
function fmStationCard(s, { tune = false } = {}) {
  const g = fmGenre(s.genre || s.format), r = s.reach || {}, rb = s.radio_browser, w = fmWiki(s.format_source);
  return [
    h('div', { class: 'fm-sthead clickable', onclick: () => openDetail('fmstation', s.call, fmKhz(s) || '') },
      fmBadge(s, 56),
      h('div', { class: 'fm-stt' }, h('div', { class: 'fm-call' }, s.call || '—', ' ', h('span', { class: 'mono small muted' }, fmKhz(s) ? fmMHz(fmKhz(s)) + ' MHz' : '')),
        h('div', { class: 'small muted' }, [s.city, s.state].filter(Boolean).join(', ') || 'city unknown'),
        h('div', { class: 'chips' }, fmReachChip(s), fmChip(g.label, g.color), s.service ? fmChip(FM_SVC[s.service] || s.service, 'var(--muted)') : null)),
      tune ? h('button', { class: 'btn', type: 'button', onclick: (ev) => { ev.stopPropagation(); fmTune(fmKhz(s)); } }, 'Tune') : ''),
    kv([
      ['Licensee', s.licensee || null],
      ['Format', s.format ? h('span', {}, s.format, ' ', w ? h('a', { class: 'small', href: w, target: '_blank', rel: 'noopener' }, 'format: Wikipedia, CC BY-SA') : h('span', { class: 'small muted' }, '(format: Wikipedia, CC BY-SA)')) : null],
      ['Power', s.erp_kw != null ? `${s.erp_kw} kW ERP${s.haat_m != null ? ` · ${Math.round(s.haat_m)} m above average terrain` : ''}` : s.haat_m != null ? `${Math.round(s.haat_m)} m HAAT` : null],
      ['Where', s.distance_km != null ? `${s.distance_km.toFixed(1)} km${s.bearing_deg != null ? ` · ${Math.round(s.bearing_deg)}° ${compass(s.bearing_deg)}` : ''}` : null],
      ['Reach', r.verdict ? `${FM_REACH[fmReach(s)][0]}${r.predicted_dbuv != null ? ` · predicted ${r.predicted_dbuv.toFixed(0)} dBµV` : ''}` : 'no prediction'],
      ['Path', fmTerrain(r)],
      ['Heard', s.heard ? `${s.heard.snr_db != null ? s.heard.snr_db.toFixed(0) + ' dB SNR' : ''}${s.heard.pi_ok ? ' · PI matched' : ''}${s.heard.at ? ' · ' + ago(s.heard.at) : ''}` : null],
      ['Online', rb && (rb.homepage || rb.stream_url) ? h('span', { class: 'chips' }, rb.homepage ? h('a', { href: rb.homepage, target: '_blank', rel: 'noopener' }, 'homepage') : '', ' ', rb.stream_url ? h('a', { href: rb.stream_url, target: '_blank', rel: 'noopener' }, 'internet stream') : '', h('span', { class: 'small muted' }, ' (needs the internet; Radio Browser)')) : null],
    ]),
  ];
}
function fmPaintStation() {
  const el = FM.el.stn, st = FM.st; if (!el) return;
  const head = h('h2', {}, 'Station');
  const s = st?.active ? st.station : null;
  const key = s ? JSON.stringify(s) : 'none:' + (st?.rds?.pi_call || '') + (st?.active ? 1 : 0);
  if (el._key === key) return;
  el._key = key;
  if (!s) {
    el.replaceChildren(head, h('div', { class: 'empty' }, !st?.active ? 'Tune a station to see who it is.' : st.rds?.pi_call ? `RDS says ${st.rds.pi_call}, but the offline catalogue has no entry for it here.` : 'Not identified yet. The catalogue match needs RDS or a known frequency in reach.'));
    return;
  }
  head.append(h('a', { href: '#', class: 'h2link', onclick: (ev) => { ev.preventDefault(); openDetail('fmstation', s.call, fmKhz(s) || ''); } }, 'details →'));
  el.replaceChildren(head, ...fmStationCard(s));
}
function fmPaintAudio() {
  const e = FM.el; if (!e.audio) return;
  const url = fmAudioURL(), on = FMA.playing();
  const play = h('button', { class: 'btn primary fm-play', type: 'button', disabled: !on && (!url || !FM.st?.active), onclick: () => on ? FMA.stop() : FMA.play(url, FM.st.device) }, ...fmIcon(on ? FM_IC.stop : FM_IC.play, on ? 'Stop' : 'Play here'));
  const mute = h('button', { class: 'btn fm-k', type: 'button', 'aria-pressed': String(FMA.muted), 'aria-label': FMA.muted ? 'Unmute' : 'Mute', onclick: () => FMA.setMute(!FMA.muted) }, fmIcon(FMA.muted ? FM_IC.mute : FM_IC.vol));
  const vol = h('input', { class: 'fm-vol', type: 'range', min: 0, max: 1.5, step: 0.05, value: FMA.vol, 'aria-label': 'Volume', oninput: (ev) => FMA.setVol(+ev.target.value) });
  const dock = h('button', { class: 'linkbtn', type: 'button', disabled: !FM.st?.device, onclick: () => { const d = FM.st?.device; if (!d) return; FMA.stop(); AUDIO.start(d); AUDIO.setOpen(true); } }, 'listen in the dock instead');
  e.audio.replaceChildren(play, mute, vol, dock);
  e.amsg.textContent = FMA.msg || (!FM.st?.active ? 'Start a listen first.' : !url ? 'The node hasn’t said where its FM audio is.' : AUDIO.ctx && AUDIO.blocked() && on ? 'Tap Play again to let the browser start audio.' : '');
  if (!on) for (const b of e.lr.children) { b.querySelector('i').style.width = '0'; b.querySelector('b').textContent = '—'; }
}

// ---------- signal figures ----------
// fmBar: a labelled bar with its value; key turns on a peak-hold mark that
// jumps up at once and bleeds down ~5% of the scale a second
function fmBar(key, label, v, lo, hi, unit, dig, hint) {
  const ok = v != null && Number.isFinite(+v);
  const f = ok ? Math.max(0, Math.min(1, (v - lo) / (hi - lo))) : 0;
  const now = Date.now(), p = FM.peak[key] || { f: 0, t: now };
  const decayed = Math.max(0, p.f - (now - p.t) / 1000 * 0.05);
  const pk = ok ? Math.max(f, decayed) : 0; if (key) FM.peak[key] = { f: pk, t: now };
  return h('div', { class: 'fm-mrow' + (ok ? '' : ' unk') },
    h('span', { class: 'fm-ml' }, label),
    h('span', { class: 'fm-bar big' }, h('i', { style: `width:${(f * 100).toFixed(1)}%` }), ok && key ? h('u', { style: `left:${(pk * 100).toFixed(1)}%` }) : ''),
    h('b', { class: 'mono' }, ok ? (+v).toFixed(dig) + unit : '—'),
    hint ? h('span', { class: 'fm-mh small muted' }, hint) : '');
}
// a figure without a bar
function fmFig(label, value, hint) {
  return h('div', { class: 'fm-mrow fm-fig' + (value == null ? ' unk' : '') }, h('span', { class: 'fm-ml' }, label), h('b', { class: 'mono' }, value ?? '—'), hint ? h('span', { class: 'fm-mh small muted' }, hint) : '');
}
// audio channel: RMS bar with the peak marked
function fmLvl(label, rms, peak) {
  const ok = rms != null, X = (v) => Math.max(0, Math.min(100, (v + 60) / 60 * 100));
  return h('div', { class: 'fm-mrow' + (ok ? '' : ' unk') }, h('span', { class: 'fm-ml' }, label),
    h('span', { class: 'fm-bar big' }, h('i', { style: `width:${ok ? X(rms) : 0}%` }), peak != null ? h('u', { style: `left:${X(peak)}%` }) : ''),
    h('b', { class: 'mono' }, ok ? `${rms.toFixed(0)}${peak != null ? ' / ' + peak.toFixed(0) : ''}` : '—'));
}
const fmGrp = (title, ...rows) => h('section', { class: 'fm-sg' }, h('h3', {}, title), ...rows.filter(Boolean));
function fmPaintMeter() {
  const el = FM.el.meter, st = FM.st; if (!el) return;
  if (!st) { el.replaceChildren(fmNo('state', 'The FM service')); return; }
  if (!st.active || st.status !== 'listening') { el.replaceChildren(h('div', { class: 'empty' }, st.active ? `Not receiving yet (${st.status}${st.error ? ': ' + st.error : ''}).` : 'Not listening, so there is nothing to measure.')); return; }
  const g = st.signal || {}, rf = g.rf || {}, hk = g.housekeeping || {}, r = st.rds || {};
  const mp = g.multipath, mpw = mp == null ? null : mp < 0.15 ? 'clean' : mp < 0.4 ? 'some reflections' : 'heavy reflections';
  const adj = rf.adjacent || {};
  const adjRow = (k, lab) => { const a = adj[k]; if (!a) return null; if (a.in_view === false) return fmFig(lab, 'outside the capture'); return fmFig(lab, [fmNum(a.dbc, 0, ' dBc'), fmNum(a.snr_db, 0, ' dB over floor')].filter(Boolean).join(' · ') || null); };
  const blend = g.blend == null ? null : g.blend <= 1 ? Math.round(g.blend * 100) + '%' : String(g.blend);
  const gain = g.gain == null ? null : g.gain === 'auto' ? 'auto (AGC)' : Number.isFinite(+g.gain) ? (g.gain / 10).toFixed(1) + ' dB' : String(g.gain);
  const rate = hk.rate_sps ? `${(hk.rate_sps / 1000).toFixed(1)}${hk.nominal_sps ? ' of ' + (hk.nominal_sps / 1000).toFixed(1) : ''} kS/s` : null;
  el.replaceChildren(h('div', { class: 'fm-sgs' },
    fmGrp('RF',
      fmBar('rssi', 'Level', g.rssi_dbfs, -90, 0, ' dBFS', 1, 'carrier strength at the radio'),
      fmBar('snr', 'RF SNR', g.snr_db, 0, 50, ' dB', 1, 'channel over the noise floor'),
      fmFig('CNR', fmNum(rf.cnr_db, 1, ' dB')),
      fmFig('Bandwidth', fmNum(rf.obw_khz, 0, ' kHz'), '99% of the power'),
      fmFig('Offset', g.offset_hz == null ? null : `${g.offset_hz > 0 ? '+' : ''}${Math.round(g.offset_hz)} Hz${g.offset_ppm != null ? ` · ${g.offset_ppm.toFixed(2)} ppm` : ''}`, 'tuning error, mostly the dongle’s crystal'),
      adjRow('-400k', '-400 kHz'), adjRow('-200k', '-200 kHz'), adjRow('+200k', '+200 kHz'), adjRow('+400k', '+400 kHz'),
      rf.adjacent_note ? h('p', { class: 'small muted fm-sgn' }, rf.adjacent_note) : ''),
    fmGrp('Demodulator',
      fmBar('', 'Audio SNR', g.audio_snr_db, 0, 60, ' dB', 1, g.audio_snr_db == null ? 'not estimated yet' : 'estimate: L+R over the MPX floor'),
      fmBar('', 'Deviation', g.deviation_khz, 0, 100, ' kHz', 1, `peak${g.deviation_rms_khz != null ? `, RMS ${g.deviation_rms_khz.toFixed(1)} kHz` : ''}; 75 kHz is full modulation${g.deviation_khz > 80 ? ' (over)' : ''}`),
      fmBar('', 'Multipath', mp == null ? null : mp * 100, 0, 100, '%', 0, mpw)),
    fmGrp('Stereo',
      fmFig('Mode', g.stereo == null ? null : g.stereo ? 'stereo' : 'mono'),
      fmFig('Pilot', g.pilot_pct == null && g.pilot_db == null ? null : [fmNum(g.pilot_pct, 1, '%'), fmNum(g.pilot_db, 1, ' dB')].filter(Boolean).join(' · '), 'of deviation; 8–10% is normal'),
      fmFig('Blend', blend, 'how much stereo the receiver keeps'),
      fmFig('Content', fmNum(g.stereo_content_db, 1, ' dB'), g.stereo === false ? 'none in mono' : 'L-R against L+R power'),
      h('p', { class: 'small muted fm-sgn' }, 'True separation needs a test tone from the station, so it isn’t measured here. Stereo content says how different left and right are in what is playing.')),
    fmGrp('RDS',
      fmFig('PI', r.pi ? `${r.pi}${r.pi_call ? ' · ' + r.pi_call : ''}` : null),
      fmFig('PS', r.ps?.trim() || null), fmFig('PTY', r.pty != null ? `${r.pty}${r.pty_name ? ' · ' + r.pty_name : ''}` : null),
      fmBar('rds', 'Blocks OK', g.rds_ok_pct ?? r.ok_pct, 0, 100, '%', 0),
      fmFig('Error rate', fmNum(g.rds_bler_pct, 1, '%'), g.rds_bler_pct == null ? 'no blocks yet' : 'blocks failing their checkword'),
      fmFig('Sync', (g.rds_sync ?? r.synced) == null ? null : (g.rds_sync ?? r.synced) ? 'locked' : 'searching')),
    fmGrp('Audio',
      fmLvl('Left', g.audio_l_dbfs, g.audio_l_peak_dbfs), fmLvl('Right', g.audio_r_dbfs, g.audio_r_peak_dbfs),
      h('p', { class: 'small muted fm-sgn' }, 'RMS / peak in dBFS, from the decoder.')),
    fmGrp('Receiver',
      fmFig('Gain', gain), fmFig('ADC clipping', fmNum(g.adc_clip_pct, 2, '%'), g.adc_clip_pct > 0.5 ? 'too hot: lower the gain' : null),
      fmFig('Sample rate', rate), fmFig('Dropped', fmNum(hk.drop_pct, 2, '%')), fmFig('Decode CPU', fmNum(hk.decode_cpu_pct, 0, '%')))));
}

// ---------- RF and MPX from the row stream ----------
const FM_MPX_REG = [
  { a: 30, b: 15000, label: 'L+R', color: 'var(--chart-1)' }, { a: 18500, b: 19500, label: 'pilot', color: 'var(--chart-2)' },
  { a: 23000, b: 53000, label: 'L-R stereo', color: 'var(--chart-3)' }, { a: 54600, b: 59400, label: 'RDS', color: 'var(--chart-4)' },
  { a: 64000, b: 70000, label: 'SCA 67', color: 'var(--chart-5)' }, { a: 89000, b: 95000, label: 'SCA 92', color: 'var(--chart-6)' },
];
const FM_RF_REG = [{ a: -200000, b: -130000, label: 'HD', color: 'var(--chart-5)' }, { a: -100000, b: 100000, label: 'analog FM', color: 'var(--chart-1)' }, { a: 130000, b: 200000, label: 'HD', color: 'var(--chart-5)' }];
let fmRowN = 0;
function fmOnRow(m) {
  if (!m) { fmStreamNote(); return; }
  if (m.rf) FM.rfFall.push(m.rf, m.rf_lo, m.rf_hi);
  if (m.mpx) FM.mpxFall.push(m.mpx, m.mpx_lo, m.mpx_hi);
  const every = typeof GFX !== 'undefined' && !GFX.motion ? 8 : 3; // the trace above, ~7 fps (2.5 with reduced motion)
  if (fmRowN++ % every === 0) fmLines(m);
}
function fmLines(m) {
  const e = FM.el;
  if (m.rf) fmPlot(e.rfLine, { db: fmRowDb(m.rf, m.rf_lo, m.rf_hi), x0: -256000, x1: 256000, xTicks: 4, range: [m.rf_lo, m.rf_hi], regions: FM_RF_REG,
    xFmt: (x) => (x > 0 ? '+' : '') + (x / 1000).toFixed(0), marks: [{ x: 0, color: 'var(--accent)' }, { x: -200000, color: 'var(--muted)' }, { x: 200000, color: 'var(--muted)' }, { x: -400000, color: 'var(--muted)' }] });
  if (m.mpx) fmPlot(e.mpxLine, { db: fmRowDb(m.mpx, m.mpx_lo, m.mpx_hi), x0: 0, x1: 100000, xTicks: 5, range: [m.mpx_lo, m.mpx_hi], regions: FM_MPX_REG, xFmt: (x) => (x / 1000).toFixed(0) });
}
function fmStreamNote() {
  const e = FM.el; if (!e.sNote) return;
  const st = FM.st, age = FMS.lastAt ? (Date.now() - FMS.lastAt) / 1000 : null;
  e.sNote.textContent = !st?.active ? 'Not listening: the waterfalls start when a listen does.' :
    FMS.status === 'error' ? `Live rows: ${FMS.err}. Retrying.` :
      FMS.status === 'connecting' ? 'Connecting to the live rows…' :
        age == null || age > 3 ? 'Live rows connected, waiting for the radio to send.' :
          `Live rows: ${FMS.rate ? FMS.rate.toFixed(0) : '…'} a second.${FMS.last?.class ? ' Sounds like ' + FMS.last.class + '.' : ''}`;
  e.rfLeg.textContent = `kHz from ${st?.freq_hz ? fmF(st.freq_hz) + ' MHz' : 'the carrier'}; dashed lines at ±200 and -400 kHz are the neighbouring channels.${FM.mpxD?.marks?.hd == null ? '' : FM.mpxD.marks.hd ? ' Digital sidebands present: this station also broadcasts HD Radio.' : ' No HD Radio sidebands seen.'}`;
}
// the labelled MPX levels, every few seconds
let fmMpxBusy = false;
async function fmLoadMpx() {
  if (fmMpxBusy || !FM.st?.active) { fmMpxLegend(); return; }
  fmMpxBusy = true;
  FM.mpxD = await fmReq('mpx', 'mpx');
  fmMpxBusy = false;
  fmMpxLegend();
}
function fmMpxLegend() {
  const e = FM.el, d = FM.st?.active ? FM.mpxD : null; if (!e.mpxLeg) return;
  if (!d) { e.mpxLeg.replaceChildren(h('span', { class: 'small muted' }, !FM.st?.active ? '' : FM.errs.mpx ? `MPX levels: ${FM.errs.mpx}.` : 'Measuring the MPX levels…')); return; }
  const m = d.marks || {}, row = (lab, v, col) => h('span', { class: 'fm-legi', style: `--c:${col}` }, h('i'), lab, ' ', h('b', { class: 'mono' }, v == null ? 'not seen' : v.toFixed(1) + ' dB'));
  e.mpxLeg.replaceChildren(row('L+R', m.lpr_db, 'var(--chart-1)'), row('pilot', m.pilot_db, 'var(--chart-2)'), row('L-R', m.lr_db, 'var(--chart-3)'), row('RDS', m.rds_db, 'var(--chart-4)'),
    row('SCA 67', m.sca67_db, 'var(--chart-5)'), row('SCA 92', m.sca92_db, 'var(--chart-6)'), row('floor', m.noise_db, 'var(--muted)'));
}

// ---------- live: captions, lyrics as heard, timeline ----------
const FM_TL = {
  music: ['Music', 'var(--c-indigo)'], speech: ['Talk', 'var(--c-green)'], mixed: ['Talk over music', 'var(--cat-visual)'], silence: ['Silence', 'var(--line-2)'],
  talk: ['DJ talk', 'var(--c-green)'], ad: ['Ad', 'var(--c-orange)'], news: ['News', 'var(--c-azure)'], weather: ['Weather', 'var(--c-sky)'], traffic: ['Traffic', 'var(--c-yellow)'],
  station_id: ['Station ID', 'var(--accent)'], song_announce: ['DJ: song', 'var(--c-pink)'], eas: ['Emergency alert', 'var(--bad)'],
};
FM.tl = []; FM.tlWin = +fmGet('sn_fm_tlwin', 600) || 600; FM.tlPan = 0; FM.liveN = 0;
async function fmLoadLive() {
  // other panels: every 5 s is plenty
  if (FM.tab !== 'live' && FM.tab !== 'now' && FM.liveN++ % 5) return;
  const since = FM.tl.length ? FM.tl.at(-1).t - 180 : Math.floor(Date.now() / 1000) - 3600; // re-ask the last 3 min: kinds land late
  const d = await fmReq('live', 'live?since=' + since);
  FM.live = d;
  if (d?.timeline?.length) {
    const by = new Map(FM.tl.map(x => [x.t, x]));
    for (const x of d.timeline) by.set(x.t, x);
    const cut = Date.now() / 1000 - 3600;
    FM.tl = [...by.values()].filter(x => x.t >= cut).sort((a, b) => a.t - b.t);
  }
  if (FM.tab === 'live') fmPaintLive();
}
async function fmLiveSet(patch) {
  const cur = FM.live?.settings || {};
  const next = { captions: !!cur.captions, lyrics: !!cur.lyrics, song_auto: cur.song_auto || 'off', ...patch };
  if (FM.live) FM.live.settings = next;
  fmPaintLiveSet();
  const d = await fmReq('liveSet', 'live/settings', fmJSON('PUT', next));
  if (d && FM.live) FM.live.settings = d;
  else if (!d && FM.live) FM.live.settings = cur;
  fmPaintLiveSet();
}
const fmDot = (t) => /[.!?]$/.test(t.trim()) ? t.trim() : t.trim() + '.';
function fmPaintLive() { fmPaintLiveSet(); fmPaintTl(); fmPaintCaps(); fmPaintMusic(); }
function fmPaintLiveSet() {
  const e = FM.el; if (!e.liveSet) return;
  const L = FM.live, c = FM.cfg, s = L?.settings || {}, off = !L || L.available === false;
  if (!L) { e.liveSet.replaceChildren(fmNo('live', 'Live transcription')); e.wh.textContent = ''; return; }
  const sw = (key, label, hint) => h('label', { class: 'fm-sw' }, h('input', { type: 'checkbox', checked: !!s[key], disabled: off, onchange: (ev) => fmLiveSet({ [key]: ev.target.checked }) }),
    h('span', {}, h('b', {}, label), h('span', { class: 'small muted' }, hint)));
  const rad = (v, label, hint, dis) => h('label', { class: 'fm-sw' }, h('input', { type: 'radio', name: 'fm-sauto', value: v, checked: (s.song_auto || 'off') === v, disabled: off || dis, onchange: () => fmLiveSet({ song_auto: v }) }),
    h('span', {}, h('b', {}, label), hint ? h('span', { class: 'small muted' }, hint) : ''));
  e.liveSet.replaceChildren(
    off && L.available === false ? h('div', { class: 'small', style: 'color:var(--warn)' }, 'Transcription isn’t available on the node right now.') : '',
    sw('captions', 'Live captions (talk)', 'Whisper writes down what is said when the station is talking. The Talk panel only fills while this is on.'),
    sw('lyrics', 'Lyrics as heard (music)', 'Whisper tries to make out the words over the music. Machine-heard and low confidence; nothing is fetched from a lyrics site.'),
    h('fieldset', { class: 'fm-fs' }, h('legend', { class: 'small muted' }, 'Automatic song ID during music'),
      rad('off', 'Off', 'Only when you press What’s playing.'),
      rad('acoustid', 'AcoustID', c && !c.acoustid ? 'Needs an AcoustID key on the hub. None is set, so this does nothing yet.' : 'Open music database; sends a fingerprint.'),
      rad('shazam', 'AcoustID, then Shazam', `Opt-in. ${fmDot(c?.shazam_note || 'Shazam is an unofficial third-party service')}${c && !c.acoustid ? ' With no AcoustID key it goes straight to Shazam.' : ''}`, c && !c.shazam)),
    FM.errs.liveSet ? h('div', { class: 'small', style: 'color:var(--bad)' }, `Couldn’t save: ${FM.errs.liveSet}.`) : '');
  const w = L.whisper || {};
  const q = [w.caption_queue ? `${w.caption_queue} caption${w.caption_queue > 1 ? 's' : ''}` : '', w.lyric_queue ? `${w.lyric_queue} lyric chunk${w.lyric_queue > 1 ? 's' : ''}` : '', w.voice_queue ? `${w.voice_queue} from the voice watch` : ''].filter(Boolean).join(', ');
  e.wh.textContent = `Whisper: ${w.busy === 'caption' ? 'writing a caption' : w.busy === 'lyric' ? 'listening for lyrics' : 'idle'}${q ? ' · waiting: ' + q : ''}${w.last_took_s ? ` · last one took ${w.last_took_s.toFixed(1)} s` : ''}.`;
}
function fmTlKey(x) { return x.k && FM_TL[x.k] ? x.k : x.c; }
function fmPaintTl() {
  const e = FM.el, cv = e.tl; if (!cv || !cv.isConnected || !cv.clientWidth) return;
  for (const b of e.tlZoom.children) b.classList.toggle('on', +b.dataset.s === FM.tlWin);
  const dpr = Math.min(2, devicePixelRatio || 1); fitCanvas(cv, dpr);
  const g = cv.getContext('2d'), W = cv.width, H = cv.height, now = Date.now() / 1000, t1 = now - FM.tlPan, t0 = t1 - FM.tlWin, bh = H - 16 * dpr;
  const X = (t) => (t - t0) / FM.tlWin * W;
  g.clearRect(0, 0, W, H);
  g.fillStyle = fmTok('--panel-2'); g.fillRect(0, 0, W, bh);
  const tl = FM.tl, seen = new Set();
  for (let i = 0; i < tl.length; i++) {
    const a = tl[i], b = Math.min(tl[i + 1]?.t ?? now, a.t + 10);
    if (b < t0 || a.t > t1) continue;
    const key = fmTlKey(a); seen.add(key);
    g.fillStyle = fmCol(FM_TL[key]?.[1] || 'var(--muted)');
    g.fillRect(Math.floor(X(a.t)), 0, Math.max(1, Math.ceil(X(b) - X(a.t))), bh);
  }
  g.fillStyle = fmTok('--muted'); g.font = `${9.5 * dpr}px ${fmTok('--mono', 'monospace')}`; g.textBaseline = 'bottom';
  for (let i = 0; i <= 4; i++) { const t = t0 + FM.tlWin * i / 4; g.textAlign = i === 0 ? 'left' : i === 4 ? 'right' : 'center'; g.fillText(i === 4 && !FM.tlPan ? 'now' : fmtTime(t * 1000), i / 4 * W, H); }
  e.tlLeg.replaceChildren(...[...seen].map(k => h('span', { class: 'fm-legi', style: `--c:${FM_TL[k]?.[1] || 'var(--muted)'}` }, h('i'), FM_TL[k]?.[0] || k)));
  if (!e.tlInfo._hover) e.tlInfo.textContent = !tl.length ? (FM.live ? 'Nothing classified yet. The timeline fills while a listen runs.' : '') : FM.tlPan ? `Showing ${fmtTime(t0 * 1000)} to ${fmtTime(t1 * 1000)}. Drag right for later, or tap the span again to come back to now.` : 'Drag left to look back up to an hour. Tap for what was on.';
}
function fmTlDrag(cv) {
  let x0 = null, p0 = 0, moved = false;
  cv.addEventListener('pointerdown', (ev) => { x0 = ev.clientX; p0 = FM.tlPan; moved = false; cv.setPointerCapture(ev.pointerId); });
  cv.addEventListener('pointermove', (ev) => {
    if (x0 == null) return;
    const dx = ev.clientX - x0; if (Math.abs(dx) > 4) moved = true;
    if (moved) { FM.tlPan = Math.max(0, Math.min(3600 - FM.tlWin, p0 + dx / cv.clientWidth * FM.tlWin)); fmPaintTl(); }
  });
  cv.addEventListener('pointerup', (ev) => {
    if (x0 != null && !moved) {
      const r = cv.getBoundingClientRect(), t = Date.now() / 1000 - FM.tlPan - FM.tlWin + (ev.clientX - r.left) / r.width * FM.tlWin;
      let hit = null; for (const x of FM.tl) { if (x.t <= t) hit = x; else break; }
      const ok = hit && t - hit.t < 12;
      FM.el.tlInfo._hover = true; FM.el.tlInfo.textContent = `${fmtTimeS(t * 1000)}: ${ok ? FM_TL[fmTlKey(hit)]?.[0] || fmTlKey(hit) : 'nothing recorded'}`;
      setTimeout(() => { FM.el.tlInfo._hover = false; }, 4000);
    }
    x0 = null;
  });
  cv.addEventListener('pointercancel', () => { x0 = null; });
  new ResizeObserver(() => fmPaintTl()).observe(cv);
  // tapping the current span again brings the timeline back to now
  FM.el.tlZoom.addEventListener('click', (ev) => { const b = ev.target.closest('button'); if (b && +b.dataset.s === FM.tlWin) { fmSet('sn_fm_tlwin', FM.tlWin); if (FM.tlPan) { FM.tlPan = 0; fmPaintTl(); } } }, true);
}
function fmPaintCaps() {
  const el = FM.el.caps, L = FM.live; if (!el) return;
  if (!L) { el.replaceChildren(fmNo('live', 'Live captions')); el._sig = ''; return; }
  const caps = L.captions || [];
  if (!caps.length) { el._sig = ''; el.replaceChildren(h('div', { class: 'empty' }, !L.settings?.captions ? 'Captions are off. Switch on Live captions below to have Whisper write down what is said.' : L.talking ? 'Talking now; the first caption is on its way.' : 'Nothing said yet while captions were on.')); return; }
  const sig = caps.map(c => c.id + (c.kind || '')).join('|') + (L.talking ? 't' : '');
  if (el._sig === sig) return;
  el._sig = sig;
  const atEnd = el.scrollHeight - el.scrollTop - el.clientHeight < 30;
  const segs = []; for (const c of caps) { const last = segs.at(-1); if (last && last.seg === c.seg) last.cs.push(c); else segs.push({ seg: c.seg, cs: [c] }); }
  el.replaceChildren(...segs.map(s => {
    const kind = s.cs.map(c => c.kind).filter(Boolean).at(-1), k = FM_TL[kind];
    return h('div', { class: 'fm-cap' }, h('div', { class: 'chips' }, k ? fmChip(k[0], k[1]) : h('span', { class: 'small muted' }, 'being read…'), h('span', { class: 'small muted' }, s.cs[0].start ? fmtTimeS(s.cs[0].start) : '')),
      h('p', {}, ...s.cs.flatMap(c => [h('span', { class: c.confidence != null && c.confidence < 0.5 ? 'fm-low' : '', title: c.confidence != null ? `confidence ${Math.round(c.confidence * 100)}%${c.took_s ? `, took ${c.took_s.toFixed(1)} s` : ''}` : null }, c.text), ' '])));
  }), L.talking ? h('div', { class: 'small muted fm-talknow' }, 'talking now…') : '');
  if (atEnd || !el._seen) { el.scrollTop = el.scrollHeight; el._seen = true; }
}
function fmPaintMusic() {
  const el = FM.el.music, L = FM.live, st = FM.st; if (!el) return;
  const np = st?.active ? st.now_playing : null, cl = L?.class;
  const lyr = (L?.lyrics || []).slice();
  const cur = np && lyr.filter(x => x.title && x.title === np.title);
  const show = (cur?.length ? cur : lyr).slice(-8);
  el.replaceChildren(
    np?.title ? h('div', { class: 'fm-song' }, h('b', {}, np.title), np.artist ? ' · ' + np.artist : '', h('div', { class: 'small muted' }, `identified by ${FM_SRC[np.source] || np.source || 'unknown'}${np.at ? ' · ' + ago(np.at) : ''}`)) : h('div', { class: 'small muted' }, st?.active ? 'No song identified right now.' : 'Not listening.'),
    cl?.class ? h('div', { class: 'chips' }, fmChip(`sounds like ${cl.class}`, FM_TL[cl.class]?.[1] || 'var(--muted)'), cl.music_prob != null ? h('span', { class: 'small muted' }, `${Math.round(cl.music_prob * 100)}% music`) : '') : '',
    h('h3', { class: 'fm-h3' }, 'Lyrics as heard'),
    h('p', { class: 'small fm-warnnote' }, 'Machine-heard over the music by Whisper, low confidence. Not from any lyrics source.'),
    !L ? fmNo('live', 'Lyrics as heard') : !L.settings?.lyrics && !show.length ? h('div', { class: 'small muted' }, 'Lyrics as heard is off.') :
      show.length ? h('div', { class: 'fm-lyr' }, ...show.map(x => h('div', {}, h('div', { class: 'small muted' }, [x.title ? `${x.title}${x.artist ? ' · ' + x.artist : ''}` : 'unidentified song', x.start ? fmtTime(x.start) : null, x.confidence != null ? `${Math.round(x.confidence * 100)}% sure` : null].filter(Boolean).join(' · ')),
        h('p', { class: 'fm-low' }, x.text || '…'), x.note ? h('div', { class: 'small muted' }, x.note) : '')))
        : h('div', { class: 'small muted' }, 'Nothing made out yet on this frequency.'));
}

// ---------- catalogue and station list ----------
async function fmLoadCat() {
  const d = await fmReq('cat', 'stations?reach=strong,listenable,fringe&radius_km=150&limit=300');
  if (d) { FM.cat = d.stations || []; FM.sources = d.sources || FM.sources; }
  fmPaintTuner();
}
async function fmLoadList() {
  const f = FM.filt, q = new URLSearchParams({ limit: '200', radius_km: f.q ? '400' : '150' });
  if (f.q.trim()) q.set('q', f.q.trim());
  if (f.svc.length) q.set('service', f.svc.join(','));
  if (f.reach.length) q.set('reach', f.reach.join(','));
  const want = q.toString(); FM.listWant = want;
  const d = await fmReq('list', 'stations?' + want);
  if (FM.listWant !== want) return;
  FM.list = d ? d.stations || [] : null; FM.listCount = d?.count; FM.sources = d?.sources || FM.sources; FM.rx = d?.rx;
  fmPaintList();
}
function fmToggle(arr, v) { const i = arr.indexOf(v); i < 0 ? arr.push(v) : arr.splice(i, 1); }
function fmPaintList() {
  const e = FM.el, f = FM.filt; if (!e.list) return;
  const chipBtn = (on, text, color, fn) => h('button', { class: 'chip fm-fc' + (on ? ' on' : ''), type: 'button', 'aria-pressed': String(on), style: `--c:${color}`, onclick: fn }, text);
  e.fReach.replaceChildren(h('span', { class: 'small muted' }, 'Reach'), ...['strong', 'listenable', 'fringe', 'unlikely', 'unknown'].map(v => chipBtn(f.reach.includes(v), FM_REACH[v][0], FM_REACH[v][1], () => { fmToggle(f.reach, v); fmLoadList(); fmPaintList(); })));
  e.fSvc.replaceChildren(h('span', { class: 'small muted' }, 'Service'), ...Object.entries(FM_SVC).map(([k, t]) => chipBtn(f.svc.includes(k), t, 'var(--muted)', () => { fmToggle(f.svc, k); fmLoadList(); fmPaintList(); })));
  const all = FM.list || [];
  const gs = new Map(); for (const s of all) { const g = fmGenre(s.genre || s.format); gs.set(g.key, g); }
  e.fGenre.replaceChildren(h('span', { class: 'small muted' }, 'Genre'), ...[...gs.values()].sort((a, b) => a.label.localeCompare(b.label)).map(g => chipBtn(f.genre === g.key, g.label, g.color, () => { f.genre = f.genre === g.key ? '' : g.key; fmPaintList(); })));
  const cities = [...new Set(all.map(s => [s.city, s.state].filter(Boolean).join(', ')).filter(Boolean))].sort();
  const csig = cities.join('|');
  if (e.fCity._sig !== csig) { e.fCity._sig = csig; e.fCity.replaceChildren(h('option', { value: '' }, 'any city'), ...cities.map(c => h('option', { value: c }, c))); }
  e.fCity.value = cities.includes(f.city) ? f.city : '';
  const rows = all.filter(s => (!f.genre || fmGenre(s.genre || s.format).key === f.genre) && (!f.city || [s.city, s.state].filter(Boolean).join(', ') === f.city)).sort(fmSort);
  const cnt = e.list.closest('.card')?.querySelector('h2 [role=status]');
  if (cnt) cnt.textContent = FM.list ? `${rows.length} shown${FM.listCount != null ? ` of ${FM.listCount}` : ''}` : '';
  if (!FM.list) { e.list.replaceChildren(fmNo('list', 'The station catalogue')); e.listMeta.textContent = ''; return; }
  const cur = fmShownKhz();
  e.list.replaceChildren(...(rows.length ? rows.map(s => h('div', { class: 'fm-row clickable' + (fmKhz(s) === cur ? ' on' : ''), onclick: () => openDetail('fmstation', s.call, fmKhz(s) || '') },
    fmBadge(s, 36),
    h('div', { class: 'fm-rm' }, h('div', { class: 'ell' }, h('b', { class: 'mono' }, fmKhz(s) ? fmMHz(fmKhz(s)) : '—'), ' ', h('b', {}, s.call || '—'), ' ', h('span', { class: 'small muted' }, [s.city, s.state].filter(Boolean).join(', '))),
      h('div', { class: 'chips' }, fmReachChip(s), fmChip(fmGenre(s.genre || s.format).label, fmGenre(s.genre || s.format).color), s.service && s.service !== 'FM' ? fmChip(FM_SVC[s.service] || s.service, 'var(--muted)') : null, s.heard ? fmChip('heard', 'var(--accent-2)') : null)),
    h('div', { class: 'fm-rr' }, h('span', { class: 'small muted mono' }, s.distance_km != null ? s.distance_km.toFixed(0) + ' km' : ''),
      s.service === 'AM' ? h('span', { class: 'small muted' }, 'AM') : h('button', { class: 'btn', type: 'button', onclick: (ev) => { ev.stopPropagation(); fmTune(fmKhz(s)); } }, 'Tune'))))
    : [h('div', { class: 'empty' }, 'No stations match. Try fewer filters or a wider search.')]));
  e.listMeta.replaceChildren(...(FM.sources || []).map(x => h('div', {}, `${x.name}${x.licence ? ' (' + x.licence + ')' : ''}${x.count != null ? ` · ${x.count.toLocaleString()} records` : ''}${x.fetched ? ' · fetched ' + fmtDT(x.fetched) : ''}`)),
    h('div', {}, 'Formats from Wikipedia, CC BY-SA. Reach is a terrain prediction until the band scan or a listen hears the station.'));
}

// ---------- song ID ----------
async function fmLoadSongs() {
  const [c, d] = await Promise.all([FM.cfg ? FM.cfg : fmReq('cfg', 'songid/config'), fmReq('songs', 'songs?limit=100')]);
  if (c) FM.cfg = c;
  FM.songs = d ? d.songs || [] : null;
  fmPaintId(); fmPaintSongs();
}
async function fmSongId(method) {
  FM.idRes = { phase: 'asking', method }; fmPaintId();
  const d = await fmReq('songid', 'songid', fmJSON('POST', { method }));
  FM.idRes = d || { phase: 'error', message: FM.errs.songid };
  fmPaintId();
  // still listening: ask how it went (GET songid), never POST again
  if (d?.phase === 'listening') {
    for (let i = 0; i < 25 && FM.idRes === d; i++) {
      await new Promise(r => setTimeout(r, 2000));
      const r = await fmReq('songidGet', 'songid');
      if (!r || FM.idRes !== d) continue;
      if (r.phase !== 'listening') { FM.idRes = r; fmPaintId(); if (r.phase === 'found') fmLoadSongs(); return; }
    }
    if (FM.idRes === d) { FM.idRes = { phase: 'not_found', method, message: 'No answer came back within a minute.' }; fmPaintId(); }
  } else if (d?.phase === 'found') fmLoadSongs();
}
function fmPaintId() {
  const el = FM.el.idBox; if (!el) return;
  const c = FM.cfg, r = FM.idRes, busy = r && ['asking', 'listening'].includes(r.phase), live = FM.st?.active;
  const auto = h('button', { class: 'btn primary', type: 'button', disabled: busy || !live, onclick: () => fmSongId('auto') }, 'What’s playing');
  const shz = h('button', { class: 'btn fm-shazam', type: 'button', disabled: busy || !live || !c?.shazam, onclick: () => fmSongId('shazam') }, 'Ask Shazam');
  const how = !c ? `Song ID settings: ${FM.errs.cfg || 'loading'}.` : `Checks RDS first${c.acoustid ? ', then AcoustID' : '; AcoustID isn’t set up on this hub'}.`;
  let res = '';
  if (r) {
    const m = r.match;
    res = r.phase === 'found' && m ? h('div', { class: 'fm-idres ok' }, h('b', {}, m.title || 'untitled'), m.artist ? ' · ' + m.artist : '', m.album ? h('span', { class: 'small muted' }, ' · ' + m.album) : '',
      h('div', { class: 'small muted' }, `from ${FM_SRC[m.source] || m.source || r.method}`, m.url ? [' · ', h('a', { href: m.url, target: '_blank', rel: 'noopener' }, 'link')] : ''))
      : h('div', { class: 'fm-idres' + (r.phase === 'error' ? ' bad' : '') }, { asking: 'Asking…', listening: 'Listening to the station…', not_found: 'No match.', unavailable: 'That method isn’t available.', error: 'Song ID failed.' }[r.phase] || r.phase, r.message ? h('div', { class: 'small muted' }, r.message) : '');
  }
  el.replaceChildren(h('div', { class: 'row gap wrap' }, auto, h('span', { class: 'small muted' }, how)),
    h('div', { class: 'fm-shz' }, shz, h('span', { class: 'small muted' }, c?.shazam_note || (c && !c.shazam ? 'Shazam isn’t enabled on this hub.' : 'Shazam is an unofficial third-party service. It is only asked when you press this button.'))),
    !live ? h('div', { class: 'small muted' }, 'Start a listen to identify a song.') : '', res);
}
function fmPaintSongs() {
  const e = FM.el; if (!e.songs) return;
  for (const b of e.songSeg.children) b.classList.toggle('on', (b.dataset.l === '1') === FM.liked);
  if (!FM.songs) { e.songs.replaceChildren(fmNo('songs', 'Song history')); return; }
  const rows = FM.songs.filter(s => !FM.liked || s.liked);
  e.songs.replaceChildren(...(rows.length ? rows.map(s => fmSongRow(s)) : [h('div', { class: 'empty' }, FM.liked ? 'No liked songs yet.' : 'No songs identified yet.')]));
}
function fmSongRow(s, { station = true } = {}) {
  return h('div', { class: 'fm-row fm-song clickable', onclick: () => openDetail('fmsong', s.id) },
    h('div', { class: 'fm-rm' }, h('div', { class: 'ell' }, h('b', {}, s.title || 'untitled'), s.artist ? ' · ' + s.artist : ''),
      h('div', { class: 'small muted ell' }, [s.at ? fmtDT(s.at) : null, station && s.call ? s.call : null, s.freq_hz ? fmF(s.freq_hz) + ' MHz' : null, s.source ? 'from ' + (FM_SRC[s.source] || s.source) : null].filter(Boolean).join(' · '))),
    fmLikeBtn(s));
}
function fmLikeBtn(s) {
  return h('button', { class: 'fm-like' + (s.liked ? ' on' : ''), type: 'button', 'aria-pressed': String(!!s.liked), 'aria-label': s.liked ? 'Unlike' : 'Like', title: s.liked ? 'Liked' : 'Like this song',
    onclick: async (ev) => {
      ev.stopPropagation();
      const was = !!s.liked; s.liked = !was; ev.currentTarget.classList.toggle('on', s.liked); ev.currentTarget.setAttribute('aria-pressed', String(s.liked));
      const r = await fmReq('like', `songs/${encodeURIComponent(s.id)}/like`, fmJSON('PUT', { liked: s.liked }));
      if (r === null && FM.errs.like) { s.liked = was; alert(`Couldn’t save the like: ${FM.errs.like}.`); }
      fmPaintSongs();
    } }, fmIcon(FM_IC.heart));
}

// ---------- band scan ----------
async function fmLoadScan() {
  const d = await fmReq('scan', 'scan');
  if (d) FM.scan = d;
  fmPaintScan(); fmPaintTuner();
  clearTimeout(FM.scanT);
  if (d?.status === 'running' && VIEWS.fm?.on) FM.scanT = setTimeout(fmLoadScan, 1000);
}
async function fmStartScan() {
  const d = await fmReq('scanPost', 'scan', fmJSON('POST', { device: FM.dev || '' }));
  if (d) FM.scan = d;
  fmPaintScan();
  if (d) { clearTimeout(FM.scanT); FM.scanT = setTimeout(fmLoadScan, 800); }
}
function fmPaintScan() {
  const e = FM.el; if (!e.scanBox) return;
  const s = FM.scan, run = s?.status === 'running', p = Math.max(0, Math.min(1, s?.progress || 0));
  const words = !s ? (FM.errs.scan ? `Band scan ${FM.errs.scan}.` : 'Loading…') : run ? `Scanning${s.device ? ' on ' + s.device : ''}… ${Math.round(p * 100)}%` :
    s.status === 'done' ? `Last scan ${s.finished ? ago(s.finished) : 'finished'}${s.device ? ' on ' + s.device : ''}: ${(s.results || []).filter(r => r.receivable).length} receivable of ${(s.results || []).length} channels.` :
      s.status === 'error' ? 'The last scan failed.' : 'No scan yet.';
  e.scanBox.replaceChildren(
    h('div', { class: 'row gap wrap' },
      h('button', { class: 'btn primary', type: 'button', disabled: run || (!s && !!FM.errs.scan), onclick: fmStartScan }, run ? 'Scanning…' : 'Scan band'),
      h('label', { class: 'small fm-tog' }, h('input', { type: 'checkbox', checked: FM.recvOnly, onchange: (ev) => { FM.recvOnly = ev.target.checked; fmSet('sn_fm_recv', FM.recvOnly ? '1' : '0'); fmPaintScan(); } }), 'receivable only')),
    h('div', { class: 'fm-prog' + (run ? ' run' : ''), role: 'progressbar', 'aria-valuemin': 0, 'aria-valuemax': 100, 'aria-valuenow': Math.round(p * 100) }, h('i', { style: `width:${run || s?.status === 'done' ? p * 100 : 0}%` })),
    h('div', { class: 'small muted', role: 'status' }, words, FM.errs.scanPost ? ` Couldn’t start: ${FM.errs.scanPost}.` : ''),
    h('p', { class: 'small muted' }, 'The scan tunes every channel from 87.9 to 107.9 MHz in turn and listens for a moment. While it runs the radio isn’t playing a station.'));
  const rs = (s?.results || []).filter(r => !FM.recvOnly || r.receivable).sort((a, b) => a.freq_hz - b.freq_hz);
  e.scanList.replaceChildren(...(rs.length ? rs.map(r => h('div', { class: 'fm-row clickable' + (r.receivable ? '' : ' dim'), title: 'Tune here', onclick: () => fmTune(Math.round(r.freq_hz / 1000)) },
    h('b', { class: 'mono fm-sf' }, fmF(r.freq_hz)),
    h('div', { class: 'fm-rm' }, h('div', { class: 'ell' }, r.ps ? h('b', {}, r.ps.trim()) : '', r.pi ? h('span', { class: 'mono small muted' }, ' PI ' + r.pi) : '',
      r.station ? [' ', h('a', { href: '#', onclick: (ev) => { ev.preventDefault(); ev.stopPropagation(); openDetail('fmstation', r.station.call, fmKhz(r.station) || ''); } }, r.station.call), h('span', { class: 'small muted' }, ' ' + [r.station.city, r.station.state].filter(Boolean).join(', '))] : (!r.ps && !r.pi ? h('span', { class: 'small muted' }, 'no RDS') : '')),
      h('div', { class: 'small muted mono' }, [fmNum(r.snr_db, 0, ' dB SNR'), fmNum(r.rssi_dbfs, 0, ' dBFS')].filter(Boolean).join(' · '))),
    r.receivable ? fmChip('receivable', 'var(--ok)') : fmChip('too weak', 'var(--dim)')))
    : [h('div', { class: 'empty' }, s?.results?.length ? 'Nothing receivable in the last scan.' : 'Run a scan to see what this radio can hear.')]));
}

// ---------- clips ----------
async function fmLoadClips() {
  const d = await fmReq('clips', 'clips');
  FM.clips = d ? d.clips || [] : null;
  fmPaintClips();
}
async function fmRecord(sec) {
  const d = await fmReq('rec', 'record', fmJSON('POST', { seconds: sec }));
  FM.recMsg = d ? `Recording ${sec} s to ${d.file || 'a clip'}.` : `Couldn’t record: ${FM.errs.rec}.`;
  fmPaintRec();
  if (d) setTimeout(fmLoadClips, (sec + 2) * 1000);
}
function fmPaintRec() {
  const el = FM.el.recBox; if (!el) return;
  const rec = FM.st?.recording, live = FM.st?.active;
  el.replaceChildren(h('div', { class: 'row gap wrap' }, ...[15, 30, 60].map(s => h('button', { class: 'btn', type: 'button', disabled: !live || !!rec, onclick: () => fmRecord(s) }, s + ' s'))),
    h('div', { class: 'small muted', role: 'status' }, rec ? `Recording, ${rec.seconds_left ?? '?'} s left.` : !live ? 'Start a listen to record.' : FM.recMsg || 'Saves the stereo audio as a WAV clip on the node.'));
}
function fmClipURL(c) { return FM_API + 'clips/' + encodeURIComponent(c.file); }
function fmPaintClips() {
  const el = FM.el.clips; if (!el) return;
  fmPaintRec();
  if (!FM.clips) { el.replaceChildren(fmNo('clips', 'Clips')); return; }
  el.replaceChildren(...(FM.clips.length ? FM.clips.map(c => h('div', { class: 'fm-row clickable', onclick: () => openDetail('fmclip', c.file) },
    playBtn(fmClipURL(c), `FM ${c.call || ''} ${fmF(c.freq_hz)} MHz`),
    h('div', { class: 'fm-rm' }, h('div', { class: 'ell' }, h('b', { class: 'mono' }, fmF(c.freq_hz)), ' ', h('b', {}, c.call || ''), ' ', h('span', { class: 'small muted' }, c.start ? fmtDT(c.start) : '')),
      h('div', { class: 'small muted' }, [c.seconds != null ? c.seconds + ' s' : null, c.bytes != null ? fmtBytes(c.bytes) : null].filter(Boolean).join(' · '))),
    h('a', { class: 'small', href: fmClipURL(c), download: c.file, onclick: (ev) => ev.stopPropagation() }, 'Download')))
    : [h('div', { class: 'empty' }, 'No clips yet.')]));
}

// ---------- talk ----------
async function fmLoadTalk() {
  const q = new URLSearchParams({ limit: '100' }); if (FM.talkKind) q.set('kind', FM.talkKind);
  const d = await fmReq('talk', 'talk?' + q);
  FM.talk = d ? d.segments || [] : null;
  fmPaintTalk();
}
function fmTalkRow(t, { station = true } = {}) {
  const k = FM_TALK[t.kind] || [t.kind || 'talk', 'var(--muted)'], f = t.found || {};
  const found = [f.callsign ? 'call ' + f.callsign : null, f.title ? `song “${f.title}”${f.artist ? ' by ' + f.artist : ''}` : null, f.sponsor ? 'sponsor ' + f.sponsor : null].filter(Boolean).join(' · ');
  return h('div', { class: 'fm-row fm-talk clickable', onclick: () => openDetail('fmtalk', t.id) },
    h('div', { class: 'fm-rm' },
      h('div', { class: 'chips' }, fmChip(k[0], k[1]), station && t.call ? h('b', { class: 'small' }, t.call) : '', h('span', { class: 'small muted' }, t.start ? fmtDT(t.start) : ''),
        t.rds_agrees == null ? '' : fmChip(t.rds_agrees ? 'RDS agrees' : 'RDS disagrees', t.rds_agrees ? 'var(--ok)' : 'var(--warn)')),
      h('div', { class: 'fm-tx' }, t.text || h('span', { class: 'muted' }, 'no words')),
      found ? h('div', { class: 'small muted' }, 'Picked out: ' + found) : ''));
}
function fmPaintTalk() {
  const e = FM.el; if (!e.talk) return;
  e.talkK.replaceChildren(h('button', { class: 'chip fm-fc' + (!FM.talkKind ? ' on' : ''), type: 'button', 'aria-pressed': String(!FM.talkKind), style: '--c:var(--muted)', onclick: () => { FM.talkKind = ''; fmLoadTalk(); } }, 'All'),
    ...Object.entries(FM_TALK).map(([k, [t, c]]) => h('button', { class: 'chip fm-fc' + (FM.talkKind === k ? ' on' : ''), type: 'button', 'aria-pressed': String(FM.talkKind === k), style: `--c:${c}`, onclick: () => { FM.talkKind = FM.talkKind === k ? '' : k; fmLoadTalk(); } }, t)));
  if (!FM.talk) { e.talk.replaceChildren(fmNo('talk', 'Talk transcripts')); return; }
  e.talk.replaceChildren(...(FM.talk.length ? FM.talk.map(t => fmTalkRow(t)) : [h('div', { class: 'empty' }, FM.live?.settings && !FM.live.settings.captions ? 'Nothing here yet. Talk segments are only made while Live captions is on (Live panel).' : 'Nothing transcribed yet. Talk is transcribed when the station is speaking rather than playing music.')]));
}

// ---------- state poll ----------
async function fmPollState() {
  const d = await fmReq('state', 'state');
  if (d) fmApply(d); else if (FM.errs.state) FM.st = null;
  fmPaintTuner();
  if (FM.tab === 'now') { fmPaintNow(); fmPaintStation(); fmPaintAudio(); }
  else if (FM.tab === 'signal') { fmPaintMeter(); fmStreamNote(); fmStreamOn(); }
  else if (FM.tab === 'live') fmPaintMusic();
  else if (FM.tab === 'clips') { const was = FM._rec; FM._rec = !!d?.recording; fmPaintRec(); if (was && !FM._rec) fmLoadClips(); }
  else if (FM.tab === 'songs') fmPaintId();
}

view('fm', {
  enter() {
    if (!FM.built) fmBuild();
    fmShowTab(FM.tab);
    this.every(fmPollState, 1000);
    this.every(fmLoadLive, 1000);
    fmReq('presets', 'presets').then(d => { FM.presets = Array.isArray(d) ? d : d ? [] : null; fmPaintPresets(); });
    fmLoadCat(); fmLoadScan();
    if (!FM.cfg) fmReq('cfg', 'songid/config').then(c => { if (c) { FM.cfg = c; fmPaintLiveSet(); } });
    // take the station back from the dock in stereo, if we handed it over
    const d = FM.handed; FM.handed = null;
    if (d && AUDIO.streams.has(d) && AUDIO.ctx?.state === 'running') {
      AUDIO.stop(d);
      fmReq('state', 'state').then(s => { if (s) fmApply(s); const u = fmAudioURL(); if (u && FM.st?.active) FMA.play(u, FM.st.device); });
    }
  },
  leave() {
    FM.ptimers.forEach(clearInterval); FM.ptimers = []; clearTimeout(FM.scanT); fmStreamOff();
    fmTypeDone(false);
    // keep the station playing: the dock's mono feed carries it
    if (FMA.st && FMA.st.dev) { const d = FMA.st.dev; FMA.stop(); FM.handed = d; AUDIO.start(d); AUDIO.msg?.(`FM moved to the dock (mono) when you left the FM screen.`); }
  },
  render() { },
});

// ---------- details ----------
DETAIL.fmrds = async () => {
  $('d-title').replaceChildren('FM signal and RDS');
  const d = await fmReq('state', 'state');
  if (d) fmApply(d);
  const st = FM.st;
  if (!st) { $('d-body').replaceChildren(fmNo('state', 'The FM service')); return; }
  const r = st.rds || {}, g = st.signal || {}, rp = r.rt_plus || {};
  const groups = Object.entries(r.groups || {}).sort((a, b) => b[1] - a[1]);
  $('d-body').replaceChildren(h('div', { class: 'd-grid' },
    section('Listen', dl([['Status', st.status], ['Radio', st.device], ['Frequency', st.freq_hz ? fmF(st.freq_hz) + ' MHz' : null], ['Since', st.since ? fmtFull(st.since) : null], ['Ends', st.ends_at ? fmtFull(st.ends_at) + ' (pass reservation)' : null], ['Error', st.error || null]])),
    section('Signal', dl([['Level', fmNum(g.rssi_dbfs, 1, ' dBFS')], ['SNR', fmNum(g.snr_db, 1, ' dB')], ['Stereo', g.stereo == null ? null : g.stereo ? 'yes' : 'no'], ['Pilot', fmNum(g.pilot_db, 1, ' dB')],
      ['Multipath', g.multipath == null ? null : (g.multipath * 100).toFixed(0) + '%'], ['Deviation', fmNum(g.deviation_khz, 1, ' kHz peak')], ['Deviation RMS', fmNum(g.deviation_rms_khz, 1, ' kHz')], ['RDS blocks OK', fmNum(g.rds_ok_pct, 1, '%')],
      ['RDS error rate', fmNum(g.rds_bler_pct, 1, '%')], ['Audio SNR (estimate)', fmNum(g.audio_snr_db, 1, ' dB')], ['CNR', fmNum(g.rf?.cnr_db, 1, ' dB')], ['Occupied bandwidth', fmNum(g.rf?.obw_khz, 0, ' kHz')],
      ['Offset', g.offset_hz == null ? null : `${Math.round(g.offset_hz)} Hz${g.offset_ppm != null ? ' · ' + g.offset_ppm.toFixed(2) + ' ppm' : ''}`], ['Pilot', fmNum(g.pilot_pct, 1, '%')], ['Stereo content', fmNum(g.stereo_content_db, 1, ' dB')],
      ['ADC clipping', fmNum(g.adc_clip_pct, 2, '%')], ['Sample rate', g.housekeeping?.rate_sps ? `${g.housekeeping.rate_sps} of ${g.housekeeping.nominal_sps ?? '?'} S/s` : null], ['Decode CPU', fmNum(g.housekeeping?.decode_cpu_pct, 0, '%')],
      ['Sounds like', st.speech?.class ? `${st.speech.class}${st.speech.music_prob != null ? ` (${Math.round(st.speech.music_prob * 100)}% music)` : ''}` : null]])),
    section('RDS', Object.keys(r).length ? dl([['PI', r.pi ? h('span', { class: 'mono' }, r.pi) : null], ['PI call', r.pi_call], ['PS', r.ps], ['PTY', r.pty != null ? `${r.pty}${r.pty_name ? ' · ' + r.pty_name : ''}` : null], ['PTYN', r.ptyn || null],
      ['TP / TA', r.tp == null && r.ta == null ? null : `${r.tp ? 'traffic programme' : 'no traffic programme'} · ${r.ta ? 'announcement on' : 'no announcement'}`], ['Music / speech', r.ms],
      ['RadioText', r.rt], ['RT+ title', rp.title || null], ['RT+ artist', rp.artist || null], ['RT+ album', rp.album || null], ['Clock', r.ct ? `${fmtFull(r.ct)} · ${fmtUTC(r.ct)}` : null],
      ['Alternatives', (r.af || []).length ? r.af.map(f => fmF(f)).join(', ') + ' MHz' : null]]) : h('div', { class: 'empty' }, 'No RDS decoded.')),
    (rp.items || []).length ? section('RT+ items', h('table', { class: 'tbl' }, h('tbody', {}, ...rp.items.map(i => h('tr', {}, h('td', { class: 'mono' }, i.type), h('td', {}, i.text)))))) : '',
    groups.length ? section('RDS groups seen', h('table', { class: 'tbl' }, h('tbody', {}, ...groups.map(([k, n]) => h('tr', {}, h('td', { class: 'mono' }, k), h('td', {}, n)))))) : '',
    st.now_playing ? section('Now playing', dl([['Title', st.now_playing.title], ['Artist', st.now_playing.artist], ['From', FM_SRC[st.now_playing.source] || st.now_playing.source], ['At', st.now_playing.at ? fmtFull(st.now_playing.at) : null]])) : ''));
};
async function fmFindStation(call, khz) {
  const pool = [...(FM.list || []), ...(FM.cat || []), FM.st?.station, ...(FM.scan?.results || []).map(r => r.station)].filter(Boolean);
  const m = (s) => s.call === call && (!khz || fmKhz(s) === +khz);
  let s = pool.find(m) || pool.find(x => x.call === call);
  if (!s) { const d = await fmReq('find', 'stations?' + new URLSearchParams({ q: call, radius_km: '2000', limit: '50' })); s = (d?.stations || []).find(m) || (d?.stations || []).find(x => x.call === call); }
  return s || null;
}
DETAIL.fmstation = async (call, khz) => {
  $('d-title').replaceChildren(`${call}${khz ? ' · ' + fmMHz(+khz) + ' MHz' : ''}`);
  const [s, songs, talk] = await Promise.all([fmFindStation(call, khz), fmReq('stSongs', 'songs?' + new URLSearchParams({ call, limit: '100' })), fmReq('stTalk', 'talk?' + new URLSearchParams({ call, limit: '50' }))]);
  if (!s) { $('d-body').replaceChildren(h('div', { class: 'empty' }, FM.errs.find ? `The station catalogue is ${FM.errs.find}.` : `${call} isn’t in the offline catalogue.`)); return; }
  const k = fmKhz(s);
  const body = [h('div', { class: 'row gap wrap fm-dtop' }, k && s.service !== 'AM' ? h('button', { class: 'btn primary', type: 'button', onclick: () => { closeDetail(); fmTune(k); } }, 'Tune ' + fmMHz(k)) : '')];
  const info = section('Station', ...fmStationCard(s));
  const facts = section('Licence', dl([['Call', s.call], ['Service', s.service ? `${FM_SVC[s.service] || s.service}${s.kind ? ' (' + s.kind + ')' : ''}` : s.kind], ['Class', s.class], ['Facility ID', s.facility_id], ['Call sign since', s.callsign_since],
    ['Frequency', k ? (s.service === 'AM' ? `${k} kHz` : fmMHz(k) + ' MHz') : null], ['PI code', s.pi ? h('span', { class: 'mono' }, s.pi) : null], ['Transmitter', s.lat != null ? `${s.lat.toFixed(4)}, ${s.lon.toFixed(4)}` : null],
    ['Reach score', s.score != null ? (+s.score).toFixed(2) : null], ['Fresnel clearance', s.reach?.fresnel != null ? Math.round(s.reach.fresnel * 100) + '%' : null], ['Terrain loss', fmNum(s.reach?.terrain_loss_db, 1, ' dB')]]));
  const heard = section('Heard here', s.heard ? dl([['Last', s.heard.at ? `${fmtFull(s.heard.at)} (${ago(s.heard.at)})` : null], ['SNR', fmNum(s.heard.snr_db, 1, ' dB')], ['Level', fmNum(s.heard.rssi_db, 1, ' dB')], ['PI matched', s.heard.pi_ok == null ? null : s.heard.pi_ok ? 'yes' : 'no']])
    : h('div', { class: 'empty' }, 'Not heard by a band scan or a listen yet.'));
  const sg = songs ? (songs.songs || []) : null, tk = talk ? (talk.segments || []) : null;
  const songSec = section(`Songs played here${sg?.length ? ' (' + sg.length + ')' : ''}`, sg ? (sg.length ? h('div', { class: 'fm-list' }, ...sg.map(x => fmSongRow(x, { station: false }))) : h('div', { class: 'empty' }, 'No songs identified on this station yet.')) : fmNo('stSongs', 'Song history'));
  const talkSec = section(`Talk${tk?.length ? ' (' + tk.length + ')' : ''}`, tk ? (tk.length ? h('div', { class: 'fm-list' }, ...tk.map(x => fmTalkRow(x, { station: false }))) : h('div', { class: 'empty' }, 'Nothing transcribed on this station yet.')) : fmNo('stTalk', 'Talk transcripts'));
  const grid = h('div', { class: 'd-grid' }, info, facts, heard);
  if (s.lat != null && s.lon != null && typeof detailMap === 'function') {
    const rx = FM.rx && FM.rx.lat != null ? [FM.rx.lat, FM.rx.lon] : homePos?.();
    const mapEl = detailMap();
    whenMap(mapEl, (m) => {
      const tx = [s.lat, s.lon];
      L.circleMarker(tx, { radius: 7, color: css('--accent'), weight: 2, fillOpacity: 0.4 }).addTo(m).bindTooltip(s.call);
      if (rx) { L.circleMarker(rx, { radius: 5, color: css('--ok'), weight: 2, fillOpacity: 0.6 }).addTo(m).bindTooltip('this station'); L.polyline([rx, tx], { color: css('--accent'), weight: 1.5, dashArray: '4 4' }).addTo(m); m.fitBounds([rx, tx], { padding: [30, 30], maxZoom: 11 }); }
      else m.setView(tx, 10);
    });
    grid.append(h('section', { class: 'd-sec d-wide' }, h('h3', {}, 'Transmitter and this station'), mapEl));
  }
  grid.append(h('div', { class: 'd-wide' }, songSec), h('div', { class: 'd-wide' }, talkSec));
  body.push(grid, h('p', { class: 'small muted' }, 'Licence data: ', (FM.sources || []).map(x => `${x.name}${x.licence ? ' (' + x.licence + ')' : ''}`).join(', ') || 'FCC', '. Format: Wikipedia, CC BY-SA. No station logos are shown; the badge is drawn here from the call letters.'));
  $('d-body').replaceChildren(...body);
};
DETAIL.fmsong = async (id) => {
  $('d-title').replaceChildren('Song');
  if (!FM.songs) await fmLoadSongs();
  const s = (FM.songs || []).find(x => String(x.id) === String(id));
  if (!s) { $('d-body').replaceChildren(FM.songs ? h('div', { class: 'empty' }, 'That song isn’t in the recent history.') : fmNo('songs', 'Song history')); return; }
  $('d-title').replaceChildren(`${s.title || 'Song'}${s.artist ? ' · ' + s.artist : ''}`);
  const lyr = h('div', {}, h('div', { class: 'small muted' }, 'Loading…'));
  $('d-body').replaceChildren(section('Heard', dl([['Title', s.title], ['Artist', s.artist], ['When', s.at ? `${fmtFull(s.at)} (${ago(s.at)})` : null],
    ['Station', s.call ? link(s.call, 'fmstation', s.call, s.freq_hz ? Math.round(s.freq_hz / 1000) : '') : null], ['Frequency', s.freq_hz ? fmF(s.freq_hz) + ' MHz' : null],
    ['Identified by', FM_SRC[s.source] || s.source], ['Liked', fmLikeBtn(s)]])),
    section('Lyrics as heard', h('p', { class: 'small fm-warnnote' }, 'Machine-heard over the music by Whisper, low confidence. Not from any lyrics source.'), lyr));
  const l = await fmReq('songLyr', `songs/${encodeURIComponent(s.id)}/lyrics`);
  const ls = l?.lyrics || [];
  lyr.replaceChildren(!l ? fmNo('songLyr', 'Lyrics as heard') : ls.length ? h('div', { class: 'fm-lyr' }, ...ls.map(x => h('div', {}, h('div', { class: 'small muted' }, [x.start ? fmtTimeS(x.start) : null, x.confidence != null ? `${Math.round(x.confidence * 100)}% sure` : null].filter(Boolean).join(' · ')), h('p', { class: 'fm-low' }, x.text || '…')))) : h('div', { class: 'small muted' }, 'Nothing was made out for this song.'),
    l?.note ? h('p', { class: 'small muted' }, l.note) : '');
};
DETAIL.fmtalk = async (id) => {
  $('d-title').replaceChildren('Talk');
  if (!FM.talk) await fmLoadTalk();
  const t = (FM.talk || []).find(x => String(x.id) === String(id));
  if (!t) { $('d-body').replaceChildren(FM.talk ? h('div', { class: 'empty' }, 'That segment isn’t in the recent list.') : fmNo('talk', 'Talk transcripts')); return; }
  const k = FM_TALK[t.kind] || [t.kind, 'var(--muted)'], f = t.found || {};
  $('d-title').replaceChildren(`${k[0]}${t.call ? ' · ' + t.call : ''}`);
  $('d-body').replaceChildren(h('div', { class: 'd-grid' },
    section('Said', h('p', { class: 'fm-tx' }, t.text || 'no words')),
    section('Segment', dl([['Kind', fmChip(k[0], k[1])], ['Station', t.call ? link(t.call, 'fmstation', t.call, t.freq_hz ? Math.round(t.freq_hz / 1000) : '') : null], ['Frequency', t.freq_hz ? fmF(t.freq_hz) + ' MHz' : null],
      ['From', t.start ? fmtFull(t.start) : null], ['To', t.end ? fmtFull(t.end) : null], ['Length', t.start && t.end ? fmtDur(new Date(t.end) - new Date(t.start)) : null],
      ['Call sign heard', f.callsign], ['Song named', f.title ? `${f.title}${f.artist ? ' by ' + f.artist : ''}` : null], ['Sponsor', f.sponsor],
      ['RDS', t.rds_agrees == null ? 'nothing to compare' : t.rds_agrees ? 'agrees with what was said' : 'says something different']]))));
};
DETAIL.fmclip = async (file) => {
  $('d-title').replaceChildren('FM clip');
  if (!FM.clips) await fmLoadClips();
  const c = (FM.clips || []).find(x => x.file === file) || { file };
  const url = fmClipURL(c);
  $('d-title').replaceChildren(`FM clip · ${c.call || ''} ${c.freq_hz ? fmF(c.freq_hz) + ' MHz' : file}`);
  const go = h('button', { class: 'btn primary', type: 'button' }, 'Load and analyse');
  const host = h('div', {}, go, h('p', { class: 'small muted' }, 'The clip is read into the browser and transformed here.'));
  go.onclick = async () => { go.disabled = true; host.replaceChildren(typeof audioAnalysis === 'function' ? await audioAnalysis(url, { fmax: 16000 }) : h('div', { class: 'empty' }, 'Analysis isn’t available in this build.')); };
  $('d-body').replaceChildren(h('div', { class: 'd-grid' },
    section('Clip', dl([['File', c.file], ['Station', c.call ? link(c.call, 'fmstation', c.call, c.freq_hz ? Math.round(c.freq_hz / 1000) : '') : null], ['Frequency', c.freq_hz ? fmF(c.freq_hz) + ' MHz' : null],
      ['Start', c.start ? fmtFull(c.start) : null], ['Length', c.seconds != null ? c.seconds + ' s' : null], ['Size', c.bytes != null ? fmtBytes(c.bytes) : null]]),
      h('div', { class: 'row gap' }, playBtn(url, `FM ${c.call || ''}`), h('a', { href: url, download: c.file }, 'Download'))),
    h('div', { class: 'd-wide' }, section('Spectrogram', host))));
};
