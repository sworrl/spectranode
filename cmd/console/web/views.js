'use strict';
// The richer views: home dashboard, radios (SDR tasks and timesharing),
// live spectrum, scanner, signal database, recorder passes and disk usage.
// Each view polls only while it is on screen (enter/leave from route()).

const VIEWS = {};
const fmtBytes = (b) => {
  if (b == null) return '—';
  const u = ['B', 'KB', 'MB', 'GB', 'TB']; let i = 0;
  while (Math.abs(b) >= 1024 && i < u.length - 1) { b /= 1024; i++; }
  return (i ? b.toFixed(b < 10 ? 2 : b < 100 ? 1 : 0) : b) + ' ' + u[i];
};
const fmtF = (hz) => hz == null ? '—' : hz >= 1e9 ? (hz / 1e9).toFixed(4) + ' GHz' : hz >= 1e6 ? (hz / 1e6).toFixed(hz % 1e3 ? 4 : 3) + ' MHz' : (hz / 1e3).toFixed(1) + ' kHz';
const isZero = (t) => !t || t.startsWith('0001-');
const DUTY = {
  pass: ['#e0a640', 'Satellite pass'], capture: ['#ed4245', 'Locked on a signal'], spectrum: ['#b58cf0', 'Live spectrum'],
  mapping: ['#38bdf8', 'Mapping sweep'], updating: ['#2bb3bf', 'Checking the database'], transcribing: ['#3ba55d', 'Transcribing'],
  listening: ['#8ec5ff', 'Quick-hop listening'], adsb: ['#f472b6', 'ADS-B 1090'], uat: ['#fb923c', 'UAT 978'],
  'adsb+uat': ['#e879f9', 'ADS-B + UAT timeshare'], sensors: ['#4cc38a', 'Sensors (rtl_433 + meters)'], voice: ['#fb923c', 'Voice watch'], weather: ['#38bdf8', 'NOAA weather listen'], 'alert watch': ['var(--info)', 'NOAA alert watch'], idle: ['#6b7280', 'Idle'], yielding: ['#94a3b8', 'Yielding'], off: ['#4b5563', 'Off'], error: ['#ed4245', 'Error'],
};
const dutyColor = (d) => (DUTY[d] || DUTY.idle)[0];
const dutyName = (d) => (DUTY[d] || [null, d || 'unknown'])[1];
const FDB_CAT = {
  broadcast_fm: '#c9b27c', broadcast_am: '#a68a5b', nwr: '#38bdf8', ham_repeater: '#3ba55d', ham_simplex: '#4ade80', aviation: '#e0a640',
  marine: '#2bb3bf', public_safety: '#ed4245', business: '#94a3b8', gmrs: '#f472b6', frs: '#fb7185', murs: '#fb923c', cb: '#a3a3a3',
  satellite: '#faa81a', adsb: '#e879f9', ais: '#22d3ee', aprs: '#84cc16', unknown: '#6b7280',
};
const catChip = (c) => h('span', { class: 'chip', style: `--c:${FDB_CAT[c] || '#6b7280'}` }, (c || 'unknown').replace(/_/g, ' '));
const dutyChip = (d) => h('span', { class: 'chip duty', style: `--c:${dutyColor(d)}` }, h('i'), dutyName(d));

// view lifecycle: timers registered with every() stop on leave.
function view(name, def) {
  const v = VIEWS[name] = Object.assign({ timers: [], on: false }, def);
  // polls skip while the tab is hidden and catch up when it comes back
  v.every = (fn, ms) => { fn(); (v.polls ||= []).push(fn); v.timers.push(setInterval(() => { if (!document.hidden) fn(); }, ms)); };
  v._enter = () => { if (v.on) return; v.on = true; v.enter?.(); };
  v._leave = () => { if (!v.on) return; v.on = false; v.timers.forEach(clearInterval); v.timers = []; v.polls = []; v.leave?.(); };
  return v;
}

document.addEventListener('visibilitychange', () => { if (!document.hidden) for (const v of Object.values(VIEWS)) if (v.on) v.polls?.forEach(fn => fn()); });

// ---------- shared live data ----------
const LIVE = { sdr: null, sdrAt: 0, sched: [], recs: [], heard: [], hits: [], disk: null, hist: {} };
async function loadSDR() {
  try {
    const d = await api('api/sdr');
    // keep the last good list while the scanner answers with a placeholder
    if (!Array.isArray(d?.dongles) || d.dongles.some(x => /not yet enumerated/i.test(x.name || ''))) throw new Error('scanner is enumerating dongles');
    LIVE.sdr = d; LIVE.sdrErr = null; LIVE.sdrAt = Date.now();
    const now = Date.now();
    for (const d of LIVE.sdr.dongles || []) {
      const hist = LIVE.hist[d.id] ||= [];
      const last = hist.at(-1);
      if (!last || last.duty !== d.duty || last.reason !== d.reason) {
        if (last) last.end = now;
        hist.push({ duty: d.duty, reason: d.reason, start: now, end: null });
      }
    }
  } catch (e) { LIVE.sdrErr = e.message; }
}
async function loadSched() { try { LIVE.sched = await api('api/rec/schedule'); LIVE.schedErr = null; } catch (e) { LIVE.schedErr = e.message; } }
async function loadHits(n = 60) { try { LIVE.hits = await api('api/scanner/hits?limit=' + n); } catch { } }

// ===================================================================== home
view('home', {
  enter() {
    if (!this.globe) {
      this.globe = new Globe($('home-globe'));
      this.globe.over.addEventListener('click', () => { });
    }
    this.globe.start();
    if (!this.wf) {
      this.wf = new Waterfall($('home-wf'), { rows: 160, compact: true });
      this.wf.onmeta = (m) => { $('home-wf-meta').textContent = specLabel(m); };
    }
    // each radio has its own feed; Auto follows whichever is producing one
    let pick = 'auto'; try { pick = localStorage.getItem('home-wf-dev') || 'auto'; } catch { }
    this.wfDev = pick;
    this.wf.connect({ fps: 12, device: pick });
    this.every(async () => { await loadSDR(); this.radios(); this.wfPick(); }, 5000);
    this.every(async () => { await loadSched(); this.next(); }, 60000);
    this.every(async () => { await loadHits(30); this.hits(); }, 8000);
    this.every(airPoll, 333); // listening-now cards (onair.js)
    this.every(async () => { try { LIVE.heard = await api('api/freqdb/heard?limit=5000'); } catch { } renderTiles(); }, 60000);
    this.every(async () => { try { LIVE.disk = await api('api/disk'); } catch { } renderTiles(); }, 120000);
    this.every(async () => { try { LIVE.sensors = await api('api/sensors'); } catch { } renderTiles(); }, 60000);
    this.every(() => this.globeData(), 3000);
    this.every(() => this.issTrack(), 120000);
  },
  leave() { this.globe?.stop(); this.wf?.close(); if (typeof airAutoStop === 'function') airAutoStop(); },
  render() { this.radios(); this.next(); this.globeData(); },
  async issTrack() {
    try {
      const t = await api('api/sats/25544/track?step=60s');
      this.track = t.points || [];
    } catch { this.track = null; }
    this.globeData();
  },
  globeData() {
    if (!this.globe) return;
    const home = SK.obs?.observer && (SK.obs.observer.lat || SK.obs.observer.lon) ? [SK.obs.observer.lat, SK.obs.observer.lon] : homePos();
    if (home) this.globe.setHome(home);
    const objects = [];
    let up = 0;
    for (const s of SK.sats) {
      const p = SK.pos[s.norad]; if (!p) continue;
      if (p.el > 0) up++;
      objects.push({ kind: 'sat', id: s.norad, lat: p.lat, lon: p.lon, altKm: p.alt, model: satModel(s), up: p.el > 0, title: s.name,
        label: s.norad === 25544 || p.el > 0 ? s.name : '' });
    }
    for (const a of S.aircraft) {
      if (a.lat == null) continue;
      const ft = a.alt_baro === 'ground' ? 0 : a.alt_baro ?? a.alt_geom ?? null;
      objects.push({ kind: 'ac', id: a.hex, ac: a, lat: a.lat, lon: a.lon, altFt: ft, altKm: (ft || 0) * 0.0003048, heading: a.track ?? a.true_heading ?? null,
        model: acModel(a), color: acColor(a), label: acLabel(a), title: `${acLabel(a)} ${a.t || ''}` });
    }
    const iss = SK.pos[25544];
    const tracks = [];
    if (this.track?.length) {
      const now = Date.now(), past = [], fut = [];
      for (const q of this.track) (new Date(q.t) < now ? past : fut).push([q.lat, q.lon]);
      tracks.push({ pts: past, color: 'rgba(255,171,46,.45)' }, { pts: fut, color: '#ffab2e', dash: true });
    }
    this.globe.setData({ objects, tracks, footprints: iss ? [{ lat: iss.lat, lon: iss.lon, alt: iss.alt, color: 'rgba(255,171,46,.8)' }] : [] });
    const next = P('iss/pass/next');
    $('home-globe-cap').replaceChildren(
      h('div', { class: 'cap-big' }, iss ? `ISS ${Math.abs(iss.lat).toFixed(1)}°${iss.lat >= 0 ? 'N' : 'S'} ${Math.abs(iss.lon).toFixed(1)}°${iss.lon >= 0 ? 'E' : 'W'}` : 'Satellites'),
      h('div', { class: 'cap-sub' }, iss ? `${Math.round(iss.alt)} km up · el ${iss.el.toFixed(1)}° from the station` : SK.err ? 'sat-tracker unavailable' : 'loading orbits…'),
      h('div', { class: 'cap-sub' }, `${SK.sats.length} tracked · ${up} above the horizon${next ? ` · next ISS pass ${until(next.aos)}, max ${next.max_el_deg}°` : ''}`),
      h('div', { class: 'cap-hint' }, `drag to pan · right-drag or shift-drag to tilt and turn · wheel to zoom · ${GFX.label()}`));
  },
  radios() {
    const el = $('home-radios'); if (!el) return;
    const ds = LIVE.sdr?.dongles || [];
    el.replaceChildren(h('h2', {}, 'Radios', h('a', { href: '#radios', class: 'h2link' }, 'manage →')),
      ...(ds.length ? ds.map(d => h('div', { class: 'mini-radio clickable', onclick: () => { location.hash = '#radios'; } },
        h('div', { class: 'mr-ring', style: `--c:${dutyColor(d.duty)}` }, h('i')),
        h('div', { class: 'mr-body' },
          h('div', { class: 'mr-top' }, h('b', {}, d.assign?.label || d.name || 'SDR ' + d.id), dutyChip(d.duty)),
          h('div', { class: 'small muted ell' }, d.reason || ''),
          d.task ? h('div', { class: 'small' }, taskLine(d.task)) : '')))
        : [h('div', { class: 'empty' }, LIVE.sdrErr ? 'Scanner: ' + LIVE.sdrErr + ' · retrying' : 'Asking the scanner…')]),
      ds.length && LIVE.sdrErr ? h('div', { class: 'small muted' }, `Scanner: ${LIVE.sdrErr}. Showing data from ${ago(LIVE.sdrAt)}.`) : '');
  },
  next() {
    const el = $('home-next'); if (!el) return;
    const now = Date.now();
    const list = (LIVE.sched || []).filter(p => p.chosen && new Date(p.los) > now).slice(0, 4);
    el.replaceChildren(h('h2', {}, 'Next recordings', h('a', { href: '#passes', class: 'h2link' }, 'all passes →')),
      ...(list.length ? list.map(p => {
        const live = new Date(p.aos) <= now;
        return h('div', { class: 'nextpass clickable', onclick: () => openDetail('pass', p.norad, p.aos) },
          h('div', { class: 'np-when' }, h('b', {}, live ? 'now' : until(p.aos).replace('in ', '')), h('span', { class: 'small muted' }, fmtTime(p.aos))),
          h('div', { class: 'np-body' }, h('div', {}, h('b', {}, p.name), ' ', h('span', { class: 'chip', style: `--c:${pipeColor(p.pipeline)}` }, p.pipeline)),
            h('div', { class: 'small muted' }, `max ${p.max_el}° · ${fmtF(p.freq_hz)} · ${p.aos_az_deg}°→${p.los_az_deg}°`)),
          elevBar(p.max_el));
      }) : [h('div', { class: 'empty' }, LIVE.schedErr ? 'Recorder unreachable' : 'Nothing scheduled.')]));
  },
  // radio picker for the home waterfall
  wfPick() {
    const el = $('home-wf-pick'); if (!el) return;
    const ds = LIVE.sdr?.dongles || [];
    const opts = [['auto', 'Auto'], ...ds.map(d => [d.id, d.id])];
    if (el.dataset.sig === opts.map(o => o[0]).join() + this.wfDev) return;
    el.dataset.sig = opts.map(o => o[0]).join() + this.wfDev;
    el.replaceChildren(...opts.map(([id, l]) => {
      const d = ds.find(x => x.id === id);
      return h('button', { type: 'button', class: this.wfDev === id ? 'on' : '', title: d ? dutyName(d.duty) : 'whichever radio is producing a spectrum',
        onclick: () => { this.wfDev = id; try { localStorage.setItem('home-wf-dev', id); } catch { } this.wf.connect({ device: id }); el.dataset.sig = ''; this.wfPick(); } }, l);
    }));
  },
  hits() {
    const el = $('home-hits'); if (!el) return;
    hitList(el, (LIVE.hits || []).slice(0, 7), 'The scanner hasn’t logged anything yet.', { live: true });
  },
});
const pipeColor = (p) => ({ sstv: '#e0a640', lrpt: '#6aa7ef', fm: '#2bb3bf', apt: '#38bdf8' })[p] || '#93a1b0';
function elevBar(el) {
  return h('div', { class: 'elbar', title: `max elevation ${el}°` }, h('i', { style: `height:${Math.max(6, Math.min(100, el / 90 * 100))}%` }));
}
function taskLine(t) {
  const parts = [];
  if (t.aircraft != null) parts.push(`${t.aircraft} aircraft`);
  if (t.adsb_msgs_s != null) parts.push(`${t.adsb_msgs_s.toFixed?.(1) ?? t.adsb_msgs_s} msg/s 1090`);
  if (t.uat_msgs_s != null) parts.push(`${t.uat_msgs_s.toFixed?.(1) ?? t.uat_msgs_s} msg/s 978`);
  if (t.hop_hz) parts.push(`hopping ${t.hop_hz} Hz`);
  if (t.usable_pct != null) parts.push(`${Math.round(t.usable_pct)}% usable`);
  return parts.join(' · ');
}
function specLabel(m) {
  const k = (m.source || '').split(':')[0];
  const what = (m.source || '').split(':')[1];
  const src = { live: 'Live', sweep: 'Sweep', follow: 'Following ' + (what || 'the scanner'), radio: `${m.device || 'Radio'} · ${{ voice: 'voice watch', scanner: 'scanner hops', hop: 'scanner hops' }[what] || what || 'its task'}` }[k] || m.source;
  return `${src}${m.device ? ' · SDR ' + m.device : ''} · ${fmtF(m.start_hz)} – ${fmtF(m.stop_hz)} · ${m.bin_hz ? (m.bin_hz >= 1000 ? (m.bin_hz / 1000).toFixed(1) + ' kHz' : Math.round(m.bin_hz) + ' Hz') + ' bins' : ''}`;
}
// transcripts already typed out once (so a re-render doesn't retype them)
const TYPED = new Set();
function hitTx(x) {
  const el = h('div', { class: 'hit-tx' }), text = '“' + x.transcript.trim() + '”';
  if (TYPED.has(x.id) || !TYPED.size && !hitTx.ready) el.textContent = text;
  else requestAnimationFrame(() => typeText(el, text));
  TYPED.add(x.id);
  return el;
}
// The transcript with whisper's doubts shown: words it gave under 35%
// are underlined, then confidence, corrections and what the hallucination
// filter dropped (scanner transcribe.go, internal/asr).
function txBlock(x) {
  const q = x.transcript_quality, text = x.transcript || '';
  const unc = new Set((q?.uncertain || []).map(w => w.toLowerCase()));
  const parts = unc.size ? text.split(/(\s+)/).map(w => {
    const k = w.replace(/[.,;:!?"“”]/g, '').toLowerCase();
    return k && unc.has(k) ? h('span', { class: 'tx-unc', title: 'whisper was unsure of this word' }, w) : w;
  }) : [text];
  const bits = [];
  if (q?.confidence) bits.push(`confidence ${Math.round(q.confidence * 100)}%${q.verdict === 'low' ? ' (low: read it with care)' : ''}`);
  if (unc.size) bits.push(`${q.uncertain.length} uncertain word${q.uncertain.length === 1 ? '' : 's'} underlined`);
  for (const f of x.transcript_fixes || []) bits.push(`fixed ${f.from} → ${f.to} (${f.why})`);
  for (const d of q?.dropped || []) bits.push('dropped ' + d);
  return h('div', {}, text ? h('blockquote', { class: 'tx' }, ...parts) : h('p', { class: 'muted' }, x.transcript_status || 'none'),
    bits.length ? h('p', { class: 'small muted' }, bits.join(' · '), ' ', mathHelp('whisper')) : '',
    x.transcript_raw ? h('details', { class: 'small' }, h('summary', {}, 'as whisper wrote it'), h('p', { class: 'muted' }, x.transcript_raw)) : '');
}
// what to show when there's no transcript: dots only while whisper is
// actually working; a "not speech" or failed verdict says so and stops
function txStatus(st) {
  if (!st || st === 'done' || st === 'off') return '';
  if (/^(queued|pending|running|transcribing)$/.test(st)) return h('div', { class: 'small muted hit-wait' }, h('i', { class: 'mo-dots' }), 'transcribing');
  return h('div', { class: 'small muted' }, st === 'failed' ? 'transcription failed' : st);
}
// live: put the listening-now cards on top (onair.js)
function hitList(el, list, empty, { live = false } = {}) {
  const air = live && typeof airMerge === 'function', before = air ? airMeasure(el) : null;
  if (air) list = airMerge(list);
  animateList(el, list, { key: (x) => x.id, render: (x) => x._air ? airRow(x) : hitRow(x), empty: h('div', { class: 'empty' }, empty),
    sig: (x) => x._air ? airSig(x) : `${x.transcript ? 1 : 0}${x.transcript_status || ''}${Math.round(x.duration_s)}${x.digital?.family || ''}${x.cleanup?.at || ''}${(x.callsigns || []).length}` });
  hitTx.ready = true;
  if (air) airMorph(el, before);
}
function hitRow(x) {
  const snr = x.peak_snr_db ?? x.snr_db ?? 0;
  // a key-up with no speech: one quiet line instead of a full card
  if (x.vad?.verdict === 'kerchunk') return h('div', { class: 'hit hit-kerchunk clickable small muted', onclick: () => openDetail('hit', x.id) },
    h('span', { class: 'mono' }, (x.freq_hz / 1e6).toFixed(4)), ' ', fmtTime(x.start), ' · ', x.name || 'unlisted carrier',
    ` · key-up, no speech (${Math.round(x.duration_s)} s${x.vad.quieting_db != null ? `, ${Math.round(x.vad.quieting_db)} dB quieting` : ''})`,
    typeof toneChips === 'function' ? toneChips(x) : ''); // tones.js
  return h('div', { class: 'hit clickable', onclick: () => openDetail('hit', x.id) },
    h('div', { class: 'hit-f' }, h('b', { class: 'mono' }, (x.freq_hz / 1e6).toFixed(4)), h('span', { class: 'small muted' }, fmtTime(x.start)),
      h('span', { class: 'hit-au' }, x.audio ? playBtn('api/scanner/audio/' + encodeURIComponent(x.audio), `${fmtF(x.freq_hz)} ${x.name || ''} · ${fmtDT(x.start)}`) : '',
        x.audio || x.keep ? keepStar(x) : x.audio_removed ? h('span', { class: 'small muted', title: `Audio removed ${x.audio_removed_at ? fmtDT(x.audio_removed_at) : ''}: ${x.audio_removed}` }, 'no audio') : '')),
    h('div', { class: 'hit-b' },
      h('div', { class: 'hit-t' }, h('b', {}, x.name || 'unlisted carrier'), catChip(x.category), typeof digiBadge === 'function' ? digiBadge(x) : '', typeof echoBadge === 'function' ? echoBadge(x) : '', h('span', { class: 'small muted' }, `${Math.round(x.duration_s)} s · ${x.mode || ''}${typeof toneChips !== 'function' && x.ctcss_hz ? ` · PL ${x.ctcss_hz}` : ''}`), typeof toneChips === 'function' ? toneChips(x) : '', typeof callChips === 'function' ? callChips(x) : ''),
      typeof spkChips === 'function' && !x.digital ? spkChips(x) : '', // who's talking (speakers.js)
      x.transcript ? hitTx(x) : txStatus(x.transcript_status)),
    h('div', { class: 'snr', title: `${snr.toFixed(1)} dB SNR` }, h('i', { style: `width:${Math.min(100, snr / 40 * 100)}%` }), h('span', {}, snr.toFixed(0) + ' dB')));
}

// home KPI tiles (called by app.js renderTiles)
function renderHomeTiles() {
  const el = $('tiles'); if (!el) return;
  const ac = S.aircraft.filter(a => a.lat != null), home = homePos();
  let far = 0;
  if (home) for (const a of ac) far = Math.max(far, distKm(home[0], home[1], a.lat, a.lon));
  const next = P('iss/pass/next');
  const up = SK.sats.filter(s => SK.pos[s.norad]?.el > 0).length;
  const hourAgo = Date.now() - 3600e3;
  const heard1h = (LIVE.heard || []).filter(x => !isZero(x.last_heard) && new Date(x.last_heard) > hourAgo).length;
  const midnight = new Date(); midnight.setHours(0, 0, 0, 0);
  const tx = (LIVE.hits || []).filter(x => x.transcript && new Date(x.start) >= midnight).length;
  const dk = LIVE.disk, used = dk?.fs_total ? dk.fs_used / dk.fs_total : null;
  const ds = LIVE.sdr?.dongles || [];
  const t = (k, v, s, extra, onclick, color) => h('div', { class: 'tile' + (onclick ? ' clickable' : ''), onclick, tabindex: onclick ? 0 : null, style: color ? `--tc:${color}` : null },
    h('div', { class: 'tile-l' }, h('div', { class: 'k' }, k), h('div', typeof v === 'number' ? { class: 'v', 'data-num': k, 'data-val': v } : { class: 'v' }, typeof v === 'number' ? v.toLocaleString() : v), h('div', { class: 's' }, s || '')), extra || '');
  el.replaceChildren(
    t('Aircraft', S.aircraft.length, `${ac.length} positioned${far ? ` · farthest ${Math.round(far)} km` : ''}`, sparkline(S.acHist || [], { color: 'var(--accent)' }), () => { location.hash = '#map'; }, '#f472b6'),
    t('Next ISS pass', next ? until(next.aos).replace('in ', '') : '—', next ? `${fmtDT(next.aos)} · max ${next.max_el_deg}°` : 'no pass predicted', elevBar(next?.max_el_deg || 0), next && (() => openDetail('pass', 25544, next.aos)), '#e0a640'),
    t('Satellites up', up, `${SK.sats.length} tracked`, ring(SK.sats.length ? up / SK.sats.length : 0, { size: 46, stroke: 5, color: 'var(--accent-2)' }), () => { location.hash = '#sky'; }, '#6aa7ef'),
    t('Signals heard (1 h)', LIVE.heard?.length ? heard1h : '—', LIVE.heard?.length ? `of ${LIVE.heard.length} checked` : 'scanner database', ring(LIVE.heard?.length ? heard1h / LIVE.heard.length : 0, { size: 46, stroke: 5, color: 'var(--ok)' }), () => { location.hash = '#signals'; }, '#3ba55d'),
    t('Transcripts today', tx, 'whisper, from the scanner', null, () => { location.hash = '#scanner'; }, '#2bb3bf'),
    t('Images', S.images.length, S.images[0] ? 'latest ' + ago(S.images[0].received) : 'none yet', null, S.images[0] ? () => openDetail('image', S.images[0].file) : () => { location.hash = '#passes'; }, '#faa81a'),
    t('Radios', ds.length ? ds.length + (LIVE.sdrErr ? '?' : '') : 'unknown', ds.length ? ds.map(d => dutyName(d.duty)).join(' · ') : LIVE.sdrErr || 'asking the scanner', null, () => { location.hash = '#radios'; }, '#e879f9'),
    t('Sensors', LIVE.sensors ? LIVE.sensors.length : '—', LIVE.sensors ? sensorSummary(LIVE.sensors) : 'tires, weather stations, meters', null, () => { location.hash = '#sensors'; }, '#4cc38a'),
    t('Network', NET.state ? (NET.state.online ? 'Online' : 'Local') : '—', NET.state ? (NET.state.online ? 'extras fetched and cached' : 'radio only · cached extras work') : 'checking…', null, () => openDetail('net'), NET.state?.online ? '#3ba55d' : '#faa81a'),
    t('Disk', used != null ? Math.round(used * 100) + '%' : '—', dk?.fs_total ? `${fmtBytes(dk.fs_avail)} free of ${fmtBytes(dk.fs_total)}` : 'node-agent', ring(used || 0, { size: 46, stroke: 5, color: used > 0.9 ? 'var(--bad)' : used > 0.75 ? 'var(--warn)' : 'var(--accent-2)' }), () => { location.hash = '#storage'; }, '#38bdf8'),
  );
  keepNumbers(el, 'home');
}

function sensorSummary(L) {
  const hour = Date.now() - 36e5, n = (c) => L.filter(s => s.category === c).length;
  return `${L.filter(s => new Date(s.last_seen) > hour).length} in the last hour · ${n('meter')} meters · ${n('tpms')} tire · ${n('weather')} weather`;
}

// =================================================================== radios
const IDLE_TASKS = {
  'adsb+uat': ['ADS-B + UAT (timeshared)', 'Phased timesharing: the dongle alternates between 1090 MHz (ADS-B, airliners) and 978 MHz (UAT, US general aviation and FIS-B weather) a couple of times a second, like an LED that blinks too fast to see. Each band gets about half the airtime, and aircraft repeat their positions often enough that both still track.'],
  adsb: ['ADS-B 1090 MHz', 'Decodes 1090 MHz Mode S / ADS-B and feeds it to ultrafeeder (and on to the aggregators). Best on a dedicated 1090 antenna.'],
  uat: ['UAT 978 MHz', 'Decodes 978 MHz UAT: US general aviation below 18,000 ft and FIS-B weather/NOTAM broadcasts from ground stations.'],
  duty: ['Scanner duty cycle', 'Mapping sweeps, database checks, transcription clips and quick-hop listening in rotation (the scanner’s background work).'],
  voice: ['Voice watch', 'Hops FRS, GMRS and the ham repeaters the terrain model says you can hear from here, and records and transcribes every transmission. Runs on its own, whether or not the scanner is on. Still gives way to passes.'],
  sensors: ['Sensors', 'Listens for nothing but sensors, back to back: rtl_433 on 315, 345, 433.92 and 915 MHz (tire pressure sensors, weather stations, thermometers, alarm and door sensors, remotes) and rtlamr on 912 MHz (electric, gas and water meters). Still gives way to passes.'],
  off: ['Nothing', 'Leave the dongle closed when no pass or user needs it.'],
};
// per-radio rules (scanner radiorules.go)
const RADIO_VOICE = [['frs', 'FRS'], ['gmrs', 'GMRS'], ['repeaters', 'Ham repeaters'], ['murs', 'MURS'], ['ham_simplex', 'Ham simplex'], ['marine', 'Marine'], ['business', 'Business']];
const RADIO_DENY = [['nwr', 'NOAA weather'], ['nwr_alert', 'NOAA alert watch'], ['satellite', 'Satellites'], ['frs', 'FRS'], ['gmrs', 'GMRS'], ['ham_repeater', 'Ham repeaters'], ['ham_simplex', 'Ham simplex'],
  ['murs', 'MURS'], ['marine', 'Marine'], ['aviation', 'Aviation'], ['public_safety', 'Public safety'], ['business', 'Business'], ['broadcast_fm', 'FM broadcast'],
  ['broadcast_am', 'AM broadcast'], ['cb', 'CB'], ['aprs', 'APRS'], ['ais', 'AIS'], ['adsb', 'ADS-B'], ['uat', 'UAT'], ['sensors', 'Sensors']];
// The Radios view lives in radios.js.

// ============================================================ live spectrum
const LV_PRESETS = [['FM', 98e6, 2.4e6], ['Air', 127e6, 2.4e6], ['2 m', 146e6, 2.4e6], ['NOAA WX', 162.475e6, 250e3], ['70 cm', 437.55e6, 2.4e6], ['ADS-B', 1090e6, 2.4e6], ['UAT', 978e6, 2.4e6]];
view('spectrum', {
  enter() {
    if (!this.wf) {
      this.wf = new Waterfall($('lv-wf'), { rows: 420 });
      this.wf.onmeta = (m) => { $('lv-meta').textContent = specLabel(m); };
      this.wf.onclick = (f) => { if (f && this.state?.settings?.mode === 'live') this.tune({ mode: 'live', center_hz: Math.round(f) }); };
      $('lv-presets').replaceChildren(...LV_PRESETS.map(([n, c, s]) => h('button', { type: 'button', onclick: () => this.tune({ mode: 'live', center_hz: c, span_hz: s }) }, n)));
      for (const b of $('lv-mode').children) b.onclick = () => this.tune({ mode: b.dataset.m });
      $('lv-form').onsubmit = (e) => { e.preventDefault(); this.tune({ mode: 'live', center_hz: Math.round(+$('lv-center').value * 1e6), span_hz: +$('lv-span').value, device: $('lv-dev').value }); };
      const rng = () => { this.wf.setRange(+$('lv-dbmin').value, +$('lv-dbmax').value); $('lv-dbv').textContent = `${$('lv-dbmin').value} … ${$('lv-dbmax').value} dB`; };
      $('lv-dbmin').oninput = rng; $('lv-dbmax').oninput = rng;
    }
    this.wf.connect({ fps: 20, dbMin: +$('lv-dbmin').value, dbMax: +$('lv-dbmax').value });
    this.every(() => this.loadState(), 5000);
    this.every(() => { $('lv-fps').textContent = this.wf.fps ? `${this.wf.fps.toFixed(0)} rows/s · ${this.wf.bins} bins · ${GFX.label()}` : GFX.label(); }, 1000);
  },
  leave() { this.wf?.close(); },
  async loadState() {
    try { this.state = await api('api/spectrum/state'); } catch (e) { $('lv-status').textContent = 'Scanner unreachable: ' + e.message; return; }
    const st = this.state, set = st.settings || {};
    for (const b of $('lv-mode').children) b.classList.toggle('on', b.dataset.m === set.mode);
    $('lv-status').textContent = (st.status || '') + (st.error ? ': ' + st.error : '');
    if (document.activeElement !== $('lv-center')) $('lv-center').value = ((set.center_hz || 100e6) / 1e6).toFixed(4);
    const dev = $('lv-dev');
    const ds = LIVE.sdr?.dongles || (await loadSDR(), LIVE.sdr?.dongles) || [];
    if (dev.options.length !== ds.length + 1) dev.replaceChildren(h('option', { value: '' }, 'any free'), ...ds.map(d => h('option', { value: d.id }, `SDR ${d.id} ${d.assign?.label || ''}`)));
    dev.value = set.device || '';
  },
  async tune(q) {
    const p = new URLSearchParams(Object.entries(q).filter(([, v]) => v != null && v !== '').map(([k, v]) => [k, String(v)]));
    $('lv-status').textContent = 'retuning…';
    try { await api('api/spectrum/tune?' + p, { method: 'POST' }); } catch (e) { $('lv-status').textContent = e.message; }
    this.loadState();
  },
});

// ================================================================== scanner
view('scanner', {
  filter: 'all',
  enter() {
    if (!this.init) {
      this.init = true;
      for (const b of $('sc-filter').children) b.onclick = () => { this.filter = b.dataset.f; for (const x of $('sc-filter').children) x.classList.toggle('on', x === b); this.hits(); };
      const cv = $('sc-occ');
      cv.addEventListener('mousemove', (e) => this.occHover(e));
      cv.addEventListener('mouseleave', () => { $('sc-occ-tip').hidden = true; });
    }
    this.every(() => this.loadState(), 5000);
    this.every(async () => { await loadHits(150); this.hits(); }, 15000);
    this.every(airPoll, 333); // listening-now cards (onair.js)
    this.every(() => this.loadMaps(), 120000);
  },
  render() { },
  async loadState() {
    try { this.st = await api('api/scanner/state'); this.err = null; } catch (e) { this.err = e.message; }
    this.state();
  },
  async control(body) {
    try { this.st = await api('api/scanner/control', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) }); }
    catch (e) { alert(e.message); }
    this.state();
  },
  state() {
    const el = $('sc-state'), st = this.st;
    if (!st) { el.replaceChildren(h('h2', {}, 'Scanner'), h('div', { class: 'empty' }, this.err ? 'Scanner unreachable: ' + this.err : 'Loading…')); return; }
    const mode = st.running ? (st.hold_hz ? 'holding' : 'scanning') : st.duty_cycle ? 'background duty' : 'stopped';
    el.replaceChildren(
      h('h2', {}, 'Scanner', pill(mode, st.running ? 'ok' : st.duty_cycle ? 'info' : '')),
      kv([
        ['Channels', `${st.channels} in ${st.windows} windows · ${st.radius_km} km radius`],
        ['Categories', h('span', { class: 'chips' }, ...(st.categories || []).map(catChip))],
        ['Squelch', `${st.squelch_db} dB over the floor`],
        ['Record', st.record ? 'yes' : 'no'], ['Transcribe', st.transcribe ? (st.transcriber_configured ? 'yes (whisper)' : 'on, but no transcriber configured') : 'no'],
        ['Duty weights', Object.entries(st.duty_weights || {}).map(([k, v]) => `${k} ${v}`).join(' · ')],
        ['Lockouts', st.lockouts?.length ? st.lockouts.map(f => fmtF(f)).join(', ') : 'none'],
      ]),
      h('div', { class: 'row gap wrap' },
        h('button', { class: 'btn ' + (st.running ? '' : 'primary'), onclick: () => this.control({ action: st.running ? 'stop' : 'start' }) }, st.running ? 'Stop scanning' : 'Start scanning'),
        h('button', { class: 'btn', onclick: () => this.control({ action: st.duty_cycle ? 'duty_off' : 'duty_on' }) }, st.duty_cycle ? 'Pause duty cycle' : 'Resume duty cycle'),
        h('button', { class: 'btn', onclick: () => this.control({ action: 'set', transcribe: !st.transcribe }) }, st.transcribe ? 'Transcription off' : 'Transcription on'),
        h('button', { class: 'btn', onclick: () => this.control({ action: 'set', record: !st.record }) }, st.record ? 'Stop keeping audio' : 'Keep audio')));
    $('sc-workers').replaceChildren(...(st.workers?.length ? st.workers.map(w => h('div', { class: 'worker', style: `--c:${dutyColor(w.duty)}` },
      h('div', { class: 'w-top' }, h('b', {}, 'SDR ' + w.device), dutyChip(w.duty), h('span', { class: 'mono' }, w.freq_hz ? fmtF(w.freq_hz) : '')),
      h('div', { class: 'small muted' }, w.reason || ''),
      h('div', { class: 'small' }, `${w.state || ''}${w.hops_per_s ? ` · ${w.hops_per_s.toFixed(1)} hops/s` : ''}${w.false_triggers != null ? ` · ${w.false_triggers} false triggers` : ''}`)))
      : [h('div', { class: 'empty' }, 'No worker running.')]));
  },
  hits() {
    let list = LIVE.hits || [];
    if (this.filter === 'voice') list = list.filter(x => !x.digital && ['nwr', 'ham_repeater', 'ham_simplex', 'aviation', 'marine', 'public_safety', 'business', 'gmrs', 'frs', 'murs'].includes(x.category));
    if (this.filter === 'digital') list = list.filter(x => x.digital);
    if (this.filter === 'tx') list = list.filter(x => x.transcript);
    hitList($('sc-hits'), list.slice(0, 80), 'Nothing logged on this filter.', { live: this.filter === 'all' || this.filter === 'voice' });
    $('sc-hit-count').textContent = `${list.length} shown`;
    if (typeof renderDigitalCard === 'function') renderDigitalCard();
    if (typeof renderVoiceWatch === 'function') renderVoiceWatch();
    if (typeof renderMathCard === 'function') renderMathCard();
  },
  async loadMaps() {
    const [occ, rows, disc, chg] = await Promise.allSettled([api('api/mapping/occupancy'), api('api/mapping/rows?limit=300&bins=1024'), api('api/freqdb/discovered'), api('api/mapping/changes?days=7')]);
    this.occ = occ.value; this.rows = rows.value || []; this.disc = disc.value || []; this.chg = chg.value;
    this.drawOcc(); this.drawRows(); this.discovered(); this.changes();
  },
  drawOcc() {
    const o = this.occ, cv = $('sc-occ');
    if (!o?.buckets) { $('sc-occ-note').textContent = 'No mapping sweeps yet. The scanner runs them as part of its duty cycle.'; return; }
    const B = o.buckets, off = document.createElement('canvas'); off.width = B; off.height = 24;
    const g = off.getContext('2d'), img = g.createImageData(B, 24), px = new Uint32Array(img.data.buffer);
    for (let hr = 0; hr < 24; hr++) for (let b = 0; b < B; b++) {
      const t = o.total[hr][b], busy = o.busy[hr][b];
      px[hr * B + b] = t ? WF_LUT32[Math.min(255, Math.round(Math.sqrt(busy / t) * 255))] : 0;
    }
    g.putImageData(img, 0, 0);
    fitCanvas(cv, Math.min(2, devicePixelRatio || 1));
    const cg = cv.getContext('2d');
    cg.imageSmoothingEnabled = false;
    cg.clearRect(0, 0, cv.width, cv.height);
    const padL = 34 * (cv.width / cv.clientWidth), padB = 16 * (cv.height / cv.clientHeight);
    cg.drawImage(off, padL, 0, cv.width - padL, cv.height - padB);
    cg.fillStyle = css('--muted'); cg.font = `${10 * (cv.width / cv.clientWidth)}px ${css('--mono')}`;
    for (let hr = 0; hr < 24; hr += 6) cg.fillText(String(hr).padStart(2, '0') + 'h', 2, (hr + 0.8) / 24 * (cv.height - padB));
    for (let f = 100e6; f < o.start_hz + B * o.bucket_hz; f += 200e6) {
      const x = padL + (f - o.start_hz) / (B * o.bucket_hz) * (cv.width - padL);
      cg.fillText((f / 1e6) + '', x - 8, cv.height - 3);
    }
    this.occGeom = { padL, padB, B };
    const n = o.total.reduce((s, r) => s + Math.max(...r), 0);
    $('sc-occ-note').textContent = `How often each 1 MHz slice was busy, by hour of day (${o.tz}); brighter is busier. ${n} sweeps folded in.`;
  },
  occHover(e) {
    const o = this.occ, gm = this.occGeom; if (!o || !gm) return;
    const cv = e.target, r = cv.getBoundingClientRect(), sx = cv.width / r.width;
    const x = (e.clientX - r.left) * sx - gm.padL, y = (e.clientY - r.top) * sx;
    if (x < 0) return;
    const b = Math.floor(x / (cv.width - gm.padL) * gm.B), hr = Math.floor(y / (cv.height - gm.padB) * 24);
    if (b < 0 || b >= gm.B || hr < 0 || hr > 23) return;
    const t = o.total[hr][b], busy = o.busy[hr][b], tip = $('sc-occ-tip');
    tip.textContent = `${((o.start_hz + b * o.bucket_hz) / 1e6).toFixed(0)}–${((o.start_hz + (b + 1) * o.bucket_hz) / 1e6).toFixed(0)} MHz · ${String(hr).padStart(2, '0')}:00 · busy ${t ? Math.round(busy / t * 100) : 0}% of ${t} sweeps`;
    tip.hidden = false; tip.style.left = Math.min(e.clientX - r.left + 12, r.width - tip.offsetWidth - 4) + 'px';
  },
  drawRows() {
    const rows = this.rows, cv = $('sc-rows');
    if (!rows.length) { $('sc-rows-note').textContent = 'No mapping sweeps in the last 24 h.'; return; }
    const n = rows[0].bins, off = document.createElement('canvas'); off.width = n; off.height = rows.length;
    const g = off.getContext('2d'), img = g.createImageData(n, rows.length), px = new Uint32Array(img.data.buffer);
    // dB range from the data: 5th to 99.5th percentile.
    const all = [];
    const dec = rows.map(r => { const b = atob(r.data), a = new Float32Array(b.length); for (let i = 0; i < b.length; i++) { a[i] = r.db_min + b.charCodeAt(i) * r.db_step; if (i % 7 === 0) all.push(a[i]); } return a; });
    all.sort((a, b) => a - b);
    const lo = all[Math.floor(all.length * 0.05)], hi = all[Math.floor(all.length * 0.995)];
    dec.forEach((a, j) => { const y = rows.length - 1 - j; for (let i = 0; i < n && i < a.length; i++) px[y * n + i] = WF_LUT32[Math.max(0, Math.min(255, Math.round((a[i] - lo) / (hi - lo) * 255)))]; });
    g.putImageData(img, 0, 0);
    fitCanvas(cv, Math.min(2, devicePixelRatio || 1));
    const cg = cv.getContext('2d'); cg.imageSmoothingEnabled = true;
    cg.drawImage(off, 0, 0, cv.width, cv.height);
    const r0 = rows[0];
    $('sc-rows-note').textContent = `${rows.length} sweeps, ${fmtF(r0.start_hz)} – ${fmtF(r0.stop_hz)}, newest at the top (${fmtDT(rows.at(-1).t)} … ${fmtDT(rows[0].t)}), color ${lo.toFixed(0)} to ${hi.toFixed(0)} dB.`;
  },
  changes() {
    const c = this.chg, el = $('sc-chg'); if (!el) return;
    if (!c?.sweeps) { $('sc-chg-note').textContent = 'Needs at least 8 mapping sweeps.'; el.replaceChildren(); return; }
    const kindPill = { appeared: ['appeared', 'ok'], gone: ['gone quiet', 'warn'], stronger: ['stronger', ''], weaker: ['weaker', ''] };
    $('sc-chg-note').replaceChildren(`Frequencies whose level changed for good over the last 7 days (${c.sweeps} sweeps, ${c.candidate_bins} bins that ever stood out). Not how busy a channel is, but when it changed: a carrier that came up and stayed, or went away. `, mathHelp('bocpd'));
    const list = (c.changes || []).slice(0, 60);
    el.replaceChildren(h('thead', {}, h('tr', {}, ...['Frequency', 'Change', 'When', 'Before', 'After', 'Sure', ''].map(x => h('th', {}, x)))),
      h('tbody', {}, ...(list.length ? list.map(x => h('tr', {},
        h('td', { class: 'mono' }, fmtF(x.freq_hz), x.width_hz > 100000 ? h('span', { class: 'small muted' }, ` (${x.width_hz / 1000} kHz)`) : ''),
        h('td', {}, pill(...(kindPill[x.kind] || [x.kind, '']))), h('td', {}, fmtDT(x.t), h('div', { class: 'small muted' }, 'after ' + fmtDT(x.prev))),
        h('td', { class: 'mono' }, fx(x.before_db, 1) + ' dB'), h('td', { class: 'mono' }, fx(x.after_db, 1) + ' dB'), h('td', { class: 'mono' }, Math.round(x.p * 100) + '%'),
        h('td', { class: 'small' }, x.name || '', x.spur_suspect ? pill('likely spur', 'warn') : '')))
        : [h('tr', {}, h('td', { colspan: 7, class: 'muted' }, 'No lasting changes found.'))])));
  },
  discovered() {
    const list = (this.disc || []).slice().sort((a, b) => b.max_snr_db - a.max_snr_db);
    $('sc-disc').replaceChildren(h('thead', {}, h('tr', {}, h('th', {}, 'Frequency'), h('th', {}, 'Best SNR'), h('th', {}, 'Seen'), h('th', {}, 'First'), h('th', {}, 'Last'), h('th', {}, ''))),
      h('tbody', {}, ...(list.length ? list.map(x => h('tr', {},
        h('td', { class: 'mono' }, fmtF(x.freq_hz)), h('td', {}, x.max_snr_db.toFixed(1) + ' dB'), h('td', {}, x.count + '×'),
        h('td', {}, fmtDT(x.first_seen)), h('td', {}, ago(x.last_seen)), h('td', {}, x.spur_suspect ? pill('likely spur', 'warn') : '')))
        : [h('tr', {}, h('td', { colspan: 6, class: 'muted' }, 'No unlisted carriers found yet.'))])));
  },
});

// ================================================================== signals
view('signals', {
  enter() {
    if (!this.init) {
      this.init = true;
      $('sg-form').onsubmit = (e) => { e.preventDefault(); this.search(); };
      this.loadStats();
      this.search();
    }
  },
  async loadStats() {
    try { this.stats = await api('api/freqdb/stats'); } catch (e) { $('sg-stats').replaceChildren(h('div', { class: 'empty' }, 'Scanner unreachable: ' + e.message)); return; }
    const st = this.stats.stats || {}, cats = Object.entries(st.by_category || {}).sort((a, b) => b[1] - a[1]), max = cats[0]?.[1] || 1;
    const sel = $('sg-cat');
    sel.replaceChildren(h('option', { value: '' }, 'all categories'), ...cats.map(([c, n]) => h('option', { value: c }, `${c.replace(/_/g, ' ')} (${n.toLocaleString()})`)));
    $('sg-stats').replaceChildren(
      h('div', { class: 'statrow' },
        h('div', {}, h('div', { class: 'v' }, (st.total || 0).toLocaleString()), h('div', { class: 'k' }, 'signals in the database')),
        h('div', {}, h('div', { class: 'v' }, (st.receivable || 0).toLocaleString()), h('div', { class: 'k' }, 'receivable by an R820T')),
        h('div', {}, h('div', { class: 'v' }, st.built ? ago(st.built) : '—'), h('div', { class: 'k' }, 'last rebuilt'))),
      h('div', { class: 'bars' }, ...cats.map(([c, n]) => h('div', { class: 'bar clickable', onclick: () => { sel.value = c; this.search(); } },
        h('span', { class: 'bl' }, c.replace(/_/g, ' ')), h('span', { class: 'bt' }, h('i', { style: `width:${Math.max(0.5, Math.log10(n + 1) / Math.log10(max + 1) * 100)}%;background:${FDB_CAT[c] || '#6b7280'}` })), h('span', { class: 'bn' }, n.toLocaleString())))),
      h('div', { class: 'small muted', style: 'margin-top:8px' }, Object.entries(this.stats.stats?.sources || {}).map(([k, s]) => `${k}: ${s.count?.toLocaleString() ?? 0}${s.error ? ' (' + s.error + ')' : ''}`).join(' · ')));
  },
  async search() {
    const q = new URLSearchParams({ limit: 300 });
    const text = $('sg-q').value.trim(); if (text) q.set('q', text);
    if ($('sg-cat').value) q.set('cat', $('sg-cat').value);
    if ($('sg-recv').checked) q.set('receivable', '1');
    const r = +$('sg-radius').value; if (r > 0) q.set('radius_km', r);
    q.set('sort', 'distance');
    $('sg-count').textContent = 'searching…';
    let rows = [];
    try { rows = await api('api/freqdb/search?' + q); } catch (e) { $('sg-count').textContent = e.message; return; }
    $('sg-count').textContent = `${rows.length}${rows.length === 300 ? '+' : ''} signals`;
    $('sg-table').tBodies[0].replaceChildren(...(rows.length ? rows.map(s => {
      const hd = s.heard, pct = hd?.checks ? hd.heard / hd.checks : null;
      return h('tr', { class: 'clickable', onclick: () => openDetail('signal', s.id) },
        h('td', { class: 'mono' }, fmtF(s.freq_hz)),
        h('td', {}, h('b', {}, s.name || s.callsign || '—'), s.city ? h('span', { class: 'small muted' }, ` ${s.city}${s.state ? ', ' + s.state : ''}`) : ''),
        h('td', {}, catChip(s.category)), h('td', {}, s.mode || ''),
        h('td', {}, s.dist_km != null ? Math.round(s.dist_km) + ' km' : ''),
        h('td', {}, hd ? h('span', { class: 'heardcell' }, h('span', { class: 'hb' }, h('i', { style: `width:${(pct || 0) * 100}%` })), `${hd.last_snr_db?.toFixed(1)} dB · ${Math.round((pct || 0) * 100)}%`) : h('span', { class: 'muted' }, 'not checked')));
    }) : [h('tr', {}, h('td', { colspan: 6, class: 'muted' }, 'No match.'))]));
  },
});
DETAIL.signal = async (id) => {
  const s = await api('api/freqdb/signal?id=' + encodeURIComponent(id));
  const sig = s.signal || s, hd = s.heard || sig.heard;
  $('d-title').replaceChildren(catChip(sig.category), ' ', `${fmtF(sig.freq_hz)} · ${sig.name || sig.callsign || ''}`);
  const home = homePos();
  const mapEl = sig.has_loc ? detailMap('short') : null;
  $('d-body').replaceChildren(h('div', { class: 'd-grid' },
    section('Signal', dl([['Frequency', fmtF(sig.freq_hz)], ['Mode', sig.mode], ['Bandwidth', sig.bandwidth_hz ? (sig.bandwidth_hz / 1000).toFixed(1) + ' kHz' : null],
      ['Category', sig.category], ['Callsign', sig.callsign], ['Location', [sig.city, sig.state, sig.country].filter(Boolean).join(', ')],
      ['Distance', sig.dist_km != null ? Math.round(sig.dist_km) + ' km' : home && sig.has_loc ? Math.round(distKm(home[0], home[1], sig.lat, sig.lon)) + ' km' : null],
      ['ERP', sig.erp_kw ? sig.erp_kw + ' kW' : null], ['Status', sig.status], ['Notes', sig.notes], ['Source', sig.source], ['Updated', sig.updated ? fmtDT(sig.updated) : null]])),
    section('Heard here', hd ? dl([['Last checked', fmtDT(hd.last_checked)], ['Last heard', isZero(hd.last_heard) ? 'never' : fmtDT(hd.last_heard)],
      ['Last SNR', hd.last_snr_db?.toFixed(1) + ' dB'], ['Best SNR', hd.best_snr_db?.toFixed(1) + ' dB'], ['Heard', `${hd.heard} of ${hd.checks} checks (${hd.checks ? Math.round(hd.heard / hd.checks * 100) : 0}%)`]])
      : h('p', { class: 'muted' }, 'The scanner hasn’t checked this one. It’s probably outside the scan radius or categories.'))),
    mapEl ? section('Where', mapEl) : '',
    section('Raw', h('pre', { class: 'd-raw small mono' }, JSON.stringify(s, null, 2))));
  if (mapEl) whenMap(mapEl, (m) => {
    L.circleMarker([sig.lat, sig.lon], { radius: 7, color: '#fff', weight: 2, fillColor: FDB_CAT[sig.category] || '#f2a33a', fillOpacity: 1 }).bindTooltip(sig.callsign || sig.name || '', { permanent: true, direction: 'right', className: 'sat-label' }).addTo(m);
    if (home) { stationMarker(m, home, L.layerGroup().addTo(m)); L.polyline([home, [sig.lat, sig.lon]], { color: '#f2a33a', weight: 1.5, dashArray: '4 6' }).addTo(m); m.fitBounds([home, [sig.lat, sig.lon]], { padding: [40, 40], maxZoom: 10 }); }
    else m.setView([sig.lat, sig.lon], 8);
  });
};
DETAIL.hit = async (id) => {
  let x = (LIVE.hits || []).find(y => y.id === id);
  if (!x) { await loadHits(500); x = LIVE.hits.find(y => y.id === id); }
  if (!x) throw new Error('not in the recent log');
  $('d-title').replaceChildren(catChip(x.category), ' ', `${fmtF(x.freq_hz)} · ${x.name || 'unlisted carrier'}`);
  $('d-body').replaceChildren(h('div', { class: 'd-grid' },
    section('Capture', dl([['Start', fmtFull(x.start)], ['Duration', `${x.duration_s} s (${x.end_reason})`], ['SDR', x.device], ['Mode', x.mode],
      ['SNR', `${x.snr_db?.toFixed(1)} dB (peak ${x.peak_snr_db?.toFixed(1)} dB)`], ['Why', x.source], ['Position', x.lat ? `${x.lat.toFixed(4)}, ${x.lon.toFixed(4)}` : null]])),
    section('Database match', x.match ? dl([['Name', x.match.name], ['Callsign', x.match.callsign], ['Notes', x.match.notes], ['Source', x.match.source],
      ['Details', x.match.id ? link('open signal', 'signal', x.match.id) : null]]) : h('p', { class: 'muted' }, 'No database entry: an unlisted carrier.'))),
    typeof digiSection === 'function' ? digiSection(x) : '',
    typeof vadSection === 'function' ? vadSection(x) : '',
    typeof spkSection === 'function' && !x.digital ? spkSection(x) : '',
    typeof callSection === 'function' ? callSection(x) : '',
    section(x.digital ? 'Decoded' : 'Transcript', x.digital ? (x.transcript ? h('blockquote', { class: 'tx' }, x.transcript) : h('p', { class: 'muted' }, x.transcript_status || 'none')) : txBlock(x)),
    x.audio ? section('Audio', h('div', { class: 'row gap' }, playBtn('api/scanner/audio/' + encodeURIComponent(x.audio), `${fmtF(x.freq_hz)} ${x.name || ''} · ${fmtDT(x.start)}`), h('a', { href: 'api/scanner/audio/' + encodeURIComponent(x.audio), download: x.audio, class: 'small' }, x.audio.endsWith('.flac') ? 'download FLAC' : 'download WAV'),
      keepStar(x, true)), h('p', { class: 'small muted' }, 'Clip audio is deleted after 30 days unless you star it or the voice is a speaker you have named. The transcript and measurements stay either way.'))
      : x.audio_removed ? section('Audio', h('p', { class: 'muted' }, `The audio was removed${x.audio_removed_at ? ' on ' + fmtDT(x.audio_removed_at) : ''} (${x.audio_removed}). Everything else about this transmission is kept.`)) : '');
};

// ---------- keep star (scanner retention.go) ----------
// A starred clip's audio is never deleted. The star is saved on the node
// (LAN only) and shows on the hit card, the hit detail and the Listen dock.
const STAR_PATH = 'M12 2.8l2.8 5.9 6.4.8-4.7 4.4 1.2 6.4L12 17.2l-5.7 3.1 1.2-6.4-4.7-4.4 6.4-.8z';
function keepStar(x, label) {
  const on = !!x.keep;
  const b = h('button', { class: 'keepstar' + (on ? ' on' : '') + (label ? ' lbl' : ''), type: 'button', 'data-hit': x.id, 'aria-pressed': String(on),
    title: on ? 'Starred: this clip’s audio is kept. Tap to unstar.' : 'Star to keep this clip’s audio past 30 days',
    onclick: (e) => { e.stopPropagation(); setKeep(x.id, !x.keep); } },
    svg('svg', { viewBox: '0 0 24 24', 'aria-hidden': 'true' }, svg('path', { d: STAR_PATH })), label ? h('span', {}, on ? 'Kept' : 'Keep') : '');
  return b;
}
async function setKeep(id, keep) {
  let res;
  try {
    res = await api('api/scanner/hits/' + encodeURIComponent(id) + '/keep', { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ keep }) });
  } catch (e) { toastKeep('Couldn’t save the star: ' + e.message.replace(/^\d+ /, '')); return; }
  for (const l of [LIVE.hits || []]) for (const y of l) if (y.id === id) y.keep = res.keep;
  for (const b of document.querySelectorAll(`.keepstar[data-hit="${CSS.escape(id)}"]`)) {
    b.classList.toggle('on', !!res.keep); b.setAttribute('aria-pressed', String(!!res.keep));
    b.title = res.keep ? 'Starred: this clip’s audio is kept. Tap to unstar.' : 'Star to keep this clip’s audio past 30 days';
    const t = b.querySelector('span'); if (t) t.textContent = res.keep ? 'Kept' : 'Keep';
  }
}
function toastKeep(t) { const m = $('au-msg'); if (m) m.textContent = t; else alert(t); }
// The Listen dock's clip player (audio.js) gets a star for scanner clips.
window.addEventListener('load', () => {
  if (typeof AUDIO !== 'object' || !AUDIO.renderClip) return;
  const orig = AUDIO.renderClip;
  AUDIO.renderClip = function (...a) {
    const r = orig.apply(this, a);
    const host = $('au-clip'), m = this.clipInfo?.url?.match(/api\/scanner\/audio\/([^?]+)$/);
    host?.querySelector('.keepstar')?.remove();
    if (host && m) {
      const id = decodeURIComponent(m[1]).replace(/(-voice)?\.(wav|flac|wav\.zst)$/, '');
      const x = (LIVE.hits || []).find(y => y.id === id) || { id, keep: false };
      (host.querySelector('.au-cliprow') || host).append(keepStar(x, true));
    }
    return r;
  };
});

// =================================================================== passes
view('passes', {
  enter() {
    this.every(async () => { await loadSched(); this.schedule(); }, 30000);
    this.every(() => this.loadRecs(), 30000);
    if (!this.targets) api('api/rec/targets').then(t => { this.targets = t; this.renderTargets(); }).catch(() => { });
    loadImages().then(() => this.gallery());
  },
  render() { if (S.images.length !== this.nImages) { this.nImages = S.images.length; this.gallery(); } },
  async loadRecs() {
    try { LIVE.recs = await api('api/rec/recordings'); this.err = null; } catch (e) { this.err = e.message; }
    this.recs();
  },
  schedule() {
    const now = Date.now(), t0 = now - 2 * 3600e3, t1 = now + 24 * 3600e3, xs = (t) => Math.max(0, Math.min(100, (new Date(t) - t0) / (t1 - t0) * 100));
    const ps = (LIVE.sched || []).filter(p => new Date(p.los) > t0 && new Date(p.aos) < t1);
    const by = new Map();
    for (const p of ps) { if (!by.has(p.name)) by.set(p.name, []); by.get(p.name).push(p); }
    const ticks = [];
    for (let t = Math.ceil(t0 / 3600e3 / 3) * 3 * 3600e3; t < t1; t += 3 * 3600e3) ticks.push(h('span', { style: `left:${xs(t)}%` }, fmtTime(t)));
    $('ps-timeline').replaceChildren(ps.length ? h('div', { class: 'tl-inner' }, h('div', { class: 'tl-axis' }, ...ticks),
      h('div', { style: 'position:relative' }, h('div', { style: 'position:absolute;inset:0 0 0 150px' }, h('div', { class: 'tl-now', style: `left:${xs(now)}%` })),
        ...[...by.entries()].map(([name, list]) => h('div', { class: 'tl-row' }, h('div', { class: 'tl-name' }, name),
          h('div', { class: 'tl-track' }, ...list.map(p => h('button', {
            class: 'tl-bar' + (p.chosen ? '' : ' skipped'), title: `${p.name} ${fmtDT(p.aos)} · max ${p.max_el}° · ${p.status}${p.note ? ' · ' + p.note : ''}`,
            style: `left:${xs(p.aos)}%;width:${Math.max(0.3, xs(p.los) - xs(p.aos))}%;background:${pipeColor(p.pipeline)};opacity:${p.chosen ? 0.4 + 0.6 * Math.min(1, p.max_el / 60) : 0.25}`,
            onclick: () => openDetail('pass', p.norad, p.aos),
          })))))))
      : h('div', { class: 'empty' }, LIVE.schedErr ? 'Recorder unreachable: ' + LIVE.schedErr : 'No passes in the next 24 h.'));
    const up = ps.filter(p => new Date(p.los) > now).slice(0, 14);
    $('ps-table').tBodies[0].replaceChildren(...up.map(p => h('tr', { class: 'clickable', onclick: () => openDetail('pass', p.norad, p.aos) },
      h('td', {}, h('b', {}, p.name)), h('td', {}, h('span', { class: 'chip', style: `--c:${pipeColor(p.pipeline)}` }, p.pipeline)),
      h('td', {}, `${fmtDT(p.aos)} · ${until(p.aos)}`), h('td', {}, p.max_el + '°'), h('td', { class: 'mono' }, fmtF(p.freq_hz)),
      h('td', {}, p.chosen ? pill(p.status, p.status === 'recording' ? 'bad' : 'info') : h('span', { class: 'small muted' }, p.note || 'skipped')))));
  },
  recs() {
    const list = (LIVE.recs || []).slice(0, 40);
    $('ps-recs').replaceChildren(...(list.length ? list.map(r => {
      const dur = (new Date(r.los) - new Date(r.aos)) / 1000, recStart = new Date(r.started || r.aos);
      const offs = (recStart - new Date(r.aos)) / 1000;
      const bar = svg('svg', { viewBox: '0 0 1000 26', class: 'heardbar', preserveAspectRatio: 'none' },
        svg('rect', { x: 0, y: 9, width: 1000, height: 8, rx: 4, class: 'hb-bg' }));
      for (const w of r.heard || []) {
        const x0 = (w.start_s + offs) / dur * 1000, x1 = (w.end_s + offs) / dur * 1000, depth = Math.min(1, Math.abs(w.drop_db) / 3);
        bar.append(svg('rect', { x: x0, y: 4, width: Math.max(4, x1 - x0), height: 18, rx: 3, fill: 'var(--ok)', opacity: (0.35 + 0.65 * depth).toFixed(2) }));
      }
      const ok = r.status === 'done', imgs = r.products > 0;
      const marks = (r.heard || []).map(w => ({ from: w.start_s, to: w.end_s, label: `carrier ${w.drop_db.toFixed(2)} dB` }));
      const files = (r.audio || []).map(f => h('span', { class: 'recfile' }, playBtn('api/rec/audio/' + encodeURIComponent(f), `${r.name} pass ${fmtDT(r.aos)} · ${f}`, marks), h('span', { class: 'small muted mono' }, f.replace(/^.*-(\d+k)\.(wav|flac|wav\.zst)$/, '$1 channel').replace(/\.(wav|flac|wav\.zst)$/, ''))));
      return h('div', { class: 'rec' + (imgs ? ' won' : '') },
        h('div', { class: 'rec-h' }, h('b', {}, r.name), h('span', { class: 'chip', style: `--c:${pipeColor(r.kind)}` }, r.kind),
          h('span', { class: 'small muted' }, `${fmtDT(r.aos)} · max ${r.max_el_deg}° · ${fmtF(r.freq_hz)}${r.bytes ? ' · ' + fmtBytes(r.bytes) : ''}`),
          pill(imgs ? `${r.products} image${r.products > 1 ? 's' : ''}` : r.status, imgs ? 'ok' : ok ? '' : r.status === 'failed' ? 'bad' : 'info')),
        r.heard?.length ? h('div', { class: 'rec-heard' }, bar, h('div', { class: 'small muted' }, 'Carrier heard (FM quieting): ' + r.heard.map(w => `${fmtTime(new Date(recStart.getTime() + w.start_s * 1000))} for ${Math.round(w.end_s - w.start_s)} s at ${w.drop_db.toFixed(2)} dB`).join(' · ')))
          : r.kind === 'sstv' && ok ? h('div', { class: 'small muted' }, 'No carrier detected.') : '',
        files.length ? h('div', { class: 'recfiles' }, ...files) : '',
        r.audio_removed ? h('div', { class: 'small muted' }, `Audio removed${r.removed_at ? ' on ' + fmtDT(r.removed_at) : ''}: ${r.audio_removed}${r.removed_bytes ? ` (${fmtBytes(r.removed_bytes)} freed)` : ''}. The pass record stays.`)
          : r.retention && files.length ? h('div', { class: 'small muted' }, r.retention.keep ? `Audio kept: ${r.retention.reason}.` : `Audio will be deleted ${fmtDT(r.retention.delete_at)}: ${r.retention.reason}.`) : '',
        r.error ? h('div', { class: 'small', style: 'color:var(--bad)' }, r.error) : '');
    }) : [h('div', { class: 'empty' }, this.err ? 'Can’t reach the recorder: ' + this.err : 'No recordings yet. They show up here after the recorder catches a scheduled pass.')]));
  },
  gallery() {
    const el = $('ps-gallery'); if (!el) return;
    el.replaceChildren(...(S.images.length ? S.images.map(im => h('figure', { class: 'clickable', onclick: () => openDetail('image', im.file) },
      h('img', { src: 'images/' + im.file, loading: 'lazy', alt: `${im.mode || im.product} image` }),
      h('figcaption', {}, h('b', {}, im.sat || 'ISS'), ` · ${im.mode || im.product || ''} · ${fmtDT(im.received)}${im.pass_max_el ? ` · ${im.pass_max_el}°` : ''}`)))
      : [h('div', { class: 'empty' }, 'Nothing decoded yet.')]));
  },
  renderTargets() {
    const t = this.targets; if (!t) return;
    $('ps-targets').replaceChildren(
      h('table', { class: 'tbl' }, h('thead', {}, h('tr', {}, h('th', {}, 'Recorded'), h('th', {}, 'Kind'), h('th', {}, 'Downlink'), h('th', {}, 'Min el'), h('th', {}, ''))),
        h('tbody', {}, ...(t.targets || []).map(x => h('tr', {}, h('td', {}, h('b', {}, x.name)), h('td', {}, h('span', { class: 'chip', style: `--c:${pipeColor(x.kind)}` }, x.kind)),
          h('td', { class: 'mono' }, fmtF(x.freq_hz)), h('td', {}, x.min_el + '°'), h('td', { class: 'small muted' }, x.note || ''))))),
      h('h3', { class: 'subh' }, 'Out of reach for this hardware'),
      h('ul', { class: 'nr' }, ...(t.not_receivable || []).map(x => h('li', {}, h('b', {}, x.name), h('span', { class: 'muted' }, ': ' + x.reason)))));
  },
});

// ================================================================== storage
const DU_CATS = [
  ['iq', 'SDR IQ recordings', '#38bdf8'], ['audio', 'Audio', '#22d3ee'], ['image', 'Images', '#f472b6'],
  ['volume', 'Docker volumes', '#4f8cff'], ['build', 'Docker build cache', '#ff9f43'], ['layers', 'Container images', '#a66bff'],
  ['containers', 'Container logs & state', '#ffd166'], ['logs', 'System logs', '#e0b04a'], ['cache', 'Package caches', '#2ec4b6'],
  ['programs', 'Programs & libraries', '#5ad17a'], ['boot', 'Kernel & boot', '#ff5c7a'], ['home', 'Home folders', '#ff7ac6'],
  ['other', 'Other', '#8a94b8'], ['small', 'Small items', '#565d78'],
];
const DU_COLOR = Object.fromEntries(DU_CATS.map(([k, , c]) => [k, hexRGB(c)]));
function duCategory(path) {
  const leaf = path.at(-1);
  // Folded small items take their folder's color (thousands of small layer
  // files are still "container images"); only top-level crumbs stay gray.
  if (leaf.other) return path.length > 2 ? duCategory(path.slice(0, -1)) : 'small';
  const names = path.slice(1).map(n => n.name), p = '/' + names.join('/');
  // compressed copies (x.cu8.zst, x.wav.zst) count as what they hold
  const ext = (leaf.name.replace(/\.zst$/i, '').match(/\.([a-z0-9]+)$/i)?.[1] || '').toLowerCase();
  if (!leaf.dir && ['cu8', 'cs8', 'cs16', 'iq', 'raw', 'cf32', 'u8'].includes(ext)) return 'iq';
  if (!leaf.dir && ['wav', 'flac', 'ogg', 'mp3'].includes(ext)) return 'audio';
  if (!leaf.dir && ['png', 'jpg', 'jpeg', 'webp'].includes(ext)) return 'image';
  if (p.startsWith('/var/lib/docker/volumes')) return 'volume';
  if (p.startsWith('/var/lib/docker/buildkit')) return 'build';
  if (p.startsWith('/var/lib/containerd') || p.startsWith('/var/lib/docker/overlay2') || p.startsWith('/var/lib/docker/image')) return 'layers';
  if (p.startsWith('/var/lib/docker/containers')) return 'containers';
  if (p.startsWith('/var/log')) return 'logs';
  if (p.startsWith('/var/cache') || p.startsWith('/var/lib/apt') || p.startsWith('/var/lib/dpkg')) return 'cache';
  if (/^\/(usr|opt|bin|sbin|lib|lib64|etc|snap)(\/|$)/.test(p)) return /modules|firmware/.test(p) ? 'boot' : 'programs';
  if (p.startsWith('/boot')) return 'boot';
  if (/^\/(home|root)(\/|$)/.test(p)) return 'home';
  return 'other';
}
const duName = (n) => n.label || n.name;
view('storage', {
  enter() {
    if (!this.init) {
      this.init = true;
      this.tm = new Treemap($('du-map'));
      const cv = $('du-map');
      cv.addEventListener('mousemove', (e) => this.hover(e));
      cv.addEventListener('mouseleave', () => { $('du-tip').hidden = true; this.tm.highlight(null); });
      cv.addEventListener('click', (e) => this.zoom(e));
      $('du-refresh').onclick = () => this.load(true);
      new ResizeObserver(() => { if (this.on && this.cur()) this.draw(); }).observe(cv);
    }
    this.every(() => this.load(), 60000);
    this.every(() => this.loadLossless(), 15000);
    this.every(() => this.loadRetention(), 60000);
  },
  // What gets kept (retention.go on the node): the rules in plain words,
  // the settings (changed with env vars), and per file what happens next.
  async loadRetention() {
    let card = $('rt-card');
    if (!card) {
      card = h('div', { class: 'card', id: 'rt-card' }, h('h2', {}, 'What gets kept ', h('span', { class: 'pill', id: 'rt-state' }, '…')),
        h('p', { class: 'small muted' }, 'Recordings that caught nothing are deleted after a while so the disk keeps room for the ones that did. Nothing is deleted near a satellite pass or while a recording or decode is using it, and the record of every pass and transmission stays: only the sound or IQ goes.'),
        h('div', { id: 'rt-body' }));
      $('ll-list').closest('.card').after(card);
    }
    let svcs;
    try { svcs = await api('api/retention'); } catch (e) { $('rt-state').textContent = 'unavailable'; $('rt-state').className = 'pill bad'; return; }
    let freed = 0, would = 0, dry = false;
    const row = (title, sub, verdict, cls) => h('div', { class: 'rt-row ' + (cls || '') }, h('div', { class: 'rt-what' }, h('b', {}, title), h('span', { class: 'small muted mono' }, sub)), h('div', { class: 'small rt-why' }, verdict));
    const when = (v, due, dry) => due ? (dry ? `would be deleted now (dry run): ${v.reason}` : `goes in the next round: ${v.reason}`) : `will be deleted ${fmtDT(v.delete_at)}: ${v.reason}`;
    const list = (label, rows, open) => rows.length ? h('details', { class: 'rt-list', open: open || null }, h('summary', {}, label), ...rows) : '';
    const out = [];
    for (const s of svcs) {
      const st = s.status && (typeof s.status === 'string' ? JSON.parse(s.status) : s.status);
      if (!st) { out.push(h('p', { class: 'small muted' }, `${s.name}: ${s.error || 'no report'}`)); continue; }
      freed += st.freed_bytes || 0; would += st.would_free_bytes || 0; dry ||= st.dry_run;
      const blocks = [h('h3', { class: 'subh' }, s.name, st.dry_run ? h('span', { class: 'pill warn' }, 'dry run') : '', st.busy ? h('span', { class: 'small muted' }, ` · waiting: ${st.busy}`) : '')];
      for (const r of st.rules || []) {
        blocks.push(h('div', { class: 'rt-rule' }, h('b', {}, r.label), h('p', { class: 'small' }, r.explain)));
        if (st.items) { // pass recorder: every file under its rule
          const its = st.items.filter(i => i.cat === r.cat), sum = (a) => fmtBytes(a.reduce((n, i) => n + i.bytes, 0));
          const go = its.filter(i => !i.verdict.keep).sort((a, b) => new Date(a.verdict.delete_at) - new Date(b.verdict.delete_at)), keep = its.filter(i => i.verdict.keep);
          const sub = (i) => `${i.aos ? fmtDT(i.aos) + ' · ' : ''}${i.files.map(f => f.replace(/^.*-(\d{8}T\d{6}Z)/, '$1')).join(', ')} · ${fmtBytes(i.bytes)}`;
          blocks.push(list(`Will be deleted: ${go.length} (${sum(go)})`, go.map(i => row(i.sat || i.files[0], sub(i), when(i.verdict, i.due, st.dry_run), i.due ? 'due' : '')), go.some(i => i.due)),
            list(`Kept: ${keep.length} (${sum(keep)})`, keep.map(i => row(i.sat || i.files[0], sub(i), 'kept because ' + i.verdict.reason, 'kept'))));
          if (!its.length) blocks.push(h('p', { class: 'small muted' }, 'No files of this kind on disk.'));
        }
      }
      if (st.next) { // scanner: the soonest to go and the protected ones
        const sub = (i) => `${fmtDT(i.start)}${i.freq_hz ? ' · ' + fmtF(i.freq_hz) : ''} · ${fmtBytes(i.bytes)}`;
        blocks.push(h('p', { class: 'small muted' }, `${(st.clips || 0).toLocaleString()} clips, ${fmtBytes(st.bytes)}. ${st.kept} kept past the limit (${fmtBytes(st.kept_bytes)}).`),
          list(`Next to be deleted (${st.next.length} shown)`, st.next.map(i => row(i.name || 'clip', sub(i), when(i.verdict, i.due, st.dry_run), i.due ? 'due' : '')), st.next.some(i => i.due)),
          list(`Kept: ${st.protected.length}`, st.protected.map(i => row(i.name || 'clip', sub(i), 'kept because ' + i.verdict.reason, 'kept'))));
      }
      blocks.push(h('details', { class: 'rt-list' }, h('summary', {}, 'Settings'),
        ...(st.settings || []).map(x => h('div', { class: 'rt-row' }, h('div', { class: 'rt-what' }, h('b', { class: 'mono' }, x.env), h('span', { class: 'small mono' }, `${x.value}${x.value !== x.default ? ` (default ${x.default})` : ''}`)), h('div', { class: 'small muted rt-why' }, x.what))),
        h('p', { class: 'small muted' }, 'Change these in the node’s compose environment and restart the service.')));
      const log = (st.log || []).slice(-8).reverse();
      if (log.length) blocks.push(h('details', { class: 'rt-list' }, h('summary', {}, 'Recent'),
        ...log.map(a => h('div', { class: 'small rt-log' }, `${fmtDT(a.at)} · ${a.dry_run ? 'would delete' : 'deleted'} ${Array.isArray(a.files) ? a.files.join(', ') : `${a.files} files`} · ${fmtBytes(a.bytes)}${a.reason ? ' · ' + a.reason : ''}`))));
      blocks.push(h('p', { class: 'small muted' }, `Freed so far: ${fmtBytes(st.freed_bytes || 0)}${st.freed_files ? ` in ${st.freed_files} files` : ''}.${st.last_run ? ` Last checked ${ago(st.last_run)}.` : ''}`));
      out.push(h('div', { class: 'rt-svc' }, ...blocks));
    }
    $('rt-body').replaceChildren(...out);
    $('rt-state').textContent = dry ? `dry run · ${fmtBytes(would)} would go` : `${fmtBytes(freed)} freed`;
    $('rt-state').className = 'pill ' + (dry ? 'warn' : 'ok');
  },
  async loadLossless() {
    let svcs;
    try { svcs = await api('api/lossless'); } catch (e) { $('ll-state').textContent = 'unavailable'; $('ll-state').className = 'pill bad'; return; }
    let saved = 0, working = 0, paused = '';
    const rows = [];
    for (const s of svcs) {
      const st = s.status && (typeof s.status === 'string' ? JSON.parse(s.status) : s.status);
      if (!st) { rows.push(h('tr', {}, h('td', {}, h('b', {}, s.name)), h('td', { colspan: 6, class: 'muted' }, s.error || 'no report'))); continue; }
      saved += st.saved_bytes || 0;
      if (st.state === 'working') working++;
      if (st.state === 'paused' && st.reason) paused = st.reason;
      const now = st.state === 'working' ? `working on ${st.current} (${fmtBytes(st.current_bytes)})` : st.state === 'paused' ? `paused: ${st.reason}` : st.reason || st.state;
      rows.push(h('tr', {}, h('td', { colspan: 7 }, h('b', {}, s.name), h('span', { class: 'small muted' }, ` · ${now}`))));
      for (const c of st.categories || []) {
        const ratio = c.before_bytes ? c.after_bytes / c.before_bytes : null;
        rows.push(h('tr', {},
          h('td', {}, c.label, h('div', { class: 'small muted' }, c.what)),
          h('td', { class: 'mono' }, c.converted ? fmtBytes(c.before_bytes) : '—'),
          h('td', { class: 'mono' }, c.converted ? fmtBytes(c.after_bytes) : '—'),
          h('td', { class: 'mono' }, c.converted ? `${fmtBytes(c.before_bytes - c.after_bytes)} (${Math.round((1 - ratio) * 100)}%)` : '—'),
          h('td', { class: 'mono' }, `${(c.converted || 0).toLocaleString()}${c.kept ? ` + ${c.kept.toLocaleString()} as is` : ''}`),
          h('td', { class: 'mono' }, c.pending_files ? `${c.pending_files.toLocaleString()} · ${fmtBytes(c.pending_bytes)}` : 'none'),
          h('td', { class: 'small ' + (c.errors ? 'bad' : 'muted'), title: c.last_error || '' }, c.errors ? `${c.errors} left as is` : '')));
      }
    }
    $('ll-list').replaceChildren(h('thead', {}, h('tr', {}, h('th', {}, 'What'), h('th', {}, 'Before'), h('th', {}, 'After'), h('th', {}, 'Saved'), h('th', {}, 'Files done'), h('th', {}, 'Still to do'), h('th', {}, ''))), h('tbody', {}, ...rows));
    $('ll-state').textContent = `${fmtBytes(saved)} saved`;
    $('ll-state').className = 'pill ' + (working ? 'info' : 'ok');
    $('ll-note').textContent = working ? 'Converting now.' : paused ? `Paused: ${paused}.` : 'Up to date. New files are compressed once they are finished.';
  },
  async load(refresh) {
    try {
      const d = await api('api/disk' + (refresh ? '?refresh=1' : ''));
      if (d.tree) { const first = !this.rep; this.rep = d; if (first || !this.stack) { this.stack = [d.tree]; } else this.stack = this.relocate(d.tree); }
      $('du-state').textContent = d.scanning ? 'scanning…' : d.scanned ? `scanned ${ago(d.scanned)} in ${d.took_s?.toFixed(1)} s` : '';
      $('du-state').className = 'pill ' + (d.scanning ? 'info' : '');
      if (refresh) setTimeout(() => this.load(), 8000);
    } catch (e) {
      $('du-state').textContent = 'unavailable'; $('du-state').className = 'pill bad';
      $('du-df').replaceChildren(h('div', { class: 'empty' }, /404/.test(e.message) ? 'The console has no DISK_URL set. Point it at node-agent to see disk usage here.' : 'node-agent unreachable: ' + e.message));
      return;
    }
    if (this.rep?.tree) this.draw();
  },
  // keep the zoomed directory after a rescan
  relocate(tree) {
    const st = [tree];
    for (const n of this.stack.slice(1)) {
      const c = st.at(-1).children?.find(x => x.name === n.name);
      if (!c) break; st.push(c);
    }
    return st;
  },
  cur() { return this.stack?.at(-1); },
  draw() {
    const rep = this.rep, root = this.cur();
    // df bar, segmented by the biggest categories
    const tot = {};
    const acc = (n, path) => { if (n.children?.length) for (const c of n.children) acc(c, [...path, c]); else { const k = duCategory(path); tot[k] = (tot[k] || 0) + n.size; } };
    acc(rep.tree, [rep.tree]);
    const T = rep.fs_total || rep.tree.size;
    const segs = DU_CATS.filter(([k]) => tot[k] > 0).map(([k, name, c]) => h('i', { title: `${name}: ${fmtBytes(tot[k])}`, style: `width:${tot[k] / T * 100}%;background:${c}` }));
    const unaccounted = Math.max(0, rep.fs_used - rep.tree.size);
    $('du-df').replaceChildren(
      h('div', { class: 'df-top' }, h('b', {}, `${fmtBytes(rep.fs_used)} used`), h('span', { class: 'muted' }, ` of ${fmtBytes(rep.fs_total)} · ${fmtBytes(rep.fs_avail)} free · ${Math.round(rep.fs_used / rep.fs_total * 100)}%`)),
      h('div', { class: 'dfbar' }, ...segs, unaccounted > T * 0.005 ? h('i', { class: 'unk', title: `filesystem overhead / unreadable: ${fmtBytes(unaccounted)}`, style: `width:${unaccounted / T * 100}%` }) : ''));
    $('du-legend').replaceChildren(...DU_CATS.filter(([k]) => tot[k] > 0).map(([k, name, c]) => h('span', {}, h('i', { style: `background:${c}` }), `${name} `, h('b', {}, fmtBytes(tot[k])))));
    $('du-crumbs').replaceChildren(...this.stack.flatMap((n, i) => [i ? h('span', { class: 'muted' }, ' / ') : '',
      h('button', { class: 'crumb' + (i === this.stack.length - 1 ? ' on' : ''), onclick: () => { this.stack = this.stack.slice(0, i + 1); this.draw(); } }, i ? duName(n) : 'disk (/)')]));
    const prefix = this.stack;
    this.tm.render(root, (node, path) => DU_COLOR[duCategory([...prefix.slice(0, -1), ...path])] || DU_COLOR.other);
    const kids = (root.children || []).slice(0, 40);
    $('du-list').replaceChildren(h('thead', {}, h('tr', {}, h('th', {}, 'Name'), h('th', {}, 'Size'), h('th', { style: 'width:40%' }, ''), h('th', {}, 'Files'))),
      h('tbody', {}, ...kids.map(c => h('tr', { class: c.children?.length ? 'clickable' : '', onclick: c.children?.length ? () => { this.stack.push(c); this.draw(); } : null },
        h('td', {}, h('span', { class: 'dot', style: `background:rgb(${(DU_COLOR[duCategory([...this.stack, c])] || DU_COLOR.other).join(',')})` }), duName(c), c.children?.length ? '/' : '', c.label ? h('span', { class: 'small muted' }, ' ' + c.name) : ''),
        h('td', { class: 'mono' }, fmtBytes(c.size)),
        h('td', {}, h('span', { class: 'hb wide' }, h('i', { style: `width:${c.size / (root.size || 1) * 100}%` }))),
        h('td', { class: 'muted' }, c.files?.toLocaleString() || '')))));
    $('du-note').textContent = `Items under ${fmtBytes(rep.min_bytes)} are folded into “small items”. Tap a block to open its folder.${rep.errors ? ` ${rep.errors} paths could not be read.` : ''}`;
  },
  hover(e) {
    const r = e.target.getBoundingClientRect(), hit = this.tm.hit(e.clientX - r.left, e.clientY - r.top);
    const tip = $('du-tip');
    if (!hit) { tip.hidden = true; return; }
    this.tm.highlight(hit);
    const full = [...this.stack.slice(0, -1), ...hit.path];
    const path = '/' + full.slice(1).map(duName).join('/');
    tip.replaceChildren(h('b', {}, path || '/'), h('br'), `${fmtBytes(hit.node.size)} · ${(hit.node.size / (this.rep.fs_used || 1) * 100).toFixed(2)}% of used`,
      hit.node.files > 1 ? ` · ${hit.node.files.toLocaleString()} files` : '', h('br'), h('span', { class: 'muted' }, (DU_CATS.find(([k]) => k === duCategory(full)) || [])[1] || ''));
    tip.hidden = false;
    const x = e.clientX - r.left, y = e.clientY - r.top;
    tip.style.left = Math.min(x + 14, r.width - tip.offsetWidth - 4) + 'px';
    tip.style.top = Math.min(y + 14, r.height - tip.offsetHeight - 4) + 'px';
  },
  zoom(e) {
    const r = e.target.getBoundingClientRect(), hit = this.tm.hit(e.clientX - r.left, e.clientY - r.top);
    if (!hit || hit.path.length < 2) return;
    // open the top-level folder under the current view that contains the click
    const next = hit.path[1];
    if (next.children?.length) { this.stack.push(next); this.draw(); }
  },
});

