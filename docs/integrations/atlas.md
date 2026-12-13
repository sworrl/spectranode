# atlas (LAN map server) and SpectraNode

atlas is the local "Google Earth at home" server on proxmox-host: CT 170 at `https://atlas.example.com` (192.0.2.30), LAN only. It serves map tiles and also holds project overlay layers (POIs). This note covers how SpectraNode data shows up there. Full API: `GitHub/atlas/docs/poi.md`.

Nothing in SpectraNode has to change for this. atlas pulls from the console's existing read-only GETs.

## What atlas pulls (pull adapters, run by atlas)

Example specs are in `GitHub/atlas/deploy/adapters/spectranode-*.json`.

| atlas layer | Console endpoint | Every | Visibility | Notes |
|---|---|---|---|---|
| `spectranode.aircraft` (live, TTL 90 s) | `GET /api/aircraft` | 5 s | lan | id = ICAO hex; `ownOp` dropped; positions older than 60 s skipped |
| `spectranode.nwr` | `GET /api/link/transmitters` (`categories=nwr`) | 1 h | lan | verdict, Deygout path loss, ITM loss/mode, predicted dBm, heard % |
| `spectranode.fm` | same, `categories=broadcast_fm` | 1 h | lan | FCC FM facilities with the same path fields |
| `spectranode.station` | `GET /api/link/station` | 1 h | **private** | exact home position. Before making it lan-visible, set `round_m` (e.g. 1000) |
| `spectranode.adsb-coverage` | `GET /api/link/coverage` | 30 min | private | predicted LOS outline per altitude, plus the measured readsb 24 h outline |
| `spectranode.sats` (live) | `GET /api/sats` | 30 s | lan | sub-points by NORAD id |
| `spectranode.iss-track` | `GET /api/iss/track` | 10 min | lan | ground track |
| `spectranode.sensor-clusters` | `GET /api/sensors/locations` | 1 h | private, **disabled** | owner opt-in only (see below) |

Deep links go back to the console detail views: `#d/aircraft/<hex>` and `#d/sat/<norad>`.

All of these were checked against the live console on 2026-10-25 (aircraft 4, NWR 6, FM 172, coverage 4 outlines, satellites 11, ISS track 2 segments).

## Privacy (same rule as `docs/integrations` for Duskfall)

Anything that could be PII stays on this box unless it's de-identified first. atlas never pulls these raw:

- `/api/sensors` (sensor IDs, models, readings, mine/neighbour labels), TPMS, utility meters.
- Scanner hits, transcripts, the codex, audio, speaker data, digital decodes, LoRa/Meshtastic, ham DB lookups tied to heard traffic.

The only sensor-derived layer is `spectranode.sensor_clusters`. It counts located fixed sensors per grid cell (1 km by default, never finer than 250 m) and drops cells with fewer than 3 sensors. It carries no keys, IDs, models, readings, P0 or ellipses. It ships **disabled** and private, and the owner turns it on deliberately (admin API: `PUT /api/poi/adapters/spectranode-sensor-clusters` with `"enabled": true`).

Repeaters with reach verdicts aren't exposed by a console endpoint yet. The repeater DB is only queried by the scanner (`/api/repeaters/near` on the ham DB service). When the console gets a `/api/link/repeaters` in the same shape as `/api/link/transmitters`, point an adapter at it with the `spectranode.transmitters` transform.

## Pushing instead (optional, later)

If SpectraNode wants to push (lower latency than 5 s polling, or data with no GET endpoint), use a key with scope `poi:write:spectranode`:

```sh
curl -X PUT https://atlas.example.com/api/poi/layers/spectranode.example \
  -H "X-Atlas-Key: $ATLAS_KEY" -d '{"name":"Example","kind":"live","ttl_s":60,"visibility":"lan"}'
curl -X POST https://atlas.example.com/api/poi/layers/spectranode.example/features \
  -H "X-Atlas-Key: $ATLAS_KEY" -H 'Content-Type: application/geo+json' \
  -d '{"type":"FeatureCollection","features":[{"type":"Feature","id":"x1","geometry":{"type":"Point","coordinates":[-80.0,39.7]},"properties":{"name":"x1"}}]}'
```

Store the key like any other secret (env var / settings), never in the repo.

## Using atlas tiles from the console

atlas also serves the base maps (`/tiles/{layer}/{z}/{x}/{y}.{ext}`, styles under `/styles/{theme}.json`, terrain at `/tiles/terrain/{z}/{x}/{y}.png`, terrarium encoding) with a `tiles:read` key. The `/tiles` proxy wiring for the console and tar1090 is in the atlas deployment report.

## Console wiring (atlas.go, atlas_poi.go, web/atlasmap.js)

The console fronts atlas at `/atlas/*`. The key and the public base
(`X-Atlas-Base: <scheme>://<host>/atlas`) are added server-side, so browsers
never see the key and every URL atlas generates points back at the console.

| Env var | Meaning |
|---|---|
| `SN_ATLAS_URLS` | Upstreams in order, comma separated, e.g. `edge=http://127.0.0.1:8099,https://atlas.example.com`. A loopback or plain-http host counts as an edge. |
| `SN_ATLAS_KEY` | Key with `tiles:read poi:read seed poi:write:spectranode`. Root-only `.env` only. |
| `SN_ATLAS_CACHE_MB` | Disk cache for offline use (default 4096). |
| `SN_ATLAS_PUSH` | `0` stops pushing POI layers. |

- **Health:** every 20 s (60 s while offline) against `/api/health`; `GET /api/atlas/status` gives edge / direct / offline / off. Every map shows it as a dot on its layer chip.
- **Offline:** archive tiles, styles, fonts, sprites and the catalog are copied to `/data/atlas-cache` (LRU). With every upstream down they are served from there, and the `/tiles` sources fall back to their own disk cache and direct upstreams. Live layers (short `max-age`) are never kept.
- **Allowed through the proxy:** GET for tiles, `v`, terrain, styles, fonts, sprites, POI tiles, `api/layers`, `api/search`, `api/elevation`, `api/frames`, `api/poi/layers`, and `api/seed` progress; POST only for `api/seed` and `api/seed/estimate`. Everything else is 403.
- **`/tiles`:** `usgs_topo` and `usgs_imagery_topo` try atlas first and write to the same disk cache. Every atlas raster layer is also listed in `/api/map/sources` (and therefore tar1090) with `href: atlas/tiles/...`.
- **DEM:** `internal/terrain.AltFetch` makes the reach, horizon and Ham Map 3D terrain use atlas terrain-RGB (3DEP where built), falling back to AWS.
- **Map picker:** every console map (home, sky, aircraft history, detail sheets, Ham Map, trip planner, weather) uses `ATLAS.attach`.
  - "Auto" picks atlas style `skin-<data-skin>` (or `skin-<id>-light` for light schemes); offline it uses the cached raster maps.
  - Also offered: atlas aviation / aviation-ifr / radio / hybrid / terrain, "Satellite (best cached)" (the `imagery` alias plus labels), and "Latest imagery (Esri Clarity)", greyed while offline.
  - Overlays have opacity sliders, and timed ones (radar, GOES, GIBS) loop their last 12 frames. All atlas POI layers (spectranode.*, wandermage.*, open.*, noaa.*) are grouped by project.
- **Trip planner:** "Save this area for offline" also queues atlas seed jobs: USGS z≤15/16 and NAIP z≤17/18 (a narrower corridor for NAIP), with progress bars.
- **POI push:** spectranode.aircraft (5 s), nwr and fm (30 min), sats (30 s), station (private, 6 h) and repeaters (12 h, with reach). On the first successful push the matching atlas pull adapter is disabled.
- **PWA:** the service worker keeps tiles in IndexedDB (`sn-tiles`, 300 MB LRU) following atlas's Cache-Control: immutable archive tiles are cache-first, live layers network-first with a stale fallback. The maps prefetch the tiles where a pan is heading (velocity × 0.7 s, at most 24 tiles, cancelled on the next move).
- **Delivery hooks:** `ATLAS.registerProtocol(fn)` runs `fn(maplibregl)` when MapLibre loads (for an `atlas://` protocol). `ATLAS.setTransport(fn)` makes atlas tile layers and the prefetch fetch through `fn(url, {signal}) → Promise<Blob>` (WebTransport / batch).
