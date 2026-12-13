'use strict';
// Listening now: the voice watch's open channels as live cards at the top
// of "Heard on air" (scanner onair.go, GET /api/scanner/live). A card grows
// in as soon as a channel opens and shows its timer, SNR, lock state,
// sub-audible tone and a 2 s level trace while it's up. When the clip is
// done it turns into the normal hit card under the same key (the hit has
// the same id), so "transcribing" and then the transcript land in the same
// place. An opening the watch throws away (a burst, a ghost, a plain
// carrier) folds down to one "rejected: why" line for a few seconds, then
// goes. Polled about three times a second, only while a view showing hits
// is on screen (views.js); the hit and transcript themselves arrive over
// /api/events.
//
// Auto listen: while the home screen is up and the switch is on (default,
// remembered per browser), the voice watch radio's live audio plays as it's
// received (/api/audio/live through audio.js, ~200 ms behind). The scanner
// follows one locked channel at a time, fades it in and out, and sends
// nothing while the channel isn't quieted; a second channel locked at the
// same time shows as "also live". Browsers keep audio off until a tap, so
// until then the switch row offers one.

const AIR = { list: [], playing: [], skew: 0, seen: new Set(), busy: false, key: '', auto: new Set(), stopped: new Set(), mute: false };
const AIR_REJ_MS = 4500; // how long a "rejected" line stays
// state → [chip, what's going on]
const AIR_STATE = {
  opening: ['opening', 'squelch opened, listening for a voice or a tone'],
  voice: ['voice locked', 'recording'],
  data: ['no voice yet', 'carrier up, no speech so far, recording in case it’s data'],
  checking: ['checking', 'carrier dropped, working out if that was data'],
  done: ['done', 'saving the clip'],
};

async function loadAir() {
  if (AIR.busy) return;
  AIR.busy = true;
  try {
    const d = await api('api/scanner/live');
    AIR.skew = Date.now() - Date.parse(d.now);
    const was = new Map(AIR.list.map((x) => [x.id, x.state]));
    AIR.list = d.open || [];
    AIR.playing = d.playing || [];
    for (const x of AIR.list) {
      if (x.state !== 'rejected') AIR.seen.add(x.id);
      // the hit comes over /api/events; if it hasn't in a moment, fetch it
      if (x.state === 'done' && was.get(x.id) !== 'done') setTimeout(() => airHitSoon(x.id), 1500);
    }
    if (AIR.seen.size > 300) for (const id of AIR.seen) if (!AIR.list.some((x) => x.id === id)) AIR.seen.delete(id);
  } catch { AIR.list = []; }
  finally { AIR.busy = false; }
}

async function airHitSoon(id) {
  if ((LIVE.hits || []).some((x) => x.id === id)) return;
  await loadHits(VIEWS.scanner?.on ? 150 : 30);
  airRerender();
}

function airRerender() {
  if (VIEWS.home?.on) VIEWS.home.hits();
  if (VIEWS.scanner?.on) VIEWS.scanner.hits();
}

// airPoll is a view's fast poll: rebuild the list when a card comes, goes
// or changes state, otherwise just move the meters.
async function airPoll() {
  await loadAir();
  airAuto();
  const k = airMerge(LIVE.hits || []).filter((x) => x._air).map((x) => x.id + airSig(x)).join();
  if (k !== AIR.key) { AIR.key = k; airRerender(); } else airTick();
}

// /api/events: a new hit, or a transcript for one, shows at once.
function airEvent(e) {
  const p = e.payload;
  if (!p?.id || !LIVE.hits) return;
  if (/hit$/.test(e.topic)) {
    if (!LIVE.hits.some((x) => x.id === p.id)) LIVE.hits.unshift(p);
  } else {
    const x = LIVE.hits.find((y) => y.id === p.id);
    if (!x) return;
    if (p.text) x.transcript = p.text;
    x.transcript_status = 'done';
  }
  airRerender();
}

// airMerge puts the live cards (not yet a hit) on top of a hit list.
function airMerge(hits) {
  if (!AIR.list.length) return hits;
  const have = new Set(hits.map((x) => x.id)), now = Date.now() - AIR.skew;
  const live = AIR.list.filter((x) => !have.has(x.id) &&
    (x.state !== 'rejected' || (AIR.seen.has(x.id) && now - Date.parse(x.ended) < AIR_REJ_MS)))
    .map((x) => ({ ...x, _air: true }));
  return live.length ? [...live, ...hits] : hits;
}

const airSig = (x) => `air|${x.state}|${x.tone_hz || ''}|${x.dcs || ''}`;

function airRow(x) {
  const f = h('b', { class: 'mono' }, (x.freq_hz / 1e6).toFixed(4));
  if (x.state === 'rejected') {
    return h('div', { class: 'hit air air-rej' }, f, h('span', { class: 'small muted' }, `${x.name || 'unlisted'} · rejected: ${x.why || 'not a transmission'}`));
  }
  const [chip] = AIR_STATE[x.state] || [x.state];
  const tone = x.tone_hz ? `PL ${x.tone_hz}` : x.dcs ? `DCS ${x.dcs}` : '';
  return h('div', { class: `hit air air-${x.state} clickable`, title: 'Listen to this radio live', onclick: () => airListen(x) },
    h('div', { class: 'hit-f' }, f, h('span', { class: 'air-live small' }, h('i'), h('span', { class: 'air-time mono' }, '0:00')),
      h('button', { class: 'air-play', type: 'button', onclick: (e) => { e.stopPropagation(); airToggle(x.device); } }, '')),
    h('div', { class: 'hit-b' },
      h('div', { class: 'hit-t' }, h('b', {}, x.name || 'unlisted carrier'), catChip(x.category), h('span', { class: 'chip air-st' }, chip),
        tone ? h('span', { class: 'chip air-tone' }, tone) : '', h('span', { class: 'chip air-hear', hidden: true }, '')),
      h('canvas', { class: 'air-trace', 'aria-hidden': 'true' }),
      h('div', { class: 'small muted air-sub' }, '')),
    h('div', { class: 'snr air-snr' }, h('i'), h('span', {}, '')));
}

function airListen(x) {
  if (typeof AUDIO === 'undefined') return;
  AUDIO.start(x.device);
  AUDIO.setOpen?.(true);
}

const airDur = (s) => `${Math.floor(s / 60)}:${String(Math.floor(s % 60)).padStart(2, '0')}`;

// airTick moves the timers, meters and traces of the cards on screen.
function airTick() {
  const now = Date.now() - AIR.skew;
  for (const n of document.querySelectorAll('.hit.air:not(.air-rej)')) {
    const x = AIR.list.find((y) => y.id === n.dataset.k);
    if (!x) continue;
    const open = !x.ended;
    n.querySelector('.air-time').textContent = airDur(Math.max(0, open ? (now - Date.parse(x.start)) / 1000 : x.elapsed_s));
    const bar = n.querySelector('.air-snr'), snr = (open ? x.snr_db : x.peak_db) || 0; // after the unkey, the peak
    bar.firstChild.style.width = Math.max(0, Math.min(100, snr / 40 * 100)) + '%';
    bar.lastChild.textContent = snr.toFixed(0) + ' dB';
    bar.title = `${snr.toFixed(1)} dB SNR now, ${(x.peak_db || 0).toFixed(1)} dB peak`;
    const what = (AIR_STATE[x.state] || [, ''])[1];
    n.querySelector('.air-sub').textContent = open
      ? `${what} · quieting ${Math.round(x.quieting_db)} dB · voiced ${x.voiced}/15`
      : what;
    airTrace(n.querySelector('.air-trace'), x.trace || []);
    // which card the audio is on: "playing", the other locked ones "also live"
    const streaming = typeof AUDIO !== 'undefined' && AUDIO.streams.has(x.device);
    const np = AIR.playing.find((p) => p.device === x.device && p.open);
    const hear = n.querySelector('.air-hear'), btn = n.querySelector('.air-play');
    const on = open && np?.freq_hz === x.freq_hz;
    hear.hidden = !(open && x.state === 'voice' && (on || np));
    hear.textContent = on ? (streaming && !AIR.mute ? 'playing' : 'live') : 'also live';
    hear.classList.toggle('on', on && streaming && !AIR.mute);
    btn.hidden = !open;
    btn.textContent = !streaming ? 'listen' : AIR.mute ? 'unmute' : 'mute';
    btn.setAttribute('aria-pressed', String(streaming && !AIR.mute));
  }
}

// ---------- auto listen ----------
const airAutoOn = () => { try { return localStorage.getItem('sn_autolisten') !== '0'; } catch { return true; } };
// the radios running the voice watch (Radios: idle task "voice")
function airVoiceDevs() {
  const ds = new Set((LIVE.sdr?.dongles || []).filter((d) => d.duty === 'voice').map((d) => d.id));
  for (const x of AIR.list) if (x.source === 'voice') ds.add(x.device);
  return [...ds];
}

// airAuto keeps the voice radio's stream open while the home screen is up
// and auto listen is on (connected ahead of time, so the first syllable
// isn't lost to the connect), and closes the ones it opened otherwise.
function airAuto() {
  if (typeof AUDIO === 'undefined') return;
  const want = VIEWS.home?.on && airAutoOn() ? airVoiceDevs() : [];
  for (const d of [...AIR.auto]) {
    if (!AUDIO.streams.has(d)) { AIR.auto.delete(d); AIR.stopped.add(d); continue; } // stopped from the Listen dock: leave it off
    if (!want.includes(d)) { AUDIO.stop(d); AIR.auto.delete(d); }
  }
  for (const d of want) if (!AUDIO.streams.has(d) && !AIR.stopped.has(d)) { AUDIO.start(d, { jitter: 0.2 }); AIR.auto.add(d); }
  airGain();
  airCtl();
}
function airAutoStop() {
  for (const d of AIR.auto) AUDIO.stop(d);
  AIR.auto.clear();
  airCtl();
}
function airGain() {
  for (const d of airVoiceDevs()) {
    const st = AUDIO.streams.get(d);
    if (st) st.gain.gain.value = AIR.mute ? 0 : AUDIO.vol(d);
  }
}
// the card's button: start the radio's audio, or mute / unmute it
function airToggle(dev) {
  if (!AUDIO.streams.has(dev)) { AIR.stopped.delete(dev); AIR.mute = false; AUDIO.start(dev, { jitter: 0.2 }); }
  else { AUDIO.ensure(); AIR.mute = !AIR.mute; }
  airGain(); airTick(); airCtl();
}

// airCtl is the row under "Heard on air": the switch, the volume, and the
// tap that unlocks audio.
function airCtl() {
  const list = $('home-hits');
  if (!list || typeof AUDIO === 'undefined') return;
  let el = $('air-ctl');
  if (!el) {
    el = h('div', { id: 'air-ctl', class: 'air-ctl' },
      h('label', { class: 'air-sw' }, h('input', { type: 'checkbox', id: 'air-auto', onchange: (e) => {
        try { localStorage.setItem('sn_autolisten', e.target.checked ? '1' : '0'); } catch { }
        if (e.target.checked) { AUDIO.ensure(); AIR.mute = false; AIR.stopped.clear(); airAuto(); } else airAutoStop();
      } }), h('span', {}, 'Auto listen')),
      h('button', { class: 'btn primary air-unlock', type: 'button', hidden: true, onclick: () => { AUDIO.ensure(); setTimeout(airCtl, 100); } }, 'Tap to hear live'),
      h('span', { class: 'small muted air-note' }, ''),
      h('label', { class: 'air-vol', title: 'Volume for the voice watch' }, h('span', { class: 'small muted' }, 'vol'),
        h('input', { type: 'range', min: 0, max: 2, step: 0.05, oninput: (e) => { for (const d of airVoiceDevs()) AUDIO.setVol(d, +e.target.value); airGain(); } })));
    list.before(el);
  }
  const on = airAutoOn(), devs = airVoiceDevs(), live = devs.some((d) => AUDIO.streams.has(d));
  el.querySelector('#air-auto').checked = on;
  el.querySelector('.air-unlock').hidden = !(live && AUDIO.blocked());
  el.querySelector('.air-vol input').value = devs.length ? AUDIO.vol(devs[0]) : 1;
  el.querySelector('.air-vol').hidden = !live;
  el.querySelector('.air-note').textContent = !on ? 'off: tap a card to listen'
    : !devs.length ? 'no radio is on the voice watch'
    : live && AUDIO.blocked() ? '' : AIR.mute ? 'muted' : live ? 'plays what the voice watch locks onto' : '';
}
// any tap on the page also unlocks audio once auto listen has a stream open
for (const ev of ['pointerdown', 'keydown']) addEventListener(ev, () => {
  if (AIR.auto.size && typeof AUDIO !== 'undefined' && AUDIO.blocked()) { AUDIO.ensure(); setTimeout(airCtl, 100); }
}, { capture: true, passive: true });

// airTrace draws the audio level (dBFS per 20 ms block, oldest first) as a
// mirrored envelope that fills in from the right.
function airTrace(cv, tr) {
  if (!cv || !cv.clientWidth) return;
  fitCanvas(cv);
  const g = cv.getContext('2d'), W = cv.width, H = cv.height, slot = W / 100;
  g.clearRect(0, 0, W, H);
  g.fillStyle = getComputedStyle(cv).color;
  g.globalAlpha = 0.25;
  g.fillRect(0, H / 2 - Math.max(1, devicePixelRatio || 1) / 2, W, Math.max(1, devicePixelRatio || 1));
  g.globalAlpha = 0.9;
  const x0 = W - tr.length * slot;
  for (let i = 0; i < tr.length; i++) {
    const a = Math.max(0, Math.min(1, (tr[i] + 60) / 55)), hh = Math.max(1, a * H);
    g.fillRect(x0 + i * slot, (H - hh) / 2, Math.max(1, slot - 1), hh);
  }
}

// Morphs: a live card that became its hit card (or folded into a rejected
// line) eases from its old height to its new one. hitList measures before
// rendering (airMeasure) and calls airMorph after.
function airMeasure(el) {
  const m = new Map();
  for (const n of el.children) if (n.classList.contains('air') && n.dataset.k) m.set(n.dataset.k, { n, h: n.getBoundingClientRect().height });
  return m;
}
function airMorph(el, before) {
  airTick();
  if (!before.size || motionOff()) return;
  for (const n of el.children) {
    const b = before.get(n.dataset.k);
    if (!b || b.n === n) continue;
    const to = n.getBoundingClientRect().height;
    if (Math.abs(to - b.h) < 2) continue;
    // the rows below follow the height, not their own slide
    for (let s = n.nextElementSibling; s; s = s.nextElementSibling) for (const a of s.getAnimations()) a.cancel();
    n.animate([{ height: b.h + 'px', overflow: 'hidden' }, { height: to + 'px', overflow: 'hidden' }],
      { duration: 380, easing: 'cubic-bezier(.2,.8,.2,1)' });
  }
}
