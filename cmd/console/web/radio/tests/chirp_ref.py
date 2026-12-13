# SPDX-License-Identifier: GPL-3.0-or-later
# Reference side of the radio tests: drives real CHIRP (a checkout on
# sys.path) headless and prints JSON the node tests compare against.
# Test tooling only, never shipped to the browser.
# Copyright 2026 sworrl.
#
#   chirp_ref.py dump   <img> <module> <class>
#   chirp_ref.py apply  <img> <module> <class> <edits.json> <out.img>
#   chirp_ref.py csvout <img> <module> <class>
#   chirp_ref.py csvin  <img> <module> <class> <file.csv> <out.img>
#   chirp_ref.py batch  <jobs.json>        (many of the above in one process)

import base64
import importlib
import io
import json
import logging
import os
import sys
import warnings

warnings.simplefilter('ignore')
logging.disable(logging.CRITICAL)
for p in (os.environ.get('CHIRP_PYLIB', '/w/pylib'), os.environ.get('CHIRP_DIR', '/w/chirp')):
    sys.path.insert(0, p)
import builtins  # noqa: E402
builtins._ = lambda s: s

from chirp import chirp_common, memmap, settings as cs  # noqa: E402
from chirp import directory  # noqa: E402

directory.import_drivers()
MAGIC = chirp_common.CloneModeRadio.MAGIC


def load_radio(path, module, clsname):
    with open(path, 'rb') as f:
        raw = f.read()
    data, meta = chirp_common.CloneModeRadio._strip_metadata(raw)
    mod = importlib.import_module('chirp.drivers.%s' % module)
    cls = getattr(mod, clsname)
    r = cls(memmap.MemoryMapBytes(bytes(data)))
    r._metadata = meta
    return r


def sval(v):
    try:
        x = v.get_value()
    except Exception as e:  # pragma: no cover
        return {'error': str(e)}
    if x is None:
        return {'error': 'uninitialized'}
    if isinstance(v, cs.RadioSettingValueBoolean):
        return bool(x)
    if isinstance(v, cs.RadioSettingValueInteger):
        return int(x)
    if isinstance(v, cs.RadioSettingValueFloat):
        return float(x)
    return str(x)


def walk(group, out):
    for el in group:
        if isinstance(el, cs.RadioSetting):
            if len(el.keys()) == 1:
                out[el.get_name()] = sval(el.value)
            else:
                for k in el.keys():
                    out[el.get_name() + '#' + k] = sval(el[k])
        else:
            walk(el, out)


def mem_json(m):
    d = {
        'number': m.number, 'empty': bool(m.empty), 'freq': m.freq,
        'duplex': m.duplex, 'offset': m.offset, 'name': m.name,
        'mode': m.mode, 'tmode': m.tmode, 'rtone': m.rtone,
        'ctone': m.ctone, 'dtcs': m.dtcs, 'rx_dtcs': m.rx_dtcs,
        'dtcs_polarity': m.dtcs_polarity, 'cross_mode': m.cross_mode,
        'power': None if m.power is None else str(m.power),
        'skip': m.skip, 'tuning_step': m.tuning_step,
        'immutable': list(m.immutable), 'extra': {},
    }
    for e in (m.extra or []):
        d['extra'][e.get_name()] = sval(e.value)
    return d


def dump(r):
    rf = r.get_features()
    lo, hi = rf.memory_bounds
    mems = []
    for n in range(lo, hi + 1):
        try:
            mems.append(mem_json(r.get_memory(n)))
        except Exception as e:
            mems.append({'number': n, 'error': '%s: %s' % (type(e).__name__, e)})
    st = None
    try:
        g = r.get_settings()
        if g is not None:
            st = {}
            walk(g, st)
    except Exception as e:
        st = {'__error__': str(e)}
    return {'model': r.MODEL, 'bounds': [lo, hi], 'memories': mems,
            'settings': st,
            'bands': [list(b) for b in rf.valid_bands],
            'power': [str(p) for p in (rf.valid_power_levels or [])],
            'name_length': rf.valid_name_length,
            'chars': rf.valid_characters}


def find_setting(group, name):
    for el in group:
        if isinstance(el, cs.RadioSetting):
            if el.get_name() == name:
                return el
        else:
            f = find_setting(el, name)
            if f is not None:
                return f
    return None


def build_mem(r, e):
    m = chirp_common.Memory()
    m.number = e['number']
    if e.get('empty'):
        m.empty = True
        return m
    for k in ('freq', 'duplex', 'offset', 'name', 'mode', 'tmode', 'rtone',
              'ctone', 'dtcs', 'rx_dtcs', 'dtcs_polarity', 'cross_mode',
              'skip'):
        if k in e:
            v = e[k]
            if k in ('rtone', 'ctone'):
                v = float(v)  # JSON drops the .0
            setattr(m, k, v)
    if e.get('power') is not None:
        levels = r.get_features().valid_power_levels
        m.power = [p for p in levels if str(p) == e['power']][0]
    if 'extra' in e:
        # borrow the setting value classes from a live memory
        lo, hi = r.get_features().memory_bounds
        tmpl = None
        for n in range(lo, hi + 1):
            t = r.get_memory(n)
            if not t.empty and t.extra:
                tmpl = t
                break
        grp = cs.RadioSettingGroup('Extra', 'extra')
        for s in tmpl.extra:
            if s.get_name() in e['extra']:
                s.value.set_value(e['extra'][s.get_name()])
                grp.append(s)
        m.extra = grp
    return m


def apply(r, edits):
    for e in edits.get('memories', []):
        r.set_memory(build_mem(r, e))
    if edits.get('settings'):
        g = r.get_settings()
        changed = cs.RadioSettingGroup('changed', 'changed')
        for k, v in edits['settings'].items():
            el = find_setting(g, k)
            if el is None:
                raise Exception('no setting %s' % k)
            el.value.set_value(v)
            changed.append(el)
        r.set_settings(changed)


def csv_export(r):
    from chirp.drivers import generic_csv
    from chirp import import_logic
    rf = r.get_features()
    lo, hi = rf.memory_bounds
    mems = [r.get_memory_extra(r.get_memory(n)) for n in range(lo, hi + 1)]
    c = generic_csv.CSVRadio(None, max_memory=hi)
    c.erase_memory(0)
    for m in mems:
        if not m.empty:
            try:
                m = import_logic.import_mem(c, rf, m, mem_cls=chirp_common.Memory)
            except import_logic.ImportError:
                pass
        c.set_memory(m)
    return c.as_string()


def csv_import(r, path):
    from chirp.drivers import generic_csv
    from chirp import import_logic
    c = generic_csv.CSVRadio(None)
    # load() (File > Open) blanks the CSV radio first; load_from() would
    # keep its default memory 0
    c.load(path)
    src = c.get_features()
    res = {'errors': list(c.errors), 'skipped': []}
    for m in c.get_memories():
        if m.empty:
            continue
        try:
            d = import_logic.import_mem(r, src, m)
        except Exception as e:
            # ImportError, or a location this radio does not have
            res['skipped'].append([m.number, str(e)])
            continue
        r.set_memory(d)
    return res


def run(cmd, args):
    if cmd == 'dump':
        return dump(load_radio(*args[:3]))
    if cmd == 'open':
        # open a file the way CHIRP's File > Open does
        rr = directory.get_radio_by_image(args[0])
        c = getattr(rr, '_orig_rclass', rr.__class__)
        return {'module': c.__module__.split('.')[-1], 'rclass': c.__name__,
                'vendor': rr.VENDOR, 'model': rr.MODEL,
                'metadata': rr.metadata, 'dump': dump(rr)}
    r = load_radio(*args[:3])
    if cmd == 'apply':
        with open(args[3]) as f:
            apply(r, json.load(f))
        with open(args[4], 'wb') as f:
            f.write(r.get_mmap().get_byte_compatible().get_packed())
        return dump(r)
    if cmd == 'csvout':
        return {'csv': csv_export(r)}
    if cmd == 'csvin':
        res = csv_import(r, args[3])
        with open(args[4], 'wb') as f:
            f.write(r.get_mmap().get_byte_compatible().get_packed())
        res['dump'] = dump(r)
        return res
    if cmd == 'save':
        # write the image the way CHIRP's File > Save does (with metadata)
        r.save_mmap(args[3])
        with open(args[3], 'rb') as f:
            return {'b64': base64.b64encode(f.read()).decode()}
    raise SystemExit('unknown command %s' % cmd)


def main():
    cmd = sys.argv[1]
    if cmd == 'batch':
        with open(sys.argv[2]) as f:
            jobs = json.load(f)
        out = {}
        for j in jobs:
            try:
                out[j['id']] = run(j['cmd'], j['args'])
            except Exception as e:
                out[j['id']] = {'__error__': '%s: %s' % (type(e).__name__, e)}
        json.dump(out, sys.stdout)
        return
    json.dump(run(cmd, sys.argv[2:]), sys.stdout)


if __name__ == '__main__':
    main()
