# JS8Call (upstream Debian package) running headless:
#   Xvfb + openbox  → JS8Call GUI, viewable at http://hub:6080/vnc.html (noVNC)
#   PulseAudio null sink "sdr" ← raw audio from hf-audio on the roof node (RX only)
#   optional rig: rigctld (Hamlib) on :4532 for CAT/PTT, and the rig's USB
#   sound card as PulseAudio "rig_in"/"rig_out" — see docker-compose.rig.yml.
# Without a rig attached there is no transmit path at all.
FROM debian:trixie-slim
RUN apt-get update \
 && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
      js8call libqt5multimedia5-plugins \
      xvfb openbox x11vnc novnc websockify \
      pulseaudio pulseaudio-utils socat libhamlib-utils alsa-utils \
      fonts-dejavu-core ca-certificates tini procps \
 && rm -rf /var/lib/apt/lists/* \
 && useradd -m -u 1000 -G audio,dialout js8
COPY entrypoint.sh /usr/local/bin/entrypoint.sh
USER js8
ENV DISPLAY=:1 XDG_RUNTIME_DIR=/tmp/runtime-js8 \
    HF_AUDIO_ADDR=roof:7355 HF_RATE=12000 GEOMETRY=1400x900
VOLUME ["/home/js8/.config", "/home/js8/.local/share/JS8Call"]
EXPOSE 2442 4532 6080
ENTRYPOINT ["/usr/bin/tini", "--", "/usr/local/bin/entrypoint.sh"]
