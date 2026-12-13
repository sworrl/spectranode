# SPDX-License-Identifier: GPL-3.0-or-later
# TEST TOOLING ONLY: runs CHIRP's own drivers (sync_in / sync_out) against
# the fake radios that wire_compare.mjs serves over TCP, through pyserial's
# socket:// transport. Copyright 2026 sworrl.
#   python3 chirp_wire.py <work>/wire_cases.json

import importlib
import json
import logging
import os
import sys
import time
import warnings

warnings.simplefilter('ignore')
logging.disable(logging.CRITICAL)
for p in (os.environ.get('CHIRP_PYLIB', '/w/pylib'), os.environ.get('CHIRP_DIR', '/w/chirp')):
    sys.path.insert(0, p)
import builtins  # noqa: E402
builtins._ = lambda s: s
import serial  # noqa: E402
from chirp import memmap  # noqa: E402


class Pipe:
    """pyserial over TCP plus the .log() CHIRP's SerialTrace adds."""
    def __init__(self, url):
        self.s = serial.serial_for_url(url, baudrate=9600, timeout=1)

    def __getattr__(self, k):
        return getattr(self.s, k)

    def __setattr__(self, k, v):
        if k == 's':
            object.__setattr__(self, k, v)
        else:
            setattr(self.s, k, v)

    def log(self, msg):
        pass


def run(job):
    mod = importlib.import_module('chirp.drivers.%s' % job['module'])
    cls = getattr(mod, job['rclass'])
    for _ in range(50):
        try:
            pipe = Pipe('socket://127.0.0.1:%i' % job['port'])
            break
        except Exception:
            time.sleep(0.2)
    res = {}
    try:
        r = cls(pipe)
        r.status_fn = lambda s: None
        if job['op'] == 'download':
            r.sync_in()
            with open(job['out'], 'wb') as f:
                f.write(r.get_mmap().get_byte_compatible().get_packed())
        else:
            with open(job['image'], 'rb') as f:
                r._mmap = memmap.MemoryMapBytes(f.read())
            r.process_mmap()
            r.sync_out()
    except Exception as e:
        res['error'] = '%s: %s' % (type(e).__name__, e)
    finally:
        time.sleep(0.3)
        pipe.s.close()
    with open(job['out'] + '.json', 'w') as f:
        json.dump(res, f)
    print(job['id'], res.get('error', 'ok'))


if __name__ == '__main__':
    with open(sys.argv[1]) as f:
        jobs = json.load(f)
    for j in jobs:
        run(j)
