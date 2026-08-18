# Controller

The central controller is **not implemented yet**. It is optional by design:
SPEC §7 requires that a player operates fully without it, and the player
currently does.

This directory is a placeholder so the repository layout matches SPEC §3 and
so it is obvious where the controller goes.

## What already exists for it

The player side of the boundary is built and tested:

- [`shared/protocol`](../shared/protocol) defines the versioned wire types:
  `DesiredState` (what the controller wants), `ObservedState` (what a player
  reports), and the `Asset`/`Program` model both sides agree on.
- `program.Activator.ActivateExplicit` applies a controller-chosen revision
  number, refuses to move backwards, and activates atomically — a player will
  not switch to revision 47 until every asset it names is present and
  verified locally (SPEC §8).
- `media.Library.Ingest` is the single funnel all acquisition paths use, so a
  downloader only needs to supply an `io.Reader`; content addressing and
  verification are already handled.
- `app.App.ObservedState` produces the complete observed-state report.
- `config.ControllerConfig` (URL, token, poll interval) is parsed and
  validated, and `health.Collector.LastControllerContact` is wired through.
  Both are inert while no URL is configured.

## What building it involves (M4, then M5)

**M4 — protocol.** Add a reconciliation loop to the player: poll
`GET <controller>/api/v1/players/<id>/desired-state`, compare the revision
with the active one, download any missing assets into the library, then call
`ActivateExplicit`. Report observed state on the same schedule. Controller
loss must remain a non-event for playback, which the existing failure handling
already provides.

**M5 — the controller application.** A Go service with a fleet dashboard, a
central media repository, program management and per-player assignment. It
shares this module and the `shared/protocol` package, and builds and releases
as a separate binary (SPEC §4A.1).
