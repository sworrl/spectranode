'use strict';
// SpectraNode overlay for tar1090, part 1: loaded after planeObject.js and
// before script.js (which builds the map as soon as it loads). Upstream is
// left as is; this file replaces a few functions at runtime:
//
//   createBaseLayers   adds the console's cached tile layers (/tiles), so the
//                      map works offline; upstream's online layers stay listed
//   getBaseMarker      Duskfall's type aliases where tar1090 has no icon
//   PlaneObject.getMarkerColor  fill by category (acclass.js), alert colors
//   PlaneObject.updateMarker    thicker outline for alerting aircraft
//   PlaneObject.updateIcon      alerting aircraft: animated overlay, or a
//                               steady color with a glow on the canvas
//   PlaneObject.isFiltered      the legend's category toggles
//   snOutline()        outline per aircraft (hook added by patch 01)
//
// Settings live in this browser (localStorage "sn.acmap"). sn-late.js adds
// the legend, the settings panel and a once-a-second upkeep loop.

const SN = (() => {
  const A = window.ACCLASS;
  const KEY = 'sn.acmap';
  const DEFAULTS = {
    palette: 'station',      // station | okabe | altitude | mono
    theme: 'auto',           // auto (follow the base map) | dark | light
    outline: 'category',     // category | altitude
    animate: true,
    smooth: false,           // true: interpolate every frame (costs more CPU without a GPU)
    glow: true,
    emergency: true,         // 7500/7600/7700 get their own alert set
    alertCats: A.MIL_IDS.slice(),
    hidden: [],
    click: 'detail',         // detail (console panel) | tar1090
    legend: null,            // open on first visit on wide screens
  };
  let S;
  try { S = Object.assign({}, DEFAULTS, JSON.parse(localStorage.getItem(KEY) || '{}')); } catch { S = Object.assign({}, DEFAULTS); }
  const save = () => { try { localStorage.setItem(KEY, JSON.stringify(S)); } catch { } };

  // Narrow frames (the console on a phone) get tar1090's phone layout: map
  // first, sidebar hidden until asked for.
  if (!onMobile && window.innerWidth < 700) onMobile = true;

  const reduceQ = window.matchMedia ? matchMedia('(prefers-reduced-motion: reduce)') : { matches: false };
  const sn = {
    S, save, DEFAULTS,
    pal: null, theme: 'dark', hslCache: {},
    get moving() { return S.animate && !reduceQ.matches; },
    reduceQ,
  };
  const hsl = (hex) => sn.hslCache[hex] || (sn.hslCache[hex] = A.rgb2hsl(A.hex2rgb(hex)));

  // ---------- theme: dark or light map ----------
  const DARK_TAR = /dark|night|imagery|sat|esri_world|nexrad|carto_dark|osm_dark|gibs/i;
  sn.darkLayers = new Set();
  sn.mapIsDark = () => {
    if (S.theme !== 'auto') return S.theme === 'dark';
    const t = (typeof MapType_tar1090 !== 'undefined' && MapType_tar1090) || '';
    if (t.startsWith('sn_')) return sn.darkLayers.has(t);
    return DARK_TAR.test(t);
  };
  sn.applyPalette = () => {
    sn.theme = sn.mapIsDark() ? 'dark' : 'light';
    sn.pal = A.palette(S.palette === 'altitude' ? 'station' : S.palette, sn.theme);
    sn.alertSet = new Set(S.alertCats);
    sn.hidden = new Set(S.hidden);
    sn.gen = (sn.gen || 0) + 1;
  };
  sn.applyPalette();

  // ---------- category and alert state per aircraft ----------
  sn.catOf = (p) => {
    const key = `${p.category}|${p.icaoType}|${p.typeDescription}|${p.wtc}|${p.military}|${p.ownOp}|${p.name || p.flight}|${p.typeLong}`;
    if (p._snKey !== key) {
      p._snKey = key;
      p._snCat = A.classify({ cat: p.category, type: p.icaoType, cls: p.typeDescription, wtc: p.wtc, desc: p.typeLong, mil: !!p.military || (typeof p.milRange === 'function' && p.milRange()), ownOp: p.ownOp, flight: p.flight, reg: p.registration });
    }
    return p._snCat;
  };
  sn.alertOf = (p) => {
    if (S.emergency && (p.squawk === '7500' || p.squawk === '7600' || p.squawk === '7700')) return 'emergency';
    return sn.alertSet.has(sn.catOf(p)) ? 'military' : null;
  };
  sn.alertHex = (set) => A.ALERT_SETS[set].still;

  // ---------- tiles: the console's cache (cmd/console/tiles.go) ----------
  const origLayers = createBaseLayers;
  createBaseLayers = function () {
    const srcs = window.SN_TILE_SOURCES || [];
    const byId = Object.fromEntries(srcs.map(s => [s.id, s]));
    // className: our tiles get their own canvas, which sn-theme.css tints
    // with the console's --map-filter, as the console's own maps are.
    const tile = (s, extra) => new ol.layer.Tile(Object.assign({
      className: 'sn-base ol-layer',
      // atlas layers (atlas.go) go through the console's /atlas proxy (href); the rest through /tiles
      source: new ol.source.XYZ({ url: '../' + (s.href || 'tiles/' + s.id + '/{z}/{x}/{y}'), maxZoom: s.max_zoom, attributions: s.attribution, attributionsCollapsible: false, transition: 0 }),
    }, extra));
    const mine = [];
    for (const s of srcs) {
      if (s.overlay) continue;
      const name = 'sn_' + s.id;
      if (s.dark) sn.darkLayers.add(name);
      const lbl = s.labels && byId[s.labels];
      mine.push(lbl
        ? new ol.layer.Group({ name, title: s.name + ' + labels', type: 'base', combine: true, visible: false, layers: [tile(s, {}), tile(lbl, { zIndex: 1 })] })
        : tile(s, { name, title: s.name, type: 'base', visible: false }));
    }
    for (const s of srcs) {
      if (!s.overlay) continue;
      mine.push(tile(s, { name: 'sn_' + s.id, title: s.name, type: 'overlay', visible: false, opacity: s.id === 'esri_hillshade' ? 0.35 : (s.opacity || 1), zIndex: 50 }));
    }
    // Layer switcher lists the last pushed first.
    for (const l of mine.reverse()) custom_layers.push(l);
    const group = origLayers.apply(this, arguments);
    ol.control.LayerSwitcher.forEachRecursive(group, (l) => { if (l.get('name') === 'custom') l.set('title', 'SpectraNode cache (works offline)'); });
    sn.applyPalette(); // now that the dark layers are known
    return group;
  };

  // ---------- the default base map follows the console's light/dark look ----------
  // Until the viewer picks a layer, a light look gets the topographic base (precached, see TILE_PRECACHE) and
  // a dark one the dark gray (sn-late.js switches it when the look changes).
  // loStore.sn_autoMap remembers our pick, so a stored MapType equal to it
  // is still ours to change.
  sn.schemeLight = () => {
    const t = document.documentElement.dataset.theme;
    return t ? t === 'light' : !!(window.matchMedia && matchMedia('(prefers-color-scheme: light)').matches);
  };
  sn.autoMapName = () => (sn.schemeLight() ? 'sn_esri_topo' : 'sn_esri_dark');
  try {
    const stored = loStore['MapType_tar1090'];
    sn.autoMap = !stored || stored === loStore['sn_autoMap'];
    if (sn.autoMap && !new URLSearchParams(location.search).has('baseMap')) {
      MapType_tar1090 = loStore['sn_autoMap'] = loStore['MapType_tar1090'] = sn.autoMapName();
    }
  } catch (e) { sn.autoMap = false; }

  // ---------- shapes: Duskfall aliases where tar1090 has none ----------
  const origMarker = getBaseMarker;
  getBaseMarker = function (category, typeDesignator, typeDescription, wtc, addrtype, altitude, eastbound) {
    if (typeDesignator && !(typeDesignator in TypeDesignatorIcons) && typeof ALIASES !== 'undefined') {
      const t = String(typeDesignator);
      const key = t.toLowerCase().replace(/[-\s/]/g, '');
      const name = ALIASES[key] || ALIASES[t.toLowerCase()] || (TAR1090_SVGS[key] ? key : null);
      if (name && shapes[name] && !atcStyle && !squareMania && addrtype !== 'ais') return [name, 1];
    }
    return origMarker.apply(this, arguments);
  };

  // ---------- fill ----------
  const P = PlaneObject.prototype;
  const origColor = P.getMarkerColor;
  P.getMarkerColor = function (options) {
    const alert = sn.alertOf(this);
    if (!alert && (S.palette === 'altitude' || monochromeMarkers)) return origColor.call(this, options);
    let [h, s, l] = hsl(alert ? sn.alertHex(alert) : sn.pal[sn.catOf(this)].fill);
    if (!alert) {
      const stale = (this.dataSource === 'adsc' && this.seen_pos > 20 * 60) || (!globeIndex && this.dataSource !== 'adsc' && this.seen_pos > 15);
      if (stale) { s *= 0.45; l = l + (95 - l) * 0.35; }
    }
    if (this.selected && !SelectedAllPlanes && !onlySelected) l = l + (98 - l) * 0.3;
    if (this.spi == 1) { s = 0; l = 98; }
    return [h, Math.min(100, s), Math.min(98, l)];
  };

  // ---------- outline (called from the patched updateIcon) ----------
  window.snOutline = function (p) {
    const alert = sn.alertOf(p), o = sn.theme === 'light' ? 'light' : 'dark';
    if (alert) {
      if (!sn.moving) return alert === 'emergency' ? '#ffffff' : (o === 'light' ? '#1a0500' : '#ffffff');
      return alert === 'emergency' ? (o === 'light' ? '#1a0028' : '#ffffff') : (o === 'light' ? '#2a0700' : '#1a0500');
    }
    if (S.outline === 'altitude') return hslToRgb(altitudeColor(p.alt_rounded));
    if (S.palette === 'altitude') return OutlineADSBColor;
    return sn.pal[sn.catOf(p)].line;
  };

  // ---------- outline width: heavier for alerts and the altitude ring ----------
  const origMarkerUpd = P.updateMarker;
  P.updateMarker = function (moved) {
    const alert = this.position && sn.alertOf(this);
    const k = alert ? (sn.moving ? 1.35 : 1.9) : (S.outline === 'altitude' ? 2.2 : 1);
    const ow = outlineWidth;
    outlineWidth = ow * k;
    try { origMarkerUpd.call(this, moved); } finally { outlineWidth = ow; }
    if (webgl && !this.marker && this.markerDrawn) {
      if (alert && sn.moving && sn.ovSync(this, alert)) { this._snOv = true; if (this.glMarker) this.glMarker.set('scale', 0); }
      else if (this._snOv) sn.ovDrop(this.icao);
    }
  };

  // ---------- animated alerts: one small DOM overlay per alerting aircraft ----------
  // While alerts animate, an alerting aircraft is drawn as an OpenLayers
  // Overlay (an SVG in a div) instead of on the map canvas. Its color loop
  // is a CSS animation on `color` (fill and glow use currentColor), phased
  // to one shared clock, so the browser repaints only those small elements
  // and the map canvas is never redrawn for the animation. The canvas keeps
  // the aircraft's label. The same shapes, scale and rotation as tar1090.
  sn.ovs = new Map();
  // Keyframes from the shared alert sets, one OKLab-eased stop every 110 ms
  // (33 per military loop). They animate two registered custom properties
  // on the overlay container, which every alert overlay inherits: one clock
  // for all aircraft, always in phase. Stepped (default) holds each stop, so
  // the browser repaints about 9 times a second instead of every frame;
  // smooth interpolates between the stops at the display rate.
  sn.STOP_MS = 110;
  const VAR = { military: '--sn-mil', emergency: '--sn-emg' };
  (() => {
    let css = '';
    for (const set of Object.keys(A.ALERT_SETS)) {
      const ring = A.alertRing(set, Math.round(A.ALERT_SETS[set].period / sn.STOP_MS));
      css += `@property ${VAR[set]} { syntax: '<color>'; inherits: true; initial-value: ${A.ALERT_SETS[set].still}; }\n`;
      css += `@keyframes sn-loop-${set} {` + ring.map((c, i) => `${(i * 100 / ring.length).toFixed(3)}% { ${VAR[set]}: ${c}; }`).join(' ') + ` 100% { ${VAR[set]}: ${ring[0]}; } }\n`;
    }
    css += `.sn-animating { animation: sn-loop-military ${A.ALERT_SETS.military.period}ms step-end infinite, sn-loop-emergency ${A.ALERT_SETS.emergency.period}ms step-end infinite; }\n`;
    css += `.sn-animating.sn-smooth { animation-timing-function: linear, linear; }\n`;
    const st = document.createElement('style');
    st.textContent = css;
    document.head.appendChild(st);
  })();
  // Run the clock only while something is alerting.
  sn.clock = () => {
    const box = typeof OLMap !== 'undefined' && OLMap && OLMap.getOverlayContainerStopEvent();
    if (!box) return;
    box.classList.toggle('sn-animating', sn.ovs.size > 0 && sn.moving);
    box.classList.toggle('sn-smooth', !!S.smooth);
  };
  const labelOnly = (p) => {
    const ms = p.markerStyle;
    if (p._snLabelFor !== ms) { p._snLabelFor = ms; p._snLabel = new ol.style.Style({ text: ms.getText(), zIndex: ms.getZIndex() }); }
    return p._snLabel;
  };
  sn.ovDrop = (hex) => {
    const o = sn.ovs.get(hex);
    if (!o) return;
    if (typeof OLMap !== 'undefined' && OLMap) OLMap.removeOverlay(o.ov);
    sn.ovs.delete(hex);
    if (!sn.ovs.size) sn.clock();
    const p = g.planes[hex];
    if (p) { p._snOv = false; if (p.marker && p.markerStyle) p.marker.setStyle(p.markerStyle); }
  };
  sn.ovSync = (p, alert) => {
    if (typeof OLMap === 'undefined' || !OLMap || !p.olPoint || !p.shape) return false;
    let o = sn.ovs.get(p.icao);
    if (!o) {
      const el = document.createElement('div');
      el.className = 'sn-ov';
      el.addEventListener('click', (ev) => { ev.stopPropagation(); selectPlaneByHex(p.icao, { follow: false }); });
      o = { el, ov: new ol.Overlay({ element: el, positioning: 'center-center', stopEvent: true, className: 'sn-ovc ol-overlay-container' }), key: '', rot: null, pos: null };
      OLMap.addOverlay(o.ov);
      sn.ovs.set(p.icao, o);
      sn.clock();
    }
    const line = window.snOutline(p);
    const key = `${p.shape.name}|${p.scale.toFixed(3)}|${p.strokeWidth.toFixed(3)}|${alert}|${line}|${p.selected ? 1 : 0}`;
    if (o.key !== key) {
      o.key = key;
      o.el.className = `sn-ov sn-ov-${alert}${p.selected ? ' sn-ov-sel' : ''}${S.glow ? ' sn-ov-glow' : ''}`;
      o.el.style.setProperty('--sn-px', Math.round(Math.max(p.shape.w, p.shape.h) * p.scale) + 'px');
      o.el.innerHTML = `<div class="sn-ov-r">${svgShapeToSVG(p.shape, 'currentColor', line, p.strokeWidth, p.scale)}</div>`;
      o.el.title = (p.flight || p.registration || p.icao).trim();
      o.rot = null;
    }
    const c = p.olPoint.getCoordinates();
    if (!o.pos || o.pos[0] !== c[0] || o.pos[1] !== c[1]) { o.pos = c.slice(); o.ov.setPosition(c); }
    const rot = p.shape.noRotate ? 0 : Math.round(p.rotation + OLMap.getView().getRotation() * 180 / Math.PI);
    if (rot !== o.rot) { o.rot = rot; o.el.firstChild.style.transform = `rotate(${rot}deg)`; }
    o.el.style.zIndex = p.selected ? 3 : 2;
    return true;
  };

  // ---------- steady alerts (animation off or reduced motion): glow on the canvas ----------
  const glowCache = new Map();
  function glowStyle(hex, px, z) {
    const key = hex + px + '|' + z;
    let st = glowCache.get(key);
    if (st) return st;
    const c = document.createElement('canvas');
    c.width = c.height = 64;
    const g2 = c.getContext('2d'), grd = g2.createRadialGradient(32, 32, 2, 32, 32, 32);
    const [r, gg, b] = A.hex2rgb(hex);
    grd.addColorStop(0, `rgba(${r},${gg},${b},0.55)`);
    grd.addColorStop(0.45, `rgba(${r},${gg},${b},0.28)`);
    grd.addColorStop(1, `rgba(${r},${gg},${b},0)`);
    g2.fillStyle = grd;
    g2.fillRect(0, 0, 64, 64);
    st = new ol.style.Style({ image: new ol.style.Icon({ img: c, size: [64, 64], scale: px / 64 }), zIndex: z });
    if (glowCache.size > 600) glowCache.clear();
    glowCache.set(key, st);
    return st;
  }
  // Called after every upstream updateIcon: decides how this aircraft is drawn.
  sn.style = function (p) {
    if (!p.marker || !p.markerStyle) return;
    const alert = sn.alertOf(p);
    if (alert && sn.moving && sn.ovSync(p, alert)) {
      p._snOv = true;
      if (!webgl) p.marker.setStyle(labelOnly(p));
      return;
    }
    if (p._snOv) sn.ovDrop(p.icao);
    if (webgl) return;
    let key = null, style = p.markerStyle;
    if (alert && S.glow) {
      const hex = A.ALERT_SETS[alert].glow;
      const px = Math.max(24, Math.round(Math.max(p.shape.w, p.shape.h) * p.scale * 2.1 / 4) * 4);
      const z = p.markerStyle.getZIndex() || 0;
      key = hex + px + z;
      if (p._snGlowKey === key && p._snGlowFor === p.markerStyle && p.marker.getStyle() !== p.markerStyle) return;
      style = [glowStyle(hex, px, z), p.markerStyle];
    } else if (!p._snGlowKey && p.marker.getStyle() === p.markerStyle) return;
    p._snGlowKey = key;
    p._snGlowFor = p.markerStyle;
    p.marker.setStyle(style);
  };
  const origIcon = P.updateIcon;
  P.updateIcon = function () {
    const r = origIcon.apply(this, arguments);
    sn.style(this);
    return r;
  };
  // WebGL draws its own icon: hide it under an animated overlay.
  const origRgb = P.setMarkerRgb;
  P.setMarkerRgb = function () {
    origRgb.apply(this, arguments);
    if (this._snOv && this.glMarker) this.glMarker.set('scale', 0);
  };
  const origClear = P.clearMarker;
  P.clearMarker = function () {
    if (this._snOv) sn.ovDrop(this.icao);
    return origClear.apply(this, arguments);
  };

  // ---------- legend toggles ----------
  const origFiltered = P.isFiltered;
  P.isFiltered = function () {
    if (origFiltered.call(this)) return true;
    return !this.selected && sn.hidden.size > 0 && sn.hidden.has(sn.catOf(this));
  };

  return sn;
})();
