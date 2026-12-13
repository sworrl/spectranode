'use strict';
// Tones and signalling on a transmission (scanner tones.go): a chip on every
// hit row and kerchunk line ("PL 123.0", "DCS 654N", "MDC 1200 ID 1234",
// "DTMF 1234#", "2-tone 1063.0/1225.0"), confidence and the repeater
// directory check on hover, and in the hit detail the sub-audible spectrum
// (0–300 Hz) with the tone marked.

function toneLabel(x) {
  if (x.tones?.label) return x.tones.label;
  if (x.dcs) return 'DCS ' + x.dcs.replace(/^D/, '');
  if (x.ctcss_hz) return 'PL ' + (+x.ctcss_hz).toFixed(1);
  return '';
}

const pct = (v) => v != null ? Math.round(v * 100) + '%' : '';

function toneTitle(x) {
  const t = x.tones || {}, c = t.ctcss, d = t.dcs, out = [];
  if (c) {
    out.push(c.nonstandard ? `A steady ${c.measured_hz} Hz tone, not one of the 50 standard ones` : `CTCSS ${c.hz.toFixed(1)} Hz, measured ${c.measured_hz} Hz (${c.err_hz >= 0 ? '+' : ''}${c.err_hz} Hz)`);
    out.push(`Confidence ${pct(c.conf)}: ${c.snr_db} dB over the noise, needed ${c.threshold_db}${c.by_listed ? ' (testing the listed tone)' : ''}`);
    if (c.note) out.push(cap(c.note));
    if (c.dev_hz) out.push(`Deviation ${c.dev_hz} Hz (${c.level_db} dB re 5 kHz)`);
  } else if (d) {
    out.push(`DCS ${d.code.replace(/^D/, '')}${d.also?.length ? ', the same bits as ' + d.also.map(a => a.replace(/^D/, '')).join(', ') : ''}`);
    out.push(`Confidence ${pct(d.conf)}: read in ${d.segments} of ${d.of} 1.2 s pieces`);
  } else if (x.ctcss_hz || x.dcs) {
    out.push(x.tone_conf ? `Confidence ${pct(x.tone_conf)}` : 'From the live detector');
  }
  if (t.listed_note) out.push(cap(t.listed_note));
  if (x.tail) out.push('Ended: ' + x.tail);
  if (t.live) out.push(`Before this analysis the clip said ${t.live}`);
  if (t.note) out.push(cap(t.note));
  return out.join('\n');
}
function cap(s) { return s ? s[0].toUpperCase() + s.slice(1) : s; }

const SIG_SHORT = {
  dtmf: (e) => 'DTMF ' + e.value,
  mdc1200: (e) => 'MDC 1200 ID ' + e.value,
  selcall: (e) => e.label.replace('Selcall ', 'Selcall '),
  two_tone: (e) => '2-tone ' + e.value,
  tone_1750: () => '1750 Hz burst',
  noaa_1050: () => '1050 Hz alarm',
  long_tone: (e) => `long tone ${Math.round(e.hz?.[0] || 0)} Hz`,
  ffsk: () => '1200 baud data',
};

function sigChips(x) {
  const ev = x.signalling?.length ? x.signalling : (x.dtmf ? [{ kind: 'dtmf', value: x.dtmf, label: 'DTMF ' + x.dtmf }] : []);
  return ev.map(e => h('span', { class: 'tchip sig', title: [e.label, e.detail, e.at_s != null ? `at ${(+e.at_s).toFixed(1)} s` : ''].filter(Boolean).join('\n') },
    (SIG_SHORT[e.kind] || ((v) => v.label))(e)));
}

// the chips for a hit row: the tone (with the directory check) and any signalling
function toneChips(x) {
  const lab = toneLabel(x), kids = [];
  const chk = x.tones?.listed_check;
  if (lab) {
    const weak = x.tone_conf > 0 && x.tone_conf < 0.5;
    kids.push(h('span', { class: 'tchip tone' + (chk === 'matches' ? ' ok' : chk === 'differs' ? ' warn' : '') + (x.tones?.ctcss?.nonstandard ? ' warn' : '') + (weak ? ' weak' : ''), title: toneTitle(x) }, lab,
      weak ? h('small', {}, ' unsure') : chk === 'matches' ? h('small', {}, ' listed') : chk === 'differs' ? h('small', {}, ' not listed') : ''));
  } else if (chk === 'not heard' && x.tones?.listed) {
    kids.push(h('span', { class: 'tchip none', title: cap(x.tones.listed_note) }, 'no tone'));
  }
  kids.push(...sigChips(x));
  return kids.length ? h('span', { class: 'tchips' }, ...kids) : '';
}

// ---------- hit detail ----------
function subSpecSVG(sc, x) {
  const W = 600, H = 170, L = 34, R = 8, T = 10, B = 24;
  const sp = sc.spec || [], step = sc.step_hz || 0.5;
  if (!sp.length) return h('p', { class: 'muted small' }, 'No spectrum stored.');
  const lo = Math.round(40 / step), vis = sp.slice(lo);
  const top = Math.max(...vis) + 3, bot = Math.min(sc.floor_db - 12, top - 30);
  const X = (f) => L + (f / 300) * (W - L - R), Y = (db) => T + (top - Math.max(bot, db)) / (top - bot) * (H - T - B);
  let d = '';
  for (let i = lo; i < sp.length; i++) d += (i === lo ? 'M' : 'L') + X(i * step).toFixed(1) + ',' + Y(sp[i]).toFixed(1);
  const kids = [];
  for (let f = 50; f <= 300; f += 50) kids.push(svg('line', { x1: X(f), x2: X(f), y1: T, y2: H - B, class: 'ss-grid' }), svg('text', { x: X(f), y: H - 8, class: 'ss-ax', 'text-anchor': 'middle' }, String(f)));
  for (let db = Math.ceil(bot / 10) * 10; db <= top; db += 10) kids.push(svg('line', { x1: L, x2: W - R, y1: Y(db), y2: Y(db), class: 'ss-grid' }), svg('text', { x: L - 4, y: Y(db) + 3, class: 'ss-ax', 'text-anchor': 'end' }, String(db)));
  kids.push(svg('line', { x1: L, x2: W - R, y1: Y(sc.floor_db), y2: Y(sc.floor_db), class: 'ss-floor' }));
  kids.push(svg('path', { d, class: 'ss-line' }));
  const mark = (f, cls, text, dy) => {
    kids.push(svg('line', { x1: X(f), x2: X(f), y1: T, y2: H - B, class: cls }));
    kids.push(svg('text', { x: Math.min(W - R - 2, X(f) + 4), y: T + 10 + dy, class: 'ss-lbl ' + cls, 'text-anchor': X(f) > W - 90 ? 'end' : 'start' }, text));
  };
  const c = sc.ctcss;
  if (c) mark(c.measured_hz, 'ss-tone', c.nonstandard ? `${c.measured_hz} Hz` : `PL ${c.hz.toFixed(1)}`, 0);
  if (sc.listed?.hz && (!c || Math.abs(sc.listed.hz - c.measured_hz) > 1)) mark(sc.listed.hz, 'ss-listed', `listed ${sc.listed.hz.toFixed(1)}`, 14);
  return svg('svg', { viewBox: `0 0 ${W} ${H}`, class: 'ss-svg', role: 'img', 'aria-label': 'Sub-audible spectrum, 0 to 300 Hz' }, ...kids);
}

function toneSection(x, sc) {
  const t = x.tones || {}, c = t.ctcss, d = t.dcs;
  const rows = [
    ['Tone', toneLabel(x) ? h('span', {}, toneLabel(x), x.tone_conf ? h('span', { class: 'muted' }, ` · ${pct(x.tone_conf)} sure`) : '') : 'none heard'],
    ['Measured', c ? `${c.measured_hz} Hz${c.nonstandard ? ' (not a standard tone)' : `, ${c.err_hz >= 0 ? '+' : ''}${c.err_hz} Hz from ${c.hz.toFixed(1)}`}` : null],
    ['Level', c?.dev_hz ? `${c.dev_hz} Hz deviation (${c.level_db} dB re 5 kHz)` : null],
    ['Over the noise', c ? `${c.snr_db} dB (needed ${c.threshold_db}${c.by_listed ? ', testing the listed tone' : ''})${c.note ? '. ' + cap(c.note) : ''}` : null],
    ['DCS comb', t.dcs_comb && !d ? 'lines 5.84 Hz apart: a DCS code is on the carrier, but this audio is too filtered to read which' : null],
    ['DCS', d ? `${d.code.replace(/^D/, '')}${d.also?.length ? ' (the same bits as ' + d.also.map(a => a.replace(/^D/, '')).join(', ') + ')' : ''}, read in ${d.segments} of ${d.of} pieces, bit rate ${d.baud_err_pct >= 0 ? '+' : ''}${d.baud_err_pct}%` : null],
    ['Listed', t.listed_note ? h('span', { class: t.listed_check === 'matches' ? 'ok' : t.listed_check === 'differs' ? 'warn' : 'muted' }, cap(t.listed_note)) : null],
    ['Ended', x.tail ? x.tail + (t.tail_ms ? ` (${t.tail_ms} ms before the end)` : '') : null],
    ['Signalling', (x.signalling || []).length ? h('div', {}, ...x.signalling.map(e => h('div', {}, e.label, e.detail ? h('span', { class: 'small muted' }, ' · ' + e.detail) : ''))) : null],
    ['Before', t.live ? `the clip said ${t.live}` : null],
    ['From', t.source ? `${t.source}, ${t.seconds} s${t.hum ? ' · mains hum present' : ''}` : null],
  ];
  return section('Tones and signalling', dl(rows),
    sc ? h('div', { class: 'ss-wrap' }, subSpecSVG(sc, x), h('p', { class: 'small muted' }, 'Sub-audible spectrum of the whole clip, dB re 5 kHz deviation; the dashed line is the noise floor.')) : '',
    t.note ? h('p', { class: 'small muted' }, cap(t.note)) : '',
    !t.v ? h('p', { class: 'small muted' }, 'Not analysed yet: the backfill reaches every stored clip in turn.') : '');
}

{
  const orig = DETAIL.hit;
  DETAIL.hit = async (id) => {
    await orig(id);
    const x = (LIVE.hits || []).find(y => y.id === id);
    if (!x) return;
    const body = $('d-body'); if (!body) return;
    const slot = h('div', { class: 'tone-slot' });
    body.append(slot);
    let sc = null;
    if (x.tones) { try { sc = await api('api/scanner/hits/' + encodeURIComponent(id) + '/subaudible'); } catch { } }
    if (!slot.isConnected) return;
    slot.replaceChildren(toneSection(x, sc));
  };
}
