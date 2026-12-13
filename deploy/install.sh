#!/usr/bin/env bash
# SpectraNode installer. The same script, unchanged, sets up:
#   - a Raspberry Pi (Pi OS Lite 64-bit, bookworm or trixie, arm64)
#   - a Debian 12/13 VM or bare-metal box (amd64), e.g. the proxmox-host test VM
#
#   sudo deploy/install.sh [--role all|node|hub] [--lat DEG --lon DEG --alt M]
#                          [--hub HOST] [--node HOST] [--profiles hf,js8]
#                          [--domain sn.example.com]
#   (--domain: HTTPS for every web UI; export CF_API_TOKEN, a Cloudflare
#    Zone:DNS:Edit token, and run with sudo -E)
#   sudo deploy/install.sh dongles     # list RTL-SDRs and their serials
#
# Roles:  all   node + hub on this machine (default; a Pi 4/5 or a VM)
#         node  roof Pi: SDR decoders, feeds; --hub points at the hub
#         hub   console, MQTT, maps, JS8Call; --node points at the roof Pi
#
# Re-running is safe: existing .env values are kept, only blanks are filled.
set -euo pipefail

ROLE=all LAT= LON= ALT= HUB= NODE= PROFILES= DOMAIN= CMD=install
while [[ $# -gt 0 ]]; do
  case $1 in
    --role) ROLE=$2; shift 2 ;;
    --lat) LAT=$2; shift 2 ;;
    --lon) LON=$2; shift 2 ;;
    --alt) ALT=$2; shift 2 ;;
    --hub) HUB=$2; shift 2 ;;
    --node) NODE=$2; shift 2 ;;
    --profiles) PROFILES=$2; shift 2 ;;
    --domain) DOMAIN=$2; shift 2 ;;
    dongles) CMD=dongles; shift ;;
    -h|--help) sed -n '2,18p' "$0"; exit 0 ;;
    *) echo "unknown argument: $1" >&2; exit 2 ;;
  esac
done
[[ $ROLE =~ ^(all|node|hub)$ ]] || { echo "--role must be all, node or hub" >&2; exit 2; }
[[ $EUID -eq 0 ]] || { echo "run with sudo" >&2; exit 1; }

SRC=$(cd "$(dirname "$0")/.." && pwd)
DEST=/opt/spectranode
say() { printf '\033[1m==> %s\033[0m\n' "$*"; }

# ---- the commands below are the whole difference between a Pi and a PC: none.
arch=$(dpkg --print-architecture)
model=$(tr -d '\0' 2>/dev/null </proc/device-tree/model || echo "$(systemd-detect-virt 2>/dev/null || echo bare) $arch")
say "SpectraNode on: $model"

dongles() {
  docker compose -f "$DEST/deploy/node/docker-compose.yml" --project-directory "$DEST/deploy/node" \
    run --rm --no-deps --entrypoint rtl_test iss-sstv -t 2>&1 | grep -E 'Found|^ *[0-9]+:|SN:' || true
  echo
  echo "Name a dongle (plug in only that one):"
  echo "  docker compose -f $DEST/deploy/node/docker-compose.yml run --rm --no-deps --entrypoint rtl_eeprom iss-sstv -d 0 -s ISSRX"
}

if [[ $CMD == dongles ]]; then dongles; exit; fi

# ---- packages
say "Packages"
export DEBIAN_FRONTEND=noninteractive
apt-get update -qq
apt-get install -y -qq ca-certificates curl rsync usbutils chrony >/dev/null
if ! command -v docker >/dev/null; then
  say "Docker"
  curl -fsSL https://get.docker.com | sh >/dev/null
fi
if [[ -n ${SUDO_USER:-} ]]; then usermod -aG docker "$SUDO_USER"; fi

# ---- RTL-SDR: keep the DVB-T TV driver off the dongles
if [[ $ROLE != hub ]]; then
  say "RTL-SDR driver blacklist"
  cat >/etc/modprobe.d/spectranode-rtlsdr.conf <<'EOF'
blacklist dvb_usb_rtl28xxu
blacklist rtl2832
blacklist rtl2830
blacklist rtl2832_sdr
EOF
  modprobe -r dvb_usb_rtl28xxu rtl2832_sdr rtl2832 2>/dev/null || true
fi

# ---- GPS (optional): gpsd on the host, chrony takes time from it
GPS_DEV=$(ls /dev/serial/by-id/*u-blox* /dev/serial/by-id/*GPS* /dev/serial/by-id/*gps* 2>/dev/null | head -1 || true)
if [[ $ROLE != hub && -n $GPS_DEV ]]; then
  say "GPS at $GPS_DEV"
  apt-get install -y -qq gpsd gpsd-clients >/dev/null
  sed -i "s|^DEVICES=.*|DEVICES=\"$GPS_DEV\"|; s|^GPSD_OPTIONS=.*|GPSD_OPTIONS=\"-G -n\"|" /etc/default/gpsd
  systemctl enable --now gpsd
  echo 'refclock SHM 0 refid GPS offset 0.1 delay 0.2 prefer' >/etc/chrony/conf.d/spectranode-gps.conf
  systemctl restart chrony
fi
systemctl enable --now chrony >/dev/null 2>&1 || true

# ---- code
say "Code → $DEST"
mkdir -p "$DEST"
rsync -a --delete --exclude .git --exclude '.env' --exclude 'data/' "$SRC/" "$DEST/"

# ---- configuration
IP=$(ip -4 route get 1.1.1.1 2>/dev/null | awk '{for(i=1;i<NF;i++) if($i=="src") print $(i+1)}')
[[ $ROLE == all ]] && HUB=${HUB:-$IP} NODE=${NODE:-$IP}

# setenv FILE KEY VALUE [force]: fill KEY if it is blank or missing (or always, with force).
setenv() {
  local f=$1 k=$2 v=$3 cur ev
  ev=$(printf '%s' "$v" | sed 's/[&|\\]/\\&/g') # sed replacement: escape & | \
  cur=$(grep -E "^$k=" "$f" | head -1 | cut -d= -f2- | sed 's/[[:space:]]*#.*//; s/[[:space:]]*$//' || true)
  if ! grep -qE "^$k=" "$f"; then echo "$k=$v" >>"$f"
  elif [[ -z $cur || ${4:-} == force ]]; then sed -i "s|^$k=.*|$k=$ev|" "$f"; fi
}

tz=$(timedatectl show -p Timezone --value 2>/dev/null || echo UTC)

if [[ $ROLE != hub ]]; then
  f=$DEST/deploy/node/.env
  [[ -f $f ]] || cp "$DEST/deploy/node/.env.example" "$f"
  setenv "$f" TZ "$tz" force
  [[ -n $HUB ]] && setenv "$f" HUB_HOST "$HUB" force
  [[ -n $LAT ]] && setenv "$f" STATION_LAT "$LAT" force
  [[ -n $LON ]] && setenv "$f" STATION_LON "$LON" force
  [[ -n $ALT ]] && setenv "$f" STATION_ALT_M "$ALT" force
  setenv "$f" FEEDER_UUID "$(cat /proc/sys/kernel/random/uuid)"
  if [[ -z $GPS_DEV ]]; then
    setenv "$f" ULTRAFEEDER_GPSD "" force; setenv "$f" GPSD_ADDR "" force
  else
    sed -i '/^ULTRAFEEDER_GPSD=/d; /^GPSD_ADDR=/d' "$f"
  fi
  [[ -n $PROFILES ]] && setenv "$f" COMPOSE_PROFILES "$PROFILES" force
  if ! grep -qE '^STATION_LAT=-?[0-9]' "$f" && [[ -z $GPS_DEV ]]; then
    echo "No GPS and no STATION_LAT/LON: pass --lat/--lon (ISS passes need a position)" >&2; exit 1
  fi
fi

if [[ $ROLE != node ]]; then
  f=$DEST/deploy/hub/.env
  [[ -f $f ]] || cp "$DEST/deploy/hub/.env.example" "$f"
  setenv "$f" TZ "$tz" force
  # Caddy owns port 80 now; move a console still published there.
  grep -qE '^CONSOLE_PORT=80([[:space:]]|$)' "$f" && setenv "$f" CONSOLE_PORT 8090 force
  [[ -n $NODE ]] && setenv "$f" NODE_HOST "$NODE" force
  [[ -n $LAT ]] && setenv "$f" STATION_LAT "$LAT" force
  [[ -n $LON ]] && setenv "$f" STATION_LON "$LON" force
  [[ -n $ALT ]] && setenv "$f" STATION_ALT_M "$ALT" force
  [[ -n $PROFILES ]] && setenv "$f" COMPOSE_PROFILES "$PROFILES" force
  [[ $ROLE == all && -z $GPS_DEV ]] && setenv "$f" SAT_GPS_TOPIC "" force
  if [[ -n $DOMAIN ]]; then
    setenv "$f" SN_DOMAIN "$DOMAIN" force
    setenv "$f" CADDY_MODE public force
    [[ -n ${CF_API_TOKEN:-} ]] && setenv "$f" CF_API_TOKEN "$CF_API_TOKEN" force
    setenv "$f" LINK_TAR1090 "https://adsb.$DOMAIN" force
    setenv "$f" LINK_GOATAK "https://tak.$DOMAIN" force
    setenv "$f" LINK_JS8CALL "https://js8.$DOMAIN/vnc.html?autoconnect=1&resize=scale&reconnect=1" force
    setenv "$f" LINK_FR24 "https://fr24.$DOMAIN" force
    setenv "$f" LINK_PIAWARE "https://piaware.$DOMAIN" force
    grep -qE '^CF_API_TOKEN=.+' "$f" || { echo "--domain needs CF_API_TOKEN (export it, sudo -E)" >&2; exit 1; }
  fi
  chmod 600 "$f"
fi

# ---- start
up() {
  say "Starting $1"
  (cd "$DEST/deploy/$1" && docker compose up -d --build --remove-orphans)
}
[[ $ROLE != node ]] && up hub
[[ $ROLE != hub ]] && up node

say "Done"
[[ $ROLE != node ]] && echo "Console:  http://$IP/"
[[ $ROLE != hub ]] && { echo "Dongles:"; dongles; }
true
