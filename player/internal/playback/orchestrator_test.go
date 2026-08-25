package playback

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/phs/phs-signage/shared/protocol"
)

// fakeEngine records what it was asked to display and lets a test decide when
// items end, so orchestration can be exercised without timing dependencies.
type fakeEngine struct {
	mu     sync.Mutex
	loads  []LoadRequest
	paused bool
	// failPaths makes Load fail for specific files, standing in for
	// unplayable media.
	failPaths map[string]error
	status    Status
	events    chan Event
	cleared   int
}

func newFakeEngine() *fakeEngine {
	return &fakeEngine{
		failPaths: map[string]error{},
		events:    make(chan Event, 32),
		status:    Status{Running: true},
	}
}

func (f *fakeEngine) Name() string                { return "fake" }
func (f *fakeEngine) Start(context.Context) error { return nil }
func (f *fakeEngine) Stop(context.Context) error  { close(f.events); return nil }
func (f *fakeEngine) Events() <-chan Event        { return f.events }
func (f *fakeEngine) Status(context.Context) Status {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.status
}

func (f *fakeEngine) Load(_ context.Context, req LoadRequest) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err, bad := f.failPaths[req.Path]; bad {
		return err
	}
	f.loads = append(f.loads, req)
	f.paused = false
	return nil
}

func (f *fakeEngine) Clear(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cleared++
	return nil
}

func (f *fakeEngine) SetPaused(_ context.Context, p bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.paused = p
	return nil
}

func (f *fakeEngine) loaded() []LoadRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]LoadRequest(nil), f.loads...)
}

func (f *fakeEngine) lastLoad(t *testing.T) LoadRequest {
	t.Helper()
	loads := f.loaded()
	if len(loads) == 0 {
		t.Fatal("engine was never asked to load anything")
	}
	return loads[len(loads)-1]
}

func (f *fakeEngine) isPaused() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.paused
}

func (f *fakeEngine) push(ev Event) { f.events <- ev }

// testPlaylist writes real files so paths are meaningful, and returns a
// playlist over them.
func testPlaylist(t *testing.T, loop bool, kinds ...protocol.MediaKind) Playlist {
	t.Helper()
	dir := t.TempDir()
	pl := Playlist{Revision: 1, ProgramID: "p1", ProgramName: "Test Program", Loop: loop}
	for i, kind := range kinds {
		name := filepath.Join(dir, string(kind)+string(rune('a'+i)))
		if err := os.WriteFile(name, []byte("x"), 0o644); err != nil {
			t.Fatalf("write media file: %v", err)
		}
		item := Item{MediaID: name, MediaName: filepath.Base(name), Path: name, Kind: kind}
		if kind == protocol.KindImage {
			item.DisplaySeconds = 5
		}
		pl.Items = append(pl.Items, item)
	}
	return pl
}

func startOrchestrator(t *testing.T, engine Engine) (*Orchestrator, context.Context) {
	t.Helper()
	// Most of these tests drive item ends by hand with no time passing, so the
	// "ended too fast to have played" detector is switched off here and
	// exercised on its own in TestPlaylistThatNeverPlaysStopsSpinning.
	return startOrchestratorWith(t, engine, Options{MinimumItemDuration: -1})
}

func startOrchestratorWith(t *testing.T, engine Engine, opts Options) (*Orchestrator, context.Context) {
	t.Helper()
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	}
	o := NewOrchestrator(engine, opts)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { o.Run(ctx); close(done) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Error("orchestrator did not stop")
		}
	})
	return o, ctx
}

// waitFor polls until cond is true or the test times out. Used instead of
// sleeps so the tests stay fast and deterministic.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestSetPlaylistStartsFirstItem(t *testing.T) {
	engine := newFakeEngine()
	o, ctx := startOrchestrator(t, engine)
	pl := testPlaylist(t, true, protocol.KindVideo, protocol.KindImage)

	if err := o.SetPlaylist(ctx, pl); err != nil {
		t.Fatalf("set playlist: %v", err)
	}
	if got := engine.lastLoad(t).Path; got != pl.Items[0].Path {
		t.Fatalf("loaded %q, want the first item %q", got, pl.Items[0].Path)
	}
	st := o.Status()
	if st.State != protocol.PlaybackPlaying || st.ItemIndex != 0 || st.ItemCount != 2 {
		t.Fatalf("status = %+v", st)
	}
	if st.ProgramName != "Test Program" || st.Revision != 1 {
		t.Fatalf("program identity missing from status: %+v", st)
	}
}

func TestItemEndAdvancesAndLoops(t *testing.T) {
	engine := newFakeEngine()
	o, ctx := startOrchestrator(t, engine)
	pl := testPlaylist(t, true, protocol.KindVideo, protocol.KindVideo)
	o.SetPlaylist(ctx, pl)

	engine.push(Event{Kind: EventItemEnded, Reason: "eof"})
	waitFor(t, "advance to item 1", func() bool { return o.Status().ItemIndex == 1 })
	if got := engine.lastLoad(t).Path; got != pl.Items[1].Path {
		t.Fatalf("loaded %q, want item 1", got)
	}

	// End of the last item wraps back to the first because the program loops.
	engine.push(Event{Kind: EventItemEnded, Reason: "eof"})
	waitFor(t, "loop back to item 0", func() bool { return o.Status().ItemIndex == 0 })
	if o.Status().State != protocol.PlaybackPlaying {
		t.Fatalf("state after loop = %s", o.Status().State)
	}
}

func TestNonLoopingProgramStopsAtEnd(t *testing.T) {
	engine := newFakeEngine()
	o, ctx := startOrchestrator(t, engine)
	o.SetPlaylist(ctx, testPlaylist(t, false, protocol.KindVideo))

	engine.push(Event{Kind: EventItemEnded, Reason: "eof"})
	waitFor(t, "playback to stop", func() bool { return o.Status().State == protocol.PlaybackStopped })
}

func TestImageDurationIsPassedToEngine(t *testing.T) {
	engine := newFakeEngine()
	o, ctx := startOrchestrator(t, engine)
	pl := testPlaylist(t, true, protocol.KindImage)
	pl.Items[0].DisplaySeconds = 12
	o.SetPlaylist(ctx, pl)

	load := engine.lastLoad(t)
	if load.Kind != protocol.KindImage || load.DisplaySeconds != 12 {
		t.Fatalf("load request = %+v, want an image with 12s", load)
	}
}

func TestPauseAndResume(t *testing.T) {
	engine := newFakeEngine()
	o, ctx := startOrchestrator(t, engine)
	o.SetPlaylist(ctx, testPlaylist(t, true, protocol.KindVideo))

	if err := o.SetPaused(ctx, true); err != nil {
		t.Fatalf("pause: %v", err)
	}
	if !engine.isPaused() || o.Status().State != protocol.PlaybackPaused {
		t.Fatalf("pause not applied: engine=%v state=%s", engine.isPaused(), o.Status().State)
	}
	if err := o.SetPaused(ctx, false); err != nil {
		t.Fatalf("resume: %v", err)
	}
	if engine.isPaused() || o.Status().State != protocol.PlaybackPlaying {
		t.Fatalf("resume not applied: engine=%v state=%s", engine.isPaused(), o.Status().State)
	}
}

func TestStopAndPlay(t *testing.T) {
	engine := newFakeEngine()
	o, ctx := startOrchestrator(t, engine)
	pl := testPlaylist(t, true, protocol.KindVideo, protocol.KindVideo)
	o.SetPlaylist(ctx, pl)

	if err := o.Stop(ctx); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if o.Status().State != protocol.PlaybackStopped {
		t.Fatalf("state after stop = %s", o.Status().State)
	}
	// Items ending while stopped must not restart playback.
	engine.push(Event{Kind: EventItemEnded, Reason: "eof"})
	time.Sleep(20 * time.Millisecond)
	if o.Status().State != protocol.PlaybackStopped {
		t.Fatal("a stray item-ended event restarted a stopped player")
	}

	if err := o.Play(ctx); err != nil {
		t.Fatalf("play: %v", err)
	}
	if o.Status().State != protocol.PlaybackPlaying {
		t.Fatalf("state after play = %s", o.Status().State)
	}
}

func TestRestartReturnsToFirstItem(t *testing.T) {
	engine := newFakeEngine()
	o, ctx := startOrchestrator(t, engine)
	o.SetPlaylist(ctx, testPlaylist(t, true, protocol.KindVideo, protocol.KindVideo, protocol.KindVideo))

	o.Next(ctx)
	o.Next(ctx)
	if o.Status().ItemIndex != 2 {
		t.Fatalf("index after two Next = %d, want 2", o.Status().ItemIndex)
	}
	if err := o.Restart(ctx); err != nil {
		t.Fatalf("restart: %v", err)
	}
	if o.Status().ItemIndex != 0 {
		t.Fatalf("index after restart = %d, want 0", o.Status().ItemIndex)
	}
}

func TestNextAndPreviousWrap(t *testing.T) {
	engine := newFakeEngine()
	o, ctx := startOrchestrator(t, engine)
	o.SetPlaylist(ctx, testPlaylist(t, true, protocol.KindVideo, protocol.KindVideo))

	o.Previous(ctx)
	if got := o.Status().ItemIndex; got != 1 {
		t.Fatalf("Previous from item 0 = %d, want 1 (wrap)", got)
	}
	o.Next(ctx)
	if got := o.Status().ItemIndex; got != 0 {
		t.Fatalf("Next from the last item = %d, want 0 (wrap)", got)
	}
}

func TestBrokenItemIsSkipped(t *testing.T) {
	engine := newFakeEngine()
	o, ctx := startOrchestrator(t, engine)
	pl := testPlaylist(t, true, protocol.KindVideo, protocol.KindVideo)
	engine.failPaths[pl.Items[0].Path] = errors.New("codec exploded")

	if err := o.SetPlaylist(ctx, pl); err != nil {
		t.Fatalf("set playlist: %v", err)
	}
	// The bad first item must not stop the sign: it skips to the good one.
	if got := engine.lastLoad(t).Path; got != pl.Items[1].Path {
		t.Fatalf("loaded %q, want the second item after skipping the broken first", got)
	}
	st := o.Status()
	if st.State != protocol.PlaybackPlaying || st.ItemIndex != 1 {
		t.Fatalf("status after skip = %+v", st)
	}
}

func TestEveryItemBrokenEntersErrorState(t *testing.T) {
	engine := newFakeEngine()
	o, ctx := startOrchestrator(t, engine)
	pl := testPlaylist(t, true, protocol.KindVideo, protocol.KindVideo)
	for _, item := range pl.Items {
		engine.failPaths[item.Path] = errors.New("unreadable")
	}

	if err := o.SetPlaylist(ctx, pl); err == nil {
		t.Fatal("expected an error when no item can be played")
	}
	if st := o.Status(); st.State != protocol.PlaybackError {
		t.Fatalf("state = %s, want error", st.State)
	}
	if len(engine.loaded()) != 0 {
		t.Fatalf("engine should have loaded nothing, got %v", engine.loaded())
	}
}

func TestEngineRestartResumesPlayback(t *testing.T) {
	engine := newFakeEngine()
	o, ctx := startOrchestrator(t, engine)
	pl := testPlaylist(t, true, protocol.KindVideo, protocol.KindVideo)
	o.SetPlaylist(ctx, pl)
	o.Next(ctx)
	if o.Status().ItemIndex != 1 {
		t.Fatal("setup: expected to be on item 1")
	}
	before := len(engine.loaded())

	// mpv dies and the supervisor brings a fresh one up. The orchestrator
	// must put the same item back on screen (P-009).
	engine.push(Event{Kind: EventEngineDown, Reason: "mpv exited"})
	engine.push(Event{Kind: EventEngineUp})

	waitFor(t, "playback to be re-established", func() bool { return len(engine.loaded()) > before })
	if got := engine.lastLoad(t).Path; got != pl.Items[1].Path {
		t.Fatalf("after restart loaded %q, want item 1 %q", got, pl.Items[1].Path)
	}
	if o.Status().State != protocol.PlaybackPlaying {
		t.Fatalf("state after engine restart = %s", o.Status().State)
	}
}

func TestEngineRestartPreservesPause(t *testing.T) {
	engine := newFakeEngine()
	o, ctx := startOrchestrator(t, engine)
	o.SetPlaylist(ctx, testPlaylist(t, true, protocol.KindVideo))
	o.SetPaused(ctx, true)
	before := len(engine.loaded())

	engine.push(Event{Kind: EventEngineDown, Reason: "crash"})
	engine.push(Event{Kind: EventEngineUp})
	waitFor(t, "reload after restart", func() bool { return len(engine.loaded()) > before })
	waitFor(t, "pause to be reapplied", func() bool { return engine.isPaused() })
	if o.Status().State != protocol.PlaybackPaused {
		t.Fatalf("state = %s, want paused", o.Status().State)
	}
}

func TestEngineRestartWhileStoppedStaysStopped(t *testing.T) {
	engine := newFakeEngine()
	o, ctx := startOrchestrator(t, engine)
	o.SetPlaylist(ctx, testPlaylist(t, true, protocol.KindVideo))
	o.Stop(ctx)
	before := len(engine.loaded())

	engine.push(Event{Kind: EventEngineUp})
	time.Sleep(30 * time.Millisecond)
	if len(engine.loaded()) != before {
		t.Fatal("an engine restart resumed playback that an operator had stopped")
	}
}

func TestEmptyPlaylistBlanksDisplay(t *testing.T) {
	engine := newFakeEngine()
	o, ctx := startOrchestrator(t, engine)
	o.SetPlaylist(ctx, testPlaylist(t, true, protocol.KindVideo))

	if err := o.SetPlaylist(ctx, Playlist{}); err != nil {
		t.Fatalf("clear playlist: %v", err)
	}
	if o.Status().State != protocol.PlaybackStopped || o.Status().ItemCount != 0 {
		t.Fatalf("status = %+v", o.Status())
	}
	if err := o.Play(ctx); err == nil {
		t.Fatal("Play with no program should report an error")
	}
}

// A display that cannot render ends every file the moment it is loaded. The
// player must notice and park the program instead of cycling the playlist
// several times a second forever, and it must say why.
func TestPlaylistThatNeverPlaysStopsSpinning(t *testing.T) {
	engine := newFakeEngine()
	engine.mu.Lock()
	engine.status.LastError = "[vo/gpu] Failed initializing any suitable GPU context!"
	engine.mu.Unlock()

	o, ctx := startOrchestratorWith(t, engine, Options{MinimumItemDuration: time.Hour})
	pl := testPlaylist(t, true, protocol.KindVideo, protocol.KindVideo)
	if err := o.SetPlaylist(ctx, pl); err != nil {
		t.Fatalf("set playlist: %v", err)
	}

	// Every item reports that it finished the instant it started.
	for i := 0; i < 4; i++ {
		engine.push(Event{Kind: EventItemEnded, Reason: "eof"})
	}
	waitFor(t, "the player to give up on an unplayable program", func() bool {
		return o.Status().State == protocol.PlaybackError
	})

	loadsAtError := len(engine.loaded())
	time.Sleep(100 * time.Millisecond)
	if got := len(engine.loaded()); got != loadsAtError {
		t.Errorf("the player kept loading items after giving up: %d -> %d", loadsAtError, got)
	}
	if msg := o.Status().LastError; !strings.Contains(msg, "display") {
		t.Errorf("LastError = %q, want it to point at the display", msg)
	}
}

// fakeClock lets a test step over the retry backoff without waiting for it.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{t: time.Date(2026, 8, 19, 9, 0, 0, 0, time.UTC)}
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func TestRetryBacksOffWhileTheDisplayStaysBroken(t *testing.T) {
	engine := newFakeEngine()
	clock := newFakeClock()
	o, ctx := startOrchestratorWith(t, engine, Options{
		Now: clock.now, MinimumItemDuration: time.Hour,
	})
	o.SetPlaylist(ctx, testPlaylist(t, true, protocol.KindVideo))

	var delays []time.Duration
	for round := 0; round < 4; round++ {
		engine.push(Event{Kind: EventItemEnded, Reason: "eof"})
		waitFor(t, "the player to park the program", func() bool {
			return o.Status().State == protocol.PlaybackError
		})
		delay, err := orchestratorRetryDelay(ctx, o, clock.now())
		if err != nil {
			t.Fatalf("read retry delay: %v", err)
		}
		delays = append(delays, delay)

		// Let the clock run past the retry so the tick tries again by itself,
		// which is how a display that gets plugged back in recovers.
		clock.advance(delay + time.Second)
		waitFor(t, "the scheduled retry", func() bool {
			return o.Status().State == protocol.PlaybackPlaying
		})
	}

	if delays[0] != allItemsFailedRetry {
		t.Errorf("first retry waited %v, want %v", delays[0], allItemsFailedRetry)
	}
	// Each wait grows until it reaches the cap, then stays there.
	for i := 1; i < len(delays); i++ {
		if delays[i] < delays[i-1] {
			t.Fatalf("retry delays shrank: %v", delays)
		}
		if delays[i] > maxFailureRetry {
			t.Fatalf("retry delay %v exceeded the cap %v (all: %v)", delays[i], maxFailureRetry, delays)
		}
	}
	if delays[len(delays)-1] != maxFailureRetry {
		t.Errorf("retries never reached the cap: %v", delays)
	}
}

// orchestratorRetryDelay reports how long the player has actually decided to
// wait before trying again. It reads from inside the Run goroutine, which is
// the only place the scheduling state may be touched.
func orchestratorRetryDelay(ctx context.Context, o *Orchestrator, now time.Time) (time.Duration, error) {
	var d time.Duration
	err := o.do(ctx, "test_retry_delay", func(context.Context) error {
		d = o.retryAt.Sub(now)
		return nil
	})
	return d, err
}

func TestItemsThatPlayProperlyResetTheFailureCount(t *testing.T) {
	engine := newFakeEngine()
	// Zero means "use the default", so a real threshold is exercised here.
	o, ctx := startOrchestratorWith(t, engine, Options{MinimumItemDuration: 0})
	pl := testPlaylist(t, true, protocol.KindVideo, protocol.KindVideo)
	o.SetPlaylist(ctx, pl)

	// One instant end is a bad file, not a broken display: keep going.
	engine.push(Event{Kind: EventItemEnded, Reason: "eof"})
	waitFor(t, "advance past the first item", func() bool { return o.Status().ItemIndex == 1 })
	if got := o.Status().State; got != protocol.PlaybackPlaying {
		t.Fatalf("state = %s, want playing after a single fast end", got)
	}
}

func TestNullEnginePlaysThroughAPlaylist(t *testing.T) {
	engine := NewNull(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError})))
	// Keep the simulated durations short so the test finishes quickly.
	engine.VideoDuration = 30 * time.Millisecond
	if err := engine.Start(context.Background()); err != nil {
		t.Fatalf("start null engine: %v", err)
	}
	t.Cleanup(func() { engine.Stop(context.Background()) })

	o, ctx := startOrchestratorWith(t, engine, Options{MinimumItemDuration: 5 * time.Millisecond})
	pl := testPlaylist(t, true, protocol.KindVideo, protocol.KindVideo)
	if err := o.SetPlaylist(ctx, pl); err != nil {
		t.Fatalf("set playlist: %v", err)
	}
	waitFor(t, "the null engine to advance the playlist", func() bool { return o.Status().ItemIndex == 1 })
	waitFor(t, "the null engine to loop", func() bool { return o.Status().ItemIndex == 0 })
}

func TestNullEngineRejectsMissingFile(t *testing.T) {
	engine := NewNull(nil)
	engine.Start(context.Background())
	defer engine.Stop(context.Background())

	err := engine.Load(context.Background(), LoadRequest{Path: filepath.Join(t.TempDir(), "gone.mp4")})
	if err == nil {
		t.Fatal("expected loading a missing file to fail")
	}
}
