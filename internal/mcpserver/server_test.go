package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/jahrulnr/fakeagents"
	"github.com/jahrulnr/fakeagents/internal/httpapi"
)

func TestToolsListNames(t *testing.T) {
	session, _ := startSession(t)
	result, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(result.Tools))
	for _, tool := range result.Tools {
		got = append(got, tool.Name)
	}
	want := map[string]bool{"start": true, "stop": true, "list": true, "inspect": true, "reset": true, "validate": true}
	if len(got) != len(want) {
		t.Fatalf("tools = %v", got)
	}
	for _, name := range got {
		if !want[name] {
			t.Fatalf("unexpected tool %q in %v", name, got)
		}
		delete(want, name)
	}
	if len(want) != 0 {
		t.Fatalf("missing tools %v", want)
	}
}

func TestStartBillingInspectRequests(t *testing.T) {
	session, _ := startSession(t)
	started := callStart(t, session, startInput{})
	status, _ := postChat(t, started.OpenAIBaseURL, "charge me [[fakeagents:billing]]")
	if status != http.StatusTooManyRequests {
		t.Fatalf("status = %d", status)
	}
	body := callInspect(t, session, inspectInput{What: "requests"})
	if !strings.Contains(body, `"scenario":"billing"`) && !strings.Contains(body, `"scenario": "billing"`) {
		t.Fatalf("requests = %s", body)
	}
}

func TestStartForcedRefusal(t *testing.T) {
	session, _ := startSession(t)
	started := callStart(t, session, startInput{Scenario: "refusal"})
	status, body := postChat(t, started.OpenAIBaseURL, "hello")
	if status != http.StatusOK {
		t.Fatalf("status = %d body = %s", status, body)
	}
	if !strings.Contains(body, `"refusal"`) {
		t.Fatalf("body = %s", body)
	}
}

func TestStartIgnoresConfigPort(t *testing.T) {
	session, _ := startSession(t)
	path := writeConfig(t, "server:\n  host: 127.0.0.1\n  port: 11110\n")
	started := callStart(t, session, startInput{Config: path})
	_, port, err := net.SplitHostPort(strings.TrimPrefix(started.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	if port == "11110" {
		t.Fatalf("used config port: %s", started.URL)
	}
}

func TestStopSeveralAndByURL(t *testing.T) {
	session, _ := startSession(t)
	first := callStart(t, session, startInput{})
	second := callStart(t, session, startInput{})
	errText := callToolError(t, session, "stop", instanceInput{})
	if !strings.Contains(errText, "several instances are running; pass url") {
		t.Fatalf("stop error = %q", errText)
	}
	stopped := callStop(t, session, instanceInput{URL: first.URL})
	if stopped.Stopped != first.URL {
		t.Fatalf("stopped = %q", stopped.Stopped)
	}
	listed := callList(t, session)
	if len(listed.Instances) != 1 || listed.Instances[0].URL != second.URL {
		t.Fatalf("list = %+v", listed)
	}
	conn, err := net.DialTimeout("tcp", strings.TrimPrefix(first.URL, "http://"), 200*time.Millisecond)
	if err == nil {
		_ = conn.Close()
		t.Fatalf("stopped port still accepts connections: %s", first.URL)
	}
}

func TestStartErrorsLeaveListEmpty(t *testing.T) {
	session, _ := startSession(t)
	if errText := callToolError(t, session, "start", startInput{Config: "relative.yaml"}); !strings.Contains(errText, "config must be an absolute path") {
		t.Fatalf("relative config error = %q", errText)
	}
	if errText := callToolError(t, session, "start", startInput{Scenario: "does-not-exist"}); errText == "" {
		t.Fatal("unknown scenario succeeded")
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	_, port, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	portNum, err := strconv.Atoi(port)
	if err != nil {
		t.Fatal(err)
	}
	if errText := callToolError(t, session, "start", startInput{Port: portNum}); errText == "" {
		t.Fatal("port in use succeeded")
	}
	listed := callList(t, session)
	if len(listed.Instances) != 0 {
		t.Fatalf("list = %+v", listed)
	}
}

func TestInspectUnknownWhat(t *testing.T) {
	session, _ := startSession(t)
	_ = callStart(t, session, startInput{})
	errText := callToolError(t, session, "inspect", inspectInput{What: "nope"})
	for _, view := range inspectViews {
		if !strings.Contains(errText, view) {
			t.Fatalf("error %q missing %q", errText, view)
		}
	}
}

func TestInspectExternalServer(t *testing.T) {
	session, _ := startSession(t)
	cfg := fakeagents.DefaultConfig()
	disabled := false
	cfg.Defaults.Latency.Enabled = &disabled
	cfg.Logging.Output = "discard"
	fake, err := fakeagents.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fake.Close() })
	httpServer := httptest.NewServer(fake)
	t.Cleanup(httpServer.Close)

	body := callInspect(t, session, inspectInput{URL: httpServer.URL, What: "scenarios"})
	if !strings.Contains(body, `"name":"billing"`) && !strings.Contains(body, `"name": "billing"`) {
		t.Fatalf("scenarios = %s", body)
	}
}

func TestValidateConfig(t *testing.T) {
	session, _ := startSession(t)
	good, err := filepath.Abs(filepath.Join("..", "..", "configs", "fakeagents.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	result := callValidate(t, session, validateInput{Config: good})
	if len(result.Scenarios) == 0 {
		t.Fatal("expected scenario names")
	}
	broken := writeConfig(t, "scenarios: [\n")
	if errText := callToolError(t, session, "validate", validateInput{Config: broken}); errText == "" {
		t.Fatal("broken config succeeded")
	}
}

func TestCloseSessionStopsInstances(t *testing.T) {
	ctx := context.Background()
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	done := make(chan error, 1)
	go func() {
		done <- serve(ctx, serverTransport, httpapi.BuildInfo{Version: "test"})
	}()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "test"}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	started := callStart(t, session, startInput{})
	if err := session.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("server did not stop")
	}
	conn, err := net.DialTimeout("tcp", strings.TrimPrefix(started.URL, "http://"), 200*time.Millisecond)
	if err == nil {
		_ = conn.Close()
		t.Fatalf("instance still accepting after session close: %s", started.URL)
	}
	if _, err := os.Stat(started.Log); !os.IsNotExist(err) {
		t.Fatalf("temporary log %s was left behind: %v", started.Log, err)
	}
}

func TestStdioBinaryStdoutClean(t *testing.T) {
	bin := buildBinary(t)
	cmd := exec.Command(bin, "mcp")
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "test"}, nil)
	session, err := client.Connect(context.Background(), &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatal(err)
	}
	started := callStart(t, session, startInput{})
	status, _ := postChat(t, started.OpenAIBaseURL, "hello")
	if status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	_ = callStop(t, session, instanceInput{URL: started.URL})
	if err := session.Close(); err != nil {
		t.Fatal(err)
	}
}

func startSession(t *testing.T) (*mcp.ClientSession, *instances) {
	t.Helper()
	server, held := newServer(httpapi.BuildInfo{Version: "test"})
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	ctx := context.Background()
	serverSession, err := server.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "test"}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = session.Close()
		_ = serverSession.Close()
		held.stopAll()
	})
	return session, held
}

func callStart(t *testing.T, session *mcp.ClientSession, in startInput) startOutput {
	t.Helper()
	var out startOutput
	callOK(t, session, "start", in, &out)
	if out.URL == "" || out.OpenAIBaseURL == "" {
		t.Fatalf("start output = %+v", out)
	}
	return out
}

func callStop(t *testing.T, session *mcp.ClientSession, in instanceInput) stopOutput {
	t.Helper()
	var out stopOutput
	callOK(t, session, "stop", in, &out)
	return out
}

func callList(t *testing.T, session *mcp.ClientSession) listOutput {
	t.Helper()
	var out listOutput
	callOK(t, session, "list", listInput{}, &out)
	return out
}

func callValidate(t *testing.T, session *mcp.ClientSession, in validateInput) validateOutput {
	t.Helper()
	var out validateOutput
	callOK(t, session, "validate", in, &out)
	return out
}

func callInspect(t *testing.T, session *mcp.ClientSession, in inspectInput) string {
	t.Helper()
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "inspect", Arguments: in})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("inspect error: %s", contentText(result))
	}
	return contentText(result)
}

func callOK(t *testing.T, session *mcp.ClientSession, name string, args any, out any) {
	t.Helper()
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("%s error: %s", name, contentText(result))
	}
	if err := json.Unmarshal([]byte(contentText(result)), out); err != nil {
		t.Fatalf("%s decode: %v body=%s", name, err, contentText(result))
	}
}

func callToolError(t *testing.T, session *mcp.ClientSession, name string, args any) string {
	t.Helper()
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError {
		t.Fatalf("%s succeeded: %s", name, contentText(result))
	}
	return contentText(result)
}

func contentText(result *mcp.CallToolResult) string {
	var parts []string
	for _, content := range result.Content {
		if text, ok := content.(*mcp.TextContent); ok {
			parts = append(parts, text.Text)
		}
	}
	return strings.Join(parts, "")
}

func postChat(t *testing.T, openaiBase, prompt string) (int, string) {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"model":    "fake-gpt-4o",
		"messages": []map[string]string{{"role": "user", "content": prompt}},
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := http.Post(openaiBase+"/chat/completions", "application/json", bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, string(body)
}

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		t.Fatal(err)
	}
	return abs
}

func buildBinary(t *testing.T) string {
	t.Helper()
	name := "fakeagents"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	bin := filepath.Join(t.TempDir(), name)
	cmd := exec.Command("go", "build", "-o", bin, "./cmd/fakeagents")
	cmd.Dir = filepath.Join("..", "..")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	return bin
}
