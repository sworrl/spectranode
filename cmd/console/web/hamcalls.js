'use strict';
// Call signs heard on ham channels (scanner hamcalls.go): a chip per call
// on every hit row ("KD8FDD", "KD8FDD?" when unsure), the licence and how
// it was heard on hover, a section in the hit detail, a licensee detail
// view, and the "probably KD8ABC" hint on speakers (speakercalls.go).
// Solid chip: a confident match to an active licence. Muted with "?":
// a weak match, or a call heard exactly that has no active licence.

const HC_ROLE = { own: 'gave it as their own call', called: 'was being called', repeater: "the repeater's own call" };
const HC_HOW = { exact: 'written as a call', phonetic: 'spelled in phonetics', fuzzy: 'a near miss of what was heard' };

function hcPct(v) { return Math.round((v || 0) * 100) + '%'; }
function hcSure(c) { return c.licensed && c.confidence >= 0.6; }

// "Hatfield, Jason C" → "Jason C Hatfield" (people; clubs stay as filed)
function hcName(n) {
  if (!n) return '';
  const m = /^([^,]+),\s*(.+)$/.exec(n);
  return m ? `${m[2]} ${m[1]}` : n;
}
function hcTitle(c) {
  const out = [c.call + (c.name ? ': ' + hcName(c.name) : '')];
  const where = [c.city, c.state].filter(Boolean).join(', ');
  if (where) out.push(where);
  if (c.class) out.push(c.class + ' licence');
  if (!c.licensed) out.push('No active licence found for this call: maybe misheard');
  if (c.dist_km) out.push(`${Math.round(c.dist_km)} km away (mailing address ZIP)`);
  out.push(`${hcPct(c.confidence)} sure, ${HC_HOW[c.how] || c.how}`);
  if (c.heard) out.push(`Heard as “${c.heard}”${c.at_s != null ? ` at ${(+c.at_s).toFixed(1)} s` : ''}`);
  if (HC_ROLE[c.role]) out.push(cap1(HC_ROLE[c.role]));
  return out.join('\n');
}
function cap1(s) { return s ? s[0].toUpperCase() + s.slice(1) : s; }

function callChip(c) {
  const sure = hcSure(c);
  return h('button', {
    type: 'button', class: 'chip mono hc-chip', title: hcTitle(c),
    style: sure ? '--c: var(--ok)' : '--c: var(--muted); opacity: .8; border-style: dashed; font-weight: 500',
    'aria-label': `${c.call}${sure ? '' : ', not sure'}: ${hcPct(c.confidence)}`,
    onclick: (e) => { e.stopPropagation(); openDetail('ham', c.call); },
  }, c.call + (sure ? '' : '?'));
}

// the chips for a hit row (views.js hitRow); '' when there are none
function callChips(x) {
  const cs = (x.callsigns || []).filter(c => c.confidence >= 0.15 || c.how !== 'fuzzy');
  return cs.length ? h('span', { class: 'chips hc-chips' }, ...cs.map(callChip)) : '';
}

// the hit detail section (views.js DETAIL.hit)
function callSection(x) {
  const cs = x.callsigns || [];
  if (!cs.length) return '';
  return section('Call signs heard', h('div', {},
    ...cs.map(c => h('div', { class: 'row gap wrap', style: 'align-items: baseline; margin: 2px 0' }, callChip(c),
      h('span', { class: 'small' }, [hcName(c.name), [c.city, c.state].filter(Boolean).join(', ')].filter(Boolean).join(' · ') || (c.licensed ? '' : 'no active licence found')),
      h('span', { class: 'small muted' }, `${hcPct(c.confidence)} · ${HC_HOW[c.how] || c.how}${c.heard ? ` · “${c.heard}”` : ''}${HC_ROLE[c.role] ? ' · ' + HC_ROLE[c.role] : ''}`))),
    h('p', { class: 'small muted' }, 'Matched against the active FCC licences near the station and the repeater; a weak match shows a question mark. Locations are the licensee’s mailing ZIP, not where they transmit from.')));
}

// "Probably KD8ABC (Jason Hatfield), 80%": a speaker hint, never a label.
// Takes a queue turn (t.call_hint) or a speaker summary (s.call_hints).
function spkCallHintLine(o) {
  const c = o?.call_hint || o?.call_hints?.[0];
  if (!c) return '';
  return h('div', { class: 'small spk-hintline', title: c.why || '' }, 'Probably ',
    h('a', { href: '#', class: 'mono', onclick: (e) => { e.preventDefault(); e.stopPropagation(); openDetail('ham', c.call); } }, c.call),
    c.name ? ` (${hcName(c.name)}${c.city ? ', ' + c.city : ''})` : '', `, ${hcPct(c.confidence)}: ${c.why || 'heard on this clip'}.`,
    c.licensed ? '' : ' No active licence found for it.');
}

// licensee detail: the licence (hub's ULS copy) and the clips it was heard in
DETAIL.ham = async (call) => {
  call = String(call || '').toUpperCase();
  $('d-title').replaceChildren(h('span', { class: 'mono' }, call));
  let l = null, err = '';
  try { l = await api('api/hamdb/call/' + encodeURIComponent(call)); } catch (e) { err = e.message || String(e); }
  const heard = (LIVE.hits || []).filter(x => (x.callsigns || []).some(c => c.call === call));
  $('d-body').replaceChildren(h('div', { class: 'd-grid' },
    section('Licence', l ? dl([['Name', hcName(l.name)], ['Class', l.class_name || l.class], ['Club', l.club ? 'yes' + (l.trustee ? ', trustee ' + l.trustee : '') : null],
      ['Mailing address', [l.city, l.state, l.zip].filter(Boolean).join(', ')], ['Granted', l.granted], ['Expires', l.expires],
      ['Previous call', l.previous_call], ['Status', l.status === 'A' ? 'active' : l.status]])
      : h('p', { class: 'muted' }, `No active licence for ${call} in the station's copy of the FCC database${err && !/no active licence/i.test(err) ? ` (${err})` : ''}. It may have been misheard.`)),
    section(`Heard in ${heard.length} recent clip${heard.length === 1 ? '' : 's'}`, heard.length ? h('div', {}, ...heard.slice(0, 50).map(x => {
      const c = x.callsigns.find(y => y.call === call);
      return h('div', { class: 'small' }, link(`${(x.freq_hz / 1e6).toFixed(4)} ${x.name || ''} · ${fmtDT(x.start)}`, 'hit', x.id), h('span', { class: 'muted' }, ` · ${hcPct(c.confidence)}${c.heard ? ` · “${c.heard}”` : ''}`));
    })) : h('p', { class: 'muted small' }, 'Not in the clips loaded right now.'))));
};
