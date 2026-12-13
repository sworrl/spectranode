#!/bin/sh
# Process supervisor for the JS8Call RX container. Any core process dying
# takes the container down so Docker's restart policy brings it back clean.
set -eu

mkdir -p "$XDG_RUNTIME_DIR" && chmod 700 "$XDG_RUNTIME_DIR"
rm -f /tmp/.X1-lock

Xvfb :1 -screen 0 "${GEOMETRY}x24" -nolisten tcp &
sleep 1
openbox &

pulseaudio --daemonize=no --exit-idle-time=-1 --disallow-exit -n \
  --load=module-native-protocol-unix \
  --load="module-null-sink sink_name=sdr rate=48000 sink_properties=device.description=SDR" \
  --load=module-always-sink &
until pactl info >/dev/null 2>&1; do sleep 0.5; done
pactl set-default-sink sdr
pactl set-default-source sdr.monitor

# Optional transceiver. RIG_ALSA_CARD is the ALSA card name of the rig's USB
# codec (`aplay -l`: IC-7300/IC-705 show as "CODEC"; DigiRig as "Device").
if [ -n "${RIG_ALSA_CARD:-}" ]; then
  pactl load-module module-alsa-source device="hw:CARD=${RIG_ALSA_CARD}" source_name=rig_in \
    source_properties=device.description=Rig-RX >/dev/null
  pactl load-module module-alsa-sink device="hw:CARD=${RIG_ALSA_CARD}" sink_name=rig_out \
    sink_properties=device.description=Rig-TX >/dev/null
  echo "rig audio: rig_in / rig_out on ALSA card ${RIG_ALSA_CARD}" >&2
fi
# RIG_MODEL is a Hamlib model number (`rigctl -l`): IC-7300 3073, IC-705 3085,
# FT-891 1036, Xiegu G90 3088. In JS8Call pick "Hamlib NET rigctl", 127.0.0.1:4532.
if [ -n "${RIG_MODEL:-}" ]; then
  (
    while true; do
      rigctld -m "$RIG_MODEL" -r "${RIG_DEVICE:-/dev/ttyUSB0}" -s "${RIG_BAUD:-19200}" \
        -T 0.0.0.0 -t 4532 ${RIG_EXTRA_ARGS:-} || true
      echo "rigctld exited; restarting in 5s" >&2
      sleep 5
    done
  ) &
fi

# Audio from hf-audio: reconnect forever (roof node may reboot / WiFi drop).
(
  while true; do
    socat -u "TCP:${HF_AUDIO_ADDR},connect-timeout=10" STDOUT \
      | pacat --playback -d sdr --raw --format=s16le --channels=1 --rate="$HF_RATE" --latency-msec=300 \
      || true
    echo "hf-audio stream from ${HF_AUDIO_ADDR} ended; reconnecting in 5s" >&2
    sleep 5
  done
) &

if [ -n "${VNC_PASSWORD:-}" ]; then
  x11vnc -storepasswd "$VNC_PASSWORD" "$XDG_RUNTIME_DIR/vncpass" >/dev/null
  VNC_AUTH="-rfbauth $XDG_RUNTIME_DIR/vncpass"
else
  echo "WARNING: VNC_PASSWORD unset; JS8Call GUI is open to anyone who can reach port 6080" >&2
  VNC_AUTH="-nopw"
fi
# shellcheck disable=SC2086
x11vnc -display :1 -forever -shared -localhost -rfbport 5900 -quiet $VNC_AUTH &
websockify --web /usr/share/novnc 6080 localhost:5900 &

# JS8Call itself; restart it if it's closed from the GUI.
while true; do
  js8call || true
  echo "js8call exited; restarting in 3s" >&2
  sleep 3
done
