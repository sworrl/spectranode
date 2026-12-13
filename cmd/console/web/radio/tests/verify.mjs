// SPDX-License-Identifier: GPL-3.0-or-later
// Cross-check against real CHIRP. Test tooling only. Copyright 2026 sworrl.
//
//   node verify.mjs prepare <chirp_dir> <work_dir> [family...]
//       decodes every case in JS, makes seeded random edits, encodes them,
//       writes the CHIRP job list (work/jobs.json) and the JS results.
//   python3 chirp_ref.py batch work/jobs.json > work/ref.json
//   node verify.mjs check <work_dir>
//       compares, prints a summary and exits non-zero on any mismatch.

import fs from 'node:fs';
import path from 'node:path';
import { allCases } from './cases.mjs';
import { loadImage, saveImage, commentsFrom } from '../image.js';
import { toChirpCSV, fromChirpCSV, fitMemory, TONES, txFreq } from '../model.js';

const FAMILIES = {};
for (const f of ['uv5r', 'uv5x3', 'uv17pro', 'uv17']) {
  try { FAMILIES[f] = (await import(`../drivers/${f}.js`)).default; } catch (e) { if (!/Cannot find module|ERR_MODULE_NOT_FOUND/.test(e.code + e.message)) throw e; }
}

// ---------- CHIRP <-> JS memory shapes ----------
const IMM = { duplex: 'duplex', offset: 'offsetHz', freq: 'rxFreqHz', mode: 'mode', power: 'power', empty: 'empty' };
export function fromChirp(d) {
  return {
    number: d.number, empty: d.empty, name: d.name, rxFreqHz: d.freq, duplex: d.duplex, offsetHz: d.offset, mode: d.mode,
    toneMode: d.tmode, rTone: d.rtone, cTone: d.ctone, dtcsCode: d.dtcs, rxDtcsCode: d.rx_dtcs, dtcsPolarity: d.dtcs_polarity,
    crossMode: d.cross_mode, power: d.power, skip: d.skip, tuningStep: d.tuning_step, extra: d.extra,
    immutable: (d.immutable || []).map(x => IMM[x] || x),
  };
}
export function toChirp(m) {
  if (m.empty) return { number: m.number, empty: true };
  const o = {
    number: m.number, empty: false, freq: m.rxFreqHz, duplex: m.duplex, offset: m.offsetHz, name: m.name, mode: m.mode,
    tmode: m.toneMode, rtone: m.rTone, ctone: m.cTone, dtcs: m.dtcsCode, rx_dtcs: m.rxDtcsCode, dtcs_polarity: m.dtcsPolarity,
    cross_mode: m.crossMode, power: m.power, skip: m.skip,
  };
  if (m.extra && Object.keys(m.extra).length) o.extra = m.extra;
  return o;
}
// CHIRP settings the port leaves out on purpose (see README of the report)
const IGNORED_SETTINGS = new Set(["allrange"]);
const FIELDS = ['empty', 'name', 'rxFreqHz', 'duplex', 'offsetHz', 'mode', 'toneMode', 'rTone', 'cTone', 'dtcsCode', 'rxDtcsCode',
  'dtcsPolarity', 'crossMode', 'power', 'skip', 'tuningStep'];
export function diffMem(js, ref) {
  const out = [];
  if (ref.error) { if (!js.error) out.push(`CHIRP error "${ref.error}" but JS decoded`); return out; }
  if (js.error) { out.push(`JS error "${js.error}"`); return out; }
  for (const k of FIELDS) if (js[k] !== ref[k]) out.push(`${k}: js=${JSON.stringify(js[k])} chirp=${JSON.stringify(ref[k])}`);
  const ek = new Set([...Object.keys(js.extra || {}), ...Object.keys(ref.extra || {})]);
  const eq = (a, b) => a === b || (a === null && b && typeof b === "object" && "error" in b);
  for (const k of ek) if (!eq((js.extra || {})[k], (ref.extra || {})[k])) out.push(`extra.${k}: js=${JSON.stringify((js.extra || {})[k])} chirp=${JSON.stringify((ref.extra || {})[k])}`);
  const ji = [...(js.immutable || [])].sort().join(','), ri = [...(ref.immutable || [])].sort().join(',');
  if (ji !== ri) out.push(`immutable: js=${ji} chirp=${ri}`);
  return out;
}

// ---------- seeded random edits ----------
function rng(seed) {
  let s = seed >>> 0 || 1;
  const next = () => { s ^= s << 13; s >>>= 0; s ^= s >>> 17; s ^= s << 5; s >>>= 0; return s / 4294967296; };
  return { next, int: (a, b) => a + Math.floor(next() * (b - a + 1)), pick: (arr) => arr[Math.floor(next() * arr.length)] };
}
const seedOf = (str) => [...str].reduce((a, c) => (a * 31 + c.charCodeAt(0)) >>> 0, 7);

function randFreq(r, f) {
  const [lo, hi] = r.pick(f.validBands);
  const step = r.pick([5000, 6250, 12500, 25000]);
  const a = Math.ceil(lo / step), b = Math.floor((hi - 1) / step);
  return r.int(a, b) * step;
}

function randomMemory(r, f, number, base) {
  const m = { ...structuredClone(base || {}), number, empty: false };
  m.rxFreqHz = randFreq(r, f);
  const chars = f.validChars;
  const len = r.int(0, f.nameLength);
  m.name = Array.from({ length: len }, () => r.pick(chars)).join('').replace(/\s+$/, '');
  if (r.next() < 0.1) m.name = m.name.replace(/^\s+/, '') + (m.name.length < f.nameLength ? '' : '');
  m.mode = r.pick(f.validModes.filter(x => x !== 'AM' || r.next() < 0.3));
  m.skip = r.pick(f.validSkips || ['', 'S']);
  m.power = f.powerLevels.length ? r.pick(f.powerLevels).label : null;
  m.dtcsPolarity = r.pick(['NN', 'NR', 'RN', 'RR']);
  m.toneMode = r.pick(f.validTmodes);
  m.rTone = r.pick(TONES); m.cTone = r.pick(TONES);
  m.dtcsCode = r.pick(f.validDtcsCodes); m.rxDtcsCode = r.pick(f.validDtcsCodes);
  m.crossMode = r.pick(f.validCrossModes);
  if (m.toneMode === 'Cross' && m.crossMode === 'Tone->Tone' && m.rTone === m.cTone) m.cTone = TONES[(TONES.indexOf(m.rTone) + 1) % TONES.length];
  if (m.toneMode === 'Cross' && m.crossMode === 'DTCS->DTCS' && m.dtcsCode === m.rxDtcsCode) m.rxDtcsCode = f.validDtcsCodes[(f.validDtcsCodes.indexOf(m.dtcsCode) + 1) % f.validDtcsCodes.length];
  const dup = r.pick(f.validDuplexes);
  m.duplex = dup;
  if (dup === '+' || dup === '-') {
    m.offsetHz = r.pick([600000, 5000000, 1600000, 7600000]);
    const tx = dup === '+' ? m.rxFreqHz + m.offsetHz : m.rxFreqHz - m.offsetHz;
    if (!f.validBands.some(([a, b]) => a <= tx && tx < b)) { m.duplex = ''; m.offsetHz = 0; }
  } else if (dup === 'split') {
    let tx = randFreq(r, f);
    m.offsetHz = tx;
  } else m.offsetHz = 0;
  m.extra = {};
  for (const x of f.extra || []) {
    if (x.type === 'bool') m.extra[x.key] = r.next() < 0.5;
    else if (x.type === 'list') m.extra[x.key] = r.pick(x.options);
  }
  m.txFreqHz = txFreq(m);
  return m;
}

function randomSettings(r, schema, values, errors, n, freqBands) {
  const out = {};
  const eligible = schema.filter(s => !s.readOnly && s.key in values && !(s.key in errors) && !s.noRandom);
  for (let i = 0; i < n && eligible.length; i++) {
    const s = r.pick(eligible);
    const cur = values[s.key];
    let v = cur;
    if (s.type === 'list') { const opts = s.options.filter(o => o !== cur); if (!opts.length) continue; v = r.pick(opts); }
    else if (s.type === 'bool') v = !cur;
    else if (s.type === 'int') { if (s.max === s.min) continue; do v = r.int(s.min, s.max); while (v === cur); }
    else if (s.type === 'string') {
      if (s.format === "freq") { v = (r.pick(freqBands)[0] / 1e6 + r.int(1, 30) * 0.0125).toFixed(6); }
      else if (s.format === "digits") v = Array.from({ length: r.int(0, s.maxLen) }, () => r.pick("0123456789")).join("").padEnd(s.maxLen, " ");
      else if (s.format === "offset") v = r.pick(["0.600000", "5.000000", "1.600000", "0.000000"]);
      else {
        const cs = s.charset || 'ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789';
        const len = r.int(s.minLen || 0, s.maxLen);
        v = Array.from({ length: len }, () => r.pick(cs)).join('');
        // GB2312 fields: stay inside the byte budget (2 bytes per hanzi); CHIRP strips the ends
        if (s.maxBytes) { let b = 0, o = ''; for (const ch of v) { const n = ch.charCodeAt(0) < 0x80 ? 1 : 2; if (b + n > s.maxBytes) break; b += n; o += ch; } v = o.trim(); }
        if (s.pad) v = v.padEnd(s.maxLen, ' ');
      }
      if (v === cur) continue;
    }
    out[s.key] = v;
  }
  return out;
}

function makeEdits(c, dec, driver) {
  const r = rng(seedOf(c.id));
  const f = dec.features;
  const mems = dec.memories;
  const edits = [];
  const used = new Set();
  const pickNum = (pred) => {
    const cands = mems.filter(m => pred(m) && !used.has(m.number) && !m.error);
    if (!cands.length) return null;
    const m = r.pick(cands); used.add(m.number); return m;
  };
  for (let i = 0; i < 6; i++) { const m = pickNum(x => x.empty); if (m) edits.push(randomMemory(r, f, m.number, null)); }
  for (let i = 0; i < 6; i++) { const m = pickNum(x => !x.empty); if (m) edits.push(randomMemory(r, f, m.number, m)); }
  for (let i = 0; i < 2; i++) { const m = pickNum(x => !x.empty); if (m) { const e = structuredClone(m); e.toneMode = 'DTCS'; e.dtcsPolarity = 'RN'; e.dtcsCode = r.pick(f.validDtcsCodes); edits.push(e); } }
  for (let i = 0; i < 2; i++) { const m = pickNum(x => !x.empty); if (m) edits.push({ ...structuredClone(m), empty: true }); }
  // a memory pasted without extras (CHIRP keeps the old ones)
  { const m = pickNum(x => !x.empty); if (m) { const e = randomMemory(r, f, m.number, null); delete e.extra; edits.push(e); } }
  const settings = randomSettings(r, dec.settingsSchema, dec.settings, dec.settingErrors || {}, 6, f.validBands);
  return { memories: edits, settings };
}

// ---------- prepare ----------
async function prepare(chirpDir, work, only) {
  fs.mkdirSync(work, { recursive: true });
  const cases = allCases(FAMILIES).filter(c => !only.length || only.includes(c.family));
  const jobs = [];
  const js = {};
  for (const c of cases) {
    const d = FAMILIES[c.family];
    const raw = fs.readFileSync(path.join(chirpDir, 'tests/images', c.img));
    const { image, metadata } = loadImage(raw);
    const imgPath = (n) => path.join(work, `${c.id}.${n}`);
    const W = (n) => `/work/${c.id}.${n}`;
    const I = `/w/chirp/tests/images/${c.img}`;
    const out = { case: c };
    let dec;
    try { dec = d.decode(image, { model: c.model }); }
    catch (e) { out.decodeError = e.stack; js[c.id] = out; jobs.push({ id: `${c.id}:dump`, cmd: 'dump', args: [I, c.module, c.rclass] }); continue; }
    const comments = commentsFrom(metadata);
    for (const m of dec.memories) if (comments[m.number]) m.comment = comments[m.number];
    out.decoded = { memories: dec.memories, settings: dec.settings, settingErrors: dec.settingErrors, errors: dec.errors };
    jobs.push({ id: `${c.id}:dump`, cmd: 'dump', args: [I, c.module, c.rclass] });

    // round trip with nothing changed
    try {
      const same = d.encode(image, dec.memories, dec.settings, { model: c.model });
      out.identity = Buffer.compare(Buffer.from(same), Buffer.from(image)) === 0;
      if (!out.identity) { let i = 0; while (same[i] === image[i]) i++; out.identityAt = i; }
    } catch (e) { out.identity = false; out.identityError = e.message + JSON.stringify(e.detail); }

    // seeded edits, encoded here and applied by CHIRP to the original
    const edits = makeEdits(c, dec, d);
    out.edits = edits;
    try {
      const enc = d.encode(image, edits.memories, edits.settings, { model: c.model });
      fs.writeFileSync(imgPath('js.img'), enc);
      out.encoded = true;
      const re = d.decode(enc, { model: c.model });
      out.reDecoded = { memories: re.memories, settings: re.settings };
      fs.writeFileSync(imgPath('edits.json'), JSON.stringify({ memories: edits.memories.map(toChirp), settings: edits.settings }));
      jobs.push({ id: `${c.id}:apply`, cmd: 'apply', args: [I, c.module, c.rclass, W('edits.json'), W('chirp.img')] });
      jobs.push({ id: `${c.id}:dumpjs`, cmd: 'dump', args: [W('js.img'), c.module, c.rclass] });
      // .img with metadata, opened the way CHIRP's File > Open does
      const mm = d.models.find(x => x.id === c.model);
      const saved = saveImage(enc, { rclass: mm.rclass, vendor: mm.vendor, model: mm.model, metadata, comments: { 3: 'from the port' } });
      fs.writeFileSync(imgPath('saved.img'), saved);
      jobs.push({ id: `${c.id}:open`, cmd: 'open', args: [W('saved.img')] });
    } catch (e) { out.encodeError = e.stack + JSON.stringify(e.detail); }

    // CSV out, and CSV back in through CHIRP's import logic
    out.csv = toChirpCSV(dec.memories);
    jobs.push({ id: `${c.id}:csvout`, cmd: 'csvout', args: [I, c.module, c.rclass] });
    const csvEdits = makeCsvEdits(c, dec);
    fs.writeFileSync(imgPath('in.csv'), csvEdits);
    try {
      const parsed = fromChirpCSV(csvEdits);
      const fitted = [], skipped = [];
      for (const m of parsed.memories) {
        if (m.number < dec.features.memoryBounds[0] || m.number > dec.features.memoryBounds[1]) { skipped.push(m.number); continue; }
        const { mem, errors } = fitMemory(m, dec.features);
        if (errors.length) { skipped.push(m.number); continue; }
        mem.extra = undefined;          // CSV carries no extras: CHIRP keeps the radio's
        fitted.push(mem);
      }
      const enc = d.encode(image, fitted.map(m => ({ ...m, extra: undefined })), null, { model: c.model, force: true });
      fs.writeFileSync(imgPath('csvjs.img'), enc);
      out.csvSkipped = skipped;
      out.csvErrors = parsed.errors;
      jobs.push({ id: `${c.id}:csvin`, cmd: 'csvin', args: [I, c.module, c.rclass, W('in.csv'), W('csvchirp.img')] });
    } catch (e) { out.csvInError = e.stack + JSON.stringify(e.detail); }
    js[c.id] = out;
  }
  fs.writeFileSync(path.join(work, 'jobs.json'), JSON.stringify(jobs));
  fs.writeFileSync(path.join(work, 'js.json'), JSON.stringify(js));
  console.log(`prepared ${cases.length} cases, ${jobs.length} CHIRP jobs`);
}

// CSV with a few extra rows CHIRP must import the same way: watts power,
// lowercase names, a split, an out-of-band one it must skip.
function makeCsvEdits(c, dec) {
  const f = dec.features;
  const r = rng(seedOf(c.id + 'csv'));
  const csv = toChirpCSV(dec.memories.filter(m => !m.empty && !m.error).slice(0, 5));
  const lines = csv.trimEnd().split('\r\n');
  const [lo, hi] = f.memoryBounds;
  const empties = dec.memories.filter(m => m.empty).map(m => m.number);
  const n1 = empties[0] ?? lo, n2 = empties[1] ?? lo + 1, n3 = empties[2] ?? lo + 2, n4 = empties[3] ?? lo + 3;
  const fq = (hz) => (hz / 1e6).toFixed(6);
  const b0 = f.validBands[0], b1 = f.validBands[f.validBands.length - 1];
  const fa = Math.ceil((b0[0] + 1e6) / 5000) * 5000, fb = Math.ceil((b1[0] + 2e6) / 5000) * 5000;
  lines.push(`${n1},rpt one,${fq(fa)},+,0.600000,Tone,100.0,88.5,023,NN,023,Tone->Tone,FM,5.00,,4.0W,a comment,,,,`);
  lines.push(`${n2},"Q,uote",${fq(fb)},split,${fq(fa)},TSQL,88.5,123.0,023,NN,023,Tone->Tone,NFM,12.50,S,0.5W,,,,,`);
  lines.push(`${n3},dcs,${fq(fa + 25000)},-,0.600000,DTCS,88.5,88.5,${String(f.validDtcsCodes[5]).padStart(3, '0')},NR,023,Tone->Tone,FM,5.00,,50W,,,,,`);
  lines.push(`${n4},far,1300.000000,,0.000000,,88.5,88.5,023,NN,023,Tone->Tone,FM,5.00,,1.0W,,,,,`);
  lines.push(`${hi + 5},beyond,${fq(fa)},,0.000000,,88.5,88.5,023,NN,023,Tone->Tone,FM,5.00,,1.0W,,,,,`);
  return lines.join('\r\n') + '\r\n';
}

// ---------- check ----------
function check(work) {
  const js = JSON.parse(fs.readFileSync(path.join(work, 'js.json')));
  const ref = JSON.parse(fs.readFileSync(path.join(work, 'ref.json')));
  const perFamily = {};
  const S = { cases: 0, notPorted: {}, decodedOk: 0, memories: 0, memMismatch: 0, settings: 0, setMismatch: 0, identity: 0, identityFail: 0,
    editBytes: 0, editBytesFail: 0, editSeen: 0, editSeenFail: 0, csvOut: 0, csvOutFail: 0, csvIn: 0, csvInFail: 0, open: 0, openFail: 0 };
  const fails = [];
  const bad = (id, msg) => fails.push(`${id}: ${msg}`);
  for (const [id, out] of Object.entries(js)) {
    S.cases++;
    const r = ref[`${id}:dump`];
    if (!r || r.__error__) { bad(id, `CHIRP dump failed: ${r?.__error__}`); continue; }
    if (out.decodeError) { bad(id, `JS decode failed: ${out.decodeError}`); continue; }
    let ok = true;
    for (const rm of r.memories) {
      S.memories++;
      const jm = out.decoded.memories.find(m => m.number === rm.number);
      const d = jm ? diffMem(jm, rm.error ? rm : fromChirp(rm)) : ['missing in JS'];
      if (d.length) { S.memMismatch++; ok = false; bad(id, `memory ${rm.number}: ${d.join('; ')}`); }
    }
    if (out.decoded.memories.length !== r.memories.length) { ok = false; bad(id, `memory count js=${out.decoded.memories.length} chirp=${r.memories.length}`); }
    // settings: every CHIRP setting the port supports must read the same
    if (r.settings && !r.settings.__error__) {
      for (const [k, v] of Object.entries(r.settings)) {
        if (IGNORED_SETTINGS.has(k)) continue;
        S.settings++;
        const jv = out.decoded.settings[k];
        const vv = (v && typeof v === 'object' && 'error' in v) ? undefined : v;
        if (vv === undefined && (k in (out.decoded.settingErrors || {}) || jv === undefined)) continue;
        if (!(k in out.decoded.settings)) { if (out.case.family === 'uv5r') { S.setMismatch++; ok = false; bad(id, `setting ${k} missing in JS (chirp=${JSON.stringify(v)})`); } else { S.settings--; (S.notPorted[out.case.family] ||= new Set()).add(k.replace(/\d+/g, "#")); } continue; }
        if (jv !== vv) { S.setMismatch++; ok = false; bad(id, `setting ${k}: js=${JSON.stringify(jv)} chirp=${JSON.stringify(v)}`); }
      }
      for (const k of Object.keys(out.decoded.settings)) if (!(k in r.settings)) { S.setMismatch++; ok = false; bad(id, `setting ${k} only in JS`); }
    } else if (r.settings?.__error__) { (S.chirpSettingsError ||= []).push(`${id}: ${r.settings.__error__}`);
    } else if (r.settings === null) {
      // CHIRP gave up on the whole settings tree; the port must have flagged the cause
      if (!Object.keys(out.decoded.settingErrors || {}).length) { bad(id, 'CHIRP returned no settings but JS read them all'); ok = false; }
    }
    if (ok) S.decodedOk++;
    S.identity++; if (!out.identity) { S.identityFail++; bad(id, `round trip not byte-identical ${out.identityError || 'first diff at 0x' + (out.identityAt ?? 0).toString(16)}`); }

    if (out.encodeError) { bad(id, `JS encode failed: ${out.encodeError}`); }
    else {
      const ap = ref[`${id}:apply`];
      S.editBytes++;
      if (!ap || ap.__error__) { S.editBytesFail++; bad(id, `CHIRP apply failed: ${ap?.__error__}`); }
      else {
        const a = fs.readFileSync(path.join(work, `${id}.js.img`)), b = fs.readFileSync(path.join(work, `${id}.chirp.img`));
        if (Buffer.compare(a, b) !== 0) {
          S.editBytesFail++;
          const diffs = []; for (let i = 0; i < Math.max(a.length, b.length) && diffs.length < 8; i++) if (a[i] !== b[i]) diffs.push(`0x${i.toString(16)} js=${a[i]?.toString(16)} chirp=${b[i]?.toString(16)}`);
          bad(id, `edited image differs from CHIRP's: ${diffs.join(', ')}`);
        }
      }
      // CHIRP reading the JS-encoded image sees the edits
      const dj = ref[`${id}:dumpjs`];
      S.editSeen++;
      let seenOk = !!dj && !dj.__error__;
      if (seenOk) for (const rm of dj.memories) {
        const jm = out.reDecoded.memories.find(m => m.number === rm.number);
        const d = diffMem(jm, rm.error ? rm : fromChirp(rm));
        if (d.length) { seenOk = false; bad(id, `after edit, memory ${rm.number}: ${d.join('; ')}`); }
      }
      if (seenOk) for (const e of out.edits.memories) {
        const rm = dj.memories.find(m => m.number === e.number);
        if (e.empty ? !rm.empty : (rm.empty || rm.freq !== e.rxFreqHz || rm.name !== e.name.replace(/\s+$/, ''))) { seenOk = false; bad(id, `CHIRP does not see edit of memory ${e.number}`); }
      }
      if (seenOk && dj.settings) for (const [k, v] of Object.entries(out.edits.settings)) {
        if (dj.settings[k] !== v && String(dj.settings[k]).trimEnd() !== String(v).trimEnd()) { seenOk = false; bad(id, `CHIRP sees setting ${k}=${JSON.stringify(dj.settings[k])}, wanted ${JSON.stringify(v)}`); }
      }
      if (!seenOk) S.editSeenFail++;
      const op = ref[`${id}:open`];
      S.open++;
      if (!op || op.__error__ || op.rclass !== out.case.rclass || op.metadata?.mem_extra?.['0003_comment'] !== 'from the port') { S.openFail++; bad(id, `CHIRP open of saved .img: ${op?.__error__ || `${op?.rclass} ${JSON.stringify(op?.metadata)}`}`); }
    }
    const co = ref[`${id}:csvout`];
    S.csvOut++;
    if (!co || co.__error__ || co.csv !== out.csv) {
      S.csvOutFail++;
      const a = (out.csv || '').split('\r\n'), b = (co?.csv || '').split('\r\n');
      const i = a.findIndex((l, k) => l !== b[k]);
      bad(id, `CSV export differs: ${co?.__error__ || `line ${i}: js=${JSON.stringify(a[i])} chirp=${JSON.stringify(b[i])}`}`);
    }
    const ci = ref[`${id}:csvin`];
    S.csvIn++;
    if (out.csvInError) { S.csvInFail++; bad(id, `JS CSV import failed: ${out.csvInError}`); }
    else if (!ci || ci.__error__) { S.csvInFail++; bad(id, `CHIRP CSV import failed: ${ci?.__error__}`); }
    else {
      const a = fs.readFileSync(path.join(work, `${id}.csvjs.img`)), b = fs.readFileSync(path.join(work, `${id}.csvchirp.img`));
      if (Buffer.compare(a, b) !== 0) {
        S.csvInFail++;
        const diffs = []; for (let i = 0; i < a.length && diffs.length < 6; i++) if (a[i] !== b[i]) diffs.push(`0x${i.toString(16)}`);
        bad(id, `CSV import image differs from CHIRP's at ${diffs.join(', ')} (CHIRP skipped ${JSON.stringify(ci.skipped)}, JS skipped ${JSON.stringify(out.csvSkipped)})`);
      }
    }
  }
  S.notPorted = Object.fromEntries(Object.entries(S.notPorted).map(([k, v]) => [k, [...v]]));
  for (const f of fails.slice(0, 400)) console.log("FAIL", f);
  if (fails.length > 400) console.log(`... ${fails.length - 400} more`);
  console.log(JSON.stringify(S, null, 1));
  return fails.length;
}

const [cmd, ...args] = process.argv.slice(2);
if (cmd === 'prepare') await prepare(args[0], args[1], args.slice(2));
else if (cmd === 'check') process.exit(check(args[0]) ? 1 : 0);
else { console.error('usage: verify.mjs prepare <chirp> <work> | check <work>'); process.exit(2); }
