package playback

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/phs/phs-signage/shared/protocol"
)

// DefaultSimulatedVideoDuration is how long the null engine pretends a video
// runs when nothing better is known.
const DefaultSimulatedVideoDuration = 15 * time.Second

// Null is an engine that simulates playback with timers instead of drawing
// anything. It is what makes the player runnable on a developer workstation
// with no mpv and no display, and it is the engine the orchestrator tests run
// against.
//
// It behaves like a real engine in the ways that matter to the orchestrator:
// items end after their duration, a missing file fails the load, and pausing
// stops the clock.
type Null struct {
	log *slog.Logger
	// VideoDuration is how long a loaded video is simulated to run.
	VideoDuration time.Duration
	// Clock lets tests drive time; nil means real time.
	Clock Clock

	mu         sync.Mutex
	running    bool
	paused     bool
	stopped    bool
	current    *nullItem
	generation uint64

	events      chan Event
	emitMu      sync.Mutex
	eventsClose bool
}

// Clock abstracts the passage of time so tests do not have to sleep.
type Clock interface {
	Now() time.Time
	// AfterFunc runs fn after d and returns a cancel function.
	AfterFunc(d time.Duration, fn func()) (cancel func())
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }
func (realClock) AfterFunc(d time.Duration, fn func()) func() {
	t := time.AfterFunc(d, fn)
	return func() { t.Stop() }
}

type nullItem struct {
	req      LoadRequest
	started  time.Time
	duration time.Duration
	elapsed  time.Duration
	cancel   func()
	// generation guards against a timer that fires after the item was
	// replaced.
	generation uint64
}

// NewNull returns an unstarted null engine.
func NewNull(logger *slog.Logger) *Null {
	if logger == nil {
		logger = slog.Default()
	}
	return &Null{
		log:           logger.With("engine", "null"),
		VideoDuration: DefaultSimulatedVideoDuration,
		events:        make(chan Event, 32),
	}
}

// Name implements Engine.
func (n *Null) Name() string { return "null" }

// Events implements Engine.
func (n *Null) Events() <-chan Event { return n.events }

func (n *Null) clock() Clock {
	if n.Clock != nil {
		return n.Clock
	}
	return realClock{}
}

// Start implements Engine.
func (n *Null) Start(ctx context.Context) error {
	n.mu.Lock()
	if n.stopped {
		n.mu.Unlock()
		return errors.New("null engine has been stopped")
	}
	n.running = true
	n.mu.Unlock()
	n.log.Info("simulated playback engine started (no video output)")
	n.emit(Event{Kind: EventEngineUp, At: n.clock().Now()})
	return nil
}

// Stop implements Engine.
func (n *Null) Stop(ctx context.Context) error {
	n.mu.Lock()
	if n.stopped {
		n.mu.Unlock()
		return nil
	}
	n.stopped = true
	n.running = false
	n.cancelCurrentLocked()
	n.mu.Unlock()

	n.emitMu.Lock()
	n.eventsClose = true
	close(n.events)
	n.emitMu.Unlock()
	return nil
}

// Load implements Engine. A missing file is an error, exactly as it would be
// for mpv, so the orchestrator's error handling is exercised in tests.
func (n *Null) Load(ctx context.Context, req LoadRequest) error {
	if _, err := os.Stat(req.Path); err != nil {
		return err
	}
	duration := n.VideoDuration
	if req.Kind == protocol.KindImage {
		seconds := req.DisplaySeconds
		if seconds <= 0 {
			seconds = protocol.DefaultImageDurationSeconds
		}
		duration = time.Duration(seconds) * time.Second
	}

	n.mu.Lock()
	if !n.running {
		n.mu.Unlock()
		return errors.New("null engine is not running")
	}
	n.cancelCurrentLocked()
	n.generation++
	item := &nullItem{
		req:        req,
		started:    n.clock().Now(),
		duration:   duration,
		generation: n.generation,
	}
	n.current = item
	n.paused = false
	gen := item.generation
	n.mu.Unlock()

	cancel := n.clock().AfterFunc(duration, func() { n.finish(gen) })
	n.mu.Lock()
	// The item may already have been replaced while the timer was being
	// created; if so, cancel immediately.
	if n.current != item {
		n.mu.Unlock()
		cancel()
		return nil
	}
	item.cancel = cancel
	n.mu.Unlock()
	n.log.Debug("simulating playback", "path", req.Path, "duration", duration)
	return nil
}

func (n *Null) finish(gen uint64) {
	n.mu.Lock()
	if n.current == nil || n.current.generation != gen {
		n.mu.Unlock()
		return
	}
	n.current = nil
	n.mu.Unlock()
	n.emit(Event{Kind: EventItemEnded, Reason: "eof", At: n.clock().Now()})
}

// Clear implements Engine.
func (n *Null) Clear(ctx context.Context) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.cancelCurrentLocked()
	return nil
}

func (n *Null) cancelCurrentLocked() {
	if n.current != nil && n.current.cancel != nil {
		n.current.cancel()
	}
	n.current = nil
}

// SetPaused implements Engine. Pausing stops the simulated clock; resuming
// restarts the timer with the remaining time.
func (n *Null) SetPaused(ctx context.Context, paused bool) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.paused == paused || n.current == nil {
		n.paused = paused
		return nil
	}
	n.paused = paused
	item := n.current
	if paused {
		if item.cancel != nil {
			item.cancel()
			item.cancel = nil
		}
		item.elapsed += n.clock().Now().Sub(item.started)
		return nil
	}
	remaining := item.duration - item.elapsed
	if remaining < 0 {
		remaining = 0
	}
	item.started = n.clock().Now()
	gen := item.generation
	item.cancel = n.clock().AfterFunc(remaining, func() { n.finish(gen) })
	return nil
}

// Status implements Engine.
func (n *Null) Status(ctx context.Context) Status {
	n.mu.Lock()
	defer n.mu.Unlock()
	st := Status{Running: n.running, Paused: n.paused}
	if n.current != nil {
		elapsed := n.current.elapsed
		if !n.paused {
			elapsed += n.clock().Now().Sub(n.current.started)
		}
		st.Position = elapsed.Seconds()
		st.Duration = n.current.duration.Seconds()
		st.HasPosition = true
	}
	return st
}

func (n *Null) emit(ev Event) {
	n.emitMu.Lock()
	defer n.emitMu.Unlock()
	if n.eventsClose {
		return
	}
	select {
	case n.events <- ev:
	default:
		n.log.Warn("dropping playback event, consumer is not keeping up", "kind", ev.Kind)
	}
}
