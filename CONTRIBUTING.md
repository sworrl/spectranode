# Contributing to SpectraNode

Pull requests and bug reports are welcome.

## Local workflow

SpectraNode targets Linux (Debian 12/13, Raspberry Pi OS 64-bit, or Proxmox VM/LXC) because several packages talk directly to Linux sysfs, `usbfs`, and `statfs`.

```sh
go build ./...
go vet ./...
go test ./...
```

On Windows or macOS, cross-compile Linux packages with `GOOS=linux GOARCH=amd64 go build ./...`.

## Guidelines

- Keep all custom Go services CGO-free so static binaries stay portable across `amd64` and `arm64`.
- Run `go test` on any package you touch and add tests for parser, DSP, or scheduler changes.
- Never commit personal coordinates, callsigns, LAN IPs, API tokens, `.env` files, or captured audio/IQ clips.
- Keep `README.md` and `deploy/*/.env.example` in sync when adding environment variables.
