package httpapi_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/jahrulnr/fakeagents/internal/config"
)

var deferredToolNames = []string{"Read", "Write", "Edit", "Glob", "Grep", "Bash", "WebFetch", "mcp__probe__echo"}

func declaredTool(name string, deferred bool) map[string]any {
	tool := map[string]any{
		"name":         name,
		"description":  "Fake " + name + " tool",
		"input_schema": map[string]any{"type": "object", "properties": map[string]any{}},
	}
	if deferred {
		tool["defer_loading"] = true
	}
	return tool
}

func toolReferenceBlocks(names ...string) []any {
	blocks := make([]any, 0, len(names))
	for _, name := range names {
		blocks = append(blocks, map[string]any{"type": "tool_reference", "tool_name": name})
	}
	return blocks
}

func advancedToolUseRequest(toolResultContent any) map[string]any {
	tools := []any{declaredTool("ToolSearch", false)}
	for _, name := range deferredToolNames {
		tools = append(tools, declaredTool(name, true))
	}
	return map[string]any{
		"model":      "fake-claude-sonnet",
		"max_tokens": 256,
		"messages": []map[string]any{
			{"role": "user", "content": "load the deferred tools, then read the file"},
			{"role": "assistant", "content": []map[string]any{
				{
					"type":  "tool_use",
					"id":    "toolu_search",
					"name":  "ToolSearch",
					"input": map[string]any{"query": "select:Read,WebFetch"},
				},
			}},
			{"role": "user", "content": []map[string]any{
				{
					"type":        "tool_result",
					"tool_use_id": "toolu_search",
					"content":     toolResultContent,
				},
			}},
		},
		"tools": tools,
	}
}

func latestRecordedRequest(t *testing.T, server *testServer) map[string]any {
	t.Helper()
	response, body := server.get(t, "/_fakeagents/requests?limit=1", nil)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("requests status = %d: %s", response.StatusCode, body)
	}
	entries, ok := decodeMap(t, body)["data"].([]any)
	if !ok || len(entries) == 0 {
		t.Fatalf("no request recorded: %s", body)
	}
	entry, ok := entries[0].(map[string]any)
	if !ok {
		t.Fatalf("request entry = %v", entries[0])
	}
	return entry
}

func TestAnthropicToolResultReferences(t *testing.T) {
	cases := []struct {
		name       string
		references []string
	}{
		{name: "single", references: []string{"Read"}},
		{name: "many", references: deferredToolNames},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := newServer(t, func(cfg *config.Config) {
				cfg.Debug.RecordTools = new(true)
			})
			response, body := server.post(t, "/v1/messages",
				advancedToolUseRequest(toolReferenceBlocks(tc.references...)), anthropicHeaders())
			if response.StatusCode != http.StatusOK {
				t.Fatalf("status = %d: %s", response.StatusCode, body)
			}
			payload := decodeMap(t, body)
			if payload["type"] != "message" || payload["role"] != "assistant" {
				t.Fatalf("payload = %v", payload)
			}
			if payload["usage"] == nil {
				t.Fatalf("missing usage: %v", payload)
			}

			entry := latestRecordedRequest(t, server)
			refs, ok := entry["tool_references"].([]any)
			if !ok {
				t.Fatalf("tool_references missing: %v", entry)
			}
			if len(refs) != len(tc.references) {
				t.Fatalf("tool_references = %v", refs)
			}
			for i, want := range tc.references {
				if refs[i] != want {
					t.Fatalf("tool_references[%d] = %v, want %q", i, refs[i], want)
				}
			}
		})
	}
}

func TestAnthropicDeferLoadingRecorded(t *testing.T) {
	server := newServer(t, func(cfg *config.Config) {
		cfg.Debug.RecordTools = new(true)
	})
	response, body := server.post(t, "/v1/messages",
		advancedToolUseRequest("done"), anthropicHeaders())
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d: %s", response.StatusCode, body)
	}

	entry := latestRecordedRequest(t, server)
	tools, ok := entry["tools"].([]any)
	if !ok || len(tools) == 0 {
		t.Fatalf("tools not recorded: %v", entry)
	}
	deferred := make(map[string]bool, len(deferredToolNames))
	for _, name := range deferredToolNames {
		deferred[name] = false
	}
	for _, rawTool := range tools {
		tool, ok := rawTool.(map[string]any)
		if !ok {
			t.Fatalf("tool entry = %v", rawTool)
		}
		name, _ := tool["name"].(string)
		flag, _ := tool["defer_loading"].(bool)
		if _, tracked := deferred[name]; tracked {
			if !flag {
				t.Fatalf("tool %q missing defer_loading: %v", name, tool)
			}
			deferred[name] = true
		} else if flag {
			t.Fatalf("tool %q unexpectedly deferred: %v", name, tool)
		}
	}
	for name, seen := range deferred {
		if !seen {
			t.Fatalf("deferred tool %q not recorded", name)
		}
	}
}

func TestAnthropicToolResultUnknownBlock(t *testing.T) {
	server := newServer(t, func(cfg *config.Config) {
		cfg.Debug.RecordTools = new(true)
	})
	content := []any{
		map[string]any{"type": "tool_reference", "tool_name": "Read"},
		map[string]any{"type": "mystery"},
	}
	response, body := server.post(t, "/v1/messages",
		advancedToolUseRequest(content), anthropicHeaders())
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d: %s", response.StatusCode, body)
	}
	detail, ok := decodeMap(t, body)["error"].(map[string]any)
	if !ok {
		t.Fatalf("missing error object: %s", body)
	}
	message, _ := detail["message"].(string)
	if !strings.Contains(message, ".1.type") || !strings.Contains(message, `unsupported tool_result content "mystery"`) {
		t.Fatalf("error message = %q", message)
	}
}
