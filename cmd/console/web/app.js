'use strict';
// SpectraNode console. State comes from /api/state (latest message per MQTT
// topic) and is kept live by /api/events (SSE). No framework, no build step.

const S = { topics: {}, js8: [], spots: {}, aircraft: [], images: [], config: { links: {}, js8_bands: [] } };
const $ = (id) => document.getElementById(id);

// ---------- helpers ----------
function h(tag, attrs, ...kids) {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (v == null || v === false) continue;
    if (k === 'class') el.className = v;
    else if (k.startsWith('on')) el.addEventListener(k.slice(2), v);
    else el.setAttribute(k, v === true ? '' : v);
  }
  for (const c of kids.flat()) if (c != null && c !== false) el.append(c.nodeType ? c : String(c));
  return el;
}
const P = (t) => S.topics[t]?.payload;
// All times are 24-hour (hourCycle h23), everywhere: use these, never toLocale*String.
const H23 = { hourCycle: 'h23' };
const fmtHM = new Intl.DateTimeFormat([], { ...H23, hour: '2-digit', minute: '2-digit' });
const fmtHMS = new Intl.DateTimeFormat([], { ...H23, hour: '2-digit', minute: '2-digit', second: '2-digit' });
const fmtMDHM = new Intl.DateTimeFormat([], { ...H23, month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' });
const fmtFullF = new Intl.DateTimeFormat([], { ...H23, weekday: 'short', month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit', second: '2-digit' });
const fmtTime = (t) => fmtHM.format(new Date(t));
const fmtTimeS = (t) => fmtHMS.format(new Date(t));
const fmtDT = (t) => fmtMDHM.format(new Date(t));
const fmtKHz = (hz) => hz ? (hz / 1000).toLocaleString(undefined, { minimumFractionDigits: 1, maximumFractionDigits: 1 }) + ' kHz' : '—';
const fmtMHz = (hz) => hz ? (hz / 1e6).toFixed(3) + ' MHz' : '—';
function ago(t) {
  const s = Math.max(0, (Date.now() - new Date(t)) / 1000);
  if (s < 60) return Math.round(s) + 's ago';
  if (s < 3600) return Math.round(s / 60) + 'm ago';
  if (s < 86400) return Math.round(s / 3600) + 'h ago';
  return Math.round(s / 86400) + 'd ago';
}
function until(t) {
  const s = (new Date(t) - Date.now()) / 1000;
  if (s <= 0) return 'now';
  const hh = Math.floor(s / 3600), mm = Math.floor((s % 3600) / 60);
  return hh ? `in ${hh}h ${mm}m` : `in ${mm}m`;
}
function kv(pairs) {
  const d = h('div', { class: 'kv' });
  for (const [k, v] of pairs) if (v != null) d.append(h('div', { class: 'k' }, k), h('div', { class: 'v' }, v));
  return d;
}
function pill(text, kind) { return h('span', { class: 'pill ' + (kind || '') }, text); }
function linkURL(spec) {
  if (!spec) return null;
  if (spec.startsWith(':')) return `${location.protocol}//${location.hostname}${spec}`;
  return spec;
}
function distKm(a, b, c, d) {
  const r = Math.PI / 180, x = Math.sin((c - a) * r / 2) ** 2 + Math.cos(a * r) * Math.cos(c * r) * Math.sin((d - b) * r / 2) ** 2;
  return 12742 * Math.asin(Math.sqrt(x));
}
// In-flight API paths on <html data-pending>, for diagnosing a stuck view.
const PENDING = new Set();
async function api(path, opts) {
  PENDING.add(path); document.documentElement.dataset.pending = [...PENDING].join(' ');
  let r;
  try { r = await fetch(path, opts); } finally { PENDING.delete(path); document.documentElement.dataset.pending = [...PENDING].join(' '); }
  if (!r.ok) throw new Error(`${r.status} ${await r.text()}`);
  return r.json();
}

// ---------- routing ----------
const views = ['home', 'radios', 'spectrum', 'scanner', 'fm', 'tests', 'program', 'lora', 'weather', 'sensors', 'hammap', 'speakers', 'codex', 'aircraft', 'signals', 'passes', 'sky', 'map', 'iss', 'js8', 'hardware', 'storage', 'pointer', 'settings', 'apps'];
let curView = null;
const curName = () => { const v = location.hash.slice(1); return views.includes(v) ? v : 'home'; };
function route() {
  if (location.hash.startsWith('#d/')) return; // a detail panel is open over the current view
  const v = curName();
  for (const name of views) $('v-' + name).classList.toggle('on', name === v);
  for (const a of $('nav').children) a.classList.toggle('on', a.getAttribute('href') === '#' + v);
  const link = [...$('nav').children].find(a => a.getAttribute('href') === '#' + v);
  $('pagetitle').textContent = link ? link.querySelector('span').textContent : '';
  for (const a of $('tabbar').querySelectorAll('a')) a.classList.toggle('on', a.getAttribute('href') === '#' + v);
  $('tab-more').classList.toggle('on', !$('tabbar').querySelector('a.on'));
  navSheet(false);
  if (curView !== v) {
    if (curView) VIEWS[curView]?._leave();
    curView = v;
    const sec = $('v-' + v);                 // cards rise in, a beat apart
    sec.classList.remove('mo-enter'); void sec.offsetWidth; sec.classList.add('mo-enter');
    VIEWS[v]?._enter();
    document.querySelector('main').scrollTo?.(0, 0);
  }
  if (v === 'map') { initMap(); setTimeout(() => map.invalidateSize(), 50); }
  if (v === 'sky') { initSky(); setTimeout(() => skyMap.invalidateSize(), 50); }
  if (v === 'sky' || v === 'iss' || v === 'home' || v === 'pointer') pollSats();
  if (v === 'apps') renderApps();
  if (v === 'spectrum') initSpectrum();
  render();
}
addEventListener('hashchange', route);

// Phones: the rail becomes a sheet behind the tab bar's More button.
function navSheet(open) {
  document.body.classList.toggle('nav-open', open);
  $('navscrim').hidden = !open;
  $('tab-more').setAttribute('aria-expanded', String(open));
  if (open) { AUDIO.setOpen?.(false); $('nav').focus({ preventScroll: true }); }
}
$('tab-more').onclick = () => navSheet(!document.body.classList.contains('nav-open'));
$('navscrim').onclick = () => navSheet(false);
$('tab-listen').onclick = () => { navSheet(false); AUDIO.setOpen(!AUDIO.open); };
addEventListener('keydown', (e) => { if (e.key === 'Escape' && document.body.classList.contains('nav-open')) { navSheet(false); $('tab-more').focus(); } });

// ---------- live data ----------
function connectEvents() {
  const es = new EventSource('api/events');
  const conn = $('conn');
  es.onopen = () => { conn.className = 'conn ok'; conn.querySelector('span').textContent = 'live'; };
  es.onerror = () => { conn.className = 'conn bad'; conn.querySelector('span').textContent = 'reconnecting'; };
  es.onmessage = (m) => {
    const e = JSON.parse(m.data);
    S.topics[e.topic] = e;
    if (e.topic === 'js8/rx/directed' || e.topic === 'js8/rx/activity') {
      S.js8.push(e); if (S.js8.length > 2000) S.js8.splice(0, 500);
    }
    if (e.topic === 'js8/rx/spot' && e.payload.call) S.spots[e.payload.call] = e;
    if (e.topic === 'js8/tx/result') showTxResult(e.payload);
    if (e.topic === 'iss/sstv/image') setTimeout(loadImages, 8000);
    if (e.topic === 'aircraft/alert') aircraftAlert(e.payload);
    if (/scanner\/(hit|transcript)$/.test(e.topic) && typeof airEvent === 'function') airEvent(e);
    if (/^lora\/[^/]+\/ota$/.test(e.topic)) VIEWS.radios?.otaEvent(e.payload);
    scheduleRender();
  };
}
let renderQueued = false;
function scheduleRender() {
  if (renderQueued) return;
  renderQueued = true;
  requestAnimationFrame(() => { renderQueued = false; render(); });
}

async function loadAll() {
  const [state, js8, cfg] = await Promise.all([api('api/state'), api('api/js8?limit=1000'), api('api/config')]);
  S.topics = state; S.config = cfg;
  S.js8 = js8.messages || [];
  for (const s of js8.spots || []) S.spots[s.payload.call] = s;
  renderBands();
  loadImages();
  loadAircraft();
  route();
}
async function loadImages() {
  try { S.images = await api('api/iss/images'); render(); } catch { /* hub offline */ }
}
async function loadAircraft() {
  try { const d = await api('api/aircraft'); S.aircraft = (d.aircraft || []).filter(a => a.seen == null || a.seen < 60); S.acMessages = d.messages; }
  catch { S.aircraft = []; }
  if (VIEWS.aircraft?.on) VIEWS.aircraft.update();
  (S.acHist ||= []).push(S.aircraft.length); if (S.acHist.length > 240) S.acHist.shift();
  if (map) drawAircraft();
  renderTiles();
}
setInterval(loadAircraft, 3000);
setInterval(() => { renderTiles(); if (map) drawISS(); }, 15000);

// ---------- derived ----------
function nodes() {
  const out = {};
  for (const [t, e] of Object.entries(S.topics)) {
    const m = t.match(/^node\/([^/]+)\/(health|gps|status)$/);
    if (m) (out[m[1]] ||= {})[m[2]] = e;
  }
  return out;
}
function homePos() {
  for (const n of Object.values(nodes())) if (n.gps?.payload?.fixed) return [n.gps.payload.lat, n.gps.payload.lon];
  const o = P('iss/sstv/state')?.observer;
  if (o && (o.lat || o.lon)) return [o.lat, o.lon];
  return null;
}

// ---------- render ----------
function render() {
  const v = curName();
  if (v === 'home') { renderTiles(); renderNodes(); renderServices(); renderOverviewJS8(); renderOverviewSSTV(); }
  VIEWS[v]?.render?.();
  if (v === 'iss') renderISS();
  if (v === 'sky') renderSky();
  if (v === 'js8') renderJS8();
  if (v === 'map' && map) { drawISS(); drawSpots(); drawHome(); loadDF(); drawLoraMap(); }
}

function renderTiles() {
  if ($('v-home').classList.contains('on')) renderHomeTiles();
}

function renderNodes() {
  const ns = nodes();
  const el = $('nodes');
  if (!Object.keys(ns).length) { el.replaceChildren(h('div', { class: 'empty' }, 'No node-agent has reported yet.')); return; }
  el.replaceChildren(...Object.entries(ns).sort().map(([name, n]) => {
    const hl = n.health?.payload || {};
    const g = n.gps?.payload;
    const online = n.status?.payload === 'online';
    const thr = hl.throttled;
    const thrText = !thr ? null : thr.under_voltage ? pill('UNDER-VOLTAGE', 'bad') : thr.throttled ? pill('throttled', 'bad')
      : thr.soft_temp_limit ? pill('temp limit', 'warn') : thr.under_voltage_ever || thr.throttled_ever ? pill('throttled earlier', 'warn') : pill('ok', 'ok');
    const temp = hl.temp_c != null ? `${hl.temp_c.toFixed(1)} °C` : null;
    const wifi = hl.wifi?.[0] ? `${hl.wifi[0].signal_dbm} dBm (${hl.wifi[0].iface})` : null;
    return h('div', { class: 'node clickable', onclick: () => openDetail('node', name) },
      h('div', { class: 'title' }, h('span', {}, typeof hwMatchBoard === 'function' && hl.board ? hwIcon(HW[hwMatchBoard(hl.board).id].icon, 'g', 'node-hw') : '', ' ', name), pill(online ? 'online' : 'offline', online ? 'ok' : 'bad')),
      kv([
        ['Temp', temp && h('span', { style: hl.temp_c > 75 ? 'color:var(--bad)' : hl.temp_c > 65 ? 'color:var(--warn)' : '' }, temp)],
        ['Power', thrText],
        ['WiFi', wifi],
        ['Load', hl.load ? `${hl.load.map(x => x.toFixed(2)).join(' ')} (${hl.cpus} cpu)` : null],
        ['Memory', hl.mem_total_mb ? `${hl.mem_avail_mb} / ${hl.mem_total_mb} MB free` : null],
        ['Disk', hl.disk_total_gb ? `${hl.disk_free_gb.toFixed(1)} / ${hl.disk_total_gb.toFixed(1)} GB free` : null],
        ['SDRs', hl.sdrs ? (hl.sdrs.length ? hl.sdrs.map(s => s.serial || s.name || s.path).join(', ') : h('span', { style: 'color:var(--bad)' }, 'none detected')) : null],
        ['GPS', g ? (g.fixed ? `${g.lat.toFixed(5)}, ${g.lon.toFixed(5)} · ${g.sats_used} sats · ${g.moving ? 'moving' : 'parked'}` : 'no fix') : null],
        ['Board', hl.board ? [hl.board.vendor, hl.board.model].filter(Boolean).join(' ') : null],
        ['Uptime', hl.uptime_s ? `${Math.floor(hl.uptime_s / 86400)}d ${Math.floor(hl.uptime_s % 86400 / 3600)}h` : null],
      ]));
  }));
}

function fmtServiceState(s) {
  if (s && typeof s === 'object') {
    if ('connected' in s) {
      const lbl = s.connected ? (s.mode ? String(s.mode) : 'online') : 'offline';
      return [lbl, s.connected ? 'ok' : 'bad'];
    }
    const raw = s.state || s.status;
    if (raw != null) {
      const txt = String(raw);
      return [txt, txt === 'online' || txt === 'ok' ? 'ok' : 'bad'];
    }
    return ['unknown', ''];
  }
  const txt = String(s ?? 'unknown');
  return [txt, txt === 'online' ? 'ok' : 'bad'];
}

function renderServices() {
  const items = Object.entries(S.topics).filter(([t]) => /\/status$/.test(t) && !t.startsWith('node/'))
    .map(([t, e]) => [t.replace(/\/status$/, ''), e.payload]);
  const link = P('js8/link');
  if (link) items.push(['js8call link', link.connected ? 'online' : 'offline']);
  $('services').replaceChildren(...items.sort().map(([n, s]) => {
    const [txt, cls] = fmtServiceState(s);
    return h('div', { class: 'svc' }, h('span', {}, n), pill(txt, cls));
  }));
}

function msgRow(e) {
  const p = e.payload;
  if (e.topic === 'js8/rx/directed') {
    const net = p.group;
    return h('div', { class: 'msg' + (net ? ' net' : '') },
      h('span', { class: 't' }, fmtTime(p.time || e.time)),
      h('span', { class: 'body' }, h('span', { class: 'who' }, p.from), ' → ', h('span', { class: 'to' }, p.to), ' ',
        p.cmd ? h('span', { class: 'muted' }, p.cmd + ' ') : '', stripHeader(p.text, p.from, p.to)),
      h('span', { class: 'snr' }, `${p.snr > 0 ? '+' : ''}${p.snr} dB · ${p.offset_hz} Hz`));
  }
  return h('div', { class: 'msg' },
    h('span', { class: 't' }, fmtTime(p.time || e.time)),
    h('span', { class: 'body mono' }, p.text),
    h('span', { class: 'snr' }, `${p.snr > 0 ? '+' : ''}${p.snr} dB · ${p.offset_hz} Hz`));
}
// JS8Call's TEXT repeats "FROM: TO CMD"; show only the message body.
function stripHeader(text, from, to) {
  let t = (text || '').replace(/\s*♢\s*$/, '').trim();
  const pre = `${from}: ${to}`;
  if (t.startsWith(pre)) t = t.slice(pre.length).trim();
  return t;
}

// setEmpty shows an empty-state line without rebuilding it on every poll
// (rebuilding replays its rise-in animation, which looked like a flicker).
function setEmpty(el, text) {
  if (el.children.length === 1 && el.firstChild.classList?.contains('empty') && el.firstChild.textContent === text) return;
  el.replaceChildren(h('div', { class: 'empty' }, text));
}
function renderOverviewJS8() {
  const msgs = S.js8.filter(e => e.topic === 'js8/rx/directed').slice(-8).reverse();
  if (msgs.length) return $('ov-js8').replaceChildren(...msgs.map(msgRow));
  setEmpty($('ov-js8'), P('js8/link') ? 'No directed traffic yet.' : 'JS8 isn\u2019t set up on this hub yet: it needs an HF receiver (RTL-SDR Blog V4) and the js8 compose profile.');
}
function renderOverviewSSTV() {
  const im = S.images[0];
  $('ov-sstv').replaceChildren(im
    ? h('a', { href: 'images/' + im.file, target: '_blank', rel: 'noopener' },
        h('img', { src: 'images/' + im.file, alt: `${im.mode} SSTV image` }))
    : h('div', { class: 'empty' }, 'No SSTV images yet. They appear after a pass during an ARISS event.'),
    im ? h('div', { class: 'muted small', style: 'margin-top:6px' }, `${fmtDT(im.received)} · ${im.mode} · ${Math.round(im.quality * 100)}% sync`) : '');
}

// ---------- ISS ----------
function renderISS() {
  const st = P('iss/sstv/state');
  const pos = P('iss/position');
  const passes = P('iss/passes') || [];
  const nextPass = st?.next_pass || P('iss/pass/next') || passes.find(p => new Date(p.los) > Date.now()) || passes[0] || null;
  const tleEpoch = st?.tle_epoch || P('iss/tle')?.epoch || pos?.tle_epoch || null;
  const map = { recording: 'bad', waiting: 'info', idle: '', disabled: 'warn' };
  $('iss-state').replaceWith(Object.assign(pill(st?.state || 'offline', map[st?.state] ?? 'bad'), { id: 'iss-state' }));
  $('iss-summary').replaceWith(Object.assign(kv([
    ['Recording', st ? (st.enabled ? 'armed for every usable pass' : 'disarmed') : '—'],
    ['Now', st?.recording ? `pass until ${fmtTime(st.recording.los)} (max ${st.recording.max_el_deg}°)` : null],
    ['Next pass', nextPass ? `${fmtDT(nextPass.aos)} (${until(nextPass.aos)}) · max ${nextPass.max_el_deg}°` : '—'],
    ['ISS', pos ? `el ${pos.el_deg.toFixed(1)}° · az ${pos.az_deg.toFixed(0)}° · ${Math.round(pos.range_km)} km` : '—'],
    ['SSTV downlink', issDownlinkNow()],
    ['Observer', st?.observer ? `${st.observer.lat.toFixed(4)}, ${st.observer.lon.toFixed(4)}` : '—'],
    ['TLE epoch', tleEpoch ? fmtDT(tleEpoch) : '—'],
  ]), { id: 'iss-summary' }));
  const btn = $('iss-toggle');
  btn.textContent = st?.enabled ? 'Disarm recording' : 'Arm recording';
  btn.disabled = !st;
  btn.onclick = async () => {
    btn.disabled = true;
    try { await api(`api/iss/enable?on=${!st.enabled}`, { method: 'POST' }); } catch (e) { alert(e.message); }
  };
  $('passes').tBodies[0].replaceChildren(...(passes.length ? passes.slice(0, 12).map(p => h('tr', { class: 'clickable', onclick: () => openDetail('pass', 25544, p.aos) },
    h('td', {}, fmtDT(p.aos)), h('td', {}, p.max_el_deg + '°'),
    h('td', {}, Math.round((new Date(p.los) - new Date(p.aos)) / 60000) + ' min'),
    h('td', {}, `${p.aos_az_deg}° → ${p.los_az_deg}°`))) : [h('tr', {}, h('td', { colspan: 4, class: 'muted' }, 'No passes predicted yet. It seems to be waiting on TLEs or the station position.'))]));
  $('gallery').replaceChildren(...(S.images.length ? S.images.map(im => h('figure', {},
    h('a', { href: '#d/image/' + encodeURIComponent(im.file), onclick: (ev) => { ev.preventDefault(); openDetail('image', im.file); } }, h('img', { src: 'images/' + im.file, loading: 'lazy', alt: `${im.mode} SSTV image` })),
    h('figcaption', {}, `${fmtDT(im.received)} · ${im.mode} · ${Math.round(im.quality * 100)}% sync · max el ${im.pass_max_el}°`)))
    : [h('div', { class: 'empty' }, 'Nothing decoded yet.')]));
}

// ---------- JS8 ----------
let js8Filter = 'directed';
$('js8-filter').addEventListener('click', (ev) => {
  const f = ev.target.dataset?.f; if (!f) return;
  js8Filter = f;
  for (const b of $('js8-filter').children) b.classList.toggle('on', b.dataset.f === f);
  renderJS8();
});
function renderBands() {
  $('bands').replaceChildren(...S.config.js8_bands.map(b => h('button', {
    'data-hz': b.freq_hz, title: fmtKHz(b.freq_hz),
    onclick: async () => { try { await api(`api/hf/freq?hz=${b.freq_hz}`, { method: 'POST' }); } catch (e) { alert(e.message); } },
  }, b.band)));
}
function renderJS8() {
  const hf = P('hf/state'), st = P('js8/station') || {}, link = P('js8/link');
  $('js8-rx').replaceWith(Object.assign(kv([
    ['JS8Call', link ? (link.connected ? pill('connected', 'ok') : pill('not connected', 'bad')) : pill('bridge offline', 'bad')],
    ['Station', st.callsign ? `${st.callsign}${st.grid ? ' · ' + st.grid : ''}` : '—'],
    ['JS8Call dial', st.dial ? fmtKHz(st.dial) : '—'],
    ['SDR', hf ? `${fmtKHz(hf.freq_hz)} ${hf.mode.toUpperCase()} · ${hf.running ? 'running' : 'stopped' + (hf.error ? ': ' + hf.error : '')}` : 'hf-audio offline'],
  ]), { id: 'js8-rx' }));
  for (const b of $('bands').children) b.classList.toggle('on', hf && +b.dataset.hz === hf.freq_hz);

  renderTX();

  let msgs = S.js8;
  if (js8Filter === 'directed') msgs = msgs.filter(e => e.topic === 'js8/rx/directed');
  if (js8Filter === 'nets') {
    const nets = new Set(Object.keys(S.topics).filter(t => t.startsWith('js8/net/')).map(t => '@' + t.slice(8)));
    msgs = msgs.filter(e => e.topic === 'js8/rx/directed' && e.payload.group && (nets.size === 0 || nets.has(String(e.payload.to).toUpperCase())));
  }
  const rows = msgs.slice(-400).reverse();
  if (rows.length) $('js8-feed').replaceChildren(...rows.map(msgRow));
  else setEmpty($('js8-feed'), 'Nothing heard on this filter yet. Try All band text.');

  const heard = Object.values(S.spots).sort((a, b) => new Date(b.time) - new Date(a.time)).slice(0, 200);
  $('heard').tBodies[0].replaceChildren(...(heard.length ? heard.map(e => h('tr', { class: 'clickable', onclick: () => openDetail('station', e.payload.call) },
    h('td', { class: 'mono' }, e.payload.call), h('td', {}, e.payload.position?.grid || ''),
    h('td', {}, `${e.payload.snr} dB`), h('td', {}, fmtKHz(e.payload.freq_hz)), h('td', {}, ago(e.time))))
    : [h('tr', {}, h('td', { colspan: 5, class: 'muted' }, 'No stations heard in the last 24 h.'))]));
}

function renderTX() {
  const cfg = P('js8/tx/config');
  const st = P('js8/station') || {};
  const form = $('tx-form');
  const enabled = !!cfg?.enabled;
  for (const el of form.elements) el.disabled = !enabled;
  const parts = [];
  if (!cfg) parts.push('js8-bridge hasn’t reported its transmit settings yet.');
  else if (!enabled) parts.push('Transmit is off. Set JS8_TX_ENABLED=true once you’re licensed.');
  else {
    parts.push(`Transmitting as ${st.callsign || 'the callsign set in JS8Call'}.`);
    if (cfg.allow_to?.length) parts.push(`Allowed: ${cfg.allow_to.join(', ')}.`);
    if (cfg.ranges?.length) parts.push(`Bands: ${cfg.ranges.map(r => `${(r.lo_hz / 1e6).toFixed(3)}–${(r.hi_hz / 1e6).toFixed(3)} MHz`).join(', ')}.`);
  }
  $('tx-status').textContent = parts.join(' ');
  if (enabled && !$('tx-to').value && cfg.allow_to?.length === 1) $('tx-to').value = cfg.allow_to[0];
}
$('tx-form').addEventListener('submit', async (ev) => {
  ev.preventDefault();
  const to = $('tx-to').value.trim(), text = $('tx-text').value.trim();
  if (!text) return;
  if (!confirm(`Transmit on air?\n\n${to ? to + ' ' : ''}${text}`)) return;
  $('tx-result').textContent = 'Submitting…';
  try { await api('api/js8/tx', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ to, text }) }); }
  catch (e) { $('tx-result').textContent = e.message; }
});
function showTxResult(r) {
  const el = $('tx-result');
  el.style.color = r.ok ? 'var(--ok)' : 'var(--bad)';
  el.textContent = r.ok ? `Queued in JS8Call: ${r.sent}` : r.error;
  if (r.ok) $('tx-text').value = '';
}

// ---------- map ----------
// ---------- theme (auto / dark / light, as in WanderMage) ----------
const THEMES = ['auto', 'dark', 'light'];
function themeIsDark() {
  const t = document.documentElement.dataset.theme;
  return t ? t === 'dark' : matchMedia('(prefers-color-scheme: dark)').matches;
}
function setTheme(t) {
  if (t === 'auto') delete document.documentElement.dataset.theme; else document.documentElement.dataset.theme = t;
  try { localStorage.setItem('sn_theme', t); } catch { /* private mode */ }
  $('themebtn').textContent = t[0].toUpperCase() + t.slice(1);
  themeColor();
  for (const m of [map, skyMap]) if (m?._base) m._base.refresh();
  if (location.hash === '#spectrum' && SV.init) drawSpectrum();
}
$('themebtn').onclick = () => {
  let cur = 'auto'; try { cur = localStorage.getItem('sn_theme') || 'auto'; } catch { }
  setTheme(THEMES[(THEMES.indexOf(cur) + 1) % THEMES.length]);
};
try { $('themebtn').textContent = (s => s[0].toUpperCase() + s.slice(1))(localStorage.getItem('sn_theme') || 'auto'); } catch { }
matchMedia('(prefers-color-scheme: dark)').addEventListener('change', () => { themeColor(); for (const m of [map, skyMap]) if (m?._base) m._base.refresh(); });
// Browser and status-bar color follow the top bar, including a forced theme.
function themeColor() {
  const c = getComputedStyle(document.querySelector('.top')).backgroundColor;
  for (const m of document.querySelectorAll('meta[name=theme-color]')) m.content = c;
}
themeColor();

// ---------- installed app (service worker) ----------
// Only over HTTPS (the hub-caddy name); the plain-http LAN address runs
// without it. A new build installs itself (sw.js skipWaiting) and the page
// reloads when nobody's in the middle of something: no dialog or sheet
// open, not typing, no audio playing. At most one reload per 30 s.
function initSW() {
  if (!window.isSecureContext || !('serviceWorker' in navigator)) return;
  const hadController = !!navigator.serviceWorker.controller;
  let pending = false;
  const busy = () => document.querySelector('dialog[open]') || $('al-panel') || document.body.classList.contains('sheet-open') ||
    ['INPUT', 'TEXTAREA', 'SELECT'].includes(document.activeElement?.tagName) || [...document.querySelectorAll('audio')].some(a => !a.paused);
  const tryReload = () => {
    if (!pending) return;
    if (busy()) { setTimeout(tryReload, 5000); return; }
    let last = 0; try { last = +sessionStorage.getItem('sw-reload') || 0; } catch { }
    if (Date.now() - last < 30000) { setTimeout(tryReload, 30000 - (Date.now() - last)); return; }
    try { sessionStorage.setItem('sw-reload', Date.now()); } catch { }
    location.reload();
  };
  navigator.serviceWorker.addEventListener('controllerchange', () => { if (hadController) { pending = true; tryReload(); } });
  $('swbar')?.remove();
  navigator.serviceWorker.register('sw.js').then((reg) => {
    reg.waiting?.postMessage('skipWaiting');   // a build installed by the old ask-first worker
    const check = () => { if (!document.hidden) reg.update().catch(() => { }); };
    document.addEventListener('visibilitychange', check);
    setInterval(check, 10 * 60000);
  }).catch(() => { /* no worker: the console still works online */ });
}

// ---------- base maps: local tile cache + WanderMage-style switcher ----------
let tileSrcP = null;
const tileSources = () => tileSrcP ||= api('api/map/sources').catch(() => []);
const tileLayer = (s, opts) => L.tileLayer(`tiles/${s.id}/{z}/{x}/{y}`, {
  maxZoom: 19, maxNativeZoom: s.max_zoom, attribution: esc(s.attribution), keepBuffer: 6, updateWhenIdle: true, ...opts,
});
// addBaseMaps gives map m a base layer (remembered per map under key) and a
// switcher chip bottom-left: every console map shares the picker in
// atlasmap.js (cached sources, atlas layers and overlays, POIs). "Auto"
// follows the theme.
function addBaseMaps(m, key) { ATLAS.attach(m, key); }

// The station marker uses the SpectraNode icon at three levels of detail:
// simple when zoomed out, neon tower in the middle, the full scene close in.
function stationIcon(zoom) {
  const [lvl, px] = zoom < 6 ? ['sm', 26] : zoom < 11 ? ['md', 40] : ['lg', 64];
  const src = { sm: 'icons/sn-sm-64.png', md: 'icons/sn-md-96.png', lg: 'icons/sn-lg-128.png' }[lvl];
  return L.divIcon({ className: 'sn-station', html: `<img src="${src}" alt="">`, iconSize: [px, px], iconAnchor: [px / 2, px / 2], popupAnchor: [0, -px / 2] });
}
function stationMarker(m, pos, layer) {
  const mk = L.marker(pos, { icon: stationIcon(m.getZoom()), zIndexOffset: 1000, title: 'Station' })
    .bindPopup('<b>SpectraNode station</b><br>' + pos[0].toFixed(4) + ', ' + pos[1].toFixed(4)).addTo(layer);
  if (!m._snZoom) { m._snZoom = true; m.on('zoomend', () => layer.eachLayer(l => l.setIcon && l.options.title === 'Station' && l.setIcon(stationIcon(m.getZoom())))); }
  return mk;
}

let map, layers = {};
function initMap() {
  if (map) return;
  map = L.map('map', { worldCopyJump: true }).setView(homePos() || [39.5, -98.35], homePos() ? 8 : 4);
  addBaseMaps(map, 'map');
  layers.aircraft = L.layerGroup().addTo(map);
  layers.iss = L.layerGroup().addTo(map);
  layers.js8 = L.layerGroup().addTo(map);
  layers.home = L.layerGroup().addTo(map);
  layers.df = L.layerGroup().addTo(map);
  layers.lora = L.layerGroup().addTo(map);
  layers.ctl = L.control.layers(null, { 'Aircraft': layers.aircraft, 'ISS': layers.iss, 'JS8 stations': layers.js8, 'Mesh nodes': layers.lora, 'DF bearings': layers.df, 'Station': layers.home }).addTo(map);
  drawLoraMap();
  DF.at = 0; loadDF();
  map.on('zoomend', drawAircraft);
  map.on('moveend', renderMapPanel);
  drawAircraft(); drawISS(); drawSpots(); drawHome();
}
// Duskfall's AircraftPanel: aircraft in the current view, sortable.
let mapPanelSort = ['alt_baro', -1];
function renderMapPanel() {
  const el = $('map-acpanel'); if (!el || !map) return;
  const b = map.getBounds();
  const list = S.aircraft.filter(a => a.lat != null && b.contains([a.lat, a.lon]));
  const [k, d] = mapPanelSort, v = (a) => k === 'alt_baro' ? (a.alt_baro === 'ground' ? 0 : a.alt_baro ?? -1) : k === 'callsign' ? acLabel(a) : a[k] ?? -1;
  list.sort((p, q) => (v(p) < v(q) ? -1 : v(p) > v(q) ? 1 : 0) * d);
  const th = (key, name) => h('th', { onclick: () => { mapPanelSort = [key, mapPanelSort[0] === key ? -mapPanelSort[1] : -1]; renderMapPanel(); } }, name, k === key ? (d > 0 ? ' ▲' : ' ▼') : '');
  el.querySelector('.mp-count').textContent = `${list.length} in view · ${S.aircraft.length} total`;
  el.querySelector('table').replaceChildren(h('thead', {}, h('tr', {}, th('callsign', 'Callsign'), th('t', 'Type'), th('alt_baro', 'Alt'), th('gs', 'Kt'))),
    h('tbody', {}, ...list.slice(0, 80).map(a => h('tr', { onclick: () => { map.setView([a.lat, a.lon], Math.max(map.getZoom(), 10)); ACL.select(a.hex); openDetail('aircraft', a.hex); } },
      h('td', {}, h('span', { class: 'ac-type-dot', style: `background:${acColor(a)}` }), acLabel(a)), h('td', {}, a.t || ''),
      h('td', { style: `color:${altitudeColor(a.alt_baro)}` }, a.alt_baro ?? ''), h('td', {}, a.gs != null ? Math.round(a.gs) : '')))));
}

function altColor(alt) {
  if (alt === 'ground' || alt == null) return '#8a8f98';
  const a = Math.min(40000, Math.max(0, alt));
  return `hsl(${Math.round(120 - a / 40000 * 120 + 180) % 360} 75% 50%)`;
}
function drawAircraft() {
  if (!map) return;
  ACL.draw(map, layers.aircraft); // aircraft.js (ported from Duskfall)
  renderMapPanel();
  updateLegend();
}
let lastTrack = 0, trackLine = null;
async function drawISS() {
  if (!map) return;
  const pos = P('iss/position');
  if (Date.now() - lastTrack > 120000) {
    lastTrack = Date.now();
    try {
      const tr = await api('api/iss/track?minutes=95&step=30s');
      // split at the antimeridian so the line doesn't streak across the map
      const segs = [[]];
      tr.forEach((p, i) => { if (i && Math.abs(p.sub_lon - tr[i - 1].sub_lon) > 180) segs.push([]); segs.at(-1).push([p.sub_lat, p.sub_lon]); });
      trackLine = segs;
    } catch { trackLine = null; }
  }
  layers.iss.clearLayers();
  if (trackLine) L.polyline(trackLine, { color: '#e0a640', weight: 2, dashArray: '6 6' }).addTo(layers.iss);
  if (pos) {
    const R = 6371, footprint = R * Math.acos(R / (R + pos.alt_km)) * 1000;
    L.circle([pos.sub_lat, pos.sub_lon], { radius: footprint, color: '#e0a640', weight: 1, fillOpacity: 0.06 }).addTo(layers.iss);
    L.marker([pos.sub_lat, pos.sub_lon], { icon: L.divIcon({ className: 'iss-icon', html: '<svg viewBox="-12 -12 24 24" width="22" height="22"><rect x="-11" y="-1" width="22" height="2" fill="#9aa1ab"/><rect x="-9" y="-7" width="4" height="14" fill="#2b4a8c"/><rect x="5" y="-7" width="4" height="14" fill="#2b4a8c"/><rect x="-2" y="-4" width="4" height="8" fill="#e3e5e8"/></svg>', iconSize: [22, 22], iconAnchor: [11, 11] }) })
      .bindPopup(`<b>ISS</b><br>${pos.alt_km.toFixed(0)} km altitude<br>el ${pos.el_deg.toFixed(1)}° from station`).addTo(layers.iss);
  }
}
function drawSpots() {
  if (!map) return;
  layers.js8.clearLayers();
  for (const e of Object.values(S.spots)) {
    const p = e.payload.position; if (!p) continue;
    L.circleMarker([p.lat, p.lon], { radius: 6, color: '#2bb3bf', weight: 2, fillOpacity: 0.5 })
      .bindTooltip(`<b>${esc(e.payload.call)}</b> ${esc(p.grid)}<br>${e.payload.snr} dB · ${fmtKHz(e.payload.freq_hz)}<br>${ago(e.time)}`)
      .on('click', () => openDetail('station', e.payload.call))
      .addTo(layers.js8);
  }
  updateLegend();
}
function drawHome() {
  if (!map) return;
  layers.home.clearLayers();
  const p = homePos(); if (!p) return;
  stationMarker(map, p, layers.home);
}
function updateLegend() {
  $('maplegend').textContent = `${S.aircraft.filter(a => a.lat != null).length} aircraft · ${Object.values(S.spots).filter(e => e.payload.position).length} JS8 stations`;
}
function esc(s) { return String(s ?? '').replace(/[&<>"']/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' })[c]); }

// ---------- apps ----------
const appNames = { tar1090: 'ADS-B map (tar1090)', goatak: 'GoATAK', js8call: 'JS8Call', fr24: 'FR24 feeder', piaware: 'FlightAware' };
let currentApp = null;
function renderApps() {
  const links = S.config.links || {};
  const names = Object.keys(appNames).filter(k => links[k]);
  currentApp ||= names[0];
  $('apptabs').replaceChildren(...names.map(k => h('button', { class: k === currentApp ? 'on' : '', onclick: () => { currentApp = k; renderApps(); } }, appNames[k])));
  const url = linkURL(links[currentApp]);
  const f = $('appframe');
  if (f.getAttribute('src') !== url) f.setAttribute('src', url);
  $('applink').replaceChildren('If the frame stays blank, the app probably blocks embedding: ', h('a', { href: url, target: '_blank', rel: 'noopener' }, 'open in a new tab'), '.');
}

// ---------- sky: every tracked satellite (sat-tracker) ----------
const C_KMS = 299792.458;
const catColor = { station: '#e0a640', amateur: '#2bb3bf', weather: '#6aa7ef', visual: '#b58cf0', other: '#93a1b0' };
const SK = { sats: [], byId: {}, pos: {}, passes: [], obs: null, sel: null, selPass: null, track: null, trackAt: 0, passDetail: null, satPasses: [], filter: 'all', minEl: 10, err: null };
const doppler = (hz, rr) => hz * (1 - rr / C_KMS);
const fmtFreq = (hz) => (hz / 1e6).toFixed(4) + ' MHz';
const fmtShift = (d) => `${d >= 0 ? '+' : '−'}${Math.abs(d / 1000).toFixed(2)} kHz`;
function issDownlinkNow() {
  const p = SK.pos[25544];
  if (!p) return '437.550 MHz (Doppler shows once sat-tracker is up)';
  const f = doppler(437.55e6, p.rr);
  return `${fmtFreq(f)} now (${fmtShift(f - 437.55e6)})${p.el > 0 ? '' : ' · below horizon'}`;
}

let satTimer = null;
function pollSats() {
  if (satTimer) return;
  const tick = async () => {
    const v = location.hash.slice(1);
    if (!['sky', 'iss', 'home', 'pointer'].includes(curName())) { clearInterval(satTimer); satTimer = null; return; }
    try {
      const d = await api('api/sats/positions');
      SK.pos = Object.fromEntries((d.sats || []).map(p => [p.n, p]));
      SK.err = null;
    } catch (e) { SK.err = e.message; }
    if (v === 'sky') { drawSkyMarkers(); renderSatTable(); renderPolar(); renderSatDetailLive(); }
    if (curName() === 'home') renderTiles();
    if (v === 'iss') renderISS();
  };
  tick();
  satTimer = setInterval(tick, 3000);
  loadSats();
}
let satsLoadedAt = 0;
async function loadSats(force) {
  if (!force && Date.now() - satsLoadedAt < 30000) return;
  satsLoadedAt = Date.now();
  try {
    const [sats, passes, obs] = await Promise.all([api('api/sats'), api('api/passes?hours=24'), api('api/sky/observer')]);
    SK.sats = sats; SK.byId = Object.fromEntries(sats.map(s => [s.norad, s]));
    SK.passes = passes; SK.obs = obs; SK.err = null;
    if (SK.sel == null && sats.length) selectSat(sats.find(s => s.norad === 25544)?.norad ?? sats[0].norad);
  } catch (e) { SK.err = e.message; }
  if (location.hash === '#sky') renderSky();
  if (curName() === 'home') { VIEWS.home.globeData(); renderTiles(); }
}
setInterval(() => { const v = curName(); if (v === 'sky' || v === 'iss' || v === 'home') loadSats(); }, 30000);

async function selectSat(n, aos) {
  SK.sel = n; SK.selPass = aos || null; SK.track = null; SK.passDetail = null; SK.satPasses = [];
  renderSky();
  const q = aos ? `?aos=${encodeURIComponent(aos)}` : '';
  const [track, pass, passes] = await Promise.allSettled([
    api(`api/sats/${n}/track?step=30s`), api(`api/sats/${n}/pass${q}`), api(`api/sats/${n}/passes?hours=48`)]);
  if (SK.sel !== n) return;
  SK.track = track.value || null; SK.trackAt = Date.now();
  SK.passDetail = pass.value || null;
  SK.satPasses = passes.value || [];
  if (SK.passDetail && !SK.selPass) SK.selPass = SK.passDetail.pass.aos;
  renderSky();
}

// map
let skyMap, skyLayers = {}, skyMarkers = {};
function initSky() {
  if (skyMap) return;
  skyMap = L.map('skymap', { worldCopyJump: true, minZoom: 1 }).setView(homePos() || [25, -40], 2);
  addBaseMaps(skyMap, 'sky');
  skyLayers.sel = L.layerGroup().addTo(skyMap);
  skyLayers.sats = L.layerGroup().addTo(skyMap);
  skyLayers.home = L.layerGroup().addTo(skyMap);
  for (const b of $('sky-filter').children) b.onclick = () => { SK.filter = b.dataset.c; for (const x of $('sky-filter').children) x.classList.toggle('on', x === b); renderSky(); };
  for (const b of $('pass-minel').children) b.onclick = () => { SK.minEl = +b.dataset.e; for (const x of $('pass-minel').children) x.classList.toggle('on', x === b); renderPasses(); };
}
const shown = (s) => SK.filter === 'all' || s.category === SK.filter;
function drawSkyMarkers() {
  if (!skyMap) return;
  const keep = new Set();
  for (const s of SK.sats) {
    const p = SK.pos[s.norad];
    if (!p || !shown(s)) continue;
    keep.add(s.norad);
    let m = skyMarkers[s.norad];
    if (!m) {
      m = L.circleMarker([p.lat, p.lon], { radius: 6, weight: 2, color: '#fff', fillColor: catColor[s.category] || catColor.other, fillOpacity: 1 })
        .bindTooltip(esc(s.name), { permanent: true, direction: 'right', className: 'sat-label', offset: [6, 0] })
        .on('click', () => selectSat(s.norad));
      skyMarkers[s.norad] = m;
    }
    m.setLatLng([p.lat, p.lon]);
    m.setStyle({ radius: s.norad === SK.sel ? 9 : 6, color: p.el > 0 ? '#1f8a4c' : '#fff' });
    if (!skyLayers.sats.hasLayer(m)) m.addTo(skyLayers.sats);
  }
  for (const [n, m] of Object.entries(skyMarkers)) if (!keep.has(+n)) skyLayers.sats.removeLayer(m);
  drawSkySelection();
  const up = SK.sats.filter(s => SK.pos[s.norad]?.el > 0).length;
  $('skylegend').textContent = SK.err ? 'sat-tracker unavailable: ' + SK.err : `${Object.keys(SK.pos).length} satellites · ${up} above the horizon`;
}
function drawSkySelection() {
  skyLayers.sel.clearLayers();
  skyLayers.home.clearLayers();
  const o = SK.obs?.observer;
  const home = o && (o.lat || o.lon) ? [o.lat, o.lon] : homePos();
  if (home) stationMarker(skyMap, home, skyLayers.home);
  const s = SK.byId[SK.sel], p = SK.pos[SK.sel];
  if (!s || !p) return;
  const col = catColor[s.category] || catColor.other;
  if (SK.track?.points?.length) {
    const now = Date.now(), past = [[]], fut = [[]];
    let prev = null;
    for (const q of SK.track.points) {
      const segs = new Date(q.t) < now ? past : fut;
      if (prev && Math.abs(q.lon - prev.lon) > 180) { past.push([]); fut.push([]); }
      segs.at(-1).push([q.lat, q.lon]);
      prev = q;
    }
    L.polyline(past.filter(x => x.length > 1), { color: col, weight: 2, opacity: 0.45 }).addTo(skyLayers.sel);
    L.polyline(fut.filter(x => x.length > 1), { color: col, weight: 2, dashArray: '6 5' }).addTo(skyLayers.sel);
  }
  const R = 6371, fp = R * Math.acos(R / (R + p.alt)) * 1000;
  L.circle([p.lat, p.lon], { radius: fp, color: col, weight: 1, fillOpacity: 0.07, interactive: false }).addTo(skyLayers.sel);
  if (Date.now() - SK.trackAt > 120000 && SK.track) { SK.trackAt = Date.now(); api(`api/sats/${SK.sel}/track?step=30s`).then(t => { SK.track = t; }).catch(() => {}); }
}

// list
function renderSatTable() {
  const rows = SK.sats.filter(shown).map(s => ({ s, p: SK.pos[s.norad] }))
    .sort((a, b) => ((b.p?.el > 0) - (a.p?.el > 0)) || ((a.s.next_pass ? new Date(a.s.next_pass.aos) : Infinity) - (b.s.next_pass ? new Date(b.s.next_pass.aos) : Infinity)));
  $('sats').tBodies[0].replaceChildren(...(rows.length ? rows.map(({ s, p }) => {
    const up = p?.el > 0, np = s.next_pass;
    return h('tr', { class: (up ? 'up ' : '') + (s.norad === SK.sel ? 'selected' : ''), onclick: () => selectSat(s.norad) },
      h('td', {}, h('span', { class: 'dot cat-' + (s.category || 'other') }), h('a', { href: '#d/sat/' + s.norad, onclick: (ev) => { ev.preventDefault(); ev.stopPropagation(); openDetail('sat', s.norad); } }, s.name)),
      h('td', {}, p ? p.az.toFixed(0) + '°' : '—'),
      h('td', {}, p ? h('span', { style: up ? 'color:var(--ok);font-weight:600' : '' }, p.el.toFixed(1) + '°') : '—'),
      h('td', {}, p ? Math.round(rangeKm(p)).toLocaleString() + ' km' : '—'),
      h('td', {}, up ? pill('up now', 'ok') : np ? `${until(np.aos)} · ${np.max_el_deg}°` : '—'));
  }) : [h('tr', {}, h('td', { colspan: 5, class: 'muted' }, SK.err ? 'sat-tracker unavailable: ' + SK.err : 'Loading satellites…'))]));
}
// Slant range from the station, from elevation and altitude (no need to poll /api/sats).
function rangeKm(p) {
  const R = 6371, e = p.el * Math.PI / 180, r = R + p.alt;
  return Math.sqrt(r * r - (R * Math.cos(e)) ** 2) - R * Math.sin(e);
}

// polar plot
const polarXY = (az, el) => { const r = (90 - Math.max(0, el)) / 90 * 100, a = az * Math.PI / 180; return [r * Math.sin(a), -r * Math.cos(a)]; };
function svg(tag, attrs, ...kids) {
  const el = document.createElementNS('http://www.w3.org/2000/svg', tag);
  for (const [k, v] of Object.entries(attrs || {})) el.setAttribute(k, v);
  for (const c of kids) el.append(c.nodeType ? c : document.createTextNode(String(c)));
  return el;
}
function renderPolar() {
  const g = [];
  g.push(svg('circle', { class: 'horizon', r: 100 }));
  for (const el of [30, 60]) g.push(svg('circle', { class: 'ring', r: (90 - el) / 90 * 100 }));
  g.push(svg('line', { class: 'axis', x1: -100, y1: 0, x2: 100, y2: 0 }), svg('line', { class: 'axis', x1: 0, y1: -100, x2: 0, y2: 100 }));
  for (const [t, x, y] of [['N', 0, -106], ['E', 108, 3], ['S', 0, 112], ['W', -108, 3]]) g.push(svg('text', { x, y, 'text-anchor': 'middle' }, t));
  g.push(svg('text', { x: 2, y: -64 }, '30°'), svg('text', { x: 2, y: -31 }, '60°'));
  const pd = SK.passDetail;
  if (pd?.samples?.length && pd.norad === SK.sel) {
    const pts = pd.samples.map(q => polarXY(q.az, q.el).map(v => v.toFixed(1)).join(',')).join(' ');
    g.push(svg('polyline', { class: 'track', points: pts }));
    const [ax, ay] = polarXY(pd.samples[0].az, 0), [lx, ly] = polarXY(pd.samples.at(-1).az, 0);
    g.push(svg('circle', { cx: ax, cy: ay, r: 3, fill: 'var(--ok)' }), svg('text', { x: ax + 4, y: ay - 3 }, 'AOS'));
    g.push(svg('circle', { cx: lx, cy: ly, r: 3, fill: 'var(--bad)' }), svg('text', { x: lx + 4, y: ly - 3 }, 'LOS'));
  }
  let up = 0;
  for (const s of SK.sats) {
    const p = SK.pos[s.norad];
    if (!p || p.el <= 0) continue;
    up++;
    const [x, y] = polarXY(p.az, p.el);
    g.push(svg('circle', { cx: x, cy: y, r: s.norad === SK.sel ? 4.5 : 3.5, fill: catColor[s.category] || catColor.other, class: s.norad === SK.sel ? 'sel' : '', style: 'cursor:pointer' }));
    g.at(-1).addEventListener('click', () => selectSat(s.norad));
    g.push(svg('text', { class: 'lbl', x: x + 5, y: y + 3 }, s.name));
  }
  $('polar').replaceChildren(...g);
  $('sky-up').textContent = `${up} up`;
  $('sky-up').className = 'pill ' + (up ? 'ok' : '');
  const s = SK.byId[SK.sel];
  $('polar-note').textContent = pd?.pass && s ? `Dashed: ${s.name} pass ${fmtDT(pd.pass.aos)}, max ${pd.pass.max_el_deg}°.` : 'Rings at 0°, 30° and 60° elevation, north is up.';
}

// detail
function renderSatDetail() {
  const s = SK.byId[SK.sel];
  const el = $('sat-detail');
  if (!s) { el.replaceChildren(h('div', { class: 'empty' }, 'Pick a satellite in the list for its passes and downlinks.')); return; }
  const pd = SK.passDetail;
  el.replaceChildren(
    h('h2', {}, h('span', { class: 'dot cat-' + s.category }), s.name, pill(s.category), h('span', { id: 'sat-vis' })),
    s.note ? h('div', { class: 'muted small', style: 'margin:-4px 0 10px' }, s.note) : '',
    h('div', { id: 'sat-live' }),
    s.downlinks?.length ? h('table', { class: 'dl', id: 'sat-dl' }) : h('div', { class: 'muted small' }, 'No downlink listed. Tracked for position only.'),
    pd?.samples?.length && s.downlinks?.length ? h('div', { class: 'small muted', style: 'margin-bottom:10px' },
      `Selected pass Doppler on ${fmtFreq(s.downlinks[0].hz)}: ${fmtShift(pd.samples[0].hz[0] - s.downlinks[0].hz)} at AOS → ${fmtShift(pd.samples.at(-1).hz[0] - s.downlinks[0].hz)} at LOS.`) : '',
    h('h2', {}, 'Next passes'),
    h('div', { class: 'passlist' }, ...(SK.satPasses.length ? SK.satPasses.slice(0, 8).map(p => h('button', {
      class: p.aos === SK.selPass ? 'on' : '', onclick: () => selectSat(s.norad, p.aos),
    }, `${fmtDT(p.aos)} · ${until(p.aos)} · max ${p.max_el_deg}° · ${Math.round((new Date(p.los) - new Date(p.aos)) / 60000)} min · ${p.aos_az_deg}°→${p.los_az_deg}°`))
      : [h('div', { class: 'muted small' }, 'No passes in the next 48 h.')])),
    h('div', { class: 'muted small', style: 'margin-top:8px' }, `NORAD ${s.norad} · TLE epoch ${fmtDT(s.tle_epoch)}`));
  renderSatDetailLive();
}
function renderSatDetailLive() {
  const s = SK.byId[SK.sel], p = SK.pos[SK.sel];
  if (!s || !$('sat-live')) return;
  $('sat-vis').replaceChildren(p ? pill(p.el > 0 ? 'above horizon' : 'below horizon', p.el > 0 ? 'ok' : '') : '');
  $('sat-live').replaceChildren(kv([
    ['Az / El', p ? `${p.az.toFixed(1)}° / ${p.el.toFixed(1)}°` : '—'],
    ['Range', p ? `${Math.round(rangeKm(p)).toLocaleString()} km · ${p.rr > 0 ? 'receding' : 'approaching'} ${Math.abs(p.rr).toFixed(2)} km/s` : '—'],
    ['Position', p ? `${p.lat.toFixed(2)}, ${p.lon.toFixed(2)} · ${Math.round(p.alt)} km up` : '—'],
    ['Footprint', p ? `${Math.round(6371 * Math.acos(6371 / (6371 + p.alt))).toLocaleString()} km radius` : '—'],
  ]));
  const dl = $('sat-dl');
  if (dl) dl.replaceChildren(...s.downlinks.map(d => {
    const now = p ? doppler(d.hz, p.rr) : null;
    return h('tr', {}, h('td', { class: 'f' }, fmtFreq(d.hz)), h('td', {}, d.mode),
      h('td', { class: 'f' }, now ? fmtFreq(now) : '—'), h('td', { class: 'shift' }, now ? fmtShift(now - d.hz) : ''),
      h('td', { class: 'small muted' }, d.note || ''));
  }));
}

// pass timeline
function renderPasses() {
  const t0 = Date.now() - 30 * 60e3, span = 24.5 * 3600e3;
  const xs = (t) => Math.max(0, Math.min(100, (new Date(t) - t0) / span * 100));
  const ps = SK.passes.filter(p => p.max_el_deg >= SK.minEl && (SK.filter === 'all' || p.category === SK.filter));
  const bySat = new Map();
  for (const p of ps) { if (!bySat.has(p.norad)) bySat.set(p.norad, []); bySat.get(p.norad).push(p); }
  const ticks = [];
  for (let t = Math.ceil(t0 / 3600e3) * 3600e3; t < t0 + span; t += 3 * 3600e3) ticks.push(h('span', { style: `left:${xs(t)}%` }, fmtTime(t)));
  const now = h('div', { class: 'tl-now', style: `left:${xs(Date.now())}%` });
  const rows = [...bySat.entries()].map(([n, list]) => {
    const s = SK.byId[n] || list[0];
    const col = catColor[list[0].category] || catColor.other;
    return h('div', { class: 'tl-row' },
      h('div', { class: 'tl-name', onclick: () => selectSat(n) }, h('span', { class: 'dot cat-' + list[0].category }), s.name),
      h('div', { class: 'tl-track' }, ...list.map(p => h('button', {
        class: 'tl-bar', title: `${s.name}: ${fmtDT(p.aos)}, max ${p.max_el_deg}°`,
        style: `left:${xs(p.aos)}%;width:${Math.max(0.25, xs(p.los) - xs(p.aos))}%;background:${col};opacity:${0.35 + 0.65 * Math.min(1, p.max_el_deg / 60)}`,
        onclick: () => { selectSat(n, p.aos); openDetail('pass', n, p.aos); },
      }))));
  });
  $('timeline').replaceChildren(rows.length ? h('div', { class: 'tl-inner' },
    h('div', { class: 'tl-axis' }, ...ticks),
    h('div', { style: 'position:relative' }, h('div', { style: 'position:absolute;inset:0 0 0 150px' }, now), ...rows))
    : h('div', { class: 'empty' }, SK.err ? 'sat-tracker unavailable: ' + SK.err : 'No passes match.'));
  $('pass-table').tBodies[0].replaceChildren(...ps.slice(0, 20).map(p => h('tr', { onclick: () => { selectSat(p.norad, p.aos); openDetail('pass', p.norad, p.aos); } },
    h('td', {}, h('span', { class: 'dot cat-' + p.category }), SK.byId[p.norad]?.name || p.name),
    h('td', {}, `${fmtDT(p.aos)} · ${until(p.aos)}`),
    h('td', {}, p.max_el_deg + '°'),
    h('td', {}, Math.round((new Date(p.los) - new Date(p.aos)) / 60000) + ' min'),
    h('td', {}, `${p.aos_az_deg}° → ${p.los_az_deg}°`),
    h('td', {}, new Date(p.aos) <= Date.now() ? pill('in progress', 'ok') : ''))));
}

function renderSky() {
  if (!skyMap) return;
  drawSkyMarkers(); renderSatTable(); renderPolar(); renderSatDetail(); renderPasses();
}

// ---------- spectrum surveys ----------
// Bands worth comparing between antenna positions (US allocations).
const SV_BANDS = [
  ['FM broadcast', 88e6, 108e6], ['Airband', 118e6, 137e6], ['Weather sats', 137e6, 138e6],
  ['2 m ham', 144e6, 148e6], ['Marine VHF', 156e6, 162.025e6], ['NOAA radio', 162.4e6, 162.55e6],
  ['70 cm ham', 420e6, 450e6], ['ISS 437.55', 437.5e6, 437.6e6], ['FRS/GMRS', 462.5e6, 467.75e6],
  ['UHF TV', 470e6, 608e6], ['LTE 700', 698e6, 806e6], ['Cell 850', 824e6, 894e6],
  ['ADS-B 1090', 1089e6, 1091e6], ['GPS L2', 1217e6, 1237e6],
];
const SV_COLORS = ['--accent', '--warn', '--info', '--bad'];
const SV = { list: [], data: {}, picked: [], stat: 'mean', zoom: null, poll: null, init: false };
const cssVar = (n) => getComputedStyle(document.documentElement).getPropertyValue(n).trim();

function initSpectrum() {
  if (!SV.init) {
    SV.init = true;
    $('sv-form').addEventListener('submit', startSurvey);
    $('sv-preset').addEventListener('change', () => { $('sv-secs').value = $('sv-preset').value.split(',')[3]; });
    $('sv-stat').addEventListener('click', (ev) => {
      const v = ev.target.dataset?.v; if (!v) return;
      SV.stat = v;
      for (const b of $('sv-stat').children) b.classList.toggle('on', b.dataset.v === v);
      drawSpectrum();
    });
    const zooms = [['All', null], ['FM', [87e6, 108e6]], ['Air', [118e6, 137e6]], ['2 m', [144e6, 148e6]], ['70 cm', [420e6, 450e6]], ['Cell', [698e6, 894e6]], ['1090', [1080e6, 1100e6]]];
    $('sv-zoom').replaceChildren(...zooms.map(([n, r]) => h('button', { class: r ? '' : 'on', onclick: (ev) => {
      SV.zoom = r;
      for (const b of $('sv-zoom').children) b.classList.toggle('on', b === ev.target);
      drawSpectrum();
    } }, n)));
    const cv = $('sv-canvas');
    cv.addEventListener('mousemove', svHover);
    cv.addEventListener('mouseleave', () => { $('sv-tip').hidden = true; });
    addEventListener('resize', () => { if (location.hash === '#spectrum') drawSpectrum(); });
  }
  loadSurveys();
  pollSurvey();
}

async function loadSurveys() {
  try { SV.list = await api('api/surveys'); } catch (e) { SV.list = []; $('sv-msg').textContent = 'Node unreachable: ' + e.message; }
  if (!SV.picked.length && SV.list.length) SV.picked = SV.list.slice(0, 2).map(s => s.id).reverse();
  SV.picked = SV.picked.filter(id => SV.list.some(s => s.id === id));
  await Promise.all(SV.picked.map(loadSurvey));
  renderSurveyList(); drawSpectrum(); renderBandTable();
}
async function loadSurvey(id) {
  if (!SV.data[id]) SV.data[id] = await api('api/surveys/' + encodeURIComponent(id));
}
const svColor = (id) => cssVar(SV_COLORS[SV.picked.indexOf(id) % SV_COLORS.length]);

function renderSurveyList() {
  $('sv-list').replaceChildren(...(SV.list.length ? SV.list.map(s => {
    const on = SV.picked.includes(s.id);
    return h('label', {},
      h('input', { type: 'checkbox', checked: on, onchange: async (ev) => {
        if (ev.target.checked) { if (SV.picked.length >= 4) SV.picked.shift(); SV.picked.push(s.id); await loadSurvey(s.id); }
        else SV.picked = SV.picked.filter(x => x !== s.id);
        renderSurveyList(); drawSpectrum(); renderBandTable();
      } }),
      h('i', { style: on ? `background:${svColor(s.id)}` : '' }),
      h('span', {}, h('b', {}, s.label || s.id), ' ', h('span', { class: 'muted small' }, `${fmtDT(s.started)} · ${(s.start_hz / 1e6).toFixed(0)}–${(s.stop_hz / 1e6).toFixed(0)} MHz · gain ${s.gain}`)),
      h('span', { class: 'muted small' }, s.error ? 'failed' : `${s.sweeps} sweeps`));
  }) : [h('div', { class: 'empty' }, 'No surveys yet. Start one with the antenna where it is now, move it, then run another.')]));
}

async function startSurvey(ev) {
  ev.preventDefault();
  const [a, b, step] = $('sv-preset').value.split(',');
  const q = new URLSearchParams({ label: $('sv-label').value.trim(), start_mhz: a, stop_mhz: b, step_khz: step, seconds: $('sv-secs').value });
  $('sv-go').disabled = true;
  try {
    await api('api/survey?' + q, { method: 'POST' });
    $('sv-msg').textContent = 'Sweeping…';
    pollSurvey();
  } catch (e) {
    $('sv-msg').textContent = e.message.replace(/^\d+ /, '');
    $('sv-go').disabled = false;
  }
}

async function pollSurvey() {
  clearTimeout(SV.poll);
  let cur = null;
  try { cur = await api('api/survey'); } catch { /* node down: leave the form usable */ }
  const running = cur && !cur.finished;
  const st = $('sv-state');
  st.className = 'pill ' + (running ? 'info' : cur?.error ? 'bad' : '');
  if (running) {
    const left = Math.max(0, cur.seconds - (Date.now() - new Date(cur.started)) / 1000);
    st.textContent = `sweeping · ${Math.ceil(left)} s`;
    $('sv-msg').textContent = `“${cur.label}”: ${(cur.start_hz / 1e6).toFixed(0)}–${(cur.stop_hz / 1e6).toFixed(0)} MHz. Keep the antenna still.`;
  } else {
    st.textContent = cur?.error ? 'failed' : 'idle';
    if (cur?.error) $('sv-msg').textContent = cur.error;
    if (SV.wasRunning && !cur?.error) { SV.picked = [...SV.picked.filter(x => x !== cur.id), cur.id].slice(-4); await loadSurveys(); $('sv-msg').textContent = `Saved “${cur.label}”.`; }
  }
  SV.wasRunning = running;
  $('sv-go').disabled = !!running;
  if (running || location.hash === '#spectrum') SV.poll = setTimeout(pollSurvey, running ? 2000 : 15000);
}

function svRange() {
  const ds = SV.picked.map(id => SV.data[id]).filter(Boolean);
  if (SV.zoom) return SV.zoom;
  if (!ds.length) return [24e6, 1700e6];
  return [Math.min(...ds.map(d => d.start_hz)), Math.max(...ds.map(d => d.stop_hz))];
}

function drawSpectrum() {
  const cv = $('sv-canvas'), dpr = devicePixelRatio || 1;
  const W = cv.clientWidth, H = cv.clientHeight;
  if (!W) return;
  cv.width = W * dpr; cv.height = H * dpr;
  const g = cv.getContext('2d');
  g.setTransform(dpr, 0, 0, dpr, 0, 0);
  g.clearRect(0, 0, W, H);
  const pad = { l: 44, r: 10, t: 10, b: 26 };
  const [f0, f1] = svRange();
  const ds = SV.picked.map(id => SV.data[id]).filter(Boolean);
  // y range from what's visible
  let lo = Infinity, hi = -Infinity;
  for (const d of ds) {
    const v = d[SV.stat];
    for (let i = 0; i < d.freqs.length; i++) if (d.freqs[i] >= f0 && d.freqs[i] <= f1) { lo = Math.min(lo, v[i]); hi = Math.max(hi, v[i]); }
  }
  if (!isFinite(lo)) { lo = -40; hi = 10; }
  lo = Math.floor(lo / 5) * 5 - 5; hi = Math.ceil(hi / 5) * 5 + 2;
  const X = (f) => pad.l + (f - f0) / (f1 - f0) * (W - pad.l - pad.r);
  const Y = (db) => pad.t + (hi - db) / (hi - lo) * (H - pad.t - pad.b);
  SV.axes = { X, Y, f0, f1, pad, W };
  g.font = '11px ' + cssVar('--mono');
  g.fillStyle = cssVar('--muted'); g.strokeStyle = cssVar('--line'); g.lineWidth = 1;
  for (let db = Math.ceil(lo / 10) * 10; db <= hi; db += 10) {
    g.beginPath(); g.moveTo(pad.l, Y(db)); g.lineTo(W - pad.r, Y(db)); g.stroke();
    g.fillText(db + ' dB', 2, Y(db) + 4);
  }
  const span = f1 - f0, stepHz = [1e5, 2e5, 5e5, 1e6, 2e6, 5e6, 1e7, 2e7, 5e7, 1e8, 2e8].find(s => span / s <= 10) || 2e8;
  for (let f = Math.ceil(f0 / stepHz) * stepHz; f <= f1; f += stepHz) {
    g.beginPath(); g.moveTo(X(f), pad.t); g.lineTo(X(f), H - pad.b); g.stroke();
    const t = (f / 1e6).toFixed(stepHz < 1e6 ? 1 : 0);
    g.fillText(t, X(f) - g.measureText(t).width / 2, H - 8);
  }
  // band shading for the bands we compare
  g.fillStyle = cssVar('--accent'); g.globalAlpha = 0.06;
  for (const [, a, b] of SV_BANDS) if (b > f0 && a < f1) g.fillRect(X(Math.max(a, f0)), pad.t, Math.max(1, X(Math.min(b, f1)) - X(Math.max(a, f0))), H - pad.t - pad.b);
  g.globalAlpha = 1;
  // one value per pixel column: the peak of the bins it covers
  for (const d of ds) {
    const v = d[SV.stat], cols = new Map();
    for (let i = 0; i < d.freqs.length; i++) {
      const f = d.freqs[i]; if (f < f0 || f > f1) continue;
      const x = Math.round(X(f)), p = cols.get(x);
      if (p === undefined || v[i] > p) cols.set(x, v[i]);
    }
    g.strokeStyle = svColor(d.id); g.lineWidth = 1.4; g.beginPath();
    let first = true;
    for (const [x, db] of [...cols].sort((a, b) => a[0] - b[0])) { first ? g.moveTo(x, Y(db)) : g.lineTo(x, Y(db)); first = false; }
    g.stroke();
  }
  $('sv-legend').replaceChildren(...ds.map(d => h('span', {}, h('i', { style: `background:${svColor(d.id)}` }), `${d.label} · ${fmtDT(d.started)}`)));
  if (!ds.length) { g.fillStyle = cssVar('--muted'); g.fillText('No survey ticked. Tick one in Surveys.', pad.l + 8, pad.t + 20); }
}

function svHover(ev) {
  const a = SV.axes; if (!a) return;
  const r = ev.target.getBoundingClientRect(), x = ev.clientX - r.left;
  if (x < a.pad.l || x > a.W - a.pad.r) { $('sv-tip').hidden = true; return; }
  const f = a.f0 + (x - a.pad.l) / (a.W - a.pad.l - a.pad.r) * (a.f1 - a.f0);
  const rows = SV.picked.map(id => SV.data[id]).filter(Boolean).map(d => {
    let best = 0, bd = Infinity;
    for (let i = 0; i < d.freqs.length; i++) { const dd = Math.abs(d.freqs[i] - f); if (dd < bd) { bd = dd; best = i; } }
    return `${d.label}: ${d[SV.stat][best].toFixed(1)} dB`;
  });
  const tip = $('sv-tip');
  tip.textContent = `${(f / 1e6).toFixed(3)} MHz · ` + rows.join(' · ');
  tip.hidden = false;
  tip.style.left = Math.min(x + 12, a.W - tip.offsetWidth - 4) + 'px';
}

function bandStats(d, a, b) {
  const means = [], peaks = [];
  for (let i = 0; i < d.freqs.length; i++) if (d.freqs[i] >= a && d.freqs[i] <= b) { means.push(d.mean[i]); peaks.push(d.max[i]); }
  if (!means.length) return null;
  means.sort((x, y) => x - y);
  return { floor: means[Math.floor(means.length / 2)], peak: Math.max(...peaks) };
}

function renderBandTable() {
  const ds = SV.picked.map(id => SV.data[id]).filter(Boolean), t = $('sv-bands');
  if (!ds.length) { t.replaceChildren(h('tbody', {}, h('tr', {}, h('td', { class: 'muted' }, 'Tick a survey to see band levels.')))); return; }
  const head = h('tr', {}, h('th', {}, 'Band'), ...ds.flatMap((d, i) => [
    h('th', { class: 'num' }, h('span', { style: `color:${svColor(d.id)}` }, '■ '), d.label, ' peak'),
    h('th', { class: 'num' }, 'floor'),
    ...(i > 0 ? [h('th', { class: 'num' }, 'Δ peak')] : []),
  ]));
  const fmt = (v) => v == null ? '—' : v.toFixed(1);
  const delta = (v) => v == null ? h('td', { class: 'num' }, '—') : h('td', { class: 'num ' + (v > 0.5 ? 'up' : v < -0.5 ? 'down' : '') }, (v > 0 ? '+' : '') + v.toFixed(1));
  const rows = SV_BANDS.map(([name, a, b]) => {
    const st = ds.map(d => bandStats(d, a, b));
    if (st.every(s => !s)) return null;
    return h('tr', {}, h('td', {}, name, h('span', { class: 'muted small' }, ` ${(a / 1e6).toFixed(a < 1e8 ? 1 : 0)}–${(b / 1e6).toFixed(0)}`)),
      ...st.flatMap((s, i) => [h('td', { class: 'num' }, fmt(s?.peak)), h('td', { class: 'num muted' }, fmt(s?.floor)),
        ...(i > 0 ? [delta(s && st[0] ? s.peak - st[0].peak : null)] : [])]));
  }).filter(Boolean);
  t.replaceChildren(h('thead', {}, head), h('tbody', {}, ...rows));
}

// Started from views.js once every script has loaded.
