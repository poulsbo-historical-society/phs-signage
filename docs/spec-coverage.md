# Specification coverage

Status of every requirement in [`SPEC.md`](../SPEC.md) as of the M1
implementation.

Legend: **Done** · **Partial** — implemented with a stated limit · **Deferred**
— intentionally out of scope for M1.

## 4A — Implementation stack

| Requirement | Status | Notes |
|---|---|---|
| 4A.1 Go, shared protocol package, independently buildable | Done | One module; `shared/protocol` holds the wire types. `player/cmd/phs-player` builds and versions independently of the future controller binary. |
| 4A.2 Single arm64 binary, embedded assets, `/usr/local/bin` + `/etc` + `/var/lib` | Done | `scripts/build.sh arm64` produces a 12 MB static binary with templates and assets embedded. No Python/Node runtime. |
| 4A.3 mpv as a supervised subprocess over JSON IPC on a Unix socket | Done | `playback.MPV` supervises the process with backoff; `mpvipc` speaks the protocol. mpv can be restarted independently of the service. |
| 4A.4 Server-rendered HTML, minimal JS, embedded assets | Done | `html/template`, two small vanilla scripts. Forms work with JavaScript disabled. |
| 4A.5 SQLite for local structured persistence, no external database | Done | `modernc.org/sqlite` (pure Go, so CGO stays off). Media bytes live on the filesystem; the database only indexes them. |

## 5 — Player

| ID | Requirement | Status | Notes |
|---|---|---|---|
| P-001 | Automatic startup, resume without login | Done | `systemd` unit + `resumeActiveProgram` on start. Verified by restarting the service and observing the same revision resume. |
| P-002 | Offline playback continues indefinitely | Done | Nothing in the playback path touches the network. Loss of network is reported as *degraded*, never an error. |
| P-003 | Media played from local storage | Done | Playback only ever receives absolute local paths from a verified revision. |
| P-004 | Atomic activation; failure leaves the previous revision intact | Done | Validate → write to `staging/` → fsync → rename → fsync directory. Covered by tests and verified live by removing an asset mid-flight. |
| P-005 | Videos, images with duration, ordered playlists, looping | Done | Per-item image durations; order and looping driven by the orchestrator. |
| P-006 | Admin UI: state, media, playlist, playback control, health, service restart, reboot, version | Done | Four pages. Service restart and reboot go through `system.Controller` and a narrow sudoers rule. |
| P-007 | Simple Mode: view, choose approved programs, apply, restart, pause | Done | `/simple`. Programs appear only when marked *operator visible*. A test asserts the page exposes no admin route. |
| P-008 | Health: status, program, uptime, disk, version, network, controller contact; temperature and HDMI where practical | Done | All of it, including CPU temperature and DRM connector status. Absent sources degrade quietly. |
| P-009 | Supervised by systemd, restarted after unexpected termination | Done | `Restart=always`, `StartLimitIntervalSec=0`. mpv is separately supervised inside the player, and the orchestrator re-establishes playback on `EventEngineUp`. |
| P-010 | Identity and active program survive reboot | Done | Identity in `/etc/phs-player/config.json`; active program in `active/revision.json`, which is self-contained. |
| 5.3 | `media/ active/ staging/ state/` layout; staging never played | Done | `config.Paths`. Nothing reads `staging/` for playback; stale entries are cleaned at startup. |
| 5.4 | mpv as separate supervised subprocess, not embedded | Done | See 4A.3. |
| 5.5 | Immutable content-addressed assets, ID-referenced programs, one library abstraction, verification, staged downloads, GC | Done for the local paths | `media.Library` is the single funnel; assets are SHA-256 addressed with size and digest verification, and `CollectGarbage` implements the retention hook. The download-from-controller path is M4. |

## 6 — Provisioning

| ID | Requirement | Status | Notes |
|---|---|---|---|
| O-001 | Version-controlled, safe on a fresh supported OS | Done | `provisioning/install.sh` from stock Raspberry Pi OS Lite 64-bit. |
| O-002 | Idempotent | Done | Every step checks current state; re-running upgrades the binary and preserves configuration and media. |
| O-003 | Packages, mpv, application, service account, directories, systemd, autostart, logging and rotation | Done | Includes a journald size cap to protect the SD card. |
| O-004 | Unique player name/ID assignable | Done | `--name`, with `--id` to override the derived identifier. |
| O-005 | Upgrade without reflashing | Done | `scripts/deploy.sh <host>` builds, installs atomically, restarts, and rolls back automatically if the new binary fails. Re-running `install.sh` does the same locally. |
| O-006 | Power-loss hardening; read-only root may come later | Partial | fsync-before-rename on every published file, atomic activation, and a bounded journal. A read-only/overlay root filesystem is explicitly left for after the development workflow settles, as the spec allows. |

## 7, 8 — Controller and protocol

| ID | Requirement | Status |
|---|---|---|
| C-001…C-007, §8 protocol | Deferred to M4/M5 | The types, the explicit-revision activation path and the observed-state report exist and are tested; the reconciliation loop and the controller application do not. See [`controller/README.md`](../controller/README.md). |

## 9 — Security

| Requirement | Status | Notes |
|---|---|---|
| Admin and Simple Mode logically separated | Done | Separate route trees and privilege levels; tests assert every destructive route returns 401 without credentials. |
| Destructive/system operations require Admin | Done | HTTP Basic against a PBKDF2 hash. Fails closed when unconfigured. |
| Authenticated HTTPS to a controller | Deferred | With the controller. `ControllerConfig` already carries a URL and token. |
| No secrets in source control | Done | Only a PBKDF2 hash is ever written, generated by `phs-player hash-password`; the config file is `0640` and excluded from the repository. |

Additionally, and beyond the spec: state-changing requests are rejected
cross-site via `Origin`/`Sec-Fetch-Site`, which closes off drive-by CSRF from
a staff member's browser without needing sessions.

The Admin UI's privileged operations were confirmed on hardware: rebooting the
device through `POST /api/v1/system/reboot` worked through the narrow sudoers
rule provisioning installs, and nothing else was granted.

## 11 — Milestones

| Milestone | Status |
|---|---|
| M1 Standalone Player | **Complete and verified on hardware** (Pi 4B, Raspberry Pi OS / Debian 13, player `almo`). Boots unattended, resumes its program after a reboot in ~12s, recovers from `kill -9` of both the service and mpv, exposes both interfaces, and drives a real HDMI display. |
| M2 Reliable Media Management | **Substantially complete.** Upload/import, programs, atomic staging and activation, diagnostics and safe failure are all implemented. Remaining M2 work is whatever emerges from real museum content. |
| M3 Reproducible Appliance | **Complete and verified.** One command provisioned a stock Raspberry Pi OS Lite 64-bit install end to end, including mpv, the service account, the unit and log rotation. |
| M4 Controller Protocol | Schemas defined and versioned; reconciliation against a mock controller is not built. |
| M5 Central Controller | Not started. |

## 12 — Definition of done

| # | Condition | Status |
|---|---|---|
| 1 | Reaches playback automatically after power-on | **Verified on hardware** — rebooted via the Admin UI, back and playing revision 1 unattended in ~12s |
| 2 | LAN/controller loss does not stop playback | Done — no network dependency in the playback path |
| 3 | Unexpected termination is recovered | **Verified on hardware** — `kill -9` of the service (systemd restarted it, program resumed) and of mpv (internal supervisor restarted it in 2s) |
| 4 | A failed deployment cannot corrupt the active program | Done — tested |
| 5 | Both interfaces remain available locally | Done — HTTP is independent of playback health |
| 6 | Reproducible from stock Pi OS plus this repository | **Verified on hardware** — provisioned from stock Raspberry Pi OS Lite 64-bit with one command |

## Known limits

- **Video output is verified; presentation tuning is empirical.** Frames reach
  an HDMI screen on a Pi 4B with `--vo=gpu --gpu-context=drm`, confirmed with a
  monitor attached. Two findings from that session are now baked into the
  default `mpv_args`. First, `--hwdec=auto-safe` is a no-op on this hardware:
  mpv walks its whitelist, fails to load CUDA and Vulkan, and decodes in
  software, which is ample up to 1080p. Second, without
  `--profile=fast --video-sync=display-resample`, standard-definition sources
  drift audibly out of sync and judder even though the decoder is nowhere near
  saturated. Whether those settings hold across every panel the museum uses is
  still a per-display question rather than a settled one.
- **A brief gap between items.** Playback order is driven from Go rather than
  from mpv's internal playlist, which is what makes per-item image durations
  and broken-file skipping possible. The cost is a short transition.
- **Activation verifies size, not digest, by default.** Ingest already
  verified the content, and re-hashing several gigabytes would delay startup
  by minutes on a Pi. Full re-hashing is available on demand from Diagnostics,
  and `Activator.DeepVerify` makes it the default if that trade is ever wrong.
- **No pagination anywhere.** Correct for four displays and a few dozen files;
  it would need revisiting at a much larger scale, which the spec's non-goals
  rule out.
