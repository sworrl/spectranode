'use strict';
// Motion for live lists and numbers. Screens used to rebuild their lists
// from scratch on every poll, which can't animate. These helpers keep the
// DOM nodes that are still there, so:
//  - a new item grows in at the top and the older ones slide down to their
//    new places (FLIP: measure First, render Last, Invert with a transform,
//    Play the transform back to zero),
//  - a transcript that just arrived types itself out,
//  - numbers count to their new value, and changed values flash once.
// With prefers-reduced-motion everything lands in place instantly.

const MOTION = { reduced: matchMedia('(prefers-reduced-motion: reduce)') };
const motionOff = () => MOTION.reduced.matches || document.hidden;

// animateList renders items into el keyed by key(item). render(item) builds
// a node; sig(item) (optional) says when an existing item changed enough to
// rebuild its node (it then flashes). empty is shown for no items.
function animateList(el, items, { key, render, sig = () => '', empty = null, max = Infinity }) {
  items = items.slice(0, max);
  if (!items.length) { el.replaceChildren(empty || ''); el._keys = null; return; }
  const old = new Map();
  for (const n of el.children) if (n.dataset.k) old.set(n.dataset.k, n);
  const first = new Map();
  if (!motionOff()) for (const [k, n] of old) first.set(k, n.getBoundingClientRect().top);
  const firstPaint = !el._keys;
  const nodes = items.map((it) => {
    const k = String(key(it)), s = String(sig(it));
    let n = old.get(k);
    if (!n || n.dataset.sig !== s) {
      const fresh = render(it);
      fresh.dataset.k = k; fresh.dataset.sig = s;
      if (n) fresh.classList.add('mo-changed');           // updated in place
      else if (!firstPaint) fresh.classList.add('mo-new'); // arrived since last time
      fresh._prev = n || null;
      n = fresh;
    }
    return n;
  });
  // removed items fade out where they were (not on the first paint)
  const gone = [...old.entries()].filter(([k]) => !items.some((it) => String(key(it)) === k)).map(([, n]) => n);
  el.replaceChildren(...nodes);
  el._keys = true;
  if (motionOff() || firstPaint) { for (const n of nodes) n.classList.remove('mo-new', 'mo-changed'); return; }
  for (const n of nodes) {
    const was = first.get(n.dataset.k);
    if (n.classList.contains('mo-new')) {
      // grow from zero height so the rows below are pushed down smoothly
      const hh = n.getBoundingClientRect().height;
      n.animate([{ height: '0px', opacity: 0, transform: 'translateY(-8px)' }, { height: hh + 'px', opacity: 1, transform: 'none' }],
        { duration: 420, easing: 'cubic-bezier(.2,.8,.2,1)' }).onfinish = () => n.classList.remove('mo-new');
    } else if (was != null) {
      const dy = was - n.getBoundingClientRect().top;
      if (Math.abs(dy) > 1) n.animate([{ transform: `translateY(${dy}px)` }, { transform: 'none' }], { duration: 420, easing: 'cubic-bezier(.2,.8,.2,1)' });
    }
    if (n.classList.contains('mo-changed')) setTimeout(() => n.classList.remove('mo-changed'), 1600);
  }
  // ghosts of removed rows fade where they stood, out of the flow
  const box = el.getBoundingClientRect();
  for (const g of gone) {
    const top = first.get(g.dataset.k);
    if (top == null || top - box.top > box.height) continue;
    const ghost = g.cloneNode(true);
    Object.assign(ghost.style, { position: 'absolute', left: '0', right: '0', top: (top - box.top) + 'px', pointerEvents: 'none' });
    if (getComputedStyle(el).position === 'static') el.style.position = 'relative';
    el.append(ghost);
    ghost.animate([{ opacity: 1 }, { opacity: 0, transform: 'scale(.98)' }], { duration: 300, easing: 'ease-out' }).onfinish = () => ghost.remove();
  }
}

// typeText reveals text in el like it's being typed in, at about
// cps characters a second (capped so long transcripts finish in ~2.5 s).
function typeText(el, text, { cps = 55 } = {}) {
  if (motionOff()) { el.textContent = text; return; }
  const total = text.length, ms = Math.min(2500, (total / cps) * 1000), t0 = performance.now();
  el.textContent = '';
  el.classList.add('mo-typing');
  const step = (t) => {
    const n = Math.min(total, Math.round(((t - t0) / ms) * total));
    el.textContent = text.slice(0, n);
    if (n < total) requestAnimationFrame(step);
    else el.classList.remove('mo-typing');
  };
  requestAnimationFrame(step);
}

// countTo animates a number in el from what it showed to v. fmt formats.
function countTo(el, v, fmt = (x) => Math.round(x).toLocaleString()) {
  const from = parseFloat(String(el.dataset.v ?? '').replace(/,/g, ''));
  el.dataset.v = v;
  if (!Number.isFinite(v)) { el.textContent = v; return; }
  if (!Number.isFinite(from) || from === v || motionOff()) { el.textContent = fmt(v); return; }
  const t0 = performance.now(), ms = 650;
  const step = (t) => {
    const p = Math.min(1, (t - t0) / ms), e = 1 - Math.pow(1 - p, 3);
    el.textContent = fmt(from + (v - from) * e);
    if (p < 1) requestAnimationFrame(step);
  };
  requestAnimationFrame(step);
  el.classList.remove('mo-bump'); void el.offsetWidth; el.classList.add('mo-bump');
}

// keepNumbers carries the last shown value of each [data-num] in a freshly
// rendered container over from the previous render, then counts to the new
// one. Lets screens keep rebuilding with replaceChildren and still animate.
const NUMS = new Map();
function keepNumbers(root, scope) {
  for (const el of root.querySelectorAll('[data-num]')) {
    const id = scope + ':' + el.dataset.num, v = parseFloat(el.dataset.val);
    if (!Number.isFinite(v)) continue;
    const prev = NUMS.get(id);
    NUMS.set(id, v);
    if (prev != null) { el.dataset.v = prev; countTo(el, v, el._fmt || undefined); }
  }
}
