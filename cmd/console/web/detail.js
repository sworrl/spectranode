'use strict';
// Detail views: every pass, satellite, node, image, aircraft and JS8 station
// in the console opens a full panel with all its data, a map and charts.
// Links are #d/<kind>/<id>[/<arg>] so any view can be bookmarked or shared.

const D = { map: null };
const dlg = h('dialog', { class: 'detail', id: 'detail' },
  h('div', { class: 'd-head' }, h('div', { class: 'd-title', id: 'd-title' }), h('button', { class: 'd-close', type: 'button', 'aria-label': 'Close', onclick: () => closeDetail() }, '✕')),
  h('div', { class: 'd-body', id: 'd-body' }));
document.body.append(dlg);
dlg.addEventListener('close', () => { if (location.hash.startsWith('#d/')) history.replaceState(null, '', D.back || '#home'); if (D.map) { D.map.remove(); D.map = null; } });
dlg.addEventListener('click', (ev) => { if (ev.target === dlg) closeDetail(); });

function closeDetail() { if (dlg.open) dlg.close(); }

// openDetail('pass', 25544, '2026-10-23T03:28:57-04:00') etc.
function openDetail(kind, ...args) {
  const hash = '#d/' + [kind, ...args].map(encodeURIComponent).join('/');
  if (!location.hash.startsWith('#d/')) D.back = location.hash || '#home';
  if (location.hash !== hash) history.pushState(null, '', hash);
  showDetail(kind, args);
}
async function showDetail(kind, args) {
  const fn = DETAIL[kind];
  if (!fn) return;
  if (D.map) { D.map.remove(); D.map = null; }
  $('d-title').replaceChildren(kind);
  $('d-body').replaceChildren(h('div', { class: 'empty' }, 'Loading…'));
  if (!dlg.open) dlg.showModal();
  try { await fn(...args); } catch (e) { $('d-body').replaceChildren(h('div', { class: 'empty' }, 'Couldn’t load: ' + e.message)); }
}
function detailFromHash() {
  if (!location.hash.startsWith('#d/')) { closeDetail(); return false; }
  const [kind, ...args] = location.hash.slice(3).split('/').map(decodeURIComponent);
  showDetail(kind, args);
  return true;
}
addEventListener('popstate', detailFromHash);

// ---------- building blocks ----------
const fmtUTC = (t) => new Date(t).toISOString().replace('T', ' ').slice(0, 19) + 'Z';
const fmtFull = (t) => fmtFullF.format(new Date(t));
const fmtDur = (ms) => { const s = Math.round(ms / 1000); return `${Math.floor(s / 60)} min ${String(s % 60).padStart(2, '0')} s`; };
const compass = (az) => ['N', 'NNE', 'NE', 'ENE', 'E', 'ESE', 'SE', 'SSE', 'S', 'SSW', 'SW', 'WSW', 'W', 'WNW', 'NW', 'NNW'][Math.round(az / 22.5) % 16];
function section(title, ...kids) { return h('section', { class: 'd-sec' }, h('h3', {}, title), ...kids); }
function dl(pairs) { return h('dl', { class: 'd-kv' }, ...pairs.filter(([, v]) => v != null && v !== '').flatMap(([k, v]) => [h('dt', {}, k), h('dd', {}, v)])); }
function link(text, kind, ...args) { return h('a', { href: '#d/' + [kind, ...args].map(encodeURIComponent).join('/'), onclick: (ev) => { ev.preventDefault(); openDetail(kind, ...args); } }, text); }

// detailMap creates a Leaflet map in the panel with the shared base maps.
function detailMap(cls) {
  const el = h('div', { class: 'd-map ' + (cls || '') });
  requestAnimationFrame(() => {
    const m = D.map = L.map(el, { worldCopyJump: true, zoomControl: true });
    addBaseMaps(m, 'detail');
    el._ready?.(m);
    // The dialog lays out after the map is created; re-measure so every tile loads.
    new ResizeObserver(() => m.invalidateSize()).observe(el);
  });
  return el;
}
function whenMap(el, fn) { if (D.map) fn(D.map); else el._ready = fn; }

// compact axis numbers: 4157018 → 4.16M, 0.0042 → 0.0042
function fmtNum(v) {
  const a = Math.abs(v);
  if (a >= 1e9) return (v / 1e9).toFixed(2) + 'G';
  if (a >= 1e6) return (v / 1e6).toFixed(2) + 'M';
  if (a >= 1e4) return (v / 1e3).toFixed(1) + 'k';
  if (a >= 100) return v.toFixed(0);
  if (a >= 10) return v.toFixed(1);
  return v.toFixed(a >= 1 ? 2 : 3);
}

// lineChart draws series [{name, color, pts:[[x,y]]}] with time on x. It
// draws at the container's real pixel width (and redraws on resize), so
// labels stay readable from a phone column to a wide modal; hover or touch
// shows the values at that time.
function lineChart(series, { yLabel, yFmt = fmtNum, height = 180, markers = [], bands = [] } = {}) {
  const all = series.flatMap(s => s.pts);
  if (!all.length) return h('div', { class: 'empty' }, 'No data.');
  let x0 = Math.min(...all.map(p => p[0])), x1 = Math.max(...all.map(p => p[0]));
  let y0 = Math.min(...all.map(p => p[1])), y1 = Math.max(...all.map(p => p[1]));
  if (y1 === y0) { const d = Math.abs(y0) * 0.05 || 1; y0 -= d; y1 += d; }
  const yp = (y1 - y0) * 0.08; y0 -= yp; y1 += yp;
  const span = x1 - x0, xFmt = (t) => span > 2 * 864e5 ? fmtDT(t) : span > 6 * 3600e3 ? fmtTime(t) : fmtTimeS(t);
  const host = h('div', { class: 'd-chart-host', style: `height:${height}px` });
  const tip = h('div', { class: 'd-tip', hidden: true });
  let drawnW = 0;
  const draw = () => {
    const W = Math.round(host.clientWidth);
    if (!W || W === drawnW) return;
    drawnW = W;
    const H = height, labW = Math.max(...[0, 1, 2, 3, 4].map(i => String(yFmt(y0 + (y1 - y0) * i / 4)).length));
    const pad = { l: Math.min(90, 12 + labW * 7), r: 12, t: 10, b: 22 };
    const X = (x) => pad.l + (x - x0) / (span || 1) * (W - pad.l - pad.r);
    const Y = (y) => pad.t + (y1 - y) / (y1 - y0) * (H - pad.t - pad.b);
    const g = svg('svg', { viewBox: `0 0 ${W} ${H}`, width: W, height: H, class: 'd-chart', role: 'img' });
    for (const b of bands) g.append(svg('rect', { x: X(b.from), y: pad.t, width: Math.max(2, X(b.to) - X(b.from)), height: H - pad.t - pad.b, class: 'band', style: b.color ? `fill:${b.color}` : null })); // shaded time windows
    for (let i = 0; i <= 4; i++) {
      const v = y0 + (y1 - y0) * i / 4;
      g.append(svg('line', { x1: pad.l, x2: W - pad.r, y1: Y(v), y2: Y(v), class: 'grid' }), svg('text', { x: pad.l - 6, y: Y(v) + 4, 'text-anchor': 'end' }, yFmt(v)));
    }
    const nx = Math.max(2, Math.min(5, Math.floor((W - pad.l) / 110)));
    for (let i = 0; i <= nx; i++) {
      const t = x0 + span * i / nx;
      g.append(svg('text', { x: X(t), y: H - 5, 'text-anchor': i === 0 ? 'start' : i === nx ? 'end' : 'middle' }, xFmt(t)));
    }
    for (const m of markers) g.append(svg('line', { x1: X(m.x), x2: X(m.x), y1: pad.t, y2: H - pad.b, class: 'mark' }), svg('text', { x: X(m.x) + 3, y: pad.t + 10, class: 'mlbl' }, m.label));
    for (const s of series) {
      g.append(svg('polyline', { points: s.pts.map(p => `${X(p[0]).toFixed(1)},${Y(p[1]).toFixed(1)}`).join(' '), fill: 'none', style: `stroke:${s.color};stroke-width:2;stroke-linejoin:round` }));
      // sparse series: show the actual readings, a line alone between two points hides them
      if (s.pts.length <= 60) for (const p of s.pts) g.append(svg('circle', { cx: X(p[0]), cy: Y(p[1]), r: 3, style: `fill:${s.color}` }));
    }
    const cross = svg('line', { y1: pad.t, y2: H - pad.b, class: 'cross', visibility: 'hidden' });
    g.append(cross);
    const show = (ev) => {
      const r = g.getBoundingClientRect(), px = (ev.clientX - r.left) * (W / r.width);
      if (px < pad.l || px > W - pad.r) { hide(); return; }
      const t = x0 + (px - pad.l) / (W - pad.l - pad.r) * span;
      const rows = series.map(s => { let b = null; for (const p of s.pts) if (!b || Math.abs(p[0] - t) < Math.abs(b[0] - t)) b = p; return [s, b]; }).filter(([, b]) => b);
      if (!rows.length) return;
      const tx = rows[0][1][0];
      cross.setAttribute('x1', X(tx)); cross.setAttribute('x2', X(tx)); cross.setAttribute('visibility', 'visible');
      tip.replaceChildren(h('div', { class: 'mono small' }, fmtDT(tx)), ...rows.map(([s, b]) => h('div', {}, h('i', { style: `background:${s.color}` }), series.length > 1 ? s.name + ' ' : '', h('b', {}, yFmt(b[1])))));
      tip.hidden = false;
      const left = Math.min(Math.max(0, X(tx) * (r.width / W) + 10), r.width - tip.offsetWidth);
      tip.style.left = left + 'px';
    };
    const hide = () => { cross.setAttribute('visibility', 'hidden'); tip.hidden = true; };
    g.addEventListener('pointermove', show);
    g.addEventListener('pointerdown', show);
    g.addEventListener('pointerleave', hide);
    host.replaceChildren(g, tip);
  };
  new ResizeObserver(() => requestAnimationFrame(draw)).observe(host);
  const legend = series.length > 1 ? h('div', { class: 'd-legend' }, ...series.map(s => h('span', {}, h('i', { style: `background:${s.color}` }), s.name))) : null;
  return h('div', { class: 'd-chartwrap' }, yLabel ? h('div', { class: 'small muted' }, yLabel) : null, host, legend);
}

// polarPass draws one pass on an az/el sky plot (north up, zenith center).
function polarPass(samples) {
  const g = svg('svg', { viewBox: '-110 -110 220 220', class: 'd-polar' });
  g.append(svg('circle', { r: 100, class: 'horizon' }));
  for (const el of [30, 60]) g.append(svg('circle', { r: (90 - el) / 90 * 100, class: 'ring' }), svg('text', { x: 2, y: -(90 - el) / 90 * 100 + 9 }, el + '°'));
  for (const [a, l] of [[0, 'N'], [90, 'E'], [180, 'S'], [270, 'W']]) {
    const [x, y] = polarXY(a, 0);
    g.append(svg('line', { x1: 0, y1: 0, x2: x, y2: y, class: 'axis' }), svg('text', { x: x * 1.07, y: y * 1.07 + 3, 'text-anchor': 'middle', class: 'lbl' }, l));
  }
  const pts = samples.filter(s => s.el >= 0).map(s => polarXY(s.az, s.el));
  if (pts.length) {
    g.append(svg('polyline', { points: pts.map(p => p.join(',')).join(' '), class: 'pass' }));
    const [ax, ay] = pts[0], [lx, ly] = pts[pts.length - 1];
    g.append(svg('circle', { cx: ax, cy: ay, r: 3.5, class: 'aos' }), svg('text', { x: ax + 5, y: ay - 4, class: 'lbl' }, 'AOS'));
    g.append(svg('circle', { cx: lx, cy: ly, r: 3.5, class: 'los' }), svg('text', { x: lx + 5, y: ly - 4, class: 'lbl' }, 'LOS'));
    const top = samples.reduce((a, b) => (b.el > a.el ? b : a));
    const [tx, ty] = polarXY(top.az, top.el);
    g.append(svg('circle', { cx: tx, cy: ty, r: 3, class: 'tca' }), svg('text', { x: tx + 5, y: ty + 10, class: 'lbl' }, 'TCA'));
  }
  return g;
}

const RE_KM = 6371;
function footprintKm(altKm) { return RE_KM * Math.acos(RE_KM / (RE_KM + altKm)); }
// splitDateline breaks a ground track where it crosses ±180° so Leaflet doesn't draw across the map.
function splitDateline(pts) {
  const out = [[]];
  for (let i = 0; i < pts.length; i++) {
    if (i && Math.abs(pts[i][1] - pts[i - 1][1]) > 180) out.push([]);
    out[out.length - 1].push(pts[i]);
  }
  return out;
}

// ---------- kinds ----------
const DETAIL = {
  async pass(norad, aos) {
    norad = +norad;
    const d = await api(`api/sats/${norad}/pass?aos=${encodeURIComponent(aos)}`);
    const p = d.pass, A = new Date(p.aos), T = new Date(p.tca), Z = new Date(p.los), now = Date.now();
    $('d-title').replaceChildren(h('span', { class: 'dot cat-' + (SK.byId[norad]?.category || 'other') }), `${d.name} pass · ${fmtDT(p.aos)}`);
    const smp = d.samples;
    const top = smp.reduce((a, b) => (b.el > a.el ? b : a), smp[0]);
    const rng = smp.map(s => s.range_km);
    const state = now < A ? `starts ${until(p.aos)}` : now <= Z ? 'in progress' : `ended ${ago(p.los)}`;
    const issRec = norad === 25544 ? P('iss/sstv/state') : null;
    const imgs = norad === 25544 ? S.images.filter(im => im.pass_aos && Math.abs(new Date(im.pass_aos) - A) < 120e3) : [];

    const mapEl = detailMap();
    const body = [
      h('div', { class: 'd-grid' },
        section('Pass',
          dl([
            ['Status', pill(state, now >= A && now <= Z ? 'ok' : now < A ? 'info' : '')],
            ['Satellite', link(`${d.name} (NORAD ${norad})`, 'sat', norad)],
            ['AOS', `${fmtFull(p.aos)} · ${fmtUTC(p.aos)}`],
            ['TCA', `${fmtFull(p.tca)} · ${fmtUTC(p.tca)}`],
            ['LOS', `${fmtFull(p.los)} · ${fmtUTC(p.los)}`],
            ['Duration', fmtDur(Z - A)],
            ['Max elevation', `${p.max_el_deg}° at ${top ? top.az.toFixed(0) + '° ' + compass(top.az) : '—'}`],
            ['Rises', `${p.aos_az_deg}° ${compass(p.aos_az_deg)}`],
            ['Sets', `${p.los_az_deg}° ${compass(p.los_az_deg)}`],
            ['Closest range', rng.length ? `${Math.round(Math.min(...rng)).toLocaleString()} km` : null],
            ['Range at AOS / LOS', rng.length ? `${Math.round(rng[0]).toLocaleString()} / ${Math.round(rng[rng.length - 1]).toLocaleString()} km` : null],
            ['Samples', `${smp.length} every ${smp.length > 1 ? Math.round((new Date(smp[1].t) - new Date(smp[0].t)) / 1000) : '—'} s`],
          ])),
        section('Sky track', polarPass(smp))),
      section('Ground track', mapEl, h('p', { class: 'small muted' }, 'Thick line: the part of the orbit above your horizon. Circle: the area that can hear the satellite at closest approach.')),
      section('Elevation', lineChart([{ name: 'Elevation', color: 'var(--accent)', pts: smp.map(s => [new Date(s.t), s.el]) }], { yLabel: 'degrees above horizon', yFmt: v => v.toFixed(0) + '°', markers: [{ x: T, label: 'TCA' }, ...(now > A && now < Z ? [{ x: now, label: 'now' }] : [])] })),
      section('Range and range rate', lineChart([
        { name: 'Range (km)', color: 'var(--info)', pts: smp.map(s => [new Date(s.t), s.range_km]) },
      ], { yLabel: 'slant range, km', yFmt: v => Math.round(v).toLocaleString() }),
      lineChart([{ name: 'Range rate', color: 'var(--accent-2)', pts: smp.map(s => [new Date(s.t), s.range_rate_kms]) }], { yLabel: 'range rate, km/s (negative = approaching)', yFmt: v => v.toFixed(1), height: 140 })),
    ];
    if (d.downlinks?.length) {
      body.push(section('Downlinks and Doppler',
        h('table', { class: 'tbl' }, h('thead', {}, h('tr', {}, h('th', {}, 'Frequency'), h('th', {}, 'Mode'), h('th', {}, 'At AOS'), h('th', {}, 'At TCA'), h('th', {}, 'At LOS'), h('th', {}, 'Swing'), h('th', {}, 'Use'))),
          h('tbody', {}, ...d.downlinks.map((dl_, i) => {
            const at = (s) => s?.hz?.[i];
            const tca = smp.reduce((a, b) => (Math.abs(new Date(b.t) - T) < Math.abs(new Date(a.t) - T) ? b : a));
            const f0 = at(smp[0]), f1 = at(smp[smp.length - 1]);
            return h('tr', {}, h('td', { class: 'mono' }, fmtFreq(dl_.hz)), h('td', {}, dl_.mode),
              h('td', { class: 'mono' }, f0 ? fmtShift(f0 - dl_.hz) : '—'), h('td', { class: 'mono' }, at(tca) ? fmtShift(at(tca) - dl_.hz) : '—'),
              h('td', { class: 'mono' }, f1 ? fmtShift(f1 - dl_.hz) : '—'), h('td', { class: 'mono' }, f0 && f1 ? ((f0 - f1) / 1000).toFixed(1) + ' kHz' : '—'), h('td', { class: 'small' }, dl_.note || ''));
          }))),
        lineChart(d.downlinks.slice(0, 4).map((dl_, i) => ({ name: fmtFreq(dl_.hz), color: ['var(--accent)', 'var(--accent-2)', 'var(--info)', 'var(--ok)'][i], pts: smp.map(s => [new Date(s.t), (s.hz[i] - dl_.hz) / 1000]) })),
          { yLabel: 'Doppler shift, kHz', yFmt: v => v.toFixed(1) })));
    }
    if (issRec) {
      const rec = issRec.recording && Math.abs(new Date(issRec.recording.aos) - A) < 120e3;
      body.push(section('ISS SSTV recording',
        dl([['Recorder', rec ? pill('recording this pass', 'bad') : issRec.enabled ? (p.max_el_deg >= 15 ? 'armed: will record this pass' : 'below the 15° recording threshold') : 'disarmed'],
          ['Frequency', '437.550 MHz FM, Robot 36 / PD']]),
        imgs.length ? h('div', { class: 'gallery' }, ...imgs.map(im => h('figure', {}, h('a', { href: '#', onclick: (ev) => { ev.preventDefault(); openDetail('image', im.file); } }, h('img', { src: 'images/' + im.file, alt: im.mode })), h('figcaption', {}, `${im.mode} · ${Math.round(im.quality * 100)}% sync`))))
          : h('p', { class: 'muted small' }, now > Z ? 'No image decoded from this pass.' : 'Images appear here after the pass.')));
    }
    body.push(section('Raw samples', h('details', {}, h('summary', {}, `${smp.length} samples (time, az, el, range, range rate, frequencies)`),
      h('div', { class: 'd-raw' }, h('table', { class: 'tbl mono small' }, h('thead', {}, h('tr', {}, ...['UTC', 'Az', 'El', 'Range km', 'RR km/s', ...(d.downlinks || []).map(x => fmtFreq(x.hz))].map(t => h('th', {}, t)))),
        h('tbody', {}, ...smp.map(s => h('tr', {}, h('td', {}, fmtUTC(s.t).slice(11)), h('td', {}, s.az.toFixed(1)), h('td', {}, s.el.toFixed(1)), h('td', {}, Math.round(s.range_km)), h('td', {}, s.range_rate_kms.toFixed(3)), ...(s.hz || []).map(f => h('td', {}, (f / 1e6).toFixed(5)))))))))));
    $('d-body').replaceChildren(...body);

    // Ground track for the pass window (+3 min either side).
    const past = Math.max(0, Math.ceil((now - A) / 60000) + 3), ahead = Math.max(1, Math.ceil((Z - now) / 60000) + 3);
    const tr = await api(`api/sats/${norad}/track?past=${past}&minutes=${ahead}&step=${ahead + past > 240 ? 30 : 10}s`);
    const win = tr.points.filter(q => { const t = new Date(q.t); return t >= A - 180e3 && t <= +Z + 180e3; });
    const vis = win.filter(q => { const t = new Date(q.t); return t >= A && t <= Z; });
    const sat = SK.byId[norad] || (await api('api/sats').catch(() => [])).find?.(s => s.norad === norad);
    const alt = sat?.now?.alt_km;
    whenMap(mapEl, (m) => {
      const home = homePos();
      const all = [];
      for (const seg of splitDateline(win.map(q => [q.lat, q.lon]))) { L.polyline(seg, { color: '#8888a0', weight: 2, dashArray: '4 6', opacity: .8 }).addTo(m); all.push(...seg); }
      for (const seg of splitDateline(vis.map(q => [q.lat, q.lon]))) L.polyline(seg, { color: '#f2a33a', weight: 5, opacity: .95 }).addTo(m);
      const near = (t) => win.reduce((a, b) => (Math.abs(new Date(b.t) - t) < Math.abs(new Date(a.t) - t) ? b : a));
      if (win.length) {
        for (const [t, label] of [[A, 'AOS'], [T, 'TCA'], [Z, 'LOS']]) {
          const q = near(t);
          L.circleMarker([q.lat, q.lon], { radius: 6, color: '#fff', weight: 2, fillColor: label === 'TCA' ? '#f2a33a' : '#8ec5ff', fillOpacity: 1 })
            .bindTooltip(`${label} ${fmtTime(t)}`, { permanent: true, direction: 'right', className: 'sat-label', offset: [6, 0] }).addTo(m);
        }
        const q = near(T);
        if (alt) L.circle([q.lat, q.lon], { radius: footprintKm(alt) * 1000, color: '#faa81a', weight: 1, fillOpacity: .06 }).addTo(m);
        if (home) L.polyline([home, [q.lat, q.lon]], { color: '#faa81a', weight: 1.5, dashArray: '2 5' }).addTo(m);
      }
      if (home) { stationMarker(m, home, L.layerGroup().addTo(m)); all.push(home); }
      if (all.length) m.fitBounds(L.latLngBounds(all).pad(0.15)); else m.setView(home || [20, 0], 3);
    });
  },

  async sat(norad) {
    norad = +norad;
    const list = await api('api/sats');
    const s = (list.sats || list).find(x => x.norad === norad);
    if (!s) throw new Error('satellite not tracked');
    const n = s.now || {};
    $('d-title').replaceChildren(h('span', { class: 'dot cat-' + (s.category || 'other') }), `${s.name}`);
    const passes = await api(`api/sats/${norad}/passes?hours=48`).catch(() => []);
    const mapEl = detailMap();
    $('d-body').replaceChildren(
      h('div', { class: 'd-grid' },
        section('Now', dl([
          ['NORAD', String(norad)], ['Category', s.category], ['Note', s.note],
          ['Position', n.sub_lat != null ? `${n.sub_lat.toFixed(3)}, ${n.sub_lon.toFixed(3)} · ${Math.round(n.alt_km)} km up` : null],
          ['From the station', n.az_deg != null ? `az ${n.az_deg.toFixed(1)}° ${compass(n.az_deg)} · el ${n.el_deg.toFixed(1)}° · ${Math.round(n.range_km).toLocaleString()} km` : null],
          ['Range rate', n.range_rate_kms != null ? `${n.range_rate_kms.toFixed(2)} km/s ${n.range_rate_kms < 0 ? '(approaching)' : '(receding)'}` : null],
          ['Footprint', n.footprint_km ? `${Math.round(n.footprint_km).toLocaleString()} km radius` : null],
          ['Visible', n.visible ? pill('above the horizon', 'ok') : 'no'],
          ['TLE epoch', s.tle_epoch ? `${fmtFull(s.tle_epoch)} (${ago(s.tle_epoch)})` : null],
        ])),
        section('Downlinks', s.downlinks?.length ? h('table', { class: 'tbl' }, h('tbody', {}, ...s.downlinks.map(x => h('tr', {}, h('td', { class: 'mono' }, fmtFreq(x.hz)), h('td', { class: 'mono' }, x.now_hz ? fmtShift(x.now_hz - x.hz) : ''), h('td', {}, x.mode), h('td', { class: 'small' }, x.note || '')))))
          : h('p', { class: 'muted' }, 'No downlink frequencies on record.'))),
      section('Orbit', mapEl),
      section(`Passes in the next 48 h (${passes.length})`, h('table', { class: 'tbl clickable' }, h('thead', {}, h('tr', {}, ...['AOS', 'Max el', 'Duration', 'Az'].map(t => h('th', {}, t)))),
        h('tbody', {}, ...passes.map(p => h('tr', { onclick: () => openDetail('pass', norad, p.aos) }, h('td', {}, `${fmtDT(p.aos)} · ${until(p.aos)}`), h('td', {}, p.max_el_deg + '°'), h('td', {}, fmtDur(new Date(p.los) - new Date(p.aos))), h('td', {}, `${p.aos_az_deg}° → ${p.los_az_deg}°`)))))));
    const tr = await api(`api/sats/${norad}/track?past=45&minutes=100&step=30s`);
    whenMap(mapEl, (m) => {
      const nowT = Date.now();
      for (const seg of splitDateline(tr.points.filter(q => new Date(q.t) <= nowT).map(q => [q.lat, q.lon]))) L.polyline(seg, { color: '#8888a0', weight: 2, dashArray: '4 6' }).addTo(m);
      for (const seg of splitDateline(tr.points.filter(q => new Date(q.t) >= nowT).map(q => [q.lat, q.lon]))) L.polyline(seg, { color: '#f2a33a', weight: 3 }).addTo(m);
      if (n.sub_lat != null) {
        L.circleMarker([n.sub_lat, n.sub_lon], { radius: 8, color: '#fff', weight: 2, fillColor: catColor[s.category] || catColor.other, fillOpacity: 1 }).bindTooltip(s.name, { permanent: true, direction: 'right', className: 'sat-label', offset: [8, 0] }).addTo(m);
        if (n.footprint_km) L.circle([n.sub_lat, n.sub_lon], { radius: n.footprint_km * 1000, color: catColor[s.category] || '#f2a33a', weight: 1, fillOpacity: .07 }).addTo(m);
      }
      const home = homePos();
      if (home) stationMarker(m, home, L.layerGroup().addTo(m));
      m.setView(n.sub_lat != null ? [n.sub_lat, n.sub_lon] : home || [20, 0], 2);
    });
  },

  async node(name) {
    const n = nodes()[name];
    if (!n) throw new Error('no such node');
    const hl = n.health?.payload || {}, g = n.gps?.payload;
    $('d-title').replaceChildren(`Node · ${name}`);
    const thr = hl.throttled || {};
    const mapEl = g?.fixed ? detailMap('short') : null;
    $('d-body').replaceChildren(
      h('div', { class: 'd-grid' },
        section('Status', dl([
          ['State', pill(n.status?.payload || 'unknown', n.status?.payload === 'online' ? 'ok' : 'bad')],
          ['Host', hl.hostname], ['Last report', hl.time ? `${fmtFull(hl.time)} (${ago(hl.time)})` : null],
          ['Uptime', hl.uptime_s ? `${Math.floor(hl.uptime_s / 86400)} d ${Math.floor(hl.uptime_s % 86400 / 3600)} h ${Math.floor(hl.uptime_s % 3600 / 60)} min` : null],
          ['CPU', hl.cpus ? `${hl.cpus} cores · load ${hl.load?.map(x => x.toFixed(2)).join(' / ')}` : null],
          ['Memory', hl.mem_total_mb ? `${hl.mem_avail_mb.toLocaleString()} MB free of ${hl.mem_total_mb.toLocaleString()} MB (${Math.round(100 - hl.mem_avail_mb / hl.mem_total_mb * 100)}% used)` : null],
          ['Disk', hl.disk_total_gb ? `${hl.disk_free_gb.toFixed(1)} GB free of ${hl.disk_total_gb.toFixed(1)} GB` : null],
          ['SoC temperature', hl.temp_c != null ? `${hl.temp_c.toFixed(1)} °C` : 'not reported (no Pi thermal sensor)'],
        ])),
        section('Power and throttling', hl.throttled ? dl(Object.entries(thr).map(([k, v]) => [k.replaceAll('_', ' '), v ? pill('yes', 'bad') : 'no'])) : h('p', { class: 'muted' }, 'Not a Raspberry Pi, or no firmware report.'))),
      section('SDRs on USB', hl.sdrs?.length ? h('table', { class: 'tbl' }, h('thead', {}, h('tr', {}, ...['Serial', 'Name', 'USB', 'Port'].map(t => h('th', {}, t)))),
        h('tbody', {}, ...hl.sdrs.map(s => h('tr', {}, h('td', { class: 'mono' }, s.serial || '—'), h('td', {}, s.name || ''), h('td', { class: 'mono' }, `${s.vendor_id}:${s.product_id}`), h('td', { class: 'mono' }, s.path)))))
        : h('p', { class: 'muted' }, 'No RTL-SDR detected.')),
      section('WiFi', hl.wifi?.length ? dl(hl.wifi.map(w => [w.iface, `${w.signal_dbm} dBm · link ${w.link}`])) : h('p', { class: 'muted' }, 'Wired, or no wireless interface.')),
      section('GPS', g ? dl([
        ['Fix', g.fixed ? pill(`${g.mode === 3 ? '3D' : '2D'} fix`, 'ok') : pill('no fix', 'bad')],
        ['Position', g.fixed ? `${g.lat.toFixed(6)}, ${g.lon.toFixed(6)} · ${g.alt_m?.toFixed(0)} m` : null],
        ['Satellites', g.sats_used != null ? `${g.sats_used} used of ${g.sats_seen} seen` : null],
        ['Motion', g.moving ? `moving · ${(g.speed_mps * 2.237).toFixed(0)} mph` : 'parked'],
        ['Accuracy', g.eph_m ? `±${g.eph_m.toFixed(0)} m` : null],
      ]) : h('p', { class: 'muted' }, 'No GPS on this node.'), mapEl),
      section('Raw report', h('pre', { class: 'd-raw mono small' }, JSON.stringify({ health: hl, gps: g }, null, 2))));
    if (mapEl) whenMap(mapEl, (m) => { stationMarker(m, [g.lat, g.lon], L.layerGroup().addTo(m)); m.setView([g.lat, g.lon], 13); });
  },

  async image(file) {
    // a deep link (or a home-screen launch) can land before the image list loads
    if (!S.images.some(x => x.file === file)) await loadImages();
    const im = S.images.find(x => x.file === file);
    if (!im) throw new Error('that image isn’t in the archive any more');
    $('d-title').replaceChildren(`${im.mode} SSTV · ${fmtDT(im.received)}`);
    $('d-body').replaceChildren(
      h('a', { href: 'images/' + im.file, target: '_blank', rel: 'noopener' }, h('img', { class: 'd-img', src: 'images/' + im.file, alt: `${im.mode} SSTV image` })),
      section('Image', dl([
        ['Mode', im.mode], ['Size', `${im.width} × ${im.height}`], ['Sync quality', `${Math.round(im.quality * 100)}% of lines`],
        ['Received', `${fmtFull(im.received)} · ${fmtUTC(im.received)}`],
        ['Pass', im.pass_aos ? link(`ISS pass ${fmtDT(im.pass_aos)} · max ${im.pass_max_el}°`, 'pass', 25544, im.pass_aos) : null],
        ['File', h('a', { href: 'images/' + im.file, download: im.file }, im.file)],
        ['Stored as', `${(im.format || im.file.split('.').pop()).toUpperCase()}, lossless. Every pixel is exactly as decoded.`],
      ])));
  },

  // aircraft: see aircraft.js

  async station(call) {
    const spot = S.spots[call];
    const msgs = S.js8.filter(e => e.payload.from === call || e.payload.call === call || String(e.payload.to).toUpperCase() === call).slice(-200).reverse();
    $('d-title').replaceChildren(`JS8 · ${call}`);
    const pos = spot?.payload?.position;
    const home = homePos();
    const mapEl = pos ? detailMap('short') : null;
    $('d-body').replaceChildren(
      h('div', { class: 'd-grid' },
        section('Station', dl([
          ['Callsign', h('span', { class: 'mono' }, call)], ['Grid', pos?.grid], ['Last heard', spot ? `${fmtFull(spot.time)} (${ago(spot.time)})` : null],
          ['SNR', spot ? `${spot.payload.snr} dB` : null], ['Frequency', spot ? fmtKHz(spot.payload.freq_hz) : null],
          ['Distance', pos && home ? `${Math.round(distKm(home[0], home[1], pos.lat, pos.lon)).toLocaleString()} km` : null],
          ['Lookup', h('a', { href: `https://www.qrz.com/db/${encodeURIComponent(call)}`, target: '_blank', rel: 'noopener' }, 'QRZ')],
        ])),
        section('Map', mapEl || h('p', { class: 'muted' }, 'No grid square heard.'))),
      section(`Messages (${msgs.length})`, h('div', { class: 'feed' }, ...(msgs.length ? msgs.map(msgRow) : [h('div', { class: 'empty' }, 'Nothing logged.')]))));
    if (mapEl) whenMap(mapEl, (m) => {
      L.circleMarker([pos.lat, pos.lon], { radius: 7, color: '#fff', weight: 2, fillColor: '#f2a33a', fillOpacity: 1 }).bindTooltip(call, { permanent: true, direction: 'right', className: 'sat-label' }).addTo(m);
      if (home) { stationMarker(m, home, L.layerGroup().addTo(m)); L.polyline([home, [pos.lat, pos.lon]], { color: '#f2a33a', weight: 1.5, dashArray: '4 6' }).addTo(m); m.fitBounds([home, [pos.lat, pos.lon]], { padding: [40, 40], maxZoom: 8 }); }
      else m.setView([pos.lat, pos.lon], 6);
    });
  },
};

// A deep link (#d/…) opens once the data has loaded: see boot.js.
