'use strict';
// Service worker for the installed console (HTTPS only; the LAN http path
// runs without it). The static shell is cache-first under a cache name that
// the hub fills in from a hash of the embedded web files (routes.go), so any
// deploy that changes a file installs a new copy. A few status endpoints are
// network-first so the last reading still shows when the hub can't be reached.
// Live streams, audio, map tiles, images and every write go straight through.

const BUILD = '__BUILD__';
const SHELL_CACHE = 'sn-shell-' + BUILD;
const API_CACHE = 'sn-api-' + BUILD;

const SHELL = [
  './', 'index.html', 'app.css', 'manifest.webmanifest',
  'vendor/leaflet.css', 'vendor/leaflet.js',
  'vendor/fonts/bigshoulders-latin-var.woff2', 'vendor/fonts/jetbrainsmono-latin-var.woff2',
  'gfx.js', 'app.js', 'motion.js', 'overflowprobe.js', 'detail.js', 'views.js', 'onair.js', 'aircraftSvgs.js', 'aircraft.js', 'acclass.js', 'acmap.js', 'acmap.css','wx.js', 'sensors.js', 'tests.js', 'vehicles.js', 'alerts.js', 'wxalerts.js', 'wxalerts.css', 'wxplace.js', 'wxplace.css', 'ladder.js',
  'program.js', 'radio/index.js', 'radio/serial.js', 'radio/model.js', 'radio/image.js', 'radio/bitwise.js',
  'radio/drivers/index.js', 'radio/drivers/common.js', 'radio/drivers/bfc.js', 'radio/drivers/uv5r.js', 'radio/drivers/uv5x3.js', 'radio/drivers/uv17pro.js', 'radio/drivers/uv17.js',
  'audio.js', 'settings.js', 'pointer.js', 'globe.js', 'lora.js', 'radios.js', 'usbrecover.js', 'fft.js', 'fftviews.js', 'linkmath.js', 'hammap.js', 'digital.js', 'echoes.js', 'tones.js', 'tones.css', 'mathnotes.js', 'specov.js', 'specov.css', 'speakers.js', 'speakers.css', 'hamcalls.js', 'cleanup.js', 'cleanup.css', 'retention.css', 'listenviz.js', 'fmviz.js', 'fm.js', 'fm.css', 'fmhome.js', 'hwicons.js', 'hwphotos.js', 'hardware.js', 'hardware.css', 'boot.js',
  'icons/app.svg', 'icons/app-192.png', 'icons/apple-touch-icon.png',
];
// On the 8's look and the weather bar (ot8.js): everything it draws, so it
// still works with the hub out of reach.
const OT8_ICONS = ['Blowing-Snow', 'Clear', 'Cloudy', 'Fog', 'Freezing-Rain', 'Freezing-Rain-Sleet', 'Freezing-Rain-Snow', 'Heavy-Snow', 'Ice-Snow', 'Light-Snow', 'Mostly-Clear', 'Mostly-Cloudy', 'No-Data', 'Partly-Clear', 'Partly-Cloudy', 'Rain', 'Rain-Sleet', 'Rain-Snow', 'Scattered-Thunderstorms-Day', 'Scattered-Thunderstorms-Night', 'Shower', 'Sleet', 'Smoke', 'Snow-Sleet', 'Sunny', 'Thunder', 'ThunderSnow', 'Thunderstorm', 'Windy', 'Wintry-Mix'];
const OT8_STILL = ['Freezing-Rain', 'Freezing-Rain-Sleet', 'Freezing-Rain-Snow', 'Ice-Snow', 'Mostly-Cloudy', 'Partly-Cloudy', 'Rain', 'Rain-Sleet', 'Rain-Snow', 'Scattered-Thunderstorms-Day', 'Scattered-Thunderstorms-Night', 'Shower', 'Sunny', 'Thunderstorm', 'Wintry-Mix'];
// Shared map picker (atlasmap.js) and the MapLibre renderer it uses for atlas vector styles.
SHELL.push('atlasmap.js', 'atlasmap.css', 'vendor/leaflet-maplibre-gl.js', 'vendor/maplibre-gl/maplibre-gl.mjs', 'vendor/maplibre-gl/maplibre-gl-worker.mjs', 'vendor/maplibre-gl/maplibre-gl.css');
SHELL.push('ot8.js', 'ot8.css', 'theme.js', 'theme-ot8.css', 'ot8/falcon.webp',
  'vendor/fonts/atkinson-latin-400.woff2', 'vendor/fonts/atkinson-latin-400i.woff2', 'vendor/fonts/atkinson-latin-700.woff2',
  'ot8/fonts/Star4000.woff2', 'ot8/fonts/Star4000-Small.woff2', 'ot8/fonts/Star4000-Large.woff2',
  ...OT8_ICONS.map((n) => `ot8/icons/${n}.gif`), ...OT8_STILL.map((n) => `ot8/icons/still/${n}.webp`),
  ...['First-Quarter', 'Full-Moon', 'Last-Quarter', 'New-Moon'].map((n) => `ot8/moon/${n}.gif`));

// theme pack (THEMES.md): sheets and faces, so every look works offline
SHELL.push('theme-fonts.css', 'theme-pack.css', 'theme-win.css', 'theme-crt.css', 'theme-ft.css', 'theme-kvn.css', 'theme-sat.css', 'theme-wm.css',
  'vendor/fonts/w95fa-latin-400.woff2', 'vendor/fonts/vt323-latin-400.woff2', 'vendor/fonts/plexmono-latin-400.woff2', 'vendor/fonts/plexmono-latin-600.woff2', 'vendor/fonts/sharetechmono-latin-400.woff2', 'vendor/fonts/inter-v4-latin-var.woff2', 'vendor/fonts/orbitron-latin-var.woff2', 'vendor/fonts/spacegrotesk-latin-var.woff2', 'vendor/fonts/quicksand-latin-var.woff2', 'vendor/fonts/courierprime-latin-400.woff2', 'vendor/fonts/courierprime-latin-700.woff2', 'vendor/fonts/chakrapetch-latin-500.woff2', 'vendor/fonts/chakrapetch-latin-700.woff2');

// Hardware page (hardware.js): every thumbnail, so its lists have pictures
// offline; a full-size photo is cached the first time it's opened.
try { importScripts('hwphotos.js'); SHELL.push(...Object.values(HW_PHOTOS).flat().map((p) => p.t)); } catch { /* the page still works without them */ }

// Status-type GETs worth showing from cache when offline (exact paths).
const API_OFFLINE = new Set([
  'api/state', 'api/config', 'api/js8', 'api/sdr', 'api/rec/schedule', 'api/rec/targets', 'api/rec/recordings',
  'api/iss/images', 'api/disk', 'api/sensors', 'api/weather', 'api/net', 'api/settings', 'api/map/sources',
  'api/lora/status', 'api/lora/nodes', 'api/aircraft/visitors', 'api/sky/observer', 'api/passes', 'api/link/station',
]);
// Never touched: event stream, audio, tiles, images, the guide.
const BYPASS = /^(api\/events|api\/audio\/|api\/scanner\/audio\/|api\/rec\/audio\/|api\/spectrum\/feed|tiles\/|images\/|guide\/|tar1090)/;

// A new build takes over as soon as its shell is cached; the page reloads
// itself when it's idle (app.js initSW). Asking first left installed copies
// stuck on old builds when several deploys landed in a row.
self.addEventListener('install', (e) => {
  e.waitUntil(caches.open(SHELL_CACHE).then((c) => c.addAll(SHELL)).then(() => self.skipWaiting()));
});

self.addEventListener('activate', (e) => {
  e.waitUntil((async () => {
    for (const k of await caches.keys()) if (k.startsWith('sn-') && k !== SHELL_CACHE && k !== API_CACHE) await caches.delete(k);
    await self.clients.claim();
  })());
});

// The page asks for this when the viewer taps Reload on the update bar.
self.addEventListener('message', (e) => { if (e.data === 'skipWaiting') self.skipWaiting(); });

self.addEventListener('fetch', (e) => {
  const req = e.request;
  if (req.method !== 'GET') return;
  const url = new URL(req.url);
  if (url.origin !== location.origin) return;
  const scope = new URL(self.registration.scope);
  const path = url.pathname.slice(scope.pathname.length);
  if (TILE_RE.test(path)) { e.respondWith(tileFetch(req)); return; }
  if (path.startsWith('atlas/')) return; // styles, catalog, POIs, seeding: always live
  if (BYPASS.test(path) || req.headers.get('accept')?.includes('text/event-stream')) return;

  if (req.mode === 'navigate') { e.respondWith(navigate(req)); return; }
  if (path.startsWith('api/')) {
    if (API_OFFLINE.has(path)) e.respondWith(networkFirst(req));
    return;
  }
  e.respondWith(cacheFirst(req));
});

// Pages: always try the hub first so a fresh index.html wins, fall back to the shell.
async function navigate(req) {
  try { return await fetch(req); }
  catch { return (await caches.match('index.html', { cacheName: SHELL_CACHE })) || Response.error(); }
}

async function cacheFirst(req) {
  const hit = await caches.match(req, { ignoreSearch: true });
  if (hit) return hit;
  const res = await fetch(req);
  if (res.ok && res.type === 'basic') (await caches.open(SHELL_CACHE)).put(req, res.clone());
  return res;
}

async function networkFirst(req) {
  const cache = await caches.open(API_CACHE);
  try {
    const res = await fetch(req);
    if (res.ok) cache.put(req, res.clone());
    return res;
  } catch {
    return (await cache.match(req)) || Response.error();
  }
}

// ---------- map tiles: IndexedDB cache with LRU and a size cap ----------
// Console tiles (tiles/...) and atlas tiles, fonts and sprites (atlas/...).
// The server's Cache-Control decides freshness: archive tiles are immutable
// (kept until evicted), live layers (radar, GOES) are short-lived and go to
// the network first, falling back to the stored copy when the hub is out of
// reach. Least recently used tiles go first when the store passes TILE_CAP.
const TILE_RE = /^(tiles\/|atlas\/(tiles|v|terrain|fonts|sprites)\/)/;
const TILE_CAP = 300 * 1024 * 1024;
let tileDB = null, tilePuts = 0;
function tdb() {
  return tileDB ||= new Promise((ok, bad) => {
    const r = indexedDB.open('sn-tiles', 1);
    r.onupgradeneeded = () => r.result.createObjectStore('t', { keyPath: 'u' }).createIndex('ts', 'ts');
    r.onsuccess = () => ok(r.result);
    r.onerror = () => bad(r.error);
  });
}
function idb(mode, f) {
  return tdb().then((db) => new Promise((ok, bad) => {
    const t = db.transaction('t', mode);
    const req = f(t.objectStore('t'));
    t.oncomplete = () => ok(req?.result);
    t.onerror = () => bad(t.error);
  }));
}
function ttlOf(res) {
  const cc = (res.headers.get('cache-control') || '').toLowerCase();
  if (cc.includes('no-store')) return 0;
  if (cc.includes('immutable')) return 1e10;
  const m = cc.match(/max-age=(\d+)/);
  return m ? +m[1] : 30 * 86400;
}
async function tileFetch(req) {
  const u = new URL(req.url);
  u.searchParams.delete('key');
  const key = u.pathname + u.search;
  let hit = null;
  try { hit = await idb('readonly', (s) => s.get(key)); } catch { /* no IndexedDB: plain network */ }
  const now = Date.now();
  if (hit && (now - hit.at) / 1000 < hit.ttl) {
    idb('readwrite', (s) => s.put({ ...hit, ts: now })).catch(() => { });
    return new Response(hit.b, { headers: { 'Content-Type': hit.ct, 'X-SN-Cache': 'idb' } });
  }
  try {
    const res = await fetch(req);
    if (res.ok && res.status === 200) {
      const ttl = ttlOf(res);
      if (ttl > 0) {
        res.clone().blob().then((b) => idb('readwrite', (s) => s.put({ u: key, b, ct: res.headers.get('content-type') || '', ts: now, at: now, ttl, n: b.size })))
          .then(() => { if (++tilePuts % 200 === 0) trimTiles(); }).catch(() => { });
      }
    }
    return res;
  } catch (err) {
    if (hit) return new Response(hit.b, { headers: { 'Content-Type': hit.ct, 'X-SN-Cache': 'idb-stale' } });
    return new Response('', { status: 504, statusText: 'offline' });
  }
}
async function trimTiles() {
  const db = await tdb();
  let total = 0;
  const rows = [];
  await new Promise((ok) => {
    const c = db.transaction('t').objectStore('t').index('ts').openCursor();
    c.onsuccess = () => { const cur = c.result; if (!cur) return ok(); rows.push([cur.value.u, cur.value.n || 0]); total += cur.value.n || 0; cur.continue(); };
    c.onerror = () => ok();
  });
  if (total <= TILE_CAP) return;
  const t = db.transaction('t', 'readwrite'), s = t.objectStore('t');
  for (const [u, n] of rows) { if (total <= TILE_CAP * 0.85) break; s.delete(u); total -= n; }
}
