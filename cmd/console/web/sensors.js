'use strict';
// Sensors: everything the dongles decode from nearby transmitters with
// rtl_433 and rtlamr (tire pressure, weather stations, utility meters,
// alarm sensors, remotes, energy monitors...). The scanner keeps every
// device with its readings, a history, and how each dongle heard it, so
// this view can also compare radios and antennas on the same transmitters.
// Unknown categories and fields still render: the registry below only adds
// names, units and colors.

// ---------- category registry ----------
// icon: a 24×24 stroke path. Categories the scanner doesn't emit yet are
// listed so new decoders show up named and colored without a UI change.
const SN_CAT = {
  tpms: { name: 'Tire pressure', color: '#f472b6', icon: 'M12 3a9 9 0 100 18 9 9 0 000-18zM12 8a4 4 0 100 8 4 4 0 000-8zM12 3v5M12 16v5M3 12h5M16 12h5', blurb: 'TPMS valve sensors on passing and parked vehicles (315 / 433 MHz). Each car has four; ids are per wheel.' },
  weather: { name: 'Weather stations', color: '#38bdf8', icon: 'M7 18h10a4 4 0 000-8 6 6 0 00-11.3 1.5A3.3 3.3 0 007 18z', blurb: 'Home weather stations, outdoor thermometers, rain and soil sensors (433 / 915 MHz).' },
  meter: { name: 'Utility meters', color: '#e0a640', icon: 'M4 20h16M6 20V9l6-5 6 5v11M10 20v-5h4v5', blurb: 'ERT electric, gas and water meters read by rtlamr (912 MHz band).' },
  security: { name: 'Alarm & door', color: '#ed4245', icon: 'M12 3l7 3v6c0 4.5-3 7.5-7 9-4-1.5-7-4.5-7-9V6z', blurb: 'Door / window contacts, motion and smoke sensors (Honeywell, 2GIG, Interlogix: 345 / 433 MHz).' },
  remote: { name: 'Remotes & buttons', color: '#b58cf0', icon: 'M8 3h8v18H8zM12 7v2M10 13h4M10 16h4', blurb: 'Key fobs, doorbells, garage and gate remotes, wireless switches.' },
  energy: { name: 'Energy monitors', color: '#3ba55d', icon: 'M13 2L4 14h7l-1 8 9-12h-7z', blurb: 'Clamp-on power monitors (Efergy, OWL, CurrentCost).' },
  vehicle: { name: 'Vehicles', color: '#fb923c', icon: 'M3 15l2-6h14l2 6v4H3zM7 19v2M17 19v2M6 15h2M16 15h2', blurb: 'Vehicle transmitters other than tire sensors.' },
  pager: { name: 'Pagers', color: '#2bb3bf', icon: 'M4 6h16v12H4zM8 10h8M8 14h5', blurb: 'POCSAG / FLEX paging (not decoded yet).' },
  medical: { name: 'Medical alert', color: '#fb7185', icon: 'M10 4h4v6h6v4h-6v6h-4v-6H4v-4h6z', blurb: 'Personal alarm pendants and similar.' },
  other: { name: 'Other', color: '#94a3b8', icon: 'M12 12m-2 0a2 2 0 104 0 2 2 0 10-4 0M7 7a7 7 0 000 10M17 7a7 7 0 010 10', blurb: 'Decoded, but not in any category above.' },
};
const snCat = (c) => SN_CAT[c] || { ...SN_CAT.other, name: (c || 'other').replace(/_/g, ' ') };
const snIcon = (c, size = 20) => {
  const k = snCat(c);
  return svg('svg', { viewBox: '0 0 24 24', width: size, height: size, class: 'sn-ico', style: `--c:${k.color}`, 'aria-hidden': 'true' }, svg('path', { d: k.icon }));
};

// ---------- fields ----------
// rtl_433 / rtlamr field → [label, value formatter]. US units first, the
// decoder's own unit kept in the tooltip.
const cToF = (c) => c * 9 / 5 + 32;
const SN_FIELD = {
  temperature_C: ['Temperature', (v) => `${cToF(v).toFixed(1)} °F`], temperature_F: ['Temperature', (v) => `${v.toFixed(1)} °F`],
  temperature_1_C: ['Temperature 1', (v) => `${cToF(v).toFixed(1)} °F`], temperature_2_C: ['Temperature 2', (v) => `${cToF(v).toFixed(1)} °F`],
  humidity: ['Humidity', (v) => `${v.toFixed(0)} %`], humidity_1: ['Humidity 1', (v) => `${v.toFixed(0)} %`], moisture: ['Soil moisture', (v) => `${v.toFixed(0)} %`],
  dew_point_C: ['Dew point', (v) => `${cToF(v).toFixed(1)} °F`], pressure_hPa: ['Barometer', (v) => `${(v * 0.02953).toFixed(2)} "Hg`],
  pressure_kPa: ['Tire pressure', (v) => `${(v * 0.145038).toFixed(1)} psi`], pressure_PSI: ['Tire pressure', (v) => `${v.toFixed(1)} psi`], pressure_bar: ['Tire pressure', (v) => `${(v * 14.5038).toFixed(1)} psi`],
  wind_avg_km_h: ['Wind', (v) => `${(v * 0.621371).toFixed(1)} mph`], wind_avg_m_s: ['Wind', (v) => `${(v * 2.23694).toFixed(1)} mph`], wind_avg_mi_h: ['Wind', (v) => `${v.toFixed(1)} mph`],
  wind_max_km_h: ['Gust', (v) => `${(v * 0.621371).toFixed(1)} mph`], wind_max_m_s: ['Gust', (v) => `${(v * 2.23694).toFixed(1)} mph`], wind_max_mi_h: ['Gust', (v) => `${v.toFixed(1)} mph`],
  wind_dir_deg: ['Wind from', (v) => `${v.toFixed(0)}° ${compass(v)}`], rain_mm: ['Rain total', (v) => `${(v / 25.4).toFixed(2)} in`], rain_in: ['Rain total', (v) => `${v.toFixed(2)} in`],
  rain_rate_mm_h: ['Rain rate', (v) => `${(v / 25.4).toFixed(2)} in/h`], rain_rate_in_h: ['Rain rate', (v) => `${v.toFixed(2)} in/h`],
  uv: ['UV index', (v) => v.toFixed(1)], uvi: ['UV index', (v) => v.toFixed(1)], light_lux: ['Light', (v) => `${Math.round(v).toLocaleString()} lux`], lux: ['Light', (v) => `${Math.round(v).toLocaleString()} lux`],
  strike_count: ['Lightning strikes', (v) => String(v)], storm_dist: ['Storm distance', (v) => `${v} km`], storm_dist_km: ['Storm distance', (v) => `${v} km`],
  battery_ok: ['Battery', (v) => v ? 'good' : 'LOW'], battery_V: ['Battery', (v) => `${v.toFixed(2)} V`], battery_mV: ['Battery', (v) => `${(v / 1000).toFixed(2)} V`],
  power_W: ['Power', (v) => `${v.toFixed(0)} W`], energy_kWh: ['Energy', (v) => `${v.toFixed(2)} kWh`], current_A: ['Current', (v) => `${v.toFixed(2)} A`], voltage_V: ['Voltage', (v) => `${v.toFixed(1)} V`],
  Consumption: ['Meter reading', (v) => v.toLocaleString()], LastConsumptionCount: ['Meter reading', (v) => v.toLocaleString()],
  Tamper: ['Tamper flags', (v) => String(v)], TamperPhy: ['Tamper (physical)', (v) => String(v)], TamperEnc: ['Tamper (encoder)', (v) => String(v)],
};
const snLabel = (k) => SN_FIELD[k]?.[0] || k.replace(/_/g, ' ');
const snVal = (k, v) => { const f = SN_FIELD[k]?.[1]; try { return f ? f(v) : (Number.isInteger(v) ? v.toLocaleString() : (+v).toFixed(2)); } catch { return String(v); } };
// fields to hide from the readings grid (protocol plumbing)
const SN_HIDE = new Set(['FrameSync', 'ProtocolID', 'EndpointType', 'Type', 'ERTType', 'PhyTamper', 'EndpointTamper', 'Unkn1', 'Unkn2', 'Unkn3', 'Unkn4', 'flags', 'status', 'message_type', 'sequence', 'repeat']);

// summary: the one or two readings that matter for a category.
function snHeadline(s) {
  const r = s.readings || {}, i = s.info || {};
  const pick = (...ks) => ks.find(k => r[k] != null);
  switch (s.category) {
    case 'tpms': {
      const p = pick('pressure_PSI', 'pressure_kPa', 'pressure_bar'), t = pick('temperature_C', 'temperature_F');
      return [p && snVal(p, r[p]), t && snVal(t, r[t])].filter(Boolean);
    }
    case 'weather': {
      const t = pick('temperature_F', 'temperature_C', 'temperature_1_C'), hu = pick('humidity', 'humidity_1'), w = pick('wind_avg_mi_h', 'wind_avg_km_h', 'wind_avg_m_s'), rn = pick('rain_in', 'rain_mm');
      return [t && snVal(t, r[t]), hu && snVal(hu, r[hu]), w && 'wind ' + snVal(w, r[w]), rn && 'rain ' + snVal(rn, r[rn])].filter(Boolean);
    }
    case 'meter': {
      const c = pick('Consumption', 'LastConsumptionCount');
      return [i.utility ? i.utility[0].toUpperCase() + i.utility.slice(1) : 'Meter', c && snVal(c, r[c])].filter(Boolean);
    }
    case 'security': {
      const st = i.state || i.event || i.switch1 || i.alarm || i.contact || i.status || (r.alarm != null ? (r.alarm ? 'ALARM' : 'quiet') : null);
      return [st, r.tamper ? 'TAMPER' : null, r.battery_ok === 0 ? 'battery low' : null].filter(Boolean);
    }
    case 'energy': { const p = pick('power_W', 'current_A', 'energy_kWh'); return p ? [snVal(p, r[p])] : []; }
    default: {
      const ks = Object.keys(r).filter(k => !SN_HIDE.has(k)).slice(0, 2);
      return ks.map(k => `${snLabel(k)} ${snVal(k, r[k])}`).concat(Object.entries(i).slice(0, 1).map(([k, v]) => `${k} ${v}`));
    }
  }
}
// decoded (scanner sensordecode.go): readings in words and display units.
// Older scanners send none; the field registry above covers them.
const snUnit = (v, u) => !u ? v : (u === '%' || u === '°') ? v + u : `${v} ${u}`;
const snTop = (s) => (s.decoded || []).filter(d => d.top && d.group === 'reading').slice(0, 3).map(d => snUnit(d.value, d.unit));
const snReads = (s) => s.decoded ? snTop(s) : snHeadline(s);
const snUtility = (s) => s.info?.utility || (/^(Electric|Gas|Water) meter/.exec(s.summary || '')?.[1] || '').toLowerCase();
const snRaw = (s) => `${(s.model || '').replace(/^ERT-/, 'ERT ')} ${s.id}${s.channel ? ' ch ' + s.channel : ''}`.trim();
// the user's name for it wins over model + id
const snName = (s) => s.user?.name || snRaw(s);

// whose it is (set by the user on the sensor's detail panel)
const SN_OWNER = {
  mine: ['Mine', '#4cc38a'], 'mine?': ['Probably mine', '#8fd3a9'], neighbor: ['Neighbor’s', '#8ec5ff'], 'neighbor?': ['Probably a neighbor’s', '#b9d8f7'],
  passing: ['Passing by', '#b58cf0'], ignore: ['Ignored', '#6b7280'],
};
const ownerRank = (s) => ({ mine: 0, 'mine?': 1 })[s.user?.owner] ?? 2;
const ownerChip = (s) => { const o = SN_OWNER[s.user?.owner]; return o ? h('span', { class: 'chip', style: `--c:${o[1]}` }, o[0]) : ''; };

// signal bars from rtl_433's RSSI (dB relative to full scale; ~ -1 strong, -25 weak)
function snBars(rssi) {
  if (rssi == null || rssi === 0) return h('span', { class: 'sn-bars none', title: 'no signal level (rtlamr doesn’t report one)' });
  const n = rssi > -6 ? 4 : rssi > -12 ? 3 : rssi > -18 ? 2 : 1;
  return h('span', { class: 'sn-bars', title: `${rssi.toFixed(1)} dB` }, ...[1, 2, 3, 4].map(i => h('i', { class: i <= n ? 'on' : '' })));
}

// friendly dongle name: its label from the Radios assignments
const SN = { list: [], rounds: [], assign: [], cat: 'all', owner: 'all', sort: 'recent', q: '', err: null };
const devName = (id) => SN.assign.find(a => a.device === id)?.label || id;
const devColor = (id) => ['#f2a33a', '#8ec5ff', '#4cc38a', '#e879f9'][Math.max(0, SN.devs().indexOf(id)) % 4];
SN.devs = () => [...new Set([...SN.rounds.map(r => r.device), ...SN.list.flatMap(s => Object.keys(s.heard_by || {}))])].sort();

async function loadSensors() {
  const [l, r, a] = await Promise.allSettled([api('api/sensors'), api('api/sensors/rounds'), api('api/sdr/assign')]);
  if (l.status === 'fulfilled') { SN.list = Array.isArray(l.value) ? l.value : []; SN.err = null; } else SN.err = l.reason?.message;
  if (r.status === 'fulfilled' && Array.isArray(r.value)) SN.rounds = r.value;
  if (a.status === 'fulfilled' && Array.isArray(a.value)) SN.assign = a.value;
}

view('sensors', {
  enter() {
    if (!this.wired) {
      this.wired = true;
      $('sn-q').oninput = (ev) => { SN.q = ev.target.value.trim().toLowerCase(); this.draw(); };
      for (const b of $('sn-sort').children) b.onclick = () => { SN.sort = b.dataset.s; for (const x of $('sn-sort').children) x.classList.toggle('on', x === b); this.draw(); };
    }
    this.every(async () => { await loadSensors(); this.draw(); }, 15000);
    this.every(async () => { await loadVehicles(); drawVehicles(); }, 20000);
    this.every(() => this.draw(), 30000);
  },
  draw() {
    if (!$('sn-grid')) return;
    this.tiles(); this.cats(); this.owners(); this.grid(); this.compare(); this.roundsTbl();
  },
  tiles() {
    const L = SN.list, day = Date.now() - 864e5, hour = Date.now() - 36e5;
    const by = (c) => L.filter(s => s.category === c).length;
    const new24 = L.filter(s => new Date(s.first_seen) > day).length;
    const live = L.filter(s => new Date(s.last_seen) > hour).length;
    const onTask = (LIVE.sdr?.dongles || []).filter(d => d.duty === 'sensors');
    const last = SN.rounds.at(-1);
    const t = (k, v, s, c, onclick) => h('div', { class: 'tile' + (onclick ? ' clickable' : ''), style: c ? `--tc:${c}` : null, onclick },
      h('div', { class: 'tile-l' }, h('div', { class: 'k' }, k), h('div', { class: 'v' }, v), h('div', { class: 's' }, s)));
    const pick = (c) => () => { SN.cat = SN.cat === c ? 'all' : c; this.draw(); };
    $('sn-tiles').replaceChildren(
      t('Transmitters', L.length, `${live} heard in the last hour · ${new24} new today`, '#f2a33a', pick('all')),
      t('Mine', L.filter(s => ownerRank(s) < 2).length, `${L.filter(s => s.user?.owner === 'mine').length} sure, ${L.filter(s => s.user?.owner === 'mine?').length} probably`, SN_OWNER.mine[1], () => { SN.owner = SN.owner === 'mine' ? 'all' : 'mine'; this.draw(); }),
      t('Tire sensors', by('tpms'), 'TPMS, 315 / 433 MHz', SN_CAT.tpms.color, pick('tpms')),
      t('Weather stations', by('weather'), 'the neighbors’ stations', SN_CAT.weather.color, pick('weather')),
      t('Meters', by('meter'), ['electric', 'gas', 'water'].map(u => `${L.filter(s => s.category === 'meter' && snUtility(s) === u).length} ${u}`).join(' · '), SN_CAT.meter.color, pick('meter')),
      t('Alarm & other', by('security') + by('remote') + by('energy') + by('other'), `${by('security')} alarm · ${by('remote')} remote · ${by('energy')} energy`, SN_CAT.security.color, pick('security')),
      t('Listening', onTask.length ? onTask.length + ' radio' + (onTask.length > 1 ? 's' : '') : 'none', last ? `last round ${ago(last.end)} on ${devName(last.device)}` : 'no rounds yet', '#3ba55d', () => { location.hash = '#radios'; }));
  },
  cats() {
    const counts = {};
    for (const s of SN.list) counts[s.category] = (counts[s.category] || 0) + 1;
    const keys = ['all', ...Object.keys(SN_CAT).filter(k => counts[k]), ...Object.keys(counts).filter(k => !SN_CAT[k])];
    $('sn-cat').replaceChildren(...keys.map(k => h('button', { class: SN.cat === k ? 'on' : '', onclick: () => { SN.cat = k; this.draw(); } },
      k === 'all' ? `All ${SN.list.length}` : `${snCat(k).name} ${counts[k]}`)));
    $('sn-blurb').textContent = SN.cat === 'all' ? '' : snCat(SN.cat).blurb || '';
  },
  owners() {
    const n = (f) => SN.list.filter(f).length, o = (s) => s.user?.owner || '';
    const opts = [['all', 'Everyone', n(s => o(s) !== 'ignore')], ['mine', 'Mine', n(s => o(s).startsWith('mine'))], ['neighbor', 'Neighbors', n(s => o(s).startsWith('neighbor'))],
      ['passing', 'Passing by', n(s => o(s) === 'passing')], ['unsorted', 'Not sorted yet', n(s => !o(s))], ['ignore', 'Ignored', n(s => o(s) === 'ignore')]];
    $('sn-owner').replaceChildren(...opts.filter(([k, , c]) => c || k === 'all' || k === SN.owner).map(([k, l, c]) => h('button', { class: SN.owner === k ? 'on' : '', onclick: () => { SN.owner = k; this.draw(); } }, `${l} ${c}`)));
  },
  shown() {
    const o = (s) => s.user?.owner || '';
    const own = { all: (s) => o(s) !== 'ignore', mine: (s) => o(s).startsWith('mine'), neighbor: (s) => o(s).startsWith('neighbor'), passing: (s) => o(s) === 'passing', unsorted: (s) => !o(s), ignore: (s) => o(s) === 'ignore' }[SN.owner] || (() => true);
    let L = SN.list.filter(s => (SN.cat === 'all' || s.category === SN.cat) && own(s));
    if (SN.q) L = L.filter(s => [s.model, s.id, s.category, snUtility(s), s.summary, s.user?.name, s.user?.where, s.user?.notes, ...Object.keys(s.heard_by || {})].join(' ').toLowerCase().includes(SN.q));
    const sorts = {
      recent: (a, b) => new Date(b.last_seen) - new Date(a.last_seen),
      strong: (a, b) => (b.rssi || -99) - (a.rssi || -99),
      count: (a, b) => b.count - a.count,
      new: (a, b) => new Date(b.first_seen) - new Date(a.first_seen),
    };
    // yours first, then the chosen order
    return L.sort((a, b) => ownerRank(a) - ownerRank(b) || (sorts[SN.sort] || sorts.recent)(a, b));
  },
  grid() {
    const L = this.shown();
    if (!SN.list.length) {
      $('sn-grid').replaceChildren(h('div', { class: 'empty' }, SN.err ? `Can’t reach the scanner: ${SN.err}` : 'Nothing decoded yet. Give a radio the “Sensors” task on the Radios screen (or leave the duty cycle on: it listens every 15 minutes).'));
      return;
    }
    if (!L.length) { $('sn-grid').replaceChildren(h('div', { class: 'empty' }, 'Nothing matches.')); return; }
    const MAX = 300;
    animateList($('sn-grid'), L.slice(0, MAX), { key: (s) => s.key, sig: (s) => `${s.count}|${s.last_seen}|${s.user?.owner || ''}|${s.user?.name || ''}`, render: (s) => {
      const k = snCat(s.category), hl = snReads(s);
      return h('div', { class: 'sn-card clickable' + (ownerRank(s) < 2 ? ' mine' : ''), style: `--c:${k.color}`, tabindex: 0, onclick: () => openDetail('sensor', s.key), onkeydown: (ev) => { if (ev.key === 'Enter') openDetail('sensor', s.key); } },
        h('div', { class: 'sn-top' }, snIcon(s.category, 22), h('div', { class: 'sn-id' }, h('b', {}, snName(s)), h('span', { class: 'small muted' }, s.user?.where || `${s.user?.name ? snRaw(s) + ' · ' : ''}${k.name}${s.freq_mhz ? ' · ' + s.freq_mhz.toFixed(2) + ' MHz' : ''}`)), snBars(s.rssi)),
        s.user?.owner ? h('div', {}, ownerChip(s)) : '',
        h('div', { class: 'sn-read' }, ...(hl.length ? hl.map((x, i) => h(i ? 'span' : 'b', {}, x)) : [h('span', { class: 'muted' }, 'no readings')])),
        s.summary ? h('div', { class: 'sn-sum small muted', title: s.summary }, s.summary) : '',
        h('div', { class: 'sn-foot' }, fresh(s.last_seen, 30, 360), h('span', { class: 'small muted' }, `${s.count.toLocaleString()}×`),
          h('span', { class: 'sn-devs' }, ...Object.entries(s.heard_by || {}).map(([d, x]) => h('i', { style: `--c:${devColor(d)}`, title: `${devName(d)}: ${x.count}×${x.best_rssi ? `, best ${x.best_rssi.toFixed(1)} dB` : ''}, last ${ago(x.last)}` })))));
    } });
    if (L.length > MAX) $('sn-grid').append(h('div', { class: 'empty' }, `${L.length - MAX} more. Search or filter to narrow it down.`));
  },
  // compare: same transmitters, different radios
  compare() {
    const devs = SN.devs(), host = $('sn-cmp');
    if (!devs.length) { host.hidden = true; return; }
    host.hidden = false;
    const day = Date.now() - 864e5;
    const rows = devs.map(d => {
      const rs = SN.rounds.filter(r => r.device === d && new Date(r.end) > day);
      const listenH = (dec) => rs.filter(r => r.decoder === dec).reduce((a, r) => a + (new Date(r.end) - new Date(r.start)), 0) / 36e5;
      const heard = SN.list.filter(s => s.heard_by?.[d]);
      const only = heard.filter(s => Object.keys(s.heard_by).length === 1).length;
      const bands = {};
      for (const r of rs) for (const [b, n] of Object.entries(r.bands || {})) bands[b] = (bands[b] || 0) + n;
      const decodes = rs.reduce((a, r) => a + r.kept, 0);
      const errs = rs.filter(r => r.error).length;
      return { d, rounds: rs.length, h433: listenH('rtl_433'), hamr: listenH('rtlamr'), heard: heard.length, only, bands, decodes, errs,
        rate433: listenH('rtl_433') ? rs.filter(r => r.decoder === 'rtl_433').reduce((a, r) => a + r.kept, 0) / listenH('rtl_433') : 0,
        rateAmr: listenH('rtlamr') ? rs.filter(r => r.decoder === 'rtlamr').reduce((a, r) => a + r.kept, 0) / listenH('rtlamr') : 0 };
    });
    const both = devs.length > 1 ? SN.list.filter(s => devs.every(d => s.heard_by?.[d])) : [];
    // head to head on transmitters both heard: signal and how often per listening hour
    let verdict = '';
    if (devs.length === 2) {
      const [a, b] = devs, ra = rows[0], rb = rows[1];
      const diffs = both.map(s => (s.heard_by[a].best_rssi && s.heard_by[b].best_rssi) ? s.heard_by[a].best_rssi - s.heard_by[b].best_rssi : null).filter(x => x != null).sort((x, y) => x - y);
      const med = diffs.length ? diffs[Math.floor(diffs.length / 2)] : null;
      const better = (x, y) => x > y * 1.15 ? 'more' : x < y / 1.15 ? 'fewer' : 'about as many';
      verdict = h('div', { class: 'sn-verdict' },
        h('p', {}, h('b', {}, devName(a)), ` heard ${ra.heard} transmitters (${ra.only} only it heard). `, h('b', {}, devName(b)), ` heard ${rb.heard} (${rb.only} only it). ${both.length} were heard by both.`),
        ra.rateAmr && rb.rateAmr ? h('p', {}, `Meters: ${devName(a)} decoded ${ra.rateAmr.toFixed(0)} readings per listening hour against ${rb.rateAmr.toFixed(0)}, ${better(ra.rateAmr, rb.rateAmr)}.`) : '',
        med != null ? h('p', {}, `On the ${diffs.length} rtl_433 sensors both heard, ${devName(a)} was ${Math.abs(med).toFixed(1)} dB ${med >= 0 ? 'stronger' : 'weaker'} (median).`) : h('p', { class: 'muted small' }, 'Signal comparison needs rtl_433 sensors heard by both (rtlamr reports no signal level).'));
    }
    const bandKeys = [...new Set(rows.flatMap(r => Object.keys(r.bands)))].sort((x, y) => parseFloat(x) - parseFloat(y));
    const maxBand = Math.max(1, ...rows.flatMap(r => Object.values(r.bands)));
    host.replaceChildren(
      h('h2', {}, 'Radios compared', h('span', { class: 'small muted' }, 'last 24 h, same transmitters')),
      verdict,
      h('div', { class: 'sn-cmp' }, ...rows.map(r => {
        const dongle = (LIVE.sdr?.dongles || []).find(x => x.id === r.d);
        const a = SN.assign.find(x => x.device === r.d);
        return h('div', { class: 'sn-radio', style: `--c:${devColor(r.d)}` },
          h('div', { class: 'row between' }, h('b', {}, devName(r.d)), dongle ? dutyChip(dongle.duty) : pill('not connected', 'warn')),
          h('div', { class: 'small muted' }, `${r.d}${dongle?.name ? ' · ' + dongle.name : ''}`),
          kv([
            ['Heard', `${r.heard} transmitters · ${r.only} only here`],
            ['Rounds', `${r.rounds}${r.errs ? ` (${r.errs} failed)` : ''} · ${(r.h433 * 60).toFixed(0)} min rtl_433, ${(r.hamr * 60).toFixed(0)} min rtlamr`],
            ['Decodes', `${r.decodes.toLocaleString()} · ${r.rate433.toFixed(0)}/h sensors · ${r.rateAmr.toFixed(0)}/h meters`],
          ]),
          bandKeys.length ? h('div', { class: 'sn-bands' }, ...bandKeys.map(b => h('div', { class: 'sn-band', title: `${r.bands[b] || 0} decodes at ${b} MHz` },
            h('span', { class: 'mono small' }, b), h('div', { class: 'sn-bandbar' }, h('i', { style: `width:${(r.bands[b] || 0) / maxBand * 100}%` })), h('span', { class: 'mono small' }, r.bands[b] || 0)))) : '',
          a ? this.taskButtons(a) : '');
      })));
  },
  // one-click swaps for comparing: put a dongle on sensors, or put it back
  taskButtons(a) {
    const set = async (idle, label) => {
      try {
        await api('api/sdr/assign/' + encodeURIComponent(a.device), { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ ...a, idle }) });
        toast(`${devName(a.device)}: ${label}. It switches at its next idle moment.`);
        await loadSensors(); await loadSDR(); this.draw();
      } catch (e) { toast('Couldn’t change the task: ' + e.message); }
    };
    const adsbish = /ads-?b|1090/i.test(a.label || a.device);
    const opts = a.idle === 'sensors'
      ? [adsbish ? ['adsb', 'Back to ADS-B 1090'] : ['duty', 'Back to the duty cycle']]
      : [['sensors', 'Listen for sensors']];
    return h('div', { class: 'row gap wrap sn-acts' }, h('span', { class: 'small muted' }, `Task: ${IDLE_TASKS[a.idle]?.[0] || a.idle}`),
      ...opts.map(([k, l]) => h('button', { class: 'btn', type: 'button', onclick: () => set(k, l) }, l)));
  },
  roundsTbl() {
    const rs = SN.rounds.slice(-30).reverse();
    $('sn-rounds').replaceChildren(h('h2', {}, 'Listen rounds', h('span', { class: 'small muted' }, `${SN.rounds.length} kept`)),
      rs.length ? h('table', { class: 'tbl' }, h('thead', {}, h('tr', {}, ...['Time', 'Radio', 'Decoder', 'Length', 'Decodes', 'By band', ''].map(x => h('th', {}, x)))),
        h('tbody', {}, ...rs.map(r => h('tr', {},
          h('td', { class: 'mono' }, fmtTimeS(r.start)), h('td', {}, h('span', { class: 'sn-dot', style: `--c:${devColor(r.device)}` }), devName(r.device)), h('td', { class: 'mono' }, r.decoder),
          h('td', { class: 'mono' }, fmtDur(new Date(r.end) - new Date(r.start))), h('td', { class: 'mono' }, r.kept),
          h('td', { class: 'mono small' }, Object.entries(r.bands || {}).map(([b, n]) => `${b}: ${n}`).join(' · ') || '—'),
          h('td', {}, r.error ? h('span', { class: 'pill bad', title: r.error }, 'failed') : '')))))
        : h('div', { class: 'empty' }, 'No rounds yet.'));
  },
});

// toast: a short note in the shared toast stack (aircraft alerts use it too)
function toast(msg, color = '#3ba55d') {
  const host = $('toasts') || document.body.appendChild(h('div', { id: 'toasts', class: 'toasts', 'aria-live': 'polite' }));
  const t = h('div', { class: 'toast', style: `--c:${color}` }, h('div', {}, msg));
  host.prepend(t);
  setTimeout(() => t.classList.add('out'), 5000);
  setTimeout(() => t.remove(), 5600);
}

// ---------- detail ----------
DETAIL.sensor = async (key) => {
  if (!SN.list.length) await loadSensors();
  const s = SN.list.find(x => x.key === key);
  if (!s) throw new Error('not in the sensor list');
  const k = snCat(s.category);
  $('d-title').replaceChildren(snIcon(s.category, 26), ' ', snName(s));
  const enc = encodeURIComponent(key);
  const [hist, cs] = await Promise.all([api('api/sensors/' + enc + '/history').catch(() => []), api('api/sensors/' + enc + '/charts').catch(() => null)]);
  const sig = hist.filter(p => p.rssi);
  const devs = [...new Set(sig.map(p => p.dev || '?'))];
  const dec = s.decoded || [];
  const grp = (g) => dec.filter(d => d.group === g);
  // one decoded field: value with unit, the other unit system, then the note as help text
  const row = (d) => [d.label, h('span', { title: d.raw != null ? `${d.key} = ${JSON.stringify(d.raw)}` : d.key },
    h('b', {}, snUnit(d.value, d.unit)), d.alt ? h('span', { class: 'muted' }, ` · ${d.alt}`) : '', d.note ? h('div', { class: 'sn-note' }, d.note) : '')];
  const reads = grp('reading');
  const readSec = dec.length
    ? section('Readings', reads.length ? h('div', { class: 'sn-readgrid' }, ...reads.map(d => h('div', { title: d.raw != null ? `${d.key} = ${JSON.stringify(d.raw)}` : d.key },
      h('small', {}, d.label), h('b', {}, snUnit(d.value, d.unit)), d.alt ? h('span', { class: 'small muted' }, d.alt) : '', d.note ? h('span', { class: 'sn-note' }, d.note) : ''))) : h('p', { class: 'muted small' }, 'No readings in this message type.'),
      s.summary ? h('p', { class: 'small muted' }, s.summary) : '')
    : section('Now', h('div', { class: 'sn-readgrid' }, ...Object.keys(s.readings || {}).filter(f => !SN_HIDE.has(f)).map(f => h('div', {}, h('small', {}, snLabel(f)), h('b', { title: `${f} = ${s.readings[f]}` }, snVal(f, s.readings[f]))))),
      Object.keys(s.info || {}).length ? dl(Object.entries(s.info).map(([a, b]) => [a.replace(/_/g, ' '), b])) : '');
  const status = grp('status'), device = grp('device'), proto = grp('protocol');
  // raw: the decoder's own fields, folded away
  const raw = h('details', { class: 'sn-raw' }, h('summary', {}, `Show raw fields (${proto.length ? proto.length + ' protocol, ' : ''}everything as the decoder sent it)`),
    proto.length ? dl(proto.map(row)) : '',
    h('pre', { class: 'mono small' }, JSON.stringify({ model: s.model, id: s.id, readings: s.readings, info: s.info, series: s.series }, null, 1)));
  // charts: from the scanner in display units; older scanners only have raw history
  let charts = [];
  if (Array.isArray(cs)) {
    charts = cs.map(c => {
      // a big counter that moved a little (meter readings): full digits, or every tick reads 4.22M
      const ys = c.series.flatMap(x => x.pts.map(p => p[1])), hi = Math.max(...ys), lo = Math.min(...ys);
      const num = hi >= 1e4 && hi - lo < hi * 0.02 ? (v) => Math.round(v).toLocaleString() : fmtNum;
      return h('div', { class: 'sn-chart' },
      h('div', { class: 'sn-chart-h' }, c.title, c.unit ? h('span', { class: 'muted' }, ` (${c.unit})`) : ''),
      lineChart(c.series.map(x => ({ name: x.name, color: k.color, pts: x.pts })), { height: 260, yFmt: (v) => c.unit && c.unit.length <= 4 ? snUnit(num(v), c.unit) : num(v) }),
      c.note ? h('div', { class: 'sn-note' }, c.note) : '');
    });
  } else {
    const fields = Object.keys(s.readings || {}).filter(f => !SN_HIDE.has(f));
    charts = fields.filter(f => new Set(hist.map(p => p.v?.[f]).filter(v => v != null)).size > 1).slice(0, 6).map(f => {
      const conv = SN_FIELD[f]?.[1];
      const num = (v) => { const t = conv ? parseFloat(String(conv(v)).replace(/,/g, '')) : v; return Number.isFinite(t) ? t : v; };
      return h('div', { class: 'sn-chart' }, h('div', { class: 'sn-chart-h' }, snLabel(f)), lineChart([{ name: snLabel(f), color: k.color, pts: hist.filter(p => p.v?.[f] != null).map(p => [+new Date(p.t), num(p.v[f])]) }], { height: 260 }));
    });
  }
  $('d-body').replaceChildren(h('div', { class: 'd-grid' },
    wideSec(section('Yours, a neighbor’s, or what?', snUserForm(s))),
    readSec,
    status.length ? section('Status', dl(status.map(row))) : '',
    section('Device', dl([
      ['Category', k.name], ['Model', s.model], ['ID', s.id], ...device.map(row), ['Frequency', s.freq_mhz ? s.freq_mhz.toFixed(3) + ' MHz' : null],
      ['First heard', `${fmtFull(s.first_seen)} (${ago(s.first_seen)})`], ['Last heard', `${fmtFull(s.last_seen)} (${ago(s.last_seen)})`],
      ['Times heard', s.count.toLocaleString()], ['Signal', s.rssi ? `${s.rssi.toFixed(1)} dB · SNR ${s.snr?.toFixed(1) ?? '—'} dB` : 'not reported (rtlamr doesn’t give one)'], ['Key', h('span', { class: 'mono small' }, s.key)]])),
    section('Heard by', Object.keys(s.heard_by || {}).length ? h('table', { class: 'tbl' }, h('thead', {}, h('tr', {}, ...['Radio', 'Times', 'Best', 'Last signal', 'Last heard'].map(x => h('th', {}, x)))),
      h('tbody', {}, ...Object.entries(s.heard_by).map(([d, x]) => h('tr', {}, h('td', {}, h('span', { class: 'sn-dot', style: `--c:${devColor(d)}` }), devName(d)), h('td', { class: 'mono' }, x.count),
        h('td', { class: 'mono' }, x.best_rssi ? x.best_rssi.toFixed(1) + ' dB' : '—'), h('td', { class: 'mono' }, x.rssi ? x.rssi.toFixed(1) + ' dB' : '—'), h('td', {}, ago(x.last)))))) : h('p', { class: 'muted small' }, 'Heard before radios were tracked separately.')),
    charts.length ? wideSec(section(`History (${hist.length} readings)`, h('div', { class: 'sn-charts' }, ...charts))) : section('History', h('p', { class: 'muted small' }, hist.length ? `${hist.length} readings, none of them changing yet.` : 'No history yet.')),
    sig.length > 1 ? wideSec(section('Signal over time', h('div', { class: 'sn-chart-h' }, 'Signal strength', h('span', { class: 'muted' }, ' (dB)')), lineChart(devs.map(d => ({ name: devName(d), color: devColor(d), pts: sig.filter(p => (p.dev || '?') === d).map(p => [+new Date(p.t), p.rssi]) })), { height: 220, yFmt: (v) => v.toFixed(0) + ' dB' }))) : '',
    wideSec(section('Raw', raw)),
    snSightings(hist), snEstimateSec(s.key)));
};

// the user's note on a sensor: whose it is, a name, where it is
function snUserForm(s) {
  const u = { ...(s.user || {}) };
  const msg = h('span', { class: 'small muted' });
  const save = async () => {
    try {
      const out = await api('api/sensors/' + encodeURIComponent(s.key) + '/user', { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(u) });
      s.user = out; const live = SN.list.find(x => x.key === s.key); if (live) live.user = out;
      msg.textContent = 'Saved.'; $('d-title').replaceChildren(snIcon(s.category, 26), ' ', snName(s));
      VIEWS.sensors?.on && VIEWS.sensors.draw();
    } catch (e) { msg.textContent = 'Could not save: ' + e.message; }
  };
  const owners = h('div', { class: 'seg sn-ownerpick', role: 'radiogroup', 'aria-label': 'Whose is it' },
    ...[['', 'Not sure'], ...Object.entries(SN_OWNER).map(([k, [l]]) => [k, l])].map(([k, l]) => h('button', { type: 'button', role: 'radio', 'aria-checked': String((u.owner || '') === k), class: (u.owner || '') === k ? 'on' : '',
      onclick: (ev) => { u.owner = k; for (const b of ev.target.parentNode.children) { b.classList.toggle('on', b === ev.target); b.setAttribute('aria-checked', String(b === ev.target)); } save(); } }, l)));
  const field = (key, label, ph, long) => h('label', { class: long ? 'sn-uf wide' : 'sn-uf' }, h('span', { class: 'small muted' }, label),
    h(long ? 'textarea' : 'input', { value: u[key] || '', placeholder: ph, rows: long ? 3 : null, maxlength: long ? 2000 : 160, oninput: (ev) => { u[key] = ev.target.value; } }, long ? u[key] || '' : null));
  const latlon = h('span', { class: 'small mono' }, u.lat != null ? `${u.lat.toFixed(5)}, ${u.lon.toFixed(5)}` : 'not placed');
  const place = (lat, lon) => { u.lat = lat; u.lon = lon; latlon.textContent = lat != null ? `${lat.toFixed(5)}, ${lon.toFixed(5)}` : 'not placed'; };
  const map = detailMap('sn-umap');
  map._ready = (m) => {
    const home = homePos(), start = u.lat != null ? [u.lat, u.lon] : home || [s.lat, s.lon];
    m.setView(start, 16);
    let mk = u.lat != null ? L.marker([u.lat, u.lon], { draggable: true }).addTo(m) : null;
    const put = (ll) => { if (!mk) mk = L.marker(ll, { draggable: true }).addTo(m); mk.setLatLng(ll); place(+ll.lat.toFixed(6), +ll.lng.toFixed(6)); };
    m.on('click', (ev) => put(ev.latlng));
    if (mk) mk.on('dragend', () => put(mk.getLatLng()));
    if (home) L.circleMarker(home, { radius: 5, color: '#f2a33a', weight: 2 }).bindTooltip('station').addTo(m);
  };
  return h('div', { class: 'sn-user' }, owners,
    h('div', { class: 'sn-uform' },
      field('name', 'Name', 'Jeep left front, Back porch station…'),
      field('where', 'Where it is', 'On the RV, across the road, the Smiths’ house…'),
      field('notes', 'Notes', 'Anything worth remembering about it', true)),
    h('div', { class: 'sn-uplace' }, h('div', { class: 'small muted' }, 'Tap the map to put a pin where it actually is (optional). Mine get extra listening time on their band.'), map,
      h('div', { class: 'row gap wrap' }, latlon, h('button', { class: 'btn', type: 'button', onclick: () => place(null, null) }, 'Clear the pin'))),
    h('div', { class: 'row gap' }, h('button', { class: 'btn primary', type: 'button', onclick: save }, 'Save'), msg));
}

// a detail section that takes the whole width (charts need room)
function wideSec(el) { el.classList.add('d-wide'); return el; }

// where the station was when it heard the sensor: once the station moves,
// these points (with signal strength) are what places the transmitter.
function snSightings(hist) {
  const pts = hist.filter(p => p.lat && p.lon);
  if (!pts.length) return '';
  const lat = pts.map(p => p.lat), lon = pts.map(p => p.lon);
  const spreadKm = distKm(Math.min(...lat), Math.min(...lon), Math.max(...lat), Math.max(...lon));
  if (spreadKm < 0.1) return section('Where it was heard', h('p', { class: 'muted small' }, `Every sighting so far was from the station’s current spot (${pts[0].lat.toFixed(4)}, ${pts[0].lon.toFixed(4)}). Once the station moves, the points it was heard from will map out where the transmitter is.`));
  const m = detailMap();
  m._ready = (map) => {
    const g = L.featureGroup().addTo(map);
    for (const p of pts) L.circleMarker([p.lat, p.lon], { radius: 4 + Math.max(0, (p.rssi || -25) + 25) / 4, color: '#f2a33a', weight: 1, fillOpacity: 0.5 }).bindTooltip(`${fmtDT(p.t)}${p.rssi ? ` · ${p.rssi.toFixed(1)} dB` : ''}`).addTo(g);
    map.fitBounds(g.getBounds().pad(0.3));
  };
  return section(`Where it was heard (${pts.length} sightings, ${spreadKm.toFixed(1)} km spread)`, m);
}

// An ellipse as a lat/lon ring: semi-axes in m, major axis bearing in degrees.
function ellipseRing(lat, lon, a, b, axisDeg, n = 72) {
  const ky = 111195, kx = ky * Math.cos(lat * Math.PI / 180), th = (90 - axisDeg) * Math.PI / 180, out = [];
  for (let i = 0; i < n; i++) {
    const t = 2 * Math.PI * i / n, u = a * Math.cos(t), v = b * Math.sin(t);
    const dx = u * Math.cos(th) - v * Math.sin(th), dy = u * Math.sin(th) + v * Math.cos(th);
    out.push([lat + dy / ky, lon + dx / kx]);
  }
  return out;
}

// The estimated location from signal strength (scanner sensorlocate.go),
// filled in when it arrives.
function snEstimateSec(key) {
  const body = h('div', {}, h('p', { class: 'muted small' }, 'Working it out…'));
  const sec = section('Estimated location', body);
  api('api/sensors/' + encodeURIComponent(key) + '/locate').then(f => {
    if (f.status === 'not-fixed') { sec.remove(); return; }
    if (f.status !== 'estimated') {
      body.replaceChildren(h('p', { class: 'muted small' }, 'No estimate yet: ', f.reason || 'not enough sightings.', ' ', mathHelp('locate')));
      return;
    }
    const e = f.estimate, m = detailMap('short');
    m._ready = (map) => {
      const g = L.featureGroup().addTo(map);
      L.polygon(ellipseRing(e.lat, e.lon, e.semi_major_m, e.semi_minor_m, e.axis_deg), { color: '#f2a33a', weight: 2, dashArray: '6 4', fillOpacity: 0.12 })
        .bindTooltip('Estimate from signal strength: 95% ellipse').addTo(g);
      L.circleMarker([e.lat, e.lon], { radius: 5, color: '#f2a33a', fillOpacity: 0.9 }).bindTooltip('best fit').addTo(g);
      map.fitBounds(g.getBounds().pad(0.3));
    };
    body.replaceChildren(m,
      dl([['Best fit', `${e.lat.toFixed(5)}, ${e.lon.toFixed(5)}`], ['95% ellipse', `${e.semi_major_m} × ${e.semi_minor_m} m, long axis ${e.axis_deg}°`],
        ['From', `${e.sightings} sightings at ${e.spots} spots over ${e.spread_m} m`], ['Fit scatter', `${e.sigma_db} dB`],
        ...(f.pin_error_m != null ? [['Your pin', `${f.pin_error_m} m from the estimate, ${f.pin_inside ? 'inside' : 'outside'} the ellipse`]] : [])]),
      h('p', { class: 'small muted' }, 'An estimate, not a measurement. ', f.note, ' ', mathHelp('locate')));
  }).catch(() => sec.remove());
  return sec;
}
