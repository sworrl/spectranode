'use strict';
// Outline art for every kind of hardware the station knows (hardware.js).
// Drawn by hand for SpectraNode, GPL-3.0 like the rest of the console.
//
// Three levels, matching the app icon's three sizes:
//   g  glyph   24 x 24 grid, for inline use next to text (16–20 px)
//   c  card    64 x 64 grid, for cards and lists (40–64 px)
//   h  hero    the card drawing plus the small parts (pins, screws, vents),
//              for the detail view (160 px and up)
// One stroke weight everywhere: strokes don't scale with the drawing
// (vector-effect), so a 16 px glyph and a 240 px hero both draw 1.5 px
// lines. Everything is currentColor, so the art follows the theme.
//
// Shapes are a compact list: 'r x y w h rx' rect, 'c cx cy r' circle,
// 'e cx cy rx ry' ellipse, anything else is path data. A trailing '~'
// draws that shape dashed (pin headers, vents).

const HWICON = {
  // generic DVB-T stick: RTL2832U + R820T, MCX jack
  rtl: {
    g: ['r 2 9 5 6 0.5', 'r 7 7.5 13 9 3', 'r 20 10 2.5 4 0.5', 'c 16.5 10 0.6'],
    c: ['r 4 26 12 12 1', 'M7 30h6M7 34h6', 'r 16 22 38 20 7', 'r 54 28.5 5 7 1', 'M59 32h2', 'c 47 27.5 1.3'],
    h: ['M23 30h16M23 34h11', 'M18 39h33', 'c 26 25.5 0.8', 'M61 32c2 0 2.5-2 2.5-4'],
  },
  // aluminium-cased dongle: NooElec NESDR SMArt, RTL-SDR Blog V3/V4, SMA jack
  sdrmetal: {
    g: ['r 1.5 9.5 4 5 0.5', 'r 5.5 8 14 8 1', 'M8 8v8M17 8v8', 'r 19.5 10 2 4 0.3', 'M21.5 12h1.5'],
    c: ['r 2 27 10 10 1', 'M4.5 30.5h5M4.5 33.5h5', 'r 12 21 4 22 1', 'r 16 23 32 18 1', 'r 48 21 4 22 1', 'r 52 27.5 4 9 0.5', 'r 56 29 5 6 0.5', 'M58 29v6M60 29v6'],
    h: ['c 14 24 0.8', 'c 14 40 0.8', 'c 50 24 0.8', 'c 50 40 0.8', 'r 21 27 22 10 1', 'M24 30.5h12M24 33.5h8', 'M16 25.5h32~', 'M16 38.5h32~'],
  },
  // Heltec WiFi LoRa 32 V3: ESP32-S3 + SX1262, 0.96" OLED, U.FL antenna
  lora: {
    g: ['r 2 7 15 10 1', 'r 4 9 7 5 0.5', 'M17 12h2', 'M20.5 3v13', 'r 19.5 16 2 2.5 0.4'],
    c: ['r 6 18 42 28 2', 'r 2 27 4 10 1.5', 'r 12 23 21 14 1', 'r 37 22 8 8 1', 'r 38 37 4 4 0.5', 'M9 20.5h36~', 'M9 43.5h36~', 'M48 37h4c2 0 3-1 3-3V12', 'r 53 6 4 10 2', 'r 52 37 6 6 1'],
    h: ['M15 27h11M15 30h14M15 33h8', 'r 39 24 4 4 0.5', 'r 28 39 7 4 0.5', 'c 9.5 41 0.9', 'c 44.5 41 0.9', 'M53 9h4M53 12h4'],
  },
  // USB nano Bluetooth adapter (CSR8510 A10)
  bt: {
    g: ['r 3 9 7 6 0.5', 'r 10 8 9 8 2.5', 'M13 10l3.5 3-1.75 1.5V9.5l1.75 1.5L13 14'],
    c: ['r 8 26 18 12 1', 'M11 30h4M18 30h4', 'r 26 23 20 18 6', 'M31.5 28.5l7 6-3.5 3V26.5l3.5 3-7 6'],
    h: ['M11 34h12', 'c 42 27 1', 'M28 39h16~'],
  },
  // dual-band handheld (Baofeng UV-5R / BF-F8HP / UV-82 families)
  handheld: {
    g: ['r 8 9 9 13 1.5', 'r 9 2 2.2 7 1.1', 'r 13 7 2 2 0.4', 'r 9.75 11 5.5 3 0.4', 'M10.5 16.5h4M10.5 18.8h4', 'M7 11v4'],
    c: ['r 19 22 26 39 3', 'r 22 3 6 19 3', 'r 35 16 5 6 1', 'r 41 18 3 4 0.8', 'M24 26.5h16', 'r 23 30 18 8 1', 'M25 43h3.5M30.25 43h3.5M35.5 43h3.5M25 47.5h3.5M30.25 47.5h3.5M35.5 47.5h3.5M25 52h3.5M30.25 52h3.5M35.5 52h3.5M25 56.5h3.5M30.25 56.5h3.5M35.5 56.5h3.5', 'r 16 30 3 11 1'],
    h: ['M22 8h6M22 12h6M22 16h6', 'M26 33h8M26 35.5h5', 'c 38 34 1', 'M45 30h2v20h-2', 'M24 24.5h16~'],
  },
  // FRS/GMRS bubble-pack radio (Motorola Talkabout T800 series)
  frs: {
    g: ['r 7 7 11 15 3.5', 'r 9 2 2.6 5.5 1.3', 'r 9.5 9.5 6 3 0.6', 'c 12.5 17 2.5', 'M6 11v4'],
    c: ['r 18 18 28 42 9', 'r 22 4 7 15 3.5', 'r 36 13 6 5 1', 'r 23 24 18 9 2', 'c 32 46 8', 'r 15 29 3 12 1.5'],
    h: ['M27 43.5h10M26 46h12M27 48.5h10', 'M28 37.5h8', 'c 24.5 37.5 1', 'c 39.5 37.5 1', 'M26 28h8M26 30h5', 'M46 26h2.5v24H46'],
  },
  // Raspberry Pi model B (3B, 3B+, 4B, 5)
  sbc: {
    g: ['r 2 5 20 14 1.5', 'M5 7h11~', 'r 8 10.5 5 5 0.5', 'r 18 8 4 4 0.3', 'r 18 13 4 5 0.3'],
    c: ['r 3 12 56 40 3', 'r 9 13.5 34 5 0.5', 'M10.5 16h31~', 'r 19 26 13 13 1', 'r 47 15 15 9 1', 'r 47 27 15 9 1', 'r 46 39 16 11 1', 'c 7 16.5 1.6', 'c 7 47.5 1.6'],
    h: ['c 44 47.5 1.6', 'r 12 49 6 4 0.5', 'r 22 49 10 4 0.5', 'c 37 50 1.5', 'r 35 28 3 9 0.5','M22 29h7M22 32h5', 'M49 18h11M49 21h11M49 30h11M49 33h11', 'M48 42h12'],
  },
  // Raspberry Pi Zero W / Zero 2 W
  sbczero: {
    g: ['r 2 8 20 9 1.5', 'M5 10h12~', 'r 10 12 3.5 3.5 0.3', 'M4.5 17v1.5M15 17v1.5M18.5 17v1.5'],
    c: ['r 3 21 58 24 3', 'r 10 22.5 40 5 0.5', 'M11.5 25h37~', 'r 24 31 10 10 1', 'r 8 42 7 5 0.8', 'r 40 42 5 5 0.8', 'r 48 42 5 5 0.8', 'r 59 28 3 10 0.5', 'c 6.5 24.5 1.4', 'c 6.5 41.5 1.4'],
    h: ['c 57.5 24.5 1.4', 'c 57.5 41.5 1.4', 'M26 34h6M26 37h4', 'r 37 31 6 6 0.5'],
  },
  // ESP32 dev board (DevKitC style, WROOM module)
  esp32: {
    g: ['r 6 2 12 20 1', 'r 8 2 8 8 0.5', 'M9 3.5h1.5v2H12v-2h1.5v2H15', 'r 10.5 20 3 2.5 0.4', 'M4.5 5v14M19.5 5v14'],
    c: ['r 14 6 36 52 2', 'r 19 6 26 25 1', 'M22 9h4v4h4V9h4v4h4V9h4', 'r 21 16 22 13 1', 'M16.5 10v44~', 'M47.5 10v44~', 'r 27 56 10 6 1', 'r 18 48 4 3 0.5', 'r 42 48 4 3 0.5'],
    h: ['M24 20h10M24 23h7', 'r 28 37 8 8 0.8', 'c 32 52 1'],
  },
  // MPU-9250 / 6500 / 9255 breakout (GY-9250 style)
  imu: {
    g: ['r 4 4 16 16 1.5', 'r 9 9 6 6 0.5', 'M6.5 17.5h11~'],
    c: ['r 10 10 44 40 2', 'r 25 20 14 14 1', 'c 28 23 0.9', 'M14 45h36~', 'c 15 15 2', 'c 49 15 2'],
    h: ['M32 27h18', 'M46.5 24.5l3.5 2.5-3.5 2.5', 'M32 27V12', 'M29.5 15.5L32 12l2.5 3.5', 'M18 41h28'],
  },
  // AM2302 (DHT22) wired temperature / humidity sensor
  dht: {
    g: ['r 7 2 10 13 1', 'M9 5h2M13 5h2M9 8h2M13 8h2M9 11h2M13 11h2', 'M10 15v6M12 15v7M14 15v6'],
    c: ['r 20 6 24 32 2', 'c 32 10.5 2', 'M24 16h4M30 16h4M36 16h4M24 21h4M30 21h4M36 21h4M24 26h4M30 26h4M36 26h4M24 31h4M30 31h4M36 31h4', 'M28 38v18M32 38v20M36 38v18'],
    h: ['M27 56v3M32 58v3M37 56v3', 'M20 35h24'],
  },
  // SSD1306 / SH1106 0.96" or 1.3" I2C OLED module
  oled: {
    g: ['r 3 4 18 16 1', 'r 4.5 8 15 9 0.5', 'M9 6h6~'],
    c: ['r 8 10 48 44 2', 'r 11 20 42 26 1', 'r 14 23 36 19 0.5', 'c 24.5 14.5 1.3', 'c 29.5 14.5 1.3', 'c 34.5 14.5 1.3', 'c 39.5 14.5 1.3', 'c 12.5 14.5 1.8', 'c 51.5 14.5 1.8', 'c 12.5 49.5 1.8', 'c 51.5 49.5 1.8'],
    h: ['M17 27h14M17 31h22M17 35h10', 'M26 46v4h12v-4'],
  },
  // Raspberry Pi camera module with CSI ribbon
  camera: {
    g: ['r 6 3 12 11 1', 'c 12 8 2.5', 'M8 14v8M16 14v8'],
    c: ['r 16 8 32 30 2', 'c 32 21 7', 'c 32 21 3.5', 'r 22 38 20 4 0.5', 'M24 42v18M40 42v18M24 60h16', 'c 19.5 11.5 1.3', 'c 44.5 11.5 1.3'],
    h: ['c 19.5 34.5 1.3', 'c 44.5 34.5 1.3', 'M28 46h8M28 50h8M28 54h8'],
  },
  // outdoor 1090 MHz collinear (ADS-B)
  ant1090: {
    g: ['r 10.5 2 3 15 1.5', 'M12 17v3', 'M7 20h10', 'r 11 20 2 2.5 0.3'],
    c: ['r 29 3 6 45 3', 'M32 48v5', 'M20 53h24', 'r 29 53 6 7 1', 'M32 60v3'],
    h: ['M29 14h6M29 25h6M29 36h6', 'M24 53l-4 5M40 53l4 5', 'c 32 6 0.8'],
  },
  // telescopic whip on a magnetic base (the stock DVB-T antenna)
  whip: {
    g: ['M12 3v9', 'r 11 12 2 6 0.5', 'r 7 18 10 3 1.5', 'M17 19.5c2 0 3 1 4 3'],
    c: ['M32 5v15', 'c 32 4 1.3', 'r 30.5 20 3 14 1', 'r 30 34 4 16 1', 'r 20 50 24 8 4', 'M44 54c6 0 10 2 13 7'],
    h: ['M22 54h20', 'M30.5 27h3M30 42h4'],
  },
  // the host: a server running the station (Proxmox VM or bare metal)
  server: {
    g: ['r 3 5 18 6 1', 'r 3 13 18 6 1', 'c 6 8 0.6', 'c 6 16 0.6', 'M11 7v2M14 7v2M17 7v2M11 15v2M14 15v2M17 15v2'],
    c: ['r 6 14 52 15 2', 'r 6 35 52 15 2', 'c 12 21.5 1.4', 'c 12 42.5 1.4', 'M24 18v7M29 18v7M34 18v7M39 18v7M24 39v7M29 39v7M34 39v7M39 39v7', 'M46 21.5h7M46 42.5h7'],
    h: ['c 16 21.5 1', 'c 16 42.5 1', 'M10 55h44', 'M14 50v5M50 50v5'],
  },
  // USB programming cable (PL2303 / CH340 / FTDI to Kenwood K1 plug)
  cable: {
    g: ['r 2 3 5 6 0.5', 'M7 6c8 0 3 12 10 12', 'r 16 15 6 6 1', 'M18 21v2M20.5 21v1.5'],
    c: ['r 4 10 12 10 1', 'M6 13.5h8M6 16.5h8', 'M16 15h4', 'r 20 11 8 8 2', 'M28 15c14 0 6 32 18 32', 'r 44 40 12 14 2', 'M48 54v6M53 54v5'],
    h: ['M22 14h4M22 16.5h4', 'M47 44h6'],
  },
  // anything else on USB
  usb: {
    g: ['r 3 9 6 6 0.5', 'r 9 7 12 10 2', 'M12 12h6'],
    c: ['r 6 26 14 12 1', 'M9 30h8M9 34h8', 'r 20 22 36 20 4', 'M28 32h20'],
    h: ['M28 36h12', 'c 50 27 1'],
  },
};

// hwIcon('rtl', 'c') -> <svg>. level g | c | h; cls adds classes.
function hwIcon(type, level = 'c', cls = '') {
  const d = HWICON[type] || HWICON.usb;
  const box = level === 'g' ? 24 : 64;
  const shapes = level === 'g' ? d.g : level === 'h' ? [...d.c, ...(d.h || [])] : d.c;
  const NS = 'http://www.w3.org/2000/svg';
  const svg = document.createElementNS(NS, 'svg');
  svg.setAttribute('viewBox', `0 0 ${box} ${box}`);
  svg.setAttribute('class', `hwi hwi-${level}${cls ? ' ' + cls : ''}`);
  svg.setAttribute('aria-hidden', 'true');
  svg.setAttribute('focusable', 'false');
  for (let s of shapes) {
    const dashed = s.endsWith('~');
    if (dashed) s = s.slice(0, -1);
    const [k, ...n] = s.split(' ');
    let el;
    if (k === 'r') {
      el = document.createElementNS(NS, 'rect');
      ['x', 'y', 'width', 'height', 'rx'].forEach((a, i) => n[i] != null && el.setAttribute(a, n[i]));
    } else if (k === 'c') {
      el = document.createElementNS(NS, 'circle');
      ['cx', 'cy', 'r'].forEach((a, i) => el.setAttribute(a, n[i]));
    } else if (k === 'e') {
      el = document.createElementNS(NS, 'ellipse');
      ['cx', 'cy', 'rx', 'ry'].forEach((a, i) => el.setAttribute(a, n[i]));
    } else {
      el = document.createElementNS(NS, 'path');
      el.setAttribute('d', s);
    }
    if (dashed) el.setAttribute('class', 'hwi-dash');
    svg.append(el);
  }
  return svg;
}
