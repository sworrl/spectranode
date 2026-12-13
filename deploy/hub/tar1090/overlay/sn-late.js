'use strict';
// SpectraNode overlay for tar1090, part 2: loaded after script.js. Adds
// the category legend and settings panel, the alert color ticker, and the
// link back to the console (clicking an aircraft opens the console's detail
// panel when the map runs inside the Aircraft tab).

(() => {
  const A = window.ACCLASS, S = SN.S;
  const el = (tag, attrs, ...kids) => {
    const e = document.createElement(tag);
    for (const [k, v] of Object.entries(attrs || {})) {
      if (v == null || v === false) continue;
      if (k.startsWith('on')) e.addEventListener(k.slice(2), v);
      else if (k === 'html') e.innerHTML = v;
      else e.setAttribute(k, v === true ? '' : v);
    }
    for (const k of kids.flat()) if (k != null && k !== false && k !== '') e.append(k.nodeType ? k : document.createTextNode(k));
    return e;
  };
  const embedded = window.parent !== window;
  if (embedded) document.documentElement.classList.add('sn-embedded');

  // ---------- redraw everything after a settings change ----------
  function redraw() {
    for (const hex of [...SN.ovs.keys()]) SN.ovDrop(hex);
    SN.applyPalette();
    for (const p of g.planesOrdered) { p.markerSvgKey = null; p._snGlowKey = null; }
    try { refreshFilter(); } catch (e) { console.error(e); }
    renderLegend();
  }
  SN.redraw = redraw;

  // ---------- the console's look on the map (sn-boot.js, sn-theme.css) ----------
  // Canvas-drawn parts can't use CSS, so they read the tokens when the look
  // or the base map changes, never per frame: label colour and face, range
  // rings, the station dot, trails (the altitude ramp, or the accent for
  // the CRT looks), the heatmap palette (--wf-stops) and the table's
  // source tints (the chart series mixed into the panel colour). Aircraft
  // fills stay the category palette, which follows the base map (dark or
  // light) so categories and alerts read on every map.
  const root = document.documentElement;
  const tok = (k) => getComputedStyle(root).getPropertyValue(k).trim();
  const cv = document.createElement('canvas').getContext('2d');
  const hex = (c, dflt) => { // any CSS colour to #rrggbb (alpha dropped)
    cv.fillStyle = dflt; if (c) cv.fillStyle = c; // an invalid colour leaves the default
    const v = cv.fillStyle;
    if (v[0] === '#') return v;
    const m = v.match(/[\d.]+/g);
    return m ? '#' + m.slice(0, 3).map(x => (+x | 0).toString(16).padStart(2, '0')).join('') : dflt;
  };
  const lum = (h) => { const [r, g2, b] = A.hex2rgb(h).map(x => { x /= 255; return x <= 0.03928 ? x / 12.92 : ((x + 0.055) / 1.055) ** 2.4; }); return 0.2126 * r + 0.7152 * g2 + 0.0722 * b; };
  // a token colour lifted or darkened until it reads on this base map
  const readable = (h, dark) => dark ? (lum(h) < 0.28 ? A.mix(h, '#ffffff', 0.55) : h) : (lum(h) > 0.22 ? A.mix(h, '#000000', 0.5) : h);
  const firstFace = (v) => (v || '').split(',')[0].trim();
  let look = null;
  function readLook() {
    const dark = SN.mapIsDark();
    const accent = hex(tok('--accent'), '#f2a33a'), panel = hex(tok('--panel'), '#17181c');
    const series = [1, 2, 3, 4, 5, 6].map(i => hex(tok('--chart-' + i), accent));
    const face = tok('--mono') || 'monospace';
    return {
      dark, accent, panel, series, face,
      ring: readable(accent, dark),
      label: dark ? '#ffffff' : '#101418', halo: dark ? 'rgba(0,0,0,0.72)' : 'rgba(255,255,255,0.85)',
      trailMono: tok('--sn-trail') === 'mono',
      wf: tok('--wf-stops'), bad: hex(tok('--bad'), '#ef5b4c'), dim: hex(tok('--dim'), '#888888'),
      fg: hex(tok('--fg'), '#ebe6dc'),
    };
  }
  // labels: setLineWidth makes the fills and strokes; keep ours on top
  const origLineWidth = setLineWidth;
  setLineWidth = function () {
    origLineWidth.apply(this, arguments);
    if (!look) return;
    labelFill = new ol.style.Fill({ color: look.label });
    labelStroke = new ol.style.Stroke({ color: look.halo, width: 4 * globalScale });
    labelStrokeNarrow = new ol.style.Stroke({ color: look.halo, width: 2.5 * globalScale });
    bgFill = new ol.style.Stroke({ color: look.dark ? 'rgba(0,0,0,0.25)' : 'rgba(255,255,255,0.3)' });
    blackFill = new ol.style.Fill({ color: look.dark ? '#000000' : '#ffffff' });
  };
  // range rings and the station dot
  const origRings = drawSiteCircle;
  drawSiteCircle = function () {
    origRings.apply(this, arguments);
    if (!look) return;
    for (const f of siteCircleFeatures.getFeatures()) {
      const st = f.getStyle(); if (!st || !st.getStroke) continue;
      st.getStroke().setColor(look.ring + 'b0');
      const tx = st.getText();
      if (tx) { tx.setFill(new ol.style.Fill({ color: look.ring })); tx.setStroke(new ol.style.Stroke({ color: look.halo, width: 3 })); tx.setFont(`${11 * globalScale}px ${look.face}`); }
    }
    siteCircleFeatures.changed();
  };
  const origDot = createLocationDot;
  createLocationDot = function () {
    origDot.apply(this, arguments);
    if (!look) return;
    const st = new ol.style.Style({ image: new ol.style.Circle({ radius: 6, fill: new ol.style.Fill({ color: look.accent }), stroke: new ol.style.Stroke({ color: look.dark ? '#000000' : '#ffffff', width: 2 }) }) });
    for (const f of locationDotFeatures.getFeatures()) f.setStyle(st);
  };
  // heatmap palette: the waterfall stops (pos #rrggbb, ...)
  const heatGradient = () => {
    const stops = (look && look.wf || '').split(',').map(x => x.trim().split(/\s+/)).filter(x => x.length === 2).map(x => x[1]);
    return stops.length >= 3 ? stops.slice(1) : null; // drop the floor colour: the heatmap fades to the map
  };
  const origHeat = initHeatmap;
  initHeatmap = function () {
    const r = origHeat.apply(this, arguments);
    const gr = heatGradient();
    if (gr && realHeat && realHeat.setGradient) realHeat.setGradient(gr);
    return r;
  };
  // table: source tints from the chart series, mixed into the panel
  function tableTints() {
    const L = look, s = L.series, m = (c, t) => A.mix(L.panel, c, t);
    const src = { adsb: s[1], mlat: s[0], uat: s[3], adsr: s[3], adsc: s[5], modeS: s[4], tisb: s[2], unknown: L.dim, other: L.dim, ais: L.dim };
    const un = {}, se = {};
    for (const [k, c] of Object.entries(src)) { un[k] = m(c, 0.14); se[k] = m(c, 0.36); }
    const sp = m(L.bad, 0.45);
    return { unselected: un, selected: se, special: { 7500: sp, 7600: sp, 7700: sp } };
  }
  // switch the base map with the look, unless the viewer chose one
  function followScheme() {
    if (!SN.autoMap || typeof layers_group === 'undefined' || !layers_group) return;
    const want = SN.autoMapName();
    if (MapType_tar1090 === want) return;
    if (loStore['MapType_tar1090'] && loStore['MapType_tar1090'] !== loStore['sn_autoMap']) { SN.autoMap = false; return; }
    let found = null;
    ol.control.LayerSwitcher.forEachRecursive(layers_group, (l) => { if (l.get('type') === 'base' && l.get('name') === want) found = l; });
    if (!found) return;
    ol.control.LayerSwitcher.forEachRecursive(layers_group, (l) => { if (l.get('type') === 'base') l.setVisible(l === found); });
    MapType_tar1090 = loStore['MapType_tar1090'] = loStore['sn_autoMap'] = want;
  }
  function applyLook() {
    if (typeof OLMap === 'undefined' || !OLMap || !loadFinished) return false;
    followScheme();
    look = readLook();
    monochromeTracks = look.trailMono ? readable(look.accent, look.dark) : null;
    const tc = tableTints();
    tableColorsLight = tableColorsDark = tableColors = tc;
    labelFamily = look.face;
    try {
      setGlobalScale(globalScale); // fonts, label styles, trails, features
      drawSiteCircle(); createLocationDot();
      if (typeof actualOutline !== 'undefined' && actualOutline && actualOutline.style) {
        actual_range_outline_color = readable(look.series[1], look.dark) + 'cc';
        actualOutline.style.getStroke().setColor(actual_range_outline_color);
        if (actualOutline.layer) actualOutline.layer.changed();
      }
      if (realHeat && realHeat.setGradient && heatGradient()) realHeat.setGradient(heatGradient());
      for (const p of g.planesOrdered) { p.bgColorCache = null; p.refreshTR = 0; }
      initLegend(tc.unselected); initSourceFilter(tc.unselected); initFlagFilter(tc.unselected);
      TAR.planeMan.refresh();
    } catch (e) { console.error(e); }
    return true;
  }
  SN.applyLook = applyLook;
  let lookDone = false;
  addEventListener('sn-look', () => { if (lookDone) { redraw(); applyLook(); } });
  // the table's colours outlive tar1090's own dark-mode switch (hidden in sn-theme.css)
  const darkT = () => toggles && toggles.darkMode;
  // tar1090's selected-aircraft panel sits on the map's left edge: move the
  // legend over by its width (wide screens), or out of the way (phones,
  // where both are bottom sheets; sn-theme.css)
  // Phones (frame under 640 px): the list shows callsign, type, altitude,
  // speed and distance; the rest of the viewer's columns come back on a
  // wider screen. Column order is the viewer's, so the cells to hide are
  // found from the header ids each time the table is rebuilt.
  const PHONE_COLS = new Set(['flight', 'type', 'altitude', 'speed', 'sitedist', 'icao']);
  const phoneStyle = document.createElement('style');
  document.head.append(phoneStyle);
  const phoneCols = () => {
    const head = document.querySelector('#planesTable thead tr');
    if (!head) return;
    const hide = [...head.cells].map((c, i) => PHONE_COLS.has(c.id) ? 0 : i + 1).filter(Boolean);
    phoneStyle.textContent = hide.length && head.cells.length - hide.length >= 3
      ? '@media (max-width: 640px) { ' + hide.map(i => `#planesTable tr > td:nth-child(${i})`).join(', ') + ' { display: none; } }' : '';
  };
  const origRedraw = TAR.planeMan.redraw;
  TAR.planeMan.redraw = function () { const r = origRedraw.apply(this, arguments); phoneCols(); return r; };
  phoneCols();
  const origAdjust = adjustInfoBlock;
  adjustInfoBlock = function () {
    const r = origAdjust.apply(this, arguments);
    const ib = document.getElementById('selected_infoblock'), mc = document.getElementById('map_container');
    const open = !!(ib && ib.offsetParent);
    root.classList.toggle('sn-ib-open', open);
    if (mc) mc.style.setProperty('--sn-ib', open ? ib.offsetWidth + 'px' : '0px');
    return r;
  };

  // ---------- upkeep, once a second ----------
  // The color loop itself is CSS (see sn-early.js and sn.css); this only
  // drops overlays for aircraft that stopped alerting or left the map,
  // re-syncs the ones whose view changed, and follows the base map's theme.
  let darkWas = SN.mapIsDark(), rotWas = null, rotHooked = false;
  function upkeep() {
    if (typeof OLMap === 'undefined' || !OLMap) return; // map not built yet
    if (!rotHooked) { rotHooked = true; OLMap.getView().on('change:rotation', upkeep); }
    if (!lookDone && darkT() && applyLook()) lookDone = true;
    const sb = document.getElementById('sidebar_container');
    root.classList.toggle('sn-list-open', !!(sb && sb.offsetParent));
    const d = SN.mapIsDark();
    if (d !== darkWas) { darkWas = d; redraw(); if (lookDone) applyLook(); return; }
    const rot = OLMap.getView().getRotation();
    for (const [hex, o] of SN.ovs) {
      const p = g.planes[hex];
      if (!p || !p.visible || !p.markerDrawn || !SN.moving || !SN.alertOf(p)) SN.ovDrop(hex);
      else if (rot !== rotWas) SN.ovSync(p, SN.alertOf(p));
    }
    rotWas = rot;
    SN.clock();
  }
  setInterval(upkeep, 1000);
  SN.reduceQ.addEventListener?.('change', redraw);

  // ---------- clicks: open the console's detail panel ----------
  let lastPointer = 0;
  addEventListener('pointerdown', () => { lastPointer = Date.now(); }, true);
  const post = (msg) => { try { window.parent.postMessage(msg, location.origin); } catch { } };
  const origSelect = selectPlaneByHex;
  selectPlaneByHex = function (hex, options) {
    const r = origSelect.apply(this, arguments);
    if (embedded && S.click === 'detail' && hex && Date.now() - lastPointer < 1500 && SelectedPlane && SelectedPlane.icao === hex) post({ type: 'sn:aircraft', hex });
    return r;
  };
  addEventListener('message', (ev) => {
    if (ev.origin !== location.origin || !ev.data) return;
    if (ev.data.type === 'sn:select' && ev.data.hex) {
      const p = g.planes[ev.data.hex];
      if (p && !p.selected) origSelect(ev.data.hex, { follow: true });
      else if (p && p.position) OLMap.getView().setCenter(ol.proj.fromLonLat(p.position));
    }
  });
  // A button in tar1090's own info panel, for when clicks only select.
  const info = document.getElementById('selected_icao');
  if (info && embedded) {
    info.parentNode.insertBefore(el('button', { type: 'button', class: 'sn-detail-btn', onclick: () => SelectedPlane && post({ type: 'sn:aircraft', hex: SelectedPlane.icao }) }, 'Station detail'), info.nextSibling);
  }

  // ---------- legend and settings panel ----------
  const swatch = (cat, alert) => {
    const shape = shapes[A.CATS[cat].shape] || shapes.unknown;
    const pal = SN.pal[cat];
    const fill = S.palette === 'altitude' ? '#9a9a9a' : pal.fill;
    let svg = svgShapeToSVG(shape, alert ? `url(#sn-g-${alert})` : fill, alert ? '#1a0500' : pal.line, 0.8, 30 / Math.max(shape.w, shape.h));
    if (alert) {
      // The loop's colors as a static gradient: no animation in the legend.
      const c = A.ALERT_SETS[alert].colors;
      svg = svg.replace('>', `><defs><linearGradient id="sn-g-${alert}" x1="0" y1="0" x2="0" y2="1">${c.slice(0, 3).map((x, i) => `<stop offset="${i * 50}%" stop-color="${x}"/>`).join('')}</linearGradient></defs>`);
    }
    return el('span', { class: 'sn-sw' + (alert ? ' sn-alert-' + alert : ''), html: svg });
  };
  const counts = () => {
    const c = {};
    for (const p of g.planesOrdered) {
      if (!p.position || !(p.visible || SN.hidden.has(SN.catOf(p)))) continue;
      const k = SN.catOf(p);
      c[k] = (c[k] || 0) + 1;
    }
    return c;
  };

  const btn = el('button', { type: 'button', class: 'sn-fab', 'aria-expanded': 'false', 'aria-controls': 'sn-panel', title: 'Legend and map settings' },
    el('span', { class: 'sn-fab-dots', html: '<i></i><i></i><i></i><i></i>' }), el('span', { class: 'sn-fab-t' }, 'Legend'));
  const panel = el('section', { id: 'sn-panel', class: 'sn-panel', hidden: true, 'aria-label': 'Aircraft legend and settings' });
  let tab = 'legend';
  const open = (on) => {
    panel.hidden = !on;
    btn.setAttribute('aria-expanded', String(on));
    S.legend = on;
    SN.save();
    if (on) render();
  };
  btn.onclick = () => open(panel.hidden);
  (document.getElementById('map_container') || document.body).append(btn, panel);

  function render() { if (!panel.hidden) (tab === 'legend' ? renderLegend : renderSettings)(); }
  function head() {
    return el('div', { class: 'sn-head' },
      el('div', { class: 'sn-tabs', role: 'tablist' },
        el('button', { type: 'button', role: 'tab', 'aria-selected': String(tab === 'legend'), onclick: () => { tab = 'legend'; render(); } }, 'Legend'),
        el('button', { type: 'button', role: 'tab', 'aria-selected': String(tab === 'settings'), onclick: () => { tab = 'settings'; render(); } }, 'Settings')),
      el('button', { type: 'button', class: 'sn-x', 'aria-label': 'Close', onclick: () => open(false) }, '×'));
  }
  function setHidden(ids, hide) {
    const hs = new Set(S.hidden);
    for (const id of ids) hide ? hs.add(id) : hs.delete(id);
    S.hidden = [...hs];
    SN.save();
    redraw();
  }
  function setAlert(id, on) {
    const a = new Set(S.alertCats);
    on ? a.add(id) : a.delete(id);
    S.alertCats = [...a];
    SN.save();
    redraw();
  }
  function row(id, c, withToggle) {
    const hidden = SN.hidden.has(id), alert = SN.alertSet.has(id) ? 'military' : null;
    return el('div', { class: 'sn-row' + (hidden ? ' sn-off' : '') },
      el('label', { title: hidden ? 'Hidden on the map' : 'Shown on the map' },
        withToggle ? el('input', { type: 'checkbox', checked: !hidden, onchange: (e) => setHidden([id], !e.target.checked) }) : null,
        swatch(id, alert), el('span', { class: 'sn-l' }, A.CATS[id].label)),
      el('span', { class: 'sn-n' }, withToggle ? (c[id] || '') : ''),
      el('button', { type: 'button', class: 'sn-bell' + (alert ? ' on' : ''), 'aria-pressed': String(!!alert), title: alert ? 'Alert colors on. Click to turn off.' : 'Alert colors off. Click to turn on.', onclick: () => setAlert(id, !alert) }, 'Alert'));
  }
  function renderLegend() {
    if (panel.hidden || tab !== 'legend') return;
    const keep = panel.querySelector('.sn-body')?.scrollTop || 0;
    requestAnimationFrame(() => { const b = panel.querySelector('.sn-body'); if (b) b.scrollTop = keep; });
    const c = counts(), hidden = SN.hidden;
    const total = Object.values(c).reduce((a, b) => a + b, 0);
    const groups = A.GROUPS.map(([gid, glabel, list]) => {
      const ids = list.map(x => x[0]);
      const n = ids.reduce((a, id) => a + (c[id] || 0), 0);
      const allHidden = ids.every(id => hidden.has(id));
      return el('div', { class: 'sn-group' + (n ? '' : ' sn-empty') },
        el('div', { class: 'sn-gh' },
          el('label', {}, el('input', { type: 'checkbox', checked: !allHidden, onchange: (e) => setHidden(ids, !e.target.checked) }), el('b', {}, glabel)),
          el('span', { class: 'sn-n' }, n || '')),
        ids.map(id => row(id, c, ids.length > 1)));
    });
    const nEm = g.planesOrdered.filter(p => p.visible && p.position && SN.alertOf(p) === 'emergency').length;
    const emerg = el('div', { class: 'sn-group' },
      el('div', { class: 'sn-gh' }, el('label', {}, el('b', {}, 'Emergency squawk')), el('span', { class: 'sn-n' }, nEm || '')),
      el('div', { class: 'sn-row' }, el('label', {}, swatch('narrow', S.emergency ? 'emergency' : null), el('span', { class: 'sn-l' }, '7500 / 7600 / 7700, any category'))));
    panel.replaceChildren(head(),
      el('div', { class: 'sn-body' },
        el('div', { class: 'sn-sum' }, `${total} with a position. Fill is the category, `, S.outline === 'altitude' ? 'the outline is altitude.' : 'labels show altitude.', ' ',
          hidden.size ? el('button', { type: 'button', class: 'sn-link', onclick: () => setHidden([...hidden], false) }, `Show all (${hidden.size} hidden)`) : ''),
        groups, emerg,
        el('p', { class: 'sn-foot' }, SN.moving ? 'Alert categories loop red, orange and amber with a soft glow. Emergency squawks loop magenta, white and cyan.' : 'Animation is off, so alerts show a steady color with a heavy outline.')));
  }

  function renderSettings() {
    const sel = (key, label, opts) => el('label', { class: 'sn-set' }, el('span', {}, label),
      el('select', { onchange: (e) => { S[key] = e.target.value; SN.save(); redraw(); render(); } }, opts.map(([v, t]) => el('option', { value: v, selected: S[key] === v }, t))));
    const chk = (key, label, note) => el('label', { class: 'sn-set sn-chk' },
      el('input', { type: 'checkbox', checked: !!S[key], onchange: (e) => { S[key] = e.target.checked; SN.save(); redraw(); render(); } }),
      el('span', {}, label, note ? el('small', {}, note) : null));
    panel.replaceChildren(head(), el('div', { class: 'sn-body' },
      sel('palette', 'Palette', [['station', 'Station (every category)'], ['okabe', 'Okabe-Ito (one color per group)'], ['altitude', 'Altitude (tar1090 default)'], ['mono', 'Quiet (gray, alerts only)']]),
      sel('theme', 'Colors for', [['auto', 'Follow the base map'], ['dark', 'Dark map'], ['light', 'Light map']]),
      sel('outline', 'Outline', [['category', 'Category'], ['altitude', 'Altitude']]),
      chk('animate', 'Animate alerts', SN.reduceQ.matches ? 'This device asks for reduced motion, so alerts stay steady.' : 'A smooth color loop, not a blink.'),
      chk('smooth', 'Smooth every frame', 'Off: the loop changes color about 9 times a second, which is lighter on a computer without graphics acceleration.'),
      chk('glow', 'Glow under alerting aircraft', webgl ? 'Not drawn while WebGL is on.' : null),
      chk('emergency', 'Emergency squawk alerts', '7500, 7600 and 7700 get their own colors.'),
      embedded ? sel('click', 'Clicking an aircraft', [['detail', 'Opens the station detail panel'], ['tar1090', 'Only selects it here']]) : null,
      el('div', { class: 'sn-set' }, el('span', {}, 'Alert categories'), el('small', {}, 'Use Alert on the legend rows. Military is on by default.')),
      el('button', { type: 'button', class: 'sn-reset', onclick: () => { Object.assign(S, JSON.parse(JSON.stringify(SN.DEFAULTS)), { legend: true }); SN.save(); redraw(); render(); } }, 'Reset these settings'),
      el('p', { class: 'sn-foot' }, 'Saved in this browser. Map: tar1090 by wiedehopf (GPL-2.0-or-later), tiles from the station cache.')));
  }

  setInterval(renderLegend, 3000);
  if (S.legend === true || (S.legend == null && innerWidth > 900)) open(true);
})();
