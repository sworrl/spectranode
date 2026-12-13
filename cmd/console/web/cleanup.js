'use strict';
// Clean-up of weak voice clips (scanner cleanup.go, internal/voiceclean):
// the Listen dock's Original / Cleaned / Cleaned + boost switch, the
// "speech likely, buried in noise" chip on hit cards, and the Clean-up
// section of a hit's detail. The cleaned audio is a separate file; the
// original clip is never changed.

const CLEAN = {
  modes: [['orig', 'Original'], ['clean', 'Cleaned'], ['boost', 'Cleaned + boost']],
  mode() { try { return localStorage.getItem('sn_cleanmode') || 'orig'; } catch { return 'orig'; } },
  setMode(m) { try { localStorage.setItem('sn_cleanmode', m); } catch { } },
  idOf(url) { const m = /api\/scanner\/audio\/([0-9TZ]+-[0-9]+)\.(wav|flac|wav\.zst)/.exec(url || ''); return m ? m[1] : null; },
  hit(id) { return id ? (LIVE.hits || []).find(y => y.id === id) : null; },
  url(id, v) { return `api/scanner/cleanup/${encodeURIComponent(id)}/${v}`; },
  // what the clip player should actually load for this clip url
  src(url) {
    const id = this.idOf(url), x = this.hit(id), m = this.mode();
    return m !== 'orig' && x?.cleanup?.files?.[m] ? this.url(id, m) : url;
  },
  // switch the playing clip, keeping its place
  apply() {
    const a = AUDIO.clip, c = AUDIO.clipInfo; if (!c) return;
    const want = this.src(c.url), abs = new URL(want, location.href).href;
    if (a.src === abs) return;
    const t = a.currentTime, playing = !a.paused;
    a.src = want;
    const go = () => { try { a.currentTime = t; } catch { } if (playing) a.play().catch(() => { }); a.removeEventListener('loadedmetadata', go); };
    a.addEventListener('loadedmetadata', go);
    a.load();
  },
};

const CLEAN_HELP = 'Weak FM sounds like frying static because, below the FM threshold, the noise now and then spins the signal’s phase a full turn, ' +
  'and each turn comes out of the discriminator as a click. Every click has the same size and, after the radio’s filters, the same shape, so the station fits that shape and subtracts it, ' +
  'leaving the voice underneath. What is left is steadier hiss, which a speech-presence noise suppressor (OM-LSA, Cohen 2001/2003) turns down while keeping a little of it, so voices don’t warble. ' +
  'Then 750 µs de-emphasis (FM transmitters boost the treble; this undoes it, and with it most of the hiss) and the 300–3000 Hz voice band. “Boost” raises the speech and not the pauses (a voice detector decides which is which), adds a little presence around 2 kHz and gentle compression. Every cleaned clip plays at the same loudness. ' +
  'The original recording is kept as it was.';

function cleanSwitch() {
  const c = AUDIO.clipInfo; if (!c) return '';
  const id = CLEAN.idOf(c.url), x = CLEAN.hit(id), cu = x?.cleanup;
  if (!cu?.files || !Object.keys(cu.files).length) return '';
  const m = CLEAN.mode();
  return h('div', { class: 'cl-sw' },
    h('span', { class: 'small muted' }, 'Clean up'),
    h('div', { class: 'seg cl-seg', role: 'group', 'aria-label': 'Clean up' }, ...CLEAN.modes.filter(([k]) => k === 'orig' || cu.files[k]).map(([k, label]) =>
      h('button', { type: 'button', class: 'cl-b' + (m === k ? ' on' : ''), 'aria-pressed': String(m === k), onclick: () => { CLEAN.setMode(k); CLEAN.apply(); AUDIO.renderClip(); } }, label))),
    h('details', { class: 'cl-help' }, h('summary', { title: 'What does this do?' }, '?'),
      h('p', { class: 'small' }, CLEAN_HELP),
      h('p', { class: 'small muted' }, `This clip: ${cu.method || ''}. ${cu.clicks_per_s ? `${cu.clicks_per_s} clicks a second removed (${cu.click_energy_pct}% of the sound was clicks). ` : ''}${cu.source === 'iq' ? 'Demodulated again from the radio’s channel IQ.' : 'From the recorded audio.'}`)));
}

{ // the dock: load the chosen version, and draw the switch under the clip player
  const play = AUDIO.playClip.bind(AUDIO), render = AUDIO.renderClip.bind(AUDIO);
  AUDIO.playClip = (url, title, markers) => { play(url, title, markers); CLEAN.apply(); };
  // the dock redraws the clip area on every timeupdate: keep one switch
  // node per clip and mode, so an open "?" stays open
  let cache = { key: '', el: null };
  AUDIO.renderClip = () => {
    render();
    const el = $('au-clip'); if (!el || !AUDIO.clipInfo) return;
    const x = CLEAN.hit(CLEAN.idOf(AUDIO.clipInfo.url));
    const key = `${AUDIO.clipInfo.url}|${CLEAN.mode()}|${x?.cleanup?.at || ''}`;
    if (cache.key !== key) cache = { key, el: cleanSwitch() || null };
    if (cache.el && cache.el.parentNode !== el) el.append(cache.el);
  };
}

// chips for a hit card
function cleanChips(x) {
  const cu = x.cleanup; if (!cu) return '';
  const ev = cu.evidence || {};
  const out = [];
  if (cu.buried) out.push(h('span', { class: 'chip cl-buried', style: '--c:#e0a640', title: `The live voice check heard no clean voicing (${x.vad?.voiced_pct ?? 0}% voiced), but with the static's clicks taken out the speech evidence is ${ev.verdict}: ` +
    `statistical VAD ${ev.sohn_pct}% of frames, speech presence ${ev.spp_pct}%, syllable-rate modulation ${ev.syllabic}, steady pitch ${ev.pitch_run_pct}%.` }, 'speech likely, buried in noise'));
  if (cu.files?.clean) out.push(h('span', { class: 'cl-play', onclick: (e) => e.stopPropagation() }, playBtn(CLEAN.url(x.id, CLEAN.mode() === 'boost' && cu.files.boost ? 'boost' : 'clean'),
    `${fmtF(x.freq_hz)} ${x.name || ''} · cleaned · ${fmtDT(x.start)}`), h('span', { class: 'small muted' }, ' cleaned')));
  if (cu.used_text) out.push(h('span', { class: 'small muted', title: `whisper on the ${cu.chosen} version` }, ' text from the cleaned audio'));
  return out.length ? h('div', { class: 'cl-chips' }, ...out) : '';
}

{ // hit cards: a buried transmission shows as a card with the chips
  const orig = hitRow;
  hitRow = (x) => {
    const el = orig(x);
    const ch = cleanChips(x);
    if (ch && el) (el.querySelector('.hit-b') || el).append(ch);
    return el;
  };
}

function cleanSection(x, st) {
  const cu = x.cleanup;
  const run = h('button', { class: 'btn', type: 'button', onclick: async (e) => {
    e.target.disabled = true; e.target.textContent = 'queued…';
    try { await api('api/scanner/cleanup/' + encodeURIComponent(x.id), { method: 'POST' }); } catch (err) { e.target.textContent = 'failed: ' + err.message; return; }
    for (let i = 0; i < 60; i++) {
      await new Promise(r => setTimeout(r, 3000));
      try { const r = await api('api/scanner/cleanup/' + encodeURIComponent(x.id)); if (r.cleanup) { x.cleanup = r.cleanup; openDetail('hit', x.id); return; } } catch { }
    }
    e.target.textContent = 'still working';
  } }, cu ? 'Run again' : 'Clean up now');
  if (!cu) return section('Clean-up', h('p', { class: 'muted' }, st?.eligible ? 'Queued for the automatic clean-up (weak, long openings).' : 'Not cleaned: only weak openings (under 12 dB of quieting, 4 s or longer) are done automatically.'), run);
  const ev = cu.evidence || {};
  const rows = [
    ['Status', cu.status], ['From', cu.source === 'iq' ? 'the channel IQ, demodulated again' : 'the recorded audio'], ['Method', cu.method],
    ['Clicks', cu.clicks ? `${cu.clicks} removed, ${cu.clicks_per_s} a second; ${cu.click_energy_pct}% of the clip's energy was clicks` : 'none found'],
    ['Speech', ev.verdict ? `${ev.verdict}${cu.buried ? ' (buried in noise: the live voicing check missed it)' : ''} · score ${ev.score}` : null],
    ['Evidence', ev.verdict ? `statistical VAD ${ev.sohn_pct}% · speech presence ${ev.spp_pct}% · syllable-rate modulation ${ev.syllabic} · steady pitch ${ev.pitch_run_pct}%` : null],
    ['Whisper', cu.chosen ? `${cu.chosen} version${cu.used_text ? ', filled the empty transcript' : ''}` : (cu.variants?.length ? 'nothing credible in any version: the original result stands' : null)],
    ['Prompt', cu.prompt || null], ['Cost', `${cu.cpu_ms} ms (${cu.profile})`],
  ];
  const vt = cu.variants?.length ? h('table', { class: 'tbl small' }, h('tr', {}, ...['version', 'text', 'confidence', 'avg logprob', 'no-speech', ''].map(t => h('th', {}, t))),
    ...cu.variants.map(v => h('tr', {}, h('td', {}, v.variant), h('td', {}, v.text || h('span', { class: 'muted' }, v.verdict || 'empty')), h('td', {}, v.confidence?.toFixed(2) ?? ''),
      h('td', {}, v.avg_logprob?.toFixed(2) ?? ''), h('td', {}, v.no_speech?.toFixed(2) ?? ''), h('td', {}, v.credible ? '✓' : '')))) : '';
  const files = cu.files ? h('div', { class: 'row gap' }, ...Object.keys(cu.files).sort().map(v => h('span', {}, playBtn(CLEAN.url(x.id, v), `${fmtF(x.freq_hz)} · ${v} · ${fmtDT(x.start)}`), ' ',
    h('a', { href: CLEAN.url(x.id, v), download: `${x.id}-${v}.wav`, class: 'small' }, v)))) : '';
  return section('Clean-up', dl(rows), files, vt, h('p', { class: 'small muted' }, CLEAN_HELP), run);
}

{
  const orig = DETAIL.hit;
  DETAIL.hit = async (id) => {
    await orig(id);
    const x = (LIVE.hits || []).find(y => y.id === id);
    if (!x || x.digital || !x.audio) return;
    const body = $('d-body'); if (!body) return;
    const slot = h('div', { class: 'cl-slot' });
    body.append(slot);
    let st = null;
    if (!x.cleanup) { try { st = await api('api/scanner/cleanup/' + encodeURIComponent(id)); if (st.cleanup) x.cleanup = st.cleanup; } catch { } }
    if (!slot.isConnected) return;
    slot.replaceChildren(cleanSection(x, st));
  };
}

// "Clean live audio": the voice watch cleans a weak opening's live stream
// (scanner livecleanup.go: ±5 kHz re-demodulation and click subtraction,
// about 4 ms of delay; strong signals untouched)
const LIVECLEAN = { st: null, async load() { try { this.st = await api('api/scanner/liveclean'); } catch { this.st = null; } this.draw(); },
  async set(on) { try { this.st = await api('api/scanner/liveclean', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ on }) }); } catch (e) { AUDIO.msg('Couldn’t change it: ' + e.message); } this.draw(); },
  draw() {
    const host = $('au-radios'); if (!host) return;
    let el = $('au-liveclean');
    if (!el) { el = h('div', { id: 'au-liveclean', class: 'cl-sw' }); host.parentNode.insertBefore(el, host); }
    const st = this.st;
    if (!st) { el.replaceChildren(); return; }
    el.replaceChildren(
      h('label', { class: 'small', title: 'Weak repeaters (under 12 dB of quieting) are cleaned as you listen: the FM clicks that make the frying static are taken out. Strong signals play as they are.' },
        h('input', { type: 'checkbox', checked: st.on, onchange: (e) => this.set(e.target.checked) }), ' Clean live audio'),
      h('span', { class: 'small muted' }, st.on ? 'weak signals only · ~4 ms delay' : 'off: raw discriminator audio'));
  } };
{
  const dock = AUDIO.renderDock.bind(AUDIO);
  let asked = false;
  AUDIO.renderDock = () => { dock(); if (!asked && AUDIO.open) { asked = true; LIVECLEAN.load(); } else LIVECLEAN.draw(); };
}
