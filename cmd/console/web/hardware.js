'use strict';
// Hardware: a picture and a symbol for every device the station detects or
// knows about. The catalogue (HW_CAT) says what each thing is, its specs
// and its FCC record; hwMatch*() map what's plugged in (USB IDs and
// strings, the LoRa bridge's board name, the Pi's model string, the radio
// programmer's auto-ID) onto it. Photos are local files in hw/ (see
// hw/CREDITS.md and hwphotos.js); nothing is fetched from outside at
// runtime. The outline art is in hwicons.js.

const FCC_IO = (id) => `https://fccid.io/${encodeURIComponent(id)}`;
const FCC_GOV = (id) => `https://apps.fcc.gov/oetcf/eas/reports/ViewExhibitReport.cfm?mode=Exhibits&RequestTimeout=500&calledFromFrame=N&fcc_id=${encodeURIComponent(id)}`;

// status of a catalogue item that isn't plugged in:
//   owned        the station has one (from the station's own notes)
//   supported    the software knows how to use it
//   recommended  worth buying for this station
const HW_GROUPS = [
  ['sdr', 'SDR receivers'], ['lora', 'LoRa'], ['bt', 'Bluetooth'], ['radio', 'Handheld radios'], ['cable', 'Cables'],
  ['board', 'Computers'], ['sensor', 'Pi sensors and parts'], ['antenna', 'Antennas'], ['host', 'Host'],
];

const HW_CAT = [
  // ---------- SDR receivers ----------
  { id: 'rtl-generic', group: 'sdr', icon: 'rtl', status: 'owned', name: 'Generic RTL2832U + R820T dongle', short: 'Generic RTL-SDR',
    maker: 'Unbranded DVB-T TV stick', usb: ['0bda:2838', '0bda:2832'],
    about: 'A cheap TV-tuner stick that turned out to be a very capable receiver. No frequency-stable crystal, so each one needs its own PPM correction.',
    fccNote: 'Receive only, so there is no FCC grant to look up. The photos are from Wikimedia Commons.',
    specs: [['Chip', 'Realtek RTL2832U (USB, 8-bit I/Q ADC)'], ['Tuner', 'Rafael Micro R820T or R820T2'], ['Tunes', 'about 24 – 1766 MHz (no HF without direct sampling)'],
      ['Sample rate', 'up to 3.2 MS/s, about 2.4 MS/s without dropped samples'], ['Reference', '28.8 MHz crystal, often 30–100 ppm off'], ['Antenna jack', 'MCX (some sticks use a TV connector)'], ['Transmit', 'none, receive only']] },
  { id: 'nesdr-smart', group: 'sdr', icon: 'sdrmetal', status: 'owned', name: 'NooElec NESDR SMArt', short: 'NooElec NESDR SMArt',
    maker: 'NooElec', usb: ['0bda:2838'],
    about: 'An RTL-SDR in an aluminium case with a temperature-compensated crystal, so it lands on frequency without a PPM correction.',
    fccNote: 'Receive only: no FCC grant. NooElec’s own photos aren’t licensed for reuse and Commons has none, so only the outline art is shown.',
    specs: [['Chip', 'Realtek RTL2832U'], ['Tuner', 'Rafael Micro R820T2'], ['Tunes', 'about 25 – 1750 MHz'], ['Reference', '0.5 ppm TCXO'],
      ['Antenna jack', 'SMA female'], ['Case', 'aluminium, doubles as a heat sink'], ['Transmit', 'none, receive only']] },
  { id: 'rtlsdr-v3', group: 'sdr', icon: 'sdrmetal', status: 'supported', name: 'RTL-SDR Blog V3', short: 'RTL-SDR Blog V3',
    maker: 'RTL-SDR Blog', usb: ['0bda:2838'], strings: /rtl-?sdr ?blog.*v3|blog v3/i,
    about: 'The usual “good” RTL-SDR: TCXO, SMA, a switchable bias tee for powering an LNA, and HF by direct sampling.',
    fccNote: 'Receive only: no FCC grant.',
    specs: [['Chip', 'Realtek RTL2832U'], ['Tuner', 'Rafael Micro R820T2'], ['Tunes', '24 – 1766 MHz; 0.5 – 28.8 MHz by direct sampling'], ['Reference', '1 ppm TCXO'],
      ['Antenna jack', 'SMA female'], ['Bias tee', '4.5 V, switched in software'], ['Transmit', 'none, receive only']] },
  { id: 'rtlsdr-v4', group: 'sdr', icon: 'sdrmetal', status: 'recommended', name: 'RTL-SDR Blog V4', short: 'RTL-SDR Blog V4',
    maker: 'RTL-SDR Blog', usb: ['0bda:2838'], strings: /blog v4|rtlsdrblog/i,
    about: 'The one to buy for HF: a built-in upconverter gives proper HF reception, which none of this station’s dongles can do today.',
    fccNote: 'Receive only: no FCC grant.',
    specs: [['Chip', 'Realtek RTL2832U'], ['Tuner', 'Rafael Micro R828D with built-in HF upconverter'], ['Tunes', '0.5 – 1766 MHz'], ['Reference', '1 ppm TCXO'],
      ['Antenna jack', 'SMA female'], ['Bias tee', '4.5 V, switched in software'], ['USB', 'USB-C'], ['Transmit', 'none, receive only']] },

  // ---------- LoRa ----------
  { id: 'heltec-v3', group: 'lora', icon: 'lora', status: 'owned', name: 'Heltec WiFi LoRa 32 V3', short: 'Heltec V3',
    maker: 'Heltec Automation', usb: ['10c4:ea60', '303a:1001'], boards: /heltec.*v3|wifi_lora_32_v3/i,
    about: 'An ESP32-S3 board with a Semtech SX1262 LoRa radio and a small OLED. Here it runs the SpectraNode LoRa firmware: Meshtastic receive and relay, sweeps and channel-activity probes on 902–928 MHz.',
    fcc: { id: '2A2GJ-HTIT-WBR2H', grantee: 'Heltec Automation Technology Co., Ltd', grant: '2026-06-03', product: 'WiFi LoRa 32', similar: true,
      note: 'The closest filing I could find, but it’s for the next board: the test sample’s silkscreen reads HTIT-WB32LAF V4.3, the WiFi LoRa 32 V4. The V3 looks nearly the same from outside, so its photos are shown here, labelled. I found no FCC grant for the V3 itself (hardware HTIT-WB32LA).' },
    specs: [['MCU', 'Espressif ESP32-S3FN8, 240 MHz dual core, 8 MB flash'], ['LoRa radio', 'Semtech SX1262, 863–928 MHz version'], ['LoRa power', 'up to about 21 dBm'],
      ['Other radios', 'Wi-Fi 2.4 GHz, Bluetooth LE'], ['Display', '0.96 in 128×64 OLED (SSD1306)'], ['USB', 'USB-C through a CP2102 serial bridge'], ['Antenna', 'U.FL (IPEX) pigtail']] },

  // ---------- Bluetooth ----------
  { id: 'csr8510', group: 'bt', icon: 'bt', status: 'owned', name: 'CSR8510 A10 Bluetooth 4.0 USB adapter', short: 'CSR8510 Bluetooth',
    maker: 'Unbranded (Qualcomm CSR8510 A10 chip)', usb: ['0a12:0001'],
    about: 'A nano USB Bluetooth 4.0 adapter. The kernel reads it as a genuine CSR part (no clone workarounds needed), and the bt_cleanroom module tunes its LE scanning.',
    fcc: { id: '2AZDM-CSR8510', grantee: 'Nebra Ltd', grant: '2021-06-03', product: 'Bluetooth 4.0 USB dongle', similar: true,
      note: 'Unbranded adapters like this one carry no FCC ID. This is Nebra’s grant for a CSR8510 A10 dongle of the same design, shown for reference.' },
    specs: [['Chip', 'Qualcomm (CSR) CSR8510 A10'], ['Bluetooth', '4.0, classic (BR/EDR) and Low Energy'], ['USB', '1.1 full speed, 12 Mbit/s'], ['USB ID', '0a12:0001'], ['Driver', 'btusb']] },

  // ---------- handheld radios ----------
  { id: 'uv5r', group: 'radio', icon: 'handheld', status: 'owned', name: 'Baofeng UV-5R', short: 'UV-5R',
    maker: 'Fujian Nan’an Baofeng Electronics', radio: ['uv5r', 'uv5g', 'uv5gpro', 'uv5rx3', 'gt5r', 'f11', 'uv6', 'kt980hp'],
    about: 'The classic cheap dual-band handheld. The Program page reads and writes it over a K1 USB cable; the Tests page checks the station hears it.',
    fcc: { id: 'ZP5BF-5R', grantee: 'Fujian Nan’an Baofeng Electronics Co., Ltd', grant: '2012-05-21', product: 'Two Way Radio (model BF-5R)',
      note: 'Granted as a Part 90 land-mobile radio for 136–174 MHz. Amateur use needs a licence; FRS and GMRS use isn’t allowed on it.' },
    specs: [['Bands', '136–174 MHz and 400–520 MHz'], ['Power', 'about 4 W high, 1 W low'], ['Channels', '128 memories'], ['Modes', 'FM, wide and narrow'],
      ['Also receives', 'broadcast FM 65–108 MHz'], ['Programming', 'Kenwood K1 two-pin plug, 9600 baud'], ['Battery', '7.4 V Li-ion, about 1800 mAh']] },
  { id: 'bff8hp', group: 'radio', icon: 'handheld', status: 'owned', name: 'BaoFeng BF-F8HP', short: 'BF-F8HP',
    maker: 'BTECH (BaoFeng Tech)', radio: ['bff8hp'],
    about: 'The higher-power UV-5R relative sold in the US by BaoFeng Tech. The user’s radio is from this family; its battery is weak and it drops out on transmit.',
    fcc: { id: '2AGND-F8HP', grantee: 'BTECH (BaoFeng Tech)', grant: '2018-01-18', product: 'Walkie talkie',
      note: 'Re-filed under this ID on 2020-11-25 from the original Baofeng grant ZP5BF-F9V2 (granted 2014-12-22).' },
    specs: [['Bands', '136–174 MHz and 400–520 MHz'], ['Power', '8 W high, 4 W medium, 1 W low'], ['Channels', '128 memories'], ['Programming', 'Kenwood K1 two-pin plug, 9600 baud'], ['Battery', '7.4 V Li-ion, about 2000 mAh']] },
  { id: 'uv82', group: 'radio', icon: 'handheld', status: 'supported', name: 'Baofeng UV-82', short: 'UV-82',
    maker: 'Fujian Nan’an Baofeng Electronics', radio: ['uv82', 'uv82hp', 'uv82x3'],
    about: 'A UV-5R relative with two PTT buttons, one for each VFO. The UV-82HP and Radioddity UV-82X3 use the same programming.',
    fcc: { id: 'ZP5BF-82', grantee: 'Fujian Nan’an Baofeng Electronics Co., Ltd', grant: '2013-12-27', product: 'Dual Band Two Way Radio' },
    specs: [['Bands', '136–174 MHz and 400–520 MHz'], ['Power', 'about 5 W high, 1 W low (maker’s figure)'], ['Channels', '128 memories'], ['Programming', 'Kenwood K1 two-pin plug, 9600 baud']] },
  { id: 'uv5x3', group: 'radio', icon: 'handheld', status: 'supported', name: 'BTECH UV-5X3', short: 'UV-5X3',
    maker: 'BTECH (BaoFeng Tech)', radio: ['uv5x3', 'uv5r3'],
    about: 'A tri-band handheld that adds the 1.25 m (220 MHz) band. The MTC UV-5R-3 answers the same way.',
    fcc: { id: '2AGND-5X3', grantee: 'BTECH (BaoFeng Tech)', grant: '2017-05-03', product: 'Tri-Band FM Amateur Radio' },
    specs: [['Bands', '136–174, 220–260 and 400–520 MHz'], ['Power', 'about 5 W high'], ['Channels', '128 memories'], ['Programming', 'Kenwood K1 two-pin plug, 9600 baud']] },
  { id: 'uv17', group: 'radio', icon: 'handheld', status: 'supported', name: 'Baofeng UV-17 / UV-17 Pro family', short: 'UV-17 family',
    maker: 'Baofeng (and Radioddity rebrands)', radio: ['uv17', 'uv13pro', 'uv17pro', 'uv21prov2', 'uv25', 'uv17progps', 'gm30plus', 'gm30pro', 'gm21', 'uv32', 'uv21progps', 'uv28plus'],
    about: 'Baofeng’s newer family (UV-17, UV-17 Pro and Pro GPS, UV-21 Pro V2, UV-25, UV-28 Plus, UV-32, GM-21, Radioddity GM-30). The programmer talks to them at 115200 or 57600 baud.',
    fccNote: 'This family is sold under many model numbers and I couldn’t tie one FCC grant to it with confidence, so none is shown.',
    specs: [['Bands', 'model dependent; most cover 136–174 and 400–520 MHz, some add airband receive'], ['Programming', 'Kenwood K1 plug or USB-C, 115200 or 57600 baud']] },
  { id: 't801', group: 'radio', icon: 'frs', status: 'owned', name: 'Motorola Talkabout T801', short: 'Talkabout T801',
    maker: 'Motorola Solutions', radio: [],
    about: 'An FRS bubble-pack radio from the Talkabout T800 series, with Bluetooth for the Talkabout app. No licence needed on FRS. It can’t be programmed by cable, so it only shows up on the Tests page.',
    fcc: { id: 'AZ489FT4947', grantee: 'Motorola Solutions, Inc.', grant: '2018-08-21', product: 'Consumer radio 462–467 MHz (T800 series)',
      note: 'The external photos in this filing are labelled T800, and the manual covers the T800 series; the T801 is one of that series’ retail versions, so this is its grant. Fairly sure rather than certain: Motorola doesn’t print the T801 name in the filing. A Class II change on 2022-03-29 added the 467 MHz interstitial channels.' },
    specs: [['Service', 'FRS, channels 1–22 (462 and 467 MHz)'], ['Power', 'up to 2 W on FRS 1–7 and 15–22, 0.5 W on 8–14 (the FRS limits)'], ['Also', 'Bluetooth LE (Talkabout app), NOAA weather receive'],
      ['Licence', 'none needed for FRS']] },

  // ---------- cables ----------
  { id: 'prog-cable', group: 'cable', icon: 'cable', status: 'owned', name: 'USB programming cable (K1 plug)', short: 'Programming cable',
    maker: 'Various (Prolific PL2303, WCH CH340 or FTDI chip)', usb: ['067b:2303', '067b:23a3', '1a86:7523', '0403:6001'],
    about: 'A USB serial adapter moulded into a Kenwood-style two-pin plug. The Program page uses it from the browser; the station itself never touches it.',
    fccNote: 'Accessory with no transmitter: no FCC grant.',
    specs: [['Chips seen', 'PL2303 (067b:2303), CH340 (1a86:7523), FTDI FT232 (0403:6001)'], ['Plug', 'Kenwood K1: 3.5 mm and 2.5 mm'], ['Tip', 'Clone PL2303 chips need an old driver on Windows; CH340 and FTDI just work']] },

  // ---------- computers ----------
  { id: 'rpi3b', group: 'board', icon: 'sbc', status: 'owned', name: 'Raspberry Pi 3 Model B', short: 'Pi 3 B', maker: 'Raspberry Pi', model: /raspberry pi 3 model b(?! plus)/i,
    about: 'The RV roof-pod node runs on one of these.',
    fcc: { id: '2ABCB-RPI32', grantee: 'Raspberry Pi Trading Ltd', grant: '2016-02-26', product: 'Raspberry Pi 3 Model B single board computer' },
    specs: [['SoC', 'Broadcom BCM2837, 4 × Cortex-A53 at 1.2 GHz'], ['Memory', '1 GB'], ['Wireless', '2.4 GHz 802.11n, Bluetooth 4.1'], ['USB', '4 × USB 2.0'], ['Ethernet', '100 Mbit/s'], ['Power', '5 V 2.5 A micro-USB']] },
  { id: 'rpi3bp', group: 'board', icon: 'sbc', status: 'supported', name: 'Raspberry Pi 3 Model B+', short: 'Pi 3 B+', maker: 'Raspberry Pi', model: /raspberry pi 3 model b plus/i,
    fcc: { id: '2ABCB-RPI3BP', grantee: 'Raspberry Pi Trading Ltd', grant: '2018-03-14', product: 'Single board computer' },
    specs: [['SoC', 'Broadcom BCM2837B0, 4 × Cortex-A53 at 1.4 GHz'], ['Memory', '1 GB'], ['Wireless', '2.4 and 5 GHz 802.11ac, Bluetooth 4.2'], ['USB', '4 × USB 2.0'], ['Ethernet', 'Gigabit over USB 2.0 (about 300 Mbit/s)']] },
  { id: 'rpi4b', group: 'board', icon: 'sbc', status: 'owned', name: 'Raspberry Pi 4 Model B', short: 'Pi 4 B', maker: 'Raspberry Pi', model: /raspberry pi 4 model b/i,
    fcc: { id: '2ABCB-RPI4B', grantee: 'Raspberry Pi Trading Ltd', grant: '2019-06-24', product: 'Single board computer' },
    specs: [['SoC', 'Broadcom BCM2711, 4 × Cortex-A72 at 1.5–1.8 GHz'], ['Memory', '1, 2, 4 or 8 GB'], ['Wireless', '2.4 and 5 GHz 802.11ac, Bluetooth 5.0'], ['USB', '2 × USB 3.0, 2 × USB 2.0'], ['Ethernet', 'Gigabit'], ['Power', '5 V 3 A USB-C']] },
  { id: 'rpi5', group: 'board', icon: 'sbc', status: 'supported', name: 'Raspberry Pi 5', short: 'Pi 5', maker: 'Raspberry Pi', model: /raspberry pi 5/i,
    fcc: { id: '2ABCB-RPI5', grantee: 'Raspberry Pi Trading Ltd', grant: '2023-10-18', product: 'Single board computer' },
    specs: [['SoC', 'Broadcom BCM2712, 4 × Cortex-A76 at 2.4 GHz'], ['Memory', '2, 4, 8 or 16 GB'], ['Wireless', '2.4 and 5 GHz 802.11ac, Bluetooth 5.0'], ['USB', '2 × USB 3.0, 2 × USB 2.0'], ['Also', 'PCIe 2.0 x1, real-time clock, power button'], ['Power', '5 V 5 A USB-C']] },
  { id: 'rpiz2w', group: 'board', icon: 'sbczero', status: 'supported', name: 'Raspberry Pi Zero 2 W', short: 'Pi Zero 2 W', maker: 'Raspberry Pi', model: /raspberry pi zero 2/i,
    fcc: { id: '2ABCB-RPIZ2', grantee: 'Raspberry Pi Trading Ltd', grant: '2021-10-28', product: 'Radio module (the Zero 2 W’s RP3A0 package)' },
    specs: [['SoC', 'RP3A0 (BCM2710A1), 4 × Cortex-A53 at 1 GHz'], ['Memory', '512 MB'], ['Wireless', '2.4 GHz 802.11n, Bluetooth 4.2'], ['USB', '1 × micro-USB OTG']] },
  { id: 'rpi0w', group: 'board', icon: 'sbczero', status: 'supported', name: 'Raspberry Pi Zero W', short: 'Pi Zero W', maker: 'Raspberry Pi', model: /raspberry pi zero w/i,
    fcc: { id: '2ABCB-RPI0W', grantee: 'Raspberry Pi Trading Ltd', grant: '2017-02-28', product: 'Single board computer' },
    specs: [['SoC', 'Broadcom BCM2835, 1 × ARM1176 at 1 GHz'], ['Memory', '512 MB'], ['Wireless', '2.4 GHz 802.11n, Bluetooth 4.1'], ['USB', '1 × micro-USB OTG']] },
  { id: 'esp32-devkit', group: 'board', icon: 'esp32', status: 'owned', name: 'ESP32 dev board (WROOM-32)', short: 'ESP32 devkit',
    maker: 'Espressif module on a generic dev board', usb: ['10c4:ea60', '1a86:7523', '1a86:55d4'],
    about: 'A general ESP32 board for the Pi toolkit’s side projects. Its USB serial chip (CP2102 or CH340) is the same one many other boards use, so it can only be guessed from USB.',
    fcc: { id: '2AC7Z-ESPWROOM32', grantee: 'Espressif Systems (Shanghai) Co., Ltd', grant: '2016-11-30', product: 'ESP-WROOM-32 Wi-Fi and Bluetooth module',
      note: 'The grant covers the radio module, which is what carries the FCC ID on these boards.' },
    specs: [['Module', 'ESP-WROOM-32 (ESP32-D0WD, 2 × Xtensa LX6 at 240 MHz)'], ['Wireless', '2.4 GHz 802.11n, Bluetooth 4.2 and LE'], ['USB', 'through a CP2102 or CH340 serial bridge']] },
  { id: 'host', group: 'host', icon: 'server', status: 'owned', name: 'Station host', short: 'Host',
    maker: 'Proxmox VE server (proxmox-host) or any PC', model: /qemu|kvm|standard pc|virtual|vmware|proxmox/i,
    about: 'The hub runs as a virtual machine on a Proxmox server, with the dongles and the Bluetooth adapter passed through by USB port.',
    fccNote: 'A computer, not a radio product: no FCC grant to show.',
    specs: [['Runs', 'hub and node containers (Docker Compose)'], ['USB', 'passed through to the VM by host port']] },

  // ---------- Pi sensors and parts ----------
  { id: 'mpu9250', group: 'sensor', icon: 'imu', status: 'supported', name: 'MPU-9250 / 6500 / 9255 breakout', short: 'MPU-9250 IMU', maker: 'TDK InvenSense chip on a GY-9250 style board',
    about: 'Motion sensor for the antenna pointer and the RV’s heading. The 9250 and 9255 have a magnetometer; the 6500 doesn’t.',
    fccNote: 'A sensor with no radio: no FCC grant. No photo with a GPL-compatible licence was found, so only the outline art is shown.',
    specs: [['Sensors', '3-axis gyro and accelerometer; 9250/9255 add an AK8963 magnetometer'], ['Bus', 'I²C at 0x68 or 0x69, or SPI'], ['Tells them apart', 'WHO_AM_I 0x71 (9250), 0x73 (9255), 0x70 (6500)'], ['Supply', '3.3 V (most boards take 5 V)']] },
  { id: 'am2302', group: 'sensor', icon: 'dht', status: 'supported', name: 'AM2302 (DHT22) temperature and humidity sensor', short: 'AM2302', maker: 'Aosong',
    about: 'The wired version of the DHT22, for the roof pod’s temperature and humidity.',
    fccNote: 'A sensor with no radio: no FCC grant.',
    specs: [['Temperature', '−40 to 80 °C, ±0.5 °C'], ['Humidity', '0–100 %RH, ±2–5 %'], ['Bus', 'single-wire, one reading every 2 s at most'], ['Supply', '3.3–5.5 V']] },
  { id: 'ssd1306', group: 'sensor', icon: 'oled', status: 'supported', name: 'SSD1306 / SH1106 OLED display', short: 'OLED display', maker: 'Generic 0.96 in or 1.3 in module',
    about: 'A small status screen for the Pi node.',
    fccNote: 'A display with no radio: no FCC grant. No photo with a GPL-compatible licence was found.',
    specs: [['Size', '0.96 in 128×64 (SSD1306) or 1.3 in 132×64 (SH1106)'], ['Bus', 'I²C at 0x3C or 0x3D'], ['Colour', 'monochrome']] },
  { id: 'picam', group: 'sensor', icon: 'camera', status: 'supported', name: 'Raspberry Pi camera module', short: 'Pi camera', maker: 'Raspberry Pi',
    about: 'Sky or roof camera for the Pi node.',
    fccNote: 'No radio: no FCC grant. The photo is the v2 module.',
    specs: [['Sensors', 'v1.3 OmniVision OV5647 (5 MP), v2 Sony IMX219 (8 MP), v3 Sony IMX708 (12 MP)'], ['Connector', 'CSI-2 ribbon']] },

  // ---------- antennas ----------
  { id: 'ant1090', group: 'antenna', icon: 'ant1090', status: 'owned', name: '1090 MHz ADS-B antenna (outdoor)', short: '1090 antenna', maker: 'High-gain collinear',
    about: 'A vertical antenna cut for 1090 MHz, mounted outside. It doubled the ADS-B message rate over the indoor setup.',
    fccNote: 'An antenna on its own isn’t certified, so there’s no FCC record. No photo with a GPL-compatible licence was found.',
    specs: [['Tuned for', '1090 MHz (ADS-B), also fine at 978 MHz (UAT)'], ['Polarisation', 'vertical'], ['Mounting', 'outdoors, as high and clear as possible']] },
  { id: 'whip', group: 'antenna', icon: 'whip', status: 'owned', name: 'Telescopic whip on a magnetic base', short: 'DVB-T whip', maker: 'Ships with most RTL dongles',
    about: 'The small antenna that comes in the box. Fine for strong local signals; collapse or extend it to tune roughly.',
    fccNote: 'An antenna on its own isn’t certified, so there’s no FCC record.',
    specs: [['Length', 'about 10–80 cm, telescopic'], ['Connector', 'MCX or TV plug, short thin coax'], ['Best for', 'FM broadcast, NOAA weather, nearby UHF']] },
];

const HW = Object.fromEntries(HW_CAT.map(e => [e.id, e]));
const hwPhotos = (id) => (typeof HW_PHOTOS === 'object' && HW_PHOTOS[id]) || [];

// ---------- matching what's plugged in ----------
const usbId = (u) => `${(u.vendor_id || u.vendor || '').toLowerCase()}:${(u.product_id || u.product || '').toLowerCase()}`;
// An RTL dongle from the scanner (name = "Manufacturer Product") or a USB
// device from node health. Returns {id, conf, note}.
function hwMatchRtl(d, usb) {
  const s = [usb?.manufacturer, usb?.name, d?.name, d?.manufacturer, d?.product].filter(Boolean).join(' ');
  if (/blog v4|r828d/i.test(s)) return { id: 'rtlsdr-v4', conf: 'high', note: 'The USB strings say RTL-SDR Blog V4.' };
  if (/rtl-?sdr ?blog|blog v3/i.test(s)) return { id: 'rtlsdr-v3', conf: 'high', note: 'The USB strings say RTL-SDR Blog.' };
  if (/nooelec|nesdr/i.test(s)) {
    const ours = /NESDR-1090/.test(s);
    return { id: 'nesdr-smart', conf: ours ? 'medium' : 'high', note: ours
      ? 'This dongle’s EEPROM was relabelled here (serial ADSB1090, product NESDR-1090), so USB no longer says which NooElec model it is. The metal case, the TCXO and the 0 ppm it measured all point to a NESDR SMArt (v4 or v5). Fairly sure, not certain: a SMArTee looks the same from outside but adds a bias tee.'
      : 'The USB strings say NooElec NESDR.' };
  }
  return { id: 'rtl-generic', conf: /generic|realtek|rtl283/i.test(s) || !s ? 'high' : 'medium', note: 'USB ID 0bda:2838 with generic strings: a plain RTL2832U stick. The R820T tuner is what rtl_test reports on these.' };
}
function hwMatchUSB(u, ctx = {}) {
  const id = usbId(u);
  if (id === '0bda:2838' || id === '0bda:2832') return hwMatchRtl(null, u);
  if (id === '0a12:0001') return { id: 'csr8510', conf: 'high', note: 'USB ID 0a12:0001 is Cambridge Silicon Radio’s Bluetooth dongle ID, product string CSR8510 A10.' };
  if (['067b:2303', '067b:23a3', '1a86:7523', '0403:6001'].includes(id) && ctx.cable) return { id: 'prog-cable', conf: 'medium', note: 'A USB serial chip used in programming cables.' };
  if (id === '303a:1001' || (id === '10c4:ea60' && ctx.heltec)) return { id: 'heltec-v3', conf: 'medium', note: 'A USB serial bridge of the kind the Heltec V3 uses, with the LoRa bridge reporting a Heltec V3.' };
  if (id === '10c4:ea60' || id === '1a86:7523' || id === '1a86:55d4') return { id: 'esp32-devkit', conf: 'low', note: 'A USB serial bridge (CP2102 or CH340). Most ESP32 boards use one, but so do other gadgets.' };
  return null;
}
function hwMatchBoard(b) {
  if (!b) return null;
  const s = [b.vendor, b.model].filter(Boolean).join(' ');
  for (const e of HW_CAT) if (e.model && e.group === 'board' && e.model.test(s)) return { id: e.id, conf: 'high', note: `The device tree says “${b.model}”.` };
  if (b.virt || HW.host.model.test(s)) return { id: 'host', conf: 'high', note: `Virtual machine: ${s}${b.virt ? ` (${b.virt})` : ''}.` };
  return { id: 'host', conf: 'medium', note: s ? `A PC: ${s}.` : 'A PC.' };
}
function hwMatchRadio(modelId) {
  if (!modelId) return null;
  const e = HW_CAT.find(x => x.radio?.includes(modelId));
  return e ? { id: e.id, conf: 'high', note: 'From the programmer’s auto-ID.' } : null;
}

// ---------- small pieces other pages use ----------
function hwThumb(id, cls = '') {
  const p = hwPhotos(id)[0];
  return p ? h('img', { class: 'hw-thumb ' + cls, src: p.t || p.f, alt: '', loading: 'lazy', decoding: 'async', width: p.tw || null, height: p.th || null }) : null;
}
// A small button with the outline icon (and photo) that opens the detail view.
function hwBadge(id, { key = '', photo = true, label = '', level = 'c' } = {}) {
  const e = HW[id]; if (!e) return null;
  return h('button', { class: 'hw-badge hw-' + level, type: 'button', title: `${e.name}: details and photos`, 'aria-label': `${e.name}: details and photos`,
    onclick: (ev) => { ev.stopPropagation(); openDetail('hw', id, ...(key ? [key] : [])); } },
    hwIcon(e.icon, level), photo ? hwThumb(id) : null, label ? h('span', { class: 'hw-badge-l' }, label) : null);
}
// Keep a badge slot in sync without rebuilding it every poll.
function hwSlot(slot, m, key = '') {
  if (!slot) return;
  const want = m ? `${m.id}|${key}` : '';
  if (slot.dataset.hw === want) return;
  slot.dataset.hw = want;
  slot.replaceChildren(m ? hwBadge(m.id, { key }) : '');
}

// The programmer tells us what it found; remembered in this browser so the
// Hardware page can list the last radio read.
function hwNoteRadio(info) {
  if (!info?.model) return;
  try { localStorage.setItem('sn_hw_radio', JSON.stringify({ model: info.model, modelName: info.modelName || '', firmware: info.firmware || '', at: Date.now() })); } catch { }
}
function hwLastRadio() { try { return JSON.parse(localStorage.getItem('sn_hw_radio') || 'null'); } catch { return null; } }

// Tests page: which handheld is doing the transmitting (kept per browser).
function hwTxRadio() { try { return localStorage.getItem('sn_tx_radio') || ''; } catch { return ''; } }
function hwTxPicker(onchange) {
  const cur = hwTxRadio();
  const opts = HW_CAT.filter(e => e.group === 'radio');
  const card = h('div', { class: 'hw-tx' });
  const paint = (id) => {
    const e = HW[id];
    card.querySelector('.hw-tx-info')?.replaceChildren(...(e ? [hwBadge(id, { level: 'c' }),
      h('div', { class: 'hw-tx-txt' }, h('b', {}, e.name), h('span', { class: 'small muted' },
        [e.specs.find(s => s[0] === 'Power')?.[1], e.fcc ? `FCC ID ${e.fcc.id}` : ''].filter(Boolean).join(' · ')))]
      : [h('span', { class: 'small muted' }, 'Pick the radio you’re keying up. It’s only remembered in this browser, to label your results.')]));
  };
  card.append(h('div', { class: 'row gap wrap tt-opts' }, h('label', {}, h('span', { class: 'small muted' }, 'Your radio (transmitting)'),
    h('select', { onchange: (ev) => { try { localStorage.setItem('sn_tx_radio', ev.target.value); } catch { } paint(ev.target.value); onchange?.(ev.target.value); } },
      h('option', { value: '' }, 'Not set'), ...opts.map(e => h('option', { value: e.id, selected: e.id === cur }, e.name))))),
    h('div', { class: 'hw-tx-info' }));
  paint(cur);
  return card;
}

// ---------- live inventory ----------
const HWL = { sdr: null, usbrec: null, lora: null, errs: {} };
async function hwPoll() {
  const get = async (k, url) => { try { HWL[k] = await api(url); HWL.errs[k] = null; } catch (e) { HWL.errs[k] = e.message; } };
  await Promise.all([get('sdr', 'api/sdr'), get('usbrec', 'api/sdr/usb'), get('lora', 'api/lora/status')]);
}
// Everything detected right now, one entry per physical thing.
function hwInstances() {
  const out = [], ns = nodes(), seenUSB = new Set();
  const healthUSB = [];
  for (const [node, n] of Object.entries(ns)) for (const u of n.health?.payload?.usb || []) healthUSB.push({ node, u });
  const findUSB = (serial) => healthUSB.find(x => x.u.serial && x.u.serial === serial);
  const recs = HWL.usbrec?.dongles || [];
  // RTL dongles, as the scanner sees them
  for (const d of HWL.sdr?.dongles || []) {
    if (/not yet enumerated/i.test(d.name || '')) continue;
    const hu = findUSB(d.serial), u = hu?.u, rec = recs.find(r => r.id === d.id);
    if (hu) seenUSB.add(hu.node + '/' + u.path);
    const m = hwMatchRtl(d, u);
    const bad = d.duty === 'error' || d.worker?.state === 'error';
    out.push({ key: 'rtl:' + d.id, m, title: d.assign?.label || d.name || d.id, sub: d.name,
      status: bad ? ['bad', 'error'] : ['ok', d.duty || 'idle'],
      facts: [['Serial', d.serial], ['Index', d.index], ['USB ID', u ? usbId(u) : '0bda:2838'], ['USB strings', u ? [u.manufacturer, u.name].filter(Boolean).join(' / ') : d.name],
        ['USB port (VM)', rec?.vm_port || u?.path], ['USB port (host)', rec?.host_port], ['Link', u?.speed ? `${u.speed} Mbit/s, asks ${u.max_power || '?'}` : null],
        ['Doing', d.reason ? `${dutyName(d.duty)}: ${d.reason}` : dutyName(d.duty)], ['PPM correction', d.assign?.ppm != null ? String(d.assign.ppm) : null],
        ['USB health', rec ? `${rec.state}${rec.present === false ? ', missing' : ''}` : null]] });
  }
  // LoRa board through its bridge
  const ls = HWL.lora;
  if (ls) {
    const b = ls.board || {};
    const m = /heltec/i.test(b.board || '') ? { id: 'heltec-v3', conf: /v3/i.test(b.board) ? 'high' : 'medium', note: `The board reports itself as ${b.board}.` } : { id: 'heltec-v3', conf: 'low', note: 'The LoRa bridge didn’t say which board it is.' };
    out.push({ key: 'lora:' + (ls.node || 'heltec'), m, title: 'LoRa ' + (ls.node || ''), sub: [b.board, b.radio].filter(Boolean).join(' · '),
      status: ls.connected ? ['ok', 'linked'] : ['bad', 'no link'],
      facts: [['Firmware', b.fw ? `${b.fw} ${b.ver || ''}` : null], ['Board', b.board], ['Radio', b.radio], ['Mesh node', b.node], ['Mode', ls.mode],
        ['Bluetooth', b.ble ? `${b.ble.on ? 'on' : 'off'}${b.ble.connected ? ', client connected' : ''}` : null], ['Link', ls.connected ? 'connected to its bridge' : 'not connected'],
        ['Uptime', b.uptime_s != null ? `${Math.floor(b.uptime_s / 3600)} h ${Math.floor(b.uptime_s % 3600 / 60)} min` : null]] });
  }
  // per node: board, Bluetooth, other USB
  for (const [node, n] of Object.entries(ns)) {
    const hl = n.health?.payload || {}, online = n.status?.payload === 'online';
    const bm = hwMatchBoard(hl.board) || (hl.temp_c != null && hl.throttled ? { id: 'rpi3b', conf: 'low', note: 'A Raspberry Pi (this node-agent doesn’t report the model yet).' } : { id: 'host', conf: 'low', note: 'This node-agent doesn’t report its hardware yet.' });
    const vm = hl.board?.virt ? `${hl.board.vendor || 'virtual'} ${hl.board.virt.toUpperCase()} virtual machine` : '';
    out.push({ key: 'node:' + node, m: bm, title: vm ? `${node}: ${vm}` : hl.board?.model ? `${node}: ${hl.board.model}` : node, sub: hl.hostname,
      status: online ? ['ok', 'online'] : ['bad', 'offline'],
      facts: [['Node', node], ['Host name', hl.hostname], ['Model', [hl.board?.vendor, hl.board?.model].filter(Boolean).join(' ')], ['CPU', hl.board?.cpu ? `${hl.board.cpu} × ${hl.cpus}` : hl.cpus ? `${hl.cpus} cores` : null],
        ['Pi revision', hl.board?.revision], ['Virtual', hl.board?.virt], ['Memory', hl.mem_total_mb ? `${hl.mem_total_mb.toLocaleString()} MB` : null],
        ['SoC temperature', hl.temp_c != null ? `${hl.temp_c.toFixed(1)} °C` : null]] });
    for (const bt of hl.bluetooth || []) {
      const u = (hl.usb || []).find(x => x.path === bt.usb);
      if (u) seenUSB.add(node + '/' + u.path);
      const st = bt.status || {};
      const m = u ? hwMatchUSB(u) : null;
      out.push({ key: `bt:${node}:${bt.name}`, m: m?.id === 'csr8510' ? m : (m || { id: 'csr8510', conf: 'low', note: 'A Bluetooth controller; its USB device wasn’t found.' }),
        title: `Bluetooth ${bt.name}`, sub: u?.name || '', status: st.hci_up === '1' || !st.hci_up ? ['ok', 'up'] : ['warn', 'down'],
        facts: [['Controller', bt.name], ['Address', bt.address], ['USB', u ? `${usbId(u)} · port ${u.path} · ${u.speed} Mbit/s` : bt.usb], ['Driver', [u?.driver, st.driver && `${st.driver} ${st.version || ''}`].filter(Boolean).join(' + ')],
          ['Chip report', st.manufacturer], ['LE scan', st.le_scan_window], ['TX power range', st.tx_power_range_dbm], ['LE advertising sets', st.le_adv_sets], ['Node', node]] });
    }
    for (const u of hl.usb || []) {
      if (seenUSB.has(node + '/' + u.path)) continue;
      const id = usbId(u);
      if (id === '0bda:2838' || id === '0bda:2832') {
        // an RTL dongle the scanner isn't using
        out.push({ key: `usb:${node}:${u.path}`, m: hwMatchRtl(null, u), title: [u.manufacturer, u.name].filter(Boolean).join(' ') || 'RTL dongle', sub: 'not in the scanner’s list', status: ['warn', 'idle'],
          facts: [['Serial', u.serial], ['USB ID', id], ['USB port', u.path], ['Node', node]] });
        continue;
      }
      const m = hwMatchUSB(u, { heltec: /heltec/i.test(ls?.board?.board || ""), cable: true });
      if (!m) continue; // QEMU tablet and the like
      out.push({ key: `usb:${node}:${u.path}`, m, title: [u.manufacturer, u.name].filter(Boolean).join(' ') || HW[m.id].short, sub: `USB ${id}`, status: ['ok', 'present'],
        facts: [['USB ID', id], ['USB strings', [u.manufacturer, u.name].filter(Boolean).join(' / ')], ['Serial', u.serial], ['USB port', u.path], ['Driver', u.driver], ['Node', node]] });
    }
  }
  return out;
}

// ---------- the Hardware page ----------
view('hardware', {
  enter() {
    this.every(async () => { await hwPoll(); this.paint(); }, 5000);
  },
  render() { if (this.on) this.paint(); },
  paint() {
    const host = $('hw-body'); if (!host) return;
    const inst = hwInstances();
    const here = new Set(inst.map(i => i.m.id));
    const radio = hwLastRadio(), rm = radio && hwMatchRadio(radio.model);
    const tx = hwTxRadio();
    const known = HW_CAT.filter(e => !here.has(e.id));
    const errs = Object.entries(HWL.errs).filter(([, v]) => v).map(([k, v]) => `${{ sdr: 'scanner', usbrec: 'USB recovery', lora: 'LoRa bridge' }[k]}: ${v}`);
    const card = (i) => {
      const e = HW[i.m.id];
      return h('button', { class: 'card hw-card clickable', type: 'button', 'data-key': i.key, onclick: () => openDetail('hw', e.id, i.key) },
        h('div', { class: 'hw-art' }, hwIcon(e.icon, 'c'), hwThumb(e.id, 'hw-art-photo')),
        h('div', { class: 'hw-card-txt' },
          h('div', { class: 'hw-card-top' }, h('b', {}, i.title), pill(i.status[1], i.status[0])),
          h('div', { class: 'small' }, e.name, i.m.conf !== 'high' ? h('span', { class: 'muted' }, ` (${i.m.conf === 'medium' ? 'probably' : 'a guess'})`) : ''),
          h('div', { class: 'small muted mono hw-facts' }, i.facts.filter(([, v]) => v != null && v !== '').slice(0, 3).map(([k, v]) => `${k} ${v}`).join(' · ')),
          e.fcc ? h('div', { class: 'small muted' }, `FCC ID ${e.fcc.id}${e.fcc.similar ? ' (a related filing)' : ''}`) : ''));
    };
    const extra = [];
    if (rm) extra.push(h('button', { class: 'card hw-card clickable', type: 'button', onclick: () => openDetail('hw', rm.id) },
      h('div', { class: 'hw-art' }, hwIcon(HW[rm.id].icon, 'c'), hwThumb(rm.id, 'hw-art-photo')),
      h('div', { class: 'hw-card-txt' }, h('div', { class: 'hw-card-top' }, h('b', {}, radio.modelName || HW[rm.id].name), pill('last read', 'info')),
        h('div', { class: 'small muted' }, `Read by the Program page in this browser ${ago(radio.at)}${radio.firmware ? ' · firmware ' + radio.firmware : ''}`))));
    if (tx && HW[tx]) extra.push(h('button', { class: 'card hw-card clickable', type: 'button', onclick: () => openDetail('hw', tx) },
      h('div', { class: 'hw-art' }, hwIcon(HW[tx].icon, 'c'), hwThumb(tx, 'hw-art-photo')),
      h('div', { class: 'hw-card-txt' }, h('div', { class: 'hw-card-top' }, h('b', {}, HW[tx].name), pill('test radio', 'info')),
        h('div', { class: 'small muted' }, 'Picked on the Tests page in this browser.'))));
    host.replaceChildren(
      errs.length ? h('p', { class: 'small tt-warn' }, 'Some sources didn’t answer, so this list may be short: ' + errs.join(' · ')) : '',
      h('h3', { class: 'hw-h' }, `Connected now (${inst.length})`),
      inst.length ? h('div', { class: 'hw-grid' }, ...inst.map(card)) : h('div', { class: 'empty' }, 'Nothing reported yet.'),
      extra.length ? h('h3', { class: 'hw-h' }, 'Radios you use with the station') : '', extra.length ? h('div', { class: 'hw-grid' }, ...extra) : '',
      h('h3', { class: 'hw-h' }, 'Known but not connected'),
      ...HW_GROUPS.map(([g, label]) => {
        const items = known.filter(e => e.group === g);
        if (!items.length) return '';
        return h('section', { class: 'hw-known' }, h('h4', {}, label), h('div', { class: 'hw-mini-grid' }, ...items.map(e =>
          h('button', { class: 'hw-mini clickable', type: 'button', onclick: () => openDetail('hw', e.id) },
            hwIcon(e.icon, 'c'), h('span', { class: 'hw-mini-txt' }, h('b', {}, e.short), h('span', { class: 'small muted' }, { owned: 'you have one', supported: 'supported', recommended: 'recommended' }[e.status] || ''))))));
      }));
  },
});

// ---------- detail view: #d/hw/<id>[/<instance key>] ----------
DETAIL.hw = async (id, key) => {
  const e = HW[id];
  if (!e) throw new Error('not in the hardware catalogue');
  if (key && !HWL.sdr && !HWL.lora) await hwPoll();
  const inst = key ? hwInstances().find(i => i.key === key) : null;
  $('d-title').replaceChildren(h('span', { class: 'hw-dtitle' }, hwIcon(e.icon, 'g'), e.name));
  const photos = hwPhotos(id);
  const main = h('figure', { class: 'hw-main' });
  const show = (p) => {
    main.replaceChildren(h('a', { href: p.f, target: '_blank', rel: 'noopener', title: 'Open the full picture' }, h('img', { src: p.f, alt: `${e.name}: ${p.cap || 'photo'}`, width: p.w, height: p.h, decoding: 'async' })),
      h('figcaption', { class: 'small muted' }, p.cap ? p.cap + ' · ' : '', credit(p)));
    for (const b of gal.children) b.classList.toggle('on', b.dataset.f === p.f);
  };
  const credit = (p) => p.src === 'fcc'
    ? h('span', {}, `FCC ID ${p.fcc} exhibit, `, h('a', { href: p.url, target: '_blank', rel: 'noopener' }, p.exhibit || 'external photos'))
    : h('span', {}, `${p.author}, `, h('a', { href: p.licenceUrl || p.url, target: '_blank', rel: 'noopener' }, p.licence), ', via ', h('a', { href: p.url, target: '_blank', rel: 'noopener' }, 'Wikimedia Commons'));
  const gal = h('div', { class: 'hw-gal', role: 'list' }, ...photos.map(p => h('button', { class: 'hw-gal-b', type: 'button', role: 'listitem', 'data-f': p.f, 'aria-label': 'Show ' + (p.cap || 'photo'), onclick: () => show(p) },
    h('img', { src: p.t || p.f, alt: '', loading: 'lazy', decoding: 'async' }))));
  if (photos.length) show(photos[0]);
  const fcc = e.fcc;
  $('d-body').replaceChildren(
    h('div', { class: 'hw-hero' },
      h('div', { class: 'hw-hero-art' }, hwIcon(e.icon, 'h'), h('div', { class: 'small muted' }, 'Outline art')),
      photos.length ? h('div', { class: 'hw-hero-photo' }, main, photos.length > 1 ? gal : '') : h('div', { class: 'hw-hero-photo hw-nophoto small muted' }, 'No photo that can be shared under a licence compatible with this project was found, so only the outline art is shown.')),
    h('p', {}, e.about || ''),
    h('div', { class: 'd-grid' },
      inst ? section('Live', dl([['Name here', inst.title], ['Status', pill(inst.status[1], inst.status[0])], ...inst.facts]),
        h('p', { class: 'small muted' }, `Identified ${inst.m.conf === 'high' ? 'with confidence' : inst.m.conf === 'medium' ? 'as probably this' : 'as a guess'}: ${inst.m.note}`)) : '',
      section('Specs', dl([['Maker', e.maker], ...e.specs, e.usb ? ['USB IDs', e.usb.join(', ')] : null].filter(Boolean))),
      section(fcc?.similar ? 'FCC (a related filing)' : 'FCC', fcc ? dl([['FCC ID', h('span', {}, h('span', { class: 'mono' }, fcc.id), fcc.similar ? ' ' : '', fcc.similar ? pill('not this exact unit', 'warn') : '')], ['Grantee', fcc.grantee], ['Product', fcc.product], ['Granted', fcc.grant],
        ['Record', h('span', {}, h('a', { href: FCC_GOV(fcc.id), target: '_blank', rel: 'noopener' }, 'FCC'), ' · ', h('a', { href: FCC_IO(fcc.id), target: '_blank', rel: 'noopener' }, 'fccid.io'))]]) : '',
        fcc?.note ? h('p', { class: 'small' }, fcc.note) : '', !fcc ? h('p', { class: 'small' }, e.fccNote || 'No FCC record.') : '')),
    photos.length ? section('Photo credits', h('ul', { class: 'small hw-credits' }, ...photos.map(p => h('li', {}, p.cap ? p.cap + ': ' : '', credit(p),
      p.src === 'fcc' ? ' (a public FCC record; the photos belong to the applicant)' : ''))),
      h('p', { class: 'small muted' }, 'Stored on the station and served from it; nothing is loaded from these sites. Full list in hw/CREDITS.md.')) : '');
};

// The node detail gets the board's picture and what's on its USB ports.
(() => {
  const base = DETAIL.node;
  if (!base) return;
  DETAIL.node = async (name) => {
    await base(name);
    const hl = nodes()[name]?.health?.payload || {};
    const bm = hwMatchBoard(hl.board);
    const rows = (hl.usb || []).map(u => ({ u, m: hwMatchUSB(u, { cable: true }) }));
    $('d-body').prepend(section('Hardware',
      h('div', { class: 'hw-node' }, bm ? hwBadge(bm.id, { key: 'node:' + name, label: HW[bm.id].short }) : '',
        h('div', { class: 'small' }, hl.board ? [hl.board.vendor, hl.board.model].filter(Boolean).join(' ') : 'This node-agent doesn’t report its board yet.', hl.board?.cpu ? h('div', { class: 'muted' }, hl.board.cpu) : '')),
      rows.length ? h('table', { class: 'tbl hw-usb' }, h('thead', {}, h('tr', {}, ...['', 'Device', 'USB ID', 'Port', 'Serial'].map(t => h('th', {}, t)))),
        h('tbody', {}, ...rows.map(({ u, m }) => h('tr', {},
          h('td', {}, m ? hwBadge(m.id, { photo: false, level: 'g' }) : ''),
          h('td', {}, [u.manufacturer, u.name].filter(Boolean).join(' ') || '—', m ? h('div', { class: 'small muted' }, HW[m.id].short) : ''),
          h('td', { class: 'mono' }, usbId(u)), h('td', { class: 'mono' }, u.path), h('td', { class: 'mono' }, u.serial || '—'))))) : ''));
  };
})();

// The LoRa page's receiver card gets the board's picture too.
(() => {
  const h2 = document.querySelector('#v-lora > .card > h2');
  if (h2 && !h2.querySelector('.hw-badge')) { h2.classList.add('hw-h2'); h2.prepend(hwBadge('heltec-v3', { key: 'lora:heltec' })); }
})();
