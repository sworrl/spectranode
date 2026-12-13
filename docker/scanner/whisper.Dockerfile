# whisper.cpp speech-to-text server (upstream, unmodified) for scanner clips.
# Runs on the hub: a Pi 3B is far too slow for it.
FROM debian:trixie-slim AS build
RUN apt-get update && apt-get install -y --no-install-recommends build-essential cmake git ca-certificates \
 && rm -rf /var/lib/apt/lists/*
RUN git clone --depth 1 --branch v1.8.7 https://github.com/ggml-org/whisper.cpp /w \
 && cmake -S /w -B /w/build -DCMAKE_BUILD_TYPE=Release -DBUILD_SHARED_LIBS=OFF -DGGML_NATIVE=OFF \
      -DWHISPER_BUILD_TESTS=OFF -DWHISPER_BUILD_EXAMPLES=ON \
 && cmake --build /w/build -j"$(nproc)" --target whisper-server

FROM debian:trixie-slim
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates curl libgomp1 \
 && rm -rf /var/lib/apt/lists/* && useradd -r -m whisper && mkdir /models && chown whisper /models
COPY --from=build /w/build/bin/whisper-server /usr/local/bin/whisper-server
USER whisper
VOLUME /models
EXPOSE 8080
ENV WHISPER_MODEL=base.en WHISPER_THREADS=3
# Fetch the model once into the volume, then serve POST /inference.
ENTRYPOINT ["/bin/sh", "-c", "m=/models/ggml-$WHISPER_MODEL.bin; [ -s \"$m\" ] || curl -fL --retry 3 -o \"$m.part\" \"https://huggingface.co/ggerganov/whisper.cpp/resolve/main/ggml-$WHISPER_MODEL.bin\" && mv \"$m.part\" \"$m\"; exec whisper-server -m \"$m\" --host 0.0.0.0 --port 8080 -t \"$WHISPER_THREADS\" --language en"]
