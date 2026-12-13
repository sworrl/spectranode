'use strict';
// Speakers: who's talking on the voice watch, how many different people a
// conversation had, and whether we've heard them before. The scanner does
// the math (cmd/scanner speakers.go, internal/voiceid); this page shows it
// and takes the owner's word: name someone, mark yourself, merge, split,
// "that's not them". Speaker data stays on the station and is only served
// on the local network.

const SPK = { list: [], status: null, self: [], queue: [], sel: new Set(), hitCache: new Map(), hitWant: new Set(), hitTimer: 0, focus: null };
const SPK_API = 'api/scanner/speakers';

// ---------- avatars ----------
function spkHue(id) { let x = 0; for (const c of String(id)) x = (x * 31 + c.charCodeAt(0)) >>> 0; return x % 360; }
function spkInitials(name) {
  const w = String(name || '?').replace(/[^\p{L}\p{N} ]/gu, ' ').trim().split(/\s+/);
  if (/^Unknown \d+$/.test(name)) return '?' + name.split(' ')[1];
  return ((w[0] || '?')[0] + (w.length > 1 ? w[w.length - 1][0] : '')).toUpperCase();
}
// b: {id, name, kind, picture}; size in px
function spkAvatar(b, size = 28) {
  const st = `--s:${size}px;--h:${spkHue(b?.id || '')}`;
  if (!b) return h('span', { class: 'spk-av unk', style: st, 'aria-hidden': 'true' }, '?');
  if (b.picture) return h('img', { class: 'spk-av', style: st, src: b.picture, alt: '', loading: 'lazy', decoding: 'async' });
  return h('span', { class: 'spk-av' + (b.kind === 'me' ? ' me' : ''), style: st, 'aria-hidden': 'true' }, spkInitials(b.name));
}
const spkPct = (p) => Math.round((p || 0) * 100) + '%';
const spkKindName = { me: 'Me', known: 'Known', unknown: 'Unknown', ignore: 'Ignored' };

// ---------- data ----------
async function spkLoad() {
  const d = await api(SPK_API);
  SPK.list = d.speakers || []; SPK.status = d.status; SPK.self = d.self_radios || [];
  return d;
}
async function spkLoadQueue() {
  const d = await api(SPK_API + '/queue');
  SPK.queue = d.turns || []; SPK.status = d.status;
  for (const k of [...SPK.sel]) if (!SPK.queue.some(t => t.key === k)) SPK.sel.delete(k);
}
async function spkPost(path, body) {
  return api(SPK_API + path, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) });
}

// assign turns, with an undo toast, then refresh what's on screen (the
// scanner re-adapts the speaker's model and re-ranks the queue in a moment)
async function spkAssign(keys, to, label) {
  if (!keys.length) return;
  try {
    const r = await spkPost('/assign', { keys, to });
    for (const k of keys) SPK.sel.delete(k);
    SPK.queue = SPK.queue.filter(t => !keys.includes(t.key));
    spkUndoToast(`${keys.length === 1 ? 'Clip' : keys.length + ' clips'} ${label}.`, r.undo);
    spkRefreshSoon();
  } catch (e) { toast('Couldn’t save that: ' + e.message, '#ed4245'); }
}
function spkUndoToast(msg, token) {
  const host = $('toasts') || document.body.appendChild(h('div', { id: 'toasts', class: 'toasts', 'aria-live': 'polite' }));
  const t = h('div', { class: 'toast spk-toast', style: '--c:#3ba55d' }, h('div', {}, msg),
    token ? h('button', { class: 'btn', type: 'button', onclick: async () => {
      t.remove();
      try { await spkPost('/undo', { token }); toast('Undone.'); spkRefreshSoon(); } catch (e) { toast('Couldn’t undo: ' + e.message, '#ed4245'); }
    } }, 'Undo') : '');
  host.prepend(t);
  setTimeout(() => t.classList.add('out'), 8000);
  setTimeout(() => t.remove(), 8600);
}
function spkRefreshSoon() {
  SPK.hitCache.clear();
  const go = () => { if (VIEWS.speakers?.on) VIEWS.speakers.reload(); spkFillChips(true); if (dlg.open && D.spkRefresh) D.spkRefresh(); };
  go(); setTimeout(go, 1500); setTimeout(go, 5000);
}

// ---------- the page ----------
view('speakers', {
  enter() {
    this.every(() => this.reload(), 15000);
    if (!this.keyed) { this.keyed = true; document.addEventListener('keydown', spkKeys); }
  },
  async reload() {
    try { await Promise.all([spkLoad(), spkLoadQueue()]); this.err = null; } catch (e) { this.err = e.message; }
    this.render();
  },
  render() {
    const el = $('spk-main'); if (!el) return;
    if (this.err) { el.replaceChildren(h('div', { class: 'card' }, h('div', { class: 'empty' }, 'Couldn’t reach the speaker data: ' + this.err))); return; }
    el.replaceChildren(spkHints(), spkQueueCard(), spkListCard(), spkSelfCard(), spkHowCard());
  },
});

// "probably you" suggestions; never a label until the owner says so
function spkHints() {
  let dismissed = [];
  try { dismissed = JSON.parse(localStorage.getItem('spk-hint-no') || '[]'); } catch { }
  const hs = SPK.list.filter(s => s.self_hint && s.kind !== 'me' && s.kind !== 'ignore' && !dismissed.includes(s.id));
  const mes = SPK.list.filter(s => s.kind === 'me');
  const two = mes.length > 1 ? h('div', { class: 'spk-hintrow' }, h('div', { class: 'row' }, ...mes.slice(0, 3).map(s => spkAvatar(s, 30))),
    h('div', { class: 'spk-hinttext' }, `${mes.length} speakers are marked as you. The voice can come out different from another spot or another radio. Merge them so every clip trains one model of you?`),
    h('div', { class: 'row gap wrap' }, h('button', { class: 'btn primary', type: 'button', onclick: async () => {
      let undo = null;
      for (const s of mes.slice(1)) undo = (await spkPost('/p/' + s.id + '/merge', { into: mes[0].id })).undo;
      spkUndoToast('Merged.', mes.length === 2 ? undo : null); spkRefreshSoon();
    } }, 'Merge into one'))) : null;
  if (!hs.length && !two) return '';
  return h('div', { class: 'card spk-hint' }, h('h2', {}, two && !hs.length ? 'You, twice' : 'Is this you?'), two,
    ...hs.slice(0, 3).map(s => h('div', { class: 'spk-hintrow' }, spkAvatar(s, 36),
      h('div', { class: 'spk-hinttext' }, h('b', {}, s.name), ` might be you: ${s.self_hint}. `, h('span', { class: 'muted' }, `${s.turns} clip${s.turns === 1 ? '' : 's'}, last ${s.last_heard ? ago(s.last_heard) : 'never'}.`)),
      h('div', { class: 'row gap wrap' },
        h('button', { class: 'btn primary', type: 'button', onclick: async () => { await spkPost('/p/' + s.id, { kind: 'me' }); toast('Marked as you.'); spkRefreshSoon(); } }, 'That’s me'),
        h('button', { class: 'btn', type: 'button', onclick: () => openDetail('speaker', s.id) }, 'Listen first'),
        h('button', { class: 'btn', type: 'button', onclick: () => { dismissed.push(s.id); try { localStorage.setItem('spk-hint-no', JSON.stringify(dismissed)); } catch { } VIEWS.speakers.render(); } }, 'Not me')))));
}

// one queue row: play, what and when, then the one-tap choices
function spkTurnRow(t, opts = {}) {
  const sel = SPK.sel.has(t.key);
  const choices = (t.sugg || []).filter(b => b.kind !== 'ignore' || b.p > 0.5).slice(0, 4);
  const row = h('div', { class: 'spk-q' + (sel ? ' sel' : ''), tabindex: '0', 'data-key': t.key, draggable: 'true', 'aria-label': `Clip ${fmtF(t.freq_hz)} ${fmtDT(t.start)}` },
    h('label', { class: 'spk-check', title: 'Select' }, h('input', { type: 'checkbox', checked: sel || null, onchange: (e) => { e.target.checked ? SPK.sel.add(t.key) : SPK.sel.delete(t.key); row.classList.toggle('sel', e.target.checked); spkBulkBar(); } })),
    h('div', { class: 'spk-qplay' }, t.audio ? playBtn('api/scanner/audio/' + encodeURIComponent(t.audio), `${fmtF(t.freq_hz)} · ${fmtDT(t.start)}`, t.segs > 1 ? [{ from: t.t0, to: t.t1, label: 'this voice' }] : undefined) : h('span', { class: 'small muted' }, 'no audio')),
    h('div', { class: 'spk-qbody' },
      h('div', { class: 'spk-qmeta small' }, h('b', { class: 'mono' }, fmtF(t.freq_hz)), ' ', t.name || '', h('span', { class: 'muted' }, ` · ${fmtDT(t.start)} · ${t.speech_s} s of speech${t.radio?.tone ? ' · ' + t.radio.tone : ''}${t.segs > 1 ? ` · part ${t.seg + 1} of ${t.segs}` : ''}`),
        ' ', h('a', { href: '#', class: 'small', onclick: (e) => { e.preventDefault(); openDetail('conv', t.conv); } }, 'conversation')),
      t.transcript ? h('div', { class: 'spk-qtx' }, '“' + t.transcript + '”') : '',
      t.self_hint ? h('div', { class: 'small spk-hintline' }, 'Might be you: ' + t.self_hint) : '',
      typeof spkCallHintLine === 'function' ? spkCallHintLine(t) : '',
      t.speaker && t.by === 'auto' ? h('div', { class: 'small muted' }, `Best guess ${t.speaker.name} at ${spkPct(t.p)}. Pick below to confirm or correct it.`) : '',
      h('div', { class: 'spk-choices' },
        ...choices.map((b, i) => h('button', { class: 'spk-choice', type: 'button', 'data-n': i + 1, title: `${b.name}: ${spkPct(b.p)} (voice ${b.voice_lo >= 0 ? '+' : ''}${b.voice_lo.toFixed(1)}, radio ${b.radio_lo >= 0 ? '+' : ''}${b.radio_lo.toFixed(1)}). Key ${i + 1}.`,
          onclick: (e) => { e.stopPropagation(); spkAssign(spkTargets(t.key), b.id, 'given to ' + b.name); } },
          spkAvatar(b, 26), h('span', { class: 'spk-cn' }, b.name), h('span', { class: 'spk-cp' }, spkPct(b.p)))),
        h('button', { class: 'spk-choice plain', type: 'button', title: 'Start a new speaker from this clip. Key N.', onclick: (e) => { e.stopPropagation(); spkAssign(spkTargets(t.key), 'new', 'made a new speaker'); } }, h('span', { class: 'spk-av plus', style: '--s:26px' }, '+'), h('span', { class: 'spk-cn' }, 'New speaker')),
        h('button', { class: 'spk-choice plain', type: 'button', title: 'Can’t tell who it is. Takes it off this list without teaching the model anything. Key U.', onclick: (e) => { e.stopPropagation(); spkAssign(spkTargets(t.key), 'unknown', 'left as unknown'); } }, h('span', { class: 'spk-cn' }, 'Unknown')),
        h('button', { class: 'spk-choice plain', type: 'button', title: 'Noise, a tone or a data burst: leave it out of everything. Key X.', onclick: (e) => { e.stopPropagation(); spkAssign(spkTargets(t.key), 'notvoice', 'marked not a voice'); } }, h('span', { class: 'spk-cn' }, 'Not a voice')))));
  row.addEventListener('focus', () => { SPK.focus = t.key; });
  spkDraggable(row, t.key);
  return row;
}
// the selection when the clip is in it, else just this clip
function spkTargets(key) { return SPK.sel.has(key) ? [...SPK.sel] : [key]; }

function spkQueueCard() {
  const q = SPK.queue;
  const st = SPK.status || {};
  return h('div', { class: 'card', id: 'spk-queue' },
    h('div', { class: 'row between' }, h('h2', {}, 'Waiting for you ', h('span', { class: 'small muted' }, q.length ? `${q.length} clip${q.length === 1 ? '' : 's'}` : '')),
      h('span', { class: 'small muted' }, 'Tap a face, press 1–9, or drag a clip onto a speaker')),
    st.waiting ? h('p', { class: 'small muted' }, st.waiting) : '',
    h('div', { id: 'spk-bulk', class: 'spk-bulk', hidden: true }),
    q.length ? h('div', { class: 'spk-qlist' }, ...q.map(t => spkTurnRow(t)))
      : h('div', { class: 'empty' }, st.turns ? 'Nothing waiting. Every clip has a speaker or you’ve looked at it.' : 'No voices yet. Clips from the voice watch show up here once they’ve been heard.'),
    h('p', { class: 'small muted' }, 'These are clips with no speaker yet, or where the best match is under 75%. Each choice you make teaches that speaker’s model, and the suggestions for the rest update a few seconds later.'));
}
function spkBulkBar() {
  const el = $('spk-bulk'); if (!el) return;
  const n = SPK.sel.size;
  el.hidden = !n;
  if (!n) return;
  const top = SPK.list.filter(s => s.kind !== 'ignore').slice(0, 6);
  el.replaceChildren(h('b', {}, `${n} selected`),
    ...top.map(s => h('button', { class: 'spk-choice', type: 'button', onclick: () => spkAssign([...SPK.sel], s.id, 'given to ' + s.name) }, spkAvatar(s, 22), h('span', { class: 'spk-cn' }, s.name))),
    h('button', { class: 'spk-choice plain', type: 'button', onclick: () => spkAssign([...SPK.sel], 'new', 'made a new speaker') }, h('span', { class: 'spk-cn' }, 'New speaker')),
    h('button', { class: 'spk-choice plain', type: 'button', onclick: () => spkAssign([...SPK.sel], 'notvoice', 'marked not a voice') }, h('span', { class: 'spk-cn' }, 'Not a voice')),
    h('button', { class: 'btn', type: 'button', onclick: () => { SPK.sel.clear(); VIEWS.speakers.render(); } }, 'Clear'));
}

function spkCard(s) {
  const card = h('button', { class: 'spk-card kind-' + s.kind, type: 'button', 'data-spk-drop': s.id, onclick: () => openDetail('speaker', s.id) },
    spkAvatar(s, 44),
    h('div', { class: 'spk-cbody' },
      h('div', { class: 'spk-cname' }, h('b', {}, s.name), s.kind !== 'unknown' ? pill(spkKindName[s.kind], s.kind === 'me' ? 'ok' : s.kind === 'ignore' ? '' : 'info') : ''),
      h('div', { class: 'small muted' }, `${s.turns} clip${s.turns === 1 ? '' : 's'} · ${s.conversations} conversation${s.conversations === 1 ? '' : 's'} · ${s.speech_s} s`),
      h('div', { class: 'small muted' }, s.last_heard ? `last heard ${ago(s.last_heard)}` : 'not heard yet', s.channels?.[0] ? ` · ${fmtF(s.channels[0].freq_hz)}${s.channels.length > 1 ? ` +${s.channels.length - 1}` : ''}` : '', s.radios?.length ? ` · ${s.radios.length} radio${s.radios.length === 1 ? '' : 's'}` : '')));
  return card;
}
function spkListCard() {
  const live = SPK.list.filter(s => s.kind !== 'ignore'), ign = SPK.list.filter(s => s.kind === 'ignore');
  return h('div', { class: 'card' },
    h('div', { class: 'row between' }, h('h2', {}, 'Speakers ', h('span', { class: 'small muted' }, `${live.length}`))),
    live.length ? h('div', { class: 'spk-grid' }, ...live.map(spkCard)) : h('div', { class: 'empty' }, 'No speakers yet.'),
    ign.length ? h('details', { class: 'small' }, h('summary', {}, `${ign.length} ignored`), h('div', { class: 'spk-grid' }, ...ign.map(spkCard))) : '',
    h('p', { class: 'small muted' }, 'A new voice that doesn’t match anyone well enough becomes “Unknown N”. Nobody gets a name unless you give it. Open a speaker to name them, mark them as you, add a picture, merge two that are the same person, or split off a clip that isn’t them.'));
}

function spkSelfCard() {
  const rows = SPK.self.map((r, i) => h('div', { class: 'spk-selfrow' }, h('span', { class: 'mono' }, fmtF(r.freq_hz)), h('span', {}, r.tone || 'any tone'), h('span', { class: 'muted small' }, r.note || ''),
    h('button', { class: 'btn', type: 'button', onclick: () => spkSaveSelf(SPK.self.filter((_, j) => j !== i)) }, 'Remove')));
  const f = h('input', { type: 'text', inputmode: 'decimal', placeholder: '462.7125', 'aria-label': 'Frequency in MHz', class: 'spk-in' });
  const tn = h('input', { type: 'text', placeholder: 'D654N or PL 110.9', 'aria-label': 'Tone or code', class: 'spk-in' });
  const nt = h('input', { type: 'text', placeholder: 'T801', 'aria-label': 'Note', class: 'spk-in' });
  return h('details', { class: 'card spk-self' }, h('summary', {}, h('h2', {}, 'Your radios')),
    h('p', { class: 'small muted' }, 'Frequencies and tones you transmit on yourself. Speakers heard this way get a “might be you” note, nothing more. Clips from your transmit tests (Tests page) count too.'),
    ...rows,
    h('form', { class: 'row gap wrap', onsubmit: (e) => { e.preventDefault(); const hz = Math.round(parseFloat(f.value) * 1e6); if (!(hz > 1e6)) { toast('Enter the frequency in MHz.', '#ed4245'); return; } spkSaveSelf([...SPK.self, { freq_hz: hz, tone: tn.value.trim(), note: nt.value.trim() }]); } },
      f, tn, nt, h('button', { class: 'btn', type: 'submit' }, 'Add')));
}
async function spkSaveSelf(radios) {
  try {
    const cur = await api(SPK_API + '/self');
    await api(SPK_API + '/self', { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ radios, hits: cur.hits || [] }) });
    SPK.self = radios; VIEWS.speakers.reload();
  } catch (e) { toast('Couldn’t save: ' + e.message, '#ed4245'); }
}

function spkHowCard() {
  const st = SPK.status || {}, u = st.ubm || {}, c = st.calibration || {};
  const keys = ['spk-features', 'spk-ubm', 'spk-score', 'spk-bic', 'spk-radio', 'spk-pitch', 'spk-results'];
  return h('div', { class: 'card' }, h('h2', {}, 'How it tells voices apart'),
    h('div', { class: 'spk-how' }, ...keys.map(k => h('button', { class: 'btn', type: 'button', onclick: () => openDetail('math', k) }, MATH_NOTES[k].short))),
    kv([
      ['Background model', u.k ? `${u.k} sound classes from ${u.frames?.toLocaleString()} frames of ${u.turns} clips, ${fmtDT(u.trained)}` : 'not trained yet'],
      ['Calibration', c.pairs ? `fitted on ${c.pairs} pairs you labelled` : 'the station’s measured default (label a few clips to replace it)'],
      ['Clips', `${st.turns ?? 0} turns, ${st.unassigned ?? 0} without a speaker${st.backlog ? `, ${st.backlog} still to read` : ''}`],
      ['Cost', st.extract_ms_per_s ? `${st.extract_ms_per_s} ms of CPU per second of audio, at the lowest priority` : null],
      ['Working on', st.busy || 'nothing right now'],
      ['Last problem', st.error || null],
    ]),
    h('p', { class: 'small muted' }, 'Speaker data stays on this station. It isn’t published on MQTT, isn’t in any export, and is only served to the local network.'),
    h('div', { class: 'row gap wrap' },
      h('button', { class: 'btn', type: 'button', onclick: async () => { await spkPost('/reprocess', { mode: 'recluster' }); toast('Regrouping every conversation. Your labels stay.'); spkRefreshSoon(); } }, 'Regroup conversations'),
      h('button', { class: 'btn', type: 'button', onclick: async () => { await spkPost('/reprocess', { mode: 'rescan' }); toast('Reading every clip on disk again. Your labels stay.'); spkRefreshSoon(); } }, 'Read all clips again')));
}

// ---------- keyboard: 1–9 picks a suggestion for the focused clip ----------
function spkKeys(e) {
  if (!VIEWS.speakers?.on || dlg.open || e.target.closest?.('input, textarea, select') || e.metaKey || e.ctrlKey || e.altKey) return;
  const row = e.target.closest?.('.spk-q'); if (!row) return;
  const key = row.dataset.key, t = SPK.queue.find(x => x.key === key); if (!t) return;
  const n = parseInt(e.key, 10);
  if (n >= 1 && n <= 9) {
    const b = row.querySelector(`.spk-choice[data-n="${n}"]`);
    if (b) { e.preventDefault(); spkFocusNext(row); b.click(); }
  } else if (e.key === 'n' || e.key === 'N') { e.preventDefault(); spkFocusNext(row); spkAssign(spkTargets(key), 'new', 'made a new speaker'); }
  else if (e.key === 'u' || e.key === 'U') { e.preventDefault(); spkFocusNext(row); spkAssign(spkTargets(key), 'unknown', 'left as unknown'); }
  else if (e.key === 'x' || e.key === 'X') { e.preventDefault(); spkFocusNext(row); spkAssign(spkTargets(key), 'notvoice', 'marked not a voice'); }
  else if (e.key === ' ') { e.preventDefault(); row.querySelector('input[type=checkbox]')?.click(); }
  else if (e.key === 'ArrowDown' || e.key === 'j') { e.preventDefault(); row.nextElementSibling?.focus(); }
  else if (e.key === 'ArrowUp' || e.key === 'k') { e.preventDefault(); row.previousElementSibling?.focus(); }
}
function spkFocusNext(row) {
  const next = row.nextElementSibling || row.previousElementSibling;
  if (next) setTimeout(() => { const el = document.querySelector(`.spk-q[data-key="${CSS.escape(next.dataset.key)}"]`); el?.focus(); }, 50);
}

// ---------- drag a clip onto a speaker ----------
// Desktop: HTML5 drag and drop. Touch: hold a clip half a second, then
// drag it (pointer events; the page scrolls normally until then). The
// buttons always work without dragging.
function spkDropTarget(x, y) { return document.elementFromPoint(x, y)?.closest?.('[data-spk-drop]'); }
function spkDraggable(row, key) {
  row.addEventListener('dragstart', (e) => {
    const keys = spkTargets(key);
    e.dataTransfer.setData('text/x-spk-keys', JSON.stringify(keys));
    e.dataTransfer.effectAllowed = 'move';
    document.body.classList.add('spk-dragging');
  });
  row.addEventListener('dragend', () => document.body.classList.remove('spk-dragging'));
  let timer = 0, ghost = null, start = null, last = null;
  const cancel = () => { clearTimeout(timer); timer = 0; start = null; };
  row.addEventListener('pointerdown', (e) => {
    if (e.pointerType === 'mouse' || e.target.closest('button, a, input, label')) return;
    start = { x: e.clientX, y: e.clientY };
    timer = setTimeout(() => {
      timer = 0;
      const keys = spkTargets(key);
      ghost = h('div', { class: 'spk-ghost' }, keys.length > 1 ? `${keys.length} clips` : (row.querySelector('.spk-qmeta b')?.textContent || 'clip'));
      ghost._keys = keys;
      document.body.append(ghost);
      document.body.classList.add('spk-dragging');
      navigator.vibrate?.(15);
      move(start.x, start.y);
    }, 500);
  });
  const move = (x, y) => {
    if (!ghost) return;
    ghost.style.transform = `translate(${x - 40}px, ${y - 46}px)`;
    const tgt = spkDropTarget(x, y);
    if (tgt !== last) { last?.classList.remove('spk-over'); tgt?.classList.add('spk-over'); last = tgt; }
  };
  row.addEventListener('pointermove', (e) => {
    if (timer && start && Math.hypot(e.clientX - start.x, e.clientY - start.y) > 10) cancel(); // a scroll, not a hold
    if (ghost) move(e.clientX, e.clientY);
  });
  row.addEventListener('touchmove', (e) => { if (ghost) e.preventDefault(); }, { passive: false });
  const end = (e) => {
    cancel();
    if (!ghost) return;
    const tgt = spkDropTarget(e.clientX, e.clientY), keys = ghost._keys;
    ghost.remove(); ghost = null; last?.classList.remove('spk-over'); last = null;
    document.body.classList.remove('spk-dragging');
    if (tgt) spkDropOn(tgt.dataset.spkDrop, keys);
  };
  row.addEventListener('pointerup', end);
  row.addEventListener('pointercancel', (e) => { if (ghost) end(e); else cancel(); });
}
function spkDropOn(id, keys) {
  const s = SPK.list.find(x => x.id === id);
  spkAssign(keys, id, 'given to ' + (s?.name || 'that speaker'));
}
document.addEventListener('dragover', (e) => {
  const tgt = e.target.closest?.('[data-spk-drop]');
  if (tgt && e.dataTransfer.types.includes('text/x-spk-keys')) { e.preventDefault(); e.dataTransfer.dropEffect = 'move'; tgt.classList.add('spk-over'); }
});
document.addEventListener('dragleave', (e) => e.target.closest?.('[data-spk-drop]')?.classList.remove('spk-over'));
document.addEventListener('drop', (e) => {
  const tgt = e.target.closest?.('[data-spk-drop]');
  if (!tgt) return;
  const raw = e.dataTransfer.getData('text/x-spk-keys'); if (!raw) return;
  e.preventDefault(); tgt.classList.remove('spk-over'); document.body.classList.remove('spk-dragging');
  spkDropOn(tgt.dataset.spkDrop, JSON.parse(raw));
});

// ---------- speaker chips on hit cards (views.js hitRow) ----------
function spkChips(x) {
  const el = h('div', { class: 'spk-chips', 'data-hit': x.id });
  if (SPK.hitCache.has(x.id)) spkFillOne(el, SPK.hitCache.get(x.id));
  else { SPK.hitWant.add(x.id); clearTimeout(SPK.hitTimer); SPK.hitTimer = setTimeout(() => spkFillChips(false), 250); }
  return el;
}
function spkChipEl(c) {
  const b = c.speaker;
  const name = b ? b.name : c.pending ? 'working out who' : 'someone';
  return h('button', { class: 'spk-chip' + (b ? '' : ' none'), type: 'button', title: b ? `${b.name}${c.by === 'auto' ? `, ${spkPct(c.p)} sure` : c.by === 'owner' ? ', you said so' : c.by === 'echo' ? ', same transmission on another channel' : ''}` : 'no speaker yet',
    onclick: (e) => { e.stopPropagation(); b ? openDetail('speaker', b.id) : openDetail('conv', c.conv); } },
    spkAvatar(b, 18), h('span', {}, name + (c.by === 'auto' && c.p < 0.75 ? '?' : '')));
}
function spkFillOne(el, chips) {
  if (!chips?.length) { el.replaceChildren(); return; }
  el.replaceChildren(...chips.map(spkChipEl), h('span', { class: 'spk-colon', 'aria-hidden': 'true' }, ':'));
}
// fetch chips for the hits on screen; all = refresh the ones already shown
async function spkFillChips(all) {
  const els = [...document.querySelectorAll('.spk-chips[data-hit]')];
  const ids = new Set(SPK.hitWant);
  if (all) for (const el of els) ids.add(el.dataset.hit);
  SPK.hitWant.clear();
  if (!ids.size) return;
  try {
    const d = await api(SPK_API + '/hits?ids=' + encodeURIComponent([...ids].slice(0, 400).join(',')));
    for (const id of ids) SPK.hitCache.set(id, d[id] || []);
  } catch { return; } // speaker data is LAN-only: off the LAN the chips just stay empty
  for (const el of document.querySelectorAll('.spk-chips[data-hit]')) if (ids.has(el.dataset.hit)) spkFillOne(el, SPK.hitCache.get(el.dataset.hit));
}
setInterval(() => { if (!document.hidden && document.querySelector('.spk-chips[data-hit]')) spkFillChips(true); }, 20000);

// the hit detail's Speakers section (views.js DETAIL.hit)
function spkSection(x) {
  const body = h('div', {}, h('div', { class: 'empty' }, 'Loading…'));
  (async () => {
    let chips = [];
    try { chips = (await api(SPK_API + '/hits?ids=' + encodeURIComponent(x.id)))[x.id] || []; } catch (e) { body.replaceChildren(h('p', { class: 'muted small' }, 'Speaker data is only available on the local network.')); return; }
    if (!chips.length) { body.replaceChildren(h('p', { class: 'muted small' }, 'No speaker for this one: too little speech, not a voice, or not looked at yet.')); return; }
    body.replaceChildren(...chips.map(c => h('div', { class: 'spk-hitline' }, spkChipEl(c),
      h('span', { class: 'small muted' }, c.by === 'auto' ? `${spkPct(c.p)} sure` : c.by === 'owner' ? 'you said so' : c.by === 'new' ? 'a new voice' : c.by === 'echo' ? 'echo of another channel' : 'no match yet'),
      chips.length > 1 ? h('span', { class: 'small muted' }, `${c.t0.toFixed(1)}–${c.t1.toFixed(1)} s`) : '')),
      h('p', { class: 'small' }, h('a', { href: '#', onclick: (e) => { e.preventDefault(); openDetail('conv', chips[0].conv); } }, 'Who spoke when in this conversation')));
  })();
  return section('Speakers', body);
}

// ---------- charts ----------
function spkBars(vals, labels, { w = 300, hgt = 90, title = '' } = {}) {
  const max = Math.max(1e-9, ...vals), bw = w / vals.length;
  return svg('svg', { viewBox: `0 0 ${w} ${hgt + 16}`, class: 'spk-chart', role: 'img', 'aria-label': title },
    ...vals.map((v, i) => svg('rect', { x: i * bw + 1, y: hgt - v / max * hgt, width: Math.max(1, bw - 2), height: v / max * hgt, class: 'spk-bar' }, svg('title', {}, `${labels[i]}: ${Math.round(v * 100)}%`))),
    ...labels.map((l, i) => i % 4 === 0 ? svg('text', { x: i * bw, y: hgt + 12, class: 'spk-axis' }, l) : null).filter(Boolean));
}
function spkLine(vals, x0, step, { w = 300, hgt = 90, title = '' } = {}) {
  const lo = Math.min(...vals), hi = Math.max(...vals), span = Math.max(1, hi - lo);
  const pts = vals.map((v, i) => `${(i / (vals.length - 1)) * w},${hgt - (v - lo) / span * (hgt - 6) - 3}`).join(' ');
  const ticks = [];
  for (let i = 0; i < vals.length; i += 5) ticks.push(svg('text', { x: (i / (vals.length - 1)) * w, y: hgt + 12, class: 'spk-axis' }, ((x0 + i * step) / 1000).toFixed(1) + 'k'));
  return svg('svg', { viewBox: `0 0 ${w} ${hgt + 16}`, class: 'spk-chart', role: 'img', 'aria-label': title }, svg('polyline', { points: pts, class: 'spk-lin' }), ...ticks);
}
// the voice map: rows are the background model's sound classes, columns c1…c12
function spkHeat(rows) {
  const cw = 18, ch = 12, w = cw * 12, hgt = ch * rows.length;
  const cells = [];
  rows.forEach((r, k) => r.forEach((v, d) => {
    const a = Math.min(1, Math.abs(v) / 2);
    cells.push(svg('rect', { x: d * cw, y: k * ch, width: cw - 1, height: ch - 1, class: v >= 0 ? 'spk-hp' : 'spk-hn', 'fill-opacity': (0.12 + 0.88 * a).toFixed(2) }, svg('title', {}, `sound class ${k + 1}, c${d + 1}: ${v > 0 ? '+' : ''}${v} σ`)));
  }));
  return svg('svg', { viewBox: `0 0 ${w} ${hgt}`, class: 'spk-heat', role: 'img', 'aria-label': 'Voice map' }, ...cells);
}

// ---------- detail: one speaker ----------
DETAIL.speaker = async (id) => {
  const d = await api(SPK_API + '/p/' + encodeURIComponent(id));
  if (d.merged_into) return DETAIL.speaker(d.merged_into);
  if (!SPK.list.length) try { await spkLoad(); } catch { }
  const s = d.speaker;
  D.spkRefresh = () => { if (location.hash.startsWith('#d/speaker/')) DETAIL.speaker(id).catch(() => { }); };
  $('d-title').replaceChildren(spkAvatar(s, 26), ' ', s.name, s.kind !== 'unknown' ? ' ' : '', s.kind !== 'unknown' ? pill(spkKindName[s.kind], s.kind === 'me' ? 'ok' : 'info') : '');
  const name = h('input', { type: 'text', value: s.label || '', placeholder: s.name, maxlength: '60', 'aria-label': 'Name', class: 'spk-in wide' });
  const notes = h('textarea', { rows: '2', placeholder: 'Notes (who, which radio, anything)', 'aria-label': 'Notes', class: 'spk-in wide' }, s.notes || '');
  const kinds = h('div', { class: 'seg', role: 'group', 'aria-label': 'Kind' }, ...['me', 'known', 'unknown', 'ignore'].map(k =>
    h('button', { type: 'button', class: s.kind === k ? 'on' : '', 'aria-pressed': String(s.kind === k), onclick: async () => { await spkSave(id, { kind: k }); } }, k === 'me' ? 'This is me' : spkKindName[k])));
  const others = SPK.list.filter(x => x.id !== id);
  const mergeSel = h('select', { class: 'spk-in', 'aria-label': 'Merge into' }, h('option', { value: '' }, 'Same person as…'), ...others.map(o => h('option', { value: o.id }, o.name)));
  const ed = d.f0_edges || [];
  const f0lab = (d.f0_hist || []).map((_, i) => Math.round(Math.sqrt(ed[i] * ed[i + 1])) + '');
  const radios = s.radios || [];
  $('d-body').replaceChildren(h('div', { class: 'd-grid' },
    section('Who', h('div', { class: 'spk-who' },
      h('div', { class: 'spk-pic' }, spkAvatar(s, 96),
        h('div', { class: 'row gap wrap' }, h('button', { class: 'btn', type: 'button', onclick: () => spkPickPicture(id) }, s.picture ? 'Change picture' : 'Add picture'),
          s.picture ? h('button', { class: 'btn', type: 'button', onclick: async () => { await api(SPK_API + '/p/' + id + '/picture', { method: 'DELETE' }); spkRefreshSoon(); } }, 'Remove') : '')),
      h('form', { class: 'spk-form', onsubmit: async (e) => { e.preventDefault(); await spkSave(id, { label: name.value, notes: notes.value }); } },
        h('label', { class: 'small muted' }, 'Name'), name, h('label', { class: 'small muted' }, 'Notes'), notes,
        h('div', {}, h('button', { class: 'btn primary', type: 'submit' }, 'Save')), kinds,
        h('p', { class: 'small muted' }, '“Ignore” keeps recognising them but hides them from the list and the queue.'))),
      s.self_hint ? h('p', { class: 'small spk-hintline' }, 'Might be you: ' + s.self_hint + '.') : '', typeof spkCallHintLine === 'function' ? spkCallHintLine(s) : ''),
    section('Heard', dl([['First', s.first_heard ? fmtFull(s.first_heard) : null], ['Last', s.last_heard ? fmtFull(s.last_heard) + ` (${ago(s.last_heard)})` : null],
      ['Clips', `${s.turns} in ${s.conversations} conversation${s.conversations === 1 ? '' : 's'}, ${s.speech_s} s of speech, ${s.owner_labels} labelled by you`],
      ['Channels', s.channels.length > 1 ? h('div', { class: 'spk-chans' }, ...s.channels.map(c => h('div', { class: 'spk-chan' },
        h('span', {}, `${fmtF(c.freq_hz)}${c.name ? ' ' + c.name : ''} (${c.n})`),
        h('button', { class: 'btn', type: 'button', title: 'Move every clip of theirs on this channel to a new speaker (to undo a wrong merge)',
          onclick: () => { const keys = (d.turns || []).filter(t => t.freq_hz === c.freq_hz).map(t => t.key); if (keys.length && confirm(`Move ${keys.length} clip${keys.length === 1 ? '' : 's'} on ${fmtF(c.freq_hz)} to a new speaker?`)) spkAssign(keys, 'new', 'moved to a new speaker'); } }, 'Split off'))))
        : s.channels.map(c => `${fmtF(c.freq_hz)}${c.name ? ' ' + c.name : ''} (${c.n})`).join(', ')]]),
      s.similar?.length ? h('div', {}, h('p', { class: 'small muted' }, 'Sounds most like, or heard on the same radio:'), ...s.similar.map(b => h('div', { class: 'spk-hitline' },
        h('button', { class: 'spk-chip', type: 'button', onclick: () => openDetail('speaker', b.id) }, spkAvatar(b, 18), h('span', {}, b.name)),
        h('span', { class: 'small muted' }, `${spkPct(b.p)} (voice ${b.voice_lo.toFixed(1)}, radio ${b.radio_lo.toFixed(1)})`),
        b.same_radio ? pill('same radio', 'info') : '',
        h('button', { class: 'btn', type: 'button', onclick: () => spkMerge(id, b.id, b.name) }, 'Same person')))) : '',
      h('div', { class: 'row gap wrap' }, mergeSel, h('button', { class: 'btn', type: 'button', onclick: () => mergeSel.value && spkMerge(id, mergeSel.value, mergeSel.selectedOptions[0].textContent) }, 'Merge'))),
    section('Voice', h('p', { class: 'small muted' }, `Pitch ${d.f0_hz ? Math.round(d.f0_hz) + ' Hz' : '—'} (median of ${d.voiced_s} s with a pitch) · jitter ${d.jitter_pct ?? '—'}% · shimmer ${d.shimmer_db ?? '—'} dB · formants ${(d.formants_hz || []).map(f => f ? Math.round(f) : '—').join(' / ')} Hz `, mathHelp('spk-pitch')),
      d.voiced_s ? spkBars(d.f0_hist, f0lab, { title: 'Pitch histogram' }) : h('p', { class: 'muted small' }, 'No pitch measured yet.'),
      h('p', { class: 'small muted' }, 'How often each pitch (Hz) came up. A lower, narrower hump is a steadier, deeper voice.'),
      (d.ltas_db || []).some(v => v) ? spkLine(d.ltas_db, d.ltas_lo_hz + 50, d.ltas_step_hz, { title: 'Long-term spectrum' }) : '',
      h('p', { class: 'small muted' }, `Long-term average spectrum, 300–3000 Hz: where this voice (and the radio) puts its energy. Tilt ${d.tilt_db_oct} dB per octave.`)),
    section('Voice map', d.shift ? spkHeat(d.shift) : h('p', { class: 'muted small' }, 'Builds once the background model exists.'),
      h('p', { class: 'small muted' }, 'Each row is one kind of sound the background model learned from everyone (vowel-like, hiss-like…); each column is one cepstral coefficient. Orange: this speaker sits above the average voice there, blue: below, strength in standard deviations. This shift is what the likelihood ratio scores. ', mathHelp('spk-ubm'))),
    section('Radios', radios.length ? h('table', { class: 'tbl small' }, h('tr', {}, h('th', {}, 'Tone'), h('th', {}, 'Offset'), h('th', {}, 'Deviation'), h('th', {}, 'Tilt'), h('th', {}, 'Clips')),
      ...radios.map(r => h('tr', {}, h('td', {}, r.tone || 'none'), h('td', { class: 'mono' }, r.ppm != null ? `${r.ppm > 0 ? '+' : ''}${r.ppm} ppm` : '—'), h('td', { class: 'mono' }, r.dev_rms_hz != null ? Math.round(r.dev_rms_hz) + ' Hz' : '—'), h('td', { class: 'mono' }, r.tilt_db_oct + ' dB/oct'), h('td', { class: 'mono' }, r.n)))) : h('p', { class: 'muted small' }, 'No radio measurements.'),
      h('p', { class: 'small muted' }, 'The transmitter’s own fingerprint, separate from the voice: how far off frequency it is, how hard it deviates, its tone or code. ', mathHelp('spk-radio')))),
    section('Clips', h('div', { class: 'spk-turns' }, ...(d.turns || []).map(t => spkDetailTurn(t, id)))));
};
function spkDetailTurn(t, id) {
  return h('div', { class: 'spk-turn' },
    t.audio ? playBtn('api/scanner/audio/' + encodeURIComponent(t.audio), `${fmtF(t.freq_hz)} · ${fmtDT(t.start)}`) : h('span', { class: 'spk-noaudio small muted' }, '—'),
    h('div', { class: 'spk-tbody' },
      h('div', { class: 'small' }, h('b', { class: 'mono' }, fmtF(t.freq_hz)), ' ', h('span', { class: 'muted' }, `${fmtDT(t.start)} · ${t.speech_s} s · ${t.by === 'owner' ? 'you said so' : t.by === 'echo' ? 'echo' : t.by === 'new' ? 'first heard here' : spkPct(t.p)}${t.radio?.tone ? ' · ' + t.radio.tone : ''}`),
        ' ', h('a', { href: '#', onclick: (e) => { e.preventDefault(); openDetail('conv', t.conv); } }, 'conversation')),
      t.transcript ? h('div', { class: 'spk-qtx' }, '“' + t.transcript + '”') : ''),
    h('div', { class: 'spk-tact' },
      t.by !== 'owner' ? h('button', { class: 'btn', type: 'button', title: 'Confirm: this is them', onclick: () => spkAssign([t.key], id, 'confirmed') }, 'Yes, them') : '',
      h('button', { class: 'btn', type: 'button', title: 'That’s not them: take this clip off and teach the model', onclick: async () => {
        try { const r = await spkPost('/reject', { key: t.key, speaker: id }); spkUndoToast('Taken off. It’s back in the queue.', r.undo); spkRefreshSoon(); } catch (e) { toast(e.message, '#ed4245'); }
      } }, 'Not them'),
      h('button', { class: 'btn', type: 'button', title: 'Split this clip off into a new speaker', onclick: () => spkAssign([t.key], 'new', 'split off into a new speaker') }, 'Split off')));
}
async function spkSave(id, body) {
  try { const r = await spkPost('/p/' + id, body); spkUndoToast('Saved.', r.undo); spkRefreshSoon(); } catch (e) { toast('Couldn’t save: ' + e.message, '#ed4245'); }
}
async function spkMerge(from, into, name) {
  if (!confirm(`Merge into ${name}? Their clips and labels move over. You can undo it from the note that pops up.`)) return;
  try { const r = await spkPost('/p/' + from + '/merge', { into }); spkUndoToast('Merged into ' + name + '.', r.undo); spkRefreshSoon(); openDetail('speaker', into); } catch (e) { toast(e.message, '#ed4245'); }
}

// ---------- picture: pick, crop to a circle, shrink to 256 px, upload ----------
function spkPickPicture(id) {
  const inp = h('input', { type: 'file', accept: 'image/*', hidden: true });
  inp.onchange = () => { const f = inp.files?.[0]; inp.remove(); if (f) spkCrop(id, f); };
  document.body.append(inp); inp.click();
}
async function spkCrop(id, file) {
  let img;
  try { img = await createImageBitmap(file, { imageOrientation: 'from-image' }); } catch { try { img = await createImageBitmap(file); } catch { toast('That picture couldn’t be opened.', '#ed4245'); return; } }
  const V = 280, cv = h('canvas', { width: V * 2, height: V * 2, class: 'spk-cropcv', 'aria-label': 'Drag to move, use the slider to zoom' });
  const g = cv.getContext('2d');
  const base = Math.max(V / img.width, V / img.height);
  let zoom = 1, ox = 0, oy = 0;
  const draw = () => {
    const s = base * zoom, w = img.width * s, hh = img.height * s;
    ox = Math.min(0, Math.max(V - w, ox)); oy = Math.min(0, Math.max(V - hh, oy));
    g.setTransform(2, 0, 0, 2, 0, 0);
    g.clearRect(0, 0, V, V); g.drawImage(img, ox, oy, w, hh);
    g.fillStyle = 'rgba(0,0,0,.45)'; g.beginPath(); g.rect(0, 0, V, V); g.arc(V / 2, V / 2, V / 2 - 2, 0, Math.PI * 2, true); g.fill('evenodd');
  };
  { const s = base, w = img.width * s, hh = img.height * s; ox = (V - w) / 2; oy = (V - hh) / 2; }
  let drag = null;
  cv.addEventListener('pointerdown', (e) => { drag = { x: e.clientX, y: e.clientY, ox, oy }; cv.setPointerCapture(e.pointerId); });
  cv.addEventListener('pointermove', (e) => { if (!drag) return; const k = V / cv.getBoundingClientRect().width; ox = drag.ox + (e.clientX - drag.x) * k; oy = drag.oy + (e.clientY - drag.y) * k; draw(); });
  cv.addEventListener('pointerup', () => { drag = null; });
  const zs = h('input', { type: 'range', min: '1', max: '4', step: '0.01', value: '1', 'aria-label': 'Zoom', class: 'spk-zoom' });
  zs.oninput = () => { const c = V / 2, s0 = base * zoom; zoom = +zs.value; const s1 = base * zoom; ox = c - (c - ox) * s1 / s0; oy = c - (c - oy) * s1 / s0; draw(); };
  const box = h('dialog', { class: 'spk-cropdlg' }, h('h3', {}, 'Crop the picture'), cv, zs,
    h('p', { class: 'small muted' }, 'Drag to move, slide to zoom. It’s saved at 256 × 256 on this station only.'),
    h('div', { class: 'row gap' }, h('button', { class: 'btn', type: 'button', onclick: () => box.close() }, 'Cancel'),
      h('button', { class: 'btn primary', type: 'button', onclick: async () => { await spkUploadCrop(id, img, ox, oy, base * zoom, V); box.close(); } }, 'Save')));
  box.addEventListener('close', () => box.remove());
  document.body.append(box); box.showModal(); draw();
}
async function spkUploadCrop(id, img, ox, oy, s, V) {
  const out = document.createElement('canvas'); out.width = out.height = 256;
  const g = out.getContext('2d'), k = 256 / V;
  g.imageSmoothingQuality = 'high';
  g.drawImage(img, ox * k, oy * k, img.width * s * k, img.height * s * k);
  const enc = (type, q) => new Promise(r => out.toBlob(r, type, q));
  let blob = null;
  for (const q of [0.86, 0.75, 0.6]) { // WebP where the browser can encode it, else JPEG; 256 KB at most
    blob = await enc('image/webp', q);
    if (!blob || blob.type !== 'image/webp') blob = await enc('image/jpeg', q);
    if (blob && blob.size <= 250 * 1024) break;
  }
  try {
    await api(SPK_API + '/p/' + id + '/picture', { method: 'PUT', headers: { 'Content-Type': blob.type }, body: blob });
    toast('Picture saved.'); spkRefreshSoon();
  } catch (e) { toast('Couldn’t save the picture: ' + e.message, '#ed4245'); }
}

// ---------- detail: one conversation, who spoke when ----------
DETAIL.conv = async (conv) => {
  const d = await api(SPK_API + '/conv/' + encodeURIComponent(conv));
  if (!SPK.list.length) try { await spkLoad(); } catch { }
  D.spkRefresh = () => { if (location.hash.startsWith('#d/conv/')) DETAIL.conv(conv).catch(() => { }); };
  const turns = d.turns || [];
  const t0 = turns.length ? Math.min(...turns.map(t => +new Date(t.start) + t.t0 * 1000)) : 0;
  const t1 = turns.length ? Math.max(...turns.map(t => +new Date(t.start) + Math.max(t.t1, t.duration_s || 0) * 1000)) : 1;
  const span = Math.max(1000, t1 - t0);
  const lanes = [...(d.speakers || [])];
  if (turns.some(t => !t.speaker && !t.not_voice)) lanes.push(null);
  const laneOf = (t) => t.speaker ? lanes.findIndex(l => l && l.id === t.speaker.id) : lanes.length - 1;
  const first = turns[0];
  $('d-title').replaceChildren('Conversation', first ? ` · ${fmtF(first.freq_hz)} · ${fmtDT(first.start)}` : '');
  const n = d.distinct, unsure = d.unsure;
  const say = n ? `${n} ${n === 1 ? 'person' : 'different people'}${unsure ? `, plus ${unsure} clip${unsure === 1 ? '' : 's'} nobody’s sure about` : ''}` : unsure ? `${unsure} clip${unsure === 1 ? '' : 's'}, no speaker yet` : 'no voices';
  const tl = h('div', { class: 'spk-tl', role: 'img', 'aria-label': 'Who spoke when' },
    ...lanes.map((l, i) => h('div', { class: 'spk-lane' },
      h('div', { class: 'spk-lname' }, spkAvatar(l, 20), h('span', {}, l ? l.name : 'not sure')),
      h('div', { class: 'spk-ltrack' }, ...turns.filter(t => !t.not_voice && laneOf(t) === i).map(t => {
        const a = +new Date(t.start) + t.t0 * 1000, b = +new Date(t.start) + t.t1 * 1000;
        return h('button', { class: 'spk-tlbar' + (t.echo_of ? ' echo' : ''), type: 'button', style: `left:${(a - t0) / span * 100}%;width:${Math.max(1.2, (b - a) / span * 100)}%;--h:${spkHue(l?.id || '')}`,
          title: `${l ? l.name : 'not sure'} · ${fmtTimeS(a)} · ${t.speech_s} s${t.transcript ? ' · “' + t.transcript + '”' : ''}`,
          onclick: () => document.getElementById('spk-line-' + t.key)?.scrollIntoView({ block: 'nearest', behavior: matchMedia('(prefers-reduced-motion: reduce)').matches ? 'auto' : 'smooth' }) });
      })))),
    h('div', { class: 'spk-taxis small muted' }, h('span', {}, fmtTimeS(t0)), h('span', {}, `${Math.round(span / 1000)} s`), h('span', {}, fmtTimeS(t1))));
  const lines = turns.filter(t => !t.not_voice).map(t => h('div', { class: 'spk-line', id: 'spk-line-' + t.key },
    spkAvatar(t.speaker, 28),
    h('div', { class: 'spk-lbody' },
      h('div', {}, h('b', { class: 'spk-who-n' }, (t.speaker ? t.speaker.name : 'Someone') + (t.by === 'auto' && t.p < 0.75 ? '?' : '') + ':'), ' ',
        t.seg === 0 && t.transcript ? h('span', { class: 'spk-said' }, t.transcript) : h('span', { class: 'muted' }, t.seg > 0 ? '(same transmission, second voice)' : '(no words caught)')),
      h('div', { class: 'small muted' }, `${fmtTimeS(+new Date(t.start) + t.t0 * 1000)} · ${t.speech_s} s${t.by === 'auto' ? ' · ' + spkPct(t.p) + ' sure' : t.by === 'owner' ? ' · you said so' : t.by === 'echo' ? ' · echo of another channel' : t.by === 'new' ? ' · a new voice' : t.pending ? ' · not grouped yet' : ''}`,
        t.audio ? ' ' : '', t.audio ? playBtn('api/scanner/audio/' + encodeURIComponent(t.audio), `${fmtF(t.freq_hz)} · ${fmtDT(t.start)}`) : ''),
      !t.echo_of && t.by !== 'owner' ? h('div', { class: 'spk-choices' },
        ...(t.sugg || []).slice(0, 3).map((b, i) => h('button', { class: 'spk-choice', type: 'button', onclick: () => spkAssign([t.key], b.id, 'given to ' + b.name) }, spkAvatar(b, 22), h('span', { class: 'spk-cn' }, b.name), h('span', { class: 'spk-cp' }, spkPct(b.p)))),
        h('button', { class: 'spk-choice plain', type: 'button', onclick: () => spkAssign([t.key], 'new', 'made a new speaker') }, h('span', { class: 'spk-cn' }, 'New speaker')),
        t.speaker ? h('button', { class: 'spk-choice plain', type: 'button', onclick: async () => { const r = await spkPost('/reject', { key: t.key, speaker: t.speaker.id }); spkUndoToast('Taken off.', r.undo); spkRefreshSoon(); } }, h('span', { class: 'spk-cn' }, 'Not ' + t.speaker.name)) : '') : '')));
  const other = (d.other || []).map(o => h('div', { class: 'small muted' }, `${fmtTimeS(o.start)} · ${o.duration_s} s · ${o.why}`, o.transcript ? ` · “${o.transcript}”` : ''));
  $('d-body').replaceChildren(
    h('p', {}, h('b', {}, say), '. ', h('span', { class: 'small muted' }, 'Each transmission is taken as one person unless the voice changes inside it; then turns are grouped by how alike they sound and which radio they came from. '), mathHelp('spk-bic')),
    turns.length ? tl : '', h('div', { class: 'spk-lines' }, ...lines),
    other.length ? h('details', { class: 'small' }, h('summary', {}, `${other.length} more transmission${other.length === 1 ? '' : 's'} in this conversation with no speaker`), ...other) : '');
};

// ---------- the math, in plain words (opens from the "?" buttons) ----------
Object.assign(MATH_NOTES, {
  'spk-features': {
    short: 'What it listens to', title: 'Speaker features: MFCCs from the voiced frames',
    what: 'Every 10 ms the clip is cut into a 25 ms slice, shaped by a Hamming window so the edges don’t click, and turned into a spectrum with an FFT. That spectrum is squeezed into 20 bands spaced like the ear hears pitch (the mel scale) between 300 and 3000 Hz, which is all narrowband FM carries. The log of those band energies goes through a cosine transform (DCT), giving 12 numbers per slice, the mel-frequency cepstral coefficients. They describe the shape of the vocal tract, not the words. Their change from slice to slice (deltas) adds 12 more. Only slices with speech are kept: the likelihood-ratio voice detector has to hear signal, and YIN has to find a pitch within 200 ms, which keeps FM noise bursts and squelch tails out.',
    math: 'pre-emphasis y[n] = x[n] − 0.97·x[n−1]; mel(f) = 2595·log10(1 + f/700); c_i = Σ_j √(2/20)·cos(π·i·(j+½)/20)·log E_j; Δc_t = Σ_k k·(c_{t+k} − c_{t−k}) / 10',
    why: 'Each radio colours the sound its own way (its microphone, its pre-emphasis, our receiver). A fixed colouring multiplies the spectrum, so in the log-cepstrum it becomes a constant added to every slice. Subtracting the clip’s average cepstrum (cepstral mean normalization) removes it, so voices get compared and radios don’t. Dividing by each clip’s spread as well (full CMVN) measured worse on this station’s 2–5 s clips: 12.9% equal error rate against 9.9%, because a short clip’s own spread is mostly noise. So the mean comes off and the spread stays.',
    cost: 'About 6 ms of one core per second of audio on the station VM, at the lowest priority, after the clip is saved. Stored as 24 bytes per 10 ms of speech.',
    here: 'Every voice-watch clip with at least 0.6 s of speech. NOAA Weather Radio (a synthetic voice) and broadcast stations are left out.',
  },
  'spk-ubm': {
    short: 'Background model', title: 'The background model (GMM-UBM) and MAP adaptation',
    what: 'All the speech the station has heard is fitted with a mixture of Gaussian bells in the 24-dimensional feature space, by expectation–maximization: guess which bell each slice belongs to, move each bell to the middle of its slices, repeat. Each bell ends up standing for a kind of sound, averaged over everyone: the universal background model. A speaker’s model is that same mixture with each bell nudged toward where this person says that sound.',
    math: 'MAP: μ′_k = (Σ_t γ_tk·x_t + r·μ_k) / (Σ_t γ_tk + r), r = 6. A sound used a lot moves all the way; one never used stays at the average.',
    why: 'Two or three seconds of speech is far too little to fit a model from scratch. Starting from “everyone” and only moving what the clip actually shows makes a short clip usable. The bells grow in number with the data: 8 now (more overfit on this little speech; measured EER 10% at 8 against 13% at 16 sound classes), 16 past 40 000 frames, 32 past 150 000.',
    cost: 'Training takes about 0.2 s per 10 000 frames and runs when the speech heard grows by 30%, and daily.',
    here: 'Retrained on the station’s own clips, never on outside data. At most 300 frames per clip go in, so one long talker can’t become “everyone”.',
  },
  'spk-score': {
    short: 'Same person?', title: 'Scoring: likelihood ratio, s-norm, calibration',
    what: 'To ask whether two stretches are the same person, each one’s model scores the other one’s slices against the background model: how much better “this speaker” explains them than “anyone”. That number drifts with clip length and noise, so it is compared with how the same models score a cohort of other voices (s-norm), which puts every pair on one scale. A second, independent view is the BIC similarity of the two stretches’ covariance (see the BIC note). The two are added and turned into a probability by logistic regression.',
    math: 'LLR = (1/T)·Σ_t [log p(x_t|speaker) − log p(x_t|UBM)]; s′ = ½·[(s − μ_model)/σ_model + (s − μ_test)/σ_test]; fused = s′ + 5·(−ΔBIC/N); P(same) = 1/(1 + e^−(2.3·fused − 2.4))',
    why: 'An open set: anyone can key up. A new voice that doesn’t reach 50% against anyone becomes a new “Unknown N” speaker instead of being forced onto the closest match. Your labels refit the calibration (each labelled clip against its own speaker with that clip taken out, and against the others), so the percentages follow this station’s voices.',
    cost: 'Two likelihood ratios and a BIC per comparison, under a millisecond.',
    here: 'Linking a conversation’s groups to known speakers, suggestions in the queue, and the “sounds most like” list.',
  },
  'spk-bic': {
    short: 'How many people', title: 'Speaker changes and counting people (BIC)',
    what: 'Push-to-talk means one transmission is nearly always one person, which is a huge head start. Inside a long transmission the Bayesian information criterion still looks for a change: model the slices as one Gaussian or as two, and see whether the second Gaussian pays for its extra parameters. A change only counts if the speaker scores agree at long odds (e⁴ to 1 against, the one-transmission prior). Then a conversation’s turns are grouped bottom-up: the two most alike merge first, voice and radio together, until the next merge would join people the odds say are different. The groups left are the people.',
    math: 'ΔBIC = ½·[N·log|Σ| − N₁·log|Σ₁| − N₂·log|Σ₂|] − λ·½·(d + d(d+1)/2)·log N, d = 12 static cepstra, full covariance',
    why: 'Counting distinct voices is the question the clustering answers. Your labels are fixed points: two turns you gave the same name start together, two you gave different names never merge.',
    cost: 'Milliseconds per conversation.',
    here: 'On the station’s Coast Guard broadcasts (one reader, six clips over six hours) all six grouped as one person at 92–97%, and none of the single-reader clips were cut in two once changes needed the speaker scores to agree.',
  },
  'spk-radio': {
    short: 'Radio fingerprint', title: 'The radio’s own fingerprint',
    what: 'Separate from the voice: every handheld is a little off frequency (its crystal, in parts per million after our dongle’s own correction), swings the carrier by its own amount (FM deviation), carries the tone or code its owner set, ends a transmission its own way (a reverse burst or just dropping), and tilts the audio with its microphone. Each is compared as a likelihood ratio between “same radio” and “different radio”, and the logs add.',
    math: 'log LR = Σ_i [log N(d_i; 0, σ_same) − log N(d_i; 0, σ_diff)], e.g. ppm σ_same 0.7, σ_diff 4; same tone +1.5, different −1.5; added to the voice at weight 0.5, capped at ±1.5.',
    why: '“Same voice, different radio” and “same radio, different person” both say something. People swap radios, so the radio is a clue and never a veto. The voice and radio parts are shown separately for every match.',
    cost: 'Nothing extra: the scanner already measures all of it on every clip.',
    here: 'Your 14:25 test (PL 110.9, −4.6 ppm, tilt 7.8 dB/oct) against your T801 (D654N, −0.1 to −0.3 ppm) comes out at −6, the floor: a different radio. T801 against T801 across the afternoon comes out +3 to +4.',
  },
  'spk-pitch': {
    short: 'Pitch and formants', title: 'Pitch (YIN), jitter, shimmer and formants (Burg LPC)',
    what: 'YIN finds the lag at which the waveform repeats: the pitch period. The radio filters out almost everything under 300 Hz, so a man’s pitch is barely there itself, but its harmonics repeat at the same lag, so YIN still finds it (the missing-fundamental effect, why a phone call still sounds like you). Jitter and shimmer are how much the period and the loudness wobble from one 10 ms slice to the next. Formants, the resonances of the throat and mouth, come from a Burg linear-prediction fit: the peaks of the all-pole envelope.',
    math: 'd′(τ) = d(τ)·τ / Σ_{k≤τ} d(k), d(τ) = Σ_j (x_j − x_{j+τ})², first dip under 0.15; Burg: k_m = −2·Σ f_i·b_{i−1} / Σ (f_i² + b_{i−1}²), order 10 at 8 kHz',
    why: 'Shown on the speaker page so you can see what a voice is made of. They aren’t in the match score: over a radio channel they wander more than the cepstra do.',
    cost: 'About a quarter of the feature cost, at 8 kHz.',
    here: 'Jitter and shimmer here are slice to slice, so they include intonation and come out larger than the cycle-to-cycle numbers a clinic would quote.',
  },
  'spk-results': {
    short: 'How well it works', title: 'How well it works here (measured)',
    what: 'Measured on the station’s own recordings, 24 Oct 2026: 58 clips with enough speech (31 NOAA Weather Radio, 6 Coast Guard broadcasts, 13 of your own T801 and Baofeng tests on FRS 7, 8 other FRS/GMRS). Pairs known to be one voice: two weather radio clips hours apart (one synthetic voice), two Coast Guard clips (one reader), two of your tests. Pairs known to be different: clips from different services.',
    math: 'Equal error rate (where a wrong match is as likely as a miss), the scorer exactly as the scanner runs it: different services against the same voice, clip against clip, 6.7%. Coast Guard pairs alone 13%. Two halves of one clip 14%. Your own tests, half a clip against half a clip (under 1.5 s each), 30%. A whole turn against a speaker built from that speaker’s other turns, 2%.',
    why: 'Where it’s weak: short keyups (half a second to a second and a half of speech), the 300–3000 Hz that FM carries, and the same person in different conditions. Your power tests from the gravel road entrance came out as a second speaker: against your earlier turns they scored 1–28%, though they were the same T801 (same code, 0.1 ppm apart). That is what the radio fingerprint and the “same radio” suggestion are for, and once you mark both as you and merge them, the model of you covers both spots. The “same voice” pairs lean on one synthetic weather voice, which flatters the first number. Running a noise reducer (log-MMSE) before the features made it worse (30% → 36% on your tests), so it’s off.',
    cost: '', here: 'Rerun: SN_VOICE_CORPUS=<dir> go test -run RealSeparation -v ./internal/voiceid/',
  },
});
