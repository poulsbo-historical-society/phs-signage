# PHS Signage System — Specification

**Status:** Draft  
**Repository:** `phs-signage`  
**Scope:** Raspberry Pi–based museum video/slideshow players with optional centralized management

## 1. Purpose

Build a reliable, remotely manageable signage system for a small museum with approximately four displays.

Each Raspberry Pi player must operate autonomously, continue playback without network or controller access, and expose local management interfaces. A central controller may be added to simplify fleet-wide media distribution, playlist assignment, and monitoring.

## 2. Design Principles

1. **Player autonomy** — A player must boot, play, and be locally managed without the controller.
2. **Local playback** — Media is downloaded to and played from local storage; normal playback must not depend on streaming.
3. **Desired-state operation** — Management defines what a player should be doing; the player reconciles toward that state.
4. **Safe failure** — Network, controller, update, or download failures must not interrupt the currently active program.
5. **Reproducibility** — Players are built from stock Raspberry Pi OS using version-controlled provisioning.
6. **Simple operations** — Non-technical museum staff must have a restricted interface that exposes only routine controls.
7. **Independent deployment** — Player, controller, and provisioning components share one repository but can be released independently.

## 3. Repository Layout

```text
phs-signage/
├── player/          # Pi-side application, API, and web interfaces
├── controller/      # Optional central management application
├── provisioning/   # Stock Pi OS -> signage appliance
├── shared/          # Protocol schemas and shared types
├── scripts/         # Development/build/deployment helpers
└── docs/
```

## 4. System Architecture

```text
                    ┌──────────────────────┐
                    │      Controller      │
                    │      optional        │
                    └──────────┬───────────┘
                               │ desired state
                               ▼
┌──────────────────────────────────────────────────┐
│                    Player                        │
│                                                  │
│  Admin UI ─┐                                     │
│  Simple UI ├─> Local API ─> Player Service ─> mpv│
│ Controller ┘          │                          │
│                       ├─ Media Manager            │
│                       └─ System/Health Manager    │
└──────────────────────────────────────────────────┘
                               │
                               ▼
                         HDMI display
```

---


# 4A. Implementation Stack

The initial implementation stack is standardized as follows.

## 4A.1 Language

The player and controller applications MUST be implemented in Go.

Shared player/controller protocol types SHOULD be defined in a common Go package within the monorepo.

The player and controller MUST remain independently buildable and deployable.

## 4A.2 Player Deployment Model

The player SHOULD be distributed as a single compiled `arm64` Go binary with embedded web assets where practical.

A typical installation SHOULD consist primarily of:

```text
/usr/local/bin/phs-player
/etc/phs-player/
/var/lib/phs-player/
```

The player MUST NOT require a Python, Node.js, or similar application runtime in production.

## 4A.3 Playback Integration

`mpv` MUST run as a separate supervised process.

The Go player SHOULD control `mpv` using its JSON IPC interface over a local Unix socket.

The player application SHOULD be able to restart or replace the `mpv` process independently of the main player service.

## 4A.4 Web Interfaces

The initial Player Admin UI and Simple Mode UI SHOULD use server-rendered HTML.

The implementation MAY use Go `html/template`, HTMX, or modest vanilla JavaScript where interactive behavior is useful.

A standalone SPA framework is NOT required for the initial player implementation.

Static web assets and templates SHOULD be embedded in the Go binary where practical.

The controller MAY adopt a richer frontend architecture later if fleet-management requirements justify it, while retaining the Go backend/API.

## 4A.5 Persistence

SQLite SHOULD be used for local structured persistence where persistence beyond simple configuration files is required.

The player SHOULD avoid introducing an external database service.

The controller MAY use SQLite initially and MAY migrate to PostgreSQL or another database later if operational requirements justify it.


# 5. Player Specification

## 5.1 Responsibilities

The player owns:

- local media storage;
- playlist/program configuration;
- playback through `mpv`;
- recovery after reboot or application failure;
- local Admin and Simple Mode web interfaces;
- local API;
- health/status reporting;
- optional synchronization with a controller.

## 5.2 Functional Requirements

### P-001 — Automatic startup
After power-on, the player MUST automatically start the player service and resume its assigned program without manual login.

### P-002 — Offline playback
The player MUST continue the currently active program indefinitely if network or controller connectivity is lost.

### P-003 — Local media
Active media MUST be played from local storage.

### P-004 — Atomic program activation
New media/program revisions MUST be fully downloaded and validated before activation.

A failed or incomplete update MUST leave the previous active revision intact.

### P-005 — Playback
The player MUST support:

- video files;
- image/slideshow items with configurable duration;
- ordered playlists;
- looping programs.

### P-006 — Admin UI
Each player MUST expose a local Admin interface capable of:

- showing current playback state;
- managing local media;
- editing/selecting the active playlist;
- starting/stopping/restarting playback;
- viewing health and diagnostics;
- restarting the player service;
- rebooting the device;
- viewing software/version information.

### P-007 — Simple Mode UI
Each player MUST expose a restricted operator interface.

Simple Mode SHOULD support only routine museum operations, including:

- view current program/playback;
- choose from approved programs/media;
- apply a program change;
- restart the current program;
- optionally pause/resume playback.

Simple Mode MUST NOT expose destructive or system-administration controls.

### P-008 — Health
The player MUST expose at minimum:

- application status;
- current media/program;
- uptime;
- disk usage;
- software version;
- network state;
- last controller contact, when configured.

Temperature and display/HDMI status SHOULD be exposed where practical.

### P-009 — Recovery
The player service MUST be supervised by `systemd` and automatically restarted after unexpected termination.

### P-010 — Configuration persistence
Player identity and active program state MUST survive reboot.

## 5.3 Player Storage

Recommended logical layout:

```text
/var/lib/phs-player/
├── media/
├── active/
├── staging/
└── state/
```

`active/` represents the currently valid program revision.

`staging/` contains incomplete or pending revisions and MUST never be used for normal playback.

## 5.4 Playback Engine

`mpv` is the required initial playback engine.

The Go player MUST control `mpv` as a separate supervised subprocess using its JSON IPC interface over a local Unix socket rather than embedding playback logic directly into the web application.

## 5.5 Media Library Model

Each player maintains a local media library used for playback.

Media acquisition MAY occur through:

- local Admin UI upload;
- synchronization from a central controller/repository;
- future import mechanisms such as removable storage.

All acquisition paths MUST converge on the same local media-library abstraction.

Media assets SHOULD be treated as immutable and identified independently from their display filename. At minimum, each asset SHOULD include:

```json
{
  "id": "asset_01J...",
  "name": "Logging in Poulsbo.mp4",
  "size": 183746283,
  "sha256": "abc123...",
  "content_type": "video/mp4"
}
```

Programs/playlists SHOULD reference asset IDs rather than filesystem paths or filenames.

When a controller is configured, the controller's media repository is the authoritative upstream source and the player's local media library acts as a cache.

The player SHOULD:

1. determine the assets required by its desired program;
2. compare them with its local media index;
3. download only missing or invalid assets;
4. stage downloads outside the active program;
5. verify size/checksum before use;
6. activate the new program only after all required assets are valid;
7. optionally garbage-collect unused local assets according to a defined retention policy.

The player MUST continue using its existing local assets if the upstream repository is unavailable.

---

# 6. Provisioning Specification

## 6.1 Purpose

Provisioning transforms a supported stock Raspberry Pi OS Lite 64-bit installation into a PHS player appliance.

A custom Raspberry Pi OS fork/image is NOT required for the initial system.

## 6.2 Requirements

### O-001 — Repeatability
Provisioning MUST be version controlled and safe to run on a newly installed supported Raspberry Pi OS system.

### O-002 — Idempotence
Provisioning SHOULD be idempotent where practical.

### O-003 — Installed components
Provisioning MUST configure:

- required OS packages;
- `mpv`;
- player application/runtime;
- dedicated service account;
- filesystem directories and permissions;
- `systemd` services;
- automatic player startup;
- logging and log rotation.

### O-004 — Device identity
Provisioning MUST allow a unique player name/ID to be assigned.

Example:

```bash
sudo ./provisioning/install.sh --name front-gallery
```

### O-005 — Upgrades
The resulting appliance MUST have a defined mechanism for upgrading the player software without reflashing the OS.

### O-006 — Power-loss hardening
The production configuration SHOULD minimize filesystem corruption risk.

A read-only/overlay root filesystem MAY be introduced after the development workflow is stable.

---

# 7. Controller Specification

The controller is optional and MUST NOT be required for player operation.

## 7.1 Responsibilities

The controller MAY provide:

- fleet dashboard;
- central media library;
- playlist/program management;
- assignment of programs to players;
- media distribution;
- software/version visibility;
- player health monitoring;
- centralized Admin and Simple Mode interfaces.

## 7.2 Media Repository

The controller SHOULD provide a canonical media repository.

The repository owns the authoritative copy and metadata for centrally managed media assets. Player nodes download required assets from this repository and retain local copies for playback.

The repository implementation MAY initially use ordinary filesystem storage plus application metadata. Its storage backend SHOULD remain abstract enough to allow future use of NAS, object storage, or similar systems without changing the player protocol.

The controller and repository MAY be deployed as one application, but their responsibilities SHOULD remain logically separate.

## 7.3 Functional Requirements

### C-001 — Desired state
The controller MUST represent each player's desired program/configuration as a versioned desired state.

### C-002 — Observed state
Players MUST be able to report their observed state independently of desired state.

### C-003 — Pull reconciliation
Players SHOULD poll/reconcile with the controller rather than requiring inbound control connections from the controller.

### C-004 — Offline tolerance
Failure or unavailability of the controller MUST NOT interrupt player playback.

### C-005 — Media deployment
The controller SHOULD allow media to be uploaded once and assigned to one or more players.

### C-006 — Fleet dashboard
The controller SHOULD show:

- player online/offline status;
- current program/media;
- desired vs. active revision;
- player software version;
- last contact time;
- basic health information.

### C-007 — Central Simple Mode
The controller SHOULD eventually expose a simplified museum-wide operator interface suitable for non-technical staff.

---

# 8. Player ↔ Controller Protocol

The protocol MUST distinguish:

- **desired state** — what the controller wants;
- **observed state** — what the player is actually doing.

Example desired state:

```json
{
  "player_id": "front-gallery",
  "revision": 47,
  "program": {
    "items": [
      {
        "type": "video",
        "media_id": "norwegian-immigration",
        "sha256": "..."
      }
    ]
  }
}
```

A player MUST NOT activate revision `47` until all required assets have been downloaded and validated.

Protocol schemas SHOULD live under `shared/` and be versioned.

---

# 9. Security

For the initial trusted museum LAN deployment:

- Admin and Simple Mode MUST be logically separated.
- Destructive/system operations MUST require Admin privileges.
- Remote controller communication SHOULD use authenticated HTTPS.
- Secrets MUST NOT be embedded in source control.

Internet-exposed player management is OUT OF SCOPE for the initial release.

Remote administration from outside the museum SHOULD use a VPN or equivalent private network.

---

# 10. Non-Goals

The initial project does NOT need to support:

- cloud-hosted SaaS operation;
- arbitrary public internet access;
- synchronized multi-screen video walls;
- DRM-protected streaming services;
- live video streaming;
- hundreds of players;
- a custom Linux distribution;
- multiple production application runtimes on player nodes;
- complex enterprise role-based access control.

---

# 11. Initial Delivery Milestones

## M1 — Standalone Player

Complete when a freshly provisioned Pi can:

- boot unattended;
- launch the player automatically;
- play a local looping video/program;
- recover playback after reboot;
- expose Admin UI;
- expose Simple Mode UI.

## M2 — Reliable Media Management

Complete when the player supports:

- media upload/import;
- playlists/programs;
- atomic staging and activation;
- diagnostics and health reporting;
- safe failure during incomplete updates.

## M3 — Reproducible Appliance

Complete when:

- a stock Pi OS installation can be provisioned with one documented command/process;
- configuration is version-controlled;
- another Pi can be recreated without copying an existing disk image.

## M4 — Controller Protocol

Complete when:

- desired-state and observed-state schemas are defined;
- a standalone player can reconcile against a test/mock controller;
- controller loss has no effect on active playback.

## M5 — Central Controller

Complete when an administrator can:

- see all players;
- upload media once;
- define a program;
- assign it to a player;
- observe successful deployment and activation.

---

# 12. Definition of Done

A production player is considered healthy when:

1. it automatically reaches playback after power-on;
2. loss of LAN/controller does not stop playback;
3. unexpected player-process termination is automatically recovered;
4. a failed content deployment cannot corrupt the active program;
5. both Admin and Simple Mode interfaces remain available locally;
6. the system can be reproduced from stock Raspberry Pi OS plus this repository.
