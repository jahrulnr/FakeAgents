package mcp_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jahrulnr/fakeagents/internal/mcp"
	"github.com/jahrulnr/fakeagents/internal/mcp/mcptest"
)

func TestMain(m *testing.M) { os.Exit(mcptest.Main(m.Run)) }

// connect starts the scripted stdio server and returns an initialized client.
func connect(t *testing.T, mode string, roots []string) *mcp.Client {
	t.Helper()
	command, args, env := mcptest.Command(mode)
	transport, err := mcp.Spawn(command, args, env, t.TempDir())
	if err != nil {
		t.Fatalf("spawn: %v", err)
	}
	client := mcp.New(transport, mcp.Options{
		Name:        "test-client",
		Version:     "1",
		Roots:       roots,
		CallTimeout: 10 * time.Second,
	})
	t.Cleanup(func() { _ = client.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := client.Initialize(ctx); err != nil {
		t.Fatalf("initialize: %v", err)
	}
	if client.Protocol() == "" {
		t.Fatal("negotiated protocol version is empty")
	}
	if name, _ := client.ServerInfo(); name != "mcptest" {
		t.Fatalf("serverInfo.name = %q, want mcptest", name)
	}
	return client
}

func listTools(t *testing.T, client *mcp.Client) []mcp.Tool {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	tools, err := client.ListTools(ctx)
	if err != nil {
		t.Fatalf("list tools: %v", err)
	}
	return tools
}

func callTool(t *testing.T, client *mcp.Client, name, arguments string) mcp.CallResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	result, err := client.CallTool(ctx, name, json.RawMessage(arguments))
	if err != nil {
		t.Fatalf("call %s: %v", name, err)
	}
	return result
}

func toolNames(tools []mcp.Tool) []string {
	names := make([]string, 0, len(tools))
	for _, tool := range tools {
		names = append(names, tool.Name)
	}
	return names
}

func TestListToolsFollowsPagination(t *testing.T) {
	client := connect(t, "", nil)
	tools := listTools(t, client)
	want := []string{"echo", "search", "bump", "read_roots", "fail", "image"}
	if got := toolNames(tools); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("tools = %v, want %v", got, want)
	}
	var echo, search *mcp.Tool
	for i := range tools {
		switch tools[i].Name {
		case "echo":
			echo = &tools[i]
		case "search":
			search = &tools[i]
		}
	}
	if echo == nil || len(echo.InputSchema) == 0 {
		t.Fatalf("echo tool lost its input schema: %+v", echo)
	}
	if search == nil || search.Annotations == nil || search.Annotations.ReadOnlyHint == nil || !*search.Annotations.ReadOnlyHint {
		t.Fatalf("search lost its readOnlyHint: %+v", search)
	}
}

func TestCallToolContent(t *testing.T) {
	client := connect(t, "", nil)

	result := callTool(t, client, "echo", `{"text":"hi"}`)
	if result.IsError {
		t.Fatalf("echo failed: %+v", result)
	}
	if len(result.Content) != 1 || result.Content[0].Text != "echo: hi" {
		t.Fatalf("echo content = %+v", result.Content)
	}

	failed := callTool(t, client, "fail", "")
	if !failed.IsError || len(failed.Content) != 1 || failed.Content[0].Text != "boom" {
		t.Fatalf("fail result = %+v", failed)
	}

	image := callTool(t, client, "image", "")
	if len(image.Content) != 2 {
		t.Fatalf("image content = %+v", image.Content)
	}
	if image.Content[0].Type != "image" || image.Content[0].Data != "aGk=" || image.Content[0].MimeType != "image/png" {
		t.Fatalf("image block = %+v", image.Content[0])
	}
	if image.Content[1].Type != "text" || image.Content[1].Text != "shot" {
		t.Fatalf("caption block = %+v", image.Content[1])
	}
}

func TestRootsAreAnswered(t *testing.T) {
	client := connect(t, "", []string{filepath.Join(string(filepath.Separator), "tmp", "work")})
	result := callTool(t, client, "read_roots", "")
	if result.IsError {
		t.Fatalf("read_roots failed: %+v", result)
	}
	want := "file:///tmp/work"
	if len(result.Content) != 1 || result.Content[0].Text != want {
		t.Fatalf("roots result = %+v, want %s", result.Content, want)
	}
}

func TestToolsChangedSignal(t *testing.T) {
	client := connect(t, "", nil)
	callTool(t, client, "bump", "")

	select {
	case <-client.ToolsChanged():
	case <-time.After(10 * time.Second):
		t.Fatal("no tools/list_changed signal")
	}
	tools := listTools(t, client)
	if names := toolNames(tools); len(names) != 7 || names[len(names)-1] != "bumped" {
		t.Fatalf("tools after bump = %v", names)
	}
	callTool(t, client, "bumped", "")
}

func TestBrokenServerReportsStderr(t *testing.T) {
	command, args, env := mcptest.Command("broken")
	transport, err := mcp.Spawn(command, args, env, t.TempDir())
	if err != nil {
		t.Fatalf("spawn: %v", err)
	}
	client := mcp.New(transport, mcp.Options{})
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	err = client.Initialize(ctx)
	if err == nil {
		t.Fatal("initialize against a broken server succeeded")
	}
	if !strings.Contains(err.Error(), "refusing to start") {
		t.Fatalf("error lost the stderr tail: %v", err)
	}
}

func TestSpawnUnknownCommand(t *testing.T) {
	_, err := mcp.Spawn(filepath.Join(t.TempDir(), "does-not-exist"), nil, nil, "")
	if err == nil {
		t.Fatal("spawn of a missing command succeeded")
	}
}

func TestCloseFailsPendingCall(t *testing.T) {
	// A peer that answers initialize and then goes quiet keeps a call pending
	// until the client is closed.
	clientSide, peerSide := net.Pipe()
	go func() {
		reader := bufio.NewReader(peerSide)
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		var req struct {
			ID json.RawMessage `json:"id"`
		}
		if json.Unmarshal([]byte(line), &req) != nil {
			return
		}
		reply := fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":"2025-06-18","serverInfo":{"name":"quiet","version":"1"}}}`+"\n", req.ID)
		if _, err := peerSide.Write([]byte(reply)); err != nil {
			return
		}
		// Keep draining so a write never blocks on the unbuffered pipe; the
		// tools/call deliberately goes unanswered.
		for {
			if _, err := reader.ReadString('\n'); err != nil {
				return
			}
		}
	}()
	client := mcp.New(clientSide, mcp.Options{})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := client.Initialize(ctx); err != nil {
		t.Fatalf("initialize: %v", err)
	}

	done := make(chan error, 1)
	go func() {
		_, err := client.CallTool(ctx, "slow", nil)
		done <- err
	}()
	time.Sleep(50 * time.Millisecond)
	if err := client.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("pending call succeeded after close")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("pending call hung after close")
	}
	if err := client.Close(); err != nil {
		t.Fatalf("second close: %v", err)
	}
}

func TestCancelKeepsTheStreamUsable(t *testing.T) {
	client := connect(t, "", nil)
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := client.CallTool(cancelled, "echo", json.RawMessage(`{"text":"x"}`)); err == nil {
		t.Fatal("a cancelled call reported success")
	} else if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled call error = %v, want context.Canceled", err)
	}
	if result := callTool(t, client, "echo", `{"text":"again"}`); result.Content[0].Text != "echo: again" {
		t.Fatalf("stream unusable after cancellation: %+v", result)
	}
}

// TestContentLengthFraming proves the reader also accepts the older header
// framing that some servers still emit.
func TestContentLengthFraming(t *testing.T) {
	clientSide, peerSide := net.Pipe()
	var wg sync.WaitGroup
	wg.Go(func() {
		defer peerSide.Close()
		reader := bufio.NewReader(peerSide)
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				return
			}
			var req struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
			}
			if json.Unmarshal([]byte(line), &req) != nil || len(req.ID) == 0 {
				continue
			}
			var result string
			switch req.Method {
			case "initialize":
				result = `{"protocolVersion":"2025-06-18","serverInfo":{"name":"framed","version":"1"}}`
			case "tools/list":
				result = `{"tools":[{"name":"framed_tool","inputSchema":{"type":"object"}}]}`
			default:
				result = `{}`
			}
			body := fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":%s}`, req.ID, result)
			if _, err := fmt.Fprintf(peerSide, "Content-Length: %d\r\n\r\n%s", len(body), body); err != nil {
				return
			}
		}
	})
	client := mcp.New(clientSide, mcp.Options{})
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := client.Initialize(ctx); err != nil {
		t.Fatalf("initialize: %v", err)
	}
	tools, err := client.ListTools(ctx)
	if err != nil {
		t.Fatalf("list tools: %v", err)
	}
	if len(tools) != 1 || tools[0].Name != "framed_tool" {
		t.Fatalf("tools = %+v", tools)
	}
	client.Close()
	wg.Wait()
}

func TestMalformedFrameIsIgnored(t *testing.T) {
	clientSide, peerSide := net.Pipe()
	go func() {
		reader := bufio.NewReader(peerSide)
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		var req struct {
			ID json.RawMessage `json:"id"`
		}
		if json.Unmarshal([]byte(line), &req) != nil {
			return
		}
		_, _ = io.WriteString(peerSide, "{not json\n")
		reply := fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":"2025-06-18"}}`+"\n", req.ID)
		_, _ = io.WriteString(peerSide, reply)
		_, _ = reader.ReadString('\n')
	}()
	client := mcp.New(clientSide, mcp.Options{})
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := client.Initialize(ctx); err != nil {
		t.Fatalf("initialize after a malformed frame: %v", err)
	}
}
