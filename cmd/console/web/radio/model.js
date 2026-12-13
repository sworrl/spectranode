// SPDX-License-Identifier: GPL-3.0-or-later
// Radio model: the radio-independent memory, CHIRP's tone/DTCS tables,
// validation, and CHIRP CSV in and out. Field meanings follow CHIRP's
// chirp_common.Memory so a CSV written here opens in CHIRP and back.
// Ported from CHIRP chirp/chirp_common.py, chirp/import_logic.py and
// chirp/drivers/generic_csv.py, Copyright 2008-2012 Dan Smith
// <dsmith@danplanet.com> and the CHIRP contributors.
// JavaScript port Copyright 2026 sworrl.
//
// This program is free software: you can redistribute it and/or modify it
// under the terms of the GNU General Public License as published by the Free
// Software Foundation, either version 3 of the License, or (at your option)
// any later version. It is distributed WITHOUT ANY WARRANTY; see
// <https://www.gnu.org/licenses/>.

'use strict';

// ---------- CHIRP tables ----------
export const TONES = [
  67.0, 69.3, 71.9, 74.4, 77.0, 79.7, 82.5, 85.4, 88.5, 91.5, 94.8, 97.4, 100.0, 103.5,
  107.2, 110.9, 114.8, 118.8, 123.0, 127.3, 131.8, 136.5, 141.3, 146.2, 151.4, 156.7,
  159.8, 162.2, 165.5, 167.9, 171.3, 173.8, 177.3, 179.9, 183.5, 186.2, 189.9, 192.8,
  196.6, 199.5, 203.5, 206.5, 210.7, 218.1, 225.7, 229.1, 233.6, 241.8, 250.3, 254.1,
];
export const DTCS_CODES = [
  23, 25, 26, 31, 32, 36, 43, 47, 51, 53, 54, 65, 71, 72, 73, 74, 114, 115, 116, 122, 125, 131,
  132, 134, 143, 145, 152, 155, 156, 162, 165, 172, 174, 205, 212, 223, 225, 226, 243, 244, 245, 246, 251, 252,
  255, 261, 263, 265, 266, 271, 274, 306, 311, 315, 325, 331, 332, 343, 346, 351, 356, 364, 365, 371, 411, 412,
  413, 423, 431, 432, 445, 446, 452, 454, 455, 462, 464, 465, 466, 503, 506, 516, 523, 526, 532, 546, 565, 606,
  612, 624, 627, 631, 632, 654, 662, 664, 703, 712, 723, 731, 732, 734, 743, 754,
];
// 104 standard codes plus 645, sorted: the table every Baofeng driver here uses.
export const BAOFENG_DTCS = [...DTCS_CODES, 645].sort((a, b) => a - b);
export const ALL_DTCS_CODES = (() => { const o = []; for (let a = 0; a < 8; a++) for (let b = 0; b < 8; b++) for (let c = 0; c < 8; c++) o.push(a * 100 + b * 10 + c); return o; })();
export const CROSS_MODES = ['Tone->Tone', 'DTCS->', '->DTCS', 'Tone->DTCS', 'DTCS->Tone', '->Tone', 'DTCS->DTCS', 'Tone->'];
export const MODES = ['WFM', 'FM', 'NFM', 'AM', 'NAM', 'DV', 'USB', 'LSB', 'CW', 'RTTY', 'DIG', 'PKT', 'NCW', 'NCWR', 'CWR',
  'P25', 'Auto', 'RTTYR', 'FSK', 'FSKR', 'DMR', 'DN', 'NXDN'];
export const TONE_MODES = ['', 'Tone', 'TSQL', 'DTCS', 'DTCS-R', 'TSQL-R', 'Cross'];
export const DUPLEXES = ['', '+', '-', 'split', 'off'];
export const SKIP_VALUES = ['', 'S', 'P'];
export const DTCS_POLARITIES = ['NN', 'NR', 'RN', 'RR'];
export const TUNING_STEPS = [5.0, 6.25, 10.0, 12.5, 15.0, 20.0, 25.0, 30.0, 50.0, 100.0, 125.0, 200.0, 9.0, 1.0, 2.5];

export const CHARSET_UPPER_NUMERIC = 'ABCDEFGHIJKLMNOPQRSTUVWXYZ 1234567890';
export const CHARSET_ALPHANUMERIC = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz 1234567890';
export const CHARSET_ASCII = Array.from({ length: 0x7F - 0x20 }, (_, i) => String.fromCharCode(0x20 + i)).join('');
// cp1252 printable set, as CHIRP builds CHARSET_1252 (the CSV name charset)
const CP1252_HI = '€\u0081‚ƒ„…†‡ˆ‰Š‹Œ\u008DŽ\u008F\u0090‘’“”•–—˜™š›œ\u009DžŸ';
export const CHARSET_1252 = (() => {
  let s = '';
  for (let x = 0x20; x < 0x100; x++) {
    if ([0x7F, 0x81, 0x8D, 0x8F, 0x90, 0x9D, 0xA0, 0xAD].includes(x)) continue;
    s += x >= 0x80 && x < 0xA0 ? CP1252_HI[x - 0x80] : String.fromCharCode(x);
  }
  return s;
})();

// ---------- number formatting, Python-compatible ----------
// "%.Nf": round half to even on the exact binary value, like CPython.
export function pyFixed(x, n) {
  const s = x.toFixed(n);
  const scaled = x * 10 ** n;
  const fl = Math.floor(scaled);
  if (scaled - fl === 0.5 && Number.isFinite(scaled)) {           // exact tie
    const even = fl % 2 === 0 ? fl : fl + 1;
    return (even / 10 ** n).toFixed(n);
  }
  return s;
}
export const pyRound = (x, n = 0) => Number(pyFixed(x, n));

export function formatFreq(hz) {
  const mhz = Math.trunc(hz / 1e6);
  const rem = ((hz % 1e6) + 1e6) % 1e6;
  return `${mhz}.${String(Math.trunc(rem)).padStart(6, '0')}`;
}

export function parseFreq(str) {
  str = String(str).trim();
  if (str === '') return 0;
  if (str.endsWith(' MHz')) return parseFreq(str.split(' ')[0]);
  if (str.endsWith(' kHz')) return pyIntStrict(str.split(' ')[0]) * 1000;
  if (str.includes('.')) {
    const parts = str.split('.');
    if (parts.length !== 2) throw new Error(`invalid frequency: ${str}`);
    let [mhz, khz] = parts;
    if (mhz === '') mhz = '0';
    khz = khz.padEnd(6, '0');
    if (khz.length > 6) throw new Error(`invalid kHz value: ${khz}`);
    return pyIntStrict(mhz) * 1000000 + pyIntStrict(khz);
  }
  return pyIntStrict(str) * 1000000;
}
function pyIntStrict(s) {
  if (!/^\s*[-+]?\d+(_\d+)*\s*$/.test(s)) throw new Error(`invalid literal for int(): '${s}'`);
  return parseInt(s.replace(/_/g, ''), 10);
}

// ---------- power levels ----------
export const wattsToDbm = (w) => 10 * Math.log10(w) + 30;
export const dbmToWatts = (dbm) => pyRound(10 ** (dbm / 10) / 1000, 1);
/** A radio power level: label as the radio names it, plus watts. */
export const powerLevel = (label, watts) => ({ label, watts, dBm: wattsToDbm(watts) });
// CHIRP's AutoNamedPowerLevel: "4.0W", "0.5W", "10W", "50W"
export const autoPowerLabel = (w) => w >= 10 ? `${Math.trunc(w)}W` : `${pyFixed(w, 1)}W`;

export function parsePower(str) {
  let watts;
  if (/^\d+$/.test(str)) watts = parseInt(str, 10);
  else {
    const m = /^\s*([0-9.]+)\s*([Ww]?)\s*$/.exec(str);
    if (!m) throw new Error(`invalid power specification: '${str}'`);
    watts = Number(m[1]);
    if (!Number.isFinite(watts)) throw new Error(`invalid power specification: '${str}'`);
  }
  return { label: autoPowerLabel(watts), watts, dBm: wattsToDbm(watts) };
}

// import_logic.find_closest_power: compare in watts, from truncated dBm.
export function closestPower(watts, levels) {
  const d = levels.map(l => Math.abs(watts - dbmToWatts(Math.trunc(l.dBm))));
  return levels[d.indexOf(Math.min(...d))];
}

// ---------- the memory ----------
/**
 * A radio memory, CHIRP semantics.
 * @typedef {object} Memory
 * @property {number} number      channel location as the radio counts it
 * @property {boolean} empty
 * @property {string} name
 * @property {number} rxFreqHz    CHIRP freq
 * @property {''|'+'|'-'|'split'|'off'} duplex
 * @property {number} offsetHz    for split this is the TX frequency (CHIRP)
 * @property {number|null} txFreqHz  derived: the frequency it transmits on, null for 'off'
 * @property {string} mode        'FM' | 'NFM' | 'AM'
 * @property {''|'Tone'|'TSQL'|'DTCS'|'Cross'} toneMode
 * @property {number} rTone       TX CTCSS (Tone, Cross)
 * @property {number} cTone       RX CTCSS (TSQL, Cross); TSQL also sends it
 * @property {number} dtcsCode    TX DCS (and RX for DTCS)
 * @property {number} rxDtcsCode  RX DCS for Cross
 * @property {'NN'|'NR'|'RN'|'RR'} dtcsPolarity  TX then RX
 * @property {string} crossMode   e.g. 'Tone->DTCS'
 * @property {string|null} power  the radio's level label ('High', 'Low', 'Mid'...)
 * @property {number|null} powerWatts
 * @property {''|'S'} skip
 * @property {number} tuningStep  kHz
 * @property {string} comment     kept in the .img metadata, like CHIRP
 * @property {object} extra       per-driver per-channel extras (bcl, pttid, scode...)
 */
export function newMemory(number = 0, empty = false) {
  return {
    number, empty, name: '', rxFreqHz: 0, duplex: '', offsetHz: 600000, txFreqHz: 0,
    mode: 'FM', toneMode: '', rTone: 88.5, cTone: 88.5, dtcsCode: 23, rxDtcsCode: 23,
    dtcsPolarity: 'NN', crossMode: 'Tone->Tone', power: null, powerWatts: null, skip: '',
    tuningStep: 5.0, comment: '', extra: {}, immutable: [],
  };
}

export function txFreq(m) {
  switch (m.duplex) {
    case 'off': return null;
    case 'split': return m.offsetHz;
    case '+': return m.rxFreqHz + m.offsetHz;
    case '-': return m.rxFreqHz - m.offsetHz;
    default: return m.rxFreqHz;
  }
}
/** Set duplex/offset from a TX frequency the way CHIRP's split_to_offset does. */
export function setTxFreq(m, hz, bands = null) {
  if (hz == null) { m.duplex = 'off'; m.offsetHz = 0; }
  else if (hz === m.rxFreqHz) { m.duplex = ''; m.offsetHz = 0; }
  else if (bands && isSplit(bands, m.rxFreqHz, hz)) { m.duplex = 'split'; m.offsetHz = hz; }
  else { m.duplex = hz > m.rxFreqHz ? '+' : '-'; m.offsetHz = Math.abs(hz - m.rxFreqHz); }
  m.txFreqHz = txFreq(m);
  return m;
}

export const inRange = (f, ranges) => ranges.some(([lo, hi]) => lo <= f && f <= hi);
export function isSplit(bands, f1, f2) {
  for (const [lo, hi] of bands) if (f1 >= lo && f1 <= hi && f2 >= lo && f2 <= hi) return false;
  return true;
}

// ---------- tone split helpers (chirp_common.split_tone_*) ----------
export function splitToneDecode(mem, [txmode, txval, txpol], [rxmode, rxval, rxpol]) {
  mem.dtcsPolarity = (txpol || 'N') + (rxpol || 'N');
  if (!txmode && !rxmode) return;
  if (txmode === 'Tone' && !rxmode) { mem.toneMode = 'Tone'; mem.rTone = txval; return; }
  if (txmode === 'Tone' && rxmode === 'Tone' && txval === rxval) { mem.toneMode = 'TSQL'; mem.cTone = txval; return; }
  if (txmode === 'DTCS' && rxmode === 'DTCS' && txval === rxval) { mem.toneMode = 'DTCS'; mem.dtcsCode = txval; return; }
  mem.toneMode = 'Cross';
  mem.crossMode = `${txmode || ''}->${rxmode || ''}`;
  if (txmode === 'Tone') mem.rTone = txval; else if (txmode === 'DTCS') mem.dtcsCode = txval;
  if (rxmode === 'Tone') mem.cTone = rxval; else if (rxmode === 'DTCS') mem.rxDtcsCode = rxval;
}

export function splitToneEncode(mem) {
  let txmode = '', rxmode = '', txval = null, rxval = null;
  if (mem.toneMode === 'Tone') { txmode = 'Tone'; txval = mem.rTone; }
  else if (mem.toneMode === 'TSQL') { txmode = rxmode = 'Tone'; txval = rxval = mem.cTone; }
  else if (mem.toneMode === 'DTCS') { txmode = rxmode = 'DTCS'; txval = rxval = mem.dtcsCode; }
  else if (mem.toneMode === 'Cross') {
    [txmode, rxmode] = splitCross(mem.crossMode);
    if (txmode === 'Tone') txval = mem.rTone; else if (txmode === 'DTCS') txval = mem.dtcsCode;
    if (rxmode === 'Tone') rxval = mem.cTone; else if (rxmode === 'DTCS') rxval = mem.rxDtcsCode;
  }
  const txpol = txmode === 'DTCS' ? mem.dtcsPolarity[0] : null;
  const rxpol = rxmode === 'DTCS' ? mem.dtcsPolarity[1] : null;
  return [[txmode, txval, txpol], [rxmode, rxval, rxpol]];
}
export function splitCross(cm) { const i = cm.indexOf('->'); if (i < 0) throw new Error(`invalid cross mode ${cm}`); return [cm.slice(0, i), cm.slice(i + 2)]; }

// ---------- steps ----------
const is833 = (f) => [8330, 8333, 16660, 16666].includes(f % 25000);
export function requiredStep(freq, allowed = [5.0, 10.0, 12.5, 6.25, 2.5, 1.0, 0.5, 8.33, 0.25]) {
  for (const step of allowed) {
    const ok = step === 8.33 ? is833(freq) : freq % Math.trunc(step * 1000) === 0;
    if (ok) return step;
  }
  return null;
}

// ---------- validation ----------
/**
 * Check a memory against a radio's features before encoding.
 * features: {memoryBounds:[lo,hi], validBands:[[lo,hi]...], validModes, validTmodes,
 *   validCrossModes, validDuplexes, validTones, validDtcsCodes, validDtcsPols, powerLevels,
 *   nameLength, validChars, tuningSteps, hasNostepTuning}
 * Returns {errors:[{field,message}], warnings:[...]}. Errors stop a write; warnings
 * are things the driver will coerce (CHIRP's ValidationWarning).
 */
export function validateMemory(mem, f) {
  const errors = [], warnings = [];
  const err = (field, message) => errors.push({ field, message });
  const warn = (field, message) => warnings.push({ field, message });
  const [lo, hi] = f.memoryBounds;
  if (!Number.isInteger(mem.number) || mem.number < lo || mem.number > hi) err('number', `Location ${mem.number} is out of range ${lo}-${hi}`);
  if (mem.empty) return { errors, warnings };
  if (!Number.isFinite(mem.rxFreqHz) || !Number.isInteger(mem.rxFreqHz) || mem.rxFreqHz <= 0) { err('rxFreqHz', 'Frequency is not set'); return { errors, warnings }; }
  if (f.validModes && !f.validModes.includes(mem.mode) && !(mem.immutable || []).includes('mode')) err('mode', `Mode ${mem.mode} not supported`);
  if (!f.validTmodes.includes(mem.toneMode)) err('toneMode', `Tone mode ${mem.toneMode || '(none)'} not supported`);
  else if (mem.toneMode === 'Cross' && !f.validCrossModes.includes(mem.crossMode)) err('crossMode', `Cross tone mode ${mem.crossMode} not supported`);
  const tones = f.validTones || TONES;
  if (!tones.includes(mem.rTone)) err('rTone', `Tone ${mem.rTone} not supported`);
  if (!tones.includes(mem.cTone)) err('cTone', `Tone ${mem.cTone} not supported`);
  if (!(f.validDtcsPols || DTCS_POLARITIES).includes(mem.dtcsPolarity)) err('dtcsPolarity', `DTCS polarity ${mem.dtcsPolarity} not supported`);
  if (!f.validDtcsCodes.includes(mem.dtcsCode)) err('dtcsCode', `DTCS code ${String(mem.dtcsCode).padStart(3, '0')} not supported`);
  if (!f.validDtcsCodes.includes(mem.rxDtcsCode)) err('rxDtcsCode', `DTCS code ${String(mem.rxDtcsCode).padStart(3, '0')} not supported`);
  if (!f.validDuplexes.includes(mem.duplex)) err('duplex', `Duplex ${mem.duplex} not supported`);
  if (f.tuningSteps && !f.hasNostepTuning && !f.tuningSteps.includes(mem.tuningStep)) err('tuningStep', `Tuning step ${pyFixed(mem.tuningStep, 2)} not supported`);
  const inBand = (x) => f.validBands.some(([a, b]) => a <= x && x < b);
  if (!inBand(mem.rxFreqHz)) err('rxFreqHz', `Frequency ${formatFreq(mem.rxFreqHz)} is out of supported ranges ${conciseBands(f.validBands)}`);
  if (['split', '-', '+'].includes(mem.duplex)) {
    const tx = txFreq(mem);
    if (!inBand(tx)) err('offsetHz', `Tx freq ${formatFreq(tx)} is out of supported range`);
  }
  if (mem.power != null && f.powerLevels?.length && !f.powerLevels.some(l => l.label === mem.power)) warn('power', `Power level ${mem.power} not supported`);
  if (f.tuningSteps && !f.hasNostepTuning && requiredStep(mem.rxFreqHz, f.tuningSteps) == null) err('rxFreqHz', `Unable to find a supported tuning step for ${formatFreq(mem.rxFreqHz)}`);
  // CHIRP truncates long names silently; here a write refuses them so nothing is lost unseen.
  if ([...mem.name].length > f.nameLength) err('name', `Name is longer than ${f.nameLength} characters`);
  const bad = [...mem.name].find(c => !f.validChars.includes(c));
  if (bad != null) err('name', `Name character '${bad}' not supported`);
  if (mem.toneMode === 'DTCS-R' || mem.toneMode === 'TSQL-R') err('toneMode', `Tone mode ${mem.toneMode} not supported`);
  return { errors, warnings };
}

export function conciseBands(bands) {
  return bands.map(([a, b]) => `${(a / 1e6).toFixed(0)}-${(b / 1e6).toFixed(0)} MHz`).join(', ');
}

/** Validate a whole set; also rejects duplicates and more memories than slots. */
export function validateMemories(memories, f) {
  const out = [];
  const seen = new Set();
  const [lo, hi] = f.memoryBounds;
  const live = memories.filter(m => !m.empty);
  if (live.length > hi - lo + 1) out.push({ number: null, errors: [{ field: 'number', message: `${live.length} memories but the radio has ${hi - lo + 1} slots` }], warnings: [] });
  for (const m of memories) {
    const r = validateMemory(m, f);
    if (seen.has(m.number)) r.errors.push({ field: 'number', message: `Location ${m.number} appears more than once` });
    seen.add(m.number);
    if (r.errors.length || r.warnings.length) out.push({ number: m.number, ...r });
  }
  return out;
}

// ---------- import_logic: make a foreign memory fit this radio ----------
/**
 * Port of CHIRP import_logic.import_mem for pasting CSV or another radio's
 * memories: filters the name, maps power to the closest level, converts
 * split/off when the radio lacks them. Returns {mem, errors}.
 */
export function fitMemory(src, f) {
  const m = structuredClone(src);
  m.immutable = [];
  const errors = [];
  if (!m.empty) {
    if (!f.validBands.some(([lo, hi]) => lo <= m.rxFreqHz && m.rxFreqHz <= hi)) errors.push({ field: 'rxFreqHz', message: `Frequency ${formatFreq(m.rxFreqHz)} is out of supported ranges ${conciseBands(f.validBands)}` });
    let name = m.name;
    if (f.validChars === f.validChars.toUpperCase()) name = name.toUpperCase();
    m.name = [...name].slice(0, f.nameLength).filter(c => f.validChars.includes(c)).join('');
    const levels = f.powerLevels || [];
    if (!levels.length) { m.power = null; m.powerWatts = null; }
    else {
      const byLabel = levels.find(l => l.label === m.power && (m.powerWatts == null || Math.abs(l.watts - m.powerWatts) < 1e-9));
      let lvl;
      if (byLabel) lvl = byLabel;
      else if (m.powerWatts == null) lvl = levels.reduce((a, b) => b.dBm > a.dBm ? b : a);      // highest
      else lvl = closestPower(dbmToWatts(Math.trunc(wattsToDbm(m.powerWatts))), levels);
      m.power = lvl.label; m.powerWatts = lvl.watts;
    }
    if (m.mode === 'Auto' && !f.validModes.includes('Auto')) m.mode = m.rxFreqHz > 0 && m.rxFreqHz <= 136000000 ? 'AM' : 'FM';
    if (m.duplex === 'split' && !f.validDuplexes.includes('split')) {
      const off = m.offsetHz - m.rxFreqHz;
      m.duplex = off === 0 ? '' : off > 0 ? '+' : '-';
      m.offsetHz = Math.abs(off);
      if (m.rxFreqHz <= 500000000 && m.offsetHz > 15000000) errors.push({ field: 'offsetHz', message: 'Offset is abnormally large' });
    } else if (m.duplex === 'off' && !f.validDuplexes.includes('off')) m.duplex = '';
    m.txFreqHz = txFreq(m);
    errors.push(...validateMemory(m, f).errors);
  }
  return { mem: m, errors };
}

// ---------- CHIRP CSV ----------
export const CSV_FORMAT = ['Location', 'Name', 'Frequency', 'Duplex', 'Offset', 'Tone', 'rToneFreq', 'cToneFreq', 'DtcsCode',
  'DtcsPolarity', 'RxDtcsCode', 'CrossMode', 'Mode', 'TStep', 'Skip', 'Power', 'Comment', 'URCALL', 'RPT1CALL', 'RPT2CALL', 'DVCODE'];

function csvField(s) {
  s = String(s);
  return /[",\r\n]/.test(s) ? `"${s.replace(/"/g, '""')}"` : s;
}
const csvRow = (cells) => cells.map(csvField).join(',') + '\r\n';
const p03 = (n) => (n < 0 ? '-' + String(-n).padStart(2, '0') : String(n).padStart(3, '0'));

/**
 * CHIRP "Export to CSV": empty memories are left out, Power becomes watts
 * ("4.0W") as CHIRP's CSV radio stores it, names are right-trimmed.
 */
export function toChirpCSV(memories) {
  let out = csvRow(CSV_FORMAT);
  for (const m of [...memories].sort((a, b) => a.number - b.number)) {
    if (m.empty) continue;
    const name = [...m.name].filter(c => CHARSET_1252.includes(c)).join('').replace(/\s+$/, '');
    const watts = m.powerWatts == null ? 50 : dbmToWatts(wattsToDbm(m.powerWatts));
    out += csvRow([
      String(m.number), name, formatFreq(m.rxFreqHz), m.duplex, formatFreq(m.offsetHz), m.toneMode,
      pyFixed(m.rTone, 1), pyFixed(m.cTone, 1), p03(m.dtcsCode), m.dtcsPolarity, p03(m.rxDtcsCode),
      m.crossMode, m.mode, pyFixed(m.tuningStep, 2), m.skip, autoPowerLabel(watts), m.comment || '', '', '', '', '',
    ]);
  }
  return out;
}

// RFC 4180-ish reader matching Python's csv.reader defaults.
function parseCsvRows(text) {
  const rows = [];
  let row = [], field = '', i = 0, q = false, any = false;
  while (i < text.length) {
    const c = text[i];
    if (q) {
      if (c === '"') { if (text[i + 1] === '"') { field += '"'; i += 2; continue; } q = false; i++; continue; }
      field += c; i++; continue;
    }
    if (c === '"' && field === '') { q = true; any = true; i++; continue; }
    if (c === ',') { row.push(field); field = ''; any = true; i++; continue; }
    if (c === '\r' || c === '\n') {
      if (c === '\r' && text[i + 1] === '\n') i++;
      i++;
      if (any || field !== '' || row.length) { row.push(field); rows.push(row); }
      else rows.push([]);
      row = []; field = ''; any = false; continue;
    }
    field += c; any = true; i++;
  }
  if (any || field !== '' || row.length) { row.push(field); rows.push(row); }
  return rows;
}

const VALIDTONE = (v) => Number.isFinite(v) && v > 50 && v < 300;
function pyFloat(s) {
  const t = String(s).trim();
  if (!/^[-+]?(\d+(\.\d*)?|\.\d+)([eE][-+]?\d+)?$/.test(t) && !/^[-+]?(inf|nan)$/i.test(t)) throw new Error(`could not convert string to float: '${s}'`);
  return Number(t);
}

/**
 * CHIRP CSV import (generic_csv.CSVRadio). Returns {memories, errors} where
 * errors are per line, worded like CHIRP's. Memories are radio-independent;
 * pass each through fitMemory() for a given radio.
 */
export function fromChirpCSV(text) {
  if (text.charCodeAt(0) === 0xFEFF) text = text.slice(1);
  const rows = parseCsvRows(text);
  const memories = [], errors = [];
  let header = null, lineno = 0;
  for (const line of rows) {
    if (line.length && line[0].startsWith('#')) continue;
    lineno++;
    if (lineno === 1) { header = line; continue; }
    if (header.length > line.length) { errors.push(`Column number mismatch on line ${lineno}`); continue; }
    try {
      const m = parseCsvLine(header, line);
      if (m.rxFreqHz === 0) continue;
      if (m.number == null) throw new Error('Invalid Location field');
      memories.push(m);
    } catch (e) {
      errors.push(`Line ${lineno}: ${e.message}`);
    }
  }
  if (!memories.length && !errors.length) errors.push('No channels found');
  else if (!memories.length) errors.push('No channels found');
  const hasR = header?.includes('rToneFreq'), hasC = header?.includes('cToneFreq');
  for (const m of memories) {
    if (hasR && !hasC) m.cTone = m.rTone; else if (hasC && !hasR) m.rTone = m.cTone;
  }
  // last one wins for a repeated location, like CHIRP's memories[number] = mem
  const byNum = new Map();
  for (const m of memories) byNum.set(m.number, m);
  return { memories: [...byNum.values()].sort((a, b) => a.number - b.number), errors };
}

function parseCsvLine(header, line) {
  const m = newMemory();
  let power = null;
  const get = (h) => line[header.indexOf(h)];
  const set = (attr, fn) => (h) => {
    let v = get(h);
    try { m[attr] = fn(v); } catch (e) { throw new Error(`[${attr}] ${e.message}`); }
  };
  const intOrNone = (v) => { if (!v) return null; if (!/^\s*[-+]?\d+\s*$/.test(v)) throw new Error(`invalid literal for int() with base 10: '${v}'`); return parseInt(v, 10); };
  const oneOf = (list, what) => (v) => { if (!list.includes(v)) throw new Error(`\`${v}' is not in valid list: ${what}`); return v; };
  const map = {
    Location: set('number', intOrNone),
    Name: set('name', (v) => v),
    Frequency: set('rxFreqHz', parseFreq),
    Duplex: set('duplex', oneOf(DUPLEXES, 'duplex')),
    Offset: set('offsetHz', parseFreq),
    Tone: set('toneMode', oneOf(TONE_MODES, 'tmode')),
    rToneFreq: set('rTone', (v) => { const f = pyFloat(v); if (!VALIDTONE(f)) throw new Error(`\`${v}' is not a valid value for \`rtone'`); return f; }),
    cToneFreq: set('cTone', (v) => { const f = pyFloat(v); if (!VALIDTONE(f)) throw new Error(`\`${v}' is not a valid value for \`ctone'`); return f; }),
    DtcsCode: set('dtcsCode', (v) => { const n = intOrNone(v); if (!ALL_DTCS_CODES.includes(n)) throw new Error(`\`${n}' is not in valid list`); return n; }),
    DtcsPolarity: set('dtcsPolarity', oneOf(DTCS_POLARITIES, 'polarity')),
    RxDtcsCode: set('rxDtcsCode', (v) => { const n = intOrNone(v); if (!ALL_DTCS_CODES.includes(n)) throw new Error(`\`${n}' is not in valid list`); return n; }),
    CrossMode: set('crossMode', (v) => { if (!CROSS_MODES.includes(v)) throw new Error(`Invalid cross mode '${v}'`); return v; }),
    Mode: set('mode', oneOf(MODES, 'mode')),
    TStep: set('tuningStep', pyFloat),
    Skip: set('skip', oneOf(SKIP_VALUES, 'skip')),
    Power: (h) => { try { power = parsePower(get(h)); } catch (e) { throw new Error(`[power] ${e.message}`); } },
    Comment: set('comment', (v) => v),
  };
  for (const h of header) if (map[h]) map[h](h);
  if (!power || power.watts === 0) power = parsePower('50');
  m.power = power.label; m.powerWatts = power.watts;
  m.txFreqHz = txFreq(m);
  return m;
}

// ---------- comparing memories ----------
// The fields CHIRP's Memory carries (plus extras), for diffs and tests.
export const MEMORY_FIELDS = ['empty', 'name', 'rxFreqHz', 'duplex', 'offsetHz', 'mode', 'toneMode', 'rTone', 'cTone',
  'dtcsCode', 'rxDtcsCode', 'dtcsPolarity', 'crossMode', 'power', 'skip', 'tuningStep'];

export function memoryDiff(a, b) {
  const out = [];
  for (const k of MEMORY_FIELDS) if (a[k] !== b[k]) out.push(k);
  const ek = new Set([...Object.keys(a.extra || {}), ...Object.keys(b.extra || {})]);
  for (const k of ek) if ((a.extra || {})[k] !== (b.extra || {})[k]) out.push('extra.' + k);
  return out;
}
