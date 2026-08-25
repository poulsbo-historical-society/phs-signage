# Player architecture

This describes how `phs-player` is put together and, more usefully, why the
boundaries fall where they do.

## Shape

```text
   Simple UI ─┐
   Admin UI   ├─> httpapi ─> app ─> playback.Orchestrator ─> playback.Engine ─> mpv
   local API ─┘             │                                   (or null)
                            ├─> media.Library ─┐
                            ├─> program.Activator ├─> store (SQLite) + data dirs
                            ├─> health.Collector ─┘
                            └─> system.Controller ─> systemctl
```

Every package below `app` is unaware of HTTP. Every package below
`playback.Orchestrator` is unaware of programs, media libraries or databases.
That is what lets the same operations be driven later by a controller
reconciliation loop with no handler logic to reuse.

## Packages

| Package | Responsibility |
|---|---|
| `shared/protocol` | Wire types shared with the future controller: assets, programs, desired state, observed state. Versioned, no behaviour. |
| `player/internal/config` | Load and validate the JSON configuration; resolve the on-disk layout. |
| `player/internal/store` | SQLite: media index, programs, key/value state. Migrations are append-only. |
| `player/internal/media` | The media library. Content-addressed storage, ingest, verification, garbage collection. |
| `player/internal/program` | Atomic activation of a program revision. |
| `player/internal/mpvipc` | mpv's JSON IPC protocol. Knows nothing about signage. |
| `player/internal/playback` | `Engine` (mpv, null) and `Orchestrator` (playlist policy). |
| `player/internal/health` | The diagnostic snapshot: disk, temperature, network, displays. |
| `player/internal/system` | The two privileged host operations, behind an interface. |
| `player/internal/auth` | PBKDF2 password hashing for the Admin credential. |
| `player/internal/app` | The Player Service: wires the above and exposes operations. |
| `player/internal/httpapi` | Routing, the two web interfaces, the JSON API. |

## Decisions worth knowing

**Playback order is driven from Go, not from mpv's playlist.** mpv is told to
show exactly one file at a time; the orchestrator advances on `end-file`. This
costs a brief transition between items, and buys exact knowledge of what is on
screen, per-item image durations that mpv's global
`--image-display-duration` cannot express, and the ability to skip a
broken file instead of letting mpv's own playlist logic decide.

**The active program lives in a file, not the database.** `active/revision.json`
is written to `staging/` and renamed into place, and it contains everything
needed to resume: the program, the resolved assets and their absolute paths.
The player can therefore come back after a reboot even if the database were
lost, and a failed activation cannot corrupt what is currently playing (P-004).

**Media is content-addressed.** Bytes are stored under their SHA-256 digest;
the filename is metadata. Uploading the same file twice stores it once, an
asset can be verified without trusting the index, and the future controller
download path is the same code as the upload path.

**The engine is an interface with a simulated implementation.** `null` is not
just a test double — it is how the entire application, including both web
interfaces, runs on a developer workstation with no mpv and no display.
Production configuration names `mpv` explicitly so that a missing mpv is a
loud startup failure rather than a silently blank screen; `auto` is for
development.

**Playback state transitions happen on one goroutine.** Every orchestrator
method posts a closure to `Run` and waits. There is no lock discipline to get
wrong between an operator pressing "next" and an item ending on its own.

**HTTP is independent of playback.** If playback is broken, the Admin UI is
exactly what someone needs, so the web server starts and keeps running even
when the engine fails.

**mpv's own output goes to the journal.** mpv writes diagnostics to stdout,
not stderr, and `--no-terminal` suppresses them entirely — so the obvious
flag combination makes a broken display look like silence. The player instead
passes `--no-input-terminal`, captures both streams, logs them with an `mpv:`
prefix, and keeps the last error line where health reporting can quote it.

## Failure handling

| Failure | Response |
|---|---|
| mpv exits or wedges | Supervisor restarts it with exponential backoff; the orchestrator reloads the current item on `EventEngineUp`, preserving a requested pause. |
| A media file will not play | The item is skipped. If every item fails to load, the player enters an error state and retries rather than spinning. |
| Every item ends the instant it loads | Treated as "nothing is reaching the screen", not as normal completion — otherwise a disconnected display spins the whole playlist several times a second forever. The program is parked with the engine's own error text, and retried on a backoff of 30s, 60s, then every 2 minutes, so it recovers unattended once the display comes back. |
| A video stalls | No position change for 30 seconds reloads the item. |
| An image outlives its duration | Advanced by the orchestrator after a 10-second grace period, in case the engine's end-of-file notification is lost. |
| Activation fails validation | Nothing is written; the previous revision keeps playing. |
| Upload interrupted | The partial file stays in `staging/` and is cleaned up on next start. Nothing is indexed. |
| Power loss mid-activation | The rename is atomic and both the file and its directory are fsynced; the player comes back on the old revision or the new one, never a mixture. |
| The player process dies | `systemd` restarts it (`Restart=always`), and it resumes the active program. |
| Network or controller lost | Nothing happens to playback. It is reported as degraded health, not an error. |

## What the controller will plug into

- `protocol.DesiredState` already carries a player ID, a monotonic revision, a
  program and the asset metadata needed to fetch and verify it.
- `program.Activator.ActivateExplicit` applies a controller-chosen revision
  number and refuses to go backwards.
- `media.Library.Ingest` is the single funnel every acquisition path uses, so
  a downloader only has to produce an `io.Reader`.
- `app.App.ObservedState` is already the full observed-state report.
- `config.ControllerConfig` and `health.Collector.LastControllerContact` are
  wired through and inert until a URL is configured.
