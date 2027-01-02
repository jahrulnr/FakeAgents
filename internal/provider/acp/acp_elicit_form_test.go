package acp_test

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// wantElicitParams is the exact wire shape FAKEAGENTS_ACP_ELICIT_FORM=1
// must send, session id aside.
func wantElicitParams(t *testing.T, sessionID string) map[string]any {
	t.Helper()
	var want map[string]any
	if err := json.Unmarshal([]byte(`{
		"sessionId": "`+sessionID+`",
		"mode": "form",
		"message": "Choose a value.",
		"requestedSchema": {
			"type": "object",
			"properties": {"value": {"type": "string"}},
			"required": ["value"]
		}
	}`), &want); err != nil {
		t.Fatalf("fixture params: %v", err)
	}
	return want
}

// messageText joins every agent_message_chunk text the client received.
func messageText(notes []*rpc) string {
	var b strings.Builder
	for _, u := range updatesOf(notes) {
		if u["sessionUpdate"] != "agent_message_chunk" {
			continue
		}
		content, _ := u["content"].(map[string]any)
		if text, _ := content["text"].(string); text != "" {
			b.WriteString(text)
		}
	}
	return b.String()
}

// Disabled: without FAKEAGENTS_ACP_ELICIT_FORM the turn runs the engine as
// before and never sends elicitation/create.
func TestACPElicitFormDisabled(t *testing.T) {
	h := newHarness(t, nil)
	h.initialize(t, map[string]any{})
	sid := h.newSession(t)

	var mu sync.Mutex
	var methods []string
	h.client.onInvoke = func(c *client, msg *rpc) {
		mu.Lock()
		methods = append(methods, msg.Method)
		mu.Unlock()
	}

	res, notes := h.prompt(t, sid, "hello there", nil)
	if res.Error != nil {
		t.Fatalf("prompt error: %+v", res.Error)
	}
	var out struct {
		StopReason string `json:"stopReason"`
	}
	_ = json.Unmarshal(res.Result, &out)
	if out.StopReason != "end_turn" {
		t.Fatalf("stopReason = %q", out.StopReason)
	}
	if !containsKind(kindsOf(updatesOf(notes)), "usage_update") {
		t.Fatalf("engine path did not run: kinds=%v", kindsOf(updatesOf(notes)))
	}
	mu.Lock()
	defer mu.Unlock()
	if slices.Contains(methods, "elicitation/create") {
		t.Fatalf("elicitation/create sent while disabled: %v", methods)
	}
}

// Enabled: every accept, decline, and cancel answer completes the turn with
// the answer JSON echoed as agent_message_chunk text.
func TestACPElicitFormActions(t *testing.T) {
	for _, tc := range []struct {
		action string
		result string
	}{
		{"accept", `{"action":"accept","content":{"value":"staging"}}`},
		{"decline", `{"action":"decline"}`},
		{"cancel", `{"action":"cancel"}`},
	} {
		t.Run(tc.action, func(t *testing.T) {
			t.Setenv("FAKEAGENTS_ACP_ELICIT_FORM", "1")
			h := newHarness(t, nil)
			h.initialize(t, map[string]any{})
			sid := h.newSession(t)

			elicited := make(chan *rpc, 1)
			h.client.onInvoke = func(c *client, msg *rpc) {
				if msg.Method != "elicitation/create" {
					return
				}
				elicited <- msg
				if tc.action == "accept" {
					c.respond(msg.ID, map[string]any{
						"action":  "accept",
						"content": map[string]any{"value": "staging"},
					})
				} else {
					c.respond(msg.ID, map[string]any{"action": tc.action})
				}
			}

			done := make(chan *rpc, 1)
			go func() {
				res, _ := h.prompt(t, sid, "hello", nil)
				done <- res
			}()

			var req *rpc
			select {
			case req = <-elicited:
			case <-time.After(10 * time.Second):
				t.Fatal("timeout waiting for elicitation/create")
			}

			var got map[string]any
			if err := json.Unmarshal(req.Params, &got); err != nil {
				t.Fatalf("elicitation params: %v", err)
			}
			if want := wantElicitParams(t, sid); !reflect.DeepEqual(got, want) {
				t.Fatalf("elicitation params = %s, want %s", req.Params, mustJSON(t, want))
			}

			var res *rpc
			select {
			case res = <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("timeout waiting for session/prompt response")
			}
			if res.Error != nil {
				t.Fatalf("prompt error: %+v", res.Error)
			}
			var out struct {
				StopReason string `json:"stopReason"`
			}
			_ = json.Unmarshal(res.Result, &out)
			if out.StopReason != "end_turn" {
				t.Fatalf("stopReason = %q (result=%s)", out.StopReason, res.Result)
			}

			h.client.mu.Lock()
			text := messageText(h.client.notes)
			h.client.mu.Unlock()
			if want := "elicitation answer: " + tc.result; text != want {
				t.Fatalf("message text = %q, want %q", text, want)
			}
		})
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(data)
}

// Enabled: the elicitation is per prompt — a second prompt elicits again.
func TestACPElicitFormPerPrompt(t *testing.T) {
	t.Setenv("FAKEAGENTS_ACP_ELICIT_FORM", "1")
	h := newHarness(t, nil)
	h.initialize(t, map[string]any{})
	sid := h.newSession(t)

	elicited := make(chan struct{}, 4)
	h.client.onInvoke = func(c *client, msg *rpc) {
		if msg.Method != "elicitation/create" {
			return
		}
		elicited <- struct{}{}
		c.respond(msg.ID, map[string]any{"action": "accept", "content": map[string]any{"value": "ok"}})
	}

	for i := 0; i < 2; i++ {
		done := make(chan *rpc, 1)
		go func() {
			res, _ := h.prompt(t, sid, "hello", nil)
			done <- res
		}()
		select {
		case <-elicited:
		case <-time.After(10 * time.Second):
			t.Fatalf("prompt %d: no elicitation/create", i)
		}
		select {
		case res := <-done:
			if res.Error != nil {
				t.Fatalf("prompt %d error: %+v", i, res.Error)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("prompt %d: timeout waiting for response", i)
		}
	}
}

// Enabled: session/cancel while the elicitation answer is pending ends the
// turn with stopReason cancelled instead of hanging.
func TestACPElicitFormCancel(t *testing.T) {
	t.Setenv("FAKEAGENTS_ACP_ELICIT_FORM", "1")
	h := newHarness(t, nil)
	h.initialize(t, map[string]any{})
	sid := h.newSession(t)

	elicited := make(chan struct{}, 1)
	h.client.onInvoke = func(_ *client, msg *rpc) {
		if msg.Method == "elicitation/create" {
			elicited <- struct{}{} // never answered
		}
	}

	done := make(chan *rpc, 1)
	go func() {
		res, _ := h.prompt(t, sid, "hello", nil)
		done <- res
	}()

	select {
	case <-elicited:
	case <-time.After(10 * time.Second):
		t.Fatal("timeout waiting for elicitation/create")
	}
	h.client.notify("session/cancel", map[string]any{"sessionId": sid})

	select {
	case res := <-done:
		var out struct {
			StopReason string `json:"stopReason"`
		}
		_ = json.Unmarshal(res.Result, &out)
		if res.Error != nil || out.StopReason != "cancelled" {
			t.Fatalf("prompt after cancel = %+v result=%s, want stopReason cancelled", res.Error, res.Result)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("session/prompt hung after session/cancel")
	}
}
