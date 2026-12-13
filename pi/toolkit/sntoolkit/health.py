"""Pi vitals in the same JSON shape as internal/health (Go) so the console's
node card and node detail view render it unchanged:
time, hostname, temp_c, throttled{...}, load, cpus, mem_total_mb,
mem_avail_mb, disk_free_gb, disk_total_gb, uptime_s, wifi[], sdrs[].
"""

import datetime
import glob
import json
import os
import socket
import subprocess

SDR_IDS = {("0bda", "2838"), ("0bda", "2832")}  # Realtek RTL2832U


def now_iso():
    return datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%S.%fZ")


def _read(p):
    try:
        with open(p) as f:
            return f.read().strip()
    except OSError:
        return None


def decode_throttled(v):
    """Firmware get_throttled bits (Raspberry Pi docs, vcgencmd get_throttled):
    0 under-voltage now, 1 arm freq capped, 2 throttled, 3 soft temp limit,
    16 under-voltage has occurred, 18 throttling has occurred."""
    return {
        "raw": f"0x{v:x}",
        "under_voltage": bool(v & 0x1),
        "freq_capped": bool(v & 0x2),
        "throttled": bool(v & 0x4),
        "soft_temp_limit": bool(v & 0x8),
        "under_voltage_ever": bool(v & 0x10000),
        "throttled_ever": bool(v & 0x40000),
    }


def throttled():
    s = _read("/sys/devices/platform/soc/soc:firmware/get_throttled")
    if s is None:
        try:
            out = subprocess.run(["vcgencmd", "get_throttled"], capture_output=True, text=True, timeout=3).stdout
            s = out.strip().split("=")[-1].replace("0x", "")
        except (OSError, subprocess.SubprocessError):
            return None
    try:
        return decode_throttled(int(s, 16))
    except ValueError:
        return None


def parse_wireless(text):
    """/proc/net/wireless -> [{iface, quality, signal_dbm}] (same parse as
    internal/health)."""
    out = []
    for i, line in enumerate(text.splitlines()):
        if i < 2 or ":" not in line:
            continue
        iface, rest = line.split(":", 1)
        f = rest.split()
        if len(f) < 3:
            continue
        try:
            out.append({"iface": iface.strip(), "quality": float(f[1].rstrip(".")), "signal_dbm": float(f[2].rstrip("."))})
        except ValueError:
            continue
    return out


def wifi():
    t = _read("/proc/net/wireless")
    return parse_wireless(t) if t else []


def ssid(iface="wlan0"):
    try:
        out = subprocess.run(["nmcli", "-t", "-g", "GENERAL.CONNECTION", "device", "show", iface],
                             capture_output=True, text=True, timeout=3).stdout.strip()
        return out or None
    except (OSError, subprocess.SubprocessError):
        return None


def addresses():
    """{iface: [ipv4...]} for interfaces that are up, without loopback."""
    try:
        data = json.loads(subprocess.run(["ip", "-j", "-4", "addr"], capture_output=True, text=True, timeout=3).stdout or "[]")
    except (OSError, subprocess.SubprocessError, ValueError):
        return {}
    out = {}
    for d in data:
        if d.get("ifname") == "lo":
            continue
        ips = [a["local"] for a in d.get("addr_info", []) if a.get("family") == "inet"]
        if ips:
            out[d["ifname"]] = ips
    return out


def sdrs():
    out = []
    for d in sorted(glob.glob("/sys/bus/usb/devices/*")):
        v, p = _read(os.path.join(d, "idVendor")), _read(os.path.join(d, "idProduct"))
        if (v, p) not in SDR_IDS:
            continue
        dev = {"path": os.path.basename(d), "vendor_id": v, "product_id": p}
        for k, f in (("name", "product"), ("serial", "serial")):
            s = _read(os.path.join(d, f))
            if s:
                dev[k] = s
        out.append(dev)
    return out


def meminfo():
    out = {}
    t = _read("/proc/meminfo") or ""
    for line in t.splitlines():
        k, _, v = line.partition(":")
        f = v.split()
        if f:
            out[k] = int(f[0])
    return out


def model():
    s = _read("/proc/device-tree/model")
    return s.rstrip("\x00") if s else None


def sample(disk="/"):
    r = {"time": now_iso(), "hostname": socket.gethostname(), "cpus": os.cpu_count() or 1}
    t = _read("/sys/class/thermal/thermal_zone0/temp")
    if t:
        r["temp_c"] = int(t) / 1000.0
    th = throttled()
    if th:
        r["throttled"] = th
    la = (_read("/proc/loadavg") or "0 0 0").split()
    r["load"] = [float(x) for x in la[:3]]
    m = meminfo()
    r["mem_total_mb"] = m.get("MemTotal", 0) // 1024
    r["mem_avail_mb"] = m.get("MemAvailable", 0) // 1024
    try:
        st = os.statvfs(disk)
        r["disk_free_gb"] = st.f_bavail * st.f_frsize / 1e9
        r["disk_total_gb"] = st.f_blocks * st.f_frsize / 1e9
    except OSError:
        r["disk_free_gb"] = r["disk_total_gb"] = 0.0
    up = _read("/proc/uptime")
    r["uptime_s"] = int(float(up.split()[0])) if up else 0
    w = wifi()
    if w:
        r["wifi"] = w
    r["sdrs"] = sdrs()
    mdl = model()
    if mdl:
        r["model"] = mdl
    return r
