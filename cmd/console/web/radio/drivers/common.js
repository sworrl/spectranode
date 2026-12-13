// SPDX-License-Identifier: GPL-3.0-or-later
// Driver plumbing shared by every family: errors, the serial byte helpers
// CHIRP's drivers lean on (rawsend/rawrecv/clean_buffer), the settings
// table machinery, and decode/encode that only touches what changed.
// Serial helpers ported from CHIRP chirp/drivers/baofeng_common.py,
// Copyright 2016 Jim Unroe KC9HI <rock.unroe@gmail.com>.
// JavaScript port Copyright 2026 sworrl.
//
// This program is free software: you can redistribute it and/or modify it
// under the terms of the GNU General Public License as published by the Free
// Software Foundation, either version 3 of the License, or (at your option)
// any later version. It is distributed WITHOUT ANY WARRANTY; see
// <https://www.gnu.org/licenses/>.

'use strict';

import { memoryDiff, txFreq, formatFreq } from '../model.js';

// ---------- errors ----------
// code: no-contact (nothing answered), bad-response (something answered,
// not what we expect), refused (radio said no), mismatch (image vs radio),
// timeout, invalid (bad data from us), unsupported.
export class RadioError extends Error {
  constructor(message, code = 'radio', detail = null) { super(message); this.name = 'RadioError'; this.code = code; this.detail = detail; }
}
// CHIRP's RadioNoContactLikelyK1: the usual "nothing came back" for K1 plugs.
export const noContact = () => new RadioError('Radio did not respond. Check that the cable is pushed fully into the radio, the radio is on with the volume up, and the right port is selected.', 'no-contact');

// The pacing CHIRP uses between bytes and blocks. Tests swap clock.sleep for
// a no-op so a simulated clone runs at full speed; the browser never does.
export const clock = { sleep: (ms) => new Promise(r => setTimeout(r, ms)) };
export const sleep = (ms) => clock.sleep(ms);
export const hex = (b) => Array.from(b || [], x => x.toString(16).padStart(2, '0')).join(' ');
export const bytes = (...parts) => {
  const arr = [];
  for (const p of parts) {
    if (typeof p === 'number') arr.push(p);
    else if (typeof p === 'string') for (const c of p) arr.push(c.charCodeAt(0));
    else arr.push(...p);
  }
  return Uint8Array.from(arr);
};
export const ascii = (b) => String.fromCharCode(...b);
export const eqBytes = (a, b) => a.length === b.length && a.every((x, i) => x === b[i]);
export function concat(chunks) {
  const n = chunks.reduce((a, c) => a + c.length, 0);
  const out = new Uint8Array(n);
  let o = 0;
  for (const c of chunks) { out.set(c, o); o += c.length; }
  return out;
}
export function indexOfBytes(hay, needle, from = 0) {
  outer: for (let i = from; i <= hay.length - needle.length; i++) {
    for (let j = 0; j < needle.length; j++) if (hay[i + j] !== needle[j]) continue outer;
    return i;
  }
  return -1;
}

// ---------- baofeng_common serial helpers ----------
export const STIMEOUT = 1500;

export async function cleanBuffer(io) {
  io.timeout = 5;
  const junk = await io.read(256);
  io.timeout = STIMEOUT;
  if (junk.length) io.log?.(`dropped ${junk.length} bytes of junk before starting`);
}

export async function rawrecv(io, amount) {
  let data;
  try { data = await io.read(amount); }
  catch (e) { throw new RadioError('Error reading data from radio; check your cable.', 'io', e.message); }
  if (!data.length) throw noContact();
  if (data.length !== amount) throw new RadioError('Error reading data from radio: not the amount of data we want.', 'bad-response', hex(data));
  return data;
}

export async function rawsend(io, data) {
  try { await io.write(data); }
  catch (e) { throw new RadioError('Error sending data to radio', 'io', e.message); }
}

// ">BHB": command byte, big-endian 16-bit address, length
export const frame = (cmd, addr, len, data = null) => bytes(cmd.charCodeAt(0), (addr >> 8) & 0xFF, addr & 0xFF, len, ...(data || []));

// ---------- progress ----------
export function progress(onProgress, msg, cur, max) {
  if (onProgress) try { onProgress({ msg, cur, max, fraction: max ? Math.min(1, cur / max) : 0 }); } catch { /* UI errors never stop a clone */ }
}

// ---------- settings ----------
// A setting: {key, label, group, type:'list'|'int'|'bool'|'string', options,
// min, max, maxLen, charset, readOnly, get(obj) -> value, set(obj, value)}.
// Values match what CHIRP shows: the option text for lists.
export const listSetting = (key, label, group, options, getIdx, setIdx, extra = {}) =>
  ({ key, label, group, type: 'list', options, get: (o) => { const i = getIdx(o); if (i < 0 || i >= options.length) throw new Error(`value for ${key} is out of range`); return options[i]; }, set: (o, v) => setIdx(o, options.indexOf(v)), ...extra });
// CHIRP's RadioSettingValueInteger refuses an out-of-range stored value too
export const intSetting = (key, label, group, min, max, get, set, extra = {}) =>
  ({ key, label, group, type: 'int', min, max, get: (o) => { const v = get(o); if (v < min || v > max) throw new Error(`Value ${v} not in range ${min}-${max}`); return v; }, set, ...extra });
export const boolSetting = (key, label, group, get, set, extra = {}) => ({ key, label, group, type: 'bool', get: (o) => !!get(o), set: (o, v) => set(o, v ? 1 : 0), ...extra });
export const strSetting = (key, label, group, maxLen, get, set, extra = {}) => ({ key, label, group, type: 'string', maxLen, get, set, ...extra });

// field helpers for the common "settings.squelch" style keys
export const field = (path) => {
  const parts = path.split('.');
  const leaf = parts.pop();
  const parent = (o) => parts.reduce((x, p) => {
    if (p.includes('/')) { const [b, i] = p.split('/'); return x[b].at(+i); }
    return x[p];
  }, o);
  return { get: (o) => parent(o)[leaf].get(), set: (o, v) => { parent(o)[leaf] = v; }, el: (o) => parent(o)[leaf] };
};

export function readSettings(defs, obj) {
  const values = {}, errors = {};
  for (const d of defs) {
    try { values[d.key] = d.get(obj); }
    catch (e) { errors[d.key] = e.message; }
  }
  return { values, errors };
}

export function checkSetting(d, v) {
  switch (d.type) {
    case 'list': if (!d.options.includes(v)) return `${v} is not valid for this setting`; break;
    case 'int': if (!Number.isInteger(v) || v < d.min || v > d.max) return `Value ${v} not in range ${d.min}-${d.max}`; break;
    case 'bool': if (typeof v !== 'boolean') return 'Value must be true or false'; break;
    case 'float': if (typeof v !== 'number' || !Number.isFinite(v) || v < d.min || v > d.max) return `Value ${v} not in range ${d.min}-${d.max}`; break;
    case 'string':
      if (typeof v !== 'string') return 'Value must be text';
      if (v.length < (d.minLen || 0) || v.length > d.maxLen) return `Value must be between ${d.minLen || 0} and ${d.maxLen} characters`;
      if (d.charset) { const bad = [...v].find(c => !d.charset.includes(c)); if (bad != null) return `Value contains invalid character '${bad}'`; }
      break;
  }
  return null;
}

// Apply only the settings that differ from what the image holds.
export function writeSettings(defs, obj, values) {
  if (!values) return [];
  const { values: cur } = readSettings(defs, obj);
  const errors = [];
  for (const d of defs) {
    if (!(d.key in values)) continue;
    const v = values[d.key];
    if (cur[d.key] === v) continue;
    if (d.readOnly) { errors.push({ key: d.key, message: 'This setting cannot be changed' }); continue; }
    const why = checkSetting(d, v);
    if (why) { errors.push({ key: d.key, message: why }); continue; }
    try { d.set(obj, v); } catch (e) { errors.push({ key: d.key, message: e.message }); }
  }
  return errors;
}

export const schemaOf = (defs) => defs.map(({ get, set, ...rest }) => rest);

// ---------- decode / encode ----------
/**
 * Compare memories the way the encoder decides "changed": an untouched
 * memory is never rewritten, so unknown bits survive a round trip.
 */
export function memChanged(a, b) {
  if (a.empty && b.empty) return false;
  if (a.empty !== b.empty) return true;
  return memoryDiff(a, b).length > 0;
}

export function finishMemory(m) { m.txFreqHz = m.empty ? null : txFreq(m); return m; }

/** Python str.rstrip(): Unicode whitespace in the latin-1 range. */
export const pyRstrip = (s) => s.replace(/[ \t\n\r\x0b\x0c\x1c-\x1f\x85\xa0]+$/, '');

// bcd_decode_freq: one decimal digit per byte, 10 Hz units -> "146.520000"
export function formatFreqBcd(arr) {
  let f = 0;
  for (const b of arr) { const v = b.get(); if (v > 9) throw new Error('Found Invalid BCD Encoding'); f = f * 10 + v; }
  return formatFreq(f * 10);
}
// the apply_freq/apply_offset loops: write value as n decimal digits
export function setDigits(arr, value, n) {
  let v = Math.trunc(value);
  for (let i = n - 1; i >= 0; i--) { arr.at(i).set(v % 10); v = Math.floor(v / 10); }
}
