// SPDX-License-Identifier: GPL-3.0-or-later
// Bitwise: CHIRP's memory-map language in plain JS, so the drivers below can
// carry each radio's MEM_FORMAT verbatim instead of hand-written offsets.
// Ported from CHIRP chirp/bitwise.py and chirp/bitwise_grammar.py,
// Copyright 2010 Dan Smith <dsmith@danplanet.com>.
// JavaScript port Copyright 2026 sworrl.
//
// This program is free software: you can redistribute it and/or modify it
// under the terms of the GNU General Public License as published by the Free
// Software Foundation, either version 3 of the License, or (at your option)
// any later version. It is distributed WITHOUT ANY WARRANTY; see
// <https://www.gnu.org/licenses/>.
//
// Supported: bit/lbit arrays, u8..ul32, i8..il32, char, lbcd, bbcd, arrays,
// bitfields, named and anonymous structs, unions, #seekto, #seek,
// #printoffset, // comments. Semantics follow the Python: bitfields fill
// from the top bit, BCD ints are per-byte bbcd_to_dec, char is latin-1.
//
// Access: struct fields are properties. Leaf reads use .get(); a struct
// property assignment (s.field = v) calls the element's set(), like CHIRP's
// struct __setattr__. Struct helpers start with $ so they never collide
// with a field name (CHIRP formats use names like "offset" and "size").

'use strict';

const TYPES = ['bit', 'lbit', 'u8', 'u16', 'ul16', 'u24', 'ul24', 'u32', 'ul32',
  'i8', 'i16', 'il16', 'i24', 'il24', 'i32', 'il32', 'char', 'lbcd', 'bbcd'];

export class ParseError extends Error {}

// Python int(): floats truncate, bools are 0/1, numeric strings parse.
export function pyInt(v) {
  if (typeof v === 'number') { if (!Number.isFinite(v)) throw new TypeError('not a number: ' + v); return Math.trunc(v); }
  if (typeof v === 'boolean') return v ? 1 : 0;
  if (typeof v === 'bigint') return Number(v);
  if (typeof v === 'string') { if (!/^\s*[-+]?\d+\s*$/.test(v)) throw new TypeError('invalid int: ' + v); return parseInt(v, 10); }
  if (v && typeof v.get === 'function') return pyInt(v.get());
  if (v && typeof v.int === 'function') return v.int();
  throw new TypeError('cannot convert to int: ' + v);
}

export function bbcdToDec(bbcd, packed = true) {
  let result = 0, dec = 0;
  const shift = packed ? 4 : 8;
  while (bbcd > 0) { result += (bbcd & 0xF) * 10 ** dec; bbcd = Math.floor(bbcd / 2 ** shift); dec++; }
  return result;
}

export function decToBbcd(dec, packed = true) {
  let result = 0, s = 0;
  const step = packed ? 4 : 8;
  while (dec > 0) { result += (dec % 10) * 2 ** s; dec = Math.floor(dec / 10); s += step; }
  return result;
}

// ---------- tokenizer + parser (bitwise_grammar) ----------
function tokenize(spec) {
  const src = spec.split('\n').map(l => { const i = l.indexOf('//'); return i >= 0 ? l.slice(0, i) : l; });
  const toks = [];
  src.forEach((line, ln) => {
    const re = /\s*(?:("[^"]*")|(\w+)|([{}[\];,:#]))/y;
    let m, pos = 0;
    while (pos < line.length) {
      re.lastIndex = pos;
      m = re.exec(line);
      if (!m) { if (/^\s*$/.test(line.slice(pos))) break; throw new ParseError(`bad character at line ${ln + 1}: ${line.slice(pos).trim()}`); }
      pos = re.lastIndex;
      if (m[1]) toks.push({ t: 'str', v: m[1], ln });
      else if (m[2]) toks.push({ t: 'word', v: m[2], ln });
      else if (m[3]) toks.push({ t: 'p', v: m[3], ln });
    }
  });
  return toks;
}

const COUNT_RE = /^([1-9][0-9]*|0x[0-9a-fA-F]+)$/;
const parseCount = (s) => s.startsWith('0x') ? parseInt(s, 16) : parseInt(s, 10);

// AST nodes: {k:'def', type, name, count|null, bits:[[name,n]]|null}
// {k:'struct', block|typeName, name, count|null} {k:'sdef', name, block}
// {k:'union', block, name, count|null} {k:'dir', name, value}
function parseAst(spec) {
  const toks = tokenize(spec);
  let i = 0;
  const peek = (o = 0) => toks[i + o];
  const err = (msg) => { const t = peek(); throw new ParseError(`${msg} at line ${t ? t.ln + 1 : 'end'}`); };
  const expect = (v) => { const t = peek(); if (!t || t.v !== v) err(`expected '${v}'`); i++; return t; };
  const word = () => { const t = peek(); if (!t || t.t !== 'word') err('expected a name'); i++; return t.v; };
  const count = () => { const w = word(); if (!COUNT_RE.test(w)) err(`bad count '${w}'`); return parseCount(w); };
  const nameOrArray = () => { const name = word(); let n = null; if (peek()?.v === '[') { i++; n = count(); expect(']'); } return { name, count: n }; };

  function block() { expect('{'); const b = inner('}'); expect('}'); return b; }
  function inner(end) {
    const out = [];
    while (peek() && peek().v !== end) out.push(statement());
    return out;
  }
  function statement() {
    const t = peek();
    if (t.v === '#') {
      i++; const name = word();
      let value;
      if (name === 'seekto' || name === 'seek') value = count();
      else if (name === 'printoffset') { const s = peek(); if (s?.t !== 'str') err('expected string'); i++; value = s.v; }
      else err(`unknown directive #${name}`);
      expect(';');
      return { k: 'dir', name, value };
    }
    if (t.v === 'struct') {
      i++;
      if (peek()?.t === 'word' && peek(1)?.v === '{') {        // struct_defn
        const name = word(); const b = block(); expect(';');
        return { k: 'sdef', name, block: b };
      }
      let b = null, typeName = null;
      if (peek()?.v === '{') b = block(); else typeName = word();
      const d = nameOrArray(); expect(';');
      return { k: 'struct', block: b, typeName, ...d };
    }
    if (t.v === 'union') {
      i++; const b = block(); const d = nameOrArray(); expect(';');
      return { k: 'union', block: b, ...d };
    }
    if (t.t === 'word' && TYPES.includes(t.v)) {
      i++;
      const first = word();
      if (peek()?.v === '[') { i++; const n = count(); expect(']'); expect(';'); return { k: 'def', type: t.v, name: first, count: n, bits: null }; }
      if (peek()?.v === ':') {
        const bits = [];
        let name = first;
        for (;;) { expect(':'); bits.push([name, count()]); if (peek()?.v !== ',') break; i++; name = word(); }
        expect(';');
        return { k: 'def', type: t.v, name: null, count: null, bits };
      }
      expect(';');
      return { k: 'def', type: t.v, name: first, count: null, bits: null };
    }
    err(`unexpected '${t.v}'`);
  }
  const ast = inner(undefined);
  if (i < toks.length) err('trailing input');
  return ast;
}

// ---------- data elements ----------
class DataElement {
  constructor(data, offset) { this._data = data; this._offset = offset; }
  get $offset() { return this._offset; }
  _need(n) {
    if (this._offset + n > this._data.length) throw new RangeError(`read past end of image at 0x${this._offset.toString(16)}`);
  }
  $raw() { const n = this.size() / 8; this._need(n); return this._data.slice(this._offset, this._offset + n); }
  $setRaw(bytes) {
    const n = this.size() / 8;
    if (typeof bytes === 'string') bytes = Uint8Array.from(bytes, c => c.charCodeAt(0));
    this._need(n);
    for (let k = 0; k < n; k++) this._data[this._offset + k] = bytes[k] ?? 0;
  }
  $fill(byte) { this.$setRaw(new Uint8Array(this.size() / 8).fill(byte)); }
}

const INT_DEFS = {
  u8: [1, false, false], u16: [2, false, false], ul16: [2, false, true], u24: [3, false, false], ul24: [3, false, true],
  u32: [4, false, false], ul32: [4, false, true], i8: [1, true, false], i16: [2, true, false], il16: [2, true, true],
  i24: [3, true, false], il24: [3, true, true], i32: [4, true, false], il32: [4, true, true],
};

class IntElement extends DataElement {
  constructor(data, offset, type) { super(data, offset); [this._n, this._signed, this._le] = INT_DEFS[type]; this._type = type; }
  size() { return this._n * 8; }
  get() {
    this._need(this._n);
    let v = 0;
    for (let k = 0; k < this._n; k++) v = v * 256 + this._data[this._offset + (this._le ? this._n - 1 - k : k)];
    if (this._signed && v >= 2 ** (this._n * 8 - 1)) v -= 2 ** (this._n * 8);
    return v;
  }
  set(value) {
    let v = pyInt(value);
    const span = 2 ** (this._n * 8);
    if (this._signed) {
      // struct.pack('h') etc. raise on overflow; mirror that.
      if (v < -(span / 2) || v >= span / 2) throw new RangeError(`${this._type} out of range: ${v}`);
      if (v < 0) v += span;
    } else {
      v = ((v % span) + span) % span;                  // & 0xFF.. like the Python
    }
    this._need(this._n);
    for (let k = 0; k < this._n; k++) {
      const b = Math.floor(v / 256 ** k) % 256;
      this._data[this._offset + (this._le ? k : this._n - 1 - k)] = b;
    }
  }
  int() { return this.get(); }
  valueOf() { return this.get(); }
  toString() { return String(this.get()); }
}

class CharElement extends DataElement {
  size() { return 8; }
  get() { this._need(1); return String.fromCharCode(this._data[this._offset]); }
  set(value) {
    this._need(1);
    if (typeof value === 'number') { this._data[this._offset] = value & 0xFF; return; }
    const c = String(value).charCodeAt(0);
    if (!(c >= 0 && c < 256)) throw new RangeError('character not representable in one byte: ' + value);
    this._data[this._offset] = c;
  }
  int() { return this.get().charCodeAt(0); }
  toString() { return this.get(); }
}

class BcdElement extends DataElement {
  constructor(data, offset, type) { super(data, offset); this._type = type; this._ignore = 0; }
  size() { return 8; }
  get() { this._need(1); return this._data[this._offset] & ~this._ignore & 0xFF; }
  int() { return bbcdToDec(this.get()); }
  set(value) {
    this._need(1);
    const keep = this._data[this._offset] & this._ignore;
    this._data[this._offset] = ((decToBbcd(pyInt(value) & 0xFF) & ~this._ignore) | keep) & 0xFF;
  }
  setRaw(byte) { this._need(1); this._data[this._offset] = byte & 0xFF; }
  ignoreBits(mask) { this._ignore = mask; }
  toString() { return String(this.int()); }
}

class BitElement extends DataElement {
  constructor(data, offset, nbits, shift, subtype) { super(data, offset); this._nbits = nbits; this._shift = shift; this._sub = subtype; }
  size() { return this._nbits; }
  _word() { return new IntElement(this._data, this._offset, this._sub); }
  _mask() { return (2 ** this._nbits - 1) * 2 ** (this._shift - this._nbits); }
  get() {
    const w = this._word().get();
    return Math.floor((w % 2 ** this._shift) / 2 ** (this._shift - this._nbits)) % 2 ** this._nbits;
  }
  set(value) {
    const w = this._word();
    const lo = 2 ** (this._shift - this._nbits);
    const cur = w.get();
    const field = Math.floor((cur % 2 ** this._shift) / lo) % 2 ** this._nbits;
    const v = ((pyInt(value) % 2 ** this._nbits) + 2 ** this._nbits) % 2 ** this._nbits;   // & mask
    w.set(cur - field * lo + v * lo);
  }
  int() { return this.get(); }
  valueOf() { return this.get(); }
  toString() { return String(this.get()); }
  $raw() { return this._word().$raw(); }
}

export class ArrayElement extends DataElement {
  constructor(data, offset) { super(data, offset); this.items = []; }
  get length() { return this.items.length; }
  at(i) { return this.items[i]; }
  [Symbol.iterator]() { return this.items[Symbol.iterator](); }
  size() { return this.items.reduce((a, e) => a + e.size(), 0); }
  $raw() {
    if (this.items[0] instanceof BitElement) {
      const out = []; for (const e of this.items) out.push(...e.$raw()); return Uint8Array.from(out);
    }
    return super.$raw();
  }
  get _kind() { const f = this.items[0]; return f instanceof BcdElement ? f._type : f instanceof CharElement ? 'char' : 'other'; }
  // int(): bbcd arrays read big-endian, lbcd little-endian, 2 digits/byte.
  int() {
    const k = this._kind;
    if (k !== 'bbcd' && k !== 'lbcd') throw new TypeError('cannot coerce this to int');
    const it = k === 'bbcd' ? this.items : [...this.items].reverse();
    let v = 0; for (const e of it) v = v * 100 + e.int();
    return v;
  }
  str() {
    if (this._kind === 'char') return this.items.map(e => e.get()).join('');
    if (this._kind === 'bbcd' || this._kind === 'lbcd') return String(this.int());
    throw new TypeError('not a string array');
  }
  toString() { return this.str(); }
  get() { return this.items.map(e => e.get ? e.get() : e); }
  set(value) {
    const k = this._kind;
    if (k === 'bbcd' || k === 'lbcd') {
      let v = pyInt(value);
      const it = k === 'bbcd' ? [...this.items].reverse() : this.items;
      for (const e of it) { e.set(v % 100); v = Math.floor(v / 100); }
    } else if (k === 'char') {
      if (typeof value === 'string') {
        if (value.length !== this.items.length) throw new RangeError(`string expects exactly ${this.items.length} characters, not ${value.length}`);
        this.items.forEach((e, i) => e.set(value[i]));
      } else {
        if (value.length !== this.items.length) throw new RangeError('array cardinality mismatch');
        this.items.forEach((e, i) => e.set(value[i]));
      }
    } else {
      if (value.length !== this.items.length) throw new RangeError('array cardinality mismatch');
      for (let i = 0; i < value.length; i++) this.items[i].set(value[i]);
    }
  }
  index(value) {
    const i = this.items.findIndex(e => e.get() === value);
    if (i < 0) throw new RangeError('value not in array');
    return i;
  }
}

export class StructElement extends DataElement {
  constructor(data, offset, name = '(anonymous)') {
    super(data, offset);
    Object.defineProperty(this, '_gens', { value: new Map(), enumerable: false });
    Object.defineProperty(this, '_name', { value: name, enumerable: false });
  }
  _add(name, gen) {
    this._gens.set(name, gen);
    Object.defineProperty(this, name, {
      enumerable: true, configurable: true,
      get: () => gen,
      set: (v) => gen.set(v),
    });
  }
  $has(name) { return this._gens.has(name); }
  $get(name) { if (!this._gens.has(name)) throw new Error(`no attribute ${name} in struct ${this._name}`); return this._gens.get(name); }
  $keys() { return [...this._gens.keys()]; }
  size() {
    let s = 0;
    for (const g of this._gens.values()) s += g.size();
    return s;
  }
  // dotted CHIRP path, e.g. "settings.squelch", "pttid/3.code", "vfo.a.freq"
  $path(path) {
    let obj = this;
    for (const bit of path.split('.')) {
      if (bit.includes('/')) { const [b, idx] = bit.split('/'); obj = obj.$get(b).at(parseInt(idx, 10)); }
      else obj = obj instanceof StructElement ? obj.$get(bit) : obj[bit];
    }
    return obj;
  }
}

class UnionElement extends StructElement {
  size() { return this._usize; }
}

// ---------- processor ----------
class Processor {
  constructor(data, offset) { this.data = data; this.offset = offset; this.userTypes = {}; this.gens = null; }

  addGen(name, gen) {
    let n = name;
    if (this.gens.$has(n)) n = `${name}_${this.offset.toString(16).padStart(6, '0')}`;   // CHIRP renames duplicates
    this.gens._add(n, gen);
  }

  bitfield(node) {
    const bytes = INT_DEFS[node.type]?.[0];
    if (!bytes) throw new ParseError(`bitfield on non-int type ${node.type}`);
    let left = bytes * 8;
    for (const [name, bits] of node.bits) {
      if (left < 0) throw new ParseError('invalid bitfield spec');
      this.addGen(name, new BitElement(this.data, this.offset, bits, left, node.type));
      left -= bits;
    }
    this.offset += bytes;
  }

  definition(node) {
    if (node.bits) return this.bitfield(node);
    const count = node.count ?? 1;
    const arr = new ArrayElement(this.data, this.offset);
    for (let i = 0; i < count; i++) {
      let gen;
      if (node.type === 'bit' || node.type === 'lbit') {
        if (count % 8 !== 0) throw new ParseError('bit array must be divisible by 8');
        const shift = node.type === 'bit' ? 8 - (i % 8) : (i % 8) + 1;
        gen = new BitElement(this.data, this.offset, 1, shift, 'u8');
        this.offset += ((i + 1) % 8 === 0) ? 1 : 0;
      } else if (node.type === 'char') { gen = new CharElement(this.data, this.offset); this.offset += 1; }
      else if (node.type === 'lbcd' || node.type === 'bbcd') { gen = new BcdElement(this.data, this.offset, node.type); this.offset += 1; }
      else { gen = new IntElement(this.data, this.offset, node.type); this.offset += INT_DEFS[node.type][0]; }
      arr.items.push(gen);
    }
    this.addGen(node.name, node.count == null ? arr.items[0] : arr);
  }

  struct(node) {
    const block = node.block || this.userTypes[node.typeName];
    if (!block) throw new ParseError(`unknown struct type ${node.typeName}`);
    const count = node.count ?? 1;
    const arr = new ArrayElement(this.data, this.offset);
    for (let i = 0; i < count; i++) {
      const el = new StructElement(this.data, this.offset, node.name);
      arr.items.push(el);
      const saved = this.gens;
      this.gens = el;
      this.block(block);
      this.gens = saved;
    }
    this.addGen(node.name, node.count == null ? arr.items[0] : arr);
  }

  union(node) {
    const count = node.count ?? 1;
    const arr = new ArrayElement(this.data, this.offset);
    let usize = 0;
    const saved = this.gens;
    for (let i = 0; i < count; i++) {
      const start = this.offset;
      const el = new UnionElement(this.data, start, node.name);
      this.gens = el;
      for (const st of node.block) {
        this.offset = start;
        if (!['def', 'struct', 'union'].includes(st.k)) throw new ParseError('not supported in union: ' + st.k);
        this.statement(st);
        const size = this.offset - start;
        if (usize === 0) usize = size;
        else if (usize !== size) throw new ParseError(`union members must be the same size (found ${size}, expected ${usize})`);
        el._usize = usize * 8;
      }
      if (usize === 0) throw new ParseError(`empty union ${node.name} is not valid`);
      this.offset = start + usize;
      arr.items.push(el);
    }
    this.gens = saved;
    this.addGen(node.name, count === 1 ? arr.items[0] : arr);
  }

  statement(st) {
    switch (st.k) {
      case 'def': return this.definition(st);
      case 'struct': return this.struct(st);
      case 'sdef': this.userTypes[st.name] = st.block; return;
      case 'union': return this.union(st);
      case 'dir':
        if (st.name === 'seekto') this.offset = st.value;
        else if (st.name === 'seek') this.offset += st.value;
        return;
    }
  }

  block(b) { for (const st of b) this.statement(st); }
}

const astCache = new Map();

/** Parse a CHIRP MEM_FORMAT over `data` (a Uint8Array, edited in place). */
export function parse(spec, data, offset = 0) {
  if (!(data instanceof Uint8Array)) throw new TypeError('bitwise.parse needs a Uint8Array');
  let ast = astCache.get(spec);
  if (!ast) { ast = parseAst(spec); astCache.set(spec, ast); }
  const p = new Processor(data, offset);
  p.gens = new StructElement(data, offset);
  p.block(ast);
  return p.gens;
}

/** Python-style %-format for the MEM_FORMAT templates (%04X, %i, %(name)i). */
export function pyFormat(fmt, args) {
  let n = 0;
  return fmt.replace(/%(\((\w+)\))?(0?)(\d*)([iXxd%])/g, (m, _k, key, zero, width, conv) => {
    if (conv === '%') return '%';
    const v = key != null ? args[key] : (Array.isArray(args) ? args[n++] : args);
    let s = conv === 'X' ? v.toString(16).toUpperCase() : conv === 'x' ? v.toString(16) : String(Math.trunc(v));
    if (width) s = s.padStart(parseInt(width, 10), zero ? '0' : ' ');
    return s;
  });
}
