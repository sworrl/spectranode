'use strict';
// Aircraft, ported from Duskfall's AircraftLayer / AircraftPanel / detail
// popup, running on our own receivers only. /api/aircraft is the hub's
// readsb aircraft.json enriched offline by the console (aircraft.go):
// registration, type, operator, country, military/LADD/PIA flags, the
// Duskfall sub-type and VIP watchlist, and tar1090's icon choice. Trails,
// alerts are kept locally; tracks come from the track store (/api/tracks).
// Positions never come from the internet. Photos are an optional online
// extra, cached for good (photos.go).

// ---------- shapes (tar1090 SVGs via Duskfall; see aircraftSvgs.js) ----------
// ADS-B emitter category → shape, for aircraft whose type is unknown
// (Duskfall had no such fallback).
const EMITTER_SHAPES = {
  A1: 'cessna', A2: 'twin_small', A3: 'airliner', A4: 'airliner', A5: 'heavy_2e', A6: 'hi_perf', A7: 'helicopter',
  B1: 'glider', B2: 'balloon', B3: 'unknown', B4: 'cessna', B6: 'uav', B7: 'jet_swept',
  C1: 'ground_square', C2: 'ground_square', C3: 'ground_tower', C4: 'ground_tower', C5: 'ground_tower',
};
const EMITTER_NAMES = {
  A0: 'No category information', A1: 'Light (< 15,500 lb)', A2: 'Small (15,500–75,000 lb)', A3: 'Large (75,000–300,000 lb)',
  A4: 'High-vortex large (B757)', A5: 'Heavy (> 300,000 lb)', A6: 'High performance (> 5 g, > 400 kt)', A7: 'Rotorcraft',
  B0: 'No category information', B1: 'Glider / sailplane', B2: 'Lighter than air', B3: 'Parachutist / skydiver', B4: 'Ultralight / hang glider',
  B6: 'Unmanned aerial vehicle', B7: 'Space / trans-atmospheric vehicle', C1: 'Surface emergency vehicle', C2: 'Surface service vehicle',
  C3: 'Point obstacle', C4: 'Cluster obstacle', C5: 'Line obstacle',
};
// Lookup order: exact type → Duskfall alias → tar1090's own tables (the
// server's `icon`: type designator, ICAO class, emitter category) →
// Duskfall prefix match (only with no tar1090 answer) → emitter category →
// Duskfall category words → generic jet.
function acShape(a) {
  const t = (a.t || '').toString();
  const key = t.toLowerCase().replace(/[-\s/]/g, '');
  if (key && TAR1090_SVGS[key]) return TAR1090_SVGS[key];
  const alias = key && (ALIASES[key] ?? ALIASES[t.toLowerCase()]);
  if (alias && TAR1090_SVGS[alias]) return TAR1090_SVGS[alias];
  if (a.icon && TAR1090_SVGS[a.icon]) return TAR1090_SVGS[a.icon];
  if (key) {
    for (let len = key.length; len >= 2; len--) if (TAR1090_SVGS[key.slice(0, len)]) return TAR1090_SVGS[key.slice(0, len)];
  }
  if (EMITTER_SHAPES[a.category]) return TAR1090_SVGS[EMITTER_SHAPES[a.category]];
  const words = `${a.sub_type || ''} ${a.desc || ''}`.toLowerCase();
  for (const [k, s] of Object.entries(CATEGORY_FALLBACKS)) if (words.includes(k) && TAR1090_SVGS[s]) return TAR1090_SVGS[s];
  return TAR1090_SVGS.jet_swept;
}

// ---------- colors (Duskfall) ----------
const SUB_TYPE_COLORS = { airliner: '#3b82f6', heavy: '#8b5cf6', cargo: '#f59e0b', bizjet: '#06b6d4', general_aviation: '#22c55e', helicopter: '#f97316', light: '#94a3b8', unknown: '#888888' };
// Duskfall colored military by a 2-character hex prefix; we have the real
// ICAO allocation country, so key the same palette by country code.
const MIL_COUNTRY_COLORS = { US: '#3b82f6', GB: '#ef4444', DE: '#f59e0b', FR: '#8b5cf6', CA: '#ec4899', IL: '#06b6d4', AU: '#22c55e', CN: '#dc2626', RU: '#b91c1c', NL: '#fb923c', IT: '#a3e635', ES: '#fbbf24' };
const milColor = (a) => MIL_COUNTRY_COLORS[a.country_code] || '#f97316';
function altitudeColor(alt) {
  if (alt == null || alt === 'ground' || alt <= 0) return '#888888';
  if (alt < 1000) return '#00ff00';
  if (alt < 5000) return '#7fff00';
  if (alt < 10000) return '#ffff00';
  if (alt < 20000) return '#ff8800';
  if (alt < 30000) return '#ff4400';
  if (alt < 40000) return '#ff0000';
  return '#ff00ff';
}
const ALT_BANDS = [0, 1000, 5000, 10000, 20000, 30000, 40000];
const SQUAWK = { 7500: 'HIJACK', 7600: 'COMMS FAIL', 7700: 'EMERGENCY' };
const fmtAlt = (alt) => alt === 'ground' ? 'GND' : alt == null ? '—' : alt > 18000 ? `FL${Math.round(alt / 100)}` : `${Math.round(alt).toLocaleString()} ft`;
const acLabel = (a) => (a.flight || '').trim() || a.r || a.hex.toUpperCase();
const acColor = (a) => a.vip ? a.vip.color : a.mil ? milColor(a) : SUB_TYPE_COLORS[a.sub_type] || '#888888';
const SRC = { '1090': ['1090', '#8ec5ff', 'ADS-B on 1090 MHz'], uat: ['UAT', '#fb923c', 'UAT on 978 MHz'], adsr: ['ADS-R', '#f59e0b', 'ADS-R: rebroadcast of a UAT (978) aircraft'], tisb: ['TIS-B', '#a3a3a3', 'TIS-B: ground radar rebroadcast'], mlat: ['MLAT', '#22c55e', 'multilateration'] };
const srcBadge = (a) => { const s = SRC[a.src]; return s ? h('span', { class: 'chip', style: `--c:${s[1]}`, title: s[2] }, s[0]) : a.src ? h('span', { class: 'chip' }, a.src) : ''; };
const flagImg = (a, size = 16) => a.country_code ? h('img', { class: 'flag', src: 'flags/' + a.country_code + '.svg', alt: a.country_code, title: a.country, width: Math.round(size * 1.5), height: size, loading: 'lazy' }) : '';

// ---------- icons (Duskfall createPlaneIcon / createVipIcon) ----------
const ICON_CACHE = new Map();
function planeIcon(a, label) {
  const vip = a.vip, mil = !!a.mil, emerg = SQUAWK[a.squawk];
  const color = acColor(a);
  const size = vip ? 28 : mil ? 22 : 20;
  const hdg = Math.round((a.track ?? a.true_heading ?? a.calc_track ?? 0) / 5) * 5;
  const s = acShape(a);
  const lbl = label || mil || vip || emerg ? acLabel(a) : '';
  const key = [hdg, color, s.viewBox, vip?.category, emerg, lbl, a.alt_baro > 18000 ? 'fl' : ''].join('|');
  let ic = ICON_CACHE.get(key);
  if (ic) return ic;
  const stroke = mil || vip ? 'rgba(255,255,255,0.6)' : 'rgba(0,0,0,0.55)';
  const ring = vip ? `<div class="ac-vipring" style="border-color:${vip.color}"></div>` : emerg ? '<div class="ac-vipring emerg"></div>' : '';
  const tag = vip ? `<div class="ac-tag" style="background:${vip.color}">${esc(vip.category)}</div>` : emerg ? `<div class="ac-tag emerg">${a.squawk} ${emerg}</div>` : '';
  const text = lbl ? `<div class="ac-lbl" style="color:${color}">${esc(lbl)}</div>` : '';
  ic = L.divIcon({
    className: 'aircraft-icon' + (vip || emerg ? ' vip-aircraft' : ''),
    html: `<div class="ac-wrap" style="width:${size}px;height:${size}px">${ring}<div style="transform:rotate(${hdg}deg);width:${size}px;height:${size}px;display:flex;align-items:center;justify-content:center"><svg viewBox="${s.viewBox}" width="${size}" height="${size}" fill="${color}" stroke="${stroke}" stroke-width="0.4" stroke-linejoin="round">${s.paths}</svg></div>${tag}${text}</div>`,
    iconSize: [size, size], iconAnchor: [size / 2, size / 2],
  });
  if (ICON_CACHE.size > 2000) ICON_CACHE.clear();
  ICON_CACHE.set(key, ic);
  return ic;
}
function silhouette(a, px = 160) {
  const s = acShape(a);
  const el = h('div', { class: 'ac-sil', style: `--c:${acColor(a)}` });
  el.innerHTML = `<svg viewBox="${s.viewBox}" width="${px}" height="${px}" fill="currentColor" stroke="rgba(0,0,0,.35)" stroke-width="0.4">${s.paths}</svg>`;
  return el;
}

// ---------- trails ----------
// /api/tracks rows are [t_ms, lat, lon, alt_ft|null, …]
const rowsToPts = (rows) => (rows || []).filter(r => r[1] != null && r[2] != null).map(r => ({ t: r[0], lat: r[1], lon: r[2], alt: r[3] ?? 0 }));
function trailLines(pts, opts = {}) {
  const segs = [];
  for (let i = 1; i < pts.length; i++) {
    if (pts[i].t - pts[i - 1].t > 10 * 60e3) continue; // a gap: don't draw a line across it
    segs.push(L.polyline([[pts[i - 1].lat, pts[i - 1].lon], [pts[i].lat, pts[i].lon]], { color: altitudeColor(pts[i].alt), weight: opts.weight || 3, opacity: opts.opacity || 0.85, interactive: false }));
  }
  return segs;
}

// ---------- map layer (main Map view) ----------
const ACL = {
  sel: null, selTrail: null, live: {}, liveAt: 0, all: false,
  draw(map, layer) {
    layer.clearLayers();
    // VIP categories with show_trail always get their trail (4 h, as in
    // Duskfall); "all trails" adds the last 30 min for everyone.
    const vipHex = new Set(S.aircraft.filter(a => a.vip?.show_trail).map(a => a.hex));
    for (const [hex, rows] of Object.entries(this.live)) {
      if (!(this.all || vipHex.has(hex)) || hex === this.sel) continue;
      let pts = rowsToPts(rows);
      if (!vipHex.has(hex)) pts = pts.filter(p => p.t > Date.now() - 30 * 60e3);
      for (const l of trailLines(pts, { weight: vipHex.has(hex) ? 2.5 : 1.6, opacity: vipHex.has(hex) ? 0.6 : 0.45 })) l.addTo(layer);
    }
    if (this.selTrail) for (const l of trailLines(this.selTrail)) l.addTo(layer);
    const showLbl = map.getZoom() >= 9;
    for (const a of S.aircraft) {
      if (a.lat == null) continue;
      L.marker([a.lat, a.lon], { icon: planeIcon(a, showLbl), title: acLabel(a), zIndexOffset: a.vip || SQUAWK[a.squawk] ? 1000 : a.mil ? 500 : 0 })
        .bindTooltip(`<b>${esc(acLabel(a))}</b> ${esc(a.t || '')}${a.vip ? ` · <span style="color:${a.vip.color}">${esc(a.vip.category)}</span>` : ''}<br>${fmtAlt(a.alt_baro)} · ${a.gs != null ? Math.round(a.gs) + ' kt' : '—'}${a.src && a.src !== '1090' ? ' · ' + (SRC[a.src]?.[0] || a.src) : ''}`)
        .on('click', () => { this.select(a.hex); openDetail('aircraft', a.hex); })
        .addTo(layer);
    }
    if (Date.now() - this.liveAt > 15000) { this.liveAt = Date.now(); api('api/tracks/live?minutes=240').then(t => { this.live = t || {}; }).catch(() => { this.live = {}; }); }
    if (this.sel && Date.now() - (this.selAt || 0) > 5000) this.select(this.sel);
  },
  async select(hex) {
    this.sel = hex; this.selAt = Date.now();
    try { const t = await api(`api/tracks/${hex}?from=${new Date(Date.now() - 2 * 3600e3).toISOString()}`); this.selTrail = rowsToPts(t.points); } catch { this.selTrail = null; }
  },
};

// ---------- alerts: toasts + list ----------
const ACALERTS = { seen: new Set(), list: [] };
function aircraftAlert(al) {
  if (ACALERTS.seen.has(al.id)) return;
  ACALERTS.seen.add(al.id);
  ACALERTS.list.unshift(al);
  const host = $('toasts') || document.body.appendChild(h('div', { id: 'toasts', class: 'toasts', 'aria-live': 'polite' }));
  const color = al.color || (al.kind === 'emergency' ? '#ed4245' : al.kind === 'military' ? '#f97316' : '#faa81a');
  const t = h('div', { class: 'toast clickable', style: `--c:${color}`, onclick: () => { openDetail('aircraft', al.hex); t.remove(); } },
    h('div', { class: 'toast-k' }, { vip: 'Watchlist', emergency: 'Emergency squawk', military: 'Military' }[al.kind] || al.kind, h('span', { class: 'muted small' }, ' · ' + fmtTime(al.time))),
    h('div', {}, h('b', {}, al.callsign || al.reg || al.hex.toUpperCase()), ' ', al.type || ''),
    h('div', { class: 'small' }, al.reason));
  host.prepend(t);
  setTimeout(() => t.classList.add('out'), 12000);
  setTimeout(() => t.remove(), 12600);
  for (const badge of [$('ac-badge'), $('ac-badge-m')]) if (badge) { badge.textContent = ACALERTS.list.length; badge.hidden = false; }
  if (VIEWS.aircraft?.on) VIEWS.aircraft.renderAlerts();
}

// ---------- Aircraft view ----------
view('aircraft', {
  sortKey: 'alt_baro', sortDir: -1, filter: 'all', q: '', msgs: [],
  enter() {
    if (!this.init) {
      this.init = true;
      $('acv-q').addEventListener('input', (e) => { this.q = e.target.value.trim().toLowerCase(); this.table(); });
      for (const b of $('acv-filter').children) b.onclick = () => { this.filter = b.dataset.f; for (const x of $('acv-filter').children) x.classList.toggle('on', x === b); this.table(); };
      $('acv-legend').replaceChildren(h('span', { class: 'small muted' }, 'ALT'), ...ALT_BANDS.map(a => h('i', { style: `background:${altitudeColor(a || 1)}`, title: a ? a.toLocaleString() + ' ft' : 'ground' })), h('span', { class: 'small muted' }, 'ground → 40,000 ft+'));
    }
    HIST.init();
    this.every(() => this.loadAlerts(), 30000);
    this.every(() => this.loadVisitors(), 60000);
    for (const b of [$('ac-badge'), $('ac-badge-m')]) if (b) b.hidden = true;
    this.update();
  },
  // update(), not render(): app.js calls render() on every live event
  update() { this.stats(); this.table(); },
  async loadAlerts() {
    try { const l = await api('api/aircraft/alerts'); for (const a of l) ACALERTS.seen.add(a.id); ACALERTS.list = l; } catch { }
    this.renderAlerts();
  },
  async loadVisitors() {
    try { this.visitors = await api('api/aircraft/visitors'); } catch { this.visitors = []; }
    const v = (this.visitors || []).filter(x => x.sessions > 1).slice(0, 25);
    $('acv-visitors').replaceChildren(...(v.length ? [h('table', { class: 'tbl clickable' }, h('thead', {}, h('tr', {}, h('th', {}, 'Aircraft'), h('th', {}, 'Type'), h('th', {}, 'Visits'), h('th', {}, 'Closest'), h('th', {}, 'Last seen'))),
      h('tbody', {}, ...v.map(x => h('tr', { onclick: () => openDetail('aircraft', x.hex) },
        h('td', {}, h('b', {}, x.callsigns?.at(-1) || x.reg || x.hex.toUpperCase()), x.reg && x.callsigns?.length ? h('span', { class: 'small muted' }, ' ' + x.reg) : ''),
        h('td', { class: 'small' }, x.type || ''), h('td', {}, x.sessions), h('td', {}, x.closest_km ? x.closest_km + ' km' : '—'), h('td', {}, ago(x.last_seen))))))]
      : [h('div', { class: 'empty' }, 'Repeat visitors appear after an aircraft has been seen on two separate occasions.')]));
  },
  renderAlerts() {
    const l = ACALERTS.list.slice(0, 60);
    $('acv-alerts').replaceChildren(...(l.length ? l.map(al => h('div', { class: 'acal clickable', style: `--c:${al.color || (al.kind === 'emergency' ? '#ed4245' : al.kind === 'military' ? '#f97316' : '#faa81a')}`, onclick: () => openDetail('aircraft', al.hex) },
      h('div', { class: 'acal-t' }, h('b', {}, fmtTime(al.time)), h('span', { class: 'small muted' }, new Date(al.time).toDateString() === new Date().toDateString() ? '' : fmtDT(al.time).split(',')[0])),
      h('div', {}, h('div', {}, h('b', {}, al.callsign || al.reg || al.hex.toUpperCase()), ' ', h('span', { class: 'small muted' }, al.type || ''), ' ', h('span', { class: 'chip', style: `--c:${al.color || '#f97316'}` }, al.category || al.kind)),
        h('div', { class: 'small' }, al.reason))))
      : [h('div', { class: 'empty' }, 'No alerts yet. Watchlist aircraft, military aircraft and emergency squawks raise one.')]));
  },
  stats() {
    const ac = S.aircraft, pos = ac.filter(a => a.lat != null), home = homePos();
    let far = 0; if (home) for (const a of pos) far = Math.max(far, distKm(home[0], home[1], a.lat, a.lon));
    const now = Date.now();
    if (S.acMessages) { this.msgs.push([now, S.acMessages]); this.msgs = this.msgs.filter(m => now - m[0] < 60e3); }
    const [t0, m0] = this.msgs[0] || [now, 0], rate = now - t0 > 5000 ? (S.acMessages - m0) / ((now - t0) / 1000) : 0;
    const n = (f) => ac.filter(f).length;
    $('acv-stats').replaceChildren(...[
      ['Tracked', ac.length, `${pos.length} with position`], ['Messages', rate ? Math.round(rate) + '/s' : '—', 'from our receivers'],
      ['Farthest', far ? Math.round(far) + ' km' : '—', 'from the station'], ['Military', n(a => a.mil), 'ICAO ranges + tar1090-db'],
      ['Watchlist', n(a => a.vip), 'Duskfall VIP list'], ['978 UAT / ADS-R', n(a => a.src === 'uat' || a.src === 'adsr'), 'general aviation'],
      ['Emergency', n(a => SQUAWK[a.squawk]), '7500 / 7600 / 7700'],
    ].map(([k, v, s]) => h('div', { class: 'acs' }, h('div', { class: 'k' }, k), h('div', { class: 'v' }, v), h('div', { class: 's' }, s))));
  },
  table() {
    const home = homePos();
    let list = S.aircraft.map(a => ({ a, dist: home && a.lat != null ? distKm(home[0], home[1], a.lat, a.lon) : null }));
    const f = this.filter;
    if (f === 'mil') list = list.filter(x => x.a.mil);
    if (f === 'vip') list = list.filter(x => x.a.vip);
    if (f === 'uat') list = list.filter(x => x.a.src === 'uat' || x.a.src === 'adsr');
    if (f === 'emerg') list = list.filter(x => SQUAWK[x.a.squawk]);
    if (f === 'int') list = list.filter(x => x.a.interesting || x.a.pia || x.a.ladd);
    if (this.q) list = list.filter(({ a }) => [a.hex, a.flight, a.r, a.t, a.desc, a.operator?.n, a.ownOp, a.country, a.squawk].some(v => v && String(v).toLowerCase().includes(this.q)));
    const k = this.sortKey, d = this.sortDir;
    const val = (x) => k === 'dist' ? x.dist : k === 'callsign' ? acLabel(x.a) : k === 'alt_baro' ? (x.a.alt_baro === 'ground' ? 0 : x.a.alt_baro) : x.a[k];
    list.sort((p, q) => { const a = val(p), b = val(q); if (a == null && b == null) return 0; if (a == null) return 1; if (b == null) return -1; return (a < b ? -1 : a > b ? 1 : 0) * d; });
    const cols = [['callsign', 'Callsign'], ['hex', 'Hex'], ['r', 'Reg'], ['t', 'Type'], ['country', ''], ['operator', 'Operator'], ['alt_baro', 'Alt'], ['gs', 'Spd kt'], ['track', 'Hdg'], ['dist', 'Dist'], ['squawk', 'Sqk'], ['src', 'Src'], ['seen', 'Seen']];
    $('acv-table').replaceChildren(
      h('thead', {}, h('tr', {}, ...cols.map(([key, name]) => h('th', { class: 'sortable', onclick: () => { if (this.sortKey === key) this.sortDir *= -1; else { this.sortKey = key; this.sortDir = key === 'alt_baro' || key === 'gs' ? -1 : 1; } this.table(); } },
        name, this.sortKey === key ? (this.sortDir > 0 ? ' ▲' : ' ▼') : '')))),
      h('tbody', {}, ...(list.length ? list.map(({ a, dist }) => {
        const vr = a.baro_rate ?? a.geom_rate ?? 0, sq = SQUAWK[a.squawk];
        return h('tr', { class: 'clickable' + (sq ? ' emerg' : a.vip ? ' vip' : ''), onclick: () => openDetail('aircraft', a.hex) },
          h('td', {}, h('span', { class: 'ac-type-dot', style: `background:${acColor(a)}` }), h('b', {}, acLabel(a)), a.vip ? h('span', { class: 'chip', style: `--c:${a.vip.color}`, title: a.vip.name }, a.vip.category) : '', a.mil ? h('span', { class: 'chip', style: `--c:${milColor(a)}` }, 'MIL') : ''),
          h('td', { class: 'mono' }, a.hex.toUpperCase()), h('td', {}, a.r || ''), h('td', { title: a.desc || a.type_desc || '' }, a.t || ''),
          h('td', {}, flagImg(a, 12)), h('td', { class: 'small ell', title: a.operator ? `${a.operator.n} (${a.operator.c})` : a.ownOp || '' }, a.operator?.n || a.ownOp || ''),
          h('td', { style: `color:${altitudeColor(a.alt_baro)}`, class: 'mono' }, vr > 100 ? '▲ ' : vr < -100 ? '▼ ' : '', a.alt_baro === 'ground' ? 'ground' : a.alt_baro ?? ''),
          h('td', { class: 'mono' }, a.gs != null ? Math.round(a.gs) : ''), h('td', { class: 'mono' }, a.track != null ? Math.round(a.track) + '°' : ''),
          h('td', { class: 'mono' }, dist != null ? Math.round(dist) : ''), h('td', { class: 'mono', style: sq ? 'color:var(--bad);font-weight:700' : '' }, a.squawk || ''),
          h('td', {}, srcBadge(a)), h('td', { class: 'small muted' }, a.seen != null ? Math.round(a.seen) + ' s' : ''));
      }) : [h('tr', {}, h('td', { colspan: cols.length, class: 'muted' }, this.q || this.filter !== 'all' ? 'No matches.' : 'No aircraft heard right now.'))])));
    $('acv-count').textContent = `${list.length} shown`;
  },
});

// ---------- detail (Duskfall AircraftDetail, extended) ----------
DETAIL.aircraft = async (hex) => {
  if (!S.aircraft.length) await loadAircraft();
  let a = S.aircraft.find(x => x.hex === hex);
  const [trk, visit] = await Promise.all([api(`api/tracks/${hex}?from=${new Date(Date.now() - 24 * 3600e3).toISOString()}`).catch(() => null), api('api/aircraft/visitors?hex=' + hex).catch(() => null)]);
  const pts = rowsToPts(trk?.points);
  if (!a && !visit) throw new Error('not heard recently');
  a ||= { hex, r: visit?.reg, t: visit?.type, desc: visit?.desc, flight: visit?.callsigns?.at(-1), gone: true };
  const color = acColor(a), sq = SQUAWK[a.squawk], vr = a.baro_rate ?? a.geom_rate;
  $('d-title').replaceChildren(h('span', { class: 'ac-type-dot', style: `background:${color}` }), acLabel(a), a.vip ? h('span', { class: 'chip', style: `--c:${a.vip.color};margin-left:8px` }, a.vip.category) : '', a.gone ? h('span', { class: 'pill', style: 'margin-left:8px' }, 'out of range') : '');
  const home = homePos();
  const mapEl = (a.lat != null || pts.length) ? detailMap() : null;
  // Photo: from the on-disk cache, or fetched now when online and allowed
  // (photos.go); otherwise the type silhouette and a line saying why.
  const photoNote = h('div', { class: 'small muted ac-credit' });
  const photoBox = h('div', { class: 'ac-photo' }, silhouette(a));
  if (a.r) {
    const reg = encodeURIComponent(a.r);
    const info = await api(`api/aircraft/photo/${reg}/info`).catch(() => null);
    const credit = (c) => c && c.source !== 'local' ? h('span', {}, `Photo ${c.photographer ? '© ' + c.photographer + ' ' : ''}via ${c.source}`, info?.online && c.link ? h('a', { href: c.link, target: '_blank', rel: 'noopener' }, ' ↗') : '') : c?.source === 'local' ? 'Photo from this station’s aircraft-photos folder' : '';
    if (info?.cached || (info?.online && info.mode !== 'off')) {
      photoNote.textContent = info.cached ? '' : 'Looking for a photo…';
      const img = new Image();
      img.onload = async () => { photoBox.replaceChildren(img); const i2 = await api(`api/aircraft/photo/${reg}/info`).catch(() => null); photoNote.replaceChildren(credit(i2?.credit)); };
      img.onerror = () => { photoNote.textContent = 'No photo of ' + a.r + ' was found.'; };
      img.alt = a.r; img.src = 'api/aircraft/photo/' + reg;
    } else if (info?.credit?.none) photoNote.textContent = 'No photo of ' + a.r + ' was found when last online.';
    else if (info && info.mode === 'off') photoNote.textContent = 'Photos are off (Settings).';
    else photoNote.textContent = 'Photo available when online.';
  }
  const spatial = (k, v, style) => h('div', { class: 'ac-sp' }, h('div', { class: 'k' }, k), h('div', { class: 'v', style }, v));
  const dist = home && a.lat != null ? distKm(home[0], home[1], a.lat, a.lon) : null;
  const brg = dist != null ? (Math.atan2(Math.sin((a.lon - home[1]) * Math.PI / 180) * Math.cos(a.lat * Math.PI / 180), Math.cos(home[0] * Math.PI / 180) * Math.sin(a.lat * Math.PI / 180) - Math.sin(home[0] * Math.PI / 180) * Math.cos(a.lat * Math.PI / 180) * Math.cos((a.lon - home[1]) * Math.PI / 180)) * 180 / Math.PI + 360) % 360 : null;
  $('d-body').replaceChildren(
    a.vip ? h('div', { class: 'ac-vipbox', style: `--c:${a.vip.color}` }, h('b', {}, a.vip.name), h('div', { class: 'small' }, `${a.vip.category}${a.vip.note ? ' · ' + a.vip.note : ''} · matched by ${a.vip.match_type.replace('_', ' ')} (confidence ${a.vip.confidence})`)) : '',
    sq ? h('div', { class: 'wx-alert' }, h('b', {}, `Squawk ${a.squawk}: ${sq}`)) : '',
    h('div', { class: 'd-grid' },
      section('Aircraft', photoBox, photoNote, dl([
        ['Callsign', (a.flight || '').trim() || null], ['ICAO hex', h('span', { class: 'mono' }, a.hex.toUpperCase())], ['Registration', a.r],
        ['Type', a.t ? `${a.t}${a.desc || a.type_desc ? ' · ' + (a.desc || a.type_desc) : ''}` : null],
        ['ICAO class', a.type_class ? `${a.type_class}${a.wtc ? ' · wake ' + a.wtc : ''}` : null],
        ['Sub-type', a.sub_type && a.sub_type !== 'unknown' ? h('span', { style: `color:${SUB_TYPE_COLORS[a.sub_type]}` }, a.sub_type.replace('_', ' ')) : null],
        ['Map category', window.ACCLASS ? (() => { const c = ACCLASS.CATS[ACCLASS.classify(ACCLASS.fromApi(a))]; return `${c.label} · ${c.groupLabel}`; })() : null],
        ['ADS-B category', a.category ? `${a.category} · ${EMITTER_NAMES[a.category] || ''}` : null],
        ['Squawk', a.squawk ? h('span', { style: sq ? 'color:var(--bad);font-weight:700' : '' }, `${a.squawk}${sq ? ' ' + sq : ''}`) : null],
        ['Operator', a.operator ? `${a.operator.n} · ${a.operator.c}${a.operator.r ? ' · radio “' + a.operator.r + '”' : ''}` : null],
        ['Owner / operator', a.ownOp], ['Year', a.year],
        ['Country', a.country ? h('span', {}, flagImg(a, 14), ' ', a.country) : null],
        ['Flags', [a.mil && 'military', a.interesting && 'interesting', a.pia && 'PIA (privacy ICAO address)', a.ladd && 'LADD (limited display)'].filter(Boolean).join(' · ') || null],
        ['Heard via', a.src ? h('span', {}, srcBadge(a), ` ${SRC[a.src]?.[2] || ''} (${a.type})`) : null],
      ])),
      section('Spatial', h('div', { class: 'ac-spatial' },
        spatial('Altitude', fmtAlt(a.alt_baro), `color:${altitudeColor(a.alt_baro)}`),
        spatial('Speed', a.gs != null ? `${Math.round(a.gs)} kt` : 'N/A'),
        spatial('Heading', a.track != null ? `${a.track.toFixed(1)}° ${compass(a.track)}` : 'N/A'),
        spatial('Vert rate', vr ? `${vr > 0 ? '+' : ''}${Math.round(vr)} ft/min` : 'N/A', vr > 100 ? 'color:var(--accent)' : vr < -100 ? 'color:var(--bad)' : ''),
        spatial('Geom alt', a.alt_geom ? `${Math.round(a.alt_geom).toLocaleString()} ft` : 'N/A'),
        spatial('Position', a.lat != null ? `${a.lat.toFixed(3)}°, ${a.lon.toFixed(3)}°` : 'N/A'),
        spatial('From station', dist != null ? `${Math.round(dist)} km at ${Math.round(brg)}° ${compass(brg)}` : 'N/A'),
        spatial('Signal', a.rssi != null ? `${a.rssi} dBFS · ${a.messages} msgs` : 'N/A')),
        visit ? dl([['Visits', `${visit.sessions} (first ${fmtDT(visit.first_seen)}, last ${fmtTime(visit.last_seen)})`], ['Closest', visit.closest_km ? visit.closest_km + ' km' : null], ['Callsigns used', visit.callsigns?.join(', ')]]) : '',
        h('div', { class: 'small muted', style: 'margin-top:8px' }, `Source: our receivers${a.seen != null ? ` · last message ${a.seen} s ago` : ''} · trail ${pts.length} points`))),
    mapEl ? section('Track (colored by altitude, from what we heard)', mapEl, h('div', { class: 'ac-legend' }, ...ALT_BANDS.map(v => h('i', { style: `background:${altitudeColor(v || 1)}`, title: v + ' ft' })))) : '',
    section('Raw', h('details', {}, h('summary', {}, 'aircraft.json + enrichment'), h('pre', { class: 'd-raw mono small' }, JSON.stringify(a, null, 2)))));
  if (mapEl) whenMap(mapEl, (m) => {
    const g = L.layerGroup().addTo(m);
    for (const l of trailLines(pts)) l.addTo(g);
    const ll = [];
    if (a.lat != null) { L.marker([a.lat, a.lon], { icon: planeIcon(a, true) }).addTo(g); ll.push([a.lat, a.lon]); }
    for (const p of pts) ll.push([p.lat, p.lon]);
    if (home) { stationMarker(m, home, g); ll.push(home); }
    if (ll.length > 1) m.fitBounds(ll, { padding: [40, 40], maxZoom: 11 }); else if (ll.length) m.setView(ll[0], 9);
  });
};

$('mp-alltrails')?.addEventListener('change', (e) => { ACL.all = e.target.checked; ACL.liveAt = 0; drawAircraft(); });

// ---------- history: browse a time window and replay it ----------
// Everything here is from the track store: what our receivers heard.
const HIST = {
  map: null, layer: null, tracks: {}, list: [], t0: 0, t1: 0, t: 0, playing: false, speed: 60,
  init() {
    if (this.inited) return;
    this.inited = true;
    const d = new Date();
    $('hist-date').value = `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`;
    $('hist-hour').replaceChildren(...[...Array(24)].map((_, i) => h('option', { value: i, selected: i === Math.max(0, d.getHours() - 1) ? true : null }, String(i).padStart(2, '0') + ':00')));
    $('hist-form').onsubmit = (e) => { e.preventDefault(); this.load(); };
    $('hist-play').onclick = () => this.toggle();
    $('hist-slider').oninput = (e) => { this.t = this.t0 + (+e.target.value / 1000) * (this.t1 - this.t0); this.frame(); };
    $('hist-speed').onchange = (e) => { this.speed = +e.target.value; };
    $('hist-all').onclick = () => this.replay(this.list.map(x => x.hex));
    this.renderList();
  },
  window() {
    const [y, m, dd] = $('hist-date').value.split('-').map(Number);
    const from = new Date(y, m - 1, dd, +$('hist-hour').value), to = new Date(from.getTime() + +$('hist-span').value * 3600e3);
    return [from, to];
  },
  async load() {
    const [from, to] = this.window();
    const q = $('hist-q').value.trim();
    $('hist-note').textContent = 'Loading…';
    try { this.list = await api(`api/tracks/aircraft?from=${from.toISOString()}&to=${to.toISOString()}${q ? '&q=' + encodeURIComponent(q) : ''}`); }
    catch (e) { this.list = []; $('hist-note').textContent = /404/.test(e.message) ? 'The track store isn’t available yet.' : e.message; this.renderList(); return; }
    $('hist-note').textContent = `${this.list.length} aircraft heard ${fmtDT(from)} – ${fmtTime(to)}.`;
    this.renderList();
  },
  renderList() {
    $('hist-list').replaceChildren(...(this.list.length ? [h('table', { class: 'tbl clickable' },
      h('thead', {}, h('tr', {}, h('th', {}, 'Aircraft'), h('th', {}, 'Type'), h('th', {}, 'First'), h('th', {}, 'Last'), h('th', {}, 'Points'))),
      h('tbody', {}, ...this.list.map(x => h('tr', { onclick: () => this.replay([x.hex]) },
        h('td', {}, h('b', {}, (x.flight || '').trim() || x.r || x.hex.toUpperCase()), x.r ? h('span', { class: 'small muted' }, ' ' + x.r) : ''),
        h('td', {}, x.t || ''), h('td', {}, fmtTime(x.first)), h('td', {}, fmtTime(x.last)), h('td', {}, x.points)))))]
      : [h('div', { class: 'empty' }, 'Pick a window and load.')]));
  },
  async replay(hexes) {
    const [from, to] = this.window();
    hexes = hexes.slice(0, 60);
    $('hist-note').textContent = `Loading ${hexes.length} track${hexes.length > 1 ? 's' : ''}…`;
    const got = await Promise.all(hexes.map(hx => api(`api/tracks/${hx}?from=${from.toISOString()}&to=${to.toISOString()}`).catch(() => null)));
    this.tracks = {};
    for (const g of got) if (g?.points?.length) this.tracks[g.hex] = g.points;
    const all = Object.values(this.tracks).flat();
    if (!all.length) { $('hist-note').textContent = 'No positions in that window.'; return; }
    this.t0 = Math.min(...all.map(r => r[0])); this.t1 = Math.max(...all.map(r => r[0])); this.t = this.t0;
    $('hist-player').hidden = false;
    $('hist-mapwrap').hidden = false;
    if (!this.map) {
      this.map = L.map('hist-map', { worldCopyJump: true });
      addBaseMaps(this.map, 'hist');
      this.layer = L.layerGroup().addTo(this.map);
      this.marks = L.layerGroup().addTo(this.map);
    }
    this.layer.clearLayers();
    const ll = [];
    for (const rows of Object.values(this.tracks)) { const pts = rowsToPts(rows); for (const l of trailLines(pts, { weight: 2, opacity: 0.55 })) l.addTo(this.layer); for (const p of pts) ll.push([p.lat, p.lon]); }
    const home = homePos(); if (home) stationMarker(this.map, home, this.layer);
    setTimeout(() => { this.map.invalidateSize(); this.map.fitBounds(ll, { padding: [30, 30], maxZoom: 11 }); }, 50);
    $('hist-note').textContent = `Replaying ${Object.keys(this.tracks).length} aircraft, ${fmtTimeS(this.t0)} – ${fmtTimeS(this.t1)}.`;
    this.frame();
  },
  at(rows, t) {
    // interpolate between the fixes either side of t (no extrapolation past 2 min gaps)
    let lo = 0, hi = rows.length - 1;
    if (t < rows[0][0] || t > rows[hi][0]) return null;
    while (hi - lo > 1) { const m = (lo + hi) >> 1; if (rows[m][0] <= t) lo = m; else hi = m; }
    const a = rows[lo], b = rows[hi];
    if (b[0] - a[0] > 120e3) return t - a[0] < 30e3 ? a : null;
    const f = b[0] === a[0] ? 0 : (t - a[0]) / (b[0] - a[0]);
    const lerp = (i) => a[i] == null || b[i] == null ? a[i] ?? b[i] : a[i] + (b[i] - a[i]) * f;
    return [t, lerp(1), lerp(2), lerp(3), lerp(4), a[5] ?? b[5]];
  },
  frame() {
    this.marks.clearLayers();
    for (const [hex, rows] of Object.entries(this.tracks)) {
      const p = this.at(rows, this.t); if (!p) continue;
      const meta = this.list.find(x => x.hex === hex) || { hex };
      const a = { hex, lat: p[1], lon: p[2], alt_baro: p[3], gs: p[4], track: p[5], t: meta.t, r: meta.r, flight: meta.flight };
      L.marker([p[1], p[2]], { icon: planeIcon(a, true) }).bindTooltip(`<b>${esc(acLabel(a))}</b><br>${fmtAlt(p[3])}${p[4] != null ? ' · ' + Math.round(p[4]) + ' kt' : ''}`).on('click', () => openDetail('aircraft', hex)).addTo(this.marks);
    }
    $('hist-slider').value = Math.round((this.t - this.t0) / Math.max(1, this.t1 - this.t0) * 1000);
    $('hist-time').textContent = fmtTimeS(this.t);
  },
  toggle() {
    this.playing = !this.playing;
    $('hist-play').textContent = this.playing ? '❚❚' : '▶︎';
    let last = performance.now();
    const tick = (now) => {
      if (!this.playing) return;
      this.t += (now - last) * this.speed; last = now;
      if (this.t >= this.t1) { this.t = this.t1; this.playing = false; $('hist-play').textContent = '▶︎'; }
      this.frame();
      if (this.playing) setTimeout(() => requestAnimationFrame(tick), 100);
    };
    requestAnimationFrame(tick);
  },
};
