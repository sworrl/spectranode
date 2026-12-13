// SPDX-License-Identifier: GPL-3.0-or-later
// BTECH UV-5X3 and MTC UV-5R-3 (the tri-band UV-5R, a.k.a. UV-5R III).
// baofeng_common protocol at 9600, 0x2000 bytes plus the 14-byte ident.
// Ported from CHIRP chirp/drivers/uv5x3.py, Copyright 2016 Jim Unroe KC9HI
// <rock.unroe@gmail.com>.
// JavaScript port Copyright 2026 sworrl.
//
// This program is free software: you can redistribute it and/or modify it
// under the terms of the GNU General Public License as published by the Free
// Software Foundation, either version 3 of the License, or (at your option)
// any later version. It is distributed WITHOUT ANY WARRANTY; see
// <https://www.gnu.org/licenses/>.

'use strict';

import { parse } from '../bitwise.js';
import { BAOFENG_DTCS, CHARSET_ALPHANUMERIC, CHARSET_ASCII, powerLevel, parseFreq, formatFreq } from '../model.js';
import {
  RadioError, bytes, hex, ascii, eqBytes, progress, listSetting, intSetting, boolSetting, strSetting, field,
  readSettings, writeSettings, schemaOf, memChanged, pyRstrip, formatFreqBcd, setDigits,
} from './common.js';
import { bfcIdentRadio, bfcFirmwareVersion, bfcDownloadBody, bfcUpload, bfcGetMemory, bfcSetMemory } from './bfc.js';

const MSTRING_UV5X3 = bytes(0x50, 0x0D, 0x0C, 0x20, 0x16, 0x03, 0x28);
const MSTRING_UV5R3 = bytes(0x50, 0x0D, 0x0C, 0x20, 0x17, 0x09, 0x19);
const UV5X3_FP = ['UVVG306', 'UVVG301', 'UVVG302'];
const UV5R3_FP = ['5R31709'];

const DTMF_CHARS = ' 1234567890*#ABCD';
const STEPS = [2.5, 5.0, 6.25, 10.0, 12.5, 20.0, 25.0, 50.0];
const LIST_AB = ['A', 'B'];
const LIST_ALMOD = ['Site', 'Tone', 'Code'];
const LIST_BANDWIDTH = ['Wide', 'Narrow'];
const LIST_COLOR = ['Off', 'Blue', 'Orange', 'Purple'];
const LIST_DELAYPROCTIME = Array.from({ length: 40 }, (_, i) => `${100 + i * 100} ms`);
const LIST_DTMFSPEED = Array.from({ length: 196 }, (_, i) => `${50 + i * 10} ms`);
const LIST_DTMFST = ['Off', 'DT-ST', 'ANI-ST', 'DT+ANI'];
const LIST_MODE = ['Channel', 'Name', 'Frequency'];
const LIST_OFF1TO9 = ['Off', ...'123456789'];
const LIST_OFF1TO10 = [...LIST_OFF1TO9, '10'];
const LIST_OFFAB = ['Off', ...LIST_AB];
const LIST_RESETTIME = Array.from({ length: 160 }, (_, i) => `${100 + i * 100} ms`);
const LIST_RESUME = ['TO', 'CO', 'SE'];
const LIST_PONMSG = ['Full', 'Message'];
const LIST_PTTID = ['Off', 'BOT', 'EOT', 'Both'];
const LIST_SCODE = Array.from({ length: 15 }, (_, i) => String(i + 1));
const LIST_RPSTE = ['Off', ...Array.from({ length: 10 }, (_, i) => String(i + 1))];
const LIST_SAVE = ['Off', '1:1', '1:2', '1:3', '1:4'];
const LIST_SHIFTD = ['Off', '+', '-'];
const LIST_STEDELAY = ['Off', ...Array.from({ length: 10 }, (_, i) => `${(i + 1) * 100} ms`)];
const LIST_STEP = STEPS.map(String).map(s => s.includes('.') ? s : s + '.0');
const LIST_TIMEOUT = Array.from({ length: 40 }, (_, i) => `${15 + i * 15} sec`);
const LIST_TXPOWER = ['High', 'Low'];
const LIST_VOICE = ['Off', 'English', 'Chinese'];
const LIST_WORKMODE = ['Frequency', 'Channel'];
const LIST_DTMF_SPECIAL_DIGITS = ['*', '#', 'A', 'B', 'C', 'D'];
const LIST_DTMF_SPECIAL_VALUES = [0x0B, 0x0C, 0x0D, 0x0E, 0x0F, 0x00];

const MEM_FORMAT = `
    // #seekto 0x0000;
    struct {
      lbcd rxfreq[4];
      lbcd txfreq[4];
      ul16 rxtone;
      ul16 txtone;
      u8 unknown0:4,
         scode:4;
      u8 unknown1;
      u8 unknown2:7,
         lowpower:1;
      u8 unknown3:1,
         wide:1,
         unknown4:2,
         bcl:1,
         scan:1,
         pttid:2;
    } memory[128];

    #seekto 0x0B00;
    struct {
      u8 code[16];
    } pttid[15];

    #seekto 0x0C80;
    struct {
      u8 inspection[8];
      u8 monitor[8];
      u8 alarmcode[8];
      u8 stun[8];
      u8 kill[8];
      u8 revive[8];
      u8 code[7];
      u8 unknown06;
      u8 dtmfon;
      u8 dtmfoff;
      u8 unused00:6,
         aniid:2;
      u8 unknown07[5];
      u8 masterid[5];
      u8 unknown08[3];
      u8 viceid[5];
      u8 unknown09[3];
      u8 unused01:7,
         mastervice:1;
      u8 unused02:3,
         mrevive:1,
         mkill:1,
         mstun:1,
         mmonitor:1,
         minspection:1;
      u8 unused03:3,
         vrevive:1,
         vkill:1,
         vstun:1,
         vmonitor:1,
         vinspection:1;
      u8 unused04:6,
         txdisable:1,
         rxdisable:1;
      u8 groupcode;
      u8 spacecode;
      u8 delayproctime;
      u8 resettime;
    } ani;

    #seekto 0x0E20;
    struct {
      u8 unused00:4,
         squelch:4;
      u8 unused01:5,
         step:3;
      u8 unknown00;
      u8 unused02:5,
         save:3;
      u8 unused03:4,
         vox:4;
      u8 unknown01;
      u8 unused04:4,
         abr:4;
      u8 unused05:7,
         tdr:1;
      u8 unused06:7,
         beep:1;
      u8 unused07:2,
         timeout:6;
      u8 unknown02[4];
      u8 unused09:6,
         voice:2;
      u8 unknown03;
      u8 unused10:6,
         dtmfst:2;
      u8 unknown04;
      u8 unused11:6,
         screv:2;
      u8 unused12:6,
         pttid:2;
      u8 unused13:2,
         pttlt:6;
      u8 unused14:6,
         mdfa:2;
      u8 unused15:6,
         mdfb:2;
      u8 unknown05;
      u8 unused16:7,
         sync:1;
      u8 unknown06[4];
      u8 unused17:6,
         wtled:2;
      u8 unused18:6,
         rxled:2;
      u8 unused19:6,
         txled:2;
      u8 unused20:6,
         almod:2;
      u8 unknown07;
      u8 unused21:6,
         tdrab:2;
      u8 unused22:7,
         ste:1;
      u8 unused23:4,
         rpste:4;
      u8 unused24:4,
         rptrl:4;
      u8 unused25:7,
         ponmsg:1;
      u8 unused26:7,
         roger:1;
      u8 unused27:7,
         dani:1;
      u8 unused28:2,
         dtmfg:6;
      u8 unknown08:7,
         unknown09:1;
      u8 unknown10[3];
      u8 cht;
      u8 unknown11[13];
      u8 displayab:1,
         unknown12:2,
         fmradio:1,
         alarm:1,
         unknown13:1,
         reset:1,
         menu:1;
      u8 unknown14;
      u8 unused29:7,
         workmode:1;
      u8 unused30:7,
         keylock:1;
    } settings;

    #seekto 0x0E76;
    struct {
      u8 unused0:1,
         mrcha:7;
      u8 unused1:1,
         mrchb:7;
    } wmchannel;

    struct vfo {
      u8 unknown0[8];
      u8 freq[8];
      u8 offset[6];
      ul16 rxtone;
      ul16 txtone;
      u8 unused0:7,
         band:1;
      u8 unknown3;
      u8 unknown4:2,
         sftd:2,
         scode:4;
      u8 unknown5;
      u8 unknown6:1,
         step:3,
         unknown7:4;
      u8 txpower:1,
         widenarr:1,
         unknown8:6;
    };

    #seekto 0x0F00;
    struct {
      struct vfo a;
      struct vfo b;
    } vfo;

    #seekto 0x0F4E;
    u16 fm_presets;

    #seekto 0x1000;
    struct {
      char name[7];
      u8 unknown[9];
    } names[128];

    struct subvfo {
      u8 freq[8];
      u8 unknown0[8];
    };

    #seekto 0x1E00;
    struct {
      struct subvfo vhf;
      struct subvfo vhf2;
      struct subvfo uhf;
    } subvfoa;

    #seekto 0x1E40;
    struct {
      struct subvfo vhf;
      struct subvfo vhf2;
      struct subvfo uhf;
    } subvfob;

    #seekto 0x1ED0;
    struct {
      char line1[7];
      char line2[7];
    } sixpoweron_msg;

    #seekto 0x1EF0;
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

    #seekto 0x1F60;
    struct {
      struct squelch vhf;
      u8 unknown0[6];
      u8 unknown1[16];
      struct squelch vhf2;
      u8 unknown2[6];
      u8 unknown3[16];
      struct squelch uhf;
    } squelch;

    #seekto 0x1FE0;
    struct {
      char line1[7];
      char line2[7];
    } poweron_msg;

    struct limit {
      u8 enable;
      bbcd lower[2];
      bbcd upper[2];
    };

    #seekto 0x1FF0;
    struct {
      struct limit vhf;
      struct limit vhf2;
      struct limit uhf;
    } limits;

    `;

const POWER_LEVELS = [powerLevel('High', 5.0), powerLevel('Low', 1.0)];
const VALID_CHARS = CHARSET_ALPHANUMERIC + '!@#$%^&*()+-=[]:";\'<>?,./';

const BASE = {
  vendor: 'BTECH', model: 'UV-5X3', rclass: 'UV5X3', fileid: UV5X3_FP, magics: [MSTRING_UV5X3],
  bands: [[130000000, 180000000], [220000000, 226000000], [400000000, 521000000]],
};
const MODELS = [
  { ...BASE, id: 'uv5x3' },
  { ...BASE, id: 'uv5r3', vendor: 'MTC', model: 'UV-5R-3', rclass: 'MTCUV5R3Radio', fileid: UV5R3_FP, magics: [MSTRING_UV5R3],
    bands: [[136000000, 174000000], [200000000, 260000000], [400000000, 521000000]] },
];
const byId = new Map(MODELS.map(m => [m.id, m]));

const P = (m) => ({
  magics: m.magics, respLen: 14, fwVerStart: 0x1EF0, recvBlockSize: 0x40, memSize: 0x2000, ackBlock: true, sendBlockSize: 0x10,
  vendor: m.vendor,
  ranges: [[0x0000, 0x0DF0], [0x0E00, 0x1800], [0x1E00, 0x1E70], [0x1EE0, 0x1EF0], [0x1F60, 0x1F70], [0x1F80, 0x1F90], [0x1FA0, 0x1FB0], [0x1FE0, 0x2000]],
});
const CODEC = { dtcs: BAOFENG_DTCS, powerLevels: POWER_LEVELS, triBand: false, pttidList: LIST_PTTID, scodeList: LIST_SCODE, nameLength: 7 };

function features(m) {
  return {
    memoryBounds: [0, 127], validBands: m.bands, validModes: ['FM', 'NFM'], validTmodes: ['', 'Tone', 'TSQL', 'DTCS', 'Cross'],
    validCrossModes: ['Tone->Tone', 'DTCS->', '->DTCS', 'Tone->DTCS', 'DTCS->Tone', '->Tone', 'DTCS->DTCS'],
    validDuplexes: ['', '-', '+', 'split', 'off'], validDtcsCodes: BAOFENG_DTCS, powerLevels: POWER_LEVELS, nameLength: 7,
    validChars: VALID_CHARS, validSkips: ['', 'S'], tuningSteps: STEPS, hasNostepTuning: false,
    extra: [{ key: 'bcl', label: 'BCL', type: 'bool' }, { key: 'pttid', label: 'PTT ID', type: 'list', options: LIST_PTTID },
      { key: 'scode', label: 'S-CODE', type: 'list', options: LIST_SCODE }],
  };
}

export function matchImage(data) {
  if (data.length !== 0x200E) return null;
  const rid = ascii(data.slice(0x1EF0, 0x1EF7));
  for (const m of MODELS) if (m.fileid.includes(rid)) return m.id;
  return null;
}

// ---------- settings ----------
const asciiFilter = (s) => [...s].map(c => CHARSET_ASCII.includes(c) ? c : ' ').join('');
const clampIdx = (max, dflt) => (v) => v > max ? dflt : v;

function settingsDefs(m, o) {
  const d = [];
  const L = (key, label, group, list, clamp = null) => { const f = field(key); return listSetting(key, label, group, list, (x) => clamp ? clamp(f.get(x)) : f.get(x), (x, i) => f.set(x, i)); };
  const Bo = (key, label, group) => { const f = field(key); return boolSetting(key, label, group, f.get, f.set); };
  const I = (key, label, group, min, max, path = key, clamp = null, extra = {}) => { const f = field(path); return intSetting(key, label, group, min, max, (x) => clamp ? clamp(f.get(x)) : f.get(x), f.set, extra); };
  d.push(L('settings.squelch', 'Squelch', 'basic', LIST_OFF1TO9, clampIdx(0x09, 0)));
  d.push(L('settings.save', 'Battery Saver', 'basic', LIST_SAVE, clampIdx(0x04, 0)));
  d.push(L('settings.vox', 'Vox', 'basic', LIST_OFF1TO10, clampIdx(0x0A, 0)));
  d.push(L('settings.abr', 'Backlight Timeout', 'basic', LIST_OFF1TO10, clampIdx(0x0A, 0)));
  d.push(Bo('settings.tdr', 'Dual Watch', 'basic'));
  d.push(Bo('settings.beep', 'Beep', 'basic'));
  d.push(L('settings.timeout', 'Timeout Timer', 'basic', LIST_TIMEOUT, clampIdx(0x27, 0x03)));
  d.push(L('settings.voice', 'Voice Prompt', 'basic', LIST_VOICE, clampIdx(0x02, 0x01)));
  d.push(L('settings.dtmfst', 'DTMF Sidetone', 'basic', LIST_DTMFST));
  d.push(L('settings.screv', 'Scan Resume', 'basic', LIST_RESUME, clampIdx(0x02, 0x01)));
  d.push(L('settings.pttid', 'When to send PTT ID', 'basic', LIST_PTTID));
  d.push(I('pttlt', 'PTT ID Delay', 'basic', 0, 50, 'settings.pttlt', clampIdx(0x1E, 0x05)));
  d.push(L('settings.mdfa', 'Display Mode (A)', 'basic', LIST_MODE));
  d.push(L('settings.mdfb', 'Display Mode (B)', 'basic', LIST_MODE));
  d.push(Bo('settings.sync', 'Sync A & B', 'basic'));
  d.push(L('settings.wtled', 'Standby LED Color', 'basic', LIST_COLOR));
  d.push(L('settings.rxled', 'RX LED Color', 'basic', LIST_COLOR));
  d.push(L('settings.txled', 'TX LED Color', 'basic', LIST_COLOR));
  d.push(L('settings.almod', 'Alarm Mode', 'basic', LIST_ALMOD, clampIdx(0x02, 0)));
  d.push(L('settings.tdrab', 'Dual Watch TX Priority', 'basic', LIST_OFFAB, clampIdx(0x02, 0)));
  d.push(Bo('settings.ste', 'Squelch Tail Eliminate (HT to HT)', 'basic'));
  d.push(L('settings.rpste', 'Squelch Tail Eliminate (repeater)', 'basic', LIST_RPSTE, clampIdx(0x0A, 0)));
  d.push(L('settings.rptrl', 'STE Repeater Delay', 'basic', LIST_STEDELAY, clampIdx(0x0A, 0)));
  d.push(L('settings.ponmsg', 'Power-On Message', 'basic', LIST_PONMSG));
  d.push(Bo('settings.roger', 'Roger Beep', 'basic'));
  d.push(Bo('settings.dani', 'Decode ANI', 'basic'));
  d.push(I('settings.dtmfg', 'DTMF Gain', 'basic', 0, 60, 'settings.dtmfg', clampIdx(0x3C, 0x14)));
  d.push(Bo('settings.reset', 'RESET Menu', 'advanced'));
  d.push(Bo('settings.menu', 'All Menus', 'advanced'));
  d.push(Bo('settings.fmradio', 'Broadcast FM Radio', 'advanced'));
  d.push(Bo('settings.alarm', 'Alarm Sound', 'advanced'));

  const msg = (path, label, ro) => strSetting(path, label, 'other', 7, (x) => asciiFilter(x.$path(path).str()), (x, v) => x.$path(path).set(v.padEnd(7, ' ')), { readOnly: ro, charset: CHARSET_ASCII });
  d.push(msg('firmware_msg.line1', 'Firmware Message 1', true));
  d.push(msg('firmware_msg.line2', 'Firmware Message 2', true));
  d.push(msg('sixpoweron_msg.line1', '6+Power-On Message 1', true));
  d.push(msg('sixpoweron_msg.line2', '6+Power-On Message 2', true));
  d.push(msg('poweron_msg.line1', 'Power-On Message 1', false));
  d.push(msg('poweron_msg.line2', 'Power-On Message 2', false));

  const fw = o.firmware_msg.line1.str();
  // CHIRP's ("UVVG302" or "5R31709") is just "UVVG302"
  const [vl, vu] = fw === 'UVVG302' ? [136, 174] : [130, 179];
  const [v2l, v2u] = fw === 'UVVG302' ? [200, 230] : fw === '5R31709' ? [200, 260] : [220, 225];
  const [ul, uu] = fw === 'UVVG302' ? [400, 480] : [400, 520];
  const lim = (band, part, label, lo, hi) => intSetting(`limits.${band}.${part}`, label, 'other', lo, hi,
    (x) => { const v = x.limits[band][part].int(); return part === 'lower' ? (v < lo ? lo : v) : (v > hi ? hi : v); },
    (x, v) => x.limits[band][part].set(v));
  d.push(lim('vhf', 'lower', 'VHF Lower Limit (MHz)', vl, vu));
  d.push(lim('vhf', 'upper', 'VHF Upper Limit (MHz)', vl, vu));
  d.push(lim('vhf2', 'lower', 'VHF2 Lower Limit (MHz)', v2l, v2u));
  d.push(lim('vhf2', 'upper', 'VHF2 Upper Limit (MHz)', v2l, v2u));
  d.push(lim('uhf', 'lower', 'UHF Lower Limit (MHz)', ul, uu));
  d.push(lim('uhf', 'upper', 'UHF Upper Limit (MHz)', ul, uu));

  d.push(L('settings.displayab', 'Display', 'work', LIST_AB));
  d.push(L('settings.workmode', 'VFO/MR Mode', 'work', LIST_WORKMODE));
  d.push(Bo('settings.keylock', 'Keypad Lock', 'work'));
  d.push(I('wmchannel.mrcha', 'MR A Channel', 'work', 0, 127));
  d.push(I('wmchannel.mrchb', 'MR B Channel', 'work', 0, 127));

  const limits = (x) => ['vhf', 'vhf2', 'uhf'].flatMap(b => ['lower', 'upper'].map(p => x.limits[b][p].int()));
  const vfoCheck = (x, hz) => {
    const [vl_, vu_, v2l_, v2u_, ul_, uu_] = limits(x);
    if (hz > 99000000 && hz < vl_ * 1e6) throw new Error(`Can't be less than ${vl_}.0000`);
    if ((vu_ + 1) * 1e6 <= hz && hz < v2l_ * 1e6) throw new Error(`Can't be between ${vu_}.9975-${v2l_}.0000`);
    if ((v2u_ + 1) * 1e6 <= hz && hz < ul_ * 1e6) throw new Error(`Can't be between ${v2u_}.9975-${ul_}.0000`);
    if (hz > 99000000 && hz >= (uu_ + 1) * 1e6) throw new Error(`Can't be greater than ${uu_}.9975`);
  };
  const bandCheck = (bi) => (x, hz) => {
    const l = limits(x); const lo = l[bi * 2], hi = l[bi * 2 + 1];
    if ((hi + 1) * 1e6 <= hz || hz < lo * 1e6) throw new Error(`Must be between ${lo}.0000-${hi}.9975`);
  };
  const freqSetting = (key, label, getArr, check, fallback) => strSetting(key, label, 'work', 10,
    (x) => { let s; try { s = formatFreqBcd(getArr(x)); } catch (e) { if (!fallback) throw e; s = '000.000000'; } const hz = parseFreq(s); check(x, hz); return formatFreq(hz); },
    (x, v) => { const hz = parseFreq(v); check(x, hz); setDigits(getArr(x), hz / 10, 8); }, { charset: CHARSET_ASCII, format: 'freq' });
  d.push(freqSetting('vfo.a.freq', 'VFO A Frequency', (x) => x.vfo.a.freq, vfoCheck, false));
  d.push(freqSetting('vfo.b.freq', 'VFO B Frequency', (x) => x.vfo.b.freq, vfoCheck, false));
  for (const [bi, band, nm] of [[0, 'vhf', 'VHF'], [1, 'vhf2', 'VHF2'], [2, 'uhf', 'UHF']]) {
    d.push(freqSetting(`subvfoa.${band}.freq`, `VFO A ${nm} (Saved)`, (x) => x.subvfoa[band].freq, bandCheck(bi), true));
    d.push(freqSetting(`subvfob.${band}.freq`, `VFO B ${nm} (Saved)`, (x) => x.subvfob[band].freq, bandCheck(bi), true));
  }
  d.push(L('vfo.a.sftd', 'VFO A Shift', 'work', LIST_SHIFTD));
  d.push(L('vfo.b.sftd', 'VFO B Shift', 'work', LIST_SHIFTD));
  for (const ab of ['a', 'b']) {
    d.push(strSetting(`vfo.${ab}.offset`, `VFO ${ab.toUpperCase()} Offset`, 'work', 10,
      (x) => { let r = 0; for (const b of x.vfo[ab].offset) r = r * 10 + b.get(); return formatFreq(r * 1000).padEnd(10, ' '); },
      (x, v) => setDigits(x.vfo[ab].offset, parseFreq(v) / 1000, 6), { charset: CHARSET_ASCII, format: 'offset' }));
  }
  d.push(L('vfo.a.txpower', 'VFO A Power', 'work', LIST_TXPOWER));
  d.push(L('vfo.b.txpower', 'VFO B Power', 'work', LIST_TXPOWER));
  d.push(L('vfo.a.widenarr', 'VFO A Bandwidth', 'work', LIST_BANDWIDTH));
  d.push(L('vfo.b.widenarr', 'VFO B Bandwidth', 'work', LIST_BANDWIDTH));
  d.push(L('vfo.a.scode', 'VFO A S-CODE', 'work', LIST_SCODE));
  d.push(L('vfo.b.scode', 'VFO B S-CODE', 'work', LIST_SCODE));
  d.push(L('vfo.a.step', 'VFO A Tuning Step', 'work', LIST_STEP));
  d.push(L('vfo.b.step', 'VFO B Tuning Step', 'work', LIST_STEP));

  d.push({ key: 'fm_presets', label: 'FM Preset(MHz)', group: 'fm_preset', type: 'float', min: 65, max: 108.0, noRandom: true,
    get: (x) => { const p = x.fm_presets.get(); if (p <= 108.0 * 10 - 650) return p / 10.0 + 65; if (p >= 650 && p <= 1080) return p / 10.0; return 76.0; },
    set: (x, v) => { const cur = x.fm_presets.get(); x.fm_presets = cur <= 108.0 * 10 - 650 ? Math.trunc(v * 10 - 650) : Math.trunc(v * 10); } });

  const codeStr = (arr) => arr.items.filter(e => e.get() < 0x1F).map(e => { const c = DTMF_CHARS[e.get()]; if (c === undefined) throw new Error('string index out of range'); return c; }).join('');
  const applyCode = (arr, v, n) => { for (let j = 0; j < n; j++) arr.at(j).set(j < v.length ? DTMF_CHARS.indexOf(v[j]) : 0xFF); };
  const code = (key, label, group, n, getArr, maxLen = n) => strSetting(key, label, group, maxLen, (x) => codeStr(getArr(x)), (x, v) => applyCode(getArr(x), v, n), { charset: DTMF_CHARS, noRandomSpace: true });
  for (let i = 0; i < 15; i++) d.push(code(`pttid/${i}.code`, `Signal Code ${i + 1}`, 'dtmfe', 16, (x) => x.pttid.at(i).code));
  d.push(L('ani.dtmfon', 'DTMF Speed (on)', 'dtmfe', LIST_DTMFSPEED, clampIdx(0xC3, 0x03)));
  d.push(L('ani.dtmfoff', 'DTMF Speed (off)', 'dtmfe', LIST_DTMFSPEED, clampIdx(0xC3, 0x03)));
  d.push(code('ani.code', 'ANI Code', 'dtmfe', 7, (x) => x.ani.code));
  d.push(L('ani.aniid', 'When to send ANI ID', 'dtmfe', LIST_PTTID));
  d.push(Bo('ani.mastervice', 'Master and Vice ID', 'dtmfd'));
  d.push(code('ani.masterid', 'Master Control ID', 'dtmfd', 5, (x) => x.ani.masterid));
  for (const [k, l] of [['minspection', 'Master Inspection'], ['mmonitor', 'Master Monitor'], ['mstun', 'Master Stun'], ['mkill', 'Master Kill'], ['mrevive', 'Master Revive']]) d.push(Bo(`ani.${k}`, l, 'dtmfd'));
  d.push(code('ani.viceid', 'Vice Control ID', 'dtmfd', 5, (x) => x.ani.viceid));
  for (const [k, l] of [['vinspection', 'Vice Inspection'], ['vmonitor', 'Vice Monitor'], ['vstun', 'Vice Stun'], ['vkill', 'Vice Kill'], ['vrevive', 'Vice Revive']]) d.push(Bo(`ani.${k}`, l, 'dtmfd'));
  d.push(code('ani.inspection', 'Inspection Code', 'dtmfd', 8, (x) => x.ani.inspection));
  d.push(code('ani.monitor', 'Monitor Code', 'dtmfd', 8, (x) => x.ani.monitor));
  d.push(code('ani.alarm', 'Alarm Code', 'dtmfd', 8, (x) => x.ani.alarmcode));
  d.push(code('ani.stun', 'Stun Code', 'dtmfd', 8, (x) => x.ani.stun));
  d.push(code('ani.kill', 'Kill Code', 'dtmfd', 8, (x) => x.ani.kill));
  d.push(code('ani.revive', 'Revive Code', 'dtmfd', 8, (x) => x.ani.revive));
  const special = (key, label, dflt) => listSetting(key, label, 'dtmfd', LIST_DTMF_SPECIAL_DIGITS,
    (x) => { const v = x.ani[key.split('.')[1]].get(); const i = LIST_DTMF_SPECIAL_VALUES.indexOf(v); return i >= 0 ? i : LIST_DTMF_SPECIAL_VALUES.indexOf(dflt); },
    (x, i) => { x.ani[key.split('.')[1]] = LIST_DTMF_SPECIAL_VALUES[i]; });
  d.push(special('ani.groupcode', 'Group Code', 0x0B));
  d.push(special('ani.spacecode', 'Space Code', 0x0C));
  d.push(L('ani.resettime', 'Reset Time', 'dtmfd', LIST_RESETTIME, clampIdx(0x9F, 0x4F)));
  d.push(L('ani.delayproctime', 'Delay Processing Time', 'dtmfd', LIST_DELAYPROCTIME, clampIdx(0x27, 0x04)));

  for (const [band, nm] of [['vhf', 'VHF'], ['vhf2', '220'], ['uhf', 'UHF']]) for (let i = 0; i < 10; i++) {
    d.push(I(`squelch.${band}.sql${i}`, `${nm} Squelch ${i}`, 'service', 0, 123, `squelch.${band}.sql${i}`, null, { readOnly: i === 0 }));
  }
  return d;
}

const parseImage = (img) => parse(MEM_FORMAT, img);

const driver = {
  id: 'uv5x3',
  family: 'BTECH UV-5X3 / UV-5R III',
  serial: { baudRate: 9600, dataBits: 8, stopBits: 1, parity: 'none' },
  models: MODELS.map(m => ({ id: m.id, vendor: m.vendor, model: m.model, rclass: m.rclass, aliases: [] })),
  matchImage,
  limits: (id) => features(byId.get(id) || MODELS[0]),

  async identify(io, opts = {}) {
    const cands = opts.model ? [byId.get(opts.model)] : MODELS;
    await io.reopen?.(this.serial);
    const { ident, magic } = await bfcIdentRadio(io, cands.flatMap(m => m.magics), 14);
    const fw = await bfcFirmwareVersion(io, true);
    const byMagic = MODELS.find(m => m.magics.some(x => eqBytes(x, magic)));
    const v = ascii(fw.version.slice(0, 7));
    const byFw = MODELS.find(m => m.fileid.includes(v));
    const model = byFw || byMagic;
    return {
      family: this.id, model: model.id, modelName: `${model.vendor} ${model.model}`, confidence: byFw && byFw === byMagic ? 'high' : 'medium',
      candidates: [model.id], firmware: pyRstrip(ascii(fw.version).replace(/[^\x20-\x7e]/g, ' ')), ident: hex(ident), droppedByte: fw.droppedByte,
      session: { ident, magic, version: fw.version, droppedByte: fw.droppedByte, model: model.id, at: Date.now() },
    };
  },

  async download(io, onProgress, session = null) {
    if (!session) session = (await this.identify(io)).session;
    const m = byId.get(session.model);
    const image = await bfcDownloadBody(io, P(m), session, onProgress);
    progress(onProgress, 'Read complete', 1, 1);
    return { image, model: m.id };
  },

  async upload(io, image, onProgress, opts = {}) {
    const m = byId.get(opts.model) || MODELS[0];
    await io.reopen?.(this.serial);
    await bfcUpload(io, image, P(m), onProgress);
    progress(onProgress, 'Write complete', 1, 1);
  },

  decode(image, opts = {}) {
    const m = byId.get(opts.model || matchImage(image) || 'uv5x3');
    const img = Uint8Array.from(image);
    const o = parseImage(img);
    const f = features(m);
    const memories = [], errors = [];
    for (let n = 0; n < 128; n++) {
      try { memories.push(bfcGetMemory(o, n, f, CODEC)); }
      catch (e) { errors.push({ number: n, message: e.message }); memories.push({ number: n, empty: false, error: e.message }); }
    }
    const defs = settingsDefs(m, o);
    const st = readSettings(defs, o);
    return { family: this.id, model: m.id, modelName: `${m.vendor} ${m.model}`, vendor: m.vendor, modelLabel: m.model, rclass: m.rclass,
      memories, settings: st.values, settingErrors: st.errors, settingsSchema: schemaOf(defs), errors, features: f };
  },

  encode(image, memories = [], settings = null, opts = {}) {
    const m = byId.get(opts.model || matchImage(image) || 'uv5x3');
    const img = Uint8Array.from(image);
    const o = parseImage(img);
    const f = features(m);
    const errs = [];
    for (const mem of memories) {
      if (mem.number < 0 || mem.number > 127) { errs.push({ number: mem.number, message: 'Location out of range' }); continue; }
      let cur = null;
      try { cur = bfcGetMemory(o, mem.number, f, CODEC); } catch { cur = null; }
      if (!cur && mem.error) continue;
      if (!opts.force && cur && !memChanged(cur, mem) && !(mem.extra && Object.keys(mem.extra).some(k => mem.extra[k] !== cur.extra[k]))) continue;
      try { bfcSetMemory(o, mem, CODEC); } catch (e) { errs.push({ number: mem.number, message: e.message }); }
    }
    const serr = writeSettings(settingsDefs(m, o), o, settings);
    if (errs.length || serr.length) throw new RadioError('Some changes could not be encoded', 'invalid', { memories: errs, settings: serr });
    return img;
  },
};

export default driver;
