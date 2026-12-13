#!/bin/sh
# Install spectranode-usbctl on the Proxmox host (run as root on the host).
#
#   ./install-usbctl.sh BINARY [VMID] [VM_IP] [LISTEN_IP] [PORT]
#
# BINARY is cmd/usbctl built for linux/amd64. Defaults: VMID 150, VM_IP
# read from the guest agent, LISTEN_IP the vmbr0 address, PORT 8095.
# A token is made on first install and kept in /etc/spectranode/usbctl.env
# (mode 600). Put the printed USBCTL_URL and USBCTL_TOKEN in the VM's
# deploy/node/.env; they are never stored in the repo.
set -eu
BIN=${1:?usage: install-usbctl.sh BINARY [VMID] [VM_IP] [LISTEN_IP] [PORT]}
VMID=${2:-150}
VM_IP=${3:-}
LISTEN=${4:-}
PORT=${5:-8095}
here=$(cd "$(dirname "$0")" && pwd)

[ "$(id -u)" = 0 ] || { echo "run as root" >&2; exit 1; }
[ -f "/etc/pve/qemu-server/$VMID.conf" ] || { echo "no VM $VMID on this host" >&2; exit 1; }
if [ -z "$LISTEN" ]; then
  LISTEN=$(ip -4 -o addr show vmbr0 | awk '{print $4}' | cut -d/ -f1 | head -1)
fi
if [ -z "$VM_IP" ]; then
  VM_IP=$(qm guest cmd "$VMID" network-get-interfaces 2>/dev/null | grep -o '"ip-address" *: *"[0-9.]*"' | grep -o '[0-9]*\.[0-9]*\.[0-9]*\.[0-9]*' | grep -v '^127\.' | grep -v '^172\.' | head -1 || true)
fi
[ -n "$LISTEN" ] || { echo "can't find the vmbr0 address; pass LISTEN_IP" >&2; exit 1; }
[ -n "$VM_IP" ] || { echo "can't read the VM's address from its guest agent; pass VM_IP" >&2; exit 1; }

command -v uhubctl >/dev/null || apt-get install -y uhubctl || echo "uhubctl not installed: port-cycle will use the sysfs port disable"

install -m 0755 "$BIN" /usr/local/bin/spectranode-usbctl
install -m 0644 "$here/spectranode-usbctl.service" /etc/systemd/system/spectranode-usbctl.service

install -d -m 0700 /etc/spectranode
ENV=/etc/spectranode/usbctl.env
TOKEN=""
[ -f "$ENV" ] && TOKEN=$(sed -n 's/^USBCTL_TOKEN=//p' "$ENV")
[ -n "$TOKEN" ] || TOKEN=$(head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n')
umask 077
cat > "$ENV" <<CONF
# spectranode-usbctl (deploy/host/install-usbctl.sh)
USBCTL_ADDR=$LISTEN:$PORT
USBCTL_TOKEN=$TOKEN
USBCTL_VMID=$VMID
USBCTL_ALLOW=$VM_IP
CONF
chmod 600 "$ENV"

systemctl daemon-reload
systemctl enable spectranode-usbctl >/dev/null
systemctl restart spectranode-usbctl
sleep 1
systemctl --no-pager --lines=5 status spectranode-usbctl || true
echo
echo "Add to the VM's /opt/spectranode/deploy/node/.env:"
echo "  USBCTL_URL=http://$LISTEN:$PORT"
echo "  USBCTL_TOKEN=(in $ENV on this host)"
