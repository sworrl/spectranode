// SPDX-License-Identifier: GPL-3.0-or-later
// TEST TOOLING ONLY. Serves the fake radios over TCP so CHIRP's own Python
// drivers (chirp_wire.py, pyserial socket://) clone against them, runs the
// JS drivers against identical fakes in-process, and compares the bytes the
// computer sent, the bytes the radio sent back, and the resulting images.
// Copyright 2026 sworrl.
//
//   node wire_compare.mjs serve <chirp_dir> <work_dir>   (writes cases.json, waits)
//   python3 chirp_wire.py <work_dir>/cases.json            (other container)
//   -> node prints the comparison when every case has run

import net from 'node:net';
import fs from 'node:fs';
import path from 'node:path';
import { clock } from '../drivers/common.js';
import { loadImage } from '../image.js';
import uv5r from '../drivers/uv5r.js';
import uv5x3 from '../drivers/uv5x3.js';
import uv17pro, { MODELS as PRO } from '../drivers/uv17pro.js';
import uv17 from '../drivers/uv17.js';
import { FakeUV5R, FakeBFC, FakeUV17Pro, FakeUV17, FakeIO } from './fake_radio.mjs';

clock.sleep = async () => {};
const [, , cmd, chirpDir, work] = process.argv;
const img = (n) => Uint8Array.from(loadImage(fs.readFileSync(path.join(chirpDir, 'tests/images', n))).image);
const M = {
  m291: [0x50, 0xBB, 0xFF, 0x20, 0x12, 0x07, 0x25], uv6: [0x50, 0xBB, 0xFF, 0x20, 0x12, 0x08, 0x23], x3: [0x50, 0x0D, 0x0C, 0x20, 0x16, 0x03, 0x28],
};

// each case: how to build the fake, which CHIRP class, which JS driver/model
function cases() {
  const out = [];
  const u5 = img('Baofeng_UV-5R.img');
  const u5edit = uv5r.encode(u5, [{ ...uv5r.decode(u5).memories.find(m => m.empty), empty: false, rxFreqHz: 146520000, duplex: '', offsetHz: 0, name: 'WIRE', power: 'Low', extra: {} }]);
  out.push({ id: 'uv5r-download', op: 'download', module: 'uv5r', rclass: 'BaofengUV5RGeneric', drv: uv5r, model: 'uv5r', fake: () => new FakeUV5R({ image: u5, magic: Uint8Array.from(M.m291) }) });
  out.push({ id: 'uv5r-download-dropped', op: 'download', module: 'uv5r', rclass: 'BaofengUV5RGeneric', drv: uv5r, model: 'uv5r', fake: () => new FakeUV5R({ image: u5, magic: Uint8Array.from(M.m291), droppedByte: true }) });
  out.push({ id: 'uv5r-upload', op: 'upload', image: u5edit, module: 'uv5r', rclass: 'BaofengUV5RGeneric', drv: uv5r, model: 'uv5r', fake: () => new FakeUV5R({ image: u5, magic: Uint8Array.from(M.m291) }) });
  out.push({ id: 'uv5r-upload-dropped', op: 'upload', image: u5edit, module: 'uv5r', rclass: 'BaofengUV5RGeneric', drv: uv5r, model: 'uv5r', fake: () => new FakeUV5R({ image: u5, magic: Uint8Array.from(M.m291), droppedByte: true }) });
  const u6 = u5.slice(0, 0x1808);
  out.push({ id: 'uv6-download-12byte-ident', op: 'download', module: 'uv5r', rclass: 'BaofengUV6Radio', drv: uv5r, model: 'uv6', fake: () => new FakeUV5R({ image: u6, magic: Uint8Array.from(M.uv6), ident12: true }) });
  out.push({ id: 'uv6-upload', op: 'upload', image: u6, module: 'uv5r', rclass: 'BaofengUV6Radio', drv: uv5r, model: 'uv6', fake: () => new FakeUV5R({ image: u6, magic: Uint8Array.from(M.uv6) }) });
  const x3 = img('BTECH_UV-5X3.img');
  const x3edit = uv5x3.encode(x3, [{ ...uv5x3.decode(x3).memories[3], name: 'WIRE' }]);
  out.push({ id: 'uv5x3-download', op: 'download', module: 'uv5x3', rclass: 'UV5X3', drv: uv5x3, model: 'uv5x3', fake: () => new FakeBFC({ image: x3, magic: Uint8Array.from(M.x3) }) });
  out.push({ id: 'uv5x3-upload', op: 'upload', image: x3edit, module: 'uv5x3', rclass: 'UV5X3', drv: uv5x3, model: 'uv5x3', fake: () => new FakeBFC({ image: x3, magic: Uint8Array.from(M.x3) }) });
  for (const [file, rclass] of [['Baofeng_UV-17Pro.img', 'UV17Pro'], ['Baofeng_UV-17ProGPS.img', 'UV17ProGPS'], ['Baofeng_UV-5R_Mini.img', 'UV5RMini'],
    ['Baofeng_BF-F8HP-PRO.img', 'F8HPPro'], ['Baofeng_K6.img', 'BFK6'], ['Baofeng_UV-5RM_Plus.img', 'BaofengUV5RMPlus'], ['Baofeng_GM-5RH.img', 'GM5RH']]) {
    const model = PRO.find(m => m.rclass === rclass);
    const im = img(file).slice(0, model.memTotal);
    const ed = uv17pro.encode(im, [{ ...uv17pro.decode(im, { model: model.id }).memories[2], empty: false, rxFreqHz: 446006250, duplex: '', offsetHz: 0, name: 'WIRE', mode: 'FM', toneMode: '' }], null, { model: model.id });
    out.push({ id: `${model.id}-download`, op: 'download', module: 'baofeng_uv17Pro', rclass, drv: uv17pro, model: model.id, fake: () => new FakeUV17Pro({ image: im, model }) });
    out.push({ id: `${model.id}-upload`, op: 'upload', image: ed, module: 'baofeng_uv17Pro', rclass, drv: uv17pro, model: model.id, fake: () => new FakeUV17Pro({ image: im, model }) });
  }
  for (const [file, rclass, model, memSize] of [['Baofeng_UV-17.img', 'UV17', 'uv17', 0xffff], ['Baofeng_UV-13Pro.img', 'UV13Pro', 'uv13pro', 0x31fff]]) {
    const im = img(file).slice(0, 0x9000);
    const ed = uv17.encode(im, [{ ...uv17.decode(im, { model }).memories[4], empty: false, rxFreqHz: 145500000, duplex: '', offsetHz: 0, name: 'WIRE', toneMode: 'DTCS', dtcsCode: 23, dtcsPolarity: 'NR' }], null, { model });
    out.push({ id: `${model}-download`, op: 'download', module: 'baofeng_uv17', rclass, drv: uv17, model, fake: () => new FakeUV17({ image: im, memSize }) });
    out.push({ id: `${model}-upload`, op: 'upload', image: ed, module: 'baofeng_uv17', rclass, drv: uv17, model, fake: () => new FakeUV17({ image: im, memSize }) });
  }
  return out;
}

async function runJs(c) {
  const radio = c.fake();
  const io = new FakeIO(radio);
  let image = null;
  if (c.op === 'download') {
    const id = await c.drv.identify(io, { model: c.model });
    ({ image } = await c.drv.download(io, null, id.session));
  } else await c.drv.upload(io, c.image, null, { model: c.model });
  return { host: radio.host, radio: radio.radio, image, final: radio.image() };
}

function serve(c, port) {
  return new Promise((resolve) => {
    const radio = c.fake();
    const srv = net.createServer((sock) => {
      sock.on('data', (d) => { const r = radio.feed(Uint8Array.from(d)); if (r.length) sock.write(Buffer.from(r)); });
      sock.on('close', () => { srv.close(); resolve({ host: radio.host, radio: radio.radio, final: radio.image() }); });
    });
    srv.listen(port, '127.0.0.1');
  });
}

if (cmd === 'serve') {
  const list = cases();
  const base = 47100;
  const jobs = list.map((c, i) => ({ id: c.id, op: c.op, module: c.module, rclass: c.rclass, port: base + i, image: c.image ? path.join(work, `${c.id}.up.img`) : null, out: path.join(work, `${c.id}.chirp.img`) }));
  for (const [i, c] of list.entries()) if (c.image) fs.writeFileSync(jobs[i].image, c.image);
  const served = list.map((c, i) => serve(c, jobs[i].port));
  fs.writeFileSync(path.join(work, 'wire_cases.json'), JSON.stringify(jobs));
  console.log(`serving ${list.length} fake radios on ${base}-${base + list.length - 1}`);
  const chirpSide = await Promise.all(served);
  let bad = 0;
  for (const [i, c] of list.entries()) {
    const js = await runJs(c);
    const ch = chirpSide[i];
    const res = JSON.parse(fs.existsSync(jobs[i].out + '.json') ? fs.readFileSync(jobs[i].out + '.json') : '{}');
    const sameHost = js.host.length === ch.host.length && js.host.every((b, k) => b === ch.host[k]);
    const sameFinal = Buffer.compare(Buffer.from(js.final), Buffer.from(ch.final)) === 0;
    let sameImage = true;
    if (c.op === 'download') {
      const chirpImg = fs.existsSync(jobs[i].out) ? fs.readFileSync(jobs[i].out) : Buffer.alloc(0);
      sameImage = Buffer.compare(Buffer.from(js.image), chirpImg) === 0;
    }
    const ok = sameHost && sameFinal && sameImage && !res.error;
    if (!ok) bad++;
    let where = '';
    if (!sameHost) { let k = 0; while (js.host[k] === ch.host[k]) k++; where = ` first host-byte difference at ${k} (js ${js.host.length}, chirp ${ch.host.length} bytes)`; }
    console.log(`${ok ? 'SAME' : 'DIFF'} ${c.id}: ${js.host.length} bytes sent, ${js.radio.length} received${res.error ? ' CHIRP error: ' + res.error : ''}${where}${sameImage ? '' : ' image differs'}${sameFinal ? '' : ' radio memory differs'}`);
  }
  console.log(`${list.length - bad}/${list.length} byte-identical with CHIRP`);
  process.exit(bad ? 1 : 0);
}
