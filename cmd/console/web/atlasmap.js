'use strict';
// Shared map layers for every console map (addBaseMaps in app.js calls
// ATLAS.attach). Base maps and overlays come from /api/map/sources: the
// console's own cached sources plus atlas's catalog, which the hub proxies at
// /atlas/ with the key added server-side (atlas.go). Overlays have opacity
// sliders; timed ones (radar, GOES, daily imagery) can loop their recent
// frames; POI layers from atlas projects (SpectraNode, WanderMage, ...) load
// for the visible area. "Auto" follows the console skin: the atlas vector
// style for that skin when atlas is reachable, the cached raster maps when
// it isn't. A small dot on the map chip shows atlas: edge / direct / offline.

const ATLAS = (() => {
  let status = { state: 'unknown' };
  let srcP = null, srcAt = 0, poiP = null, poiAt = 0;
  const maps = new Set();
  const protocolHooks = [];
  let transport = null; // optional (path, {signal}) => Promise<Blob>, e.g. WebTransport / batch
  const live = () => status.state === 'edge' || status.state === 'direct';
  const ls = {
    get(k, d) { try { const v = localStorage.getItem(k); return v == null ? d : v; } catch { return d; } },
    set(k, v) { try { localStorage.setItem(k, v); } catch { } },
    json(k, d) { try { return JSON.parse(localStorage.getItem(k) || '') ?? d; } catch { return d; } },
  };

  async function poll() {
    const was = status.state;
    try { status = await api('api/atlas/status'); } catch { status = { state: 'unknown' }; }
    if (status.state !== was) { srcP = null; for (const m of maps) m._base?.refresh(); }
    else for (const m of maps) m._atlasDot?.();
  }
  setTimeout(poll, 300); setInterval(poll, 30000);

  const sources = () => {
    if (!srcP || Date.now() - srcAt > 10 * 60000) { srcAt = Date.now(); srcP = api('api/map/sources').catch(() => []); }
    return srcP;
  };
  const poiLayers = () => {
    if (status.state === 'off') return Promise.resolve([]);
    if (!poiP || Date.now() - poiAt > 5 * 60000) { poiAt = Date.now(); poiP = api('atlas/api/poi/layers').then(r => r.layers || []).catch(() => []); }
    return poiP;
  };
  const tileUrl = (s) => s.href || `tiles/${s.id}/{z}/{x}/{y}`;
  const isDark = () => (typeof themeIsDark === 'function' ? themeIsDark() : true);
  function styleId() {
    const skin = document.documentElement.dataset.skin || '';
    const themes = status.themes || [];
    const cands = [];
    if (!isDark()) cands.push(`skin-${skin}-light`);
    cands.push(`skin-${skin}`, `sn-${skin}`);
    for (const c of cands) if (themes.includes(c)) return c;
    return isDark() ? 'dark' : 'light';
  }

  // ---- MapLibre (vector styles) inside Leaflet, loaded on first use ----
  let glP = null;
  function loadGL() {
    return glP ||= (async () => {
      const mod = await import('./vendor/maplibre-gl/maplibre-gl.mjs');
      window.maplibregl = mod;
      if (!document.querySelector('link[data-maplibre]')) {
        const ln = Object.assign(document.createElement('link'), { rel: 'stylesheet', href: 'vendor/maplibre-gl/maplibre-gl.css' });
        ln.dataset.maplibre = '1';
        document.head.append(ln);
      }
      await new Promise((ok, bad) => { const s = document.createElement('script'); s.src = 'vendor/leaflet-maplibre-gl.js'; s.onload = ok; s.onerror = bad; document.head.append(s); });
      for (const f of protocolHooks) { try { f(mod); } catch (e) { console.warn('atlas protocol hook', e); } }
      return mod;
    })();
  }

  // Leaflet tile layer that can use an alternate transport for atlas tiles.
  const AtlasTiles = L.TileLayer.extend({
    createTile(coords, done) {
      if (!transport || !this.options.atlas) return L.TileLayer.prototype.createTile.call(this, coords, done);
      const img = document.createElement('img');
      img.alt = ''; img.setAttribute('role', 'presentation');
      const ac = new AbortController(); img._ac = ac;
      transport(this.getTileUrl(coords), { signal: ac.signal })
        .then((b) => { img.onload = () => { URL.revokeObjectURL(img.src); done(null, img); }; img.src = URL.createObjectURL(b); })
        .catch((e) => done(e, img));
      return img;
    },
    _removeTile(key) { const t = this._tiles[key]; t?.el?._ac?.abort(); return L.TileLayer.prototype._removeTile.call(this, key); },
  });
  const layerFor = (s, opts) => new AtlasTiles(tileUrl(s), {
    maxZoom: 20, maxNativeZoom: s.max_zoom || 18, attribution: esc(s.attribution || ''), keepBuffer: 6, updateWhenIdle: true,
    atlas: !!s.href, ...opts,
  });

  // ---- viewport prediction: warm the tiles where the view is heading ----
  function predictor(m, st) {
    let last = null, ac = null, timer = 0;
    m.on('movestart', () => { last = null; });
    m.on('move', () => {
      const now = performance.now(), c = m.project(m.getCenter());
      if (last && now - last.t > 30) {
        const vx = (c.x - last.c.x) / (now - last.t), vy = (c.y - last.c.y) / (now - last.t);
        clearTimeout(timer);
        timer = setTimeout(() => warm(c.add(L.point(vx * 700, vy * 700))), 120);
      }
      last = { t: now, c };
    });
    function warm(pc) {
      const layers = [st.base, ...Object.values(st.overlays)].filter(l => l && l.getTileUrl);
      if (!layers.length) return;
      ac?.abort(); ac = new AbortController();
      const z = Math.round(m.getZoom()), size = m.getSize();
      const half = size.divideBy(2);
      const scale = m.getZoomScale(z, m.getZoom());
      const px = (p) => p.multiplyBy(scale);
      const nw = px(pc.subtract(half)).divideBy(256).floor(), se = px(pc.add(half)).divideBy(256).floor();
      const vis = m.getPixelBounds();
      const vnw = px(vis.min).divideBy(256).floor(), vse = px(vis.max).divideBy(256).floor();
      let n = 0;
      for (let x = nw.x; x <= se.x && n < 24; x++) for (let y = nw.y; y <= se.y && n < 24; y++) {
        if (x >= vnw.x && x <= vse.x && y >= vnw.y && y <= vse.y) continue; // already loading
        if (y < 0 || y >= 2 ** z) continue;
        const xx = ((x % 2 ** z) + 2 ** z) % 2 ** z;
        for (const l of layers) {
          if (z > (l.options.maxNativeZoom ?? 18)) continue;
          const u = l.getTileUrl(Object.assign(L.point(xx, y), { z }));
          n++;
          (transport && l.options.atlas ? transport(u, { signal: ac.signal }) : fetch(u, { signal: ac.signal, priority: 'low' })).catch(() => { });
        }
      }
    }
  }

  // ---- POI layers (atlas projects) ----
  function poiLayer(m, info, color) {
    const g = L.layerGroup();
    let busy = false, ac = null;
    const load = async () => {
      if (!m.hasLayer(g) || busy) return;
      busy = true; ac?.abort(); ac = new AbortController();
      const b = m.getBounds();
      const bbox = [b.getWest(), b.getSouth(), b.getEast(), b.getNorth()].map(v => v.toFixed(4)).join(',');
      try {
        const fc = await fetch(`atlas/api/poi/layers/${encodeURIComponent(info.id)}/features?bbox=${bbox}&limit=2000`, { signal: ac.signal }).then(r => r.ok ? r.json() : null);
        if (!fc) return;
        g.clearLayers();
        L.geoJSON(fc, {
          pointToLayer: (_f, ll) => L.circleMarker(ll, { radius: 5, color: '#fff', weight: 1, fillColor: color, fillOpacity: 0.9 }),
          style: () => ({ color, weight: 2, fillOpacity: 0.12 }),
          onEachFeature: (f, l) => {
            const p = f.properties || {};
            const id = f.id ?? p.id ?? '';
            const link = info.link_template ? info.link_template.replace(/\{(\w+)\}/g, (_, k) => encodeURIComponent(k === 'id' ? id : p[k] ?? '')) : '';
            const rows = Object.entries(p).filter(([k, v]) => !k.startsWith('_') && v !== '' && v != null).slice(0, 18)
              .map(([k, v]) => `<tr><td>${esc(k)}</td><td>${esc(typeof v === 'object' ? JSON.stringify(v) : v)}</td></tr>`).join('');
            l.bindPopup(`<b>${esc(p.name || p.label || id)}</b><br><small>${esc(info.name)} · ${esc(info.project)}</small><table class="poi-tbl">${rows}</table>${link ? `<a href="${esc(link)}" target="_blank" rel="noopener">Open in ${esc(info.project)}</a>` : ''}`);
            if (p.label || p.name) l.bindTooltip(esc(p.label || p.name), { direction: 'top' });
          },
        }).addTo(g);
      } catch { } finally { busy = false; }
    };
    g.on('add', load);
    m.on('moveend', load);
    if (info.kind === 'live') g._timer = setInterval(load, 15000);
    g.on('remove', () => { clearInterval(g._timer); m.off('moveend', load); });
    return g;
  }
  const PAL = ['#2b6cb0', '#c05621', '#2f855a', '#b83280', '#6b46c1', '#c53030', '#0f766e', '#975a16'];
  const poiColor = (l, i) => { try { return (typeof l.style === 'string' ? JSON.parse(l.style) : l.style)?.color || PAL[i % PAL.length]; } catch { return PAL[i % PAL.length]; } };

  // ---- the picker ----
  function attach(m, key) {
    maps.add(m);
    const st = {
      base: null, labels: null, gl: null, overlays: {}, pois: {}, loops: {},
      choice: ls.get('sn_base_' + key, 'auto'),
      ov: ls.json('sn_ov_' + key, {}), op: ls.json('sn_op_' + key, {}), poi: ls.json('sn_poi_' + key, {}),
    };
    const save = () => { ls.set('sn_base_' + key, st.choice); ls.set('sn_ov_' + key, JSON.stringify(st.ov)); ls.set('sn_op_' + key, JSON.stringify(st.op)); ls.set('sn_poi_' + key, JSON.stringify(st.poi)); };
    const ctl = L.control({ position: 'bottomleft' });
    ctl.onAdd = () => {
      const box = L.DomUtil.create('div', 'base-switch');
      L.DomEvent.disableClickPropagation(box); L.DomEvent.disableScrollPropagation(box);
      st.dot = h('span', { class: 'atlas-dot', title: 'atlas' });
      st.chip = h('button', { class: 'base-chip', type: 'button' }, 'Map');
      st.menu = h('div', { class: 'base-menu atlas-menu', hidden: true });
      st.chip.onclick = () => { st.menu.hidden = !st.menu.hidden; if (!st.menu.hidden) render(); };
      box.append(st.menu, h('span', { class: 'atlas-chiprow' }, st.dot, st.chip));
      return box;
    };
    ctl.addTo(m);
    m._atlasDot = () => {
      if (!st.dot) return;
      st.dot.dataset.state = status.state;
      st.dot.title = status.state === 'off' ? 'atlas not configured' : `atlas: ${status.state}${status.latency_ms != null ? ` · ${status.latency_ms} ms` : ''}${status.state === 'offline' ? ' (using the hub cache)' : ''}`;
    };
    predictor(m, st);

    async function setBase(all) {
      const bases = all.filter(s => !s.overlay);
      let id = st.choice;
      if (id === 'auto') id = live() ? 'atlas-vector' : (isDark() ? 'esri_dark' : 'esri_topo');
      if (id === 'satellite') id = 'atlas-imagery';
      for (const l of [st.base, st.labels, st.gl]) if (l) m.removeLayer(l);
      st.base = st.labels = st.gl = null;
      const fixed = id.startsWith('atlas-style:') ? id.slice(12) : '';
      if ((id === 'atlas-vector' || fixed) && status.state !== 'off') {
        try {
          await loadGL();
          st.gl = L.maplibreGL({ style: new URL(`atlas/styles/${fixed || styleId()}.json`, location.href).href, attributionControl: false, interactive: false,
            attribution: '<a href="https://www.openstreetmap.org/copyright" target="_blank" rel="noopener">© OpenStreetMap contributors</a> (ODbL) · Protomaps · USGS 3DEP · via atlas' }).addTo(m);
          st.gl.getContainer?.().classList.add('atlas-gl');
          st.chip.textContent = (st.choice === 'auto' ? 'Auto · ' : '') + 'Atlas ' + (fixed || styleId()).replace(/^skin-/, '');
          return;
        } catch (e) { console.warn('atlas vector style', e); id = isDark() ? 'esri_dark' : 'esri_topo'; }
      }
      const src = bases.find(s => s.id === id) || bases.find(s => s.id === (isDark() ? 'esri_dark' : 'esri_topo')) || bases[0];
      if (!src) return;
      st.base = layerFor(src).addTo(m); st.base.bringToBack();
      const labId = src.labels || (src.id === 'atlas-imagery' || src.id === 'atlas-naip' || src.id === 'atlas-esri-clarity' ? 'atlas-esri-places' : '');
      const lab = labId && all.find(s => s.id === labId);
      if (lab) st.labels = layerFor(lab, { pane: 'overlayPane', opacity: 0.9 }).addTo(m);
      st.chip.textContent = (st.choice === 'auto' ? 'Auto · ' : st.choice === 'satellite' ? 'Satellite · ' : '') + src.name;
    }

    function setOverlays(all) {
      const ovs = all.filter(s => s.overlay);
      for (const o of ovs) {
        const want = !!st.ov[o.id];
        const op = st.op[o.id] ?? o.opacity ?? (o.id === 'esri_hillshade' ? 0.35 : 0.6);
        if (want && !st.overlays[o.id]) st.overlays[o.id] = layerFor(o, { pane: 'overlayPane', opacity: op, zIndex: 5 }).addTo(m);
        if (!want && st.overlays[o.id]) { stopLoop(o.id); m.removeLayer(st.overlays[o.id]); delete st.overlays[o.id]; }
        if (want) st.overlays[o.id].setOpacity(op);
      }
    }

    async function setPOIs() {
      const ls2 = await poiLayers();
      ls2.forEach((info, i) => {
        const want = !!st.poi[info.id];
        if (want && !st.pois[info.id]) st.pois[info.id] = poiLayer(m, info, poiColor(info, i)).addTo(m);
        if (!want && st.pois[info.id]) { m.removeLayer(st.pois[info.id]); delete st.pois[info.id]; }
      });
    }

    function stopLoop(id) { if (st.loops[id]) { clearInterval(st.loops[id].timer); delete st.loops[id]; } }
    async function toggleLoop(o) {
      const l = st.overlays[o.id];
      if (!l) return;
      if (st.loops[o.id]) { stopLoop(o.id); l.setUrl(tileUrl(o)); render(); return; }
      const aid = o.id.replace(/^atlas-/, '');
      try {
        const fr = await api(`atlas/api/frames/${aid}?n=12`);
        const frames = (fr.frames || []).slice().reverse();
        if (!frames.length) return;
        let i = 0;
        st.loops[o.id] = { frames, timer: setInterval(() => { l.setUrl(tileUrl(o) + '?t=' + frames[i]); st.loops[o.id].at = frames[i]; i = (i + 1) % frames.length; }, 900) };
        render();
      } catch (e) { console.warn('frames', e); }
    }

    async function apply() {
      const all = await sources();
      await setBase(all);
      setOverlays(all);
      setPOIs();
      m._atlasDot();
      if (!st.menu.hidden) render();
    }

    async function render() {
      const all = await sources();
      const pois = await poiLayers();
      const bases = all.filter(s => !s.overlay);
      const usedAsLabels = new Set(bases.map(s => s.labels).filter(Boolean));
      const ovs = all.filter(s => s.overlay && !usedAsLabels.has(s.id));
      const off = !live();
      const item = (sid, label, sub, dis) => h('button', { class: 'base-item' + (st.choice === sid ? ' on' : '') + (dis ? ' dim' : ''), type: 'button', title: sub || '', onclick: () => {
        st.choice = sid; save(); apply();
      } }, label, sub ? h('small', {}, ' ' + sub) : '');
      const groups = {};
      for (const s of bases) (groups[s.group || 'Other'] ||= []).push(s);
      const fresh = (s) => s.freshness?.latest_frame ? `latest ${s.freshness.latest_frame}` : s.freshness?.cycle_next ? `chart cycle to ${s.freshness.cycle_next}` : s.live ? 'live' : '';
      const ovRow = (o) => {
        const on = !!st.ov[o.id], op = st.op[o.id] ?? o.opacity ?? 0.6;
        const timed = /^atlas-(radar|goes-|gibs-)/.test(o.id) || o.live;
        return h('div', { class: 'atlas-ov' + (off && o.href ? ' dim' : '') },
          h('label', { class: 'base-ov', title: [o.description, o.license, fresh(o)].filter(Boolean).join(' · ') },
            h('input', { type: 'checkbox', checked: on, onchange: (ev) => { st.ov[o.id] = ev.target.checked; save(); setOverlays(all); render(); } }), o.name),
          on ? h('input', { type: 'range', min: 0.1, max: 1, step: 0.05, value: op, class: 'atlas-op', 'aria-label': o.name + ' opacity', oninput: (ev) => {
            st.op[o.id] = +ev.target.value; st.overlays[o.id]?.setOpacity(+ev.target.value); save();
          } }) : '',
          on && timed && o.href ? h('button', { class: 'atlas-loop', type: 'button', title: 'Loop the last frames', onclick: () => toggleLoop(o) }, st.loops[o.id] ? '■' : '▶') : '');
      };
      const ovGroups = {};
      for (const o of ovs) (ovGroups[o.group || 'Overlays'] ||= []).push(o);
      const poiGroups = {};
      pois.forEach((p, i) => (poiGroups[p.project] ||= []).push([p, i]));
      const stLine = status.state === 'off' ? 'atlas not set up on this hub' : status.state === 'offline' ? 'atlas offline: cached tiles only' : status.state === 'unknown' ? 'atlas: checking…' : `atlas via ${status.state} · ${status.upstream || ''}${status.latency_ms != null ? ' · ' + status.latency_ms + ' ms' : ''}`;
      st.menu.replaceChildren(
        h('div', { class: 'atlas-status', 'data-state': status.state }, stLine),
        h('h4', {}, 'Base map'),
        item('auto', 'Auto (follows theme)', live() ? 'atlas ' + styleId() : 'cached'),
        status.state !== 'off' ? item('atlas-vector', 'Atlas streets (skin colours)', styleId(), off) : '',
        ...['aviation', 'aviation-ifr', 'radio', 'hybrid', 'terrain'].filter(t => (status.themes || []).includes(t)).map(t => item('atlas-style:' + t, 'Atlas ' + t.replace('-', ' '), 'vector', off)),
        all.some(s => s.id === 'atlas-imagery') ? item('satellite', 'Satellite (best cached)', 'NAIP where seeded, else USGS') : '',
        all.some(s => s.id === 'atlas-esri-clarity') ? item('atlas-esri-clarity', 'Latest imagery (Esri Clarity)', off ? 'online only' : 'online', off) : '',
        ...Object.entries(groups).flatMap(([g, list]) => [h('h4', {}, g), ...list.map(s => item(s.id, s.name, '', off && !!s.href && /clarity/.test(s.id)))]),
        ...Object.entries(ovGroups).flatMap(([g, list]) => [h('h4', {}, g.startsWith('Atlas') ? g.replace('Atlas · ', 'Overlay · ') : g), ...list.map(ovRow)]),
        ...(pois.length ? [h('h4', {}, 'Points of interest')] : []),
        ...Object.entries(poiGroups).flatMap(([proj, list]) => [h('h5', {}, proj), ...list.map(([p, i]) => h('label', { class: 'base-ov', title: p.description || p.id },
          h('input', { type: 'checkbox', checked: !!st.poi[p.id], onchange: (ev) => { st.poi[p.id] = ev.target.checked; save(); setPOIs(); } }),
          h('span', { class: 'atlas-sw', style: `background:${poiColor(p, i)}` }), `${p.name} `, h('small', {}, `${p.count}${p.kind === 'live' ? ' live' : ''}`)))]),
      );
    }
    m._base = { refresh: apply, state: st };
    apply();
  }

  addEventListener('sn-look', () => { for (const m of maps) m._base?.refresh(); });

  // Pre-seed atlas for an area (trip planner). area: {route:[[lat,lon]...], corridor_km} | {center:[lat,lon], radius_km}
  async function seed(area, name) {
    if (!live()) throw new Error('atlas is offline, so map tiles were not pre-seeded');
    let geo;
    if (area.route?.length >= 2) geo = { polyline: area.route.map(p => [p[1], p[0]]), buffer_m: Math.min(10000, Math.max(1000, (area.corridor_km || 10) * 1000)) };
    else if (area.center) geo = { center: [area.center[1], area.center[0]], radius_km: Math.min(300, area.radius_km || 50) };
    else throw new Error('pick a route or a circle to pre-seed map tiles');
    const small = geo.radius_km != null ? geo.radius_km <= 15 : false;
    const jobs = [
      { name: `${name} · USGS`, layers: ['usgs-topo', 'usgs-imagery', 'usgs-imagery-topo'], minzoom: 0, maxzoom: geo.radius_km > 80 ? 14 : geo.polyline ? 15 : 16, ...geo },
      { name: `${name} · NAIP`, layers: ['naip'], minzoom: 12, maxzoom: small ? 18 : 17, ...geo, ...(geo.polyline ? { buffer_m: Math.min(geo.buffer_m, 2500) } : { radius_km: Math.min(geo.radius_km, 40) }) },
    ];
    const out = [];
    for (const j of jobs) {
      const est = await api('atlas/api/seed/estimate', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(j) });
      const r = await api('atlas/api/seed', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(j) });
      out.push({ ...r, est });
    }
    return out;
  }
  const seedStatus = (id) => api(`atlas/api/seed/${id}`);

  return {
    attach, seed, seedStatus, styleId, get status() { return status; }, live, refreshSources() { srcP = null; },
    // Delivery hooks (atlas:// MapLibre protocol, WebTransport / batch tile fetch).
    registerProtocol(fn) { protocolHooks.push(fn); if (window.maplibregl?.Map) fn(window.maplibregl); },
    setTransport(fn) { transport = fn; },
    loadGL,
  };
})();
