"""Config parser and spectranode-config (applier) against a fake root."""

import os
import shutil
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.join(HERE, "..", "toolkit"))

from sntoolkit import apply, config, oled  # noqa: E402

TEMPLATE = os.path.join(HERE, "..", "boot", "spectranode.toml")


class TestConfig(unittest.TestCase):
    def test_template_parses(self):
        c, _ = config.load(TEMPLATE)
        self.assertEqual(c["node"]["role"], "toolkit")
        self.assertEqual(c["network"]["wifi"][0]["ssid"], "YourWiFi")
        self.assertEqual(c["sensors"]["dht_gpio"], 4)

    def test_defaults(self):
        c = config.loads("")
        self.assertEqual(c["mqtt"]["prefix"], "spectranode")
        self.assertEqual(c["sensors"]["mpu_address"], "auto")

    def test_hex_and_multi_wifi(self):
        c = config.loads('[sensors]\nmpu_address = "0x69"\noled_address = 0x3d\n'
                         '[[network.wifi]]\nssid = "a"\npsk = "12345678"\n'
                         '[[network.wifi]]\nssid = "open net"\npriority = 3\n')
        self.assertEqual(c["sensors"]["mpu_address"], 0x69)
        self.assertEqual(c["sensors"]["oled_address"], 0x3D)
        self.assertEqual([w["ssid"] for w in c["network"]["wifi"]], ["a", "open net"])
        self.assertEqual(c["network"]["wifi"][1]["psk"], "")

    def test_errors(self):
        bad = {
            '[node]\nrole = "robot"': "node.role",
            '[node]\nname = "My_Pi"': "node.name",
            '[nodes]\nname = "x"': "unknown setting",
            '[sensors]\nmpu_address = "0x50"': "mpu_address",
            '[sensors]\ndht_gpio = 14': "dht_gpio",
            '[sensors]\nmpu_driver = "iio"': "mpu_int_gpio",
            '[[network.wifi]]\nssid = "x"\npsk = "short"': "psk",
            '[network]\ncountry = "USA"': "country",
            '[user]\nssh_keys = ["hello"]': "ssh_keys",
            '[mqtt]\nurl = "http://x"': "mqtt.url",
            '[esp32]\nenabled = true\nport = "/dev/serial0"\n[link]\nenabled = true': "same serial port",
            'node = [': "does not parse",
        }
        for text, msg in bad.items():
            with self.assertRaises(config.ConfigError, msg=text) as cm:
                config.loads(text)
            self.assertIn(msg, str(cm.exception), text)

    def test_interval_floor(self):
        self.assertEqual(config.loads("[sensors]\ninterval_s = 0.5")["sensors"]["interval_s"], 2.0)

    def test_bom(self):
        with tempfile.NamedTemporaryFile("wb", suffix=".toml", delete=False) as f:
            f.write(b'\xef\xbb\xbf[node]\nname = "x"\n')
        try:
            self.assertEqual(config.load(f.name)[0]["node"]["name"], "x")
        finally:
            os.remove(f.name)


def fake_root(d):
    os.makedirs(f"{d}/boot/firmware")
    os.makedirs(f"{d}/etc/NetworkManager/system-connections")
    os.makedirs(f"{d}/usr/share/zoneinfo/America")
    open(f"{d}/usr/share/zoneinfo/America/New_York", "w").close()
    os.makedirs(f"{d}/usr/lib/userconf-pi")
    open(f"{d}/usr/lib/userconf-pi/userconf", "w").close()
    os.makedirs(f"{d}/lib/systemd/system")
    os.makedirs(f"{d}/etc/systemd/system")
    for u in ("spectranode-toolkit.service", "hciuart.service"):
        open(f"{d}/etc/systemd/system/{u}", "w").close()
    with open(f"{d}/boot/firmware/config.txt", "w") as f:
        f.write("dtparam=audio=on\ncamera_auto_detect=1\n[all]\n")
    with open(f"{d}/boot/firmware/cmdline.txt", "w") as f:
        f.write("console=serial0,115200 console=tty1 root=PARTUUID=8c9453e7-02 rootfstype=ext4 fsck.repair=yes rootwait\n")
    with open(f"{d}/etc/passwd", "w") as f:
        f.write("root:x:0:0:root:/root:/bin/bash\npi:x:1000:1000:,,,:/home/pi:/bin/bash\n")
    with open(f"{d}/etc/shadow", "w") as f:
        f.write("root:*:20000:0:99999:7:::\npi:!:20732:0:99999:7:::\n")
    with open(f"{d}/etc/group", "w") as f:
        f.write("sudo:x:27:pi\ni2c:x:998:pi\ngpio:x:997:pi\nvideo:x:44:pi\n")
    with open(f"{d}/etc/hosts", "w") as f:
        f.write("127.0.0.1\tlocalhost\n127.0.1.1\traspberrypi\n")


TOML = """[node]
name = "sn-bench"
role = "toolkit"
timezone = "America/New_York"
[user]
name = "sn"
password = "hunter22"
ssh_keys = ["ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIExample you@laptop"]
[network]
country = "US"
[[network.wifi]]
ssid = "Home Net"
psk = "correcthorse"
priority = 10
[[network.wifi]]
ssid = "Cafe;WiFi"
[mqtt]
password = "keepme"
[sensors]
mpu_int_gpio = 17
"""


class TestApply(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.mkdtemp()
        fake_root(self.d)
        self.cfg = f"{self.d}/boot/firmware/spectranode.toml"
        with open(self.cfg, "w") as f:
            f.write(TOML)

    def tearDown(self):
        shutil.rmtree(self.d)

    def run_apply(self, **kw):
        a = apply.Applier(root=self.d, log=lambda *x: None, **kw)
        rc = a.apply(self.cfg)
        return a, rc

    def rd(self, rel):
        with open(f"{self.d}/{rel}") as f:
            return f.read()

    def test_full_apply(self):
        a, rc = self.run_apply()
        self.assertEqual(rc, 0)
        self.assertEqual(self.rd("etc/hostname"), "sn-bench\n")
        self.assertIn("127.0.1.1\tsn-bench", self.rd("etc/hosts"))
        self.assertNotIn("raspberrypi", self.rd("etc/hosts"))
        self.assertEqual(os.readlink(f"{self.d}/etc/localtime"), "/usr/share/zoneinfo/America/New_York")
        # user: the locked placeholder 'pi' is renamed through Pi OS's userconf
        self.assertTrue(any(c.startswith("/usr/lib/userconf-pi/userconf sn '$6$") for c in a.commands), a.commands)
        self.assertIn("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIExample you@laptop", self.rd("home/sn/.ssh/authorized_keys"))
        self.assertTrue(os.path.exists(f"{self.d}/var/lib/spectranode/user-applied"))
        # plain-text password blanked, mqtt password left alone
        t = self.rd("boot/firmware/spectranode.toml")
        self.assertNotIn("hunter22", t)
        self.assertIn('password = "keepme"', t)
        # wifi keyfiles
        w1 = self.rd("etc/NetworkManager/system-connections/sn-wifi-1.nmconnection")
        self.assertIn("ssid=Home Net", w1)
        self.assertIn("psk=correcthorse", w1)
        self.assertIn("autoconnect-priority=10", w1)
        self.assertEqual(oct(os.stat(f"{self.d}/etc/NetworkManager/system-connections/sn-wifi-1.nmconnection").st_mode & 0o777), "0o600")
        w2 = self.rd("etc/NetworkManager/system-connections/sn-wifi-2.nmconnection")
        self.assertIn("ssid=" + "".join(f"{b};" for b in b"Cafe;WiFi"), w2)
        self.assertNotIn("wifi-security", w2)
        # boot config
        ct = self.rd("boot/firmware/config.txt")
        self.assertIn("dtparam=i2c_arm=on", ct)
        self.assertIn("dtoverlay=dht11,gpiopin=4", ct)
        self.assertIn("dtoverlay=i2c-sensor,mpu9250,addr=0x68,int_pin=17", ct)
        self.assertNotIn("disable-bt", ct)
        self.assertTrue(ct.startswith("dtparam=audio=on"))
        cl = self.rd("boot/firmware/cmdline.txt")
        self.assertIn("cfg80211.ieee80211_regdom=US", cl)
        self.assertIn("console=serial0,115200", cl)
        self.assertTrue(a.reboot)
        self.assertIn("i2c-dev", self.rd("etc/modules-load.d/spectranode.conf"))
        self.assertIn("systemctl enable spectranode-toolkit.service", a.commands)
        self.assertIn("Applied:", self.rd("boot/firmware/spectranode-status.txt"))

    def test_second_boot_is_noop(self):
        self.run_apply()
        a, rc = self.run_apply()
        self.assertEqual((rc, a.actions, a.reboot), (0, [], False))

    def test_change_reapplies_and_is_idempotent(self):
        self.run_apply()
        with open(self.cfg, "a") as f:
            f.write("[link]\nenabled = true\n")
        a, _ = self.run_apply()
        ct = self.rd("boot/firmware/config.txt")
        self.assertEqual(ct.count(apply.BEGIN), 1)
        self.assertIn("dtoverlay=disable-bt", ct)
        self.assertIn("enable_uart=1", ct)
        self.assertNotIn("console=serial0", self.rd("boot/firmware/cmdline.txt"))
        self.assertIn("slip", self.rd("etc/modules-load.d/spectranode.conf"))
        self.assertIn("systemctl disable hciuart.service", a.commands)
        self.assertTrue(a.reboot)
        # link off again: the serial console comes back
        with open(self.cfg) as f:
            t = f.read().replace("[link]\nenabled = true\n", "")
        with open(self.cfg, "w") as f:
            f.write(t)
        self.run_apply()
        self.assertIn("console=serial0,115200", self.rd("boot/firmware/cmdline.txt"))
        self.assertEqual(self.rd("boot/firmware/cmdline.txt").count("regdom"), 1)

    def test_removed_wifi_is_deleted(self):
        self.run_apply()
        with open(self.cfg) as f:
            t = f.read()
        t = t[:t.index('[[network.wifi]]\nssid = "Cafe')] + t[t.index("[mqtt]"):]
        with open(self.cfg, "w") as f:
            f.write(t)
        self.run_apply()
        self.assertFalse(os.path.exists(f"{self.d}/etc/NetworkManager/system-connections/sn-wifi-2.nmconnection"))

    def test_bad_file_writes_status(self):
        with open(self.cfg, "w") as f:
            f.write('[node]\nrole = "robot"\n')
        a, rc = self.run_apply()
        self.assertEqual(rc, 1)
        self.assertIn("NOT APPLIED", self.rd("boot/firmware/spectranode-status.txt"))

    def test_gadget_role(self):
        with open(self.cfg, "w") as f:
            f.write('[node]\nname = "zw"\nrole = "usb-gadget"\n')
        self.run_apply()
        self.assertIn("dtoverlay=dwc2,dr_mode=peripheral", self.rd("boot/firmware/config.txt"))
        self.assertEqual(self.rd("etc/modules-load.d/spectranode-gadget.conf"), "dwc2\ng_ether\n")
        nm = self.rd("etc/NetworkManager/system-connections/sn-usb-gadget.nmconnection")
        self.assertIn("method=shared", nm)
        self.assertIn("address1=10.55.0.1/24", nm)
        host, dev = apply.gadget_macs("zw")
        self.assertIn(f"host_addr={host} dev_addr={dev}", self.rd("etc/modprobe.d/spectranode-gadget.conf"))
        self.assertTrue(host.startswith("02:53:4e:"))  # locally administered

    def test_dry_run_writes_nothing(self):
        before = self.rd("boot/firmware/config.txt")
        a, rc = self.run_apply(dry_run=True)
        self.assertEqual(rc, 0)
        self.assertTrue(a.actions)
        self.assertEqual(self.rd("boot/firmware/config.txt"), before)
        self.assertFalse(os.path.exists(f"{self.d}/etc/hostname"))


class TestOLED(unittest.TestCase):
    def test_pages_bit_order(self):
        from PIL import Image
        img = Image.new("1", (128, 64))
        img.putpixel((0, 0), 1)     # page 0, column 0, bit 0
        img.putpixel((5, 9), 1)     # page 1, column 5, bit 1
        img.putpixel((127, 63), 1)  # page 7, column 127, bit 7
        p = oled.to_pages(img, 64)
        self.assertEqual(len(p), 8)
        self.assertEqual((p[0][0], p[1][5], p[7][127]), (0x01, 0x02, 0x80))
        self.assertEqual(sum(sum(r) for r in p), 0x01 + 0x02 + 0x80)

    def test_init_and_guess(self):
        c = oled.init_commands(64)
        self.assertEqual((c[0], c[-1]), (0xAE, 0xAF))
        self.assertIn(0x3F, c)  # multiplex 64
        self.assertEqual(oled.guess_kind(0x08), "sh1106")
        self.assertEqual(oled.guess_kind(0x43), "ssd1306")


if __name__ == "__main__":
    unittest.main()
