package acp_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// newAuthHarness builds a harness whose agent reads
// FAKEAGENTS_ACP_AUTH_FILE at construction; the env var must be set before
// acp.New runs, which newHarness does.
func newAuthHarness(t *testing.T, authFile string) *harness {
	t.Helper()
	t.Setenv("FAKEAGENTS_ACP_AUTH_FILE", authFile)
	return newHarness(t, nil)
}

// initializeResult decodes the fields the sign-in simulation advertises.
type initializeResult struct {
	AgentCapabilities struct {
		Auth map[string]any `json:"auth"`
	} `json:"agentCapabilities"`
	AuthMethods []struct {
		ID          string   `json:"id"`
		Name        string   `json:"name"`
		Description string   `json:"description"`
		Type        string   `json:"type"`
		Args        []string `json:"args"`
	} `json:"authMethods"`
}

func initialize(t *testing.T, h *harness) initializeResult {
	t.Helper()
	res, _ := h.client.call(t, "initialize", map[string]any{
		"protocolVersion":    1,
		"clientCapabilities": map[string]any{},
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

// sessionNew issues session/new and returns the raw response so tests can
// assert on the error.
func sessionNew(t *testing.T, h *harness) *rpc {
	t.Helper()
	res, _ := h.client.call(t, "session/new", map[string]any{"cwd": "/tmp/work", "mcpServers": []any{}})
	return res
}

func authenticate(t *testing.T, h *harness, params any) *rpc {
	t.Helper()
	res, _ := h.client.call(t, "authenticate", params)
	return res
}

func logout(t *testing.T, h *harness) *rpc {
	t.Helper()
	res, _ := h.client.call(t, "logout", map[string]any{})
	return res
}

// A1: without the variable the agent advertises no auth methods, no logout
// capability, and session/new succeeds — today's behavior, unchanged.
func TestACPNoAuthByDefault(t *testing.T) {
	t.Setenv("FAKEAGENTS_ACP_AUTH_FILE", "")
	h := newHarness(t, nil)
	out := initialize(t, h)
	if len(out.AuthMethods) != 0 {
		t.Fatalf("authMethods = %+v, want none", out.AuthMethods)
	}
	if len(out.AgentCapabilities.Auth) != 0 {
		t.Fatalf("auth capabilities = %+v, want none", out.AgentCapabilities.Auth)
	}
	h.newSession(t)
}

// A2: with the variable set and no auth file yet, initialize advertises
// exactly the two simulated methods plus the logout capability, and
// session/new answers -32000 authentication required.
func TestACPAuthAdvertisedAndSessionGated(t *testing.T) {
	authFile := filepath.Join(t.TempDir(), "auth")
	h := newAuthHarness(t, authFile)
	out := initialize(t, h)

	if _, ok := out.AgentCapabilities.Auth["logout"]; !ok {
		t.Fatalf("auth capabilities = %+v, want logout", out.AgentCapabilities.Auth)
	}
	if len(out.AuthMethods) != 2 {
		t.Fatalf("authMethods = %+v, want exactly two", out.AuthMethods)
	}
	first, second := out.AuthMethods[0], out.AuthMethods[1]
	if first.ID != "fake-login" || first.Name != "Fake login" ||
		first.Description != "Signs in at once by writing the FakeAgents auth file." {
		t.Fatalf("first auth method = %+v", first)
	}
	if second.ID != "fake-terminal" || second.Name != "Fake terminal login" ||
		second.Description != "A sign-in that runs in a terminal; FakeAgents only advertises it." ||
		second.Type != "terminal" || len(second.Args) != 1 || second.Args[0] != "--fake-terminal-login" {
		t.Fatalf("second auth method = %+v", second)
	}

	res := sessionNew(t, h)
	if res.Error == nil || res.Error.Code != -32000 || res.Error.Message != "authentication required" {
		t.Fatalf("session/new = %+v, want -32000 authentication required", res.Error)
	}
}

// A3: authenticate with fake-login writes the auth file (signed-in\n, mode
// 0600) and session/new then succeeds.
func TestACPAuthenticateWritesAuthFile(t *testing.T) {
	authFile := filepath.Join(t.TempDir(), "auth")
	h := newAuthHarness(t, authFile)
	initialize(t, h)
	if res := sessionNew(t, h); res.Error == nil || res.Error.Code != -32000 {
		t.Fatalf("session/new before sign-in = %+v", res.Error)
	}

	res := authenticate(t, h, map[string]any{"methodId": "fake-login"})
	if res.Error != nil {
		t.Fatalf("authenticate: %+v", res.Error)
	}
	data, err := os.ReadFile(authFile)
	if err != nil {
		t.Fatalf("auth file: %v", err)
	}
	if string(data) != "signed-in\n" {
		t.Fatalf("auth file content = %q", data)
	}
	info, err := os.Stat(authFile)
	if err != nil {
		t.Fatal(err)
	}
	// Windows has no POSIX permission bits; os.WriteFile's mode is ignored.
	if runtime.GOOS != "windows" {
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Fatalf("auth file mode = %o, want 600", perm)
		}
	}
	h.newSession(t)
}

// A4: fake-terminal and unknown method ids are refused with invalid params
// and exact messages; neither creates the auth file.
func TestACPAuthenticateRejectsTerminalAndUnknown(t *testing.T) {
	authFile := filepath.Join(t.TempDir(), "auth")
	h := newAuthHarness(t, authFile)
	initialize(t, h)

	res := authenticate(t, h, map[string]any{"methodId": "fake-terminal"})
	if res.Error == nil || res.Error.Code != -32602 || res.Error.Message != "fake-terminal runs in a terminal" {
		t.Fatalf("fake-terminal = %+v", res.Error)
	}

	res = authenticate(t, h, map[string]any{"methodId": "bogus"})
	if res.Error == nil || res.Error.Code != -32602 || res.Error.Message != `unknown auth method "bogus"` {
		t.Fatalf("unknown method = %+v", res.Error)
	}

	res = authenticate(t, h, map[string]any{"methodId": 42})
	if res.Error == nil || res.Error.Code != -32602 {
		t.Fatalf("malformed params = %+v, want -32602", res.Error)
	}

	if _, err := os.Stat(authFile); !os.IsNotExist(err) {
		t.Fatalf("auth file exists after refused sign-ins: %v", err)
	}
}

// A5: logout removes the auth file — session/new is gated again — and a
// second logout with the file already gone still succeeds.
func TestACPLogoutClearsSignIn(t *testing.T) {
	authFile := filepath.Join(t.TempDir(), "auth")
	h := newAuthHarness(t, authFile)
	initialize(t, h)
	if res := authenticate(t, h, map[string]any{"methodId": "fake-login"}); res.Error != nil {
		t.Fatalf("authenticate: %+v", res.Error)
	}
	h.newSession(t)

	if res := logout(t, h); res.Error != nil {
		t.Fatalf("logout: %+v", res.Error)
	}
	if _, err := os.Stat(authFile); !os.IsNotExist(err) {
		t.Fatalf("auth file still exists after logout: %v", err)
	}
	if res := sessionNew(t, h); res.Error == nil || res.Error.Code != -32000 {
		t.Fatalf("session/new after logout = %+v, want -32000", res.Error)
	}
	if res := logout(t, h); res.Error != nil {
		t.Fatalf("second logout: %+v", res.Error)
	}
}

// A6: the file is the whole sign-in state — a file another process wrote
// lets session/new succeed without any authenticate call.
func TestACPExternalSignInFile(t *testing.T) {
	dir := t.TempDir()
	authFile := filepath.Join(dir, "auth")
	if err := os.WriteFile(authFile, []byte("signed-in\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h := newAuthHarness(t, authFile)
	initialize(t, h)
	h.newSession(t)
}
