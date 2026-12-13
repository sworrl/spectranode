'use strict';
// SpectraNode overlay for tar1090, part 0: runs in <head>, before anything
// paints. Puts the console's look on this page's <html> so tokens.css (the
// console's theme tokens, served by cmd/console/tar1090_look.go) and
// sn-theme.css style tar1090 like the rest of the console:
//
//   data-skin   the theme ("ot8", "w95", "phosphor", ...; THEMES.md)
//   data-theme  dark | light, absent when the skin follows the system
//   data-fam    chrome family: win9x, xp, or "mod" plus crt / glass / flat
//   data-fx     "off" turns the CRT scanlines and glow off
//
// Inside the Aircraft tab the frame is same-origin, so it reads the parent's
// <html> directly and follows it with a MutationObserver (no protocol, no
// drift). On its own it takes the look from the query string acmap.js puts
// on its links, or from the console's saved choice in localStorage, resolved
// with the skin map index.html keeps (spectranode/look.js). Every change
// fires a "sn-look" event on window for sn-late.js (map tint, label colors).
(function () {
  var d = document.documentElement, KEYS = ['skin', 'theme', 'fam', 'fx'];
  var parent = null;
  try { if (window.parent !== window && window.parent.document) parent = window.parent.document.documentElement; } catch (e) { /* cross-origin: on our own */ }

  function apply(src) {
    var changed = false;
    for (var i = 0; i < KEYS.length; i++) {
      var k = KEYS[i], v = src[k] || null;
      if ((d.dataset[k] || null) === v) continue;
      changed = true;
      if (v) d.dataset[k] = v; else delete d.dataset[k];
    }
    if (changed) { try { window.dispatchEvent(new CustomEvent('sn-look', { detail: { skin: d.dataset.skin || null, theme: d.dataset.theme || null } })); } catch (e) { /* old browser */ } }
  }
  // The console's saved choice (theme.js keys), resolved like its inline script does.
  function fromStorage() {
    var L = window.SN_LOOKS || {}, k = 'ot8', t = '', x = '';
    try { k = localStorage.getItem('sn_skin') || k; t = localStorage.getItem('sn_theme') || ''; x = localStorage.getItem('sn_fx') || ''; } catch (e) { /* private mode */ }
    if (!(k in L)) k = 'ot8';
    var v = (L[k] || 'dark').split(' '), s = v[0] || t, f = v.slice(1).join(' ');
    return { skin: k, theme: (s === 'dark' || s === 'light') ? s : null, fam: f || null, fx: x === 'off' ? 'off' : null };
  }

  var q = new URLSearchParams(location.search);
  if (parent) {
    d.classList.add('sn-embedded');
    apply(parent.dataset);
    new MutationObserver(function () { apply(parent.dataset); }).observe(parent, { attributes: true, attributeFilter: ['data-skin', 'data-theme', 'data-fam', 'data-fx'] });
  } else if (q.has('skin')) {
    apply({ skin: q.get('skin'), theme: q.get('theme'), fam: q.get('fam'), fx: q.get('fx') });
  } else {
    apply(fromStorage());
    window.addEventListener('storage', function (e) { if (!e.key || /^sn_(skin|theme|fx)$/.test(e.key)) apply(fromStorage()); });
  }
})();
