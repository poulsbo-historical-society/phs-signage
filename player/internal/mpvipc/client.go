// Package mpvipc is a minimal client for mpv's JSON IPC protocol.
//
// The protocol is newline-delimited JSON over a Unix socket. Requests carry a
// request_id and are answered out of band by responses carrying the same id;
// anything without a request_id is an asynchronous event. This package hides
// that multiplexing behind ordinary blocking calls plus an event channel.
//
// It deliberately knows nothing about programs or playlists — that policy
// lives in the playback package, so mpv can be swapped or stubbed without
// touching playback logic.
package mpvipc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"
)

// ErrClosed is returned once the connection to mpv has gone away.
var ErrClosed = errors.New("mpvipc: connection closed")

// Event is an asynchronous message from mpv. Name is the mpv event name
// ("end-file", "file-loaded", "property-change", ...); Raw holds the full
// JSON so callers can pull out event-specific fields.
type Event struct {
	Name string
	// Reason is set for end-file events: "eof", "stop", "error", "quit",
	// "redirect", "unknown".
	Reason string
	// PropertyName and Data are set for property-change events.
	PropertyName string
	Data         json.RawMessage
	Raw          json.RawMessage
}

// Client is a connection to a running mpv instance.
type Client struct {
	conn   net.Conn
	events chan Event

	mu       sync.Mutex
	nextID   int64
	pending  map[int64]chan response
	closed   bool
	closeCh  chan struct{}
	closeErr error

	writeMu sync.Mutex
}

type response struct {
	Error string          `json:"error"`
	Data  json.RawMessage `json:"data"`
	ID    int64           `json:"request_id"`
}

// Dial connects to mpv's IPC socket, retrying until the socket appears or ctx
// is done. mpv creates the socket a moment after the process starts, so the
// caller would otherwise have to sleep and guess.
func Dial(ctx context.Context, socketPath string) (*Client, error) {
	var lastErr error
	for {
		conn, err := net.Dial("unix", socketPath)
		if err == nil {
			return newClient(conn), nil
		}
		lastErr = err
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("connect to mpv socket %s: %w (last error: %v)", socketPath, ctx.Err(), lastErr)
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func newClient(conn net.Conn) *Client {
	c := &Client{
		conn:    conn,
		events:  make(chan Event, 64),
		pending: make(map[int64]chan response),
		closeCh: make(chan struct{}),
	}
	go c.readLoop()
	return c
}

// Events returns the stream of asynchronous mpv events. The channel is closed
// when the connection ends. Consumers must keep reading: events are dropped
// rather than blocking mpv's reader if the buffer fills.
func (c *Client) Events() <-chan Event { return c.events }

// Done is closed when the connection to mpv is gone, for callers that want to
// react to mpv dying without draining events.
func (c *Client) Done() <-chan struct{} { return c.closeCh }

func (c *Client) readLoop() {
	scanner := bufio.NewScanner(c.conn)
	// mpv can emit long lines (e.g. a full playlist property); the default
	// 64 KiB token limit is not enough.
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var probe struct {
			Event     string `json:"event"`
			RequestID *int64 `json:"request_id"`
		}
		if err := json.Unmarshal(line, &probe); err != nil {
			continue // ignore anything that is not JSON we understand
		}
		if probe.Event != "" {
			c.dispatchEvent(line, probe.Event)
			continue
		}
		if probe.RequestID == nil {
			continue
		}
		var resp response
		if err := json.Unmarshal(line, &resp); err != nil {
			continue
		}
		c.deliver(resp)
	}
	err := scanner.Err()
	if err == nil {
		err = ErrClosed
	}
	c.shutdown(err)
}

func (c *Client) dispatchEvent(line []byte, name string) {
	var detail struct {
		Reason string          `json:"reason"`
		Name   string          `json:"name"`
		Data   json.RawMessage `json:"data"`
	}
	json.Unmarshal(line, &detail)

	ev := Event{
		Name:         name,
		Reason:       detail.Reason,
		PropertyName: detail.Name,
		Data:         detail.Data,
		Raw:          append(json.RawMessage(nil), line...),
	}
	select {
	case c.events <- ev:
	default:
		// Never block mpv's reader on a slow consumer. Losing a position
		// update is acceptable; losing liveness is not.
	}
}

func (c *Client) deliver(resp response) {
	c.mu.Lock()
	ch, ok := c.pending[resp.ID]
	delete(c.pending, resp.ID)
	c.mu.Unlock()
	if ok {
		ch <- resp
	}
}

func (c *Client) shutdown(err error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	c.closeErr = err
	pending := c.pending
	c.pending = nil
	c.mu.Unlock()

	c.conn.Close()
	for id, ch := range pending {
		ch <- response{Error: "connection closed", ID: id}
	}
	close(c.closeCh)
	close(c.events)
}

// Close terminates the connection. It does not stop the mpv process; use the
// "quit" command for that.
func (c *Client) Close() error {
	c.shutdown(ErrClosed)
	return nil
}

// Command sends an mpv command and waits for its reply. args is the mpv
// command array, e.g. Command(ctx, "loadfile", path, "replace").
func (c *Client) Command(ctx context.Context, args ...any) (json.RawMessage, error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, ErrClosed
	}
	c.nextID++
	id := c.nextID
	ch := make(chan response, 1)
	c.pending[id] = ch
	c.mu.Unlock()

	payload, err := json.Marshal(struct {
		Command   []any `json:"command"`
		RequestID int64 `json:"request_id"`
	}{Command: args, RequestID: id})
	if err != nil {
		c.cancel(id)
		return nil, fmt.Errorf("encode mpv command: %w", err)
	}
	payload = append(payload, '\n')

	c.writeMu.Lock()
	_, err = c.conn.Write(payload)
	c.writeMu.Unlock()
	if err != nil {
		c.cancel(id)
		return nil, fmt.Errorf("send mpv command: %w", err)
	}

	select {
	case <-ctx.Done():
		c.cancel(id)
		return nil, ctx.Err()
	case resp := <-ch:
		if resp.Error != "" && resp.Error != "success" {
			return resp.Data, fmt.Errorf("mpv command %v: %s", args, resp.Error)
		}
		return resp.Data, nil
	}
}

func (c *Client) cancel(id int64) {
	c.mu.Lock()
	delete(c.pending, id)
	c.mu.Unlock()
}

// SetProperty sets an mpv property.
func (c *Client) SetProperty(ctx context.Context, name string, value any) error {
	_, err := c.Command(ctx, "set_property", name, value)
	return err
}

// GetProperty reads a raw mpv property value.
func (c *Client) GetProperty(ctx context.Context, name string) (json.RawMessage, error) {
	return c.Command(ctx, "get_property", name)
}

// GetFloat reads a numeric property, returning ok=false when mpv reports the
// property as unavailable (which is normal, e.g. duration of a still image).
func (c *Client) GetFloat(ctx context.Context, name string) (value float64, ok bool, err error) {
	data, err := c.GetProperty(ctx, name)
	if err != nil {
		return 0, false, err
	}
	if len(data) == 0 || string(data) == "null" {
		return 0, false, nil
	}
	if err := json.Unmarshal(data, &value); err != nil {
		return 0, false, fmt.Errorf("mpv property %s: %w", name, err)
	}
	return value, true, nil
}

// GetBool reads a boolean property.
func (c *Client) GetBool(ctx context.Context, name string) (value bool, ok bool, err error) {
	data, err := c.GetProperty(ctx, name)
	if err != nil {
		return false, false, err
	}
	if len(data) == 0 || string(data) == "null" {
		return false, false, nil
	}
	if err := json.Unmarshal(data, &value); err != nil {
		return false, false, fmt.Errorf("mpv property %s: %w", name, err)
	}
	return value, true, nil
}
