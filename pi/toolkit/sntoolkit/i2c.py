"""Small I2C layer over smbus2 (preferred) or python3-smbus, plus probing
that never writes to an unknown device."""

import errno
import os


def open_bus(n):
    try:
        from smbus2 import SMBus
    except ImportError:
        from smbus import SMBus
    return SMBus(n)


def kernel_owner(bus, addr):
    """Name of the kernel driver bound to bus/addr, or None. When a driver
    owns an address, user space gets EBUSY and must not touch it."""
    p = f"/sys/bus/i2c/devices/{bus}-{addr:04x}/driver"
    if os.path.islink(p):
        return os.path.basename(os.readlink(p))
    return None


def read_reg(dev, addr, reg):
    """One register byte, or None if nothing answers (NACK / EIO / EREMOTEIO)."""
    try:
        return dev.read_byte_data(addr, reg)
    except OSError as e:
        if e.errno in (errno.EIO, errno.EREMOTEIO, errno.ENXIO, errno.ETIMEDOUT, errno.EBUSY):
            return None
        raise


def present(dev, addr):
    """True if something ACKs a one-byte read at addr. A plain read is what
    i2cdetect -r does; it is safe for the parts we look for (OLED, MPU)."""
    try:
        dev.read_byte(addr)
        return True
    except OSError:
        return False
