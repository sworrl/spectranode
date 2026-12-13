// SPDX-License-Identifier: GPL-3.0-or-later
// Unit tests: bitwise semantics, CHIRP CSV quirks, .img trailer. Copyright 2026 sworrl.

import test from 'node:test';
import assert from 'node:assert/strict';
import { parse, pyFormat, bbcdToDec, decToBbcd } from '../bitwise.js';
import { toChirpCSV, fromChirpCSV, fitMemory, newMemory, parseFreq, formatFreq, pyFixed, validateMemory, setTxFreq } from '../model.js';
import { saveImage, loadImage, pyJson, commentsFrom } from '../image.js';
import { crypt, gbEncode, gbDecode } from '../drivers/uv17pro.js';
import uv5r from '../drivers/uv5r.js';

test('bitwise: bitfields fill from the top bit, lbcd is little-endian', () => {
  const d = new Uint8Array(16);
  const o = parse(`struct { lbcd f[4]; ul16 t; u8 a:3, b:1, c:4; u16 be; bbcd x[2]; char n[3]; bit z[8]; } s;`, d);
  o.s.f = 14652000; o.s.t = 0x1234; o.s.a = 5; o.s.b = 1; o.s.c = 0xA; o.s.be = 0xBEEF; o.s.x = 1234; o.s.n = 'AB\xFF';
  assert.deepEqual([...d.slice(0, 4)], [0x00, 0x20, 0x65, 0x14]);
  assert.equal(o.s.f.int(), 14652000);
  assert.deepEqual([...d.slice(4, 6)], [0x34, 0x12]);
  assert.equal(d[6], 0b10111010);
  assert.deepEqual([...d.slice(7, 9)], [0xBE, 0xEF]);
  assert.deepEqual([...d.slice(9, 11)], [0x12, 0x34]);
  assert.equal(o.s.n.str(), 'AB\xFF');
  o.s.z.at(0).set(1);
  assert.equal(d[14], 0x80);
});

test('bitwise: #seekto, #seek, named structs, %-templates', () => {
  const d = new Uint8Array(0x40);
  const o = parse(pyFormat(`struct p { u8 a; u8 b; };\n#seekto 0x%04X;\nstruct p one;\n#seek 2;\nstruct p two[2];`, 0x10), d);
  o.one.a = 7; o.two.at(1).b = 9;
  assert.equal(d[0x10], 7); assert.equal(d[0x10 + 2 + 2 + 2 + 1], 9);
  assert.equal(bbcdToDec(0x243), 243); assert.equal(decToBbcd(243), 0x243);
});

test('freq strings follow chirp_common', () => {
  assert.equal(parseFreq('146.52'), 146520000);
  assert.equal(parseFreq('146.5225'), 146522500);
  assert.equal(formatFreq(446006250), '446.006250');
  assert.equal(pyFixed(0.25, 1), '0.2');            // Python rounds half to even
  assert.throws(() => parseFreq('14x'));
});

test('CSV: CHIRP header, watts power, quoting, round trip', () => {
  const m = { ...newMemory(1), name: 'A,"B"', rxFreqHz: 146940000, duplex: '-', offsetHz: 600000, toneMode: 'Tone', rTone: 100.0, power: 'High', powerWatts: 4, comment: 'hi' };
  const csv = toChirpCSV([m, newMemory(2, true)]);
  const lines = csv.split('\r\n');
  assert.equal(lines[0], 'Location,Name,Frequency,Duplex,Offset,Tone,rToneFreq,cToneFreq,DtcsCode,DtcsPolarity,RxDtcsCode,CrossMode,Mode,TStep,Skip,Power,Comment,URCALL,RPT1CALL,RPT2CALL,DVCODE');
  assert.equal(lines[1], '1,"A,""B""",146.940000,-,0.600000,Tone,100.0,88.5,023,NN,023,Tone->Tone,FM,5.00,,4.0W,hi,,,,');
  assert.equal(lines.length, 3);
  const back = fromChirpCSV(csv);
  assert.equal(back.memories.length, 1);
  const b = back.memories[0];
  assert.equal(b.name, 'A,"B"'); assert.equal(b.offsetHz, 600000); assert.equal(b.powerWatts, 4); assert.equal(b.comment, 'hi');
});

test('CSV: bad lines are reported, not dropped silently', () => {
  const r = fromChirpCSV('Location,Name,Frequency,Tone\r\n1,X,146.52,Bogus\r\n2,Y,146.55,\r\n');
  assert.equal(r.memories.length, 1);
  assert.match(r.errors[0], /^Line 2: \[toneMode\]/);
});

test('fitMemory: uppercase, truncation, closest power, band check', () => {
  const f = uv5r.limits('bff8hp');
  const m = { ...newMemory(5), name: 'repeater', rxFreqHz: 146520000, power: '5.0W', powerWatts: 5 };
  const { mem, errors } = fitMemory(m, f);
  assert.deepEqual(errors, []);
  assert.equal(mem.name, 'REPEATE'); assert.equal(mem.power, 'Med');
  assert.ok(fitMemory({ ...m, rxFreqHz: 300000000 }, f).errors.length);
});

test('validation: band, name length/charset, tone table', () => {
  const f = uv5r.limits('uv5r');
  const v = validateMemory({ ...newMemory(3), rxFreqHz: 146520000, name: 'lower12345', rTone: 99.9 }, f);
  const fields = v.errors.map(e => e.field);
  assert.ok(fields.includes('name')); assert.ok(fields.includes('rTone'));
  assert.ok(validateMemory({ ...newMemory(200), rxFreqHz: 146520000 }, f).errors.some(e => e.field === 'number'));
  assert.equal(setTxFreq({ ...newMemory(1), rxFreqHz: 146940000 }, 146340000).duplex, '-');
});

test('.img trailer: CHIRP magic, base64 JSON, comments in mem_extra', () => {
  const img = Uint8Array.of(1, 2, 3);
  const file = saveImage(img, { rclass: 'BaofengUV5RGeneric', vendor: 'Baofeng', model: 'UV-5R', comments: { 7: 'net' } });
  const { image, metadata } = loadImage(file);
  assert.deepEqual(image, img);
  assert.equal(metadata.model, 'UV-5R'); assert.equal(metadata.mem_extra['0007_comment'], 'net');
  assert.equal(commentsFrom(metadata)[7], 'net');
  assert.equal(pyJson({ a: 'é', b: [1, null] }), '{"a": "\\u00e9", "b": [1, null]}');
});

test('UV-17Pro scrambling is its own inverse; GB2312 round trip', () => {
  const data = Uint8Array.from({ length: 256 }, (_, i) => i);
  for (const s of [1, 3, 13]) assert.deepEqual(crypt(s, crypt(s, data)), data);
  const b = gbEncode('中文AB');
  assert.equal(b.length, 6); assert.equal(gbDecode(b), '中文AB');
});
