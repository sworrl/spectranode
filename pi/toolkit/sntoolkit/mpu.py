"""InvenSense MPU-6050 / 6500 / 9250 / 9255 accelerometer + gyro, and the
AK8963 magnetometer inside the 9250/9255.

Sources (register numbers and scale factors below come from these):
  [RM9250]  InvenSense RM-MPU-9250A-00 rev 1.6, MPU-9250 Register Map
  [PS9250]  InvenSense PS-MPU-9250A-01 rev 1.1, MPU-9250 Product Specification
  [RM6500]  InvenSense RM-MPU-6500A-00 rev 2.1, MPU-6500 Register Map
  [RM6000]  InvenSense RM-MPU-6000A-00 rev 4.2, MPU-6000/6050 Register Map
  [AK8963]  AKM MS1356-E-02, AK8963 datasheet
  Linux drivers/iio/imu/inv_mpu6050/ (rpi-6.12.y) for the IIO path.

Two ways in:
  IioMPU     the kernel driver (dtoverlay=i2c-sensor,mpu9250,...) owns the
             chip; values come from /sys/bus/iio/devices/iio:deviceN.
  DirectMPU  smbus register reads; the AK8963 is reached through the MPU's
             I2C bypass (INT_PIN_CFG.BYPASS_EN), which puts it at 0x0C on
             the Pi's own bus.

Both report in the accelerometer's frame: accel in g, gyro in deg/s, temp in
deg C, mag in microtesla.
"""

import glob
import json
import math
import os
import time

from . import i2c

# WHO_AM_I (0x75) values. [RM6000] 4.32 0x68; [RM6500] 4.39 0x70;
# [RM9250] 4.32 0x71; MPU-9255 0x73 (InvenSense MPU-9255 register map, and
# INV_MPU9255_WHOAMI_VALUE in the Linux driver).
WHO_AM_I = 0x75
CHIPS = {0x68: "mpu6050", 0x70: "mpu6500", 0x71: "mpu9250", 0x73: "mpu9255", 0x74: "mpu6515"}
HAS_MAG = {"mpu9250", "mpu9255"}

# Registers, [RM9250] section 3 (same numbers on the 6500; the 6050 has no ACCEL_CONFIG2).
SMPLRT_DIV, CONFIG, GYRO_CONFIG, ACCEL_CONFIG, ACCEL_CONFIG2 = 0x19, 0x1A, 0x1B, 0x1C, 0x1D
INT_PIN_CFG, ACCEL_XOUT_H, USER_CTRL, PWR_MGMT_1, PWR_MGMT_2 = 0x37, 0x3B, 0x6A, 0x6B, 0x6C
BYPASS_EN = 0x02  # INT_PIN_CFG bit 1 [RM9250] 4.15

# Full scale we set: ACCEL_FS_SEL=0 (+-2 g, 16384 LSB/g), GYRO_FS_SEL=1
# (+-500 dps, 65.5 LSB per deg/s). [PS9250] tables 1 and 2.
ACCEL_LSB_PER_G = 16384.0
GYRO_LSB_PER_DPS = 65.5

# AK8963 [AK8963] section 8
AK_ADDR = 0x0C
AK_WIA, AK_WIA_VALUE = 0x00, 0x48
AK_ST1, AK_HXL, AK_ST2, AK_CNTL1, AK_ASAX = 0x02, 0x03, 0x09, 0x0A, 0x10
AK_MODE_POWER_DOWN, AK_MODE_FUSE_ROM = 0x00, 0x0F
AK_MODE_CONT2_16BIT = 0x16   # BIT=1 (16-bit output) | MODE=0110 (continuous, 100 Hz)
AK_UT_PER_LSB = 0.15         # 16-bit output, [AK8963] 6.4.3 (0.15 uT/LSB)
AK_ST2_HOFL = 0x08           # magnetic sensor overflow

G = 9.80665


def s16(hi, lo):
    v = (hi << 8) | lo
    return v - 0x10000 if v & 0x8000 else v


def temp_c(raw, chip):
    """Die temperature. 6500/9250/9255: ((TEMP_OUT - RoomTemp_Offset) /
    Temp_Sensitivity) + 21, sensitivity 333.87 LSB/degC, offset 0 [RM9250]
    4.23 / [PS9250] 3.4.2. 6050: TEMP_OUT/340 + 36.53 [RM6000] 4.18."""
    if chip == "mpu6050":
        return raw / 340.0 + 36.53
    return raw / 333.87 + 21.0


def decode_motion(block, chip):
    """14 bytes from ACCEL_XOUT_H (0x3B..0x48): accel xyz, temp, gyro xyz,
    each big-endian signed 16 bit [RM9250] 4.17-4.19."""
    v = [s16(block[i], block[i + 1]) for i in range(0, 14, 2)]
    return {
        "accel_g": [round(x / ACCEL_LSB_PER_G, 4) for x in v[0:3]],
        "temp_c": round(temp_c(v[3], chip), 2),
        "gyro_dps": [round(x / GYRO_LSB_PER_DPS, 3) for x in v[4:7]],
    }


def asa_adjust(raw, asa):
    """Sensitivity adjustment from the fuse ROM: Hadj = H * (((ASA - 128) *
    0.5) / 128 + 1) [AK8963] 8.3.11."""
    return raw * (((asa - 128) * 0.5) / 128.0 + 1.0)


def decode_ak8963(block, asa):
    """7 bytes from HXL (0x03..0x09): X, Y, Z little-endian signed 16 bit,
    then ST2. Returns (x, y, z) in uT in the AK8963's own axes, or None on
    overflow (ST2.HOFL; |X|+|Y|+|Z| > 4912 uT, data is not valid)."""
    if block[6] & AK_ST2_HOFL:
        return None
    raw = [s16(block[i + 1], block[i]) for i in range(0, 6, 2)]
    return tuple(asa_adjust(r, a) * AK_UT_PER_LSB for r, a in zip(raw, asa))


def mag_to_accel_frame(m):
    """The AK8963 die is rotated against the accel/gyro: X_mag = Y_accel,
    Y_mag = X_accel, Z_mag = -Z_accel ([PS9250] 9.1 orientation figure; the
    Linux driver builds the same mount matrix in inv_mpu_magn_set_orient)."""
    return (m[1], m[0], -m[2])


def tilt(accel):
    """Pitch (positive when the +X end is raised) and roll (positive when
    the +Y edge is raised), degrees, from gravity. Only valid while the
    board is not accelerating."""
    ax, ay, az = accel
    pitch = math.degrees(math.atan2(ax, math.hypot(ay, az)))
    roll = math.degrees(math.atan2(ay, az))
    return pitch, roll


def _dot(a, b):
    return a[0] * b[0] + a[1] * b[1] + a[2] * b[2]


def _cross(a, b):
    return (a[1] * b[2] - a[2] * b[1], a[2] * b[0] - a[0] * b[2], a[0] * b[1] - a[1] * b[0])


def _norm(a):
    n = math.sqrt(_dot(a, a))
    return None if n < 1e-9 else (a[0] / n, a[1] / n, a[2] / n)


def heading(accel, mag, declination=0.0):
    """Tilt-compensated heading of the board's +X axis, degrees clockwise
    from north (true north when declination is set). accel and mag in the
    same right-handed sensor frame. The accelerometer at rest reads +1 g
    straight up, so accel is the 'up' vector.

    north = mag with its vertical part removed; east = north x up; heading
    = atan2(x.east, x.north) for x = the +X axis flattened onto the
    horizontal plane. Returns None when X points (nearly) straight up/down."""
    up = _norm(accel)
    if not up:
        return None
    mh = _norm(tuple(m - _dot(mag, up) * u for m, u in zip(mag, up)))
    x = (1.0, 0.0, 0.0)
    xh = tuple(a - _dot(x, up) * u for a, u in zip(x, up))
    if not mh or math.sqrt(_dot(xh, xh)) < 0.05:
        return None
    east = _cross(mh, up)
    h = math.degrees(math.atan2(_dot(xh, east), _dot(xh, mh)))
    return (h + declination) % 360.0


class MagCal:
    """Hard-iron (offset) and simple per-axis scale calibration from the
    running min/max of what the magnetometer has seen. Saved to disk so it
    survives restarts. Heading is only reported once every axis has swept
    at least MIN_SPAN_UT (turn the board through every orientation once)."""

    MIN_SPAN_UT = 20.0  # Earth's field is 25-65 uT, a full turn spans about twice that

    def __init__(self, path=None):
        self.path = path
        self.lo = [math.inf] * 3
        self.hi = [-math.inf] * 3
        if path and os.path.exists(path):
            try:
                with open(path) as f:
                    d = json.load(f)
                self.lo, self.hi = [float(v) for v in d["min"]], [float(v) for v in d["max"]]
            except (OSError, ValueError, KeyError):
                pass
        self._dirty_at = 0.0

    def add(self, m):
        changed = False
        for i in range(3):
            if m[i] < self.lo[i]:
                self.lo[i], changed = m[i], True
            if m[i] > self.hi[i]:
                self.hi[i], changed = m[i], True
        if changed and self.path and time.time() - self._dirty_at > 30:
            self.save()

    def save(self):
        if not self.path or not self.calibrated:
            return
        self._dirty_at = time.time()
        tmp = self.path + ".tmp"
        try:
            os.makedirs(os.path.dirname(self.path), exist_ok=True)
            with open(tmp, "w") as f:
                json.dump({"min": self.lo, "max": self.hi, "saved": time.time()}, f)
            os.replace(tmp, self.path)
        except OSError:
            pass

    def spans(self):
        return [self.hi[i] - self.lo[i] if self.hi[i] > self.lo[i] else 0.0 for i in range(3)]

    @property
    def calibrated(self):
        return all(s >= self.MIN_SPAN_UT for s in self.spans())

    def apply(self, m):
        sp = self.spans()
        avg = sum(sp) / 3
        return tuple((m[i] - (self.hi[i] + self.lo[i]) / 2) * (avg / sp[i]) for i in range(3))

    def reset(self):
        self.lo, self.hi = [math.inf] * 3, [-math.inf] * 3
        if self.path and os.path.exists(self.path):
            os.remove(self.path)


class DirectMPU:
    """smbus register access. Used when no kernel driver owns the chip."""

    def __init__(self, bus, addr, who):
        self.bus, self.addr, self.who = bus, addr, who
        self.chip = CHIPS.get(who, f"unknown-0x{who:02x}")
        self.driver = "direct"
        self.asa = None
        self._init()

    def _w(self, a, reg, val):
        self.bus.write_byte_data(a, reg, val)

    def _init(self):
        a = self.addr
        self._w(a, PWR_MGMT_1, 0x80)   # H_RESET [RM9250] 4.28
        time.sleep(0.1)
        self._w(a, PWR_MGMT_1, 0x01)   # CLKSEL=1: PLL when ready, else internal 20 MHz
        self._w(a, PWR_MGMT_2, 0x00)   # all axes on
        self._w(a, CONFIG, 0x03)       # DLPF_CFG=3: gyro 41 Hz bandwidth
        self._w(a, SMPLRT_DIV, 0x04)   # 1 kHz / (1 + 4) = 200 Hz
        self._w(a, GYRO_CONFIG, 0x08)  # GYRO_FS_SEL=1 (+-500 dps)
        self._w(a, ACCEL_CONFIG, 0x00) # ACCEL_FS_SEL=0 (+-2 g)
        if self.chip != "mpu6050":
            self._w(a, ACCEL_CONFIG2, 0x03)  # accel DLPF 44.8 Hz
        # Reach the AK8963 (if any) directly: I2C master off, bypass on.
        self._w(a, USER_CTRL, 0x00)
        self._w(a, INT_PIN_CFG, BYPASS_EN)
        time.sleep(0.01)
        self._init_mag()

    def _init_mag(self):
        # Probe by the AK8963's own WIA register, not by WHO_AM_I: some
        # boards sold as 9250 are 6500s, and the other way round.
        if i2c.read_reg(self.bus, AK_ADDR, AK_WIA) != AK_WIA_VALUE:
            return
        self._w(AK_ADDR, AK_CNTL1, AK_MODE_POWER_DOWN)
        time.sleep(0.01)
        self._w(AK_ADDR, AK_CNTL1, AK_MODE_FUSE_ROM)
        time.sleep(0.01)
        self.asa = list(self.bus.read_i2c_block_data(AK_ADDR, AK_ASAX, 3))
        self._w(AK_ADDR, AK_CNTL1, AK_MODE_POWER_DOWN)
        time.sleep(0.01)
        self._w(AK_ADDR, AK_CNTL1, AK_MODE_CONT2_16BIT)
        time.sleep(0.01)

    @property
    def has_mag(self):
        return self.asa is not None

    def read(self):
        out = decode_motion(self.bus.read_i2c_block_data(self.addr, ACCEL_XOUT_H, 14), self.chip)
        if self.asa is not None:
            st1 = self.bus.read_byte_data(AK_ADDR, AK_ST1)
            if st1 & 0x01:  # DRDY
                m = decode_ak8963(self.bus.read_i2c_block_data(AK_ADDR, AK_HXL, 7), self.asa)
                if m is not None:
                    out["mag_ut"] = [round(v, 2) for v in mag_to_accel_frame(m)]
        return out


class IioMPU:
    """Values from the kernel inv-mpu6050 driver's sysfs files."""

    NAMES = ("mpu6050", "mpu6500", "mpu6515", "mpu9150", "mpu9250", "mpu9255")

    def __init__(self, path, name):
        self.path, self.chip, self.driver = path, name, "iio"
        self.who = None
        self.has_mag = os.path.exists(os.path.join(path, "in_magn_x_raw"))
        self._scale = {}

    @classmethod
    def find(cls):
        for d in sorted(glob.glob("/sys/bus/iio/devices/iio:device*")):
            try:
                with open(os.path.join(d, "name")) as f:
                    name = f.read().strip()
            except OSError:
                continue
            if name in cls.NAMES:
                return cls(d, name)
        return None

    def _f(self, n):
        with open(os.path.join(self.path, n)) as f:
            return float(f.read().strip())

    def _sc(self, n):
        if n not in self._scale:
            self._scale[n] = self._f(n)
        return self._scale[n]

    def read(self):
        a = self._sc("in_accel_scale")  # m/s^2 per LSB
        g = self._sc("in_anglvel_scale")  # rad/s per LSB
        accel = [self._f(f"in_accel_{c}_raw") * a / G for c in "xyz"]
        gyro = [math.degrees(self._f(f"in_anglvel_{c}_raw") * g) for c in "xyz"]
        # IIO temperature is (raw + offset) * scale, in milli degC
        t = (self._f("in_temp_raw") + self._sc("in_temp_offset")) * self._sc("in_temp_scale") / 1000
        out = {"accel_g": [round(v, 4) for v in accel], "temp_c": round(t, 2), "gyro_dps": [round(v, 3) for v in gyro]}
        if self.has_mag:
            try:
                # raw stays in AK8963 axes; scale (per axis, ASA included) is gauss
                m = [self._f(f"in_magn_{c}_raw") * self._sc(f"in_magn_{c}_scale") * 100 for c in "xyz"]
                out["mag_ut"] = [round(v, 2) for v in mag_to_accel_frame(m)]
            except OSError:
                pass  # aux bus NACK: the driver returns EIO, skip this sample
        return out


def open_mpu(bus_num, cfg, log=print):
    """Find the MPU: kernel driver first (if bound), then direct probing at
    0x68 / 0x69. Returns None when nothing is attached."""
    s = cfg["sensors"]
    if s["mpu"] == "off":
        return None
    if s["mpu_driver"] in ("auto", "iio"):
        dev = IioMPU.find()
        if dev:
            log(f"mpu: {dev.chip} via kernel driver ({dev.path}), magnetometer: {'yes' if dev.has_mag else 'no'}")
            return dev
        if s["mpu_driver"] == "iio":
            log("mpu: mpu_driver = iio but the kernel driver did not bind; trying direct")
    addrs = (0x68, 0x69) if s["mpu_address"] == "auto" else (s["mpu_address"],)
    try:
        bus = i2c.open_bus(bus_num)
    except OSError as e:
        log(f"mpu: no I2C bus {bus_num} ({e}); is I2C on?")
        return None
    for a in addrs:
        owner = i2c.kernel_owner(bus_num, a)
        if owner:
            log(f"mpu: 0x{a:02x} is owned by kernel driver {owner} but no IIO device appeared; skipping")
            continue
        who = i2c.read_reg(bus, a, WHO_AM_I)
        if who is None:
            continue
        if who not in CHIPS:
            # 0x68 is also where DS3231/DS1307 RTCs live. Only claim it if
            # the reply looks like an InvenSense part.
            log(f"mpu: device at 0x{a:02x} answered WHO_AM_I=0x{who:02x}, not a known MPU; skipping")
            continue
        try:
            dev = DirectMPU(bus, a, who)
        except OSError as e:
            log(f"mpu: init at 0x{a:02x} failed: {e}")
            continue
        log(f"mpu: {dev.chip} (WHO_AM_I 0x{who:02x}) at 0x{a:02x}, direct, magnetometer: {'yes' if dev.has_mag else 'no'}")
        return dev
    return None
