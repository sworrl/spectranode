// SPDX-License-Identifier: GPL-3.0-or-later
// baofeng_common: the clone protocol and memory codec shared by the
// BaofengCommonHT radios (UV-5X3, UV-5R-3 and kin). 9600 8N1, magic sent in
// one write, a 0xAA..0xDD ident, 0x40 reads, 0x10 writes, ident appended to
// the end of the image.
// Ported from CHIRP chirp/drivers/baofeng_common.py, Copyright 2016
// Jim Unroe KC9HI <rock.unroe@gmail.com>.
// JavaScript port Copyright 2026 sworrl.
//
// This program is free software: you can redistribute it and/or modify it
// under the terms of the GNU General Public License as published by the Free
// Software Foundation, either version 3 of the License, or (at your option)
// any later version. It is distributed WITHOUT ANY WARRANTY; see
// <https://www.gnu.org/licenses/>.

'use strict';

import { newMemory, isSplit, splitCross } from '../model.js';
import {
  RadioError, noContact, sleep, hex, bytes, concat, eqBytes, progress, frame, cleanBuffer, rawrecv, rawsend,
  STIMEOUT, finishMemory, pyRstrip, formatFreqBcd,
} from './common.js';

export const TXPOWER_HIGH = 0x00;
export const TXPOWER_LOW = 0x02;

// ---------- protocol ----------
export async function bfcDoIdent(io, magic, respLen) {
  io.timeout = STIMEOUT;
  await cleanBuffer(io);
  await rawsend(io, magic);
  const ack = await rawrecv(io, 1);
  if (ack[0] !== 0x06) throw new RadioError('Unexpected response from radio', 'bad-response', hex(ack));
  await rawsend(io, bytes(0x02));
  const ident = await rawrecv(io, respLen);
  if (ident[0] !== 0xAA || ident[ident.length - 1] !== 0xDD) throw new RadioError('Unexpected response from radio.', 'bad-response', hex(ident));
  await rawsend(io, bytes(0x06));
  const ack2 = await rawrecv(io, 1);
  if (ack2[0] !== 0x06) throw new RadioError('Radio refused clone', 'refused');
  return ident;
}

export async function bfcIdentRadio(io, magics, respLen) {
  let error = null;
  for (const magic of magics) {
    try { return { ident: await bfcDoIdent(io, magic, respLen), magic }; }
    catch (e) { if (!(e instanceof RadioError)) throw e; error = e; io.log?.(`bfc ident ${hex(magic)}: ${e.message}`); await sleep(2000); }
  }
  throw error || new RadioError('No response from radio', 'no-contact');
}

export async function bfcReadBlock(io, start, size, first, ackBlock = true) {
  await io.write(bytes(0x53, (start >> 8) & 0xFF, start & 0xFF, size));
  if (ackBlock && !first) {
    const ack = await io.read(1);
    if (ack.length !== 1 || ack[0] !== 0x06) throw new RadioError(`Radio refused to send second block 0x${start.toString(16).padStart(4, '0')}`, 'refused');
  }
  const ans = await io.read(4);
  if (ans.length !== 4) throw new RadioError(`Radio refused to send block 0x${start.toString(16).padStart(4, '0')}`, 'refused');
  if (ans[0] !== 0x58 || ((ans[1] << 8) | ans[2]) !== start || ans[3] !== size) throw new RadioError('Unknown response from radio', 'bad-response', hex(ans));
  const chunk = await io.read(size);
  if (!chunk.length) throw new RadioError(`Radio did not send block 0x${start.toString(16).padStart(4, '0')}`, 'bad-response');
  if (chunk.length !== size) throw new RadioError(`Radio sent incomplete block 0x${start.toString(16).padStart(4, '0')}`, 'bad-response');
  await io.write(bytes(0x06));
  await sleep(50);
  return chunk;
}

export async function bfcFirmwareVersion(io, ackBlock) {
  await bfcReadBlock(io, 0x1E80, 0x40, true, ackBlock);
  const b1 = await bfcReadBlock(io, 0x1EC0, 0x40, false, ackBlock);
  const b2 = await bfcReadBlock(io, 0x1FC0, 0x40, false, ackBlock);
  return { version: b1.slice(48, 62), droppedByte: b2[15] === 0xFF };
}

export async function bfcAuxData(io, ackBlock) {
  await bfcReadBlock(io, 0x1E80, 0x40, true, ackBlock);
  const b1 = await bfcReadBlock(io, 0x1EC0, 0x40, false, ackBlock);
  const b2 = await bfcReadBlock(io, 0x1F00, 0x40, false, ackBlock);
  const b3 = await bfcReadBlock(io, 0x1F40, 0x40, false, ackBlock);
  const b4 = await bfcReadBlock(io, 0x1F80, 0x40, false, ackBlock);
  const b5 = await bfcReadBlock(io, 0x1FC0, 0x40, false, ackBlock);
  return { version: b1.slice(48, 62), a1: concat([b2, b3.slice(0, 32)]), a2: b3.slice(48, 64), a3: b4.slice(16, 64), droppedByte: b5[15] === 0xFF };
}

// _recv: header then data, header checked after both arrive
async function bfcRecv(io, addr, length) {
  const hdr = await rawrecv(io, 4);
  const data = await rawrecv(io, length);
  if (((hdr[1] << 8) | hdr[2]) !== addr || hdr[3] !== length || hdr[0] !== 0x58) throw new RadioError('Unknown response from the radio', 'bad-response', hex(hdr));
  return data;
}

/** baofeng_common._download, after ident and the firmware read. */
export async function bfcDownloadBody(io, p, session, onProgress) {
  const blk = p.recvBlockSize;
  let start = 0, end = p.memSize, size = blk, passes = 1;
  if (session.droppedByte) { passes = 2; end = p.memSize - blk; }
  const chunks = [];
  let done = 0;
  for (let pass = 0; pass < passes; pass++) {
    if (pass === 1) { start = p.memSize - blk; end = p.memSize; size = 0x10; }
    for (let addr = start; addr < end; addr += size) {
      await rawsend(io, frame('S', addr, size));
      if (p.ackBlock) {
        const ack = await rawrecv(io, 1);
        if (ack[0] !== 0x06) throw new RadioError(`Radio refused to send block 0x${addr.toString(16).padStart(4, '0')}`, 'refused');
      }
      chunks.push(await bfcRecv(io, addr, size));
      await rawsend(io, bytes(0x06));
      await sleep(50);
      done += size; progress(onProgress, 'Reading from radio', done, p.memSize);
    }
  }
  chunks.push(session.ident);
  return concat(chunks);
}

/** baofeng_common._upload. checkIdent(radioIdent, imageIdent) may refuse. */
export async function bfcUpload(io, image, p, onProgress) {
  await bfcIdentRadio(io, p.magics, p.respLen);
  const aux = await bfcAuxData(io, p.ackBlock);
  if (p.checkIdent) p.checkIdent(aux.version, image.slice(p.fwVerStart, p.fwVerStart + 0x0E));
  const matched = eqBytes(image.slice(0x1F00, 0x1F60), aux.a1) && eqBytes(image.slice(0x1F70, 0x1F80), aux.a2) && eqBytes(image.slice(0x1F90, 0x1FC0), aux.a3);
  if (aux.droppedByte && !matched) throw new RadioError('Image not supported by radio. Download from this radio first, make changes, then upload to the same radio.', 'mismatch');
  const ranges = (aux.droppedByte || (matched && p.vendor !== 'BTECH')) ? [[0x0000, 0x0DF0], [0x0E00, 0x1800], [0x1E80, 0x2000]] : p.ranges;
  const total = ranges.reduce((a, [s, e]) => a + e - s, 0);
  let done = 0;
  for (const [s, e] of ranges) for (let addr = s; addr < e; addr += p.sendBlockSize) {
    const data = image.slice(addr, addr + p.sendBlockSize);
    await rawsend(io, frame('X', addr, p.sendBlockSize, data));
    await sleep(50);
    const ack = await rawrecv(io, 1);
    if (ack[0] !== 0x06) throw new RadioError(`Bad ack writing block 0x${addr.toString(16).padStart(4, '0')}`, 'refused');
    done += p.sendBlockSize; progress(onProgress, 'Writing to radio', done, total);
  }
}

// ---------- memory codec (BaofengCommonHT.get_memory / set_memory) ----------
const txinh = (_mem) => { const r = _mem.txfreq.$raw(); return r.every(b => b === 0xFF) || r.every(b => b === 0x00); };

export function bfcGetMemory(o, number, f, c) {
  const _mem = o.memory.at(number);
  const _nam = o.names.at(number);
  const mem = newMemory(number);
  if (_mem.$raw()[0] === 0xFF) { mem.empty = true; return finishMemory(mem); }
  mem.rxFreqHz = _mem.rxfreq.int() * 10;
  if (txinh(_mem)) { mem.duplex = 'off'; mem.offsetHz = 0; }
  else {
    const tx = _mem.txfreq.int() * 10;
    const off = tx - mem.rxFreqHz;
    if (off !== 0) {
      if (isSplit(f.validBands, mem.rxFreqHz, tx)) { mem.duplex = 'split'; mem.offsetHz = tx; }
      else if (off < 0) { mem.offsetHz = Math.abs(off); mem.duplex = '-'; }
      else { mem.offsetHz = off; mem.duplex = '+'; }
    } else mem.offsetHz = 0;
  }
  let name = '';
  for (const ch of _nam.name) { const x = ch.get(); name += x === '\xFF' ? ' ' : x; }
  mem.name = pyRstrip(name);

  const pol = ['N', 'N'];
  let txmode = '', rxmode = '';
  const tx = _mem.txtone.get(), rx = _mem.rxtone.get();
  const codes = c.dtcs;
  const at = (i) => { if (i < 0 || i >= codes.length) throw new RadioError(`Memory ${number} has an invalid DTCS code index ${i}`, 'invalid'); return codes[i]; };
  const tone = (v) => { const t = v / 10.0; if (!(t > 50 && t < 300)) throw new RadioError(`Memory ${number} has an invalid tone ${t}`, 'invalid'); return t; };
  if (tx === 0 || tx === 0xFFFF) txmode = '';
  else if (tx >= 0x0258) { txmode = 'Tone'; mem.rTone = tone(tx); }
  else { txmode = 'DTCS'; let i; if (tx > 0x69) { i = tx - 0x6A; pol[0] = 'R'; } else i = tx - 1; mem.dtcsCode = at(i); }
  if (rx === 0 || rx === 0xFFFF) rxmode = '';
  else if (rx >= 0x0258) { rxmode = 'Tone'; mem.cTone = tone(rx); }
  else { rxmode = 'DTCS'; let i; if (rx >= 0x6A) { i = rx - 0x6A; pol[1] = 'R'; } else i = rx - 1; mem.rxDtcsCode = at(i); }
  if (txmode === 'Tone' && !rxmode) mem.toneMode = 'Tone';
  else if (txmode === rxmode && txmode === 'Tone' && mem.rTone === mem.cTone) mem.toneMode = 'TSQL';
  else if (txmode === rxmode && txmode === 'DTCS' && mem.dtcsCode === mem.rxDtcsCode) mem.toneMode = 'DTCS';
  else if (rxmode || txmode) { mem.toneMode = 'Cross'; mem.crossMode = `${txmode}->${rxmode}`; }
  mem.dtcsPolarity = pol.join('');
  if (!_mem.scan.get()) mem.skip = 'S';
  const levels = c.powerLevels;
  let lvl;
  if (c.triBand) lvl = _mem.lowpower.get() === TXPOWER_LOW ? levels[1] : levels[0];
  else lvl = levels[_mem.lowpower.get()] || levels[0];
  mem.power = lvl.label; mem.powerWatts = lvl.watts;
  mem.mode = _mem.wide.get() ? 'FM' : 'NFM';
  const li = (list, i) => (i >= 0 && i < list.length ? list[i] : null);
  mem.extra = { bcl: !!_mem.bcl.get(), pttid: li(c.pttidList, _mem.pttid.get()), scode: li(c.scodeList, _mem.scode.get()) };
  return finishMemory(mem);
}

export function bfcSetMemory(o, mem, c) {
  const _mem = o.memory.at(mem.number);
  const _nam = o.names.at(mem.number);
  if (mem.empty) { _mem.$fill(0xFF); _nam.$fill(0xFF); return; }
  _mem.$fill(0x00);
  _mem.rxfreq = mem.rxFreqHz / 10;
  if (mem.duplex === 'off') for (const b of _mem.txfreq) b.setRaw(0xFF);
  else if (mem.duplex === 'split') _mem.txfreq = mem.offsetHz / 10;
  else if (mem.duplex === '+') _mem.txfreq = (mem.rxFreqHz + mem.offsetHz) / 10;
  else if (mem.duplex === '-') _mem.txfreq = (mem.rxFreqHz - mem.offsetHz) / 10;
  else _mem.txfreq = mem.rxFreqHz / 10;
  for (let i = 0; i < c.nameLength; i++) _nam.name.at(i).set(i < mem.name.length ? mem.name[i] : '\xFF');

  let rxmode = '', txmode = '';
  const codes = c.dtcs;
  const dIdx = (code) => { const i = codes.indexOf(code); if (i < 0) throw new RadioError(`DTCS code ${code} not supported`, 'invalid'); return i; };
  const t10 = (t) => Math.trunc(t * 10);
  if (mem.toneMode === 'Tone') { _mem.txtone = t10(mem.rTone); _mem.rxtone = 0; }
  else if (mem.toneMode === 'TSQL') { _mem.txtone = t10(mem.cTone); _mem.rxtone = t10(mem.cTone); }
  else if (mem.toneMode === 'DTCS') { rxmode = txmode = 'DTCS'; _mem.txtone = dIdx(mem.dtcsCode) + 1; _mem.rxtone = dIdx(mem.dtcsCode) + 1; }
  else if (mem.toneMode === 'Cross') {
    [txmode, rxmode] = splitCross(mem.crossMode);
    if (txmode === 'Tone') _mem.txtone = t10(mem.rTone); else if (txmode === 'DTCS') _mem.txtone = dIdx(mem.dtcsCode) + 1; else _mem.txtone = 0;
    if (rxmode === 'Tone') _mem.rxtone = t10(mem.cTone); else if (rxmode === 'DTCS') _mem.rxtone = dIdx(mem.rxDtcsCode) + 1; else _mem.rxtone = 0;
  } else { _mem.rxtone = 0; _mem.txtone = 0; }
  if (txmode === 'DTCS' && mem.dtcsPolarity[0] === 'R') _mem.txtone = _mem.txtone.get() + 0x69;
  if (rxmode === 'DTCS' && mem.dtcsPolarity[1] === 'R') _mem.rxtone = _mem.rxtone.get() + 0x69;
  _mem.scan = mem.skip !== 'S' ? 1 : 0;
  _mem.wide = mem.mode === 'FM' ? 1 : 0;
  const levels = c.powerLevels;
  const idx = mem.power == null ? -1 : levels.findIndex(l => l.label === mem.power);
  if (mem.power != null && idx < 0) throw new RadioError(`Power level ${mem.power} not supported`, 'invalid');
  if (c.triBand) _mem.lowpower = idx === 1 ? TXPOWER_LOW : TXPOWER_HIGH;
  else _mem.lowpower = idx < 0 ? 0 : idx;
  const ex = mem.extra || {};
  if (Object.keys(ex).length) {
    if ('bcl' in ex) _mem.bcl = ex.bcl ? 1 : 0;
    if ('pttid' in ex && ex.pttid != null) { const i = c.pttidList.indexOf(ex.pttid); if (i < 0) throw new RadioError(`PTT ID ${ex.pttid} not valid`, 'invalid'); _mem.pttid = i; }
    if ('scode' in ex && ex.scode != null) { const i = c.scodeList.indexOf(String(ex.scode)); if (i < 0) throw new RadioError(`S-CODE ${ex.scode} not valid`, 'invalid'); _mem.scode = i; }
  } else { _mem.bcl = 0; _mem.pttid = 0; _mem.scode = 0; }
}

/** bfc.bcd_decode_freq: digit bytes to "146.520000" */
export function bcdDecodeFreq(arr) { return formatFreqBcd(arr); }
