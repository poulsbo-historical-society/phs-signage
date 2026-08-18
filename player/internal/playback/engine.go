// Package playback owns everything between "a program is active" and "pixels
// are on the HDMI output".
//
// It is split in two:
//
//   - Engine is the low-level surface. It shows one file at a time and says
//     when that file ended. The mpv implementation supervises mpv as a
//     separate process (SPEC §4A.3); the null implementation simulates
//     playback with timers so the player is fully runnable, and testable, on
//     a developer workstation with no mpv and no display.
//   - Orchestrator is the policy. It walks a program's items, applies image
//     durations, loops, handles pause/resume, and re-establishes playback
//     whenever the engine dies.
package playback

import (
	"context"
	"time"

	"github.com/phs/phs-signage/shared/protocol"
)

// LoadRequest asks the engine to display one media file.
type LoadRequest struct {
	// Path is an absolute path to a local file. Playback never streams.
	Path string
	Kind protocol.MediaKind
	// DisplaySeconds is how long a still image should remain on screen. It is
	// ignored for video, which plays to its natural end.
	DisplaySeconds int
	// Label is used only for logging.
	Label string
}

// EventKind classifies engine events.
type EventKind string

const (
	// EventItemEnded means the currently loaded file finished on its own.
	// A file that failed to play also ends, with Err set, so the caller can
	// skip past unplayable media instead of stalling the display.
	EventItemEnded EventKind = "item_ended"
	// EventEngineUp means a fresh engine is ready and holds no file; the
	// caller must (re)load the current item.
	EventEngineUp EventKind = "engine_up"
	// EventEngineDown means the engine died. The engine restarts itself and
	// will emit EventEngineUp again.
	EventEngineDown EventKind = "engine_down"
)

// Event is an asynchronous notification from an engine.
type Event struct {
	Kind EventKind
	// Reason is the engine's own wording, e.g. mpv's end-file reason.
	Reason string
	Err    error
	At     time.Time
}

// Status is a point-in-time view of the engine.
type Status struct {
	Running  bool
	Paused   bool
	Position float64
	Duration float64
	// HasPosition is false when the engine cannot report a position, which is
	// normal for still images.
	HasPosition bool
	Restarts    int
	LastError   string
}

// Engine displays media files one at a time.
//
// Implementations must be safe for concurrent use, and must keep running
// across load failures: a bad file is an item-level problem, never a reason
// for the display to go dark permanently.
type Engine interface {
	// Name identifies the implementation for diagnostics ("mpv", "null").
	Name() string
	// Start launches the engine and begins supervising it. It returns once
	// the engine is ready, or fails if it cannot be started at all.
	Start(ctx context.Context) error
	// Stop shuts the engine down and stops supervision.
	Stop(ctx context.Context) error
	// Load displays a file, replacing whatever is on screen.
	Load(ctx context.Context, req LoadRequest) error
	// Clear blanks the display without stopping the engine.
	Clear(ctx context.Context) error
	// SetPaused pauses or resumes the current file.
	SetPaused(ctx context.Context, paused bool) error
	// Status reports the current engine state.
	Status(ctx context.Context) Status
	// Events is the engine's event stream, closed by Stop.
	Events() <-chan Event
}
