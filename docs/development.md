# Development

Development happens on an ordinary workstation. The Raspberry Pi is a
deployment target, not a development environment: you should not need one
until you are testing HDMI output, audio, boot behaviour or `systemd`.

## Requirements

- Go 1.24 or newer
- `mpv` (optional — see below)

Nothing else. No Docker, no Node.js, no Python.

## Running the player

```bash
scripts/dev.sh
```

That is `go run ./player/cmd/phs-player -dev`, which:

- puts all data under `./run` instead of `/var/lib/phs-player`
- listens on `127.0.0.1:8080`
- leaves the Admin UI open (no password) and logs a warning saying so
- disables reboot and service restart, since there is no unit to restart
- selects the playback engine automatically

Open <http://127.0.0.1:8080/> for Simple Mode and
<http://127.0.0.1:8080/admin> for the Admin UI.

Delete `./run` to start from nothing.

## Playback without mpv

If `mpv` is not on `PATH`, the player uses the **null engine**: playback is
simulated with timers, videos are pretended to last 15 seconds, and images
honour their configured duration. Everything else — the media library, program
activation, the orchestrator, both UIs, the API, health — behaves exactly as
it does in production, so most work needs no display at all.

The null engine is reported in health as a degraded condition so it can never
be mistaken for a working display.

With `mpv` installed, `-dev` uses it and opens a real window. To force one or
the other:

```bash
go run ./player/cmd/phs-player -dev -engine mpv
go run ./player/cmd/phs-player -dev -engine null
```

## Tests

```bash
go test ./...
go test -race ./...
```

The suite covers the parts where a mistake is expensive: atomic activation,
the orchestrator's advance/loop/skip/recover logic, mpv's IPC framing (against
a fake socket), content-addressed ingest, and the store. It does not need mpv,
a display or a network.

## Building

```bash
scripts/build.sh              # host architecture
scripts/build.sh arm64        # Raspberry Pi
scripts/build.sh arm64 amd64  # both
```

Binaries land in `dist/`. `CGO_ENABLED=0` throughout: the SQLite driver is
pure Go, so cross-compiling for the Pi needs no C toolchain, and the result is
a single static binary with the web assets embedded.

## Configuration

The player reads one JSON file, `/etc/phs-player/config.json` by default. To
see the effective configuration after flags and defaults are applied:

```bash
go run ./player/cmd/phs-player -dev -print-config
```

Secrets are redacted in that output. To generate an admin password hash:

```bash
go run ./player/cmd/phs-player hash-password
```

## Working on the web interfaces

Templates are in `player/internal/httpapi/templates/` and assets in
`player/internal/httpapi/static/`. Both are embedded with `go:embed`, so a
change needs a restart — `scripts/dev.sh` is fast enough that this is not
worth solving.

Server-rendered `html/template` with two small vanilla scripts, by design
(SPEC §4A.4). Forms use post/redirect/get and work with JavaScript disabled;
the scripts only add live status updates and confirmation prompts.

## Layout on disk

```text
run/data/            (or /var/lib/phs-player in production)
├── media/<ab>/<sha256>   content-addressed media files
├── active/revision.json  the program currently on the display
├── staging/              in-flight uploads and pending revisions, never played
└── state/player.db       SQLite: media index, programs, key/value state
```
