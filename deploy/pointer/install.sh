#!/usr/bin/env bash
# SpectraNode antenna pointer: install on a Raspberry Pi Zero W / Zero 2 W
# (Raspberry Pi OS Lite, Bookworm or later) with a 128x64 I2C OLED.
#
#   sudo ./install.sh --console http://192.0.2.10:8090 [--oled sh1106] [--buzzer 18]
#
# Enables I2C, installs the Python dependencies in a venv, and runs the
# pointer as a systemd service that starts at boot.
set -euo pipefail

CONSOLE="http://spectranode.local:8090"
OLED="ssd1306"
BUZZER="0"
ROTATE="0"
while [[ $# -gt 0 ]]; do
  case "$1" in
    --console) CONSOLE="$2"; shift 2 ;;
    --oled) OLED="$2"; shift 2 ;;       # ssd1306 (0.96") | sh1106 (most 1.3")
    --buzzer) BUZZER="$2"; shift 2 ;;   # GPIO of an active buzzer, 0 = none
    --rotate) ROTATE="$2"; shift 2 ;;   # 0..3, quarter turns
    *) echo "unknown option $1" >&2; exit 2 ;;
  esac
done
[[ $EUID -eq 0 ]] || { echo "run with sudo" >&2; exit 1; }

here="$(cd "$(dirname "$0")" && pwd)"
src="$here/../../pointer/spectranode_pointer.py"
[[ -f "$src" ]] || src="$here/spectranode_pointer.py"

echo "== I2C"
raspi-config nonint do_i2c 0 || true
grep -q '^dtparam=i2c_arm_baudrate' /boot/firmware/config.txt 2>/dev/null ||
  echo 'dtparam=i2c_arm_baudrate=400000' >> /boot/firmware/config.txt   # faster OLED refresh

echo "== packages"
apt-get update -qq
apt-get install -y -qq python3-venv python3-pil python3-lgpio i2c-tools fonts-dejavu-core >/dev/null

echo "== venv"
install -d /opt/spectranode-pointer
python3 -m venv --system-site-packages /opt/spectranode-pointer/venv
/opt/spectranode-pointer/venv/bin/pip install -q --upgrade pip
/opt/spectranode-pointer/venv/bin/pip install -q luma.oled gpiozero adafruit-blinka adafruit-circuitpython-bno055
install -m 0755 "$src" /opt/spectranode-pointer/spectranode_pointer.py

echo "== config"
install -d /etc/spectranode
if [[ ! -f /etc/spectranode/pointer.env ]]; then
  cat > /etc/spectranode/pointer.env <<EOF
POINTER_CONSOLE=$CONSOLE
POINTER_OLED=$OLED
POINTER_OLED_ROTATE=$ROTATE
POINTER_PIN_BUZZER=$BUZZER
# POINTER_SENSOR=auto        # auto | bno055 | none
# POINTER_PIN_MODE=17 POINTER_PIN_PREV=27 POINTER_PIN_NEXT=22
# POINTER_ON_TARGET_DEG=5
EOF
fi

cat > /etc/systemd/system/spectranode-pointer.service <<'EOF'
[Unit]
Description=SpectraNode antenna pointer
After=network-online.target
Wants=network-online.target

[Service]
EnvironmentFile=/etc/spectranode/pointer.env
ExecStart=/opt/spectranode-pointer/venv/bin/python /opt/spectranode-pointer/spectranode_pointer.py
Restart=always
RestartSec=3
User=root

[Install]
WantedBy=multi-user.target
EOF
systemctl daemon-reload
systemctl enable --now spectranode-pointer

echo
echo "I2C devices (OLED 3c, BNO055 28/29):"
i2cdetect -y 1 || true
echo "Pointer running: journalctl -u spectranode-pointer -f"
