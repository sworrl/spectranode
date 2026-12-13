"""spectranode-config: apply spectranode.toml to the system.

Runs at every boot (spectranode-config.service, before NetworkManager). If
the file has not changed since the last run it does nothing. Otherwise it
sets hostname, timezone, user, SSH keys, Wi-Fi, config.txt overlays and the
services for the role, writes spectranode-status.txt next to the toml, and
reboots once if config.txt or cmdline.txt changed.

Nothing here downloads anything. Everything it needs is in the image.

File paths go through `root` so tests can point it at a scratch directory.
Commands only run for real when root is "/" and dry_run is off; --chroot
also skips the ones that need a running system (hostname, nmcli, reboot).
"""

import argparse
import datetime
import hashlib
import ipaddress
import os
import re
import shlex
import subprocess
import sys
import uuid

from . import VERSION, config, names, public

BEGIN = "# --- spectranode: managed by spectranode-config, edit spectranode.toml instead ---"
END = "# --- end spectranode ---"
CONSOLE_RE = re.compile(r"\s*console=(serial0|ttyAMA0|ttyS0),\d+")
REGDOM_RE = re.compile(r"\s*cfg80211\.ieee80211_regdom=\S*")
USER_GROUPS = ["adm", "docker", "dialout", "cdrom", "sudo", "audio", "video", "plugdev", "games", "users",
               "input", "render", "netdev", "spi", "i2c", "gpio"]
NM_DIR = "etc/NetworkManager/system-connections"
STATE = "var/lib/spectranode"
NS = uuid.UUID("6f2b8f0e-4c1e-4a4b-9a57-5350454354ff")  # fixed namespace for stable NM UUIDs


class Applier:
    def __init__(self, root="/", dry_run=False, chroot=False, log=print):
        self.root, self.dry, self.chroot, self.log = root, dry_run, chroot, log
        self.actions = []
        self.commands = []
        self.reboot = False

    # ------------------------------------------------------------ io
    def p(self, rel):
        return os.path.join(self.root, rel.lstrip("/"))

    def read(self, rel, default=None):
        try:
            with open(self.p(rel), encoding="utf-8") as f:
                return f.read()
        except OSError:
            return default

    def write(self, rel, text, mode=0o644):
        if self.read(rel) == text:
            return False
        self.actions.append(f"write {rel}")
        if not self.dry:
            path = self.p(rel)
            os.makedirs(os.path.dirname(path), exist_ok=True)
            tmp = path + ".sn-tmp"
            with open(tmp, "w", encoding="utf-8") as f:
                f.write(text)
            os.chmod(tmp, mode)
            os.replace(tmp, path)
        return True

    def remove(self, rel):
        if os.path.lexists(self.p(rel)):
            self.actions.append(f"remove {rel}")
            if not self.dry:
                os.remove(self.p(rel))

    def run(self, *cmd, live=False, input=None, check=False):
        """live=True: only meaningful on a running system (skipped in --chroot)."""
        line = " ".join(shlex.quote(c) for c in cmd)
        self.commands.append(line)
        if self.dry or self.root != "/" or (live and self.chroot):
            return None
        try:
            r = subprocess.run(cmd, input=input, capture_output=True, text=True, timeout=120)
        except (OSError, subprocess.SubprocessError) as e:
            self.log(f"  {line}: {e}")
            return None
        if r.returncode != 0:
            self.log(f"  {line}: exit {r.returncode} {r.stderr.strip()[:200]}")
            if check:
                raise RuntimeError(f"{cmd[0]} failed")
        return r

    def boot_dir(self):
        for d in ("boot/firmware", "boot"):
            if os.path.exists(self.p(f"{d}/config.txt")):
                return d
        return "boot/firmware"

    # ------------------------------------------------------------ steps
    def resolve_name(self, name):
        """node.name = auto: the generated name stored on this Pi (made on
        the first boot), so it survives re-applies and toml edits."""
        if name != "auto":
            return name
        state = self.p(f"{STATE}/name")
        if self.dry and not os.path.exists(state):
            return "(new generated name)"
        made_name, new = names.get_or_make(state)
        if new:
            self.actions.append(f"generated name {made_name}")
        return made_name

    def hostname(self, name):
        if not name or name.startswith("("):
            return
        if self.write("etc/hostname", name + "\n"):
            self.run("hostname", name, live=True)
        hosts = self.read("etc/hosts", "127.0.0.1\tlocalhost\n")
        lines = [ln for ln in hosts.splitlines() if not ln.startswith("127.0.1.1")]
        lines.append(f"127.0.1.1\t{name}")
        self.write("etc/hosts", "\n".join(lines) + "\n")

    def timezone(self, tz):
        if not tz:
            return
        if not os.path.exists(self.p(f"usr/share/zoneinfo/{tz}")):
            raise config.ConfigError(f"node.timezone {tz!r} is not in /usr/share/zoneinfo")
        cur = os.readlink(self.p("etc/localtime")) if os.path.islink(self.p("etc/localtime")) else ""
        if cur != f"/usr/share/zoneinfo/{tz}":
            self.actions.append(f"timezone {tz}")
            if not self.dry:
                if os.path.lexists(self.p("etc/localtime")):
                    os.remove(self.p("etc/localtime"))
                os.symlink(f"/usr/share/zoneinfo/{tz}", self.p("etc/localtime"))
        self.write("etc/timezone", tz + "\n")

    def locale(self, loc, kb):
        if loc:
            self.run("raspi-config", "nonint", "do_change_locale", loc)
        if kb:
            self.run("raspi-config", "nonint", "do_configure_keyboard", kb, live=True)

    def _passwd(self):
        users = {}
        for ln in (self.read("etc/passwd") or "").splitlines():
            f = ln.split(":")
            if len(f) >= 7:
                users[f[0]] = {"uid": int(f[2]), "gid": int(f[3]), "home": f[5]}
        return users

    def _shadow_locked(self, name):
        for ln in (self.read("etc/shadow") or "").splitlines():
            f = ln.split(":")
            if f[0] == name:
                return f[1] in ("!", "*", "!*", "")
        return False

    def _hash(self, password):
        r = subprocess.run(["openssl", "passwd", "-6", "-stdin"], input=password, capture_output=True, text=True, check=True)
        return r.stdout.strip()

    def user(self, u, cfg_path):
        name = u["name"]
        if not name:
            if u["ssh_keys"]:
                raise config.ConfigError("user.ssh_keys is set but user.name is empty")
            return
        pw_hash = u["password_hash"] or (self._hash(u["password"]) if u["password"] else "")
        users = self._passwd()
        first = next((n for n, v in users.items() if v["uid"] == 1000), None)
        if name in users:
            if pw_hash:
                self.actions.append(f"password for {name}")
                self.run("chpasswd", "-e", input=f"{name}:{pw_hash}\n")
        elif first and self._shadow_locked(first) and os.path.exists(self.p("usr/lib/userconf-pi/userconf")):
            # The image ships a locked placeholder user (pi, uid 1000);
            # Pi OS's own userconf renames it, sets the password and turns
            # off the console "create a user" wizard.
            self.actions.append(f"rename {first} -> {name}")
            self.run("/usr/lib/userconf-pi/userconf", name, pw_hash)
            users[name] = dict(users.pop(first), home=f"/home/{name}")
        else:
            self.actions.append(f"create user {name}")
            self.run("useradd", "-m", "-s", "/bin/bash", "-U", name)
            if pw_hash:
                self.run("chpasswd", "-e", input=f"{name}:{pw_hash}\n")
            self.write(f"etc/sudoers.d/010_{name}-nopasswd", f"{name} ALL=(ALL) NOPASSWD: ALL\n", 0o440)
            users[name] = {"uid": -1, "gid": -1, "home": f"/home/{name}"}
        # userconfig.service (the console wizard) has a drop-in that skips it once this exists
        self.write(f"{STATE}/user-applied", name + "\n")
        groups = {ln.split(":")[0] for ln in (self.read("etc/group") or "").splitlines() if ln}
        self.run("usermod", "-aG", ",".join(g for g in USER_GROUPS if g in groups), name)
        if u["ssh_keys"]:
            home = users[name]["home"].lstrip("/")
            ak = f"{home}/.ssh/authorized_keys"
            have = (self.read(ak) or "").splitlines()
            keys = have + [k for k in u["ssh_keys"] if k not in have]
            if self.write(ak, "\n".join(keys) + "\n", 0o600):
                self.run("chown", "-R", f"{name}:{name}", f"/{home}/.ssh")
                self.run("chmod", "700", f"/{home}/.ssh")
        if u["ssh"]:
            self.run("systemctl", "enable", "ssh")
            self.run("systemctl", "--no-block", "start", "ssh", live=True)
        sshd = "etc/ssh/sshd_config.d/10-spectranode.conf"
        if not u["ssh_password_auth"]:
            self.write(sshd, "PasswordAuthentication no\nKbdInteractiveAuthentication no\n")
        else:
            self.remove(sshd)
        if u["password"] and cfg_path:
            self.blank_password(cfg_path)

    def blank_password(self, cfg_path):
        """Do not leave a plain-text password on a FAT partition anyone can
        read. Only user.password is touched (not mqtt.password)."""
        rel = os.path.relpath(cfg_path, self.root) if self.root != "/" else cfg_path
        text = self.read(rel) or ""
        stamp = datetime.datetime.now().strftime("%Y-%m-%d %H:%M")
        out, sect, done = [], None, False
        for ln in text.splitlines(keepends=True):
            m = re.match(r"^\s*\[([^\]]+)\]", ln)
            if m:
                sect = m.group(1).strip()
            elif sect == "user" and not done and re.match(r'^\s*password\s*=\s*(["\']).+?\1', ln):
                ln = f'password = ""  # set {stamp}, removed from this file\n'
                done = True
            out.append(ln)
        if done:
            self.write(rel, "".join(out))

    def wifi(self, net):
        cc = net["country"]
        boot = self.boot_dir()
        cmd = self.read(f"{boot}/cmdline.txt", "").strip()
        want = REGDOM_RE.sub("", cmd) + f" cfg80211.ieee80211_regdom={cc}"
        if want != cmd and self.write(f"{boot}/cmdline.txt", want + "\n"):
            self.reboot = True
        self.run("iw", "reg", "set", cc, live=True)
        self.run("rfkill", "unblock", "wifi", live=True)
        st = self.read("var/lib/NetworkManager/NetworkManager.state")
        if st and "WirelessEnabled=false" in st:
            self.write("var/lib/NetworkManager/NetworkManager.state", st.replace("WirelessEnabled=false", "WirelessEnabled=true"))
        rf = self.p("var/lib/systemd/rfkill")
        if os.path.isdir(rf):
            for f in os.listdir(rf):
                if f.endswith(":wlan"):
                    self.write(f"var/lib/systemd/rfkill/{f}", "0\n")
        keep = set()
        for i, w in enumerate(net["wifi"]):
            fn = f"sn-wifi-{i + 1}.nmconnection"
            keep.add(fn)
            self.write(f"{NM_DIR}/{fn}", nm_wifi(w), 0o600)
        d = self.p(NM_DIR)
        if os.path.isdir(d):
            for f in os.listdir(d):
                if f.startswith("sn-wifi-") and f not in keep:
                    self.remove(f"{NM_DIR}/{f}")

    def usb_gadget(self, cfg, on):
        files = {"etc/modules-load.d/spectranode-gadget.conf": "dwc2\ng_ether\n",
                 "etc/modprobe.d/spectranode-gadget.conf": gadget_modprobe(cfg["node"]["name"]),
                 f"{NM_DIR}/sn-usb-gadget.nmconnection": nm_gadget(cfg["network"]["usb_gadget_address"])}
        for rel, text in files.items():
            if on:
                if self.write(rel, text, 0o600 if rel.endswith(".nmconnection") else 0o644) and "modules-load" in rel:
                    self.reboot = True
            else:
                self.remove(rel)

    def boot_config(self, cfg):
        """The managed block at the end of config.txt."""
        s, role = cfg["sensors"], cfg["node"]["role"]
        lines = ["[all]"]
        i2c_wanted = s["mpu"] != "off" or s["oled"] != "off" or role == "pointer"
        if i2c_wanted:
            lines += ["dtparam=i2c_arm=on", "dtparam=i2c_arm_baudrate=400000"]
        if s["dht"] != "off":
            lines.append(f"dtoverlay=dht11,gpiopin={s['dht_gpio']}")
        if s["mpu"] != "off" and s["mpu_driver"] in ("auto", "iio") and s["mpu_int_gpio"]:
            addr = 0x68 if s["mpu_address"] == "auto" else s["mpu_address"]
            lines.append(f"dtoverlay=i2c-sensor,mpu9250,addr=0x{addr:02x},int_pin={s['mpu_int_gpio']}")
        if uart_in_use(cfg):
            # The PL011 UART goes to GPIO 14/15 instead of Bluetooth.
            lines += ["enable_uart=1", "dtoverlay=disable-bt"]
        if role in ("usb-gadget", "zero-node"):
            lines.append("dtoverlay=dwc2,dr_mode=peripheral")
        boot = self.boot_dir()
        cur = self.read(f"{boot}/config.txt", "")
        block = "\n".join([BEGIN] + lines + [END])
        new = strip_block(cur).rstrip("\n") + "\n\n" + block + "\n"
        if new != cur and self.write(f"{boot}/config.txt", new):
            self.reboot = True
        mods = []
        if i2c_wanted:
            mods.append("i2c-dev")
        if cfg["link"]["enabled"]:
            mods.append("slip")
        if mods:
            self.write("etc/modules-load.d/spectranode.conf", "\n".join(mods) + "\n")
        else:
            self.remove("etc/modules-load.d/spectranode.conf")
        # Serial console off when the UART carries a link or the ESP32;
        # back on (if we were the ones who took it off) when it does not.
        cmd = self.read(f"{boot}/cmdline.txt", "").strip()
        flag = f"{STATE}/console-removed"
        if uart_in_use(cfg):
            m = CONSOLE_RE.search(cmd)
            if m:
                self.write(flag, m.group(0).strip() + "\n")
                if self.write(f"{boot}/cmdline.txt", CONSOLE_RE.sub("", cmd).strip() + "\n"):
                    self.reboot = True
        elif os.path.exists(self.p(flag)):
            saved = self.read(flag, "").strip()
            if saved and saved not in cmd:
                if self.write(f"{boot}/cmdline.txt", (saved + " " + cmd).strip() + "\n"):
                    self.reboot = True
            self.remove(flag)

    def services(self, cfg):
        role = cfg["node"]["role"]
        want = {
            "spectranode-toolkit.service": cfg["features"]["toolkit"] != "off",
            "spectranode-features.service": True,
            "docker.service": True,
            "spectranode-pointer.service": role == "pointer",
            "spectranode-usbboot.service": role == "controller",
            "nfs-server.service": role == "controller",
            "spectranode-link.service": cfg["link"]["enabled"],
            "hciuart.service": not uart_in_use(cfg),
        }
        for unit, on in want.items():
            if not unit_exists(self, unit):
                if on and unit not in ("hciuart.service", "docker.service"):
                    self.log(f"  {unit} is not installed in this image (role {role}); see pi/README.md")
                continue
            self.run("systemctl", "enable" if on else "disable", unit)
            if not self.reboot:
                # restart (not start) so a running daemon picks up the new file
                self.run("systemctl", "--no-block", "restart" if on else "stop", unit, live=True)
        if role == "pointer":
            p = cfg["pointer"]
            self.write("etc/spectranode/pointer.env",
                       f"POINTER_CONSOLE={p['console']}\nPOINTER_OLED={p['oled']}\nPOINTER_PIN_BUZZER={p['buzzer_gpio']}\n")
        if role == "controller":
            sub = cfg["controller"]["zero_subnet"]
            self.write("etc/spectranode/controller.env", f"ZERO_SUBNET={sub}\n")

    # ------------------------------------------------------------ main
    def apply(self, cfg_path, force=False):
        state_file = f"{STATE}/applied.sha256"
        status_rel = os.path.join(os.path.dirname(os.path.relpath(cfg_path, self.root) if self.root != "/" else cfg_path),
                                  "spectranode-status.txt")
        raw = _bytes(cfg_path)
        digest = hashlib.sha256(raw + VERSION.encode()).hexdigest()
        if not force and (self.read(state_file) or "").strip() == digest:
            self.log("spectranode.toml unchanged since the last boot; nothing to do")
            return 0
        try:
            cfg = config.loads(raw.decode("utf-8-sig"))
            n = cfg["node"]
            n["name"] = self.resolve_name(n["name"])
            self.log(f"applying {cfg_path} (role {n['role']}, name {n['name']})")
            self.hostname(n["name"])
            self.public_msg = public.register(n["name"], cfg, self.log)
            self.timezone(n["timezone"])
            self.locale(n["locale"], n["keyboard"])
            self.user(cfg["user"], cfg_path)
            self.wifi(cfg["network"])
            self.usb_gadget(cfg, n["role"] == "usb-gadget")
            self.boot_config(cfg)
            self.services(cfg)
        except (config.ConfigError, RuntimeError, subprocess.CalledProcessError) as e:
            self.log(f"error: {e}")
            self.write(status_rel, status_text(False, str(e), self.actions))
            return 1
        if self.reboot:
            self.actions.append("reboot (config.txt or cmdline.txt changed)")
        if not self.dry:
            # hash what is on disk now: the password line may have been blanked
            digest = hashlib.sha256(_bytes(cfg_path) + VERSION.encode()).hexdigest()
        self.write(state_file, digest + "\n")
        self.write(status_rel, status_text(True, None, self.actions + [getattr(self, "public_msg", "")]))
        for a in self.actions:
            self.log(f"  {a}")
        if self.reboot and not self.dry and not self.chroot and self.root == "/":
            self.log("rebooting to load the new config.txt")
            subprocess.run(["systemctl", "--no-block", "reboot"])
        return 0


# ------------------------------------------------------------- helpers

def _bytes(path):
    with open(path, "rb") as f:
        return f.read()


def uart_in_use(cfg):
    esp_on_uart = cfg["esp32"]["enabled"] and os.path.basename(cfg["esp32"]["port"]) in ("serial0", "ttyAMA0", "ttyS0")
    return cfg["link"]["enabled"] or esp_on_uart


def unit_exists(a, unit):
    return any(os.path.exists(a.p(f"{d}/{unit}")) for d in ("etc/systemd/system", "lib/systemd/system", "usr/lib/systemd/system"))


def strip_block(text):
    out, skip = [], False
    for ln in text.splitlines():
        if ln.strip() == BEGIN:
            skip = True
            continue
        if ln.strip() == END:
            skip = False
            continue
        if not skip:
            out.append(ln)
    return "\n".join(out) + ("\n" if out else "")


def _ssid_value(ssid):
    if re.match(r"^[A-Za-z0-9 _.@+\-]+$", ssid) and ssid == ssid.strip():
        return ssid
    return "".join(f"{b};" for b in ssid.encode())  # keyfile byte-list form, safe for any SSID


def nm_wifi(w):
    """NetworkManager keyfile (nm-settings-keyfile(5)) for one network."""
    u = uuid.uuid5(NS, "wifi:" + w["ssid"])
    lines = ["[connection]", f"id=sn-{w['ssid']}", f"uuid={u}", "type=wifi", "interface-name=wlan0",
             "autoconnect=true", f"autoconnect-priority={w['priority']}", "",
             "[wifi]", "mode=infrastructure", f"ssid={_ssid_value(w['ssid'])}"]
    if w["hidden"]:
        lines.append("hidden=true")
    if w["psk"]:
        lines += ["", "[wifi-security]", "key-mgmt=wpa-psk", f"psk={w['psk']}"]
    lines += ["", "[ipv4]", "method=auto", "", "[ipv6]", "addr-gen-mode=default", "method=auto", ""]
    return "\n".join(lines)


def gadget_macs(name):
    """Stable locally administered MACs for the USB gadget, from the name,
    so the host side keeps the same interface name across reboots."""
    h = hashlib.sha256(name.encode()).digest()
    base = [0x02, 0x53, 0x4E, h[0], h[1]]
    fmt = lambda last: ":".join(f"{b:02x}" for b in base + [last])
    return fmt(0x01), fmt(0x02)  # host side, device (Pi) side


def gadget_modprobe(name):
    host, dev = gadget_macs(name)
    return f"options g_ether host_addr={host} dev_addr={dev}\n"


def nm_gadget(addr):
    """usb0 shares the Pi's connection: NetworkManager 'shared' runs DHCP
    (dnsmasq) on it, so a laptop or the controller just plugs in."""
    ipaddress.ip_interface(addr)
    lines = ["[connection]", "id=sn-usb-gadget", f"uuid={uuid.uuid5(NS, 'usb0')}", "type=ethernet",
             "interface-name=usb0", "autoconnect=true", "", "[ipv4]", "method=shared", f"address1={addr}", "",
             "[ipv6]", "method=ignore", ""]
    return "\n".join(lines)


def status_text(ok, err, actions):
    t = datetime.datetime.now().strftime("%Y-%m-%d %H:%M:%S")
    head = f"spectranode-config {VERSION}, {t}\n"
    if not ok:
        return head + f"\nNOT APPLIED: {err}\n\nFix spectranode.toml and reboot.\n"
    body = "\n".join(f"  {a}" for a in actions) or "  nothing changed"
    return head + "\nApplied:\n" + body + "\n"


def main(argv=None):
    ap = argparse.ArgumentParser(prog="spectranode-config")
    ap.add_argument("--config", help="spectranode.toml (default: the boot partition)")
    ap.add_argument("--root", default="/", help="apply to a mounted image instead of this system")
    ap.add_argument("--dry-run", action="store_true", help="print what would change, change nothing")
    ap.add_argument("--chroot", action="store_true", help="running inside an image chroot: skip live-only steps")
    ap.add_argument("--force", action="store_true", help="apply even if the file has not changed")
    ap.add_argument("--check", action="store_true", help="only validate the file")
    a = ap.parse_args(argv)
    path = a.config or config.find([os.path.join(a.root, p.lstrip("/")) for p in config.PATHS])
    if not path:
        print("no spectranode.toml on the boot partition; nothing to do")
        return 0
    if a.check:
        try:
            cfg, _ = config.load(path)
        except config.ConfigError as e:
            print(f"error: {e}")
            return 1
        print(f"{path}: ok (role {cfg['node']['role']})")
        return 0
    ap_ = Applier(a.root, a.dry_run, a.chroot)
    rc = ap_.apply(path, a.force)
    if a.dry_run:
        for c in ap_.commands:
            print(f"  would run: {c}")
    return rc


if __name__ == "__main__":
    sys.exit(main())
