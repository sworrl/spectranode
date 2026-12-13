'use strict';
// Radio priority ladder (scanner ladder.go): which job each shared radio
// does, in what order, and why. Settings has the editor; the Radios page
// shows who is on what right now. Changes apply at once on the station
// and can only be made from the local network.

const LADDER = { d: null, err: null, edit: null, msg: '', at: 0, busy: false, wx: null };
const LAD_LEVELS = [[1, 'Top (with satellites)'], [2, 'High'], [3, 'Middle'], [4, 'Low'], [5, 'Lowest']];
const LAD_MODES = [['off', 'Off'], ['best_effort', 'Best effort'], ['guaranteed', 'Guaranteed'], ['auto', 'Auto: best effort, guaranteed in bad weather']];
const LAD_MODE_WORD = { off: 'off', best_effort: 'best effort', guaranteed: 'guaranteed', auto: 'auto' };
const LAD_JOB_WORD = { satellites: 'Satellite pass', weather: 'NOAA weather listen', alert_watch: 'NOAA alert watch', sensors: 'Sensors', voice: 'Voice watch', duty: 'Duty rotation', idle: 'Idle', adsb: 'ADS-B / UAT', off: 'Parked' };
const LAD_DAYS = ['Sunday', 'Monday', 'Tuesday', 'Wednesday', 'Thursday', 'Friday', 'Saturday'];

async function ladLoad(force) {
  if (LADDER.busy || (!force && Date.now() - LADDER.at < 4000)) return;
  LADDER.busy = true;
  try {
    const [d, wx] = await Promise.all([api('api/sdr/ladder'), api('api/weather/alerts').catch(() => null)]);
    LADDER.d = d; LADDER.wx = wx; LADDER.err = null; LADDER.at = Date.now();
  } catch (e) { LADDER.err = /404/.test(e.message) ? 'This scanner doesn’t have the priority ladder yet.' : e.message.replace(/^\d+ /, ''); }
  LADDER.busy = false;
  ladPaint();
}

function ladPaint() {
  const sh = $('set-ladder');
  // a poll doesn't redraw the editor while someone is in it, just the live part
  if (VIEWS.settings?.on) { if (sh && sh.contains(document.activeElement) && LADDER.edit) ladLive($('set-ladder-live'), false); else ladEditor(sh); }
  if (VIEWS.radios?.on) ladLive($('rd-ladder'), true);
}

const ladName = (r) => r.label ? `${r.label}` : r.device;
const ladEsc = (e) => !e ? '' : e.escalated ? pill('bad weather likely', 'bad') : e.test_window ? pill('weekly test window', 'warn') : pill('weather quiet', 'ok');

// why the escalation is on (or how it would turn on)
function ladEscText(e) {
  if (!e) return '';
  const parts = [];
  if (e.escalated) {
    parts.push(h('p', { class: 'small' }, `Since ${e.since ? fmtDT(e.since) : '—'}. Jobs set to auto are guaranteed until it clears.`));
    if (e.reasons?.length) parts.push(h('ul', { class: 'small lad-why' }, ...e.reasons.map(r => h('li', {}, r.text, h('span', { class: 'muted' }, ` · until ${fmtDT(r.until)}`)))));
    else if (e.clears_at) parts.push(h('p', { class: 'small muted' }, `No trigger seen since ${fmtTime(e.last_trigger)}; clears at ${fmtTime(e.clears_at)} unless one comes back.`));
  } else {
    parts.push(h('p', { class: 'small muted' }, `Nothing points to inclement weather (checked ${e.checked ? fmtTime(e.checked) : '—'}).${e.auto ? '' : ' Auto-escalate is off.'}`));
  }
  if (e.test_window) parts.push(h('p', { class: 'small' }, 'The weekly test window is open: the alert watch is guaranteed so the decoder can be checked on the test.'));
  return h('div', {}, ...parts);
}

// ---------- Radios page: who is on what and why ----------
function ladLive(host, withHead) {
  if (!host) return;
  const d = LADDER.d;
  if (!d) { host.replaceChildren(h('h2', {}, 'Who’s on what'), h('div', { class: 'empty' }, LADDER.err || 'Loading…')); return; }
  const lv = (n) => LAD_LEVELS.find(x => x[0] === n)?.[1] || '';
  host.replaceChildren(
    withHead ? h('div', { class: 'row between' }, h('h2', {}, 'Who’s on what, and why'), h('span', { class: 'row gap wrap' }, ladEsc(d.escalation), h('a', { href: '#settings', class: 'small' }, 'Priorities'))) : '',
    h('div', { class: 'lad-live' }, ...(d.radios || []).map(r => h('div', { class: 'lad-radio' },
      h('div', { class: 'row between' }, h('b', {}, ladName(r)), h('span', { class: 'row gap wrap' },
        pill(LAD_JOB_WORD[r.job] || r.job, r.job === 'alert_watch' || r.job === 'weather' ? 'info' : r.job === 'satellites' ? 'warn' : ''),
        r.mode ? pill(LAD_MODE_WORD[r.mode] || r.mode, r.mode === 'guaranteed' ? 'ok' : '') : '')),
      h('div', { class: 'small' }, r.why || ''),
      h('div', { class: 'small muted' }, [r.device !== ladName(r) ? r.device : '', r.level ? lv(r.level) : '', r.since ? 'since ' + fmtTime(r.since) : '', r.duty && r.duty !== r.job ? 'worker: ' + r.duty : ''].filter(Boolean).join(' · '))))),
    d.escalation?.escalated || d.escalation?.test_window ? ladEscText(d.escalation) : '',
    d.next_pass && !d.next_pass.startsWith('0001') ? h('p', { class: 'small muted' }, `Next pass reservation ${fmtDT(d.next_pass)}: the pass radio drops whatever it is doing then.`) : '');
}

// ---------- Settings: the editor ----------
function ladEditor(host) {
  if (!host) return;
  const d = LADDER.d;
  if (!d) { host.replaceChildren(h('h2', {}, 'Radio priorities'), h('div', { class: 'empty' }, LADDER.err || 'Loading…')); return; }
  const c = LADDER.edit || (LADDER.edit = JSON.parse(JSON.stringify(d.config)));
  const dirty = JSON.stringify(c) !== JSON.stringify(d.config);
  const radios = (d.radios || []).filter(r => r.task !== 'off' || r.job !== 'off');
  const jobs = [...c.jobs].sort((a, b) => a.level - b.level || ladJobOrder(a.id) - ladJobOrder(b.id));
  const touch = () => { ladEditor(host); };
  const bump = (j, by) => { j.level = Math.min(5, Math.max(1, j.level + by)); touch(); };

  const jobRow = (j) => {
    const eff = d.effective_mode?.[j.id];
    return h('div', { class: 'lad-job' + (j.mode === 'off' ? ' off' : '') },
      h('div', { class: 'row between' },
        h('b', {}, j.name),
        h('span', { class: 'row gap wrap' }, eff && eff !== j.mode ? pill('now ' + LAD_MODE_WORD[eff], eff === 'guaranteed' ? 'ok' : '') : '',
          j.fixed ? '' : h('span', { class: 'lad-move' },
            h('button', { class: 'btn', type: 'button', title: 'Up a level', 'aria-label': `Move ${j.name} up a level`, disabled: j.level <= 1, onclick: () => bump(j, -1) }, 'Up'),
            h('button', { class: 'btn', type: 'button', title: 'Down a level', 'aria-label': `Move ${j.name} down a level`, disabled: j.level >= 5, onclick: () => bump(j, 1) }, 'Down')))),
      h('p', { class: 'small muted' }, j.about),
      j.fixed ? h('p', { class: 'small' }, 'Always first and always guaranteed: a pass can’t be moved down or turned off here.')
        : h('div', { class: 'lad-sel' },
          h('label', { class: 'fl' }, 'Level', h('select', { onchange: (ev) => { j.level = +ev.target.value; touch(); } }, ...LAD_LEVELS.map(([v, n]) => h('option', { value: v, selected: j.level === v }, n)))),
          h('label', { class: 'fl' }, 'Mode', h('select', { onchange: (ev) => { j.mode = ev.target.value; touch(); } }, ...LAD_MODES.map(([v, n]) => h('option', { value: v, selected: j.mode === v }, n))))),
      h('div', { class: 'lad-radios' }, ...radios.map(r => {
        const set = j.radios?.[r.device] || '', ok = r.allowed?.[j.id], why = r.allow_why?.[j.id] || '';
        const hard = /ADS-B radio|deny list|parked|no unique serial|doesn't run this|doesn’t run this|passes \(Radios card\)/.test(why) && !set;
        const label = set === 'allow' ? 'allowed' : set === 'deny' ? 'not allowed' : ok ? 'allowed (default)' : 'not allowed (default)';
        const next = { '': ok ? 'deny' : 'allow', allow: 'deny', deny: '' }[set];
        return h('button', { type: 'button', class: 'lad-chip ' + (set || (ok ? 'yes' : 'no')), disabled: hard || j.fixed, title: why,
          'aria-label': `${j.name} on ${ladName(r)}: ${label}. ${why}`,
          onclick: () => { j.radios ||= {}; if (next) j.radios[r.device] = next; else delete j.radios[r.device]; touch(); } },
          h('b', {}, ladName(r)), h('span', {}, label), h('small', {}, why));
      })));
  };
  const wd = c.test_window || {};
  const num = (k, min, max, label, hint) => h('label', { class: 'fl' }, label, h('input', { type: 'number', min, max, step: 1, value: c[k], onchange: (ev) => { c[k] = +ev.target.value; touch(); } }), hint ? h('small', { class: 'muted' }, hint) : '');
  const cty = LADDER.wx?.counties;
  host.replaceChildren(
    h('div', { class: 'row between' + (dirty ? ' lad-dirty' : '') }, h('h2', {}, 'Radio priorities'), ladEsc(d.escalation)),
    h('details', { class: 'lad-how' }, h('summary', {}, 'How the scheduler decides'),
      h('ol', { class: 'small' },
        h('li', {}, 'A satellite pass always wins. The pass recorder reserves its radio from two minutes before a pass until a minute after, and whatever that radio was doing stops.'),
        h('li', {}, 'Each radio works in rounds. At the start of a round it takes the highest-level guaranteed job that wants it. Among jobs on the same level, a scheduled NOAA listen that is due goes first, then they take turns.'),
        h('li', {}, 'A best-effort job only gets gaps: one short slot between rounds of a job ranked at or below it, or the whole radio when nothing guaranteed wants it.'),
        h('li', {}, 'Auto means best effort normally and guaranteed while bad weather is likely (below). The NOAA alert watch is also guaranteed through the weekly test window, so the decoder gets checked on the test.'),
        h('li', {}, 'A change that makes a job guaranteed and higher than what a radio is doing (an edit here, or the weather turning) interrupts that round at once. A scheduled listen coming due waits for the round to end, a few minutes at most.'),
        h('li', {}, 'Which radios may do a job: tap a radio under the job to allow or forbid it there. A radio’s deny list (Radios card) and the ADS-B radio’s full-time decoder always win. Locked radios do only their own task unless you allow a job here.'),
        h('li', {}, 'NOAA alert watch and the NOAA weather listen are separate: denying “NOAA weather radio” on a radio doesn’t stop the alert watch, and the other way round. Alert watch only listens for alert headers and the alarm tone; it records and transcribes only an alert’s message.'))),
    h('div', { class: 'lad-jobs' }, ...jobs.map(jobRow)),
    h('fieldset', { class: 'lad-opts' }, h('legend', {}, 'Bad weather'),
      h('label', { class: 'lad-tog' }, h('input', { type: 'checkbox', checked: c.auto_escalate, onchange: (ev) => { c.auto_escalate = ev.target.checked; touch(); } }),
        h('span', {}, h('b', {}, 'Auto-escalate'), h('small', { class: 'muted' }, 'When inclement weather looks likely, auto jobs become guaranteed. Triggers: a NOAA alert for this county or a neighbour, the alarm tone, hazards NOAA reads out, thunderstorms, severe weather, flooding, winter storms, high wind or tornadoes in the next day’s forecast or synopsis, pressure falling fast or strong wind in the observations, and gusts or a fast pressure drop on a weather sensor we hear.'))),
      num('clear_after_min', 10, 720, 'Clear after no trigger for (minutes)', 'So a lull between storms doesn’t drop the watch.'),
      ladEscText(d.escalation)),
    h('fieldset', { class: 'lad-opts' }, h('legend', {}, 'Timing'),
      num('alert_slot_min', 1, 30, 'Best-effort alert watch slot (minutes)', 'How long the alert watch gets between rounds of a lower job, like sensors.'),
      num('voice_round_min', 2, 120, 'Voice watch round when something waits (minutes)'),
      h('div', { class: 'lad-sel' },
        h('label', { class: 'fl' }, 'Weekly test day', h('select', { onchange: (ev) => { wd.weekday = +ev.target.value; touch(); } }, ...LAD_DAYS.map((n, i) => h('option', { value: i, selected: wd.weekday === i }, n)))),
        h('label', { class: 'fl' }, 'From', h('input', { type: 'time', value: wd.start, onchange: (ev) => { wd.start = ev.target.value; touch(); } })),
        h('label', { class: 'fl' }, 'To', h('input', { type: 'time', value: wd.end, onchange: (ev) => { wd.end = ev.target.value; touch(); } }))),
      h('label', { class: 'lad-tog' }, h('input', { type: 'checkbox', checked: wd.listen, onchange: (ev) => { wd.listen = ev.target.checked; touch(); } }),
        h('span', {}, h('b', {}, 'Guarantee the alert watch through the weekly test'), h('small', { class: 'muted' }, 'NOAA sends a Required Weekly Test, usually Wednesday between 11:00 and noon; once a month the Required Monthly Test takes its place. Hearing it shows the decoder works.')))),
    cty ? ladCounties(cty) : '',
    h('div', { class: 'row gap wrap lad-save' },
      h('button', { class: 'btn primary', type: 'button', disabled: !dirty, onclick: ladSave }, 'Save'),
      h('button', { class: 'btn', type: 'button', disabled: !dirty, onclick: () => { LADDER.edit = null; LADDER.msg = ''; touch(); } }, 'Undo changes'),
      h('button', { class: 'btn', type: 'button', onclick: ladReset }, 'Back to defaults'),
      h('span', { class: 'small muted', role: 'status' }, dirty ? 'Not saved yet.' : LADDER.msg)),
    h('h3', { class: 'lad-h3' }, 'Right now'),
    h('div', { id: 'set-ladder-live' }));
  ladLive($('set-ladder-live'), false);
}

const ladJobOrder = (id) => ['satellites', 'weather', 'alert_watch', 'sensors', 'voice', 'duty'].indexOf(id);

function ladCounties(cty) {
  const cfg = LADDER.cty || (LADDER.cty = { ...(cty.config || {}) });
  const save = async () => {
    try {
      await api('api/weather/alerts/config', { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(cfg) });
      LADDER.msg = 'Counties saved.'; LADDER.cty = null; ladLoad(true);
    } catch (e) { LADDER.msg = 'Counties not saved: ' + e.message.replace(/^\d+ /, '').replace(/^\{"error":"|"\}\s*$/g, ''); ladPaint(); }
  };
  const list = (s) => (s || '').split(/[\s,]+/).filter(Boolean);
  return h('fieldset', { class: 'lad-opts' }, h('legend', {}, 'Which alerts are for us'),
    h('p', { class: 'small' }, h('b', {}, `${cty.home?.name || '—'}, ${cty.home?.state || ''}`), ` (FIPS ${cty.home?.fips || '—'}) is the county the station is in, by the nearest county centre. Neighbours: `,
      (cty.neighbours || []).map(n => `${n.name}, ${n.state}`).join('; ') || 'none', '.'),
    h('p', { class: 'small muted' }, 'Alerts for these pop up. Alerts for anywhere else, and tests, are listed quietly.'),
    h('div', { class: 'lad-sel' },
      h('label', { class: 'fl' }, 'Neighbours within (km)', h('input', { type: 'number', min: 0, max: 300, value: cfg.neighbour_km ?? 45, onchange: (ev) => { cfg.neighbour_km = +ev.target.value; } })),
      h('label', { class: 'fl' }, 'Also count (FIPS, e.g. 54093)', h('input', { type: 'text', inputmode: 'numeric', value: (cfg.extra || []).join(' '), onchange: (ev) => { cfg.extra = list(ev.target.value); } })),
      h('label', { class: 'fl' }, 'Leave out (FIPS)', h('input', { type: 'text', inputmode: 'numeric', value: (cfg.exclude || []).join(' '), onchange: (ev) => { cfg.exclude = list(ev.target.value); } }))),
    h('button', { class: 'btn', type: 'button', onclick: save }, 'Save counties'));
}

async function ladSave() {
  try {
    LADDER.d = await api('api/sdr/ladder', { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(LADDER.edit) });
    LADDER.edit = null; LADDER.msg = 'Saved. The radios follow it now.'; LADDER.at = Date.now();
  } catch (e) { LADDER.msg = 'Not saved: ' + e.message.replace(/^\d+ /, '').replace(/^\{"error":"|"\}\s*$/g, ''); }
  ladPaint();
}

async function ladReset() {
  if (!confirm('Put the radio priorities back to the defaults?')) return;
  try {
    LADDER.d = await api('api/sdr/ladder/reset', { method: 'POST' });
    LADDER.edit = null; LADDER.msg = 'Back to the defaults.';
  } catch (e) { LADDER.msg = 'Not reset: ' + e.message.replace(/^\d+ /, ''); }
  ladPaint();
}

// poll while Settings or Radios is open
setInterval(() => { if (!document.hidden && (VIEWS.settings?.on || VIEWS.radios?.on)) ladLoad(); }, 5000);
addEventListener('hashchange', () => setTimeout(() => { if (VIEWS.settings?.on || VIEWS.radios?.on) ladLoad(true); }, 50));
setTimeout(() => { if (VIEWS.settings?.on || VIEWS.radios?.on) ladLoad(true); }, 300);
