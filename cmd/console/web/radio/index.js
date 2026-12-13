// SPDX-License-Identifier: GPL-3.0-or-later
// Radio programmer: connect a cable, work out which radio is on it, read it,
// write it back safely, and keep CHIRP-compatible .img backups. Everything
// runs in the browser; the server never sees the cable.
// Copyright 2026 sworrl. Part of a port of CHIRP (GPL-3.0-or-later), see
// drivers/*.js for the CHIRP driver authors.
//
//   import { RadioProgrammer } from './radio/index.js';
//   const rp = new RadioProgrammer();
//   await rp.connect();                      // port chooser
//   const id = await rp.identify();          // {family, model, firmware, confidence}
//   const { decoded } = await rp.read(p => bar(p.fraction));
//   decoded.memories[5].name = 'RPT';
//   await rp.write(decoded.memories, decoded.settings, p => bar(p.fraction));
//   download(rp.saveImage());                // CHIRP opens this

'use strict';

import { DRIVERS, driverById, driverForImage } from './drivers/index.js';
import { RadioError, sleep, eqBytes } from './drivers/common.js';
import { SerialIO, SerialError, requestPort, grantedPorts, describePort, serialSupport } from './serial.js';
import { loadImage as splitImage, saveImage as joinImage, commentsFrom } from './image.js';
import { validateMemories, memoryDiff, toChirpCSV, fromChirpCSV, fitMemory } from './model.js';

export { RadioError, SerialError, serialSupport, toChirpCSV, fromChirpCSV, fitMemory, validateMemories };

// pause between clone sessions (CHIRP waits 2 s after a failed ident)
const SESSION_GAP_MS = 1500;

function noRadioReason(attempts) {
  const codes = attempts.map(a => a.code);
  if (codes.every(c => c === 'no-contact')) {
    return 'No radio answered on this port. Push the cable plug fully into the radio (K1 plugs need a firm push), turn the radio on with the volume up, check that this is the right port, then try again.';
  }
  const mis = attempts.find(a => a.code === 'mismatch');
  if (mis) return mis.message;
  return 'Something answered, but not as any supported radio. The radio may be a model this programmer does not support yet, or the cable may not be a programming cable.';
}

export class RadioProgrammer {
  constructor({ log = null } = {}) {
    this.log = log; this.io = null; this.port = null; this.info = null; this.session = null;
    this.image = null; this.decoded = null; this.metadata = {}; this.backup = null; this.family = null; this.model = null;
  }

  // ---------- connection ----------
  /** Pick a port (or reuse one). opts: {port, cablesOnly, reuse}. */
  async connect({ port = null, cablesOnly = false, reuse = false } = {}) {
    if (!port && reuse) port = (await grantedPorts())[0] || null;
    if (!port) port = await requestPort({ cablesOnly });
    await this.disconnect();
    this.port = port;
    this.io = new SerialIO(port);
    this.io.logFn = (m) => this.log?.(m);
    return describePort(port);
  }
  /** Use any object with reopen/read/write/timeout (tests, or another transport). */
  useIO(io) { this.io = io; this.session = null; }
  async disconnect() { this.session = null; if (this.io?.dispose) await this.io.dispose(); this.io = null; }
  needIO() { if (!this.io) throw new RadioError('Connect a cable first.', 'not-connected'); return this.io; }

  // ---------- identify ----------
  /**
   * Work out the radio without asking. Families are tried in DRIVERS order,
   * each at its own baud rate, with read-only handshakes. Leaves the radio
   * in clone mode so read() can carry straight on.
   * Returns {family, model, modelName, firmware, confidence, candidates}.
   */
  async identify({ family = null, model = null, onProgress = null } = {}) {
    const io = this.needIO();
    const drivers = family ? [driverById(family)] : DRIVERS;
    if (drivers.some(d => !d)) throw new RadioError(`Unknown radio family ${family}`, 'unsupported');
    const attempts = [];
    for (const d of drivers) {
      onProgress?.({ msg: `Trying ${d.family}`, cur: attempts.length, max: drivers.length, fraction: attempts.length / drivers.length });
      try {
        const info = await d.identify(io, { model });
        this.session = { driver: d, ...info.session };
        this.info = { ...info, session: undefined };
        this.family = d.id; this.model = info.model;
        this.log?.(`identified ${info.modelName} (${info.confidence})`);
        return this.info;
      } catch (e) {
        if (!(e instanceof RadioError)) throw e;           // serial trouble ends the search
        attempts.push({ family: d.id, code: e.code, message: e.message });
        this.log?.(`${d.id}: ${e.message}`);
      }
    }
    const err = new RadioError(noRadioReason(attempts), attempts.every(a => a.code === 'no-contact') ? 'no-contact' : 'unsupported', { attempts });
    throw err;
  }

  // ---------- read ----------
  /** Download the radio. Returns {image, decoded, info}. */
  async read(onProgress = null, { family = null, model = null } = {}) {
    const io = this.needIO();
    const fam = family || this.family, mdl = model || (fam === this.family ? this.model : null);
    let s = this.session;
    if (!s || (fam && s.driver.id !== fam) || (mdl && s.model !== mdl)) {
      await this.identify({ family: fam, model: mdl, onProgress });
      s = this.session;
    }
    this.session = null;                                  // one clone per handshake
    let res;
    try { res = await s.driver.download(io, onProgress, s); }
    catch (e) {
      if (!(e instanceof RadioError) || !s.at) throw e;
      // the radio may have left clone mode since identify(); one fresh try
      this.log?.(`continuing failed (${e.message}); starting over`);
      await sleep(SESSION_GAP_MS);
      await this.identify({ family: s.driver.id, model: s.model, onProgress });
      const s2 = this.session; this.session = null;
      res = await s2.driver.download(io, onProgress, s2);
    }
    const driver = s.driver;
    this.family = driver.id; this.model = res.model;
    this.image = res.image; this.metadata = {};
    this.decoded = driver.decode(res.image, { model: res.model });
    this.backup = { image: res.image.slice(), at: new Date().toISOString(), family: driver.id, model: res.model };
    return { image: res.image, decoded: this.decoded, info: this.info };
  }

  // ---------- validate / encode ----------
  features() { return this.decoded?.features || null; }

  /** Structured problems per memory: [{number, errors:[{field,message}], warnings}]. */
  validate(memories, features = this.features()) {
    if (!features) throw new RadioError('Read the radio or open an image first.', 'invalid');
    // only what changes is checked: a radio full of odd factory channels can still be edited
    return validateMemories(memories.filter(m => changedFromDecoded(this.decoded, m)), features);
  }

  /** Changes onto an image without touching a radio (for preview or saving). */
  encode(memories, settings, image = this.image) {
    const d = driverById(this.family);
    if (!d || !image) throw new RadioError('Read the radio or open an image first.', 'invalid');
    const problems = this.validate(memories).filter(p => p.errors.length);
    if (problems.length) throw new RadioError(`${problems.length} ${problems.length === 1 ? 'memory has' : 'memories have'} problems; nothing was written.`, 'invalid', { memories: problems });
    return d.encode(image, memories, settings, { model: this.model });
  }

  // ---------- write ----------
  /**
   * Safe write: read the radio fresh (that read is the backup), apply only
   * the changes onto it, upload, then read back and compare. Throws on any
   * failure with the backup still in this.backup.
   * Returns {changed, backup, image, verified, decoded}.
   */
  async write(memories, settings = null, onProgress = null, { verify = true } = {}) {
    const io = this.needIO();
    const fam = this.family, mdl = this.model;
    const step = (name, base, span) => (p) => onProgress?.({ ...p, step: name, fraction: base + span * (p.fraction || 0) });
    const before = await this.read(step('backup', 0, 0.3), { family: fam, model: mdl });
    if (mdl && before.decoded.model !== mdl) throw new RadioError(`The radio on the cable is a ${before.decoded.modelName}, not the radio these changes are for.`, 'mismatch');
    const backup = this.backup;
    const encoded = this.encode(memories, settings, backup.image);
    if (eqBytes(encoded, backup.image)) return { changed: false, backup, image: backup.image, verified: true, decoded: this.decoded };
    await sleep(SESSION_GAP_MS);
    const d = driverById(this.family);
    try { await d.upload(io, encoded, step('write', 0.3, 0.4), { model: this.model }); }
    catch (e) { e.backup = backup; throw e; }
    this.image = encoded;
    this.decoded = d.decode(encoded, { model: this.model });
    if (!verify) return { changed: true, backup, image: encoded, verified: false, decoded: this.decoded };
    await sleep(SESSION_GAP_MS);
    const want = this.decoded;
    const after = await this.read(step('verify', 0.7, 0.3), { family: fam, model: mdl });
    this.backup = backup;                                  // keep the pre-write backup, not the verify read
    const bad = [];
    for (const m of want.memories) {
      const got = after.decoded.memories.find(x => x.number === m.number);
      if (!got || (m.error ? !got.error : memoryDiff(m, got).length)) bad.push(m.number);
    }
    const badSettings = Object.keys(want.settings).filter(k => want.settings[k] !== after.decoded.settings[k]);
    if (bad.length || badSettings.length) {
      const e = new RadioError(`Verify failed: ${bad.length} memories and ${badSettings.length} settings read back different from what was written. Your backup is kept; you can write it back.`, 'verify', { memories: bad, settings: badSettings });
      e.backup = backup; throw e;
    }
    return { changed: true, backup, image: after.image, verified: true, decoded: after.decoded };
  }

  /** Put the backup (or any image for this radio) back on the radio as-is. */
  async restore(image = this.backup?.image, onProgress = null) {
    const io = this.needIO();
    if (!image) throw new RadioError('There is no backup to restore.', 'invalid');
    const d = driverById(this.family);
    await d.upload(io, image, onProgress, { model: this.model });
  }

  // ---------- files ----------
  /** CHIRP .img (raw image + CHIRP metadata). Comments go where CHIRP keeps them. */
  saveImage(image = this.image, { family = this.family, model = this.model, comments = null } = {}) {
    const d = driverById(family);
    const m = d?.models.find(x => x.id === model);
    if (!image || !m) throw new RadioError('Nothing to save yet.', 'invalid');
    const c = comments || (this.decoded ? Object.fromEntries(this.decoded.memories.filter(x => x.comment).map(x => [x.number, x.comment])) : null);
    return joinImage(image, { rclass: m.rclass, vendor: m.vendor, model: m.model, metadata: this.metadata, comments: c });
  }

  /** Open a .img (CHIRP's or ours). Returns {family, model, decoded}. */
  loadImage(fileBytes, { family = null, model = null } = {}) {
    const { image, metadata } = splitImage(fileBytes);
    const hit = family ? { driver: driverById(family), model } : driverForImage(image, metadata);
    if (!hit?.driver) {
      const what = metadata.vendor ? `${metadata.vendor} ${metadata.model}` : 'this file';
      throw new RadioError(`Cannot open ${what}: not a radio this programmer supports.`, 'unsupported');
    }
    const decoded = hit.driver.decode(image, { model: hit.model || model });
    const comments = commentsFrom(metadata);
    for (const m of decoded.memories) if (comments[m.number]) m.comment = comments[m.number];
    Object.assign(this, { image, metadata, decoded, family: hit.driver.id, model: decoded.model, session: null });
    return { family: hit.driver.id, model: decoded.model, decoded };
  }

  /** Supported radios, for a model picker. */
  static radios() { return DRIVERS.map(d => ({ family: d.id, name: d.family, models: d.models })); }
}

function changedFromDecoded(decoded, m) {
  const cur = decoded?.memories.find(x => x.number === m.number);
  if (!cur) return true;
  if (cur.empty && m.empty) return false;
  if (memoryDiff(cur, m).length) return true;
  return !!m.extra && Object.keys(m.extra).some(k => m.extra[k] !== cur.extra?.[k]);
}

// a ready instance for simple pages
export const radio = new RadioProgrammer();
export default radio;
