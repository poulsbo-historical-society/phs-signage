// Package app is the Player Service from the architecture diagram: the single
// place that owns the store, media library, program activation, playback
// orchestration and health, and exposes them as the operations the local API
// and the two web interfaces call.
//
// Keeping this layer separate from HTTP is what makes the future controller
// cheap to add: a controller reconciliation loop (M4) drives exactly the same
// operations as the Admin UI does today, with no HTTP handler logic to reuse
// or duplicate.
package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"sync"
	"time"

	"github.com/phs/phs-signage/player/internal/config"
	"github.com/phs/phs-signage/player/internal/health"
	"github.com/phs/phs-signage/player/internal/ids"
	"github.com/phs/phs-signage/player/internal/media"
	"github.com/phs/phs-signage/player/internal/playback"
	"github.com/phs/phs-signage/player/internal/program"
	"github.com/phs/phs-signage/player/internal/store"
	"github.com/phs/phs-signage/player/internal/system"
	"github.com/phs/phs-signage/shared/protocol"
)

// staleStagingAge is how old an abandoned staging file must be before startup
// cleans it up. Generous enough never to touch an upload in flight across a
// service restart.
const staleStagingAge = 6 * time.Hour

// App is the player service.
type App struct {
	cfg    config.Config
	log    *slog.Logger
	store  *store.Store
	lib    *media.Library
	act    *program.Activator
	engine playback.Engine
	orch   *playback.Orchestrator
	sys    system.Controller
	health *health.Collector

	started time.Time

	mu sync.RWMutex
	// lastControllerContact is reserved for M4; it stays zero while no
	// controller is configured.
	lastControllerContact time.Time
}

// Options carries the collaborators an App needs. Everything except Config is
// optional and gets a sensible default, which keeps tests short.
type Options struct {
	Config config.Config
	Logger *slog.Logger
	// Engine overrides the engine chosen by configuration. Tests use this.
	Engine playback.Engine
	// System overrides the host controller.
	System system.Controller
}

// New wires an App. It opens the database and creates the data directories,
// but does not start playback; call Run for that.
func New(opts Options) (*App, error) {
	cfg := opts.Config
	log := opts.Logger
	if log == nil {
		log = slog.Default()
	}
	paths := cfg.Paths()
	if err := paths.EnsureDirs(); err != nil {
		return nil, err
	}
	st, err := store.Open(paths.DatabaseFile())
	if err != nil {
		return nil, err
	}
	lib := media.New(paths, st)

	engine := opts.Engine
	if engine == nil {
		engine, err = newEngine(cfg, log)
		if err != nil {
			st.Close()
			return nil, err
		}
	}
	sys := opts.System
	if sys == nil {
		sys = system.New(cfg.System, log)
	}

	a := &App{
		cfg:     cfg,
		log:     log,
		store:   st,
		lib:     lib,
		act:     program.NewActivator(paths, lib, st),
		engine:  engine,
		sys:     sys,
		started: time.Now(),
	}
	a.orch = playback.NewOrchestrator(engine, playback.Options{Logger: log})
	a.health = health.New(cfg, a.started)
	a.health.Stats = a.libraryStats
	a.health.LastControllerContact = a.LastControllerContact
	return a, nil
}

// newEngine selects the playback engine. "auto" is what a developer
// workstation uses: mpv when it is installed, and the simulated engine when
// it is not. Production configuration names mpv explicitly, so that a missing
// mpv is a startup failure rather than a silently blank display.
func newEngine(cfg config.Config, log *slog.Logger) (playback.Engine, error) {
	paths := cfg.Paths()
	engineName := cfg.Playback.Engine
	if engineName == config.EngineAuto {
		if _, err := exec.LookPath(cfg.Playback.MPVPath); err != nil {
			log.Warn("mpv is not installed; using the simulated playback engine",
				"mpv_path", cfg.Playback.MPVPath)
			engineName = config.EngineNull
		} else {
			engineName = config.EngineMPV
		}
	}
	switch engineName {
	case config.EngineNull:
		return playback.NewNull(log), nil
	case config.EngineMPV:
		engine := playback.NewMPV(playback.MPVOptions{
			BinaryPath:     cfg.Playback.MPVPath,
			SocketPath:     paths.MPVSocket(),
			ExtraArgs:      cfg.Playback.MPVArgs,
			RestartBackoff: time.Duration(cfg.Playback.RestartBackoffSeconds) * time.Second,
			Logger:         log,
		})
		return engine, nil
	default:
		return nil, fmt.Errorf("unknown playback engine %q", engineName)
	}
}

// Config exposes the running configuration (read-only).
func (a *App) Config() config.Config { return a.cfg }

// Store exposes the database for callers that need it directly.
func (a *App) Store() *store.Store { return a.store }

// Library exposes the media library.
func (a *App) Library() *media.Library { return a.lib }

// System exposes the host controller.
func (a *App) System() system.Controller { return a.sys }

// Run starts playback and blocks until ctx is cancelled. Startup is ordered
// so that the display comes up as early as possible: engine first, then the
// active program, and only then the slower housekeeping.
func (a *App) Run(ctx context.Context) error {
	if err := a.startEngine(ctx); err != nil {
		// A player that cannot start its engine must still serve its Admin UI
		// so the failure can be diagnosed on site.
		a.log.Error("playback engine failed to start; continuing without playback", "error", err)
	}

	orchDone := make(chan struct{})
	go func() {
		defer close(orchDone)
		a.orch.Run(ctx)
	}()

	if a.cfg.Playback.AutoStart {
		if err := a.resumeActiveProgram(ctx); err != nil {
			a.log.Error("could not resume the active program", "error", err)
		}
	} else {
		a.log.Info("automatic playback is disabled in configuration")
	}

	a.cleanUpAfterCrash()

	<-ctx.Done()

	// Give the engine a moment to shut down cleanly so mpv releases the
	// display instead of being killed by systemd.
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := a.engine.Stop(shutdownCtx); err != nil {
		a.log.Warn("playback engine did not stop cleanly", "error", err)
	}
	<-orchDone
	return nil
}

func (a *App) startEngine(ctx context.Context) error {
	startCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := a.engine.Start(startCtx); err != nil {
		return err
	}
	a.log.Info("playback engine started", "engine", a.engine.Name())
	return nil
}

// Close releases resources. Run must have returned first.
func (a *App) Close() error { return a.store.Close() }

// resumeActiveProgram restores whatever was playing before the last shutdown
// (P-001, P-010). The on-disk revision is authoritative, so this works even
// if the database were lost.
func (a *App) resumeActiveProgram(ctx context.Context) error {
	rev, err := a.act.Active()
	if errors.Is(err, program.ErrNoActiveProgram) {
		a.log.Info("no active program to resume")
		return nil
	}
	if err != nil {
		return err
	}
	// Re-check the files: an asset could have been lost to a bad SD card
	// while the player was off.
	if _, err := a.act.Validate(ctx, rev.Program); err != nil {
		return fmt.Errorf("active program %q is no longer playable: %w", rev.Program.Name, err)
	}
	pl := rev.Playlist(a.cfg.Playback.DefaultImageDurationSeconds)
	if err := a.orch.SetPlaylist(ctx, pl); err != nil {
		return err
	}
	a.log.Info("resumed active program",
		"program", rev.Program.Name, "revision", rev.Revision, "items", len(pl.Items))
	return nil
}

// cleanUpAfterCrash reclaims space left behind by an interrupted upload or
// activation. It is intentionally best effort and never blocks startup.
func (a *App) cleanUpAfterCrash() {
	if n, err := a.act.CleanStagedRevisions(); err != nil {
		a.log.Warn("could not clean staged revisions", "error", err)
	} else if n > 0 {
		a.log.Info("removed abandoned staged revisions", "count", n)
	}
	if n, err := a.lib.CleanStaging(staleStagingAge); err != nil {
		a.log.Warn("could not clean the staging directory", "error", err)
	} else if n > 0 {
		a.log.Info("removed abandoned staging files", "count", n)
	}
}

// --- observed state ---------------------------------------------------------

// ObservedState reports what the player is actually doing (C-002). It is the
// payload the Admin UI renders and, later, what the player will report to a
// controller.
func (a *App) ObservedState(ctx context.Context) protocol.ObservedState {
	playbackStatus := a.orch.Status()
	state := protocol.ObservedState{
		SchemaVersion: protocol.SchemaVersion,
		PlayerID:      a.cfg.PlayerID,
		PlayerName:    a.cfg.PlayerName,
		ReportedAt:    time.Now().UTC().Format(time.RFC3339),
		Playback:      playbackStatus,
		Health:        a.health.Collect(ctx, playbackStatus),
	}
	if rev, err := a.act.Active(); err == nil {
		state.ActiveRevision = rev.Revision
		state.ActiveSource = rev.Source
		state.DesiredRevision = rev.Revision
	}
	return state
}

// ActiveRevision returns the currently active revision, or nil when there is
// none.
func (a *App) ActiveRevision() *program.Revision {
	rev, err := a.act.Active()
	if err != nil {
		return nil
	}
	return rev
}

// LastControllerContact reports the last successful controller exchange.
func (a *App) LastControllerContact() time.Time {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.lastControllerContact
}

func (a *App) libraryStats(ctx context.Context) health.LibraryStats {
	var stats health.LibraryStats
	if count, bytes, err := a.lib.Usage(ctx); err == nil {
		stats.MediaCount = count
		stats.MediaBytes = bytes
	}
	if n, err := a.store.ProgramCount(ctx); err == nil {
		stats.ProgramCount = n
	}
	return stats
}

// --- media ------------------------------------------------------------------

// Assets lists the media library.
func (a *App) Assets(ctx context.Context) ([]protocol.Asset, error) {
	return a.lib.Assets(ctx)
}

// AssetUsage reports how many program items reference each asset.
func (a *App) AssetUsage(ctx context.Context) (map[string]int, error) {
	return a.store.AssetUsage(ctx)
}

// UploadMedia ingests a file into the library.
func (a *App) UploadMedia(ctx context.Context, name string, r io.Reader) (media.IngestResult, error) {
	res, err := a.lib.Ingest(ctx, name, r)
	if err != nil {
		return res, err
	}
	a.log.Info("media ingested", "id", res.Asset.ID, "name", res.Asset.Name,
		"size", res.Asset.Size, "duplicate", res.Duplicate)
	return res, nil
}

// DeleteMedia removes an asset. Assets referenced by a program are refused.
func (a *App) DeleteMedia(ctx context.Context, id string) error {
	if err := a.lib.Delete(ctx, id); err != nil {
		return err
	}
	a.log.Info("media deleted", "id", id)
	return nil
}

// OpenMedia opens an asset's bytes for download or preview.
func (a *App) OpenMedia(ctx context.Context, id string) (*os.File, protocol.Asset, error) {
	asset, err := a.lib.Asset(ctx, id)
	if err != nil {
		return nil, asset, err
	}
	f, err := os.Open(a.lib.Path(asset))
	return f, asset, err
}

// --- programs ---------------------------------------------------------------

// Programs lists all programs.
func (a *App) Programs(ctx context.Context) ([]protocol.Program, error) {
	return a.store.Programs(ctx)
}

// OperatorPrograms lists only the programs approved for Simple Mode (P-007).
func (a *App) OperatorPrograms(ctx context.Context) ([]protocol.Program, error) {
	all, err := a.store.Programs(ctx)
	if err != nil {
		return nil, err
	}
	approved := make([]protocol.Program, 0, len(all))
	for _, p := range all {
		if p.OperatorVisible {
			approved = append(approved, p)
		}
	}
	return approved, nil
}

// Program returns one program.
func (a *App) Program(ctx context.Context, id string) (protocol.Program, error) {
	return a.store.Program(ctx, id)
}

// SaveProgram creates or updates a program. An empty ID means create.
func (a *App) SaveProgram(ctx context.Context, p protocol.Program) (protocol.Program, error) {
	if p.ID == "" {
		p.ID = ids.New("prog")
	}
	if err := a.store.SaveProgram(ctx, p); err != nil {
		return p, err
	}
	a.log.Info("program saved", "id", p.ID, "name", p.Name, "items", len(p.Items))

	// Keep the active revision honest: editing the program that is currently
	// on screen must either update the display or fail loudly, never leave
	// the sign showing something the operator no longer sees in the UI.
	if rev, err := a.act.Active(); err == nil && rev.Program.ID == p.ID {
		if _, err := a.ActivateProgram(ctx, p.ID); err != nil {
			return p, fmt.Errorf("program saved, but the active display could not be updated: %w", err)
		}
	}
	return p, nil
}

// DeleteProgram removes a program. The active program cannot be deleted.
func (a *App) DeleteProgram(ctx context.Context, id string) error {
	if rev, err := a.act.Active(); err == nil && rev.Program.ID == id {
		return errors.New("this program is currently active; activate another program first")
	}
	if err := a.store.DeleteProgram(ctx, id); err != nil {
		return err
	}
	a.log.Info("program deleted", "id", id)
	return nil
}

// ActivateProgram validates a program, activates it atomically and puts it on
// screen. A validation failure leaves the previous program playing (P-004).
func (a *App) ActivateProgram(ctx context.Context, id string) (*program.Revision, error) {
	p, err := a.store.Program(ctx, id)
	if err != nil {
		return nil, err
	}
	rev, err := a.act.Activate(ctx, p, protocol.SourceLocal)
	if err != nil {
		return nil, err
	}
	pl := rev.Playlist(a.cfg.Playback.DefaultImageDurationSeconds)
	if err := a.orch.SetPlaylist(ctx, pl); err != nil {
		return rev, fmt.Errorf("program %q was activated but playback did not start: %w", p.Name, err)
	}
	a.log.Info("program activated", "program", p.Name, "revision", rev.Revision)
	return rev, nil
}

// ValidateProgram reports whether a program could be activated right now.
func (a *App) ValidateProgram(ctx context.Context, p protocol.Program) error {
	_, err := a.act.Validate(ctx, p)
	return err
}

// --- playback controls ------------------------------------------------------

// Play resumes or starts playback.
func (a *App) Play(ctx context.Context) error { return a.orch.Play(ctx) }

// StopPlayback blanks the display.
func (a *App) StopPlayback(ctx context.Context) error { return a.orch.Stop(ctx) }

// RestartProgram returns to the first item.
func (a *App) RestartProgram(ctx context.Context) error { return a.orch.Restart(ctx) }

// Pause pauses or resumes playback.
func (a *App) Pause(ctx context.Context, paused bool) error { return a.orch.SetPaused(ctx, paused) }

// NextItem skips forward.
func (a *App) NextItem(ctx context.Context) error { return a.orch.Next(ctx) }

// PreviousItem steps back.
func (a *App) PreviousItem(ctx context.Context) error { return a.orch.Previous(ctx) }

// PlaybackStatus returns the current playback snapshot.
func (a *App) PlaybackStatus() protocol.PlaybackStatus { return a.orch.Status() }

// CurrentPlaylist returns the loaded playlist.
func (a *App) CurrentPlaylist(ctx context.Context) (playback.Playlist, error) {
	return a.orch.Playlist(ctx)
}

// --- maintenance ------------------------------------------------------------

// CollectGarbage removes unreferenced media files from disk.
func (a *App) CollectGarbage(ctx context.Context) (removed int, freed int64, err error) {
	removed, freed, err = a.lib.CollectGarbage(ctx)
	if err == nil && removed > 0 {
		a.log.Info("garbage collected unused media", "files", removed, "bytes", freed)
	}
	return removed, freed, err
}

// VerifyLibrary re-hashes every asset and reports the ones that do not match.
// This is the slow, deliberate check an administrator runs after suspecting
// SD-card corruption.
func (a *App) VerifyLibrary(ctx context.Context) ([]string, error) {
	assets, err := a.lib.Assets(ctx)
	if err != nil {
		return nil, err
	}
	var problems []string
	for _, asset := range assets {
		if err := ctx.Err(); err != nil {
			return problems, err
		}
		if err := a.lib.Verify(asset, true); err != nil {
			problems = append(problems, err.Error())
		}
	}
	return problems, nil
}
