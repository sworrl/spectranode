"""Decoding tests with values from the datasheets (see sntoolkit/mpu.py and
dht.py for the document numbers)."""

import math
import os
import sys
import tempfile
import unittest

sys.path.insert(0, os.path.join(os.path.dirname(__file__), "..", "toolkit"))

from sntoolkit import dht, esp32, health, mpu  # noqa: E402


class FakeBus:
    """Register-level stand-in for an MPU-9250 + AK8963 on smbus, holding
    register values the way the datasheets describe them."""

    def __init__(self, who=0x71, mag=True, block=None, mag_block=None):
        self.regs = {(0x68, mpu.WHO_AM_I): who}
        self.mag = mag
        self.block = block or [0] * 14
        self.mag_block = mag_block or [0] * 7
        self.writes = []
        self.ak_mode = 0

    def read_byte_data(self, a, r):
        if a == mpu.AK_ADDR:
            if not self.mag:
                raise OSError(121, "Remote I/O error")
            return {mpu.AK_WIA: 0x48, mpu.AK_ST1: 0x01}.get(r, 0)
        if (a, r) in self.regs:
            return self.regs[(a, r)]
        raise OSError(121, "Remote I/O error")

    def write_byte_data(self, a, r, v):
        self.writes.append((a, r, v))
        if a == mpu.AK_ADDR and r == mpu.AK_CNTL1:
            self.ak_mode = v

    def read_i2c_block_data(self, a, r, n):
        if a == 0x68 and r == mpu.ACCEL_XOUT_H:
            return self.block[:n]
        if a == mpu.AK_ADDR and r == mpu.AK_ASAX:
            assert self.ak_mode == mpu.AK_MODE_FUSE_ROM, "ASA must be read in fuse ROM mode"
            return [0xB0, 0xB2, 0xA5]
        if a == mpu.AK_ADDR and r == mpu.AK_HXL:
            return self.mag_block[:n]
        raise OSError(121, "Remote I/O error")


class TestMPU(unittest.TestCase):
    def test_who_am_i_table(self):
        # [RM9250] 4.32 WHO_AM_I = 0x71; [RM6500] 0x70; MPU-9255 0x73; [RM6000] 0x68
        self.assertEqual(mpu.CHIPS[0x71], "mpu9250")
        self.assertEqual(mpu.CHIPS[0x70], "mpu6500")
        self.assertEqual(mpu.CHIPS[0x73], "mpu9255")
        self.assertEqual(mpu.CHIPS[0x68], "mpu6050")
        self.assertEqual(mpu.WHO_AM_I, 0x75)

    def test_s16(self):
        self.assertEqual(mpu.s16(0x40, 0x00), 16384)
        self.assertEqual(mpu.s16(0xC0, 0x00), -16384)
        self.assertEqual(mpu.s16(0xFF, 0xFF), -1)
        self.assertEqual(mpu.s16(0x80, 0x00), -32768)

    def test_decode_flat(self):
        # Flat and still at +-2 g full scale: Z reads +16384 LSB = +1 g
        # ([PS9250] table 2: 16384 LSB/g). Gyro 65.5 LSB = 1 deg/s at +-500 dps.
        block = [0, 0, 0, 0, 0x40, 0x00, 0, 0, 0x00, 0x41, 0xFF, 0xBF, 0, 0]
        r = mpu.decode_motion(block, "mpu9250")
        self.assertEqual(r["accel_g"], [0.0, 0.0, 1.0])
        self.assertAlmostEqual(r["gyro_dps"][0], 65 / 65.5, places=3)
        self.assertAlmostEqual(r["gyro_dps"][1], -65 / 65.5, places=3)
        self.assertEqual(r["temp_c"], 21.0)  # TEMP_OUT 0 -> 21 degC [RM9250] 4.23

    def test_temp_formulas(self):
        self.assertAlmostEqual(mpu.temp_c(3339, "mpu9250"), 3339 / 333.87 + 21, places=6)
        self.assertAlmostEqual(mpu.temp_c(0, "mpu6050"), 36.53)
        self.assertAlmostEqual(mpu.temp_c(-521, "mpu6050"), -521 / 340 + 36.53)

    def test_asa(self):
        # [AK8963] 8.3.11: Hadj = H * ((ASA - 128) * 0.5 / 128 + 1)
        self.assertEqual(mpu.asa_adjust(100, 128), 100)
        self.assertAlmostEqual(mpu.asa_adjust(100, 0xB0), 100 * ((0xB0 - 128) * 0.5 / 128 + 1))

    def test_ak8963_decode(self):
        # little endian: X = 0x0100 = 256 LSB * 0.15 uT; overflow drops the sample
        blk = [0x00, 0x01, 0x00, 0x00, 0x9C, 0xFF, 0x10]  # Z = 0xFF9C = -100, ST2 BITM only
        x, y, z = mpu.decode_ak8963(blk, [128, 128, 128])
        self.assertAlmostEqual(x, 256 * 0.15)
        self.assertEqual(y, 0)
        self.assertAlmostEqual(z, -100 * 0.15)
        self.assertIsNone(mpu.decode_ak8963(blk[:6] + [0x08], [128] * 3))

    def test_mag_axes(self):
        # AK8963 X = accel Y, Y = accel X, Z = -accel Z
        self.assertEqual(mpu.mag_to_accel_frame((1, 2, 3)), (2, 1, -3))

    def test_direct_init_and_read(self):
        bus = FakeBus(block=[0, 0, 0, 0, 0x40, 0, 0, 0, 0, 0, 0, 0, 0, 0],
                      mag_block=[0x00, 0x01, 0, 0, 0, 0, 0x10])
        d = mpu.DirectMPU(bus, 0x68, 0x71)
        self.assertTrue(d.has_mag)
        self.assertEqual(d.asa, [0xB0, 0xB2, 0xA5])
        self.assertIn((0x68, mpu.INT_PIN_CFG, mpu.BYPASS_EN), bus.writes)
        self.assertEqual(bus.ak_mode, mpu.AK_MODE_CONT2_16BIT)
        r = d.read()
        self.assertEqual(r["accel_g"], [0.0, 0.0, 1.0])
        # AK X (256 LSB, ASA 0xB0) lands on accel Y
        self.assertAlmostEqual(r["mag_ut"][1], round(256 * 0.15 * ((0xB0 - 128) * 0.5 / 128 + 1), 2))

    def test_6500_has_no_mag(self):
        d = mpu.DirectMPU(FakeBus(who=0x70, mag=False), 0x68, 0x70)
        self.assertEqual(d.chip, "mpu6500")
        self.assertFalse(d.has_mag)
        self.assertNotIn("mag_ut", d.read())

    def test_tilt(self):
        self.assertEqual(mpu.tilt((0, 0, 1)), (0.0, 0.0))
        p, r = mpu.tilt((math.sin(math.radians(30)), 0, math.cos(math.radians(30))))
        self.assertAlmostEqual(p, 30, places=6)
        p, r = mpu.tilt((0, math.sin(math.radians(-20)), math.cos(math.radians(20))))
        self.assertAlmostEqual(r, -20, places=6)

    def _rot(self, yaw, pitch, roll):
        """World->sensor rotation for a board yawed clockwise (from above) by
        yaw, nose up by pitch, rolled by roll. World frame: x east, y north,
        z up. Returns f(v_world) -> v_sensor."""
        cy, sy = math.cos(math.radians(yaw)), math.sin(math.radians(yaw))
        cp, sp = math.cos(math.radians(pitch)), math.sin(math.radians(pitch))
        cr, sr = math.cos(math.radians(roll)), math.sin(math.radians(roll))
        # sensor axes in world coords: X forward, Y left, Z up, before tilt
        fwd = (sy, cy, 0.0)
        left = (-cy, sy, 0.0)
        up = (0.0, 0.0, 1.0)
        # pitch about left axis (nose up), then roll about the new forward axis
        X = tuple(cp * f + sp * u for f, u in zip(fwd, up))
        Z0 = tuple(-sp * f + cp * u for f, u in zip(fwd, up))
        Y = tuple(cr * l + sr * z for l, z in zip(left, Z0))
        Z = tuple(-sr * l + cr * z for l, z in zip(left, Z0))
        dot = lambda a, b: sum(x * y for x, y in zip(a, b))
        return lambda v: (dot(v, X), dot(v, Y), dot(v, Z))

    def test_heading_tilt_compensated(self):
        field = (0.0, 20.0, -45.0)  # 20 uT north, 45 uT down (mid-latitude US)
        for yaw in (0, 45, 90, 180, 271):
            for pitch, roll in ((0, 0), (25, 0), (0, -30), (15, 20)):
                to_s = self._rot(yaw, pitch, roll)
                acc = to_s((0, 0, 1))  # accelerometer at rest reads +1 g up
                h = mpu.heading(acc, to_s(field))
                self.assertAlmostEqual((h - yaw + 180) % 360 - 180, 0, places=6,
                                       msg=f"yaw {yaw} pitch {pitch} roll {roll}")
        # facing magnetic north, declination 8.5 deg west -> true heading 351.5
        self.assertAlmostEqual(mpu.heading((0, 0, 1), (20, 0, -45), declination=-8.5), 351.5, places=6)

    def test_magcal(self):
        with tempfile.TemporaryDirectory() as d:
            c = mpu.MagCal(os.path.join(d, "cal.json"))
            self.assertFalse(c.calibrated)
            for m in ((10, -30, 5), (60, 20, 45), (35, -5, 25)):
                c.add(m)
            self.assertTrue(c.calibrated)
            self.assertEqual(c.apply((35, -5, 25)), (0.0, 0.0, 0.0))
            c.save()
            self.assertTrue(mpu.MagCal(os.path.join(d, "cal.json")).calibrated)


class TestDHT(unittest.TestCase):
    def test_datasheet_example(self):
        # AM2302 datasheet: 0x028C = 652 -> 65.2 %RH, 0x015F = 351 -> 35.1 degC,
        # checksum 0x02 + 0x8C + 0x01 + 0x5F = 0xEE
        t, rh = dht.decode_frame(bytes([0x02, 0x8C, 0x01, 0x5F, 0xEE]))
        self.assertEqual((t, rh), (35.1, 65.2))

    def test_negative(self):
        # Sign-magnitude: 0x8065 -> -10.1 degC (datasheet example)
        b = [0x02, 0x8C, 0x80, 0x65]
        t, rh = dht.decode_frame(bytes(b + [sum(b) & 0xFF]))
        self.assertEqual(t, -10.1)

    def test_checksum_wraps(self):
        b = [0x03, 0xE8, 0x00, 0xFA]  # 100.0 %RH, 25.0 degC, sum 0x1E5 -> 0xE5
        self.assertTrue(dht.checksum_ok(bytes(b + [0xE5])))
        with self.assertRaises(ValueError):
            dht.decode_frame(bytes(b + [0xE6]))

    def test_out_of_range(self):
        b = [0x03, 0xE9, 0x00, 0xFA]  # 100.1 %RH
        with self.assertRaises(ValueError):
            dht.decode_frame(bytes(b + [sum(b) & 0xFF]))


class TestESP32(unittest.TestCase):
    def test_lines(self):
        self.assertIsNone(esp32.parse_line("ets Jun  8 2016 00:22:57"))
        self.assertIsNone(esp32.parse_line('{"t":"hb"'))
        t, o = esp32.parse_line('{"t":"dht","raw":"028c015fee"}')
        self.assertEqual((t, o["temp_c"], o["humidity_pct"]), ("dht", 35.1, 65.2))
        t, o = esp32.parse_line('{"t":"dht","raw":"028c015fef"}')
        self.assertIn("checksum", o["error"])
        t, o = esp32.parse_line('{"t":"wifi","n":2,"aps":[]}')
        self.assertEqual((t, o["n"]), ("wifi", 2))


class TestHealth(unittest.TestCase):
    def test_throttled(self):
        # 0x50005: under-voltage now + throttled now + both "has occurred" bits
        t = health.decode_throttled(0x50005)
        self.assertTrue(t["under_voltage"] and t["throttled"] and t["under_voltage_ever"] and t["throttled_ever"])
        self.assertFalse(t["freq_capped"])
        self.assertEqual(t["raw"], "0x50005")

    def test_wireless(self):
        txt = ("Inter-| sta-|   Quality        |   Discarded packets\n"
               " face | tus | link level noise |  nwid  crypt   frag  retry   misc | beacon | 22\n"
               " wlan0: 0000   51.  -59.  -256        0      0      0      0     12        0\n")
        self.assertEqual(health.parse_wireless(txt), [{"iface": "wlan0", "quality": 51.0, "signal_dbm": -59.0}])


if __name__ == "__main__":
    unittest.main()
