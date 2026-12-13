'use strict';
// Alert center. Anything the station notices that needs a person goes
// through ALERTS.raise(): critical alerts open a modal you have to
// acknowledge, warnings pop a toast, info just lands in the list under the
// bell. Each source can be turned up or down in the bell panel. Acks and
// settings are per browser (localStorage); the sources are polled from the
// same APIs the screens use, every 30 s while the page is open.

const ALERTS = {
  list: [],            // newest first: {key, level, title, text, source, at, hash, acked}
  queue: [],           // critical alerts waiting for the modal
  sources: {
    tires: ['Tires', 'critical'], weather: ['Weather alerts (NOAA)', 'critical'], aircraft: ['Aircraft emergencies', 'critical'],
    radios: ['Radios (unplugged, errors)', 'critical'], station: ['Station (node offline, disk)', 'critical'],
    passes: ['Satellite passes', 'info'], recordings: ['Failed recordings', 'warn'], test: ['Test alerts', 'critical'],
  },
};
const ALERT_LEVELS = ['critical', 'warn', 'info', 'off'];
const ALERT_COLOR = { critical: '#ed4245', warn: '#e8b339', info: '#8ec5ff' };

function alStore(k, v) {
  try { if (v === undefined) return JSON.parse(localStorage.getItem('al-' + k) || 'null'); localStorage.setItem('al-' + k, JSON.stringify(v)); } catch { return null; }
}
// the level a source's alerts are shown at: its default, capped by the user's choice
function alLevel(source, level) {
  const pick = (alStore('levels') || {})[source];
  if (!pick) return level;
  if (pick === 'off') return 'off';
  return ALERT_LEVELS.indexOf(pick) > ALERT_LEVELS.indexOf(level) ? pick : level;
}

ALERTS.raise = function ({ key, level = 'warn', title, text = '', source = 'station', hash = null, at = new Date().toISOString() }) {
  const acked = alStore('acked') || {};
  if (acked[key] && Date.now() < acked[key]) return;          // acknowledged or snoozed
  if (this.list.some(a => a.key === key)) return;                // already showing
  const lvl = alLevel(source, level);
  if (lvl === 'off') return;
  const a = { key, level: lvl, title, text, source, at, hash };
  this.list.unshift(a);
  this.list = this.list.slice(0, 100);
  if (lvl === 'critical') { this.queue.push(a); alModal(); }
  else if (lvl === 'warn') toast(`${title}${text ? ': ' + text : ''}`, ALERT_COLOR.warn);
  alBell();
};

// acknowledge for a while (snooze) or until the condition clears (key changes)
ALERTS.ack = function (key, ms = 30 * 864e5) {
  const acked = alStore('acked') || {};
  acked[key] = Date.now() + ms;
  for (const k of Object.keys(acked)) if (acked[k] < Date.now()) delete acked[k];
  alStore('acked', acked);
  this.list = this.list.filter(a => a.key !== key);
  this.queue = this.queue.filter(a => a.key !== key);
  alBell();
};

// ---------- modal for critical alerts ----------
const alDlg = h('dialog', { class: 'alert-modal', id: 'alert-modal', 'aria-labelledby': 'al-title' });
document.body.append(alDlg);
alDlg.addEventListener('cancel', (ev) => ev.preventDefault());   // Esc doesn't dismiss: it needs an answer
function alModal() {
  const a = ALERTS.queue[0];
  if (!a) { if (alDlg.open) alDlg.close(); return; }
  const next = () => { ALERTS.queue.shift(); alModal(); };
  alDlg.style.setProperty('--c', ALERT_COLOR[a.level]);
  alDlg.replaceChildren(
    h('div', { class: 'al-head' }, h('span', { class: 'al-dot' }), h('span', { class: 'al-src' }, ALERTS.sources[a.source]?.[0] || a.source),
      h('span', { class: 'al-when mono' }, fmtTimeS(a.at)), ALERTS.queue.length > 1 ? h('span', { class: 'al-count' }, `1 of ${ALERTS.queue.length}`) : ''),
    h('h2', { id: 'al-title', class: 'al-title' }, a.title),
    a.text ? h('p', { class: 'al-text' }, a.text) : '',
    h('div', { class: 'al-acts' },
      a.hash ? h('button', { class: 'btn', type: 'button', onclick: () => { ALERTS.ack(a.key); location.hash = a.hash; next(); } }, 'Show me') : '',
      h('button', { class: 'btn', type: 'button', onclick: () => { ALERTS.ack(a.key, 3600e3); next(); } }, 'Remind me in 1 h'),
      h('button', { class: 'btn primary', type: 'button', autofocus: true, onclick: () => { ALERTS.ack(a.key); next(); } }, 'Got it')));
  if (!alDlg.open) alDlg.showModal();
}

// ---------- bell + panel ----------
const alBtn = h('button', { class: 'alertbell', id: 'alertbell', type: 'button', 'aria-label': 'Alerts', 'aria-expanded': 'false', onclick: () => alPanel() },
  svg('svg', { viewBox: '0 0 24 24', width: 16, height: 16, 'aria-hidden': 'true' }, svg('path', { d: 'M6 16V11a6 6 0 0112 0v5l2 2H4zM10 20a2 2 0 004 0' })), h('b', { class: 'al-n', hidden: true }));
document.querySelector('.topright')?.prepend(alBtn);
function alBell() {
  const n = ALERTS.list.length, n$ = alBtn.querySelector('.al-n');
  n$.hidden = !n; n$.textContent = n > 99 ? '99+' : n;
  alBtn.classList.toggle('hot', ALERTS.list.some(a => a.level === 'critical'));
  if ($('al-panel')) alPanelBody();
}
function alPanel() {
  let p = $('al-panel');
  if (p) { p.remove(); alBtn.setAttribute('aria-expanded', 'false'); return; }
  p = h('div', { class: 'al-panel', id: 'al-panel', role: 'dialog', 'aria-label': 'Alerts' });
  document.body.append(p);
  alBtn.setAttribute('aria-expanded', 'true');
  alPanelBody();
  setTimeout(() => document.addEventListener('click', function off(ev) {
    if (!p.contains(ev.target) && ev.target !== alBtn && !alBtn.contains(ev.target)) { p.remove(); alBtn.setAttribute('aria-expanded', 'false'); document.removeEventListener('click', off); }
  }), 0);
}
function alPanelBody() {
  const p = $('al-panel'); if (!p) return;
  const levels = alStore('levels') || {};
  p.replaceChildren(
    h('div', { class: 'row between' }, h('h2', {}, 'Alerts'), ALERTS.list.length ? h('button', { class: 'btn', type: 'button', onclick: () => { for (const a of [...ALERTS.list]) ALERTS.ack(a.key); } }, 'Clear all') : ''),
    ALERTS.list.length ? h('div', { class: 'al-list' }, ...ALERTS.list.map(a => h('div', { class: 'al-item', style: `--c:${ALERT_COLOR[a.level]}` },
      h('div', { class: 'row between' }, h('b', {}, a.title), h('span', { class: 'mono small muted' }, fmtTime(a.at))),
      a.text ? h('div', { class: 'small' }, a.text) : '',
      h('div', { class: 'row gap' }, a.hash ? h('a', { href: a.hash, class: 'small', onclick: () => ALERTS.ack(a.key) }, 'Show me') : '',
        h('button', { class: 'linkbtn small', type: 'button', onclick: () => ALERTS.ack(a.key) }, 'Dismiss')))))
      : h('div', { class: 'empty' }, 'Nothing needs you right now.'),
    h('details', { class: 'al-settings' }, h('summary', {}, 'What pops up'),
      h('p', { class: 'small muted' }, 'Pop-up asks you to answer, toast just shows for a few seconds, list only adds it here.'),
      ...Object.entries(ALERTS.sources).map(([k, [name, def]]) => h('label', { class: 'al-set' }, h('span', {}, name),
        h('select', { onchange: (ev) => { const l = alStore('levels') || {}; l[k] = ev.target.value; alStore('levels', l); } },
          ...[['critical', 'Pop-up'], ['warn', 'Toast'], ['info', 'List only'], ['off', 'Off']].map(([v, l]) => h('option', { value: v, selected: (levels[k] || def) === v }, l))))),
      h('button', { class: 'btn', type: 'button', onclick: () => ALERTS.raise({ key: 'test-' + Date.now(), level: 'critical', source: 'test', title: 'Test alert', text: 'This is what a pop-up alert looks like. Nothing is wrong.' }) }, 'Send a test alert')));
}

// ---------- sources ----------
const ALSEEN = { dongles: null, slow: 0 };
async function alPoll() {
  if (document.hidden) return;
  if (Date.now() - ALSEEN.slow > 300e3) {     // schedule and disk change slowly; other screens may not have loaded them
    ALSEEN.slow = Date.now();
    await loadSched();
    try { LIVE.disk = await api('api/disk'); } catch { }
  }
  const get = (u) => api(u).catch(() => null);
  const [veh, wx, sdr, recs, assign, usb] = await Promise.all([get('api/vehicles'), get('api/weather'), get('api/sdr'), get('api/rec/recordings'), get('api/sdr/assign'), get('api/sdr/usb')]);
  // tires
  for (const a of veh?.alerts || []) {
    if (Date.now() - new Date(a.t) > 6 * 3600e3) continue;
    ALERTS.raise({ key: `tire:${a.vehicle}:${a.pos}:${a.kind}:${a.t}`, level: a.kind === 'hot' || a.kind === 'low' ? 'critical' : 'warn', source: 'tires',
      title: `${a.name}: ${a.pos} ${a.kind}`, text: a.text, at: a.t, hash: '#sensors' });
  }
  // NOAA alerts heard on the weather radio
  for (const a of wx?.alerts || []) {
    const ev = a.event || 'Weather alert';
    ALERTS.raise({ key: `wx:${ev}:${a.heard || ''}`, level: /warning|emergency/i.test(ev) ? 'critical' : 'warn', source: 'weather',
      title: ev, text: (a.text || '').slice(0, 300), at: a.heard || undefined, hash: '#weather' });
  }
  // radios: one that was here and is gone, or a worker error
  if (sdr?.dongles) {
    const now = new Set(sdr.dongles.map(d => d.id));
    const expected = new Set((assign || []).map(a => a.device).filter(id => /[A-Za-z]/.test(id)));
    for (const id of expected) if (!usb && !now.has(id) && ALSEEN.dongles?.has(id)) ALERTS.raise({ key: `radio-gone:${id}:${new Date().toISOString().slice(0, 13)}`, level: 'critical', source: 'radios', title: `${id} disconnected`, text: 'The radio dropped off USB. Check the cable and that it is in the same hub port, then it comes back by itself.', hash: '#radios' });
    ALSEEN.dongles = now;
    for (const d of sdr.dongles) if (d.worker?.state === 'error' && d.worker?.error) ALERTS.raise({ key: `radio-err:${d.id}:${d.worker.error.slice(0, 60)}`, level: 'warn', source: 'radios', title: `${d.id} error`, text: d.worker.error, hash: '#radios' });
  }
  // USB recovery (usbrecover.js): missing, recovering, gave up, back
  for (const r of usb?.dongles || []) {
    const where = r.host_port ? `host port ${r.host_port}` : r.vm_port ? `VM port ${r.vm_port}` : 'its USB port';
    const seen = r.last_seen && !r.last_seen.startsWith('0001-') ? fmtTime(r.last_seen) : 'a while ago';
    if (r.state === 'missing' || r.state === 'recovering') ALERTS.raise({ key: `usb-miss:${r.id}:${r.last_seen}`, level: 'critical', source: 'radios', title: `${r.id} is missing`,
      text: `It dropped off USB (last seen ${seen} on ${where}). The scanner is trying to bring it back: re-attach, host reset, re-authorize, port cycle.`, hash: '#radios' });
    if (r.state === 'needs_replug') ALERTS.raise({ key: `usb-replug:${r.id}:${r.since}`, level: 'critical', source: 'radios', title: `${r.id} needs a replug`, text: (r.give_up || `Unplug it from ${where} and plug it back in.`) + '.', hash: '#radios' });
    if (r.state === 'eeprom') ALERTS.raise({ key: `usb-rom:${r.id}:${r.since}`, level: 'warn', source: 'radios', title: `${r.id} came up without its EEPROM`,
      text: `VM port ${r.rom_port} shows RTL2832U with the ROM default serial. The scanner is resetting it so it reads the EEPROM again.`, hash: '#radios' });
    if (r.state === 'failing') ALERTS.raise({ key: `usb-fail:${r.id}:${r.since}`, level: 'warn', source: 'radios', title: `${r.id} keeps stalling`, text: `${r.last_error || 'No samples.'} Recovery step: ${r.last_action || 'none yet'}.`, hash: '#radios' });
    const back = (r.steps || []).at(-1);
    if (r.present && back?.action === 'back' && Date.now() - new Date(back.at) < 30 * 60e3) ALERTS.raise({ key: `usb-back:${r.id}:${back.at}`, level: 'info', source: 'radios', title: `${r.id} is back`, text: back.detail, hash: '#radios' });
  }
  // station: nodes offline, disk
  for (const [name, n] of Object.entries(nodes())) if (n.status?.payload === 'offline') ALERTS.raise({ key: `node-off:${name}`, level: 'critical', source: 'station', title: `${name} is offline`, text: 'Its node agent stopped reporting.', hash: '#home' });
  const dk = LIVE.disk, used = dk?.fs_total ? dk.fs_used / dk.fs_total : null;
  if (used > 0.9) ALERTS.raise({ key: `disk90:${new Date().toISOString().slice(0, 10)}`, level: 'critical', source: 'station', title: `Disk ${Math.round(used * 100)}% full`, text: 'Recordings stop when it fills. See what is using it on Storage.', hash: '#storage' });
  else if (used > 0.8) ALERTS.raise({ key: `disk80:${new Date().toISOString().slice(0, 10)}`, level: 'warn', source: 'station', title: `Disk ${Math.round(used * 100)}% full`, hash: '#storage' });
  // passes coming up, failed recordings
  for (const p of LIVE.sched || []) {
    const s = new Date(p.start || p.aos), mins = (s - Date.now()) / 60e3;
    if (mins > 0 && mins <= 10) ALERTS.raise({ key: `pass:${p.name}:${p.aos}`, level: 'info', source: 'passes', title: `${p.name} pass in ${Math.round(mins)} min`, text: `Up to ${Math.round(p.max_el ?? p.max_el_deg ?? 0)}°`, hash: '#passes' });
  }
  for (const r of (Array.isArray(recs) ? recs : recs?.recordings || []).slice(0, 10)) {
    if (r.status === 'failed' && Date.now() - new Date(r.aos) < 6 * 3600e3) ALERTS.raise({ key: `rec-fail:${r.name}:${r.aos}`, level: 'warn', source: 'recordings', title: `${r.name} recording failed`, text: r.error || '', hash: '#passes' });
  }
}
// emergency squawks come through the aircraft feed
const _acAlert = aircraftAlert;
aircraftAlert = function (al) {   // eslint-disable-line no-global-assign
  _acAlert(al);
  if (al.kind === 'emergency') ALERTS.raise({ key: 'ac:' + al.id, level: 'critical', source: 'aircraft', title: `Emergency squawk: ${al.callsign || al.reg || al.hex.toUpperCase()}`, text: al.reason || '', hash: '#d/aircraft/' + al.hex });
};
setTimeout(alPoll, 4000);
setInterval(alPoll, 30000);
document.addEventListener('visibilitychange', () => { if (!document.hidden) alPoll(); });
