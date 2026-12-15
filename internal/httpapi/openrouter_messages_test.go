package httpapi_test

import (
	"maps"
	"net/http"
	"strings"
	"testing"
)

func openRouterMessagesBody(extra map[string]any) map[string]any {
	body := map[string]any{
		"model":    "fake-claude-sonnet",
		"messages": []map[string]any{{"role": "user", "content": "hello through openrouter"}},
	}
	maps.Copy(body, extra)
	return body
}

func TestOpenRouterMessagesAcceptsBareAnthropicShape(t *testing.T) {
	server := newServer(t, nil)
	response, body := server.post(t, "/api/v1/messages", openRouterMessagesBody(nil), nil)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d: %s", response.StatusCode, body)
	}
	payload := decodeMap(t, body)
	if payload["type"] != "message" || payload["role"] != "assistant" || payload["model"] != "fake-claude-sonnet" {
		t.Fatalf("payload = %v", payload)
	}
	content := payload["content"].([]any)
	if len(content) == 0 || content[0].(map[string]any)["type"] != "text" {
		t.Fatalf("content = %v", content)
	}
	usage := payload["usage"].(map[string]any)
	if usage["input_tokens"].(float64) <= 0 || usage["output_tokens"].(float64) <= 0 {
		t.Fatalf("usage = %v", usage)
	}
}

func TestOpenRouterMessagesStreamsNamedEvents(t *testing.T) {
	server := newServer(t, nil)
	response := server.postStream(t, "/api/v1/messages", openRouterMessagesBody(map[string]any{"stream": true}), nil)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", response.StatusCode)
	}
	events := readSSE(t, response)
	if len(events) == 0 || events[0].Name != "message_start" {
		t.Fatalf("first event = %+v", events)
	}
	var text strings.Builder
	seenDelta, seenStop := false, false
	for _, event := range events {
		if event.Data == "[DONE]" {
			t.Fatalf("anthropic messages stream must not use [DONE]")
		}
		switch event.Name {
		case "content_block_delta":
			payload := decodeMap(t, []byte(event.Data))
			delta := payload["delta"].(map[string]any)
			if delta["type"] == "text_delta" {
				seenDelta = true
				text.WriteString(delta["text"].(string))
			}
		case "message_stop":
			seenStop = true
		}
	}
	if !seenDelta || text.Len() == 0 || !seenStop {
		t.Fatalf("events text=%q delta=%v stop=%v", text.String(), seenDelta, seenStop)
	}
}

func TestOpenRouterMessagesAnthropicErrorEnvelope(t *testing.T) {
	server := newServer(t, nil)
	response, body := server.post(t, "/api/v1/messages", map[string]any{
		"model":    "fake-claude-sonnet",
		"messages": []map[string]any{{"role": "bogus", "content": "hello"}},
	}, nil)
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d: %s", response.StatusCode, body)
	}
	payload := decodeMap(t, body)
	if payload["type"] != "error" {
		t.Fatalf("envelope = %v", payload)
	}
	detail := payload["error"].(map[string]any)
	if detail["type"] != "invalid_request_error" || detail["message"] == "" {
		t.Fatalf("error detail = %v", detail)
	}
	if _, numericOpenRouterCode := detail["code"]; numericOpenRouterCode {
		t.Fatalf("openrouter numeric error code leaked into anthropic envelope: %v", detail)
	}
}

func TestOpenRouterMessagesToolsRoundTrip(t *testing.T) {
	server := newServer(t, nil)
	response, body := server.post(t, "/api/v1/messages", openRouterMessagesBody(map[string]any{
		"tools": []map[string]any{{
			"name":         "get_weather",
			"description":  "Get weather",
			"input_schema": map[string]any{"type": "object", "properties": map[string]any{"city": map[string]any{"type": "string"}}},
		}},
		"messages": []map[string]any{{"role": "user", "content": "weather? [[fakeagents:tool-call]]"}},
	}), nil)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d: %s", response.StatusCode, body)
	}
	payload := decodeMap(t, body)
	if payload["stop_reason"] != "tool_use" {
		t.Fatalf("stop_reason = %v", payload["stop_reason"])
	}
	content := payload["content"].([]any)
	found := false
	for _, block := range content {
		item := block.(map[string]any)
		if item["type"] == "tool_use" && item["name"] == "get_weather" {
			found = true
		}
	}
	if !found {
		t.Fatalf("tool_use block missing: %v", content)
	}
}

func TestOpenRouterMessagesDoesNotRelaxNativeContract(t *testing.T) {
	server := newServer(t, nil)
	response, body := server.post(t, "/v1/messages", openRouterMessagesBody(nil), map[string]string{"anthropic-version": "2023-06-01"})
	if response.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "max_tokens") {
		t.Fatalf("native missing max_tokens status = %d: %s", response.StatusCode, body)
	}
	response, body = server.post(t, "/v1/messages", openRouterMessagesBody(map[string]any{"max_tokens": 64}), nil)
	if response.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "anthropic-version") {
		t.Fatalf("native missing version status = %d: %s", response.StatusCode, body)
	}
}
