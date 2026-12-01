package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

// ErrClosed reports use of a closed client.
var ErrClosed = errors.New("mcp: connection closed")

// Options configures one client connection.
type Options struct {
	// Name and Version identify the client in the initialize handshake.
	Name    string
	Version string
	// ProtocolVersion is the revision requested in initialize; empty asks for
	// ProtocolVersion.
	ProtocolVersion string
	// Roots are the absolute paths answered to roots/list.
	Roots []string
	// CallTimeout bounds one tools/call when the caller's context has no
	// deadline. Non-positive means 60s.
	CallTimeout time.Duration
	// Logger receives protocol diagnostics; nil discards them.
	Logger *slog.Logger
}

// versionSetter is implemented by transports that mirror the negotiated
// revision onto their requests (the HTTP transports send MCP-Protocol-Version).
type versionSetter interface {
	setProtocolVersion(version string)
}

// response is one pending call's outcome: a frame, or the error that ended the
// connection before it arrived.
type response struct {
	msg *message
	err error
}

// Client speaks MCP over one transport stream. A single reader goroutine
// demultiplexes frames: responses resolve pending calls, server requests are
// answered, notifications update client state.
type Client struct {
	transport io.ReadWriteCloser
	opts      Options
	logger    *slog.Logger

	wmu sync.Mutex

	mu            sync.Mutex
	nextID        int64
	pending       map[string]chan response
	protocol      string
	serverName    string
	serverVersion string
	closed        bool

	changed chan struct{}

	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}

	closeOnce sync.Once
}

// New starts a client on an open transport. Initialization is a separate call
// so the caller can bound the handshake with its own deadline.
func New(transport io.ReadWriteCloser, opts Options) *Client {
	if opts.Name == "" {
		opts.Name = "fakeagents"
	}
	if opts.Version == "" {
		opts.Version = "dev"
	}
	if opts.ProtocolVersion == "" {
		opts.ProtocolVersion = ProtocolVersion
	}
	if opts.CallTimeout <= 0 {
		opts.CallTimeout = 60 * time.Second
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	ctx, cancel := context.WithCancel(context.Background())
	c := &Client{
		transport: transport,
		opts:      opts,
		logger:    logger,
		pending:   make(map[string]chan response),
		changed:   make(chan struct{}, 1),
		ctx:       ctx,
		cancel:    cancel,
		done:      make(chan struct{}),
	}
	go c.read()
	return c
}

// read owns the transport reader until the stream ends or the client closes.
func (c *Client) read() {
	defer close(c.done)
	reader := bufio.NewReaderSize(c.transport, 64<<10)
	for {
		body, err := readMessage(reader)
		if err != nil {
			if !errors.Is(err, io.EOF) && c.ctx.Err() == nil {
				c.logger.Debug("mcp: read", "error", err)
			}
			c.fail(fmt.Errorf("mcp: connection closed: %w", err))
			return
		}
		c.dispatch(body)
	}
}

// dispatch routes one inbound frame. A server may batch frames in an array;
// each element is handled like a standalone message.
func (c *Client) dispatch(body []byte) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return
	}
	if trimmed[0] == '[' {
		var batch []json.RawMessage
		if err := json.Unmarshal(trimmed, &batch); err != nil {
			c.logger.Warn("mcp: ignoring malformed batch", "error", err)
			return
		}
		for _, item := range batch {
			c.dispatch(item)
		}
		return
	}
	var msg message
	if err := json.Unmarshal(trimmed, &msg); err != nil {
		c.logger.Warn("mcp: ignoring malformed message", "error", err)
		return
	}
	switch {
	case msg.isRequest():
		go c.answer(&msg)
	case msg.isNotification():
		c.notification(&msg)
	case msg.isResponse():
		c.resolve(&msg)
	default:
		c.logger.Debug("mcp: ignoring an empty frame")
	}
}

// answer replies to a server-initiated request. Roots are the only capability
// this client announces; sampling and elicitation are refused explicitly so a
// server does not wait for a reply that never comes.
func (c *Client) answer(msg *message) {
	switch msg.Method {
	case "ping":
		c.reply(msg.ID, map[string]any{})
	case "roots/list":
		roots := make([]map[string]any, 0, len(c.opts.Roots))
		for _, path := range c.opts.Roots {
			if path == "" {
				continue
			}
			roots = append(roots, map[string]any{
				"uri":  fileURI(path),
				"name": filepath.Base(path),
			})
		}
		c.reply(msg.ID, map[string]any{"roots": roots})
	default:
		c.logger.Debug("mcp: refusing a server request", "method", msg.Method)
		c.write(message{
			JSONRPC: "2.0",
			ID:      msg.ID,
			Error:   &wireError{Code: -32601, Message: "method not supported: " + msg.Method},
		})
	}
}

// reply answers a server request with a result object.
func (c *Client) reply(id json.RawMessage, result any) {
	body, err := json.Marshal(result)
	if err != nil {
		c.logger.Warn("mcp: encode reply", "error", err)
		return
	}
	c.write(message{JSONRPC: "2.0", ID: id, Result: body})
}

// fileURI renders an absolute path as a file URI, keeping the platform
// separators out of the URI.
func fileURI(path string) string {
	return (&url.URL{Scheme: "file", Path: filepath.ToSlash(path)}).String()
}

// notification applies a server notification.
func (c *Client) notification(msg *message) {
	switch msg.Method {
	case "notifications/tools/list_changed":
		select {
		case c.changed <- struct{}{}:
		default:
		}
	default:
		c.logger.Debug("mcp: ignoring notification", "method", msg.Method)
	}
}

// resolve delivers an inbound response to the call waiting for it.
func (c *Client) resolve(msg *message) {
	key := string(msg.ID)
	c.mu.Lock()
	ch, ok := c.pending[key]
	c.mu.Unlock()
	if !ok {
		c.logger.Debug("mcp: response for an unknown id", "id", key)
		return
	}
	select {
	case ch <- response{msg: msg}:
	default:
	}
}

// request sends one call and waits for its response frame.
func (c *Client) request(ctx context.Context, method string, params any, out any) error {
	id := strconv.FormatInt(c.nextIDLocked(), 10)
	ch := make(chan response, 1)
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return ErrClosed
	}
	c.pending[id] = ch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}()

	raw, err := json.Marshal(params)
	if err != nil {
		return fmt.Errorf("mcp: encode %s params: %w", method, err)
	}
	if err := c.write(message{JSONRPC: "2.0", ID: json.RawMessage(id), Method: method, Params: raw}); err != nil {
		return err
	}

	select {
	case res := <-ch:
		if res.err != nil {
			return res.err
		}
		if res.msg.Error != nil {
			return res.msg.Error
		}
		if out != nil && len(res.msg.Result) > 0 {
			if err := json.Unmarshal(res.msg.Result, out); err != nil {
				return fmt.Errorf("mcp: decode %s result: %w", method, err)
			}
		}
		return nil
	case <-ctx.Done():
		c.cancelRequest(id, context.Cause(ctx))
		return ctx.Err()
	case <-c.ctx.Done():
		return ErrClosed
	}
}

func (c *Client) nextIDLocked() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.nextID++
	return c.nextID
}

// cancelRequest tells the server the call was abandoned, per the protocol's
// cancellation notification.
func (c *Client) cancelRequest(id string, cause error) {
	reason := "cancelled"
	if cause != nil {
		reason = cause.Error()
	}
	params, err := json.Marshal(map[string]any{
		"requestId": json.RawMessage(id),
		"reason":    reason,
	})
	if err != nil {
		return
	}
	_ = c.write(message{JSONRPC: "2.0", Method: "notifications/cancelled", Params: params})
}

// write sends one frame. Serialising here keeps a message whole on the wire
// even when several goroutines call tools at once.
func (c *Client) write(msg message) error {
	msg.JSONRPC = "2.0"
	body, err := encodeMessage(msg)
	if err != nil {
		return fmt.Errorf("mcp: encode frame: %w", err)
	}
	select {
	case <-c.ctx.Done():
		return ErrClosed
	default:
	}
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if _, err := c.transport.Write(body); err != nil {
		return fmt.Errorf("mcp: write: %w", err)
	}
	return nil
}

// fail ends the client with err: later calls refuse and waiting calls return.
func (c *Client) fail(err error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	pending := c.pending
	c.pending = make(map[string]chan response)
	c.mu.Unlock()
	for _, ch := range pending {
		select {
		case ch <- response{err: err}:
		default:
		}
	}
}

// Initialize performs the handshake and announces the client to the server.
func (c *Client) Initialize(ctx context.Context) error {
	params := map[string]any{
		"protocolVersion": c.opts.ProtocolVersion,
		"capabilities":    map[string]any{"roots": map[string]any{"listChanged": false}},
		"clientInfo":      map[string]any{"name": c.opts.Name, "version": c.opts.Version},
	}
	var result struct {
		ProtocolVersion string `json:"protocolVersion"`
		ServerInfo      struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		} `json:"serverInfo"`
	}
	if err := c.request(ctx, "initialize", params, &result); err != nil {
		return fmt.Errorf("mcp: initialize: %w", err)
	}
	negotiated := result.ProtocolVersion
	if negotiated == "" {
		negotiated = c.opts.ProtocolVersion
	}
	c.mu.Lock()
	c.protocol = negotiated
	c.serverName = result.ServerInfo.Name
	c.serverVersion = result.ServerInfo.Version
	c.mu.Unlock()
	if transport, ok := c.transport.(versionSetter); ok {
		transport.setProtocolVersion(negotiated)
	}
	c.logger.Debug("mcp: initialized", "server", result.ServerInfo.Name, "version", negotiated)
	if err := c.write(message{JSONRPC: "2.0", Method: "notifications/initialized"}); err != nil {
		return err
	}
	return nil
}

// ListTools reads the server's catalog, following pagination cursors.
func (c *Client) ListTools(ctx context.Context) ([]Tool, error) {
	var tools []Tool
	cursor := ""
	for range maxPages {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		var result struct {
			Tools      []Tool `json:"tools"`
			NextCursor string `json:"nextCursor"`
		}
		if err := c.request(ctx, "tools/list", params, &result); err != nil {
			return nil, fmt.Errorf("mcp: tools/list: %w", err)
		}
		tools = append(tools, result.Tools...)
		if len(tools) >= maxTools {
			return tools[:maxTools], nil
		}
		if result.NextCursor == "" || result.NextCursor == cursor {
			return tools, nil
		}
		cursor = result.NextCursor
	}
	return tools, nil
}

// CallTool invokes one tool. arguments is the JSON object as the caller built
// it; empty or null is sent as {} because servers expect an object.
func (c *Client) CallTool(ctx context.Context, name string, arguments json.RawMessage) (CallResult, error) {
	args := json.RawMessage(bytes.TrimSpace(arguments))
	if len(args) == 0 || bytes.Equal(args, []byte("null")) {
		args = json.RawMessage("{}")
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.opts.CallTimeout)
		defer cancel()
	}
	var result CallResult
	params := map[string]any{"name": name, "arguments": args}
	if err := c.request(ctx, "tools/call", params, &result); err != nil {
		return CallResult{}, fmt.Errorf("mcp: call %s: %w", name, err)
	}
	return result, nil
}

// ServerInfo reports the identity the server announced in initialize.
func (c *Client) ServerInfo() (string, string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.serverName, c.serverVersion
}

// Protocol reports the negotiated revision, empty before Initialize.
func (c *Client) Protocol() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.protocol
}

// ToolsChanged signals when the server reports a catalog change. The channel
// holds at most one pending signal.
func (c *Client) ToolsChanged() <-chan struct{} { return c.changed }

// Close ends the client and its transport. It is safe to call more than once.
func (c *Client) Close() error {
	c.closeOnce.Do(func() {
		c.cancel()
		c.fail(ErrClosed)
		if err := c.transport.Close(); err != nil {
			c.logger.Debug("mcp: close transport", "error", err)
		}
	})
	return nil
}
