#!/usr/bin/env bash
# Build both SpectraNode Pi images on a Linux box with Docker (the hub VM).
#
#   pi/image/make-images.sh [WORKDIR]       default /var/tmp/sn-pi
#
# Output: WORKDIR/out/spectranode-pi-{min,full}-<date>.img.xz (+ .sha256,
# .packages.txt). Needs about 4 GB free in WORKDIR while it runs (the
# unpacked image plus the two outputs); the work image is deleted at the end.
# Set TESTS=0 to skip the chroot and qemu boot tests.
set -euo pipefail
SRC=$(cd "$(dirname "$0")/../.." && pwd)
W=${1:-/var/tmp/sn-pi}
TESTS=${TESTS:-1}
D=$(date +%Y%m%d)
mkdir -p "$W/out" "$W/work" "$W/base"
docker build -q -t sn-pi-builder "$SRC/pi/image" >/dev/null
b() { docker run --rm --privileged -v "$W:/work" -v "$SRC:/src:ro" sn-pi-builder "$@"; }
free() { df -h "$W" | tail -1; }

free
b /src/pi/image/build.sh prepare
for f in min full; do
  b /src/pi/image/build.sh stage $f
  if [[ $TESTS == 1 ]]; then
    b /src/pi/image/test-chroot.sh /work/work/sn.img
    b /src/pi/image/test-boot.sh /work/work/sn.img
  fi
  out=$W/out/spectranode-pi-$f-$D.img.xz
  b /src/pi/image/build.sh export > "$out"
  b /src/pi/image/build.sh manifest > "${out%.img.xz}.packages.txt"
  (cd "$W/out" && sha256sum "$(basename "$out")" > "$(basename "$out").sha256")
  free
done
b /src/pi/image/build.sh clean
ls -l "$W/out"
