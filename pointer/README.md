# SpectraNode antenna pointer

A Pi Zero W with a small OLED that helps you aim a handheld directional
antenna (a 2 m / 70 cm Yagi or a tape-measure Yagi). The station works out
where to point; the pointer shows it and, with an orientation sensor, tells
you which way to move.

| Mode | Shows | With the sensor |
|---|---|---|
| **SAT** | satellite az/el, pass countdown, Doppler-corrected downlink | bullseye + "ON TGT", buzzer speeds up as you close in |
| **AIR** | an aircraft we receive: az/el, range, altitude, type | same |
| **DF**  | live signal level (dB over the noise floor) and peak on a held frequency | sweep: turn the antenna slowly, the strength-vs-bearing plot builds, the best bearing goes to the console map |

The console (Pointer panel) sets the mode and target; the buttons do too.

## Parts

| Part | Notes |
|---|---|
| Raspberry Pi Zero W or Zero 2 W | Raspberry Pi OS Lite (64-bit on the 2 W) |
| 128x64 I2C OLED, 4 pins (VCC GND SCL SDA) | 0.96" boards are SSD1306; most 1.3" boards are SH1106 (`--oled sh1106`) |
| BNO055 9-DoF orientation board (optional) | absolute heading + tilt with on-chip fusion; mount it flat on the boom, arrow pointing along the boom |
| 3 momentary buttons (optional) | MODE, PREV, NEXT to GND |
| Active 3.3 V buzzer (optional) | |
| USB power bank | |

## Wiring (Pi header, physical pin numbers)

| Signal | Pi pin | OLED | BNO055 | Buttons / buzzer |
|---|---|---|---|---|
| 3.3 V | 1 | VCC | VIN | |
| GND | 6, 9, 14 | GND | GND | each button's other leg, buzzer − |
| SDA (GPIO 2) | 3 | SDA | SDA | |
| SCL (GPIO 3) | 5 | SCL | SCL | |
| GPIO 17 | 11 | | | MODE |
| GPIO 27 | 13 | | | PREV |
| GPIO 22 | 15 | | | NEXT (hold 1 s: start/stop a DF sweep) |
| GPIO 18 | 12 | | | buzzer + (`--buzzer 18`) |

OLED and BNO055 share the I2C bus (addresses 0x3C and 0x28).

## Install

On the Pi, with this repo copied over:

    sudo deploy/pointer/install.sh --console http://<hub-ip>:8090 [--oled sh1106] [--buzzer 18]

Then `journalctl -u spectranode-pointer -f`. Settings live in
`/etc/spectranode/pointer.env`.

## Calibrating the heading

The BNO055 gives magnetic heading. Set the local magnetic declination in the
console's Pointer panel (degrees east; about −9 in West Virginia, look yours
up on NOAA's calculator). If the sensor isn't mounted exactly along the boom,
point the antenna at something whose bearing you know (a satellite at its
peak signal, a known transmitter) and set the heading offset until the
pointer agrees. Wave the antenna in a figure eight now and then; the
calibration state (`S G A M`, 3 = fully calibrated) is shown in the console.

## Preview without hardware

    POINTER_CONSOLE=http://<hub-ip>:8090 python3 spectranode_pointer.py --preview shot

renders what the OLED would show, from the live station, to `shot-0.png`...
