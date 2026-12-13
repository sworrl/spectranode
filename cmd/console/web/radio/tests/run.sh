#!/bin/sh
# SPDX-License-Identifier: GPL-3.0-or-later
# Run the radio port's checks in throwaway containers. Copyright 2026 sworrl.
#
#   run.sh <scratch_dir> [family...]
#
# <scratch_dir> must hold: radio/ (this folder's parent), chirp/ (a CHIRP
# checkout, https://github.com/kk7ds/chirp) and pylib/ (CHIRP's pip deps:
#   docker run --rm -v $D:/w python:3.13-slim pip install --target /w/pylib \
#     pyserial requests yattag suds lark).
# Unit and protocol tests run with node:test; the CHIRP cross-check decodes
# every CHIRP test image with both, applies the same edits with both and
# compares bytes.
set -e
D=$(cd "$1" && pwd); shift
NODE="docker run --rm -v $D:/w -w /w/radio/tests node:22-alpine"
PY="docker run --rm -v $D:/w -v $D/work:/work -w /w python:3.13-slim"
rm -rf "$D/work"; mkdir -p "$D/work"
$NODE node --test
$NODE node verify.mjs prepare /w/chirp /w/work "$@"
$PY sh -c 'python3 /w/radio/tests/chirp_ref.py batch /work/jobs.json > /work/ref.json'
$NODE node verify.mjs check /w/work
# CHIRP's own drivers vs the JS drivers, byte for byte, against the same fake radios
rm -rf "$D/wire"; mkdir -p "$D/wire"
docker run --rm -d --name radio-wire-node --network host -v $D:/w -w /w/radio/tests node:22-alpine \
  sh -c 'node wire_compare.mjs serve /w/chirp /w/wire > /w/wire/node.log 2>&1'
while [ ! -f "$D/wire/wire_cases.json" ]; do sleep 1; done
docker run --rm --network host -v $D:/w -w /w python:3.13-slim python3 /w/radio/tests/chirp_wire.py /w/wire/wire_cases.json
while docker ps -q -f name=radio-wire-node | grep -q .; do sleep 1; done
cat "$D/wire/node.log"
grep -q '^[0-9]*/[0-9]* byte-identical' "$D/wire/node.log" && ! grep -q '^DIFF' "$D/wire/node.log"
