'use strict';
// Handheld antenna pointer (pointer/README.md): pick what it aims at, watch
// the target and the antenna on a live sky plot, calibrate its heading, and
// put DF sweeps on the map with an estimated transmitter where bearings from
// two or more places cross. The station computes everything; the device
// only reports where it points.

const wrap180 = (d) => ((d % 360) + 540) % 360 - 180;

// ---------- view ----------
view('pointer', {
  cfg: null, aim: null, aimAt: 0, st: null,
  enter() {
    if (!this.init) {
      this.init = true;
      for (const b of $('pt-mode').children) b.onclick = () => this.put({ mode: b.dataset.m });
      $('pt-cal').onsubmit = (e) => { e.preventDefault(); this.put({ declination: +$('pt-decl').value, heading_off: +$('pt-off').value, min_el: +$('pt-minel').value }); };
      $('pt-zero').onclick = () => this.zero();
      this.cv = $('pt-sky');
    }
    this.loadCfg();
    this.every(() => this.loadAim(), 500);
    this.every(() => this.loadStatus(), 2000);
    this.every(() => this.targets(), 15000);
    const tick = () => { if (!this.on) return; this.draw(); this.raf = requestAnimationFrame(tick); };
    this.raf = requestAnimationFrame(tick);
  },
  leave() { cancelAnimationFrame(this.raf); },
  async loadCfg() {
    try { this.cfg = await api('api/pointer/config'); this.err = null; } catch (e) { this.err = e.message; }
    this.renderCfg();
    this.targets();
  },
  async put(patch) {
    const body = { ...this.cfg, ...patch };
    try { this.cfg = await api('api/pointer/config', { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) }); $('pt-msg').textContent = 'Saved.'; }
    catch (e) { $('pt-msg').textContent = 'Not saved: ' + e.message; }
    this.renderCfg(); this.targets(); this.loadAim();
  },
  async loadAim() {
    try {
      const r = await fetch('api/pointer/aim', { cache: 'no-store' });
      const j = await r.json().catch(() => ({}));
      this.aim = r.ok ? j : { error: j.error || r.status };
    } catch (e) { this.aim = { error: e.message }; }
    this.aimAt = performance.now();
    this.readout();
  },
  async loadStatus() {
    try { this.st = await api('api/pointer/status'); } catch { this.st = null; }
    const s = this.st?.status || {}, on = !!this.st?.online;
    const cal = (s.calib || '').match(/S(\d)G(\d)A(\d)M(\d)/);
    $('pt-dev').replaceChildren(
      h('div', { class: 'row gap wrap' }, pill(on ? 'pointer online' : 'pointer offline', on ? 'ok' : ''), s.host ? h('span', { class: 'small muted' }, `${s.host} · v${s.version || '?'} · sensor ${s.sensor || 'none'} · mode ${s.mode || '—'}`) : '',
        s.updated && !isZero(s.updated) ? h('span', { class: 'small muted' }, 'last report ' + ago(s.updated)) : h('span', { class: 'small muted' }, 'never reported')),
      on && s.sensor && s.sensor !== 'none' ? kv([['Heading', `${s.heading?.toFixed(1)}° ${compass(s.heading || 0)}`], ['Pitch / roll', `${s.pitch?.toFixed(1)}° / ${s.roll?.toFixed(1)}°`]]) : h('p', { class: 'small muted' }, on ? 'No orientation sensor: the pointer shows the target only.' : 'The handheld isn’t connected. Targets below still work, and the pointer will pick them up when it connects.'),
      cal ? h('div', { class: 'pt-cal' }, ...['System', 'Gyro', 'Accel', 'Mag'].map((n, i) => h('div', { title: `${n} calibration ${cal[i + 1]}/3` }, h('span', { class: 'small muted' }, n), h('div', { class: 'pt-calbar' }, ...[1, 2, 3].map(k => h('i', { class: +cal[i + 1] >= k ? 'on' : '' })))))) : '');
  },
  renderCfg() {
    const c = this.cfg;
    if (!c) { $('pt-target').replaceChildren(h('div', { class: 'empty' }, this.err || 'Loading…')); return; }
    for (const b of $('pt-mode').children) b.classList.toggle('on', b.dataset.m === c.mode);
    if (document.activeElement?.form !== $('pt-cal')) { $('pt-decl').value = c.declination; $('pt-off').value = c.heading_off; $('pt-minel').value = c.min_el; }
  },
  async targets() {
    const c = this.cfg; if (!c) return;
    const host = $('pt-target');
    if (c.mode === 'sat') {
      if (!SK.sats.length) await loadSats(true);
      const sats = SK.sats.slice().sort((a, b) => ((SK.pos[b.norad]?.el > 0) - (SK.pos[a.norad]?.el > 0)) || (new Date(a.next_pass?.aos || 8e15) - new Date(b.next_pass?.aos || 8e15)));
      host.replaceChildren(h('div', { class: 'pt-picks' },
        h('button', { class: 'pt-pick' + (!c.norad ? ' on' : ''), onclick: () => this.put({ norad: 0 }) }, h('b', {}, 'Auto'), h('span', { class: 'small muted' }, 'highest one up, else the next pass')),
        ...sats.map(s => { const p = SK.pos[s.norad], up = p?.el > 0; return h('button', { class: 'pt-pick' + (c.norad === s.norad ? ' on' : ''), onclick: () => this.put({ norad: s.norad }) },
          h('b', {}, h('span', { class: 'dot cat-' + (s.category || 'other') }), s.name), h('span', { class: 'small ' + (up ? '' : 'muted'), style: up ? 'color:var(--ok)' : '' }, up ? `up now · el ${p.el.toFixed(0)}°` : s.next_pass ? `${fmtDT(s.next_pass.aos)} · max ${s.next_pass.max_el_deg}°` : 'no pass in 24 h')); })));
    } else if (c.mode === 'air') {
      const home = homePos();
      const ac = S.aircraft.filter(a => a.lat != null).map(a => ({ a, d: home ? distKm(home[0], home[1], a.lat, a.lon) : 0 })).sort((x, y) => x.d - y.d);
      host.replaceChildren(h('div', { class: 'pt-picks' },
        h('button', { class: 'pt-pick' + (!c.hex ? ' on' : ''), onclick: () => this.put({ hex: '' }) }, h('b', {}, 'Nearest'), h('span', { class: 'small muted' }, 'whatever is closest')),
        ...ac.map(({ a, d }) => h('button', { class: 'pt-pick' + (c.hex === a.hex ? ' on' : ''), onclick: () => this.put({ hex: a.hex }) },
          h('b', {}, h('span', { class: 'ac-type-dot', style: `background:${acColor(a)}` }), acLabel(a)), h('span', { class: 'small muted' }, `${a.t || ''} · ${Math.round(d)} km · ${fmtAlt(a.alt_baro)}`)))));
    } else {
      if (!this.heard) {
        try {
          const rows = await api('api/freqdb/search?receivable=1&radius_km=150&sort=distance&limit=600');
          this.heard = rows.filter(s => s.heard && s.heard.best_snr_db >= 8).sort((a, b) => b.heard.best_snr_db - a.heard.best_snr_db).slice(0, 24);
        } catch { this.heard = []; }
      }
      host.replaceChildren(h('form', { class: 'svform', onsubmit: (e) => { e.preventDefault(); this.put({ mode: 'df', freq_hz: Math.round(+$('pt-f').value * 1e6), demod: $('pt-dm').value }); } },
        h('label', {}, 'Frequency MHz', h('input', { id: 'pt-f', inputmode: 'decimal', value: c.freq_hz ? (c.freq_hz / 1e6).toFixed(4) : '' })),
        h('label', {}, 'Demod', h('select', { id: 'pt-dm' }, ...['', 'NFM', 'WFM', 'AM', 'USB', 'LSB'].map(m => h('option', { value: m, selected: c.demod === m ? true : null }, m || 'from the database')))),
        h('button', { class: 'btn primary' }, 'Hold for DF')),
        h('p', { class: 'small muted' }, 'Holding parks a scanner radio on this frequency for the DF level. Switching to SAT or AIR releases it.'),
        h('div', { class: 'au-pk' }, h('span', { class: 'small muted' }, 'Heard here'), ...this.heard.map(s => h('button', { class: 'chip au-pick', type: 'button', style: `--c:${FDB_CAT[s.category] || '#6b7280'}`, onclick: () => this.put({ mode: 'df', freq_hz: s.freq_hz, demod: '' }) },
          (s.freq_hz / 1e6).toFixed(4), ' ', (s.callsign || s.name || '').slice(0, 20)))));
    }
  },
  zero() {
    const s = this.st?.status, a = this.aim;
    if (!this.st?.online || !s || !s.sensor || s.sensor === 'none') { $('pt-msg').textContent = 'Needs the pointer online with its orientation sensor.'; return; }
    if (a?.az_deg == null) { $('pt-msg').textContent = 'No target azimuth to calibrate against.'; return; }
    // The reported heading already includes declination and the current
    // offset, so the correction adds to the offset.
    const off = Math.round((wrap180((this.cfg.heading_off || 0) + wrap180(a.az_deg - s.heading))) * 10) / 10;
    $('pt-off').value = off;
    this.put({ heading_off: off });
  },
  // target now, from the last aim plus its rates
  now() {
    const a = this.aim; if (!a || a.az_deg == null) return null;
    const dt = (performance.now() - this.aimAt) / 1000;
    return { az: ((a.az_deg + (a.az_rate || 0) * dt) % 360 + 360) % 360, el: a.el_deg + (a.el_rate || 0) * dt };
  },
  readout() {
    const a = this.aim, el = $('pt-read');
    if (!a) return;
    if (a.error || a.waiting) { el.replaceChildren(h('div', { class: 'empty' }, a.waiting || 'Nothing to aim at: ' + a.error)); return; }
    if (a.kind === 'df') {
      el.replaceChildren(kv([['Frequency', `${fmtF(a.freq_hz)} ${a.mode || ''}`], ['Channel', a.name], ['Radio', a.device ? `${a.device}${a.open ? ' · open' : ' · waiting for the channel'}` : 'waiting for a radio'],
        ['Level', a.snr_db != null ? `${a.snr_db.toFixed(1)} dB over the floor` : '—'], ['Peak', a.peak_db != null ? `${a.peak_db.toFixed(1)} dB` : '—']]));
      return;
    }
    const pairs = a.kind === 'sat' ? [
      ['Target', h('span', {}, a.name, a.auto ? ' ' : '', a.auto ? pill('auto') : '')], ['Az / El', `${a.az_deg.toFixed(1)}° ${compass(a.az_deg)} / ${a.el_deg.toFixed(1)}°`],
      ['Rates', `${a.az_rate?.toFixed(2)}°/s az · ${a.el_rate?.toFixed(2)}°/s el`], ['Range', `${Math.round(a.range_km).toLocaleString()} km · ${a.range_rate > 0 ? 'receding' : 'approaching'} ${Math.abs(a.range_rate).toFixed(2)} km/s`],
      ['Pass', a.pass ? `${fmtTime(a.pass.aos)} → ${fmtTime(a.pass.tca)} (max ${a.pass.max_el_deg}°) → ${fmtTime(a.pass.los)} · ${a.pass.aos_az_deg}°→${a.pass.los_az_deg}°` : null],
      ['Downlinks', a.downlinks?.length ? h('div', {}, ...a.downlinks.map(d => h('div', { class: 'mono small' }, `${fmtF(d.now_hz)} ${d.mode} (${fmtF(d.hz)} nominal)`))) : null],
    ] : [
      ['Target', h('span', {}, a.flight?.trim() || a.r || a.hex?.toUpperCase(), ' ', a.t || '', a.auto ? ' ' : '', a.auto ? pill('nearest') : '')], ['Az / El', `${a.az_deg.toFixed(1)}° ${compass(a.az_deg)} / ${a.el_deg.toFixed(1)}°`],
      ['Rates', `${a.az_rate?.toFixed(2)}°/s az · ${a.el_rate?.toFixed(2)}°/s el`], ['Range', `${a.range_km.toFixed(1)} km · ${fmtAlt(a.alt_ft)}`],
    ];
    el.replaceChildren(kv(pairs), a.kind === 'air' && a.hex ? h('button', { class: 'btn', onclick: () => openDetail('aircraft', a.hex) }, 'Aircraft details') : a.kind === 'sat' ? h('button', { class: 'btn', onclick: () => openDetail('sat', a.norad) }, 'Satellite details') : '');
  },
  // sky plot (Canvas 2D: zenith center, north up) or the DF meter
  draw() {
    const cv = this.cv; if (!cv) return;
    const dpr = Math.min(2, devicePixelRatio || 1);
    fitCanvas(cv, dpr);
    const g = cv.getContext('2d'), W = cv.width, H = cv.height, cx = W / 2, cy = H / 2, R = Math.min(W, H) * 0.42;
    g.clearRect(0, 0, W, H);
    const fg = css('--fg'), muted = css('--muted'), line = css('--line'), acc = css('--accent'), ok = css('--ok'), warn = css('--accent-2');
    const xy = (az, el) => { const r = (90 - Math.max(-5, el)) / 90 * R, t = az * Math.PI / 180; return [cx + r * Math.sin(t), cy - r * Math.cos(t)]; };
    g.font = `${11 * dpr}px ${css('--font')}`; g.textAlign = 'center'; g.textBaseline = 'middle';
    // rings and spokes
    const bg = g.createRadialGradient(cx, cy, 0, cx, cy, R);
    bg.addColorStop(0, 'rgba(88,101,242,.10)'); bg.addColorStop(1, 'rgba(88,101,242,.02)');
    g.fillStyle = bg; g.beginPath(); g.arc(cx, cy, R, 0, 7); g.fill();
    g.strokeStyle = line; g.lineWidth = dpr;
    for (const e of [0, 30, 60]) { g.beginPath(); g.arc(cx, cy, (90 - e) / 90 * R, 0, 7); g.stroke(); }
    for (let az = 0; az < 360; az += 30) { const [x, y] = xy(az, 0); g.beginPath(); g.moveTo(cx, cy); g.lineTo(x, y); g.globalAlpha = 0.4; g.stroke(); g.globalAlpha = 1; }
    g.fillStyle = muted;
    for (const [t, az] of [['N', 0], ['E', 90], ['S', 180], ['W', 270]]) { const [x, y] = xy(az, -12); g.fillText(t, x, y); }
    g.fillText('30°', cx + 4 * dpr, cy - (60 / 90) * R + 8 * dpr); g.fillText('60°', cx + 4 * dpr, cy - (30 / 90) * R + 8 * dpr);
    const a = this.aim, s = this.st?.online ? this.st.status : null;
    const ant = s && s.sensor && s.sensor !== 'none' ? { az: s.heading, el: s.pitch } : null;
    if (a?.kind === 'df') {
      // level meter across the bottom, antenna heading on the compass
      const lv = a.snr_db ?? 0, pk = a.peak_db ?? lv, f = (v) => Math.max(0, Math.min(1, v / 40));
      const mx = W * 0.1, mw = W * 0.8, my = H - 26 * dpr;
      g.fillStyle = line; g.fillRect(mx, my, mw, 10 * dpr);
      const gr = g.createLinearGradient(mx, 0, mx + mw, 0); gr.addColorStop(0, ok); gr.addColorStop(0.7, warn); gr.addColorStop(1, css('--bad'));
      g.fillStyle = gr; g.fillRect(mx, my, mw * f(lv), 10 * dpr);
      g.fillStyle = fg; g.fillRect(mx + mw * f(pk) - dpr, my - 4 * dpr, 2 * dpr, 18 * dpr);
      g.fillText(`${lv.toFixed(1)} dB · peak ${pk.toFixed(1)} dB`, cx, my - 12 * dpr);
      if (ant) { const [x, y] = xy(ant.az, 0); g.strokeStyle = acc; g.lineWidth = 3 * dpr; g.beginPath(); g.moveTo(cx, cy); g.lineTo(x, y); g.stroke(); g.fillStyle = acc; g.fillText(`${ant.az.toFixed(0)}°`, cx, cy + 16 * dpr); }
      return;
    }
    const t = this.now();
    if (a?.pass && a.kind === 'sat' && a.az_rate != null) {
      // predicted path ±3 min from the rates (approximate, for orientation)
      g.strokeStyle = acc; g.globalAlpha = 0.5; g.setLineDash([4 * dpr, 4 * dpr]); g.beginPath();
      for (let k = -180; k <= 180; k += 10) { const [x, y] = xy(a.az_deg + a.az_rate * k, a.el_deg + a.el_rate * k); k === -180 ? g.moveTo(x, y) : g.lineTo(x, y); }
      g.stroke(); g.setLineDash([]); g.globalAlpha = 1;
    }
    if (t) {
      const [x, y] = xy(t.az, t.el);
      const pulse = GFX.motion ? (performance.now() / 1200) % 1 : 0.3;
      g.strokeStyle = warn; g.globalAlpha = 1 - pulse; g.lineWidth = 2 * dpr; g.beginPath(); g.arc(x, y, (6 + pulse * 14) * dpr, 0, 7); g.stroke(); g.globalAlpha = 1;
      g.fillStyle = warn; g.beginPath(); g.arc(x, y, 6 * dpr, 0, 7); g.fill();
      g.fillStyle = fg; g.fillText(a.kind === 'sat' ? a.name : (a.flight?.trim() || a.hex), x, y - 16 * dpr);
      if (t.el < 0) { g.fillStyle = muted; g.fillText('below the horizon', cx, H - 14 * dpr); }
    }
    if (ant) {
      const [x, y] = xy(ant.az, ant.el);
      g.strokeStyle = acc; g.lineWidth = 2 * dpr;
      g.beginPath(); g.moveTo(x - 9 * dpr, y); g.lineTo(x + 9 * dpr, y); g.moveTo(x, y - 9 * dpr); g.lineTo(x, y + 9 * dpr); g.stroke();
      g.beginPath(); g.arc(x, y, 5 * dpr, 0, 7); g.stroke();
      if (t) {
        const [tx, ty] = xy(t.az, t.el);
        g.setLineDash([3 * dpr, 3 * dpr]); g.beginPath(); g.moveTo(x, y); g.lineTo(tx, ty); g.stroke(); g.setLineDash([]);
        const dAz = wrap180(t.az - ant.az), dEl = t.el - ant.el, err = Math.hypot(dAz * Math.cos(t.el * Math.PI / 180), dEl);
        $('pt-err').textContent = `pointing error ${err.toFixed(1)}° · turn ${dAz >= 0 ? 'right' : 'left'} ${Math.abs(dAz).toFixed(1)}°, ${dEl >= 0 ? 'up' : 'down'} ${Math.abs(dEl).toFixed(1)}°${err < 5 ? ' · ON TARGET' : ''}`;
        $('pt-err').className = 'pt-err' + (err < 5 ? ' ok' : '');
      }
    } else $('pt-err').textContent = '';
  },
});

// ---------- DF on the map ----------
const DF = { sweeps: [], at: 0 };
function destPt(lat, lon, brg, km) {
  const r = Math.PI / 180, d = km / 6371, b = brg * r, la = lat * r;
  const la2 = Math.asin(Math.sin(la) * Math.cos(d) + Math.cos(la) * Math.sin(d) * Math.cos(b));
  const lo2 = lon * r + Math.atan2(Math.sin(b) * Math.sin(d) * Math.cos(la), Math.cos(d) - Math.sin(la) * Math.sin(la2));
  return [la2 / r, lo2 / r];
}
async function loadDF() {
  if (Date.now() - DF.at < 60000) return;
  DF.at = Date.now();
  try { DF.sweeps = await api('api/df/sweeps?hours=24'); } catch { DF.sweeps = []; }
  drawDF();
}
// Least-squares intersection of bearing lines (local flat frame around their
// mean), with a 2-sigma uncertainty ellipse from the residuals and spreads.
function dfFix(group) {
  const lat0 = group.reduce((s, x) => s + x.lat, 0) / group.length, lon0 = group.reduce((s, x) => s + x.lon, 0) / group.length;
  const kx = 111.32 * Math.cos(lat0 * Math.PI / 180), ky = 110.57;
  let a11 = 0, a12 = 0, a22 = 0, b1 = 0, b2 = 0;
  const L = group.map(x => { const p = [(x.lon - lon0) * kx, (x.lat - lat0) * ky], t = x.best_bearing * Math.PI / 180, d = [Math.sin(t), Math.cos(t)]; return { p, d, x }; });
  for (const { p, d } of L) {
    const m11 = 1 - d[0] * d[0], m12 = -d[0] * d[1], m22 = 1 - d[1] * d[1];
    a11 += m11; a12 += m12; a22 += m22; b1 += m11 * p[0] + m12 * p[1]; b2 += m12 * p[0] + m22 * p[1];
  }
  const det = a11 * a22 - a12 * a12;
  if (Math.abs(det) < 1e-6) return null; // parallel bearings
  const x = [(a22 * b1 - a12 * b2) / det, (a11 * b2 - a12 * b1) / det];
  // must lie ahead of every sweep, not behind it
  for (const { p, d } of L) if ((x[0] - p[0]) * d[0] + (x[1] - p[1]) * d[1] < 0) return null;
  let rss = 0, spread = 0;
  for (const { p, d, x: s } of L) {
    const v = [x[0] - p[0], x[1] - p[1]], along = v[0] * d[0] + v[1] * d[1], perp = v[0] * d[1] - v[1] * d[0];
    rss += perp * perp; spread += (along * Math.max(2, s.spread_deg || 10) / 2 * Math.PI / 180) ** 2;
  }
  const s2 = Math.max(rss / Math.max(1, L.length - 2), spread / L.length);
  const inv = [a22 / det, -a12 / det, a11 / det]; // A^-1
  const c11 = s2 * inv[0], c12 = s2 * inv[1], c22 = s2 * inv[2];
  const tr = c11 + c22, dd = Math.sqrt(Math.max(0, (c11 - c22) ** 2 / 4 + c12 * c12));
  const l1 = tr / 2 + dd, l2 = Math.max(0, tr / 2 - dd), ang = Math.atan2(l1 - c11, c12 || 1e-9);
  const ell = [];
  for (let i = 0; i <= 48; i++) {
    const t = i / 48 * 2 * Math.PI, ex = 2 * Math.sqrt(l1) * Math.cos(t), ey = 2 * Math.sqrt(l2) * Math.sin(t);
    const X = x[0] + ex * Math.cos(ang) - ey * Math.sin(ang), Y = x[1] + ex * Math.sin(ang) + ey * Math.cos(ang);
    ell.push([lat0 + Y / ky, lon0 + X / kx]);
  }
  return { lat: lat0 + x[1] / ky, lon: lon0 + x[0] / kx, ell, a: 2 * Math.sqrt(l1), b: 2 * Math.sqrt(l2), n: L.length };
}
function drawDF() {
  if (typeof map === 'undefined' || !map || !layers.df) return;
  layers.df.clearLayers();
  const now = Date.now();
  for (const s of DF.sweeps) {
    if (s.lat == null || s.best_bearing == null) continue;
    const age = (now - new Date(s.time)) / 3600e3, op = Math.max(0.25, 1 - age / 24);
    const w = 1.5 + Math.min(5, (s.peak_snr || 0) / 8), col = FDB_CAT.nwr;
    const sp = Math.max(1, s.spread_deg || 0) / 2, wedge = [[s.lat, s.lon]];
    for (let k = -sp; k <= sp; k += Math.max(1, sp / 6)) wedge.push(destPt(s.lat, s.lon, s.best_bearing + k, 50));
    L.polygon(wedge, { stroke: false, fillColor: col, fillOpacity: 0.08 * op, interactive: false }).addTo(layers.df);
    L.polyline([[s.lat, s.lon], destPt(s.lat, s.lon, s.best_bearing, 50)], { color: col, weight: w, opacity: op })
      .bindTooltip(`<b>DF ${fmtF(s.freq_hz)}</b> ${esc(s.name || '')}<br>${s.best_bearing.toFixed(0)}° ± ${(s.spread_deg / 2).toFixed(0)}° · peak ${s.peak_snr?.toFixed(1)} dB · ${fmtDT(s.time)}`)
      .on('click', () => openDetail('dfsweep', s.id)).addTo(layers.df);
    L.circleMarker([s.lat, s.lon], { radius: 4, color: '#fff', weight: 1, fillColor: col, fillOpacity: op }).addTo(layers.df);
  }
  // same frequency (±5 kHz), from places more than 200 m apart → a fix
  const groups = new Map();
  for (const s of DF.sweeps) { if (s.lat == null) continue; const k = Math.round(s.freq_hz / 5000); (groups.get(k) || groups.set(k, []).get(k)).push(s); }
  for (const g of groups.values()) {
    if (g.length < 2) continue;
    let far = false;
    for (let i = 0; i < g.length && !far; i++) for (let j = i + 1; j < g.length; j++) if (distKm(g[i].lat, g[i].lon, g[j].lat, g[j].lon) > 0.2) { far = true; break; }
    if (!far) continue;
    const fx = dfFix(g); if (!fx) continue;
    L.polygon(fx.ell, { color: '#ed4245', weight: 1.5, fillOpacity: 0.12, dashArray: '4 4', interactive: false }).addTo(layers.df);
    L.marker([fx.lat, fx.lon], { icon: L.divIcon({ className: 'df-fix', html: '<div>✕</div>', iconSize: [22, 22], iconAnchor: [11, 11] }) })
      .bindTooltip(`<b>Estimated transmitter</b><br>${fmtF(g[0].freq_hz)} ${esc(g[0].name || '')}<br>from ${fx.n} sweeps · ±${fx.a.toFixed(1)} × ${fx.b.toFixed(1)} km (2σ)`)
      .on('click', () => openDetail('dfsweep', g[g.length - 1].id)).addTo(layers.df);
  }
}
DETAIL.dfsweep = async (id) => {
  if (!DF.sweeps.length) { DF.at = 0; await loadDF(); }
  const s = DF.sweeps.find(x => String(x.id) === String(id));
  if (!s) throw new Error('sweep not found in the last 24 h');
  $('d-title').replaceChildren(`DF sweep · ${fmtF(s.freq_hz)} ${s.name || ''}`);
  // polar strength plot: radius = SNR, north up
  const smp = s.samples || [], max = Math.max(10, ...smp.map(x => x.snr || 0));
  const P = (b, v) => { const r = Math.max(0, v) / max * 100, t = b * Math.PI / 180; return [r * Math.sin(t), -r * Math.cos(t)]; };
  const g = svg('svg', { viewBox: '-120 -120 240 240', class: 'd-polar df-polar' });
  for (const f of [0.25, 0.5, 0.75, 1]) g.append(svg('circle', { r: f * 100, class: 'ring' }));
  for (const [t, x, y] of [['N', 0, -108], ['E', 110, 4], ['S', 0, 116], ['W', -110, 4]]) g.append(svg('text', { x, y, 'text-anchor': 'middle' }, t));
  const sorted = smp.slice().sort((a, b) => a.bearing - b.bearing);
  if (sorted.length > 1) g.append(svg('polygon', { points: sorted.map(x => P(x.bearing, x.snr).map(v => v.toFixed(1)).join(',')).join(' '), class: 'df-shape' }));
  for (const x of smp) { const [px, py] = P(x.bearing, x.snr); g.append(svg('circle', { cx: px, cy: py, r: 1.6, class: 'df-pt' })); }
  const [bx, by] = P(s.best_bearing, max);
  g.append(svg('line', { x1: 0, y1: 0, x2: bx, y2: by, class: 'df-best' }), svg('text', { x: 4, y: 116 - 10, class: 'lbl' }, `max ${max.toFixed(0)} dB`));
  const mapEl = detailMap('short');
  $('d-body').replaceChildren(h('div', { class: 'd-grid' },
    section('Strength by bearing', g, h('p', { class: 'small muted' }, `${smp.length} samples. Radius is dB over the noise floor; the line is the best bearing.`)),
    section('Sweep', dl([['Time', `${fmtFull(s.time)} (${ago(s.time)})`], ['Frequency', fmtF(s.freq_hz)], ['Channel', s.name], ['Best bearing', `${s.best_bearing.toFixed(1)}° ${compass(s.best_bearing)}`], ['Spread', s.spread_deg != null ? `${s.spread_deg.toFixed(0)}°` : null], ['Peak', s.peak_snr != null ? `${s.peak_snr.toFixed(1)} dB` : null], ['From', `${s.lat.toFixed(5)}, ${s.lon.toFixed(5)}`]]))),
    section('Map', mapEl));
  whenMap(mapEl, (m) => {
    const end = destPt(s.lat, s.lon, s.best_bearing, 50);
    L.polyline([[s.lat, s.lon], end], { color: FDB_CAT.nwr, weight: 3 }).addTo(m);
    L.circleMarker([s.lat, s.lon], { radius: 6, color: '#fff', weight: 2, fillColor: FDB_CAT.nwr, fillOpacity: 1 }).addTo(m);
    m.fitBounds([[s.lat, s.lon], end], { padding: [30, 30] });
  });
};
