"""128x64 (or 128x32) I2C OLED, SSD1306 or SH1106, without luma.

Both controllers are driven in page addressing mode (one 128-byte write per
8-pixel row band), which they share. The differences that matter:
  - SH1106 has 132 columns of RAM and most 128-pixel glass starts at
    column 2, so we write from column 2.
  - SSD1306 turns its charge pump on with 8D 14; SH1106 its DC-DC with AD 8B.
    We send both: each chip ignores the other's command (0x14 lands on
    SH1106 as "column high nibble 4", which the per-page column set
    overrides anyway).

Sources: Solomon Systech SSD1306 datasheet rev 1.1 (command table 9-1,
charge pump application note); Sino Wealth SH1106 datasheet V2.3 (commands
1-19).

Telling them apart from the bus is unreliable (neither has an ID
register). auto reads the status byte and picks SH1106 when its low nibble
is 0x8; if the picture is shifted 2 pixels with a noisy stripe on one edge,
set sensors.oled in spectranode.toml.
"""

import os
import time

from . import i2c

W = 128


def init_commands(height, rotate180=False):
    seg = 0xA0 if rotate180 else 0xA1   # segment remap
    com = 0xC0 if rotate180 else 0xC8   # COM scan direction
    return [
        0xAE,                    # display off
        0xD5, 0x80,              # clock divide / oscillator
        0xA8, height - 1,        # multiplex ratio
        0xD3, 0x00,              # display offset
        0x40,                    # start line 0
        0x8D, 0x14,              # SSD1306 charge pump on
        0xAD, 0x8B,              # SH1106 DC-DC on
        0x20, 0x02,              # SSD1306 page addressing mode (SH1106: ignored, page mode only)
        seg, com,
        0xDA, 0x12 if height == 64 else 0x02,  # COM pins configuration
        0x81, 0x7F,              # contrast
        0xD9, 0x22,              # pre-charge
        0xDB, 0x35,              # VCOMH
        0xA4,                    # display RAM
        0xA6,                    # normal (not inverted)
        0xAF,                    # display on
    ]


def to_pages(img, height):
    """PIL '1' image -> list of `height // 8` bytearrays of 128 bytes; bit 0
    of each byte is the top pixel of the band."""
    px = img.load()
    pages = []
    for p in range(height // 8):
        row = bytearray(W)
        y0 = p * 8
        for x in range(W):
            b = 0
            for i in range(8):
                if px[x, y0 + i]:
                    b |= 1 << i
            row[x] = b
        pages.append(row)
    return pages


def guess_kind(status):
    if status is None:
        return "ssd1306"
    return "sh1106" if (status & 0x0F) == 0x08 else "ssd1306"


class OLED:
    def __init__(self, bus, addr, kind, height=64, rotate180=False):
        self.bus, self.addr, self.kind, self.height = bus, addr, kind, height
        self.col0 = 2 if kind == "sh1106" else 0
        self._last = None
        try:
            from smbus2 import i2c_msg
            self._msg = i2c_msg
        except ImportError:
            self._msg = None
        for c in init_commands(height, rotate180):
            self._cmd(c)

    def _cmd(self, *cs):
        for c in cs:
            self.bus.write_byte_data(self.addr, 0x00, c)

    def _data(self, data):
        if self._msg:
            self.bus.i2c_rdwr(self._msg.write(self.addr, bytes([0x40]) + bytes(data)))
            return
        for i in range(0, len(data), 31):  # smbus block writes top out at 32 bytes
            self.bus.write_i2c_block_data(self.addr, 0x40, list(data[i:i + 31]))

    def show(self, img):
        pages = to_pages(img, self.height)
        for p, row in enumerate(pages):
            if self._last and self._last[p] == row:
                continue  # unchanged band, skip the bus traffic
            self._cmd(0xB0 | p, self.col0 & 0x0F, 0x10 | (self.col0 >> 4))
            self._data(row)
        self._last = pages

    def off(self):
        try:
            self._cmd(0xAE)
        except OSError:
            pass


def open_oled(bus_num, cfg, log=print):
    s = cfg["sensors"]
    if s["oled"] == "off":
        return None
    try:
        bus = i2c.open_bus(bus_num)
    except OSError as e:
        log(f"oled: no I2C bus {bus_num} ({e})")
        return None
    addrs = (0x3C, 0x3D) if s["oled_address"] == "auto" else (s["oled_address"],)
    for a in addrs:
        if i2c.kernel_owner(bus_num, a):
            continue
        try:
            status = bus.read_byte(a)
        except OSError:
            continue
        kind = s["oled"] if s["oled"] != "auto" else guess_kind(status)
        try:
            dev = OLED(bus, a, kind, s["oled_height"], s["oled_rotate"] == 2)
        except OSError as e:
            log(f"oled: init at 0x{a:02x} failed: {e}")
            continue
        log(f"oled: {kind} 128x{s['oled_height']} at 0x{a:02x} (status byte 0x{status:02x}, {'set in config' if s['oled'] != 'auto' else 'auto'})")
        return dev
    return None


# ------------------------------------------------------------- drawing

def font(size, bold=False):
    from PIL import ImageFont
    name = "DejaVuSansMono-Bold.ttf" if bold else "DejaVuSansMono.ttf"
    for d in ("/usr/share/fonts/truetype/dejavu", "/usr/share/fonts/TTF"):
        p = os.path.join(d, name)
        if os.path.exists(p):
            return ImageFont.truetype(p, size)
    return ImageFont.load_default()


class Pages:
    """Status pages. Each page is a title and up to 4 lines of 21 chars
    (DejaVu Sans Mono 10 px is 6 px wide)."""

    def __init__(self, height=64):
        self.height = height
        self.f_small, self.f_title = font(10), font(11, True)
        self.i = 0
        self.at = time.time()

    def render(self, pages, page_s):
        from PIL import Image, ImageDraw
        img = Image.new("1", (W, self.height))
        if not pages:
            return img
        if time.time() - self.at >= page_s:
            self.i, self.at = self.i + 1, time.time()
        title, lines = pages[self.i % len(pages)]
        d = ImageDraw.Draw(img)
        d.text((0, 0), title[:17], font=self.f_title, fill=1)
        d.text((W - 24, 1), f"{self.i % len(pages) + 1}/{len(pages)}", font=self.f_small, fill=1)
        d.line([0, 13, W - 1, 13], fill=1)
        rows = (self.height - 15) // 12
        for n, ln in enumerate(lines[:rows]):
            d.text((0, 15 + n * 12), ln[:21], font=self.f_small, fill=1)
        return img
