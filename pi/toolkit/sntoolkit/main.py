"""spectranode-toolkit: the daemon.

Publishes, under <prefix>/node/<name>/ (same tree as cmd/node-agent):
  status   online / offline           retained, MQTT last will
  health   Pi vitals, node-agent shape retained, every health_interval_s
  sensors  readings from what is attached, retained, every interval_s

Only hardware that answers is used. A sensor that stops answering drops
out of the payload (with its error) instead of repeating an old value.
"""

import argparse
import datetime
import math
import os
import signal
import socket
import sys
import time

from . import VERSION, camera, config, dht, health, mpu, oled
from . import esp32 as esp32mod

STATE_DIR = "/var/lib/spectranode"


def log(msg):
    print(msg, flush=True)


def iso(t):
    return datetime.datetime.fromtimestamp(t, datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def node_agent_running():
    """The stack's node-agent container publishes health for this node when
    it runs (spectranode-features says so); one publisher per topic."""
    try:
        import json
        with open("/run/spectranode/features.json") as f:
            return "node/node-agent" in json.load(f).get("running", [])
    except (OSError, ValueError):
        return False


class Toolkit:
    def __init__(self, cfg, path):
        self.cfg, self.path = cfg, path
        s = cfg["sensors"]
        self.role = cfg["node"]["role"]
        n = cfg["node"]["name"]
        self.name = socket.gethostname() if n == "auto" else n
        self.bus_num = s["i2c_bus"]
        self.started = time.time()
        self.bus = None
        if cfg["mqtt"]["url"]:
            try:
                from .mqtt import Bus
                self.bus = Bus(cfg, self.name, log)
            except ImportError:
                log("mqtt: python3-paho-mqtt is not installed; MQTT off")
        have_i2c = os.path.exists(f"/dev/i2c-{self.bus_num}")
        if not have_i2c:
            log(f"i2c: /dev/i2c-{self.bus_num} missing (I2C off, or first boot before the reboot); skipping I2C sensors")
        self.imu = mpu.open_mpu(self.bus_num, cfg, log) if have_i2c else None
        self.magcal = mpu.MagCal(os.path.join(STATE_DIR, "mag-cal.json")) if self.imu and self.imu.has_mag else None
        # The pointer role's own client draws on the OLED; leave it alone.
        want_oled = have_i2c and self.role != "pointer"
        self.display = oled.open_oled(self.bus_num, cfg, log) if want_oled else None
        self.pages = oled.Pages(s["oled_height"]) if self.display else None
        self.dht = None
        if s["dht"] != "off":
            p = dht.find_iio()
            if p:
                self.dht = dht.DHT(p, s["interval_s"], log)
                self.dht.start()
                log(f"dht: AM2302 on GPIO {s['dht_gpio']} via kernel driver ({p})")
            else:
                log(f"dht: no dht11 IIO device; config.txt needs dtoverlay=dht11,gpiopin={s['dht_gpio']} (spectranode-config adds it, then reboot)")
        self.cam = None
        if s["camera"]:
            model = camera.detect()
            if model:
                self.cam = camera.Camera(model, s["camera_width"], s["camera_height"], s["camera_fps"], log)
                log(f"camera: {model}")
            else:
                log("camera: none detected (rpicam-hello --list-cameras)")
        self.esp = None
        if cfg["esp32"]["enabled"]:
            self.esp = esp32mod.ESP32(cfg["esp32"]["port"], cfg["esp32"]["baud"], log)
            self.esp.start()
        self.last_imu = None
        self.imu_error = None
        self.sensors = {}
        self.health = {}
        self._net, self._ssid, self._net_at = [], "", 0.0
        self.web = None
        if s["http_port"]:
            from . import web
            try:
                self.web = web.serve(s["http_port"], lambda: self.sensors, self.cam if s["camera_stream"] else None, log)
            except OSError as e:
                log(f"http: port {s['http_port']}: {e}")

    # ---------------------------------------------------------- readings
    def read_imu(self):
        """Average ~0.25 s of samples: less noise for tilt, and every mag
        sample also feeds the calibration."""
        if not self.imu:
            return None
        acc, gyr, tmp, mags = [], [], [], []
        for _ in range(10):
            try:
                r = self.imu.read()
            except OSError as e:
                self.imu_error = str(e)
                continue
            acc.append(r["accel_g"])
            gyr.append(r["gyro_dps"])
            tmp.append(r["temp_c"])
            if "mag_ut" in r:
                mags.append(r["mag_ut"])
                if self.magcal:
                    self.magcal.add(r["mag_ut"])
            time.sleep(0.025)
        if not acc:
            return None
        self.imu_error = None
        mean = lambda rows: [sum(c) / len(rows) for c in zip(*rows)]
        a, g = mean(acc), mean(gyr)
        pitch, roll = mpu.tilt(a)
        out = {
            "chip": self.imu.chip, "driver": self.imu.driver,
            "accel_g": [round(v, 4) for v in a],
            "accel_total_g": round(math.sqrt(sum(v * v for v in a)), 4),
            "gyro_dps": [round(v, 3) for v in g],
            "temp_c": round(sum(tmp) / len(tmp), 2),
            "pitch_deg": round(pitch, 1), "roll_deg": round(roll, 1),
        }
        if self.imu.has_mag:
            out["mag_calibrated"] = bool(self.magcal and self.magcal.calibrated)
            out["mag_cal_spans_ut"] = [round(v, 1) for v in self.magcal.spans()] if self.magcal else None
            if mags:
                m = mean(mags)
                out["mag_ut"] = [round(v, 2) for v in m]
                if self.magcal and self.magcal.calibrated:
                    h = mpu.heading(a, self.magcal.apply(m), self.cfg["sensors"]["declination_deg"])
                    if h is not None:
                        out["heading_deg"] = round(h, 1)
                        out["heading_ref"] = "true" if self.cfg["sensors"]["declination_deg"] else "magnetic"
        return out

    def build_sensors(self):
        s = self.cfg["sensors"]
        now = time.time()
        p = {"time": health.now_iso(), "node": self.name, "role": self.role, "version": VERSION, "attached": {}}
        if self.imu:
            p["attached"]["imu"] = f"{self.imu.chip} ({self.imu.driver})"
            imu = self.read_imu()
            if imu:
                p["imu"] = imu
                self.last_imu = imu
            else:
                p["imu"] = {"chip": self.imu.chip, "error": self.imu_error or "no reading"}
        if self.dht:
            p["attached"]["env"] = f"am2302 gpio{s['dht_gpio']}"
            v, errors, reads, err = self.dht.latest()
            env = {"sensor": "am2302", "gpio": s["dht_gpio"], "reads": reads, "errors": errors}
            stale = 3 * self.dht.interval + 10
            if v and now - v[2] <= stale:
                env.update(temp_c=round(v[0], 1), humidity_pct=round(v[1], 1), read_at=iso(v[2]), age_s=round(now - v[2], 1))
            else:
                env["error"] = err or "no reading yet"
                if v:
                    env["last_good_at"] = iso(v[2])
            p["env"] = env
        if self.display:
            p["attached"]["oled"] = f"{self.display.kind} 0x{self.display.addr:02x}"
        if self.cam:
            p["attached"]["camera"] = self.cam.model
            port = s["http_port"]
            ip = self._first_ip()
            cam = {"model": self.cam.model}
            if port and ip:
                cam["snapshot_url"] = f"http://{ip}:{port}/snapshot.jpg"
                if s["camera_stream"]:
                    cam["stream_url"] = f"http://{ip}:{port}/stream.mjpg"
            p["camera"] = cam
        if self.esp:
            p["attached"]["esp32"] = self.cfg["esp32"]["port"]
            p["esp32"] = {"port_open": self.esp.open, "lines": self.esp.lines, **self.esp.snapshot()}
        return p

    def _first_ip(self):
        a = health.addresses()
        for k in ("wlan0", "eth0", "usb0"):
            if a.get(k):
                return a[k][0]
        for v in a.values():
            return v[0]
        return None

    # ---------------------------------------------------------- OLED
    def oled_pages(self):
        h, p = self.health, self.sensors
        if time.time() - self._net_at > 10:  # ip/nmcli are slow on a Zero; refresh every 10 s
            a = health.addresses()
            self._net = [f"{k} {v[0]}" for k, v in a.items()][:2] or ["no IP address"]
            self._ssid = health.ssid() or ""
            self._net_at = time.time()
        net = list(self._net)
        w = (h.get("wifi") or [{}])[0]
        if w.get("signal_dbm") is not None:
            net.append(f"wifi {w['signal_dbm']:.0f} dBm {self._ssid[:9]}")
        net.append("mqtt " + ("ok" if self.bus and self.bus.connected.is_set() else "off" if not self.bus else "down"))
        pages = [(self.name, net)]
        env = []
        e = p.get("env")
        if e:
            if "temp_c" in e:
                env.append(f"{e['temp_c']:.1f} C  {e['temp_c'] * 9 / 5 + 32:.1f} F")
                env.append(f"RH {e['humidity_pct']:.1f} %")
            else:
                env.append("AM2302: " + str(e.get("error", ""))[:13])
        if h.get("temp_c") is not None:
            env.append(f"CPU {h['temp_c']:.1f} C")
        th = h.get("throttled") or {}
        if th.get("under_voltage"):
            env.append("UNDER-VOLTAGE")
        elif th.get("throttled"):
            env.append("THROTTLED")
        if env:
            pages.append(("Environment", env))
        imu = p.get("imu")
        if imu and "pitch_deg" in imu:
            lines = [f"pitch {imu['pitch_deg']:6.1f}", f"roll  {imu['roll_deg']:6.1f}"]
            if "heading_deg" in imu:
                lines.append(f"hdg   {imu['heading_deg']:6.1f} {'T' if imu.get('heading_ref') == 'true' else 'M'}")
            elif "mag_ut" in imu:
                lines.append("hdg: turn the board")
                lines.append("all ways to calibrate")
            else:
                lines.append(f"{imu['accel_total_g']:.3f} g  {imu['temp_c']:.0f} C")
            pages.append((imu["chip"].upper(), lines))
        load = h.get("load") or [0, 0, 0]
        up = int(h.get("uptime_s", 0))
        pages.append(("System", [
            f"load {load[0]:.2f} {load[1]:.2f}",
            f"mem {h.get('mem_avail_mb', 0)}/{h.get('mem_total_mb', 0)} MB",
            f"disk {h.get('disk_free_gb', 0):.1f} GB free",
            f"up {up // 86400}d{up % 86400 // 3600:02d}h  {time.strftime('%H:%M')}",
        ]))
        if self.cam:
            ip = (self._net[0].split()[-1] if self._net and "." in self._net[0] else "?")
            pages.append(("Camera", [self.cam.model, f"{ip}:{self.cfg['sensors']['http_port']}", "/stream.mjpg"]))
        return pages

    # ---------------------------------------------------------- loop
    def run(self):
        s = self.cfg["sensors"]
        next_sensors = next_health = next_oled = 0.0
        while True:
            now = time.time()
            if now >= next_health:
                next_health = now + s["health_interval_s"]
                self.health = health.sample()
                self.health.update(role=self.role, toolkit_version=VERSION)
                if self.sensors:
                    self.health["sensors"] = self.sensors.get("attached", {})
                if self.bus and not node_agent_running():
                    self.bus.publish("health", self.health)
            if now >= next_sensors:
                next_sensors = now + s["interval_s"]
                self.sensors = self.build_sensors()
                if self.bus:
                    self.bus.publish("sensors", self.sensors)
            if self.display and now >= next_oled:
                next_oled = now + 1.0
                try:
                    self.display.show(self.pages.render(self.oled_pages(), s["oled_page_s"]))
                except OSError as e:
                    log(f"oled: write failed ({e}); turning the display off")
                    self.display = None
            time.sleep(0.2)

    def close(self):
        if self.display:
            self.display.off()
        if self.magcal:
            self.magcal.save()
        if self.bus:
            self.bus.close()


def main(argv=None):
    ap = argparse.ArgumentParser(prog="spectranode-toolkit")
    ap.add_argument("--config", help="path to spectranode.toml (default: the boot partition)")
    ap.add_argument("--detect", action="store_true", help="print what is attached and exit")
    ap.add_argument("--once", action="store_true", help="print one sensors payload as JSON and exit")
    ap.add_argument("--reset-mag-cal", action="store_true", help="forget the magnetometer calibration")
    args = ap.parse_args(argv)
    try:
        cfg, path = config.load(args.config)
    except config.ConfigError as e:
        log(f"config: {e}")
        return 2
    log(f"spectranode-toolkit {VERSION}, config {path or '(defaults)'}, role {cfg['node']['role']}")
    if args.reset_mag_cal:
        mpu.MagCal(os.path.join(STATE_DIR, "mag-cal.json")).reset()
        log("magnetometer calibration cleared")
        return 0
    if args.detect or args.once:
        cfg["mqtt"]["url"] = ""
        cfg["sensors"]["http_port"] = 0
        tk = Toolkit(cfg, path)
        if args.once:
            import json
            if tk.dht:
                time.sleep(3)
            print(json.dumps(tk.build_sensors(), indent=2))
        if tk.display:
            tk.display.off()
        return 0
    tk = Toolkit(cfg, path)
    signal.signal(signal.SIGTERM, lambda *a: sys.exit(0))
    try:
        tk.run()
    finally:
        tk.close()


if __name__ == "__main__":
    sys.exit(main())
