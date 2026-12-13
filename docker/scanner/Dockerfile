# Scanner + frequency database (context = repo root).
#   docker build -f docker/scanner/Dockerfile --target scanner .
# Our code is Go; rtl_tcp/rtl_power/rtl_test are upstream rtl-sdr-blog, and
# readsb (1090), dump978-fa (978 UAT), rtl_433 (ISM sensors) and rtlamr
# (ERT meters, Go) are upstream decoders, all unmodified.

FROM golang:1.26-alpine3.23 AS gobuild
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
# two compile jobs at most: the VM streams three dongles while it builds
ENV GOMAXPROCS=2 GOFLAGS=-p=2
COPY . .
ARG TARGETOS TARGETARCH
RUN mkdir /tmp/rtlamr && cd /tmp/rtlamr && go mod init rtlamr-build >/dev/null 2>&1 \
 && go get github.com/bemasher/rtlamr@v0.9.5 \
 && CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags='-s -w' -o /out-rtlamr github.com/bemasher/rtlamr
RUN for s in scanner freqdb; do \
      CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
      go build -trimpath -ldflags='-s -w' -o /out/$s ./cmd/$s || exit 1; \
    done

FROM alpine:3.23 AS rtlsdr
RUN apk add --no-cache build-base cmake git libusb-dev
RUN git clone --depth 1 --branch v1.3.6 https://github.com/rtlsdrblog/rtl-sdr-blog /rtl \
 && cmake -S /rtl -B /rtl/build -DINSTALL_UDEV_RULES=OFF -DDETACH_KERNEL_DRIVER=ON \
 && cmake --build /rtl/build -j"$(nproc)" \
 && cmake --install /rtl/build --prefix /opt/rtl

# ADS-B task: readsb, built against the same librtlsdr.
FROM alpine:3.23 AS readsb
RUN apk add --no-cache build-base git pkgconf zlib-dev zstd-dev ncurses-dev libusb-dev
COPY --from=rtlsdr /opt/rtl /opt/rtl
ARG READSB_REF=v3.16.17
RUN git clone --depth 1 --branch $READSB_REF https://github.com/wiedehopf/readsb /readsb \
 && cd /readsb && PKG_CONFIG_PATH=/opt/rtl/lib/pkgconfig make -j2 RTLSDR=yes \
      RTLSDR_PREFIX=/opt/rtl DISABLE_INTERACTIVE=yes \
 && cp readsb /readsb.bin

# Sensors duty: rtl_433 (weather stations and other ISM sensors), upstream.
FROM alpine:3.23 AS rtl433
RUN apk add --no-cache build-base cmake git pkgconf libusb-dev
COPY --from=rtlsdr /opt/rtl /opt/rtl
ARG RTL433_REF=25.12
RUN git clone --depth 1 --branch $RTL433_REF https://github.com/merbanan/rtl_433 /rtl_433 \
 && PKG_CONFIG_PATH=/opt/rtl/lib/pkgconfig cmake -S /rtl_433 -B /rtl_433/build -DCMAKE_PREFIX_PATH=/opt/rtl \
      -DENABLE_SOAPYSDR=OFF -DENABLE_OPENSSL=OFF -DBUILD_TESTING=OFF \
 && cmake --build /rtl_433/build -j2 \
 && cp /rtl_433/build/src/rtl_433 /rtl_433.bin

# UAT task: FlightAware's dump978-fa, reading samples from stdin.
FROM alpine:3.23 AS dump978
RUN apk add --no-cache build-base git boost-dev soapy-sdr-dev
ARG DUMP978_REF=v11.1
RUN git clone --depth 1 --branch $DUMP978_REF https://github.com/flightaware/dump978 /dump978 \
 && cd /dump978 && make -j2 dump978-fa \
 && cp dump978-fa /dump978.bin

# Digital voice metadata: DSD-FME (ISC) with lwvmobile's mbelib (ISC;
# ambe_tones branch, which DSD-FME requires). Pinned commits: DSD-FME has
# no release tags. Pulse and ncurses are hard build deps upstream; it
# reads WAV files here and never opens a sound device (-o null).
FROM alpine:3.23 AS dsdfme
RUN apk add --no-cache build-base cmake git pkgconf libsndfile-dev pulseaudio-dev ncurses-dev
ARG MBELIB_REF=30dc79074ca022366a27d705b8023011d9600339
ARG DSDFME_REF=587181f4dea29f1ce73758f7f0e6f940b5c5a028
RUN mkdir /mbelib && cd /mbelib && git init -q && git fetch -q --depth 1 https://github.com/lwvmobile/mbelib $MBELIB_REF \
 && git checkout -q FETCH_HEAD && cmake -S . -B build -DCMAKE_INSTALL_PREFIX=/usr -DCMAKE_BUILD_TYPE=Release \
 && cmake --build build -j2 && cmake --install build \
 && mkdir /dsd && cd /dsd && git init -q && git fetch -q --depth 1 https://github.com/lwvmobile/dsd-fme $DSDFME_REF \
 && git checkout -q FETCH_HEAD && cmake -S . -B build -DCMAKE_BUILD_TYPE=Release -DCOLORS=OFF -DCOLORSLOGS=OFF \
 && cmake --build build -j2 && cp build/dsd-fme /dsd-fme.bin && mkdir /mbe && cp -a /usr/lib/libmbe.so* /mbe/

# Pagers, packet and tones: multimon-ng (GPL-2.0), with gen-ng for tests.
FROM alpine:3.23 AS multimon
RUN apk add --no-cache build-base cmake git
ARG MULTIMON_REF=1.6.1
RUN git clone -q --depth 1 --branch $MULTIMON_REF https://github.com/EliasOenal/multimon-ng /mm \
 && cmake -S /mm -B /mm/build -DCMAKE_BUILD_TYPE=Release -DX11_SUPPORT=OFF -DPULSE_AUDIO_SUPPORT=OFF \
 && cmake --build /mm/build -j2 && cp /mm/build/multimon-ng /multimon-ng.bin && cp /mm/build/gen-ng /gen-ng.bin

# APRS / AX.25: Dire Wolf's atest (GPL-2.0), the file decoder; ALSA is
# only needed to configure the build, atest itself doesn't use it.
FROM alpine:3.23 AS direwolf
RUN apk add --no-cache build-base cmake git alsa-lib-dev
ARG DIREWOLF_REF=1.8.1
RUN git clone -q --depth 1 --branch $DIREWOLF_REF https://github.com/wb2osz/direwolf /dw \
 && cmake -S /dw -B /dw/build -DCMAKE_BUILD_TYPE=Release -DUNITTEST=OFF \
 && cmake --build /dw/build -j2 --target atest gen_packets \
 && cp /dw/build/src/atest /atest.bin && cp /dw/build/src/gen_packets /gen_packets.bin

FROM alpine:3.23 AS scanner
RUN apk add --no-cache libusb ca-certificates tzdata zlib zstd-libs ncurses-libs \
      boost-program_options boost-system boost-regex boost-filesystem soapy-sdr-libs
COPY --from=rtlsdr /opt/rtl/bin/rtl_tcp /opt/rtl/bin/rtl_power /opt/rtl/bin/rtl_test /opt/rtl/bin/rtl_eeprom /usr/local/bin/
COPY --from=rtlsdr /opt/rtl/lib/ /usr/local/lib/
COPY --from=readsb /readsb.bin /usr/local/bin/readsb
COPY --from=dump978 /dump978.bin /usr/local/bin/dump978-fa
COPY --from=rtl433 /rtl_433.bin /usr/local/bin/rtl_433
COPY --from=gobuild /out-rtlamr /usr/local/bin/rtlamr
RUN apk add --no-cache libsndfile libpulse ncurses-libs
# FLAC for finished clips (internal/lossless).
RUN apk add --no-cache flac=1.4.3-r2
COPY --from=dsdfme /dsd-fme.bin /usr/local/bin/dsd-fme
COPY --from=dsdfme /mbe/ /usr/local/lib/
COPY --from=multimon /multimon-ng.bin /usr/local/bin/multimon-ng
COPY --from=direwolf /atest.bin /usr/local/bin/atest
COPY --from=gobuild /out/scanner /out/freqdb /usr/local/bin/
ENV LD_LIBRARY_PATH=/usr/local/lib DATA_DIR=/data
VOLUME /data
EXPOSE 8080
HEALTHCHECK --interval=60s --timeout=5s CMD wget -qO- http://127.0.0.1:8080/healthz || exit 1
ENTRYPOINT ["/usr/local/bin/scanner"]
