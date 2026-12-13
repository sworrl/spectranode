# SpectraNode LoRa node (Heltec WiFi LoRa 32 V3)

Firmware for the Heltec V3 (ESP32-S3, SX1262, 0.96" OLED). Licence:
GPL-3.0-or-later, because its Meshtastic relaying is ported from the
[Meshtastic firmware](https://github.com/meshtastic/firmware) (v2.8.1, GPL-3.0). The
SX1262 is a packet radio, not an SDR: it cannot hand raw samples to rtl_tcp,
readsb or the scanner. It adds what the RTL dongles do poorly: LoRa decoding
and a cheap, always-on look at the 900 MHz ISM band.

| Mode | What it does | OLED |
|---|---|---|
| SWEEP | RSSI stepped across a band (default 902–928 MHz, 200 kHz steps, ~0.7 s a sweep) | spectrum, peak hold, strongest frequency, sweep time |
| LORA | Meshtastic LongFast (US 906.875 MHz, SF11, BW 250 kHz, sync 0x2B): every packet with RSSI, SNR and the plain header | packet count, CRC errors, last sender → destination, RSSI/SNR, hops, age |
| METER | live RSSI on one frequency (for a directional antenna) | big dBm number, bar with max marker, 12.8 s history |
| MESH | all nine Meshtastic presets at their US default slots, found by CAD; each packet heard keeps the radio on that preset 15 s longer (90 s cap, then a 3 s scan); relays packets (below) | per-preset packet counts, last sender, relayed / cancelled, node id |
| PROBE | CAD over SF7–12 × BW 125/250/500 at one frequency | hit matrix |

## Helping the mesh: relaying

In MESH mode the node rebroadcasts what it hears, exactly as a Meshtastic
CLIENT with the default rebroadcast mode does (ported from `FloodingRouter`,
`NextHopRouter::perhapsRebroadcast`, `RadioInterface::getTxDelayMsecWeighted`):
packets not to or from us, with hops left and no other next hop, are resent
with the hop limit lowered by one and our relay byte set, after a delay that
grows with the SNR it was heard at (so farther nodes go first), and only if
CAD finds the channel clear. Hearing someone else relay it first cancels
ours; a copy with more hops left replaces the queued one. The payload stays
encrypted. Our node id is the last four bytes of the MAC, as Meshtastic does.
`relay off` stops it (saved across reboots). Transmit power is 20 dBm; 902–928
MHz LoRa is licence-free under FCC Part 15.

The PRG button cycles the modes. The header line shows the mode, frequency,
`HOST` while a computer is talking to it, and uptime.

Frequency range: the SX1262 tunes 150–960 MHz, but this board's antenna match
and filter are for 863–928 MHz; away from that band it hears much less.

## Serial protocol (USB, 115200 baud)

JSON lines out: `hello`, `mode`, `status`, `sweep` (`start`, `step`, `rssi[]`),
`lora` (`freq`, `rssi`, `snr`, `len`, `hex`, `mesh{to,from,id,hop_limit,hop_start,want_ack,channel}`),
`lora_crc`, `meter` (`rssi`, `min`, `max`), `pong`, `error`.

Commands in, one per line:

    mode sweep|lora|meter
    sweep <start MHz> <stop MHz> <step MHz>
    meter <freq MHz> [rx bandwidth kHz]
    lora <freq MHz> [bw kHz] [sf] [cr] [sync hex]
    relay on|off
    wifi <ssid>|<password>     (saved, for OTA)
    ota <http url of a .bin>   (Wi-Fi update; the old image stays if it fails)
    ping
    status

## Fast updates (OTA)

The bridge (`cmd/loranode`) serves firmware from `FIRMWARE_DIR`. Copy
`.pio/build/heltec_v3/firmware.bin` there as `heltec-v3.bin`, then
`POST /api/lora/ota {}` (or the console's Radios card): the board joins Wi-Fi,
downloads it (progress on the OLED), and reboots into it. The ESP32 keeps two
app slots, so a failed download leaves the running firmware in place.

## Build and flash

    ~/.platformio/penv/bin/pio run -t upload --upload-port /dev/cu.usbserial-0001

The upload runs at 230400 baud; faster rates were unreliable on this board's
CP2102. To put BeaconFix back, write the full backup taken before the first
flash:

    python3 ~/.platformio/packages/tool-esptoolpy/esptool.py --port /dev/cu.usbserial-0001 --baud 230400 \
      write_flash 0 ~/Documents/heltec-backups/heltec-v3-beaconfix.bin
