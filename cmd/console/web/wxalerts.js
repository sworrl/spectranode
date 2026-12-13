'use strict';
// NOAA alerts decoded off the air (scanner wxalert.go): the SAME header
// NWR sends before every alert, the 1050 Hz alarm tone and NNNN. Feeds the
// alert center, the weather bar (ot8.js calls sameBanner) and a section of
// the weather page. Tests and alerts for counties far from the station
// are listed quietly.

const SAME = { d: null, err: null, at: 0, esc: null };
const SAME_LEVEL = { warning: 'critical', emergency: 'critical', watch: 'warn', statement: 'warn', advisory: 'warn', unknown: 'warn', test: 'info', admin: 'info' };
const SAME_KIND = { warning: 'bad', emergency: 'bad', watch: 'warn', statement: 'warn', advisory: 'warn', unknown: 'warn', test: '', admin: '' };

async function sameLoad() {
  try { SAME.d = await api('api/weather/alerts'); SAME.err = null; SAME.at = Date.now(); }
  catch (e) { SAME.err = /404/.test(e.message) ? 'This scanner doesn’t decode NOAA alerts yet.' : e.message.replace(/^\d+ /, ''); }
  sameRaise();
  if (typeof ot8Draw === 'function') ot8Draw();
  if (VIEWS.weather?.on) samePaint();
}

const sameActive = () => (SAME.d?.alerts || []).filter(a => a.status === 'active');
const sameTitle = (a) => a.kind === 'tone' ? 'Alarm tone heard on NOAA Weather Radio' : a.event_name;
const sameWhere = (a) => a.kind === 'tone' ? (a.transmitter || 'NOAA Weather Radio') : (a.areas || '');
const sameUntil = (a) => a.expires ? `until ${fmtDT(a.expires)}` : '';

function sameRaise() {
  if (typeof ALERTS === 'undefined') return;
  for (const a of sameActive()) {
    const lvl = a.quiet ? 'info' : SAME_LEVEL[a.level] || 'warn';
    const rel = { here: 'for this county', nearby: 'for a neighbouring county', elsewhere: 'not for this area', unknown: '' }[a.relevance] || '';
    ALERTS.raise({ key: 'same:' + a.id, level: lvl, source: 'weather', hash: '#weather', at: a.heard,
      title: `${sameTitle(a)}${rel ? ' ' + rel : ''}`,
      text: [sameWhere(a), sameUntil(a), a.voice_text ? '“' + a.voice_text.slice(0, 220) + (a.voice_text.length > 220 ? '…' : '') + '”' : '', a.confidence !== 'high' ? `(${a.confidence} confidence)` : ''].filter(Boolean).join(' · ') });
  }
  const e = SAME.d?.escalation;
  if (e?.escalated && e.since) ALERTS.raise({ key: 'esc:' + e.since, level: 'info', source: 'weather', hash: '#settings', at: e.since,
    title: 'Watching NOAA for alerts full time', text: 'Bad weather looks likely: ' + (e.reasons || []).map(r => r.text).slice(0, 2).join('; ') });
}

// The weather bar's alert lines (ot8.js): SAME alerts that matter here,
// and a note while the watch is guaranteed because of the weather.
function sameBanner() {
  const al = sameActive().filter(a => !a.quiet);
  const e = SAME.d?.escalation;
  if (!al.length && !e?.escalated) return '';
  return h('div', { class: 'ot8-alerts', role: 'alert' },
    ...al.slice(0, 3).map(a => h('a', { class: 'ot8-alert', href: '#weather' },
      h('b', {}, a.kind === 'tone' ? 'Alarm tone' : a.level === 'watch' ? 'NOAA watch' : a.level === 'warning' || a.level === 'emergency' ? 'NOAA warning' : 'NOAA alert'),
      h('span', {}, sameTitle(a), sameUntil(a) ? ' ' + sameUntil(a) : ''),
      h('small', {}, 'heard ' + ago(a.heard)))),
    e?.escalated && !al.length ? h('a', { class: 'ot8-alert same-esc', href: '#settings' }, h('b', {}, 'Alert watch on'), h('span', {}, (e.reasons?.[0]?.text || 'bad weather likely')), h('small', {}, 'since ' + fmtTime(e.since))) : '');
}

// ---------- weather page section ----------
function sameCard(a, full) {
  const k = SAME_KIND[a.level] ?? 'warn';
  return h('div', { class: 'same-alert ' + (a.quiet ? 'quiet' : k) + (a.status !== 'active' ? ' over' : '') },
    h('div', { class: 'row between' }, h('b', {}, sameTitle(a)), h('span', { class: 'row gap wrap' },
      a.test ? pill('test', '') : '', pill(a.relevance === 'here' ? 'this county' : a.relevance === 'nearby' ? 'neighbour' : a.relevance === 'elsewhere' ? 'elsewhere' : 'area unknown', a.relevance === 'here' ? 'bad' : a.relevance === 'nearby' ? 'warn' : ''),
      pill(a.status, a.status === 'active' ? 'ok' : ''))),
    h('div', { class: 'small' }, sameWhere(a)),
    h('div', { class: 'small muted' }, [a.issued ? 'issued ' + fmtDT(a.issued) : '', sameUntil(a), 'heard ' + fmtDT(a.heard) + (a.times_heard > 1 ? ` (${a.times_heard}×)` : ''), a.transmitter, a.station ? 'sent by ' + a.station.trim() : ''].filter(Boolean).join(' · ')),
    a.voice_text ? h('p', { class: 'same-text' }, a.voice_text) : a.voice_status ? h('p', { class: 'small muted' }, 'Message: ' + a.voice_status) : '',
    a.note ? h('p', { class: 'small muted' }, a.note) : '',
    full ? h('div', { class: 'small muted same-tech' },
      `Decoded by ${(a.decoders || []).join(' and ')}, ${a.confidence} confidence`, a.corrected ? `, ${a.corrected} characters set right by the vote across bursts` : '',
      a.tone_s ? ` · alarm tone ${a.tone_s} s` : '', a.crosscheck ? ' · ' + a.crosscheck : '', a.end_reason ? ' · ended: ' + a.end_reason : '',
      a.raw ? h('div', { class: 'mono same-raw' }, a.raw) : '') : '',
    a.voice_hit ? h('a', { href: '#d/hit/' + encodeURIComponent(a.voice_hit), class: 'small', onclick: (ev) => { ev.preventDefault(); openDetail('hit', a.voice_hit); } }, 'Recording and transcript') : '');
}

function samePaint() {
  let host = $('wx-same');
  if (!host) {
    const after = $('wx-alerts');
    if (!after) return;
    host = h('div', { id: 'wx-same', class: 'card same-card' });
    after.after(host);
  }
  const d = SAME.d;
  if (!d) { host.replaceChildren(h('h2', {}, 'NOAA alerts on the air'), h('div', { class: 'empty' }, SAME.err || 'Loading…')); return; }
  const act = sameActive(), past = (d.alerts || []).filter(a => a.status !== 'active');
  const w = (d.watching || [])[0], e = d.escalation, bf = d.backfill || {}, nt = d.next_test;
  host.replaceChildren(
    h('div', { class: 'row between' }, h('h2', {}, 'NOAA alerts on the air'),
      h('span', { class: 'row gap wrap' }, e ? (e.escalated ? pill('bad weather likely', 'bad') : pill('weather quiet', 'ok')) : '', w ? pill('listening now', 'info') : '')),
    h('p', { class: 'small muted' }, 'Decoded from NOAA Weather Radio itself: the alert header (SAME) sent before every watch, warning and test, the 1050 Hz alarm tone and the end-of-message code. The message after it is recorded and transcribed. Alerts for ',
      h('b', {}, d.counties?.home?.name || 'this county'), ' and its neighbours pop up; tests and alerts for elsewhere are only listed.'),
    act.length ? h('div', { class: 'same-list' }, ...act.map(a => sameCard(a, true))) : h('div', { class: 'empty small' }, 'No alert in force.'),
    h('div', { class: 'kv same-kv' },
      h('div', { class: 'k' }, 'Listening'), h('div', { class: 'v' }, w ? `${w.station || fmtMHz(w.freq_hz)} on ${w.device} (${w.source}) since ${fmtTime(w.since)}${w.recording ? ', recording an alert' : ''}` : 'not right now: the alert watch takes turns with sensors unless bad weather is likely'),
      h('div', { class: 'k' }, 'Escalation'), h('div', { class: 'v' }, e?.escalated ? (e.reasons || []).map(r => r.text).join('; ') || ('clears at ' + (e.clears_at ? fmtTime(e.clears_at) : '—')) : 'off: nothing points to bad weather'),
      h('div', { class: 'k' }, 'Weekly test'), h('div', { class: 'v' }, nt?.start && !nt.start.startsWith('0001') ? `next expected ${fmtDT(nt.start)}–${fmtTime(nt.end)}${nt.guaranteed_watch ? ', watched full time' : ''}` : '—'),
      h('div', { class: 'k' }, 'Decoders'), h('div', { class: 'v' }, `ours${d.decoders?.multimon_ng ? ' and multimon-ng as a cross-check' : ''}`),
      h('div', { class: 'k' }, 'Checked'), h('div', { class: 'v' }, `${bf.clips || 0} stored NOAA clips (${Math.round((bf.audio_s || 0) / 360) / 10} h): ${bf.headers || 0} headers, ${bf.tones || 0} alarm tones${d.decoders?.multimon_ng ? `; multimon-ng found ${bf.multimon_headers || 0}` : ''}${bf.running ? ' (still going)' : ''}. Live since start: ${Math.round((bf.live_audio_s || 0) / 60)} min of NOAA audio.`)),
    past.length ? h('details', { class: 'same-past' }, h('summary', {}, `Earlier (${past.length})`), h('div', { class: 'same-list' }, ...past.slice(0, 30).map(a => sameCard(a, true)))) : '');
}

setTimeout(sameLoad, 2500);
setInterval(() => { if (!document.hidden) sameLoad(); }, 30000);
addEventListener('hashchange', () => { if (location.hash === '#weather') setTimeout(sameLoad, 100); });
