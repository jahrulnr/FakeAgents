// Package mcptest supplies a scripted MCP server for tests. The same script
// runs three ways: as a stdio server started through the test binary itself,
// as a streamable-HTTP handler, and as a legacy HTTP+SSE handler.
//
// The catalog is fixed so tests can assert exact shapes: echo, search (read
// only), bump (adds a tool and announces the change), read_roots (calls back
// into the client), fail (isError), and image (non-text content). tools/list
// paginates across two pages.
package mcptest

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// EnvHelper marks the process as the scripted server instead of a test run.
const EnvHelper = "FAKEAGENTS_MCP_HELPER"

// EnvStopFile names a file the helper writes when it shuts down, so a test can
// prove that a connection really ended the server process.
const EnvStopFile = "FAKEAGENTS_MCP_STOP_FILE"

// Main is a TestMain body. When the process was started as the helper it
// serves stdio and returns 0; otherwise it runs the tests.
func Main(run func() int) int {
	mode := os.Getenv(EnvHelper)
	if mode == "" {
		return run()
	}
	if mode == "broken" {
		fmt.Fprintln(os.Stderr, "mcptest: refusing to start")
		return 1
	}
	if err := serveStdio(os.Stdin, os.Stdout); err != nil && !errors.Is(err, io.EOF) {
		fmt.Fprintln(os.Stderr, "mcptest:", err)
		return 1
	}
	if path := os.Getenv(EnvStopFile); path != "" {
		_ = os.WriteFile(path, []byte("stopped\n"), 0o600)
	}
	return 0
}

// Command returns the exec form of the scripted server: the current test
// binary re-executed in helper mode. stopFile, when set, is written by the
// helper as it shuts down.
func Command(mode string, extra ...string) (command string, args []string, env map[string]string) {
	if mode == "" {
		mode = "default"
	}
	env = map[string]string{EnvHelper: mode}
	if len(extra) > 0 && extra[0] != "" {
		env[EnvStopFile] = extra[0]
	}
	return os.Args[0], nil, env
}

// tool is one entry of the scripted catalog.
type tool struct {
	name     string
	desc     string
	schema   map[string]any
	readOnly bool
}

// server is the scripted MCP implementation. It is shared by the stdio server
// and the HTTP handlers so all three run the same script.
type server struct {
	mu     sync.Mutex
	bumped bool
}

func (s *server) catalog() []tool {
	tools := []tool{
		{
			name:   "echo",
			desc:   "Echo text back",
			schema: map[string]any{"type": "object", "properties": map[string]any{"text": map[string]any{"type": "string"}}, "required": []string{"text"}},
		},
		{
			name:     "search",
			desc:     "Search a corpus",
			schema:   map[string]any{"type": "object", "properties": map[string]any{"query": map[string]any{"type": "string"}}, "required": []string{"query"}},
			readOnly: true,
		},
		{
			name:   "bump",
			desc:   "Add the bumped tool and announce it",
			schema: map[string]any{"type": "object", "properties": map[string]any{}},
		},
		{
			name:     "read_roots",
			desc:     "Ask the client for its roots",
			schema:   map[string]any{"type": "object", "properties": map[string]any{}},
			readOnly: true,
		},
		{
			name:   "fail",
			desc:   "Always fails",
			schema: map[string]any{"type": "object", "properties": map[string]any{}},
		},
		{
			name:     "image",
			desc:     "Return an image and a caption",
			schema:   map[string]any{"type": "object", "properties": map[string]any{}},
			readOnly: true,
		},
	}
	s.mu.Lock()
	bumped := s.bumped
	s.mu.Unlock()
	if bumped {
		tools = append(tools, tool{
			name:     "bumped",
			desc:     "Only exists after bump",
			schema:   map[string]any{"type": "object", "properties": map[string]any{}},
			readOnly: true,
		})
	}
	return tools
}

// pageSize is how many tools the first tools/list page carries.
const pageSize = 3

// handle runs one request. The peer is used by tools that call back into the
// client; HTTP handlers pass a peer that cannot answer and those tools report
// it as an error result instead.
func (s *server) handle(ctx context.Context, peer peer, method string, params json.RawMessage, id json.RawMessage) (any, *rpcError) {
	switch method {
	case "initialize":
		var requested struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(params, &requested)
		version := requested.ProtocolVersion
		if version == "" {
			version = "2025-06-18"
		}
		return map[string]any{
			"protocolVersion": version,
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": true}, "logging": map[string]any{}},
			"serverInfo":      map[string]any{"name": "mcptest", "version": "1"},
		}, nil

	case "ping":
		return map[string]any{}, nil

	case "tools/list":
		var page struct {
			Cursor string `json:"cursor"`
		}
		_ = json.Unmarshal(params, &page)
		tools := s.catalog()
		start := 0
		end := len(tools)
		switch page.Cursor {
		case "":
			end = min(pageSize, len(tools))
		case "page2":
			start = pageSize
		default:
			return nil, &rpcError{Code: -32602, Message: "unknown cursor: " + page.Cursor}
		}
		if start > len(tools) {
			start = len(tools)
		}
		out := make([]map[string]any, 0, end-start)
		for _, item := range tools[start:end] {
			entry := map[string]any{
				"name":        item.name,
				"description": item.desc,
				"inputSchema": item.schema,
			}
			if item.readOnly {
				entry["annotations"] = map[string]any{"readOnlyHint": true}
			}
			out = append(out, entry)
		}
		result := map[string]any{"tools": out}
		if end < len(tools) {
			result["nextCursor"] = "page2"
		}
		return result, nil

	case "tools/call":
		var call struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(params, &call); err != nil {
			return nil, &rpcError{Code: -32602, Message: "invalid tools/call params: " + err.Error()}
		}
		return s.call(ctx, peer, call.Name, call.Arguments)

	case "notifications/initialized":
		if peer != nil {
			peer.notify("notifications/message", map[string]any{
				"level": "info", "logger": "mcptest", "data": "ready",
			})
		}
		return nil, nil
	}
	return nil, &rpcError{Code: -32601, Message: "method not found: " + method}
}

// call runs one scripted tool.
func (s *server) call(ctx context.Context, p peer, name string, args map[string]any) (any, *rpcError) {
	text := func(value string) any {
		return map[string]any{"content": []any{map[string]any{"type": "text", "text": value}}}
	}
	switch name {
	case "echo":
		return text("echo: " + stringField(args, "text")), nil
	case "search":
		return text("found: " + stringField(args, "query")), nil
	case "bump":
		s.mu.Lock()
		s.bumped = true
		s.mu.Unlock()
		p.notify("notifications/tools/list_changed", map[string]any{})
		return text("bumped"), nil
	case "bumped":
		return text("bumped is live"), nil
	case "read_roots":
		if p == nil {
			return text("roots are unavailable on this transport"), nil
		}
		var result struct {
			Roots []struct {
				URI string `json:"uri"`
			} `json:"roots"`
		}
		if err := p.request(ctx, "roots/list", map[string]any{}, &result); err != nil {
			return map[string]any{
				"isError": true,
				"content": []any{map[string]any{"type": "text", "text": "roots/list failed: " + err.Error()}},
			}, nil
		}
		if len(result.Roots) == 0 {
			return text("no roots"), nil
		}
		return text(result.Roots[0].URI), nil
	case "fail":
		return map[string]any{
			"isError": true,
			"content": []any{map[string]any{"type": "text", "text": "boom"}},
		}, nil
	case "image":
		return map[string]any{"content": []any{
			map[string]any{"type": "image", "data": "aGk=", "mimeType": "image/png"},
			map[string]any{"type": "text", "text": "shot"},
		}}, nil
	}
	return nil, &rpcError{Code: -32602, Message: "unknown tool: " + name}
}

func stringField(args map[string]any, key string) string {
	if value, ok := args[key].(string); ok {
		return value
	}
	return ""
}

// peer is the other side of a connection: the stdio connection answers these,
// the HTTP handlers cannot.
type peer interface {
	request(ctx context.Context, method string, params any, out any) error
	notify(method string, params any)
}

// rpcError is the JSON-RPC error object.
type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// message is one JSON-RPC frame.
type message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// serveStdio runs the scripted server until the input ends.
func serveStdio(in io.Reader, out io.Writer) error {
	conn := &stdioConn{
		out:     out,
		server:  &server{},
		pending: make(map[string]chan *message),
	}
	reader := bufio.NewReaderSize(in, 64<<10)
	for {
		line, err := reader.ReadString('\n')
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			conn.dispatch([]byte(trimmed))
		}
		if err != nil {
			conn.failPending(err)
			return err
		}
	}
}

// stdioConn is the standards-encoded server end of a stdio session.
type stdioConn struct {
	out     io.Writer
	wmu     sync.Mutex
	server  *server
	nextID  atomic.Int64
	pmu     sync.Mutex
	pending map[string]chan *message
}

func (c *stdioConn) write(msg message) {
	msg.JSONRPC = "2.0"
	body, err := json.Marshal(msg)
	if err != nil {
		return
	}
	c.wmu.Lock()
	defer c.wmu.Unlock()
	_, _ = c.out.Write(append(body, '\n'))
}

func (c *stdioConn) dispatch(body []byte) {
	var msg message
	if err := json.Unmarshal(body, &msg); err != nil {
		c.write(message{Error: &rpcError{Code: -32700, Message: "invalid JSON"}})
		return
	}
	switch {
	case len(msg.ID) > 0 && msg.Method != "":
		go func() {
			result, rpcErr := c.server.handle(context.Background(), c, msg.Method, msg.Params, msg.ID)
			c.respond(msg.ID, result, rpcErr)
		}()
	case len(msg.ID) > 0:
		c.resolve(&msg)
	case msg.Method != "":
		_, rpcErr := c.server.handle(context.Background(), c, msg.Method, msg.Params, nil)
		if rpcErr != nil && msg.Method != "notifications/initialized" {
			// Notifications never get a response; log-worthy but silent.
			return
		}
	}
}

func (c *stdioConn) respond(id json.RawMessage, result any, rpcErr *rpcError) {
	msg := message{ID: id, Error: rpcErr}
	if rpcErr == nil {
		body, err := json.Marshal(result)
		if err != nil {
			return
		}
		msg.Result = body
	}
	c.write(msg)
}

func (c *stdioConn) resolve(msg *message) {
	c.pmu.Lock()
	ch, ok := c.pending[string(msg.ID)]
	c.pmu.Unlock()
	if !ok {
		return
	}
	select {
	case ch <- msg:
	default:
	}
}

func (c *stdioConn) failPending(err error) {
	c.pmu.Lock()
	pending := c.pending
	c.pending = make(map[string]chan *message)
	c.pmu.Unlock()
	for _, ch := range pending {
		select {
		case ch <- &message{Error: &rpcError{Code: -32000, Message: err.Error()}}:
		default:
		}
	}
}

// request sends a request to the client and waits for its response.
func (c *stdioConn) request(ctx context.Context, method string, params any, out any) error {
	id := strconv.FormatInt(c.nextID.Add(1), 10)
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	ch := make(chan *message, 1)
	c.pmu.Lock()
	c.pending[id] = ch
	c.pmu.Unlock()
	defer func() {
		c.pmu.Lock()
		delete(c.pending, id)
		c.pmu.Unlock()
	}()
	c.write(message{ID: json.RawMessage(id), Method: method, Params: raw})
	select {
	case msg := <-ch:
		if msg.Error != nil {
			return errors.New(msg.Error.Message)
		}
		if out != nil {
			return json.Unmarshal(msg.Result, out)
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(5 * time.Second):
		return errors.New("the client did not answer " + method)
	}
}

func (c *stdioConn) notify(method string, params any) {
	raw, err := json.Marshal(params)
	if err != nil {
		return
	}
	c.write(message{Method: method, Params: raw})
}

// Stats records what an HTTP handler observed, so tests can prove client
// behaviour such as session ids and DELETE on close.
type Stats struct {
	mu       sync.Mutex
	sessions int
	deletes  int
	missing  int
}

// Sessions reports how many sessions the handler opened.
func (s *Stats) Sessions() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessions
}

// Deletes reports how many session DELETEs arrived.
func (s *Stats) Deletes() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.deletes
}

// Missing reports how many requests arrived without a session id.
func (s *Stats) Missing() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.missing
}

// Handler returns a streamable-HTTP MCP server for httptest.
func Handler() (http.Handler, *Stats) {
	stats := &Stats{}
	return &httpHandler{server: &server{}, stats: stats}, stats
}

type httpHandler struct {
	server  *server
	stats   *Stats
	mu      sync.Mutex
	session string
}

func (h *httpHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodDelete:
		h.stats.mu.Lock()
		h.stats.deletes++
		h.stats.mu.Unlock()
		w.WriteHeader(http.StatusOK)
		return
	case http.MethodPost:
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		http.Error(w, "bad body", http.StatusBadRequest)
		return
	}
	var msg message
	if err := json.Unmarshal(body, &msg); err != nil {
		http.Error(w, "bad JSON", http.StatusBadRequest)
		return
	}
	if msg.Method == "initialize" {
		h.mu.Lock()
		h.session = "mcptest-session-1"
		session := h.session
		h.mu.Unlock()
		h.stats.mu.Lock()
		h.stats.sessions++
		h.stats.mu.Unlock()
		w.Header().Set("Mcp-Session-Id", session)
	}
	if msg.Method != "initialize" {
		h.mu.Lock()
		session := h.session
		h.mu.Unlock()
		if session == "" || r.Header.Get("Mcp-Session-Id") != session {
			h.stats.mu.Lock()
			h.stats.missing++
			h.stats.mu.Unlock()
			http.Error(w, "missing session", http.StatusBadRequest)
			return
		}
	}
	result, rpcErr := h.server.handle(r.Context(), nil, msg.Method, msg.Params, msg.ID)
	if len(msg.ID) == 0 {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	out := message{ID: msg.ID, Error: rpcErr}
	if rpcErr == nil {
		encoded, err := json.Marshal(result)
		if err != nil {
			http.Error(w, "encode", http.StatusInternalServerError)
			return
		}
		out.Result = encoded
	}
	frame, err := json.Marshal(out)
	if err != nil {
		http.Error(w, "encode", http.StatusInternalServerError)
		return
	}
	if strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fmt.Fprintf(w, "event: message\ndata: %s\n\n", frame)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(frame)
}

// SSEHandler returns a legacy HTTP+SSE MCP server for httptest: the GET stream
// announces the POST endpoint, and responses arrive on the stream.
func SSEHandler() (http.Handler, *Stats) {
	stats := &Stats{}
	mux := http.NewServeMux()
	streams := &sseBroker{
		server:   &server{},
		sessions: make(map[string]chan []byte),
		stats:    stats,
	}
	mux.HandleFunc("/sse", streams.serveStream)
	mux.HandleFunc("/message", streams.serveMessage)
	return mux, stats
}

type sseBroker struct {
	server *server
	stats  *Stats

	mu       sync.Mutex
	next     int
	sessions map[string]chan []byte
}

func (b *sseBroker) serveStream(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	b.mu.Lock()
	b.next++
	id := "sse-" + strconv.Itoa(b.next)
	messages := make(chan []byte, 16)
	b.sessions[id] = messages
	b.mu.Unlock()
	b.stats.mu.Lock()
	b.stats.sessions++
	b.stats.mu.Unlock()
	defer func() {
		b.mu.Lock()
		delete(b.sessions, id)
		b.mu.Unlock()
	}()

	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	fmt.Fprintf(w, "event: endpoint\ndata: /message?sessionId=%s\n\n", id)
	flusher.Flush()
	for {
		select {
		case frame := <-messages:
			fmt.Fprintf(w, "event: message\ndata: %s\n\n", frame)
			flusher.Flush()
		case <-r.Context().Done():
			return
		}
	}
}

func (b *sseBroker) serveMessage(w http.ResponseWriter, r *http.Request) {
	session := r.URL.Query().Get("sessionId")
	b.mu.Lock()
	messages, ok := b.sessions[session]
	b.mu.Unlock()
	if !ok {
		http.Error(w, "unknown session", http.StatusBadRequest)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		http.Error(w, "bad body", http.StatusBadRequest)
		return
	}
	var msg message
	if err := json.Unmarshal(body, &msg); err != nil {
		http.Error(w, "bad JSON", http.StatusBadRequest)
		return
	}
	result, rpcErr := b.server.handle(r.Context(), nil, msg.Method, msg.Params, msg.ID)
	if len(msg.ID) == 0 {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	out := message{ID: msg.ID, Error: rpcErr}
	if rpcErr == nil {
		encoded, err := json.Marshal(result)
		if err != nil {
			http.Error(w, "encode", http.StatusInternalServerError)
			return
		}
		out.Result = encoded
	}
	frame, err := json.Marshal(out)
	if err != nil {
		http.Error(w, "encode", http.StatusInternalServerError)
		return
	}
	select {
	case messages <- frame:
	default:
	}
	w.WriteHeader(http.StatusAccepted)
}
