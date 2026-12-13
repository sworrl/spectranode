#!/usr/bin/env bash
# Boot the built image in qemu-system-arm and log in over the serial console.
#
# QEMU has no Pi Zero/3B+ model that boots Pi OS kernels well, so this uses
# -M raspi2b (BCM2836, Cortex-A7) with the image's own kernel7.img and
# bcm2709-rpi-2-b.dtb. QEMU loads the kernel directly, so the GPU firmware
# and config.txt (dtoverlays) are NOT exercised; the dht11/i2c overlays, the
# camera and Wi-Fi need real hardware. What this does test: the image boots,
# Pi OS's own first boot runs, spectranode-config applies the toml at boot
# (hostname, user, keyfiles) and reboots once, the next boot is a no-op, and
# spectranode-toolkit starts and keeps running.
#
# Writes go to a qcow2 overlay that is deleted afterwards. The test toml is
# put on the image's boot partition for the run and the template put back.
#
#   test-boot.sh /work/work/sn.img
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
. "$here/lib.sh"
IMG=$1
WORK=$(dirname "$IMG")
MNT=/mnt/sn-boot
T=/tmp/sn-boot
OVL=$WORK/boot-test.qcow2
mkdir -p "$T"

put_boot_files() { # toml-source
  mount_image "$IMG" "$MNT"
  cp "$1" "$MNT/boot/firmware/spectranode.toml"
  rm -f "$MNT/boot/firmware/spectranode-status.txt"
  cp "$MNT/boot/firmware/kernel7.img" "$MNT/boot/firmware/bcm2709-rpi-2-b.dtb" "$T/"
  umount_image "$MNT"
}
restore() {
  rm -f "$OVL"
  put_boot_files "$T/template.toml" || true
}

mount_image "$IMG" "$MNT"
cp "$MNT/boot/firmware/spectranode.toml" "$T/template.toml"
umount_image "$MNT"
trap restore EXIT INT TERM

cat > "$T/test.toml" <<'EOF'
[node]
name = "sn-qemu-test"
role = "toolkit"
timezone = "America/New_York"
[user]
name = "sn"
password = "qemu-test-pw"
[network]
country = "US"
[[network.wifi]]
ssid = "TestNet"
psk = "test-psk-12345"
[mqtt]
url = ""
EOF
put_boot_files "$T/test.toml"

# QEMU's emulation of the Pi SD host (sdhost) DMA oopses the kernel
# (bcm2835_finish_data in a DMA completion worker). Without "dmas" the
# driver falls back to PIO, which QEMU handles. Only the test copy of the
# dtb is changed.
for n in $(fdtget -l "$T/bcm2709-rpi-2-b.dtb" /soc); do
  if fdtget "$T/bcm2709-rpi-2-b.dtb" "/soc/$n" compatible 2>/dev/null | grep -q bcm2835-sdhost; then
    fdtput -d "$T/bcm2709-rpi-2-b.dtb" "/soc/$n" dmas 2>/dev/null || true
    fdtput -d "$T/bcm2709-rpi-2-b.dtb" "/soc/$n" dma-names 2>/dev/null || true
    echo "test dtb: /soc/$n without DMA"
  fi
done

size=$(stat -c %s "$IMG"); p=1; while ((p < size)); do p=$((p * 2)); done
qemu-img create -q -f qcow2 -F raw -b "$IMG" "$OVL" "$p"   # raspi SD must be a power of 2

# TCG emulation is ~10x slower than a Pi; systemd's 90 s device timeout
# is not enough for /dev/disk/by-partuuid to appear. Test-only.
SLOW="systemd.default_device_timeout_sec=900 systemd.default_timeout_start_sec=900"

run() { # name append-extra timeout
  echo "==> boot $1"
  timeout "$3" qemu-system-arm -M raspi2b -m 1G -smp 4 -display none -no-reboot \
    -kernel "$T/kernel7.img" -dtb "$T/bcm2709-rpi-2-b.dtb" \
    -drive "file=$OVL,if=sd,format=qcow2" \
    -append "console=ttyAMA0,115200 root=/dev/mmcblk0p2 rootfstype=ext4 fsck.repair=yes rootwait $SLOW $2" \
    -serial "file:$T/$1.log" || true
  echo "    $(wc -l < "$T/$1.log") lines of console log"
}

# 1: Pi OS first boot (init=firstboot: SSH host keys, PARTUUID), then it reboots.
run 1-firstboot "init=/usr/lib/raspberrypi-sys-mods/firstboot" 900
# 2: systemd; spectranode-config applies the toml and reboots (config.txt changed).
run 2-apply "" 1200
# 3: nothing to apply; log in over serial and look around.
echo "==> boot 3-login"
cat > "$T/login.exp" <<EOF
set timeout 1200
log_file -noappend $T/3-login.log
spawn qemu-system-arm -M raspi2b -m 1G -smp 4 -display none -no-reboot -kernel $T/kernel7.img -dtb $T/bcm2709-rpi-2-b.dtb -drive file=$OVL,if=sd,format=qcow2 -append "console=ttyAMA0,115200 root=/dev/mmcblk0p2 rootfstype=ext4 fsck.repair=yes rootwait $SLOW" -serial stdio -monitor none
expect "sn-qemu-test login:"
send "sn\r"
expect "Password:"
send "qemu-test-pw\r"
expect "\\\$ "
send "sleep 60; echo ==CHECKS==; hostname; id; systemctl is-active spectranode-toolkit spectranode-config; journalctl -b -u spectranode-config --no-pager | tail -5; journalctl -b -u spectranode-toolkit --no-pager | tail -12; sudo cat /boot/firmware/spectranode-status.txt; sudo ls /etc/NetworkManager/system-connections; grep '^password' /boot/firmware/spectranode.toml; echo ==DONE==\r"
expect "==DONE==\r\n"
expect "\\\$ "
send "sudo poweroff\r"
expect eof
EOF
timeout 1500 expect "$T/login.exp" >/dev/null 2>&1 || true

echo
echo "== boot 1 (Pi OS firstboot)"; grep -a -E "Generating SSH|Fix PARTUUID|Kernel panic|reboot" "$T/1-firstboot.log" | head -5 || true
echo "== boot 2 (apply)"; grep -a -E "spectranode|Kernel panic" "$T/2-apply.log" | head -40 || true
echo "== boot 3 (login)"; sed -n '/==CHECKS==/,/==DONE==/p' "$T/3-login.log" | tail -60
if grep -a -q "^==DONE==" "$T/3-login.log" && grep -a -q "^sn-qemu-test" "$T/3-login.log"; then
  echo "BOOT TEST PASSED: logged in as sn on sn-qemu-test and ran the checks"
else
  echo "BOOT TEST FAILED: no login (see $T/3-login.log, copied to /work/out/logs)"
fi
mkdir -p /work/out/logs && cp "$T"/*.log /work/out/logs/ 2>/dev/null || true
