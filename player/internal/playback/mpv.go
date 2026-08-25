package playback

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/phs/phs-signage/player/internal/mpvipc"
	"github.com/phs/phs-signage/shared/protocol"
)

// MPVOptions configures the mpv engine.
type MPVOptions struct {
	// BinaryPath is the mpv executable, looked up on PATH when not absolute.
	BinaryPath string
	// SocketPath is where mpv is told to create its JSON IPC socket.
	SocketPath string
	// ExtraArgs are appended to the arguments the engine computes. A Pi
	// without a desktop typically needs --vo=gpu --gpu-context=drm, plus
	// --profile=fast --video-sync=display-resample to hold the display
	// clock. See docs/operations.md for why presentation is tuned by
	// configuration rather than here: the right values depend on the panel.
	ExtraArgs []string
	// RestartBackoff is the initial delay before restarting a dead mpv; it
	// doubles up to maxRestartBackoff.
	RestartBackoff time.Duration
	Logger         *slog.Logger
}

const (
	maxRestartBackoff = time.Minute
	// mpv normally opens its IPC socket within a few hundred milliseconds.
	ipcConnectTimeout = 10 * time.Second
	commandTimeout    = 5 * time.Second
)

// process is one mpv invocation and everything tied to its lifetime.
type process struct {
	cmd    *exec.Cmd
	client *mpvipc.Client
	// wait is delivered exactly one value: the result of cmd.Wait(). Wait is
	// called in exactly one place so that shutdown and supervision can both
	// observe the exit without racing.
	wait chan error
}

// MPV supervises an mpv subprocess and drives it over JSON IPC.
//
// Public methods take a snapshot of the current process under the mutex and
// then talk to mpv without holding it, so a slow command can never block a
// restart.
type MPV struct {
	opts MPVOptions
	log  *slog.Logger

	mu       sync.Mutex
	proc     *process
	running  bool
	paused   bool
	restarts int
	lastErr  string
	// generation increments on every successful (re)start, so events from a
	// previous connection can be discarded.
	generation uint64

	events      chan Event
	emitMu      sync.Mutex
	eventsClose bool

	stopSupervisor context.CancelFunc
	stopOnce       sync.Once
}

// NewMPV returns an unstarted mpv engine.
func NewMPV(opts MPVOptions) *MPV {
	if opts.BinaryPath == "" {
		opts.BinaryPath = "mpv"
	}
	if opts.RestartBackoff <= 0 {
		opts.RestartBackoff = 2 * time.Second
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	return &MPV{
		opts:   opts,
		log:    opts.Logger.With("engine", "mpv"),
		events: make(chan Event, 32),
	}
}

// Name implements Engine.
func (m *MPV) Name() string { return "mpv" }

// Events implements Engine.
func (m *MPV) Events() <-chan Event { return m.events }

// Start implements Engine. It brings mpv up once synchronously so that a
// missing or misconfigured binary is reported immediately, then hands over to
// the supervisor.
func (m *MPV) Start(ctx context.Context) error {
	if _, err := exec.LookPath(m.opts.BinaryPath); err != nil {
		return fmt.Errorf("mpv not found at %q: %w", m.opts.BinaryPath, err)
	}
	if err := os.MkdirAll(filepath.Dir(m.opts.SocketPath), 0o755); err != nil {
		return fmt.Errorf("create runtime directory: %w", err)
	}

	supervisorCtx, cancel := context.WithCancel(context.Background())
	m.stopSupervisor = cancel
	if err := m.launch(ctx); err != nil {
		cancel()
		return err
	}
	go m.supervise(supervisorCtx)
	return nil
}

// launch starts one mpv process and connects to its IPC socket.
func (m *MPV) launch(ctx context.Context) error {
	// A socket left behind by a killed mpv would make the new process fail to
	// bind, and we would then connect to a dead socket.
	os.Remove(m.opts.SocketPath)

	args := m.arguments()
	cmd := exec.Command(m.opts.BinaryPath, args...)
	// Own process group: signalling the group guarantees we never leave an
	// orphaned mpv holding the display.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// mpv writes its diagnostics to stdout, not stderr, so both have to be
	// captured or the useful half is lost. One pipe for both also keeps the
	// messages in the order mpv emitted them.
	pr, pw, err := os.Pipe()
	if err != nil {
		return fmt.Errorf("capture mpv output: %w", err)
	}
	cmd.Stdout = pw
	cmd.Stderr = pw
	if err := cmd.Start(); err != nil {
		pr.Close()
		pw.Close()
		return fmt.Errorf("start mpv: %w", err)
	}
	// The child holds its own descriptors now; dropping the parent's write end
	// is what lets the reader see EOF when mpv exits.
	pw.Close()
	go m.drainOutput(pr)
	wait := make(chan error, 1)
	go func() { wait <- cmd.Wait() }()

	dialCtx, cancel := context.WithTimeout(ctx, ipcConnectTimeout)
	defer cancel()
	client, err := mpvipc.Dial(dialCtx, m.opts.SocketPath)
	if err != nil {
		killGroup(cmd)
		<-wait
		return fmt.Errorf("mpv started but its IPC socket never appeared: %w", err)
	}

	proc := &process{cmd: cmd, client: client, wait: wait}
	m.mu.Lock()
	m.proc = proc
	m.running = true
	m.paused = false
	m.lastErr = ""
	m.generation++
	gen := m.generation
	m.mu.Unlock()

	go m.forwardEvents(client, gen)
	m.log.Info("mpv started", "pid", cmd.Process.Pid, "socket", m.opts.SocketPath)
	m.emit(Event{Kind: EventEngineUp, At: time.Now()})
	return nil
}

// arguments builds the mpv command line. Everything here is about running
// unattended on a display with no keyboard: no terminal, no OSD, no input,
// and a window that stays up between items so the screen never flashes back
// to the console.
func (m *MPV) arguments() []string {
	args := []string{
		"--input-ipc-server=" + m.opts.SocketPath,
		"--idle=yes",
		"--force-window=yes",
		"--fullscreen",
		// --no-terminal would be the obvious choice here, but it suppresses
		// every mpv diagnostic as well as terminal input. Disabling only the
		// input side keeps stderr, which is where the reason a display is not
		// working actually appears.
		"--no-input-terminal",
		"--no-input-default-bindings",
		"--input-vo-keyboard=no",
		"--no-osc",
		"--osd-level=0",
		"--cursor-autohide=always",
		"--keep-open=no",
		"--loop-file=no",
		"--loop-playlist=no",
		// Program order is driven from Go, so mpv must never advance or
		// repeat on its own; image duration is set per item before loading.
		"--image-display-duration=inf",
		"--msg-level=all=warn",
	}
	return append(args, m.opts.ExtraArgs...)
}

// supervise restarts mpv whenever it dies, with exponential backoff, for as
// long as the engine is meant to be running.
func (m *MPV) supervise(ctx context.Context) {
	backoff := m.opts.RestartBackoff
	for {
		m.mu.Lock()
		proc := m.proc
		m.mu.Unlock()
		if proc == nil {
			return
		}

		// A wedged mpv that drops its IPC socket is as dead as one that
		// exited, so watch both.
		var reason string
		select {
		case <-ctx.Done():
			return
		case err := <-proc.wait:
			reason = "mpv exited"
			if err != nil {
				reason = fmt.Sprintf("mpv exited: %v", err)
			}
		case <-proc.client.Done():
			reason = "mpv IPC connection lost"
			killGroup(proc.cmd)
			<-proc.wait
		}

		select {
		case <-ctx.Done():
			return
		default:
		}

		m.mu.Lock()
		m.running = false
		m.lastErr = reason
		m.restarts++
		m.proc = nil
		m.mu.Unlock()
		proc.client.Close()

		m.log.Warn("mpv stopped, restarting", "reason", reason, "backoff", backoff)
		m.emit(Event{Kind: EventEngineDown, Reason: reason, At: time.Now()})

		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}

		if err := m.launch(ctx); err != nil {
			m.mu.Lock()
			m.lastErr = err.Error()
			m.mu.Unlock()
			m.log.Error("mpv restart failed", "error", err)
			if backoff *= 2; backoff > maxRestartBackoff {
				backoff = maxRestartBackoff
			}
			continue
		}
		backoff = m.opts.RestartBackoff
	}
}

// forwardEvents translates one connection's mpv events into engine events.
func (m *MPV) forwardEvents(client *mpvipc.Client, gen uint64) {
	for ev := range client.Events() {
		if ev.Name != "end-file" {
			continue
		}
		m.mu.Lock()
		stale := gen != m.generation
		m.mu.Unlock()
		if stale {
			return
		}
		switch ev.Reason {
		case "eof":
			m.emit(Event{Kind: EventItemEnded, Reason: ev.Reason, At: time.Now()})
		case "error":
			// A file that cannot be decoded still has to yield the display,
			// or a single bad upload would freeze the sign forever.
			m.emit(Event{
				Kind:   EventItemEnded,
				Reason: ev.Reason,
				Err:    errors.New("mpv failed to play the file"),
				At:     time.Now(),
			})
		default:
			// "stop", "quit" and "redirect" are consequences of our own
			// loadfile/stop commands, not an item finishing.
		}
	}
}

// drainOutput forwards mpv's own messages to the journal and keeps the most
// recent error where health reporting can find it. Without this, a display
// that fails to initialise looks like silence: the service is up, mpv is up,
// and nothing anywhere says why the screen is black.
func (m *MPV) drainOutput(r io.ReadCloser) {
	defer r.Close()
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 8*1024), 128*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		m.log.Warn("mpv: " + line)
		if !isMPVError(line) {
			continue
		}
		m.mu.Lock()
		// A failing video output produces a cascade: the real cause comes
		// first and decoder complaints follow. Quoting the last line would
		// show an operator the symptom instead of the reason, so an output
		// error is never overwritten by a lesser one.
		if isOutputError(line) || !isOutputError(m.lastErr) {
			m.lastErr = line
		}
		m.mu.Unlock()
	}
}

// isOutputError reports whether a line is about mpv failing to get a picture
// onto a screen, which is the class of failure an operator can act on.
func isOutputError(line string) bool {
	lower := strings.ToLower(line)
	for _, marker := range []string{"vo/", "video_out", "--vo", "gpu context", "drm"} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// isMPVError picks out the lines worth surfacing to an operator from mpv's
// generally chatty output.
func isMPVError(line string) bool {
	lower := strings.ToLower(line)
	for _, marker := range []string{"error", "failed", "could not", "can't", "cannot", "no primary"} {
		if strings.Contains(lower, marker) {
			// PipeWire moans about a missing client.conf on every start and
			// it has nothing to do with whether the sign is working.
			if strings.Contains(line, "pw.conf") {
				return false
			}
			return true
		}
	}
	return false
}

func (m *MPV) emit(ev Event) {
	m.emitMu.Lock()
	defer m.emitMu.Unlock()
	if m.eventsClose {
		return
	}
	select {
	case m.events <- ev:
	default:
		m.log.Warn("dropping playback event, consumer is not keeping up", "kind", ev.Kind)
	}
}

// Stop implements Engine.
func (m *MPV) Stop(ctx context.Context) error {
	m.stopOnce.Do(func() {
		if m.stopSupervisor != nil {
			m.stopSupervisor()
		}
		m.mu.Lock()
		proc := m.proc
		m.proc = nil
		m.running = false
		m.mu.Unlock()

		if proc != nil {
			// Ask mpv to exit cleanly first; escalate if it does not.
			quitCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			proc.client.Command(quitCtx, "quit")
			cancel()
			proc.client.Close()
			select {
			case <-proc.wait:
			case <-time.After(3 * time.Second):
				killGroup(proc.cmd)
				<-proc.wait
			}
		}
		os.Remove(m.opts.SocketPath)

		m.emitMu.Lock()
		m.eventsClose = true
		close(m.events)
		m.emitMu.Unlock()
	})
	return nil
}

// Load implements Engine.
func (m *MPV) Load(ctx context.Context, req LoadRequest) error {
	client, err := m.currentClient()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()

	// mpv reads image-display-duration when the file is loaded. Commands on
	// one connection are processed in order, so setting it immediately before
	// loadfile is deterministic rather than racy.
	if req.Kind == protocol.KindImage {
		seconds := req.DisplaySeconds
		if seconds <= 0 {
			seconds = protocol.DefaultImageDurationSeconds
		}
		if err := client.SetProperty(ctx, "image-display-duration", seconds); err != nil {
			return fmt.Errorf("set image duration: %w", err)
		}
	} else if err := client.SetProperty(ctx, "image-display-duration", "inf"); err != nil {
		return fmt.Errorf("reset image duration: %w", err)
	}

	if _, err := client.Command(ctx, "loadfile", req.Path, "replace"); err != nil {
		return fmt.Errorf("load %s: %w", req.Path, err)
	}
	// A pause left over from the previous item must not carry across.
	if err := client.SetProperty(ctx, "pause", false); err != nil {
		return fmt.Errorf("resume after load: %w", err)
	}
	m.mu.Lock()
	m.paused = false
	m.mu.Unlock()
	return nil
}

// Clear implements Engine.
func (m *MPV) Clear(ctx context.Context) error {
	client, err := m.currentClient()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	_, err = client.Command(ctx, "stop")
	return err
}

// SetPaused implements Engine.
func (m *MPV) SetPaused(ctx context.Context, paused bool) error {
	client, err := m.currentClient()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	if err := client.SetProperty(ctx, "pause", paused); err != nil {
		return err
	}
	m.mu.Lock()
	m.paused = paused
	m.mu.Unlock()
	return nil
}

// Status implements Engine.
func (m *MPV) Status(ctx context.Context) Status {
	m.mu.Lock()
	st := Status{Running: m.running, Paused: m.paused, Restarts: m.restarts, LastError: m.lastErr}
	proc := m.proc
	m.mu.Unlock()
	if proc == nil || !st.Running {
		return st
	}
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	if pos, ok, err := proc.client.GetFloat(ctx, "time-pos"); err == nil && ok {
		st.Position = pos
		st.HasPosition = true
	}
	if dur, ok, err := proc.client.GetFloat(ctx, "duration"); err == nil && ok {
		st.Duration = dur
	}
	if paused, ok, err := proc.client.GetBool(ctx, "pause"); err == nil && ok {
		st.Paused = paused
	}
	return st
}

func (m *MPV) currentClient() (*mpvipc.Client, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.proc == nil || !m.running {
		return nil, errors.New("mpv is not running")
	}
	return m.proc.client, nil
}

func killGroup(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}
