'use strict';
// The globe: a perspective camera orbiting a point on the Earth, from whole
// globe down to a few kilometres with tilt, so aircraft and satellites sit
// at their real height over their ground point. Objects are drawn as models
// of what they are: low-poly 3D meshes built here in WebGL, or the tar1090
// silhouettes (aircraft) and drawn satellite shapes on Canvas 2D, both
// turned to their heading. Optional dotted lines drop from each object to
// the ground with its height on them.
//
// Units: Earth radius = 1. ECEF with z through the north pole.

// RE_KM (Earth radius, km) is defined in detail.js.
const D2R = Math.PI / 180;
const v3 = {
  add: (a, b) => [a[0] + b[0], a[1] + b[1], a[2] + b[2]],
  sub: (a, b) => [a[0] - b[0], a[1] - b[1], a[2] - b[2]],
  mul: (a, k) => [a[0] * k, a[1] * k, a[2] * k],
  dot: (a, b) => a[0] * b[0] + a[1] * b[1] + a[2] * b[2],
  cross: (a, b) => [a[1] * b[2] - a[2] * b[1], a[2] * b[0] - a[0] * b[2], a[0] * b[1] - a[1] * b[0]],
  norm: (a) => { const l = Math.hypot(a[0], a[1], a[2]) || 1; return [a[0] / l, a[1] / l, a[2] / l]; },
  len: (a) => Math.hypot(a[0], a[1], a[2]),
};
function ecef(lat, lon, altKm = 0) {
  const f = 1 + altKm / RE_KM, la = lat * D2R, lo = lon * D2R;
  return [f * Math.cos(la) * Math.cos(lo), f * Math.cos(la) * Math.sin(lo), f * Math.sin(la)];
}
function enu(lat, lon) {
  const la = lat * D2R, lo = lon * D2R, sl = Math.sin(la), cl = Math.cos(la), so = Math.sin(lo), co = Math.cos(lo);
  return { e: [-so, co, 0], n: [-sl * co, -sl * so, cl], u: [cl * co, cl * so, sl] };
}

// ---------- which model each object gets ----------
const SHAPE_CLASS = {};
for (const [cls, list] of Object.entries({
  heli: 'helicopter apache blackhawk chinook s61 puma tiger mil24 dauphin gazelle gyrocopter',
  fighter: 'hi_perf f18 f35 t38 l159 mirage miragef1 typhoon rafale tornado hunter md_f15 alpha_jet sb39 md_a4 m326 bae_hawk f5_tiger a10',
  heavy4: 'heavy_4e a380 a225 b707 il_62 b52 lancaster',
  wide: 'heavy_2e a332 a359 md11 beluga super_guppy strato e3awacs',
  narrow: 'a319 a320 a321 b737 b738 b739 p8 e737 airliner',
  bizjet: 'jet_swept jet_nonswept wb57 u2',
  transport: 'c130 a400 c17 c5 c2 v22_slow v22_fast',
  turboprop: 'single_turbo twin_small twin_large p3_orion',
  ga: 'cessna cirrus_sr22 pa24 verhees rutan_veze glider uav',
  blimp: 'balloon blimp pumpkin',
})) for (const s of list.split(' ')) SHAPE_CLASS[s] = cls;
function shapeName(a) {
  const s = acShape(a);
  for (const [k, v] of Object.entries(TAR1090_SVGS)) if (v === s) return k;
  return 'airliner';
}
const acModel = (a) => SHAPE_CLASS[shapeName(a)] || 'narrow';
function satModel(s) {
  const n = (s.name || '').toUpperCase();
  if (s.norad === 25544) return 'iss';
  if (/TIANGONG|CSS/.test(n)) return 'station';
  if (/HUBBLE|HST/.test(n)) return 'telescope';
  if (s.category === 'weather' || /METEOR|NOAA|METOP|FENGYUN|GOES/.test(n)) return 'weather';
  if (s.category === 'amateur') return 'cubesat';
  return 'sat';
}

// ---------- procedural low-poly meshes (WebGL) ----------
// Model space: y forward (nose / velocity), x starboard, z up; length ~1.
const hex3 = (c) => { const n = parseInt(c.slice(1), 16); return [(n >> 16 & 255) / 255, (n >> 8 & 255) / 255, (n & 255) / 255]; };
class MeshBuilder {
  constructor() { this.p = []; this.n = []; this.c = []; }
  tri(a, b, c, col) {
    const nn = v3.norm(v3.cross(v3.sub(b, a), v3.sub(c, a)));
    for (const v of [a, b, c]) { this.p.push(...v); this.n.push(...nn); this.c.push(...col); }
  }
  quad(a, b, c, d, col) { this.tri(a, b, c, col); this.tri(a, c, d, col); }
  box(cx, cy, cz, sx, sy, sz, col) {
    const x0 = cx - sx / 2, x1 = cx + sx / 2, y0 = cy - sy / 2, y1 = cy + sy / 2, z0 = cz - sz / 2, z1 = cz + sz / 2;
    const P = (x, y, z) => [x, y, z];
    this.quad(P(x0, y0, z1), P(x1, y0, z1), P(x1, y1, z1), P(x0, y1, z1), col);
    this.quad(P(x0, y1, z0), P(x1, y1, z0), P(x1, y0, z0), P(x0, y0, z0), col);
    this.quad(P(x0, y0, z0), P(x1, y0, z0), P(x1, y0, z1), P(x0, y0, z1), col);
    this.quad(P(x1, y1, z0), P(x0, y1, z0), P(x0, y1, z1), P(x1, y1, z1), col);
    this.quad(P(x1, y0, z0), P(x1, y1, z0), P(x1, y1, z1), P(x1, y0, z1), col);
    this.quad(P(x0, y1, z0), P(x0, y0, z0), P(x0, y0, z1), P(x0, y1, z1), col);
  }
  // body of revolution along an axis; prof = [[t, r], ...] from tail to nose
  lathe(axis, origin, prof, col, seg = 10) {
    const pt = (t, r, k) => {
      const a = k / seg * 2 * Math.PI, u = r * Math.cos(a), w = r * Math.sin(a);
      if (axis === 'y') return [origin[0] + u, origin[1] + t, origin[2] + w];
      if (axis === 'x') return [origin[0] + t, origin[1] + u, origin[2] + w];
      return [origin[0] + u, origin[1] + w, origin[2] + t];
    };
    for (let i = 0; i < prof.length - 1; i++) {
      const [t0, r0] = prof[i], [t1, r1] = prof[i + 1];
      for (let k = 0; k < seg; k++) this.quad(pt(t0, r0, k), pt(t0, r0, k + 1), pt(t1, r1, k + 1), pt(t1, r1, k), col);
    }
  }
  // flat plate from a polygon in the x-y plane, thickness h, at height z
  plate(poly, z, h, col, plane = 'xy') {
    const map = (x, y, zz) => plane === 'xy' ? [x, y, zz] : plane === 'yz' ? [zz, x, y] : [x, zz, y];
    const top = poly.map(([x, y]) => map(x, y, z + h / 2)), bot = poly.map(([x, y]) => map(x, y, z - h / 2));
    for (let i = 1; i < poly.length - 1; i++) { this.tri(top[0], top[i], top[i + 1], col); this.tri(bot[0], bot[i + 1], bot[i], col); }
    for (let i = 0; i < poly.length; i++) { const j = (i + 1) % poly.length; this.quad(bot[i], bot[j], top[j], top[i], col); }
  }
  build(gl) {
    const buf = (arr) => { const b = gl.createBuffer(); gl.bindBuffer(gl.ARRAY_BUFFER, b); gl.bufferData(gl.ARRAY_BUFFER, new Float32Array(arr), gl.STATIC_DRAW); return b; };
    return { p: buf(this.p), n: buf(this.n), c: buf(this.c), count: this.p.length / 3 };
  }
}
const mirrorX = (poly) => poly.map(([x, y]) => [-x, y]).reverse();
function aircraftMesh(kind, body) {
  const m = new MeshBuilder(), B = hex3(body), dark = [0.18, 0.2, 0.24], light = B.map(v => Math.min(1, v * 0.8 + 0.25));
  const fus = (r, len = 1, nose = 0.12) => m.lathe('y', [0, 0, 0], [[-len / 2, r * 0.35], [-len / 2 + 0.16, r], [len / 2 - nose, r], [len / 2 - nose * 0.4, r * 0.7], [len / 2, 0.005]], light);
  const wing = (root, tipX, sweep, chordR, chordT, z = 0, y0 = 0.02) => {
    const half = [[0, y0 + chordR / 2], [tipX, y0 - sweep + chordT / 2], [tipX, y0 - sweep - chordT / 2], [0, y0 - chordR / 2]];
    m.plate(half, z, 0.012, B); m.plate(mirrorX(half), z, 0.012, B);
  };
  const fin = (h, y0, chord, z0 = 0.03) => m.plate([[y0 - chord / 2, z0], [y0 + chord / 2 - 0.05, z0], [y0 - 0.02, z0 + h], [y0 - chord / 2 + 0.02, z0 + h]], 0, 0.012, B, 'yz');
  const eng = (x, y, z, r, l) => m.lathe('y', [x, y, z], [[-l / 2, r * 0.8], [-l / 2 + 0.02, r], [l / 2, r], [l / 2 + 0.005, r * 0.6]], dark, 8);
  const prop = (x, y, z, r) => m.lathe('y', [x, y, z], [[0, 0.005], [0.002, r], [0.004, 0.005]], dark, 10);
  switch (kind) {
    case 'wide': fus(0.07); wing(0, 0.52, 0.22, 0.26, 0.07, -0.02); wing(0, 0.19, 0.12, 0.12, 0.05, 0.01, -0.42); fin(0.17, -0.4, 0.16);
      eng(0.2, 0.05, -0.06, 0.04, 0.14); eng(-0.2, 0.05, -0.06, 0.04, 0.14); break;
    case 'heavy4': fus(0.07); wing(0, 0.53, 0.24, 0.27, 0.07, -0.02); wing(0, 0.2, 0.12, 0.12, 0.05, 0.02, -0.42); fin(0.17, -0.4, 0.16);
      for (const x of [0.18, -0.18, 0.33, -0.33]) eng(x, Math.abs(x) > 0.25 ? -0.02 : 0.05, -0.05, 0.032, 0.12); break;
    case 'bizjet': fus(0.05); wing(0, 0.4, 0.14, 0.2, 0.06, -0.025, 0.05); fin(0.16, -0.38, 0.14); wing(0, 0.15, 0.08, 0.09, 0.05, 0.18, -0.45);
      eng(0.08, -0.25, 0.04, 0.03, 0.13); eng(-0.08, -0.25, 0.04, 0.03, 0.13); break;
    case 'turboprop': fus(0.05); wing(0, 0.48, 0.02, 0.15, 0.08, 0.0); wing(0, 0.17, 0.04, 0.09, 0.05, 0.02, -0.42); fin(0.15, -0.4, 0.14);
      for (const x of [0.17, -0.17]) { eng(x, 0.08, -0.01, 0.03, 0.18); prop(x, 0.18, -0.01, 0.1); } break;
    case 'transport': fus(0.07); wing(0, 0.52, 0.04, 0.18, 0.08, 0.06); fin(0.2, -0.38, 0.16); wing(0, 0.18, 0.06, 0.1, 0.05, 0.24, -0.46);
      for (const x of [0.17, -0.17, 0.32, -0.32]) { eng(x, 0.08, 0.03, 0.026, 0.14); prop(x, 0.16, 0.03, 0.07); } break;
    case 'ga': fus(0.045, 0.85, 0.08); wing(0, 0.46, 0, 0.13, 0.1, 0.05, 0.08); wing(0, 0.15, 0.02, 0.08, 0.06, 0.0, -0.36); fin(0.12, -0.36, 0.12); prop(0, 0.43, 0, 0.09); break;
    case 'fighter': fus(0.045, 1, 0.25);
      m.plate([[0.04, 0.2], [0.34, -0.25], [0.34, -0.33], [0.04, -0.36]], 0, 0.012, B); m.plate(mirrorX([[0.04, 0.2], [0.34, -0.25], [0.34, -0.33], [0.04, -0.36]]), 0, 0.012, B);
      for (const x of [0.06, -0.06]) m.plate([[-0.42, 0.03], [-0.28, 0.03], [-0.36, 0.17], [-0.44, 0.17]], x, 0.01, B, 'yz'); break;
    case 'heli':
      m.lathe('y', [0, 0.1, 0], [[-0.2, 0.06], [-0.1, 0.11], [0.15, 0.11], [0.26, 0.04]], light);
      m.lathe('y', [0, -0.25, 0.03], [[-0.25, 0.012], [0.2, 0.025]], light, 6);
      m.lathe('z', [0, 0.08, 0.12], [[0, 0.02], [0.03, 0.02]], dark, 6);
      m.lathe('z', [0, 0.08, 0.15], [[0, 0.005], [0.004, 0.46], [0.008, 0.005]], dark, 16);
      m.plate([[-0.5, 0.02], [-0.45, 0.02], [-0.48, 0.13], [-0.52, 0.13]], 0, 0.01, B, 'yz'); break;
    case 'blimp': m.lathe('y', [0, 0, 0], [[-0.5, 0.03], [-0.35, 0.16], [0.2, 0.2], [0.42, 0.12], [0.5, 0.01]], light, 14);
      for (const s of [1, -1]) { m.plate([[0.0, -0.36], [s * 0.2, -0.48], [s * 0.2, -0.42], [0, -0.28]].map(([x, y]) => [x, y]), 0, 0.01, B); } break;
    default: // narrowbody
      fus(0.055); wing(0, 0.48, 0.2, 0.22, 0.06, -0.02); wing(0, 0.17, 0.1, 0.1, 0.05, 0.01, -0.42); fin(0.15, -0.4, 0.14);
      eng(0.17, 0.06, -0.05, 0.03, 0.12); eng(-0.17, 0.06, -0.05, 0.03, 0.12);
  }
  return m;
}
function satMesh(kind) {
  const m = new MeshBuilder(), gold = hex3('#c9a24a'), panel = hex3('#24407a'), white = hex3('#dcdfe4'), truss = hex3('#9aa1ab');
  const panels = (x, w, l, z = 0) => { m.box(x, 0, z, w, l, 0.01, panel); };
  switch (kind) {
    case 'iss':
      m.box(0, 0, 0, 1.0, 0.035, 0.035, truss);
      for (const x of [0.3, 0.42, -0.3, -0.42]) { m.box(x, 0.17, 0, 0.09, 0.3, 0.008, panel); m.box(x, -0.17, 0, 0.09, 0.3, 0.008, panel); }
      for (const x of [0.12, -0.12]) m.box(x, 0, -0.08, 0.14, 0.06, 0.004, white);
      m.lathe('y', [0, 0, 0.0], [[-0.28, 0.035], [0.3, 0.035]], white, 10);
      m.lathe('x', [0, 0.05, 0], [[-0.1, 0.03], [0.1, 0.03]], white, 8); break;
    case 'station':
      m.lathe('y', [0, 0, 0], [[-0.4, 0.06], [0.35, 0.06], [0.4, 0.03]], white, 10);
      m.lathe('x', [0, 0.25, 0], [[-0.3, 0.05], [0.3, 0.05]], white, 10);
      for (const x of [0.55, -0.55]) m.box(x, -0.2, 0, 0.5, 0.12, 0.008, panel); m.box(0, -0.2, 0, 0.6, 0.02, 0.02, truss); break;
    case 'telescope':
      m.lathe('y', [0, 0, 0], [[-0.45, 0.13], [0.35, 0.13], [0.45, 0.11]], hex3('#c8ccd2'), 14);
      for (const x of [0.3, -0.3]) m.box(x, -0.05, 0, 0.32, 0.12, 0.008, panel); break;
    case 'weather':
      m.box(0, 0, 0, 0.26, 0.5, 0.26, gold); m.box(0.5, 0, 0, 0.7, 0.32, 0.01, panel); m.box(0.17, 0, 0, 0.08, 0.02, 0.02, truss);
      m.lathe('z', [0, 0.18, -0.14], [[0, 0.09], [0.04, 0.01]], white, 10); break;
    case 'cubesat':
      m.box(0, 0, 0, 0.3, 0.3, 0.3, hex3('#5b6370')); m.box(0.4, 0, 0.0, 0.5, 0.28, 0.01, panel); m.box(-0.4, 0, 0, 0.5, 0.28, 0.01, panel); break;
    default:
      m.box(0, 0, 0, 0.3, 0.4, 0.3, gold); m.box(0.45, 0, 0, 0.6, 0.25, 0.01, panel); m.box(-0.45, 0, 0, 0.6, 0.25, 0.01, panel);
  }
  return m;
}

// ---------- 2D silhouettes (Canvas fallback) ----------
const SIL_CACHE = new Map();
function svgPaths(entry) {
  let p = SIL_CACHE.get(entry);
  if (p) return p;
  const vb = entry.viewBox.split(/[\s,]+/).map(Number);
  const ds = [...entry.paths.matchAll(/\sd="([^"]+)"/g)].map(m => new Path2D(m[1]));
  p = { vb, ds };
  SIL_CACHE.set(entry, p);
  return p;
}
function drawAircraftSil(g, a, x, y, ang, px, color) {
  const s = acShape(a), { vb, ds } = svgPaths(s), k = px / Math.max(vb[2], vb[3]);
  g.save(); g.translate(x, y); g.rotate(ang); g.scale(k, k); g.translate(-(vb[0] + vb[2] / 2), -(vb[1] + vb[3] / 2));
  g.fillStyle = color; g.strokeStyle = 'rgba(0,0,0,.55)'; g.lineWidth = 0.8 / k;
  for (const d of ds) { g.fill(d); g.stroke(d); }
  g.restore();
}
function drawSatSil(g, kind, x, y, ang, px) {
  g.save(); g.translate(x, y); g.rotate(ang); const u = px / 2;
  const panel = '#2b4a8c', frame = '#9aa1ab', body = '#c9a24a';
  const box = (cx, cy, w, h, f) => { g.fillStyle = f; g.fillRect(cx - w / 2, cy - h / 2, w, h); g.strokeStyle = 'rgba(0,0,0,.5)'; g.lineWidth = 0.8; g.strokeRect(cx - w / 2, cy - h / 2, w, h); };
  if (kind === 'iss' || kind === 'station') {
    box(0, 0, 2 * u, u * 0.08, frame);
    for (const xx of kind === 'iss' ? [0.6, 0.84, -0.6, -0.84] : [0.6, -0.6]) { box(xx * u, -0.36 * u, 0.18 * u, 0.6 * u, panel); box(xx * u, 0.36 * u, 0.18 * u, 0.6 * u, panel); }
    box(0, 0, 0.14 * u, 1.1 * u, '#e3e5e8');
  } else if (kind === 'telescope') { box(0, 0, 0.3 * u, 1.6 * u, '#c8ccd2'); box(0.6 * u, 0, 0.6 * u, 0.22 * u, panel); box(-0.6 * u, 0, 0.6 * u, 0.22 * u, panel); }
  else if (kind === 'weather') { box(0, 0, 0.5 * u, 0.9 * u, body); box(0.95 * u, 0, 1.1 * u, 0.6 * u, panel); }
  else if (kind === 'cubesat') { box(0, 0, 0.5 * u, 0.5 * u, '#5b6370'); box(0.75 * u, 0, 0.9 * u, 0.45 * u, panel); box(-0.75 * u, 0, 0.9 * u, 0.45 * u, panel); }
  else { box(0, 0, 0.5 * u, 0.7 * u, body); box(0.85 * u, 0, 1.0 * u, 0.45 * u, panel); box(-0.85 * u, 0, 1.0 * u, 0.45 * u, panel); }
  g.restore();
}

// ---------- regional imagery patch for close views ----------
class Patch {
  constructor() { this.z = 0; this.ready = false; }
  // tiles x0..x0+n-1, y0..y0+n-1 at zoom z, mosaic canvas
  async build(lat, lon, z, n = 6) {
    const N = 1 << z, xt = (lon + 180) / 360 * N, la = lat * D2R, yt = (1 - Math.log(Math.tan(la) + 1 / Math.cos(la)) / Math.PI) / 2 * N;
    const x0 = Math.floor(xt - n / 2), y0 = Math.max(0, Math.min(N - n, Math.floor(yt - n / 2)));
    const key = `${z}/${x0}/${y0}`;
    if (key === this.key || key === this.loading) return false;
    this.loading = key;
    const c = document.createElement('canvas'); c.width = c.height = 256 * n;
    const g = c.getContext('2d');
    g.fillStyle = '#0c1a2c'; g.fillRect(0, 0, c.width, c.height);
    await Promise.all([...Array(n * n)].map((_, k) => new Promise((res) => {
      const tx = ((x0 + (k % n)) % N + N) % N, ty = y0 + Math.floor(k / n), im = new Image();
      im.onload = () => { g.drawImage(im, (k % n) * 256, Math.floor(k / n) * 256); res(); };
      im.onerror = res;
      im.src = `tiles/esri_imagery/${z}/${tx}/${ty}`;
    })));
    if (this.loading !== key) return false;
    Object.assign(this, { key, z, x0, y0, n, canvas: c, data: new Uint32Array(g.getImageData(0, 0, c.width, c.height).data.buffer), ready: true, loading: null });
    return true;
  }
}

// ---------- the globe ----------
class Globe {
  constructor(host) {
    this.host = host; host.classList.add('globe');
    this.base = h('canvas', { class: 'globe-base' });
    this.over = h('canvas', { class: 'globe-over' });
    this.ctrl = h('div', { class: 'globe-ctrl' });
    host.replaceChildren(this.base, this.over, this.ctrl);
    let gl = false; try { gl = localStorage.getItem('sn_globe_lines') === '1'; } catch { }
    this.cam = { lat: 30, lon: -80, r: 2.3, tilt: 0, head: 0 };
    this.lines = gl; this.spin = GFX.motion; this.data = { objects: [], tracks: [], footprints: [] };
    this.patch = new Patch();
    this.gl = glContext(this.base);
    if (this.gl) { try { this.setupGL(); } catch (e) { console.warn('globe GL', e); this.gl = null; } }
    if (!this.gl) this.bctx = this.base.getContext('2d');
    this.octx = this.over.getContext('2d');
    this.dirty = true; this.t = performance.now();
    this.controls();
    this.input();
    new ResizeObserver(() => { this.dirty = true; }).observe(host);
    Earth.load().then(() => { if (this.gl) this.uploadTex(this.tex, Earth.img, true); this.dirty = true; });
  }
  // ----- UI -----
  controls() {
    const b = (label, title, fn, cls) => h('button', { type: 'button', class: 'gbtn' + (cls ? ' ' + cls : ''), title, onclick: (e) => { e.stopPropagation(); fn(e); } }, label);
    this.btnLines = b('Height lines', 'Dotted line from each object to the ground with its height', () => { this.lines = !this.lines; try { localStorage.setItem('sn_globe_lines', this.lines ? '1' : '0'); } catch { } this.paintCtrl(); this.dirty = true; });
    this.ctrl.replaceChildren(
      b('+', 'Zoom in', () => this.fly({ r: this.cam.r / 2.2 })), b('−', 'Zoom out', () => this.fly({ r: Math.min(6, this.cam.r * 2.2) })),
      b('Tilt', 'Tilt the view', () => this.fly({ tilt: this.cam.tilt > 10 ? 0 : 62 })),
      b('Local', 'Look at the sky around the station', () => this.home && this.fly({ lat: this.home[0], lon: this.home[1], r: 0.022, tilt: 70 })),
      b('Globe', 'Whole Earth', () => this.fly({ lat: this.home ? Math.max(-60, Math.min(60, this.home[0] - 8)) : 30, lon: this.home ? this.home[1] : -80, r: 2.3, tilt: 0, head: 0 })),
      this.btnLines);
    this.paintCtrl();
  }
  paintCtrl() { this.btnLines.classList.toggle('on', this.lines); }
  input() {
    const o = this.over;
    let drag = null, moved = false;
    o.addEventListener('pointerdown', (e) => { drag = { x: e.clientX, y: e.clientY, rot: e.button === 2 || e.shiftKey || e.ctrlKey }; moved = false; this.spin = false; this.anim = null; o.setPointerCapture(e.pointerId); });
    o.addEventListener('pointermove', (e) => {
      if (!drag) { this.hover(e); return; }
      const dx = e.clientX - drag.x, dy = e.clientY - drag.y;
      if (Math.abs(dx) + Math.abs(dy) > 3) moved = true;
      drag.x = e.clientX; drag.y = e.clientY;
      const c = this.cam;
      if (drag.rot) { c.head = (c.head - dx * 0.3 + 360) % 360; c.tilt = Math.max(0, Math.min(80, c.tilt + dy * 0.25)); }
      else {
        const k = c.r / (this.Fcss || 400) / D2R * (1 + c.tilt / 90); // degrees per CSS px near the target
        const up = dy * k, right = -dx * k, hd = c.head * D2R;
        c.lat = Math.max(-85, Math.min(85, c.lat + up * Math.cos(hd) - right * Math.sin(hd)));
        c.lon += (up * Math.sin(hd) + right * Math.cos(hd)) / Math.max(0.2, Math.cos(c.lat * D2R));
      }
      this.dirty = true;
    });
    o.addEventListener('pointerup', (e) => { if (!moved) this.click(e); drag = null; });
    o.addEventListener('contextmenu', (e) => e.preventDefault());
    o.addEventListener('wheel', (e) => { e.preventDefault(); this.anim = null; this.spin = false; this.cam.r = Math.max(0.0025, Math.min(6, this.cam.r * Math.exp(e.deltaY * 0.0015))); this.dirty = true; }, { passive: false });
    o.addEventListener('dblclick', () => this.home && this.fly({ lat: this.home[0], lon: this.home[1] }));
  }
  fly(to) {
    const from = { ...this.cam }, t0 = performance.now(), dur = GFX.motion ? 900 : 0;
    this.spin = false;
    this.anim = (now) => {
      const f = dur ? Math.min(1, (now - t0) / dur) : 1, e = f < 0.5 ? 4 * f * f * f : 1 - Math.pow(-2 * f + 2, 3) / 2;
      for (const k of Object.keys(to)) {
        if (k === 'r') this.cam.r = Math.exp(Math.log(from.r) + (Math.log(to.r) - Math.log(from.r)) * e);
        else if (k === 'lon' || k === 'head') this.cam[k] = from[k] + wrap180(to[k] - from[k]) * e;
        else this.cam[k] = from[k] + (to[k] - from[k]) * e;
      }
      this.dirty = true;
      if (f >= 1) this.anim = null;
    };
  }
  setHome(p) { if (p && !this.home) { this.cam.lat = Math.max(-60, Math.min(60, p[0] - 8)); this.cam.lon = p[1]; } this.home = p; this.dirty = true; }
  setData(d) {
    // remember each object's last position for its velocity direction
    const prev = this.prevPos ||= new Map();
    for (const o of d.objects || []) {
      const p = prev.get(o.id);
      if (o.heading == null && p && (p.lat !== o.lat || p.lon !== o.lon)) o.heading = bearingDeg(p.lat, p.lon, o.lat, o.lon);
      else if (o.heading == null && p) o.heading = p.heading;
      prev.set(o.id, { lat: o.lat, lon: o.lon, heading: o.heading });
    }
    this.data = d; this.dirty = true;
  }
  start() {
    cancelAnimationFrame(this.raf);
    let last = 0;
    const tick = (now) => {
      const dt = Math.min(0.2, (now - this.t) / 1000); this.t = now;
      if (this.anim) this.anim(now);
      if (this.spin && GFX.motion && this.cam.r > 1) { this.cam.lon += dt * 3; this.dirty = true; }
      const gap = this.gl ? 16 : 90;
      if ((this.dirty || now - last > 1000) && now - last > gap && !document.hidden) { this.dirty = false; last = now; this.draw(now); }
      this.raf = requestAnimationFrame(tick);
    };
    this.raf = requestAnimationFrame(tick);
  }
  stop() { cancelAnimationFrame(this.raf); }
  // ----- camera -----
  camera(W, H) {
    const c = this.cam, T = ecef(c.lat, c.lon, 0), { e, n, u } = enu(c.lat, c.lon);
    const hd = c.head * D2R, hz = v3.add(v3.mul(n, Math.cos(hd)), v3.mul(e, Math.sin(hd)));
    const tl = c.tilt * D2R, o = v3.sub(v3.mul(u, Math.cos(tl)), v3.mul(hz, Math.sin(tl)));
    const C = v3.add(T, v3.mul(o, c.r)), f = v3.mul(o, -1);
    const up = v3.norm(v3.sub(hz, v3.mul(f, v3.dot(hz, f)))), right = v3.cross(f, up);
    const F = Math.min(W, H) / 2 / Math.tan(22 * D2R);
    return { C, f, up, right, F, cx: W / 2, cy: H / 2 };
  }
  project(K, P) {
    const v = v3.sub(P, K.C), z = v3.dot(v, K.f);
    if (z <= 1e-9) return null;
    return [K.cx + K.F * v3.dot(v, K.right) / z, K.cy - K.F * v3.dot(v, K.up) / z, z];
  }
  // hidden behind the Earth (from the camera)?
  occluded(K, P) {
    const v = v3.sub(P, K.C), L = v3.len(v), d = v3.mul(v, 1 / L);
    const b = v3.dot(K.C, d), c = v3.dot(K.C, K.C) - 1, disc = b * b - c;
    if (disc <= 0) return false;
    const t = -b - Math.sqrt(disc);
    return t > 0 && t < L - 1e-7;
  }
  // ----- WebGL -----
  setupGL() {
    const gl = this.gl;
    const fs = `precision highp float;varying vec2 uv;uniform sampler2D earth,patch;uniform vec2 res;uniform vec3 C,R,U,Fw,sun,glow;uniform float F,ready,pOn,pZ,pX,pY,pN;
const float PI=3.14159265;
void main(){vec2 p=gl_FragCoord.xy-res*.5;vec3 d=normalize(Fw+(p.x/F)*R+(p.y/F)*U);
float b=dot(C,d),c=dot(C,C)-1.,disc=b*b-c;
if(disc<0.||b>0.){float dm=sqrt(max(0.,dot(C,C)-b*b));float a=b<0.?exp(-(dm-1.)*16.)*.65:0.;gl_FragColor=vec4(glow*a,a);return;}
float t=-b-sqrt(disc);vec3 P=C+t*d;float lat=asin(clamp(P.z,-1.,1.)),lon=atan(P.y,P.x);
vec3 col=mix(vec3(.05,.1,.18),texture2D(earth,vec2(fract((lon+PI)/(2.*PI)),(PI*.5-lat)/PI)).rgb,ready);
if(pOn>.5){float mx=(lon+PI)/(2.*PI)*pZ-pX;float my=(1.-log(tan(lat)+1./cos(lat))/PI)/2.*pZ-pY;
if(mx>0.&&my>0.&&mx<pN&&my<pN)col=texture2D(patch,vec2(mx/pN,my/pN)).rgb;}
float l=dot(P,sun),day=smoothstep(-.12,.12,l);vec3 night=col*.16+vec3(.01,.02,.05);col=mix(night,col*(.82+.25*max(l,0.)),day);
float rim=pow(1.-max(0.,dot(-d,P)),3.);col+=glow*rim*.45;gl_FragColor=vec4(col,1.);}`;
    this.prog = glProgram(gl, QUAD_VS, fs);
    this.quad = gl.createBuffer(); gl.bindBuffer(gl.ARRAY_BUFFER, this.quad); gl.bufferData(gl.ARRAY_BUFFER, new Float32Array([-1, -1, 1, -1, -1, 1, 1, 1]), gl.STATIC_DRAW);
    this.u = Object.fromEntries(['earth', 'patch', 'res', 'C', 'R', 'U', 'Fw', 'sun', 'glow', 'F', 'ready', 'pOn', 'pZ', 'pX', 'pY', 'pN'].map(n => [n, gl.getUniformLocation(this.prog, n)]));
    this.tex = gl.createTexture(); this.ptex = gl.createTexture();
    const mvs = `attribute vec3 p,n,c;uniform mat4 VP;uniform vec3 O;uniform mat3 B;varying vec3 vn,vc;
void main(){vn=normalize(B*n);vc=c;gl_Position=VP*vec4(O+B*p,1.);}`;
    const mfs = `precision mediump float;varying vec3 vn,vc;uniform vec3 sun,cf;void main(){vec3 n=normalize(vn);
float l=.38+.42*max(dot(n,sun),0.)+.32*abs(dot(n,cf));gl_FragColor=vec4(vc*l,1.);}`;
    this.mprog = glProgram(gl, mvs, mfs);
    this.mu = Object.fromEntries(['VP', 'O', 'B', 'sun', 'cf'].map(n => [n, gl.getUniformLocation(this.mprog, n)]));
    this.ma = Object.fromEntries(['p', 'n', 'c'].map(n => [n, gl.getAttribLocation(this.mprog, n)]));
    this.meshes = new Map();
  }
  uploadTex(t, img, wrapS) {
    const gl = this.gl;
    gl.bindTexture(gl.TEXTURE_2D, t);
    gl.texImage2D(gl.TEXTURE_2D, 0, gl.RGB, gl.RGB, gl.UNSIGNED_BYTE, img);
    for (const [k, v] of [[gl.TEXTURE_MIN_FILTER, gl.LINEAR], [gl.TEXTURE_MAG_FILTER, gl.LINEAR], [gl.TEXTURE_WRAP_S, wrapS ? gl.REPEAT : gl.CLAMP_TO_EDGE], [gl.TEXTURE_WRAP_T, gl.CLAMP_TO_EDGE]]) gl.texParameteri(gl.TEXTURE_2D, k, v);
    if (t === this.tex) this.ready = true;
  }
  mesh(key, make) {
    let m = this.meshes.get(key);
    if (!m) { m = make().build(this.gl); this.meshes.set(key, m); }
    return m;
  }
  // ----- frame -----
  draw(now) {
    const dpr = Math.min(2, devicePixelRatio || 1);
    fitCanvas(this.over, dpr);
    const W = this.over.width, H = this.over.height;
    this.Fcss = Math.min(this.host.clientWidth, this.host.clientHeight) / 2 / Math.tan(22 * D2R);
    const K = this.camera(W, H);
    const [sl, sn] = subsolar(), sun = [Math.cos(sl * D2R) * Math.cos(sn * D2R), Math.cos(sl * D2R) * Math.sin(sn * D2R), Math.sin(sl * D2R)];
    const glow = hexRGB(css('--globe-glow') || '#8ec5ff').map(v => v / 255);
    this.maybePatch();
    this.objects(K, dpr);
    if (this.gl) this.drawGL(K, sun, glow, dpr); else this.draw2D(sun, glow);
    this.drawOverlay(K, now, dpr);
  }
  // project the objects for this frame (visible ones, far to near)
  objects(K, dpr) {
    const zoomK = Math.max(0.75, Math.min(2.4, 0.55 / Math.sqrt(this.cam.r)));
    const vis = [];
    for (const o of this.data.objects || []) {
      const P = ecef(o.lat, o.lon, o.altKm || 0), s = this.project(K, P);
      if (!s || this.occluded(K, P)) continue;
      const px = (o.kind === 'ac' ? 20 : o.model === 'iss' || o.model === 'station' ? 34 : 24) * zoomK * dpr;
      // on-screen direction of travel: project a step along the heading
      let ang = 0;
      if (o.heading != null) {
        const { e, n } = enu(o.lat, o.lon), hd = o.heading * D2R, step = Math.max(1e-6, s[2] * 0.02);
        const s2 = this.project(K, v3.add(P, v3.mul(v3.add(v3.mul(n, Math.cos(hd)), v3.mul(e, Math.sin(hd))), step)));
        if (s2) ang = Math.atan2(s2[0] - s[0], -(s2[1] - s[1]));
      }
      vis.push({ ...o, P, s, px, ang, worldSize: px / K.F * s[2] });
    }
    vis.sort((a, b) => b.s[2] - a.s[2]);
    this.visible = vis; this.K = K;
  }
  maybePatch() {
    const c = this.cam;
    if (c.r > 0.18) { this.patchOn = false; return; }
    const widthKm = c.r * RE_KM * 0.8 * (1 + c.tilt / 45);
    const z = Math.max(5, Math.min(12, Math.round(Math.log2(40075 * Math.cos(c.lat * D2R) * 2.5 / widthKm))));
    this.patchOn = this.patch.ready && this.patch.z === z;
    clearTimeout(this.patchT);
    this.patchT = setTimeout(() => this.patch.build(c.lat, c.lon, z).then(ok => { if (ok) { if (this.gl) this.uploadTex(this.ptex, this.patch.canvas, false); this.dirty = true; } }), 350);
  }
  drawGL(K, sun, glow, dpr) {
    fitCanvas(this.base, dpr);
    const gl = this.gl, u = this.u, W = this.base.width, H = this.base.height;
    const Kb = this.camera(W, H);
    gl.viewport(0, 0, W, H);
    gl.disable(gl.DEPTH_TEST); gl.enable(gl.BLEND); gl.blendFunc(gl.SRC_ALPHA, gl.ONE_MINUS_SRC_ALPHA);
    gl.clearColor(0, 0, 0, 0); gl.clear(gl.COLOR_BUFFER_BIT | gl.DEPTH_BUFFER_BIT);
    gl.useProgram(this.prog);
    gl.bindBuffer(gl.ARRAY_BUFFER, this.quad);
    const la = gl.getAttribLocation(this.prog, 'a'); gl.enableVertexAttribArray(la); gl.vertexAttribPointer(la, 2, gl.FLOAT, false, 0, 0);
    gl.uniform2f(u.res, W, H); gl.uniform3fv(u.C, Kb.C); gl.uniform3fv(u.R, Kb.right); gl.uniform3fv(u.U, Kb.up); gl.uniform3fv(u.Fw, Kb.f);
    gl.uniform1f(u.F, Kb.F); gl.uniform3fv(u.sun, sun); gl.uniform3fv(u.glow, glow); gl.uniform1f(u.ready, this.ready ? 1 : 0);
    const P = this.patch;
    gl.uniform1f(u.pOn, this.patchOn ? 1 : 0); gl.uniform1f(u.pZ, 1 << (P.z || 0)); gl.uniform1f(u.pX, P.x0 || 0); gl.uniform1f(u.pY, P.y0 || 0); gl.uniform1f(u.pN, P.n || 1);
    gl.activeTexture(gl.TEXTURE0); gl.bindTexture(gl.TEXTURE_2D, this.tex); gl.uniform1i(u.earth, 0);
    gl.activeTexture(gl.TEXTURE1); gl.bindTexture(gl.TEXTURE_2D, this.ptex); gl.uniform1i(u.patch, 1);
    gl.drawArrays(gl.TRIANGLE_STRIP, 0, 4);
    gl.disableVertexAttribArray(la);
    // models: camera-relative, depth-tested among themselves; Earth occlusion is done per object
    gl.enable(gl.DEPTH_TEST); gl.clear(gl.DEPTH_BUFFER_BIT); gl.disable(gl.BLEND);
    gl.useProgram(this.mprog);
    const near = Math.max(1e-6, this.cam.r * 0.002), far = 20, fy = 1 / Math.tan(22 * D2R) * Math.min(W, H) / H, fx = fy * H / W;
    const R = Kb.right, Uu = Kb.up, Fw = Kb.f, A = (far + near) / (near - far), Bq = 2 * far * near / (near - far);
    // column-major VP = proj * view (view rows: right, up, -forward)
    const VP = new Float32Array([
      fx * R[0], fy * Uu[0], -A * Fw[0], Fw[0],
      fx * R[1], fy * Uu[1], -A * Fw[1], Fw[1],
      fx * R[2], fy * Uu[2], -A * Fw[2], Fw[2],
      0, 0, Bq, 0]);
    gl.uniformMatrix4fv(this.mu.VP, false, VP); gl.uniform3fv(this.mu.sun, sun); gl.uniform3fv(this.mu.cf, Fw);
    for (const o of this.visible || []) {
      const key = o.kind === 'ac' ? 'ac:' + o.model + ':' + o.color : 'sat:' + o.model;
      const m = this.mesh(key, () => o.kind === 'ac' ? aircraftMesh(o.model, o.color) : satMesh(o.model));
      const { e, n, u: up } = enu(o.lat, o.lon), hd = (o.heading || 0) * D2R;
      const fw = v3.add(v3.mul(n, Math.cos(hd)), v3.mul(e, Math.sin(hd))), rt = v3.sub(v3.mul(e, Math.cos(hd)), v3.mul(n, Math.sin(hd)));
      const s = o.worldSize;
      gl.uniformMatrix3fv(this.mu.B, false, new Float32Array([...v3.mul(rt, s), ...v3.mul(fw, s), ...v3.mul(up, s)]));
      gl.uniform3fv(this.mu.O, v3.sub(o.P, Kb.C));
      for (const [attr, buf, size] of [['p', m.p, 3], ['n', m.n, 3], ['c', m.c, 3]]) { gl.bindBuffer(gl.ARRAY_BUFFER, buf); gl.enableVertexAttribArray(this.ma[attr]); gl.vertexAttribPointer(this.ma[attr], size, gl.FLOAT, false, 0, 0); }
      gl.drawArrays(gl.TRIANGLES, 0, m.count);
    }
    for (const a of ['p', 'n', 'c']) gl.disableVertexAttribArray(this.ma[a]);
  }
  draw2D(sun, glow) {
    // per-pixel ray cast at a modest resolution, scaled up by CSS
    const hw = this.host.clientWidth, hh = this.host.clientHeight, k = Math.min(1, Math.sqrt(240000 / Math.max(1, hw * hh)));
    const Wb = Math.max(80, Math.round(hw * k)), Hb = Math.max(60, Math.round(hh * k)), c = this.base;
    if (c.width !== Wb || c.height !== Hb) { c.width = Wb; c.height = Hb; this.img = null; }
    const g = this.bctx; if (!this.img) this.img = g.createImageData(Wb, Hb);
    const out = new Uint32Array(this.img.data.buffer), E = Earth.data, EW = Earth.W, EH = Earth.H;
    const K = this.camera(Wb, Hb), C = K.C, cc = v3.dot(C, C) - 1, P = this.patch, pOn = this.patchOn, PD = P.data, PW = (P.n || 1) * 256, PZ = 1 << (P.z || 0);
    const gr = glow[0] * 255, gg = glow[1] * 255, gb = glow[2] * 255;
    for (let j = 0; j < Hb; j++) {
      const yn = (K.cy - j - 0.5) / K.F;
      for (let i = 0; i < Wb; i++) {
        const xn = (i + 0.5 - K.cx) / K.F;
        let dx = K.f[0] + xn * K.right[0] + yn * K.up[0], dy = K.f[1] + xn * K.right[1] + yn * K.up[1], dz = K.f[2] + xn * K.right[2] + yn * K.up[2];
        const dl = Math.hypot(dx, dy, dz); dx /= dl; dy /= dl; dz /= dl;
        const b = C[0] * dx + C[1] * dy + C[2] * dz, disc = b * b - cc, idx = j * Wb + i;
        if (disc < 0 || b > 0) {
          const dm = Math.sqrt(Math.max(0, cc + 1 - b * b)), a = b < 0 ? Math.exp(-(dm - 1) * 16) * 0.65 : 0;
          out[idx] = a < 0.01 ? 0 : ((a * 255) << 24) | (gb << 16) | (gg << 8) | gr;
          continue;
        }
        const t = -b - Math.sqrt(disc), px = C[0] + t * dx, py = C[1] + t * dy, pz = C[2] + t * dz;
        const lat = Math.asin(Math.max(-1, Math.min(1, pz))), lon = Math.atan2(py, px);
        let R = 13, G = 26, Bc = 46, got = false;
        if (pOn) {
          const mx = ((lon + Math.PI) / (2 * Math.PI) * PZ - P.x0) * 256, my = ((1 - Math.log(Math.tan(lat) + 1 / Math.cos(lat)) / Math.PI) / 2 * PZ - P.y0) * 256;
          if (mx >= 0 && my >= 0 && mx < PW && my < PW) { const p = PD[(my | 0) * PW + (mx | 0)]; R = p & 255; G = (p >> 8) & 255; Bc = (p >> 16) & 255; got = true; }
        }
        if (!got && E) {
          let u = (lon + Math.PI) / (2 * Math.PI); u -= Math.floor(u);
          const p = E[Math.min(EH - 1, ((Math.PI / 2 - lat) / Math.PI * EH) | 0) * EW + Math.min(EW - 1, (u * EW) | 0)];
          R = p & 255; G = (p >> 8) & 255; Bc = (p >> 16) & 255;
        }
        const l = px * sun[0] + py * sun[1] + pz * sun[2];
        const day = l < -0.12 ? 0 : l > 0.12 ? 1 : (() => { const x = (l + 0.12) / 0.24; return x * x * (3 - 2 * x); })();
        const lit = 0.82 + 0.25 * Math.max(l, 0), rim = Math.pow(1 - Math.max(0, -(dx * px + dy * py + dz * pz)), 3) * 0.45 * 255;
        R = (R * 0.16 + 2.5) * (1 - day) + R * lit * day + glow[0] * rim;
        G = (G * 0.16 + 5) * (1 - day) + G * lit * day + glow[1] * rim;
        Bc = (Bc * 0.16 + 13) * (1 - day) + Bc * lit * day + glow[2] * rim;
        out[idx] = (255 << 24) | (Math.min(255, Bc) << 16) | (Math.min(255, G) << 8) | Math.min(255, R);
      }
    }
    g.putImageData(this.img, 0, 0);
  }
  drawOverlay(K, now, dpr) {
    const g = this.octx, W = this.over.width, H = this.over.height;
    g.clearRect(0, 0, W, H);
    const line = (pts, alt = 0) => {
      g.beginPath(); let pen = false;
      for (const [la, lo] of pts) {
        const P = ecef(la, lo, alt), s = this.project(K, P);
        if (!s || this.occluded(K, P)) { pen = false; continue; }
        pen ? g.lineTo(s[0], s[1]) : g.moveTo(s[0], s[1]); pen = true;
      }
      g.stroke();
    };
    // graticule, finer when close
    const step = this.cam.r > 0.6 ? 30 : this.cam.r > 0.08 ? 10 : 2;
    g.lineWidth = 0.7 * dpr; g.strokeStyle = 'rgba(200,210,225,0.14)';
    for (let la = -90 + step; la < 90; la += step) line([...Array(181)].map((_, i) => [la, -180 + i * 2]));
    for (let lo = -180; lo < 180; lo += step) line([...Array(91)].map((_, i) => [-90 + i * 2, lo]));
    const d = this.data;
    for (const fp of d.footprints || []) {
      const ang = Math.acos(1 / (1 + fp.alt / RE_KM)), la1 = fp.lat * D2R, lo1 = fp.lon * D2R, pts = [];
      for (let i = 0; i <= 96; i++) {
        const b = i / 96 * 2 * Math.PI, la2 = Math.asin(Math.sin(la1) * Math.cos(ang) + Math.cos(la1) * Math.sin(ang) * Math.cos(b));
        pts.push([la2 / D2R, (lo1 + Math.atan2(Math.sin(b) * Math.sin(ang) * Math.cos(la1), Math.cos(ang) - Math.sin(la1) * Math.sin(la2))) / D2R]);
      }
      g.strokeStyle = fp.color; g.lineWidth = 1.2 * dpr; line(pts);
    }
    for (const tr of d.tracks || []) { g.strokeStyle = tr.color; g.lineWidth = 1.5 * dpr; g.setLineDash(tr.dash ? [5 * dpr, 4 * dpr] : []); line(tr.pts); }
    g.setLineDash([]);
    if (this.home) {
      const P = ecef(this.home[0], this.home[1], 0), s = this.project(K, P);
      if (s && !this.occluded(K, P)) {
        const ph = GFX.motion ? (now / 2400) % 1 : 0.3;
        g.strokeStyle = css('--ok'); g.globalAlpha = 1 - ph; g.lineWidth = 2 * dpr; g.beginPath(); g.arc(s[0], s[1], (4 + ph * 16) * dpr, 0, 7); g.stroke(); g.globalAlpha = 1;
        g.fillStyle = css('--ok'); g.beginPath(); g.arc(s[0], s[1], 3.5 * dpr, 0, 7); g.fill();
      }
    }
    const vis = this.visible || [];
    if (this.lines) {
      g.font = `600 ${10 * dpr}px ${css('--mono')}`; g.textBaseline = 'middle';
      for (const o of vis) {
        const G0 = ecef(o.lat, o.lon, 0), sg = this.project(K, G0);
        if (!sg || this.occluded(K, G0)) continue;
        g.strokeStyle = o.kind === 'ac' ? 'rgba(255,255,255,.75)' : 'rgba(255,200,120,.8)'; g.lineWidth = 1.2 * dpr; g.setLineDash([2 * dpr, 4 * dpr]);
        g.beginPath(); g.moveTo(o.s[0], o.s[1]); g.lineTo(sg[0], sg[1]); g.stroke(); g.setLineDash([]);
        g.fillStyle = g.strokeStyle; g.beginPath(); g.arc(sg[0], sg[1], 2 * dpr, 0, 7); g.fill();
        // label on the line's midpoint; under the object when the line is too short to hold it
        const len = Math.hypot(sg[0] - o.s[0], sg[1] - o.s[1]);
        {
          const t = heightLabel(o), tw = g.measureText(t).width;
          const mx = len > 26 * dpr ? (o.s[0] + sg[0]) / 2 : o.s[0] - tw / 2 - 9 * dpr, my = len > 26 * dpr ? (o.s[1] + sg[1]) / 2 : o.s[1] + o.px * 0.55 + 9 * dpr;
          g.fillStyle = 'rgba(12,13,16,.82)'; g.fillRect(mx + 5 * dpr, my - 8 * dpr, tw + 8 * dpr, 16 * dpr);
          g.fillStyle = '#f1ece2'; g.fillText(t, mx + 9 * dpr, my);
        }
      }
    }
    if (!this.gl) for (const o of vis) {
      if (o.kind === 'ac') drawAircraftSil(g, o.ac, o.s[0], o.s[1], o.ang, o.px, o.color);
      else drawSatSil(g, o.model, o.s[0], o.s[1], o.ang, o.px);
    }
    g.font = `600 ${10.5 * dpr}px ${css('--mono')}`; g.textBaseline = 'middle';
    for (const o of vis) {
      if (!o.label) continue;
      const x = o.s[0] + o.px * 0.6, y = o.s[1], tw = g.measureText(o.label).width;
      g.fillStyle = 'rgba(12,13,16,.75)'; g.fillRect(x, y - 8 * dpr, tw + 8 * dpr, 16 * dpr);
      g.fillStyle = o.up ? '#ffd28a' : '#f1ece2'; g.fillText(o.label, x + 4 * dpr, y);
    }
  }
  hit(e) {
    if (!this.visible) return null;
    const r = this.over.getBoundingClientRect(), dpr = this.over.width / r.width, x = (e.clientX - r.left) * dpr, y = (e.clientY - r.top) * dpr;
    let best = null, bd = 18 * dpr;
    for (const o of this.visible) { const d = Math.hypot(o.s[0] - x, o.s[1] - y); if (d < Math.max(bd, o.px * 0.5) && (!best || d < best.d)) best = { o, d }; }
    return best?.o || null;
  }
  hover(e) { const o = this.hit(e); this.over.style.cursor = o ? 'pointer' : ''; this.over.title = o ? o.title || o.label || '' : ''; }
  click(e) {
    const o = this.hit(e); if (!o) return;
    if (o.kind === 'ac') openDetail('aircraft', o.id); else openDetail('sat', o.id);
  }
}
function heightLabel(o) {
  if (o.kind === 'ac') {
    const ft = o.altFt;
    if (ft == null) return '—';
    return ft >= 18000 ? `FL${Math.round(ft / 100)} · ${Math.round(ft).toLocaleString()} ft` : `${Math.round(ft).toLocaleString()} ft`;
  }
  return `${Math.round(o.altKm).toLocaleString()} km`;
}
function bearingDeg(a, b, c, d) {
  const y = Math.sin((d - b) * D2R) * Math.cos(c * D2R), x = Math.cos(a * D2R) * Math.sin(c * D2R) - Math.sin(a * D2R) * Math.cos(c * D2R) * Math.cos((d - b) * D2R);
  return (Math.atan2(y, x) / D2R + 360) % 360;
}
