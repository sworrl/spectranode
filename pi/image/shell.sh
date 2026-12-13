#!/usr/bin/env bash
# Mount an image and run a command in its chroot (or print a shell hint).
#   shell.sh IMG [command...]      inside the builder container
set -euo pipefail
. "$(dirname "$0")/lib.sh"
img=$1; shift
mnt=/mnt/sn-root
trap 'unbind_chroot $mnt; umount_image $mnt; binfmt_off' EXIT
mount_image "$img" "$mnt"
binfmt_on
bind_chroot "$mnt"
if [[ $# -gt 0 ]]; then chroot "$mnt" /bin/bash -c "$*"; else chroot "$mnt" /bin/bash -il; fi
