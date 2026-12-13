'use strict';
// Radios: one card per radio device (each RTL dongle from the scanner, the
// LoRa board from its bridge), in an order each viewer can drag to suit.
// Every source keeps its last good answer with an age and retries with
// backoff, so a failed or half-ready reply never reads as "0 radios".

// ---------- a polled source that survives failures ----------
class Source {
  constructor(name, url, everyMs, accept = () => true) { Object.assign(this, { name, url, every: everyMs, accept, data: null, at: 0, err: null, fails: 0, next: 0, busy: false }); }
  async tick(now) {
    if (this.busy || now < this.next) return false;
    this.busy = true;
    try {
      const d = await api(this.url);
      const why = this.accept(d);
      if (why !== true) throw new Error(why || 'incomplete reply');
      this.data = d; this.at = Date.now(); this.err = null; this.fails = 0;
      this.next = Date.now() + this.every;
    } catch (e) {
      this.err = e.message.replace(/^\d+ /, ''); this.fails++;
      this.next = Date.now() + Math.min(30000, 2000 * 2 ** (this.fails - 1)); // 2, 4, 8 … 30 s
    }
    this.busy = false;
    return true;
  }
  get stale() { return !this.at || Date.now() - this.at > this.every * 3 + 2000; }
  state() {
    if (!this.at && !this.err) return { cls: '', text: 'connecting…' };
    if (this.err && !this.at) return { cls: 'bad', text: `${this.name} unreachable: ${this.err} · retrying` };
    if (this.err) return { cls: 'warn', text: `${this.name}: ${this.err} · showing data from ${ago(this.at)} · retrying` };
    return { cls: 'ok', text: `${this.name} · updated ${ago(this.at)}` };
  }
}
// The scanner briefly answers with a placeholder while it enumerates.
const sdrAccept = (d) => {
  if (!Array.isArray(d?.dongles)) return 'no dongle list';
  if (d.dongles.some(x => /not yet enumerated/i.test(x.name || ''))) return 'enumerating dongles';
  return true;
};
const loraAccept = (d) => (d && typeof d === 'object' && 'connected' in d) || 'no status';

const ORDER_KEY = 'sn_radio_order';
function loadOrder() { try { return JSON.parse(localStorage.getItem(ORDER_KEY) || '[]'); } catch { return []; } }
function saveOrder(ids) { try { localStorage.setItem(ORDER_KEY, JSON.stringify(ids)); } catch { } }

view('radios', {
  hours: 6,
  enter() {
    if (!this.init) {
      this.init = true;
      this.sdr = new Source('scanner', 'api/sdr', 3000, sdrAccept);
      this.diagSrc = new Source('RF diagnostics', 'api/sdr/diagnostics', 4000, (d) => Array.isArray(d?.radios) || 'no diagnostics');
      this.lora = new Source('LoRa bridge', 'api/lora/status', 4000, loraAccept);
      this.assignSrc = new Source('task assignment', 'api/sdr/assign', 30000, (d) => Array.isArray(d) || 'no list');
      this.tlSrc = new Source('duty log', `api/sdr/timeline?hours=${this.hours}`, 30000, (d) => Array.isArray(d) || 'no list');
      this.pktSrc = new Source('LoRa packets', 'api/lora/packets?limit=1', 10000, (d) => Array.isArray(d) || 'no list');
      this.errs = {}; this.ota = null;
      for (const b of $('rd-hours').children) b.onclick = () => { this.hours = +b.dataset.h; this.tlSrc.url = `api/sdr/timeline?hours=${this.hours}`; this.tlSrc.next = 0; for (const x of $('rd-hours').children) x.classList.toggle('on', x === b); };
    }
    const loop = async () => {
      const now = Date.now();
      const changed = (await Promise.all([this.sdr, this.diagSrc, this.lora, this.assignSrc, this.tlSrc, this.pktSrc].map(s => s.tick(now)))).some(Boolean);
      if (changed || !this.drawn) this.paint();
      this.ages();
    };
    loop();
    this.timers.push(setInterval(loop, 1000));
  },
  render() { },
  // OTA progress also arrives live over MQTT (spectranode/lora/heltec/ota).
  otaEvent(p) { this.ota = { ...p, at: Date.now() }; if (this.on) this.paintLora(); },
  devices() {
    const out = [];
    for (const d of this.sdr.data?.dongles || []) out.push({ key: 'rtl:' + d.id, kind: 'rtl', d });
    const ls = this.lora.data;
    if (ls || this.lora.err) out.push({ key: 'lora:' + (ls?.node || 'heltec'), kind: 'lora', d: ls });
    return out;
  },
  paint() {
    this.drawn = true;
    this.summary();
    this.paintDiagSummary();
    const host = $('rd-devices');
    const devs = this.devices();
    // order: saved order first, new devices at the end
    const saved = loadOrder(), keys = devs.map(x => x.key);
    const ordered = [...saved.filter(k => keys.includes(k)), ...keys.filter(k => !saved.includes(k))];
    if (ordered.join() !== saved.filter(k => keys.includes(k)).join() || saved.length !== ordered.length) saveOrder([...ordered, ...saved.filter(k => !keys.includes(k))]);
    if (!devs.length) {
      host.replaceChildren(h('div', { class: 'empty' }, this.sdr.err && !this.sdr.at ? 'Can’t reach the scanner, so the dongles aren’t known right now. Retrying.' : this.sdr.at ? 'The scanner reports no dongles.' : 'Asking the scanner…'));
      return;
    }
    // build each card once; afterwards update in place (keeps forms and drags intact)
    for (const k of ordered) {
      const dv = devs.find(x => x.key === k);
      let el = host.querySelector(`[data-key="${CSS.escape(k)}"]`);
      if (!el) el = dv.kind === 'rtl' ? this.rtlCard(dv.d) : this.loraCard();
      host.append(el); // append in order (moves existing nodes)
      if (dv.kind === 'rtl') this.rtlUpdate(el, dv.d); else this.paintLora();
    }
    for (const el of [...host.querySelectorAll('.dev-card')]) if (!keys.includes(el.dataset.key)) el.remove();
    for (const el of [...host.children]) if (!el.classList.contains('dev-card')) el.remove();
    this.drawGantt();
  },
  ages() {
    for (const [id, s] of [['rd-src-sdr', this.sdr], ['rd-src-lora', this.lora]]) { const el = $(id); if (el) { const st = s.state(); el.className = 'pill ' + st.cls; el.textContent = st.text; } }
    for (const el of document.querySelectorAll('[data-since]')) el.textContent = ago(el.dataset.since).replace(' ago', '');
  },
  summary() {
    const rtl = this.sdr.data?.dongles || [], ls = this.lora.data;
    const sdrKnown = !!this.sdr.at, loraKnown = !!this.lora.at;
    const rtlOn = rtl.filter(d => d.worker?.state !== 'error' && d.duty !== 'error').length;
    const total = (sdrKnown ? rtl.length : 0) + (loraKnown ? 1 : 0);
    const online = (sdrKnown ? rtlOn : 0) + (loraKnown && ls.connected ? 1 : 0);
    const errors = [...rtl.filter(d => d.worker?.error || d.task?.error).map(d => `${d.assign?.label || d.id}: ${d.worker?.error || d.task?.error}`),
      ...(loraKnown && !ls.connected ? ['LoRa board not connected to its bridge'] : [])];
    const unknown = [!sdrKnown && 'RTL dongles (scanner unreachable)', !loraKnown && this.lora.err && 'LoRa (bridge unreachable)'].filter(Boolean);
    const t = (k, v, s, cls) => h('div', { class: 'tile' + (cls ? ' ' + cls : '') }, h('div', { class: 'tile-l' }, h('div', { class: 'k' }, k), h('div', { class: 'v' }, v), h('div', { class: 's' }, s)));
    $('rd-sum').replaceChildren(
      t('Radios online', unknown.length ? `${online} / ${total}+` : `${online} / ${total}`, unknown.length ? 'unknown: ' + unknown.join(', ') : 'every source answering'),
      ...rtl.map(d => t(d.assign?.label || d.name || d.id, dutyName(d.duty), d.reason || '')),
      ls ? t('LoRa ' + (ls.node || ''), ls.connected ? ls.mode : 'no link', `${ls.packets} packets · ${ls.mesh_nodes} nodes`) : '',
      t('Errors', errors.length, errors.length ? errors.join(' · ') : 'none reported', errors.length ? 'tile-bad' : ''));
    $('rd-srcs').replaceChildren(h('span', { class: 'pill', id: 'rd-src-sdr' }), h('span', { class: 'pill', id: 'rd-src-lora' }));
  },
  diagFor(id) { return this.diagSrc?.data?.radios?.find(r => r.device === id) || null; },
  paintDiagSummary() {
    const box = $('rd-diag-summary'); if (!box) return;
    const dd = this.diagSrc?.data, st = dd?.station;
    if (!st) { box.hidden = true; return; }
    box.hidden = false;
    const cls = st.overall_health === 'ok' ? 'ok' : st.overall_health === 'warn' ? 'warn' : 'bad';
    const lbl = st.overall_health === 'ok' ? `All healthy (${st.avg_score}/100)` : `${st.failures ? st.failures + ' issue' + (st.failures > 1 ? 's' : '') + ' · ' : ''}${st.warnings} warning${st.warnings === 1 ? '' : 's'} (avg ${st.avg_score}/100)`;
    const dsp = st.dsp || {};
    const recs = st.recommendations || [];
    box.replaceChildren(
      h('div', { class: 'row between' }, h('h2', {}, 'Station RF & antenna diagnostics'), pill(lbl, cls)),
      h('div', { class: 'rd-diag-bar' },
        pill(dsp.iq_corr_enabled ? 'IQ DC + imbalance filter ON' : 'IQ filter OFF', dsp.iq_corr_enabled ? 'info' : ''),
        pill(dsp.noise_blanker_enabled ? 'Impulse blanker ON' : 'Impulse blanker OFF', dsp.noise_blanker_enabled ? 'info' : ''),
        pill(dsp.spur_tracker_enabled ? 'Spur tracker ON' : 'Spur tracker OFF', dsp.spur_tracker_enabled ? 'info' : ''),
        h('span', { class: 'small muted' }, `${st.radios} radio${st.radios === 1 ? '' : 's'} monitored · auto-checked every 4 s`)),
      recs.length ? h('div', { class: 'rd-recs' }, h('b', {}, 'Recommended actions'), ...recs.map(r => h('div', {}, '• ', r))) : ''
    );
  },

  // ---------- drag to reorder (pointer + keyboard) ----------
  grip(card) {
    const g = h('button', { class: 'grip', type: 'button', title: 'Drag to reorder (or focus and use the arrow keys)', 'aria-label': 'Reorder this radio: drag, or use arrow keys' },
      h('i'), h('i'), h('i'));
    const host = () => $('rd-devices');
    const commit = () => saveOrder([...host().querySelectorAll('.dev-card')].map(e => e.dataset.key).concat(loadOrder().filter(k => !host().querySelector(`[data-key="${CSS.escape(k)}"]`))));
    g.addEventListener('keydown', (e) => {
      const prev = card.previousElementSibling, next = card.nextElementSibling;
      if ((e.key === 'ArrowUp' || e.key === 'ArrowLeft') && prev) { host().insertBefore(card, prev); commit(); g.focus(); e.preventDefault(); }
      if ((e.key === 'ArrowDown' || e.key === 'ArrowRight') && next) { host().insertBefore(next, card); commit(); g.focus(); e.preventDefault(); }
    });
    g.addEventListener('pointerdown', (e) => {
      e.preventDefault(); try { g.setPointerCapture(e.pointerId); } catch { }
      card.classList.add('dragging');
      const move = (ev) => {
        const over = document.elementFromPoint(ev.clientX, ev.clientY)?.closest('.dev-card');
        if (!over || over === card || over.parentNode !== host()) return;
        const r = over.getBoundingClientRect();
        const before = r.width < host().clientWidth * 0.75 && Math.abs(ev.clientY - (r.top + r.height / 2)) < r.height / 2 ? ev.clientX < r.left + r.width / 2 : ev.clientY < r.top + r.height / 2;
        host().insertBefore(card, before ? over : over.nextElementSibling);
      };
      const up = () => { card.classList.remove('dragging'); g.removeEventListener('pointermove', move); g.removeEventListener('pointerup', up); g.removeEventListener('pointercancel', up); commit(); };
      g.addEventListener('pointermove', move); g.addEventListener('pointerup', up); g.addEventListener('pointercancel', up);
    });
    return g;
  },

  // ---------- RTL dongle card ----------
  assignFor(id) { return Array.isArray(this.assignSrc.data) ? this.assignSrc.data.find(a => a.device === id) : null; },
  rtlCard(d) {
    const el = h('section', { class: 'card dev-card radio', 'data-key': 'rtl:' + d.id },
      h('div', { class: 'rc-head' },
        h('div', { class: 'rc-orb' }, h('i'), h('b')),
        h('div', { class: 'rc-title' }, h('div', { class: 'rc-name' }), h('div', { class: 'small muted rc-dev' })),
        h('div', { class: 'hw-slot' }), h('div', { class: 'rc-health' }), h('div', { class: 'rc-chip' })),
      h('div', { class: 'rc-reason' }),
      h('div', { class: 'rc-readouts' }),
      h('div', { class: 'rc-mini' }),
      h('div', { class: 'rc-stats' }),
      h('div', { class: 'rc-diag' }),
      h('div', { class: 'rc-err', hidden: true }),
      h('div', { class: 'rc-phase', hidden: true }, h('span', { class: 'ph a' }, '1090'), h('span', { class: 'ph b' }, '978'), h('span', { class: 'small muted ph-note' })),
      h('div', { class: 'row gap' }, h('button', { class: 'btn', type: 'button', onclick: () => { AUDIO.setOpen(true); AUDIO.start(d.id); } }, 'Listen live')),
      h('div', { class: 'rc-formslot' }));
    el.querySelector('.rc-head').prepend(this.grip(el));
    return el;
  },
  rtlUpdate(el, d) {
    const a = this.assignFor(d.id) || d.assign, w = d.worker || {}, t = d.task;
    el.style.setProperty('--c', dutyColor(d.duty));
    el.querySelector('.rc-orb').classList.toggle('busy', !['idle', 'off', 'yielding'].includes(d.duty));
    el.querySelector('.rc-orb b').textContent = d.index ?? '?';
    el.querySelector('.rc-name').textContent = a?.label || d.name || d.id;
    if (typeof hwSlot === 'function') hwSlot(el.querySelector('.hw-slot'), hwMatchRtl(d), 'rtl:' + d.id); // picture of the dongle (hardware.js)
    el.querySelector('.rc-dev').textContent = [`#${d.index}`, `serial ${d.serial || '—'}`, d.manufacturer || d.maker, d.product || d.name, d.usb || d.path || d.bus ? 'USB ' + (d.usb || d.path || d.bus) : ''].filter(Boolean).join(' · ');
    el.querySelector('.rc-chip').replaceChildren(dutyChip(d.duty));
    const since = d.duty_since && !isZero(d.duty_since) ? d.duty_since : null;
    el.querySelector('.rc-reason').replaceChildren(d.reason || '', since ? h('span', { class: 'muted' }, ` · since ${fmtTime(since)} (`, h('span', { 'data-since': since }, ago(since).replace(' ago', '')), ')') : '');
    const ro = [];
    if (t) {
      if (t.kind !== 'uat') ro.push(['ADS-B', `${(t.adsb_msgs_s ?? 0).toFixed(1)}`, 'msg/s'], ['Aircraft', t.aircraft ?? 0, '']);
      if (t.adsb) {
        ro.push(['Gain', t.adsb.gain_db.toFixed(1), 'dB'], ['Signal', t.adsb.signal_dbfs.toFixed(1), 'dBFS'],
          ['Noise', t.adsb.noise_dbfs.toFixed(1), 'dBFS'], ['Strong', t.adsb.strong_pct.toFixed(1), '%'],
          ['Range', t.adsb.max_range_km.toFixed(0), 'km'], ['Drops', t.adsb.samples_dropped ?? 0, '']);
      }
      if (t.kind !== 'adsb') ro.push(['UAT', `${(t.uat_msgs_s ?? 0).toFixed(1)}`, 'msg/s']);
      if (t.uat_uplink_s) ro.push(['Ground stn', t.uat_uplink_s.toFixed(1), 'msg/s']);
      if (t.usable_pct != null) ro.push(['Usable', Math.round(t.usable_pct), '%']);
      if (t.switch_ms != null) ro.push(['Switch', (+t.switch_ms).toFixed(1), 'ms']);
    } else if (d.duty === 'sensors') {
      // the sensor store knows what this dongle decoded; refresh it at most every 30 s
      if (!this.snAt || Date.now() - this.snAt > 30000) { this.snAt = Date.now(); loadSensors(); }
      const hour = Date.now() - 36e5, rs = SN.rounds.filter(r => r.device === d.id && new Date(r.end) > hour);
      ro.push(['Rounds 1 h', rs.length, ''], ['Decodes 1 h', rs.reduce((x, r) => x + r.kept, 0), ''],
        ['Heard', SN.list.filter(s => s.heard_by?.[d.id]).length, 'devices']);
    } else {
      if (w.freq_hz) ro.push(['Tuned', (w.freq_hz / 1e6).toFixed(3), 'MHz']);
      if (w.hops_per_s) ro.push(['Hops', w.hops_per_s.toFixed(1), '/s']);
      if (w.state) ro.push(['State', w.state, '']);
    }
    el.querySelector('.rc-readouts').replaceChildren(...ro.map(([k, v, u]) => h('div', { class: 'rr' }, h('div', { class: 'k' }, k), h('div', { class: 'v' }, String(v), u ? h('span', {}, ' ' + u) : ''))));
    el.querySelector('.rc-stats').replaceChildren(kv([
      ['Owner', d.owner ? `${d.owner} (priority ${d.priority})` : 'nobody'],
      ['Reserved', !isZero(d.reserved_until) ? `${d.reserved_for} until ${fmtTime(d.reserved_until)}` : null],
      ['Channel', w.channel ? `${w.channel.name || ''} ${w.channel.mode || ''}` : null],
    ]));
    this.renderCardDiag(el, d.id);
    // last error, remembered with the time it first appeared
    const errMsg = w.error || t?.error;
    if (errMsg && this.errs[d.id]?.msg !== errMsg) this.errs[d.id] = { msg: errMsg, at: Date.now() };
    const er = this.errs[d.id], eb = el.querySelector('.rc-err');
    eb.hidden = !er;
    if (er) eb.replaceChildren(h('b', {}, errMsg ? 'Error ' : 'Last error '), `${fmtTime(er.at)}: ${er.msg}`);
    const ph = el.querySelector('.rc-phase'), hop = t?.hop_hz || 0;
    ph.hidden = !(d.duty === 'adsb+uat' && hop);
    if (!ph.hidden) { ph.style.setProperty('--period', (1 / hop).toFixed(3) + 's'); ph.querySelector('.ph-note').textContent = `${hop} switches per band per second`; }
    this.miniTimeline(el.querySelector('.rc-mini'), d);
    const slot = el.querySelector('.rc-formslot');
    if (!slot.firstChild || slot.dataset.ready !== String(!!this.assignSrc.data)) { slot.dataset.ready = String(!!this.assignSrc.data); slot.replaceChildren(this.form(d)); }
  },
  renderCardDiag(el, id) {
    const rd = this.diagFor(id);
    const hb = el.querySelector('.rc-health'), box = el.querySelector('.rc-diag');
    if (!rd) { if (hb) hb.replaceChildren(); if (box) box.replaceChildren(); return; }
    if (hb) {
      const hcls = rd.health === 'ok' ? 'ok' : rd.health === 'warn' ? 'warn' : 'bad';
      const htxt = rd.health === 'ok' ? `RF OK ${rd.score}` : rd.health === 'warn' ? `WARN ${rd.score}` : `ISSUE ${rd.score}`;
      hb.replaceChildren(pill(htxt, hcls));
    }
    if (!box) return;
    const chks = rd.checks || [];
    const wasOpen = !!box.querySelector('details[open]');
    const dsp = rd.dsp || {}, iqc = dsp.iq_corr || {}, nb = dsp.noise_blanker || {}, spurs = dsp.spurs || [];
    box.replaceChildren(
      h('div', { class: 'rc-checks' }, ...chks.map(c => h('div', { class: `rc-chk s-${c.status}`, title: c.detail + (c.action ? '\nAction: ' + c.action : '') },
        h('div', { class: 'rc-chk-top' }, h('span', {}, c.name), pill(c.status, c.status === 'info' ? 'info' : c.status)),
        h('div', { class: 'rc-chk-v' }, c.value || '—')))),
      h('details', { class: 'rc-diag-more', open: wasOpen ? true : null },
        h('summary', {}, `Full RF & antenna diagnostics (${chks.length} checks${spurs.length ? `, ${spurs.length} spur${spurs.length > 1 ? 's' : ''}` : ''})`),
        h('div', { class: 'rc-diag-rows' },
          ...chks.map(c => h('div', {}, h('b', {}, c.name, ': '), c.detail, c.action ? h('div', { class: 'rc-diag-act' }, 'Action: ', c.action) : '')),
          iqc.blocks > 0 ? h('div', { class: 'small muted' }, `IQ filter: ${iqc.active ? 'DC + orthogonalized' : 'DC cancel'} · DC=(${iqc.dc_i.toFixed(4)}, ${iqc.dc_q.toFixed(4)}) · gain ${iqc.gain_imb_db.toFixed(2)} dB · phase ${iqc.phase_imb_deg.toFixed(2)}° · raw IRR ${iqc.est_image_rej_before_db.toFixed(1)} dB`) : '',
          nb.samples > 0 ? h('div', { class: 'small muted' }, `Impulse blanker: ${nb.impulses} spikes cleaned across ${Math.round(nb.samples / 1000)}k channel samples (${nb.rate_pct.toFixed(3)}%)`) : '',
          spurs.length ? h('table', { class: 'tbl' },
            h('thead', {}, h('tr', {}, h('th', {}, 'Spur MHz'), h('th', {}, 'Excess'), h('th', {}, 'Duty'), h('th', {}, 'Width'))),
            h('tbody', {}, ...spurs.map(sp => h('tr', {},
              h('td', { class: 'mono' }, (sp.freq_hz / 1e6).toFixed(4)),
              h('td', { class: 'mono' }, `+${sp.excess_db.toFixed(1)} dB`),
              h('td', { class: 'mono' }, `${sp.duty_pct.toFixed(0)}%`),
              h('td', { class: 'mono' }, `${Math.round(sp.width_hz)} Hz`))))) : ''
        ))
    );
  },
  miniTimeline(host, d) {
    const now = Date.now(), t0 = now - 3 * 3600e3;
    const segs = Array.isArray(this.tlSrc.data) ? this.tlSrc.data.filter(s => s.device === d.id).map(s => ({ duty: s.duty, reason: s.reason, start: +new Date(s.start), end: s.end ? +new Date(s.end) : now }))
      : (LIVE.hist[d.id] || []).map(s => ({ ...s, end: s.end || now }));
    const x = (t) => Math.max(0, Math.min(100, (t - t0) / (now - t0) * 100));
    host.replaceChildren(h('div', { class: 'mini-tl' }, ...segs.filter(s => s.end > t0).map(s => h('i', { title: `${dutyName(s.duty)} · ${fmtTime(s.start)}–${fmtTime(s.end)}`, style: `left:${x(s.start)}%;width:${Math.max(0.3, x(s.end) - x(s.start))}%;background:${dutyColor(s.duty)}` }))),
      h('div', { class: 'mini-ax' }, h('span', {}, fmtTime(t0)), h('span', {}, 'last 3 h'), h('span', {}, fmtTime(now))));
  },
  form(d) {
    const a = this.assignFor(d.id) || {};
    const box = h('details', { class: 'rc-form', open: this.openForm === d.id ? true : null, ontoggle: (e) => { if (e.target.open) this.openForm = d.id; } });
    box.append(h('summary', {}, 'Tasks for this radio'));
    if (!this.assignSrc.data) { box.append(h('p', { class: 'small muted' }, this.assignSrc.err ? 'Task assignment unavailable: ' + this.assignSrc.err : 'Loading…')); return box; }
    const idle = h('div', { class: 'idle-opts' }, ...Object.entries(IDLE_TASKS).map(([k, [name, desc]]) => h('label', { class: 'idle-opt' },
      h('input', { type: 'radio', name: 'idle-' + d.id, value: k, checked: (a.idle || 'duty') === k }),
      h('div', {}, h('b', {}, name), h('div', { class: 'small muted' }, desc)))));
    const gainAuto = a.gain_db == null;
    box.append(h('form', { class: 'rc-fields', onsubmit: async (ev) => {
      ev.preventDefault();
      const fd = new FormData(ev.target);
      const body = { ...a, device: d.id, label: fd.get('label').trim(), passes: fd.get('passes') === 'on', interactive: fd.get('interactive') === 'on',
        idle: fd.get('idle-' + d.id) || 'duty', ppm: Number(fd.get('ppm')) || 0, gain_db: fd.get('gauto') === 'on' ? null : Number(fd.get('gain')), hop_hz: Number(fd.get('hop')) || 10,
        locked: fd.get('locked') === 'on', deny: fd.getAll('deny'), voice: fd.getAll('voice') };
      const msg = ev.target.querySelector('.rc-msg');
      msg.textContent = 'Saving…';
      try {
        const saved = await api('api/sdr/assign/' + encodeURIComponent(d.id), { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) });
        const i = this.assignSrc.data.findIndex(x => x.device === d.id);
        if (i >= 0) this.assignSrc.data[i] = saved; else this.assignSrc.data.push(saved);
        msg.textContent = 'Saved. The radio switches at its next idle moment.';
      } catch (e) { msg.textContent = 'Not saved: ' + e.message; }
    } },
      h('label', { class: 'fl' }, 'Label', h('input', { name: 'label', value: a.label || '', placeholder: 'e.g. ISS whip, 1090 roof' })),
      h('div', { class: 'toggles' },
        h('label', { class: 'tog' }, h('input', { type: 'checkbox', name: 'passes', checked: a.passes ?? true }), h('span', {}, 'Satellite passes'), h('small', { class: 'muted' }, 'the pass recorder may take it')),
        h('label', { class: 'tog' }, h('input', { type: 'checkbox', name: 'interactive', checked: a.interactive ?? true, onchange: (e) => { if (e.target.checked) e.target.form.locked.checked = false; } }), h('span', {}, 'Scanner & live spectrum'), h('small', { class: 'muted' }, 'locks and waterfalls may take it')),
        h('label', { class: 'tog' }, h('input', { type: 'checkbox', name: 'locked', checked: !!a.locked, onchange: (e) => { if (e.target.checked) e.target.form.interactive.checked = false; } }), h('span', {}, 'Locked to its task'), h('small', { class: 'muted' }, 'no tests, live spectrum or scanner; passes only if ticked above'))),
      h('div', { class: 'fl' }, 'When nothing else needs it', idle),
      h('div', { class: 'fl' }, 'Voice watch covers', h('div', { class: 'rc-chips' }, ...RADIO_VOICE.map(([k, l]) => h('label', { class: 'rc-chip-opt' },
        h('input', { type: 'checkbox', name: 'voice', value: k, checked: (a.voice?.length ? a.voice : ['frs', 'gmrs', 'repeaters']).includes(k) }), l))),
        h('small', { class: 'muted' }, 'Only used when the task above is Voice watch. Repeaters are the ones the terrain model says you can hear.')),
      h('div', { class: 'fl' }, 'Never tune', h('div', { class: 'rc-chips' }, ...RADIO_DENY.map(([k, l]) => h('label', { class: 'rc-chip-opt deny' },
        h('input', { type: 'checkbox', name: 'deny', value: k, checked: (a.deny || []).includes(k) }), l))),
        h('small', { class: 'muted' }, 'Nothing on this radio will tune these: its task, tests or the spectrum. Saving refuses settings that contradict its task.')),
      h('div', { class: 'grid3' },
        h('label', { class: 'fl' }, 'PPM correction', h('input', { name: 'ppm', type: 'number', step: 1, value: a.ppm ?? 0 })),
        h('label', { class: 'fl' }, 'Gain (dB)', h('div', { class: 'row gap' }, h('input', { name: 'gain', type: 'number', step: 0.1, min: 0, max: 50, value: a.gain_db ?? 40, disabled: gainAuto }),
          h('label', { class: 'small' }, h('input', { type: 'checkbox', name: 'gauto', checked: gainAuto, onchange: (e) => { e.target.form.gain.disabled = e.target.checked; } }), ' auto'))),
        h('label', { class: 'fl' }, 'Hop rate (Hz)', h('input', { name: 'hop', type: 'range', min: 1, max: 25, step: 1, value: a.hop_hz ?? 10, oninput: (e) => { e.target.nextSibling.textContent = e.target.value + ' Hz'; } }), h('span', { class: 'small muted' }, (a.hop_hz ?? 10) + ' Hz'))),
      h('div', { class: 'row gap' }, h('button', { class: 'btn primary', type: 'submit' }, 'Save'), h('span', { class: 'small muted rc-msg' }))));
    return box;
  },

  // ---------- LoRa board card ----------
  loraCard() {
    const el = h('section', { class: 'card dev-card radio', 'data-key': 'lora:' + (this.lora.data?.node || 'heltec') },
      h('div', { class: 'rc-head' }, h('div', { class: 'rc-orb' }, h('i'), h('b', {}, 'L')),
        h('div', { class: 'rc-title' }, h('div', { class: 'rc-name' }), h('div', { class: 'small muted rc-dev' })), h('div', { class: 'hw-slot' }), h('div', { class: 'rc-chip' })),
      h('div', { class: 'lc-link' }), h('div', { class: 'lc-ctl' }), h('div', { class: 'lc-relay' }), h('div', { class: 'lc-ble' }), h('div', { class: 'lc-presets' }), h('div', { class: 'lc-last' }),
      h('details', { class: 'rc-form lc-fw' }, h('summary', {}, 'Firmware and Wi-Fi'), h('div', { class: 'lc-fwbody' })));
    el.querySelector('.rc-head').prepend(this.grip(el));
    this.loraEl = el;
    this.fwForm(el.querySelector('.lc-fwbody'));
    return el;
  },
  paintLora() {
    const el = this.loraEl; if (!el || !el.isConnected) return;
    const s = this.lora.data, b = s?.board || {}, on = !!s?.connected;
    el.style.setProperty('--c', on ? '#4cc38a' : '#6d6963');
    el.querySelector('.rc-orb').classList.toggle('busy', on);
    el.querySelector('.rc-name').textContent = 'LoRa ' + (s?.node || '');
    if (typeof hwSlot === 'function') hwSlot(el.querySelector('.hw-slot'), { id: 'heltec-v3' }, 'lora:' + (s?.node || 'heltec')); // board picture (hardware.js)
    el.querySelector('.rc-dev').textContent = s ? [b.board, b.radio, b.fw && `${b.fw} ${b.ver || ''}`, b.node && 'node ' + b.node, 'receive and relay'].filter(Boolean).join(' · ') : '';
    el.querySelector('.rc-chip').replaceChildren(pill(!s ? 'unknown' : on ? 'linked' : 'no link', !s ? '' : on ? 'ok' : 'bad'));
    const st = this.lora.state(), ll = s?.last_line, llTime = ll && !isNaN(Date.parse(ll)) ? ll : null;
    el.querySelector('.lc-link').replaceChildren(kv([
      ['Bridge', h('span', { class: 'pill ' + st.cls }, st.text)],
      ['Board', s ? (on ? 'connected over USB serial' : 'not connected') : 'unknown'],
      ['Last line', llTime ? h('span', {}, h('span', { 'data-since': llTime }, ago(llTime).replace(' ago', '')), ' ago') : ll ? String(ll).slice(0, 120) : '—'],
      ['MQTT', s?.mqtt != null ? (s.mqtt === true || s.mqtt?.connected ? 'publishing' : String(s.mqtt?.error || 'not connected')) : '—'],
      ['Uptime', b.uptime_s != null ? `${Math.floor(b.uptime_s / 3600)} h ${Math.floor(b.uptime_s % 3600 / 60)} min` : null],
    ]));
    if (!s) { for (const c of ['.lc-ctl', '.lc-relay', '.lc-presets', '.lc-last']) el.querySelector(c).replaceChildren(); return; }
    const rl = b.relay;
    el.querySelector('.lc-ctl').replaceChildren(h('div', { class: 'row between' }, loraModeSeg(s.mode),
      h('div', { class: 'seg', title: 'Mesh relay' }, h('button', { class: rl?.on ? 'on' : '', onclick: () => loraCmd('relay on') }, 'Relay on'), h('button', { class: rl && !rl.on ? 'on' : '', onclick: () => loraCmd('relay off') }, 'Relay off'))));
    el.querySelector('.lc-relay').replaceChildren(rl ? h('div', { class: 'rc-readouts' }, ...[['Relayed', rl.relayed], ['Canceled', rl.canceled], ['Dupes', rl.dupes], ['Dropped', rl.dropped], ['Pending', rl.pending == null ? '—' : rl.pending ? 'yes' : 'no'],
      ...(s.relays != null ? [['Relays seen', Array.isArray(s.relays) ? s.relays.length : typeof s.relays === 'object' ? Object.keys(s.relays).length : s.relays]] : [])].map(([k, v]) => h('div', { class: 'rr' }, h('div', { class: 'k' }, k), h('div', { class: 'v' }, v ?? '—'))))
      : h('p', { class: 'small muted' }, 'This firmware reports no relay counters.'));
    const bt = b.ble;
    el.querySelector('.lc-ble').replaceChildren(h('div', { class: 'lc-sub' }, 'Bluetooth'), bt ? h('div', {},
      h('div', { class: 'rc-readouts' }, ...[['State', bt.on ? 'on' : 'off'], ['Peers in range', bt.peers ?? 0], ['Packets from peers', bt.peer_packets ?? 0], ['Client', bt.connected ? 'connected' : 'none']]
        .map(([k, v]) => h('div', { class: 'rr' }, h('div', { class: 'k' }, k), h('div', { class: 'v' }, String(v))))),
      h('p', { class: 'small muted' }, bt.connected ? 'BT link connected: a phone or another node is attached over the Nordic UART service.' : 'Other SpectraNode boards in Bluetooth range share packets they hear; a phone can attach over the Nordic UART service.'))
      : h('p', { class: 'small muted' }, 'This firmware reports no Bluetooth state.'));
    el.querySelector('.lc-presets').replaceChildren(presetTable(s));
    const p = this.pktSrc.data?.[0];
    el.querySelector('.lc-last').replaceChildren(h('div', { class: 'small' }, h('b', {}, 'Last packet '), p ? `${fmtTimeS(p.time)} · ${p.preset || ''} · ${p.rssi} dBm / ${p.snr} dB · ${pktSummary(p)}` : 'none yet'));
    this.paintOta();
  },
  fwForm(host) {
    host.replaceChildren(
      h('div', { class: 'lc-ota' }),
      h('div', { class: 'lc-sub' }, 'Wi-Fi networks'),
      h('div', { class: 'lc-nets' }),
      h('form', { class: 'svform', onsubmit: async (e) => {
        e.preventDefault();
        const f = e.target, msg = f.querySelector('.rc-msg');
        msg.textContent = 'Saving…';
        try { await api('api/lora/wifi', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ ssid: f.ssid.value.trim(), password: f.password.value }) }); msg.textContent = 'Saved on the board.'; f.ssid.value = ''; }
        catch (err) { msg.textContent = 'Not saved: ' + err.message; }
        f.password.value = ''; // never kept in the page
        this.loadNets();
      } },
        h('label', {}, 'SSID', h('input', { name: 'ssid', autocomplete: 'off', required: true, maxlength: 32 })),
        h('label', {}, 'Password', h('input', { name: 'password', type: 'password', autocomplete: 'new-password', maxlength: 63 })),
        h('button', { class: 'btn' }, 'Add network'), h('span', { class: 'small muted rc-msg' })),
      h('p', { class: 'small muted' }, 'Up to 5 networks. Saving an SSID that is already listed replaces its password. For an update the board joins the strongest one in range.'),
      h('div', { class: 'row gap', style: 'margin-top:10px' },
        h('button', { class: 'btn primary', type: 'button', onclick: async () => {
          if (!confirm('Update the LoRa board firmware over Wi-Fi? It downloads heltec-v3.bin from the bridge and reboots.')) return;
          this.ota = { state: 'requested', pct: 0, at: Date.now() }; this.paintOta();
          try { await api('api/lora/ota', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: '{}' }); }
          catch (err) { this.ota = { state: 'error', error: err.message, at: Date.now() }; }
          this.paintOta();
        } }, 'Update firmware (OTA)'),
        h('span', { class: 'small muted' }, 'The board needs a saved Wi-Fi network first.')));
    this.loadNets();
  },
  async loadNets() {
    const el = this.loraEl?.querySelector('.lc-nets'); if (!el) return;
    let d;
    try { d = await api('api/lora/wifi'); } catch (e) { el.replaceChildren(h('p', { class: 'small', style: 'color:var(--bad)' }, 'Couldn’t read the saved networks: ' + e.message)); return; }
    const list = d.networks || [];
    el.replaceChildren(list.length ? h('table', { class: 'tbl' }, h('tbody', {}, ...list.map(ssid => h('tr', {}, h('td', { class: 'mono' }, ssid),
      h('td', { style: 'text-align:right' }, h('button', { class: 'btn', type: 'button', onclick: async () => {
        if (!confirm(`Remove ${ssid} from the board?`)) return;
        try { await api('api/lora/wifi/' + encodeURIComponent(ssid), { method: 'DELETE' }); } catch (e) { alert('Not removed: ' + e.message); }
        this.loadNets();
      } }, 'Remove'))))))
      : h('p', { class: 'small muted' }, 'No networks saved.'), h('div', { class: 'small muted' }, `${list.length} of ${d.max ?? 5} saved`));
  },
  paintOta() {
    const el = this.loraEl?.querySelector('.lc-ota'); if (!el) return;
    const o = this.lora.data?.ota && (!this.ota || Date.parse(this.lora.data.ota.time || 0) > this.ota.at) ? this.lora.data.ota : this.ota;
    const ver = this.lora.data?.board?.ver;
    if (!o) { el.replaceChildren(h('div', { class: 'small' }, `Firmware ${this.lora.data?.board?.fw || ''} ${ver || 'unknown'}`)); return; }
    const pct = Math.max(0, Math.min(100, o.pct ?? 0));
    el.replaceChildren(h('div', { class: 'small' }, `Firmware ${ver || 'unknown'} · update ${o.state}${o.error ? ': ' + o.error : ''}${o.state === 'done' || o.state === 'rebooting' ? ' · waiting for the board to come back' : ''}`),
      h('div', { class: 'lr-bar' }, h('i', { style: `width:${pct}%` })));
  },

  // ---------- duty timeline (all dongles) ----------
  drawGantt() {
    const host = $('rd-gantt'); if (!host) return;
    const now = Date.now(), H = this.hours * 3600e3, t0 = now - H, t1 = now + Math.min(H / 2, 6 * 3600e3);
    const xs = (t) => Math.max(0, Math.min(100, (t - t0) / (t1 - t0) * 100));
    const ds = this.sdr.data?.dongles || [], server = Array.isArray(this.tlSrc.data);
    const rows = ds.map(d => ({ name: `${d.assign?.label || d.name || d.id}`, segs: server ? this.tlSrc.data.filter(s => s.device === d.id).map(s => ({ duty: s.duty, reason: s.reason, start: +new Date(s.start), end: s.end ? +new Date(s.end) : now }))
      : (LIVE.hist[d.id] || []).map(s => ({ ...s, end: s.end || now })) }));
    const gw = (this.sdr.data?.guard_windows || []).map(w => ({ duty: w.reason === 'blackout' ? 'off' : 'pass', reason: w.reason, start: +new Date(w.start), end: +new Date(w.end) }));
    if (gw.length) rows.push({ name: 'Pass reservations', segs: gw, future: true });
    const ticks = [], step = (t1 - t0) > 12 * 3600e3 ? 3 * 3600e3 : 3600e3;
    for (let t = Math.ceil(t0 / step) * step; t < t1; t += step) ticks.push(h('span', { style: `left:${xs(t)}%` }, fmtTime(t)));
    host.replaceChildren(h('div', { class: 'tl-inner' }, h('div', { class: 'tl-axis' }, ...ticks),
      h('div', { style: 'position:relative' }, h('div', { style: 'position:absolute;inset:0 0 0 150px' }, h('div', { class: 'tl-now', style: `left:${xs(now)}%` })),
        ...rows.map(r => h('div', { class: 'tl-row' }, h('div', { class: 'tl-name' }, r.name),
          h('div', { class: 'tl-track' }, ...r.segs.filter(s => s.end > t0 && s.start < t1).map(s => h('div', {
            class: 'tl-bar gantt' + (r.future ? ' res' : ''), title: `${dutyName(s.duty)} · ${s.reason || ''}\n${fmtTime(s.start)} – ${fmtTime(s.end)}`,
            style: `left:${xs(s.start)}%;width:${Math.max(0.15, xs(s.end) - xs(s.start))}%;--c:${dutyColor(s.duty)}` }))))))));
    $('rd-gantt-note').textContent = server ? `From the scanner’s duty log, last ${this.hours} h, and upcoming pass reservations.` : `Duty log unavailable${this.tlSrc.err ? ' (' + this.tlSrc.err + ')' : ''}: showing what this page has seen since it opened, plus pass reservations.`;
    const used = new Set(rows.flatMap(r => r.segs.map(s => s.duty)));
    $('rd-legend').replaceChildren(...[...used].map(d => h('span', {}, h('i', { style: `background:${dutyColor(d)}` }), dutyName(d))));
  },
});
