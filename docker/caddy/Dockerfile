# Caddy (upstream, unmodified) with the Cloudflare DNS plugin, so the hub can
# get a real Let's Encrypt certificate by DNS-01 without any inbound port.
FROM caddy:2.10-builder AS build
RUN xcaddy build --with github.com/caddy-dns/cloudflare

FROM caddy:2.10
COPY --from=build /usr/bin/caddy /usr/bin/caddy
