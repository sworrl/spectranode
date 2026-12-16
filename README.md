# SpectraNode

![SpectraNode Home Console](docs/screenshots/01-overview-home.png)

Self-hosted RF automation and signal console for a home or mobile station. RTL-SDR dongles, HF rigs, and LoRa boards feed static Go services over MQTT into one web UI, GoATAK, and flight or sensor feeds. All custom code is pure Go with no CGO. Upstream tools (readsb, tar1090, dump978-fa, rtl-sdr, rtl_433, rtlamr, JS8Call, Hamlib, SatDump, GoATAK) run stock behind their own APIs and CLIs.

## Screenshots

### Offline NOAA Weather Radio & SAME Alert Decoder
![SpectraNode WeatherStar View](docs/screenshots/02-weather-weatherstar.png)

Parses current conditions, wind, humidity, dew point, pressure trend, and multi-day forecasts straight off NOAA Weather Radio broadcasts (zero internet required), paired with a live SAME alert header and 1050 Hz alarm-tone watcher.

### Radios, DSP Cleanup & Proxmox USB Recovery
![SpectraNode Radios and RF Diagnostics](docs/screenshots/03-radios-diagnostics.png)

Live status across every SDR, online IQ DC/imbalance correction, impulse noise blanking, spur tracking, per-radio RF/antenna health checks, and host-side USB recovery controls backed by `spectranode-usbctl`.

### Sky & Satellite Pass Tracking
![SpectraNode Sky and Satellites](docs/screenshots/04-sky-satellites.png)

SGP4 ground-track map, polar overhead sky plot with DEM terrain skyline mask, live Doppler/azimuth/elevation tables, and automated pass scheduling for ISS SSTV, Meteor-M2 LRPT, and amateur satellites.

### Channelized Voice Watch & Scanner
![SpectraNode Scanner and Workers](docs/screenshots/05-scanner.png)

Polyphase filter bank watching FRS, GMRS, and terrain-reachable ham repeaters simultaneously with Whisper transcription, hop-math telemetry, and per-SDR worker state.

### ISM, Utility & Vehicle TPMS Sensors
![SpectraNode Sensors and TPMS](docs/screenshots/06-sensors-tpms.png)

Runs `rtl_433` and `rtlamr` over the shared `rtl_tcp` session to track nearby weather stations, utility meters, security sensors, and custom vehicle tire-pressure layouts with low/high pressure alerts.

```
 RF NODE (Pi / Debian VM)                            HUB (Docker / LXC / same box)
 +---------------------------------------+   LAN    +-----------------------------------------+
 | ADS-B dongle  -> readsb / ultrafeeder |-- Beast ->| ultrafeeder (tar1090) -> FR24, piaware  |
 | Voice/Wx/ISM  -> scanner (rtl_tcp)    |-- MQTT -->| mosquitto  <-- MQTT -- every service    |
 |   |- channelized FRS/GMRS/repeaters   |-- HTTP -->| console    (web UI, :80 / :8090)        |
 |   |- NOAA Weather Radio + SAME alerts |           |   |- live 2D/3D map, sky, weather       |
 |   |- rtl_433 + rtlamr sensor rounds   |           |   |- radios, RF diagnostics, spectrum   |
 |   |- Whisper transcription + codex    |           | whisper    (local speech-to-text)       |
 | Sat dongle    -> iss-sstv (passes)    |-- HTTP -->| sat-tracker (SGP4 passes & Doppler)     |
 | HF V4 dongle  -> hf-audio (rtl_fm)    |-- PCM --->| js8call (noVNC :6080) <-> js8-bridge    |
 | Heltec LoRa   -> loranode (Meshtastic)|           | goatak · node-agent · caddy             |
 | USB GPS       -> gpsd -> node-agent   |           +-----------------------------------------+
 +---------------------------------------+
```

Everything decodes on the RF node so only Beast frames, MQTT JSON, compressed clips, and finished images cross the LAN. You can run both roles on one Debian VM/PC (`--role all`) or split them across a roof Pi and an indoor hub.

## What it does

- **Shared SDR pool & priority ladder (`cmd/scanner`)**: Shares RTL-SDR dongles across ADS-B/UAT, channelized voice watch, NOAA Weather Radio, SAME alert watch, ISM/utility sensors, live waterfall/spectrum, and satellite passes. Each leased dongle keeps a persistent `rtl_tcp` session across `rtl_433`, `rtlamr`, `weather`, `alert_watch`, and `voice` so USB open/close churn stays near zero.
- **Automatic weather failover**: If the primary weather/sensors dongle drops off the bus, the ladder temporarily borrows a non-ADS-B radio for a short NOAA Weather Radio listen once every 45 minutes and hands it right back when the primary dongle returns. ADS-B radios stay locked to 1090 MHz.
- **Channelized voice watch & transcription**: Uses a polyphase filter bank (`internal/dsp`) to monitor an entire window of FRS, GMRS, and terrain-reachable ham repeaters simultaneously without hop dead-time, cleans audio (`internal/voiceclean`), transcribes locally via Whisper, and logs everything into the searchable codex.
- **NOAA Weather Radio & SAME alerts (`internal/wx`, `internal/same`)**: Parses local conditions, forecasts, regional roundups, and precipitation/fog directly off the air (zero internet required) and decodes SAME alert headers and the 1050 Hz alarm tone.
- **DSP interference cleanup & RF diagnostics (`internal/dsp/iqcorr.go`, `cmd/scanner/diag.go`)**: Online DC/IQ imbalance correction, impulse noise blanking, spur tracking, and per-radio health checks (`/api/sdr/diagnostics` on the Radios card) covering noise floor, SNR, clipping, `readsb` gain/bad-CRC/strong-signal percentages, and antenna/coax anomalies.
- **Sensors & TPMS (`cmd/scanner/sensors.go`)**: Runs `rtl_433` (315 / 345 / 433.92 / 915 MHz) and `rtlamr` (912.6 MHz utility meters) over the shared `rtl_tcp` session, categorizing weather stations, tire-pressure sensors, utility meters, and security devices with 30-day history.
- **ADS-B & UAT (`ultrafeeder` + `readsb`)**: Feeds ADS-B Exchange, adsb.lol, adsb.fi, airplanes.live, Flightradar24, and FlightAware with GPS-driven position and MLAT pause-while-moving, plus an offline tar1090 aircraft database and 2D/3D map in the console.
- **Satellite pass recorder (`cmd/iss-sstv`, `cmd/sat-tracker`)**: SGP4 pass scheduling and Doppler tracking for ISS SSTV (pure-Go Robot 36/PD decoder), Meteor-M2 3/4 LRPT (SatDump), ISS APRS, and FM satellites.
- **HF JS8Call & LoRa (`cmd/hf-audio`, `cmd/js8-bridge`, `cmd/loranode`)**: Streams HF SDR audio or rig CAT/audio into headless JS8Call with three-gate TX protection, and bridges Heltec V3 LoRa/Meshtastic text into MQTT and the codex.
- **Proxmox USB recovery daemon (`cmd/usbctl`)**: Optional host-side service (`spectranode-usbctl`) for passed-through SDRs on Proxmox VE. Automatically detects relocated USB ports, updates `qm set`, handles QEMU `device_del`/`device_add`, supports `uhubctl` per-port power switching when available, and backs off cleanly on non-power-switching ports.

## Services

| Role | Service | Purpose |
|---|---|---|
| node | `scanner` | SDR pool, persistent `rtl_tcp`, channelized voice watch, NOAA weather, SAME alerts, `rtl_433`/`rtlamr`, live spectrum, RF diagnostics, USB recovery |
| node | `ultrafeeder` | `readsb` on the 1090 MHz dongle; Beast feed + MLAT; `gpsd` location updates |
| node | `iss-sstv` | Automated satellite pass recorder (ISS SSTV, Meteor-M2 LRPT, FM sats) |
| node | `hf-audio` | HF dongle -> `rtl_fm` USB -> raw PCM over TCP for JS8Call, retuned via MQTT |
| node | `loranode` | Serial bridge for Heltec V3 Meshtastic/LoRa nodes |
| node | `node-agent` | GPS state (moving/parked), SoC temperature, throttling/under-voltage, WiFi dBm, attached SDRs |
| hub | `console` | Web UI: overview, 2D/3D map, aircraft, sky/passes, WeatherStar weather view, radios/diagnostics, sensors, codex, spectrum, embedded apps |
| hub | `ultrafeeder` | Display-only `readsb` with `tar1090` and Beast relay for FR24/piaware |
| hub | `sat-tracker` | SGP4 positions, pass predictions, and Doppler for ISS, Tiangong, amateur, and weather sats |
| hub | `whisper` | Local Whisper HTTP server for voice and NOAA Weather Radio transcription |
| hub | `js8call` / `js8-bridge` | Headless JS8Call (noVNC `:6080`) + MQTT bridge with gated transmit |
| hub | `fr24` / `piaware` | Optional commercial feeders (Docker Compose profiles) |
| hub | `goatak`, `mosquitto`, `caddy` | TAK server, MQTT broker, TLS reverse proxy |
| host | `spectranode-usbctl` | Optional Proxmox host daemon for USB passthrough relocation and recovery |

## Hardware notes

- **SDRs**: Assign unique alphanumeric serials to each dongle (`rtl_eeprom -d 0 -s ADSB1090`, `ISSRX`, `VOICERX`, `HFV4`) one dongle at a time. Serials must contain a letter so `librtlsdr` matches by serial rather than device index.
- **USB power**: If you run 3+ dongles on a single host or VM, use a powered USB hub. A hub that supports per-port VBUS power switching (`uhubctl`) lets `spectranode-usbctl` cold-power-cycle a wedged dongle without touching hardware.
- **Filtering & antennas**: A 1090 MHz band-pass filter keeps nearby FM/cell transmitters from swamping an unfiltered ADS-B dongle, and an 88-108 MHz FM band-stop filter helps VHF/UHF voice and satellite receivers.
- **HF**: Generic R820T2 dongles do not tune HF natively; use an RTL-SDR Blog V4 (built-in upconverter) with an MLA-30+ loop or long wire + 9:1 unun.
- **GPS**: A u-blox USB GPS (`gpsd` + `chrony`) keeps MLAT coordinates accurate when moving and holds clock sync offline for JS8Call.

## Quick install

`deploy/install.sh` provisions a Raspberry Pi (Pi OS Lite 64-bit) or a Debian 12/13 VM/PC with Docker, the `dvb_usb_rtl28xxu` blacklist, `gpsd` + `chrony` (when GPS is present), `/opt/spectranode`, `.env` files, and the containers:

```sh
sudo deploy/install.sh --role all --lat 40.00 --lon -75.00 --alt 100    # single box: node + hub
sudo deploy/install.sh --role node --hub 192.0.2.10                    # RF node only
sudo deploy/install.sh --role hub  --node 192.0.2.20                   # hub only
sudo deploy/install.sh dongles                                         # list RTL-SDR serials
```

### HTTPS with Caddy (optional)

```sh
export CF_API_TOKEN=...      # Cloudflare API token with Zone DNS Edit
sudo -E deploy/install.sh --role all --domain spectranode.example.com
```

Caddy obtains a wildcard Let's Encrypt certificate via DNS-01 so no inbound port needs to be exposed (CGNAT / Starlink works fine). Point your LAN DNS for `domain`, `adsb.domain`, `iss.domain`, `js8.domain`, `tak.domain`, `fr24.domain`, and `piaware.domain` at the hub. Without `--domain`, Caddy serves plain HTTP on port 80.

Re-running `install.sh` preserves existing `.env` values. Set `COMPOSE_PROFILES` in `.env` to turn on optional services (`hf`, `js8`, `fr24`, `piaware`).

### Proxmox USB passthrough & host recovery (optional)

If your RF node runs in a Proxmox VM with USB host-port passthrough (`usb0: host=1-1`), build and install `cmd/usbctl` on the Proxmox host:

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o /usr/local/bin/spectranode-usbctl ./cmd/usbctl
```

Configure `/etc/spectranode/usbctl.env` with `USBCTL_ADDR`, `USBCTL_VMID`, `USBCTL_ALLOW` (your VM's IP), and a 32+ character `USBCTL_TOKEN`, then pass `USBCTL_URL` and `USBCTL_TOKEN` into `deploy/node/.env`. Disable USB autosuspend on both the host and VM for RTL-SDRs (`0bda:2838`, `0bda:2832`) and xHCI root hubs (`1d6b:0002`, `1d6b:0003`) via udev rules.

## Transmitting (JS8Call)

Transmit is **off** by default (`JS8_TX_ENABLED=false`). Enable it only when you hold a valid amateur radio license. `js8-bridge` enforces three checks on every API/MQTT transmit request:

1. `JS8_TX_ENABLED=true`.
2. `JS8_TX_ALLOW_TO`: destination allowlist (for example `@MYNET`).
3. `JS8_TX_RANGES`: current JS8Call RF dial frequency must fall inside the configured band plan (defaults to the US Technician 10 m data segment, 28.000-28.300 MHz).

## Satellite pass priorities

`iss-sstv` records one pass at a time in priority order:

| Priority | Satellite | Downlink | Output |
|---|---|---|---|
| 1 | ISS (when SSTV is armed) | 437.550 MHz FM (`SSTV_FREQ_HZ`) | Robot 36 / PD PNGs decoded in Go |
| 2 | Meteor-M2 3, Meteor-M2 4 | 137.100 / 137.900 MHz LRPT | Raw IQ decoded via [SatDump](https://github.com/SatDump/SatDump) into MSU-MR imagery |
| 3 | ISS (SSTV disarmed) | 145.825 MHz APRS | FM audio recording |
| 4 | SO-50, PO-101, AO-91 | FM repeater downlinks | FM audio recording |

Overlapping passes go to the higher priority, then higher max elevation. NOAA 15/18/19 are omitted (decommissioned in 2025).

## MQTT topic tree

```
spectranode/<svc>/status            online|offline (retained, last-will)
spectranode/node/<name>/health      temp, throttling, wifi, load, mem, disk, SDRs (retained)
spectranode/node/<name>/gps         lat/lon/alt, sats, moving (retained)
spectranode/sdr/<id>/state|lease    active duty, frequency, lease owner (retained)
spectranode/scanner/state           scanner workers, channels, guard windows (retained)
spectranode/sensors/<cat>/<key>     decoded rtl_433 / rtlamr sensor state (retained)
spectranode/lora/text               Meshtastic text messages bridged into the codex

spectranode/iss/position            az/el/range + sub-satellite point, every 5 s
spectranode/iss/pass/next | passes  predictions (retained)
spectranode/iss/sstv/state|image    recorder state and decoded SSTV images
spectranode/iss/schedule|recording  chosen/skipped passes and recordings
spectranode/iss/product             Meteor-M2 LRPT imagery

spectranode/hf/state | cmd/freq     HF SDR dial, mode, listeners
spectranode/js8/link | station      JS8Call connection, callsign/grid/dial
spectranode/js8/rx/directed|spot|activity
spectranode/js8/tx | tx/result      gated transmit requests and results
```

## Build guide & development

`docs/` contains a static build guide (parts list, wiring, setup, and acceptance checklist) served by the console at `/guide/` or directly via `docs/index.html`.

```sh
go build ./...
go vet ./...
go test ./...
```

## License

AGPL-3.0. See [LICENSE](LICENSE).

## Credits

- Aircraft icons (`cmd/console/web/aircraftSvgs.js`) and offline aircraft metadata come from `tar1090` and `tar1090-db` (GPL-3.0, wiedehopf and contributors), including icons by pimlie, alkissack, and Peter Lowden (CC BY 4.0). `docker/Dockerfile` copies metadata from the pinned `ultrafeeder` image with `tar1090`'s license alongside it.
- 3D globe aircraft and satellite models (`cmd/console/web/globe.js`) are generated in code with no third-party 3D model files bundled.
- WeatherStar 4000 styling and condition icons (`cmd/console/web/ot8`) build on WeatherStar 4000+ by Matt Walsh (`netbymatt/ws4kp`, MIT), forked from Mike Battaglia's original `ws4kp`, with Star4000 fonts by Nick Smith and condition/moon icons by Charles Abel, Nick Smith (TWCClassics), and Malek Masoud. WeatherSTAR 4000 belongs to The Weather Channel; this is a tribute and uses none of its logos.
- Vendored fonts (`cmd/console/web/vendor/fonts`): Big Shoulders Display, JetBrains Mono, Atkinson Hyperlegible, W95FA, VT323, IBM Plex Mono, Share Tech Mono, Inter, Orbitron, Space Grotesk, Quicksand, Courier Prime, and Chakra Petch, all under SIL Open Font License 1.1 with their license texts included.
