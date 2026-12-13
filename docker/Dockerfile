# Multi-target build for every SpectraNode Go service (context = repo root).
#   docker build -f docker/Dockerfile --target <service> .
# Targets: iss-sstv, hf-audio (need rtl_fm), js8-bridge, node-agent, console, sat-tracker, loranode.

# ---- Go build: static, CGO-free binaries --------------------------------
FROM golang:1.26-alpine3.23 AS gobuild
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ENV GOMAXPROCS=2 GOFLAGS=-p=2
ARG TARGETOS TARGETARCH
RUN for s in iss-sstv hf-audio js8-bridge node-agent console sat-tracker loranode; do \
      CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
      go build -trimpath -ldflags='-s -w' -o /out/$s ./cmd/$s || exit 1; \
    done

# ---- rtl_fm from the RTL-SDR Blog fork (upstream C; needed for V4 dongles)
FROM alpine:3.23 AS rtlsdr
RUN apk add --no-cache build-base cmake git libusb-dev
RUN git clone --depth 1 --branch v1.3.6 https://github.com/rtlsdrblog/rtl-sdr-blog /rtl \
 && cmake -S /rtl -B /rtl/build -DINSTALL_UDEV_RULES=OFF -DDETACH_KERNEL_DRIVER=ON \
 && cmake --build /rtl/build -j"$(nproc)" \
 && cmake --install /rtl/build --prefix /opt/rtl

# ---- js8-bridge: network only, nothing but the binary -------------------
FROM scratch AS js8-bridge
COPY --from=gobuild /out/js8-bridge /js8-bridge
USER 65534:65534
ENTRYPOINT ["/js8-bridge"]

# ---- loranode: a Heltec V3 LoRa board on USB serial (firmware/heltec-v3) ---
FROM scratch AS loranode
COPY --from=gobuild /out/loranode /loranode
ENV DATA_DIR=/data
VOLUME /data
EXPOSE 8085
ENTRYPOINT ["/loranode"]

# ---- node-agent: reads /proc, /sys and gpsd -------------------------------
FROM scratch AS node-agent
COPY --from=gobuild /out/node-agent /node-agent
ENTRYPOINT ["/node-agent"]

# ---- offline aircraft data for the console (tar1090 + tar1090-db, GPL-3.0,
# wiedehopf and contributors): taken from the same pinned ultrafeeder image
# the station runs, so nothing is fetched from the internet at runtime.
FROM ghcr.io/sdr-enthusiasts/docker-adsb-ultrafeeder@sha256:2febecc764c4a06e47741da3feb772c87643a6028711a7b53fe4378a3fdfc7ca AS tar1090db
RUN set -e; T=/usr/local/share/tar1090; W=$T/html-webroot; mkdir -p /out/flags \
 && cp $T/aircraft.csv.gz $T/LICENSE /out/ \
 && cp $W/db-*/operators.js $W/db-*/icao_aircraft_types2.js $W/db-*/ranges.js /out/ \
 && cp $W/flags_*.js /out/flags.js && cp $W/markers_*.js /out/markers.js \
 && cp $W/flags/3x2/*.svg /out/flags/

# ---- tar1090 for the Aircraft tab's map: the same pinned webroot with
# SpectraNode's patch set and overlay (deploy/hub/tar1090/build.sh).
FROM alpine:3.23 AS tar1090web
RUN apk add --no-cache patch sed
COPY --from=tar1090db /usr/local/share/tar1090/html-webroot /web
COPY deploy/hub/tar1090 /src
RUN sh /src/build.sh /web /src

# ---- console: web UI, state in /data --------------------------------------
FROM alpine:3.23 AS console
COPY pointer /usr/share/spectranode/pointer
RUN apk add --no-cache ca-certificates tzdata && adduser -D -u 1000 console \
 && mkdir /data && chown console /data
# Lossless re-packing of cached tiles, photos and pass images (internal/lossless).
RUN apk add --no-cache oxipng=9.1.5-r0 libjpeg-turbo-utils=3.1.2-r0 libwebp-tools=1.6.0-r0
COPY --from=gobuild /out/console /usr/local/bin/console
COPY --from=tar1090db /out /usr/share/spectranode/tar1090
COPY --from=tar1090web /web /usr/share/spectranode/tar1090-web
COPY docs /usr/share/spectranode/guide
USER console
VOLUME /data
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/console"]

# ---- sat-tracker: SGP4 for many satellites; CA certs for TLE feeds --------
FROM alpine:3.23 AS sat-tracker
RUN apk add --no-cache ca-certificates tzdata && adduser -D -u 1000 sats \
 && mkdir /data && chown sats /data
COPY --from=gobuild /out/sat-tracker /usr/local/bin/sat-tracker
USER sats
VOLUME /data
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/sat-tracker"]

# ---- hf-audio: rtl_fm USB demod for JS8 RX --------------------------------
FROM alpine:3.23 AS hf-audio
RUN apk add --no-cache libusb
COPY --from=rtlsdr /opt/rtl/bin/rtl_fm /usr/local/bin/
COPY --from=rtlsdr /opt/rtl/lib/ /usr/local/lib/
COPY --from=gobuild /out/hf-audio /usr/local/bin/hf-audio
ENV LD_LIBRARY_PATH=/usr/local/lib
EXPOSE 7355
ENTRYPOINT ["/usr/local/bin/hf-audio"]

# ---- iss-sstv: needs rtl_fm + libusb and CA certs for Celestrak --------
# rtl-sdr-blog tools again, built against glibc for the Debian-based recorder.
FROM debian:trixie-slim AS rtlsdr-deb
RUN apt-get update && apt-get install -y --no-install-recommends build-essential cmake git ca-certificates libusb-1.0-0-dev pkg-config \
 && rm -rf /var/lib/apt/lists/*
RUN git clone --depth 1 --branch v1.3.6 https://github.com/rtlsdrblog/rtl-sdr-blog /rtl \
 && cmake -S /rtl -B /rtl/build -DINSTALL_UDEV_RULES=OFF -DDETACH_KERNEL_DRIVER=ON \
 && cmake --build /rtl/build -j"$(nproc)" \
 && cmake --install /rtl/build --prefix /opt/rtl

# ---- iss-sstv: the pass recorder (ISS SSTV, Meteor LRPT, FM satellites) --
# Debian because SatDump (upstream, GPL-3, unmodified) is packaged there for
# amd64 and arm64; it decodes Meteor LRPT from the recorded IQ.
FROM debian:trixie-slim AS iss-sstv
RUN apt-get update && apt-get install -y --no-install-recommends satdump libusb-1.0-0 ca-certificates tzdata wget \
      flac=1.5.0+ds-2 webp=1.5.0-0.1 \
 && rm -rf /var/lib/apt/lists/*
COPY --from=rtlsdr-deb /opt/rtl/bin/rtl_fm /opt/rtl/bin/rtl_test /opt/rtl/bin/rtl_eeprom /opt/rtl/bin/rtl_power /opt/rtl/bin/rtl_sdr /usr/local/bin/
COPY --from=rtlsdr-deb /opt/rtl/lib/ /usr/local/lib/
COPY --from=gobuild /out/iss-sstv /usr/local/bin/iss-sstv
ENV LD_LIBRARY_PATH=/usr/local/lib DATA_DIR=/data
VOLUME /data
EXPOSE 8080
HEALTHCHECK --interval=60s --timeout=5s CMD wget -qO- http://127.0.0.1:8080/healthz || exit 1
ENTRYPOINT ["/usr/local/bin/iss-sstv"]
