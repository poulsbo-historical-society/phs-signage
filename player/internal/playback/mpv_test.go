package playback

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/phs/phs-signage/shared/protocol"
)

// The mpv engine is the one component that cannot be tested against a mock,
// because what it has to get right is process supervision: launching a
// child, finding its socket, noticing it died, and bringing it back. So these
// tests re-exec the test binary as a stand-in mpv that speaks just enough of
// the real JSON IPC protocol.
//
// mpv itself is not required, which is what keeps this runnable on a
// workstation and in CI.

const fakeMPVEnv = "PHS_TEST_FAKE_MPV"

func TestMain(m *testing.M) {
	if os.Getenv(fakeMPVEnv) != "" {
		runFakeMPV()
		return
	}
	os.Exit(m.Run())
}

// runFakeMPV impersonates mpv: it creates the IPC socket it was told to, and
// answers commands the way mpv does. Behaviour is steered by environment
// variables so each test can pick a failure mode.
func runFakeMPV() {
	var socketPath string
	for _, arg := range os.Args[1:] {
		if strings.HasPrefix(arg, "--input-ipc-server=") {
			socketPath = strings.TrimPrefix(arg, "--input-ipc-server=")
		}
	}
	switch os.Getenv(fakeMPVEnv) {
	case "exit-immediately":
		os.Exit(1)
	case "no-socket":
		// Start, but never create the socket: the engine must give up and
		// report a useful error rather than hanging.
		time.Sleep(30 * time.Second)
		os.Exit(0)
	}
	if socketPath == "" {
		fmt.Fprintln(os.Stderr, "fake mpv: no --input-ipc-server argument")
		os.Exit(2)
	}

	ln, err := net.Listen("unix", socketPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "fake mpv:", err)
		os.Exit(2)
	}
	defer ln.Close()

	// Record what we were asked to do where the test can read it.
	var logFile *os.File
	if path := os.Getenv("PHS_TEST_FAKE_MPV_LOG"); path != "" {
		logFile, _ = os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		defer logFile.Close()
	}

	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go func() {
			defer conn.Close()
			scanner := bufio.NewScanner(conn)
			for scanner.Scan() {
				var req struct {
					Command   []any `json:"command"`
					RequestID int64 `json:"request_id"`
				}
				if json.Unmarshal(scanner.Bytes(), &req) != nil || len(req.Command) == 0 {
					continue
				}
				if logFile != nil {
					line, _ := json.Marshal(req.Command)
					fmt.Fprintf(logFile, "%s\n", line)
				}
				name, _ := req.Command[0].(string)
				resp := map[string]any{"error": "success", "request_id": req.RequestID}
				switch name {
				case "get_property":
					switch req.Command[1] {
					case "time-pos":
						resp["data"] = 4.5
					case "duration":
						resp["data"] = 90.0
					case "pause":
						resp["data"] = false
					default:
						resp["data"] = nil
					}
				case "quit":
					out, _ := json.Marshal(resp)
					conn.Write(append(out, '\n'))
					os.Exit(0)
				}
				out, _ := json.Marshal(resp)
				conn.Write(append(out, '\n'))
			}
		}()
	}
}

type mpvHarness struct {
	engine  *MPV
	logPath string
}

func startFakeEngine(t *testing.T, mode string) *mpvHarness {
	t.Helper()
	dir := t.TempDir()
	logPath := filepath.Join(dir, "commands.log")

	self, err := os.Executable()
	if err != nil {
		t.Fatalf("locate the test binary: %v", err)
	}
	// The engine execs this binary; the environment makes it behave as mpv.
	os.Setenv(fakeMPVEnv, mode)
	os.Setenv("PHS_TEST_FAKE_MPV_LOG", logPath)
	t.Cleanup(func() {
		os.Unsetenv(fakeMPVEnv)
		os.Unsetenv("PHS_TEST_FAKE_MPV_LOG")
	})

	engine := NewMPV(MPVOptions{
		BinaryPath:     self,
		SocketPath:     filepath.Join(dir, "mpv.sock"),
		RestartBackoff: 50 * time.Millisecond,
		Logger:         slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError})),
	})
	return &mpvHarness{engine: engine, logPath: logPath}
}

func (h *mpvHarness) commands(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(h.logPath)
	if err != nil {
		return nil
	}
	var out []string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line != "" {
			out = append(out, line)
		}
	}
	return out
}

func TestMPVStartsConnectsAndLoads(t *testing.T) {
	h := startFakeEngine(t, "ok")
	ctx := context.Background()
	if err := h.engine.Start(ctx); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer h.engine.Stop(ctx)

	select {
	case ev := <-h.engine.Events():
		if ev.Kind != EventEngineUp {
			t.Fatalf("first event = %s, want engine_up", ev.Kind)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("engine never reported that it was up")
	}

	if err := h.engine.Load(ctx, LoadRequest{Path: "/media/clip.mp4", Kind: protocol.KindVideo}); err != nil {
		t.Fatalf("load video: %v", err)
	}
	if err := h.engine.Load(ctx, LoadRequest{Path: "/media/poster.png", Kind: protocol.KindImage, DisplaySeconds: 7}); err != nil {
		t.Fatalf("load image: %v", err)
	}

	cmds := strings.Join(h.commands(t), "\n")
	// A video must reset the image timer to infinity, or mpv would cut it
	// short at the previous image's duration.
	if !strings.Contains(cmds, `["set_property","image-display-duration","inf"]`) {
		t.Errorf("video load did not reset image-display-duration:\n%s", cmds)
	}
	if !strings.Contains(cmds, `["set_property","image-display-duration",7]`) {
		t.Errorf("image load did not set its duration:\n%s", cmds)
	}
	if !strings.Contains(cmds, `["loadfile","/media/clip.mp4","replace"]`) {
		t.Errorf("video was not loaded:\n%s", cmds)
	}
	// The duration must be set before the file is loaded, since mpv reads it
	// at load time.
	setIdx := strings.Index(cmds, `["set_property","image-display-duration",7]`)
	loadIdx := strings.Index(cmds, `["loadfile","/media/poster.png","replace"]`)
	if setIdx < 0 || loadIdx < 0 || setIdx > loadIdx {
		t.Errorf("image duration was not set before the load:\n%s", cmds)
	}
}

func TestMPVStatusReadsProperties(t *testing.T) {
	h := startFakeEngine(t, "ok")
	ctx := context.Background()
	if err := h.engine.Start(ctx); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer h.engine.Stop(ctx)

	status := h.engine.Status(ctx)
	if !status.Running || !status.HasPosition || status.Position != 4.5 || status.Duration != 90 {
		t.Fatalf("status = %+v", status)
	}
}

func TestMPVPauseAndClear(t *testing.T) {
	h := startFakeEngine(t, "ok")
	ctx := context.Background()
	h.engine.Start(ctx)
	defer h.engine.Stop(ctx)

	if err := h.engine.SetPaused(ctx, true); err != nil {
		t.Fatalf("pause: %v", err)
	}
	if err := h.engine.Clear(ctx); err != nil {
		t.Fatalf("clear: %v", err)
	}
	cmds := strings.Join(h.commands(t), "\n")
	if !strings.Contains(cmds, `["set_property","pause",true]`) {
		t.Errorf("pause was not sent:\n%s", cmds)
	}
	if !strings.Contains(cmds, `["stop"]`) {
		t.Errorf("clear did not stop playback:\n%s", cmds)
	}
}

func TestMPVRestartsAfterTheProcessDies(t *testing.T) {
	h := startFakeEngine(t, "ok")
	ctx := context.Background()
	if err := h.engine.Start(ctx); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer h.engine.Stop(ctx)

	waitForEvent(t, h.engine, EventEngineUp, 10*time.Second)

	// "quit" makes the fake mpv exit, standing in for a crash.
	h.engine.Load(ctx, LoadRequest{Path: "/media/clip.mp4", Kind: protocol.KindVideo})
	client, err := h.engine.currentClient()
	if err != nil {
		t.Fatalf("no client: %v", err)
	}
	client.Command(ctx, "quit")

	waitForEvent(t, h.engine, EventEngineDown, 10*time.Second)
	waitForEvent(t, h.engine, EventEngineUp, 20*time.Second)

	if got := h.engine.Status(ctx); !got.Running || got.Restarts < 1 {
		t.Fatalf("status after restart = %+v, want a running engine with a restart recorded", got)
	}
	// The replacement must be usable, not just alive.
	if err := h.engine.Load(ctx, LoadRequest{Path: "/media/again.mp4", Kind: protocol.KindVideo}); err != nil {
		t.Fatalf("load after restart: %v", err)
	}
}

func TestMPVReportsAMissingBinary(t *testing.T) {
	engine := NewMPV(MPVOptions{
		BinaryPath: filepath.Join(t.TempDir(), "definitely-not-mpv"),
		SocketPath: filepath.Join(t.TempDir(), "mpv.sock"),
		Logger:     slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError})),
	})
	err := engine.Start(context.Background())
	if err == nil {
		t.Fatal("expected starting a nonexistent mpv to fail")
	}
	if !strings.Contains(err.Error(), "mpv not found") {
		t.Errorf("error should say the binary is missing, got %q", err)
	}
}

func TestMPVFailsWhenTheSocketNeverAppears(t *testing.T) {
	h := startFakeEngine(t, "no-socket")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	err := h.engine.Start(ctx)
	if err == nil {
		h.engine.Stop(context.Background())
		t.Fatal("expected start to fail when mpv never opens its socket")
	}
	if !strings.Contains(err.Error(), "IPC socket") {
		t.Errorf("error should mention the socket, got %q", err)
	}
}

func TestMPVStopIsIdempotent(t *testing.T) {
	h := startFakeEngine(t, "ok")
	ctx := context.Background()
	h.engine.Start(ctx)
	if err := h.engine.Stop(ctx); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if err := h.engine.Stop(ctx); err != nil {
		t.Fatalf("second stop: %v", err)
	}
	// Commands after shutdown must fail cleanly rather than panic.
	if err := h.engine.Load(ctx, LoadRequest{Path: "/x.mp4"}); err == nil {
		t.Error("loading after stop should fail")
	}
	if _, err := os.Stat(h.engine.opts.SocketPath); err == nil {
		t.Error("the IPC socket was left behind")
	}
}

func waitForEvent(t *testing.T, engine *MPV, kind EventKind, timeout time.Duration) {
	t.Helper()
	deadline := time.After(timeout)
	for {
		select {
		case ev, ok := <-engine.Events():
			if !ok {
				t.Fatalf("event channel closed while waiting for %s", kind)
			}
			if ev.Kind == kind {
				return
			}
		case <-deadline:
			t.Fatalf("timed out waiting for %s", kind)
		}
	}
}

func TestMPVErrorClassification(t *testing.T) {
	outputErrors := []string{
		"[vo/gpu/drm] No primary DRM device could be picked!",
		"[vo/gpu] Failed initializing any suitable GPU context!",
		"Error opening/initializing the selected video_out (--vo) device.",
	}
	for _, line := range outputErrors {
		if !isMPVError(line) {
			t.Errorf("%q was not recognised as an error", line)
		}
		if !isOutputError(line) {
			t.Errorf("%q was not recognised as a video-output error", line)
		}
	}

	// Cascading decoder noise is an error, but not the reason.
	cascade := "[lavf] ...treating it as fatal error."
	if !isMPVError(cascade) || isOutputError(cascade) {
		t.Errorf("%q classified wrongly", cascade)
	}

	// PipeWire complains on every start and has nothing to do with the sign.
	noise := "[E][22:02:42] pw.conf | can't load config client.conf: No such file or directory"
	if isMPVError(noise) {
		t.Errorf("PipeWire noise %q should be ignored", noise)
	}
	if isMPVError("Playing: /var/lib/phs-player/media/ab/abcdef") {
		t.Error("an ordinary progress line was treated as an error")
	}
}

func TestMPVKeepsTheRootCauseNotTheCascade(t *testing.T) {
	h := startFakeEngine(t, "ok")
	if err := h.engine.Start(context.Background()); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer h.engine.Stop(context.Background())

	// Feed the sequence a disconnected display actually produces.
	h.engine.drainOutput(io.NopCloser(strings.NewReader(
		"[vo/gpu/drm] No primary DRM device could be picked!\n" +
			"Error opening/initializing the selected video_out (--vo) device.\n" +
			"[lavf] ...treating it as fatal error.\n")))

	got := h.engine.Status(context.Background()).LastError
	if !strings.Contains(got, "video_out") && !strings.Contains(got, "DRM") {
		t.Fatalf("LastError = %q, want the video-output cause rather than the cascade", got)
	}
}
