"""AM2302 (DHT22) temperature / humidity.

On the Pi the kernel does the bit timing (dtoverlay=dht11,gpiopin=N; the
dht11 driver handles DHT22/AM2302 too, it tells them apart by the humidity
high byte, see drivers/iio/humidity/dht11.c). We read
/sys/bus/iio/devices/iio:deviceN/in_temp_input (milli degC) and
in_humidityrelative_input (milli %RH).

The sensor needs at least 2 s between reads (Aosong AM2302 datasheet,
"collecting period"); the driver caches a good reading for 2 s
(DHT11_DATA_VALID_TIME). Reads fail now and then (EIO on a checksum or
timing miss, ETIMEDOUT when nothing answers); we retry and report the
failure count, and never fill in a value we did not read.

decode_frame() is the same 40-bit decode for raw frames that arrive from an
ESP32 (see pi/esp32).
"""

import errno
import glob
import os
import threading
import time

MIN_INTERVAL_S = 2.0


def checksum_ok(b):
    """Byte 5 is the low 8 bits of the sum of bytes 1-4 (AM2302 datasheet 7.2)."""
    return ((b[0] + b[1] + b[2] + b[3]) & 0xFF) == b[4]


def decode_frame(b):
    """5 bytes: RH high, RH low, T high, T low, checksum. RH and T are tenths;
    T bit 15 is a sign bit (sign-magnitude, not two's complement).
    Datasheet example: 02 8C 01 5F EE -> 65.2 %RH, 35.1 degC.
    Returns (temp_c, humidity_pct) or raises ValueError."""
    if len(b) != 5:
        raise ValueError("AM2302 frame is 5 bytes")
    if not checksum_ok(b):
        raise ValueError("AM2302 checksum mismatch")
    rh = ((b[0] << 8) | b[1]) / 10.0
    t = (((b[2] & 0x7F) << 8) | b[3]) / 10.0
    if b[2] & 0x80:
        t = -t
    # AM2302 range: -40..80 degC, 0..99.9 %RH. Outside that is a bad read.
    if not (-40.0 <= t <= 80.0) or not (0.0 <= rh <= 100.0):
        raise ValueError(f"AM2302 value out of range: {t} degC {rh} %RH")
    return t, rh


def find_iio(gpio=None):
    for d in sorted(glob.glob("/sys/bus/iio/devices/iio:device*")):
        try:
            with open(os.path.join(d, "name")) as f:
                name = f.read().strip()
        except OSError:
            continue
        if name.startswith("dht11"):
            return d
    return None


class DHT(threading.Thread):
    """Reads in the background so a slow or failing sensor never stalls
    the main loop. .latest() returns the last good reading and its age."""

    def __init__(self, path, interval, log=print):
        super().__init__(daemon=True, name="dht")
        self.path = path
        self.interval = max(MIN_INTERVAL_S + 0.5, interval)
        self.log = log
        self.lock = threading.Lock()
        self.value = None  # (temp_c, humidity_pct, unix time)
        self.errors = 0
        self.reads = 0
        self.last_error = None

    def _read_once(self):
        with open(os.path.join(self.path, "in_temp_input")) as f:
            t = int(f.read().strip()) / 1000.0
        with open(os.path.join(self.path, "in_humidityrelative_input")) as f:
            h = int(f.read().strip()) / 1000.0
        if not (-40.0 <= t <= 80.0) or not (0.0 <= h <= 100.0):
            raise ValueError(f"out of range: {t} degC {h} %RH")
        return t, h

    def run(self):
        while True:
            t0 = time.time()
            for attempt in range(3):
                try:
                    t, h = self._read_once()
                    with self.lock:
                        self.value = (t, h, time.time())
                        self.reads += 1
                        self.last_error = None
                    break
                except (OSError, ValueError) as e:
                    with self.lock:
                        self.errors += 1
                        if isinstance(e, OSError) and e.errno == errno.ETIMEDOUT:
                            self.last_error = "no reply (check wiring and the 10k pull-up)"
                        elif isinstance(e, OSError) and e.errno == errno.EIO:
                            self.last_error = "bad read (checksum or timing)"
                        else:
                            self.last_error = str(e)
                    time.sleep(MIN_INTERVAL_S + 0.1)
            time.sleep(max(0.5, self.interval - (time.time() - t0)))

    def latest(self):
        with self.lock:
            return self.value, self.errors, self.reads, self.last_error
