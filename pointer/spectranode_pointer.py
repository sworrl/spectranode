#!/usr/bin/env python3
"""SpectraNode antenna pointer: a Pi Zero W with a 128x64 I2C OLED that helps
aim a handheld directional antenna.

The station does the work (console /api/pointer/*); this shows it:

  SAT  where a satellite is (az/el, rates, Doppler, pass countdown)
  AIR  where an aircraft we receive is
  DF   live signal level on a held frequency, and with an orientation sensor a
       strength-vs-bearing sweep that goes to the console map as a bearing line

Optional hardware: BNO055 orientation sensor (I2C 0x28), three buttons
(MODE, PREV, NEXT to GND), an active buzzer. Everything works without them;
the sensor adds "which way to move" arrows and DF sweeps.

  python3 spectranode_pointer.py                 run on the Pi
  python3 spectranode_pointer.py --preview out   render frames to PNG (no hardware)
"""

import argparse
import hashlib
import json
import sys
import math
import os
import socket
import threading
import time
import urllib.error
import urllib.request

from PIL import Image, ImageDraw, ImageFont

VERSION = "1.1"
W, H = 128, 64

CONSOLE = os.environ.get("POINTER_CONSOLE", "http://spectranode.local:8090").rstrip("/")
OLED = os.environ.get("POINTER_OLED", "ssd1306")          # ssd1306 | sh1106 | none
OLED_ADDR = int(os.environ.get("POINTER_OLED_ADDR", "0x3C"), 16)
OLED_ROTATE = int(os.environ.get("POINTER_OLED_ROTATE", "0"))  # 0..3 (x90 deg)
SENSOR = os.environ.get("POINTER_SENSOR", "auto")         # auto | bno055 | none
PIN_MODE = int(os.environ.get("POINTER_PIN_MODE", "17"))
PIN_PREV = int(os.environ.get("POINTER_PIN_PREV", "27"))
PIN_NEXT = int(os.environ.get("POINTER_PIN_NEXT", "22"))
PIN_BUZZ = int(os.environ.get("POINTER_PIN_BUZZER", "0"))  # 0 = no buzzer
ON_TARGET_DEG = float(os.environ.get("POINTER_ON_TARGET_DEG", "5"))

MODES = ["sat", "air", "df"]
AUTO_UPDATE = os.environ.get("POINTER_AUTO_UPDATE", "1") != "0"


# ---------------------------------------------------------------- station

def http_json(method, path, body=None, timeout=3):
    data = None if body is None else json.dumps(body).encode()
    req = urllib.request.Request(CONSOLE + path, data=data, method=method,
                                 headers={"Content-Type": "application/json"})
    with urllib.request.urlopen(req, timeout=timeout) as r:
        return json.loads(r.read() or b"null")


def self_update():
    """OTA for the pointer: if the console has a different client, fetch it,
    check its hash, swap it in and exit; systemd restarts us on the new one."""
    try:
        info = http_json("GET", "/api/pointer/client", timeout=5)
        me = os.path.abspath(__file__)
        with open(me, "rb") as f:
            if hashlib.sha256(f.read()).hexdigest() == info["sha256"]:
                return False
        with urllib.request.urlopen(CONSOLE + "/" + info["url"], timeout=20) as r:
            body = r.read()
        if hashlib.sha256(body).hexdigest() != info["sha256"]:
            print("update: hash mismatch, keeping this version")
            return False
        compile(body, me, "exec")  # never install a script that doesn't parse
        tmp = me + ".new"
        with open(tmp, "wb") as f:
            f.write(body)
        os.replace(tmp, me)
        print(f"updated {VERSION} -> {info.get('version')}; restarting")
        return True
    except Exception as e:
        print("update check:", e)
        return False


class Station(threading.Thread):
    """Polls the aim at ~4 Hz and reports status once a second."""

    def __init__(self, sensor):
        super().__init__(daemon=True)
        self.sensor = sensor
        self.lock = threading.Lock()
        self.aim, self.aim_at, self.err = None, 0.0, "connecting"
        self.config = {"mode": "sat"}
        self.last_status = 0.0
        self.last_update = 0.0

    def run(self):
        while True:
            t0 = time.time()
            if AUTO_UPDATE and t0 - self.last_update > 3600:
                self.last_update = t0
                if self_update():
                    os._exit(0)  # systemd brings up the new version
            try:
                aim = http_json("GET", "/api/pointer/aim")
                with self.lock:
                    self.aim, self.aim_at, self.err = aim, time.time(), None
            except urllib.error.HTTPError as e:
                try:
                    msg = json.loads(e.read()).get("error", str(e))
                except Exception:
                    msg = str(e)
                with self.lock:
                    self.aim, self.err = None, msg
            except Exception as e:
                with self.lock:
                    self.err = "station unreachable"
            if t0 - self.last_status >= 1:
                self.last_status = t0
                self.post_status()
            time.sleep(max(0.05, 0.25 - (time.time() - t0)))

    def post_status(self):
        o = self.sensor.read()
        st = {"mode": self.config.get("mode"), "host": socket.gethostname(), "version": VERSION,
              "sensor": self.sensor.name}
        if o:
            st.update(heading=round(o[0], 1), pitch=round(o[1], 1), roll=round(o[2], 1), calib=self.sensor.calib())
        try:
            cfg = http_json("POST", "/api/pointer/status", st)
            with self.lock:
                self.config = cfg or self.config
        except Exception:
            pass

    def snapshot(self):
        with self.lock:
            return self.aim, self.aim_at, self.err, dict(self.config)

    def set_config(self, **kv):
        with self.lock:
            cfg = dict(self.config, **kv)
        try:
            cfg = http_json("PUT", "/api/pointer/config", cfg)
        except Exception:
            return
        with self.lock:
            self.config = cfg


# ---------------------------------------------------------------- hardware

class NoSensor:
    name = "none"

    def read(self):
        return None

    def calib(self):
        return ""


class BNO055:
    """Absolute orientation from the BNO055's own sensor fusion."""
    name = "bno055"

    def __init__(self):
        import board  # Adafruit Blinka
        import adafruit_bno055
        self.dev = adafruit_bno055.BNO055_I2C(board.I2C())
        self.decl, self.off = 0.0, 0.0

    def read(self):
        try:
            h, r, p = self.dev.euler  # heading, roll, pitch (degrees)
        except Exception:
            return None
        if h is None:
            return None
        # Magnetic heading → true heading the antenna boom points along.
        heading = (h + self.decl + self.off) % 360
        return heading, -p, r  # pitch up positive with the sensor mounted flat on the boom

    def calib(self):
        try:
            s, g, a, m = self.dev.calibration_status
            return f"S{s}G{g}A{a}M{m}"
        except Exception:
            return ""


def open_sensor():
    if SENSOR in ("auto", "bno055"):
        try:
            return BNO055()
        except Exception as e:
            if SENSOR == "bno055":
                print("BNO055:", e)
    return NoSensor()


def open_display():
    if OLED == "none":
        return None
    from luma.core.interface.serial import i2c
    from luma.oled.device import sh1106, ssd1306
    dev = {"ssd1306": ssd1306, "sh1106": sh1106}[OLED]
    return dev(i2c(port=1, address=OLED_ADDR), width=W, height=H, rotate=OLED_ROTATE)


class Buttons:
    def __init__(self, on_mode, on_prev, on_next, on_long_next):
        self.ok = False
        try:
            from gpiozero import Button
        except Exception:
            return
        try:
            self.b = [Button(PIN_MODE, bounce_time=0.05), Button(PIN_PREV, bounce_time=0.05),
                      Button(PIN_NEXT, bounce_time=0.05, hold_time=1.0)]
        except Exception as e:
            print("buttons:", e)
            return
        self.b[0].when_pressed = on_mode
        self.b[1].when_pressed = on_prev
        held = {"v": False}

        def held_next():
            held["v"] = True
            on_long_next()

        def released_next():
            if not held["v"]:
                on_next()
            held["v"] = False

        self.b[2].when_held = held_next
        self.b[2].when_released = released_next
        self.ok = True


class Beeper(threading.Thread):
    """An active buzzer that beeps faster as the antenna gets on target (or
    the signal gets stronger)."""

    def __init__(self):
        super().__init__(daemon=True)
        self.rate = 0.0  # beeps per second, 0 = quiet
        self.bz = None
        if PIN_BUZZ:
            try:
                from gpiozero import Buzzer
                self.bz = Buzzer(PIN_BUZZ)
            except Exception as e:
                print("buzzer:", e)

    def run(self):
        while True:
            if not self.bz or self.rate <= 0:
                time.sleep(0.1)
                continue
            if self.rate >= 20:
                self.bz.on()
                time.sleep(0.1)
                continue
            self.bz.on()
            time.sleep(0.03)
            self.bz.off()
            time.sleep(max(0.02, 1 / self.rate - 0.03))


# ---------------------------------------------------------------- drawing

def font(size, bold=False):
    names = ["DejaVuSansMono-Bold.ttf" if bold else "DejaVuSansMono.ttf"]
    for d in ("/usr/share/fonts/truetype/dejavu", "/usr/share/fonts/TTF", "/Library/Fonts", "/System/Library/Fonts"):
        for n in names:
            p = os.path.join(d, n)
            if os.path.exists(p):
                return ImageFont.truetype(p, size)
    return ImageFont.load_default()


F_SMALL, F_MED, F_BIG = font(10), font(13, True), font(22, True)


def wrap180(d):
    return (d + 540) % 360 - 180


def countdown(sec):
    sec = int(sec)
    if sec < 0:
        return "now"
    if sec >= 3600:
        return f"{sec // 3600}h{(sec % 3600) // 60:02d}"
    return f"{sec // 60}:{sec % 60:02d}"


def cardinal(az):
    return ["N", "NE", "E", "SE", "S", "SW", "W", "NW"][int((az % 360) / 45 + 0.5) % 8]


def parse_time(s):
    try:
        from datetime import datetime
        return datetime.fromisoformat(s.replace("Z", "+00:00")).timestamp()
    except Exception:
        return None


def guide(d, x0, y0, size, daz, del_):
    """A bullseye: the cross is the target, the dot is where the antenna points."""
    c = size // 2
    cx, cy = x0 + c, y0 + c
    d.ellipse([x0, y0, x0 + size - 1, y0 + size - 1], outline=1)
    d.ellipse([cx - c // 2, cy - c // 2, cx + c // 2, cy + c // 2], outline=1)
    d.line([cx - 3, cy, cx + 3, cy], fill=1)
    d.line([cx, cy - 3, cx, cy + 3], fill=1)
    scale = c / 45.0  # the outer ring is 45 deg off
    px = max(-c, min(c, -daz * scale))
    py = max(-c, min(c, del_ * scale))
    d.ellipse([cx + px - 2, cy + py - 2, cx + px + 2, cy + py + 2], fill=1)


def draw_point(d, aim, orient, title, sub):
    """Shared SAT/AIR layout: target numbers left, guide right."""
    az, el = aim["az_deg"], aim["el_deg"]
    d.text((0, 0), title[:21], font=F_MED, fill=1)
    d.text((0, 16), f"{az:5.1f}", font=F_BIG, fill=1)
    d.text((0, 39), f"el {el:5.1f}", font=F_MED, fill=1)
    d.text((0, 52), sub[:21], font=F_SMALL, fill=1)
    if orient:
        daz = wrap180(az - orient[0])
        del_ = el - orient[1]
        guide(d, 84, 14, 40, daz, del_)
        on = abs(daz) < ON_TARGET_DEG and abs(del_) < ON_TARGET_DEG
        d.text((80, 52), "ON TGT" if on else f"{abs(daz):3.0f}/{abs(del_):2.0f}", font=F_SMALL, fill=1)
        return on, math.hypot(daz, del_)
    d.text((90, 18), cardinal(az), font=F_MED, fill=1)
    d.text((86, 34), "no", font=F_SMALL, fill=1)
    d.text((80, 44), "sensor", font=F_SMALL, fill=1)
    return False, None


class Sweep:
    """Strength vs bearing while the user turns the antenna (DF)."""

    def __init__(self):
        self.on, self.samples, self.bins = False, [], {}

    def add(self, heading, pitch, snr):
        self.samples.append({"bearing": round(heading, 1), "pitch": round(pitch, 1), "snr": snr})
        b = int(heading // 10) % 36
        self.bins[b] = max(self.bins.get(b, -99), snr)

    def best(self):
        if not self.bins:
            return None
        b = max(self.bins, key=self.bins.get)
        return b * 10 + 5, self.bins[b]

    def polar(self, d, cx, cy, r):
        d.ellipse([cx - r, cy - r, cx + r, cy + r], outline=1)
        if not self.bins:
            return
        lo = min(self.bins.values())
        hi = max(self.bins.values())
        span = max(1.0, hi - lo)
        for b, v in self.bins.items():
            a = math.radians(b * 10 + 5)
            rr = r * (0.15 + 0.85 * (v - lo) / span)
            d.line([cx, cy, cx + rr * math.sin(a), cy - rr * math.cos(a)], fill=1)


def draw_df(d, aim, orient, sweep):
    f = aim.get("freq_hz", 0) / 1e6
    d.text((0, 0), f"{f:.4f} {aim.get('mode', '')}"[:21], font=F_MED, fill=1)
    if "snr_db" not in aim:
        d.text((0, 20), "tuning...", font=F_MED, fill=1)
        d.text((0, 38), (aim.get("waiting") or "")[:21], font=F_SMALL, fill=1)
        d.text((0, 50), (aim.get("waiting") or "")[21:42], font=F_SMALL, fill=1)
        return None
    snr, peak = aim["snr_db"], aim.get("peak_db", aim["snr_db"])
    right = 80 if (orient and sweep.on) else W
    d.text((0, 15), f"{snr:4.1f}", font=F_BIG, fill=1)
    d.text((58, 24), "dB", font=F_SMALL, fill=1)
    # level bar, 0..40 dB, with the peak marked
    bw = right - 2
    d.rectangle([0, 40, bw, 47], outline=1)
    d.rectangle([0, 40, int(bw * max(0, min(1, snr / 40))), 47], fill=1)
    px = int(bw * max(0, min(1, peak / 40)))
    d.line([px, 38, px, 49], fill=1)
    name = (aim.get("name") or "")[:12]
    if orient:
        bst = sweep.best()
        tail = f"best {bst[0]:3.0f}" if (sweep.on and bst) else f"hdg {orient[0]:3.0f}"
        d.text((0, 52), f"{tail} {'SWP' if sweep.on else name}"[:21], font=F_SMALL, fill=1)
        if sweep.on:
            sweep.polar(d, 104, 32, 22)
    else:
        d.text((0, 52), f"pk {peak:4.1f} {name}"[:21], font=F_SMALL, fill=1)
    return snr


def frame(aim, err, cfg, orient, sweep, now):
    img = Image.new("1", (W, H))
    d = ImageDraw.Draw(img)
    mode = cfg.get("mode", "sat")
    beep = 0.0
    if err or not aim:
        d.text((0, 0), f"SpectraNode {mode.upper()}", font=F_MED, fill=1)
        msg = err or "waiting"
        for i in range(3):
            d.text((0, 18 + i * 12), msg[i * 21:(i + 1) * 21], font=F_SMALL, fill=1)
        return img, beep
    kind = aim.get("kind", mode)
    if kind == "df":
        snr = draw_df(d, aim, orient, sweep)
        if snr is not None:
            beep = max(0.0, min(20.0, snr / 2))
        return img, beep
    if kind == "sat":
        p = aim.get("pass") or {}
        aos, los = parse_time(p.get("aos", "")), parse_time(p.get("los", ""))
        when = ""
        if aim["el_deg"] > 0 and los:
            when = "LOS " + countdown(los - now)
        elif aos:
            when = "AOS " + countdown(aos - now)
        title = f"{aim.get('name', '?')[:9]} {when}"
        dl = (aim.get("downlinks") or [{}])[0]
        if dl.get("now_hz"):
            sub = f"{dl['now_hz'] / 1e6:.4f} {dl.get('mode', '')}"
        else:
            sub = f"max el {p.get('max_el_deg', 0):.0f}" if p else ""
        on, err_deg = draw_point(d, aim, orient, title, sub)
    else:
        title = aim.get("flight") or aim.get("r") or aim.get("hex", "?")
        sub = f"{aim.get('range_km', 0):.0f}km {aim.get('alt_ft', 0):.0f}ft {aim.get('t') or ''}"
        on, err_deg = draw_point(d, aim, orient, title, sub)
    if err_deg is not None and aim.get("el_deg", -1) > -2:
        beep = 20.0 if on else max(0.0, 8 - err_deg / 6)
    return img, beep


def extrapolate(aim, aim_at, now):
    """Move the target along its rates between polls for a smooth display."""
    if not aim or "az_rate" not in aim:
        return aim
    dt = min(2.0, now - aim_at)
    a = dict(aim)
    a["az_deg"] = (aim["az_deg"] + aim.get("az_rate", 0) * dt) % 360
    a["el_deg"] = aim["el_deg"] + aim.get("el_rate", 0) * dt
    return a


# ---------------------------------------------------------------- main

def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--preview", help="render frames to PNG files with this prefix (no hardware)")
    ap.add_argument("--frames", type=int, default=3)
    args = ap.parse_args()

    global AUTO_UPDATE
    if args.preview:
        AUTO_UPDATE = False  # a preview never replaces itself
    sensor = NoSensor() if args.preview else open_sensor()
    st = Station(sensor)
    st.start()
    sweep = Sweep()

    if args.preview:
        time.sleep(1.5)
        for i in range(args.frames):
            aim, aim_at, err, cfg = st.snapshot()
            img, _ = frame(extrapolate(aim, aim_at, time.time()), err, cfg, None, sweep, time.time())
            img.convert("L").resize((W * 4, H * 4), Image.NEAREST).save(f"{args.preview}-{i}.png")
            time.sleep(1)
        return

    disp = open_display()
    beeper = Beeper()
    beeper.start()

    def set_mode(step):
        cfg = st.snapshot()[3]
        m = cfg.get("mode", "sat")
        st.set_config(mode=MODES[(MODES.index(m) + step) % len(MODES)] if m in MODES else "sat")

    def cycle_target(step):
        cfg = st.snapshot()[3]
        if cfg.get("mode") == "sat":
            try:
                passes = http_json("GET", "/api/passes?hours=24")
                ids = []
                for p in passes:
                    if p["norad"] not in ids:
                        ids.append(p["norad"])
                ids = [0] + ids  # 0 = automatic
                cur = cfg.get("norad", 0)
                i = ids.index(cur) if cur in ids else 0
                st.set_config(norad=ids[(i + step) % len(ids)])
            except Exception:
                pass
        elif cfg.get("mode") == "air":
            try:
                aj = http_json("GET", "/api/aircraft")
                hexes = [""] + [a["hex"] for a in aj.get("aircraft", []) if "lat" in a]
                cur = cfg.get("hex", "")
                i = hexes.index(cur) if cur in hexes else 0
                st.set_config(hex=hexes[(i + step) % len(hexes)])
            except Exception:
                pass

    def toggle_sweep():
        if st.snapshot()[3].get("mode") != "df" or isinstance(sensor, NoSensor):
            return
        if not sweep.on:
            sweep.__init__()
            sweep.on = True
            return
        sweep.on = False
        aim = st.snapshot()[0] or {}
        if sweep.samples:
            try:
                http_json("POST", "/api/df/sweeps", {"freq_hz": aim.get("freq_hz"), "name": aim.get("name"),
                                                     "samples": sweep.samples}, timeout=5)
            except Exception as e:
                print("sweep upload:", e)

    Buttons(lambda: set_mode(1), lambda: cycle_target(-1), lambda: cycle_target(1), toggle_sweep)

    last_sample = 0.0
    while True:
        now = time.time()
        aim, aim_at, err, cfg = st.snapshot()
        if isinstance(sensor, BNO055):
            sensor.decl, sensor.off = float(cfg.get("declination", 0)), float(cfg.get("heading_off", 0))
        orient = sensor.read()
        if sweep.on and orient and aim and "snr_db" in aim and aim_at > last_sample:
            sweep.add(orient[0], orient[1], aim["snr_db"])
            last_sample = aim_at
        img, beep = frame(extrapolate(aim, aim_at, now), err, cfg, orient, sweep, now)
        beeper.rate = beep
        if disp:
            disp.display(img)
        time.sleep(0.1)


if __name__ == "__main__":
    main()
