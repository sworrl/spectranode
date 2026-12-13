// Radio programmer + trip planner. Reads and writes a Baofeng over Web
// Serial from this browser (the cable plugs into this computer, not the
// server), and fills it with the repeaters, simplex and NOAA channels for
// wherever you're going, picked and explained by /api/trip/plan.
// An ES module because the radio drivers are; the rest of the console is
// classic scripts, whose globals (view, h, api, L...) are shared.

import { RadioProgrammer, serialSupport, toChirpCSV, fromChirpCSV, fitMemory } from './radio/index.js';
import { newMemory } from './radio/model.js';

const rp = new RadioProgrammer();
const PG = {
  info: null, decoded: null, mems: [], busy: '', prog: 0, err: '', note: '',
  mode: 'circle', center: null, radius: 80, route: [], corridor: 25, state: '',
  prefs: { simplex: true, noaa: true, openOnly: true, frs: false },
  plan: null, planErr: '', load: 'replace', keep: 10, result: null, models: [],
};
const STATES = ['AL', 'AK', 'AZ', 'AR', 'CA', 'CO', 'CT', 'DE', 'FL', 'GA', 'HI', 'ID', 'IL', 'IN', 'IA', 'KS', 'KY', 'LA', 'ME', 'MD', 'MA', 'MI', 'MN', 'MS', 'MO', 'MT', 'NE', 'NV', 'NH', 'NJ', 'NM', 'NY', 'NC', 'ND', 'OH', 'OK', 'OR', 'PA', 'RI', 'SC', 'SD', 'TN', 'TX', 'UT', 'VT', 'VA', 'WA', 'WV', 'WI', 'WY', 'DC'];
const mhz = (hz) => hz ? (hz / 1e6).toFixed(4) : '—';
const verdictCls = { likely: 'ok', marginal: 'warn', unlikely: 'bad' };
const verdictColor = { likely: '#4cc38a', marginal: '#e8b339', unlikely: '#ef5b4c', unknown: '#94a3b8' };

function saveFile(name, data, type) {
  const url = URL.createObjectURL(new Blob([data], { type }));
  const a = h('a', { href: url, download: name });
  document.body.append(a); a.click(); a.remove();
  setTimeout(() => URL.revokeObjectURL(url), 5000);
}
function pickFile(accept) {
  return new Promise((res) => {
    const i = h('input', { type: 'file', accept, onchange: () => res(i.files[0] || null) });
    i.click();
  });
}
const stamp = () => new Date().toISOString().slice(0, 16).replace(/[-:T]/g, '');

// ---------- radio actions ----------
async function run(label, fn) {
  if (PG.busy) return;
  PG.busy = label; PG.err = ''; PG.prog = 0; draw();
  try { await fn(); } catch (e) { PG.err = e.message || String(e); }
  PG.busy = ''; draw();
}
const progress = (p) => { PG.prog = p?.fraction ?? PG.prog; const b = $('pg-bar'); if (b) b.style.setProperty('--v', PG.prog); };

const connect = () => run('Connecting', async () => {
  await rp.connect();
  PG.note = 'Cable connected. Turn the radio on, volume up a bit, then Read.';
});
const readRadio = () => run('Reading the radio', async () => {
  if (!rp.io) await rp.connect();
  const r = await rp.read(progress);
  PG.info = r.info || rp.info; PG.decoded = r.decoded; PG.mems = r.decoded.memories;
  self.hwNoteRadio?.(PG.info); // the Hardware page lists the last radio read (hardware.js)
  PG.note = `Read ${PG.mems.filter(m => !m.empty).length} channels. A backup of this read is kept for the write.`;
  saveFile(`${(PG.info?.modelName || 'radio').replace(/\W+/g, '-')}-backup-${stamp()}.img`, rp.saveImage(r.image), 'application/octet-stream');
});
const openImg = () => run('Opening the image', async () => {
  const f = await pickFile('.img'); if (!f) return;
  const r = rp.loadImage(new Uint8Array(await f.arrayBuffer()));
  PG.decoded = r.decoded || rp.decoded; PG.mems = PG.decoded.memories; PG.info = { modelName: rp.model, family: rp.family, confidence: 'from file' };
  PG.note = `Opened ${f.name}: ${PG.mems.filter(m => !m.empty).length} channels.`;
});
const exportCSV = () => saveFile(`channels-${stamp()}.csv`, toChirpCSV(PG.mems), 'text/csv');
const importCSV = () => run('Importing CSV', async () => {
  const f = await pickFile('.csv,text/csv'); if (!f) return;
  const { memories, errors } = fromChirpCSV(await f.text());
  const feat = rp.features();
  if (!feat) throw new Error('Read the radio (or open its .img) first, so the import knows what the radio can take.');
  const fitted = memories.map(m => fitMemory(m, feat));
  const bad = fitted.filter(x => x.errors.length);
  PG.mems = mergeInto(PG.mems, fitted.map(x => x.mem));
  PG.note = `Imported ${memories.length} channels from ${f.name}.${errors.length ? ' ' + errors.length + ' lines skipped.' : ''}${bad.length ? ' ' + bad.length + ' need fixing before a write.' : ''} Nothing is on the radio until you write it.`;
});
function mergeInto(base, add) {
  const byNum = new Map(base.map(m => [m.number, m]));
  for (const m of add) byNum.set(m.number, m);
  return [...byNum.values()].sort((a, b) => a.number - b.number);
}

// ---------- plan → memories ----------
function planMemories() {
  const feat = rp.features();
  if (!feat || !PG.plan) return { mems: [], errors: [] };
  const [lo, hi] = feat.memoryBounds;
  const keepN = PG.load === 'keep' ? Math.max(0, Math.min(PG.keep, hi - lo + 1)) : 0;
  const used = new Set(PG.load === 'fill' ? PG.mems.filter(m => !m.empty).map(m => m.number) : []);
  let next = lo + keepN;
  const out = [], errors = [];
  for (const c of PG.plan.channels) {
    while (used.has(next)) next++;
    if (next > hi) { errors.push({ name: c.name, message: 'No free slot left' }); continue; }
    const m = newMemory(next);
    m.name = c.name; m.rxFreqHz = c.rx_hz; m.mode = c.mode === 'NFM' ? 'NFM' : 'FM';
    m.duplex = c.duplex || ''; m.offsetHz = c.duplex === 'split' ? c.tx_hz : (c.offset_hz || 0);
    m.toneMode = c.tone_mode || '';
    if (c.ctcss_tx) m.rTone = c.ctcss_tx;
    m.cTone = c.ctcss_rx || c.ctcss_tx || m.cTone;
    if (c.dcs_tx) m.dtcsCode = parseInt(c.dcs_tx, 10);
    if (c.dcs_rx) m.rxDtcsCode = parseInt(c.dcs_rx, 10);
    if (c.dcs_polarity) m.dtcsPolarity = c.dcs_polarity;
    if (c.cross_mode) m.crossMode = c.cross_mode;
    m.power = c.power || 'High'; m.comment = c.why?.summary || c.comment || '';
    const fit = fitMemory(m, feat);
    if (fit.errors.length) errors.push({ name: c.name, message: fit.errors.map(e => e.message).join('; ') });
    else out.push(fit.mem);
    used.add(next); next++;
  }
  // replace: everything past the kept channels is cleared
  if (PG.load !== 'fill') {
    const taken = new Set(out.map(m => m.number));
    for (let n = lo + keepN; n <= hi; n++) if (!taken.has(n) && PG.mems.find(x => x.number === n && !x.empty)) out.push(newMemory(n, true));
  }
  return { mems: out, errors };
}

const writeRadio = () => run('Writing the radio', async () => {
  const { mems, errors } = planMemories();
  if (errors.length) throw new Error(`${errors.length} channel${errors.length > 1 ? 's' : ''} can't go on this radio: ${errors.slice(0, 3).map(e => `${e.name} (${e.message})`).join(', ')}`);
  const next = mergeInto(PG.mems, mems);
  let r;
  try { r = await rp.write(next, null, progress); }
  catch (e) { if (e.backup?.image) saveFile(`before-trip-backup-${stamp()}.img`, rp.saveImage(e.backup.image), 'application/octet-stream'); throw e; }
  PG.result = r; PG.mems = next;
  PG.note = `Written and read back${r?.verified === false ? ', but the read-back did NOT match. Your backup is in Downloads.' : '. It checks out.'}`;
  if (r?.backup?.image) saveFile(`before-trip-backup-${stamp()}.img`, rp.saveImage(r.backup.image), 'application/octet-stream');
});
const writeEdited = () => run('Writing the radio', async () => {
  const r = await rp.write(PG.mems, null, progress);
  PG.result = r;
  PG.note = 'Written and read back.';
});

// ---------- trip ----------
function areaBody() {
  if (PG.mode === 'circle') return PG.center ? { center: PG.center, radius_km: PG.radius } : null;
  if (PG.mode === 'route') return PG.route.length > 1 ? { route: PG.route, corridor_km: PG.corridor } : null;
  return PG.state ? { state: PG.state, from: PG.center || undefined } : null;
}
function radioBody() {
  const f = rp.features(), name = PG.info?.modelName || rp.model || 'UV-5R';
  const known = PG.models.find(m => m.model === name) || PG.models.find(m => m.model === 'UV-5R');
  const out = { family: 'baofeng', model: known?.model || 'UV-5R' };
  if (f) {
    out.slots = f.memoryBounds[1] - f.memoryBounds[0] + 1;
    out.bands = f.validBands.filter(([a, b]) => b - a > 1e6).map(([a, b]) => [a / 1e6, b / 1e6]);
  }
  return out;
}
const makePlan = () => run('Planning', async () => {
  const area = areaBody();
  if (!area) throw new Error(PG.mode === 'route' ? 'Tap the map at least twice to draw the route.' : PG.mode === 'state' ? 'Pick a state.' : 'Tap the map where you’re going.');
  const radio = radioBody();
  PG.plan = await api('api/trip/plan', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({
    area, radio, prefs: { include_simplex: PG.prefs.simplex, include_noaa: PG.prefs.noaa, open_only: PG.prefs.openOnly, include_frs: PG.prefs.frs,
      max_channels: radio.slots || 128, sort: PG.mode === 'route' ? 'along_route' : 'reach', fetch_terrain: true },
  }) });
  await planMarkers();
});
const prefetch = () => run('Saving the area for offline', async () => {
  const a = areaBody();
  if (!a) throw new Error('Set the area first.');
  const q = a.center ? `lat=${a.center[0]}&lon=${a.center[1]}&radius_km=${a.radius_km}` : a.route ? `route=${encodeURIComponent(a.route.map(p => p.join(',')).join(';'))}&corridor_km=${a.corridor_km}` : `state=${a.state}`;
  const r = await api('api/trip/area/prefetch?' + q + '&wait=1');
  PG.note = `Saved for offline${r?.states?.length ? `: repeaters for ${r.states.join(', ')}` : ''}${r?.tiles_done != null ? `, ${r.tiles_done} terrain tiles` : ''}. Plans for this area work without internet now.`;
  // Map tiles for the trip: atlas pre-seeds the corridor or circle (USGS to
  // z15-16, NAIP imagery to z17-18) in the background; progress shows below.
  if (typeof ATLAS !== 'undefined' && ATLAS.status.state !== 'off' && !a.state) {
    try {
      const name = a.route ? `trip route ${a.route.length} pts` : `trip ${a.center.map(v => v.toFixed(2)).join(',')}`;
      PG.seeds = await ATLAS.seed(a, name);
      PG.note += ` Map tiles: ${PG.seeds.map(j => `${j.spec?.name?.split('· ')[1] || 'job'} ~${Math.round((j.est?.approx_bytes || 0) / 1e6)} MB`).join(', ')} queued on atlas.`;
      watchSeeds();
    } catch (e) { PG.note += ' Map tiles not pre-seeded: ' + e.message; }
  }
});
let seedTimer = 0;
function watchSeeds() {
  clearInterval(seedTimer);
  seedTimer = setInterval(async () => {
    if (!PG.seeds?.length) return clearInterval(seedTimer);
    try {
      PG.seeds = await Promise.all(PG.seeds.map(j => ATLAS.seedStatus(j.id).then(n => ({ ...n, est: j.est })).catch(() => j)));
      const done = PG.seeds.every(j => ['done', 'failed', 'cancelled'].includes(j.state));
      const el = $('pg-seeds');
      if (el) el.replaceChildren(...PG.seeds.map(seedRow));
      if (done) clearInterval(seedTimer);
    } catch { }
  }, 10000);
}
const seedRow = (j) => h('div', { class: 'small' }, `${j.spec?.name || 'map tiles'}: ${j.state} ${j.percent ?? 0}%${j.eta ? ' · ETA ' + j.eta : ''}`,
  h('div', { class: 'bar', style: `--v:${(j.percent || 0) / 100}` }));

// ---------- map ----------
let map, layer;
function initMap() {
  if (map || !$('pg-map')) return;
  map = L.map('pg-map', { zoomControl: true });
  addBaseMaps(map, 'trip');
  layer = L.layerGroup().addTo(map);
  const home = homePos();
  map.setView(home || [39.7, -80.00], home ? 8 : 6);
  map.on('click', (ev) => {
    const p = [+ev.latlng.lat.toFixed(5), +ev.latlng.lng.toFixed(5)];
    if (PG.mode === 'route') PG.route.push(p); else PG.center = p;
    PG.plan = null; drawArea(); draw();
  });
  new ResizeObserver(() => map.invalidateSize()).observe($('pg-map'));
}
function drawArea() {
  if (!layer) return;
  layer.clearLayers();
  const home = homePos();
  if (home) L.circleMarker(home, { radius: 5, color: '#f2a33a', weight: 2 }).bindTooltip('station').addTo(layer);
  if (PG.mode === 'circle' && PG.center) L.circle(PG.center, { radius: PG.radius * 1000, color: '#8ec5ff', weight: 1.5, fillOpacity: 0.06 }).addTo(layer);
  if (PG.mode === 'route' && PG.route.length) {
    L.polyline(PG.route, { color: '#8ec5ff', weight: 3 }).addTo(layer);
    for (const p of PG.route) L.circleMarker(p, { radius: 3, color: '#8ec5ff' }).addTo(layer);
  }
  for (const mk of PG.marks || []) mk.addTo(layer);
}
async function planMarkers() {
  PG.marks = [];
  const ids = new Set(PG.plan.channels.map(c => c.why?.repeater_id).filter(Boolean));
  if (!ids.size) { drawArea(); return; }
  const a = areaBody(), c = a.center || (a.route ? a.route[Math.floor(a.route.length / 2)] : homePos());
  const r = a.radius_km || Math.min(400, (a.corridor_km || 50) + routeLenKm(a.route || []) / 2) || 200;
  try {
    const near = await api(`api/repeaters/near?lat=${c[0]}&lon=${c[1]}&radius_km=${Math.min(400, Math.ceil(r))}&limit=1000`);
    for (const rep of near.results || []) {
      if (!ids.has(rep.id) || rep.lat == null) continue;
      const ch = PG.plan.channels.find(x => x.why?.repeater_id === rep.id);
      const v = ch.why?.reach?.verdict || 'unknown';
      PG.marks.push(L.circleMarker([rep.lat, rep.lon], { radius: 7, color: verdictColor[v], weight: 2, fillOpacity: 0.5 })
        .bindTooltip(`${ch.name} ${mhz(ch.rx_hz)} · ${v}${rep.loc_precision === 'approx' ? ' · position approximate' : ''}`));
    }
  } catch { }
  drawArea();
}
function routeLenKm(r) { let s = 0; for (let i = 1; i < r.length; i++) s += distKm(r[i - 1][0], r[i - 1][1], r[i][0], r[i][1]); return s; }

// ---------- drawing ----------
// outline icon + FCC photo of the identified radio (hardware.js), once one is read
function hwRadioBadge() {
  if (typeof hwBadge !== 'function') return '';
  const m = PG.info?.model && hwMatchRadio(PG.info.model);
  return m ? hwBadge(m.id) : '';
}
function draw() {
  if (!$('pg-radio')) return;
  drawRadio(); drawTrip(); drawPlan(); drawLoad();
}

function drawRadio() {
  const sup = serialSupport();
  const live = PG.mems.filter(m => !m.empty);
  $('pg-radio').replaceChildren(
    h('div', { class: 'row between' }, h('h2', { class: 'pg-radio-h' }, 'Your radio', hwRadioBadge(), PG.info ? h('span', { class: 'small muted' }, `${PG.info.modelName || PG.info.model || ''}${PG.info.firmware ? ' · ' + PG.info.firmware : ''}`) : ''),
      h('div', { class: 'row gap wrap' },
        h('button', { class: 'btn', type: 'button', disabled: !sup.ok || !!PG.busy, onclick: connect }, rp.io ? 'Reconnect' : 'Connect cable'),
        h('button', { class: 'btn primary', type: 'button', disabled: !sup.ok || !!PG.busy, onclick: readRadio }, 'Read radio'),
        h('button', { class: 'btn', type: 'button', disabled: !!PG.busy, onclick: openImg }, 'Open .img'))),
    !sup.ok ? h('p', { class: 'tt-warn small' }, sup.reason, ' You can still open a CHIRP .img file and plan a trip here.') : '',
    PG.info?.confidence === 'medium' && PG.info.candidates?.length ? h('p', { class: 'tt-warn small' }, `Several models answer the same way (${PG.info.candidates.join(', ')}). If the channels look scrambled, read again after picking yours.`) : '',
    PG.busy ? h('div', { class: 'pg-busy' }, h('span', {}, PG.busy + '…'), h('div', { class: 'tt-meter', id: 'pg-bar', style: `--v:${PG.prog}` }, h('i'))) : '',
    PG.err ? h('p', { class: 'pg-err' }, PG.err) : '',
    PG.note && !PG.busy ? h('p', { class: 'small' }, PG.note) : '',
    live.length ? h('div', { class: 'row gap wrap' },
      h('button', { class: 'btn', type: 'button', onclick: exportCSV }, 'Export CSV'),
      h('button', { class: 'btn', type: 'button', onclick: importCSV }, 'Import CSV'),
      h('button', { class: 'btn', type: 'button', onclick: () => saveFile(`radio-${stamp()}.img`, rp.saveImage(), 'application/octet-stream') }, 'Save .img'),
      h('button', { class: 'btn', type: 'button', disabled: !rp.io || !!PG.busy, onclick: writeEdited }, 'Write these channels')) : '',
    live.length ? h('div', { class: 'pg-tblwrap' }, h('table', { class: 'tbl' },
      h('thead', {}, h('tr', {}, ...['#', 'Name', 'Receive', 'Transmit', 'Tone', 'Mode', 'Power'].map(x => h('th', {}, x)))),
      h('tbody', {}, ...live.map(m => h('tr', {},
        h('td', { class: 'mono' }, m.number), h('td', {}, m.name || h('span', { class: 'muted' }, '—')), h('td', { class: 'mono' }, mhz(m.rxFreqHz)),
        h('td', { class: 'mono' }, m.duplex === 'off' ? 'off' : m.duplex ? `${m.duplex === 'split' ? '' : m.duplex}${mhz(m.txFreqHz || m.rxFreqHz)}` : 'same'),
        h('td', { class: 'mono' }, toneText(m)), h('td', {}, m.mode), h('td', {}, m.power || ''))))))
      : h('div', { class: 'empty' }, sup.ok ? 'Plug the programming cable into this computer, connect, then read the radio. A backup .img downloads every time you read.' : 'No radio read yet.'));
}
function toneText(m) {
  switch (m.toneMode) {
    case 'Tone': return `T ${m.rTone}`;
    case 'TSQL': return `TSQL ${m.cTone}`;
    case 'DTCS': return `D${String(m.dtcsCode).padStart(3, '0')}${m.dtcsPolarity?.[0] === 'R' ? 'I' : 'N'}`;
    case 'Cross': return m.crossMode;
    default: return '';
  }
}

function drawTrip() {
  const seg = (k, l) => h('button', { class: PG.mode === k ? 'on' : '', type: 'button', onclick: () => { PG.mode = k; PG.plan = null; PG.marks = []; drawArea(); draw(); } }, l);
  const chk = (k, l) => h('label', { class: 'pg-chk' }, h('input', { type: 'checkbox', checked: PG.prefs[k], onchange: (ev) => { PG.prefs[k] = ev.target.checked; } }), l);
  $('pg-tripctl').replaceChildren(
    h('div', { class: 'seg', role: 'tablist' }, seg('circle', 'Around a place'), seg('route', 'Along a route'), seg('state', 'A whole state')),
    PG.mode === 'circle' ? h('label', { class: 'pg-range' }, h('span', { class: 'small muted' }, `Radius ${PG.radius} km`),
      h('input', { type: 'range', min: 10, max: 300, step: 5, value: PG.radius, oninput: (ev) => { PG.radius = +ev.target.value; ev.target.previousSibling.textContent = `Radius ${PG.radius} km`; drawArea(); } })) : '',
    PG.mode === 'route' ? h('div', { class: 'row gap wrap' },
      h('label', { class: 'pg-range' }, h('span', { class: 'small muted' }, `Within ${PG.corridor} km of the route`),
        h('input', { type: 'range', min: 5, max: 80, step: 5, value: PG.corridor, oninput: (ev) => { PG.corridor = +ev.target.value; ev.target.previousSibling.textContent = `Within ${PG.corridor} km of the route`; } })),
      h('button', { class: 'btn', type: 'button', onclick: () => { PG.route.pop(); PG.plan = null; drawArea(); draw(); } }, 'Undo point'),
      h('button', { class: 'btn', type: 'button', onclick: () => { PG.route = []; PG.plan = null; drawArea(); draw(); } }, 'Clear route')) : '',
    PG.mode === 'state' ? h('select', { class: 'pg-sel', onchange: (ev) => { PG.state = ev.target.value; PG.plan = null; } }, h('option', { value: '' }, 'Pick a state'), ...STATES.map(s => h('option', { value: s, selected: PG.state === s }, s))) : '',
    h('p', { class: 'small muted' }, { circle: 'Tap the map where you’re going.', route: 'Tap the map along the way, in order. Repeaters are sorted by where you’ll pass them.', state: 'Every repeater in the state we know of. Tap the map where you’ll mostly be, so reach can be judged from there.' }[PG.mode]),
    h('div', { class: 'row gap wrap' }, chk('simplex', 'Simplex calling channels'), chk('noaa', 'NOAA weather'), chk('openOnly', 'Open repeaters only'), chk('frs', 'FRS (listen only)')),
    h('div', { class: 'row gap wrap' },
      h('button', { class: 'btn primary', type: 'button', disabled: !!PG.busy, onclick: makePlan }, 'Make the plan'),
      h('button', { class: 'btn', type: 'button', disabled: !!PG.busy, onclick: prefetch }, 'Save this area for offline')),
    h('div', { id: 'pg-seeds' }, ...(PG.seeds || []).map(seedRow)));
}

function drawPlan() {
  const p = PG.plan;
  if (!p) { $('pg-plan').replaceChildren(h('h2', {}, 'The plan'), h('div', { class: 'empty' }, 'Set where you’re going above, then make the plan.')); return; }
  const n = (k) => p.channels.filter(c => c.kind === k).length;
  $('pg-plan').replaceChildren(
    h('h2', {}, 'The plan', h('span', { class: 'small muted' }, `${p.channels.length} of ${p.slots} slots · ${n('repeater')} repeaters, ${n('simplex')} simplex, ${n('noaa')} NOAA`)),
    p.terrain ? h('p', { class: 'small muted' }, `Terrain for ${p.terrain.tiles_have} of ${p.terrain.tiles_need} map tiles on hand; reach worked out for ${p.terrain.paths_known} repeaters${p.terrain.paths_unknown ? `, unknown for ${p.terrain.paths_unknown}` : ''}.`) : '',
    h('div', { class: 'pg-tblwrap' }, h('table', { class: 'tbl' },
      h('thead', {}, h('tr', {}, ...['Name', 'Receive', 'Transmit', 'Tone', 'Reach', 'Why'].map(x => h('th', {}, x)))),
      h('tbody', {}, ...p.channels.map(c => {
        const rc = c.why?.reach;
        return h('tr', {},
          h('td', {}, h('b', {}, c.name)), h('td', { class: 'mono' }, mhz(c.rx_hz)),
          h('td', { class: 'mono' }, c.duplex === 'off' ? 'listen only' : c.duplex ? `${c.duplex}${(c.offset_hz / 1e6).toFixed(3)}` : 'same'),
          h('td', { class: 'mono' }, c.tone_mode === 'Tone' ? `T ${c.ctcss_tx}` : c.tone_mode === 'TSQL' ? `TSQL ${c.ctcss_rx || c.ctcss_tx}` : c.tone_mode === 'DTCS' ? `D${c.dcs_tx}` : c.tone_mode || ''),
          h('td', {}, rc ? h('span', { class: 'pill ' + (verdictCls[rc.verdict] || ''), title: rc.status === 'known' ? `hear ${rc.down_margin_db?.toFixed(0)} dB, talk ${rc.up_margin_db?.toFixed(0)} dB · ${rc.terrain || ''}` : rc.reason || '' }, rc.verdict) : ''),
          h('td', { class: 'small' }, c.why?.summary || c.comment || '', ...(c.why?.notes || []).map(x => h('div', { class: 'muted' }, x))));
      })))),
    (p.notes || []).length ? h('details', { class: 'small muted' }, h('summary', {}, 'How reach is worked out'), ...p.notes.map(x => h('p', {}, x))) : '',
    p.skipped?.length ? h('details', { class: 'small muted' }, h('summary', {}, `${p.skipped.length} left out`), ...p.skipped.slice(0, 60).map(s => h('div', {}, `${s.call || s.id} ${mhz(s.output_hz)}: ${s.reason}`))) : '');
}

function drawLoad() {
  const host = $('pg-load');
  if (!PG.plan) { host.hidden = true; return; }
  host.hidden = false;
  const feat = rp.features();
  const opt = (k, l, extra) => h('label', { class: 'pg-chk' }, h('input', { type: 'radio', name: 'pg-load', checked: PG.load === k, onchange: () => { PG.load = k; draw(); } }), l, extra || '');
  const { mems, errors } = feat ? planMemories() : { mems: [], errors: [] };
  const adds = mems.filter(m => !m.empty).length, clears = mems.filter(m => m.empty).length;
  host.replaceChildren(h('h2', {}, 'Load it into the radio'),
    !feat ? h('p', { class: 'small' }, 'Read the radio first (or open its .img), so the plan can be fitted to its slots, bands and name length.') : h('div', { class: 'pg-load' },
      opt('replace', 'Replace every channel with the plan'),
      opt('keep', 'Keep my first ', h('input', { type: 'number', min: 0, max: 127, value: PG.keep, class: 'pg-num', onchange: (ev) => { PG.keep = +ev.target.value; draw(); } }), ' channels, plan after them'),
      opt('fill', 'Only fill empty slots'),
      h('p', { class: 'small' }, `${adds} channel${adds === 1 ? '' : 's'} go on${clears ? `, ${clears} old one${clears === 1 ? '' : 's'} cleared` : ''}. The write reads the radio first and downloads that as a backup, then writes, then reads it back to check.`),
      errors.length ? h('div', { class: 'tt-warn small' }, `${errors.length} won't fit: `, errors.slice(0, 8).map(e => `${e.name} (${e.message})`).join(', ')) : '',
      h('button', { class: 'btn primary', type: 'button', disabled: !rp.io || !!PG.busy || !adds, onclick: writeRadio }, rp.io ? 'Write the plan to the radio' : 'Connect the cable to write'),
      h('button', { class: 'btn', type: 'button', disabled: !adds, onclick: () => saveFile(`trip-${stamp()}.csv`, toChirpCSV(mergeInto(PG.mems.filter(m => !mems.some(x => x.number === m.number)), mems.filter(m => !m.empty))), 'text/csv') }, 'Download as CHIRP CSV')));
}

view('program', {
  enter() {
    if (!PG.models.length) api('api/trip/radios').then(m => { PG.models = Array.isArray(m) ? m : []; }).catch(() => { });
    draw();
    requestAnimationFrame(() => { initMap(); drawArea(); });
  },
});
// this module loads after boot.js routed; catch a direct #program link.
// route() already made program the current view (with nothing to enter
// yet), so it won't enter again: do it here.
if (location.hash === '#program') { if (curView === 'program') VIEWS.program._enter(); else route(); }
