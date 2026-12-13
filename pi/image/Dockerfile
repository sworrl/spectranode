# Image builder for the SpectraNode Pi images. Runs privileged (loop mounts,
# binfmt registration). Nothing here runs on the Mac.
#
#   docker build -t sn-pi-builder pi/image
#   docker run --rm --privileged -v /var/tmp/sn-pi:/work -v $PWD:/src:ro sn-pi-builder /src/pi/image/build.sh
# Only the ARM qemu binaries are kept: the full qemu-user set is ~500 MB and
# the VM disk is shared with the station.
FROM debian:trixie-slim
RUN apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
      qemu-user-static qemu-system-arm qemu-utils \
      parted fdisk e2fsprogs dosfstools xz-utils rsync curl ca-certificates \
      python3 file kmod expect device-tree-compiler \
    && rm -rf /var/lib/apt/lists/* /usr/share/doc /usr/share/man \
    && find /usr/bin -name 'qemu-*' ! -name 'qemu-arm' ! -name 'qemu-arm-static' \
         ! -name 'qemu-system-arm' ! -name 'qemu-img' -delete
WORKDIR /work
