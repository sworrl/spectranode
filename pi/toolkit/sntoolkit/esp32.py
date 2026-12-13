"""Reads the JSON lines the ESP32 bridge sketch (pi/esp32) prints.

One object per line, a "t" field says what it is:
  {"t":"hello","fw":"sn-esp32-bridge 1","chip":"ESP32-D0WD-V3","mac":"..."}
  {"t":"hb","up_ms":123456,"heap":234567}
  {"t":"wifi","n":14,"aps":[{"ssid":"..","bssid":"..","rssi":-61,"ch":6,"enc":"wpa2"}, ...]}
  {"t":"dht","raw":"028c015fee"}        AM2302 frame read by the ESP32
Anything else is kept as-is under its "t".
"""

import json
import os
import termios
import threading
import time

from . import dht

BAUDS = {9600: termios.B9600, 19200: termios.B19200, 38400: termios.B38400, 57600: termios.B57600,
         115200: termios.B115200, 230400: termios.B230400}
for _b in (460800, 500000, 921600, 1000000):
    if hasattr(termios, f"B{_b}"):
        BAUDS[_b] = getattr(termios, f"B{_b}")


def open_serial(port, baud):
    fd = os.open(port, os.O_RDWR | os.O_NOCTTY)
    a = termios.tcgetattr(fd)
    a[0] = 0                                   # iflag: raw
    a[1] = 0                                   # oflag
    a[2] = termios.CS8 | termios.CREAD | termios.CLOCAL
    a[3] = 0                                   # lflag: no echo, no canonical
    a[4] = a[5] = BAUDS[baud]
    a[6][termios.VMIN], a[6][termios.VTIME] = 1, 0
    termios.tcsetattr(fd, termios.TCSANOW, a)
    return fd


def parse_line(line):
    """Returns (type, dict) or None for noise (boot ROM text, partial lines)."""
    line = line.strip()
    if not line.startswith("{"):
        return None
    try:
        o = json.loads(line)
    except ValueError:
        return None
    if not isinstance(o, dict) or "t" not in o:
        return None
    t = str(o.pop("t"))
    if t == "dht":
        try:
            temp, rh = dht.decode_frame(bytes.fromhex(o.get("raw", "")))
            o = {"temp_c": temp, "humidity_pct": rh, "raw": o.get("raw")}
        except ValueError as e:
            o = {"error": str(e), "raw": o.get("raw")}
    return t, o


class ESP32(threading.Thread):
    def __init__(self, port, baud, log=print):
        super().__init__(daemon=True, name="esp32")
        self.port, self.baud, self.log = port, baud, log
        self.lock = threading.Lock()
        self.data = {}      # type -> (dict, unix time)
        self.lines = 0
        self.open = False

    def run(self):
        while True:
            try:
                fd = open_serial(self.port, self.baud)
            except (OSError, KeyError) as e:
                self.open = False
                self.log(f"esp32: {self.port}: {e}; retrying in 10 s")
                time.sleep(10)
                continue
            self.open = True
            self.log(f"esp32: reading {self.port} at {self.baud}")
            buf = b""
            try:
                while True:
                    chunk = os.read(fd, 4096)
                    if not chunk:
                        break
                    buf += chunk
                    while b"\n" in buf:
                        line, buf = buf.split(b"\n", 1)
                        r = parse_line(line.decode("utf-8", "replace"))
                        if r:
                            with self.lock:
                                self.data[r[0]] = (r[1], time.time())
                                self.lines += 1
                    if len(buf) > 65536:
                        buf = b""
            except OSError as e:
                self.log(f"esp32: read error {e}")
            finally:
                os.close(fd)
                self.open = False
            time.sleep(2)

    def snapshot(self):
        with self.lock:
            now = time.time()
            return {t: dict(v, age_s=round(now - at, 1)) for t, (v, at) in self.data.items()}
