package acp_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jahrulnr/fakeagents/internal/config"
	"github.com/jahrulnr/fakeagents/internal/mcp/mcptest"
	"github.com/jahrulnr/fakeagents/internal/scenario"
)

func TestMain(m *testing.M) { os.Exit(mcptest.Main(m.Run)) }

// stdioServer is one ACP session/new mcpServers entry in the exact wire shape
// harnesses send: an array of {name, value} objects for env.
func stdioServer(name, mode, stopFile string) map[string]any {
	command, args, env := mcptest.Command(mode, stopFile)
	list := make([]any, 0, len(env))
	for key, value := range env {
		list = append(list, map[string]any{"name": key, "value": value})
	}
	return map[string]any{
		"name":    name,
		"command": command,
		"args":    args,
		"env":     list,
	}
}

// newSessionMCP opens a session with the given mcpServers and returns its id
// plus the raw result so tests can inspect _meta.
func (h *harness) newSessionMCP(t *testing.T, servers []any) (string, json.RawMessage) {
	t.Helper()
	res, _ := h.client.call(t, "session/new", map[string]any{
		"cwd":        "/tmp/work",
		"mcpServers": servers,
	})
	if res.Error != nil {
		t.Fatalf("session/new error: %+v", res.Error)
	}
	var out struct {
		SessionID string `json:"sessionId"`
	}
	if err := json.Unmarshal(res.Result, &out); err != nil || out.SessionID == "" {
		t.Fatalf("session/new result: %s", res.Result)
	}
	return out.SessionID, res.Result
}

// mcpReports reads _meta.fakeagents.mcp from a session/new result.
func mcpReports(t *testing.T, result json.RawMessage) []map[string]any {
	t.Helper()
	var out struct {
		Meta map[string]any `json:"_meta"`
	}
	if err := json.Unmarshal(result, &out); err != nil {
		t.Fatalf("result: %v", err)
	}
	fake, _ := out.Meta["fakeagents"].(map[string]any)
	raw, _ := fake["mcp"].([]any)
	reports := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		if entry, ok := item.(map[string]any); ok {
			reports = append(reports, entry)
		}
	}
	return reports
}

// agenticScenario plans one MCP tool call and a final answer.
func agenticScenario(name, tool string) scenario.Spec {
	return scenario.Spec{
		Name:  name,
		Match: scenario.Match{Triggers: []string{name}},
		Respond: scenario.Respond{
			Agentic:  new(true),
			ToolPlan: []string{tool},
		},
	}
}

// toolUpdates collects tool_call payloads and their updates by tool id.
func toolUpdates(notes []*rpc) (map[string]map[string]any, map[string][]map[string]any) {
	calls := make(map[string]map[string]any)
	updates := make(map[string][]map[string]any)
	for _, update := range updatesOf(notes) {
		id, _ := update["toolCallId"].(string)
		switch update["sessionUpdate"] {
		case "tool_call":
			calls[id] = update
		case "tool_call_update":
			updates[id] = append(updates[id], update)
		}
	}
	return calls, updates
}

// answerPermissions installs a permission handler that records the tool kinds
// it was asked about and allows each call once.
func answerPermissions(h *harness) *kindRecorder {
	recorder := &kindRecorder{}
	h.client.onInvoke = func(c *client, msg *rpc) {
		if msg.Method != "session/request_permission" {
			return
		}
		var params struct {
			ToolCall struct {
				Kind string `json:"kind"`
			} `json:"toolCall"`
		}
		_ = json.Unmarshal(msg.Params, &params)
		recorder.add(params.ToolCall.Kind)
		c.respond(msg.ID, map[string]any{"outcome": map[string]any{"outcome": "selected", "optionId": "allow-once"}})
	}
	return recorder
}

type kindRecorder struct {
	mu    sync.Mutex
	kinds []string
}

func (r *kindRecorder) add(kind string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.kinds = append(r.kinds, kind)
}

func (r *kindRecorder) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.kinds...)
}

func TestMCPToolsAreExposedAndCalled(t *testing.T) {
	h := newHarness(t, func(c *config.Config) {
		c.Providers.ACP.Permission = "never"
		c.Scenarios = append(c.Scenarios, agenticScenario("mcp-call", "docs__echo"))
	})
	h.initialize(t, map[string]any{})
	sid, result := h.newSessionMCP(t, []any{stdioServer("docs", "", "")})

	reports := mcpReports(t, result)
	if len(reports) != 1 {
		t.Fatalf("mcp reports = %v", reports)
	}
	if reports[0]["status"] != "ready" || reports[0]["name"] != "docs" || reports[0]["transport"] != "stdio" {
		t.Fatalf("ready report = %v", reports[0])
	}
	if tools, _ := reports[0]["tools"].(float64); tools != 6 {
		t.Fatalf("tools = %v, want 6", reports[0]["tools"])
	}

	res, notes := h.prompt(t, sid, "call the docs tool", map[string]any{"fakeagents": map[string]any{"scenario": "mcp-call"}})
	if res.Error != nil {
		t.Fatalf("prompt error: %+v", res.Error)
	}
	calls, updates := toolUpdates(notes)
	if len(calls) != 1 {
		t.Fatalf("tool calls = %v", calls)
	}
	for id, call := range calls {
		if call["name"] != "mcp__docs__echo" {
			t.Fatalf("tool name = %v", call["name"])
		}
		if call["title"] != "docs/echo" {
			t.Fatalf("tool title = %v", call["title"])
		}
		statuses := updates[id]
		if len(statuses) == 0 || statuses[len(statuses)-1]["status"] != "completed" {
			t.Fatalf("tool statuses = %v", statuses)
		}
		terminal := statuses[len(statuses)-1]
		rawOutput, _ := terminal["rawOutput"].(map[string]any)
		if rawOutput["server"] != "docs" || rawOutput["tool"] != "echo" {
			t.Fatalf("the call did not reach the MCP server: %v", rawOutput)
		}
		content, _ := terminal["content"].([]any)
		if len(content) == 0 {
			t.Fatalf("terminal update has no content: %v", terminal)
		}
		entry, _ := content[0].(map[string]any)
		block, _ := entry["content"].(map[string]any)
		if entry["type"] != "content" || block["type"] != "text" || !strings.HasPrefix(fmt.Sprint(block["text"]), "echo: ") {
			t.Fatalf("result content = %v", content[0])
		}
	}
	if !containsKind(kindsOf(updatesOf(notes)), "agent_message_chunk") {
		t.Fatal("missing final answer")
	}
}

func TestMCPPermissionFollowsAnnotations(t *testing.T) {
	// Under the default mutating policy a server-declared read-only tool is
	// not asked about, while an unannotated one is.
	h := newHarness(t, func(c *config.Config) {
		c.Scenarios = append(c.Scenarios, agenticScenario("mcp-read", "docs__search"))
	})
	h.initialize(t, map[string]any{})
	permissions := answerPermissions(h)
	sid, _ := h.newSessionMCP(t, []any{stdioServer("docs", "", "")})
	if res, _ := h.prompt(t, sid, "search", map[string]any{"fakeagents": map[string]any{"scenario": "mcp-read"}}); res.Error != nil {
		t.Fatalf("prompt error: %+v", res.Error)
	}
	if kinds := permissions.snapshot(); len(kinds) != 0 {
		t.Fatalf("a read-only tool asked for permission: %v", kinds)
	}

	h2 := newHarness(t, func(c *config.Config) {
		c.Scenarios = append(c.Scenarios, agenticScenario("mcp-write", "docs__echo"))
	})
	h2.initialize(t, map[string]any{})
	writePermissions := answerPermissions(h2)
	sid2, _ := h2.newSessionMCP(t, []any{stdioServer("docs", "", "")})
	if res, _ := h2.prompt(t, sid2, "echo", map[string]any{"fakeagents": map[string]any{"scenario": "mcp-write"}}); res.Error != nil {
		t.Fatalf("prompt error: %+v", res.Error)
	}
	if kinds := writePermissions.snapshot(); len(kinds) != 1 || kinds[0] != "other" {
		t.Fatalf("mutating tool permission kinds = %v, want [other]", kinds)
	}
}

func TestMCPBrokenServerKeepsTheSession(t *testing.T) {
	h := newHarness(t, nil)
	h.initialize(t, map[string]any{})
	sid, result := h.newSessionMCP(t, []any{stdioServer("broken", "broken", "")})
	reports := mcpReports(t, result)
	if len(reports) != 1 {
		t.Fatalf("mcp reports = %v", reports)
	}
	if reports[0]["status"] != "failed" {
		t.Fatalf("status = %v", reports[0]["status"])
	}
	if message, _ := reports[0]["error"].(string); !strings.Contains(message, "refusing to start") {
		t.Fatalf("error = %v", reports[0]["error"])
	}
	if res, _ := h.prompt(t, sid, "still works", nil); res.Error != nil {
		t.Fatalf("prompt after a failed MCP server: %+v", res.Error)
	}
}

func TestMCPUnsupportedEntriesAreReported(t *testing.T) {
	h := newHarness(t, nil)
	h.initialize(t, map[string]any{})
	_, result := h.newSessionMCP(t, []any{
		map[string]any{"name": "acp-inprocess", "type": "acp", "id": "local"},
		map[string]any{"name": "no-command"},
	})
	reports := mcpReports(t, result)
	if len(reports) != 2 {
		t.Fatalf("mcp reports = %v", reports)
	}
	for _, report := range reports {
		if report["status"] != "skipped" {
			t.Fatalf("report = %v", report)
		}
	}
}

func TestMCPDisabledByConfig(t *testing.T) {
	h := newHarness(t, func(c *config.Config) {
		off := false
		c.Providers.ACP.MCP.Enabled = &off
	})
	res, _ := h.client.call(t, "initialize", map[string]any{"protocolVersion": 1})
	if res.Error != nil {
		t.Fatalf("initialize: %+v", res.Error)
	}
	var init struct {
		AgentCapabilities struct {
			MCPCapabilities struct {
				HTTP bool `json:"http"`
				SSE  bool `json:"sse"`
			} `json:"mcpCapabilities"`
		} `json:"agentCapabilities"`
	}
	if err := json.Unmarshal(res.Result, &init); err != nil {
		t.Fatalf("initialize result: %v", err)
	}
	if init.AgentCapabilities.MCPCapabilities.HTTP || init.AgentCapabilities.MCPCapabilities.SSE {
		t.Fatalf("mcpCapabilities must be off: %s", res.Result)
	}
	sid, result := h.newSessionMCP(t, []any{stdioServer("docs", "broken", "")})
	if reports := mcpReports(t, result); len(reports) != 0 {
		t.Fatalf("a disabled agent still connected: %v", reports)
	}
	if res, _ := h.prompt(t, sid, "hello", nil); res.Error != nil {
		t.Fatalf("prompt: %+v", res.Error)
	}
}

func TestMCPCapabilitiesAdvertised(t *testing.T) {
	h := newHarness(t, nil)
	res, _ := h.client.call(t, "initialize", map[string]any{"protocolVersion": 1})
	var init struct {
		AgentCapabilities struct {
			MCPCapabilities struct {
				HTTP bool `json:"http"`
				SSE  bool `json:"sse"`
			} `json:"mcpCapabilities"`
		} `json:"agentCapabilities"`
	}
	if err := json.Unmarshal(res.Result, &init); err != nil {
		t.Fatalf("initialize result: %v", err)
	}
	if !init.AgentCapabilities.MCPCapabilities.HTTP || !init.AgentCapabilities.MCPCapabilities.SSE {
		t.Fatalf("mcpCapabilities not advertised: %s", res.Result)
	}
}

func TestMCPConfiguredServerIsUsed(t *testing.T) {
	command, args, env := mcptest.Command("")
	h := newHarness(t, func(c *config.Config) {
		c.Providers.ACP.Permission = "never"
		c.Providers.ACP.MCP.Servers = []config.MCPServer{{
			Name:    "env-docs",
			Command: command,
			Args:    args,
			Env:     env,
		}}
		c.Scenarios = append(c.Scenarios, agenticScenario("mcp-call", "env-docs__echo"))
	})
	h.initialize(t, map[string]any{})
	sid, result := h.newSessionMCP(t, nil)
	reports := mcpReports(t, result)
	if len(reports) != 1 || reports[0]["status"] != "ready" {
		t.Fatalf("configured server report = %v", reports)
	}
	res, notes := h.prompt(t, sid, "use it", map[string]any{"fakeagents": map[string]any{"scenario": "mcp-call"}})
	if res.Error != nil {
		t.Fatalf("prompt: %+v", res.Error)
	}
	calls, _ := toolUpdates(notes)
	if len(calls) != 1 {
		t.Fatalf("tool calls = %v", calls)
	}
	for _, call := range calls {
		if call["name"] != "mcp__env-docs__echo" {
			t.Fatalf("called %v", call["name"])
		}
	}
}

func TestMCPClientDefinitionWinsOverConfig(t *testing.T) {
	// The client declares "docs" itself; the configured server of the same
	// name must not be started as a second connection.
	command, args, env := mcptest.Command("")
	h := newHarness(t, func(c *config.Config) {
		c.Providers.ACP.MCP.Servers = []config.MCPServer{{
			Name:    "docs",
			Command: command,
			Args:    args,
			Env:     env,
		}}
	})
	h.initialize(t, map[string]any{})
	_, result := h.newSessionMCP(t, []any{stdioServer("docs", "broken", "")})
	reports := mcpReports(t, result)
	if len(reports) != 1 {
		t.Fatalf("reports = %v, want only the client's entry", reports)
	}
	if reports[0]["status"] != "failed" {
		t.Fatalf("the client's definition must win: %v", reports[0])
	}
}

func TestMCPListChangedRefresh(t *testing.T) {
	// The first turn calls bump, which announces a new tool; a later turn must
	// be able to call the tool that appeared.
	h := newHarness(t, func(c *config.Config) {
		c.Providers.ACP.Permission = "never"
		c.Scenarios = append(c.Scenarios,
			agenticScenario("mcp-bump", "docs__bump"),
			agenticScenario("mcp-bumped", "docs__bumped"),
		)
	})
	h.initialize(t, map[string]any{})
	sid, _ := h.newSessionMCP(t, []any{stdioServer("docs", "", "")})

	if res, _ := h.prompt(t, sid, "bump", map[string]any{"fakeagents": map[string]any{"scenario": "mcp-bump"}}); res.Error != nil {
		t.Fatalf("bump prompt: %+v", res.Error)
	}

	deadline := time.Now().Add(5 * time.Second)
	for {
		_, notes := h.prompt(t, sid, "use the new tool", map[string]any{"fakeagents": map[string]any{"scenario": "mcp-bumped"}})
		calls, updates := toolUpdates(notes)
		for id := range calls {
			statuses := updates[id]
			if len(statuses) == 0 {
				continue
			}
			rawOutput, _ := statuses[len(statuses)-1]["rawOutput"].(map[string]any)
			if rawOutput["server"] == "docs" && rawOutput["tool"] == "bumped" {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("the announced tool never reached the MCP server: %v / %v", calls, updates)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func TestMCPSessionCloseEndsServers(t *testing.T) {
	stopFile := filepath.Join(t.TempDir(), "helper.stopped")
	h := newHarness(t, nil)
	h.initialize(t, map[string]any{})
	sid, _ := h.newSessionMCP(t, []any{stdioServer("docs", "", stopFile)})
	res, _ := h.client.call(t, "session/close", map[string]any{"sessionId": sid})
	if res.Error != nil {
		t.Fatalf("session/close: %+v", res.Error)
	}
	waitForFile(t, stopFile, "the MCP server process survived session/close")
	// A prompt on the closed session reports not-found.
	res, _ = h.client.call(t, "session/prompt", map[string]any{
		"sessionId": sid,
		"prompt":    []any{map[string]any{"type": "text", "text": "hello"}},
	})
	if res.Error == nil {
		t.Fatal("prompt on a closed session succeeded")
	}
}

func TestAgentExitEndsServers(t *testing.T) {
	stopFile := filepath.Join(t.TempDir(), "helper.stopped")
	h := newHarness(t, nil)
	h.initialize(t, map[string]any{})
	if _, _ = h.newSessionMCP(t, []any{stdioServer("docs", "", stopFile)}); t.Failed() {
		t.Fatal("session setup failed")
	}
	h.cancel()
	_ = h.stdin.Close()
	select {
	case err := <-h.done:
		if err != nil {
			t.Fatalf("agent run: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the agent did not stop")
	}
	waitForFile(t, stopFile, "the MCP server outlived the agent")
}

// waitForFile blocks until path exists, proving an out-of-process server shut
// down.
func waitForFile(t *testing.T, path, failure string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(path); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal(failure)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// permissionNameRecorder captures the toolCall.name of every
// session/request_permission the agent sends and allows each call once.
type permissionNameRecorder struct {
	mu    sync.Mutex
	names []string
}

func (r *permissionNameRecorder) install(h *harness) {
	h.client.onInvoke = func(c *client, msg *rpc) {
		if msg.Method != "session/request_permission" {
			return
		}
		var params struct {
			ToolCall struct {
				Name string `json:"name"`
			} `json:"toolCall"`
		}
		_ = json.Unmarshal(msg.Params, &params)
		r.mu.Lock()
		r.names = append(r.names, params.ToolCall.Name)
		r.mu.Unlock()
		c.respond(msg.ID, map[string]any{"outcome": map[string]any{"outcome": "selected", "optionId": "allow-once"}})
	}
}

func (r *permissionNameRecorder) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.names...)
}

// An MCP tool call reports mcp__<server>__<tool> — the name a harness gives
// its own tools — in both the tool_call update and the permission request;
// a built-in tool keeps its plain name in both.
func TestMCPToolCallReportsNamespacedName(t *testing.T) {
	h := newHarness(t, func(c *config.Config) {
		c.Providers.ACP.Permission = "always"
		c.Scenarios = append(c.Scenarios,
			agenticScenario("mcp-call", "docs__echo"),
			agenticScenario("builtin-call", "write_file"),
		)
	})
	h.initialize(t, map[string]any{})
	permissions := &permissionNameRecorder{}
	permissions.install(h)
	sid, _ := h.newSessionMCP(t, []any{stdioServer("docs", "", "")})

	res, notes := h.prompt(t, sid, "echo", map[string]any{"fakeagents": map[string]any{"scenario": "mcp-call"}})
	if res.Error != nil {
		t.Fatalf("prompt error: %+v", res.Error)
	}
	calls, _ := toolUpdates(notes)
	if len(calls) != 1 {
		t.Fatalf("tool calls = %v", calls)
	}
	for _, call := range calls {
		if call["name"] != "mcp__docs__echo" {
			t.Fatalf("MCP tool_call name = %v, want mcp__docs__echo", call["name"])
		}
	}
	if names := permissions.snapshot(); len(names) != 1 || names[0] != "mcp__docs__echo" {
		t.Fatalf("permission names = %v, want [mcp__docs__echo]", names)
	}

	res, notes = h.prompt(t, sid, "write", map[string]any{"fakeagents": map[string]any{"scenario": "builtin-call"}})
	if res.Error != nil {
		t.Fatalf("prompt error: %+v", res.Error)
	}
	calls, _ = toolUpdates(notes)
	if len(calls) != 1 {
		t.Fatalf("tool calls = %v", calls)
	}
	for _, call := range calls {
		if call["name"] != "write_file" {
			t.Fatalf("built-in tool_call name = %v, want write_file", call["name"])
		}
	}
	if names := permissions.snapshot(); len(names) != 2 || names[1] != "write_file" {
		t.Fatalf("permission names = %v, want [mcp__docs__echo write_file]", names)
	}
}

// A scripted tool_calls name may carry a * pattern because a client can
// rename an MCP server every session: exactly one exposed-name match
// resolves to that tool; zero or several fail the call with the match
// count and never reach the simulated path.
func TestMCPToolNamePattern(t *testing.T) {
	h := newHarness(t, func(c *config.Config) {
		c.Providers.ACP.Permission = "never"
		c.Scenarios = append(c.Scenarios,
			agenticScenario("mcp-one", "docs__ech*"),
			agenticScenario("mcp-none", "zzz__*"),
			agenticScenario("mcp-many", "docs__*"),
		)
	})
	h.initialize(t, map[string]any{})
	sid, _ := h.newSessionMCP(t, []any{stdioServer("docs", "", "")})

	prompt := func(scenario string) (map[string]map[string]any, map[string][]map[string]any) {
		res, notes := h.prompt(t, sid, scenario, map[string]any{"fakeagents": map[string]any{"scenario": scenario}})
		if res.Error != nil {
			t.Fatalf("prompt %s: %+v", scenario, res.Error)
		}
		calls, updates := toolUpdates(notes)
		if len(calls) != 1 {
			t.Fatalf("%s tool calls = %v", scenario, calls)
		}
		return calls, updates
	}

	calls, updates := prompt("mcp-one")
	for id, call := range calls {
		if call["name"] != "mcp__docs__echo" {
			t.Fatalf("resolved tool_call name = %v, want mcp__docs__echo", call["name"])
		}
		statuses := updates[id]
		if len(statuses) == 0 || statuses[len(statuses)-1]["status"] != "completed" {
			t.Fatalf("resolved call statuses = %v", statuses)
		}
		rawOutput, _ := statuses[len(statuses)-1]["rawOutput"].(map[string]any)
		if rawOutput["server"] != "docs" || rawOutput["tool"] != "echo" {
			t.Fatalf("the resolved call did not reach the MCP server: %v", rawOutput)
		}
	}

	calls, updates = prompt("mcp-none")
	for id, call := range calls {
		statuses := updates[id]
		last := statuses[len(statuses)-1]
		if last["status"] != "failed" {
			t.Fatalf("zero-match call status = %v", last["status"])
		}
		content, _ := last["content"].([]any)
		if len(content) == 0 {
			t.Fatalf("zero-match call has no content: %v", last)
		}
		entry, _ := content[0].(map[string]any)
		block, _ := entry["content"].(map[string]any)
		if got := fmt.Sprint(block["text"]); got != `tool pattern "zzz__*" matches 0 MCP tools` {
			t.Fatalf("zero-match failure = %q", got)
		}
		_ = call
	}

	calls, updates = prompt("mcp-many")
	for id := range calls {
		statuses := updates[id]
		last := statuses[len(statuses)-1]
		content, _ := last["content"].([]any)
		entry, _ := content[0].(map[string]any)
		block, _ := entry["content"].(map[string]any)
		if got := fmt.Sprint(block["text"]); got != `tool pattern "docs__*" matches 6 MCP tools` {
			t.Fatalf("many-match failure = %q", got)
		}
	}
}
