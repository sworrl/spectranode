// SPDX-License-Identifier: GPL-3.0-or-later
// CHIRP .img files: the raw clone image, then CHIRP's metadata trailer
// (MAGIC + base64 JSON with vendor/model/rclass, and per-memory comments
// under mem_extra). CHIRP picks the driver from vendor+model, so a backup
// saved here opens in CHIRP and a CHIRP backup opens here.
// Format from CHIRP chirp/chirp_common.py (CloneModeRadio), Copyright
// 2008 Dan Smith <dsmith@danplanet.com>.
// JavaScript port Copyright 2026 sworrl.
//
// This program is free software: you can redistribute it and/or modify it
// under the terms of the GNU General Public License as published by the Free
// Software Foundation, either version 3 of the License, or (at your option)
// any later version. It is distributed WITHOUT ANY WARRANTY; see
// <https://www.gnu.org/licenses/>.

'use strict';

import { indexOfBytes, concat } from './drivers/common.js';

// b'\x00\xffchirp\xeeimg\x00\x01'
export const MAGIC = Uint8Array.from([0x00, 0xFF, 0x63, 0x68, 0x69, 0x72, 0x70, 0xEE, 0x69, 0x6D, 0x67, 0x00, 0x01]);

const b64enc = (bytes) => {
  if (typeof Buffer !== 'undefined') return Buffer.from(bytes).toString('base64');
  let s = ''; for (const b of bytes) s += String.fromCharCode(b); return btoa(s);
};
const b64dec = (str) => {
  if (typeof Buffer !== 'undefined') return Uint8Array.from(Buffer.from(str, 'base64'));
  const s = atob(str); return Uint8Array.from(s, c => c.charCodeAt(0));
};

// Python json.dumps(): ", " / ": " separators, non-ASCII as \uXXXX.
export function pyJson(v) {
  if (v === null || v === undefined) return 'null';
  if (typeof v === 'boolean') return v ? 'true' : 'false';
  if (typeof v === 'number') return Number.isInteger(v) ? String(v) : String(v);
  if (typeof v === 'string') return JSON.stringify(v).replace(/[\u007f-￿]/g, c => '\\u' + c.charCodeAt(0).toString(16).padStart(4, '0'));
  if (Array.isArray(v)) return '[' + v.map(pyJson).join(', ') + ']';
  return '{' + Object.entries(v).map(([k, x]) => pyJson(k) + ': ' + pyJson(x)).join(', ') + '}';
}

/** Split a .img into {image, metadata}. Files without the trailer give metadata {}. */
export function loadImage(fileBytes) {
  const data = fileBytes instanceof Uint8Array ? fileBytes : new Uint8Array(fileBytes);
  const i = indexOfBytes(data, MAGIC);
  if (i < 0) return { image: Uint8Array.from(data), metadata: {} };
  let metadata = {};
  try {
    const raw = new TextDecoder().decode(b64dec(new TextDecoder().decode(data.slice(i + MAGIC.length))));
    metadata = JSON.parse(raw);
  } catch { metadata = {}; }
  return { image: Uint8Array.from(data.subarray(0, i)), metadata };
}

/**
 * Build a .img CHIRP opens: image + MAGIC + base64(json). Existing metadata
 * keys are kept (as CHIRP does), then rclass/vendor/model/variant set.
 * comments: {number: text} stored where CHIRP keeps them (mem_extra).
 */
export function saveImage(image, { rclass, vendor, model, variant = null, metadata = {}, comments = null } = {}) {
  if (!vendor || !model) throw new Error('saveImage needs the vendor and model');
  const base = { rclass, vendor, model, variant };
  const extra = {};
  for (const [k, v] of Object.entries(metadata)) if (!(k in base) && k !== 'chirp_version') extra[k] = v;
  if (comments) {
    const me = { ...(extra.mem_extra || {}) };
    for (const [n, text] of Object.entries(comments)) {
      const key = String(n).padStart(4, '0') + '_comment';
      if (text) me[key] = text; else delete me[key];
    }
    extra.mem_extra = me;
  }
  const meta = { ...extra, ...base };
  const blob = new TextEncoder().encode(b64enc(new TextEncoder().encode(pyJson(meta))));
  return concat([image, MAGIC, blob]);
}

/** Comments CHIRP stored in mem_extra, as {number: text}. */
export function commentsFrom(metadata) {
  const out = {};
  for (const [k, v] of Object.entries(metadata?.mem_extra || {})) {
    const m = /^(\d+)_comment$/.exec(k);
    if (m) out[parseInt(m[1], 10)] = v;
  }
  return out;
}
