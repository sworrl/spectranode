# Helpers shared by build.sh and the test scripts. Sourced, not run.
# Everything here runs inside the privileged sn-pi-builder container.

say() { printf '\033[1m==> %s\033[0m\n' "$*"; }
die() { printf 'error: %s\n' "$*" >&2; exit 1; }

# part_geom IMG N  ->  "OFFSET_BYTES SIZE_BYTES" of partition N (1-based)
part_geom() {
  sfdisk -J "$1" | python3 -c '
import json, sys
p = json.load(sys.stdin)["partitiontable"]["partitions"][int(sys.argv[1]) - 1]
print(p["start"] * 512, p["size"] * 512)' "$2"
}

# The container does not run udev, so partition nodes (loopNp1) never show
# up. Map each partition with its own offset loop device instead.
LOOPS=()
mount_image() { # IMG MNT
  local img=$1 mnt=$2 off size dev
  mkdir -p "$mnt"
  read -r off size < <(part_geom "$img" 2)
  dev=$(losetup -f --show -o "$off" --sizelimit "$size" "$img")
  LOOPS+=("$dev")
  mount "$dev" "$mnt"
  read -r off size < <(part_geom "$img" 1)
  dev=$(losetup -f --show -o "$off" --sizelimit "$size" "$img")
  LOOPS+=("$dev")
  mkdir -p "$mnt/boot/firmware"
  mount "$dev" "$mnt/boot/firmware"
}

bind_chroot() { # MNT
  local m=$1
  mount -t proc proc "$m/proc"
  mount -t sysfs sysfs "$m/sys"
  mount --bind /dev "$m/dev"
  mount --bind /dev/pts "$m/dev/pts"
  mount -t tmpfs tmpfs "$m/run"
  mount -t tmpfs tmpfs "$m/tmp"
  # resolv.conf in the image is a NetworkManager file; give apt a real one.
  if [[ -e $m/etc/resolv.conf || -L $m/etc/resolv.conf ]]; then
    cp -a "$m/etc/resolv.conf" "$m/etc/resolv.conf.sn-build" 2>/dev/null || true
  fi
  rm -f "$m/etc/resolv.conf"
  cp /etc/resolv.conf "$m/etc/resolv.conf"
  # Keep daemons from starting inside the chroot.
  printf '#!/bin/sh\nexit 101\n' > "$m/usr/sbin/policy-rc.d"
  chmod 0755 "$m/usr/sbin/policy-rc.d"
  # Pi OS preloads an ARMv6/v7 optimized memcpy that qemu-user does not like.
  if [[ -f $m/etc/ld.so.preload ]]; then mv "$m/etc/ld.so.preload" "$m/etc/ld.so.preload.sn-build"; fi
}

unbind_chroot() { # MNT
  local m=$1
  rm -f "$m/usr/sbin/policy-rc.d"
  rm -f "$m/etc/resolv.conf"
  if [[ -e $m/etc/resolv.conf.sn-build || -L $m/etc/resolv.conf.sn-build ]]; then
    mv "$m/etc/resolv.conf.sn-build" "$m/etc/resolv.conf"
  fi
  if [[ -f $m/etc/ld.so.preload.sn-build ]]; then mv "$m/etc/ld.so.preload.sn-build" "$m/etc/ld.so.preload"; fi
  for d in tmp run dev/pts dev sys proc; do umount -l "$m/$d" 2>/dev/null || true; done
}

umount_image() { # MNT
  local m=$1
  sync
  umount "$m/boot/firmware" 2>/dev/null || umount -l "$m/boot/firmware" || true
  umount "$m" 2>/dev/null || umount -l "$m" || true
  for d in "${LOOPS[@]}"; do losetup -d "$d" 2>/dev/null || true; done
  LOOPS=()
}

# ARM ELF binfmt entry for qemu-user (magic/mask from qemu's
# scripts/qemu-binfmt-conf.sh). Flag F opens the interpreter now, so it
# works inside the chroot without copying qemu into the image.
BINFMT_NAME=sn-qemu-arm
binfmt_on() {
  [[ -d /proc/sys/fs/binfmt_misc ]] || die "no binfmt_misc"
  mountpoint -q /proc/sys/fs/binfmt_misc || mount -t binfmt_misc binfmt_misc /proc/sys/fs/binfmt_misc
  if [[ -e /proc/sys/fs/binfmt_misc/$BINFMT_NAME ]]; then return; fi
  local q
  q=$(command -v qemu-arm-static || command -v qemu-arm) || die "qemu-arm not installed"
  printf ':%s:M::\x7fELF\x01\x01\x01\x00\x00\x00\x00\x00\x00\x00\x00\x00\x02\x00\x28\x00:\xff\xff\xff\xff\xff\xff\xff\x00\xff\xff\xff\xff\xff\xff\xff\xff\xfe\xff\xff\xff:%s:F\n' \
    "$BINFMT_NAME" "$q" > /proc/sys/fs/binfmt_misc/register
}
binfmt_off() {
  [[ -e /proc/sys/fs/binfmt_misc/$BINFMT_NAME ]] && echo -1 > "/proc/sys/fs/binfmt_misc/$BINFMT_NAME" || true
}
