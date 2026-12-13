"""spectranode.toml: the one file the user edits on the SD card's boot
partition. Both the first-boot service and the toolkit daemon read it.

load() returns a plain dict with every key present (defaults filled in) and
raises ConfigError with a line a person can act on when something is wrong.
"""

import copy
import ipaddress
import os
import re

try:
    import tomllib  # Python 3.11+ (Pi OS Bookworm ships 3.11)
except ImportError:  # pragma: no cover - only for running tests on older Pythons
    import tomli as tomllib

# Where the file lives. /boot/firmware on Bookworm; /boot on older images.
PATHS = ["/boot/firmware/spectranode.toml", "/boot/spectranode.toml", "/etc/spectranode/spectranode.toml"]

ROLES = ("toolkit", "pointer", "zero-node", "usb-gadget", "controller")

DEFAULTS = {
    "node": {
        "name": "auto",          # auto = a generated name like brave-falcon-4821, kept across boots
        "role": "toolkit",
        "timezone": "",          # blank = leave as is (image default is Europe/London)
        "locale": "",            # e.g. en_US.UTF-8; blank = leave as is
        "keyboard": "",          # e.g. us; blank = leave as is
    },
    "user": {
        "name": "",
        "password": "",          # plain text; hashed and blanked out after it is applied
        "password_hash": "",     # or a hash from: openssl passwd -6
        "ssh_keys": [],
        "ssh": True,             # enable the SSH server
        "ssh_password_auth": True,
    },
    "network": {
        "country": "US",         # Wi-Fi regulatory domain; Wi-Fi stays off until this is set
        "wifi": [],              # [[network.wifi]] ssid / psk / priority / hidden
        "usb_gadget_address": "10.55.0.1/24",  # usb-gadget role: the Pi's side of the USB link
    },
    "mqtt": {
        "url": "tcp://192.0.2.10:1883",
        "username": "",
        "password": "",
        "prefix": "spectranode",
    },
    "sensors": {
        "i2c_bus": 1,
        "interval_s": 5.0,       # sensor publish interval
        "health_interval_s": 30.0,
        "mpu": "auto",           # auto | off
        "mpu_driver": "auto",    # auto (kernel driver if it bound, else direct) | iio | direct
        "mpu_address": "auto",   # auto | 0x68 | 0x69
        "mpu_int_gpio": 0,       # GPIO wired to the MPU INT pin, 0 = not wired
        "declination_deg": 0.0,  # magnetic declination, east positive
        "dht": "am2302",         # am2302 | off   (AM2302 = DHT22)
        "dht_gpio": 4,
        "oled": "auto",          # auto | ssd1306 | sh1106 | off
        "oled_address": "auto",  # auto | 0x3c | 0x3d
        "oled_height": 64,       # 64 or 32
        "oled_rotate": 0,        # 0 or 2 (180 degrees)
        "oled_page_s": 4.0,      # seconds per OLED page
        "camera": True,
        "camera_stream": True,   # MJPEG on http://<pi>:8081/stream.mjpg
        "camera_width": 640,
        "camera_height": 480,
        "camera_fps": 10,
        "http_port": 8081,       # 0 = no web page
    },
    "esp32": {
        "enabled": False,
        "port": "/dev/ttyUSB0",  # USB cable (easiest), or /dev/serial0 for GPIO 14/15
        "baud": 115200,
    },
    "link": {
        "enabled": False,        # SLIP IP link over the GPIO UART to another Pi
        "port": "/dev/serial0",
        "baud": 1000000,
        "address": "10.56.0.1/30",
        "peer": "10.56.0.2",
    },
    "features": {
        "profile": "auto",       # auto (from the board and RAM) | zero2 | pi3 | pi4 | pi5
        "governor": True,        # dial back when RAM is low, the CPU is pegged or the Pi throttles
        "toolkit": "auto",       # the sensor toolkit (native, not Docker)
        "station": "auto",       # SDR station stack (node compose project)
        "hub": "auto",           # console, MQTT broker, maps (hub compose project)
        "scanner": "auto",       # wideband scanner/channelizer
        "whisper": "auto",       # auto | local | remote | off
        "whisper_url": "",       # remote whisper server for "remote"
        "build_on_device": "auto",  # build missing images on the Pi: auto = only on pi4/pi5
    },
    "public": {
        "register": False,       # ask for <subdomain>.<domain> at boot (stub: domain undecided)
        "domain": "",
        "subdomain": "",         # blank = the node name
    },
    "controller": {
        "zero_subnet": "10.55",  # Zero N gets 10.55.N.2, the controller side 10.55.N.1
    },
    "pointer": {
        "console": "http://192.0.2.10:8090",
        "oled": "ssd1306",
        "buzzer_gpio": 0,
    },
}


class ConfigError(Exception):
    pass


def find(paths=None):
    for p in paths or PATHS:
        if os.path.isfile(p):
            return p
    return None


def _merge(base, over, where=""):
    for k, v in over.items():
        if k not in base:
            raise ConfigError(f"unknown setting {where}{k}")
        if isinstance(base[k], dict):
            if not isinstance(v, dict):
                raise ConfigError(f"{where}{k} should be a [section]")
            _merge(base[k], v, f"{where}{k}.")
        else:
            base[k] = v


HOST_RE = re.compile(r"^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$")
USER_RE = re.compile(r"^[a-z][a-z0-9-]{0,31}$")


def _int(v):
    """Accept 0x3c, "0x3c", 60."""
    if isinstance(v, int):
        return v
    return int(str(v), 0)


def validate(c):
    n = c["node"]
    n["name"] = str(n["name"]).strip().lower()
    if n["name"] in ("", "auto"):
        n["name"] = "auto"
    elif not HOST_RE.match(n["name"]):
        raise ConfigError(f"node.name {n['name']!r}: use a-z, 0-9 and dashes, 63 characters at most")
    if n["role"] not in ROLES:
        raise ConfigError(f"node.role {n['role']!r}: must be one of {', '.join(ROLES)}")
    if n["timezone"] and not re.match(r"^[A-Za-z0-9_+\-/]+$", n["timezone"]):
        raise ConfigError(f"node.timezone {n['timezone']!r} does not look like Area/City")

    u = c["user"]
    if u["name"] and (not USER_RE.match(u["name"]) or u["name"] == "root"):
        raise ConfigError(f"user.name {u['name']!r}: lower case letters, digits and dashes, starting with a letter")
    if isinstance(u["ssh_keys"], str):
        u["ssh_keys"] = [u["ssh_keys"]]
    u["ssh_keys"] = [k.strip() for k in u["ssh_keys"] if k and k.strip()]
    for k in u["ssh_keys"]:
        if not re.match(r"^(ssh-|ecdsa-|sk-)\S+ \S+", k):
            raise ConfigError(f"user.ssh_keys: {k[:30]!r}... is not an OpenSSH public key")
    if u["password_hash"] and not u["password_hash"].startswith("$"):
        raise ConfigError("user.password_hash should come from: openssl passwd -6")

    net = c["network"]
    net["country"] = str(net["country"]).upper()
    if not re.match(r"^[A-Z]{2}$", net["country"]):
        raise ConfigError(f"network.country {net['country']!r}: two-letter country code, like US")
    if not isinstance(net["wifi"], list):
        raise ConfigError("network.wifi: use one [[network.wifi]] block per network")
    out = []
    for i, w in enumerate(net["wifi"]):
        if not isinstance(w, dict):
            raise ConfigError(f"network.wifi #{i + 1}: expected ssid = ... and psk = ...")
        extra = set(w) - {"ssid", "psk", "priority", "hidden"}
        if extra:
            raise ConfigError(f"network.wifi #{i + 1}: unknown setting {sorted(extra)[0]}")
        ssid = str(w.get("ssid", ""))
        if not ssid or len(ssid.encode()) > 32:
            raise ConfigError(f"network.wifi #{i + 1}: ssid must be 1 to 32 bytes")
        psk = str(w.get("psk", ""))
        # WPA2 passphrase is 8..63 printable characters, or 64 hex digits (IEEE 802.11i-2004 H.4)
        if psk and not (8 <= len(psk) <= 63 or re.match(r"^[0-9a-fA-F]{64}$", psk)):
            raise ConfigError(f"network.wifi {ssid!r}: psk must be 8 to 63 characters (or 64 hex digits); leave it out for an open network")
        out.append({"ssid": ssid, "psk": psk, "priority": int(w.get("priority", 0)), "hidden": bool(w.get("hidden", False))})
    net["wifi"] = out
    try:
        ipaddress.ip_interface(net["usb_gadget_address"])
    except ValueError:
        raise ConfigError(f"network.usb_gadget_address {net['usb_gadget_address']!r}: use an address with a prefix, like 10.55.0.1/24")

    m = c["mqtt"]
    if m["url"] and not re.match(r"^(tcp|mqtt|ssl|mqtts|tls)://[^/:]+(:\d+)?/?$", m["url"]):
        raise ConfigError(f"mqtt.url {m['url']!r}: use tcp://host:1883 (or blank to turn MQTT off)")
    m["prefix"] = str(m["prefix"]).strip("/") or "spectranode"

    s = c["sensors"]
    for k in ("mpu", "dht", "oled"):
        s[k] = str(s[k]).lower()
    if s["mpu"] not in ("auto", "off"):
        raise ConfigError("sensors.mpu: auto or off")
    if s["mpu_driver"] not in ("auto", "iio", "direct"):
        raise ConfigError("sensors.mpu_driver: auto, iio or direct")
    if s["dht"] in ("dht22",):
        s["dht"] = "am2302"
    if s["dht"] not in ("am2302", "off"):
        raise ConfigError("sensors.dht: am2302 or off")
    if s["oled"] not in ("auto", "ssd1306", "sh1106", "off"):
        raise ConfigError("sensors.oled: auto, ssd1306, sh1106 or off")
    for k, ok in (("mpu_address", (0x68, 0x69)), ("oled_address", (0x3C, 0x3D))):
        if str(s[k]).lower() != "auto":
            try:
                s[k] = _int(s[k])
            except ValueError:
                raise ConfigError(f"sensors.{k}: auto or one of {', '.join(hex(a) for a in ok)}")
            if s[k] not in ok:
                raise ConfigError(f"sensors.{k}: auto or one of {', '.join(hex(a) for a in ok)}")
        else:
            s[k] = "auto"
    # GPIO 0..27 are on the 40-pin header. 2/3 are I2C, 14/15 the UART.
    for k in ("dht_gpio", "mpu_int_gpio"):
        s[k] = int(s[k])
        if not 0 <= s[k] <= 27:
            raise ConfigError(f"sensors.{k}: a BCM GPIO number 0 to 27")
    if s["dht"] != "off" and s["dht_gpio"] in (0, 1, 2, 3, 14, 15):
        raise ConfigError(f"sensors.dht_gpio {s['dht_gpio']}: that pin is I2C/UART/ID EEPROM; use 4 (pin 7)")
    if s["mpu_int_gpio"] and s["mpu_int_gpio"] == s["dht_gpio"] and s["dht"] != "off":
        raise ConfigError("sensors.mpu_int_gpio and sensors.dht_gpio are the same pin")
    if s["mpu_int_gpio"] in (1, 2, 3, 14, 15):
        raise ConfigError(f"sensors.mpu_int_gpio {s['mpu_int_gpio']}: that pin is I2C/UART/ID EEPROM; use 17 (pin 11)")
    # The kernel overlay (i2c-sensor,mpu9250) puts an edge interrupt on a GPIO
    # with no pull. Unwired, that pin floats, so the kernel driver is only
    # used when INT is really wired.
    if s["mpu_driver"] == "iio" and not s["mpu_int_gpio"]:
        raise ConfigError("sensors.mpu_driver = iio needs sensors.mpu_int_gpio (the GPIO wired to the MPU INT pin)")
    if s["oled_height"] not in (32, 64):
        raise ConfigError("sensors.oled_height: 64 or 32")
    if s["oled_rotate"] not in (0, 2):
        raise ConfigError("sensors.oled_rotate: 0 or 2")
    s["interval_s"] = max(2.0, float(s["interval_s"]))  # the AM2302 needs 2 s between reads
    s["health_interval_s"] = max(5.0, float(s["health_interval_s"]))
    s["declination_deg"] = float(s["declination_deg"])

    for sec in ("esp32", "link"):
        if c[sec]["enabled"] and not str(c[sec]["port"]).startswith("/dev/"):
            raise ConfigError(f"{sec}.port should be a /dev path")
    if c["esp32"]["enabled"] and c["link"]["enabled"] and c["esp32"]["port"] == c["link"]["port"]:
        raise ConfigError("esp32 and link both want the same serial port; put the ESP32 on USB (/dev/ttyUSB0)")
    try:
        ipaddress.ip_interface(c["link"]["address"])
        ipaddress.ip_address(c["link"]["peer"])
    except ValueError as e:
        raise ConfigError(f"link: {e}")
    if not re.match(r"^\d{1,3}\.\d{1,3}$", c["controller"]["zero_subnet"]):
        raise ConfigError("controller.zero_subnet: the first two octets, like 10.55")
    f = c["features"]
    if f["profile"] not in ("auto", "zero2", "pi3", "pi4", "pi5"):
        raise ConfigError("features.profile: auto, zero2, pi3, pi4 or pi5")
    for k in ("toolkit", "station", "hub", "scanner", "build_on_device"):
        v = f[k]
        f[k] = "on" if v is True else "off" if v is False else str(v).lower()
        if f[k] not in ("auto", "on", "off"):
            raise ConfigError(f"features.{k}: auto, on or off")
    f["whisper"] = "off" if f["whisper"] is False else str(f["whisper"]).lower()
    if f["whisper"] not in ("auto", "local", "remote", "off"):
        raise ConfigError("features.whisper: auto, local, remote or off")
    if f["whisper"] == "remote" and not f["whisper_url"]:
        raise ConfigError("features.whisper = remote needs features.whisper_url")
    pub = c["public"]
    if pub["subdomain"] and not HOST_RE.match(str(pub["subdomain"])):
        raise ConfigError("public.subdomain: a-z, 0-9 and dashes")
    return c


def loads(text):
    try:
        raw = tomllib.loads(text)
    except tomllib.TOMLDecodeError as e:
        raise ConfigError(f"spectranode.toml does not parse: {e}")
    c = copy.deepcopy(DEFAULTS)
    _merge(c, raw)
    return validate(c)


def load(path=None):
    path = path or find()
    if not path:
        return validate(copy.deepcopy(DEFAULTS)), None
    with open(path, "rb") as f:
        text = f.read().decode("utf-8-sig")  # Windows Notepad adds a BOM
    return loads(text), path
