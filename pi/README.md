# SpectraNode Pi toolkit

A Raspberry Pi image (and the same software as an installer for an existing
Pi OS) that turns a Pi into a multi-sensor SpectraNode node: MPU-6500/9250/9255
motion + compass, AM2302 temperature/humidity, a small I2C OLED, the Pi
camera, and Pi health, all published to the hub's MQTT like any other node.
It also does the "Zeros with no SD card" trick: a 3B+ controller boots Pi
Zeros over USB.

Everything is configured from one file on the SD card, `spectranode.toml`.

## The two images

Built from Raspberry Pi OS Lite, Bookworm, 32-bit (armhf), release
2026-10-06, so the same card runs on a Zero, Zero W and the 3B+.

| | min | full |
|---|---|---|
| Pi OS Lite (no desktop) | yes | yes |
| toolkit daemon, spectranode-config, MQTT client | yes | yes |
| camera snapshots + MJPEG stream (rpicam-apps-lite) | yes | yes |
| controller role: rpiboot, NFS server, sn-zero | | yes |
| rtl-sdr, gpsd, uhubctl, esptool, mosquitto-clients, picocom, tmux, iperf3, socat | | yes |
| pointer client with BNO055 support (luma.oled, gpiozero, Blinka venv) | | yes |

Use `min` on a Zero that only reads sensors. Use `full` on the 3B+ controller.
It is fine on anything.

The images get built on the hub VM, see [Building the images](#building-the-images).

## Flash and set up

1. Flash the `.img.xz` with Raspberry Pi Imager ("Use custom") or
   `xzcat spectranode-pi-full-*.img.xz | sudo dd of=/dev/sdX bs=4M conv=fsync`.
   Skip Imager's "OS customisation"; the toml does that job. (If you use it
   anyway, both get applied and the toml wins where they overlap.)
2. Pull the card and put it back. The small FAT partition (`bootfs`) shows up
   on the PC. Open `spectranode.toml` in a text editor.
3. Set at least:
   - `[node] name` and `role`
   - `[user] name` and `password` (or `password_hash` from `openssl passwd -6`),
     plus `ssh_keys` if you use keys
   - one `[[network.wifi]]` block per network, and `country`
   - `[mqtt] url` (default is the hub, `tcp://192.0.2.10:1883`)
4. Boot. The first boot takes 2 to 3 minutes and reboots twice: once for Pi OS's
   own first boot, once because spectranode-config added the I2C/AM2302
   overlays to config.txt. Then `ssh sn@<name>.local`.
5. `spectranode-status.txt` on the boot partition shows what got applied (or
   the error, if the toml has a mistake).

The plain-text password is hashed and blanked out of the file after it is
applied. The MQTT password stays (the daemon needs it).

Change anything later: edit `/boot/firmware/spectranode.toml` (or the card
on a PC) and reboot, or run `sudo spectranode-config`. Only changes are
applied; it reboots by itself only when config.txt or cmdline.txt changed.

Useful on the Pi:

    sudo spectranode-toolkit --detect      what is attached
    sudo spectranode-toolkit --once        one sensors payload as JSON
    journalctl -u spectranode-toolkit -f
    sudo spectranode-config --check        validate the toml
    sudo spectranode-config --dry-run --force

Web page: `http://<pi>:8081/` (status), `/sensors.json`, `/snapshot.jpg`,
`/stream.mjpg`. The stream only runs while someone is watching.

## Installing on an existing Pi OS

Bookworm (Lite or desktop, 32 or 64-bit). Copy the repo over, then:

    sudo deploy/pi/install.sh --flavor min     # or --flavor full

It installs from apt, puts the toolkit in `/opt/spectranode/pi`, adds the
services and a `spectranode.toml` template to `/boot/firmware` if there is not
one, and applies it.

## Roles

| role | what runs |
|---|---|
| toolkit | sensors, OLED, camera, Pi health to MQTT |
| pointer | the antenna pointer client (`pointer/README.md`) owns the OLED; the toolkit runs headless next to it |
| zero-node | a Zero booted over USB by a controller; `sn-zero` sets this up |
| usb-gadget | a Zero with its own card that appears as a USB network adapter: plug its DATA port into a laptop or the 3B+ and it hands out an address from `network.usb_gadget_address` (default 10.55.0.1/24, ssh to 10.55.0.1) |
| controller | the 3B+: USB-boots Zeros that have no SD card (full image) |

## What gets published

Same tree as `cmd/node-agent`, under `spectranode/node/<name>/`:

| topic | retained | payload |
|---|---|---|
| `status` | yes | `online` / `offline` (MQTT last will) |
| `health` | yes | the node-agent health shape (`temp_c`, `throttled{}`, `load`, `mem_*`, `disk_*`, `uptime_s`, `wifi[]`, `sdrs[]`) plus `model`, `role`, `toolkit_version` and `sensors` (what is attached) |
| `sensors` | yes | readings, below |

```json
{"time":"2026-10-24T18:02:11.204511Z","node":"sn-toolkit","role":"toolkit","version":"1.0.0",
 "attached":{"imu":"mpu9250 (direct)","env":"am2302 gpio4","oled":"ssd1306 0x3c","camera":"ov5647"},
 "imu":{"chip":"mpu9250","driver":"direct","accel_g":[0.012,-0.004,0.998],"accel_total_g":0.9981,
        "gyro_dps":[0.31,-0.12,0.05],"temp_c":31.4,"pitch_deg":0.7,"roll_deg":-0.2,
        "mag_ut":[18.2,-3.1,-41.9],"mag_calibrated":true,"heading_deg":92.4,"heading_ref":"magnetic"},
 "env":{"sensor":"am2302","gpio":4,"temp_c":22.8,"humidity_pct":41.3,"read_at":"2026-10-24T18:02:09Z","age_s":2.1,"reads":120,"errors":3},
 "camera":{"model":"ov5647","snapshot_url":"http://192.168.1.50:8081/snapshot.jpg","stream_url":"http://192.168.1.50:8081/stream.mjpg"}}
```

(The values above show the shape only; they are not a capture.) A sensor that
stops answering drops its values and reports `error` instead. Nothing gets
filled in.

**Console:** the node card and node detail page work as they are (status +
health). The readings are not drawn yet. The console needs two changes, and I
made neither one here:
1. `cmd/console/web/app.js` `nodes()`: add `sensors` to the topic regex
   (`/^node\/([^/]+)\/(health|gps|status|sensors)$/`).
2. `cmd/console/web/detail.js` `node()`: add a `section('Sensors', ...)` that
   renders `n.sensors.payload` (imu, env, camera links). In the meantime the
   node detail page's "Raw report" shows `health.sensors` (what is attached).

## Sensors

### MPU-6500 / 9250 / 9255

The board can be any of the three; the code reads WHO_AM_I (0x75): 0x70 =
6500 (no magnetometer), 0x71 = 9250, 0x73 = 9255. The magnetometer (AK8963)
is found by its own ID register (WIA = 0x48) through the MPU's I2C bypass,
so a board labeled wrong still works.

Two ways to read it:
- **direct** (default): register reads over I2C. Works with the INT pin unwired.
- **kernel driver** (`inv-mpu6050`, via `dtoverlay=i2c-sensor,mpu9250,...`):
  only used when you wire INT and set `mpu_int_gpio`, because the overlay
  puts an edge interrupt with no pull on that GPIO (an unwired INT would
  float), and its default pin is GPIO 4, the AM2302's pin.

Heading needs the compass calibrated: after the first start, turn the board
slowly through every orientation (all six faces up, a few full turns).
Until every axis has swept 20 uT, `heading_deg` is left out and the OLED
says so. The calibration is saved in `/var/lib/spectranode/mag-cal.json`;
`spectranode-toolkit --reset-mag-cal` forgets it. Set `declination_deg` for
true north (about -8 in West Virginia; NOAA's calculator has yours).
Heading is for the board's +X axis (the arrow on most breakouts).

### AM2302 (DHT22)

The kernel's dht11 driver does the timing (it handles the DHT22/AM2302 too).
It needs 2 s between reads; failed reads (checksum, timeout) happen and are
counted and retried. Readings older than about 3 intervals are dropped.

### OLED

4-pin I2C 128x64, SSD1306 (most 0.96") or SH1106 (most 1.3"). There is no ID
register to tell them apart; `auto` guesses from the status byte. If the
picture is shifted 2 pixels with a noisy stripe on one edge, set
`oled = "sh1106"` (or `"ssd1306"`). Pages: network, environment, IMU, system,
camera.

## Wiring

Physical header pin numbers. All sensors on 3.3 V: the Pi's GPIO are NOT 5 V
tolerant, and a sensor on 5 V pulls its data line (and the I2C pull-ups) to 5 V.

### Sensors on the controller (3B+), or on any single Pi

| Signal | Pi pin | MPU breakout | OLED (4-pin) | AM2302 |
|---|---|---|---|---|
| 3.3 V | 1 | VCC | | VCC (red) |
| 3.3 V | 17 | | VCC | |
| GND | 9 | GND | | |
| GND | 14 | | GND | |
| GND | 20 | | | GND (black) |
| SDA (GPIO 2) | 3 | SDA | SDA | |
| SCL (GPIO 3) | 5 | SCL | SCL | |
| GPIO 4 | 7 | | | DATA (yellow), plus 10 kΩ from DATA to 3.3 V |
| GPIO 17 | 11 | INT (optional, then `mpu_int_gpio = 17`) | | |
| GND or leave | | AD0: GND or open = 0x68, 3.3 V = 0x69 | | |
| 3.3 V | | NCS: tie to 3.3 V if the board does not pull it up (it selects I2C) | | |

- The bare AM2302 needs the 10 kΩ pull-up. The 3-pin AM2302 modules usually
  have it on the board already; check for a resistor next to the pins.
- The MPU and the OLED share the I2C bus (0x68/0x69 and 0x3C/0x3D). Most
  breakouts have their own pull-ups; the Pi has 1.8 kΩ on pins 3 and 5 as well.
  Keep the I2C wires short (under 20 cm).
- Check with `sudo i2cdetect -y 1`: 68 (or UU if the kernel driver has it) and 3c.

### Camera (Zero W)

The Zero's camera connector is the narrow 22-pin one. A v1.3 (OV5647) or v2
(IMX219) module needs the 22-to-15-pin "Pi Zero camera cable". Lift the
connector's dark latch, slide the cable in with the metal contacts toward
the board, close the latch. Do the same at the camera end. `camera_auto_detect=1`
is already on in config.txt; check with `rpicam-hello --list-cameras`.

## More than one Pi, and one SD card

### Can they talk over the GPIO header if I solder them together?

Yes, but not by soldering all 40 pins straight through. Wired pin to pin,
every output on one Pi drives the same pin as the other Pi. Two outputs
fighting each other on one pin (one high, one low) is a short through both
SoCs. Some specifics:

- **UART:** TX of both Pis on one wire, RX of both on another. Neither hears
  the other (TX has to go to RX), and both drive the TX line.
- **3.3 V pins:** two regulators tied together. One back-feeds the other.
- **Pins 27/28 (ID_SD/ID_SC):** at power-up each Pi's firmware probes these
  for a HAT EEPROM. Two of them doing it at once on one wire.
- **GPIO 2/3 (I2C):** fine to share in principle, but only one Pi can be the
  bus master; Linux on two Pis would both try.

What works: pick the signals you need and wire just those.

- **Always:** GND to GND.
- **UART link, crossed:** Pi A pin 8 (TX, GPIO 14) to Pi B pin 10 (RX, GPIO 15),
  and Pi A pin 10 to Pi B pin 8. Up to 1 Mbaud is reliable on the PL011 UART.
  Set `[link] enabled = true` on both (swap `address`/`peer` on the second Pi):
  spectranode-config moves Bluetooth off the UART (`dtoverlay=disable-bt`),
  takes the serial console off it, and `sn-link` runs SLIP over it, so you
  get a plain IP link (ssh, MQTT) at about 1 Mbit/s. `dtoverlay=miniuart-bt`
  keeps Bluetooth on the mini UART instead, if you need Bluetooth.
- **5 V:** only if ONE supply feeds the stack, and then only one 5 V path. Do
  not also plug a supply into a Zero's PWR port, and do not join 5 V when the
  Zeros are powered over USB from the controller (below). Power fed in on the
  header pins skips the micro-USB input's protection.
- **Never join:** 3.3 V rails, pins 27/28, or any pin that is an output on
  both sides.

For Zeros next to a 3B+, USB is the better link in every way: one cable is
power + boot + 480 Mbit/s networking, and it needs no SD card. That is the
next section.

### Can I use one SD card for all of them?

Not by sharing the card; an SD card talks to one host. You can however run
the Zeros with NO card at all, booting from the controller over USB. That is
what `role = "controller"` and `sn-zero` do (the ClusterHAT approach):

1. The Zero (W or plain) has no SD card, so its boot ROM falls back to USB
   device boot and shows up on the 3B+ as a USB device (0a5c:2763).
2. `rpiboot` on the 3B+ sends it the bootloader and then the whole boot
   partition (kernel, dtb, initramfs) over USB, from a directory picked by the
   USB port the Zero is plugged into.
3. The initramfs starts the USB Ethernet gadget, and the Zero mounts its root
   filesystem over NFS from the 3B+ (`/srv/spectranode/zero/<name>`). The 3B+
   NATs it to the LAN, so it reaches MQTT and apt like any node.

Limits, plainly:
- Zeros cannot boot over GPIO, and have no network boot (no Ethernet). USB
  device boot is the only no-card option, and it works on the Zero, Zero W
  (and Zero 2 W).
- The cable has to go to the Zero's **DATA** micro-USB port (the one marked
  USB, nearer the middle of the board), not PWR. That one cable also powers it.
- Each Zero's root is a copy of the controller's (about 2 GB each on the 3B+'s card).
- If the 3B+ reboots, the Zeros lose their root filesystem and hang. Power-cycle
  them once the 3B+ is back (unplug/replug, or `sudo uhubctl -l 1-1 -a cycle`,
  which on the 3B+ cycles ALL its USB ports, SDR dongles included).

Set up (full image on the 3B+):

    # spectranode.toml on the 3B+: role = "controller", then reboot
    sudo sn-zero ports                 # plug in one Zero (no card); shows e.g. 1-1.3
    sudo sn-zero add zero1 --port 1-1.3
    sudo sn-zero add zerow --port 1-1.2
    sudo sn-zero list
    ssh sn@10.55.1.2                   # zero1; zerow is 10.55.2.2
    journalctl -u spectranode-usbboot -f

Each Zero gets its own `spectranode.toml` (role zero-node, MQTT copied from
the controller) in `/srv/spectranode/zero/<name>/boot/firmware/`, so it shows
up on the console as its own node. Its USB port path is fixed per physical
port, so keep each Zero on its port (or `sn-zero remove` and `add` again).

### A third Pi in the middle

Yes. The 3B+ has four USB ports, and each one can boot a Zero (ClusterHAT does
four). Two Zeros plus sensors fits the power budget; four Zeros leaves no room for
an SDR. The two Zero boards line up with the 3B+'s top mounting holes and
header, so they stack on M2.5 standoffs, header over header. Connect the
boards with USB only; do not put stacking headers between them.

Power budget (typical idle to busy; Raspberry Pi product briefs and common
measurements, not measured on this stack):

| board | current |
|---|---|
| 3B+ | 0.5 to 1.0 A |
| Zero / Zero W | 0.1 to 0.25 A each |
| Zero W camera streaming | +0.25 A |
| MPU + OLED + AM2302 | under 0.03 A |

The 3B+ USB ports share 1.2 A. Use the official 5.1 V 2.5 A supply as a minimum,
3 A with SDR dongles. `vcgencmd get_throttled` (and the console's Power row)
shows under-voltage.

### 3-board stack, pin by pin

3B+ at the bottom (SD card, sensors, controller), plain Zero in the middle, Zero W
with the camera on top. Both Zeros boot over USB.

| Connection | 3B+ | Zero (middle) | Zero W (top) |
|---|---|---|---|
| USB (power + boot + network) | USB-A port, e.g. 1-1.2 | DATA micro-USB | |
| USB (power + boot + network) | USB-A port, e.g. 1-1.3 | | DATA micro-USB |
| MPU, OLED, AM2302 | pins 1, 3, 5, 7, 9, 11, 14, 17, 20 (table above) | | |
| Camera | | | 22-pin CSI |
| GND | through the USB cables (no extra wire needed) | | |
| 5 V, 3.3 V, pins 27/28 | not connected between boards | | |
| All other GPIO | not connected | not connected | not connected |

Soldering instead of cables: each Zero has test pads under the board for its
DATA port: PP1 = 5 V, PP6 = GND, PP22 = D+, PP23 = D− (the pads the Zero4U hub
uses). Four short wires from those to a cut USB-A plug do the job. Check each
pad against the DATA port pins with a meter before soldering.

Optional GPIO UART link between the 3B+ and one Zero (only useful if that
Zero has its own SD card; the USB link already gives you a network): 3B+
pin 8 to Zero pin 10, 3B+ pin 10 to Zero pin 8, GND pin 6 to pin 6, `[link]`
on both. A Pi has one full UART on the header, so this is one link per Pi.

## ESP32 in the stack?

Not needed for these sensors. The kernel handles the AM2302 timing on the Pi,
and the Pi reads the MPU and OLED directly. Where an ESP32 does earn a spot:
- hard real-time jobs (pulse counting, PWM, a sensor with microsecond timing)
- its own Wi-Fi/BLE radio as a scanner while the Pi stays connected
- a LoRa/serial bridge (the Heltec V3 already is that)

If you add one, connect it with its own USB cable to the controller
(`/dev/ttyUSB0`). That cable is power + serial, needs no soldering, and leaves
the Pi's one UART free for `[link]`. On GPIO instead: ESP32 GPIO17 (TX2) to Pi pin 10,
ESP32 GPIO16 (RX2) to Pi pin 8, GND to GND. Both are 3.3 V, so no level
shifter. Flash `pi/esp32/sn_esp32_bridge/sn_esp32_bridge.ino` (Arduino IDE, board
"ESP32 Dev Module"; on the full image `esptool` is on the Pi too) and set
`[esp32] enabled = true`. It sends a Wi-Fi scan summary every 60 s and, if
you set `DHT_PIN`, raw AM2302 frames that the Pi checksums. They show up under
`esp32` in the sensors payload.

## Building the images

On the hub VM (Docker, privileged containers; nothing runs on the Mac):

    pi/image/make-images.sh /var/tmp/sn-pi

Steps (`pi/image/build.sh`): download Pi OS Lite armhf Bookworm 2026-10-06,
check its SHA256 against the official `.sha256` and the value pinned in
build.sh, unpack it sparse, grow the root partition, run
`deploy/pi/install.sh --flavor min --image` in a qemu-arm chroot, trim, xz.
Then the same again with `--flavor full` on top. `test-chroot.sh` and
`test-boot.sh` run on each. The apt packages are whatever the Pi OS mirror
has on the day; each image's `.packages.txt` lists the exact versions.

It needs about 4 GB free while it runs and deletes the work image at the end.

## What was tested, and what was not

Tested (no Pi hardware attached to the build VM):
- Unit tests (`pi/tests`, 34 tests) on the image's own Python 3.11 (armhf,
  qemu-user) and on Python 3.13: config parsing and errors, MPU/AK8963
  register decoding with datasheet values, tilt-compensated heading against
  rotated synthetic vectors, AM2302 frame decoding with the datasheet's
  examples, throttle bits, OLED page packing, and spectranode-config against a
  scratch root (Wi-Fi keyfiles, config.txt block, serial console on/off,
  password blanking, second run is a no-op).
- spectranode-config for real inside each built image (overlay, discarded):
  user rename through Pi OS's userconf, SHA-512 password, groups, SSH key,
  keyfiles, overlays present in /boot/firmware/overlays.
- Booting each image in qemu-system-arm (raspi2b model, the image's kernel7.img):
  Pi OS first boot, spectranode-config at boot, one reboot, then login over serial.

Not tested, needs the real hardware:
- MPU, AM2302, OLED and camera on a real bus/GPIO (and the dht11 and
  i2c-sensor overlays loading; QEMU skips the GPU firmware that applies config.txt).
- Wi-Fi joining (no Wi-Fi in QEMU), the AM2302 failure rate.
- The whole USB boot path: rpiboot, the per-port boot dirs, the dwc2/g_ether
  initramfs, NFS root, the NAT, `sn-zero` end to end.
- The SLIP link and the ESP32 sketch (compiled code paths only on paper; the
  Pi side parser is unit tested).
- The SSD1306/SH1106 auto guess.
