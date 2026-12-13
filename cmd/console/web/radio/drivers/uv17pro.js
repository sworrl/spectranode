// SPDX-License-Identifier: GPL-3.0-or-later
// Baofeng UV-17Pro family: UV-17Pro, UV-17ProGPS, UV-5R Mini, UV-5G Mini,
// 5RM, UV-5RM Plus, K5-Plus, UV-5RH, UV-17R-Plus, UV-21ProV2, UV-21ProGPS,
// UV-25, UV-28Plus, UV-32, GM-5RH, GM-21, BF-F8HP-PRO, K6, Radioddity GM-30
// Plus/Pro, UV-5G Plus, MaxTalker P15/MT-5RM. 115200 8N1, a "PROGRAM..."
// ident, then F/M/SEND magics, 0x40 blocks with the "CO 7"-style XOR
// scrambling on the wire.
// Ported from CHIRP chirp/drivers/baofeng_uv17Pro.py, Copyright 2023
// Sander van der Wel <svdwel@icloud.com>, with the work of Jim Unroe KC9HI
// and the CHIRP contributors.
// JavaScript port Copyright 2026 sworrl.
//
// This program is free software: you can redistribute it and/or modify it
// under the terms of the GNU General Public License as published by the Free
// Software Foundation, either version 3 of the License, or (at your option)
// any later version. It is distributed WITHOUT ANY WARRANTY; see
// <https://www.gnu.org/licenses/>.

'use strict';

import { parse, pyFormat } from '../bitwise.js';
import {
  BAOFENG_DTCS, CHARSET_ALPHANUMERIC, CHARSET_ASCII, TONES, newMemory, powerLevel, parseFreq, formatFreq,
  inRange, isSplit, splitToneDecode, splitToneEncode,
} from '../model.js';
import {
  RadioError, noContact, bytes, hex, ascii, concat, eqBytes, progress, cleanBuffer, rawrecv, rawsend,
  listSetting, intSetting, boolSetting, strSetting, field, readSettings, writeSettings, schemaOf, memChanged,
  finishMemory, formatFreqBcd, setDigits, sleep,
} from './common.js';

// ---------- idents and magics ----------
const B = (s) => bytes(s);
const MSTRING_UV17L = B('PROGRAMBFNORMALU');
const MSTRING_UV17PROGPS = B('PROGRAMCOLORPROU');
const MSTRING_GM5RH = B('PROGRAMBFGMRS05U');
const MSTRING_BFF8HPPRO = B('PROGRAMBF5RTECHU');
const MSTRING_BFK6 = B('PROGRAMBF-K6PROU');
const MSTRING_UV5GMINI = B('PROGRAMGMRS5RMIU');
const SEND_BASE = bytes(0x53, 0x45, 0x4E, 0x44, 0x21, 0x05, 0x0D, 0x01, 0x01, 0x01, 0x04, 0x11, 0x08, 0x05, 0x0D, 0x0D, 0x01, 0x11, 0x0F, 0x09, 0x12, 0x09, 0x10, 0x04, 0x00);
const SEND_5RMPLUS = bytes(0x53, 0x45, 0x4E, 0x44, 0x13, 0x0F, 0x0D, 0x13, 0x0E, 0x0E, 0x0E, 0x0D, 0x0A, 0x0E, 0x0E, 0x02, 0x0F, 0x08, 0x04, 0x11, 0x0C, 0x00, 0x0D, 0x0E, 0x00);
const SEND_F8HPPRO = bytes(0x53, 0x45, 0x4E, 0x44, 0x12, 0x0D, 0x0A, 0x0A, 0x10, 0x03, 0x0D, 0x02, 0x11, 0x0C, 0x12, 0x0A, 0x11, 0x06, 0x04, 0x0E, 0x02, 0x09, 0x0D, 0x00, 0x00);
const MAGICS_BASE = [[bytes(0x46), 16], [bytes(0x4D), 15], [SEND_BASE, 1]];
const MAGICS_GPS = [[bytes(0x46), 16], [bytes(0x4D), 7], [SEND_BASE, 1]];
const MAGICS_5RMPLUS = [[bytes(0x46), 16], [bytes(0x4D), 15], [SEND_5RMPLUS, 1]];
const MAGICS_F8HPPRO = [[bytes(0x46), 16], [bytes(0x4D), 6], [SEND_F8HPPRO, 1]];
const MAGICS_K6 = [[bytes(0x46), 16]];

export const DTMF_CHARS = [...'0123456789ABCD*#'];
const NUMERIC_CHARS = [...'0123456789'];

const LIST_AB = ['A', 'B'];
const LIST_BANDWIDTH = ['Wide', 'Narrow'];
const LIST_HANGUPTIME = [3, 4, 5, 6, 7, 8, 9, 10].map(x => `${x} s`);
const LIST_SIDE_TONE = ['Off', 'KB Side Tone', 'ANI Side Tone', 'KB + ANI Side Tone'];
const LIST_PTTID = ['Off', 'BOT', 'EOT', 'Both'];
const LIST_TIMEOUT_ALARM = ['Off', ...Array.from({ length: 10 }, (_, i) => `${i + 1} sec`)];
const LIST_PILOT_TONE = ['1000 Hz', '1450 Hz', '1750 Hz', '2100 Hz'];
const LIST_WORKMODE = ['Frequency', 'Channel'];
const LIST_SCANMODE = ['Time', 'Carrier', 'Search'];
const LIST_ALARMMODE = ['Local', 'Send Tone', 'Send Code'];
const LIST_QT_SAVEMODE = ['Both', 'RX', 'TX'];
const LIST_RPT_TAIL_CLEAR = Array.from({ length: 11 }, (_, i) => `${i * 100} ms`);
const LIST_VOX_DELAY_TIME = Array.from({ length: 16 }, (_, i) => `${500 + i * 100} ms`);
const LIST_VOX_LEVEL = ['Off', ...Array.from({ length: 9 }, (_, i) => String(i + 1))];
const LIST_VOX_LEVEL_ALT = Array.from({ length: 9 }, (_, i) => String(i + 1));
const LIST_GPS_MODE = ['GPS', 'Beidou', 'GPS + Beidou'];
const LIST_GPS_TIMEZONE = Array.from({ length: 25 }, (_, i) => String(i - 12));
const LIST_SHIFTS = ['Off', '+', '-'];
const LIST_OFF_AB = ['Off', ...LIST_AB];
const LIST_POWERON_TONE = ['Off', 'Tone', 'Voice'];
const LIST_LCD_CONTRAST = ['1', '2', '3', '4', '5'];
const LIST_MODES = ['Factory mode', 'FCC amateur', 'IC amateur', 'CE amateur', 'Indonesian amateur', 'Chinese amateur'];
const KEY_NAME_TO_CODE = { 'FM': 0x07, 'Scan': 0x1C, 'Search': 0x1D, 'Vox': 0x2D, 'TX Power': 0x0A, 'NOAA': 0x0C, 'Zone Select': 0x34, 'Monitor': 0x05, 'Alarm': 0x03, 'Scan Edit': 0x35 };
const KEY_CODE_TO_INDEX = new Map(Object.values(KEY_NAME_TO_CODE).map((c, i) => [c, i]));

const GMRS_LOW = [462562500, 462587500, 462612500, 462637500, 462662500, 462687500, 462712500];
const GMRS_HHONLY = [467562500, 467587500, 467612500, 467637500, 467662500, 467687500, 467712500];
const GMRS_HIRPT = [462550000, 462575000, 462600000, 462625000, 462650000, 462675000, 462700000, 462725000];
const ALL_GMRS_FREQS = [...GMRS_LOW, ...GMRS_HHONLY, ...GMRS_HIRPT];

// ---------- GB2312 (EUC-CN) for code names, bank names, station ID ----------
let gbEnc = null;
function gbDecoder() { return new TextDecoder('gbk', { fatal: true }); }
function gbBuild() {
  if (gbEnc) return gbEnc;
  gbEnc = new Map();
  const dec = gbDecoder();
  for (let a = 0xA1; a <= 0xF7; a++) for (let b = 0xA1; b <= 0xFE; b++) {
    try { const s = dec.decode(Uint8Array.of(a, b)); if (s.length === 1 && !gbEnc.has(s)) gbEnc.set(s, [a, b]); } catch { /* unassigned */ }
  }
  return gbEnc;
}
export const CHARSET_GB2312 = (() => {
  let s = CHARSET_ASCII;
  try { const dec = gbDecoder(); for (let x = 0xB0; x < 0xD7; x++) for (let y = 0xA1; y < 0xFF; y++) s += dec.decode(Uint8Array.of(x, y)); }
  catch { /* no GBK decoder in this runtime: ASCII only */ }
  return s;
})();
export function gbDecode(bytesIn) {
  for (let i = 0; i < bytesIn.length; i++) {
    const c = bytesIn[i];
    if (c < 0x80) continue;
    const d = bytesIn[i + 1];
    if (!(c >= 0xA1 && c <= 0xF7 && d >= 0xA1 && d <= 0xFE)) throw new Error("'gb2312' codec can't decode bytes");
    i++;
  }
  return gbDecoder().decode(bytesIn);
}
export function gbEncode(str) {
  const out = [];
  for (const ch of str) {
    const c = ch.codePointAt(0);
    if (c < 0x80) { out.push(c); continue; }
    const pair = gbBuild().get(ch);
    if (!pair) throw new Error(`'gb2312' codec can't encode character '${ch}'`);
    out.push(...pair);
  }
  return Uint8Array.from(out);
}
const pyStrip = (s) => s.replace(/^[\s\x1c-\x1f\x85]+|[\s\x1c-\x1f\x85]+$/g, '');

// ---------- the scrambling ----------
const ENCRYPT_SYMBOLS = ['BHT ', 'CO 7', 'A ES', ' EIY', 'M PQ', 'XN Y', 'RVB ', ' HQP', 'W RC', 'MS N', ' SAT', 'K DH',
  'ZO R', 'C SL', '6RB ', ' JCG', 'PN V', 'J PK', 'EK L', 'I LZ'].map(B);
export function crypt(symbolIndex, buffer) {
  const sym = ENCRYPT_SYMBOLS[symbolIndex];
  const out = new Uint8Array(buffer.length);
  let i1 = 0;
  for (let i2 = 0; i2 < buffer.length; i2++) {
    const k = sym[i1], b = buffer[i2];
    const enc = k !== 32 && b !== 0 && b !== 255 && b !== k && b !== (k ^ 255);
    out[i2] = enc ? b ^ k : b;
    i1 = (i1 + 1) % 4;
  }
  return out;
}

// ---------- memory format ----------
const MEM_OBJ = `
    struct memory_obj {
      lbcd rxfreq[4];
      lbcd txfreq[4];
      ul16 rxtone;
      ul16 txtone;
      u8 scode;
      u8 pttid;
      u8 unknown7:2,
         scramble:2,
         unknown8:2,
         lowpower:2;
      u8 unknown1:1,
         wide:1,
         sqmode:2,
         bcl:1,
         scan:1,
         unknown2:1,
         fhss:1;
      u8 unknown3;
      u8 unknown4;
      u8 unknown5;
      u8 unknown6;
      char name[12];
      };
    `;
const COMMON_DEFNS = `
    struct vfo_entry {
      u8 freq[8];
      ul16 rxtone;
      ul16 txtone;
      u8 unknown0;
      u8 bcl;
      u8 sftd:3,
         scode:5;
      u8 unknown1;
      u8 lowpower;
      u8 unknown2:1,
         wide:1,
         unknown3:5,
         fhss:1;
      u8 unknown4;
      u8 step;
      u8 offset[6];
      u8 unknown5[2];
      u8 sqmode;
      u8 unknown6[3];
      };
    struct ani_obj {
      u8 code[5];
      u8 unknown[1];
      u8 unused1:6,
         aniid:2;
      u8 dtmfon;
      u8 dtmfoff;
      u8 separatecode;
      u8 groupcallcode;
    };
    `;
const SETTINGS_BASE = `
    struct settings_obj {
      u8 squelch;
      u8 savemode;
      u8 vox;
      u8 backlight;
      u8 dualstandby;
      u8 tot;
      u8 beep;
      u8 voicesw;
      u8 voice;
      u8 sidetone;
      u8 scanmode;
      u8 pttid;
      u8 pttdly;
      u8 chadistype;
      u8 chbdistype;
      u8 bcl;
      u8 autolock;
      u8 alarmmode;
      u8 alarmtone;
      u8 unknown1;
      u8 tailclear;
      u8 rpttailclear;
      u8 rpttaildet;
      u8 roger;
      u8 a_or_b_selected; // a=0, b=1
      u8 fmenable;
      u8 chbworkmode:4,
         chaworkmode:4;
      u8 keylock;
      u8 powerondistype;
      u8 tone;
      u8 unknown4[2];
      u8 voxdlytime;
      u8 menuquittime;
      u8 bluetooth;
      u8 unknown5;
      u8 dispani;
      u8 unknown11[3];
      u8 totalarm;
      u8 unknown6[2];
      u8 ctsdcsscantype;
      ul16 vfoscanmin;
      ul16 vfoscanmax;
      u8 gpsw;
      u8 gpsmode;
      u8 key1short;
      u8 unknown7;
      u8 key2short;
      u8 unknown8[2];
      u8 rstmenu;
      u8 singlewatch;
      u8 hangup;
      u8 voxsw;
      u8 gpstimezone;
      u8 unknown10;
      u8 inputdtmf;
      u8 gpsunits;
      u8 pontime;
    };
    `;
const SETTINGS_F8HPPRO = `
    struct settings_obj {
      u8 squelch;
      u8 savemode;
      u8 vox;
      u8 backlight;
      u8 dualstandby;
      u8 tot;
      u8 beep;
      u8 voicesw;
      u8 voice;
      u8 sidetone;
      u8 scanmode;
      u8 pttid;
      u8 pttdly;
      u8 chadistype;
      u8 chbdistype;
      u8 bcl;
      u8 autolock;
      u8 alarmmode;
      u8 alarmtone;
      u8 unknown1;
      u8 tailclear;
      u8 rpttailclear;
      u8 rpttaildet;
      u8 roger;
      u8 a_or_b_selected; // a=0, b=1
      u8 fmenable;
      u8 chbworkmode:4,
         chaworkmode:4;
      u8 keylock;
      u8 powerondistype;
      u8 tone;
      u8 unknown4[2];
      u8 voxdlytime;
      u8 menuquittime;
      u8 unknown5[2];
      u8 dispani;
      u8 unknown11[2];
      u8 skdisable;
      u8 totalarm;
      u8 zn8linkd:1,
         zn7linkd:1,
         zn6linkd:1,
         zn5linkd:1,
         zn4linkd:1,
         zn3linkd:1,
         zn2linkd:1,
         zn1linkd:1;
      u8 unknown6:6,
         zn10linkd:1,
         zn9linkd:1;
      u8 ctsdcsscantype;
      ul16 vfoscanmin;
      ul16 vfoscanmax;
      u8 gpsw;
      u8 gpsmode;
      u8 key1short;
      u8 key1long;
      u8 key2short;
      u8 key2long;
      u8 unknown8;
      u8 rstmenu;
      u8 singlewatch;
      u8 hangup;
      u8 voxsw;
      u8 gpstimezone;
      u8 lnkzones;
      u8 inputdtmf;
      u8 gpsunits;
      u8 pontime;
      char stationid[8];
    };
    `;
const SETTINGS_K6 = `
    struct settings_obj {
      u8 squelch;
      u8 savemode;
      u8 vox;
      u8 backlight;
      u8 dualstandby;
      u8 tot;
      u8 beep;
      u8 voicesw;
      u8 voice;
      u8 sidetone;
      u8 scanmode;
      u8 pttid;
      u8 pttdly;
      u8 chadistype;
      u8 chbdistype;
      u8 bcl;
      u8 autolock;
      u8 alarmmode;
      u8 alarmtone;
      u8 tdr_tx;
      u8 tailclear;
      u8 rpttailclear;
      u8 rpttaildet;
      u8 roger;
      u8 a_or_b_selected; // a=0, b=1
      u8 fmenable;
      u8 chbworkmode:4,
         chaworkmode:4;
      u8 keylock;
      u8 unknown2:4,
         powerontone:2,
         powerondistype:2;
      u8 tone;
      u8 unknown4[2];
      u8 voxdlytime;
      u8 menuquittime;
      u8 unknown5[2];
      u8 dispani;
      u8 unknown11[3];
      u8 totalarm;
      u8 lcdcontrast;
      u8 invertlcd;
      u8 ctsdcsscantype;
      ul16 vfoscanmin;
      ul16 vfoscanmax;
      u8 fminterrupt;
      u8 txdisable;
      u8 key1short;
      u8 key1long;
      u8 key2short;
      u8 unknown8[2];
      u8 rstmenu;
      u8 singlewatch;
      u8 hangup;
      u8 voxsw;
      u8 gpstimezone;
      u8 pwronpwdsw;
      u8 pwronpwd[3];
      char stationid[16];
    };
    `;
const MEM_FORMAT = `
    struct memory_obj memory[%(mems)i];

    #seekto 0x8000;
    struct {
      struct vfo_entry a;
      struct vfo_entry b;
    } vfo;

    struct settings_obj settings;
    #seekto 0x%(ani)X;
    struct ani_obj ani;

    #seekto 0x%(pttid)04X;
    struct {
      u8 code[5];
      char name[10];
      u8 unused;
    } pttid[20];

    struct {
      u8 unknown32[32];
      u8 code[16];
    } upcode;

    struct {
      u8 code[16];
    } downcode;
    `;
const END_BASE = `
    #seekto 0x%(names)04X;
    struct {
      char name[16];
    } bank_name[10];
    `;
const END_K6 = `
    #seekto 0x83C0;
    struct {
      u8 unknown1:4,
         modetype:4;
      u8 tx_220mhz;
      u8 unknown2;
      u8 tx_520mhz;
      u8 rx_am;
    } modes;
    `;
const END_MINI = `
    // #seekto 0x8220;
    struct {
      u8 unknown1[32];
    } modes;
    `;

// ---------- models (CHIRP registration order) ----------
const AIRBAND = [108000000, 135999999], VHF = [136000000, 174000000], VHF2 = [200000000, 260000000], UHF = [400000000, 520000000], UHF2 = [350000000, 390000000];
const MODES = ['NFM', 'FM'];
const UV21_BANDS = [[108000000, 135999999], [136000000, 174000000], [220000000, 260000000], [350000000, 390000000], [400000000, 479999999], [480000000, 520000000]];
const SCODE20 = Array.from({ length: 20 }, (_, i) => String(i + 1));
const SCODE15 = Array.from({ length: 15 }, (_, i) => String(i + 1));
const pl = powerLevel;

const BASE = {
  vendor: 'Baofeng', model: 'UV-17Pro', rclass: 'UV17Pro',
  memStarts: [0x0000, 0x9000, 0xA000, 0xD000], memSizes: [0x8040, 0x0040, 0x02C0, 0x0040], memTotal: 0x8380, blockSize: 0x40, baud: 115200,
  gmrs: false, banknames: false, workmode: true, whenToSendAniid: true, gps: false, voxsw: false, pilotTone: false, sendIdDelay: false,
  skey1Short: false, skey1Long: false, skey2Short: false, skey2Long: false, skeyDisable: false, zoneLinking: false, bt: false, scramble: false,
  scodeOffset: 0, encrsym: 1, voice: true, usesEncr: true,
  idents: [MSTRING_UV17L], fingerprint: bytes(0x06), magics: MAGICS_BASE,
  memParams: { mems: 1000, ani: 0x8080, pttid: 0x80A0, names: 0x8280 },
  settingsFmt: SETTINGS_BASE, endFmt: END_BASE,
  modes: MODES, validChars: CHARSET_ALPHANUMERIC + '!@#$%^&*()+-=[]:";\'<>?,./', nameLength: 12,
  power: [pl('High', 5.0), pl('Low', 1.0)], airbands: [AIRBAND], bands: [VHF, VHF2, UHF],
  steps: [2.5, 5.0, 6.25, 10.0, 12.5, 20.0, 25.0, 50.0], listSteps: ['2.5', '5.0', '6.25', '10.0', '12.5', '20.0', '25.0', '50.0'],
  scodeList: SCODE20, squelchList: ['Off', ...'12345'], pwSavemode: ['Off', 'On'], listPoweronDisplay: ['LOGO', 'BATT voltage'],
  listTimeout: ['Off', ...Array.from({ length: 12 }, (_, i) => `${15 + i * 15} sec`)], listVoice: ['English', 'Chinese'],
  listBacklight: ['Always On', ...[5, 10, 15, 20].map(x => `${x} sec`)], listMode: ['Name', 'Frequency', 'Channel Number'],
  listBeep: ['Off', 'Beep', 'Voice', 'Both'], listMenuQuit: [...Array.from({ length: 10 }, (_, i) => `${5 + i * 5} sec`), '60 sec'],
  listIdDelay: Array.from({ length: 30 }, (_, i) => `${100 + i * 100} ms`), listSkey2Short: ['FM', 'Scan', 'Search', 'Vox'],
  listDtmfSpeed: [50, 100, 200, 300, 500].map(x => `${x} ms`), listDualWatch: ['Off', 'On'],
  rxdtmfList: ['CTCSS/DTS', 'CTCSS/DCS + DTMF'], scrambleList: ['Off', 'SCR1', 'SCR2', 'SCR3'],
  channels: 1000, is: ['UV17Pro'], lowPowerIndex: 1,
};
const GPS = { idents: [MSTRING_UV17PROGPS], magics: MAGICS_GPS, banknames: true, whenToSendAniid: false, vfoscan: true, gps: true, voxsw: true,
  pilotTone: true, sendIdDelay: true, skey2Short: true, bands: [AIRBAND, VHF, VHF2, UHF, UHF2], modes: [...MODES, 'AM'] };
const RM5 = { bands: [AIRBAND, VHF, VHF2, UHF, UHF2], power: [pl('High', 8.0), pl('Low', 1.0), pl('Medium', 5.0)], scodeList: SCODE15,
  squelchList: ['Off', ...'123456789'], pwSavemode: ['Off', '1:1', '1:2', '1:4'], modes: [...MODES, 'AM'] };
const GM5RH = { bands: [VHF, VHF2, UHF], power: [pl('High', 5.0), pl('Low', 0.5), pl('Medium', 3.0)], scodeList: SCODE15,
  pwSavemode: ['Off', '1:1', '2:1', '3:1', '4:1'], idents: [MSTRING_GM5RH] };
const MINI = {
  listBeep: ['Off', 'On'], listDtmfSpeed: [50, 100, 200, 300, 400, 500].map(x => `${x} ms`), listSkey2Short: ['FM Radio', 'Scan', 'Search', 'VOX', 'Flashlight', 'SOS'],
  memStarts: [0x0000, 0x9000, 0xA000], memSizes: [0x8040, 0x0040, 0x01C0], memTotal: 0x8240, banknames: false, bt: true,
  idents: [MSTRING_UV17PROGPS], voxsw: true, pilotTone: true, sendIdDelay: true, skey1Short: true,
  memParams: { mems: 999, ani: 0x8080, pttid: 0x80A0 }, channels: 999, steps: [2.5, 5.0, 6.25, 8.33, 10.0, 12.5, 20.0, 25.0, 50.0],
  bands: [AIRBAND, VHF, [350000000, 390000000], [400000000, 480000000], [480000000, 520000000]], modes: [...MODES, 'AM'], endFmt: END_MINI,
  extraDtmf: true, is: ['UV17Pro', 'UV5RMini'],
};
const GMRSX = { gmrs: true, is: ['UV17Pro', 'UV17ProGPSGMRS'] };

const M = (o) => ({ ...BASE, ...o });
const MODELS = [
  M({ id: 'uv17pro' }),
  M({ id: 'uv21prov2', model: 'UV-21ProV2', rclass: 'UV21ProV2', bands: UV21_BANDS, modes: [...MODES, 'AM'] }),
  M({ id: 'uv25', model: 'UV-25', rclass: 'UV25' }),
  M({ id: 'uv17progps', model: 'UV-17ProGPS', rclass: 'UV17ProGPS', ...GPS }),
  M({ id: 'gm30plus', vendor: 'Radioddity', model: 'GM-30 Plus', rclass: 'RadioddityGM30Plus', ...GPS, ...GMRSX }),
  M({ id: 'gm30pro', vendor: 'Radioddity', model: 'GM-30 Pro', rclass: 'RadioddityGM30Pro', ...GPS, ...GMRSX, gps: false, bt: true, scramble: true }),
  M({ id: 'gm21', model: 'GM-21', rclass: 'BaofengGM21', ...GPS, ...GMRSX, gps: false, bt: true }),
  M({ id: 'uv32', model: 'UV-32', rclass: 'UV32', ...GPS, power: [pl('High', 10.0), pl('Low', 2.0), pl('Medium', 5.0)] }),
  M({ id: 'uv21progps', model: 'UV-21ProGPS', rclass: 'UV21ProGPS', ...GPS, bands: UV21_BANDS, modes: [...MODES, 'AM'] }),
  M({ id: 'uv28plus', model: 'UV-28Plus', rclass: 'UV28Plus', ...GPS, bands: UV21_BANDS, modes: [...MODES, 'AM'], power: [pl('High', 10.0), pl('Low', 2.0), pl('Medium', 5.0)], bt: true }),
  M({ id: 'bf5rm', model: '5RM', rclass: 'BF5RM', ...RM5 }),
  M({ id: 'p15', vendor: 'MaxTalker', model: 'P15', rclass: 'MaxTalkerP15', ...RM5 }),
  M({ id: 'mt5rm', vendor: 'MaxTalker', model: 'MT-5RM', rclass: 'MaxTalkerMT5RM', ...RM5 }),
  M({ id: 'k5plus', model: 'K5-Plus', rclass: 'BFK5Plus', ...RM5 }),
  M({ id: 'uv5rmplus', model: 'UV-5RM Plus', rclass: 'BaofengUV5RMPlus', ...RM5, magics: MAGICS_5RMPLUS, encrsym: 13, pilotTone: true, sendIdDelay: true, scramble: true }),
  M({ id: 'gm5rh', model: 'GM-5RH', rclass: 'GM5RH', ...GM5RH }),
  M({ id: 'uv5gplus', vendor: 'Radioddity', model: 'UV-5G Plus', rclass: 'UV5GPlus', ...GM5RH }),
  M({ id: 'uv17rplus', model: 'UV-17R-Plus', rclass: 'UV17RPlus', bands: [AIRBAND, VHF, VHF2, UHF, UHF2], modes: [...MODES, 'AM'] }),
  M({ id: 'bff8hppro', model: 'BF-F8HP-PRO', rclass: 'F8HPPro', idents: [MSTRING_BFF8HPPRO], magics: MAGICS_F8HPPRO, encrsym: 3,
    steps: [2.5, 5.0, 6.25, 8.33, 10.0, 12.5, 20.0, 25.0, 50.0, 100.0], listSteps: ['2.5', '5.0', '6.25', '10.0', '12.5', '20.0', '25.0', '50.0', '100.0'],
    airbands: [[108000000, 136999999], [174000000, 218999999], [225000000, 399999999]],
    bands: [[108000000, 136999999], [137000000, 173999999], [174000000, 218999999], [219000000, 224999999], [225000000, 399999999], UHF],
    power: [pl('High', 10.0), pl('Low', 1.0), pl('Mid', 3.0)], listPowerOnTime: ['3 Seconds', '5 Seconds', '10 Seconds'], listGpsUnits: ['km/h', 'MPH', 'kn'],
    listPoweronDisplay: ['LOGO', 'BATT voltage', 'Station ID'], listBeep: ['Off', 'On'], listMenuQuit: ['Off', '10 sec', '20 sec', '30 sec', '60 sec'],
    listBacklight: ['Always On', '5 sec', '10 sec', '15 sec', '20 sec', '30 sec', '60 sec'],
    listSkey2Short: ['FM', 'Scan', 'Search', 'Vox', 'TX Power', 'NOAA', 'Zone Select', 'Monitor', 'Alarm', 'Scan Edit'], modes: [...MODES, 'AM'],
    squelchList: ['Off', ...'12345678'], listSkeyDisable: ['Off', 'SK Only', 'PTT Only', 'SK + PTT'], listMode: ['Name', 'Frequency', 'Channel Number', 'Name + Frequency'],
    banknames: true, vfoscan: true, gps: true, voxsw: true, pilotTone: true, sendIdDelay: true, skey1Short: true, skey1Long: true, skey2Short: true, skey2Long: true,
    skeyDisable: true, voice: false, whenToSendAniid: false, zoneLinking: true,
    memStarts: [0x0000, 0x9000, 0xA000, 0xD000], memSizes: [0x8040, 0x0080, 0x02C0, 0x00C0], memTotal: 0x8440,
    memParams: { mems: 1000, ani: 0x80C0, pttid: 0x80E0, names: 0x8380 }, settingsFmt: SETTINGS_F8HPPRO, extraDtmf: true, is: ['UV17Pro', 'F8HPPro'] }),
  M({ id: 'uv5rh', model: 'UV-5RH', rclass: 'UV5RH', bands: [AIRBAND, VHF, VHF2, UHF, UHF2], power: [pl('High', 10.0), pl('Low', 2.0), pl('Medium', 5.0)],
    scodeList: SCODE15, squelchList: ['Off', ...'123456789'], pwSavemode: ['Off', '1:1', '1:2', '1:4'], modes: [...MODES, 'AM'] }),
  M({ id: 'k6', model: 'K6', rclass: 'BFK6', scramble: true, idents: [MSTRING_BFK6], magics: MAGICS_K6, usesEncr: false,
    listDtmfSpeed: [50, 100, 200, 300, 400, 500].map(x => `${x} ms`), bands: [AIRBAND, VHF, VHF2, [400000000, 600000000], UHF2], modes: [...MODES, 'AM'],
    power: [pl('High', 5.0), pl('Low', 1.0)], pwSavemode: ['Off', '1:1', '1:2', '1:4'], listPoweronDisplay: ['LOGO', 'Message', 'BATT voltage'], listBeep: ['Off', 'On'],
    listIdDelay: ['Off', '100 ms', '200 ms', ...[400, 600, 800, 1000].map(x => `${x} ms`)], listSkeys: ['Off', 'Flashlight', 'TX Power', 'Scan', 'VOX', 'SOS', 'FM Radio'],
    listDualWatch: ['Single Display', 'Dual Display, Dual Watch', 'Dual Display, Single Watch'], voxsw: true, pilotTone: true, sendIdDelay: true, whenToSendAniid: false,
    memStarts: [0x0000, 0x9000, 0xA000, 0xC000, 0xD000], memSizes: [0x8040, 0x0080, 0x02C0, 0x0040, 0x0040], memTotal: 0x8400,
    memParams: { mems: 999, ani: 0x80C0, pttid: 0x80E0 }, channels: 999, settingsFmt: SETTINGS_K6, endFmt: END_K6, extraDtmf: true, is: ['UV17Pro', 'BFK6'] }),
  M({ id: 'uv5rmini', model: 'UV-5R Mini', rclass: 'UV5RMini', ...MINI }),
  M({ id: 'uv5gmini', model: 'UV-5G Mini', rclass: 'UV5GMini', ...MINI, idents: [MSTRING_UV5GMINI, MSTRING_UV17PROGPS], is: ['UV17Pro', 'UV5RMini', 'UV5GMini'] }),
];
const byId = new Map(MODELS.map(m => [m.id, m]));

// The ident each model answers to, and what M (0x4D) replies with. CHIRP
// cannot tell these apart either; the M reply length splits the GPS family
// from the Minis.
const IDENT_GROUPS = [
  { ident: MSTRING_UV17L, models: ['uv17pro', 'uv21prov2', 'uv25', 'bf5rm', 'p15', 'mt5rm', 'k5plus', 'uv5rmplus', 'uv5rh', 'uv17rplus'] },
  { ident: MSTRING_UV17PROGPS, models: ['uv17progps', 'gm30plus', 'gm30pro', 'gm21', 'uv32', 'uv21progps', 'uv28plus', 'uv5rmini', 'uv5gmini'] },
  { ident: MSTRING_GM5RH, models: ['gm5rh', 'uv5gplus'] },
  { ident: MSTRING_BFF8HPPRO, models: ['bff8hppro'] },
  { ident: MSTRING_BFK6, models: ['k6'] },
  { ident: MSTRING_UV5GMINI, models: ['uv5gmini'] },
];

function memFormat(m) { return pyFormat(MEM_OBJ + COMMON_DEFNS + m.settingsFmt + MEM_FORMAT + m.endFmt, m.memParams); }
const parseImage = (m, img) => parse(memFormat(m), img);

function features(m) {
  return {
    memoryBounds: [1, m.channels], validBands: m.bands, validModes: m.modes, validTmodes: ['', 'Tone', 'TSQL', 'DTCS', 'Cross'],
    validCrossModes: ['Tone->Tone', 'DTCS->', '->DTCS', 'Tone->DTCS', 'DTCS->Tone', '->Tone', 'DTCS->DTCS'],
    validDuplexes: m.gmrs && !m.is.includes('UV17ProGPSGMRS') ? ['', '+', 'off'] : ['', '-', '+', 'split', 'off'],
    validDtcsCodes: BAOFENG_DTCS, powerLevels: m.power, nameLength: m.nameLength, validChars: m.validChars, validSkips: ['', 'S'],
    tuningSteps: m.steps, hasNostepTuning: false, extra: extraSchema(m),
  };
}
function extraSchema(m) {
  const x = [{ key: 'bcl', label: 'BCL', type: 'bool' }, { key: 'pttid', label: 'PTT ID', type: 'list', options: LIST_PTTID },
    { key: 'scode', label: 'S-CODE', type: 'list', options: m.scodeList }];
  if (m.scramble) x.push({ key: 'scramble', label: 'Scramble', type: 'list', options: m.scrambleList });
  if (m.model === 'BF-F8HP-PRO') x.push({ key: 'sqmode', label: 'RX DTMF', type: 'list', options: m.rxdtmfList }, { key: 'fhss', label: 'Encryption', type: 'bool' });
  if (m.model === 'K6' || m.model === 'UV-5R Mini') x.push({ key: 'sqmode', label: 'RX DTMF', type: 'bool' }, { key: 'fhss', label: 'FHSS', type: 'bool' });
  return x;
}

// ---------- memories (get_memory_common / set_memory_common) ----------
const txinh = (_mem) => { const r = _mem.txfreq.$raw(); return r.every(b => b === 0xFF) || r.every(b => b === 0x00); };

export function decodeTone(val, codes = BAOFENG_DTCS) {
  let mode = '', pol = 'N', x = 0;
  if (val === 0 || val === 0xFFFF) x = 0;
  else if (val >= 0x0258) { mode = 'Tone'; x = val / 10.0; }
  else { mode = 'DTCS'; let i; if (val > 0x69) { i = val - 0x6A; pol = 'R'; } else i = val - 1; if (i < 0 || i >= codes.length) throw new RadioError(`invalid DTCS index ${i}`, 'invalid'); x = codes[i]; }
  return [mode, x, pol];
}
function encodeTone(el, mode, tone, pol, codes = BAOFENG_DTCS) {
  if (mode === 'Tone' || mode === 'TSQL') el.set(Math.trunc(tone * 10));
  else if (mode === 'DTCS') { const i = codes.indexOf(tone); if (i < 0) throw new RadioError(`DTCS code ${tone} not supported`, 'invalid'); el.set(pol === 'R' ? i + 1 + 0x69 : i + 1); }
  else el.set(0);
}

export function splitTxfreq(_mem, freq, bands) {
  if (txinh(_mem)) return [0, 'off'];
  const tx = _mem.txfreq.int() * 10;
  const off = tx - freq;
  if (off === 0) return [0, ''];
  if (isSplit(bands, freq, tx)) return [tx, 'split'];
  return off < 0 ? [-off, '-'] : [off, '+'];
}

/** get_memory_common; `c` carries the per-class codec (tone decoding, extras). */
export function getMemoryCommon(m, _mem, name, mem, c = {}) {
  if (_mem.$raw()[0] === 255) { mem.empty = true; return mem; }
  mem.rxFreqHz = _mem.rxfreq.int() * 10;
  [mem.offsetHz, mem.duplex] = splitTxfreq(_mem, mem.rxFreqHz, m.bands);
  const dec = c.decodeTone || decodeTone;
  const tx = dec(_mem.txtone.get()), rx = dec(_mem.rxtone.get());
  for (const t of [tx, rx]) if (t[0] === 'Tone' && !(t[1] > 50 && t[1] < 300)) throw new RadioError(`Memory ${mem.number} has an invalid tone ${t[1]}`, 'invalid');
  splitToneDecode(mem, tx, rx);
  if (!_mem.scan.get()) mem.skip = 'S';
  const lvl = m.power[_mem.lowpower.get()] || m.power[0];
  mem.power = lvl.label; mem.powerWatts = lvl.watts;
  mem.mode = _mem.wide.get() ? m.modes[0] : m.modes[1];
  if (inRange(mem.rxFreqHz, m.airbands)) mem.mode = 'AM';
  const li = (list, i) => (i >= 0 && i < list.length ? list[i] : null);
  mem.extra = { bcl: !!_mem.bcl.get(), pttid: li(LIST_PTTID, _mem.pttid.get()) };
  const n = m.scodeList.length;
  mem.extra.scode = m.scodeList[(((_mem.scode.get() - m.scodeOffset) % n) + n) % n];
  if (m.scramble) mem.extra.scramble = li(m.scrambleList, _mem.scramble.get());
  if (m.model === 'BF-F8HP-PRO') { mem.extra.sqmode = li(m.rxdtmfList, _mem.sqmode.get()); mem.extra.fhss = !!_mem.fhss.get(); }
  if (m.model === 'K6' || m.model === 'UV-5R Mini') { mem.extra.sqmode = !!_mem.sqmode.get(); mem.extra.fhss = !!_mem.fhss.get(); }
  mem.name = pyRstripName(String(name));
  return mem;
}
const pyRstripName = (s) => s.replace(/\xFF/g, ' ').replace(/\x00/g, ' ').replace(/[ \t\n\r\x0b\x0c\x1c-\x1f\x85\xa0]+$/, '');

function unsplitTxfreq(_mem, mem) {
  if (mem.duplex === 'off') for (const b of _mem.txfreq) b.setRaw(0xFF);
  else if (mem.duplex === 'split') _mem.txfreq = mem.offsetHz / 10;
  else if (mem.duplex === '+') _mem.txfreq = (mem.rxFreqHz + mem.offsetHz) / 10;
  else if (mem.duplex === '-') _mem.txfreq = (mem.rxFreqHz - mem.offsetHz) / 10;
  else _mem.txfreq = mem.rxFreqHz / 10;
}

export function setMemoryCommon(m, mem, _mem, c = {}) {
  _mem.rxfreq = mem.rxFreqHz / 10;
  unsplitTxfreq(_mem, mem);
  const [[tm, tv, tp], [rm, rv, rp]] = splitToneEncode(mem);
  const enc = c.encodeTone || encodeTone;
  enc(_mem.txtone, tm, tv, tp);
  enc(_mem.rxtone, rm, rv, rp);
  _mem.scan = mem.skip !== 'S' ? 1 : 0;
  _mem.wide = mem.mode === m.modes[0] ? 1 : 0;
  if (mem.power != null) {
    let i = m.power.findIndex(l => l.label === mem.power);
    if (i < 0 && mem.powerWatts != null) i = m.power.findIndex(l => Math.abs(l.watts - mem.powerWatts) < 1e-9);
    if (i < 0) throw new RadioError(`Power level ${mem.power} not supported`, 'invalid');
    _mem.lowpower = i;
  } else _mem.lowpower = 0;
  const ex = mem.extra || {};
  if (Object.keys(ex).length) {
    for (const [k, v] of Object.entries(ex)) {
      if (v == null) continue;
      if (k === 'scode') { const i = m.scodeList.indexOf(String(v)); if (i < 0) throw new RadioError(`S-CODE ${v} not valid`, 'invalid'); _mem.scode = i + m.scodeOffset; }
      else if (k === 'pttid') { const i = LIST_PTTID.indexOf(v); if (i < 0) throw new RadioError(`PTT ID ${v} not valid`, 'invalid'); _mem.pttid = i; }
      else if (k === 'scramble') { const i = m.scrambleList.indexOf(v); if (i < 0) throw new RadioError(`Scramble ${v} not valid`, 'invalid'); _mem.scramble = i; }
      else if (k === 'sqmode' && typeof v === 'string') { const i = m.rxdtmfList.indexOf(v); if (i < 0) throw new RadioError(`RX DTMF ${v} not valid`, 'invalid'); _mem.sqmode = i; }
      else if (k in { bcl: 1, fhss: 1, sqmode: 1 }) _mem[k] = v ? 1 : 0;
    }
  } else { _mem.bcl = 0; _mem.pttid = 0; _mem.scode = m.scodeOffset; }
}

function gmrsLimits(m, mem) {
  if (mem.duplex === 'off') return [mem.mode, mem.power];
  let tx;
  if (mem.duplex === 'split') tx = mem.offsetHz; else if (mem.duplex === '+') tx = mem.rxFreqHz + mem.offsetHz; else if (mem.duplex === '-') tx = mem.rxFreqHz - mem.offsetHz; else tx = mem.rxFreqHz;
  if (GMRS_HHONLY.includes(tx)) return ['NFM', m.power[m.lowPowerIndex].label];
  return [mem.mode, mem.power];
}

function getMemory(m, o, number) {
  const _mem = o.memory.at(number - 1);
  const mem = newMemory(number);
  getMemoryCommon(m, _mem, _mem.name.str(), mem);
  if (m.is.includes('UV17ProGPSGMRS') && !mem.empty) {
    const [mode, power] = gmrsLimits(m, mem);
    mem.mode = mode; mem.power = power; mem.powerWatts = m.power.find(l => l.label === power)?.watts ?? null;
  }
  if (m.is.includes('UV5GMini') && number >= 1 && number <= 30) {
    mem.immutable = ['rxFreqHz', 'duplex', 'offsetHz'];
    if (number >= 8 && number <= 14) {
      mem.mode = 'NFM';
      const lv = m.power[m.lowPowerIndex]; mem.power = lv.label; mem.powerWatts = lv.watts;
      mem.immutable = ['rxFreqHz', 'mode', 'power', 'duplex', 'offsetHz'];
    }
  }
  return finishMemory(mem);
}

function setMemory(m, o, mem) {
  const _mem = o.memory.at(mem.number - 1);
  _mem.$setRaw(concat([new Uint8Array(16), new Uint8Array(16).fill(0xFF)]));
  if (mem.empty) {
    _mem.$fill(0xFF);
    // CHIRP runs the GMRS fix-up on deletes too: a fresh empty Memory is FM, so wide drops to 0 (0xBF)
    if (m.is.includes("UV17ProGPSGMRS")) _mem.wide = "FM" === m.modes[0] ? 1 : 0;
    return;
  }
  const name = mem.name.padEnd(m.nameLength, "\xFF");
  _mem.name = name;
  setMemoryCommon(m, mem, _mem);
  if (m.is.includes('UV17ProGPSGMRS')) {
    const [mode, power] = gmrsLimits(m, mem);
    if (power != null) _mem.lowpower = m.power.findIndex(l => l.label === power);
    if (mode != null) _mem.wide = mode === m.modes[0] ? 1 : 0;
  }
}

// ---------- settings ----------
function codeStr(arr) {
  return arr.items.filter(e => e.get() < 0x1F).map(e => { const c = DTMF_CHARS[e.get()]; if (c === undefined) throw new Error('list index out of range'); return c; }).join('');
}
function applyCode(arr, value, n) { for (let j = 0; j < n; j++) arr.at(j).set(j < value.length ? DTMF_CHARS.indexOf(value[j]) : 0xFF); }
function bytesUntil(arr, stops) { const out = []; for (const e of arr) { const b = e.int ? e.int() : e.get(); if (stops.includes(b)) break; out.push(b); } return Uint8Array.from(out); }
// CHIRP cuts the encoded bytes to the field, which can split a character;
// here a value that does not fit is refused instead.
const gbStr = (maxLen) => ({ charset: CHARSET_GB2312, maxBytes: maxLen });
function gbFit(v, n) { const e = gbEncode(v); if (e.length > n) throw new Error(`Too long: ${e.length} bytes, the radio holds ${n}`); const p = new Uint8Array(n).fill(0xFF); p.set(e); return p; }

/** Settings shared by UV-17Pro and UV-17 (get_settings_common_*). */
export function commonBasicDefs(m, o) {
  const d = [];
  const S = (k) => field('settings.' + k);
  const L = (key, label, list, clamp = null, extra = {}) => { const f = S(key); return listSetting('settings.' + key, label, 'basic', list, (x) => clamp ? clamp(f.get(x)) : f.get(x), (x, i) => f.set(x, i), extra); };
  const Bo = (key, label) => { const f = S(key); return boolSetting('settings.' + key, label, 'basic', f.get, f.set); };
  const ge = (len, dflt) => (v) => v >= len ? dflt : v;
  d.push(L('squelch', 'Squelch', m.squelchList, ge(m.squelchList.length, 0)));
  d.push(L('tot', 'Timeout Timer', m.listTimeout, ge(m.listTimeout.length, 0x03)));
  d.push(L('dualstandby', 'Dual Watch', m.listDualWatch, ge(m.listDualWatch.length, 0x01)));
  if (o.settings.powerondistype.get() < m.listPoweronDisplay.length) d.push(L('powerondistype', 'Power On Display Type', m.listPoweronDisplay));
  if (m.voice) d.push(L('voice', 'Voice Prompt', m.listVoice, ge(m.listVoice.length, 0x01)));
  d.push(Bo('voicesw', 'Enable Voice'));
  d.push(L('backlight', 'Backlight Timer', m.listBacklight, ge(m.listBacklight.length, 0x00)));
  d.push(Bo('autolock', 'Key Auto Lock'));
  d.push(L('beep', 'Beep', m.listBeep));
  d.push(Bo('roger', 'Roger'));
  d.push(L('chadistype', 'Channel A display type', m.listMode));
  d.push(L('chbdistype', 'Channel B display type', m.listMode));
  return d;
}

export function commonDtmfDefs(m, o) {
  const d = [];
  for (let i = 0; i < m.scodeList.length; i++) {
    d.push(strSetting(`pttid/${i}.code`, `Signal Code ${i + 1}`, 'dtmfe', 5, (x) => codeStr(x.pttid.at(i).code), (x, v) => applyCode(x.pttid.at(i).code, v, 5), { charset: DTMF_CHARS.join('') }));
    if (!o.pttid.at(i).$has('name')) continue;
    d.push(strSetting(`pttid/${i}.name`, `Signal Code ${i + 1} Name`, 'dtmfe', 10,
      (x) => { const b = bytesUntil(x.pttid.at(i).name, [0, 255]); let s; try { s = pyStrip(gbDecode(b)); } catch { s = ''; } if ([...s].some(c => !CHARSET_GB2312.includes(c))) throw new Error('invalid character'); return s; },
      (x, v) => { x.pttid.at(i).name.set(gbFit(v, 10)); }, gbStr(10)));
  }
  d.push(strSetting('ani.code', 'ANI Code', 'dtmfe', 5, (x) => codeStr(x.ani.code), (x, v) => applyCode(x.ani.code, v, 5), { charset: DTMF_CHARS.join('') }));
  return d;
}

function proDtmfDefs(m, o) {
  const d = [];
  const L = (key, label, list, getIdx, set) => listSetting(key, label, 'dtmfe', list, getIdx, set);
  d.push(L('ani.dtmfon', 'DTMF Speed (on)', m.listDtmfSpeed, (x) => { const v = x.ani.dtmfon.get(); return v > 0xC3 ? 0x03 : v; }, (x, i) => { x.ani.dtmfon = i; }));
  d.push(L('ani.dtmfoff', 'DTMF Speed (off)', m.listDtmfSpeed, (x) => { const v = x.ani.dtmfoff.get(); return v > 0xC3 ? 0x03 : v; }, (x, i) => { x.ani.dtmfoff = i; }));
  if (m.whenToSendAniid) d.push(L('ani.aniid', 'When to send ANI ID', LIST_PTTID, (x) => x.ani.aniid.get(), (x, i) => { x.ani.aniid = i; }));
  d.push(L('settings.hangup', 'Hang-up time', LIST_HANGUPTIME, (x) => { const v = x.settings.hangup.get(); return v >= LIST_HANGUPTIME.length ? 0 : v; }, (x, i) => { x.settings.hangup = i; }));
  if (m.extraDtmf) {
    const sep = ['A', 'B', 'C', 'D', '*', '#'];
    d.push(L('ani.separatecode', 'Separate Code', sep, (x) => x.ani.separatecode.get(), (x, i) => { x.ani.separatecode = i; }));
    d.push(L('ani.groupcallcode', 'Group Call Code', ['Off', ...sep], (x) => x.ani.groupcallcode.get(), (x, i) => { x.ani.groupcallcode = i; }));
    d.push(strSetting('upcode.code', 'Up Code', 'dtmfe', 16, (x) => codeStr(x.upcode.code), (x, v) => applyCode(x.upcode.code, v, 16), { charset: DTMF_CHARS.join('') }));
    d.push(strSetting('downcode.code', 'Down Code', 'dtmfe', 16, (x) => codeStr(x.downcode.code), (x, v) => applyCode(x.downcode.code, v, 16), { charset: DTMF_CHARS.join('') }));
  }
  return d;
}

function proBasicDefs(m, o) {
  const d = [];
  const S = (k) => field('settings.' + k);
  const L = (key, label, list, clamp = null) => { const f = S(key); return listSetting('settings.' + key, label, 'basic', list, (x) => clamp ? clamp(f.get(x)) : f.get(x), (x, i) => f.set(x, i)); };
  const Bo = (key, label) => { const f = S(key); return boolSetting('settings.' + key, label, 'basic', f.get, f.set); };
  d.push(L('savemode', 'Save Mode', m.pwSavemode, (v) => v > m.pwSavemode.length ? 0x01 : v));
  d.push(L('totalarm', 'Timeout Timer Alarm', LIST_TIMEOUT_ALARM));
  if (m.pilotTone) d.push(L('tone', 'Pilot Tone', LIST_PILOT_TONE));
  d.push(L('sidetone', 'Side Tone', LIST_SIDE_TONE));
  d.push(Bo('tailclear', 'Tail Clear'));
  d.push(L('scanmode', 'Scan Mode', LIST_SCANMODE));
  d.push(L('alarmmode', 'Alarm Mode', LIST_ALARMMODE));
  d.push(Bo('alarmtone', 'Sound Alarm'));
  d.push(Bo('keylock', 'Key Lock'));
  d.push(L('menuquittime', 'Menu Quit Timer', m.listMenuQuit));
  if (m.sendIdDelay) d.push(L('pttdly', 'Send ID Delay', m.listIdDelay));
  d.push(L('ctsdcsscantype', 'QT Save Mode', LIST_QT_SAVEMODE));
  for (const [flag, key, label] of [['skey1Short', 'key1short', 'Skey1 Short'], ['skey1Long', 'key1long', 'Skey1 Long'], ['skey2Short', 'key2short', 'Skey2 Short'], ['skey2Long', 'key2long', 'Skey2 Long']]) {
    if (!m[flag]) continue;
    d.push(listSetting('settings.' + key, label, 'basic', m.listSkey2Short,
      (x) => KEY_CODE_TO_INDEX.get(x.settings[key].get()) ?? 0,
      (x, i) => { x.settings[key] = KEY_NAME_TO_CODE[m.listSkey2Short[i]] ?? 0x07; }));
  }
  if (m.skeyDisable) d.push(L('skdisable', 'Side Key Disable', m.listSkeyDisable));
  d.push(L('chaworkmode', 'Channel A work mode', LIST_WORKMODE));
  d.push(L('chbworkmode', 'Channel B work mode', LIST_WORKMODE));
  d.push(L('rpttailclear', 'Rpt Tail Clear', LIST_RPT_TAIL_CLEAR));
  d.push(L('rpttaildet', 'Rpt Tail Delay', LIST_RPT_TAIL_CLEAR));
  d.push(Bo('rstmenu', 'Enable Menu Rst'));
  if (m.voxsw) { d.push(Bo('voxsw', 'Vox Switch')); d.push(L('vox', 'Vox Level', LIST_VOX_LEVEL_ALT)); }
  else d.push(L('vox', 'Vox Level', LIST_VOX_LEVEL));
  d.push(L('voxdlytime', 'Vox Delay Time', LIST_VOX_DELAY_TIME));
  if (m.gps) { d.push(Bo('gpsw', 'GPS On')); d.push(L('gpsmode', 'GPS Mode', LIST_GPS_MODE)); d.push(L('gpstimezone', 'GPS Timezone', LIST_GPS_TIMEZONE)); }
  if (m.bt) d.push(Bo('bluetooth', 'Bluetooth'));
  d.push(Bo('fmenable', 'Disable FM radio'));
  if (m.zoneLinking) { for (let i = 1; i <= 10; i++) d.push(Bo(`zn${i}linkd`, `Scan Link Zone ${i}`)); d.push(Bo('lnkzones', 'Scan Zone Linking')); }

  const stationId = (n) => strSetting('settings.stationid', 'StationID', 'basic', n,
    (x) => pyStrip(gbDecode(bytesUntil(x.settings.stationid, [0, 255]))),
    (x, v) => { x.settings.stationid.set(gbFit(v, n)); }, gbStr(n));
  if (m.is.includes('F8HPPro')) {
    d.push(Bo('dispani', 'Display ANI'));
    d.push(L('pontime', 'Power on Time', m.listPowerOnTime));
    d.push(L('gpsunits', 'GPS Speed Units', m.listGpsUnits));
    d.push(Bo('inputdtmf', 'Input DTMF'));
    d.push(Bo('singlewatch', 'Single Watch'));
    d.push(stationId(8));
  }
  if (m.is.includes('BFK6')) {
    const ge = (len, dflt) => (v) => v >= len ? dflt : v;
    d.push(L('tdr_tx', 'TDR TX', LIST_OFF_AB, ge(LIST_OFF_AB.length, 0)));
    d.push(L('powerontone', 'Power On Tone', LIST_POWERON_TONE, ge(LIST_POWERON_TONE.length, 0)));
    d.push(L('lcdcontrast', 'LCD Contrast', LIST_LCD_CONTRAST, ge(LIST_LCD_CONTRAST.length, 0x03)));
    d.push(Bo('invertlcd', 'Invert LCD'));
    d.push(L('key1short', 'PF1', m.listSkeys));
    d.push(L('key1long', 'PF1 Long', m.listSkeys));
    d.push(L('key2short', 'PF2', m.listSkeys));
    d.push(Bo('fminterrupt', 'FM Interrupt'));
    d.push(Bo('txdisable', 'Disable TX'));
    d.push(Bo('pwronpwdsw', 'Power On Password Switch'));
    d.push(strSetting('settings.pwronpwd', 'Power On Password', 'basic', 6,
      (x) => { const s = x.settings.pwronpwd.items.map(e => e.get().toString(16).toUpperCase().padStart(2, '0')).join('').slice(0, 6); return [...s].map(c => NUMERIC_CHARS.includes(c) ? c : ' ').join('').padEnd(6, ' '); },
      (x, v) => { const s = v.trim().padEnd(6, 'F'); if (!/^[0-9A-Fa-f]{6}$/.test(s)) throw new Error('Password must be digits'); x.settings.pwronpwd.set([0, 2, 4].map(i => parseInt(s.slice(i, i + 2), 16))); },
      { charset: '0123456789 ', format: 'digits' }));
    d.push(stationId(16));
    d.push(listSetting('modes.modetype', 'Factory Modes', 'basic', LIST_MODES, (x) => x.modes.modetype.get(), (x, i) => { x.modes.modetype = i; }));
    for (const [k, l] of [['tx_220mhz', '220M TX'], ['tx_520mhz', '520M TX'], ['rx_am', 'AM RX']]) d.push(boolSetting(`modes.${k}`, l, 'basic', (x) => x.modes[k].get(), (x, v) => { x.modes[k] = v; }));
  }
  return d;
}

function workmodeDefs(m, o) {
  const d = [];
  for (const ab of ['a', 'b']) {
    const V = (x) => x.vfo[ab];
    d.push(strSetting(`vfo.${ab}.freq`, 'Frequency', 'workmode', 10,
      (x) => { const hz = parseFreq(formatFreqBcd(V(x).freq)); for (const [lo, hi] of m.bands) if (hz >= lo && hz < hi) return formatFreq(hz); return formatFreq(m.bands[m.bands.length - 1][0]); },
      (x, v) => { let hz = parseFreq(v); if (!m.bands.some(([lo, hi]) => hz >= lo && hz < hi)) hz = m.bands[m.bands.length - 1][0]; setDigits(V(x).freq, hz / 10, 8); },
      { charset: CHARSET_ASCII, format: 'freq' }));
    d.push(listSetting(`vfo.${ab}.sftd`, 'Shift', 'workmode', LIST_SHIFTS, (x) => { const v = V(x).sftd.get(); return v >= LIST_SHIFTS.length ? 0 : v; }, (x, i) => { V(x).sftd = i; }));
    d.push(strSetting(`vfo.${ab}.offset`, 'Offset (0.0-999.999)', 'workmode', 10,
      (x) => { let r = 0; for (const b of V(x).offset) r = r * 10 + b.get(); return formatFreq(r * 1000).padEnd(10, ' '); },
      (x, v) => setDigits(V(x).offset, parseFreq(v) / 1000, 6), { charset: CHARSET_ASCII, format: 'offset' }));
    const pw = m.power.map(p => p.label);
    d.push(listSetting(`vfo.${ab}.lowpower`, 'Power', 'workmode', pw, (x) => { const v = V(x).lowpower.get(); return v >= pw.length ? 0 : v; }, (x, i) => { V(x).lowpower = i; }));
    d.push(listSetting(`vfo.${ab}.wide`, 'Bandwidth', 'workmode', LIST_BANDWIDTH, (x) => V(x).wide.get(), (x, i) => { V(x).wide = i; }));
    d.push(listSetting(`vfo.${ab}.scode`, 'Signal Code', 'workmode', m.scodeList, (x) => { const v = V(x).scode.get(); return v >= m.scodeList.length ? 0 : v; }, (x, i) => { V(x).scode = i; }));
    d.push(listSetting(`vfo.${ab}.step`, 'Tuning Step', 'workmode', m.listSteps, (x) => { const v = V(x).step.get(); return v >= m.steps.length ? 0 : v; }, (x, i) => { V(x).step = i; }));
  }
  return d;
}

function bankDefs(m, o) {
  const d = [];
  if (!m.banknames) return d;
  for (let i = 0; i < 10; i++) {
    d.push(strSetting(`bank_name/${i}.name`, `Bank name ${i + 1}`, 'bank', 16,
      (x) => pyStrip(gbDecode(bytesUntil(x.bank_name.at(i).name, [255]))),
      (x, v) => { x.bank_name.at(i).name.set(gbFit(v, 16)); }, gbStr(16)));
  }
  return d;
}

function settingsDefs(m, o) {
  return [...commonBasicDefs(m, o), ...proBasicDefs(m, o), ...(m.workmode ? workmodeDefs(m, o) : []), ...commonDtmfDefs(m, o), ...proDtmfDefs(m, o), ...bankDefs(m, o)];
}

// ---------- protocol ----------
const readFrame = (addr, len) => bytes(0x52, (addr >> 8) & 0xFF, addr & 0xFF, len);
const writeFrame = (addr, len, data) => bytes(0x57, (addr >> 8) & 0xFF, addr & 0xFF, len, ...data);

export async function sendMagic(io, magic, respLen) { await rawsend(io, magic); return rawrecv(io, respLen); }

/**
 * _do_ident: try each ident, then the model's magics. For auto-detect the
 * M reply is read with its longest length and the model picked from the
 * length actually received (GPS family 7, Minis 15).
 */
export async function doIdent(io, idents, fingerprint, pickMagics) {
  let sawData = false;
  for (const ident of idents) {
    await cleanBuffer(io);
    let ack;
    try {
      ack = await sendMagic(io, ident, fingerprint.length);
      if (ack.length) sawData = true;
      if (!eqBytes(ack.slice(0, fingerprint.length), fingerprint)) continue;
    } catch (e) { if (e instanceof RadioError) continue; throw e; }
    const replies = await pickMagics(ident);
    return { ident, replies };
  }
  if (sawData) throw new RadioError('Unexpected response from radio', 'bad-response');
  throw new RadioError('No response from radio', 'no-contact');
}

async function runMagics(io, magics) {
  const replies = [];
  for (const [magic, len] of magics) replies.push(await sendMagic(io, magic, len));
  return replies;
}

const printable = (b) => ascii(b).replace(/[^\x20-\x7e]/g, '.');

async function download(io, m, onProgress) {
  const chunks = [];
  let n = 0;
  for (let i = 0; i < m.memSizes.length; i++) {
    for (let addr = m.memStarts[i]; addr < m.memStarts[i] + m.memSizes[i]; addr += m.blockSize) {
      await rawsend(io, readFrame(addr, m.blockSize));
      const d = await rawrecv(io, m.blockSize + 4);
      chunks.push(m.usesEncr ? crypt(m.encrsym, d.slice(4)) : d.slice(4));
      n += m.blockSize; progress(onProgress, 'Reading from radio', n, m.memTotal);
    }
  }
  return concat(chunks);
}

async function upload(io, m, image, onProgress) {
  let dataAddr = 0;
  for (let i = 0; i < m.memSizes.length; i++) {
    for (let addr = m.memStarts[i]; addr < m.memStarts[i] + m.memSizes[i]; addr += m.blockSize) {
      let data = image.slice(dataAddr, dataAddr + m.blockSize);
      if (m.usesEncr) data = crypt(m.encrsym, data);
      dataAddr += m.blockSize;
      await rawsend(io, writeFrame(addr, m.blockSize, data));
      const ack = await rawrecv(io, 1);
      if (ack[0] !== 0x06) throw new RadioError(`Bad ack writing block 0x${addr.toString(16).padStart(4, '0')}`, 'refused');
      progress(onProgress, 'Writing to radio', dataAddr, m.memTotal);
    }
  }
}

export function matchImage(data) {
  // CHIRP opens these only through .img metadata; an image saved with the
  // MODEL string appended (model_match) is the one content hint there is.
  for (const m of MODELS) if (data.length === m.memTotal + m.model.length && ascii(data.slice(m.memTotal)) === m.model) return m.id;
  return null;
}

const driver = {
  id: 'uv17pro',
  family: 'Baofeng UV-17Pro / UV-5R Mini',
  serial: { baudRate: 115200, dataBits: 8, stopBits: 1, parity: 'none' },
  models: MODELS.map(m => ({ id: m.id, vendor: m.vendor, model: m.model, rclass: m.rclass, aliases: [] })),
  matchImage,
  limits: (id) => features(byId.get(id) || MODELS[0]),

  async identify(io, opts = {}) {
    await io.reopen?.(this.serial);
    const m0 = opts.model ? byId.get(opts.model) : null;
    const idents = m0 ? m0.idents : IDENT_GROUPS.map(g => g.ident);
    let chosen = m0, confidence = m0 ? 'high' : 'medium', candidates = m0 ? [m0.id] : [];
    const { ident, replies } = await doIdent(io, idents, bytes(0x06), async (id) => {
      if (m0) return runMagics(io, m0.magics);
      const group = IDENT_GROUPS.find(g => eqBytes(g.ident, id));
      candidates = group.models;
      const first = byId.get(group.models[0]);
      if (first.magics.length === 1) { chosen = first; confidence = group.models.length === 1 ? 'high' : 'medium'; return runMagics(io, first.magics); }
      const f = await sendMagic(io, first.magics[0][0], first.magics[0][1]);
      // M: take what arrives within the timeout, then match the length
      await rawsend(io, bytes(0x4D));
      const want = Math.max(...group.models.map(x => byId.get(x).magics[1]?.[1] || 0));
      const mr = await io.read(want);
      if (!mr.length) throw noContact();
      const fits = group.models.filter(x => byId.get(x).magics[1]?.[1] === mr.length);
      if (!fits.length) throw new RadioError('Unexpected response from radio', 'bad-response', hex(mr));
      chosen = byId.get(fits[0]); candidates = fits;
      confidence = fits.length === 1 ? 'high' : 'medium';
      const rest = [];
      for (const [mg, len] of chosen.magics.slice(2)) rest.push(await sendMagic(io, mg, len));
      return [f, mr, ...rest];
    });
    const fw = replies[0] ? printable(replies[0]).replace(/\.+$/, '') : null;
    return {
      family: this.id, model: chosen.id, modelName: `${chosen.vendor} ${chosen.model}`, confidence, candidates,
      firmware: fw, ident: ascii(ident), replies: replies.map(hex),
      note: candidates.length > 1 ? 'These radios answer the same way; pick the exact model if it is not the one shown.' : undefined,
      session: { model: chosen.id, at: Date.now(), ident },
    };
  },

  async download(io, onProgress, session = null) {
    if (!session) session = (await this.identify(io)).session;
    const m = byId.get(session.model);
    const image = await download(io, m, onProgress);
    progress(onProgress, 'Read complete', m.memTotal, m.memTotal);
    return { image, model: m.id };
  },

  async upload(io, image, onProgress, opts = {}) {
    const m = byId.get(opts.model) || MODELS[0];
    if (image.length < m.memTotal) throw new RadioError('Image is too short for this radio', 'mismatch');
    await io.reopen?.(this.serial);
    await doIdent(io, m.idents, m.fingerprint, () => runMagics(io, m.magics));
    await upload(io, m, image, onProgress);
    progress(onProgress, 'Write complete', m.memTotal, m.memTotal);
  },

  decode(image, opts = {}) {
    const m = byId.get(opts.model || matchImage(image) || 'uv17pro');
    if (!m) throw new RadioError(`Unknown model ${opts.model}`, 'unsupported');
    const img = Uint8Array.from(image);
    const o = parseImage(m, img);
    const memories = [], errors = [];
    for (let n = 1; n <= m.channels; n++) {
      try { memories.push(getMemory(m, o, n)); }
      catch (e) { errors.push({ number: n, message: e.message }); memories.push({ ...newMemory(n), error: e.message }); }
    }
    const defs = settingsDefs(m, o);
    const st = readSettings(defs, o);
    return { family: this.id, model: m.id, modelName: `${m.vendor} ${m.model}`, vendor: m.vendor, modelLabel: m.model, rclass: m.rclass,
      memories, settings: st.values, settingErrors: st.errors, settingsSchema: schemaOf(defs), errors, features: features(m) };
  },

  encode(image, memories = [], settings = null, opts = {}) {
    const m = byId.get(opts.model || matchImage(image) || 'uv17pro');
    const img = Uint8Array.from(image);
    const o = parseImage(m, img);
    const errs = [];
    for (const mem of memories) {
      if (mem.number < 1 || mem.number > m.channels) { errs.push({ number: mem.number, message: 'Location out of range' }); continue; }
      let cur = null;
      try { cur = getMemory(m, o, mem.number); } catch { cur = null; }
      if (!cur && mem.error) continue;
      if (!opts.force && cur && !memChanged(cur, mem) && !(mem.extra && Object.keys(mem.extra).some(k => mem.extra[k] !== cur.extra[k]))) continue;
      if (!mem.empty && mem.name.length > m.nameLength) { errs.push({ number: mem.number, message: `Name is longer than ${m.nameLength} characters` }); continue; }
      try { setMemory(m, o, mem); } catch (e) { errs.push({ number: mem.number, message: e.message }); }
    }
    const serr = writeSettings(settingsDefs(m, o), o, settings);
    if (errs.length || serr.length) throw new RadioError('Some changes could not be encoded', 'invalid', { memories: errs, settings: serr });
    return img;
  },
};

export default driver;
export { MODELS, BASE as UV17PRO_BASE, getMemory as _getMemory };
