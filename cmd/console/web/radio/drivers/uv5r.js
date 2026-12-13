// SPDX-License-Identifier: GPL-3.0-or-later
// Baofeng UV-5R family: UV-5R/5RA/5RE/5R+, BF-F8HP, UV-82, UV-82HP, UV-82X3,
// UV-6, F-11, KT-980HP, UV-5G, UV-5G Pro, UV-5RX3, GT-5R and their aliases.
// 9600 8N1, 7-byte magic sent a byte at a time, 0x40 reads, 0x10 writes, an
// 8-byte ident at the front of the image and the aux block (firmware string,
// power-on text, band limits, squelch) appended at 0x1808.
// Ported from CHIRP chirp/drivers/uv5r.py, Copyright 2012 Dan Smith
// <dsmith@danplanet.com>, with the work of Jim Unroe KC9HI and the CHIRP
// contributors.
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
  BAOFENG_DTCS, CHARSET_UPPER_NUMERIC, CHARSET_ALPHANUMERIC, CHARSET_ASCII, CROSS_MODES,
  newMemory, powerLevel, formatFreq, parseFreq, inRange, splitCross,
} from '../model.js';
import {
  RadioError, noContact, sleep, hex, bytes, ascii, concat, indexOfBytes, eqBytes, progress,
  listSetting, intSetting, boolSetting, strSetting, field, readSettings, writeSettings, schemaOf,
  memChanged, finishMemory, pyRstrip, formatFreqBcd, setDigits,
} from './common.js';

// ---------- memory map (verbatim from uv5r.py) ----------
const MEM_FORMAT = `
#seekto 0x0008;
struct {
  lbcd rxfreq[4];
  lbcd txfreq[4];
  ul16 rxtone;
  ul16 txtone;
  u8 unused1:3,
     isuhf:1,
     scode:4;
  u8 unknown1:7,
     txtoneicon:1;
  u8 mailicon:3,
     unknown2:3,
     lowpower:2;
  u8 unknown3:1,
     wide:1,
     unknown4:2,
     bcl:1,
     scan:1,
     pttid:2;
} memory[128];

#seekto 0x0B08;
struct {
  u8 code[5];
  u8 unused[11];
} pttid[15];

#seekto 0x0C88;
struct {
  u8 code222[3];
  u8 unused222[2];
  u8 code333[3];
  u8 unused333[2];
  u8 alarmcode[3];
  u8 unused119[2];
  u8 unknown1;
  u8 code555[3];
  u8 unused555[2];
  u8 code666[3];
  u8 unused666[2];
  u8 code777[3];
  u8 unused777[2];
  u8 unknown2;
  u8 code60606[5];
  u8 code70707[5];
  u8 code[5];
  u8 unused1:6,
     aniid:2;
  u8 unknown[2];
  u8 dtmfon;
  u8 dtmfoff;
} ani;

#seekto 0x0E28;
struct {
  u8 squelch;
  u8 step;
  u8 unknown1;
  u8 save;
  u8 vox;
  u8 unknown2;
  u8 abr;
  u8 tdr;
  u8 beep;
  u8 timeout;
  u8 unknown3[4];
  u8 voice;
  u8 unknown4;
  u8 dtmfst;
  u8 unknown5;
  u8 unknown12:6,
     screv:2;
  u8 pttid;
  u8 pttlt;
  u8 mdfa;
  u8 mdfb;
  u8 bcl;
  u8 autolk; // NOTE: The UV-6 calls this byte voxenable, but the UV-5R
             // calls it autolk. Since this is a minor difference, it will
             // be referred to by the wrong name for the UV-6.
  u8 sftd;
  u8 unknown6[3];
  u8 wtled;
  u8 rxled;
  u8 txled;
  u8 almod;
  u8 band;
  u8 tdrab;
  u8 ste;
  u8 rpste;
  u8 rptrl;
  u8 ponmsg;
  u8 roger;
  u8 rogerrx;
  u8 tdrch; // NOTE: The UV-82HP calls this byte rtone, but the UV-6
            // calls it tdrch. Since this is a minor difference, it will
            // be referred to by the wrong name for the UV-82HP.
  u8 displayab:1,
     unknown7:2,
     fmradio:1,
     alarm:1,
     unknown8:1,
     reset:1,
     menu:1;
  u8 unknown9:6,
     singleptt:1,
     vfomrlock:1;
  u8 workmode;
  u8 keylock;
} settings;

#seekto 0x0E7E;
struct {
  u8 unused1:1,
     mrcha:7;
  u8 unused2:1,
     mrchb:7;
} wmchannel;

#seekto 0x0F10;
struct {
  u8 freq[8];
  u8 offset[6];
  ul16 rxtone;
  ul16 txtone;
  u8 unused1:7,
     band:1;
  u8 unknown3;
  u8 unused2:2,
     sftd:2,
     scode:4;
  u8 unknown4;
  u8 unused3:1,
     step:3,
     unused4:4;
  u8 txpower:1,
     widenarr:1,
     unknown5:4,
     txpower3:2;
} vfoa;

#seekto 0x0F30;
struct {
  u8 freq[8];
  u8 offset[6];
  ul16 rxtone;
  ul16 txtone;
  u8 unused1:7,
     band:1;
  u8 unknown3;
  u8 unused2:2,
     sftd:2,
     scode:4;
  u8 unknown4;
  u8 unused3:1,
     step:3,
     unused4:4;
  u8 txpower:1,
     widenarr:1,
     unknown5:4,
     txpower3:2;
} vfob;

#seekto 0x0F56;
u16 fm_presets;

#seekto 0x1008;
struct {
  char name[7];
  u8 unknown2[9];
} names[128];

#seekto 0x1818;
struct {
  char line1[7];
  char line2[7];
} sixpoweron_msg;

#seekto 0x%04X;
struct {
  char line1[7];
  char line2[7];
} poweron_msg;

#seekto 0x1838;
struct {
  char line1[7];
  char line2[7];
} firmware_msg;

struct squelch {
  u8 sql0;
  u8 sql1;
  u8 sql2;
  u8 sql3;
  u8 sql4;
  u8 sql5;
  u8 sql6;
  u8 sql7;
  u8 sql8;
  u8 sql9;
};

#seekto 0x18A8;
struct {
  struct squelch vhf;
  u8 unknown1[6];
  u8 unknown2[16];
  struct squelch uhf;
} squelch_new;

#seekto 0x18E8;
struct {
  struct squelch vhf;
  u8 unknown[6];
  struct squelch uhf;
} squelch_old;

struct limit {
  u8 enable;
  bbcd lower[2];
  bbcd upper[2];
};

#seekto 0x1908;
struct {
  struct limit vhf;
  struct limit uhf;
} limits_new;

#seekto 0x1910;
struct {
  u8 unknown1[2];
  struct limit vhf;
  u8 unknown2;
  u8 unknown3[8];
  u8 unknown4[2];
  struct limit uhf;
} limits_old;

`;

const VHF_220_RADIO = 0x02;

const B = (s) => bytes(s);
const BASETYPE_UV5R = ['BFS', 'BFB', 'N5R-2', 'N5R2', 'N5RV', 'BTS', 'D5R2', 'B5R2'].map(B);
const BASETYPE_F11 = ['USA'].map(B);
const BASETYPE_UV82 = ['US2S2', 'B82S', 'BF82', 'N82-2', 'N822'].map(B);
const BASETYPE_UV6 = ['BF1', 'UV6'].map(B);
const BASETYPE_KT980HP = ['BFP3V3 B'].map(B);
const BASETYPE_F8HP = ['BFP3V3 F', 'N5R-3', 'N5R3', 'F5R3', 'BFT', 'N5RV'].map(B);
const BASETYPE_UV82HP = ['N82-3', 'N823', 'N5R2'].map(B);
const BASETYPE_UV82X3 = ['HN5RV01'].map(B);

const AB_LIST = ['A', 'B'];
const ALMOD_LIST = ['Site', 'Tone', 'Code'];
const BANDWIDTH_LIST = ['Wide', 'Narrow'];
const COLOR_LIST = ['Off', 'Blue', 'Orange', 'Purple'];
const DTMFSPEED_LIST = Array.from({ length: (2010 - 50) / 10 }, (_, i) => `${50 + i * 10} ms`);
const DTMFST_LIST = ['OFF', 'DT-ST', 'ANI-ST', 'DT+ANI'];
const MODE_LIST = ['Channel', 'Name', 'Frequency'];
const PONMSG_LIST = ['Full', 'Message'];
const PTTID_LIST = ['Off', 'BOT', 'EOT', 'Both'];
const PTTIDCODE_LIST = Array.from({ length: 15 }, (_, i) => String(i + 1));
const RTONE_LIST = ['1000 Hz', '1450 Hz', '1750 Hz', '2100 Hz'];
const RESUME_LIST = ['TO', 'CO', 'SE'];
const ROGERRX_LIST = ['Off', ...AB_LIST];
const RPSTE_LIST = ['OFF', ...Array.from({ length: 10 }, (_, i) => String(i + 1))];
const SAVE_LIST = ['Off', '1:1', '1:2', '1:3', '1:4'];
const SHIFTD_LIST = ['Off', '+', '-'];
const STEDELAY_LIST = ['OFF', ...Array.from({ length: 10 }, (_, i) => `${(i + 1) * 100} ms`)];
const STEP_LIST = ['2.5', '5.0', '6.25', '10.0', '12.5', '25.0'];
const STEPS = [2.5, 5.0, 6.25, 10.0, 12.5, 20.0, 25.0, 50.0];
const STEP291_LIST = ['2.5', '5.0', '6.25', '10.0', '12.5', '20.0', '25.0', '50.0'];
const TDRAB_LIST = ['Off', ...AB_LIST];
const TDRCH_LIST = Array.from({ length: 128 }, (_, i) => `CH${i + 1}`);
const TIMEOUT_LIST = [...Array.from({ length: 40 }, (_, i) => `${15 + i * 15} sec`), 'Off (if supported by radio)'];
const TXPOWER_LIST = ['High', 'Low'];
const TXPOWER3_LIST = ['High', 'Mid', 'Low'];
const VOICE_LIST = ['Off', 'English', 'Chinese'];
const VOX_LIST = ['OFF', ...Array.from({ length: 10 }, (_, i) => String(i + 1))];
const WORKMODE_LIST = ['Frequency', 'Channel'];

// ident magics
const UV5R_MODEL_ORIG = bytes(0x50, 0xBB, 0xFF, 0x01, 0x25, 0x98, 0x4D);
const UV5R_MODEL_291 = bytes(0x50, 0xBB, 0xFF, 0x20, 0x12, 0x07, 0x25);
const UV5R_MODEL_F11 = bytes(0x50, 0xBB, 0xFF, 0x13, 0xA1, 0x11, 0xDD);
const UV5R_MODEL_UV82 = bytes(0x50, 0xBB, 0xFF, 0x20, 0x13, 0x01, 0x05);
const UV5R_MODEL_UV6 = bytes(0x50, 0xBB, 0xFF, 0x20, 0x12, 0x08, 0x23);
const UV5R_MODEL_UV6_ORIG = bytes(0x50, 0xBB, 0xFF, 0x12, 0x03, 0x98, 0x4D);
const UV5R_MODEL_A58 = bytes(0x50, 0xBB, 0xFF, 0x20, 0x14, 0x04, 0x13);
const UV5R_MODEL_UV5G = bytes(0x50, 0xBB, 0xFF, 0x20, 0x12, 0x06, 0x25);
const MAGIC_NAMES = new Map([[UV5R_MODEL_291, '291'], [UV5R_MODEL_ORIG, 'orig'], [UV5R_MODEL_F11, 'F-11'], [UV5R_MODEL_UV82, 'UV-82'],
  [UV5R_MODEL_UV6, 'UV-6'], [UV5R_MODEL_UV6_ORIG, 'UV-6 orig'], [UV5R_MODEL_A58, 'A58'], [UV5R_MODEL_UV5G, 'UV-5G']]);

const IDENT_BLACKLIST = [
  [bytes(0x50, 0x0D, 0x0C, 0x20, 0x16, 0x03, 0x28), 'Radio identifies as BTECH UV-5X3'],
  [bytes(0x50, 0xBB, 0xFF, 0x20, 0x12, 0x06, 0x25), 'Radio identifies as Radioddity UV-5G'],
];

const UV5R_POWER_LEVELS = [powerLevel('High', 4.0), powerLevel('Low', 1.0)];
const UV5R_POWER_LEVELS3 = [powerLevel('High', 8.0), powerLevel('Med', 4.0), powerLevel('Low', 1.0)];
const UV5R_DTCS = BAOFENG_DTCS;
const UV5R_CHARSET = CHARSET_UPPER_NUMERIC + '!@#$%^&*()+-=[]:";\'<>?,./';

// ---------- models, in CHIRP's registration order ----------
// is: the CHIRP classes this model is an instance of (for isinstance checks)
const BASE = {
  vendor: 'Baofeng', basetype: BASETYPE_UV5R, idents: [UV5R_MODEL_291, UV5R_MODEL_ORIG],
  vhf: [130000000, 176000000], r220: [220000000, 260000000], uhf: [400000000, 520000000],
  auxBlock: true, triPower: false, validChars: UV5R_CHARSET, origAlways: null, match: true, bands: null, modes: null,
  is: ['BaofengUV5R'], memBase: 0,
};
const MODELS = [
  { ...BASE, id: 'uv5r', model: 'UV-5R', rclass: 'BaofengUV5RGeneric',
    aliases: [['Baofeng', 'UV-5X'], ['Retevis', 'RT5R'], ['Retevis', 'RT5RV'], ['Retevis', 'RT5'], ['Rugged', 'RH5R'], ['Radioddity', 'UV-5R EX'], ['Ansoko', 'A-5R']] },
  { ...BASE, id: 'uv5gpro', model: 'UV-5G Pro', rclass: 'BaofengUV5GPro', match: false, airband: [108000000, 136000000],
    bands: [[108000000, 174000000], [220000000, 260000000], [350000000, 390000000], [400000000, 520000000]], modes: ['FM', 'NFM', 'AM'] },
  { ...BASE, id: 'f11', model: 'F-11', rclass: 'BaofengF11Radio', basetype: BASETYPE_F11, idents: [UV5R_MODEL_F11], origAlways: false },
  { ...BASE, id: 'uv82', model: 'UV-82', rclass: 'BaofengUV82Radio', basetype: BASETYPE_UV82, idents: [UV5R_MODEL_UV82],
    uhf: [400000000, 521000000], validChars: CHARSET_ASCII, origAlways: false, is: ['BaofengUV5R', 'BaofengUV82Radio'] },
  { ...BASE, id: 'uv82x3', vendor: 'Radioddity', model: 'UV-82X3', rclass: 'Radioddity82X3Radio', basetype: BASETYPE_UV82X3, idents: [UV5R_MODEL_UV82],
    uhf: [400000000, 521000000], validChars: CHARSET_ASCII, origAlways: false, is: ['BaofengUV5R', 'BaofengUV82Radio'], mid: [200000000, 260000000] },
  { ...BASE, id: 'uv6', model: 'UV-6', rclass: 'BaofengUV6Radio', basetype: BASETYPE_UV6, idents: [UV5R_MODEL_UV6, UV5R_MODEL_UV6_ORIG],
    auxBlock: false, origAlways: false, memBase: 1 },
  { ...BASE, id: 'kt980hp', vendor: 'Intek', model: 'KT-980HP', rclass: 'IntekKT980Radio', basetype: BASETYPE_KT980HP, idents: [UV5R_MODEL_291],
    vhf: [130000000, 180000000], uhf: [400000000, 521000000], triPower: true, origAlways: false },
  { ...BASE, id: 'bff8hp', model: 'BF-F8HP', rclass: 'BaofengBFF8HPRadio', basetype: BASETYPE_F8HP, idents: [UV5R_MODEL_291, UV5R_MODEL_A58],
    vhf: [130000000, 180000000], uhf: [400000000, 521000000], triPower: true, origAlways: false,
    aliases: [['Retevis', 'RT5(tri-power)'], ['Radioddity', 'GA-5S'], ['Baofeng', 'UV-5XP'], ['TechSide', 'TI-F8+'], ['Tenway', 'UV-5R Pro'], ['TechSide', 'TS-T9+'], ['TIDRADIO', 'TD-UV5R TriPower']] },
  { ...BASE, id: 'uv82hp', model: 'UV-82HP', rclass: 'BaofengUV82HPRadio', basetype: BASETYPE_UV82HP, idents: [UV5R_MODEL_UV82],
    vhf: [136000000, 175000000], uhf: [400000000, 521000000], validChars: CHARSET_ALPHANUMERIC + '!@#$%^&*()+-=[]:";\'<>?,./', triPower: true, origAlways: false,
    aliases: [['Tenway', 'UV-82 Pro']] },
  { ...BASE, id: 'uv5rx3', vendor: 'Radioddity', model: 'UV-5RX3', rclass: 'RadioddityUV5RX3Radio', match: false, mid: [200000000, 260000000] },
  { ...BASE, id: 'gt5r', model: 'GT-5R', rclass: 'RadioddityGT5RRadio', match: false, vhftx: [144000000, 148000000], uhftx: [420000000, 450000000] },
  { ...BASE, id: 'uv5g', vendor: 'Radioddity', model: 'UV-5G', rclass: 'RadioddityUV5GRadio', idents: [UV5R_MODEL_UV5G], match: false },
];
const byId = new Map(MODELS.map(m => [m.id, m]));

// ---------- image helpers ----------
const FW_START = 0x1838, FW_STOP = 0x1846;
const fwVersion = (img) => img.slice(FW_START, FW_STOP);
const upperBand = (img) => img[3];
const isA = (m, cls) => m.is.includes(cls);

function isOrig(m, img) {
  if (m.origAlways === false) return false;
  const tag = fwVersion(img);
  const i = indexOfBytes(tag, B('BFB'));
  if (i < 0) return false;
  const s = ascii(tag.slice(i + 3, i + 6));
  if (!/^\s*[-+]?\d+\s*$/.test(s)) throw new RadioError(`Unable to parse version string ${JSON.stringify(ascii(tag))}`, 'invalid');
  return parseInt(s, 10) < 291;
}
function myVersion(img) {
  const tag = fwVersion(img);
  const i = indexOfBytes(tag, B('BFB'));
  if (i < 0) throw new Error('Unrecognized firmware version string');
  return parseInt(ascii(tag.slice(i + 3, i + 6)), 10);
}

function features(m, img) {
  let bands;
  if (m.bands) bands = m.bands;
  else if (m.mid) bands = [m.vhf, m.mid, m.uhf];
  else if (!img) bands = [m.vhf, m.r220, m.uhf];
  else if (!isOrig(m, img) && upperBand(img) === VHF_220_RADIO) bands = [m.vhf, m.r220];
  else bands = [m.vhf, m.uhf];
  const lo = m.memBase, hi = m.memBase + 127;
  return {
    memoryBounds: [lo, hi], validBands: bands, validModes: m.modes || ['FM', 'NFM'],
    validTmodes: ['', 'Tone', 'TSQL', 'DTCS', 'Cross'],
    validCrossModes: ['Tone->Tone', 'Tone->DTCS', 'DTCS->Tone', '->Tone', '->DTCS', 'DTCS->', 'DTCS->DTCS'],
    validDuplexes: ['', '-', '+', 'split', 'off'], validDtcsCodes: UV5R_DTCS, powerLevels: m.triPower ? UV5R_POWER_LEVELS3 : UV5R_POWER_LEVELS,
    nameLength: 7, validChars: m.validChars, validSkips: ['', 'S'], tuningSteps: STEPS, hasNostepTuning: false,
    hasCtone: true, hasRxDtcs: true, canOddSplit: true,
    extra: [{ key: 'bcl', label: 'BCL', type: 'bool' }, { key: 'pttid', label: 'PTT ID', type: 'list', options: PTTID_LIST },
      { key: 'scode', label: 'PTT ID Code', type: 'list', options: PTTIDCODE_LIST }],
  };
}

function modelMatch(m, data) {
  if (data.length === 0x1950) return ascii(data.slice(0x1948, 0x1950)).startsWith(m.model);
  if (data.length === 0x1948) { const rid = data.slice(FW_START, FW_STOP); return m.basetype.some(t => indexOfBytes(rid, t) >= 0); }
  return false;
}

/** CHIRP match_model over the classes in registration order. */
export function matchImage(data) {
  if (![0x1808, 0x1948, 0x1950].includes(data.length)) return null;
  for (const m of MODELS) if (m.match && modelMatch(m, data)) return m.id;
  return null;
}

// ---------- memories ----------
function parseImage(img) { return parse(pyFormat(MEM_FORMAT, 0x1828), img); }

const txinh = (_mem) => { const r = _mem.txfreq.$raw(); return r.every(b => b === 0xFF) || r.every(b => b === 0x00); };

function getMemory(m, o, number) {
  const _mem = o.memory.at(number - m.memBase);
  const _nam = o.names.at(number - m.memBase);
  const mem = newMemory(number);
  if (_mem.$raw()[0] === 0xFF) { mem.empty = true; return finishMemory(mem); }

  const rx = _mem.rxfreq.int(), tx = _mem.txfreq.int();
  mem.rxFreqHz = rx * 10;
  if (txinh(_mem)) { mem.duplex = 'off'; mem.offsetHz = 0; }
  else if (rx === tx) { mem.duplex = ''; mem.offsetHz = 0; }
  else if (Math.abs(rx * 10 - tx * 10) > 70000000) { mem.duplex = 'split'; mem.offsetHz = tx * 10; }
  else { mem.duplex = rx > tx ? '-' : '+'; mem.offsetHz = Math.abs(rx - tx) * 10; }

  let name = '';
  for (const c of _nam.name) { const ch = c.get(); name += ch === '\xFF' ? ' ' : ch; }
  mem.name = pyRstrip(name);

  const pol = ['N', 'N'];
  let txmode = '', rxmode = '';
  const txtone = _mem.txtone.get(), rxtone = _mem.rxtone.get();
  const dtcsAt = (i) => { if (i < 0 || i >= UV5R_DTCS.length) throw new RadioError(`Memory ${number} has an invalid DTCS code index ${i}`, 'invalid'); return UV5R_DTCS[i]; };
  const tone = (v) => { const t = v / 10.0; if (!(t > 50 && t < 300)) throw new RadioError(`Memory ${number} has an invalid tone ${t}`, 'invalid'); return t; };
  if (txtone === 0 || txtone === 0xFFFF) txmode = '';
  else if (txtone >= 0x0258) { txmode = 'Tone'; mem.rTone = tone(txtone); }
  else { txmode = 'DTCS'; let idx; if (txtone > 0x69) { idx = txtone - 0x6A; pol[0] = 'R'; } else idx = txtone - 1; mem.dtcsCode = dtcsAt(idx); }
  if (rxtone === 0 || rxtone === 0xFFFF) rxmode = '';
  else if (rxtone >= 0x0258) { rxmode = 'Tone'; mem.cTone = tone(rxtone); }
  else { rxmode = 'DTCS'; let idx; if (rxtone >= 0x6A) { idx = rxtone - 0x6A; pol[1] = 'R'; } else idx = rxtone - 1; mem.rxDtcsCode = dtcsAt(idx); }

  if (txmode === 'Tone' && !rxmode) mem.toneMode = 'Tone';
  else if (txmode === rxmode && txmode === 'Tone' && mem.rTone === mem.cTone) mem.toneMode = 'TSQL';
  else if (txmode === rxmode && txmode === 'DTCS' && mem.dtcsCode === mem.rxDtcsCode) mem.toneMode = 'DTCS';
  else if (rxmode || txmode) { mem.toneMode = 'Cross'; mem.crossMode = `${txmode}->${rxmode}`; }
  mem.dtcsPolarity = pol.join('');

  if (!_mem.scan.get()) mem.skip = 'S';
  const levels = m.triPower ? UV5R_POWER_LEVELS3 : UV5R_POWER_LEVELS;
  const lvl = levels[_mem.lowpower.get()] || levels[0];
  mem.power = lvl.label; mem.powerWatts = lvl.watts;
  mem.mode = _mem.wide.get() ? 'FM' : 'NFM';

  mem.extra = { bcl: !!_mem.bcl.get(), pttid: listAt(PTTID_LIST, _mem.pttid.get()), scode: listAt(PTTIDCODE_LIST, _mem.scode.get()) };

  if (m.id === 'gt5r') {
    const f = mem.rxFreqHz;
    if (!((f >= m.vhftx[0] && f < m.vhftx[1]) || (f >= m.uhftx[0] && f < m.uhftx[1]))) { mem.duplex = 'off'; mem.offsetHz = 0; mem.immutable = ['duplex', 'offsetHz']; }
  }
  if (m.id === 'uv5gpro') {
    if (inRange(mem.rxFreqHz, [m.airband])) mem.mode = 'AM';
    else if (mem.mode === 'AM') mem.mode = 'FM';
  }
  return finishMemory(mem);
}
// RadioSettingValueList with an out-of-range index: CHIRP errors on access.
const listAt = (list, i) => (i >= 0 && i < list.length ? list[i] : null);

function setMemory(m, o, mem) {
  const _mem = o.memory.at(mem.number - m.memBase);
  const _nam = o.names.at(mem.number - m.memBase);
  if (mem.empty) { _mem.$fill(0xFF); _nam.$fill(0xFF); return; }

  const wasEmpty = _mem.$raw()[0] === 0xFF;
  let prev = null;
  if (!wasEmpty) prev = { bcl: _mem.bcl.get(), scode: _mem.scode.get(), pttid: _mem.pttid.get() };
  _mem.$fill(0x00);

  _mem.rxfreq = mem.rxFreqHz / 10;
  if (mem.duplex === 'off') for (const b of _mem.txfreq) b.setRaw(0xFF);
  else if (mem.duplex === 'split') _mem.txfreq = mem.offsetHz / 10;
  else if (mem.duplex === '+') _mem.txfreq = (mem.rxFreqHz + mem.offsetHz) / 10;
  else if (mem.duplex === '-') _mem.txfreq = (mem.rxFreqHz - mem.offsetHz) / 10;
  else _mem.txfreq = mem.rxFreqHz / 10;

  for (let i = 0; i < 7; i++) _nam.name.at(i).set(i < mem.name.length ? mem.name[i] : '\xFF');

  let rxmode = '', txmode = '';
  const dIdx = (code) => { const i = UV5R_DTCS.indexOf(code); if (i < 0) throw new RadioError(`DTCS code ${code} not supported`, 'invalid'); return i; };
  const t10 = (t) => Math.trunc(t * 10);
  if (mem.toneMode === 'Tone') { _mem.txtone = t10(mem.rTone); _mem.rxtone = 0; }
  else if (mem.toneMode === 'TSQL') { _mem.txtone = t10(mem.cTone); _mem.rxtone = t10(mem.cTone); }
  else if (mem.toneMode === 'DTCS') { rxmode = txmode = 'DTCS'; _mem.txtone = dIdx(mem.dtcsCode) + 1; _mem.rxtone = dIdx(mem.dtcsCode) + 1; }
  else if (mem.toneMode === 'Cross') {
    [txmode, rxmode] = splitCross(mem.crossMode);
    if (txmode === 'Tone') _mem.txtone = t10(mem.rTone);
    else if (txmode === 'DTCS') _mem.txtone = dIdx(mem.dtcsCode) + 1;
    else _mem.txtone = 0;
    if (rxmode === 'Tone') _mem.rxtone = t10(mem.cTone);
    else if (rxmode === 'DTCS') _mem.rxtone = dIdx(mem.rxDtcsCode) + 1;
    else _mem.rxtone = 0;
  } else { _mem.rxtone = 0; _mem.txtone = 0; }
  if (txmode === 'DTCS' && mem.dtcsPolarity[0] === 'R') _mem.txtone = _mem.txtone.get() + 0x69;
  if (rxmode === 'DTCS' && mem.dtcsPolarity[1] === 'R') _mem.rxtone = _mem.rxtone.get() + 0x69;

  _mem.scan = mem.skip !== 'S' ? 1 : 0;
  _mem.wide = mem.mode === 'FM' ? 1 : 0;

  if (mem.power != null) {
    const levels = m.triPower ? UV5R_POWER_LEVELS3 : UV5R_POWER_LEVELS;
    // tri-power matches by name, two-level by power (CHIRP compares dBm)
    let i = m.triPower ? levels.findIndex(l => l.label === mem.power) : levels.findIndex(l => l.label === mem.power);
    if (i < 0 && mem.powerWatts != null) i = levels.findIndex(l => Math.abs(l.watts - mem.powerWatts) < 1e-9);
    if (i < 0) throw new RadioError(`Power level ${mem.power} not supported`, 'invalid');
    _mem.lowpower = i;
  } else _mem.lowpower = 0;

  if (!wasEmpty) { _mem.bcl = prev.bcl; _mem.scode = prev.scode; _mem.pttid = prev.pttid; }
  const ex = mem.extra || {};
  if ('bcl' in ex) _mem.bcl = ex.bcl ? 1 : 0;
  if ('pttid' in ex && ex.pttid != null) { const i = PTTID_LIST.indexOf(ex.pttid); if (i < 0) throw new RadioError(`PTT ID ${ex.pttid} not valid`, 'invalid'); _mem.pttid = i; }
  if ('scode' in ex && ex.scode != null) { const i = PTTIDCODE_LIST.indexOf(String(ex.scode)); if (i < 0) throw new RadioError(`PTT ID code ${ex.scode} not valid`, 'invalid'); _mem.scode = i; }
}

// ---------- settings ----------
const asciiFilter = (s) => [...s].map(c => CHARSET_ASCII.includes(c) ? c : ' ').join('');
const padTo = (s, n) => s.padEnd(n, ' ');


function settingsDefs(m, o, img) {
  const s = (k) => field('settings.' + k);
  const L = (key, label, group, list, path = key, clamp = null) => {
    const f = field(path.includes('.') ? path : 'settings.' + path);
    return listSetting(key, label, group, list, (x) => { const v = f.get(x); return clamp ? clamp(v) : v; }, (x, i) => f.set(x, i));
  };
  const Bo = (key, label, group, path = key) => { const f = field(path.includes('.') ? path : 'settings.' + path); return boolSetting(key, label, group, f.get, f.set); };
  const I = (key, label, group, min, max, path = key) => { const f = field(path.includes('.') ? path : 'settings.' + path); return intSetting(key, label, group, min, max, (x) => { const v = f.get(x); return v; }, f.set); };
  const uv6 = m.model === 'UV-6';
  const d = [];

  d.push(I('squelch', 'Carrier Squelch Level', 'basic', 0, 9));
  d.push(L('save', 'Battery Saver', 'basic', SAVE_LIST));
  d.push(L('vox', 'VOX Sensitivity', 'advanced', VOX_LIST));
  if (uv6) d.push(Bo('autolk', 'Vox', 'advanced'));
  if (!uv6) d.push(I('abr', 'Backlight Timeout', 'basic', 0, 24));
  d.push(Bo('tdr', 'Dual Watch', 'advanced'));
  if (uv6) { d.push(L('tdrch', 'Dual Watch Channel', 'advanced', TDRCH_LIST)); d.push(Bo('tdrab', 'Dual Watch TX Priority', 'advanced')); }
  else d.push(L('tdrab', 'Dual Watch TX Priority', 'advanced', TDRAB_LIST));
  if (uv6) d.push(Bo('alarm', 'Alarm Sound', 'advanced'));
  d.push(L('almod', 'Alarm Mode', 'advanced', ALMOD_LIST, 'almod', (v) => v > 0x02 ? 0x01 : v));
  d.push(Bo('beep', 'Beep', 'basic'));
  d.push(L('timeout', 'Timeout Timer', 'basic', TIMEOUT_LIST));
  // the voice setting depends on firmware; isOrig may throw on odd images, CHIRP then shows no settings
  const voiceBool = (() => { try { return (isOrig(m, img) && myVersion(img) < 251) || ['TI-F8+', 'TS-T9+'].includes(m.model); } catch (e) { return e; } })();
  if (voiceBool instanceof Error) d.push({ key: 'voice', label: 'Voice', group: 'advanced', type: 'list', options: VOICE_LIST, get: () => { throw voiceBool; }, set: () => { throw voiceBool; } });
  else if (voiceBool) d.push(Bo('voice', 'Voice', 'advanced'));
  else d.push(L('voice', 'Voice', 'advanced', VOICE_LIST));
  d.push(L('screv', 'Scan Resume', 'advanced', RESUME_LIST));
  if (!uv6) { d.push(L('mdfa', 'Display Mode (A)', 'basic', MODE_LIST)); d.push(L('mdfb', 'Display Mode (B)', 'basic', MODE_LIST)); }
  d.push(Bo('bcl', 'Busy Channel Lockout', 'advanced'));
  if (!uv6) d.push(Bo('autolk', 'Automatic Key Lock', 'advanced'));
  d.push(Bo('fmradio', 'Broadcast FM Radio', 'advanced'));
  if (!uv6) { d.push(L('wtled', 'Standby LED Color', 'basic', COLOR_LIST)); d.push(L('rxled', 'RX LED Color', 'basic', COLOR_LIST)); d.push(L('txled', 'TX LED Color', 'basic', COLOR_LIST)); }
  if (isA(m, 'BaofengUV82Radio')) { d.push(Bo('roger', 'Roger Beep (TX)', 'basic')); d.push(L('rogerrx', 'Roger Beep (RX)', 'basic', ROGERRX_LIST)); }
  else d.push(Bo('roger', 'Roger Beep', 'basic'));
  d.push(Bo('ste', 'Squelch Tail Eliminate (HT to HT)', 'advanced'));
  d.push(L('rpste', 'Squelch Tail Eliminate (repeater)', 'advanced', RPSTE_LIST));
  d.push(L('rptrl', 'STE Repeater Delay', 'advanced', STEDELAY_LIST));
  if (!uv6) { d.push(Bo('reset', 'RESET Menu', 'advanced')); d.push(Bo('menu', 'All Menus', 'advanced')); }
  if (m.model === 'F-11') d.push(Bo('vfomrlock', 'VFO/MR Button', 'advanced'));
  if (isA(m, 'BaofengUV82Radio')) d.push(Bo('vfomrlock', 'VFO/MR Switching (UV-82C only)', 'advanced'));
  if (m.model === 'UV-82HP') d.push(Bo('vfomrlock', 'VFO/MR Switching (BTech UV-82HP only)', 'advanced'));
  if (isA(m, 'BaofengUV82Radio')) d.push(Bo('singleptt', 'Single PTT (UV-82C only)', 'advanced'));
  if (m.model === 'UV-82HP') d.push(Bo('singleptt', 'Single PTT (BTech UV-82HP only)', 'advanced'));
  if (m.model === 'UV-82HP') d.push(L('tdrch', 'Tone Burst Frequency (BTech UV-82HP only)', 'advanced', RTONE_LIST));

  if (img.length === 0x1808) return d;      // old image, no aux block

  if (!uv6) {
    // other
    const msg = (path, label, ro) => strSetting(path, label, 'other', 7,
      (x) => asciiFilter(x.$path(path).str()),
      (x, v) => { x.$path(path).set(padTo(v, 7)); }, { readOnly: ro, charset: CHARSET_ASCII });
    d.push(msg('firmware_msg.line1', 'Firmware Message 1', true));
    d.push(msg('firmware_msg.line2', 'Firmware Message 2', true));
    d.push(msg('sixpoweron_msg.line1', '6+Power-On Message 1', true));
    d.push(msg('sixpoweron_msg.line2', '6+Power-On Message 2', true));
    d.push(msg('poweron_msg.line1', 'Power-On Message 1', false));
    d.push(msg('poweron_msg.line2', 'Power-On Message 2', false));
    let limit;
    try { limit = isOrig(m, img) ? 'limits_old' : 'limits_new'; } catch { limit = 'limits_new'; }
    const lim = (band, part, label) => intSetting(`${limit}.${band}.${part}`, label, 'other', 1, 1000,
      (x) => x.$path(`${limit}.${band}.${part}`).int(), (x, v) => x.$path(`${limit}.${band}.${part}`).set(v));
    d.push(lim('vhf', 'lower', 'VHF Lower Limit (MHz)'));
    d.push(lim('vhf', 'upper', 'VHF Upper Limit (MHz)'));
    d.push(Bo(`${limit}.vhf.enable`, 'VHF TX Enabled', 'other'));
    d.push(lim('uhf', 'lower', 'UHF Lower Limit (MHz)'));
    d.push(lim('uhf', 'upper', 'UHF Upper Limit (MHz)'));
    d.push(Bo(`${limit}.uhf.enable`, 'UHF TX Enabled', 'other'));
    d.push(L('ponmsg', 'Power-On Message', 'other', PONMSG_LIST));

    // work mode
    d.push(L('displayab', 'Display', 'workmode', AB_LIST));
    d.push(L('workmode', 'VFO/MR Mode', 'workmode', WORKMODE_LIST));
    d.push(Bo('keylock', 'Keypad Lock', 'workmode'));
    d.push(I('wmchannel.mrcha', 'MR A Channel', 'workmode', 0, 127));
    d.push(I('wmchannel.mrchb', 'MR B Channel', 'workmode', 0, 127));
    for (const v of ['vfoa', 'vfob']) {
      const AB = v === 'vfoa' ? 'A' : 'B';
      d.push(strSetting(`${v}.freq`, `VFO ${AB} Frequency`, 'workmode', 10,
        (x) => padTo(formatFreqBcd(x[v].freq), 10),
        (x, val) => {
          const hz = parseFreq(val);
          if (hz >= 17400000 && hz < 40000000) throw new Error("Can't be between 174.00000-400.00000");
          const value = hz / 10;
          x[v].band = value >= 40000000 ? 1 : 0;
          setDigits(x[v].freq, value, 8);
        }, { charset: CHARSET_ASCII, format: 'freq' }));
    }
    d.push(L('vfoa.sftd', 'VFO A Shift', 'workmode', SHIFTD_LIST));
    d.push(L('vfob.sftd', 'VFO B Shift', 'workmode', SHIFTD_LIST));
    for (const v of ['vfoa', 'vfob']) {
      const AB = v === 'vfoa' ? 'A' : 'B';
      d.push(strSetting(`${v}.offset`, `VFO ${AB} Offset (0.0-999.999)`, 'workmode', 10,
        (x) => { let r = 0; for (const b of x[v].offset) r = r * 10 + b.get(); return padTo(formatFreq(r * 1000), 10); },
        (x, val) => setDigits(x[v].offset, parseFreq(val) / 1000, 6), { charset: CHARSET_ASCII, format: 'offset' }));
    }
    if (m.triPower) {
      d.push(L('vfoa.txpower3', 'VFO A Power', 'workmode', TXPOWER3_LIST, 'vfoa.txpower3', (v) => v > 0x02 ? 0x00 : v));
      d.push(L('vfob.txpower3', 'VFO B Power', 'workmode', TXPOWER3_LIST, 'vfob.txpower3', (v) => v > 0x02 ? 0x00 : v));
    } else {
      d.push(L('vfoa.txpower', 'VFO A Power', 'workmode', TXPOWER_LIST));
      d.push(L('vfob.txpower', 'VFO B Power', 'workmode', TXPOWER_LIST));
    }
    d.push(L('vfoa.widenarr', 'VFO A Bandwidth', 'workmode', BANDWIDTH_LIST));
    d.push(L('vfob.widenarr', 'VFO B Bandwidth', 'workmode', BANDWIDTH_LIST));
    d.push(L('vfoa.scode', 'VFO A PTT-ID', 'workmode', PTTIDCODE_LIST));
    d.push(L('vfob.scode', 'VFO B PTT-ID', 'workmode', PTTIDCODE_LIST));
    let orig = false; try { orig = isOrig(m, img); } catch { orig = false; }
    const steps = orig ? STEP_LIST : STEP291_LIST;
    d.push(L('vfoa.step', 'VFO A Tuning Step', 'workmode', steps));
    d.push(L('vfob.step', 'VFO B Tuning Step', 'workmode', steps));
  }

  // DTMF
  const fw1 = (() => { try { return o.firmware_msg.line1.str(); } catch { return ''; } })();
  const dtmfchars = fw1 === 'HN5RV01' ? '0123456789ABCD*#' : '0123456789 *#ABCD';
  const codeStr = (arr, chars) => arr.items.filter(e => e.get() < 0x1F).map(e => { const c = chars[e.get()]; if (c === undefined) throw new Error('string index out of range'); return c; }).join('');
  const applyCode = (arr, val, n) => { for (let j = 0; j < n; j++) { const i = j < val.length ? dtmfchars.indexOf(val[j]) : -1; arr.at(j).set(j < val.length ? (i < 0 ? 0xFF : i) : 0xFF); } };
  for (let i = 0; i < 15; i++) {
    d.push(strSetting(`pttid/${i}.code`, `PTT ID Code ${i + 1}`, 'dtmf', 5,
      (x) => codeStr(x.pttid.at(i).code, dtmfchars), (x, v) => applyCode(x.pttid.at(i).code, v, 5), { charset: dtmfchars }));
  }
  d.push(strSetting('ani.code', 'ANI Code', 'dtmf', 5, (x) => codeStr(x.ani.code, '0123456789'), (x, v) => applyCode(x.ani.code, v, 5), { charset: '0123456789' }));
  d.push(L('ani.aniid', 'ANI ID', 'dtmf', PTTID_LIST));
  d.push(strSetting('ani.alarmcode', 'Alarm Code', 'dtmf', 3, (x) => codeStr(x.ani.alarmcode, dtmfchars), (x, v) => applyCode(x.ani.alarmcode, v, 3), { charset: dtmfchars }));
  d.push(L('dtmfst', 'DTMF Sidetone', 'dtmf', DTMFST_LIST));
  d.push(L('ani.dtmfon', 'DTMF Speed (on)', 'dtmf', DTMFSPEED_LIST, 'ani.dtmfon', (v) => v > 0xC3 ? 0x00 : v));
  d.push(L('ani.dtmfoff', 'DTMF Speed (off)', 'dtmf', DTMFSPEED_LIST, 'ani.dtmfoff', (v) => v > 0xC3 ? 0x00 : v));
  d.push(I('pttlt', 'PTT ID Delay', 'dtmf', 0, 50));

  // service
  let svc = false; try { svc = !isOrig(m, img) && m.auxBlock; } catch { svc = false; }
  if (svc) for (const band of ['vhf', 'uhf']) for (let i = 0; i < 10; i++) {
    d.push(I(`squelch_new.${band}.sql${i}`, `${band.toUpperCase()} Squelch ${i}`, 'service', 0, 123));
  }
  return d;
}

// ---------- protocol ----------
async function doIdent(io, magic, secondack = true) {
  io.timeout = 1000;
  for (const b of magic) { await io.write(bytes(b)); await sleep(10); }
  const ack = await io.read(1);
  if (ack.length !== 1 || ack[0] !== 0x06) throw noContact();
  await io.write(bytes(0x02));
  // ident is 8 bytes, or 12 on newer UV-6 (read to the 0xDD terminator)
  const resp = [];
  for (let i = 1; i < 13; i++) {
    const b = await io.read(1);
    resp.push(...b);
    if (b.length && b[0] === 0xDD) break;
  }
  let ident;
  if (resp.length === 8) ident = Uint8Array.from(resp);
  else if (resp.length === 12) ident = Uint8Array.from([resp[0], resp[3], resp[5], ...resp.slice(7)]);
  else throw new RadioError('Unexpected response from radio.', 'bad-response', hex(resp));
  if (secondack) {
    await io.write(bytes(0x06));
    const a = await io.read(1);
    if (a.length !== 1 || a[0] !== 0x06) throw new RadioError('Radio refused clone', 'refused');
  }
  return ident;
}

async function readBlock(io, start, size, first = false) {
  await io.write(bytes(0x53, (start >> 8) & 0xFF, start & 0xFF, size));
  if (!first) {
    const ack = await io.read(1);
    if (ack.length !== 1 || ack[0] !== 0x06) throw new RadioError(`Radio refused to send second block 0x${start.toString(16).padStart(4, '0')}`, 'refused');
  }
  const ans = await io.read(4);
  if (ans.length !== 4) throw new RadioError(`Radio refused to send block 0x${start.toString(16).padStart(4, '0')}`, 'refused');
  const addr = (ans[1] << 8) | ans[2];
  if (ans[0] !== 0x58 || addr !== start || ans[3] !== size) throw new RadioError('Unknown response from radio', 'bad-response', hex(ans));
  const chunk = await io.read(size);
  if (!chunk.length) throw new RadioError(`Radio did not send block 0x${start.toString(16).padStart(4, '0')}`, 'bad-response');
  if (chunk.length !== size) throw new RadioError(`Radio sent incomplete block 0x${start.toString(16).padStart(4, '0')}`, 'bad-response');
  await io.write(bytes(0x06));
  await sleep(50);
  return chunk;
}

async function sendBlock(io, addr, data) {
  await io.write(bytes(0x58, (addr >> 8) & 0xFF, addr & 0xFF, data.length, ...data));
  await sleep(50);
  const ack = await io.read(1);
  if (ack.length !== 1 || ack[0] !== 0x06) throw new RadioError(`Radio refused to accept block 0x${addr.toString(16).padStart(4, '0')}`, 'refused');
}

async function getRadioFirmwareVersion(io) {
  await readBlock(io, 0x1E80, 0x40, true);         // read and disregard: newer radios answer the aux area wrong without it
  const b1 = await readBlock(io, 0x1EC0, 0x40, false);
  const b2 = await readBlock(io, 0x1FC0, 0x40, false);
  return { version: b1.slice(48, 62), droppedByte: b2[15] === 0xFF };
}

async function getAuxDataFromRadio(io) {
  await readBlock(io, 0x1E80, 0x40, true);
  const b1 = await readBlock(io, 0x1EC0, 0x40, false);
  const b2 = await readBlock(io, 0x1F00, 0x40, false);
  const b3 = await readBlock(io, 0x1F40, 0x40, false);
  const b4 = await readBlock(io, 0x1F80, 0x40, false);
  const b5 = await readBlock(io, 0x1FC0, 0x40, false);
  return { version: b1.slice(48, 62), a1: concat([b2, b3.slice(0, 32)]), a2: b3.slice(48, 64), a3: b4.slice(16, 64), droppedByte: b5[15] === 0xFF };
}

const sameMagic = (a, b) => eqBytes(a, b);

async function identRadio(io, idents, log, blacklist = true) {
  let error = null;
  for (const magic of idents) {
    try { return { ident: await doIdent(io, magic), magic }; }
    catch (e) { if (!(e instanceof RadioError)) throw e; error = e; log?.(`uv5r ident ${MAGIC_NAMES.get(magic) || hex(magic)}: ${e.message}`); await sleep(2000); }
  }
  // auto-detect skips this: the probe leaves a UV-5X3 half way into clone
  // mode, and the UV-5X3 driver is tried next anyway
  for (const [magic, reason] of blacklist ? IDENT_BLACKLIST : []) {
    if (idents.some(m => sameMagic(m, magic))) continue;
    try { await doIdent(io, magic, false); }
    catch (e) { if (e instanceof RadioError) continue; throw e; }
    throw new RadioError(`${reason}. Choose that model and try again.`, 'mismatch');
  }
  throw error || noContact();
}

const ALL_IDENTS = [UV5R_MODEL_291, UV5R_MODEL_ORIG, UV5R_MODEL_UV82, UV5R_MODEL_F11, UV5R_MODEL_A58, UV5R_MODEL_UV6, UV5R_MODEL_UV6_ORIG, UV5R_MODEL_UV5G];

/** Pick the model from the magic that worked and the firmware string, CHIRP's model_match order. */
export function resolveModel(magic, version, ident) {
  const cands = MODELS.filter(m => m.idents.some(x => sameMagic(x, magic)));
  const hit = cands.filter(m => m.basetype.some(t => indexOfBytes(version || new Uint8Array(), t) >= 0));
  const chosen = hit[0] || cands[0];
  return { model: chosen, confidence: hit.length ? (hit.length === 1 || hit[0].match ? 'high' : 'medium') : 'low', candidates: (hit.length ? hit : cands).map(m => m.id) };
}

// ---------- the driver ----------
const driver = {
  id: 'uv5r',
  family: 'Baofeng UV-5R',
  baudRate: 9600,
  serial: { baudRate: 9600, dataBits: 8, stopBits: 1, parity: 'none' },
  models: MODELS.map(m => ({ id: m.id, vendor: m.vendor, model: m.model, rclass: m.rclass, aliases: (m.aliases || []).map(([v, n]) => `${v} ${n}`) })),
  matchImage,
  limits(modelId, image = null) {
    const m = byId.get(modelId) || MODELS[0];
    return features(m, image);
  },

  /**
   * Enter clone mode and read the firmware string. Leaves the radio ready for
   * the main block reads, exactly where CHIRP's _do_download is after
   * _get_radio_firmware_version. opts.models narrows the magics tried.
   */
  async identify(io, opts = {}) {
    const idents = opts.model ? byId.get(opts.model).idents : ALL_IDENTS;
    await io.reopen?.(this.serial);
    const { ident, magic } = await identRadio(io, idents, io.log, !!opts.model);
    const m0 = opts.model ? byId.get(opts.model) : null;
    let fw = { version: null, droppedByte: false };
    if (!m0 || m0.auxBlock) {
      // UV-6 class has no aux block; detection still asks, as UV-5R does
      if (!(magic === UV5R_MODEL_UV6 || magic === UV5R_MODEL_UV6_ORIG) || m0?.auxBlock) fw = await getRadioFirmwareVersion(io);
    }
    const r = m0 ? { model: m0, confidence: 'high', candidates: [m0.id] } : resolveModel(magic, fw.version, ident);
    return {
      family: this.id, model: r.model.id, modelName: `${r.model.vendor} ${r.model.model}`, confidence: r.confidence, candidates: r.candidates,
      firmware: fw.version ? pyRstrip(ascii(fw.version).replace(/[^\x20-\x7e]/g, ' ')) : null,
      ident: hex(ident), magic: MAGIC_NAMES.get(magic), droppedByte: fw.droppedByte,
      session: { ident, magic, version: fw.version, droppedByte: fw.droppedByte, model: r.model.id, at: Date.now(), auxRead: fw.version != null },
    };
  },

  async download(io, onProgress, session = null) {
    if (!session) session = (await this.identify(io)).session;
    const m = byId.get(session.model);
    const chunks = [session.ident];
    if (!m.auxBlock) {
      if (session.auxRead) throw new RadioError('Session state does not fit this model', 'invalid');
      await readBlock(io, 0x0000, 0x40, true);
    } else if (!session.auxRead) {
      const fw = await getRadioFirmwareVersion(io);
      session.droppedByte = fw.droppedByte; session.version = fw.version;
    }
    const total = 0x1800 + (m.auxBlock ? 0x140 : 0);
    for (let i = 0; i < 0x1800; i += 0x40) {
      chunks.push(await readBlock(io, i, 0x40, false));
      progress(onProgress, 'Reading from radio', i + 0x40, total);
    }
    if (m.auxBlock) {
      if (session.droppedByte) {
        for (let i = 0x1EC0; i < 0x1FC0; i += 0x40) chunks.push(await readBlock(io, i, 0x40, false));
        for (let i = 0x1FC0; i < 0x2000; i += 0x10) chunks.push(await readBlock(io, i, 0x10, false));
      } else {
        for (let i = 0x1EC0; i < 0x2000; i += 0x40) { chunks.push(await readBlock(io, i, 0x40, false)); progress(onProgress, 'Reading from radio', 0x1800 + i - 0x1EC0 + 0x40, total); }
      }
    }
    progress(onProgress, 'Read complete', total, total);
    return { image: concat(chunks), model: m.id };
  },

  async upload(io, image, onProgress, opts = {}) {
    const m = byId.get(opts.model) || MODELS[0];
    await io.reopen?.(this.serial);
    const { ident } = await identRadio(io, m.idents, io.log);
    const radioUpper = ident[3], imageUpper = upperBand(image);
    if (imageUpper === VHF_220_RADIO || radioUpper === VHF_220_RADIO) {
      if (imageUpper !== radioUpper) throw new RadioError('Image not supported by radio', 'mismatch');
    }
    let rangesMain, rangesAux;
    const mainDefault = [[0x0008, 0x0CF8], [0x0D08, 0x0DF8], [0x0E08, 0x1808]];
    if (!m.auxBlock) { rangesMain = mainDefault; rangesAux = []; }
    else {
      const aux = await getAuxDataFromRadio(io);
      let radioIsOrig = false;
      const bi = indexOfBytes(aux.version, B('BFB'));
      if (bi >= 0) radioIsOrig = parseInt(ascii(aux.version.slice(bi + 3, bi + 6)), 10) < 291;
      const imageIsOrig = isOrig(m, image);
      if (imageIsOrig !== radioIsOrig) throw new RadioError('Image not supported by radio', 'mismatch');
      const auxMatched = eqBytes(image.slice(0x1848, 0x18A8), aux.a1) && eqBytes(image.slice(0x18B8, 0x18C8), aux.a2) && eqBytes(image.slice(0x18D8, 0x1908), aux.a3);
      if (aux.droppedByte && !auxMatched) throw new RadioError('Image not supported by radio. Download from this radio first, make changes, then upload to the same radio.', 'mismatch');
      rangesMain = mainDefault;
      if (imageIsOrig) rangesAux = [[0x1EE0, 0x1EF0], [0x1FC0, 0x1FE0]];
      else if (aux.droppedByte || auxMatched) rangesAux = [[0x1EC0, 0x2000]];
      else rangesAux = [[0x1EE0, 0x1EF0], [0x1F60, 0x1F70], [0x1F80, 0x1F90], [0x1FC0, 0x1FD0]];
    }
    const total = [...rangesMain, ...(image.length === 0x1808 ? [] : rangesAux)].reduce((a, [s, e]) => a + (e - s), 0);
    let done = 0;
    for (const [s, e] of rangesMain) for (let i = s; i < e; i += 0x10) {
      await sendBlock(io, i - 0x08, image.slice(i, i + 0x10));
      done += 0x10; progress(onProgress, 'Writing to radio', done, total);
    }
    if (image.length === 0x1808) return;                 // old image, no aux block
    if (m.auxBlock) for (const [s, e] of rangesAux) for (let i = s; i < e; i += 0x10) {
      const a = 0x1808 + (i - 0x1EC0);
      await sendBlock(io, i, image.slice(a, a + 0x10));
      done += 0x10; progress(onProgress, 'Writing to radio', done, total);
    }
    progress(onProgress, 'Write complete', total, total);
  },

  decode(image, opts = {}) {
    const id = opts.model || matchImage(image) || 'uv5r';
    const m = byId.get(id);
    if (!m) throw new RadioError(`Unknown model ${id}`, 'unsupported');
    const img = Uint8Array.from(image);
    const o = parseImage(img);
    const memories = [], errors = [];
    for (let n = m.memBase; n < m.memBase + 128; n++) {
      try { memories.push(getMemory(m, o, n)); }
      catch (e) { errors.push({ number: n, message: e.message }); memories.push({ ...newMemory(n, false), error: e.message }); }
    }
    const defs = settingsDefs(m, o, img);
    const st = readSettings(defs, o);
    return { family: this.id, model: m.id, modelName: `${m.vendor} ${m.model}`, vendor: m.vendor, modelLabel: m.model, rclass: m.rclass,
      memories, settings: st.values, settingErrors: st.errors, settingsSchema: schemaOf(defs), errors, features: features(m, img) };
  },

  /** Apply changed memories/settings onto a copy of image. Never touches untouched memories. */
  encode(image, memories = [], settings = null, opts = {}) {
    const id = opts.model || matchImage(image) || 'uv5r';
    const m = byId.get(id);
    const img = Uint8Array.from(image);
    const o = parseImage(img);
    const errs = [];
    for (const mem of memories) {
      if (mem.number < m.memBase || mem.number > m.memBase + 127) { errs.push({ number: mem.number, message: 'Location out of range' }); continue; }
      let cur = null;
      try { cur = getMemory(m, o, mem.number); } catch { cur = null; }
      if (!cur && mem.error) continue;                    // undecodable and untouched: leave the bytes alone
      if (!opts.force && cur && !memChanged(cur, mem) && !extraChanged(cur, mem)) continue;
      try { setMemory(m, o, mem); } catch (e) { errs.push({ number: mem.number, message: e.message }); }
    }
    const serr = writeSettings(settingsDefs(m, o, img), o, settings);
    if (errs.length || serr.length) throw new RadioError('Some changes could not be encoded', 'invalid', { memories: errs, settings: serr });
    return img;
  },
};

function extraChanged(cur, mem) {
  if (!mem.extra) return false;
  return Object.keys(mem.extra).some(k => mem.extra[k] !== cur.extra[k]);
}

export default driver;
export { MODELS, MEM_FORMAT, getMemory as _getMemory, setMemory as _setMemory, parseImage as _parseImage, settingsDefs as _settingsDefs };
