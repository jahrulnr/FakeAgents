package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"
)

// Spawn starts an MCP server and returns its stdin/stdout as one stream.
// Closing the stream ends the process; stderr is kept as a short tail so a
// server that dies before answering still produces a useful error.
func Spawn(command string, args []string, env map[string]string, dir string) (io.ReadWriteCloser, error) {
	cmd := exec.Command(command, args...)
	cmd.Env = mergeEnv(env)
	if dir != "" {
		cmd.Dir = dir
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("mcp: stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("mcp: stdout pipe: %w", err)
	}
	tail := &tailBuffer{max: 4096}
	cmd.Stderr = tail
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("mcp: start %s: %w", command, err)
	}
	return &process{cmd: cmd, in: stdin, out: stdout, tail: tail, waited: make(chan struct{})}, nil
}

// mergeEnv layers overrides over the current environment without leaving a
// duplicate key for the child process.
func mergeEnv(overrides map[string]string) []string {
	if len(overrides) == 0 {
		return os.Environ()
	}
	merged := make(map[string]string, len(overrides))
	for _, entry := range os.Environ() {
		if key, value, ok := strings.Cut(entry, "="); ok {
			merged[key] = value
		}
	}
	maps.Copy(merged, overrides)
	keys := make([]string, 0, len(merged))
	for key := range merged {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	env := make([]string, 0, len(keys))
	for _, key := range keys {
		env = append(env, key+"="+merged[key])
	}
	return env
}

// process is a spawned MCP server's stream.
type process struct {
	cmd  *exec.Cmd
	in   io.WriteCloser
	out  io.ReadCloser
	tail *tailBuffer
	once sync.Once

	waitOnce sync.Once
	waited   chan struct{}
}

func (p *process) Read(b []byte) (int, error) {
	n, err := p.out.Read(b)
	if errors.Is(err, io.EOF) {
		// Give the process a moment to be reaped so the stderr tail is
		// complete, without hanging the reader on a server that closed stdout
		// but kept running.
		go p.wait()
		select {
		case <-p.waited:
		case <-time.After(time.Second):
		}
		if tail := strings.TrimSpace(p.tail.String()); tail != "" {
			return n, fmt.Errorf("the server exited: %s", tail)
		}
	}
	return n, err
}

func (p *process) Write(b []byte) (int, error) { return p.in.Write(b) }

// wait reaps the process exactly once, whoever gets there first.
func (p *process) wait() {
	p.waitOnce.Do(func() {
		_ = p.cmd.Wait()
		if p.waited != nil {
			close(p.waited)
		}
	})
}

func (p *process) Close() error {
	p.once.Do(func() {
		_ = p.in.Close()
		done := make(chan struct{})
		go func() {
			p.wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			_ = p.cmd.Process.Kill()
			<-done
		}
	})
	return nil
}

// tailBuffer keeps the last max bytes written to it.
type tailBuffer struct {
	mu  sync.Mutex
	buf []byte
	max int
}

func (t *tailBuffer) Write(b []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, b...)
	if len(t.buf) > t.max {
		t.buf = t.buf[len(t.buf)-t.max:]
	}
	return len(b), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.buf)
}

// Dial connects to a remote MCP server. Streamable HTTP is the default
// transport; sse selects the older HTTP+SSE transport, which announces where
// messages are posted through its first event.
func Dial(ctx context.Context, rawURL string, headers map[string]string, sse bool) (io.ReadWriteCloser, error) {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("mcp: parse %q: %w", rawURL, err)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return nil, fmt.Errorf("mcp: unsupported URL scheme %q", parsed.Scheme)
	}
	pr, pw := io.Pipe()
	streamCtx, cancel := context.WithCancel(context.Background())
	r := &remote{
		url:     rawURL,
		headers: headers,
		http:    &http.Client{},
		version: ProtocolVersion,
		pr:      pr,
		pw:      pw,
		ctx:     streamCtx,
		cancel:  cancel,
	}
	if !sse {
		return r, nil
	}
	r.legacy = true
	if err := r.openEventStream(ctx); err != nil {
		cancel()
		return nil, err
	}
	return r, nil
}

// remote carries MCP over HTTP. Reads come from a pipe the transport fills;
// each written line is one POST (or one POST to the announced endpoint on the
// legacy transport).
type remote struct {
	url     string
	headers map[string]string
	http    *http.Client
	legacy  bool

	pr *io.PipeReader
	pw *io.PipeWriter

	wmu     sync.Mutex
	pending []byte

	mu       sync.Mutex
	session  string
	version  string
	endpoint string
	ready    chan struct{}
	ctx      context.Context
	cancel   context.CancelFunc
	deleted  bool
}

func (r *remote) Read(b []byte) (int, error) { return r.pr.Read(b) }

func (r *remote) setProtocolVersion(version string) {
	if version == "" {
		return
	}
	r.mu.Lock()
	r.version = version
	r.mu.Unlock()
}

func (r *remote) Close() error {
	r.cancel()
	if r.legacy {
		_ = r.pw.Close()
		return nil
	}
	r.mu.Lock()
	session := r.session
	alreadyClosed := r.deleted
	r.deleted = true
	r.mu.Unlock()
	if session != "" && !alreadyClosed {
		// The streamable transport ends a session with DELETE; best effort,
		// because the server may not implement it.
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		req, err := http.NewRequestWithContext(ctx, http.MethodDelete, r.url, nil)
		if err == nil {
			r.applyHeaders(req, session)
			if res, err := r.http.Do(req); err == nil {
				_ = res.Body.Close()
			}
		}
		cancel()
	}
	_ = r.pw.Close()
	return nil
}

// Write splits the stream into complete lines and posts each one.
func (r *remote) Write(b []byte) (int, error) {
	r.wmu.Lock()
	r.pending = append(r.pending, b...)
	var lines [][]byte
	for {
		i := bytes.IndexByte(r.pending, '\n')
		if i < 0 {
			break
		}
		if line := bytes.TrimSpace(r.pending[:i]); len(line) > 0 {
			lines = append(lines, append([]byte(nil), line...))
		}
		r.pending = r.pending[i+1:]
	}
	r.wmu.Unlock()
	for _, line := range lines {
		go r.post(line)
	}
	return len(b), nil
}

// emit hands one server message to the reader.
func (r *remote) emit(body []byte) {
	r.wmu.Lock()
	defer r.wmu.Unlock()
	if _, err := r.pw.Write(append(bytes.TrimSpace(body), '\n')); err != nil {
		return
	}
}

// fail answers a request that could not be delivered, so its caller does not
// wait for the call timeout.
func (r *remote) fail(line []byte, err error) {
	var m struct {
		ID *json.RawMessage `json:"id"`
	}
	if json.Unmarshal(line, &m) != nil || m.ID == nil {
		return
	}
	out, marshalErr := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      m.ID,
		"error":   map[string]any{"code": -32000, "message": err.Error()},
	})
	if marshalErr != nil {
		return
	}
	r.emit(out)
}

func (r *remote) applyHeaders(req *http.Request, session string) {
	req.Header.Set("MCP-Protocol-Version", r.protocolVersion())
	for key, value := range r.headers {
		req.Header.Set(key, value)
	}
	if session != "" {
		req.Header.Set("Mcp-Session-Id", session)
	}
}

func (r *remote) protocolVersion() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.version == "" {
		return ProtocolVersion
	}
	return r.version
}

// post delivers one message. A reply body may be plain JSON or an SSE stream;
// a request that only carries a notification is acknowledged with 202.
func (r *remote) post(line []byte) {
	if r.legacy {
		select {
		case <-r.ready:
		case <-r.ctx.Done():
			return
		}
	}
	r.mu.Lock()
	target, session := r.url, r.session
	if r.legacy {
		target = r.endpoint
	}
	r.mu.Unlock()

	ctx, cancel := context.WithTimeout(r.ctx, 10*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(line))
	if err != nil {
		r.fail(line, err)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	r.applyHeaders(req, session)

	res, err := r.http.Do(req)
	if err != nil {
		r.fail(line, err)
		return
	}
	defer res.Body.Close()
	if id := res.Header.Get("Mcp-Session-Id"); id != "" {
		r.mu.Lock()
		r.session = id
		r.mu.Unlock()
	}
	if res.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(res.Body, 2048))
		r.fail(line, fmt.Errorf("MCP server answered %s: %s", res.Status, strings.TrimSpace(string(body))))
		return
	}
	if res.StatusCode == http.StatusAccepted {
		return
	}
	if strings.HasPrefix(res.Header.Get("Content-Type"), "text/event-stream") {
		readEvents(res.Body, func(event, data string) {
			if event == "" || event == "message" {
				r.emit([]byte(data))
			}
		})
		return
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, maxMessage))
	if err != nil {
		r.fail(line, err)
		return
	}
	body = bytes.TrimSpace(body)
	if len(body) == 0 {
		return
	}
	if body[0] == '[' {
		var batch []json.RawMessage
		if json.Unmarshal(body, &batch) == nil {
			for _, item := range batch {
				r.emit(item)
			}
			return
		}
	}
	r.emit(body)
}

// openEventStream connects the legacy HTTP+SSE transport and waits for the
// endpoint event that says where messages are posted.
func (r *remote) openEventStream(ctx context.Context) error {
	r.ready = make(chan struct{})
	reqCtx, cancel := context.WithCancel(r.ctx)
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, r.url, nil)
	if err != nil {
		cancel()
		return err
	}
	req.Header.Set("Accept", "text/event-stream")
	for key, value := range r.headers {
		req.Header.Set(key, value)
	}
	res, err := r.http.Do(req)
	if err != nil {
		cancel()
		return fmt.Errorf("mcp: open the event stream: %w", err)
	}
	if res.StatusCode >= 300 {
		_ = res.Body.Close()
		cancel()
		return fmt.Errorf("mcp: MCP server answered %s", res.Status)
	}
	got := make(chan error, 1)
	once := sync.Once{}
	report := func(err error) {
		once.Do(func() { got <- err })
	}
	readyOnce := sync.Once{}
	go func() {
		defer cancel()
		defer res.Body.Close()
		defer r.pw.CloseWithError(errors.New("mcp: the event stream ended"))
		readEvents(res.Body, func(event, data string) {
			switch event {
			case "endpoint":
				base, _ := url.Parse(r.url)
				ref, parseErr := url.Parse(strings.TrimSpace(data))
				if parseErr != nil {
					report(fmt.Errorf("mcp: bad endpoint event: %w", parseErr))
					return
				}
				r.mu.Lock()
				r.endpoint = base.ResolveReference(ref).String()
				r.mu.Unlock()
				readyOnce.Do(func() { close(r.ready) })
				report(nil)
			case "", "message":
				r.emit([]byte(data))
			}
		})
		report(errors.New("mcp: the event stream ended before naming an endpoint"))
	}()
	select {
	case err := <-got:
		return err
	case <-ctx.Done():
		cancel()
		return ctx.Err()
	case <-time.After(30 * time.Second):
		cancel()
		return errors.New("mcp: the MCP server sent no endpoint")
	}
}

// readEvents parses a text/event-stream, calling fn for each complete event.
func readEvents(body io.Reader, fn func(event, data string)) {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 64<<10), maxMessage)
	var event string
	var data []string
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case line == "":
			if len(data) > 0 {
				fn(event, strings.Join(data, "\n"))
			}
			event, data = "", nil
		case strings.HasPrefix(line, ":"):
			// Comment/heartbeat.
		case strings.HasPrefix(line, "event:"):
			event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			data = append(data, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		}
	}
	if len(data) > 0 {
		fn(event, strings.Join(data, "\n"))
	}
}
