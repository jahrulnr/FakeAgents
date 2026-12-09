package acp_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jahrulnr/fakeagents/internal/config"
	"github.com/jahrulnr/fakeagents/internal/scenario"
)

// modesScenario plans calls to one fabricated tool, so the ACP tool kind
// (and therefore the permission decision) is deterministic.
func modesScenario(name, tool string, calls int) scenario.Spec {
	plan := make([]string, calls)
	for i := range plan {
		plan[i] = tool
	}
	return scenario.Spec{
		Name:    name,
		Match:   scenario.Match{Triggers: []string{name}},
		Respond: scenario.Respond{Agentic: new(true), ToolPlan: plan},
	}
}

// withModeScenario runs one prompt under the named scenario and answers every
// permission request with option. It returns the prompt response and how many
// permission requests the agent made.
func withModeScenario(t *testing.T, h *harness, sid, name, option string) (*rpc, int) {
	t.Helper()
	asked := make(chan json.RawMessage, 8)
	h.client.onInvoke = func(c *client, msg *rpc) {
		if msg.Method != "session/request_permission" {
			return
		}
		asked <- msg.ID
		c.respond(msg.ID, map[string]any{"outcome": map[string]any{"outcome": "selected", "optionId": option}})
	}
	done := make(chan *rpc, 1)
	go func() {
		res, _ := h.client.call(t, "session/prompt", map[string]any{
			"sessionId": sid,
			"prompt":    []any{map[string]any{"type": "text", "text": name}},
			"_meta":     map[string]any{"fakeagents": map[string]any{"scenario": name}},
		})
		done <- res
	}()
	var out *rpc
	select {
	case out = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("prompt never returned")
	}
	n := len(asked)
	close(asked)
	return out, n
}

func setMode(t *testing.T, h *harness, sid, mode string) *rpc {
	t.Helper()
	res, _ := h.client.call(t, "session/set_mode", map[string]any{"sessionId": sid, "modeId": mode})
	return res
}

// session/new advertises the three session modes NusaShell's contact turn
// needs to prove an always-ask one.
func TestSessionNewAdvertisesModes(t *testing.T) {
	h := newHarness(t, nil)
	h.initialize(t, map[string]any{})
	res, _ := h.client.call(t, "session/new", map[string]any{"cwd": "/tmp/work", "mcpServers": []any{}})
	if res.Error != nil {
		t.Fatalf("session/new error: %+v", res.Error)
	}
	var out struct {
		SessionID string `json:"sessionId"`
		Modes     struct {
			CurrentModeID  string `json:"currentModeId"`
			AvailableModes []struct {
				ID          string `json:"id"`
				Name        string `json:"name"`
				Description string `json:"description"`
			} `json:"availableModes"`
		} `json:"modes"`
	}
	if err := json.Unmarshal(res.Result, &out); err != nil {
		t.Fatal(err)
	}
	if out.SessionID == "" || out.Modes.CurrentModeID != "default" {
		t.Fatalf("session/new result = %s", res.Result)
	}
	var ids []string
	for _, m := range out.Modes.AvailableModes {
		ids = append(ids, m.ID)
		if m.Name == "" {
			t.Fatalf("mode %q has no name", m.ID)
		}
	}
	if len(ids) != 3 || ids[0] != "default" || ids[1] != "ask" || ids[2] != "bypass" {
		t.Fatalf("availableModes = %v", ids)
	}
}

// session/set_mode switches the session, notifies the client, and refuses an
// unknown mode or session with the protocol's own errors.
func TestSetModeSwitchesAndNotifies(t *testing.T) {
	h := newHarness(t, nil)
	h.initialize(t, map[string]any{})
	sid := h.newSession(t)

	res, notes := h.client.call(t, "session/set_mode", map[string]any{"sessionId": sid, "modeId": "ask"})
	if res.Error != nil {
		t.Fatalf("set_mode ask error: %+v", res.Error)
	}
	var notified string
	for _, n := range notes {
		if n.Method != "session/update" {
			continue
		}
		var p struct {
			Update map[string]any `json:"update"`
		}
		_ = json.Unmarshal(n.Params, &p)
		if p.Update["sessionUpdate"] == "current_mode_update" {
			notified, _ = p.Update["currentModeId"].(string)
		}
	}
	if notified != "ask" {
		t.Fatalf("current_mode_update = %q, want ask", notified)
	}

	if bad := setMode(t, h, sid, "turbo"); bad.Error == nil || bad.Error.Code != -32602 {
		t.Fatalf("unknown mode answer = %+v", bad.Error)
	}
	if missing := setMode(t, h, "sess_missing", "ask"); missing.Error == nil || missing.Error.Code != -32002 {
		t.Fatalf("unknown session answer = %+v", missing.Error)
	}
}

// The session's mode decides who asks: `ask` asks for a fetch-kind call the
// default (mutating) policy never asks about, and `bypass` asks for nothing.
func TestSessionModeDrivesPermission(t *testing.T) {
	cases := []struct {
		name    string
		policy  string
		mode    string
		tool    string
		wantAsk int
	}{
		{name: "default-mutating-fetch", policy: "mutating", mode: "", tool: "fetch_url", wantAsk: 0},
		{name: "ask-fetch", policy: "mutating", mode: "ask", tool: "fetch_url", wantAsk: 1},
		{name: "bypass-execute", policy: "mutating", mode: "bypass", tool: "bash_run", wantAsk: 0},
		{name: "default-mutating-execute", policy: "mutating", mode: "", tool: "bash_run", wantAsk: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			scenarioName := "mode-" + tc.name
			h := newHarness(t, func(c *config.Config) {
				c.Providers.ACP.Permission = tc.policy
				c.Scenarios = append(c.Scenarios, modesScenario(scenarioName, tc.tool, 1))
			})
			h.initialize(t, map[string]any{})
			sid := h.newSession(t)
			if tc.mode != "" {
				if res := setMode(t, h, sid, tc.mode); res.Error != nil {
					t.Fatalf("set_mode: %+v", res.Error)
				}
			}
			out, asked := withModeScenario(t, h, sid, scenarioName, "allow-once")
			if out.Error != nil {
				t.Fatalf("prompt error: %+v", out.Error)
			}
			if asked != tc.wantAsk {
				t.Fatalf("permission requests = %d, want %d", asked, tc.wantAsk)
			}
			if !strings.Contains(string(out.Result), "end_turn") {
				t.Fatalf("prompt result = %s", out.Result)
			}
		})
	}
}

// A remembered reject-always refuses the same kind again without asking,
// even once the session switched to a mode that would not ask at all: the
// deny outranks the permission policy instead of living inside it.
func TestRejectAlwaysRefusesLaterCalls(t *testing.T) {
	name := "reject-always"
	h := newHarness(t, func(c *config.Config) {
		c.Providers.ACP.Permission = "always"
		c.Scenarios = append(c.Scenarios,
			modesScenario(name+"-first", "fetch_url", 1),
			modesScenario(name+"-later", "fetch_url", 1))
	})
	h.initialize(t, map[string]any{})
	sid := h.newSession(t)

	// First call: asked, rejected always.
	out, asked := withModeScenario(t, h, sid, name+"-first", "reject-always")
	if out.Error != nil {
		t.Fatalf("first prompt error: %+v", out.Error)
	}
	if asked != 1 {
		t.Fatalf("first prompt permission requests = %d, want 1", asked)
	}

	// The session stops asking (bypass) — the remembered rejection stands.
	if res := setMode(t, h, sid, "bypass"); res.Error != nil {
		t.Fatalf("set_mode: %+v", res.Error)
	}
	out, asked = withModeScenario(t, h, sid, name+"-later", "allow-once")
	if out.Error != nil {
		t.Fatalf("later prompt error: %+v", out.Error)
	}
	if asked != 0 {
		t.Fatalf("later prompt permission requests = %d, want none", asked)
	}
	h.client.mu.Lock()
	var statuses, outputs []string
	for _, u := range updatesOf(h.client.notes) {
		if u["sessionUpdate"] != "tool_call_update" {
			continue
		}
		if st, ok := u["status"].(string); ok {
			statuses = append(statuses, st)
		}
		if content, ok := u["content"].([]any); ok {
			for _, item := range content {
				if m, ok := item.(map[string]any); ok {
					if inner, ok := m["content"].(map[string]any); ok {
						if text, ok := inner["text"].(string); ok {
							outputs = append(outputs, text)
						}
					}
				}
			}
		}
	}
	h.client.mu.Unlock()
	if len(statuses) < 2 || statuses[0] != "failed" || statuses[len(statuses)-1] != "failed" {
		t.Fatalf("tool statuses = %v, want both calls failed", statuses)
	}
	if joined := strings.Join(outputs, "\n"); !strings.Contains(joined, "rejected the tool call (always)") {
		t.Fatalf("outputs = %v", outputs)
	}
}
