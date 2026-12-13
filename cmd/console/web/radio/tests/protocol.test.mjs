// SPDX-License-Identifier: GPL-3.0-or-later
// Clone protocols end to end against the fake radios (test fixture only).
// Copyright 2026 sworrl.  Run: node --test   (CHIRP_DIR = CHIRP checkout)

import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { clock } from '../drivers/common.js';
import { loadImage } from '../image.js';
import uv5r from '../drivers/uv5r.js';
import uv5x3 from '../drivers/uv5x3.js';
import uv17pro, { MODELS as PRO_MODELS } from '../drivers/uv17pro.js';
import uv17 from '../drivers/uv17.js';
import { RadioProgrammer } from '../index.js';
import { FakeUV5R, FakeBFC, FakeUV17Pro, FakeUV17, FakeIO } from './fake_radio.mjs';

clock.sleep = async () => {};                          // no real pacing in tests
const CHIRP = process.env.CHIRP_DIR || '/w/chirp';
const img = (name) => Uint8Array.from(loadImage(fs.readFileSync(path.join(CHIRP, "tests/images", name))).image);
const have = fs.existsSync(path.join(CHIRP, 'tests/images'));
const M291 = Uint8Array.of(0x50, 0xBB, 0xFF, 0x20, 0x12, 0x07, 0x25);
const MUV6 = Uint8Array.of(0x50, 0xBB, 0xFF, 0x20, 0x12, 0x08, 0x23);
const MUV82 = Uint8Array.of(0x50, 0xBB, 0xFF, 0x20, 0x13, 0x01, 0x05);
const M5X3 = Uint8Array.of(0x50, 0x0D, 0x0C, 0x20, 0x16, 0x03, 0x28);

test('UV-5R: identify, download, image matches the radio', { skip: !have }, async () => {
  const image = img('Baofeng_UV-5R.img');
  const radio = new FakeUV5R({ image, magic: M291 });
  const io = new FakeIO(radio);
  const id = await uv5r.identify(io);
  assert.equal(id.model, 'uv5r');
  assert.match(id.firmware, /BFB/);
  const { image: got } = await uv5r.download(io, null, id.session);
  assert.deepEqual(got, radio.image());
  assert.equal(got.length, 0x1948);
  // CHIRP's order: magic, 0x02, 0x06, then 0x1E80 (discarded), 0x1EC0, 0x1FC0, main, aux
  const h = radio.host;
  assert.deepEqual(h.slice(0, 7), [...M291]);
  assert.deepEqual(h.slice(7, 9), [0x02, 0x06]);
  assert.deepEqual(h.slice(9, 13), [0x53, 0x1E, 0x80, 0x40]);
});

test('UV-5R: dropped-byte radios read the last 0x40 in 0x10 blocks', { skip: !have }, async () => {
  const image = img('Baofeng_UV-5R.img');
  const radio = new FakeUV5R({ image, magic: M291, droppedByte: true });
  const io = new FakeIO(radio);
  const id = await uv5r.identify(io);
  assert.equal(id.droppedByte, true);
  const { image: got } = await uv5r.download(io, null, id.session);
  assert.deepEqual(got, radio.image());
  const reads = []; const h = radio.host;
  for (let i = 0; i < h.length - 3; i++) if (h[i] === 0x53 && h[i + 1] === 0x1F && [0xC0, 0xD0, 0xE0, 0xF0].includes(h[i + 2])) reads.push(h[i + 3]);
  assert.deepEqual(reads.slice(-4), [0x10, 0x10, 0x10, 0x10]);
});

test('UV-5R: upload writes CHIRP ranges only, skipping 0x0CF8-0x0D08 and 0x0DF8-0x0E08', { skip: !have }, async () => {
  const image = img('Baofeng_UV-5R.img');
  const radio = new FakeUV5R({ image, magic: M291 });
  const io = new FakeIO(radio);
  const dec = uv5r.decode(image);
  const m = { ...dec.memories.find(x => x.empty), empty: false, rxFreqHz: 146520000, duplex: '', offsetHz: 0, name: 'CALL', power: 'Low', extra: {} };
  const enc = uv5r.encode(image, [m]);
  await uv5r.upload(io, enc, null, { model: 'uv5r' });
  const addrs = radio.writes.map(([a]) => a);
  assert.ok(!addrs.some(a => a >= 0x0CF0 && a < 0x0D00), 'wrote into the skipped range');
  assert.ok(addrs.every(w => w % 0x10 === 0));
  const after = uv5r.decode(radio.image());
  const got = after.memories.find(x => x.number === m.number);
  assert.equal(got.rxFreqHz, 146520000); assert.equal(got.name, 'CALL'); assert.equal(got.power, 'Low');
});

test('UV-5R: a 220 MHz radio refuses a VHF/UHF image', { skip: !have }, async () => {
  const image = img('Baofeng_UV-5R.img');
  const radioImg = image.slice(); radioImg[3] = 0x02;
  const io = new FakeIO(new FakeUV5R({ image: radioImg, magic: M291 }));
  await assert.rejects(uv5r.upload(io, image, null, { model: 'uv5r' }), /Image not supported by radio/);
});

test('UV-6: 12-byte ident is folded to 8 like CHIRP, no aux block', { skip: !have }, async () => {
  const image = img('Baofeng_UV-5R.img').slice(0, 0x1808);
  const radio = new FakeUV5R({ image, magic: MUV6, ident12: true });
  const io = new FakeIO(radio);
  const id = await uv5r.identify(io);
  assert.equal(id.model, 'uv6');
  const { image: got } = await uv5r.download(io, null, id.session);
  assert.equal(got.length, 0x1808);
  assert.deepEqual(got.slice(0, 8), image.slice(0, 8));
  assert.deepEqual(got.slice(8), image.slice(8, 0x1808));
});

test('UV-5R: firmware string picks the model (UV-82 magic + N82-3 = UV-82HP)', { skip: !have }, async () => {
  const image = img('Baofeng_UV-5R.img').slice();
  image.set([...'N82-3  '].map(c => c.charCodeAt(0)), 0x1838);
  const io = new FakeIO(new FakeUV5R({ image, magic: MUV82 }));
  const id = await uv5r.identify(io);
  assert.equal(id.model, 'uv82hp');
});

test('UV-5R: nothing on the cable gives the cable/radio hint', async () => {
  const io = new FakeIO(null);
  await assert.rejects(uv5r.identify(io), (e) => e.code === 'no-contact' && /cable/.test(e.message));
});

test('UV-5R: radio refusing clone mode is reported', { skip: !have }, async () => {
  const io = new FakeIO(new FakeUV5R({ image: img('Baofeng_UV-5R.img'), magic: M291, refuseClone: true }));
  await assert.rejects(uv5r.identify(io, { model: 'uv5r' }), /refused clone|did not respond/);
});

test('UV-5R: a radio that stops mid-read fails with the block address', { skip: !have }, async () => {
  const io = new FakeIO(new FakeUV5R({ image: img('Baofeng_UV-5R.img'), magic: M291, nakBlockAt: 0x0400 }));
  const id = await uv5r.identify(io);
  await assert.rejects(uv5r.download(io, null, id.session), /0x0400/);
});

test('UV-5R: the UV-5X3 blacklist entry names the right radio', { skip: !have }, async () => {
  const io = new FakeIO(new FakeUV5R({ image: img('Baofeng_UV-5R.img'), magic: M5X3 }));
  await assert.rejects(uv5r.identify(io, { model: 'uv5r' }), /BTECH UV-5X3/);   // CHIRP's check when a model is chosen
});

test('UV-5X3: identify, download, upload round trip', { skip: !have }, async () => {
  const image = img('BTECH_UV-5X3.img');
  const radio = new FakeBFC({ image, magic: M5X3 });
  const io = new FakeIO(radio);
  const id = await uv5x3.identify(io);
  assert.equal(id.model, 'uv5x3');
  const { image: got } = await uv5x3.download(io, null, id.session);
  assert.deepEqual(got, radio.image());
  const dec = uv5x3.decode(got);
  const m = { ...dec.memories.find(x => !x.empty), name: 'TEST' };
  const enc = uv5x3.encode(got, [m]);
  await uv5x3.upload(io, enc, null, { model: 'uv5x3' });
  assert.equal(uv5x3.decode(radio.image()).memories[m.number].name, 'TEST');
});

for (const [file, rclass, mLen] of [['Baofeng_UV-17Pro.img', 'UV17Pro', null], ['Baofeng_UV-5R_Mini.img', 'UV5RMini', null], ['Baofeng_UV-17ProGPS.img', 'UV17ProGPS', null],
  ['Baofeng_K6.img', 'BFK6', null], ['Baofeng_BF-F8HP-PRO.img', 'F8HPPro', null], ['Baofeng_UV-5RM_Plus.img', 'BaofengUV5RMPlus', null]]) {
  test(`UV-17Pro family: ${rclass} download/upload with the wire scrambling`, { skip: !have }, async () => {
    const model = PRO_MODELS.find(m => m.rclass === rclass);
    const image = img(file).slice(0, model.memTotal);
    const radio = new FakeUV17Pro({ image, model, mLen });
    const io = new FakeIO(radio);
    const id = await uv17pro.identify(io, { model: model.id });
    const { image: got } = await uv17pro.download(io, null, id.session);
    assert.deepEqual(got, image);
    const dec = uv17pro.decode(got, { model: model.id });
    const m = { ...dec.memories[0], empty: false, rxFreqHz: 146520000, duplex: '', offsetHz: 0, name: 'HELLO', toneMode: '', mode: 'FM' };
    const enc = uv17pro.encode(got, [m], null, { model: model.id });
    await uv17pro.upload(io, enc, null, { model: model.id });
    assert.deepEqual(radio.image(), enc);
    assert.equal(uv17pro.decode(radio.image(), { model: model.id }).memories[0].name, 'HELLO');
  });
}

test('UV-17Pro family: auto-detect splits GPS and Mini by the M reply length', { skip: !have }, async () => {
  for (const [rclass, want] of [['UV17ProGPS', 'uv17progps'], ['UV5RMini', 'uv5rmini']]) {
    const model = PRO_MODELS.find(m => m.rclass === rclass);
    const io = new FakeIO(new FakeUV17Pro({ image: new Uint8Array(model.memTotal).fill(0xFF), model }));
    const id = await uv17pro.identify(io);
    assert.equal(id.model, want);
  }
});

test('UV-17: page map, BLOCK_ORDER read and write; UV-13Pro by memory size', { skip: !have }, async () => {
  const image = img('Baofeng_UV-17.img').slice(0, 0x9000);
  const radio = new FakeUV17({ image });
  const io = new FakeIO(radio);
  const id = await uv17.identify(io);
  assert.equal(id.model, 'uv17');
  const { image: got } = await uv17.download(io, null, id.session);
  assert.deepEqual(got, image);
  const dec = uv17.decode(got);
  const m = { ...dec.memories[1], empty: false, rxFreqHz: 446000000, duplex: '', offsetHz: 0, name: 'UV17', toneMode: 'Tone', rTone: 100.0 };
  const enc = uv17.encode(got, [m]);
  await uv17.upload(io, enc, null, { model: 'uv17' });
  assert.deepEqual(radio.image(), enc);
  const io13 = new FakeIO(new FakeUV17({ image: img('Baofeng_UV-13Pro.img').slice(0, 0x9000), memSize: 0x31fff }));
  assert.equal((await uv17.identify(io13)).model, 'uv13pro');
});

test('auto-identify tries each family at its own baud and finds the radio', { skip: !have }, async () => {
  const cases = [
    [new FakeUV5R({ image: img('Baofeng_UV-5R.img'), magic: M291 }), 9600, 'uv5r', 'uv5r'],
    [new FakeBFC({ image: img('BTECH_UV-5X3.img'), magic: M5X3 }), 9600, 'uv5x3', 'uv5x3'],
    [new FakeUV17Pro({ image: new Uint8Array(0x8380).fill(0xFF), model: PRO_MODELS[0] }), 115200, 'uv17pro', 'uv17pro'],
    [new FakeUV17({ image: img('Baofeng_UV-17.img').slice(0, 0x9000) }), 57600, 'uv17', 'uv17'],
  ];
  for (const [radio, baud, family, model] of cases) {
    const rp = new RadioProgrammer();
    rp.useIO(new FakeIO(radio, { baud }));
    const id = await rp.identify();
    assert.equal(id.family, family); assert.equal(id.model, model);
    const { decoded } = await rp.read();
    assert.equal(decoded.family, family);
  }
});

test('auto-identify with nothing connected explains what to check', async () => {
  const rp = new RadioProgrammer();
  rp.useIO(new FakeIO(null));
  await assert.rejects(rp.identify(), (e) => e.code === 'no-contact' && /cable plug/.test(e.message) && e.detail.attempts.length === 4);
});

test('write(): backup read, upload only the change, verify read', { skip: !have }, async () => {
  const radio = new FakeUV5R({ image: img('Baofeng_UV-5R.img'), magic: M291 });
  const rp = new RadioProgrammer();
  rp.useIO(new FakeIO(radio));
  const { decoded } = await rp.read();
  const mems = structuredClone(decoded.memories);
  const slot = mems.find(m => m.empty);
  Object.assign(slot, { empty: false, rxFreqHz: 147000000, duplex: '+', offsetHz: 600000, name: 'W1AW', toneMode: 'Tone', rTone: 100.0, power: 'High' });
  const steps = new Set();
  const res = await rp.write(mems, null, (p) => steps.add(p.step));
  assert.equal(res.changed, true); assert.equal(res.verified, true);
  assert.deepEqual([...steps].filter(Boolean), ['backup', 'write', 'verify']);
  assert.equal(uv5r.decode(radio.image()).memories.find(m => m.number === slot.number).name, 'W1AW');
  assert.notDeepEqual(res.backup.image, radio.image());
  // nothing changed: no upload at all
  const n = radio.writes.length;
  const again = await rp.write(res.decoded.memories);
  assert.equal(again.changed, false); assert.equal(radio.writes.length, n);
});

test('write(): bad memories are refused before anything is sent', { skip: !have }, async () => {
  const radio = new FakeUV5R({ image: img('Baofeng_UV-5R.img'), magic: M291 });
  const rp = new RadioProgrammer();
  rp.useIO(new FakeIO(radio));
  const { decoded } = await rp.read();
  const mems = structuredClone(decoded.memories);
  const a = mems.find(m => m.empty), b = mems.filter(m => m.empty)[1];
  Object.assign(a, { empty: false, rxFreqHz: 300000000, name: 'OUT' });
  Object.assign(b, { empty: false, rxFreqHz: 146520000, name: 'TOOLONGNAME', toneMode: 'Tone', rTone: 101.0 });
  await assert.rejects(rp.write(mems), (e) => {
    const fields = e.detail.memories.flatMap(p => p.errors.map(x => `${p.number}:${x.field}`));
    return e.code === 'invalid' && fields.includes(`${a.number}:rxFreqHz`) && fields.includes(`${b.number}:name`) && fields.includes(`${b.number}:rTone`);
  });
  assert.equal(radio.writes.length, 0);
});
