#!/usr/bin/env bash
# SpectraNode Pi image builder. Runs inside the sn-pi-builder container
# (see Dockerfile and make-images.sh); never on the Mac.
#
#   build.sh prepare        download Pi OS Lite (armhf, Bookworm), check SHA256, unpack, grow
#   build.sh stage min      install the toolkit (min flavor) into the image
#   build.sh stage full     add the full flavor on top of min
#   build.sh export         xz the image to stdout (logs go to stderr)
#   build.sh manifest       package list + versions to stdout
#   build.sh clean          delete the work image
#
# Work files live in $WORK (default /work/work, i.e. /var/tmp/sn-pi/work on
# the VM). The source tree is mounted read-only at /src.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
. "$here/lib.sh"

SRC=${SRC:-/src}
WORK=${WORK:-/work/work}
BASE=${BASE:-/work/base}
IMG=$WORK/sn.img
MNT=/mnt/sn-root

# Pinned base: Raspberry Pi OS Lite, 32-bit (armhf, runs on ARMv6 Zero/Zero W
# and the 3B+), Bookworm ("oldstable" since Trixie became stable).
REL=2026-10-06
NAME=$REL-raspios-bookworm-armhf-lite.img.xz
URL=https://downloads.raspberrypi.com/raspios_oldstable_lite_armhf/images/raspios_oldstable_lite_armhf-$REL/$NAME
SHA256=6332f7a232acd7d05f9499273e9a28783bbf1d23e3b1053784167793159044dd

GROW_MIN=640M    # free room added for the min flavor's packages
GROW_FULL=640M   # and again for full

cleanup() {
  unbind_chroot "$MNT" 2>/dev/null || true
  umount -l "$MNT/tmp/sn-src" 2>/dev/null || true
  umount_image "$MNT" 2>/dev/null || true
  binfmt_off
}

grow() { # BYTES-SPEC
  say "Growing image by $1"
  truncate -s "+$1" "$IMG"
  parted -s "$IMG" resizepart 2 100%
  local off size dev
  read -r off size < <(part_geom "$IMG" 2)
  dev=$(losetup -f --show -o "$off" --sizelimit "$size" "$IMG")
  e2fsck -fy "$dev" >&2 || [[ $? -le 1 ]]
  resize2fs "$dev" >&2
  losetup -d "$dev"
}

cmd_prepare() {
  mkdir -p "$WORK" "$BASE"
  if [[ ! -f $BASE/$NAME ]]; then
    say "Downloading $NAME"
    curl -fSL --retry 3 -o "$BASE/$NAME.part" "$URL"
    mv "$BASE/$NAME.part" "$BASE/$NAME"
  fi
  say "Checking SHA256 against the official .sha256 and the pinned value"
  curl -fsSL "$URL.sha256" -o "$BASE/$NAME.sha256"
  (cd "$BASE" && sha256sum -c "$NAME.sha256")
  echo "$SHA256  $BASE/$NAME" | sha256sum -c -
  say "Unpacking (sparse)"
  xz -dc "$BASE/$NAME" | dd of="$IMG" conv=sparse bs=4M status=none
  rm -f "$BASE/$NAME"   # the VM disk is tight; prepare downloads it again if needed
  grow "$GROW_MIN"
  du -h "$IMG" >&2
}

cmd_stage() {
  local flavor=$1
  [[ $flavor =~ ^(min|full)$ ]] || die "stage min|full"
  [[ -f $IMG ]] || die "no $IMG; run prepare first"
  [[ $flavor == full ]] && grow "$GROW_FULL"
  trap cleanup EXIT
  mount_image "$IMG" "$MNT"
  binfmt_on
  bind_chroot "$MNT"
  mkdir -p "$MNT/tmp/sn-src"
  mount --bind -o ro "$SRC" "$MNT/tmp/sn-src"
  say "Installing the $flavor flavor (qemu-arm chroot)"
  chroot "$MNT" /bin/bash -euc "
    echo 'man-db man-db/auto-update boolean false' | debconf-set-selections
    rm -f /var/lib/man-db/auto-update
    bash /tmp/sn-src/deploy/pi/install.sh --flavor $flavor --image
    python3 -c 'import sys; sys.path.insert(0, \"/opt/spectranode/pi/toolkit\"); import sntoolkit.main, sntoolkit.apply; print(\"toolkit imports ok\")'
    spectranode-config --check --config /boot/firmware/spectranode.toml
    rm -rf /var/lib/apt/lists/* /var/cache/apt/*.bin
  "
  # Image-wide bits the installer does not do on a live system.
  echo "spectranode-pi $flavor $(date -u +%Y-%m-%dT%H:%MZ) from $NAME" > "$MNT/etc/spectranode/image-release"
  umount "$MNT/tmp/sn-src"
  unbind_chroot "$MNT"
  say "Trimming freed blocks (smaller image, smaller .xz)"
  fstrim -v "$MNT" >&2 || true
  fstrim -v "$MNT/boot/firmware" >&2 || true
  df -h "$MNT" "$MNT/boot/firmware" >&2
  cleanup
  trap - EXIT
  du -h "$IMG" >&2
}

cmd_export() {
  [[ -f $IMG ]] || die "no $IMG"
  say "Compressing (xz -T2 -8)" >&2
  xz -T2 -8 -c "$IMG"
}

cmd_manifest() {
  trap cleanup EXIT
  mount_image "$IMG" "$MNT" >&2
  awk '/^Package:/{p=$2} /^Status:/{ok=($4=="installed")} /^Version:/{if(ok) print p, $2}' "$MNT/var/lib/dpkg/status"
  cat "$MNT/etc/spectranode/image-release"
}

cmd_clean() { rm -f "$IMG"; }

case ${1:-} in
  prepare) cmd_prepare ;;
  stage) cmd_stage "${2:-}" ;;
  export) cmd_export ;;
  manifest) cmd_manifest ;;
  clean) cmd_clean ;;
  *) sed -n '2,13p' "$0"; exit 2 ;;
esac
