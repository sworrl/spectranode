'use strict';
// The Heltec V3 LoRa board (SX1262, receive only) through cmd/loranode:
// Meshtastic packets and nodes, a 902–928 MHz RSSI sweep shown as spectrum
// and waterfall, a one-frequency meter, and the SF x BW activity probe.

const LORA = { st: null, nodes: [], packets: [], sweepAt: null, meterHist: [], fails: 0, nextAt: 0 };
const loraCmd = async (cmd) => {
  try { await api('api/lora/cmd', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ cmd }) }); }
  catch (e) { alert('LoRa: ' + e.message); }
  LORA.nextAt = 0;
  setTimeout(() => VIEWS.lora?.on && VIEWS.lora.loadStatus(true), 600);
};
async function loadLoraStatus() {
  try {
    LORA.st = await api('api/lora/status');
    LORA.err = null;
    LORA.fails = 0;
    LORA.nextAt = Date.now() + 3000;
  } catch (e) {
    LORA.st = null;
    LORA.fails++;
    const wait = Math.min(30000, 2000 * 2 ** (LORA.fails - 1));
    LORA.nextAt = Date.now() + wait;
    LORA.err = /404/.test(e.message) ? 'No LoRa bridge configured (LORA_URL).' : e.message.replace(/^\d+\s*/, '');
  }
  return LORA.st;
}
async function loadLoraNodes() { try { LORA.nodes = await api('api/lora/nodes'); } catch { LORA.nodes = []; } return LORA.nodes; }
const nodeName = (n) => n.user?.long_name || n.user?.short_name || n.id;
const battery = (t) => t?.battery_level ?? t?.device_metrics?.battery_level ?? t?.deviceMetrics?.batteryLevel;
const LORA_MODES = ['MESH', 'SWEEP', 'METER', 'PROBE'];
function loraModeSeg(cur) {
  return h('div', { class: 'seg' }, ...LORA_MODES.map(m => h('button', { class: cur === m ? 'on' : '', onclick: () => loraCmd('mode ' + m.toLowerCase()) }, m)));
}
function presetTable(st) {
  const ps = st?.board?.presets || [];
  return h('table', { class: 'tbl' }, h('thead', {}, h('tr', {}, ...['Preset', 'MHz', 'SF/BW', 'Pkts', 'CAD'].map(t => h('th', {}, t)))),
    h('tbody', {}, ...ps.map(p => h('tr', {}, h('td', {}, p.name), h('td', { class: 'mono' }, (+p.freq).toFixed(3)), h('td', { class: 'mono' }, `SF${p.sf}/${p.bw}`),
      h('td', { class: 'mono' }, p.packets), h('td', { class: 'mono' }, st.cad_hits?.[p.name] ?? p.cad)))));
}
function pktSummary(p) {
  const m = p.mesh || {}, d = m.data || {};
  const what = d.text ? `“${d.text}”` : d.position ? `position ${d.position.lat?.toFixed(4)}, ${d.position.lon?.toFixed(4)}` : d.user ? `node info ${d.user.long_name || ''}` : d.telemetry ? 'telemetry' : m.encrypted ? 'encrypted' : d.port ? 'port ' + d.port : `${p.len} bytes`;
  return what;
}

// ---------- LoRa view ----------
view('lora', {
  enter() {
    if (!this.wf) {
      this.wf = new Waterfall($('lr-wf'), { rows: 220 });
      this.wf.setStatus('waiting for a sweep (switch the board to SWEEP)');
      $('lr-sweep-form').onsubmit = (e) => { e.preventDefault(); loraCmd(`sweep ${$('lr-s0').value} ${$('lr-s1').value} ${$('lr-ss').value}`); };
      $('lr-meter-form').onsubmit = (e) => { e.preventDefault(); loraCmd(`meter ${$('lr-mf').value}`); };
      $('lr-probe-form').onsubmit = (e) => { e.preventDefault(); loraCmd(`probe ${$('lr-pf').value}`); };
    }
    this.wf.loop();
    LORA.nextAt = 0;
    this.every(() => this.loadStatus(), 1000);
    this.every(() => this.loadSweep(), 800);
    this.every(() => this.loadPackets(), 4000);
    this.every(async () => { if (LORA.err || !LORA.st) return; await loadLoraNodes(); this.renderNodes(); }, 10000);
  },
  leave() { this.wf?.close(); },
  async loadStatus(force = false) {
    if (!force && Date.now() < LORA.nextAt) return;
    const st = await loadLoraStatus();
    $('lr-status').replaceChildren(...(st ? [
      h('div', { class: 'row between' }, h('div', { class: 'row gap' }, pill(st.connected ? 'linked' : 'no link', st.connected ? 'ok' : 'bad'), h('span', { class: 'mono small' }, `${st.board?.board || ''} · ${st.board?.radio || ''} · fw ${st.board?.ver || ''} · up ${Math.round((st.board?.uptime_s || 0) / 60)} min`)), loraModeSeg(st.mode)),
      h('div', { class: 'lr-readouts' }, ...[['Packets', st.packets], ['CRC errors', st.crc_errors], ['Mesh nodes', st.mesh_nodes], ['Mode', st.mode],
        ['Listening', st.board?.lora ? `${(+st.board.lora.freq).toFixed(3)} MHz SF${st.board.lora.sf}/${st.board.lora.bw}` : '—']].map(([k, v]) => h('div', { class: 'tile' }, h('div', { class: 'tile-l' }, h('div', { class: 'k' }, k), h('div', { class: 'v' }, v ?? '—'))))),
      presetTable(st)] : [
      LORA.err
        ? h('div', { class: 'rc-err' }, h('b', {}, 'LoRa bridge offline · '), `${LORA.err}. Pausing sweep polls and retrying automatically in ${Math.max(1, Math.round((LORA.nextAt - Date.now()) / 1000))} s.`)
        : h('div', { class: 'empty' }, 'Loading…')
    ]));
    if (!st && LORA.err) this.wf?.setStatus('LoRa bridge offline');
    const sw = st?.board?.sweep, mt = st?.board?.meter;
    if (sw && document.activeElement?.form !== $('lr-sweep-form')) { $('lr-s0').value = sw.start; $('lr-s1').value = sw.stop; $('lr-ss').value = sw.step; }
    if (mt && document.activeElement !== $('lr-mf')) $('lr-mf').value = mt.freq;
  },
  async loadSweep() {
    if (LORA.err || !LORA.st) return;
    let d; try { d = await api('api/lora/sweep'); } catch { return; }
    const sw = d.sweep;
    if (sw?.rssi?.length && d.time !== LORA.sweepAt) {
      LORA.sweepAt = d.time;
      const n = sw.rssi.length, dbMin = -130, dbMax = -50;
      if (this.wf.bins !== n) { this.wf.allocate(n); }
      this.wf.meta = { start_hz: sw.start * 1e6, stop_hz: (sw.start + sw.step * (n - 1)) * 1e6, db_min: dbMin, db_max: dbMax, bin_hz: sw.step * 1e6, source: 'lora' };
      this.wf.push(Uint8Array.from(sw.rssi, v => Math.max(0, Math.min(255, Math.round((v - dbMin) / (dbMax - dbMin) * 255)))));
      this.wf.setStatus('');
      let pk = 0; sw.rssi.forEach((v, i) => { if (v > sw.rssi[pk]) pk = i; });
      $('lr-sweep-meta').textContent = `${sw.start.toFixed(1)}–${(sw.start + sw.step * (n - 1)).toFixed(1)} MHz · ${n} steps of ${(sw.step * 1000).toFixed(0)} kHz · strongest ${(sw.start + pk * sw.step).toFixed(2)} MHz at ${sw.rssi[pk].toFixed(1)} dBm · ${fmtTimeS(d.time)}`;
    }
    const m = d.meter;
    if (m) {
      LORA.meterHist.push(m.rssi); if (LORA.meterHist.length > 300) LORA.meterHist.shift();
      const f = (v) => Math.max(0, Math.min(100, (v + 130) / 80 * 100));
      $('lr-meter').replaceChildren(
        h('div', { class: 'lr-big' }, (+m.rssi).toFixed(1), h('span', {}, ' dBm')),
        h('div', { class: 'small mono muted' }, `${(+m.freq).toFixed(4)} MHz · ${m.bw} kHz RX bandwidth · min ${m.min} · max ${m.max}`),
        h('div', { class: 'lr-bar' }, h('i', { style: `width:${f(m.rssi)}%` }), h('b', { style: `left:${f(m.max)}%`, title: 'max' })),
        sparkline(LORA.meterHist, { w: 300, h: 40, color: 'var(--accent)' }));
    }
    const p = d.probe;
    if (p?.hits?.length) {
      const sfs = [...new Set(p.hits.map(x => x.sf))].sort((a, b) => a - b), bws = [...new Set(p.hits.map(x => x.bw))].sort((a, b) => a - b);
      const cell = (sf, bw) => p.hits.find(x => x.sf === sf && x.bw === bw);
      $('lr-probe').replaceChildren(h('div', { class: 'small mono muted', style: 'margin-bottom:6px' }, `${(+p.freq).toFixed(4)} MHz · channel activity detections / tries`),
        h('table', { class: 'lr-grid' }, h('thead', {}, h('tr', {}, h('th', {}, ''), ...bws.map(b => h('th', {}, b + ' kHz')))),
          h('tbody', {}, ...sfs.map(sf => h('tr', {}, h('th', {}, 'SF' + sf), ...bws.map(bw => {
            const c = cell(sf, bw), r = c?.tries ? c.hits / c.tries : 0;
            return h('td', { style: `background:color-mix(in srgb, var(--accent) ${Math.round(Math.sqrt(r) * 85)}%, transparent)`, title: `${c?.hits || 0} of ${c?.tries || 0}` }, c ? `${c.hits}/${c.tries}` : '');
          }))))));
    }
  },
  async loadPackets() {
    if (LORA.err || !LORA.st) {
      if (!LORA.packets.length) $('lr-packets').replaceChildren(h('div', { class: 'empty' }, LORA.err ? 'LoRa bridge offline.' : 'Waiting for LoRa bridge…'));
      return;
    }
    try { LORA.packets = await api('api/lora/packets?limit=200'); } catch { LORA.packets = []; }
    const list = LORA.packets.slice().reverse();
    $('lr-packets').replaceChildren(list.length ? h('table', { class: 'tbl clickable' },
      h('thead', {}, h('tr', {}, ...['Time', 'Preset', 'MHz', 'SF/BW', 'RSSI', 'SNR', 'From', 'To', 'Content'].map(t => h('th', {}, t)))),
      h('tbody', {}, ...list.slice(0, 120).map((p, i) => { const m = p.mesh || {}; return h('tr', { onclick: () => openDetail('lorapkt', String(LORA.packets.length - 1 - i)) },
        h('td', { class: 'mono' }, fmtTimeS(p.time)), h('td', {}, p.preset || ''), h('td', { class: 'mono' }, (p.freq_hz / 1e6).toFixed(3)), h('td', { class: 'mono' }, `SF${p.sf}/${p.bw_khz}`),
        h('td', { class: 'mono' }, p.rssi), h('td', { class: 'mono' }, p.snr), h('td', { class: 'mono' }, m.from_id || ''), h('td', { class: 'mono' }, m.broadcast ? 'all' : m.to_id || ''),
        h('td', { class: 'ell', style: 'max-width:320px' }, pktSummary(p))); })))
      : h('div', { class: 'empty' }, 'No packets yet. In MESH mode the board listens on the Meshtastic US presets.'));
  },
  renderNodes() {
    const home = homePos();
    const list = LORA.nodes.slice().sort((a, b) => new Date(b.last_seen) - new Date(a.last_seen));
    $('lr-nodes').replaceChildren(list.length ? h('table', { class: 'tbl clickable' },
      h('thead', {}, h('tr', {}, ...['Node', 'ID', 'Hardware', 'Hops', 'RSSI / SNR', 'Distance', 'Battery', 'Last heard', 'Pkts'].map(t => h('th', {}, t)))),
      h('tbody', {}, ...list.map(n => h('tr', { onclick: () => openDetail('loranode', n.id) },
        h('td', {}, h('b', {}, nodeName(n)), n.user?.short_name ? h('span', { class: 'small muted' }, ' ' + n.user.short_name) : ''), h('td', { class: 'mono' }, n.id),
        h('td', { class: 'small' }, n.user?.hw_model || ''), h('td', { class: 'mono' }, n.hops_away ?? ''), h('td', { class: 'mono' }, `${n.last_rssi ?? '—'} / ${n.last_snr ?? '—'}`),
        h('td', { class: 'mono' }, n.position && home ? Math.round(distKm(home[0], home[1], n.position.lat, n.position.lon)) + ' km' : ''),
        h('td', { class: 'mono' }, battery(n.telemetry) != null ? battery(n.telemetry) + '%' : ''), h('td', {}, n.last_seen ? ago(n.last_seen) : ''), h('td', { class: 'mono' }, n.packets)))))
      : h('div', { class: 'empty' }, 'No Meshtastic nodes heard yet.'));
  },
});

DETAIL.lorapkt = async (i) => {
  const p = LORA.packets[+i]; if (!p) throw new Error('packet no longer in the log');
  $('d-title').replaceChildren(`LoRa packet · ${fmtTimeS(p.time)}`);
  $('d-body').replaceChildren(h('div', { class: 'd-grid' },
    section('Radio', dl([['Preset', p.preset], ['Frequency', fmtF(p.freq_hz)], ['SF / BW', `SF${p.sf} / ${p.bw_khz} kHz`], ['RSSI', p.rssi + ' dBm'], ['SNR', p.snr + ' dB'], ['Length', p.len + ' bytes']])),
    p.mesh ? section('Meshtastic', dl([['From', p.mesh.from_id], ['To', p.mesh.broadcast ? 'broadcast' : p.mesh.to_id], ['Channel', p.mesh.channel], ['Hops', `${p.mesh.hops_away ?? '—'} (limit ${p.mesh.hop_limit}, start ${p.mesh.hop_start})`],
      ['Encrypted', p.mesh.encrypted ? 'yes' : 'no'], ['Port', p.mesh.data?.port], ['Text', p.mesh.data?.text]])) : ''),
    section('Payload', h('pre', { class: 'd-raw mono small' }, (p.hex || '').replace(/(..)/g, '$1 ').replace(/(.{48})/g, '$1\n'))),
    section('Raw', h('pre', { class: 'd-raw mono small' }, JSON.stringify(p, null, 2))));
};
DETAIL.loranode = async (id) => {
  if (!LORA.nodes.length) await loadLoraNodes();
  const n = LORA.nodes.find(x => x.id === id); if (!n) throw new Error('node not in the list');
  $('d-title').replaceChildren(`Mesh node · ${nodeName(n)}`);
  const home = homePos(), mapEl = n.position ? detailMap('short') : null;
  $('d-body').replaceChildren(h('div', { class: 'd-grid' },
    section('Node', dl([['ID', n.id], ['Long name', n.user?.long_name], ['Short name', n.user?.short_name], ['Hardware', n.user?.hw_model], ['Hops away', n.hops_away],
      ['First heard', n.first_seen ? fmtFull(n.first_seen) : null], ['Last heard', n.last_seen ? `${fmtFull(n.last_seen)} (${ago(n.last_seen)})` : null], ['Packets', n.packets],
      ['Last RSSI / SNR', `${n.last_rssi} dBm / ${n.last_snr} dB`], ['Presets', Object.entries(n.presets || {}).map(([k, v]) => `${k} ${v}`).join(', ')],
      ['Position', n.position ? `${n.position.lat.toFixed(5)}, ${n.position.lon.toFixed(5)}${n.position.alt_m != null ? ' · ' + n.position.alt_m + ' m' : ''}${n.position_time ? ' · ' + ago(n.position_time) : ''}` : null],
      ['Distance', n.position && home ? `${distKm(home[0], home[1], n.position.lat, n.position.lon).toFixed(1)} km` : null]])),
    n.telemetry ? section('Telemetry', h('pre', { class: 'd-raw mono small' }, JSON.stringify(n.telemetry, null, 2))) : ''),
    mapEl ? section('Map', mapEl) : '',
    n.texts?.length ? section('Messages', h('div', { class: 'feed' }, ...n.texts.slice(-50).reverse().map(t => h('div', { class: 'msg' }, h('span', { class: 't' }, t.time ? fmtTime(t.time) : ''), h('span', { class: 'body' }, t.text || String(t)), h('span', {}))))) : '');
  if (mapEl) whenMap(mapEl, (m) => {
    const ll = [n.position.lat, n.position.lon];
    L.marker(ll, { icon: loraIcon() }).addTo(m);
    if (home) { stationMarker(m, home, L.layerGroup().addTo(m)); L.polyline([home, ll], { color: '#f2a33a', weight: 1.5, dashArray: '4 6' }).addTo(m); m.fitBounds([home, ll], { padding: [40, 40], maxZoom: 12 }); }
    else m.setView(ll, 11);
  });
};

// ---------- map layer ----------
const loraIcon = () => L.divIcon({ className: 'lora-pin', html: '<div></div>', iconSize: [14, 14], iconAnchor: [7, 7] });
let loraMapAt = 0;
async function drawLoraMap() {
  if (typeof map === 'undefined' || !map || !layers.lora) return;
  if (Date.now() - loraMapAt > 30000) { loraMapAt = Date.now(); await loadLoraNodes(); }
  layers.lora.clearLayers();
  const home = homePos();
  for (const n of LORA.nodes) {
    if (!n.position?.lat) continue;
    const ll = [n.position.lat, n.position.lon], d = home ? distKm(home[0], home[1], ll[0], ll[1]) : null;
    if (home) L.polyline([home, ll], { color: '#4cc38a', weight: 1.2, opacity: .6, dashArray: '3 6', interactive: false }).addTo(layers.lora);
    L.marker(ll, { icon: loraIcon(), title: nodeName(n) })
      .bindTooltip(`<b>${esc(nodeName(n))}</b> ${esc(n.user?.hw_model || '')}<br>${d != null ? d.toFixed(1) + ' km · ' : ''}${n.last_rssi ?? '—'} dBm / ${n.last_snr ?? '—'} dB · ${n.last_seen ? ago(n.last_seen) : ''}`)
      .on('click', () => openDetail('loranode', n.id)).addTo(layers.lora);
  }
}
