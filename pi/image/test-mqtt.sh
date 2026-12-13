#!/usr/bin/env bash
# MQTT end to end without touching the real hub: a throwaway mosquitto on
# its own Docker network, the image's toolkit daemon (in the qemu chroot)
# publishing to it, mosquitto_sub printing what arrives. Run on the VM host.
#
#   pi/image/test-mqtt.sh /var/tmp/sn-pi
set -euo pipefail
W=${1:-/var/tmp/sn-pi}
SRC=${SRC:-$W/src}
NET=sn-pi-mqtt-test
docker network create "$NET" >/dev/null
trap 'docker rm -f sn-pi-mq >/dev/null 2>&1; docker network rm "$NET" >/dev/null 2>&1' EXIT
docker run -d --rm --name sn-pi-mq --network "$NET" eclipse-mosquitto:2.0.22 \
  sh -c 'printf "listener 1883\nallow_anonymous true\n" > /tmp/m.conf; exec mosquitto -c /tmp/m.conf' >/dev/null
sleep 2
docker exec sn-pi-mq sh -c 'timeout 120 mosquitto_sub -v -t "spectranode/#"' > "$W/mqtt-capture.txt" &
sub=$!
docker run --rm --privileged --network "$NET" -e MQTT_TEST_URL=tcp://sn-pi-mq:1883 \
  -v "$W:/work" -v "$SRC:/src:ro" sn-pi-builder /src/pi/image/test-chroot.sh /work/work/sn.img | tail -12
kill $sub 2>/dev/null || true
echo "== received on the test broker:"
cat "$W/mqtt-capture.txt"
