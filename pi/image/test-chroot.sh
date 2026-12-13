#!/usr/bin/env bash
# First-boot dry run inside the built image, without changing the image:
# an overlayfs (upper layer in RAM) goes on top of the image's root, the
# boot partition is copied to RAM, then inside a qemu-arm chroot we run the unit tests on
# the image's own Python, spectranode-config --dry-run, a real
# spectranode-config --chroot, check what it did, and run it a second
# time (must be a no-op). The overlay is thrown away at the end.
#
#   test-chroot.sh /work/work/sn.img
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
. "$here/lib.sh"
IMG=$1
SRC=${SRC:-/src}
MNT=/mnt/sn-lower
OV=/mnt/sn-ov
M=$OV/merged

done_() {
  unbind_chroot "$M" 2>/dev/null || true
  umount -l "$M/tmp/sn-src" 2>/dev/null || true
  umount -l "$M/boot/firmware" 2>/dev/null || true
  umount -l "$M" 2>/dev/null || true
  umount -l "$OV" 2>/dev/null || true
  umount_image "$MNT"
  binfmt_off
}
trap done_ EXIT

mount_image "$IMG" "$MNT"
mkdir -p "$OV"
mount -t tmpfs -o size=2G tmpfs "$OV"
mkdir -p $OV/{up,work,bup,bwork,merged}
mount -t overlay overlay -o "lowerdir=$MNT,upperdir=$OV/up,workdir=$OV/work" "$M"
# vfat cannot be an overlay lower layer; the boot partition is ~100 MB, copy it to RAM
cp -a "$MNT/boot/firmware/." "$OV/bup/"
mount --bind "$OV/bup" "$M/boot/firmware"
binfmt_on
bind_chroot "$M"
mkdir -p "$M/tmp/sn-src"
mount --bind -o ro "$SRC" "$M/tmp/sn-src"

cat > "$M/boot/firmware/spectranode.toml" <<'EOF'
[node]
name = "sn-chroot-test"
role = "toolkit"
timezone = "America/New_York"
[user]
name = "sn"
password = "test-password-1"
ssh_keys = ["ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAITestKeyOnly test@builder"]
[network]
country = "US"
[[network.wifi]]
ssid = "TestNet"
psk = "test-psk-12345"
priority = 10
[[network.wifi]]
ssid = "Second Net"
psk = "another-psk-678"
[sensors]
mpu_int_gpio = 17
EOF

chroot "$M" /bin/bash -eu <<'EOS'
say() { printf '\n==> %s\n' "$*"; }
fail() { echo "FAIL: $*"; exit 1; }
say "image: $(cat /etc/spectranode/image-release)  python $(python3 -V)"
say "unit tests on the image's Python"
cd /tmp/sn-src/pi && python3 -W ignore -m unittest discover -s tests 2>&1 | tail -3
cd /
say "spectranode-config --dry-run"
spectranode-config --dry-run --chroot --force
say "spectranode-config --chroot (real, on the overlay)"
spectranode-config --chroot
say "checks"
[ "$(cat /etc/hostname)" = sn-chroot-test ] || fail hostname
getent passwd sn >/dev/null || fail "user sn missing"
getent passwd pi >/dev/null && fail "pi still exists (userconf rename did not run)"
grep -q '^sn:\$6\$' /etc/shadow || fail "sn has no sha512 password"
grep -q TestKeyOnly /home/sn/.ssh/authorized_keys || fail "ssh key"
[ "$(stat -c %U /home/sn/.ssh/authorized_keys)" = sn ] || fail "authorized_keys owner"
id -nG sn | grep -qw i2c || fail "sn not in i2c"
id -nG sn | grep -qw video || fail "sn not in video"
grep -q 'password = ""' /boot/firmware/spectranode.toml || fail "password not blanked"
grep -q test-password-1 /boot/firmware/spectranode.toml && fail "plain password still there"
ls -l /etc/NetworkManager/system-connections/
grep -q 'ssid=TestNet' /etc/NetworkManager/system-connections/sn-wifi-1.nmconnection || fail wifi1
grep -q 'ssid=Second Net' /etc/NetworkManager/system-connections/sn-wifi-2.nmconnection || fail wifi2
[ "$(stat -c %a /etc/NetworkManager/system-connections/sn-wifi-1.nmconnection)" = 600 ] || fail "wifi perms"
[ "$(readlink /etc/localtime)" = /usr/share/zoneinfo/America/New_York ] || fail timezone
grep -q 'dtoverlay=dht11,gpiopin=4' /boot/firmware/config.txt || fail dht overlay
grep -q 'dtoverlay=i2c-sensor,mpu9250,addr=0x68,int_pin=17' /boot/firmware/config.txt || fail mpu overlay
grep -q 'cfg80211.ieee80211_regdom=US' /boot/firmware/cmdline.txt || fail regdom
for o in dht11 i2c-sensor; do [ -f /boot/firmware/overlays/$o.dtbo ] || fail "overlay $o.dtbo missing"; done
systemctl is-enabled ssh spectranode-toolkit spectranode-config
systemctl is-enabled userconfig 2>/dev/null && echo "(userconfig enabled; the drop-in skips it)" || true
[ -f /var/lib/spectranode/user-applied ] || fail "user-applied flag"
say "status file"
cat /boot/firmware/spectranode-status.txt
say "managed block in config.txt"
sed -n '/spectranode: managed/,/end spectranode/p' /boot/firmware/config.txt
say "second run must change nothing"
out=$(spectranode-config --chroot)
echo "$out"
echo "$out" | grep -q unchanged || fail "second run was not a no-op"
say "toolkit --detect with no hardware (expect: nothing attached, no crash)"
spectranode-toolkit --detect 2>&1 | grep -v '^$' | head -20
say "slattach speed table has 1000000 (link.baud default)"
grep -a -q -w 1000000 /usr/sbin/slattach && echo ok || fail "slattach has no 1000000 baud"
say "sn-zero and sn-link parse"
python3 -m py_compile /opt/spectranode/pi/controller/sn-zero /opt/spectranode/pi/link/sn-link && echo ok
cat /opt/spectranode/pi/FLAVOR
[ -x /usr/bin/rpiboot ] && echo "rpiboot: $(dpkg-query -W -f='${Version}' rpiboot)" || echo "rpiboot: not in this flavor"
if [ -x /usr/bin/rpiboot ]; then
  say "sn-zero customize-root on the overlay: turn this root into Zero zt1's NFS root"
  sn-zero customize-root / zt1 --index 3 2>&1 | grep -v '^+ mount\|^+ umount' | tail -15
  cat /boot/firmware/cmdline.txt
  grep -q 'root=/dev/nfs boot=nfs nfsroot=10.55.3.1:/srv/spectranode/zero/zt1,v3,tcp' /boot/firmware/cmdline.txt || fail "zero cmdline nfsroot"
  grep -q 'ip=10.55.3.2:10.55.3.1:10.55.3.1:255.255.255.0:zt1:usb0:off' /boot/firmware/cmdline.txt || fail "zero cmdline ip="
  grep -q 'dtoverlay=dwc2,dr_mode=peripheral' /boot/firmware/config.txt || fail "zero dwc2 overlay"
  grep -q 'unmanaged-devices=interface-name:usb0' /etc/NetworkManager/conf.d/10-sn-nfsroot.conf || fail "usb0 unmanaged"
  [ -s /boot/firmware/initramfs ] || fail "no initramfs for kernel.img"
  say "initramfs for kernel.img: USB gadget + NFS pieces"
  lsinitramfs /boot/firmware/initramfs | grep -E '/(dwc2|g_ether|u_ether|usb_f_ecm|libcomposite)\.ko|scripts/nfs$|bin/nfsmount$|bin/ipconfig$' | tee /tmp/ird.txt
  for m in dwc2 g_ether libcomposite; do grep -q "/$m.ko" /tmp/ird.txt || fail "initramfs lacks $m"; done
  grep -q 'scripts/nfs$' /tmp/ird.txt || fail "initramfs lacks scripts/nfs"
  say "the Zero's own first spectranode-config: config.txt/cmdline.txt must not change (no reboot)"
  a=$(md5sum /boot/firmware/config.txt /boot/firmware/cmdline.txt)
  spectranode-config --chroot | tail -4
  [ "$a" = "$(md5sum /boot/firmware/config.txt /boot/firmware/cmdline.txt)" ] || fail "zero first boot would change boot files"
fi
if [ -n "${MQTT_TEST_URL:-}" ]; then
  say "toolkit daemon for 25 s against the test broker $MQTT_TEST_URL"
  sed "s|^url = .*|url = \"$MQTT_TEST_URL\"|" /boot/firmware/spectranode.toml > /tmp/mq.toml
  grep -q "^\[mqtt\]" /tmp/mq.toml || printf '[mqtt]\nurl = "%s"\n' "$MQTT_TEST_URL" >> /tmp/mq.toml
  sed -i 's/^health_interval_s = .*//' /tmp/mq.toml
  timeout 25 spectranode-toolkit --config /tmp/mq.toml || true
fi
echo
echo "CHROOT TEST PASSED"
EOS
