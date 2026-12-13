'use strict';
// Ham map: ham repeaters, NOAA Weather Radio and the other voice
// transmitters the frequency database has a location for, on a 2D map and
// over a 3D model of the real terrain around the station, with the line
// of sight and first Fresnel zone of a selected path.
//
// The 3D view draws the cached DEM (api/terrain/grid). WebGL draws the
// terrain where the browser has it; otherwise a Canvas 2D isometric render
// draws the same grid with the same colors and the same projection. The
// overlays (pins, skyline, the path and its zone) are always Canvas 2D on
// top, from the same projection, so both look alike.

const KR_KM = 4 / 3 * 6371; // 4/3 earth radius
const dropM = (dKm) => dKm * dKm / (2 * KR_KM) * 1000;

const HM = {
  kinds: new Set(['ham_a', 'ham_d', 'nwr', 'other']), verds: new Set(['good', 'marginal', 'poor', 'unknown']),
  mode: 'map', items: [], sel: null, selPath: null, map: null, layer: null, pathLayer: null, t3: null, loaded: 0,
};
const HM_KIND = {
  ham_a: ['Ham FM', 'R'], ham_d: ['Ham digital', 'D'], nwr: ['NOAA', 'W'], fm: ['FM broadcast', 'F'], other: ['Other voice', 'V'],
};
const HM_VERD = { good: ['Good', '--ok'], marginal: ['Marginal', '--warn'], poor: ['Poor', '--bad'], unknown: ['Unknown', '--muted'] };
const hmKm = (v) => v == null ? '—' : v < 10 ? v.toFixed(1) + ' km' : Math.round(v) + ' km';

// ---------- data ----------
function hmFromRepeater(r) {
  const re = r.reach || {};
  const v = { likely: 'good', marginal: 'marginal', unlikely: 'poor' }[re.hear] || 'unknown';
  return {
    key: 'rpt:' + r.id, id: r.id, src: 'rpt', kind: r.analog ? 'ham_a' : 'ham_d', name: r.call || r.id, lat: r.lat, lon: r.lon,
    freq: r.output_hz, dist: r.dist_km, verdict: v, farAMSL: re.repeater_antenna_amsl_m,
    sub: `${fmtF(r.output_hz)} ${(r.modes || []).join('/')} · ${[r.city, r.state].filter(Boolean).join(', ')}${r.loc_precision === 'approx' ? ' · approximate site' : ''}`,
    why: re.status === 'known' ? `hear ${re.hear} (${fxs(re.down_margin_db, 0)} dB), talk ${re.talk} (${fxs(re.up_margin_db, 0)} dB) from a handheld here` : 'no terrain for this path',
  };
}
function hmFromTx(t) {
  const kind = t.category === 'nwr' ? 'nwr' : t.category === 'broadcast_fm' ? 'fm' : 'other';
  const hd = t.heard, p = t.path;
  let v = 'unknown', why = '';
  if (hd?.checks) {
    const r = hd.heard / hd.checks;
    v = r >= 0.5 ? 'good' : r > 0 ? 'marginal' : 'poor';
    why = `heard on ${Math.round(r * 100)} % of ${hd.checks} scanner checks`;
  } else if (p?.status === 'known') {
    const z = p.min_clearance_zones;
    v = z == null ? 'unknown' : z >= 0.6 ? 'good' : z >= 0 ? 'marginal' : 'poor';
    why = `terrain only: ${p.verdict}, ${fx(p.diffraction_db, 0)} dB diffraction`;
  } else why = 'no terrain for this path';
  return {
    key: 'tx:' + t.id, id: t.id, src: 'tx', kind, name: t.callsign || t.name, lat: t.lat, lon: t.lon, freq: t.freq_hz, dist: p?.dist_km,
    verdict: v, why, farAMSL: p?.far_amsl_m, sub: `${fmtF(t.freq_hz)} ${t.mode || ''} · ${[t.city, t.state].filter(Boolean).join(', ')}`,
  };
}
async function hmLoad() {
  const st = await lkStation();
  if (!st) throw new Error('station position not known yet');
  const [rp, tx] = await Promise.all([
    api(`api/repeaters/near?lat=${st.lat}&lon=${st.lon}&radius_km=80&reach=1&limit=500`).catch(() => null),
    api('api/link/transmitters?radius_km=100').catch(() => null)]);
  HM.fix = await api('api/sensors/locations').catch(() => null); // sensors placed from signal strength (estimates)
  const items = [];
  for (const r of rp?.results || []) if (r.has_loc !== false && r.lat != null) items.push(hmFromRepeater(r));
  for (const t of tx?.transmitters || []) items.push(hmFromTx(t));
  items.sort((a, b) => (a.dist ?? 1e9) - (b.dist ?? 1e9));
  HM.items = items; HM.loaded = Date.now();
  HM.err = !rp && !tx ? 'repeater directory and frequency database both unreachable' : !rp ? 'repeater directory unreachable' : !tx ? 'frequency database unreachable' : '';
}
const hmVisible = () => HM.items.filter(x => HM.kinds.has(x.kind) && HM.verds.has(x.verdict));

// ---------- view ----------
view('hammap', {
  async enter() {
    if (!this.init) {
      this.init = true;
      for (const b of $('hm-mode').children) b.onclick = () => this.setMode(b.dataset.m);
      $('hm-help').replaceChildren(...hmHelp());
    }
    this.chips();
    if (!HM.map) {
      HM.map = L.map('hm-map', { worldCopyJump: true });
      addBaseMaps(HM.map, 'hammap');
      HM.layer = L.layerGroup().addTo(HM.map);
      HM.pathLayer = L.layerGroup().addTo(HM.map);
      const home = homePos();
      HM.map.setView(home || [39.7, -80], home ? 9 : 6);
      new ResizeObserver(() => HM.map.invalidateSize()).observe($('hm-map'));
    }
    setTimeout(() => HM.map.invalidateSize(), 50);
    if (!HM.items.length || Date.now() - HM.loaded > 600e3) {
      $('hm-count').textContent = 'loading…';
      try { await hmLoad(); } catch (e) { HM.err = e.message; }
    }
    this.chips();
    this.draw();
    if (HM.mode === '3d') hm3d();
  },
  leave() { HM.t3?.stop(); },
  setMode(m) {
    HM.mode = m;
    for (const b of $('hm-mode').children) { b.classList.toggle('on', b.dataset.m === m); b.setAttribute('aria-pressed', String(b.dataset.m === m)); }
    $('hm-map').hidden = m !== 'map'; $('hm-3d').hidden = m !== '3d';
    if (m === '3d') hm3d(); else { HM.t3?.stop(); setTimeout(() => HM.map.invalidateSize(), 30); }
  },
  chips() {
    const n = (k) => HM.items.filter(x => x.kind === k).length, nv = (k) => HM.items.filter(x => x.verdict === k).length;
    const chip = (set, key, label, count, swatch) => h('button', { type: 'button', class: 'hm-chip' + (set.has(key) ? ' on' : ''), 'aria-pressed': String(set.has(key)),
      onclick: () => { set.has(key) ? set.delete(key) : set.add(key); this.chips(); this.draw(); } }, swatch || '', `${label} `, h('span', { class: 'muted' }, String(count)));
    $('hm-kinds').replaceChildren(...Object.entries(HM_KIND).map(([k, [l, letter]]) => chip(HM.kinds, k, l, n(k), h('b', { class: 'hm-pin-s' }, letter))));
    $('hm-verds').replaceChildren(...Object.entries(HM_VERD).map(([k, [l, c]]) => chip(HM.verds, k, l, nv(k), h('i', { class: 'hm-dot', style: `background:var(${c})` }))));
  },
  draw() {
    const list = hmVisible();
    $('hm-count').textContent = HM.err ? HM.err : `${list.length} shown of ${HM.items.length}`;
    // map
    HM.layer.clearLayers();
    const home = homePos();
    if (home) stationMarker(HM.map, home, HM.layer);
    for (const f of HM.fix?.estimated || []) { // estimated, never a pin: dashed ellipse, labeled as such
      const e = f.estimate;
      L.polygon(ellipseRing(e.lat, e.lon, e.semi_major_m, e.semi_minor_m, e.axis_deg), { color: '#f2a33a', weight: 1.5, dashArray: '6 4', fillOpacity: 0.08 })
        .bindTooltip(`<b>${esc(f.key)}</b><br>Estimated location from signal strength (95% ellipse, ${e.semi_major_m} × ${e.semi_minor_m} m)`)
        .on('click', () => openDetail('sensor', f.key)).addTo(HM.layer);
    }
    for (const x of list) {
      const icon = L.divIcon({ className: '', html: `<b class="hm-pin v-${x.verdict}${HM.sel?.key === x.key ? ' sel' : ''}" aria-hidden="true">${HM_KIND[x.kind][1]}</b>`, iconSize: [22, 22], iconAnchor: [11, 11] });
      L.marker([x.lat, x.lon], { icon, title: `${x.name} ${HM_KIND[x.kind][0]}`, keyboard: true })
        .bindTooltip(`<b>${esc(x.name)}</b> ${esc(HM_KIND[x.kind][0])}<br>${esc(x.sub)}<br>${hmKm(x.dist)} · ${esc(HM_VERD[x.verdict][0])}: ${esc(x.why)}`)
        .on('click', () => hmSelect(x, true)).addTo(HM.layer);
    }
    // table
    $('hm-table').replaceChildren(h('thead', {}, h('tr', {}, ...['Name', 'Kind', 'Frequency', 'Distance', 'Verdict'].map(t => h('th', {}, t)))),
      h('tbody', {}, ...(list.length ? list.slice(0, 200).map(x => h('tr', { class: HM.sel?.key === x.key ? 'on' : '', onclick: () => hmSelect(x, true) },
        h('td', {}, h('a', { href: x.src === 'rpt' ? '#d/repeater/' + encodeURIComponent(x.id) : '#d/signal/' + encodeURIComponent(x.id), onclick: (e) => { e.preventDefault(); e.stopPropagation(); hmSelect(x, true); } }, h('b', {}, x.name)), h('div', { class: 'small muted' }, x.sub.split(' · ').slice(1).join(' · '))), h('td', {}, HM_KIND[x.kind][0]),
        h('td', { class: 'mono' }, fmtF(x.freq)), h('td', {}, hmKm(x.dist)),
        h('td', {}, h('span', { class: 'hm-v' }, h('i', { class: 'hm-dot', style: `background:var(${HM_VERD[x.verdict][1]})` }), HM_VERD[x.verdict][0]), h('div', { class: 'small muted' }, x.why))))
        : [h('tr', {}, h('td', { colspan: 5, class: 'muted' }, HM.items.length ? 'Nothing matches the filters.' : 'No transmitters loaded.'))])));
    HM.t3?.redraw();
  },
});

// Select a transmitter: highlight it, fetch its path for the map and the
// 3D view, and open its detail when asked.
async function hmSelect(x, open) {
  HM.sel = x; HM.selPath = null;
  VIEWS.hammap.draw();
  const st = LK.station;
  $('hm-sel').replaceChildren(h('b', {}, x.name), ` ${HM_KIND[x.kind][0]} · ${x.sub} · ${hmKm(x.dist)} · `, h('span', { class: 'hm-v' }, h('i', { class: 'hm-dot', style: `background:var(${HM_VERD[x.verdict][1]})` }), HM_VERD[x.verdict][0]), ` (${x.why}) `,
    h('a', { href: '#', onclick: (e) => { e.preventDefault(); hmOpen(x); } }, 'details'));
  if (open && HM.mode === 'map') hmOpen(x);
  try { HM.selPath = await hmPath(x, st); } catch { HM.selPath = null; }
  if (HM.sel !== x) return;
  HM.pathLayer.clearLayers();
  const home = homePos();
  if (home) L.polyline([home, [x.lat, x.lon]], { color: cssVar('--accent'), weight: 2, dashArray: HM.selPath?.blocked ? '6 6' : null }).addTo(HM.pathLayer);
  HM.t3?.redraw();
}
function hmOpen(x) { if (x.src === 'rpt') openDetail('repeater', x.id); else openDetail('signal', x.id); }

// hmPath returns drawable points {d,g,b,los,f1} for the selected item.
async function hmPath(x, st) {
  if (x.src === 'rpt') {
    const d = await api(`api/repeaters/id/${encodeURIComponent(x.id)}?lat=${st.lat}&lon=${st.lon}`);
    return { points: reachToPoints(d.profile), blocked: d.reach?.blocked, reach: d.reach };
  }
  const p = await api(`api/link/path?lat=${x.lat}&lon=${x.lon}&freq_hz=${x.freq}` + (x.farAMSL ? `&amsl_m=${x.farAMSL}` : '&agl_m=30'));
  return { points: p.points || [], blocked: !p.line_of_sight, path: p };
}
// The trip planner's profile (internal/reach) draws the sight line bent
// down by the bulge; the profile chart draws the ground raised instead.
function reachToPoints(pr) {
  if (!pr?.points?.length) return [];
  const D = pr.points.at(-1).dist_m;
  return pr.points.map(q => {
    const b = q.dist_m * (D - q.dist_m) / (2 * KR_KM * 1000);
    return { d: q.dist_m / 1000, g: q.ground_m, b, los: q.sight_m + b, f1: q.fresnel_m };
  });
}

// ---------- repeater detail ----------
DETAIL.repeater = async (id) => {
  const st = await lkStation();
  const d = await api(`api/repeaters/id/${encodeURIComponent(id)}` + (st ? `?lat=${st.lat}&lon=${st.lon}` : ''));
  const r = d.repeater, re = d.reach;
  $('d-title').replaceChildren(`${r.call || id} · ${fmtF(r.output_hz)}`);
  const tone = (t) => t ? (t.kind === 'ctcss' ? `${t.hz} Hz` : `${t.kind} ${t.code ?? ''}`) : null;
  const pts = reachToPoints(d.profile);
  const body = [h('div', { class: 'd-grid' },
    section('Repeater', dl([['Callsign', r.call], ['Output', fmtF(r.output_hz)], ['Input', r.input_hz ? `${fmtF(r.input_hz)} (${fxs((r.input_hz - r.output_hz) / 1e6, 3)} MHz)` : null],
      ['Tone', tone(r.tone_encode)], ['Modes', (r.modes || []).join(', ')], ['Where', [r.city, r.state].filter(Boolean).join(', ') + (r.loc_precision === 'approx' ? ' (approximate site)' : '')],
      ['Status', r.status], ['Use', r.use], ['Linked', (r.linked || []).join(', ')], ['Notes', r.notes],
      ['Sources', h('span', {}, ...(r.sources || []).map((s, i) => [i ? ', ' : '', s.url ? h('a', { href: s.url, target: '_blank', rel: 'noopener' }, s.source) : s.source]).flat())]])),
    re ? section('From a handheld at the station', nerdGrid([
      ['Hear it', re.hear, '', `Down link margin ${fxs(re.down_margin_db, 1)} dB over the handheld’s 12 dB SINAD point (${fx(re.down_dbm, 1)} dBm at the radio).`],
      ['Talk in', re.talk, '', `Up link margin ${fxs(re.up_margin_db, 1)} dB at the repeater’s receiver (${fx(re.up_dbm, 1)} dBm).${re.low_power_ok ? ' Low power is enough.' : ''}`],
      ['Terrain', re.terrain, '', 'Worst point of the path, as the trip planner words it.'],
      ['Worst clearance', fx(re.worst_fresnel_pct, 0), '% of F1', `${fx(re.worst_at_km, 1)} km from the station: ground ${fx(re.worst_ground_m, 0)} m, sight line ${fx(re.worst_sight_m, 0)} m.`],
      ['Diffraction', fx(re.diffraction_db, 1), 'dB', `Bullington equivalent knife edge, v = ${fx(re.diffraction_v, 2)}.`],
      ['Path loss', fx(re.path_loss_db, 1), 'dB', `${re.loss_model}. Free space ${fx(re.free_space_db, 1)} dB, Egli ${fx(re.egli_db, 1)} dB.`],
      ['Repeater antenna', fx(re.repeater_antenna_amsl_m, 0), 'm AMSL', `HAAT on this radial ${fx(re.repeater_haat_m, 0)} m.`],
      ['Handheld antenna', fx(re.handheld_antenna_amsl_m, 0), 'm AMSL', 'DEM ground at the station + 1.5 m.'],
    ])) : section('From the station', h('p', { class: 'muted' }, 'Station position not known yet.'))),
    pts.length ? section('Terrain path', profileChart({ points: pts }, { farName: r.call || 'repeater' })) : section('Terrain path', h('p', { class: 'muted' }, re?.reason || 'No elevation data for this path.')),
    re?.assumptions?.length ? section('Assumptions', h('ul', { class: 'small' }, ...re.assumptions.map(a => h('li', {}, a)))) : '',
    h('p', { class: 'small muted' }, 'This is the trip planner’s model (internal/reach, ported from the FM radio): Egli or free space plus one Bullington edge, both directions, for a handheld at head height where the station is.'),
  ];
  $('d-body').replaceChildren(...body);
};

// ---------- 3D terrain ----------
async function hm3d() {
  const host = $('hm-3d');
  if (!HM.t3) HM.t3 = new Terrain3D(host);
  HM.t3.start();
  const st = await lkStation();
  if (!st) { HM.t3.note('Station position not known yet.'); return; }
  if (!HM.t3.grid || HM.t3.gridR !== HM.t3.radius) {
    HM.t3.note('Loading terrain…');
    try {
      const n = HM.t3.radius > 40 ? 201 : 161;
      const g = await api(`api/terrain/grid?lat=${st.lat}&lon=${st.lon}&radius_km=${HM.t3.radius}&n=${n}`);
      HM.t3.setGrid(g, st);
    } catch (e) { HM.t3.note('Terrain unavailable: ' + e.message); return; }
  }
  HM.t3.redraw();
}

class Terrain3D {
  constructor(host) {
    this.host = host; this.az = 200; this.tilt = 35; this.zoom = 1.3; this.exag = 3; this.radius = 30;
    const bar = h('div', { class: 'hm-3dbar row gap wrap' },
      h('div', { class: 'seg', role: 'group', 'aria-label': 'Rotate' },
        h('button', { type: 'button', 'aria-label': 'Turn left 15 degrees', onclick: () => this.turn(-15) }, 'Turn left'), h('button', { type: 'button', 'aria-label': 'Turn right 15 degrees', onclick: () => this.turn(15) }, 'Turn right'),
        h('button', { type: 'button', onclick: () => { this.tilt = this.tilt > 70 ? 35 : 89; this.redraw(); } }, 'Top / tilt')),
      this.seg('Height ×', [1, 3, 6, 10], () => this.exag, (v) => { this.exag = v; this.redraw(); }),
      this.seg('Radius km', [15, 30, 60], () => this.radius, (v) => { this.radius = v; hm3d(); }),
      this.badge = h('span', { class: 'small muted' }));
    this.wrap = h('div', { class: 'hm-3dwrap', tabindex: 0, role: 'img', 'aria-label': 'Terrain around the station in 3D. Drag to turn, scroll or pinch to zoom, arrow keys to turn and tilt.' });
    this.base = h('canvas', { class: 'hm-cv' }); this.over = h('canvas', { class: 'hm-cv hm-over' });
    this.msg = h('div', { class: 'hm-3dmsg small muted' });
    this.wrap.append(this.base, this.over, this.msg);
    this.legend = h('div', { class: 'd-legend' }, h('span', {}, h('i', { class: 'lk-k-los' }), 'line of sight'), h('span', {}, h('i', { class: 'lk-k-zone' }), 'first Fresnel zone'),
      h('span', {}, h('i', { style: 'background:var(--bad)' }), 'ground inside 60 % of the zone'), h('span', {}, h('i', { style: 'background:var(--muted)' }), 'skyline (horizon mask, drawn 15 % of the way out)'));
    host.append(bar, this.wrap, this.legend, h('p', { class: 'small muted' }, 'Ground heights are lowered by the 4/3-earth drop from the station, so a straight line from the station is a radio ray. Tap a pin to draw its path.'));
    this.gl = null;
    if (GFX.gl) { try { this.gl = new TerrainGL(this.base); } catch (e) { this.gl = null; } }
    this.badge.textContent = this.gl ? 'WebGL' : 'Canvas 2D (isometric)';
    this.events();
    new ResizeObserver(() => this.redraw()).observe(this.wrap);
  }
  seg(label, vals, get, set) {
    const g = h('div', { class: 'seg', role: 'group', 'aria-label': label });
    const paint = () => { for (const b of g.children) { b.classList.toggle('on', +b.dataset.v === get()); b.setAttribute('aria-pressed', String(+b.dataset.v === get())); } };
    for (const v of vals) g.append(h('button', { type: 'button', 'data-v': v, onclick: () => { set(v); paint(); } }, `${v}${label.startsWith('Height') ? '×' : ' km'}`));
    paint();
    return g;
  }
  start() { this.on = true; this.redraw(); }
  stop() { this.on = false; }
  note(t) { this.msg.textContent = t; this.msg.hidden = !t; }
  turn(d) { this.az = (this.az + d + 360) % 360; this.redraw(); }
  events() {
    const pts = new Map(); let moved = 0, pinch = 0;
    const w = this.wrap;
    w.addEventListener('pointerdown', (e) => { w.setPointerCapture(e.pointerId); pts.set(e.pointerId, [e.clientX, e.clientY]); moved = 0; if (pts.size === 2) { const [a, b] = [...pts.values()]; pinch = Math.hypot(a[0] - b[0], a[1] - b[1]); } });
    w.addEventListener('pointermove', (e) => {
      if (!pts.has(e.pointerId)) return;
      const [x0, y0] = pts.get(e.pointerId); pts.set(e.pointerId, [e.clientX, e.clientY]);
      if (pts.size === 2) { const [a, b] = [...pts.values()]; const d = Math.hypot(a[0] - b[0], a[1] - b[1]); if (pinch) this.zoom = Math.min(8, Math.max(0.5, this.zoom * d / pinch)); pinch = d; moved += 10; this.redraw(); return; }
      const dx = e.clientX - x0, dy = e.clientY - y0; moved += Math.abs(dx) + Math.abs(dy);
      this.az = (this.az - dx * 0.4 + 360) % 360; this.tilt = Math.min(89, Math.max(8, this.tilt + dy * 0.3)); this.redraw();
    });
    const up = (e) => { if (pts.has(e.pointerId) && pts.size === 1 && moved < 6) this.pick(e); pts.delete(e.pointerId); if (pts.size < 2) pinch = 0; };
    w.addEventListener('pointerup', up); w.addEventListener('pointercancel', (e) => pts.delete(e.pointerId));
    w.addEventListener('wheel', (e) => { e.preventDefault(); this.zoom = Math.min(8, Math.max(0.5, this.zoom * Math.exp(-e.deltaY * 0.0015))); this.redraw(); }, { passive: false });
    w.addEventListener('keydown', (e) => {
      const k = { ArrowLeft: () => this.turn(-10), ArrowRight: () => this.turn(10), ArrowUp: () => { this.tilt = Math.min(89, this.tilt + 5); this.redraw(); }, ArrowDown: () => { this.tilt = Math.max(8, this.tilt - 5); this.redraw(); }, '+': () => { this.zoom = Math.min(8, this.zoom * 1.2); this.redraw(); }, '-': () => { this.zoom = Math.max(0.5, this.zoom / 1.2); this.redraw(); } }[e.key];
      if (k) { e.preventDefault(); k(); }
    });
  }
  setGrid(g, st) {
    this.grid = g; this.gridR = g.radius_km; this.st = st; this.note(g.missing === g.n * g.n ? 'No terrain tiles cached for this area.' : g.missing ? `${g.missing} cells have no terrain tile and are left out.` : '');
    const n = g.n, step = g.step_km, R = g.radius_km, E = g.elev, nd = g.no_data;
    const H = new Float32Array(n * n), ok = new Uint8Array(n * n);
    for (let r = 0; r < n; r++) for (let c = 0; c < n; c++) {
      const i = r * n + c, x = -R + c * step, y = R - r * step;
      ok[i] = E[i] !== nd; H[i] = ok[i] ? E[i] - dropM(Math.hypot(x, y)) : 0;
    }
    const lo = g.min_m ?? 0, hi = g.max_m ?? 1;
    // hypsometric tint + hillshade (sun from the northwest, 45° up)
    const C = new Float32Array(n * n * 3);
    const tint = [[0, [88, 112, 80]], [0.35, [132, 136, 96]], [0.65, [168, 146, 108]], [1, [226, 218, 196]]];
    const at = (r, c) => H[Math.min(n - 1, Math.max(0, r)) * n + Math.min(n - 1, Math.max(0, c))];
    const sx = -Math.SQRT1_2 * Math.SQRT1_2, sy = Math.SQRT1_2 * Math.SQRT1_2, sz = Math.SQRT1_2;
    for (let r = 0; r < n; r++) for (let c = 0; c < n; c++) {
      const i = r * n + c;
      const dzdx = (at(r, c + 1) - at(r, c - 1)) / (2 * step * 1000) * 2, dzdy = (at(r - 1, c) - at(r + 1, c)) / (2 * step * 1000) * 2;
      const len = Math.hypot(dzdx, dzdy, 1), lam = Math.max(0, (-dzdx * sx - dzdy * sy + sz) / len);
      const f = Math.min(1, Math.max(0, (E[i] - lo) / (hi - lo || 1)));
      let k = 0; while (k < tint.length - 2 && f > tint[k + 1][0]) k++;
      const [f0, c0] = tint[k], [f1, c1] = tint[k + 1], u = (f - f0) / (f1 - f0);
      const shade = 0.45 + 0.75 * lam;
      for (let j = 0; j < 3; j++) C[i * 3 + j] = Math.min(255, (c0[j] + (c1[j] - c0[j]) * u) * shade) / 255;
    }
    this.H = H; this.ok = ok; this.C = C;
    this.zref = st.antenna_amsl_m;
    this.gl?.setMesh(n, step, R, H, ok, C);
  }
  // Same projection as the WebGL shader.
  view() {
    const W = this.wrap.clientWidth, Hh = this.wrap.clientHeight, R = this.gridR || this.radius;
    const a = this.az * Math.PI / 180, t = this.tilt * Math.PI / 180;
    // fit the turned square (and its relief) to the box
    const c = Math.cos(a), s = Math.sin(a), sp = Math.sin(t), cp = Math.cos(t), span = Math.abs(c) + Math.abs(s);
    const relief = this.grid ? ((this.grid.max_m ?? 0) - (this.grid.min_m ?? 0)) / 1000 * this.exag : 0;
    const k = this.zoom * 0.94 * Math.min(W / (2 * R * span), Hh / (2 * R * span * sp + relief * cp + 0.001));
    return { W, H: Hh, c, s, sp, cp, k, cx: W / 2, cy: Hh / 2 + relief * cp * k / 2, R, ex: this.exag, zref: this.zref || 0 };
  }
  proj(v, x, y, hm) {
    const xr = x * v.c - y * v.s, yr = x * v.s + y * v.c, z = (hm - v.zref) / 1000 * v.ex;
    return [v.cx + v.k * xr, v.cy - v.k * (yr * v.sp + z * v.cp), yr * v.cp - z * v.sp];
  }
  groundAt(x, y) { // apparent height under (x, y) km, bilinear; null outside the grid
    const g = this.grid; if (!g) return null;
    const n = g.n, fc = (x + g.radius_km) / g.step_km, fr = (g.radius_km - y) / g.step_km;
    const c = Math.floor(fc), r = Math.floor(fr);
    if (c < 0 || r < 0 || c >= n - 1 || r >= n - 1) return null;
    const i = r * n + c;
    if (!this.ok[i] || !this.ok[i + 1] || !this.ok[i + n] || !this.ok[i + n + 1]) return null;
    const u = fc - c, w = fr - r;
    return this.H[i] * (1 - u) * (1 - w) + this.H[i + 1] * u * (1 - w) + this.H[i + n] * (1 - u) * w + this.H[i + n + 1] * u * w;
  }
  redraw() {
    if (!this.on || this.pending) return;
    this.pending = true;
    requestAnimationFrame(() => { this.pending = false; this.draw(); });
  }
  draw() {
    const v = this.view();
    if (!v.W || !v.H) return;
    const dpr = Math.min(2, devicePixelRatio || 1);
    for (const cv of [this.base, this.over]) { const w = Math.round(v.W * dpr), hh = Math.round(v.H * dpr); if (cv.width !== w || cv.height !== hh) { cv.width = w; cv.height = hh; } }
    if (this.gl) this.gl.draw(v, dpr); else this.draw2d(v, dpr);
    this.drawOverlay(v, dpr);
  }
  // Canvas 2D: every grid cell as a shaded quad, far cells first.
  draw2d(v, dpr) {
    const g = this.base.getContext('2d');
    g.setTransform(dpr, 0, 0, dpr, 0, 0);
    g.clearRect(0, 0, v.W, v.H);
    const gr = this.grid; if (!gr) return;
    const n = gr.n, step = gr.step_km, R = gr.radius_km, H = this.H, ok = this.ok, C = this.C;
    const P = new Float32Array(n * n * 2);
    for (let r = 0; r < n; r++) for (let c = 0; c < n; c++) {
      const i = r * n + c, p = this.proj(v, -R + c * step, R - r * step, H[i]);
      P[i * 2] = p[0]; P[i * 2 + 1] = p[1];
    }
    // far to near: the side of the grid the camera looks toward first
    const rows = [...Array(n - 1).keys()], cols = [...Array(n - 1).keys()];
    if (v.c < 0) rows.reverse(); // rows run north → south; north is far when cos(az) > 0
    if (v.s > 0) cols.reverse(); // columns run west → east; east is far when sin(az) > 0
    const outer = Math.abs(v.c) >= Math.abs(v.s);
    const cell = (r, c) => {
      const i = r * n + c, j = i + 1, k = i + n, l = k + 1;
      if (!ok[i] || !ok[j] || !ok[k] || !ok[l]) return;
      const rr = (C[i * 3] + C[j * 3] + C[k * 3] + C[l * 3]) * 63.75, gg = (C[i * 3 + 1] + C[j * 3 + 1] + C[k * 3 + 1] + C[l * 3 + 1]) * 63.75, bb = (C[i * 3 + 2] + C[j * 3 + 2] + C[k * 3 + 2] + C[l * 3 + 2]) * 63.75;
      const col = `rgb(${rr | 0},${gg | 0},${bb | 0})`;
      g.fillStyle = col; g.strokeStyle = col;
      g.beginPath(); g.moveTo(P[i * 2], P[i * 2 + 1]); g.lineTo(P[j * 2], P[j * 2 + 1]); g.lineTo(P[l * 2], P[l * 2 + 1]); g.lineTo(P[k * 2], P[k * 2 + 1]); g.closePath();
      g.fill(); g.stroke();
    };
    g.lineWidth = 0.6;
    if (outer) for (const r of rows) for (const c of cols) cell(r, c);
    else for (const c of cols) for (const r of rows) cell(r, c);
  }
  drawOverlay(v, dpr) {
    const g = this.over.getContext('2d');
    g.setTransform(dpr, 0, 0, dpr, 0, 0);
    g.clearRect(0, 0, v.W, v.H);
    if (!this.grid || !this.st) return;
    const P = (x, y, hm) => this.proj(v, x, y, hm);
    const fg = cssVar('--fg'), mut = cssVar('--muted'), acc = cssVar('--accent'), acc2 = cssVar('--accent-2'), bad = cssVar('--bad');
    g.font = `11px ${cssVar('--mono') || 'monospace'}`;
    // north marker
    const R = v.R, [nx, ny] = P(0, R * 1.04, this.zref);
    g.fillStyle = fg; g.textAlign = 'center'; g.fillText('N', nx, ny);
    // skyline fence at 15 % of the radius
    const hz = this.st.horizon;
    if (hz) {
      const rf = R * 0.15;
      g.strokeStyle = mut; g.lineWidth = 1.4; g.beginPath();
      for (let az = 0; az <= 360; az += 2) {
        const a = az * Math.PI / 180, x = rf * Math.sin(a), y = rf * Math.cos(a);
        const hh = this.zref + rf * 1000 * Math.tan(hz.el_deg[az % 360] * Math.PI / 180); // apparent angle: the drop is already in it
        const [sx, sy] = P(x, y, hh); az ? g.lineTo(sx, sy) : g.moveTo(sx, sy);
      }
      g.stroke();
      g.lineWidth = 1; g.globalAlpha = 0.6;
      for (let az = 0; az < 360; az += 30) {
        const a = az * Math.PI / 180, x = rf * Math.sin(a), y = rf * Math.cos(a), gr = this.groundAt(x, y);
        if (gr == null) continue;
        const [x1, y1] = P(x, y, gr), [x2, y2] = P(x, y, this.zref + rf * 1000 * Math.tan(hz.el_deg[az] * Math.PI / 180));
        g.beginPath(); g.moveTo(x1, y1); g.lineTo(x2, y2); g.stroke();
      }
      g.globalAlpha = 1;
    }
    // selected path: zone ribbon, ground line colored by clearance, line of sight
    const sel = HM.sel, sp = HM.selPath;
    if (sel && sp?.points?.length) {
      const pts = sp.points, D = pts.at(-1).d, brg = bearingDeg(this.st.lat, this.st.lon, sel.lat, sel.lon) * Math.PI / 180;
      const tilt = (q) => q.d * D / (2 * KR_KM) * 1000; // straight line from the station, bulge to drop
      const XY = (q) => [q.d * Math.sin(brg), q.d * Math.cos(brg)];
      const up = pts.map(q => { const [x, y] = XY(q); return P(x, y, q.los + q.f1 - tilt(q)); });
      const dn = pts.map(q => { const [x, y] = XY(q); return P(x, y, q.los - q.f1 - tilt(q)); });
      g.fillStyle = acc2; g.globalAlpha = 0.25; g.beginPath();
      up.forEach(([x, y], i) => i ? g.lineTo(x, y) : g.moveTo(x, y)); for (let i = dn.length - 1; i >= 0; i--) g.lineTo(dn[i][0], dn[i][1]);
      g.closePath(); g.fill(); g.globalAlpha = 1;
      g.lineWidth = 2;
      for (let i = 1; i < pts.length; i++) {
        const q = pts[i], p0 = pts[i - 1], clr = q.f1 > 0 ? (q.los - q.g - q.b) / q.f1 : 9;
        const [x0, y0] = XY(p0), [x1, y1] = XY(q);
        const a = P(x0, y0, p0.g + p0.b - tilt(p0)), b = P(x1, y1, q.g + q.b - tilt(q));
        g.strokeStyle = clr < 0.6 ? bad : mut; g.beginPath(); g.moveTo(a[0], a[1]); g.lineTo(b[0], b[1]); g.stroke();
      }
      g.strokeStyle = acc; g.lineWidth = 2.2;
      for (let i = 1; i < pts.length; i++) {
        const q = pts[i], p0 = pts[i - 1], [x0, y0] = XY(p0), [x1, y1] = XY(q);
        const a = P(x0, y0, p0.los - tilt(p0)), b = P(x1, y1, q.los - tilt(q));
        g.setLineDash(q.los < q.g + q.b ? [4, 4] : []);
        g.beginPath(); g.moveTo(a[0], a[1]); g.lineTo(b[0], b[1]); g.stroke();
      }
      g.setLineDash([]);
    }
    // pins
    this.hits = [];
    const pin = (x, y, top, color, letter, label, item) => {
      const gr = this.groundAt(x, y);
      const [gx, gy] = P(x, y, gr ?? top), [tx, ty] = P(x, y, top);
      g.strokeStyle = fg; g.globalAlpha = 0.7; g.lineWidth = 1; g.beginPath(); g.moveTo(gx, gy); g.lineTo(tx, ty); g.stroke(); g.globalAlpha = 1;
      g.fillStyle = color; g.strokeStyle = cssVar('--panel'); g.lineWidth = 2;
      g.beginPath(); g.arc(tx, ty, 8, 0, 7); g.fill(); g.stroke();
      g.fillStyle = '#fff'; g.textAlign = 'center'; g.font = `700 9px ${cssVar('--mono') || 'monospace'}`; g.fillText(letter, tx, ty + 3);
      if (label) { g.fillStyle = fg; g.textAlign = 'left'; g.font = `600 11px ${cssVar('--font') || 'sans-serif'}`; g.fillText(label, tx + 11, ty + 4); }
      if (item) this.hits.push([tx, ty, item]);
    };
    pin(0, 0, this.zref, acc, 'S', 'station');
    let beyond = 0;
    const list = hmVisible();
    for (const x of list) {
      const d = x.dist ?? 0;
      if (d > R * 1.0) { beyond++; continue; }
      const b = bearingDeg(this.st.lat, this.st.lon, x.lat, x.lon) * Math.PI / 180;
      const px = d * Math.sin(b), py = d * Math.cos(b);
      const top = (x.farAMSL ?? (this.groundAt(px, py) ?? this.zref)) - dropM(d);
      pin(px, py, top, cssVar(HM_VERD[x.verdict][1]), HM_KIND[x.kind][1], HM.sel?.key === x.key ? x.name : '', x);
    }
    this.badge.textContent = (this.gl ? 'WebGL' : 'Canvas 2D (isometric)') + (beyond ? ` · ${beyond} shown on the map are past ${R} km` : '');
  }
  pick(e) {
    const r = this.wrap.getBoundingClientRect(), x = e.clientX - r.left, y = e.clientY - r.top;
    let best = null, bd = 18;
    for (const [hx, hy, item] of this.hits || []) { const d = Math.hypot(hx - x, hy - y); if (d < bd) { bd = d; best = item; } }
    if (best) hmSelect(best, false);
  }
}

// WebGL terrain: one triangle list with per-vertex color, the same
// orthographic projection as Terrain3D.proj, depth tested.
class TerrainGL {
  constructor(cv) {
    const gl = cv.getContext('webgl', { antialias: true, premultipliedAlpha: true, alpha: true });
    if (!gl) throw new Error('no WebGL');
    this.gl = gl;
    this.prog = glProgram(gl,
      'attribute vec3 p;attribute vec3 col;uniform vec4 rot;uniform vec4 vp;uniform vec3 zz;uniform float dr;varying vec3 vc;' +
      'void main(){float xr=p.x*rot.x-p.y*rot.y;float yr=p.x*rot.y+p.y*rot.x;float z=(p.z-zz.x)/1000.0*zz.y;' +
      'float sx=vp.z+zz.z*xr;float sy=vp.w-zz.z*(yr*rot.z+z*rot.w);float d=(yr*rot.w-z*rot.z);' +
      'gl_Position=vec4(sx/vp.x*2.0-1.0,1.0-sy/vp.y*2.0,clamp(d/dr,-1.0,1.0),1.0);vc=col;}',
      'precision mediump float;varying vec3 vc;void main(){gl_FragColor=vec4(vc,1.0);}');
    this.buf = gl.createBuffer(); this.count = 0;
  }
  setMesh(n, step, R, H, ok, C) {
    const out = [];
    const v = (i, r, c) => out.push(-R + c * step, R - r * step, H[i], C[i * 3], C[i * 3 + 1], C[i * 3 + 2]);
    for (let r = 0; r < n - 1; r++) for (let c = 0; c < n - 1; c++) {
      const i = r * n + c, j = i + 1, k = i + n, l = k + 1;
      if (!ok[i] || !ok[j] || !ok[k] || !ok[l]) continue;
      v(i, r, c); v(j, r, c + 1); v(k, r + 1, c); v(j, r, c + 1); v(l, r + 1, c + 1); v(k, r + 1, c);
    }
    const gl = this.gl, a = new Float32Array(out);
    gl.bindBuffer(gl.ARRAY_BUFFER, this.buf); gl.bufferData(gl.ARRAY_BUFFER, a, gl.STATIC_DRAW);
    this.count = a.length / 6; this.R = R;
  }
  draw(v, dpr) {
    const gl = this.gl, p = this.prog;
    gl.viewport(0, 0, gl.canvas.width, gl.canvas.height);
    gl.clearColor(0, 0, 0, 0); gl.clear(gl.COLOR_BUFFER_BIT | gl.DEPTH_BUFFER_BIT);
    if (!this.count) return;
    gl.enable(gl.DEPTH_TEST); gl.depthFunc(gl.LEQUAL);
    gl.useProgram(p);
    gl.bindBuffer(gl.ARRAY_BUFFER, this.buf);
    const lp = gl.getAttribLocation(p, 'p'), lc = gl.getAttribLocation(p, 'col');
    gl.enableVertexAttribArray(lp); gl.vertexAttribPointer(lp, 3, gl.FLOAT, false, 24, 0);
    gl.enableVertexAttribArray(lc); gl.vertexAttribPointer(lc, 3, gl.FLOAT, false, 24, 12);
    gl.uniform4f(gl.getUniformLocation(p, 'rot'), v.c, v.s, v.sp, v.cp);
    gl.uniform4f(gl.getUniformLocation(p, 'vp'), v.W, v.H, v.cx, v.cy);
    gl.uniform3f(gl.getUniformLocation(p, 'zz'), v.zref, v.ex, v.k);
    gl.uniform1f(gl.getUniformLocation(p, 'dr'), v.R * 2 + 20);
    gl.drawArrays(gl.TRIANGLES, 0, this.count);
  }
}

// ---------- how to read this ----------
function hmHelp() {
  const p = (t) => h('p', {}, t);
  return [h('h2', {}, 'How to read this'),
    p('Line of sight is the straight line between the two antennas. At VHF and UHF most of the signal follows it.'),
    p('The first Fresnel zone is the football-shaped space around that line where most of the energy travels. Its radius is √(λ·d1·d2/d), widest in the middle: about 71 m at the middle of a 10 km path on 2 m, 40 m on 70 cm.'),
    p('Keep at least 60 % of that radius clear of ground and the path acts like free space. Less than that and it starts losing signal, even when you can still see the other antenna.'),
    p('When a ridge cuts the line itself, some signal still gets over it by diffraction: the ridge acts like a knife edge and bends part of the energy down behind it. The loss is J(v) from ITU-R P.526, about 6 dB when the ridge just touches the line and 20 to 30 dB when it stands well above it.'),
    p('Earth bulge: on a long path the curve of the earth rises into the middle of it. Everything here uses 4/3 of the real earth radius, the usual allowance for the air bending radio back down a little.'),
    p('Colors: green good, amber marginal, red poor, gray unknown, with the letter for the kind (R ham FM, D ham digital, W NOAA, F FM broadcast, V other voice). Repeaters use the trip planner’s hear verdict for a handheld at the station. The others use what the scanner actually heard when it has checked them, otherwise the terrain alone.'),
    p('In 3D the heights are stretched (Height ×) so the ridges show. The blue ribbon is the Fresnel zone along the selected path, the orange line is the line of sight (dashed where it goes under ground), and the ground line under it turns red where it gets inside 60 % of the zone. The gray ring near the station is its skyline: how high the surrounding ridges stand, in degrees.'),
    h('p', { class: 'small muted' }, 'Terrain: ' + terrainCredit())];
}
const terrainCredit = () => 'AWS Terrain Tiles (USGS 3DEP/NED, NASA SRTM, USGS GMTED2010, NOAA ETOPO1), cached on the hub.';
