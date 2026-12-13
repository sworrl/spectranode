#!/usr/bin/env bash
# SpectraNode on a Raspberry Pi: install onto Raspberry Pi OS Lite 64-bit
# (Bookworm, arm64). The image builder (pi/image/build.sh) runs this same
# script inside the image.
#
#   sudo pi/install.sh
#
# Installs: the sensor toolkit, spectranode-config (applies the boot
# partition's spectranode.toml), spectranode-features (picks the board
# profile, runs the standard Docker stack, governor), Docker CE, the stack's
# compose files and source in /opt/spectranode, avahi service records,
# and the controller tools (rpiboot, NFS) for USB-booting Zero 2 Ws.
#
# 64-bit only: Docker CE does not support the ARMv6 Pi Zero / Zero W / Pi 1.
#
# Then edit /boot/firmware/spectranode.toml and reboot (or run
# sudo spectranode-config). Re-running is safe.
# Image build only: --image (no apply, no service starts).
set -euo pipefail

IMAGE=0
while [[ $# -gt 0 ]]; do
  case $1 in
    --image) IMAGE=1; shift ;;
    -h|--help) sed -n '2,19p' "$0"; exit 0 ;;
    *) echo "unknown option $1" >&2; exit 2 ;;
  esac
done
[[ $EUID -eq 0 ]] || { echo "run with sudo" >&2; exit 1; }
arch=$(dpkg --print-architecture)
[[ $arch == arm64 ]] || { echo "this needs 64-bit Raspberry Pi OS (arm64); this system is $arch" >&2; exit 1; }

SRC=$(cd "$(dirname "$0")/.." && pwd)
STACK=/opt/spectranode
DEST=$STACK/pi
BOOT=/boot/firmware; [[ -d $BOOT ]] || BOOT=/boot
say() { printf '\033[1m==> %s\033[0m\n' "$*"; }
export DEBIAN_FRONTEND=noninteractive

PKGS=(python3-paho-mqtt python3-smbus2 python3-pil fonts-dejavu-core i2c-tools openssl rpicam-apps-lite
      avahi-daemon libnss-mdns
      rpiboot nfs-kernel-server dnsmasq-base rsync nftables e2fsprogs
      rtl-sdr uhubctl esptool mosquitto-clients picocom tmux iperf3 socat
      python3-luma.oled python3-gpiozero python3-rpi-lgpio python3-serial python3-venv
      ca-certificates curl gnupg)

say "Packages"
missing=()
for p in "${PKGS[@]}"; do dpkg-query -W -f='${Status}' "$p" 2>/dev/null | grep -q '^install ok installed' || missing+=("$p"); done
if ((${#missing[@]})); then
  apt-get update -qq
  apt-get install -y --no-install-recommends "${missing[@]}"
fi

say "Docker CE (download.docker.com, Debian bookworm arm64)"
if ! dpkg-query -W -f='${Status}' docker-ce 2>/dev/null | grep -q 'install ok installed'; then
  install -d -m 0755 /etc/apt/keyrings
  curl -fsSL https://download.docker.com/linux/debian/gpg -o /etc/apt/keyrings/docker.asc
  chmod a+r /etc/apt/keyrings/docker.asc
  echo "deb [arch=arm64 signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/debian bookworm stable" \
    > /etc/apt/sources.list.d/docker.list
  apt-get update -qq
  apt-get install -y --no-install-recommends docker-ce docker-ce-cli containerd.io docker-compose-plugin docker-buildx-plugin
fi
install -d /etc/docker
if [[ ! -f /etc/docker/daemon.json ]]; then
  # Small logs: SD cards wear out.
  echo '{"log-driver":"json-file","log-opts":{"max-size":"10m","max-file":"3"}}' > /etc/docker/daemon.json
fi

say "Stack -> $STACK"
install -d "$STACK" /etc/spectranode /var/lib/spectranode
# The stack's compose files and source (the compose files build from it).
# Not the ESP32 firmware tree or git history.
tar -C "$SRC" --exclude=.git --exclude=firmware --exclude='pi/tests' --exclude='pi/image' \
    --exclude=__pycache__ --exclude='*.pyc' --exclude=node_modules -cf - . | tar -C "$STACK" -xf -
chmod 0755 "$DEST"/bin/* "$DEST/controller/sn-zero" "$DEST/link/sn-link" "$DEST/install.sh"
for b in spectranode-toolkit spectranode-config spectranode-features sn-pointer; do ln -sf "$DEST/bin/$b" /usr/local/bin/$b; done
ln -sf "$DEST/controller/sn-zero" /usr/local/bin/sn-zero
ln -sf "$DEST/link/sn-link" /usr/local/bin/sn-link
install -d "$DEST/pointer"
install -m 0755 "$SRC/pointer/spectranode_pointer.py" "$DEST/pointer/spectranode_pointer.py"
python3 -m compileall -q "$DEST/toolkit" || true

say "Services"
for u in spectranode-config spectranode-toolkit spectranode-features spectranode-link spectranode-pointer spectranode-usbboot; do
  install -m 0644 "$SRC/pi/systemd/$u.service" /etc/systemd/system/
done
install -d /etc/systemd/system/userconfig.service.d
install -m 0644 "$SRC/pi/systemd/userconfig-spectranode.conf" /etc/systemd/system/userconfig.service.d/spectranode.conf
[[ $IMAGE == 1 ]] || systemctl daemon-reload
systemctl enable spectranode-config.service spectranode-toolkit.service spectranode-features.service docker.service avahi-daemon.service
# nfs-server runs only on the controller role; spectranode-config turns it on there.
systemctl disable nfs-server.service 2>/dev/null || true

say "Pointer client venv (BNO055 support)"
if [[ ! -x /opt/spectranode-pointer/venv/bin/python ]]; then
  python3 -m venv --system-site-packages /opt/spectranode-pointer/venv
fi
/opt/spectranode-pointer/venv/bin/pip install -q --no-cache-dir adafruit-blinka adafruit-circuitpython-bno055 \
  || echo "pip failed: the pointer still runs, without the BNO055"

say "Config file"
if [[ ! -f $BOOT/spectranode.toml ]]; then
  install -m 0644 "$SRC/pi/boot/spectranode.toml" "$BOOT/spectranode.toml"
  echo "wrote $BOOT/spectranode.toml"
else
  echo "$BOOT/spectranode.toml exists; left as is"
fi
python3 -c "import sys; sys.path.insert(0, '$DEST/toolkit'); import sntoolkit; print(sntoolkit.VERSION)" > "$DEST/VERSION"

if [[ $IMAGE == 1 ]]; then
  apt-get clean
  exit 0
fi
say "Applying $BOOT/spectranode.toml"
spectranode-config --force || true
systemctl restart spectranode-features || true
echo
echo "Edit $BOOT/spectranode.toml, then: sudo spectranode-config (reboots if config.txt changed)"
echo "What runs and why: journalctl -u spectranode-features -f    Sensors: sudo spectranode-toolkit --detect"
