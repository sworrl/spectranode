'use strict';
// USB recovery on the Radios cards: what the scanner's recovery ladder has
// done for each dongle (api/sdr/usb), buttons to run a step by hand, and a
// card for any named radio that dropped off USB. Steps that need the host
// (re-attach, port power) go through spectranode-usbctl on the Proxmox host.
// The hub here can't cut port power, so the page says when a replug is
// still the only fix. Buttons are off while a satellite pass is recording
// on that radio or due within 10 minutes (the scanner refuses then too).

const USBR = { data: null, at: 0, err: null, busy: {}, result: {}, timer: null };

const USB_STATE = {
  ok: ['ok', 'USB ok'], missing: ['bad', 'missing'], recovering: ['warn', 'recovering'], eeprom: ['warn', 'EEPROM not loaded'],
  failing: ['warn', 'stalling'], needs_replug: ['bad', 'needs a replug'],
};
const USB_ACTION = {
  reset: 'Reset USB', eeprom: 'Re-read EEPROM', reauthorize: 'Re-authorize', rebind: 'Rebind',
  'host-reattach': 'Re-attach to VM', 'host-reset': 'Host reset', 'host-reauthorize': 'Host re-authorize', 'host-port-cycle': 'Power-cycle port',
  revive: 'Try to bring it back', back: 'Came back', 'host-sees-it': 'Host sees it again',
};

async function usbPoll() {
  try { USBR.data = await api('api/sdr/usb'); USBR.at = Date.now(); USBR.err = null; }
  catch (e) { USBR.err = e.message.replace(/^\d+ /, ''); }
  const v = VIEWS.radios;
  if (v?.on) { usbMissing(); for (const el of document.querySelectorAll('#rd-devices .dev-card[data-key^="rtl:"]')) usbBlock(el, el.dataset.key.slice(4)); }
}
function usbSchedule() {
  clearTimeout(USBR.timer);
  const fast = Object.keys(USBR.busy).length || (USBR.data?.dongles || []).some(r => r.busy || r.state === 'recovering');
  USBR.timer = setTimeout(async () => { if (VIEWS.radios?.on && !document.hidden) await usbPoll(); usbSchedule(); }, fast ? 2000 : 6000);
}

const usbRec = (id) => (USBR.data?.dongles || []).find(r => r.id === id);
const usbHost = (port) => (USBR.data?.host?.ports || []).find(p => p.port === port);
const usbLabel = (id) => (VIEWS.radios?.assignFor?.(id)?.label) || usbRec(id)?.label || id;

// why the buttons for a radio are off right now ('' = they're on)
function usbBlockedWhy(id, d) {
  const r = usbRec(id);
  if (d?.duty === 'pass') return 'A satellite pass is recording on this radio.';
  if (r?.blocked) return `Not now: ${r.blocked}.`;
  if (r?.busy) return `Running ${USB_ACTION[r.busy] || r.busy}.`;
  if (USBR.busy[id]) return `Running ${USB_ACTION[USBR.busy[id]] || USBR.busy[id]}.`;
  return '';
}

async function usbRun(id, action, ask) {
  if (ask && !confirm(ask)) return;
  USBR.busy[id] = action; USBR.result[id] = { action, state: 'run', at: Date.now() };
  usbRepaint(id); usbSchedule();
  try {
    const st = await api(`api/sdr/usb/${encodeURIComponent(id)}/${action}`, { method: 'POST' });
    USBR.result[id] = { action, state: st.ok ? 'ok' : st.skipped ? 'skip' : 'bad', detail: st.detail || '', at: Date.now() };
  } catch (e) {
    let msg = e.message.replace(/^\d+ /, '');
    try { msg = JSON.parse(msg).error || msg; } catch { }
    USBR.result[id] = { action, state: 'bad', detail: msg, at: Date.now() };
  }
  delete USBR.busy[id];
  await usbPoll();
  usbRepaint(id); usbSchedule();
}
function usbRepaint(id) {
  const el = document.querySelector(`#rd-devices [data-key="${CSS.escape('rtl:' + id)}"]`);
  if (el) usbBlock(el, id);
  usbMissing();
}

// the buttons and the last result for one radio
function usbButtons(id, d, { missing = false } = {}) {
  const r = usbRec(id), hp = r?.host_port ? usbHost(r.host_port) : null, hostOn = !!USBR.data?.host?.configured;
  const why = usbBlockedWhy(id, d), named = /[A-Za-z]/.test(id);
  const sib = (hp?.siblings || []).map(p => { const o = (USBR.data?.dongles || []).find(x => x.host_port === p); return o ? `${o.id} (${p})` : p; });
  const sibNote = sib.length ? ` Shares a hub with ${sib.join(', ')}, which may drop for a moment too.` : '';
  const btn = (action, label, title, ask, off) => h('button', { class: 'btn', type: 'button', title, disabled: !!(why || off), onclick: () => usbRun(id, action, ask) },
    USBR.busy[id] === action ? 'Working…' : label);
  const noHost = !hostOn ? 'The host USB service isn’t set up (USBCTL_URL).' : !r?.host_port ? 'The host port for this radio isn’t known yet.' : '';
  const name = usbLabel(id);
  const row = [];
  if (missing) {
    row.push(h('button', { class: 'btn primary', type: 'button', disabled: !!why, title: 'Run the recovery steps again: re-attach, host reset, re-authorize, port cycle',
      onclick: () => usbRun(id, 'revive') }, USBR.busy[id] === 'revive' ? 'Working…' : 'Try to bring it back'));
    if (r?.state === 'eeprom' || r?.rom_port) row.push(btn('eeprom', 'Re-read EEPROM', 'Reset the device that came up with ROM defaults so it reads its EEPROM again', `Reset the RTL2832U on VM port ${r?.rom_port || '?'} so it re-reads its EEPROM?`));
  } else {
    row.push(btn('reset', 'Reset USB', 'USB reset in the VM. Its task stops for a few seconds and starts again.', `Reset ${name}'s USB? Its task stops for a few seconds.`));
    row.push(btn('eeprom', 'Re-read EEPROM', 'Same USB reset, for a radio that came up as RTL2832U with serial 77771111153705700 (ROM defaults)', `Reset ${name} so it re-reads its EEPROM? Its task stops for a few seconds.`));
  }
  if (named) {
    row.push(btn('host-reattach', 'Re-attach to VM', (noHost || 'Remove the passthrough from the running VM and add it back.') + sibNote,
      `Re-attach ${name} (host port ${r?.host_port}) to the VM? It drops off for a few seconds.${sibNote}`, noHost));
    row.push(btn('host-port-cycle', 'Power-cycle port', (noHost || (hp?.power_switching ? 'Cut power to the port and turn it back on.' : 'This hub can’t cut power, so this only drops the port link and brings it back.')) + sibNote,
      `Cycle host port ${r?.host_port} for ${name}?${hp?.power_switching ? '' : ' This hub can’t cut power, so it only drops the link.'}${sibNote}`, noHost));
  }
  const res = USBR.result[id];
  return h('div', { class: 'usb-acts' },
    h('div', { class: 'row gap wrap' }, ...row),
    why ? h('div', { class: 'small muted' }, why) : '',
    sib.length && !why ? h('div', { class: 'small muted' }, `Host port ${r.host_port} shares a hub with ${sib.join(', ')}. Host actions here can make those drop for a moment.`) : '',
    res ? h('div', { class: 'small usb-res ' + res.state }, h('b', {}, `${USB_ACTION[res.action] || res.action}: `),
      res.state === 'run' ? 'working… (re-attach and port cycle take up to a minute)' : res.state === 'ok' ? 'done. ' + res.detail : res.state === 'skip' ? 'skipped. ' + res.detail : 'didn’t work. ' + res.detail) : '');
}

function usbSteps(r, open) {
  const steps = (r?.steps || []).slice(-8).reverse();
  if (!steps.length) return '';
  return h('details', { class: 'usb-steps', open: open ? true : null }, h('summary', {}, `Recovery log (${r.attempts || 0} attempts)`),
    h('table', { class: 'tbl small' }, h('tbody', {}, ...steps.map(s => h('tr', {},
      h('td', { class: 'mono' }, fmtTime(s.at)), h('td', {}, USB_ACTION[s.action] || s.action, s.by === 'manual' ? ' (by hand)' : ''),
      h('td', {}, s.skipped ? (s.ok ? '' : 'skipped') : s.ok ? 'ok' : 'failed'), h('td', {}, s.detail || ''))))));
}

function usbSummary(r) {
  if (!r) return [];
  const [cls, txt] = USB_STATE[r.state] || ['', r.state];
  return [
    ['USB', h('span', {}, h('span', { class: 'pill ' + cls }, txt), r.vm_port ? ` VM port ${r.vm_port}` : '', r.host_port ? ` · host port ${r.host_port}` : '')],
    ['Last USB error', r.last_error ? `${fmtTime(r.last_error_at)}: ${r.last_error}` : null],
    ['Last recovery', r.last_success && !isZero(r.last_success) ? `${fmtTime(r.last_success)} (${r.success_by || 'ok'})` : null],
    ['Gave up', r.give_up || null],
  ];
}

// the block under each present radio's card
function usbBlock(el, id) {
  let box = el.querySelector('.rc-usb');
  if (!box) { box = h('details', { class: 'rc-form rc-usb' }, h('summary', {}, 'USB recovery'), h('div', { class: 'usb-body' })); el.querySelector('.rc-formslot')?.before(box); }
  const r = usbRec(id), d = (VIEWS.radios?.sdr?.data?.dongles || []).find(x => x.id === id);
  if (r && r.state !== 'ok' && !box.dataset.opened) { box.open = true; box.dataset.opened = '1'; }
  box.querySelector('summary').textContent = r && r.state !== 'ok' ? `USB recovery: ${(USB_STATE[r.state] || [0, r.state])[1]}` : 'USB recovery';
  const body = box.querySelector('.usb-body');
  if (!USBR.data) { body.replaceChildren(h('p', { class: 'small muted' }, USBR.err ? 'Recovery status unavailable: ' + USBR.err : 'Loading…')); return; }
  const open = body.querySelector('.usb-steps')?.open;
  body.replaceChildren(kv(usbSummary(r)), usbButtons(id, d), usbSteps(r, open),
    h('p', { class: 'small muted' }, 'Reset and Re-read EEPROM run in the VM. Re-attach and Power-cycle port run on the host. ' + (USBR.data.note || '')));
}

// a card for each named radio that isn't on the bus
function usbMissing() {
  const grid = $('rd-devices'); if (!grid) return;
  let host = $('rd-usb-missing');
  if (!host) { host = h('div', { id: 'rd-usb-missing', class: 'radio-grid' }); grid.before(host); }
  const gone = (USBR.data?.dongles || []).filter(r => !r.present);
  for (const el of [...host.children]) if (!gone.some(r => r.id === el.dataset.id)) el.remove();
  for (const r of gone) {
    let el = host.querySelector(`[data-id="${CSS.escape(r.id)}"]`);
    if (!el) { el = h('section', { class: 'card radio usb-gone', 'data-id': r.id, style: '--c:#ed4245' }); host.append(el); }
    const hp = r.host_port ? usbHost(r.host_port) : null;
    const seen = r.last_seen && !isZero(r.last_seen) ? fmtTime(r.last_seen) : null;
    const head = r.state === 'eeprom' ? `${r.id} came up without its EEPROM` : `${r.id} is missing`;
    const where = [seen ? `last seen ${seen}` : 'not seen since the scanner started', r.host_port ? `on host port ${r.host_port}` : '', r.vm_port ? `(VM port ${r.vm_port})` : ''].filter(Boolean).join(' ');
    const hostNow = hp ? (hp.host?.present ? `The host has it: ${hp.host.product || ''} ${hp.host.serial || ''}${hp.vm_stale ? ', but the VM passthrough is stale' : ''}.` : `Nothing on host port ${hp.port} right now${hp.vm_stale ? ' (QEMU still lists the old device)' : ''}.`) : '';
    const nextStep = r.state === 'recovering' && r.next_at && !isZero(r.next_at) ? `Next step at ${fmtTime(r.next_at)}.` : '';
    const open = el.querySelector('.usb-steps')?.open;
    const lastLog = (hp?.log || []).slice(-3).map(l => `${fmtTime(l.time)} ${l.text}`);
    el.replaceChildren(
      h('div', { class: 'rc-head' }, h('div', { class: 'rc-orb' }, h('i'), h('b', {}, '!')),
        h('div', { class: 'rc-title' }, h('div', { class: 'rc-name' }, head), h('div', { class: 'small muted rc-dev' }, usbLabel(r.id))),
        h('div', { class: 'rc-chip' }, h('span', { class: 'pill ' + (USB_STATE[r.state] || ['bad'])[0] }, (USB_STATE[r.state] || [0, r.state])[1]))),
      h('div', { class: 'rc-reason' }, `${r.id} ${where}. ${hostNow} ${nextStep}`),
      r.give_up ? h('div', { class: 'rc-err' }, r.give_up + '.') : '',
      r.state === 'eeprom' ? h('p', { class: 'small' }, `A device on VM port ${r.rom_port} came up as RTL2832U with serial 77771111153705700. That is the chip's ROM default: its EEPROM didn't load. A reset usually makes it read it; if not, unplug it for a few seconds.`) : '',
      lastLog.length ? h('div', { class: 'small mono muted' }, ...lastLog.map(l => h('div', {}, l))) : '',
      usbButtons(r.id, null, { missing: true }),
      usbSteps(r, open),
      h('p', { class: 'small muted' }, (USBR.data?.note || '') + ' ',
        h('button', { class: 'linkbtn small', type: 'button', onclick: async () => {
          if (!confirm(`Forget ${r.id}? Do this only if it was removed for good. It comes back here if it is plugged in again.`)) return;
          try { await api('api/sdr/usb/' + encodeURIComponent(r.id), { method: 'DELETE' }); } catch (e) { alert('Not removed: ' + e.message); }
          usbPoll();
        } }, 'Removed for good? Forget it')));
  }
}

// hook into the Radios view: poll while it's on, add the blocks after each paint
(function () {
  const v = VIEWS.radios; if (!v) return;
  const enter = v.enter, paint = v.paint;
  v.enter = function () { enter.call(this); usbPoll().then(usbSchedule); };
  v.paint = function () {
    paint.call(this);
    if (!USBR.data) return;
    for (const el of document.querySelectorAll('#rd-devices .dev-card[data-key^="rtl:"]')) usbBlock(el, el.dataset.key.slice(4));
    usbMissing();
  };
})();
