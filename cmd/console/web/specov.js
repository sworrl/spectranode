'use strict';
// Lines and numbers drawn on top of every spectrum chart: the noise floor,
// the line a signal has to cross to count, the peak and how far it stands
// over the floor, average and peak-hold traces, the known channels in view,
// the share of bins over the line, a small readout and a hover crosshair.
// The floor, threshold, peak, occupancy and clipping come from the scanner
// (cmd/scanner/specstats.go), worked out on the full-resolution FFT; the
// browser only sees bins already reduced to screen width, which would read
// the floor high. Which lines show is one choice per browser, shared by
// every chart.

const SOV = (() => {
  const KEYS = [
    ['floor', 'Floor', 'The noise floor the scanner measures: where nothing is transmitting.'],
    ['thr', 'Threshold', 'Floor plus the scanner\'s squelch margin (the mapping sweep\'s heard margin on sweeps). A channel has to rise this far over the floor to count.'],
    ['peak', 'Peak', 'The strongest bin, with its frequency, level and how far it stands over the floor (SNR).'],
    ['avg', 'Average', 'A running average of the frames, so noise settles and steady carriers stand out.'],
    ['hold', 'Peak hold', 'The highest each bin has been lately, falling back slowly. Catches short bursts.'],
    ['chan', 'Channels', 'Known channels in view, from the scanner\'s channel list and the frequency database, shaded across their bandwidth.'],
    ['occ', 'Over threshold', 'A strip along the bottom under every bin over the threshold, and the share of bins that are.'],
    ['stats', 'Readout', 'Floor, peak, SNR, resolution, FFT size, window, span, frame rate and ADC clipping.'],
  ];
  const DEF = { floor: true, thr: true, peak: true, avg: true, hold: true, chan: true, occ: true, stats: true };
  let pref = { ...DEF };
  try { Object.assign(pref, JSON.parse(localStorage.getItem('sn-sov') || '{}')); } catch { }
  const legends = new Set();

  function on(k) { return !!pref[k]; }
  function toggle(k) {
    pref[k] = !pref[k];
    try { localStorage.setItem('sn-sov', JSON.stringify(pref)); } catch { }
    for (const el of legends) { if (!el.isConnected) { legends.delete(el); continue; } paintLegend(el); }
    dispatchEvent(new Event('sov-change'));
  }
  function paintLegend(el) {
    for (const b of el.querySelectorAll('button[data-k]')) b.setAttribute('aria-pressed', String(on(b.dataset.k)));
  }
  // legend: one row of toggles; keys limits it to what a chart has
  function legend(keys) {
    const ks = keys ? KEYS.filter(k => keys.includes(k[0])) : KEYS;
    const el = h('div', { class: 'sov-leg', role: 'group', 'aria-label': 'Chart overlays' },
      ...ks.map(([k, label, tip]) => h('button', { type: 'button', class: 'sov-t', 'data-k': k, title: tip, 'aria-pressed': String(on(k)), onclick: () => toggle(k) },
        h('i', { class: 'sov-sw sov-sw-' + k, 'aria-hidden': 'true' }), label)),
      typeof mathHelp === 'function' ? mathHelp('specov') : '');
    legends.add(el);
    return el;
  }

  // ---- colours, read from the chart's own element (the waterfall is always dark)
  let gen = 0;
  const bump = () => { gen++; };
  matchMedia('(prefers-color-scheme: dark)').addEventListener?.('change', bump);
  new MutationObserver(bump).observe(document.documentElement, { attributes: true, attributeFilter: ['data-theme', 'data-skin', 'class'] });
  const palCache = new WeakMap();
  function pal(el) {
    let p = palCache.get(el);
    if (p && p.gen === gen) return p;
    const cs = getComputedStyle(el), v = (n, d) => cs.getPropertyValue(n).trim() || d;
    p = { gen, floor: v('--sov-floor', '#8a96a3'), thr: v('--sov-thr', '#c06be0'), peak: v('--sov-peak', '#ebe6dc'), chan: v('--sov-chan', '#4cc38a'),
      avg: v('--accent', '#f2a33a'), hold: v('--accent-2', '#8ec5ff'), fg: v('--sov-cross', v('--fg', '#ebe6dc')), muted: v('--muted', '#969188'),
      bg: v('--sov-bg', 'rgba(11,12,14,.78)'), mono: v('--mono', 'monospace') };
    palCache.set(el, p);
    return p;
  }

  // ---- geometry: a plain object each chart keeps and refills, so drawing allocates nothing
  // G = { L, R, T, B (canvas px), f0, f1 (Hz), d0, d1 (dB at B and T), s (device px per CSS px) }
  const X = (G, hz) => G.L + (hz - G.f0) / (G.f1 - G.f0) * (G.R - G.L);
  const Y = (G, db) => G.B - (db - G.d0) / (G.d1 - G.d0) * (G.B - G.T);
  const clampY = (G, y) => Math.max(G.T, Math.min(G.B, y));
  // the floor at a frequency: a flat level, or a per-bin row across f0..f1
  function floorAt(o, G, hz) {
    const r = o.floorRow;
    if (r && r.length) { const i = Math.max(0, Math.min(r.length - 1, Math.floor((hz - G.f0) / (G.f1 - G.f0) * r.length))); return r[i]; }
    return o.floor;
  }

  // ---- channels in view
  // From the scanner's channel list, the voice watch's windows and, for
  // spans up to 30 MHz, the frequency database. Fetched in the background;
  // a chart just draws whatever has arrived.
  const CH = { list: new Map(), at: 0, czAt: 0, ranges: new Map(), gen: 0, cache: new Map(), cacheGen: -1 };
  const add = (hz, bw, name, src) => {
    const k = Math.round(hz / 100);
    const old = CH.list.get(k);
    if (old && (old.src === 'scanner' || (old.src === 'watch' && src === 'db'))) { if (!old.name && name) old.name = name; return; }
    CH.list.set(k, { hz, bw: bw || (old && old.bw) || 12500, name: name || (old && old.name) || '', src });
  };
  async function loadChans(f0, f1) {
    if (typeof api !== 'function' || document.hidden) return;
    const now = Date.now(), jobs = [];
    if (now - CH.at > 300e3) {
      CH.at = now;
      jobs.push(api('api/scanner/channels').then(d => { for (const c of d.channels || []) add(c.freq_hz, c.bandwidth_hz, c.name, 'scanner'); }).catch(() => { }));
    }
    if (now - CH.czAt > 60e3) {
      CH.czAt = now;
      jobs.push(api('api/scanner/channelizer').then(d => {
        for (const dv of Object.values(d.devices || {})) for (const w of dv.windows || []) (w.freqs_hz || []).forEach((f, i) => add(f, 12500, (w.names || [])[i], 'watch'));
      }).catch(() => { }));
    }
    if (f1 - f0 <= 30e6 && f1 > f0) {
      const key = Math.floor(f0 / 1e5) + '-' + Math.ceil(f1 / 1e5);
      const r = CH.ranges.get(key);
      if (!r || now - r > 600e3) {
        CH.ranges.set(key, now);
        if (CH.ranges.size > 40) CH.ranges.delete(CH.ranges.keys().next().value);
        jobs.push(api(`api/freqdb/search?min_hz=${Math.floor(f0)}&max_hz=${Math.ceil(f1)}&radius_km=150&receivable=1&limit=300`)
          .then(d => { for (const c of d || []) add(c.freq_hz, c.bandwidth_hz, c.name || c.callsign, 'db'); }).catch(() => { }));
      }
    }
    if (jobs.length) { await Promise.all(jobs); CH.gen++; dispatchEvent(new Event('sov-chans')); }
  }
  // chans returns the channels in [f0, f1], the same array while nothing changed
  function chans(f0, f1) {
    if (CH.cacheGen !== CH.gen) { CH.cache.clear(); CH.cacheGen = CH.gen; }
    const key = f0 + '|' + f1;
    let out = CH.cache.get(key);
    if (out) return out;
    loadChans(f0, f1);
    out = [];
    for (const c of CH.list.values()) if (c.hz + c.bw / 2 >= f0 && c.hz - c.bw / 2 <= f1) out.push(c);
    out.sort((a, b) => a.hz - b.hz);
    if (CH.cache.size > 30) CH.cache.clear();
    CH.cache.set(key, out);
    return out;
  }
  function chanAt(list, hz) {
    for (const c of list || []) if (Math.abs(c.hz - hz) <= Math.max(c.bw / 2, 1)) return c;
    return null;
  }

  // ---- scanner settings the snapshots need (squelch margin, squelch FFT bin width)
  const CFG = { at: 0, squelch: null, sqBinHz: null };
  function cfg() {
    if (typeof api === 'function' && Date.now() - CFG.at > 60e3) {
      CFG.at = Date.now();
      api('api/scanner/state').then(s => { CFG.squelch = s.squelch_db; dispatchEvent(new Event('sov-change')); }).catch(() => { });
      api('api/scanner/dsp').then(d => { CFG.sqBinHz = d.capture?.squelch_bin_hz; }).catch(() => { });
    }
    return CFG;
  }

  // ---- drawing
  // under: channel shading, drawn before the traces
  function under(g, G, o, p) {
    if (!on('chan') || !o.chans?.length) return;
    const list = o.chans, s = G.s, n = list.length, W = G.R - G.L;
    const dense = n > W / (5 * s);
    g.save();
    g.fillStyle = p.chan; g.strokeStyle = p.chan; g.lineWidth = 1;
    let lastLabel = -1e9;
    for (let i = 0; i < n; i++) {
      const c = list[i], xa = X(G, c.hz - c.bw / 2), xb = X(G, c.hz + c.bw / 2), xc = X(G, c.hz);
      if (!dense && xb - xa >= 1.5) { g.globalAlpha = 0.1; g.fillRect(xa, G.T, xb - xa, G.B - G.T); }
      g.globalAlpha = 0.65; g.beginPath(); g.moveTo(xc, G.T); g.lineTo(xc, G.T + 5 * s); g.stroke();
      if (!o.compact && !dense && c.name && n <= 40 && xc - lastLabel > 80 * s && xc < G.R - 30 * s) {
        g.globalAlpha = 0.9; g.font = `${9 * s}px ${p.mono}`;
        const t = c.name.length > 16 ? c.name.slice(0, 15) + '…' : c.name;
        g.fillText(t, Math.max(G.L + 2 * s, xc - g.measureText(t).width / 2), G.T + 14 * s + (o.labelRow || 0) * 10 * s);
        lastLabel = xc;
      }
    }
    g.restore();
  }

  // over: floor, threshold, the over-threshold strip and the peak marker
  function over(g, G, o, p) {
    const s = G.s;
    const hasFloor = Number.isFinite(o.floor) || (o.floorRow && o.floorRow.length);
    g.save();
    g.lineWidth = 1.2 * s;
    if (hasFloor && on('floor')) line(g, G, o, 0, p.floor, [5 * s, 4 * s]);
    const m = Number.isFinite(o.margin) ? o.margin : null;
    if (hasFloor && m != null && on('thr')) line(g, G, o, m, p.thr, [2 * s, 3 * s]);
    // bins over the threshold: a strip along the bottom
    if (hasFloor && m != null && on('occ') && o.row) {
      const r = o.row, n = o.n || r.length, a = o.rowA || 0, b = o.rowB == null ? 1 : o.rowB;
      g.fillStyle = p.thr; g.globalAlpha = 0.85;
      let run = -1;
      for (let i = 0; i <= n; i++) {
        let hit = false;
        if (i < n) { const hz = G.f0 + (i + 0.5) / n * (G.f1 - G.f0); hit = a + b * r[i] >= floorAt(o, G, hz) + m; }
        if (hit && run < 0) run = i;
        if (!hit && run >= 0) { const xa = G.L + run / n * (G.R - G.L), xb = G.L + i / n * (G.R - G.L); g.fillRect(xa, G.B - 3 * s, Math.max(1, xb - xa), 3 * s); run = -1; }
      }
      g.globalAlpha = 1;
    }
    // labels at the right end of the lines
    if (!o.compact && hasFloor) {
      g.font = `${9 * s}px ${p.mono}`;
      const fl = floorAt(o, G, G.f1);
      if (on('floor') && Number.isFinite(fl)) tag(g, G, `floor ${fl.toFixed(1)}`, Y(G, fl) + 11 * s, p.floor, p);
      if (on('thr') && m != null && Number.isFinite(fl)) tag(g, G, `${o.marginName || 'threshold'} +${m}`, Y(G, fl + m) - 3 * s, p.thr, p);
    }
    // peak marker
    if (on('peak') && Number.isFinite(o.peakHz) && Number.isFinite(o.peakDb) && o.peakHz >= G.f0 && o.peakHz <= G.f1) {
      const x = X(G, o.peakHz), y = clampY(G, Y(G, o.peakDb));
      g.fillStyle = p.peak; g.strokeStyle = p.bg; g.lineWidth = 1;
      g.beginPath(); g.moveTo(x, y - 2 * s); g.lineTo(x - 4 * s, y - 9 * s); g.lineTo(x + 4 * s, y - 9 * s); g.closePath(); g.fill(); g.stroke();
      if (!o.compact) {
        g.font = `${9.5 * s}px ${p.mono}`;
        const t = `${fmtMHz(o.peakHz, G.f1 - G.f0)} ${o.peakDb.toFixed(1)}${Number.isFinite(o.snr) ? ` +${o.snr.toFixed(1)} dB` : ''}`;
        const w = g.measureText(t).width, tx = Math.max(G.L + 2 * s, Math.min(G.R - w - 4 * s, x - w / 2));
        const minPeakY = (on('chan') && o.chans?.length) ? G.T + 27 * s : G.T + 11 * s;
        let ty = y - 12 * s;
        if (ty < minPeakY) ty = Math.min(G.B - 4 * s, Math.max(minPeakY, y + 12 * s));
        g.fillStyle = p.bg; g.globalAlpha = 0.8; g.fillRect(tx - 2 * s, ty - 9 * s, w + 4 * s, 12 * s); g.globalAlpha = 1;
        g.fillStyle = p.peak; g.fillText(t, tx, ty);
      }
    }
    g.restore();
  }
  function line(g, G, o, m, color, dash) {
    g.strokeStyle = color; g.setLineDash(dash); g.globalAlpha = 0.9;
    g.beginPath();
    const r = o.floorRow;
    if (r && r.length) {
      const n = r.length;
      for (let i = 0; i < n; i++) { const x = G.L + (i + 0.5) / n * (G.R - G.L), y = clampY(G, Y(G, r[i] + m)); i ? g.lineTo(x, y) : g.moveTo(x, y); }
    } else {
      const y = clampY(G, Y(G, o.floor + m));
      g.moveTo(G.L, y); g.lineTo(G.R, y);
    }
    g.stroke(); g.setLineDash([]); g.globalAlpha = 1;
  }
  function tag(g, G, t, y, color, p) {
    const s = G.s, w = g.measureText(t).width, x = G.R - w - 4 * s;
    y = Math.max(G.T + 9 * s, Math.min(G.B - 4 * s, y));
    g.fillStyle = p.bg; g.globalAlpha = 0.7; g.fillRect(x - 2 * s, y - 8 * s, w + 4 * s, 10 * s); g.globalAlpha = 1;
    g.fillStyle = color; g.fillText(t, x, y);
  }
  // cross: the hover crosshair at a canvas x and the trace level there
  function cross(g, G, x, db, p) {
    const s = G.s;
    g.save();
    g.strokeStyle = p.fg; g.globalAlpha = 0.55; g.lineWidth = 1; g.setLineDash([3 * s, 3 * s]);
    g.beginPath(); g.moveTo(x, G.T); g.lineTo(x, G.B);
    if (Number.isFinite(db)) { const y = clampY(G, Y(G, db)); g.moveTo(G.L, y); g.lineTo(G.R, y); }
    g.stroke(); g.setLineDash([]);
    if (Number.isFinite(db)) { g.globalAlpha = 1; g.fillStyle = p.fg; g.beginPath(); g.arc(x, clampY(G, Y(G, db)), 2.5 * s, 0, 2 * Math.PI); g.fill(); }
    g.restore();
  }
  // tipText: what the crosshair reads
  function tipText(G, o, hz, db, unit = 'dB') {
    const fl = floorAt(o, G, hz), ch = on('chan') ? chanAt(o.chans, hz) : null;
    let t = `${fmtMHz(hz, G.f1 - G.f0)} MHz · ${Number.isFinite(db) ? db.toFixed(1) : '–'} ${unit}`;
    if (Number.isFinite(fl) && Number.isFinite(db)) t += ` · ${db - fl >= 0 ? '+' : '−'}${Math.abs(db - fl).toFixed(1)} dB over floor`;
    if (ch?.name) t += ` · ${ch.name}`;
    return t;
  }
  const fmtMHz = (hz, span) => (hz / 1e6).toFixed(span < 2e5 ? 5 : span < 3e6 ? 4 : span < 50e6 ? 3 : 2);
  const fmtHz = (hz) => hz == null || !Number.isFinite(+hz) ? '–' : hz >= 1e6 ? (hz / 1e6).toFixed(hz >= 1e7 ? 1 : 2) + ' MHz' : hz >= 1e3 ? (hz / 1e3).toFixed(hz >= 1e5 ? 0 : 1) + ' kHz' : Math.round(hz) + ' Hz';

  // readout: the stats box. items are [label, value, explanation]; empty values are left out.
  function readout(el, items) {
    if (!on('stats')) { if (!el.hidden) el.hidden = true; return; }
    const rows = items.filter(r => r && r[1] != null && r[1] !== '' && !(typeof r[1] === 'number' && !Number.isFinite(r[1])));
    const sig = rows.map(r => r[0] + r[1]).join('|');
    el.hidden = !rows.length;
    if (sig === el.dataset.sig) return;
    el.dataset.sig = sig;
    el.replaceChildren(...rows.map(([k, v, tip]) => h('span', { title: tip || null }, h('b', {}, k), ' ', String(v))));
  }

  return { KEYS, on, toggle, legend, pal, X, Y, floorAt, chans, chanAt, refreshChans: loadChans, get chanGen() { return CH.gen; }, cfg, under, over, cross, tipText, readout, fmtHz, fmtMHz };
})();

// The "?" next to every chart legend.
if (typeof MATH_NOTES === 'object') MATH_NOTES.specov = {
  title: 'The lines on the spectrum charts',
  what: 'Floor (long dashes): where the band sits with nobody transmitting. On FFT views it is one level per frame, the median of the central 80% of the bins, the same number the scanner squelches against. On rtl_power sweeps (24 to 1700 MHz) the floor isn\'t one level, so it is a running median over ±20 bins (±2 MHz at 100 kHz bins), the mapping sweep\'s own local floor. Threshold (short dashes): the floor plus the scanner\'s squelch margin (10 dB here unless changed on the Scanner page), or on sweeps the floor plus the margin that counts as heard (8 dB). The strip along the bottom marks the bins over it, and the readout gives their share. The triangle is the strongest bin, labelled with its frequency, level and SNR (how far it stands over the floor under it). Average is a running mean of the frames, peak hold the highest each bin has been lately, falling back slowly. Shaded bands are known channels from the scanner\'s list and the frequency database. Hover or touch the chart to read frequency, level and distance from the floor at any point.',
  math: 'floor = median(P[0.1N … 0.9N]) per frame (sweeps: median over k−20 … k+20 per bin); threshold = floor + margin; SNR = P_peak − floor (dB); occupancy = #{bins with P ≥ threshold} / #{bins the floor uses}; RBW = bin width × ENBW of the window.',
  why: 'The browser only gets each frame already squeezed to the screen width, keeping the loudest bin of each group, which reads the floor several dB high. So the floor, threshold, peak and occupancy are worked out by the scanner on the full-resolution FFT and sent alongside the picture twice a second. The scanner\'s real squelch compares a whole channel\'s mean power to the floor, so one bin poking over the threshold line is a hint, not a capture: a channel opens when its average across the bandwidth clears it.',
  cost: 'One median per frame on the scanner, only while someone watches, and a few hundred bytes a second on the stream.',
  here: 'Every spectrum: the live spectrum and the home picture, each radio\'s card, the Tests screen, each catch\'s RF spectrum (whose floor comes from the 1 MHz around it) and the latest mapping sweep on the Scanner page. Levels are dBFS (rtl_power\'s own uncalibrated dB on sweeps), not dBm. ADC clipping is the share of 8-bit samples at 0 or 255; it is only measured where something reads the raw samples (the live view and the voice watch), so scanner hops and sweeps don\'t show it.',
};
