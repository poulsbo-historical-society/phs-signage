package playback

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/phs/phs-signage/shared/protocol"
)

// Tunables for the orchestrator's self-healing behaviour. A museum sign is
// unattended for weeks, so every failure mode has to resolve itself.
const (
	// statusInterval is how often position is refreshed and the stall
	// detectors run.
	statusInterval = time.Second
	// videoStallTimeout is how long a video may report the same position
	// before the item is reloaded.
	videoStallTimeout = 30 * time.Second
	// imageOverrunGrace is how long past its configured duration an image may
	// stay on screen before the orchestrator advances it itself, in case the
	// engine's end-of-file notification never arrives.
	imageOverrunGrace = 10 * time.Second
	// allItemsFailedRetry is how long to wait before retrying a playlist in
	// which every item failed.
	allItemsFailedRetry = 30 * time.Second
	// maxFailureRetry caps the backoff between those retries. A sign can sit
	// unplayable over a weekend, and retrying every 30 seconds for two days
	// fills the journal for no benefit. Two minutes still gets the display
	// back on its own shortly after someone fixes the cause.
	maxFailureRetry = 2 * time.Minute
	// defaultMinimumItemDuration is the shortest time an item can legitimately
	// be on screen. Anything faster means the engine rejected it rather than
	// played it — most often because the display is disconnected and there is
	// no video output to render into. Treating those as normal completions
	// would spin the whole playlist several times a second forever.
	defaultMinimumItemDuration = time.Second
)

// Options configures an Orchestrator.
type Options struct {
	Logger *slog.Logger
	// Now lets tests control time. nil means time.Now.
	Now func() time.Time
	// MinimumItemDuration overrides how quickly an item has to end before it
	// counts as never having played. Zero means the default; negative
	// disables the check.
	MinimumItemDuration time.Duration
}

// Orchestrator walks a playlist across an Engine.
//
// All state transitions happen on a single goroutine (Run); every public
// method posts a closure to it and waits for the result. That removes the
// entire class of races between an operator clicking "next" and an item
// ending on its own, without scattering locks through the logic.
type Orchestrator struct {
	engine Engine
	log    *slog.Logger
	now    func() time.Time

	cmds    chan command
	started chan struct{}
	runOnce sync.Once

	// --- owned by the Run goroutine ---
	playlist  Playlist
	index     int
	state     protocol.PlaybackState
	paused    bool
	lastError string
	// itemStarted is when the current item was loaded.
	itemStarted time.Time
	// lastPosition and lastProgress implement the video stall detector.
	lastPosition float64
	lastProgress time.Time
	// consecutiveFailures counts load failures since the last success, so a
	// playlist of entirely broken files backs off instead of spinning.
	consecutiveFailures int
	// prematureEnds counts items that ended too fast to have played. It is
	// tracked separately from consecutiveFailures because those items loaded
	// perfectly well — a successful load says nothing about whether anything
	// reached the screen.
	prematureEnds   int
	minItemDuration time.Duration
	retryAt         time.Time
	// retryBackoff grows each time a program is parked as unplayable, so a
	// sign left broken over a weekend does not retry every 30 seconds for
	// two days.
	retryBackoff time.Duration
	changedAt    time.Time
	// engineStatus is the last status read from the engine, refreshed once
	// per tick so that publishing never costs an IPC round trip.
	engineStatus Status

	// snapshot is the last published status, readable from HTTP handlers.
	snapMu sync.RWMutex
	snap   protocol.PlaybackStatus
}

type command struct {
	name  string
	fn    func(ctx context.Context) error
	reply chan error
}

// NewOrchestrator returns an orchestrator driving engine. Run must be called
// before any other method makes progress.
func NewOrchestrator(engine Engine, opts Options) *Orchestrator {
	log := opts.Logger
	if log == nil {
		log = slog.Default()
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	minItem := opts.MinimumItemDuration
	if minItem == 0 {
		minItem = defaultMinimumItemDuration
	}
	o := &Orchestrator{
		engine:          engine,
		log:             log.With("component", "playback"),
		now:             now,
		minItemDuration: minItem,
		cmds:            make(chan command),
		started:         make(chan struct{}),
		state:           protocol.PlaybackStopped,
		changedAt:       now(),
	}
	o.publish()
	return o
}

// Run drives the orchestrator until ctx is cancelled. It owns all mutable
// playback state.
func (o *Orchestrator) Run(ctx context.Context) error {
	o.runOnce.Do(func() { close(o.started) })

	ticker := time.NewTicker(statusInterval)
	defer ticker.Stop()

	events := o.engine.Events()
	for {
		select {
		case <-ctx.Done():
			o.log.Info("playback orchestrator stopping")
			return ctx.Err()

		case cmd := <-o.cmds:
			err := cmd.fn(ctx)
			if err != nil {
				o.log.Warn("playback command failed", "command", cmd.name, "error", err)
			}
			// Publish before replying, so a caller that awaits a command and
			// then reads Status cannot observe the state from before it.
			o.publish()
			cmd.reply <- err

		case ev, ok := <-events:
			if !ok {
				// The engine shut down for good; stop consuming from a closed
				// channel but keep serving commands.
				events = nil
				continue
			}
			o.handleEngineEvent(ctx, ev)
			o.publish()

		case <-ticker.C:
			o.engineStatus = o.engine.Status(ctx)
			o.tick(ctx)
			o.publish()
		}
	}
}

// --- public control surface -------------------------------------------------

// SetPlaylist switches to a new playlist and starts it from the beginning.
// An empty playlist blanks the display.
func (o *Orchestrator) SetPlaylist(ctx context.Context, pl Playlist) error {
	return o.do(ctx, "set_playlist", func(ctx context.Context) error {
		o.playlist = pl
		o.index = 0
		o.consecutiveFailures = 0
		o.prematureEnds = 0
		o.retryAt = time.Time{}
		o.retryBackoff = 0
		o.lastError = ""
		if pl.Empty() {
			o.setState(protocol.PlaybackStopped)
			return o.engine.Clear(ctx)
		}
		return o.loadCurrent(ctx)
	})
}

// Play starts (or resumes) the current playlist.
func (o *Orchestrator) Play(ctx context.Context) error {
	return o.do(ctx, "play", func(ctx context.Context) error {
		if o.playlist.Empty() {
			return errors.New("no program is active")
		}
		if o.state == protocol.PlaybackPaused {
			return o.resume(ctx)
		}
		if o.state == protocol.PlaybackPlaying {
			return nil
		}
		o.consecutiveFailures = 0
		o.prematureEnds = 0
		o.retryAt = time.Time{}
		o.retryBackoff = 0
		return o.loadCurrent(ctx)
	})
}

// Stop blanks the display and leaves the playlist loaded.
func (o *Orchestrator) Stop(ctx context.Context) error {
	return o.do(ctx, "stop", func(ctx context.Context) error {
		o.setState(protocol.PlaybackStopped)
		o.paused = false
		return o.engine.Clear(ctx)
	})
}

// Restart returns to the first item of the current playlist.
func (o *Orchestrator) Restart(ctx context.Context) error {
	return o.do(ctx, "restart", func(ctx context.Context) error {
		if o.playlist.Empty() {
			return errors.New("no program is active")
		}
		o.index = 0
		o.consecutiveFailures = 0
		o.prematureEnds = 0
		o.retryAt = time.Time{}
		o.retryBackoff = 0
		return o.loadCurrent(ctx)
	})
}

// SetPaused pauses or resumes playback.
func (o *Orchestrator) SetPaused(ctx context.Context, paused bool) error {
	return o.do(ctx, "set_paused", func(ctx context.Context) error {
		if o.playlist.Empty() {
			return errors.New("no program is active")
		}
		if paused {
			if o.state != protocol.PlaybackPlaying {
				return nil
			}
			if err := o.engine.SetPaused(ctx, true); err != nil {
				return err
			}
			o.paused = true
			o.setState(protocol.PlaybackPaused)
			return nil
		}
		return o.resume(ctx)
	})
}

// Next skips to the following item.
func (o *Orchestrator) Next(ctx context.Context) error {
	return o.do(ctx, "next", func(ctx context.Context) error {
		if o.playlist.Empty() {
			return errors.New("no program is active")
		}
		o.consecutiveFailures = 0
		return o.advance(ctx, 1)
	})
}

// Previous steps back to the preceding item.
func (o *Orchestrator) Previous(ctx context.Context) error {
	return o.do(ctx, "previous", func(ctx context.Context) error {
		if o.playlist.Empty() {
			return errors.New("no program is active")
		}
		o.consecutiveFailures = 0
		return o.advance(ctx, -1)
	})
}

// Status returns the most recently published playback status. It is safe to
// call from any goroutine and never blocks on the engine.
func (o *Orchestrator) Status() protocol.PlaybackStatus {
	o.snapMu.RLock()
	defer o.snapMu.RUnlock()
	return o.snap
}

// Playlist returns the currently loaded playlist.
func (o *Orchestrator) Playlist(ctx context.Context) (Playlist, error) {
	var pl Playlist
	err := o.do(ctx, "playlist", func(context.Context) error {
		pl = o.playlist
		return nil
	})
	return pl, err
}

// do posts a closure to the Run goroutine and waits for it.
func (o *Orchestrator) do(ctx context.Context, name string, fn func(context.Context) error) error {
	cmd := command{name: name, fn: fn, reply: make(chan error, 1)}
	select {
	case o.cmds <- cmd:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case err := <-cmd.reply:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// --- Run-goroutine internals ------------------------------------------------

func (o *Orchestrator) resume(ctx context.Context) error {
	if err := o.engine.SetPaused(ctx, false); err != nil {
		return err
	}
	o.paused = false
	o.setState(protocol.PlaybackPlaying)
	o.lastProgress = o.now()
	return nil
}

// loadCurrent shows the item at o.index, skipping past items that fail.
func (o *Orchestrator) loadCurrent(ctx context.Context) error {
	if o.playlist.Empty() {
		o.setState(protocol.PlaybackStopped)
		return nil
	}
	if o.index < 0 || o.index >= len(o.playlist.Items) {
		o.index = 0
	}
	item := o.playlist.Items[o.index]
	err := o.engine.Load(ctx, LoadRequest{
		Path:           item.Path,
		Kind:           item.Kind,
		DisplaySeconds: item.DisplaySeconds,
		Label:          item.Label,
	})
	if err != nil {
		return o.handleLoadFailure(ctx, item, err)
	}

	o.paused = false
	o.lastError = ""
	o.consecutiveFailures = 0
	o.itemStarted = o.now()
	o.lastPosition = -1
	o.lastProgress = o.now()
	// The engine snapshot still describes the item that just ended; clearing
	// it stops the UI briefly showing the previous item's duration against
	// the new one.
	o.engineStatus.Position = 0
	o.engineStatus.Duration = 0
	o.setState(protocol.PlaybackPlaying)
	o.log.Info("playing item", "index", o.index, "media", item.MediaName, "kind", item.Kind)
	return nil
}

// handleLoadFailure skips a broken item. When every item in the playlist has
// failed in a row it stops trying and schedules a retry, so a fully broken
// program cannot spin the CPU.
func (o *Orchestrator) handleLoadFailure(ctx context.Context, item Item, cause error) error {
	o.consecutiveFailures++
	o.lastError = fmt.Sprintf("%s: %v", item.MediaName, cause)
	o.log.Error("failed to load item", "media", item.MediaName, "path", item.Path, "error", cause)

	if o.consecutiveFailures >= len(o.playlist.Items) {
		o.giveUpForNow("every item in the program failed to load")
		return fmt.Errorf("no playable items in program %q: %w", o.playlist.ProgramName, cause)
	}
	o.index = o.nextIndex(1)
	return o.loadCurrent(ctx)
}

// giveUpForNow parks a program that cannot play, so a broken display or a
// corrupt library backs off instead of burning the CPU. The tick retries once
// allItemsFailedRetry has passed, which is also how the player recovers by
// itself when someone plugs the screen back in.
func (o *Orchestrator) giveUpForNow(reason string) {
	if o.retryBackoff <= 0 {
		o.retryBackoff = allItemsFailedRetry
	}
	o.setState(protocol.PlaybackError)
	o.retryAt = o.now().Add(o.retryBackoff)
	detail := o.engineStatus.LastError
	if detail != "" {
		o.lastError = reason + ": " + detail
	} else {
		o.lastError = reason
	}
	o.log.Error(reason+"; will retry",
		"program", o.playlist.ProgramName, "retry_in", o.retryBackoff, "engine_error", detail)

	if o.retryBackoff *= 2; o.retryBackoff > maxFailureRetry {
		o.retryBackoff = maxFailureRetry
	}
}

// advance moves by delta items, honouring the loop flag.
func (o *Orchestrator) advance(ctx context.Context, delta int) error {
	next := o.index + delta
	if next >= len(o.playlist.Items) {
		if !o.playlist.Loop {
			o.setState(protocol.PlaybackStopped)
			o.log.Info("program finished and does not loop", "program", o.playlist.ProgramName)
			return o.engine.Clear(ctx)
		}
		next = 0
	}
	if next < 0 {
		next = len(o.playlist.Items) - 1
	}
	o.index = next
	return o.loadCurrent(ctx)
}

func (o *Orchestrator) nextIndex(delta int) int {
	next := o.index + delta
	if next >= len(o.playlist.Items) {
		next = 0
	}
	if next < 0 {
		next = len(o.playlist.Items) - 1
	}
	return next
}

func (o *Orchestrator) handleEngineEvent(ctx context.Context, ev Event) {
	switch ev.Kind {
	case EventItemEnded:
		if o.state != protocol.PlaybackPlaying {
			return
		}
		if ev.Err != nil {
			o.log.Warn("item ended with an error", "index", o.index, "reason", ev.Reason, "error", ev.Err)
			o.lastError = ev.Err.Error()
		}
		// An item that ends the instant it starts did not play. One or two can
		// be a bad file; a whole playlist of them means the engine cannot
		// render at all.
		if o.now().Sub(o.itemStarted) < o.minItemDuration {
			o.prematureEnds++
			o.log.Warn("item ended immediately without playing",
				"index", o.index, "media", o.playlist.Items[o.index].MediaName,
				"reason", ev.Reason, "consecutive", o.prematureEnds)
			if o.prematureEnds >= len(o.playlist.Items) {
				o.giveUpForNow("every item ended immediately without playing, so the display is probably not usable")
				return
			}
		} else {
			o.prematureEnds = 0
			o.retryBackoff = 0
		}
		if err := o.advance(ctx, 1); err != nil {
			o.log.Error("failed to advance to the next item", "error", err)
		}

	case EventEngineUp:
		// A fresh engine holds no file. Whatever we were doing before the
		// engine died has to be re-established from scratch (P-009).
		o.log.Info("playback engine is up")
		if o.state != protocol.PlaybackPlaying && o.state != protocol.PlaybackPaused {
			return
		}
		// loadCurrent resets the pause flag, so remember it first: an
		// operator-requested pause must survive an engine crash.
		wasPaused := o.state == protocol.PlaybackPaused
		if err := o.loadCurrent(ctx); err != nil {
			o.log.Error("failed to resume playback after engine restart", "error", err)
			return
		}
		if wasPaused {
			if err := o.engine.SetPaused(ctx, true); err != nil {
				o.log.Warn("could not re-apply pause after engine restart", "error", err)
				return
			}
			o.paused = true
			o.setState(protocol.PlaybackPaused)
		}

	case EventEngineDown:
		o.log.Warn("playback engine went down", "reason", ev.Reason)
		o.lastError = ev.Reason
		// State is deliberately left as playing/paused: it records what the
		// player is *trying* to do, and EventEngineUp uses it to recover.
	}
}

// tick refreshes position and runs the stall detectors.
func (o *Orchestrator) tick(ctx context.Context) {
	if !o.retryAt.IsZero() && o.now().After(o.retryAt) {
		o.retryAt = time.Time{}
		o.consecutiveFailures = 0
		o.prematureEnds = 0
		o.log.Info("retrying program after all items failed", "program", o.playlist.ProgramName)
		if err := o.loadCurrent(ctx); err != nil {
			o.log.Warn("program retry failed", "error", err)
		}
		return
	}
	if o.state != protocol.PlaybackPlaying || o.playlist.Empty() {
		return
	}
	item := o.playlist.Items[o.index]
	status := o.engineStatus
	if !status.Running {
		return
	}

	if item.Kind == protocol.KindImage {
		// The engine should end the item on its own; this only fires if that
		// notification is lost, which would otherwise freeze the sign.
		limit := time.Duration(item.DisplaySeconds)*time.Second + imageOverrunGrace
		if o.now().Sub(o.itemStarted) > limit {
			o.log.Warn("image overran its duration, advancing", "media", item.MediaName)
			if err := o.advance(ctx, 1); err != nil {
				o.log.Error("failed to advance after image overrun", "error", err)
			}
		}
		return
	}

	if !status.HasPosition {
		return
	}
	if status.Position != o.lastPosition {
		o.lastPosition = status.Position
		o.lastProgress = o.now()
		return
	}
	if o.now().Sub(o.lastProgress) > videoStallTimeout {
		o.log.Warn("video stalled, reloading item", "media", item.MediaName, "position", status.Position)
		o.lastProgress = o.now()
		if err := o.loadCurrent(ctx); err != nil {
			o.log.Error("failed to reload a stalled item", "error", err)
		}
	}
}

func (o *Orchestrator) setState(s protocol.PlaybackState) {
	if o.state == s {
		return
	}
	o.state = s
	o.changedAt = o.now()
}

// publish refreshes the status snapshot HTTP handlers read.
func (o *Orchestrator) publish() {
	status := protocol.PlaybackStatus{
		State:       o.state,
		ProgramID:   o.playlist.ProgramID,
		ProgramName: o.playlist.ProgramName,
		Revision:    o.playlist.Revision,
		ItemIndex:   o.index,
		ItemCount:   len(o.playlist.Items),
		EngineName:  o.engine.Name(),
		LastError:   o.lastError,
		ChangedAt:   o.changedAt.UTC().Format(time.RFC3339),
	}
	if !o.playlist.Empty() && o.index >= 0 && o.index < len(o.playlist.Items) {
		item := o.playlist.Items[o.index]
		status.MediaID = item.MediaID
		status.MediaName = item.MediaName
		status.MediaKind = item.Kind
	}
	// Engine numbers come from the once-per-tick snapshot rather than a
	// fresh IPC round trip, so publishing stays cheap.
	status.PositionSeconds = o.engineStatus.Position
	status.DurationSeconds = o.engineStatus.Duration
	status.EngineRunning = o.engineStatus.Running
	status.EngineRestarts = o.engineStatus.Restarts
	if status.LastError == "" {
		status.LastError = o.engineStatus.LastError
	}

	o.snapMu.Lock()
	o.snap = status
	o.snapMu.Unlock()
}
