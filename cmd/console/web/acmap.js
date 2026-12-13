'use strict';
// Aircraft tab, map mode: our customized tar1090 (served at tar1090/, see
// cmd/console/tar1090.go and deploy/hub/tar1090) full-bleed in a same-origin
// frame, with a toggle back to the list. Clicking an aircraft on the map
// posts its hex here and the console's own detail panel opens.

(() => {
  const KEY = 'sn.aircraft.mode';
  const sec = $('v-aircraft');
  if (!sec) return;
  let mode = 'map';
  try { mode = localStorage.getItem(KEY) || 'map'; } catch { }

  const frame = h('iframe', { class: 'acmap-frame', title: 'Aircraft map (tar1090)', allow: 'fullscreen' });
  const wrap = h('div', { class: 'acmap-wrap', id: 'acmap-wrap' }, frame);
  const count = h('span', { class: 'acmap-count small muted' });
  const seg = h('div', { class: 'seg acmap-seg', role: 'group', 'aria-label': 'Aircraft view' },
    h('button', { type: 'button', 'data-m': 'map', onclick: () => set('map') }, 'Map'),
    h('button', { type: 'button', 'data-m': 'list', onclick: () => set('list') }, 'List'));
  const bar = h('div', { class: 'acmap-bar' }, seg, count,
    h('a', { class: 'acmap-full small', href: 'tar1090/', target: '_blank', rel: 'noopener', title: 'tar1090 on its own, without the console' }, 'Open in new tab'));
  sec.prepend(bar, wrap);

  function load() { if (!frame.src) frame.src = 'tar1090/'; }
  // tar1090 on its own takes the console's look from the link (sn-boot.js);
  // in the frame it follows <html> directly.
  const full = bar.querySelector('.acmap-full');
  const lookLink = () => { const d = document.documentElement.dataset, q = new URLSearchParams();
    for (const k of ['skin', 'theme', 'fam', 'fx']) if (d[k]) q.set(k, d[k]);
    full.href = 'tar1090/?' + q; };
  lookLink();
  new MutationObserver(lookLink).observe(document.documentElement, { attributes: true, attributeFilter: ['data-skin', 'data-theme', 'data-fam', 'data-fx'] });
  function set(m) {
    mode = m;
    try { localStorage.setItem(KEY, m); } catch { }
    sec.classList.toggle('acmap-on', m === 'map');
    for (const b of seg.children) { const on = b.dataset.m === m; b.classList.toggle('on', on); b.setAttribute('aria-pressed', String(on)); }
    if (m === 'map' && sec.classList.contains('on')) load();
    if (m === 'list') VIEWS.aircraft?.update?.();
  }
  set(mode);

  // Load the frame the first time the tab is shown in map mode.
  new MutationObserver(() => { if (sec.classList.contains('on') && mode === 'map') load(); }).observe(sec, { attributes: true, attributeFilter: ['class'] });

  // Clicks on the map: the console's detail panel.
  addEventListener('message', (ev) => {
    if (ev.origin !== location.origin || ev.source !== frame.contentWindow || !ev.data) return;
    if (ev.data.type === 'sn:aircraft' && /^~?[0-9a-f]{6}$/i.test(ev.data.hex)) openDetail('aircraft', ev.data.hex.toLowerCase());
  });

  // A one-line count over the map, by the same categories the map uses.
  setInterval(() => {
    if (mode !== 'map' || !sec.classList.contains('on') || !window.ACCLASS) return;
    const ac = (S.aircraft || []).filter(a => a.lat != null);
    let mil = 0, em = 0;
    for (const a of ac) { if (a.mil) mil++; if (ACCLASS.EMERG[a.squawk]) em++; }
    count.textContent = `${ac.length} on the map${mil ? ` · ${mil} military` : ''}${em ? ` · ${em} emergency` : ''}`;
  }, 2000);
})();
