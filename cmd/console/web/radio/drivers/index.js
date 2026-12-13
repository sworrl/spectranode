// SPDX-License-Identifier: GPL-3.0-or-later
// Driver registry, in the order identify() probes them. Copyright 2026 sworrl.
// Part of a port of CHIRP (GPL-3.0-or-later); see each driver for credits.

'use strict';

import uv5r from './uv5r.js';
import uv5x3 from './uv5x3.js';
import uv17pro from './uv17pro.js';
import uv17 from './uv17.js';

// Probe order: the 9600-baud families first (UV-5R is the most common radio
// and its ident is a read-only handshake), then the 115200 and 57600 ones.
export const DRIVERS = [uv5r, uv5x3, uv17pro, uv17];

export const driverById = (id) => DRIVERS.find(d => d.id === id) || null;

/** Find {driver, model} for an image: CHIRP metadata first, then content. */
export function driverForImage(image, metadata = {}) {
  if (metadata.vendor && metadata.model) {
    for (const d of DRIVERS) {
      const m = d.models.find(x => (x.vendor === metadata.vendor && x.model === metadata.model) ||
        (x.aliases || []).includes(`${metadata.vendor} ${metadata.model}`));
      if (m) return { driver: d, model: m.id, by: 'metadata' };
    }
    return null;
  }
  for (const d of DRIVERS) {
    const id = d.matchImage(image);
    if (id) return { driver: d, model: id, by: 'content' };
  }
  return null;
}
