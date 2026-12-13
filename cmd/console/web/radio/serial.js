// SPDX-License-Identifier: GPL-3.0-or-later
// Serial: a thin, pyserial-shaped wrapper over Web Serial, so the drivers can
// keep CHIRP's read(n)-with-timeout logic. The programming cable plugs into
// the computer running the browser, never into the SpectraNode server.
// Copyright 2026 sworrl. Part of a port of CHIRP (GPL-3.0-or-later).
//
// Web Serial needs a secure context (https or localhost) and Chrome, Edge or
// Opera on desktop. Chrome on Android only has Web Serial for Bluetooth
// serial, not USB cables.

'use strict';

// The usual programming-cable chips. The chooser can also list every port.
export const CABLE_FILTERS = [
  { usbVendorId: 0x1a86, usbProductId: 0x7523 },   // WCH CH340 / CH341
  { usbVendorId: 0x067b, usbProductId: 0x2303 },   // Prolific PL2303 (most "Baofeng" cables)
  { usbVendorId: 0x10c4, usbProductId: 0xea60 },   // Silicon Labs CP210x
  { usbVendorId: 0x0403, usbProductId: 0x6001 },   // FTDI FT232R
];
const CHIP_NAMES = new Map([['1a86:7523', 'CH340'], ['067b:2303', 'PL2303'], ['10c4:ea60', 'CP210x'], ['0403:6001', 'FTDI FT232']]);

export class SerialError extends Error {
  constructor(message, code = 'serial') { super(message); this.name = 'SerialError'; this.code = code; }
}

/** Can this browser talk to a USB serial cable? {ok, reason}. */
export function serialSupport() {
  const g = globalThis;
  if (!g.isSecureContext) return { ok: false, reason: 'The radio programmer needs a secure page (https). Open the console over https and try again.' };
  if (!g.navigator?.serial) {
    const android = /Android/i.test(g.navigator?.userAgent || '');
    return { ok: false, reason: android
      ? 'This browser cannot reach USB serial cables. Chrome on Android only supports Bluetooth serial. Use Chrome or Edge on a computer.'
      : 'Web Serial is not available in this browser. Use Chrome, Edge or Opera on a computer.' };
  }
  return { ok: true, reason: null };
}

function need() {
  const s = serialSupport();
  if (!s.ok) throw new SerialError(s.reason, 'unavailable');
  return globalThis.navigator.serial;
}

/** Ask the user for a port. cablesOnly limits the chooser to the chips above. */
export async function requestPort({ cablesOnly = false } = {}) {
  const serial = need();
  try { return await serial.requestPort(cablesOnly ? { filters: CABLE_FILTERS } : {}); }
  catch (e) {
    if (e?.name === 'NotFoundError') throw new SerialError('No port was chosen.', 'cancelled');
    if (e?.name === 'SecurityError') throw new SerialError('The browser blocked access to serial ports on this page.', 'blocked');
    throw new SerialError(`Could not open the port chooser: ${e?.message || e}`, 'serial');
  }
}

/** Ports this site was allowed before (no prompt). */
export async function grantedPorts() { return need().getPorts(); }

export function describePort(port) {
  const i = port?.getInfo?.() || {};
  if (i.usbVendorId == null) return { label: 'Serial port', vendorId: null, productId: null, chip: null };
  const key = `${i.usbVendorId.toString(16).padStart(4, '0')}:${i.usbProductId.toString(16).padStart(4, '0')}`;
  const chip = CHIP_NAMES.get(key) || null;
  return { label: chip ? `${chip} USB serial (${key})` : `USB serial (${key})`, vendorId: i.usbVendorId, productId: i.usbProductId, chip };
}

const PARITY = { none: 'none', N: 'none', even: 'even', E: 'even', odd: 'odd', O: 'odd' };

/**
 * pyserial-style port: timeout is in ms and applies to each read(); read(n)
 * returns up to n bytes, fewer if the timeout passes (never throws for that).
 */
export class SerialIO {
  constructor(port) {
    this.port = port; this.timeout = 1000; this.opts = null; this.buf = []; this.waiter = null;
    this.reader = null; this.loop = null; this.lost = null; this.logFn = null;
    this.onDisconnect = (ev) => { if (ev.target === this.port || ev.port === this.port) this.lost = new SerialError('The cable was unplugged.', 'unplugged'); this.wake(); };
    globalThis.navigator?.serial?.addEventListener?.('disconnect', this.onDisconnect);
  }
  log(msg) { this.logFn?.(msg); }
  get isOpen() { return !!this.opts; }

  async open({ baudRate, dataBits = 8, stopBits = 1, parity = 'none' }) {
    if (this.opts) await this.close();
    this.lost = null;
    try { await this.port.open({ baudRate, dataBits, stopBits, parity: PARITY[parity] || 'none', flowControl: 'none', bufferSize: 8192 }); }
    catch (e) {
      if (e?.name === 'InvalidStateError') throw new SerialError('The port is already open, maybe in another tab or program. Close it there and try again.', 'busy');
      if (e?.name === 'NetworkError') throw new SerialError('The port could not be opened. Unplug the cable, plug it back in and try again.', 'open-failed');
      throw new SerialError(`Could not open the port: ${e?.message || e}`, 'open-failed');
    }
    this.opts = { baudRate, dataBits, stopBits, parity };
    // CHIRP opens with DTR and RTS asserted; some cables power their level shifter from them
    try { await this.port.setSignals({ dataTerminalReady: true, requestToSend: true }); } catch { /* not every adapter has them */ }
    this.buf = [];
    this.loop = this.pump();
    this.log(`open ${baudRate} ${dataBits}${(this.opts.parity[0] || 'n').toUpperCase()}${stopBits}`);
  }

  /** Open with these settings unless already open with them; then drop stale input. */
  async reopen(opts) {
    const o = this.opts;
    if (!o || o.baudRate !== opts.baudRate || o.parity !== (opts.parity || 'none') || o.dataBits !== (opts.dataBits || 8) || o.stopBits !== (opts.stopBits || 1)) await this.open(opts);
    this.buf = [];
  }

  async pump() {
    while (this.port.readable && this.opts) {
      this.reader = this.port.readable.getReader();
      try {
        for (;;) {
          const { value, done } = await this.reader.read();
          if (done) break;
          if (value?.length) { for (const b of value) this.buf.push(b); this.wake(); }
        }
      } catch (e) {
        // framing/parity/overrun errors end one read stream; keep going unless closed
        if (!this.opts) break;
        this.log(`read error: ${e?.name || e}`);
        if (e?.name === 'NetworkError') { this.lost = new SerialError('The cable was unplugged.', 'unplugged'); this.wake(); break; }
      } finally { try { this.reader.releaseLock(); } catch { /* closing */ } this.reader = null; }
    }
  }
  wake() { const w = this.waiter; this.waiter = null; w?.(); }

  async write(bytes) {
    if (this.lost) throw this.lost;
    if (!this.opts || !this.port.writable) throw new SerialError('The port is not open.', 'closed');
    const w = this.port.writable.getWriter();
    try { await w.write(bytes instanceof Uint8Array ? bytes : Uint8Array.from(bytes)); }
    catch (e) { throw new SerialError(`Writing to the cable failed: ${e?.message || e}`, 'io'); }
    finally { w.releaseLock(); }
  }

  async read(n, timeoutMs = this.timeout) {
    const deadline = Date.now() + timeoutMs;
    while (this.buf.length < n) {
      if (this.lost) throw this.lost;
      const left = deadline - Date.now();
      if (left <= 0) break;
      await new Promise(r => { this.waiter = r; setTimeout(r, left); });
    }
    return Uint8Array.from(this.buf.splice(0, n));
  }

  async close() {
    const wasOpen = !!this.opts;
    this.opts = null;
    try { await this.reader?.cancel(); } catch { /* already gone */ }
    try { await this.loop; } catch { /* ended */ }
    if (wasOpen) { try { await this.port.close(); } catch { /* unplugged */ } }
    this.buf = [];
  }

  async dispose() {
    await this.close();
    globalThis.navigator?.serial?.removeEventListener?.('disconnect', this.onDisconnect);
  }
}
