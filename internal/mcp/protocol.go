// Package mcp is a Model Context Protocol client: one JSON-RPC stream, the
// initialize handshake, tools/list, tools/call, and the transports that carry
// it (stdio subprocess, streamable HTTP, and the legacy SSE transport).
//
// It owns the client half of the wire only. FakeAgents uses it to reach the
// MCP servers an ACP client sends on session/new, so the simulated agent can
// list their tools and call them for real.
package mcp

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// ProtocolVersion is the MCP revision requested when Options.ProtocolVersion
// is empty. Servers may answer with an older revision; the negotiated one is
// what Protocol reports.
const ProtocolVersion = "2025-06-18"

const (
	// maxMessage caps one framed message.
	maxMessage = 16 << 20
	// maxPages bounds tools/list pagination against a cursor loop.
	maxPages = 32
	// maxTools is a hard safety cap on one catalog.
	maxTools = 1024
)

// Annotations carries the behavioural hints a server attaches to a tool. They
// are advisory: FakeAgents maps readOnlyHint onto the permission policy and
// ignores the rest.
type Annotations struct {
	Title           string `json:"title,omitempty"`
	ReadOnlyHint    *bool  `json:"readOnlyHint,omitempty"`
	DestructiveHint *bool  `json:"destructiveHint,omitempty"`
	IdempotentHint  *bool  `json:"idempotentHint,omitempty"`
	OpenWorldHint   *bool  `json:"openWorldHint,omitempty"`
}

// Tool is one entry of tools/list.
type Tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"inputSchema,omitempty"`
	Annotations *Annotations    `json:"annotations,omitempty"`
}

// Content is one block of a tools/call result. Type selects which fields
// carry the payload: text, image/audio (data+mimeType), embedded resource, or
// resource_link (uri+name).
type Content struct {
	Type     string          `json:"type"`
	Text     string          `json:"text,omitempty"`
	Data     string          `json:"data,omitempty"`
	MimeType string          `json:"mimeType,omitempty"`
	Name     string          `json:"name,omitempty"`
	URI      string          `json:"uri,omitempty"`
	Resource json.RawMessage `json:"resource,omitempty"`
}

// CallResult is a tools/call result. IsError marks a failure the caller should
// read, as opposed to a protocol error.
type CallResult struct {
	Content           []Content       `json:"content"`
	StructuredContent json.RawMessage `json:"structuredContent,omitempty"`
	IsError           bool            `json:"isError,omitempty"`
}

// message is one JSON-RPC frame. A nil ID marks a notification; an ID with a
// method is a request; an ID without one is a response.
type message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *wireError      `json:"error,omitempty"`
}

func (m *message) isRequest() bool { return len(m.ID) > 0 && m.Method != "" }
func (m *message) isResponse() bool {
	return len(m.ID) > 0 && m.Method == "" && (len(m.Result) > 0 || m.Error != nil)
}
func (m *message) isNotification() bool { return len(m.ID) == 0 && m.Method != "" }

// wireError is the JSON-RPC error object as MCP servers send it.
type wireError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *wireError) Error() string { return fmt.Sprintf("mcp error %d: %s", e.Code, e.Message) }

// encodeMessage renders one NDJSON frame.
func encodeMessage(v any) ([]byte, error) {
	body, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return append(body, '\n'), nil
}

// readMessage returns the body of the next message and tolerates both stdio
// framings: newline-delimited JSON, and the Content-Length header block some
// servers and agents still emit. Blank lines between messages are skipped.
func readMessage(r *bufio.Reader) ([]byte, error) {
	var line string
	for {
		raw, err := r.ReadString('\n')
		line = strings.TrimRight(raw, "\r\n")
		if strings.TrimSpace(line) != "" {
			// A final frame without a trailing newline is still a frame.
			break
		}
		if err != nil {
			return nil, err
		}
	}
	if strings.HasPrefix(line, "{") || strings.HasPrefix(line, "[") {
		if len(line) > maxMessage {
			return nil, errors.New("mcp: message exceeds the size limit")
		}
		return []byte(line), nil
	}
	length := -1
	for strings.TrimSpace(line) != "" {
		if key, value, ok := strings.Cut(line, ":"); ok && strings.EqualFold(strings.TrimSpace(key), "content-length") {
			n, err := strconv.Atoi(strings.TrimSpace(value))
			if err != nil || n < 0 || n > maxMessage {
				return nil, fmt.Errorf("mcp: bad Content-Length %q", value)
			}
			length = n
		}
		raw, err := r.ReadString('\n')
		if err != nil {
			return nil, err
		}
		line = strings.TrimRight(raw, "\r\n")
	}
	if length < 0 {
		return nil, errors.New("mcp: missing Content-Length")
	}
	body := make([]byte, length)
	if _, err := io.ReadFull(r, body); err != nil {
		return nil, err
	}
	return body, nil
}
