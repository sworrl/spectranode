'use strict';
// My vehicles: the user's own tire sensors, drawn as a top-down wheel map
// per rig with pressure and temperature on each wheel. The scanner keeps
// the vehicles (/api/vehicles); a wheel is a position on a layout plus the
// key of a TPMS sensor it heard. Unclaimed TPMS sensors are offered ranked
// by how often they've been heard here, since your own rigs park here.

const VH = { data: null, cands: [], sel: null, adding: false, err: null };
const VH_DEFAULTS = { // starting thresholds per layout; edit per rig
  dually: { low_psi: 65, high_psi: 95, hot_c: 71, drop_psi_h: 3 },
  car: { low_psi: 28, high_psi: 45, hot_c: 71, drop_psi_h: 3 },
  'car-spare': { low_psi: 28, high_psi: 45, hot_c: 71, drop_psi_h: 3 },
  'trailer-1': { low_psi: 40, high_psi: 85, hot_c: 71, drop_psi_h: 3 },
  'trailer-2': { low_psi: 40, high_psi: 85, hot_c: 71, drop_psi_h: 3 },
};
const VH_LAYOUT_NAME = { dually: 'Dually (6 wheels)', car: 'Car or truck (4)', 'car-spare': 'Car or truck with spare (5)', 'trailer-1': 'Trailer, 1 axle', 'trailer-2': 'Trailer, 2 axles' };
const POS_NAME = { LF: 'left front', RF: 'right front', LR: 'left rear', RR: 'right rear', LRO: 'left rear outer', LRI: 'left rear inner', RRI: 'right rear inner', RRO: 'right rear outer', SPARE: 'spare', L: 'left', R: 'right' };
const cF = (c) => c * 9 / 5 + 32;

async function loadVehicles() {
  try {
    const [d, c] = await Promise.all([api('api/vehicles'), api('api/vehicles/candidates')]);
    VH.data = d; VH.cands = Array.isArray(c) ? c : []; VH.err = null;
    vhAlerts(d.alerts || []);
  } catch (e) { VH.err = e.message; }
}

// toast tire alerts once each, on any screen
function vhAlerts(list) {
  let seen; try { seen = JSON.parse(localStorage.getItem('vh-seen') || '[]'); } catch { seen = []; }
  const fresh = list.filter(a => !seen.includes(a.t + a.vehicle + a.pos + a.kind) && Date.now() - new Date(a.t) < 6 * 3600e3);
  for (const a of fresh) toast(a.text, a.kind === 'hot' || a.kind === 'low' ? '#ed4245' : '#e8b339');
  if (fresh.length) try { localStorage.setItem('vh-seen', JSON.stringify([...seen, ...fresh.map(a => a.t + a.vehicle + a.pos + a.kind)].slice(-300))); } catch { }
}
setInterval(() => { if (!document.hidden && !VIEWS.sensors?.on) loadVehicles(); }, 120000);
loadVehicles();

function drawVehicles() {
  const host = $('sn-vehicles'); if (!host) return;
  const vs = VH.data?.vehicles || [];
  host.replaceChildren(
    h('div', { class: 'row between' }, h('h2', {}, 'My vehicles', h('span', { class: 'small muted' }, 'your own tire sensors')),
      h('button', { class: 'btn', type: 'button', onclick: () => { VH.adding = !VH.adding; drawVehicles(); } }, VH.adding ? 'Cancel' : 'Add a vehicle')),
    VH.err ? h('p', { class: 'small muted' }, `Can’t reach the scanner: ${VH.err}`) : '',
    VH.adding ? vhForm() : '',
    vs.length ? h('div', { class: 'vh-list' }, ...vs.map(vhCard)) : (!VH.adding ? h('div', { class: 'empty' }, 'No vehicles yet. Add your rig, then tap each wheel to pick its sensor.') : ''),
    h('p', { class: 'small muted vh-note' }, 'Most tire sensors only transmit while the wheels are turning. Parked, they check in every so often (it depends on the make), so each wheel shows when it was last heard. To find which sensor is which wheel, let a little air out of one tire, or drive a short way: the one that changes is that wheel.'));
}

function vhForm(v) {
  const f = h('form', { class: 'vh-form', onsubmit: async (ev) => {
    ev.preventDefault();
    const fd = new FormData(ev.target), layout = fd.get('layout');
    const id = v?.id || fd.get('name').toLowerCase().replace(/[^a-z0-9]+/g, '-').replace(/^-|-$/g, '').slice(0, 32);
    const body = { ...(v || {}), name: fd.get('name').trim(), layout, low_psi: +fd.get('low'), high_psi: +fd.get('high'), hot_c: (+fd.get('hot') - 32) * 5 / 9, drop_psi_h: +fd.get('drop'), notes: fd.get('notes') || '' };
    if (v) body.wheels = v.wheels.map(w => ({ pos: w.pos, sensor: w.sensor, dead: w.dead }));
    try {
      await api('api/vehicles/' + encodeURIComponent(id), { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) });
      VH.adding = false; VH.edit = null; await loadVehicles(); drawVehicles();
    } catch (e) { toast('Could not save: ' + e.message, '#ed4245'); }
  } });
  const d = v || { layout: 'dually', ...VH_DEFAULTS.dually };
  const num = (name, label, val, step = 1) => h('label', {}, h('span', { class: 'small muted' }, label), h('input', { name, type: 'number', inputmode: 'decimal', step, value: val ?? '', required: true }));
  f.append(
    h('label', {}, h('span', { class: 'small muted' }, 'Name'), h('input', { name: 'name', required: true, value: v?.name || '', placeholder: 'Station RV', maxlength: 40 })),
    h('label', {}, h('span', { class: 'small muted' }, 'Wheels'), h('select', { name: 'layout', onchange: (ev) => { if (v) return; const t = VH_DEFAULTS[ev.target.value]; for (const [k, n] of [['low', 'low_psi'], ['high', 'high_psi'], ['drop', 'drop_psi_h']]) f.elements[k].value = t[n]; f.elements.hot.value = Math.round(cF(t.hot_c)); } },
      ...Object.entries(VH_LAYOUT_NAME).map(([k, n]) => h('option', { value: k, selected: d.layout === k }, n)))),
    num('low', 'Low alert, psi', d.low_psi), num('high', 'High alert, psi', d.high_psi), num('hot', 'Hot alert, °F', Math.round(cF(d.hot_c || 71))), num('drop', 'Dropping faster than, psi/h', d.drop_psi_h, 0.5),
    h('label', { class: 'vh-wide' }, h('span', { class: 'small muted' }, 'Notes'), h('input', { name: 'notes', value: v?.notes || '', placeholder: 'Cold pressures from the door sticker, etc.' })),
    h('div', { class: 'row gap vh-wide' }, h('button', { class: 'btn primary', type: 'submit' }, v ? 'Save' : 'Add it'),
      v ? h('button', { class: 'btn', type: 'button', onclick: async () => { if (!confirm(`Remove ${v.name}? Its sensors stay in the sensor list.`)) return; await api('api/vehicles/' + encodeURIComponent(v.id), { method: 'DELETE' }); VH.edit = null; await loadVehicles(); drawVehicles(); } }, 'Remove vehicle') : ''));
  return f;
}

const STATUS_TXT = { ok: 'ok', low: 'LOW', high: 'HIGH', hot: 'HOT', dropping: 'dropping', stale: 'not heard lately', dead: 'dead sensor', never: 'not heard yet', unassigned: 'tap to pick' };

function vhCard(v) {
  const bad = v.wheels.filter(w => ['low', 'high', 'hot', 'dropping'].includes(w.status));
  const sel = VH.sel?.v === v.id ? v.wheels.find(w => w.pos === VH.sel.pos) : null;
  return h('div', { class: 'vh-card' },
    h('div', { class: 'row between' },
      h('div', {}, h('b', {}, v.name), h('div', { class: 'small muted' }, `${VH_LAYOUT_NAME[v.layout] || v.layout} · alerts below ${v.low_psi} / above ${v.high_psi} psi, over ${Math.round(cF(v.hot_c))} °F`)),
      h('div', { class: 'row gap' }, bad.length ? pill(`${bad.length} need a look`, 'bad') : pill('all ok', 'ok'),
        h('button', { class: 'btn', type: 'button', onclick: () => { VH.edit = VH.edit === v.id ? null : v.id; drawVehicles(); } }, VH.edit === v.id ? 'Close' : 'Edit'))),
    VH.edit === v.id ? vhForm(v) : '',
    h('div', { class: 'vh-body' }, vhDiagram(v), sel ? vhWheelPanel(v, sel) : vhSummary(v)),
    vhRecentAlerts(v));
}

// top-down diagram, front at the top; wheels positioned by layout
function vhDiagram(v) {
  const W = 220, H = v.layout.startsWith('trailer') ? 220 : 340;
  const g = svg('svg', { viewBox: `0 0 ${W} ${H}`, class: 'vh-svg', role: 'img', 'aria-label': `${v.name} wheel map` });
  const bodyW = 110, bx = (W - bodyW) / 2;
  if (v.layout.startsWith('trailer')) {
    g.append(svg('rect', { x: bx, y: 40, width: bodyW, height: 150, rx: 6, class: 'vh-body-shape' }), svg('path', { d: `M${W / 2} 40 L${W / 2} 12`, class: 'vh-tongue' }));
  } else {
    g.append(svg('rect', { x: bx, y: 14, width: bodyW, height: H - 40, rx: 22, class: 'vh-body-shape' }), svg('text', { x: W / 2, y: 34, class: 'vh-front', 'text-anchor': 'middle' }, 'FRONT'));
  }
  const ww = 44, wh = 62;
  const spots = {
    LF: [bx - ww + 8, 50], RF: [bx + bodyW - 8, 50],
    LR: [bx - ww + 8, H - 120], RR: [bx + bodyW - 8, H - 120],
    LRO: [bx - 2 * ww + 12, H - 120], LRI: [bx - ww + 10, H - 120], RRI: [bx + bodyW - 10, H - 120], RRO: [bx + bodyW + ww - 12, H - 120],
    SPARE: [W / 2 - ww / 2, H - 50], L: [bx - ww + 8, 85], R: [bx + bodyW - 8, 85],
  };
  if (v.layout === 'trailer-2') { spots.LF = [bx - ww + 8, 60]; spots.RF = [bx + bodyW - 8, 60]; spots.LR = [bx - ww + 8, 128]; spots.RR = [bx + bodyW - 8, 128]; }
  const scale = v.layout === 'dually' ? 0.82 : 1;
  for (const w of v.wheels) {
    const [x, y] = spots[w.pos] || [0, 0];
    const on = VH.sel?.v === v.id && VH.sel.pos === w.pos;
    const grp = svg('g', { class: `vh-wheel s-${w.status}${on ? ' on' : ''}`, tabindex: 0, role: 'button', 'aria-label': `${POS_NAME[w.pos] || w.pos}: ${w.psi != null ? w.psi + ' psi' : STATUS_TXT[w.status]}`,
      transform: `translate(${x} ${y}) scale(${scale})` });
    const pick = () => { VH.sel = on ? null : { v: v.id, pos: w.pos }; drawVehicles(); };
    grp.addEventListener('click', pick);
    grp.addEventListener('keydown', (ev) => { if (ev.key === 'Enter' || ev.key === ' ') { ev.preventDefault(); pick(); } });
    grp.append(svg('rect', { width: ww, height: wh, rx: 9 }),
      svg('text', { x: ww / 2, y: 26, 'text-anchor': 'middle', class: 'vh-psi' }, w.psi != null ? w.psi.toFixed(0) : w.status === 'unassigned' ? '+' : '—'),
      svg('text', { x: ww / 2, y: 40, 'text-anchor': 'middle', class: 'vh-unit' }, w.psi != null ? 'psi' : ''),
      svg('text', { x: ww / 2, y: 55, 'text-anchor': 'middle', class: 'vh-temp' }, w.temp_c != null ? `${Math.round(cF(w.temp_c))}°F` : w.pos));
    g.append(grp);
  }
  return g;
}

function vhSummary(v) {
  return h('table', { class: 'tbl vh-tbl' }, h('thead', {}, h('tr', {}, ...['Wheel', 'Pressure', 'Temp', 'Heard', ''].map(x => h('th', {}, x)))),
    h('tbody', {}, ...v.wheels.map(w => h('tr', { class: 'clickable', onclick: () => { VH.sel = { v: v.id, pos: w.pos }; drawVehicles(); } },
      h('td', {}, POS_NAME[w.pos] || w.pos), h('td', { class: 'mono' }, w.psi != null ? `${w.psi.toFixed(1)} psi` : '—'),
      h('td', { class: 'mono' }, w.temp_c != null ? `${Math.round(cF(w.temp_c))} °F` : '—'),
      h('td', {}, w.last_seen && !isZero(w.last_seen) ? ago(w.last_seen) : '—'),
      h('td', {}, h('span', { class: `pill ${{ ok: 'ok', low: 'bad', high: 'bad', hot: 'bad', dropping: 'warn', stale: 'warn' }[w.status] || ''}` }, STATUS_TXT[w.status] || w.status))))));
}

// one wheel: its reading, or a picker of unclaimed tire sensors
function vhWheelPanel(v, w) {
  const save = async (patch) => {
    const body = { ...v, wheels: v.wheels.map(x => ({ pos: x.pos, sensor: x.sensor, dead: x.dead, ...(x.pos === w.pos ? patch : {}) })) };
    delete body.alerts;
    try { await api('api/vehicles/' + encodeURIComponent(v.id), { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) }); await loadVehicles(); drawVehicles(); }
    catch (e) { toast('Could not save: ' + e.message, '#ed4245'); }
  };
  const head = h('div', { class: 'row between' }, h('b', {}, `${v.name}, ${POS_NAME[w.pos] || w.pos}`), h('button', { class: 'btn', type: 'button', onclick: () => { VH.sel = null; drawVehicles(); } }, 'Done'));
  if (w.sensor) {
    return h('div', { class: 'vh-panel' }, head,
      h('div', { class: 'sn-readgrid' },
        h('div', {}, h('small', {}, 'Pressure'), h('b', {}, w.psi != null ? `${w.psi.toFixed(1)} psi` : '—')),
        h('div', {}, h('small', {}, 'Temperature'), h('b', {}, w.temp_c != null ? `${Math.round(cF(w.temp_c))} °F` : '—')),
        h('div', {}, h('small', {}, 'Last heard'), h('b', {}, w.last_seen && !isZero(w.last_seen) ? ago(w.last_seen) : 'not yet')),
        h('div', {}, h('small', {}, 'Signal'), h('b', {}, w.rssi ? `${w.rssi.toFixed(1)} dB` : '—')),
        w.moving != null ? h('div', {}, h('small', {}, 'Rolling'), h('b', {}, w.moving ? 'yes' : 'no')) : '',
        w.battery ? h('div', {}, h('small', {}, 'Battery'), h('b', {}, w.battery)) : ''),
      h('div', { class: 'row gap wrap' },
        h('button', { class: 'btn', type: 'button', onclick: () => openDetail('sensor', w.sensor) }, 'History and charts'),
        h('button', { class: 'btn', type: 'button', onclick: () => save({ dead: !w.dead }) }, w.dead ? 'Not dead after all' : 'Mark sensor dead'),
        h('button', { class: 'btn', type: 'button', onclick: () => save({ sensor: '', dead: false }) }, 'Unassign')));
  }
  const cs = VH.cands;
  return h('div', { class: 'vh-panel' }, head,
    h('p', { class: 'small muted' }, cs.length ? 'Tire sensors heard here that aren’t on a vehicle yet, most often heard first. Yours are the ones that keep showing up on different days.' : 'No unclaimed tire sensors heard yet. Drive the rig a little nearby, or wait for the sensors to check in.'),
    cs.length ? h('div', { class: 'vh-cands' }, ...cs.slice(0, 20).map(c => h('div', { class: 'vh-cand' },
      h('div', {}, h('b', {}, `${c.model} ${c.id}`), h('div', { class: 'small muted mono' }, `${c.psi ? c.psi.toFixed(1) + ' psi' : '—'} · ${c.temp_c ? Math.round(cF(c.temp_c)) + ' °F' : '—'} · ${c.count}× on ${c.days} day${c.days === 1 ? '' : 's'} · last ${ago(c.last_seen)}`)),
      h('button', { class: 'btn primary', type: 'button', onclick: () => save({ sensor: c.key, dead: false }) }, 'This one')))) : '',
    h('button', { class: 'btn', type: 'button', onclick: () => save({ dead: !w.dead }) }, w.dead ? 'Not dead after all' : 'This wheel’s sensor is dead'));
}

function vhRecentAlerts(v) {
  const al = (VH.data?.alerts || []).filter(a => a.vehicle === v.id).slice(-5).reverse();
  return al.length ? h('div', { class: 'vh-alerts' }, ...al.map(a => h('div', { class: 'small' }, h('span', { class: 'mono' }, fmtDT(a.t)), ' ', a.text))) : '';
}
