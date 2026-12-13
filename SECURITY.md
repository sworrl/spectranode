# Security Policy

## Scope

SpectraNode is built to run on a private LAN behind a firewall or WireGuard/Tailscale tunnel. Services such as `spectranode-usbctl`, `scanner`, and `console` assume trusted LAN callers unless placed behind Caddy with authentication or IP allowlists.

## Reporting a vulnerability

If you find a security issue (for example, an auth bypass in `cmd/usbctl`, command injection in decoder arguments, or a transmit gate bypass in `cmd/js8-bridge`), please open a private security advisory on GitHub rather than a public issue.

## Operational notes

- Keep `JS8_TX_ENABLED=false` unless you hold a valid amateur radio license for the configured frequency bands.
- Restrict `USBCTL_ALLOW` in `/etc/spectranode/usbctl.env` to the exact IP of the SpectraNode VM and use a 32+ character random `USBCTL_TOKEN`.
- Do not expose `console`, `scanner`, `noVNC`, or `usbctl` directly to the public internet.
