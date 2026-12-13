'use strict';
// Reports sideways overflow from real phones: if the page ends up wider than
// the screen, it sends the screen size, zoom and the outermost elements that
// stick out to /api/debug/overflow (logged by the console), once per load.
// Emulated phones can't reproduce every device, so the phone tells us.
(() => {
  let sent = false;
  const check = () => {
    if (sent) return;
    const W = document.documentElement.clientWidth, vv = window.visualViewport;
    const bad = [];
    for (const el of document.querySelectorAll('body *')) {
      const r = el.getBoundingClientRect();
      if (!r.width || r.right <= W + 1 && r.left >= -1) continue;
      const pr = el.parentElement?.getBoundingClientRect();
      if (pr && pr.right > W + 1) continue;          // its parent already sticks out
      const cs = getComputedStyle(el);
      if (cs.visibility === 'hidden' || cs.display === 'none') continue;
      bad.push({ el: el.tagName.toLowerCase() + (el.id ? '#' + el.id : '') + (typeof el.className === 'string' && el.className ? '.' + el.className.trim().split(/\s+/).slice(0, 3).join('.') : ''),
        left: Math.round(r.left), right: Math.round(r.right), w: Math.round(r.width), pos: cs.position, text: (el.textContent || '').trim().slice(0, 40) });
      if (bad.length >= 8) break;
    }
    const sw = document.documentElement.scrollWidth;
    if (!bad.length && sw <= W + 1 && (!vv || vv.scale <= 1.01)) return;
    sent = true;
    const rep = { view: location.hash, W, sw, innerW: innerWidth, dpr: devicePixelRatio, vvW: vv?.width, vvScale: vv?.scale, ua: navigator.userAgent, bad };
    navigator.sendBeacon?.('api/debug/overflow', JSON.stringify(rep)) || fetch('api/debug/overflow', { method: 'POST', body: JSON.stringify(rep) }).catch(() => { });
  };
  addEventListener('load', () => setTimeout(check, 4000));
  addEventListener('hashchange', () => setTimeout(check, 3000));
  addEventListener('resize', () => setTimeout(check, 1500));
})();
