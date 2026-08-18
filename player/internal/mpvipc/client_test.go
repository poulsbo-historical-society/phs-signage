package mpvipc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"path/filepath"
	"testing"
	"time"
)

// fakeMPV is a stand-in for mpv's IPC socket. It answers commands with the
// canned reply the test registers and can push events at will.
type fakeMPV struct {
	t        *testing.T
	ln       net.Listener
	conns    chan net.Conn
	commands chan []any
	reply    func(cmd []any) response
}

func startFakeMPV(t *testing.T) *fakeMPV {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "mpv.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	f := &fakeMPV{
		t:        t,
		ln:       ln,
		conns:    make(chan net.Conn, 1),
		commands: make(chan []any, 16),
		reply:    func([]any) response { return response{Error: "success"} },
	}
	go f.accept()
	t.Cleanup(func() { ln.Close() })
	return f
}

func (f *fakeMPV) path() string { return f.ln.Addr().String() }

func (f *fakeMPV) accept() {
	conn, err := f.ln.Accept()
	if err != nil {
		return
	}
	f.conns <- conn
	scanner := bufio.NewScanner(conn)
	for scanner.Scan() {
		var req struct {
			Command   []any `json:"command"`
			RequestID int64 `json:"request_id"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &req); err != nil {
			continue
		}
		f.commands <- req.Command
		resp := f.reply(req.Command)
		resp.ID = req.RequestID
		out, _ := json.Marshal(resp)
		conn.Write(append(out, '\n'))
	}
}

func (f *fakeMPV) push(t *testing.T, line string) {
	t.Helper()
	select {
	case conn := <-f.conns:
		f.conns <- conn
		conn.Write([]byte(line + "\n"))
	case <-time.After(2 * time.Second):
		t.Fatal("no client connected")
	}
}

func (f *fakeMPV) hangUp(t *testing.T) {
	t.Helper()
	select {
	case conn := <-f.conns:
		conn.Close()
	case <-time.After(2 * time.Second):
		t.Fatal("no client connected")
	}
}

func TestCommandRoundTrip(t *testing.T) {
	f := startFakeMPV(t)
	f.reply = func(cmd []any) response {
		if cmd[0] == "get_property" && cmd[1] == "time-pos" {
			return response{Error: "success", Data: json.RawMessage(`12.5`)}
		}
		return response{Error: "success"}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := Dial(ctx, f.path())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer c.Close()

	if _, err := c.Command(ctx, "loadfile", "/tmp/x.mp4", "replace"); err != nil {
		t.Fatalf("loadfile: %v", err)
	}
	got := <-f.commands
	if len(got) != 3 || got[0] != "loadfile" || got[1] != "/tmp/x.mp4" {
		t.Fatalf("fake mpv saw %v", got)
	}

	pos, ok, err := c.GetFloat(ctx, "time-pos")
	if err != nil || !ok || pos != 12.5 {
		t.Fatalf("GetFloat = %v, %v, %v; want 12.5, true, nil", pos, ok, err)
	}
	<-f.commands
}

func TestCommandErrorIsReported(t *testing.T) {
	f := startFakeMPV(t)
	f.reply = func([]any) response { return response{Error: "property not found"} }

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, _ := Dial(ctx, f.path())
	defer c.Close()

	if _, err := c.Command(ctx, "get_property", "nonsense"); err == nil {
		t.Fatal("expected mpv error to surface")
	}
}

func TestNullPropertyIsNotAnError(t *testing.T) {
	f := startFakeMPV(t)
	f.reply = func([]any) response { return response{Error: "success", Data: json.RawMessage(`null`)} }

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, _ := Dial(ctx, f.path())
	defer c.Close()

	// A still image has no duration; mpv answers null and the player must
	// treat that as "unknown", not as a failure.
	_, ok, err := c.GetFloat(ctx, "duration")
	if err != nil || ok {
		t.Fatalf("GetFloat = _, %v, %v; want false, nil", ok, err)
	}
}

func TestEventsAreDelivered(t *testing.T) {
	f := startFakeMPV(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, _ := Dial(ctx, f.path())
	defer c.Close()

	// Force the connection to be established before pushing.
	c.Command(ctx, "ping")
	<-f.commands

	f.push(t, `{"event":"end-file","reason":"eof"}`)
	select {
	case ev := <-c.Events():
		if ev.Name != "end-file" || ev.Reason != "eof" {
			t.Fatalf("event = %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for event")
	}

	f.push(t, `{"event":"property-change","name":"time-pos","data":3.25}`)
	select {
	case ev := <-c.Events():
		if ev.Name != "property-change" || ev.PropertyName != "time-pos" || string(ev.Data) != "3.25" {
			t.Fatalf("property event = %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for property event")
	}
}

func TestGarbageLinesAreIgnored(t *testing.T) {
	f := startFakeMPV(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, _ := Dial(ctx, f.path())
	defer c.Close()
	c.Command(ctx, "ping")
	<-f.commands

	f.push(t, `not json at all`)
	f.push(t, `{"event":"idle"}`)

	select {
	case ev := <-c.Events():
		if ev.Name != "idle" {
			t.Fatalf("expected to skip garbage and see idle, got %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("garbage line broke the reader")
	}
}

func TestDisconnectUnblocksCallers(t *testing.T) {
	f := startFakeMPV(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, _ := Dial(ctx, f.path())
	c.Command(ctx, "ping")
	<-f.commands

	f.hangUp(t)

	select {
	case <-c.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("Done was not closed after mpv hung up")
	}
	if _, err := c.Command(ctx, "ping"); !errors.Is(err, ErrClosed) {
		t.Fatalf("command after close = %v, want ErrClosed", err)
	}
	if _, open := <-c.Events(); open {
		t.Fatal("event channel should be closed")
	}
}

func TestDialGivesUpWithContext(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	if _, err := Dial(ctx, filepath.Join(t.TempDir(), "absent.sock")); err == nil {
		t.Fatal("expected dial to a missing socket to fail")
	}
}
