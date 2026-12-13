'use strict';
// Terrain link math from the station (cmd/console/linkmath.go), added to
// the views that have a path to something with a position: the skyline on
// the sky plots, terrain AOS/LOS and a link budget on each pass, the path
// profile and predicted vs measured on fixed transmitters, line of sight
// for aircraft (and a coverage outline on the map), and paths to pinned
// sensors and mesh nodes. Like fftviews.js, it wraps the original
// functions and adds to what they drew.

const LK = { station: null, at: 0 };
async function lkStation(force) {
  if (!force && LK.station && Date.now() - LK.at < 600e3) return LK.station;
  try { const d = await api('api/link/station'); LK.station = d.station; LK.meta = d; LK.at = Date.now(); } catch { }
  return LK.station;
}
lkStation();
const lkHz = () => LK.station?.horizon;
const lkFmtZ = (z) => z == null ? '—' : (z > 99 ? '> 99' : fx(z, 2));

// ---------- skyline on polar plots ----------
// Shaded ground between the 0° circle and the terrain skyline, so the plot
// shows where a satellite is really clear.
function skylineEl(hz, cls) {
  const pts = [];
  for (let az = 0; az < 360; az++) pts.push(polarXY(az, Math.max(0, hz.el_deg[az])));
  const ring = 'M 0 -100 A 100 100 0 1 1 0 100 A 100 100 0 1 1 0 -100 Z';
  const sky = 'M ' + pts.map(p => p.map(v => v.toFixed(2)).join(' ')).join(' L ') + ' Z';
  const g = svg('g', { class: cls || 'skyline' });
  const title = svg('title', {}, 'Terrain skyline from the DEM: ground higher than 0° elevation');
  g.append(title, svg('path', { d: ring + ' ' + sky, 'fill-rule': 'evenodd', class: 'sk-fill' }), svg('path', { d: sky, class: 'sk-line' }));
  return g;
}
{
  const orig = renderPolar;
  renderPolar = function () {
    orig();
    const hz = lkHz(), el = $('polar');
    if (!hz || !el) return;
    el.insertBefore(skylineEl(hz), el.children[1] || null); // above the 0° disc, under the rings and tracks
    const note = $('polar-note');
    if (note) note.append(' Shaded rim: the terrain skyline from the DEM.');
  };
}
{
  const orig = polarPass;
  polarPass = function (samples) {
    const g = orig(samples), hz = lkHz();
    if (!hz) return g;
    g.insertBefore(skylineEl(hz), g.children[1] || null);
    // the part of the track behind the skyline, drawn over in gray
    let seg = [];
    const flush = () => { if (seg.length > 1) g.append(svg('polyline', { points: seg.map(p => p.join(',')).join(' '), class: 'pass-blocked' })); seg = []; };
    for (const s of samples) {
      if (s.el < 0) { flush(); continue; }
      const az = ((Math.round(s.az) % 360) + 360) % 360;
      if (s.el < hz.el_deg[az]) seg.push(polarXY(s.az, s.el)); else { if (seg.length) seg.push(polarXY(s.az, s.el)); flush(); }
    }
    flush();
    return g;
  };
}

// ---------- path profile chart ----------
// Ground (with the 4/3-earth bulge added), the straight line between the
// antennas, the first Fresnel zone around it, the earth bulge on its own,
// and the worst point. Same conventions as lineChart: real pixel width,
// hover or touch for the numbers at that distance.
function profileChart(p, { height = 220, farName = 'far end' } = {}) {
  const pts = p?.points;
  if (!pts?.length) return h('div', { class: 'empty' }, 'No terrain profile.');
  const D = pts.at(-1).d;
  const top = pts.map(q => Math.max(q.los + q.f1, q.g + q.b)), bot = pts.map(q => Math.min(q.los - q.f1, q.g + q.b));
  let y0 = Math.min(...bot, ...pts.map(q => q.g)), y1 = Math.max(...top);
  const yp = (y1 - y0) * 0.06 || 10; y0 -= yp; y1 += yp;
  const base = Math.min(...pts.map(q => q.g)) - yp / 2; // where the bulge curve is drawn from
  const worst = pts.reduce((a, q) => { const z = q.f1 > 0 ? (q.los - q.g - q.b) / q.f1 : Infinity; return z < a.z ? { q, z } : a; }, { q: null, z: Infinity });
  const host = h('div', { class: 'd-chart-host lk-prof', style: `height:${height}px` });
  const tip = h('div', { class: 'd-tip', hidden: true });
  let drawnW = 0;
  const draw = () => {
    const W = Math.round(host.clientWidth);
    if (!W || W === drawnW) return;
    drawnW = W;
    const H = height, pad = { l: 52, r: 12, t: 12, b: 34 };
    const X = (d) => pad.l + d / (D || 1) * (W - pad.l - pad.r), Y = (v) => pad.t + (y1 - v) / (y1 - y0) * (H - pad.t - pad.b);
    const line = (f) => pts.map(q => `${X(q.d).toFixed(1)},${Y(f(q)).toFixed(1)}`).join(' ');
    const g = svg('svg', { viewBox: `0 0 ${W} ${H}`, width: W, height: H, class: 'd-chart', role: 'img', 'aria-label': `Terrain profile from the station to ${farName}, ${fx(D, 1)} km` });
    for (let i = 0; i <= 4; i++) {
      const v = y0 + (y1 - y0) * i / 4;
      g.append(svg('line', { x1: pad.l, x2: W - pad.r, y1: Y(v), y2: Y(v), class: 'grid' }), svg('text', { x: pad.l - 6, y: Y(v) + 4, 'text-anchor': 'end' }, Math.round(v) + ' m'));
    }
    const nx = Math.max(2, Math.min(6, Math.floor((W - pad.l) / 80)));
    for (let i = 0; i <= nx; i++) {
      const d = D * i / nx;
      g.append(svg('text', { x: X(d), y: H - 18, 'text-anchor': i === 0 ? 'start' : i === nx ? 'end' : 'middle' }, (D < 2 ? Math.round(d * 1000) + ' m' : fx(d, D < 20 ? 1 : 0) + ' km')));
    }
    g.append(svg('text', { x: pad.l, y: H - 4, 'text-anchor': 'start' }, 'station'), svg('text', { x: W - pad.r, y: H - 4, 'text-anchor': 'end' }, farName));
    // Fresnel zone, then ground over it (the overlap is the obstruction), then the lines
    g.append(svg('polygon', { points: line(q => q.los + q.f1) + ' ' + pts.slice().reverse().map(q => `${X(q.d).toFixed(1)},${Y(q.los - q.f1).toFixed(1)}`).join(' '), class: 'lk-zone' }));
    g.append(svg('polygon', { points: `${X(0)},${Y(y0)} ` + line(q => q.g + q.b) + ` ${X(D)},${Y(y0)}`, class: 'lk-ground' }));
    g.append(svg('polyline', { points: line(q => base + q.b), class: 'lk-bulge', fill: 'none' }));
    g.append(svg('polyline', { points: line(q => q.los), class: 'lk-los', fill: 'none' }));
    if (worst.q && Number.isFinite(worst.z)) {
      const q = worst.q, x = X(q.d), y = Y(q.g + q.b);
      g.append(svg('circle', { cx: x, cy: y, r: 4.5, class: 'lk-worst' }),
        svg('text', { x: Math.min(x + 7, W - pad.r - 120), y: Math.max(pad.t + 10, y - 8), class: 'lk-worst-l' }, `worst: ${fx(worst.z, 2)} zones`));
    }
    const cross = svg('line', { y1: pad.t, y2: H - pad.b, class: 'cross', visibility: 'hidden' });
    g.append(cross);
    const show = (ev) => {
      const r = g.getBoundingClientRect(), px = (ev.clientX - r.left) * (W / r.width);
      if (px < pad.l || px > W - pad.r) { hide(); return; }
      const d = (px - pad.l) / (W - pad.l - pad.r) * D;
      const q = pts.reduce((a, b) => (Math.abs(b.d - d) < Math.abs(a.d - d) ? b : a));
      const clr = q.los - q.g - q.b;
      cross.setAttribute('x1', X(q.d)); cross.setAttribute('x2', X(q.d)); cross.setAttribute('visibility', 'visible');
      tip.replaceChildren(h('div', { class: 'mono small' }, D < 2 ? Math.round(q.d * 1000) + ' m out' : fx(q.d, 2) + ' km out'),
        h('div', {}, 'ground ', h('b', {}, Math.round(q.g) + ' m'), q.b >= 0.5 ? ` + bulge ${fx(q.b, 1)} m` : ''),
        h('div', {}, 'line of sight ', h('b', {}, Math.round(q.los) + ' m')),
        h('div', {}, 'clearance ', h('b', {}, `${Math.round(clr)} m`), q.f1 > 0 ? ` · ${fx(clr / q.f1, 2)} of F1 (${Math.round(q.f1)} m)` : ''));
      tip.hidden = false;
      tip.style.left = Math.min(Math.max(0, X(q.d) * (r.width / W) + 10), r.width - tip.offsetWidth) + 'px';
    };
    const hide = () => { cross.setAttribute('visibility', 'hidden'); tip.hidden = true; };
    g.addEventListener('pointermove', show); g.addEventListener('pointerdown', show); g.addEventListener('pointerleave', hide);
    host.replaceChildren(g, tip);
  };
  new ResizeObserver(() => requestAnimationFrame(draw)).observe(host);
  const leg = (cls, t) => h('span', {}, h('i', { class: cls }), t);
  return h('div', { class: 'd-chartwrap' }, h('div', { class: 'small muted' }, 'height, m above sea level'), host,
    h('div', { class: 'd-legend' }, leg('lk-k-ground', 'ground + earth bulge'), leg('lk-k-los', 'line of sight'), leg('lk-k-zone', 'first Fresnel zone'), leg('lk-k-bulge', 'earth bulge (4/3 earth)'), leg('lk-k-worst', 'worst point')));
}

// The numbers for one path, as tiles.
function pathTiles(p, extra = []) {
  if (p.status !== 'known') return [['Terrain', 'unknown', '', p.reason || 'No elevation data for this path.']];
  const z = p.min_clearance_zones;
  return [
    ['Distance', fx(p.dist_km, p.dist_km < 10 ? 2 : 1), 'km', `Great circle from the station, bearing ${fx(p.bearing_deg, 0)}° ${compass(p.bearing_deg)}.`],
    ['Terrain', p.line_of_sight ? (z >= 0.6 ? 'clear' : 'grazing') : 'blocked', '', p.verdict],
    ['Worst clearance', lkFmtZ(z), 'zones', `Line of sight minus ground (with earth bulge) over the first Fresnel radius there, ${fx(p.worst_at_km, 2)} km from the station. Under 0.6 starts costing signal; under 0 the ground crosses the line.`],
    ['Diffraction', fx(p.diffraction_db, 1), 'dB', `${p.edges || 0} knife edge${p.edges === 1 ? '' : 's'}, Deygout (main edge plus one each side), J(v) per ITU-R P.526.`],
    ['Free-space loss', fx(p.fspl_db, 1), 'dB', '20·log10(d) + 20·log10(f) − 147.55, d in m, f in Hz.'],
    ['Path loss', fx(p.path_loss_db, 1), 'dB', p.model === 'itm' ? 'Longley–Rice (ITM), asked for on this path.' : 'Free space plus diffraction.'],
    ...(p.itm ? [['Longley–Rice (ITM)', fx(p.itm.loss_db, 1), 'dB', `${p.itm.mode}, ${fx(p.itm.excess_db, 1)} dB over free space, terrain roughness Δh ${fx(p.itm.delta_h_m, 0)} m, horizons ${fx(p.itm.horizon_deg[0], 1)}° / ${fx(p.itm.horizon_deg[1], 1)}°. Shown for comparison, not used: on this station's surveys it missed by more than free space + Deygout does.${(p.itm.warnings || []).length ? ' Model warnings: ' + p.itm.warnings.join('; ') + '.' : ''}`]] : []),
    ['Fresnel radius', fx(p.fresnel_mid_m, 1), 'm', 'First zone at mid-path, √(λ·d/4).'],
    ['Station antenna', fx(p.station_amsl_m, 0), 'm AMSL', `DEM ground at the station + ${LK.station?.antenna_agl_m ?? '?'} m.`],
    ['Far antenna', fx(p.far_amsl_m, 0), 'm AMSL', p.far_height],
    ...extra,
  ];
}
function pathNotes(p) {
  const n = [];
  if (p.coarse_far_terrain) n.push('Past 90 km the profile uses the zoom-8 tiles (~380 m pixels), which round off narrow ridges.');
  if (p.short) n.push('Under 150 m: the DEM pixel is ~45 m here, so the profile says little about a path this short.');
  return n.length ? h('p', { class: 'small muted' }, n.join(' ')) : '';
}

// ---------- pass detail: terrain and link budget ----------
{
  const orig = DETAIL.pass;
  DETAIL.pass = async (norad, aos) => {
    await orig(norad, aos);
    const body = $('d-body');
    let d;
    try { d = await api(`api/link/pass?norad=${+norad}&aos=${encodeURIComponent(aos)}`); } catch (e) {
      if (body.isConnected) body.insertBefore(section('Terrain and link budget', h('p', { class: 'muted' }, 'Terrain unknown: ' + e.message)), lkRawSec(body)); return;
    }
    if (!body.isConnected) return;
    const s = d.summary, smp = d.samples, m = d.downlink, rx = d.receiver, t = smp.map(q => +new Date(q.t));
    const A = +new Date(s.aos), Z = +new Date(s.los);
    // blocked = inside the pass but not in a clear span
    const blocked = []; let cur = A;
    for (const c of s.clear_spans) { const f = +new Date(c.from); if (f > cur) blocked.push({ from: cur, to: f }); cur = Math.max(cur, +new Date(c.to)); }
    if (cur < Z) blocked.push({ from: cur, to: Z });
    const gray = 'color-mix(in srgb, var(--muted) 22%, transparent)', green = 'color-mix(in srgb, var(--ok) 26%, transparent)';
    const heard = (d.heard || []).map(w => ({ from: +new Date(w.from), to: +new Date(w.to), color: green }));
    const bands = [...blocked.map(b => ({ ...b, color: gray })), ...heard];
    const known = m.known && smp[0]?.cn_db != null;
    const level = known
      ? [{ name: 'predicted C/N', color: 'var(--accent)', pts: smp.map((q, i) => [t[i], q.cn_db]) }, ...(m.threshold_cn_db ? [{ name: `FM threshold ${m.threshold_cn_db} dB`, color: 'var(--muted)', pts: [[A, m.threshold_cn_db], [Z, m.threshold_cn_db]] }] : [])]
      : [{ name: 'level vs best point', color: 'var(--accent)', pts: smp.map((q, i) => [t[i], q.rel_db]) }];
    const clip = (v) => Math.max(v, known ? -20 : -40); // a deep terrain null would flatten the useful part
    for (const sr of level) sr.pts = sr.pts.map(([x, y]) => [x, clip(y)]);
    const legend = 'gray: behind the terrain' + (heard.length ? ' · green: carrier heard by the recorder' : '');
    const geo = `${fmtTimeS(s.aos)} → ${fmtTimeS(s.los)}`;
    const ter = s.never_clear ? 'never above the skyline' : `${fmtTimeS(s.terrain_aos)} → ${fmtTimeS(s.terrain_los)}`;
    const hw = d.heard || [];
    const sec = section('Terrain and link budget',
      nerdGrid([
        ['Geometric AOS / LOS', geo, '', `0° elevation: ${fx(s.geometric_min, 1)} min.`],
        ['Terrain AOS / LOS', ter, '', `Above the DEM skyline at its azimuth (${s.clear_spans.length} clear span${s.clear_spans.length === 1 ? '' : 's'}).`],
        ['Clear of terrain', fx(s.clear_min, 1), 'min', `${fx(s.clear_min / Math.max(s.geometric_min, 0.01) * 100, 0)} % of the geometric pass.`],
        known ? ['Peak C/N', fx(s.peak_cn_db, 1), 'dB', `In ${fx(m.noise_bw_hz / 1e3, 0)} kHz: ${m.noise_bw_note}.`] : null,
        known && s.min_above_threshold != null ? ['Above threshold', fx(s.min_above_threshold, 1), 'min', `Predicted C/N at or over ${m.threshold_cn_db} dB, the usual FM threshold.`] : null,
        known ? ['EIRP', fx(m.eirp_dbm, 1), 'dBm', `${m.source}. ${m.note || ''}`] : ['EIRP', 'unknown', '', m.note || 'No published downlink power: the chart is path loss relative to the best point.'],
        known ? ['Noise floor', fx(rx.noise_dbm, 1), 'dBm', `−174 dBm/Hz + 10·log10(${m.noise_bw_hz} Hz) + ${rx.noise_figure_db} dB noise figure.`] : null,
        ['Receive antenna', 'whip', '', `${rx.antenna}; ${rx.polarization_db} dB polarization loss; ${rx.other_loss_db} dB other loss. Antenna ${fx(rx.antenna_amsl_m, 0)} m AMSL.`],
        hw.length ? ['Heard in clear sky', fx(hw.reduce((a, w) => a + w.clear_pct * (new Date(w.to) - new Date(w.from)), 0) / Math.max(1, hw.reduce((a, w) => a + (new Date(w.to) - new Date(w.from)), 0)), 0), '%', 'Share of the recorder’s heard time that falls inside a terrain-clear span.'] : null,
      ]),
      lineChart(level, { bands, yLabel: (known ? 'predicted C/N, dB' : 'predicted level relative to the best point, dB') + ' · ' + legend, yFmt: v => v.toFixed(0) + ' dB', height: 200 }),
      lineChart([{ name: 'satellite', color: 'var(--accent)', pts: smp.map((q, i) => [t[i], q.el]) }, { name: 'skyline at its azimuth', color: 'var(--muted)', pts: smp.map((q, i) => [t[i], q.horizon_el]) }],
        { bands, yLabel: 'elevation, degrees · ' + legend, yFmt: v => v.toFixed(0) + '°', height: 160 }),
      lineChart([{ name: 'terrain loss', color: 'var(--bad)', pts: smp.filter(q => q.el < q.horizon_el + 6).map(q => [+new Date(q.t), Math.min(q.terrain_db, 40)]) }],
        { bands, yLabel: 'knife-edge loss at the skyline ridge, dB (near the skyline only)', yFmt: v => v.toFixed(0) + ' dB', height: 120 }),
      hw.length ? h('table', { class: 'tbl small' }, h('thead', {}, h('tr', {}, ...['Heard', 'Length', 'In clear sky', 'Predicted C/N', 'Ridge clearance'].map(x => h('th', {}, x)))),
        h('tbody', {}, ...hw.map(w => h('tr', {}, h('td', { class: 'mono' }, `${fmtTimeS(w.from)} → ${fmtTimeS(w.to)}`), h('td', {}, Math.round((new Date(w.to) - new Date(w.from)) / 1000) + ' s'),
          h('td', {}, fx(w.clear_pct, 0) + ' %'), h('td', {}, w.mean_cn_db != null ? fx(w.mean_cn_db, 1) + ' dB' : fxs(w.mean_rel_db, 1) + ' dB rel'), h('td', {}, w.min_zones != null ? lkFmtZ(w.min_zones) + ' zones' : '—'))))) : h('p', { class: 'small muted' }, d.recording ? 'The recorder logged no heard windows for this pass.' : 'No recording of this pass to compare against.'),
      h('p', { class: 'small muted' }, `${d.model} Near the skyline the ray clears the ridge by so many first-zone radii (r = √(λ·d) at the ridge); 0.6 or more is free space.`),
      m.source_url ? h('p', { class: 'small' }, h('a', { href: m.source_url, target: '_blank', rel: 'noopener' }, 'Power source')) : '');
    body.insertBefore(sec, lkRawSec(body));
  };
}
function lkRawSec(body) { return [...body.querySelectorAll('.d-sec')].find(s => s.querySelector('h3')?.textContent === 'Raw samples') || null; }

// ---------- signal detail: terrain path, predicted vs measured ----------
{
  const orig = DETAIL.signal;
  DETAIL.signal = async (id) => {
    await orig(id);
    const body = $('d-body');
    let d;
    try { d = await api('api/link/signal?id=' + encodeURIComponent(id)); } catch (e) { return; }
    if (!body.isConnected || !d.path) return;
    const p = d.path, pred = d.predicted_dbm;
    const tiles = pathTiles(p, [pred != null ? ['Predicted level', fx(pred, 1), 'dBm', `${d.predicted_note} ERP ${d.erp_kw} kW.`] : ['Predicted level', 'unknown', '', 'No ERP in the source, so only the path loss is known.']]);
    const ms = d.measured || [];
    const rows = ms.map(x => {
      const g = x.group_info || {};
      return h('tr', {}, h('td', {}, g.kind === 'hits' ? `Scanner, ${g.device}` : `Survey “${g.label}”${g.gain ? ', gain ' + g.gain : ''}`, h('div', { class: 'small muted' }, g.when ? fmtDT(g.when) : '', g.measure ? ' · ' + g.measure : '')),
        h('td', { class: 'mono' }, fx(x.measured_db, 1) + (g.kind === 'hits' ? ' dBFS' : ' dB')), h('td', { class: 'mono' }, fx(x.snr_db, 1) + ' dB'),
        h('td', { class: 'mono' }, g.offset_median_db != null ? `${fx(g.offset_median_db, 1)} (${fx(g.offset_p10_db, 0)} to ${fx(g.offset_p90_db, 0)}, n ${g.stations})` : '—', g.itm?.offset_median_db != null ? h('div', { class: 'small muted' }, `ITM: ${fx(g.itm.offset_median_db, 1)} (${fx(g.itm.offset_p10_db, 0)} to ${fx(g.itm.offset_p90_db, 0)})`) : ''),
        h('td', { class: 'mono' }, x.expected_db != null ? fx(x.expected_db, 1) : '—'), h('td', { class: 'mono' }, x.residual_db != null ? fxs(x.residual_db, 1) + ' dB' : '—'));
    });
    const meas = d.calibration === 'computing' ? h('p', { class: 'muted small' }, 'Working out the measured levels and offsets. Open this again in a minute.')
      : ms.length ? h('div', { class: 'd-raw' }, h('table', { class: 'tbl small' }, h('thead', {}, h('tr', {}, ...['Measurement', 'Measured', 'SNR', 'dBFS→dBm offset estimate (10–90 %)', 'Expected', 'Measured − expected'].map(x => h('th', {}, x)))), h('tbody', {}, ...rows)))
        : h('p', { class: 'muted small' }, 'No survey or scanner capture has a reading of this channel yet.');
    body.append(section('Terrain path from the station', nerdGrid(tiles), profileChart(p, { farName: d.callsign || d.name || 'transmitter' }), pathNotes(p)),
      section('Predicted vs measured', meas, d.shared_channel ? h('p', { class: 'small muted' }, d.shared_channel) : '',
        h('p', { class: 'small muted' }, 'Offset estimate: for each measurement, the median of measured level − predicted dBm over the stations it heard clearly (8 dB or more over the floor) that are the strongest predicted on their channel. It lumps the antenna, feedline, tuner gain and the bin width into one number, so it is an estimate with the spread shown, not a calibration. Expected = predicted dBm + that median.')));
  };
}

// ---------- aircraft: line of sight ----------
{
  const orig = DETAIL.aircraft;
  DETAIL.aircraft = async (hex) => {
    await orig(hex);
    const body = $('d-body');
    const a = S.aircraft.find(x => x.hex === hex);
    const alt = a ? (typeof a.alt_geom === 'number' ? a.alt_geom : typeof a.alt_baro === 'number' ? a.alt_baro : null) : null;
    if (!a || a.lat == null || alt == null || !body.isConnected) return;
    let d;
    try { d = await api(`api/link/aircraft?lat=${a.lat}&lon=${a.lon}&alt_ft=${alt}&profile=1`); } catch { return; }
    if (!body.isConnected) return;
    const altSrc = typeof a.alt_geom === 'number' ? 'GNSS altitude' : 'barometric altitude';
    const tiles = [
      ['Line of sight', d.terrain_known === false ? 'unknown' : d.visible ? 'clear' : 'blocked', '', d.terrain_known === false ? 'No terrain data that far out on this bearing.' : `Aircraft at ${fx(d.el_deg, 2)}° apparent elevation against ${d.mask_el_deg != null ? fx(d.mask_el_deg, 2) + '°' : '—'} of terrain between.`],
      ['Slant range', fx(d.slant_km, 1), 'km', `${fx(d.dist_km, 1)} km over the ground at ${fx(d.bearing_deg, 0)}° ${compass(d.bearing_deg)}, ${Math.round(alt).toLocaleString()} ft (${altSrc}).`],
      ['FSPL at 1090', fx(d.fspl_db, 1), 'dB', 'Free-space loss on the slant range.'],
      ['Radio horizon', fx(d.smooth_earth_km, 0), 'km', 'Smooth 4/3 earth for this altitude over the station ground plus the antenna height: √(2kRh₁) + √(2kRh₂).'],
      ['Terrain-limited range', d.max_range_km != null ? fx(d.max_range_km, 0) : null, 'km', `How far out on this bearing an aircraft at this altitude stays above the terrain.${d.max_range_capped ? ' Terrain data ends there, so it is at least this.' : ''}`],
    ];
    const p = d.path;
    if (p?.status === 'known') tiles.push(['Fresnel clearance', lkFmtZ(p.min_clearance_zones), 'zones', `Worst point ${fx(p.worst_at_km, 1)} km out. At 1090 MHz the zone is ${fx(p.fresnel_mid_m, 0)} m at mid-path.`], ['Diffraction', fx(p.diffraction_db, 1), 'dB', 'Over the terrain profile to the point under it.']);
    body.insertBefore(section('Line of sight from the station', nerdGrid(tiles), p?.status === 'known' ? profileChart(p, { farName: acLabel(a), height: 200 }) : '',
      h('p', { class: 'small muted' }, d.model + ' The map’s layer menu has the predicted coverage outline next to the one readsb measured.')), body.querySelector(':scope > section:last-of-type'));
  };
}

// ---------- map: predicted coverage vs readsb ----------
{
  const orig = initMap;
  initMap = function () {
    const first = !map;
    orig();
    if (!first || !map) return;
    layers.cov = L.layerGroup();
    if (layers.ctl) layers.ctl.addOverlay(layers.cov, 'ADS-B coverage (terrain vs heard)');
    map.on('overlayadd', (e) => { if (e.layer === layers.cov) drawCoverage(); });
  };
}
async function drawCoverage(tries = 0) {
  const lay = layers.cov;
  if (!lay) return;
  let d;
  try { d = await api('api/link/coverage'); } catch (e) { lay.clearLayers(); return; }
  if (d.computing) { if (tries < 20) setTimeout(() => drawCoverage(tries + 1), 4000); return; }
  lay.clearLayers();
  for (const o of d.outlines) {
    const ll = o.points.map(p => [p.lat, p.lon]);
    L.polygon(ll, { color: altitudeColor(o.alt_ft), weight: 2, fill: false, interactive: true })
      .bindTooltip(`Predicted line of sight at ${o.alt_ft.toLocaleString()} ft: median ${o.median_km} km, max ${o.max_km} km (smooth earth ${o.smooth_earth_km} km)${o.capped_bearings ? `, ${o.capped_bearings} bearings at the end of the terrain data` : ''}`, { sticky: true }).addTo(lay);
  }
  const rb = d.readsb;
  if (rb?.points?.length) {
    const ll = rb.points.map(p => [p.lat, p.lon]);
    L.polygon(ll, { color: cssVar('--fg') || '#fff', weight: 1.5, dashArray: '5 5', fill: false })
      .bindTooltip(`readsb measured outline (${rb.source}): median ${fx(rb.median_ratio, 2)} of the predicted range for each point’s altitude, ${rb.beyond_prediction} of ${rb.n} points past it`, { sticky: true }).addTo(lay);
    for (const p of rb.points.filter(p => p.ratio > 1.05)) L.circleMarker([p.lat, p.lon], { radius: 3, color: cssVar('--bad'), weight: 1, fillOpacity: .8 })
      .bindTooltip(`${p.km} km at ${p.bearing_deg}°, ${Math.round(p.alt_ft).toLocaleString()} ft: ${p.ratio}× the predicted ${p.predicted_km} km`).addTo(lay);
  }
}

// ---------- sensors with a pin, mesh nodes with a position ----------
async function lkPathSection(title, lat, lon, hz, { agl = 1.5, amsl, farName, extra = [] } = {}) {
  const q = `lat=${lat}&lon=${lon}&freq_hz=${Math.round(hz)}` + (amsl != null ? `&amsl_m=${amsl}` : `&agl_m=${agl}`);
  const p = await api('api/link/path?' + q);
  return section(title, nerdGrid(pathTiles(p, typeof extra === 'function' ? extra(p) : extra)), p.status === 'known' ? profileChart(p, { farName, height: 200 }) : '', pathNotes(p),
    h('p', { class: 'small muted' }, `At ${fmtF(hz)}. ${LK.meta?.model || ''}.`));
}
{
  const orig = DETAIL.sensor;
  DETAIL.sensor = async (key) => {
    await orig(key);
    const body = $('d-body');
    const s = SN.list.find(x => x.key === key);
    if (!s?.user || s.user.lat == null || !body.isConnected) return;
    const hz = s.freq_mhz ? s.freq_mhz * 1e6 : null;
    if (!hz) return;
    try {
      const sec = await lkPathSection('Path from the station to the pin', s.user.lat, s.user.lon, hz, { agl: 1, farName: snName(s) });
      sec.append(h('p', { class: 'small muted' }, 'The far antenna is taken 1 m above the DEM ground at the pin. Sensor levels are in dB relative to the dongle, so they are not compared with a prediction.'));
      if (body.isConnected) body.append(sec);
    } catch { }
  };
}
{
  const orig = DETAIL.loranode;
  DETAIL.loranode = async (id) => {
    await orig(id);
    const body = $('d-body');
    const n = LORA.nodes.find(x => x.id === id);
    if (!n?.position?.lat || !body.isConnected) return;
    const pk = (LORA.packets || []).filter(p => p.mesh?.from_id === id && p.freq_hz).at(-1);
    const hz = pk?.freq_hz || 906.875e6; // Meshtastic US LongFast default slot
    const TX = 22; // dBm: the SX1262's maximum, which Meshtastic uses by default on most boards
    try {
      const sec = await lkPathSection('Path from the station', n.position.lat, n.position.lon, hz, {
        amsl: n.position.alt_m != null ? n.position.alt_m : undefined, agl: 1.5, farName: nodeName(n),
        extra: (p) => p.status === 'known' && n.last_rssi != null ? [['Implied path loss', fx(TX - n.last_rssi, 1), 'dB', `${TX} dBm minus the last RSSI ${n.last_rssi} dBm, both antennas taken as 0 dBi. Predicted: ${fx(p.path_loss_db, 1)} dB. The node’s real power setting isn’t known.`]] : [],
      });
      sec.append(h('p', { class: 'small muted' }, `${pk ? 'Frequency from its last packet.' : 'No packet frequency on record: the US LongFast default is used.'} ${n.position.alt_m != null ? 'Far antenna at the altitude it reports.' : 'Far antenna 1.5 m above the DEM ground.'}`));
      if (body.isConnected) body.append(sec);
    } catch { }
  };
}
