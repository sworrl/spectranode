'use strict';
// Console themes ("skins"). A skin is a set of CSS custom properties plus a
// few chrome overrides, scoped to <html data-skin="...">; see THEMES.md.
// data-theme stays the light/dark scheme that maps, charts and the
// renderer already read: a skin with its own fixed scheme sets it, and
// Classic follows Auto / Dark / Light. data-fam names the family whose
// shared chrome a skin uses (win9x, xp, or "mod" plus crt / glass / flat).
// The inline script in index.html applies the saved choice before first
// paint; this file is the picker, the optional boot screens and the
// scanline switch. Choices live in this browser only.

// sw: the swatch drawn in the picker [desktop, panel, header, accent]; src: provenance for
// THEMES.md and the credits (not shown in the picker)
const SKINS = {
  ot8: { name: 'On the 8’s', short: '8’s', group: 'Broadcast', scheme: 'dark', fam: '', sw: ['#241062', '#212859', '#b05a08', '#ffe14a'],
    blurb: 'WeatherStar blue panels and the 8’s type, after the 80s and 90s local forecast.', src: 'On the 8’s' },
  classic: { name: 'Classic', short: null, group: 'Dark', scheme: null, fam: '', sw: ['#111215', '#17181c', '#1d1f24', '#f2a33a'],
    blurb: 'The original SpectraNode instrument panel.', src: 'SpectraNode' },

  w95: { name: 'Windows 95', short: '95', group: 'Classic computing', scheme: 'light', fam: 'win9x', boot: 'bios', sw: ['#008080', '#c0c0c0', '#000080', '#000080'],
    blurb: 'Grey 3D chrome, navy title bars, a teal desktop and the taskbar on top.', src: 'falcontechnix.com win95 mode' },
  w98: { name: 'Windows 98', short: '98', group: 'Classic computing', scheme: 'light', fam: 'win9x', boot: 'bios', sw: ['#008080', '#c0c0c0', 'linear-gradient(90deg,#000080,#1084d0)', '#1084d0'],
    blurb: 'The 95 chrome with navy to blue title gradients.', src: 'KVN AUST wrapper Win98 set' },
  wme: { name: 'Windows Me', short: 'Me', group: 'Classic computing', scheme: 'light', fam: 'win9x', boot: 'bios', sw: ['#3a6ea5', '#d4d0c8', 'linear-gradient(90deg,#0a246a,#a6caf0)', '#0a246a'],
    blurb: 'Warmer grey, blue-grey desktop and Tahoma-style type.', src: 'built from the 95 base' },
  wxp: { name: 'Windows XP', short: 'XP', group: 'Classic computing', scheme: 'light', fam: 'xp', boot: 'xp', sw: ['linear-gradient(180deg,#3e86e8 55%,#6fb63f 56%)', '#ece9d8', 'linear-gradient(180deg,#2a6ef0,#0039a8)', '#3d953d'],
    blurb: 'Luna blue, the green Start button, task-pane cards on a rolling hill.', src: 'falcontechnix.com winxp mode' },

  rave: { name: 'Rave', short: 'Rave', group: 'Neon & synth', scheme: 'dark', fam: 'mod glass', boot: 'rave', sw: ['conic-gradient(#ff00de,#00e5ff,#fff200,#ff00de)', '#140726', '#2a0a4a', '#ff4fe6'],
    blurb: 'Neon tunnel light that drifts round the colour wheel. Slow, never a strobe.', src: 'falcontechnix.com rave mode' },
  retro: { name: 'Retro', short: 'Retro', group: 'Terminal & CRT', scheme: 'dark', fam: 'mod crt', boot: 'retro', sw: ['linear-gradient(180deg,#2a0640,#741a6c 60%,#0b0b2a 61%)', '#000080', '#000060', '#00ff00'],
    blurb: 'VT323 on navy, green headings, a synthwave sun and grid behind.', src: 'falcontechnix.com retro mode' },
  unleashed: { name: 'Unleashed', short: 'Unl.', group: 'Neon & synth', scheme: 'dark', fam: 'mod glass', sw: ['conic-gradient(#22d3ee,#4ade80,#ec4899,#fbbf24,#22d3ee)', '#1f2937', '#111827', '#22d3ee'],
    blurb: 'Slate with cyan, green and pink, glass buttons and a slowly drifting plasma.', src: 'falcontechnix.com unleashed mode' },

  vhs: { name: 'VHS Red', short: 'VHS', group: 'Terminal & CRT', scheme: 'dark', fam: 'mod crt', boot: 'crt', sw: ['#0d0d14', '#161625', '#160020', '#e74c3c'],
    blurb: 'Found footage: tape-deck OSD type with a colour split, red tally.', src: 'KVN AUST mirror' },
  deep: { name: 'Deep Dive', short: 'Deep', group: 'Dark', scheme: 'dark', fam: 'mod flat', sw: ['#020a10', '#081828', '#0e2030', '#00bcd4'],
    blurb: 'Ocean dark with sonar cyan and HUD lettering.', src: 'KVN AUST mirror' },
  phosphor: { name: 'Phosphor (amber)', short: 'Amber', group: 'Terminal & CRT', scheme: 'dark', fam: 'mod crt', boot: 'crt', sw: ['#0c0800', '#181000', '#221800', '#ffb84d'],
    blurb: 'Amber CRT terminal: IBM Plex Mono, glow and scanlines.', src: 'KVN AUST mirror' },
  matrix: { name: 'Matrix (green)', short: 'Matrix', group: 'Terminal & CRT', scheme: 'dark', fam: 'mod crt', boot: 'crt', sw: ['#000200', '#050e05', '#081408', '#00ff41'],
    blurb: 'Green phosphor on black, Share Tech Mono.', src: 'KVN AUST mirror' },
  midnight: { name: 'Midnight', short: 'Night', group: 'Neon & synth', scheme: 'dark', fam: 'mod glass', sw: ['#06001a', '#0e0628', '#160a38', '#a78bfa'],
    blurb: 'Synthwave violet under a star field, chrome-lettered titles.', src: 'KVN AUST mirror' },
  ghost: { name: 'Ghost', short: 'Ghost', group: 'Dark', scheme: 'dark', fam: 'mod crt', boot: 'crt', sw: ['#040404', '#0e0e0e', '#1a1a1a', '#d0d0d0'],
    blurb: 'Static noise and typewritten case notes, every line doubled.', src: 'KVN AUST mirror' },
  'nbvs-dark': { name: 'Graphite', short: 'Graph.', group: 'Dark', scheme: 'dark', fam: 'mod flat', sw: ['#2a2a2a', '#3a3a3a', '#4a4a4a', '#ef4444'],
    blurb: 'Soft charcoal greys with a red accent and plain Inter type.', src: 'KVN AUST NBVS' },
  'nbvs-light': { name: 'Paper', short: 'Paper', group: 'Light', scheme: 'light', fam: 'mod flat', sw: ['#f9fafb', '#ffffff', '#f3f4f6', '#dc2626'],
    blurb: 'White paper, grey rules and a red accent.', src: 'KVN AUST NBVS' },
  aurora: { name: 'Aurora', short: 'Aurora', group: 'Dark', scheme: 'dark', fam: 'mod glass', sw: ['linear-gradient(160deg,#030618,#0b3a4a 50%,#2a1a5a)', '#080e28', '#0e1638', '#00e5ff'],
    blurb: 'Shifting curtains of light over navy, soft rounded type.', src: 'KVN AUST mirror' },
  ember: { name: 'Ember', short: 'Ember', group: 'Dark', scheme: 'dark', fam: 'mod flat', sw: ['#100800', '#1e1000', '#2a1600', '#ff6b00'],
    blurb: 'Slow burn: coal browns, orange glow, condensed display type.', src: 'KVN AUST mirror' },
  prism: { name: 'Prism', short: 'Prism', group: 'Neon & synth', scheme: 'dark', fam: 'mod glass', sw: ['conic-gradient(#ff00ea,#7a5cff,#00e5ff,#ffe14a,#ff00ea)', '#0e0018', '#160028', '#ff4ff0'],
    blurb: 'Full spectrum: magenta glass with rainbow-edged titles.', src: 'KVN AUST mirror' },

  'sat-cyan': { name: 'Cyan', short: 'Cyan', group: 'Accent sets', scheme: 'dark', fam: 'mod flat', sw: ['#0c0a09', '#1c1917', '#292524', '#22d3ee'],
    blurb: 'Stone black with cyan and amber.', src: 'sat.falcontechnix' },
  'sat-crimson': { name: 'Crimson', short: 'Crimson', group: 'Accent sets', scheme: 'dark', fam: 'mod flat', sw: ['#0c0a09', '#1c1917', '#292524', '#f43f5e'],
    blurb: 'Stone black with rose and amber.', src: 'sat.falcontechnix' },
  'sat-emerald': { name: 'Emerald', short: 'Emerald', group: 'Accent sets', scheme: 'dark', fam: 'mod flat', sw: ['#0c0a09', '#1c1917', '#292524', '#34d399'],
    blurb: 'Stone black with emerald and silver.', src: 'sat.falcontechnix' },
  'sat-rainbow': { name: 'Rainbow', short: 'Rainbow', group: 'Accent sets', scheme: 'dark', fam: 'mod flat', sw: ['#0c0a09', '#1c1917', 'linear-gradient(90deg,#ef4444,#f59e0b,#eab308,#22c55e,#3b82f6,#8b5cf6)', '#3b82f6'],
    blurb: 'Stone black, every chart series a colour of the rainbow.', src: 'sat.falcontechnix' },

  wm: { name: 'Night Trail', short: 'Trail', group: 'Dark', scheme: 'dark', fam: 'mod flat', sw: ['#0a0a0f', '#15151f', '#1a1a24', '#5865f2'],
    blurb: 'Deep navy with indigo glow over a contour-map pattern, soft corners.', src: 'WanderMage web client' },
};
const SKIN_DEFAULT = 'ot8';
// picker groups, by look; where each theme came from is in THEMES.md and the credits
const GROUPS = ['Broadcast', 'Classic computing', 'Terminal & CRT', 'Neon & synth', 'Dark', 'Light', 'Accent sets'];
const lsGet = (k) => { try { return localStorage.getItem(k); } catch { return null; } };
const lsSet = (k, v) => { try { localStorage.setItem(k, v); } catch { /* private mode */ } };
const curSkin = () => SKINS[document.documentElement.dataset.skin] ? document.documentElement.dataset.skin : SKIN_DEFAULT;
const curScheme = () => lsGet('sn_theme') || 'auto';
const fxOn = () => lsGet('sn_fx') !== 'off';
const bootOn = (id) => lsGet('sn_boot_' + id) === '1';

// skin + scheme together; scheme only matters for skins without their own
function setLook(skin, scheme) {
  if (!SKINS[skin]) skin = SKIN_DEFAULT;
  const root = document.documentElement, sk = SKINS[skin];
  root.dataset.skin = skin; lsSet('sn_skin', skin);
  if (sk.fam) root.dataset.fam = sk.fam; else delete root.dataset.fam;
  if (scheme) lsSet('sn_theme', scheme);
  const sc = sk.scheme || scheme || curScheme();
  if (sc === 'dark' || sc === 'light') root.dataset.theme = sc; else delete root.dataset.theme;
  lookLabel();
  if (typeof themeColor === 'function') themeColor();
  if (typeof wfRetint === 'function') wfRetint();
  for (const m of [typeof map !== 'undefined' ? map : null, typeof skyMap !== 'undefined' ? skyMap : null]) if (m?._base) m._base.refresh();
  if (location.hash === '#spectrum' && typeof SV !== 'undefined' && SV.init) drawSpectrum();
  // canvases that read colours from CSS repaint on their next frame; tell the rest
  dispatchEvent(new CustomEvent('sn-look', { detail: { skin, scheme: root.dataset.theme || 'auto' } }));
  if (typeof ot8Draw === 'function') ot8Draw();
  drawLookCard();
}
function lookLabel() {
  const b = $('themebtn'); if (!b) return;
  const sk = SKINS[curSkin()], sc = curScheme();
  b.textContent = sk.short || (sc[0].toUpperCase() + sc.slice(1));
  b.title = `Look: ${sk.name}${sk.scheme ? '' : ', ' + sc}`;
  b.setAttribute('aria-label', b.title);
}
// every choice in one list: each skin, and the schemes for the ones that follow light/dark
const lookChoices = () => Object.entries(SKINS).flatMap(([id, s]) => s.scheme ? [{ skin: id, scheme: null, label: s.name, sub: s.blurb, group: s.group }]
  : ['auto', 'dark', 'light'].map((sc) => ({ skin: id, scheme: sc, group: sc === 'light' ? 'Light' : s.group, label: sc === 'auto' ? s.name : `${s.name} ${sc}`,
    sub: sc === 'auto' ? s.blurb + ' Follows the system.' : `Always ${sc}.` })));
const isOn = (c) => curSkin() === c.skin && (!c.scheme || curScheme() === c.scheme);
const byGroup = (list) => Object.fromEntries(GROUPS.map((g) => [g, list.filter((c) => c.group === g)]).filter(([, l]) => l.length));

// the little preview: a window on its desktop, title strip and an accent bar
function swatch(c) {
  const s = SKINS[c.skin], sw = c.skin === 'classic' && c.scheme === 'light' ? ['#e9e5dc', '#f5f2eb', '#ebe6db', '#a65d00'] : s.sw;
  const el = h('span', { class: 'look-sw', 'aria-hidden': 'true' }, h('i'), h('i'), h('i'));
  ['--sw-a', '--sw-b', '--sw-c', '--sw-d'].forEach((k, i) => el.style.setProperty(k, sw[i]));
  el.dataset.sk = c.skin; // the swatch's own type sample (THEMES.md)
  return el;
}

function lookMenu(open) {
  const btn = $('themebtn'); if (!btn) return;
  let m = $('look-menu');
  if (!open) { m?.remove(); btn.setAttribute('aria-expanded', 'false'); return; }
  if (m) return;
  const groups = byGroup(lookChoices());
  m = h('div', { class: 'look-menu', id: 'look-menu', role: 'menu', 'aria-label': 'Look' },
    h('div', { class: 'gfx-h' }, 'Look'),
    h('div', { class: 'look-scroll' }, ...Object.entries(groups).flatMap(([g, list]) => [
      h('div', { class: 'look-g', role: 'presentation' }, g),
      h('div', { class: 'look-grid', role: 'group', 'aria-label': g }, ...list.map((c) => h('button', { type: 'button', role: 'menuitemradio', 'aria-checked': String(isOn(c)),
        class: 'look-item' + (isOn(c) ? ' on' : ''), title: c.sub,
        onclick: () => { setLook(c.skin, c.scheme); lookMenu(false); btn.focus(); } }, swatch(c), h('b', {}, c.label))))])),
    h('p', { class: 'small muted' }, 'Saved in this browser. Settings has the same list, with the boot screens.'));
  btn.parentElement.append(m);
  btn.setAttribute('aria-expanded', 'true');
  m.querySelector('.look-item.on, .look-item')?.focus();
}
// arrow keys move through the menu
addEventListener('keydown', (e) => {
  const m = $('look-menu'); if (!m || !['ArrowDown', 'ArrowUp', 'ArrowLeft', 'ArrowRight', 'Home', 'End'].includes(e.key)) return;
  const items = [...m.querySelectorAll('.look-item')], i = items.indexOf(document.activeElement); if (i < 0) return;
  e.preventDefault();
  const n = { ArrowDown: i + 2, ArrowRight: i + 1, ArrowUp: i - 2, ArrowLeft: i - 1, Home: 0, End: items.length - 1 }[e.key];
  items[Math.max(0, Math.min(items.length - 1, n))].focus();
});

function drawLookCard() {
  const host = $('set-look'); if (!host) return;
  const groups = byGroup(lookChoices()), sk = SKINS[curSkin()], id = curSkin();
  const extras = [];
  if (/crt/.test(sk.fam || '')) extras.push(h('label', { class: 'look-tog' },
    h('input', { type: 'checkbox', checked: fxOn(), onchange: (e) => { lsSet('sn_fx', e.target.checked ? 'on' : 'off'); applyFx(); } }),
    h('span', {}, h('b', {}, 'Scanlines and glow'), h('small', {}, 'The CRT lines and phosphor glow. They never move when your system asks for reduced motion.'))));
  if (sk.boot) extras.push(h('label', { class: 'look-tog' },
    h('input', { type: 'checkbox', checked: bootOn(id), onchange: (e) => lsSet('sn_boot_' + id, e.target.checked ? '1' : '0') }),
    h('span', {}, h('b', {}, 'Boot screen'), h('small', {}, `Play the ${sk.name} start-up screen when the console opens. Off unless you turn it on; any key or tap skips it.`))),
    h('button', { type: 'button', class: 'btn', onclick: () => bootScreen(id, true) }, 'Play it now'));
  host.replaceChildren(h('h2', {}, 'Look'),
    h('p', { class: 'small muted' }, 'Each look brings its own colours, type and chart palette.'),
    ...Object.entries(groups).flatMap(([g, list]) => [h('div', { class: 'look-g' }, g),
      h('div', { class: 'look-list', role: 'radiogroup', 'aria-label': g }, ...list.map((c) => h('label', { class: 'look-opt' + (isOn(c) ? ' on' : '') },
        h('input', { type: 'radio', name: 'sn-look', checked: isOn(c), onchange: () => setLook(c.skin, c.scheme) }),
        swatch(c),
        h('span', {}, h('b', {}, c.label), c.sub ? h('small', {}, c.sub) : ''))))]),
    extras.length ? h('div', { class: 'look-extras' }, h('div', { class: 'look-g' }, `${sk.name} options`), ...extras) : '',
    h('p', { class: 'small muted' }, 'Kept in this browser only. Other phones and computers keep their own choice.'));
}

function applyFx() { if (fxOn()) delete document.documentElement.dataset.fx; else document.documentElement.dataset.fx = 'off'; }

// ---------- boot screens: optional, off by default, never in the way ----------
// A short start-up sequence in the skin's own style over the page. Any key,
// click or tap ends it; it ends itself after a few seconds; with reduced
// motion it is a still card for a moment. Nothing behind it waits for it.
const BIOS = ['Falcon BIOS (C) 1995 FalconTechnix, Inc.', 'Initializing Plug and Play Cards...', 'Memory Test: 16384K OK', '',
  'Detecting Primary Master... SpectraNode hub', 'Detecting Primary Slave... SDR receivers', 'Detecting Secondary Master... GPS and sensors', '', 'Starting SpectraNode...'];
function bootScreen(id, force) {
  const sk = SKINS[id]; if (!sk?.boot || (!force && !bootOn(id)) || $('sn-boot')) return;
  const still = matchMedia('(prefers-reduced-motion: reduce)').matches;
  const ov = h('div', { class: 'sn-boot boot-' + sk.boot, id: 'sn-boot', 'aria-hidden': 'true' });
  let done = false, timers = [];
  const end = () => { if (done) return; done = true; timers.forEach(clearTimeout); ov.classList.add('out'); setTimeout(() => ov.remove(), still ? 0 : 320);
    removeEventListener('keydown', end, true); removeEventListener('pointerdown', end, true); };
  if (sk.boot === 'bios') {
    const pre = h('pre', {}); ov.append(h('div', { class: 'sb-bios' }, pre, h('span', { class: 'sb-cur' }, '_')));
    if (still) pre.textContent = BIOS.join('\n');
    else BIOS.forEach((t, i) => timers.push(setTimeout(() => { pre.textContent += (i ? '\n' : '') + t; }, 180 + i * 230)));
  } else if (sk.boot === 'xp') {
    ov.append(h('div', { class: 'sb-xp' }, h('div', { class: 'sb-mark' }, h('img', { src: 'icons/app.svg', alt: '', width: 56, height: 56 }), h('span', {}, 'SpectraNode'), h('small', {}, 'xp')),
      h('div', { class: 'sb-bar' }, h('i'), h('i'), h('i')), h('p', {}, 'Starting the console')));
  } else if (sk.boot === 'retro') {
    ov.append(h('div', { class: 'sb-retro' }, h('b', {}, 'SPECTRANODE'), h('span', {}, 'PRESS ANY KEY')));
  } else if (sk.boot === 'rave') {
    ov.append(h('div', { class: 'sb-rave' }, h('b', {}, 'SpectraNode'), h('span', {}, 'tuning in')));
  } else {
    ov.append(h('div', { class: 'sb-crt' }, h('i', { class: 'sb-line' }), h('b', {}, 'SPECTRANODE'), h('span', {}, 'SIGNAL ACQUIRED')));
  }
  document.body.append(ov);
  timers.push(setTimeout(end, still ? 1200 : sk.boot === 'bios' ? 2900 : 2400));
  setTimeout(() => { addEventListener('keydown', end, true); addEventListener('pointerdown', end, true); }, 0);
}

(() => {
  const btn = $('themebtn'); if (!btn) return;
  btn.setAttribute('aria-haspopup', 'menu'); btn.setAttribute('aria-expanded', 'false');
  btn.onclick = (e) => { e.stopPropagation(); lookMenu(!$('look-menu')); };
  document.addEventListener('click', (e) => { if (!e.target.closest?.('#look-menu')) lookMenu(false); });
  addEventListener('keydown', (e) => { if (e.key === 'Escape' && $('look-menu')) { lookMenu(false); btn.focus(); } });
  // an unknown or missing saved skin falls back to the default; data-fam follows the registry
  if (!SKINS[document.documentElement.dataset.skin]) setLook(SKIN_DEFAULT);
  else { const f = SKINS[curSkin()].fam; if (f) document.documentElement.dataset.fam = f; else delete document.documentElement.dataset.fam; lookLabel(); }
  applyFx();
  drawLookCard();
  bootScreen(curSkin(), false);
})();
