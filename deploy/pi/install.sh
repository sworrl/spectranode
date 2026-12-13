#!/usr/bin/env bash
# SpectraNode Pi toolkit: install onto Raspberry Pi OS (Bookworm, Lite or
# desktop, 32-bit or 64-bit). The image builder (pi/image/build.sh) runs
# this same script inside the image.
#
#   sudo deploy/pi/install.sh [--flavor min|full]
#
#   min   toolkit daemon + MQTT client + spectranode-config
#   full  min + controller (USB boot Zeros), rtl-sdr, gpsd, i2c/serial
#         tools, esptool, the pointer client with BNO055 support
#
# Then edit /boot/firmware/spectranode.toml and reboot (or run
# sudo spectranode-config). Re-running is safe.
#
# Image build only: --image (no apply, no service starts).
set -euo pipefail

FLAVOR=min IMAGE=0
while [[ $# -gt 0 ]]; do
  case $1 in
    --flavor) FLAVOR=$2; shift 2 ;;
    --image) IMAGE=1; shift ;;
    -h|--help) sed -n '2,17p' "$0"; exit 0 ;;
    *) echo "unknown option $1" >&2; exit 2 ;;
  esac
done
[[ $FLAVOR =~ ^(min|full)$ ]] || { echo "--flavor is min or full" >&2; exit 2; }
[[ $EUID -eq 0 ]] || { echo "run with sudo" >&2; exit 1; }

SRC=$(cd "$(dirname "$0")/../.." && pwd)
DEST=/opt/spectranode/pi
BOOT=/boot/firmware; [[ -d $BOOT ]] || BOOT=/boot
say() { printf '\033[1m==> %s\033[0m\n' "$*"; }

MIN_PKGS=(python3-paho-mqtt python3-smbus2 python3-pil fonts-dejavu-core i2c-tools openssl rpicam-apps-lite)
FULL_PKGS=(rpiboot nfs-kernel-server dnsmasq-base rsync nftables
           rtl-sdr gpsd gpsd-clients uhubctl esptool mosquitto-clients picocom tmux iperf3 socat
           python3-luma.oled python3-gpiozero python3-rpi-lgpio python3-serial python3-venv)

say "Packages ($FLAVOR)"
export DEBIAN_FRONTEND=noninteractive
pkgs=("${MIN_PKGS[@]}")
[[ $FLAVOR == full ]] && pkgs+=("${FULL_PKGS[@]}")
missing=()
for p in "${pkgs[@]}"; do dpkg-query -W -f='${Status}' "$p" 2>/dev/null | grep -q '^install ok installed' || missing+=("$p"); done
if ((${#missing[@]})); then
  apt-get update -qq
  apt-get install -y --no-install-recommends "${missing[@]}"
else
  echo "all present"
fi

say "Files -> $DEST"
install -d "$DEST" "$DEST/pointer" /etc/spectranode /var/lib/spectranode
find "$DEST" -mindepth 1 -maxdepth 1 ! -name pointer ! -name FLAVOR -exec rm -rf {} +
cp -a "$SRC/pi/." "$DEST/"
rm -rf "$DEST/tests" "$DEST/image"
find "$DEST" -name __pycache__ -prune -exec rm -rf {} +
install -m 0755 "$SRC/pointer/spectranode_pointer.py" "$DEST/pointer/spectranode_pointer.py"
chmod 0755 "$DEST"/bin/* "$DEST/controller/sn-zero" "$DEST/link/sn-link"
ln -sf "$DEST/bin/spectranode-toolkit" /usr/local/bin/spectranode-toolkit
ln -sf "$DEST/bin/spectranode-config" /usr/local/bin/spectranode-config
ln -sf "$DEST/bin/sn-pointer" /usr/local/bin/sn-pointer
ln -sf "$DEST/controller/sn-zero" /usr/local/bin/sn-zero
ln -sf "$DEST/link/sn-link" /usr/local/bin/sn-link
python3 -m compileall -q "$DEST/toolkit" || true

say "Services"
for u in spectranode-config spectranode-toolkit spectranode-link spectranode-pointer; do
  install -m 0644 "$SRC/pi/systemd/$u.service" /etc/systemd/system/
done
if [[ $FLAVOR == full ]]; then
  install -m 0644 "$SRC/pi/systemd/spectranode-usbboot.service" /etc/systemd/system/
  # nfs-server only runs on the controller role; spectranode-config turns it on.
  systemctl disable nfs-server.service 2>/dev/null || true
else
  rm -f /etc/systemd/system/spectranode-usbboot.service
fi
install -d /etc/systemd/system/userconfig.service.d
install -m 0644 "$SRC/pi/systemd/userconfig-spectranode.conf" /etc/systemd/system/userconfig.service.d/spectranode.conf
[[ $IMAGE == 1 ]] || systemctl daemon-reload
systemctl enable spectranode-config.service spectranode-toolkit.service

if [[ $FLAVOR == full ]]; then
  say "Pointer client venv (BNO055 support)"
  if [[ ! -x /opt/spectranode-pointer/venv/bin/python ]]; then
    python3 -m venv --system-site-packages /opt/spectranode-pointer/venv
  fi
  # luma.oled and gpiozero come from apt; Blinka + the BNO055 driver only from PyPI (piwheels).
  /opt/spectranode-pointer/venv/bin/pip install -q --no-cache-dir adafruit-blinka adafruit-circuitpython-bno055 \
    || echo "pip failed: the pointer still runs, without the BNO055"
fi

say "Config file"
if [[ ! -f $BOOT/spectranode.toml ]]; then
  install -m 0644 "$SRC/pi/boot/spectranode.toml" "$BOOT/spectranode.toml"
  echo "wrote $BOOT/spectranode.toml"
else
  echo "$BOOT/spectranode.toml exists; left as is"
fi
echo "$FLAVOR $(python3 -c "import sys; sys.path.insert(0, '$DEST/toolkit'); import sntoolkit; print(sntoolkit.VERSION)")" > "$DEST/FLAVOR"

if [[ $IMAGE == 1 ]]; then
  apt-get clean
  exit 0
fi
say "Applying $BOOT/spectranode.toml"
spectranode-config --force || true
echo
echo "Edit $BOOT/spectranode.toml, then: sudo spectranode-config (it reboots if config.txt changed)"
echo "Logs: journalctl -u spectranode-toolkit -f    What is attached: sudo spectranode-toolkit --detect"
