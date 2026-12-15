package acp_test

import (
	"encoding/json"
	"path/filepath"
	"testing"
)

// newModelsHarness builds a harness whose agent reads
// FAKEAGENTS_ACP_MODELS at construction; "" means the variable is empty,
// which the agent treats exactly like unset.
func newModelsHarness(t *testing.T, models string) *harness {
	t.Helper()
	t.Setenv("FAKEAGENTS_ACP_MODELS", models)
	return newHarness(t, nil)
}

// configOption is the decoded shape of one session configOptions entry.
type configOption struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Category     string `json:"category"`
	Type         string `json:"type"`
	CurrentValue string `json:"currentValue"`
	Options      []struct {
		Value string `json:"value"`
		Name  string `json:"name"`
	} `json:"options"`
}

// sessionConfigOptions returns the configOptions of a successful
// session/new, failing the test on an error response.
func sessionConfigOptions(t *testing.T, h *harness) []configOption {
	t.Helper()
	res := sessionNew(t, h)
	if res.Error != nil {
		t.Fatalf("session/new error: %+v", res.Error)
	}
	var out struct {
		ConfigOptions []configOption `json:"configOptions"`
	}
	if err := json.Unmarshal(res.Result, &out); err != nil {
		t.Fatalf("session/new result: %v", err)
	}
	return out.ConfigOptions
}

func setConfigOption(t *testing.T, h *harness, sessionID, configID string, value any) *rpc {
	t.Helper()
	res, _ := h.client.call(t, "session/set_config_option", map[string]any{
		"sessionId": sessionID,
		"configId":  configID,
		"value":     value,
	})
	return res
}

// M1: without the variable session/new carries no configOptions key and
// session/set_config_option is method-not-found, as before.
func TestACPNoModelsByDefault(t *testing.T) {
	h := newModelsHarness(t, "")
	h.initialize(t, map[string]any{})
	res := sessionNew(t, h)
	if res.Error != nil {
		t.Fatalf("session/new: %+v", res.Error)
	}
	var raw map[string]any
	if err := json.Unmarshal(res.Result, &raw); err != nil {
		t.Fatal(err)
	}
	if _, ok := raw["configOptions"]; ok {
		t.Fatalf("configOptions present without FAKEAGENTS_ACP_MODELS: %s", res.Result)
	}
	sid := h.newSession(t)
	out := setConfigOption(t, h, sid, "model", "fake-a")
	if out.Error == nil || out.Error.Code != -32601 {
		t.Fatalf("set_config_option = %+v, want -32601", out.Error)
	}
}

// M2: the list is split on commas, trimmed, emptied entries dropped, and
// duplicates removed after the first — order preserved.
func TestACPModelsAdvertisedOnSessionNew(t *testing.T) {
	h := newModelsHarness(t, " fake-a, fake-b ,fake-a,")
	h.initialize(t, map[string]any{})
	opts := sessionConfigOptions(t, h)
	if len(opts) != 1 {
		t.Fatalf("configOptions = %+v, want exactly one", opts)
	}
	o := opts[0]
	if o.ID != "model" || o.Name != "Model" || o.Category != "model" || o.Type != "select" {
		t.Fatalf("option = %+v", o)
	}
	if o.CurrentValue != "fake-a" {
		t.Fatalf("currentValue = %q, want the first listed model", o.CurrentValue)
	}
	if len(o.Options) != 2 ||
		o.Options[0].Value != "fake-a" || o.Options[0].Name != "fake-a" ||
		o.Options[1].Value != "fake-b" || o.Options[1].Name != "fake-b" {
		t.Fatalf("options = %+v", o.Options)
	}
}

// M3: set_config_option switches the session's reported model and answers
// the updated configOptions; a new session starts at the first id again.
func TestACPSetConfigOptionSwitchesModel(t *testing.T) {
	h := newModelsHarness(t, "fake-a,fake-b")
	h.initialize(t, map[string]any{})
	sid := h.newSession(t)

	res := setConfigOption(t, h, sid, "model", "fake-b")
	if res.Error != nil {
		t.Fatalf("set_config_option: %+v", res.Error)
	}
	var out struct {
		ConfigOptions []configOption `json:"configOptions"`
	}
	if err := json.Unmarshal(res.Result, &out); err != nil {
		t.Fatalf("result: %v", err)
	}
	if len(out.ConfigOptions) != 1 || out.ConfigOptions[0].CurrentValue != "fake-b" {
		t.Fatalf("configOptions = %+v, want currentValue fake-b", out.ConfigOptions)
	}

	opts := sessionConfigOptions(t, h)
	if len(opts) != 1 || opts[0].CurrentValue != "fake-a" {
		t.Fatalf("new session currentValue = %+v, want fake-a", opts)
	}
}

// M4: an unlisted value, an unknown configId, and an unknown session each
// get their own error.
func TestACPSetConfigOptionRejects(t *testing.T) {
	h := newModelsHarness(t, "fake-a,fake-b")
	h.initialize(t, map[string]any{})
	sid := h.newSession(t)

	res := setConfigOption(t, h, sid, "model", "fake-z")
	if res.Error == nil || res.Error.Code != -32602 || res.Error.Message != `unknown model "fake-z"` {
		t.Fatalf("unknown model = %+v", res.Error)
	}

	res = setConfigOption(t, h, sid, "model", 42)
	if res.Error == nil || res.Error.Code != -32602 || res.Error.Message != `unknown model "42"` {
		t.Fatalf("non-string value = %+v", res.Error)
	}

	res = setConfigOption(t, h, sid, "mode", "fake-a")
	if res.Error == nil || res.Error.Code != -32602 || res.Error.Message != `unknown config option "mode"` {
		t.Fatalf("unknown configId = %+v", res.Error)
	}

	res = setConfigOption(t, h, "no-such-session", "model", "fake-a")
	if res.Error == nil || res.Error.Code != -32002 {
		t.Fatalf("unknown session = %+v, want -32002", res.Error)
	}
}

// M5: the auth gate still wins — with both variables set and no auth file,
// session/new answers -32000 before configOptions matter.
func TestACPAuthGatePrecedesModelOptions(t *testing.T) {
	t.Setenv("FAKEAGENTS_ACP_MODELS", "fake-a,fake-b")
	t.Setenv("FAKEAGENTS_ACP_AUTH_FILE", filepath.Join(t.TempDir(), "auth"))
	h := newHarness(t, nil)
	h.initialize(t, map[string]any{})
	res := sessionNew(t, h)
	if res.Error == nil || res.Error.Code != -32000 || res.Error.Message != "authentication required" {
		t.Fatalf("session/new = %+v, want -32000 authentication required", res.Error)
	}
}
