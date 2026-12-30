package acp_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// authStatusHarness builds an AUTH_STATUS agent: auth/status answers the
// file state and sessions open while signed out.
func authStatusHarness(t *testing.T, authFile string) *harness {
	t.Helper()
	t.Setenv("FAKEAGENTS_ACP_AUTH_STATUS", "1")
	return newAuthHarness(t, authFile)
}

// authEmptyHarness builds an AUTH_EMPTY agent: no auth.status, sessions
// open signed out with no models.
func authEmptyHarness(t *testing.T, authFile string) *harness {
	t.Helper()
	t.Setenv("FAKEAGENTS_ACP_AUTH_EMPTY", "1")
	t.Setenv("FAKEAGENTS_ACP_MODELS", "fake-a,fake-b")
	return newAuthHarness(t, authFile)
}

// authDeviceHarness builds an AUTH_DEVICE agent with the given sign-in
// delay (a Go duration string).
func authDeviceHarness(t *testing.T, authFile, delay string) *harness {
	t.Helper()
	t.Setenv("FAKEAGENTS_ACP_AUTH_DEVICE", "1")
	t.Setenv("FAKEAGENTS_ACP_AUTH_DEVICE_DELAY", delay)
	return newAuthHarness(t, authFile)
}

// initializeWithCaps issues initialize with explicit client capabilities
// and decodes the sign-in fields.
func initializeWithCaps(t *testing.T, h *harness, caps map[string]any) initializeResult {
	t.Helper()
	res, _ := h.client.call(t, "initialize", map[string]any{
		"protocolVersion":    1,
		"clientCapabilities": caps,
		"clientInfo":         map[string]any{"name": "test-client", "version": "0"},
	})
	if res.Error != nil {
		t.Fatalf("initialize error: %+v", res.Error)
	}
	var out initializeResult
	if err := json.Unmarshal(res.Result, &out); err != nil {
		t.Fatalf("initialize result: %v", err)
	}
	return out
}

// promptAuthRequired asserts a session/prompt answered -32000.
func promptAuthRequired(t *testing.T, res *rpc) {
	t.Helper()
	if res.Error == nil || res.Error.Code != -32000 || res.Error.Message != "authentication required" {
		t.Fatalf("session/prompt = %+v, want -32000 authentication required", res.Error)
	}
}

// authStatusCall issues auth/status and decodes the state.
func authStatusCall(t *testing.T, h *harness) string {
	t.Helper()
	res, _ := h.client.call(t, "auth/status", map[string]any{})
	if res.Error != nil {
		t.Fatalf("auth/status: %+v", res.Error)
	}
	var out struct {
		State string `json:"state"`
	}
	if err := json.Unmarshal(res.Result, &out); err != nil {
		t.Fatalf("auth/status result: %v", err)
	}
	return out.State
}

// B1: AUTH_STATUS advertises auth.status + logout, lets session/new open
// while signed out, answers auth/status from the file, and moves the -32000
// refusal to session/prompt.
func TestACPAuthStatusMode(t *testing.T) {
	authFile := filepath.Join(t.TempDir(), "auth")
	h := authStatusHarness(t, authFile)
	out := initialize(t, h)
	if _, ok := out.AgentCapabilities.Auth["status"]; !ok {
		t.Fatalf("auth capabilities = %+v, want status", out.AgentCapabilities.Auth)
	}
	if _, ok := out.AgentCapabilities.Auth["logout"]; !ok {
		t.Fatalf("auth capabilities = %+v, want logout", out.AgentCapabilities.Auth)
	}
	if len(out.AuthMethods) != 2 {
		t.Fatalf("authMethods = %+v, want the two base methods", out.AuthMethods)
	}

	sessionID := h.newSession(t) // succeeds while signed out
	if state := authStatusCall(t, h); state != "unauthenticated" {
		t.Fatalf("auth/status = %q, want unauthenticated", state)
	}
	res, _ := h.prompt(t, sessionID, "hello", nil)
	promptAuthRequired(t, res)

	if res := authenticate(t, h, map[string]any{"methodId": "fake-login"}); res.Error != nil {
		t.Fatalf("authenticate: %+v", res.Error)
	}
	if state := authStatusCall(t, h); state != "authenticated" {
		t.Fatalf("auth/status = %q, want authenticated", state)
	}
	res, _ = h.prompt(t, sessionID, "hello again", nil)
	if res.Error != nil {
		t.Fatalf("session/prompt after sign-in: %+v", res.Error)
	}
}

// B2: AUTH_STATUS without the auth file env is inert — no status
// capability, no methods, auth/status unimplemented.
func TestACPAuthStatusRequiresAuthFile(t *testing.T) {
	t.Setenv("FAKEAGENTS_ACP_AUTH_FILE", "")
	t.Setenv("FAKEAGENTS_ACP_AUTH_STATUS", "1")
	h := newHarness(t, nil)
	out := initialize(t, h)
	if len(out.AgentCapabilities.Auth) != 0 {
		t.Fatalf("auth capabilities = %+v, want none", out.AgentCapabilities.Auth)
	}
	if len(out.AuthMethods) != 0 {
		t.Fatalf("authMethods = %+v, want none", out.AuthMethods)
	}
	res, _ := h.client.call(t, "auth/status", map[string]any{})
	if res.Error == nil || res.Error.Code != -32601 {
		t.Fatalf("auth/status = %+v, want -32601", res.Error)
	}
}

// B3: AUTH_EMPTY advertises no auth.status, opens a session while signed
// out that lists no models despite FAKEAGENTS_ACP_MODELS, and refuses
// session/prompt with -32000. After fake-login the models appear.
func TestACPAuthEmptyMode(t *testing.T) {
	authFile := filepath.Join(t.TempDir(), "auth")
	h := authEmptyHarness(t, authFile)
	out := initialize(t, h)
	if _, ok := out.AgentCapabilities.Auth["status"]; ok {
		t.Fatalf("auth capabilities = %+v, want no status", out.AgentCapabilities.Auth)
	}

	res := sessionNew(t, h)
	if res.Error != nil {
		t.Fatalf("session/new while signed out: %+v", res.Error)
	}
	var session struct {
		SessionID     string           `json:"sessionId"`
		ConfigOptions []map[string]any `json:"configOptions"`
	}
	if err := json.Unmarshal(res.Result, &session); err != nil {
		t.Fatalf("session/new result: %v", err)
	}
	for _, opt := range session.ConfigOptions {
		if opt["category"] == "model" {
			t.Fatalf("configOptions list a model while signed out: %+v", session.ConfigOptions)
		}
	}

	prompt, _ := h.prompt(t, session.SessionID, "hello", nil)
	promptAuthRequired(t, prompt)

	if res := authenticate(t, h, map[string]any{"methodId": "fake-login"}); res.Error != nil {
		t.Fatalf("authenticate: %+v", res.Error)
	}
	res = sessionNew(t, h)
	if err := json.Unmarshal(res.Result, &session); err != nil {
		t.Fatalf("session/new result: %v", err)
	}
	found := false
	for _, opt := range session.ConfigOptions {
		if opt["category"] == "model" {
			found = true
		}
	}
	if !found {
		t.Fatalf("configOptions after sign-in = %+v, want a model option", session.ConfigOptions)
	}
}

// deviceElicitation is the sessionless url elicitation the device sign-in
// sends, decoded from the agent->client request params.
type deviceElicitation struct {
	Mode          string `json:"mode"`
	RequestID     string `json:"requestId"`
	ElicitationID string `json:"elicitationId"`
	URL           string `json:"url"`
	Message       string `json:"message"`
}

// authMethodIDs lists the advertised auth method ids.
func authMethodIDs(out initializeResult) []string {
	ids := make([]string, 0, len(out.AuthMethods))
	for _, m := range out.AuthMethods {
		ids = append(ids, m.ID)
	}
	return ids
}

// B4: AUTH_DEVICE advertises chat-gpt-device-code only when the client
// supports elicitation url; without it the method stays hidden.
func TestACPAuthDeviceMethodGatedOnElicitation(t *testing.T) {
	authFile := filepath.Join(t.TempDir(), "auth")

	h := authDeviceHarness(t, authFile, "10ms")
	out := initializeWithCaps(t, h, map[string]any{
		"elicitation": map[string]any{"url": map[string]any{}},
	})
	ids := authMethodIDs(out)
	if len(ids) != 3 || ids[2] != "chat-gpt-device-code" {
		t.Fatalf("authMethods = %v, want fake-login, fake-terminal, chat-gpt-device-code", ids)
	}

	h2 := authDeviceHarness(t, filepath.Join(t.TempDir(), "auth"), "10ms")
	out2 := initialize(t, h2) // empty client capabilities
	if len(out2.AuthMethods) != 2 {
		t.Fatalf("authMethods = %+v, want no device method without elicitation url", out2.AuthMethods)
	}
	res := authenticate(t, h2, map[string]any{"methodId": "chat-gpt-device-code"})
	if res.Error == nil || res.Error.Code != -32602 || res.Error.Message != `unknown auth method "chat-gpt-device-code"` {
		t.Fatalf("device authenticate without elicitation = %+v", res.Error)
	}
}

// B5: the device sign-in flow — the elicitation carries the exact url
// fields and the authenticate request id, the accept is awaited, the delay
// passes, and only then does the auth file land.
func TestACPAuthDeviceSignInFlow(t *testing.T) {
	authFile := filepath.Join(t.TempDir(), "auth")
	h := authDeviceHarness(t, authFile, "80ms")
	elicited := make(chan deviceElicitation, 1)
	h.client.onInvoke = func(c *client, msg *rpc) {
		if msg.Method != "elicitation/create" {
			return
		}
		var p deviceElicitation
		_ = json.Unmarshal(msg.Params, &p)
		elicited <- p
		c.respond(msg.ID, map[string]any{"action": "accept"})
	}
	initializeWithCaps(t, h, map[string]any{
		"elicitation": map[string]any{"url": map[string]any{}},
	})

	done := make(chan *rpc, 1)
	go func() {
		res, _ := h.client.callID(t, "auth-1", "authenticate", map[string]any{"methodId": "chat-gpt-device-code"})
		done <- res
	}()

	var p deviceElicitation
	select {
	case p = <-elicited:
	case <-time.After(10 * time.Second):
		t.Fatal("timeout waiting for elicitation/create")
	}
	if p.Mode != "url" || p.URL != "https://example.test/device" ||
		p.ElicitationID != "fake-device" || p.Message != "Enter code FAKE-1234" {
		t.Fatalf("elicitation params = %+v", p)
	}
	if p.RequestID != "auth-1" {
		t.Fatalf("elicitation requestId = %q, want the authenticate id auth-1", p.RequestID)
	}

	select {
	case res := <-done:
		if res.Error != nil {
			t.Fatalf("authenticate: %+v", res.Error)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("timeout waiting for authenticate response")
	}
	data, err := os.ReadFile(authFile)
	if err != nil {
		t.Fatalf("auth file: %v", err)
	}
	if string(data) != "signed-in\n" {
		t.Fatalf("auth file content = %q", data)
	}
}

// B6: a $/cancel_request during the post-accept delay ends the sign-in
// without writing the file, and one during the elicitation wait does too.
func TestACPAuthDeviceCancel(t *testing.T) {
	t.Run("during delay", func(t *testing.T) {
		authFile := filepath.Join(t.TempDir(), "auth")
		h := authDeviceHarness(t, authFile, "30s")
		elicited := make(chan struct{}, 1)
		h.client.onInvoke = func(c *client, msg *rpc) {
			if msg.Method != "elicitation/create" {
				return
			}
			elicited <- struct{}{}
			c.respond(msg.ID, map[string]any{"action": "accept"})
		}
		initializeWithCaps(t, h, map[string]any{
			"elicitation": map[string]any{"url": map[string]any{}},
		})

		done := make(chan *rpc, 1)
		go func() {
			res, _ := h.client.callID(t, "auth-cancel", "authenticate", map[string]any{"methodId": "chat-gpt-device-code"})
			done <- res
		}()
		<-elicited
		// Let the accept land so the agent sits in the delay window.
		time.Sleep(50 * time.Millisecond)
		h.client.notify("$/cancel_request", map[string]any{"requestId": "auth-cancel"})

		select {
		case res := <-done:
			if res.Error == nil || res.Error.Code != -32800 {
				t.Fatalf("authenticate after cancel = %+v, want -32800", res.Error)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("timeout waiting for authenticate response")
		}
		if _, err := os.Stat(authFile); !os.IsNotExist(err) {
			t.Fatalf("auth file exists after cancel: %v", err)
		}
	})

	t.Run("during elicitation", func(t *testing.T) {
		authFile := filepath.Join(t.TempDir(), "auth")
		h := authDeviceHarness(t, authFile, "30s")
		elicited := make(chan struct{}, 1)
		h.client.onInvoke = func(_ *client, msg *rpc) {
			if msg.Method == "elicitation/create" {
				elicited <- struct{}{} // never answered
			}
		}
		initializeWithCaps(t, h, map[string]any{
			"elicitation": map[string]any{"url": map[string]any{}},
		})

		done := make(chan *rpc, 1)
		go func() {
			res, _ := h.client.callID(t, "auth-cancel2", "authenticate", map[string]any{"methodId": "chat-gpt-device-code"})
			done <- res
		}()
		<-elicited
		h.client.notify("$/cancel_request", map[string]any{"requestId": "auth-cancel2"})

		select {
		case res := <-done:
			if res.Error == nil || res.Error.Code != -32800 {
				t.Fatalf("authenticate after cancel = %+v, want -32800", res.Error)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("timeout waiting for authenticate response")
		}
		if _, err := os.Stat(authFile); !os.IsNotExist(err) {
			t.Fatalf("auth file exists after cancel: %v", err)
		}
	})
}

// B7: a non-accept answer ends the device sign-in without writing.
func TestACPAuthDeviceDeclined(t *testing.T) {
	authFile := filepath.Join(t.TempDir(), "auth")
	h := authDeviceHarness(t, authFile, "10ms")
	h.client.onInvoke = func(c *client, msg *rpc) {
		if msg.Method == "elicitation/create" {
			c.respond(msg.ID, map[string]any{"action": "cancel"})
		}
	}
	initializeWithCaps(t, h, map[string]any{
		"elicitation": map[string]any{"url": map[string]any{}},
	})
	res := authenticate(t, h, map[string]any{"methodId": "chat-gpt-device-code"})
	if res.Error == nil || res.Error.Code != -32800 {
		t.Fatalf("declined device sign-in = %+v, want -32800", res.Error)
	}
	if _, err := os.Stat(authFile); !os.IsNotExist(err) {
		t.Fatalf("auth file exists after decline: %v", err)
	}
}
