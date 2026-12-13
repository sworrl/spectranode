// SPDX-License-Identifier: GPL-3.0-or-later
// TEST FIXTURE ONLY. Never imported by the shipped module and never used at
// runtime: a byte-level stand-in for the radio side of each clone protocol,
// written from what CHIRP's drivers send and expect (uv5r.py,
// baofeng_common.py, baofeng_uv17Pro.py, baofeng_uv17.py), so the JS state
// machines can be run end to end without hardware, and so CHIRP's own
// drivers can be pointed at the same fake (fake_server.mjs) and the two
// byte streams compared. Copyright 2026 sworrl.

import { crypt } from '../drivers/uv17pro.js';

const B = (s) => Uint8Array.from(s, c => c.charCodeAt(0));
const eq = (a, b) => a.length === b.length && a.every((x, i) => x === b[i]);
const endsWith = (buf, tail) => buf.length >= tail.length && eq(buf.slice(buf.length - tail.length), tail);

class Base {
  constructor() { this.buf = []; this.host = []; this.radio = []; this.writes = []; this.silent = false; this.log = []; }
  // bytes from the computer; returns the radio's answer
  feed(bytes) {
    const out = [];
    for (const b of bytes) { this.host.push(b); this.buf.push(b); if (!this.silent) this.step(out); }
    this.radio.push(...out);
    return Uint8Array.from(out);
  }
  take(n) { const t = this.buf.slice(0, n); this.buf = this.buf.slice(n); return t; }
}

// ---------- UV-5R family (uv5r.py) ----------
export class FakeUV5R extends Base {
  /** image: CHIRP image (ident + 0x1800 main + 0x140 aux); magic: the 7 bytes this radio answers. */
  constructor({ image, magic, ident12 = false, droppedByte = false, refuseClone = false, nakBlockAt = null }) {
    super();
    this.mem = new Uint8Array(0x2000).fill(0xFF);
    this.mem.set(image.slice(8, 0x1808), 0);
    if (image.length >= 0x1948) this.mem.set(image.slice(0x1808, 0x1948), 0x1EC0);
    this.ident = image.slice(0, 8);
    Object.assign(this, { magic, ident12, droppedByte, refuseClone, nakBlockAt, state: 'idle' });
  }
  step(out) {
    const b = this.buf;
    switch (this.state) {
      case 'idle':
        if (endsWith(b, this.magic)) { this.buf = []; out.push(0x06); this.state = 'wait02'; }
        else if (b.length > 64) this.buf = b.slice(-16);
        return;
      case 'wait02':
        if (b[0] !== 0x02) { this.buf = []; this.state = 'idle'; return; }
        this.buf = [];
        if (this.ident12) {
          // 12-byte UV-6 ident: CHIRP keeps bytes 0, 3, 5 and 7..11
          const i = this.ident;
          out.push(i[0], 0x01, 0x01, i[1], 0x01, i[2], 0x01, ...i.slice(3));
        } else out.push(...this.ident);
        this.state = 'wait06';
        return;
      case 'wait06':
        this.buf = [];
        if (b[0] === 0x06) { if (!this.refuseClone) out.push(0x06); this.state = this.refuseClone ? 'idle' : 'clone'; }
        else this.state = 'idle';
        return;
      case 'clone': {
        if (b[0] === 0x06) { this.take(1); out.push(0x06); return; }               // ack of our ack
        if (b[0] === 0x53) {                                                       // 'S' read
          if (b.length < 4) return;
          const [, hi, lo, size] = this.take(4);
          const addr = (hi << 8) | lo;
          if (this.nakBlockAt === addr) return;                                  // radio goes quiet
          let data = this.mem.slice(addr, addr + size);
          if (this.droppedByte && addr === 0x1FC0 && size === 0x40) {
            // newer radios drop 0x1FCF on 0x40 reads: 0xFF there, the rest slides
            data = Uint8Array.from([...data.slice(0, 15), 0xFF, ...data.slice(16), 0x80].slice(0, 0x40));
          }
          out.push(0x58, hi, lo, size, ...data);
          return;
        }
        if (b[0] === 0x58) {                                                       // 'X' write
          if (b.length < 4) return;
          const size = b[3];
          if (b.length < 4 + size) return;
          const [, hi, lo] = this.take(4);
          const data = this.take(size);
          const addr = (hi << 8) | lo;
          this.mem.set(data, addr); this.writes.push([addr, size]);
          out.push(0x06);
          return;
        }
        this.state = "idle"; this.step(out);        // a new handshake: the last session is over
      }
    }
  }
  image() { return Uint8Array.from([...this.ident, ...this.mem.slice(0, 0x1800), ...this.mem.slice(0x1EC0, 0x2000)]); }
}

// ---------- baofeng_common radios: UV-5X3 (uv5x3.py) ----------
export class FakeBFC extends Base {
  constructor({ image, magic }) {
    super();
    this.mem = image.slice(0, 0x2000);
    this.ident = image.slice(0x2000, 0x200E);
    Object.assign(this, { magic, state: 'idle' });
  }
  step(out) {
    const b = this.buf;
    switch (this.state) {
      case 'idle':
        if (endsWith(b, this.magic)) { this.buf = []; out.push(0x06); this.state = 'wait02'; }
        else if (b.length > 64) this.buf = b.slice(-16);
        return;
      case 'wait02': this.buf = []; if (b[0] === 0x02) { out.push(...this.ident); this.state = 'wait06'; } else this.state = 'idle'; return;
      case 'wait06': this.buf = []; if (b[0] === 0x06) { out.push(0x06); this.state = 'clone'; } else this.state = 'idle'; return;
      case 'clone':
        if (b[0] === 0x06) { this.take(1); out.push(0x06); return; }
        if (b[0] === 0x53) { if (b.length < 4) return; const [, hi, lo, size] = this.take(4); const a = (hi << 8) | lo; out.push(0x58, hi, lo, size, ...this.mem.slice(a, a + size)); return; }
        if (b[0] === 0x58) {
          if (b.length < 4 || b.length < 4 + b[3]) return;
          const [, hi, lo, size] = this.take(4); const a = (hi << 8) | lo; this.mem.set(this.take(size), a); this.writes.push([a, size]); out.push(0x06); return;
        }
        this.state = "idle"; this.step(out);        // a new handshake: the last session is over
    }
  }
  image() { return Uint8Array.from([...this.mem, ...this.ident]); }
}

// ---------- UV-17Pro family (baofeng_uv17Pro.py) ----------
export class FakeUV17Pro extends Base {
  /** model: the driver's model record (memStarts/memSizes/idents/magics/encrsym/usesEncr). */
  constructor({ image, model, mLen = null, fw = 'BF-17PRO V1.04 ' }) {
    super();
    this.m = model;
    this.space = new Map();                    // radio address -> byte
    let off = 0;
    for (let i = 0; i < model.memSizes.length; i++) for (let a = 0; a < model.memSizes[i]; a++) this.space.set(model.memStarts[i] + a, image[off++] ?? 0xFF);
    this.queue = model.magics.map(([mg, len], i) => [mg, i === 1 && mLen ? mLen : len]);
    this.fw = B(fw.padEnd(16, '\0')).slice(0, 16);
    this.state = 'idle';
  }
  step(out) {
    const b = this.buf, m = this.m;
    if (this.state === 'idle') {
      const id = m.idents.find(x => endsWith(b, x));
      if (id) { this.buf = []; out.push(0x06); this.state = 'magics'; this.qi = 0; }
      else if (b.length > 64) this.buf = b.slice(-32);
      return;
    }
    if (this.state === 'magics') {
      const [mg, len] = this.queue[this.qi];
      if (b.length < mg.length) return;
      if (!eq(Uint8Array.from(b.slice(0, mg.length)), mg)) { this.log.push('bad magic'); this.buf = []; this.state = 'idle'; return; }
      this.take(mg.length);
      if (mg[0] === 0x46 && mg.length === 1) out.push(...this.fw.slice(0, len));
      else out.push(...new Uint8Array(len).fill(len === 1 ? 0x06 : 0x30));
      if (++this.qi >= this.queue.length) this.state = 'cmd';
      return;
    }
    // commands
    if (b[0] === 0x52) {                                                           // 'R' read
      if (b.length < 4) return;
      const [, hi, lo, len] = this.take(4);
      const a = (hi << 8) | lo;
      let data = Uint8Array.from({ length: len }, (_, i) => this.space.get(a + i) ?? 0xFF);
      if (m.usesEncr) data = crypt(m.encrsym, data);
      out.push(0x52, hi, lo, len, ...data);
      return;
    }
    if (b[0] === 0x57) {                                                           // 'W' write
      if (b.length < 4 || b.length < 4 + b[3]) return;
      const [, hi, lo, len] = this.take(4);
      let data = Uint8Array.from(this.take(len));
      if (m.usesEncr) data = crypt(m.encrsym, data);
      const a = (hi << 8) | lo;
      data.forEach((x, i) => this.space.set(a + i, x));
      this.writes.push([a, len]);
      out.push(0x06);
      return;
    }
    this.state = "idle"; this.step(out);        // a new handshake: the last session is over
  }
  image() {
    const out = [];
    for (let i = 0; i < this.m.memSizes.length; i++) for (let a = 0; a < this.m.memSizes[i]; a++) out.push(this.space.get(this.m.memStarts[i] + a));
    return Uint8Array.from(out);
  }
}

// ---------- UV-17 / UV-13Pro (baofeng_uv17.py) ----------
export class FakeUV17 extends Base {
  constructor({ image, memSize = 0xffff, blockOrder = [16, 17, 18, 19, 24, 25, 26, 4, 6], pages = null }) {
    super();
    // put each logical block on a flash page; the rest are free (165)
    const n = Math.floor((memSize + 0x1000 - 0x1FFF - 1) / 0x1000) + 1;
    this.pageNo = pages || Array.from({ length: n }, (_, i) => 165);
    if (!pages) blockOrder.forEach((blk, i) => { this.pageNo[n - 1 - i] = blk; });   // scattered, last pages first
    this.flash = new Map();
    blockOrder.forEach((blk, i) => {
      const page = this.pageNo.indexOf(blk) + 1;
      for (let k = 0; k < 0x1000; k++) this.flash.set(page * 0x1000 + k, image[i * 0x1000 + k]);
    });
    Object.assign(this, { memSize, blockOrder, state: 'idle', qi: 0 });
    const V = (...x) => Uint8Array.from(x);
    this.script = [
      [B('PASSSTA'), B('PAS')], [B('SYSINFO'), V(0x06)],
      [V(0x56, 0x00, 0x00, 0x0A, 0x0D), new Uint8Array(13).fill(0x31)], [V(0x06), V(0x06)],
      [V(0x56, 0x00, 0x10, 0x0A, 0x0D), new Uint8Array(13).fill(0x32)], [V(0x06), V(0x06)],
      [V(0x56, 0x00, 0x20, 0x0A, 0x0D), new Uint8Array(13).fill(0x33)], [V(0x06), V(0x06)],
      [V(0x56, 0x00, 0x00, 0x00, 0x0A), V(0x56, 0, 0, 0, 0x0A, 0, 0, memSize & 0xFF, (memSize >> 8) & 0xFF, (memSize >> 16) & 0xFF, (memSize >>> 24) & 0xFF)],
      [V(0x06), V(0x06)], [V(0xFF, 0xFF, 0xFF, 0xFF, 0x0C, ...B('UV15999')), V(0x06)], [V(0x02), new Uint8Array(8).fill(0x34)], [V(0x06), V(0x06)],
    ];
  }
  step(out) {
    const b = this.buf;
    if (this.state === 'idle') {
      if (endsWith(b, B('PSEARCH'))) { this.buf = []; out.push(0x06, ...B('UV15999')); this.state = 'script'; this.qi = 0; }
      return;
    }
    if (this.state === 'script') {
      const [want, reply] = this.script[this.qi];
      if (b.length < want.length) return;
      if (!eq(Uint8Array.from(b.slice(0, want.length)), want)) { this.log.push('script mismatch'); this.buf = []; this.state = 'idle'; return; }
      this.take(want.length); out.push(...reply);
      if (++this.qi >= this.script.length) this.state = 'cmd';
      return;
    }
    if (b[0] === 0x06) { this.take(1); out.push(0x06); return; }
    if (b[0] === 0x52) {
      if (b.length < 5) return;
      const [, a0, a1, a2, len] = this.take(5);
      const a = a0 | (a1 << 8) | (a2 << 16);
      if (len === 1 && (a & 0xFFF) === 0xFFF) {                                     // page number probe
        const page = (a - 0x1FFF) / 0x1000;
        const no = this.pageNo[page];
        out.push(0x52, a0, a1, a2, 1, ((Math.floor(no / 10)) << 4) | (no % 10));
        return;
      }
      out.push(0x52, a0, a1, a2, len, ...Array.from({ length: len }, (_, i) => this.flash.get(a + i) ?? 0xFF));
      return;
    }
    if (b[0] === 0x57) {
      if (b.length < 5 || b.length < 5 + b[4]) return;
      const [, a0, a1, a2, len] = this.take(5);
      const a = a0 | (a1 << 8) | (a2 << 16);
      this.take(len).forEach((x, i) => this.flash.set(a + i, x));
      this.writes.push([a, len]);
      out.push(0x06);
      return;
    }
    this.state = "idle"; this.step(out);        // a new handshake: the last session is over
  }
  image() {
    const out = [];
    for (const blk of this.blockOrder) { const page = this.pageNo.indexOf(blk) + 1; for (let k = 0; k < 0x1000; k++) out.push(this.flash.get(page * 0x1000 + k)); }
    return Uint8Array.from(out);
  }
}

// ---------- an io for the drivers, wired to a fake radio ----------
/**
 * pyserial-like: read(n) returns what the radio has sent, up to n bytes.
 * The fake answers synchronously, so a short read is a timeout and returns
 * at once (no waiting in tests). radio may be null (nothing connected) or
 * swapped by reopen() to model the baud rate: a radio only hears the host
 * at its own baud.
 */
export class FakeIO {
  constructor(radio, { baud = null } = {}) { this.radio = radio; this.rx = []; this.timeout = 1000; this.radioBaud = baud; this.baud = null; this.opens = []; }
  async reopen(opts) { this.baud = opts.baudRate; this.rx = []; this.opens.push(opts.baudRate); }
  async write(bytes) {
    if (!this.radio) return;
    if (this.radioBaud && this.baud && this.baud !== this.radioBaud) return;        // wrong baud: line noise, ignored
    this.rx.push(...this.radio.feed(bytes));
  }
  async read(n) { const t = this.rx.slice(0, n); this.rx = this.rx.slice(n); return Uint8Array.from(t); }
  log() {}
}
