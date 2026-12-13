'use strict';
// Echoes: where a strong real signal shows up where it isn't, and how
// clean a transmitter looked from here (scanner echoes.go). The hit list
// gets a badge, a hit's detail gets the explanation, the Scanner page
// gets a card of recent echoes, and strong test catches get the readout.

const ECHO_KIND = {
  image: ['Mirror image', 'receiver'],
  if_image: ['Tuner image', 'receiver'],
  imd3: ['Intermod', 'receiver'],
  harmonic: ['Harmonic', 'transmitter'],
  skirt: ['Splatter / skirt', 'either'],
  overload: ['Overload', 'receiver'],
};
const ECHO_SIDE = { receiver: ['our receiver', 'bad'], transmitter: ['the transmitter', 'info'], either: ['either side', 'warn'] };
const mhz4 = (f) => (f / 1e6).toFixed(4);

function echoSide(side) {
  const [t, k] = ECHO_SIDE[side] || ECHO_SIDE.either;
  return pill('made by ' + t, k);
}

// the hit list badge: this catch might be an echo, or it overloaded us
function echoBadge(x) {
  if (x.echo_of) return h('span', { class: 'chip echo-chip', title: x.echo_of.text }, 'maybe an echo');
  if (x.clean?.overloaded) return h('span', { class: 'chip echo-chip', title: x.clean.summary }, 'overloaded us');
  if (x.echoes?.length) return h('span', { class: 'chip echo-chip', title: `${x.echoes.length} echo${x.echoes.length > 1 ? 'es' : ''} of this signal were caught and set aside` }, `${x.echoes.length} echo${x.echoes.length > 1 ? 'es' : ''}`);
  return '';
}

// plain-words primer, shared by the card and the hit detail
function echoPrimer() {
  return h('details', { class: 'echo-primer small' }, h('summary', {}, 'What makes echoes, in plain words'),
    h('ul', {},
      h('li', {}, h('b', {}, 'Mirror image. '), 'The dongle splits the radio signal into two paths (I and Q) that should match exactly. They don’t quite, so every strong signal leaves a faint flipped copy the same distance on the other side of where the dongle is tuned. 25 to 40 dB down is normal. Our receiver makes it.'),
      h('li', {}, h('b', {}, 'Tuner image. '), 'The R820T tuner shifts everything down to 3.57 MHz before sampling. A strong signal about 7 MHz above the tuning can sneak in through the back door at a mirrored spot. Our receiver again.'),
      h('li', {}, h('b', {}, 'Intermod. '), 'Two strong signals at f1 and f2 mixing inside an overdriven receiver make new ones at 2×f1−f2 and 2×f2−f1. Nobody transmits those.'),
      h('li', {}, h('b', {}, 'Clipping. '), 'The dongle’s ADC has 256 levels. A handheld right next to the antenna drives it past the top and bottom, and the flattened waveform sprays junk across the whole window, copies of the real signal on neighbouring channels included. Turning the gain down helps unless the signal is overloading the tuner before the gain stage.'),
      h('li', {}, h('b', {}, 'Harmonics. '), 'A transmitter’s power amplifier also puts out a little at 2× and 3× its frequency (FRS 7 at 462.7125 gives 925.425 and 1388.1375 MHz). That one really is the radio. We can only check it if another dongle happens to be tuned there; we never pull the ISS or ADS-B radios off their jobs to look.'),
      h('li', {}, h('b', {}, 'Splatter and skirt. '), 'A strong signal spills into the channels next to it: the transmitter’s modulation and noise spreading sideways (splatter), plus a little from our own oscillator’s noise smearing it (reciprocal mixing). Up close it’s mostly the transmitter.')));
}

// one echo cause, explained
function echoCauseEl(c) {
  const [name] = ECHO_KIND[c.kind] || [c.kind];
  return h('div', { class: 'echo-cause' },
    h('div', { class: 'row gap wrap' }, h('b', {}, name), echoSide(c.side),
      h('span', { class: 'small muted' }, `parent ${mhz4(c.parent_hz)} MHz${c.parent2_hz ? ' and ' + mhz4(c.parent2_hz) : ''}${c.below_db ? ` · ${Math.round(c.below_db)} dB weaker` : ''}`)),
    h('p', { class: 'small' }, c.text));
}

// the readout on a strong signal's hit
function cleanBlock(x, { brief = false } = {}) {
  const r = x.clean; if (!r) return '';
  const rows = (r.products || []).map(p => h('tr', {},
    h('td', {}, (ECHO_KIND[p.kind] || [p.kind])[0], p.kind === 'skirt' ? ' ' + p.label : ''),
    h('td', { class: 'mono' }, mhz4(p.freq_hz)),
    h('td', { class: 'mono' }, p.at_floor ? `< ${Math.round(r.floor_dbc)}` : Math.round(p.dbc)),
    h('td', {}, echoSide(p.side))));
  return h('div', { class: 'clean' + (r.overloaded ? ' over' : '') },
    h('div', { class: 'row gap wrap' }, h('b', {}, 'How clean was the radio'), r.overloaded ? pill(`we were clipping ${r.clip_pct}%`, 'bad') : pill('no clipping', 'ok'),
      h('span', { class: 'small muted' }, `carrier ${r.carrier_dbfs} dBFS · we can see ${Math.round(-r.floor_dbc)} dB under it · ${r.frames} looks`)),
    h('p', { class: 'small' }, r.summary),
    brief ? '' : h('div', { class: 'tbl-wrap' }, h('table', { class: 'tbl small' },
      h('thead', {}, h('tr', {}, ...['What', 'MHz', 'dB under carrier', 'Who'].map(k => h('th', {}, k)))), h('tbody', {}, ...rows))),
    brief ? '' : h('ul', { class: 'small clean-notes' }, ...(r.products || []).filter(p => !p.at_floor).map(p => h('li', {}, p.text)),
      ...(r.harmonics || []).map(hc => h('li', {}, h('b', {}, `${hc.n === 2 ? '2nd' : '3rd'} harmonic, ${mhz4(hc.freq_hz)} MHz: `), hc.text))));
}

// ---------- hit detail ----------
{
  const orig = DETAIL.hit;
  DETAIL.hit = async (id) => {
    await orig(id);
    const x = (LIVE.hits || []).find(y => y.id === id);
    if (!x || !(x.echo_of || x.clean || x.echoes?.length)) return;
    const body = $('d-body'); if (!body) return;
    const kids = [];
    if (x.echo_of) kids.push(h('p', { class: 'small' }, 'This catch was kept, but it sits where a stronger signal makes echoes. Listen before you trust it.'), echoCauseEl(x.echo_of));
    if (x.echoes?.length) kids.push(h('p', { class: 'small' }, `While this signal was up, ${x.echoes.length} other opening${x.echoes.length > 1 ? 's were' : ' was'} traced back to it and set aside:`),
      ...x.echoes.map(e => h('div', { class: 'echo-ev' }, h('div', { class: 'small mono' }, `${mhz4(e.freq_hz)} ${e.name || ''} · ${Math.round(e.snr_db)} dB · ${e.action}${e.count > 1 ? ` · ${e.count}×` : ''}`), echoCauseEl(e))));
    if (x.clean) kids.push(cleanBlock(x));
    kids.push(echoPrimer(), h('p', { class: 'small muted' }, 'Echoes and overload ', mathHelp('echoes'), mathHelp('overload')));
    body.append(section('Echoes and how clean it was', ...kids));
  };
}

// ---------- the Scanner page card ----------
const EC = { at: 0 };
async function renderEchoes(force) {
  const el = $('sc-echoes'); if (!el) return;
  if (!force && Date.now() - EC.at < 8000) return;
  EC.at = Date.now();
  let ex;
  try { ex = await api('api/scanner/echoes'); } catch (e) { el.replaceChildren(h('h2', {}, 'Echoes'), h('div', { class: 'empty' }, 'Scanner unreachable: ' + e.message)); return; }
  const evs = ex.events || [], strong = ex.strong || [];
  const byKind = {};
  for (const e of evs) byKind[e.kind] = (byKind[e.kind] || 0) + e.count;
  el.replaceChildren(
    h('div', { class: 'row between wrap' }, h('h2', {}, 'Echoes ', mathHelp('echoes')),
      h('span', { class: 'small muted' }, evs.length ? Object.entries(byKind).map(([k, n]) => `${(ECHO_KIND[k] || [k])[0].toLowerCase()} ${n}`).join(' · ') : '')),
    h('p', { class: 'small muted' }, 'Openings the voice watch traced back to a stronger real signal: what each one was, which signal made it, and whether our receiver or the transmitter is to blame. They’re set aside, not recorded as separate radios.'),
    strong.length ? h('div', { class: 'echo-strong' }, h('h3', { class: 'small' }, 'Strong signals right now'),
      ...strong.slice(0, 4).map(s => {
        const w = (ex.windows || []).find(w => w.device === s.device && w.center_hz === s.center_hz);
        const ps = (w?.products || []).filter(p => p.parent_hz === s.freq_hz || p.parent2_hz === s.freq_hz);
        return h('div', { class: 'small' }, h('b', { class: 'mono' }, mhz4(s.freq_hz)), ` on ${s.device}, ${Math.round(s.snr_db)} dB. Expect echoes at `,
          ps.map(p => `${mhz4(p.freq_hz)} (${(ECHO_KIND[p.kind] || [p.kind])[0].toLowerCase()}${p.in_span ? '' : ', out of view'})`).join(', ') || 'nowhere in view', '.');
      })) : '',
    evs.length ? h('div', { class: 'echo-list' }, ...evs.slice(0, 15).map(e => h('details', { class: 'echo-ev' },
      h('summary', {}, h('span', { class: 'mono' }, fmtTimeS(e.t)), ' ', h('b', { class: 'mono' }, mhz4(e.freq_hz)), ' ', (ECHO_KIND[e.kind] || [e.kind])[0].toLowerCase(), ` of ${mhz4(e.parent_hz)}`,
        h('span', { class: 'small muted' }, ` · ${e.action}${e.count > 1 ? ` · ${e.count}×` : ''}`)),
      echoCauseEl(e))))
      : h('div', { class: 'empty' }, 'No echoes since the scanner started. Key up a handheld near the antenna and they’ll show here.'),
    echoPrimer());
}
if (typeof renderVoiceWatch === 'function') {
  const rvw = renderVoiceWatch;
  renderVoiceWatch = async (force) => { await rvw(force); renderEchoes(force); }; // eslint-disable-line no-global-assign
}
