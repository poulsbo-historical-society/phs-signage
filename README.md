# PHS Signage

Raspberry Pi–based video and slideshow players for a small museum, with an
optional central controller. See [`SPEC.md`](SPEC.md) for the full
specification.

**Current status: Milestone M1 (Standalone Player) is implemented and running
on hardware.** A provisioned Pi boots unattended, resumes its program after a
reboot, recovers from process failure, and serves both a full Admin interface
and a restricted Simple Mode interface. The controller (M4/M5) is not built
yet, but the protocol types and the player-side boundaries it needs are in
place.

Video output is confirmed on a Pi 4B with a monitor attached. Presentation
arguments are tuned per panel rather than settled; see
[docs/spec-coverage.md](docs/spec-coverage.md#known-limits).

## Repository layout

```text
phs-signage/
├── player/           Pi-side application: playback, local API, web interfaces
│   ├── cmd/phs-player/     the single binary
│   └── internal/           config, store, media, playback, program, http, ...
├── controller/       central management application (not yet implemented)
├── shared/protocol/  versioned player <-> controller wire types
├── provisioning/     stock Raspberry Pi OS -> signage appliance
├── scripts/          build, dev and deployment helpers
└── docs/             operations and development guides
```

## Quick start on a workstation

Requires Go 1.24 or newer. `mpv` is optional: without it the player runs with a
simulated engine so both web interfaces and the whole application still work.

```bash
scripts/dev.sh
```

Then open:

- Simple Mode — <http://127.0.0.1:8080/>
- Admin UI — <http://127.0.0.1:8080/admin>

Upload a video from the Media page, create a program, and put it on the
display. Data lives under `./run` and can be deleted at any time.

```bash
go test ./...                # run the test suite
scripts/build.sh arm64       # build the Raspberry Pi binary
```

## Provisioning a Raspberry Pi

From a fresh Raspberry Pi OS Lite (64-bit) install:

```bash
git clone <this-repo> phs-signage
cd phs-signage
sudo ./provisioning/install.sh --name front-gallery
```

The script installs mpv, creates the service account and directories, writes
the configuration, installs the `systemd` unit, and starts the player. It is
safe to re-run.

To upgrade an existing player from a workstation:

```bash
scripts/deploy.sh front-gallery.local
```

## Documentation

- [docs/development.md](docs/development.md) — running and testing on a workstation
- [docs/operations.md](docs/operations.md) — provisioning, upgrading and troubleshooting a Pi
- [docs/architecture.md](docs/architecture.md) — how the player is put together and why
- [docs/api.md](docs/api.md) — the local HTTP API
- [docs/spec-coverage.md](docs/spec-coverage.md) — requirement-by-requirement status
