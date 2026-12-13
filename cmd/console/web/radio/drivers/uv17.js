// SPDX-License-Identifier: GPL-3.0-or-later
// Baofeng UV-17 and UV-13Pro: 57600 8N1, "PSEARCH" ident, a wear-levelled
// flash where each 4 KiB page carries its own number, so the page map is
// read first and the logical blocks fetched in CHIRP's BLOCK_ORDER.
// Ported from CHIRP chirp/drivers/baofeng_uv17.py, Copyright 2023
// Sander van der Wel <svdwel@icloud.com>.
// JavaScript port Copyright 2026 sworrl.
//
// This program is free software: you can redistribute it and/or modify it
// under the terms of the GNU General Public License as published by the Free
// Software Foundation, either version 3 of the License, or (at your option)
// any later version. It is distributed WITHOUT ANY WARRANTY; see
// <https://www.gnu.org/licenses/>.

'use strict';

import { parse } from '../bitwise.js';
import { BAOFENG_DTCS, CHARSET_ASCII, newMemory, powerLevel } from '../model.js';
import {
  RadioError, bytes, hex, ascii, concat, progress, rawrecv, rawsend, listSetting, boolSetting, strSetting, field,
  readSettings, writeSettings, schemaOf, memChanged, finishMemory,
} from './common.js';
import { UV17PRO_BASE, getMemoryCommon, setMemoryCommon, doIdent, sendMagic, commonBasicDefs, commonDtmfDefs } from './uv17pro.js';

const LIST_DTMFST = ['Off', 'DT-ST', 'ANI-ST', 'DT+ANI'];
const LIST_SAVE = ['Off', '1:1', '1:2', '1:3', '1:4'];
const LIST_SCANMODE = ['Time', 'Carrier', 'Search'];

const MEM_FORMAT = `
    struct channel {
      lbcd rxfreq[4];
      lbcd txfreq[4];
      u8 unused1;
      ul16 rxtone;
      ul16 txtone;
      u8 unknown1:1,
         bcl:1,
         pttid:2,
         unknown2:1,
         wide:1,
         lowpower:1,
         unknown:1;
      u8 scode:4,
         unknown3:3,
         scan:1;
      u8 unknown4;
    };
    ` + `
    struct channelname {
      char name[11];
    };
    struct settings {
      u8 powerondistype;
      u8 unknown0[15];
      char boottext1[10];
      u8 unknown1[6];
      char boottext2[10];
      u8 unknown2[22];
      u8 tot;
      u8 squelch;
      u8 vox;
      u8 powersave: 4,
         unknown3:2,
         voice: 1,
         voicesw: 1;
      u8 backlight;
      u8 beep:1,
         autolock:1,
         unknown4:1,
         tail:1,
         scanmode:2,
         dtmfst:2;
      u8 unknown5:1,
         dualstandby:1,
         roger:1,
         unknown6:3,
         fmenable:1,
         unknown7:1;
      u8 unknown8[9];
      u8 unknown9:6,
         chbdistype:1,
         chadistype:1;
    };
    struct ani {
      u8 unknown[5];
      u8 code[5];
    };
    struct pttid {
      u8 code[5];
    };
    ` + `
    #seekto 0x0030;
    struct {
      struct channel mem[252];
    } mem1;

    #seek 0x10;
    struct {
      struct channel mem[255];
    } mem2;

    #seek 0x10;
    struct {
      struct channel mem[255];
    } mem3;

    #seek 0x10;
    struct {
      struct channel mem[237];
    } mem4;

    #seekto 0x7000;
    struct settings settings;

    struct vfo {
      lbcd rxfreq[4];
      lbcd txfreq[4];
      u8 unused1;
      ul16 rxtone;
      ul16 txtone;
      u8 unknown1:1,
         bcl:1,
         pttid:2,
         unknown2:1,
         wide:1,
         lowpower:1,
         unknown:1;
      u8 scode:4,
         unknown3:3,
         scan:1;
      u8 unknown4;
    };

    #seekto 0x0010;
    struct {
      struct vfo a;
      struct vfo b;
    } vfo;

    #seekto 0x4000;
    struct channelname names1[372];
    #seek 0x4;
    struct channelname names2[372];
    #seek 0x4;
    struct channelname names3[255];

    #seekto 0x8000;
    struct pttid pttid[15];

    struct ani ani;
    `;

const UV17 = {
  ...UV17PRO_BASE, id: 'uv17', model: 'UV-17', rclass: 'UV17', modes: ['FM', 'NFM'],
  blockOrder: [16, 17, 18, 19, 24, 25, 26, 4, 6], memTotal: 0x9000, blockSize: 0x40, baud: 57600,
  idents: [bytes('PSEARCH')], fingerprint: bytes(0x06, ...bytes('UV15999')),
  magics: [[bytes('PASSSTA'), 3], [bytes('SYSINFO'), 1], [bytes(0x56, 0x00, 0x00, 0x0A, 0x0D), 13], [bytes(0x06), 1],
    [bytes(0x56, 0x00, 0x10, 0x0A, 0x0D), 13], [bytes(0x06), 1], [bytes(0x56, 0x00, 0x20, 0x0A, 0x0D), 13], [bytes(0x06), 1]],
  magicMemsize: [bytes(0x56, 0x00, 0x00, 0x00, 0x0A), 11], radioMemsize: 0xffff,
  magics2: [[bytes(0x06), 1], [bytes(0xFF, 0xFF, 0xFF, 0xFF, 0x0C, 0x55, 0x56, 0x31, 0x35, 0x39, 0x39, 0x39), 1], [bytes(0x02), 8], [bytes(0x06), 1]],
  scodeOffset: 1, power: [powerLevel('Low', 1.0), powerLevel('High', 5.0)], nameLength: 11,
  bands: [[136000000, 174000000], [400000000, 520000000]], scodeList: Array.from({ length: 15 }, (_, i) => String(i + 1)),
  squelchList: ['Off', ...'123456789'], listPoweronDisplay: ['Full', 'Message', 'Voltage'],
  listTimeout: ['Off', ...Array.from({ length: 40 }, (_, i) => `${15 + i * 15} sec`)], listVoice: ['Chinese', 'English'],
  listBacklight: ['Always On', ...Array.from({ length: 10 }, (_, i) => `${i + 1} sec`)], listMode: ['Name', 'Frequency'], channels: 999,
  is: ['UV17Pro', 'UV17'],
};
const MODELS = [UV17, { ...UV17, id: 'uv13pro', model: 'UV-13Pro', rclass: 'UV13Pro', radioMemsize: 0x31fff }];
const byId = new Map(MODELS.map(m => [m.id, m]));

// ---------- tones are BCD here ----------
function decodeTone(val) {
  let pol = 'N', mode = '', x = 0;
  if (val === 0 || val === 0xFFFF) x = 0;
  else if (val & 0x8000) {
    mode = 'DTCS';
    x = (val & 0x0f) + ((val >> 4) & 0xf) * 10 + ((val >> 8) & 0xf) * 100;
    if ((val & 0xC000) === 0xC000) pol = 'R';
  } else {
    mode = 'Tone';
    x = ((val & 0x0f) + ((val >> 4) & 0xf) * 10 + ((val >> 8) & 0xf) * 100 + ((val >> 12) & 0xf) * 1000) / 10.0;
  }
  return [mode, x, pol];
}
function encodeTone(el, mode, tone, pol) {
  if (mode === 'Tone') {
    const t = String(Math.trunc(tone * 10)).padStart(4, '0');
    el.set((+t[0] << 12) + (+t[1] << 8) + (+t[2] << 4) + +t[3]);
  } else if (mode === 'DTCS') {
    const t = String(Math.trunc(tone)).padStart(4, '0');
    el.set(0x8000 + (+t[0] << 12) + (+t[1] << 8) + (+t[2] << 4) + +t[3]);
  } else el.set(0);
  if (mode === 'DTCS' && pol === 'R') el.set(el.get() + 0x4000);
}
const CODEC = { decodeTone, encodeTone };

// ---------- channel addressing (flash pages make it non-contiguous) ----------
function rawMem(o, number) {
  const n = number - 1;
  if (n >= 762) return o.mem4.mem.at(n - 762);
  if (n >= 507) return o.mem3.mem.at(n - 507);
  if (n >= 252) return o.mem2.mem.at(n - 252);
  return o.mem1.mem.at(n);
}
function channelName(o, number) {
  const n = number - 1;
  if (n >= 744) return o.names3.at(n - 744);
  if (n >= 372) return o.names2.at(n - 372);
  return o.names1.at(n);
}

function getMemory(m, o, number) {
  const mem = newMemory(number);
  getMemoryCommon(m, rawMem(o, number), channelName(o, number).name.str(), mem, CODEC);
  return finishMemory(mem);
}
function setMemory(m, o, mem) {
  const _mem = rawMem(o, mem.number), _nam = channelName(o, mem.number);
  if (mem.empty) { _mem.$fill(0xFF); return; }           // CHIRP leaves the name as is
  _mem.$fill(0x00);
  _nam.name = mem.name.slice(0, m.nameLength).padEnd(11, '\x00');
  setMemoryCommon(m, mem, _mem, CODEC);
}

function features(m) {
  return {
    memoryBounds: [1, m.channels], validBands: m.bands, validModes: m.modes, validTmodes: ['', 'Tone', 'TSQL', 'DTCS', 'Cross'],
    validCrossModes: ['Tone->Tone', 'DTCS->', '->DTCS', 'Tone->DTCS', 'DTCS->Tone', '->Tone', 'DTCS->DTCS'],
    validDuplexes: ['', '-', '+', 'split', 'off'], validDtcsCodes: BAOFENG_DTCS, powerLevels: m.power, nameLength: m.nameLength,
    validChars: m.validChars, validSkips: ['', 'S'], tuningSteps: m.steps, hasNostepTuning: false,
    extra: [{ key: 'bcl', label: 'BCL', type: 'bool' }, { key: 'pttid', label: 'PTT ID', type: 'list', options: ['Off', 'BOT', 'EOT', 'Both'] },
      { key: 'scode', label: 'S-CODE', type: 'list', options: m.scodeList }],
  };
}

const asciiFilter = (s) => [...s].map(c => CHARSET_ASCII.includes(c) ? c : ' ').join('');
function settingsDefs(m, o) {
  const d = commonBasicDefs(m, o);
  for (const k of ['boottext1', 'boottext2']) {
    d.push(strSetting(`settings.${k}`, `Power-On Message ${k.slice(-1)}`, 'basic', 10, (x) => asciiFilter(x.settings[k].str()),
      (x, v) => { x.settings[k] = v.padEnd(10, ' '); }, { charset: CHARSET_ASCII }));
  }
  d.push(listSetting('settings.powersave', 'Battery Saver', 'basic', LIST_SAVE, (x) => { const v = x.settings.powersave.get(); return v > 0x04 ? 0 : v; }, (x, i) => { x.settings.powersave = i; }));
  d.push(listSetting('settings.scanmode', 'Scan Mode', 'basic', LIST_SCANMODE, (x) => x.settings.scanmode.get(), (x, i) => { x.settings.scanmode = i; }));
  d.push(listSetting('settings.dtmfst', 'DTMF Sidetone', 'basic', LIST_DTMFST, (x) => x.settings.dtmfst.get(), (x, i) => { x.settings.dtmfst = i; }));
  const f = field('settings.fmenable');
  d.push(boolSetting('settings.fmenable', 'Enable FM radio', 'basic', f.get, f.set));
  d.push(...commonDtmfDefs(m, o));
  return d;
}

// ---------- protocol ----------
const frame = (cmd, addr, len, data = []) => bytes(cmd.charCodeAt(0), addr & 0xFF, (addr >> 8) & 0xFF, (addr >> 16) & 0xFF, len, ...data);

async function memorySize(io, m) {
  const r = await sendMagic(io, m.magicMemsize[0], m.magicMemsize[1]);
  const size = r[7] | (r[8] << 8) | (r[9] << 16) | (r[10] * 2 ** 24);
  for (const [mg, len] of m.magics2) await sendMagic(io, mg, len);
  return size;
}
async function memoryMap(io, m, size) {
  if (size !== m.radioMemsize) throw new RadioError("Incorrect radio model or model not supported (memory size doesn't match)", 'mismatch');
  const map = [];
  for (let addr = 0x1FFF; addr < size + 0x1000; addr += 0x1000) {
    await rawsend(io, frame('R', addr, 1));
    const b = (await rawrecv(io, 6))[5];
    map.push(((b >> 4) & 0xf) * 10 + (b & 0xf));
    await sendMagic(io, bytes(0x06), 1);
  }
  return map;
}

export function matchImage() { return null; }

const driver = {
  id: 'uv17',
  family: 'Baofeng UV-17 / UV-13Pro',
  serial: { baudRate: 57600, dataBits: 8, stopBits: 1, parity: 'none' },
  models: MODELS.map(m => ({ id: m.id, vendor: m.vendor, model: m.model, rclass: m.rclass, aliases: [] })),
  matchImage,
  limits: (id) => features(byId.get(id) || MODELS[0]),

  async identify(io, opts = {}) {
    await io.reopen?.(this.serial);
    const m0 = byId.get(opts.model || 'uv17');
    const { replies } = await doIdent(io, m0.idents, m0.fingerprint, async () => {
      const out = [];
      for (const [mg, len] of m0.magics) out.push(await sendMagic(io, mg, len));
      return out;
    });
    const size = await memorySize(io, m0);
    const m = opts.model ? m0 : MODELS.find(x => x.radioMemsize === size);
    if (!m) throw new RadioError(`Radio reports a memory size this port does not know (0x${size.toString(16)})`, 'unsupported');
    return {
      family: this.id, model: m.id, modelName: `${m.vendor} ${m.model}`, confidence: 'high', candidates: [m.id],
      firmware: replies[2] ? ascii(replies[2]).replace(/[^\x20-\x7e]/g, '.') : null, memSize: size,
      session: { model: m.id, size, at: Date.now() },
    };
  },

  async download(io, onProgress, session = null) {
    if (!session) session = (await this.identify(io)).session;
    const m = byId.get(session.model);
    const map = await memoryMap(io, m, session.size);
    const chunks = [];
    let n = 0;
    for (const blk of m.blockOrder) {
      if (!map.includes(blk)) throw new RadioError('Radio memory is corrupted. Fix this by uploading a backup image to the radio.', 'bad-response', `block ${blk} not in ${map}`);
      const start = (map.indexOf(blk) + 1) * 0x1000;
      for (let addr = start; addr < start + 0x1000; addr += m.blockSize) {
        await rawsend(io, frame('R', addr, m.blockSize));
        const d = await rawrecv(io, m.blockSize + 5);
        chunks.push(d.slice(5));
        n += m.blockSize; progress(onProgress, 'Reading from radio', n, m.memTotal);
        await sendMagic(io, bytes(0x06), 1);
      }
    }
    return { image: concat(chunks), model: m.id };
  },

  async upload(io, image, onProgress, opts = {}) {
    const m = byId.get(opts.model) || MODELS[0];
    await io.reopen?.(this.serial);
    await doIdent(io, m.idents, m.fingerprint, async () => { for (const [mg, len] of m.magics) await sendMagic(io, mg, len); });
    const map = await memoryMap(io, m, await memorySize(io, m));
    let n = 0;
    for (const blk of m.blockOrder) {
      if (!map.includes(blk)) {
        const i = map.indexOf(165);
        if (i < 0) throw new RadioError('Radio memory map has no free page', 'bad-response');
        map[i] = blk;                                   // interrupted upload: reuse a free page like CHIRP
      }
      const start = (map.indexOf(blk) + 1) * 0x1000;
      const dataStart = m.blockOrder.indexOf(blk) * 0x1000;
      for (let addr = start; addr < start + 0x1000; addr += m.blockSize) {
        const da = dataStart + addr - start;
        await rawsend(io, frame('W', addr, m.blockSize, image.slice(da, da + m.blockSize)));
        const ack = await rawrecv(io, 1);
        if (ack[0] !== 0x06) throw new RadioError(`Bad ack writing block 0x${addr.toString(16).padStart(4, '0')}`, 'refused');
        n += m.blockSize; progress(onProgress, 'Writing to radio', n, m.memTotal);
      }
    }
  },

  decode(image, opts = {}) {
    const m = byId.get(opts.model || 'uv17');
    const img = Uint8Array.from(image);
    const o = parse(MEM_FORMAT, img);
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
    const m = byId.get(opts.model || 'uv17');
    const img = Uint8Array.from(image);
    const o = parse(MEM_FORMAT, img);
    const errs = [];
    for (const mem of memories) {
      if (mem.number < 1 || mem.number > m.channels) { errs.push({ number: mem.number, message: 'Location out of range' }); continue; }
      let cur = null;
      try { cur = getMemory(m, o, mem.number); } catch { cur = null; }
      if (!cur && mem.error) continue;
      if (!opts.force && cur && !memChanged(cur, mem) && !(mem.extra && Object.keys(mem.extra).some(k => mem.extra[k] !== cur.extra[k]))) continue;
      try { setMemory(m, o, mem); } catch (e) { errs.push({ number: mem.number, message: e.message }); }
    }
    const serr = writeSettings(settingsDefs(m, o), o, settings);
    if (errs.length || serr.length) throw new RadioError('Some changes could not be encoded', 'invalid', { memories: errs, settings: serr });
    return img;
  },
};

export default driver;
