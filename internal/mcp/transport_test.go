package mcp_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jahrulnr/fakeagents/internal/mcp"
	"github.com/jahrulnr/fakeagents/internal/mcp/mcptest"
)

// dial connects to a remote transport and returns an initialized client.
func dial(t *testing.T, url string, sse bool) *mcp.Client {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	transport, err := mcp.Dial(ctx, url, nil, sse)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	client := mcp.New(transport, mcp.Options{
		Name:        "test-client",
		Version:     "1",
		CallTimeout: 10 * time.Second,
	})
	t.Cleanup(func() { _ = client.Close() })
	if err := client.Initialize(ctx); err != nil {
		t.Fatalf("initialize: %v", err)
	}
	return client
}

// jsonOnly forces the handler down the plain JSON response path.
func jsonOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("Accept", "application/json")
		next.ServeHTTP(w, r)
	})
}

func TestStreamableHTTPJSONResponses(t *testing.T) {
	handler, stats := mcptest.Handler()
	server := httptest.NewServer(jsonOnly(handler))
	t.Cleanup(server.Close)

	client := dial(t, server.URL, false)
	tools := listTools(t, client)
	if len(tools) != 6 {
		t.Fatalf("tools = %v", toolNames(tools))
	}
	result := callTool(t, client, "search", `{"query":"go"}`)
	if len(result.Content) != 1 || result.Content[0].Text != "found: go" {
		t.Fatalf("search result = %+v", result.Content)
	}
	if stats.Sessions() != 1 {
		t.Fatalf("sessions = %d, want 1", stats.Sessions())
	}
	if stats.Missing() != 0 {
		t.Fatalf("%d requests arrived without the session id", stats.Missing())
	}
}

func TestStreamableHTTPEventStreamResponses(t *testing.T) {
	handler, _ := mcptest.Handler()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	// The client advertises both response types, so this exercises the SSE
	// reply path a real server may choose.
	client := dial(t, server.URL, false)
	result := callTool(t, client, "echo", `{"text":"stream"}`)
	if len(result.Content) != 1 || result.Content[0].Text != "echo: stream" {
		t.Fatalf("echo result = %+v", result.Content)
	}
}

func TestStreamableHTTPCloseDeletesSession(t *testing.T) {
	handler, stats := mcptest.Handler()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	client := dial(t, server.URL, false)
	callTool(t, client, "echo", `{"text":"bye"}`)
	if err := client.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if stats.Deletes() != 1 {
		t.Fatalf("DELETE on close = %d, want 1", stats.Deletes())
	}
}

func TestLegacySSETransport(t *testing.T) {
	handler, stats := mcptest.SSEHandler()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	client := dial(t, server.URL+"/sse", true)
	tools := listTools(t, client)
	if len(tools) != 6 {
		t.Fatalf("tools = %v", toolNames(tools))
	}
	result := callTool(t, client, "echo", `{"text":"sse"}`)
	if len(result.Content) != 1 || result.Content[0].Text != "echo: sse" {
		t.Fatalf("echo result = %+v", result.Content)
	}
	if stats.Sessions() != 1 {
		t.Fatalf("sessions = %d, want 1", stats.Sessions())
	}
}

func TestDialRejectsUnsupportedScheme(t *testing.T) {
	if _, err := mcp.Dial(context.Background(), "ftp://example.com/mcp", nil, false); err == nil {
		t.Fatal("dial accepted a non-HTTP URL")
	}
}

func TestDialReportsMissingEndpoint(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		// Close immediately without an endpoint event.
	}))
	defer server.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := mcp.Dial(ctx, server.URL, nil, true); err == nil {
		t.Fatal("dial accepted a stream without an endpoint event")
	}
}
