package config_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jahrulnr/fakeagents/internal/config"
	"github.com/jahrulnr/fakeagents/internal/scenario"
)

func TestDefaultIsValid(t *testing.T) {
	cfg := config.Default()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("default config must validate: %v", err)
	}
	if len(cfg.Models) == 0 {
		t.Fatal("expected default models")
	}
	if len(cfg.Scenarios) == 0 {
		t.Fatal("expected default scenarios")
	}
	if cfg.Server.Port != 11110 {
		t.Fatalf("unexpected port %d", cfg.Server.Port)
	}
}

func TestLoadJSONMergesDefaults(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	writeFile(t, path, `{"server":{"port":9999},"defaults":{"model":"custom-model"}}`)
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Server.Port != 9999 {
		t.Fatalf("port = %d", cfg.Server.Port)
	}
	if cfg.Defaults.Model != "custom-model" {
		t.Fatalf("model = %q", cfg.Defaults.Model)
	}
	if cfg.Server.Host != "127.0.0.1" {
		t.Fatalf("default host lost: %q", cfg.Server.Host)
	}
	if len(cfg.Models) == 0 || len(cfg.Scenarios) == 0 {
		t.Fatal("defaults were not merged")
	}
}

func TestLoadRejectsUnknownFields(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	writeFile(t, path, `{"server":{"porrt":9000}}`)
	if _, err := config.Load(path); err == nil {
		t.Fatal("expected unknown field error")
	}
}

func TestLoadJSONKeepsBooleanOptionsIndependent(t *testing.T) {
	cfg, err := config.LoadReader(strings.NewReader(`{
		"defaults": {"latency": {"enabled": false}},
		"debug": {"enabled": true, "headers": false}
	}`), "json")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Defaults.Latency.IsEnabled() || !cfg.Debug.IsEnabled() || *cfg.Debug.Headers {
		t.Fatalf("unexpected latency or debug settings: %+v %+v", cfg.Defaults.Latency, cfg.Debug)
	}
	if !cfg.Server.CORS.IsEnabled() || !cfg.Encryption.ValidateReplayEnabled() {
		t.Fatal("an omitted option lost its default")
	}
}

func TestLoadRejectsInvalidValues(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	writeFile(t, path, `{"server":{"port":70000}}`)
	if _, err := config.Load(path); err == nil || !strings.Contains(err.Error(), "port") {
		t.Fatalf("expected port validation error, got %v", err)
	}
}

func TestLoadYAML(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	writeFile(t, path, "server:\n  port: 8123\ndefaults:\n  model: yaml-model\n")
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("load yaml: %v", err)
	}
	if cfg.Server.Port != 8123 || cfg.Defaults.Model != "yaml-model" {
		t.Fatalf("unexpected config: %+v", cfg)
	}
}

func TestScenarioFilesAndFileReferences(t *testing.T) {
	dir := t.TempDir()
	mustMkdir(t, filepath.Join(dir, "scenarios"))
	writeFile(t, filepath.Join(dir, "prompt.txt"), "Hello {{ .UserMessage }}")
	writeFile(t, filepath.Join(dir, "scenarios", "billing.json"), `[
	  {"name":"custom-billing","match":{"triggers":["custom-billing"]},"respond":{"type":"error","error":{"preset":"billing"}}}
	]`)
	writeFile(t, filepath.Join(dir, "config.json"), `{
	  "scenario_files": ["scenarios/*.json"],
	  "templates": {"greeting": "@file:prompt.txt"},
	  "scenarios": [
	    {"name":"inline","respond":{"type":"text","text_template":"greeting"}}
	  ]
	}`)
	cfg, err := config.Load(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Templates["greeting"] != "Hello {{ .UserMessage }}" {
		t.Fatalf("file reference not resolved: %q", cfg.Templates["greeting"])
	}
	names := make(map[string]bool)
	for _, spec := range cfg.Scenarios {
		names[spec.Name] = true
	}
	if !names["inline"] || !names["custom-billing"] {
		t.Fatalf("custom scenarios missing: %v", names)
	}
}

func TestMissingFileReferenceFails(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "config.json"), `{"templates":{"x":"@file:missing.txt"}}`)
	if _, err := config.Load(filepath.Join(dir, "config.json")); err == nil {
		t.Fatal("expected missing file error")
	}
}

func TestSaveRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "fakeagents.json")
	cfg := config.Default()
	cfg.Server.Port = 9111
	cfg.Models[0].DefaultVoice = "saved-voice"
	if err := config.Save(path, cfg, "json"); err != nil {
		t.Fatalf("save: %v", err)
	}
	loaded, err := config.Load(path)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if loaded.Server.Port != 9111 {
		t.Fatalf("port = %d", loaded.Server.Port)
	}
	if loaded.Models[0].DefaultVoice != "saved-voice" {
		t.Fatalf("default voice = %q", loaded.Models[0].DefaultVoice)
	}
}

func TestModelDefaultVoiceLoadsFromYAML(t *testing.T) {
	cfg, err := config.LoadReader(strings.NewReader(`models:
  - id: fish-audio/s3-pro:free
    output_modalities: [speech]
    default_voice: fish-default
`), "yaml")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if got := cfg.Models[0].DefaultVoice; got != "fish-default" {
		t.Fatalf("default voice = %q", got)
	}
}

func TestRedacted(t *testing.T) {
	cfg := config.Default()
	cfg.Auth.Keys = []config.APIKey{{Key: "sk-super-secret-key"}}
	cfg.Encryption.Key = "secret-encryption-key"
	redacted := cfg.Redacted()
	if strings.Contains(redacted.Auth.Keys[0].Key, "super-secret") {
		t.Fatalf("auth key was not redacted: %s", redacted.Auth.Keys[0].Key)
	}
	if strings.Contains(redacted.Encryption.Key, "secret") {
		t.Fatalf("encryption key was not redacted: %s", redacted.Encryption.Key)
	}
	if cfg.Auth.Keys[0].Key != "sk-super-secret-key" {
		t.Fatal("redacted mutated the original config")
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func mustMkdir(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
}

func TestScenariosAreAdditive(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	writeFile(t, path, `{"scenarios":[{"name":"mine","respond":{"type":"text","text":"custom"}}]}`)
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	names := make(map[string]bool)
	for _, spec := range cfg.Scenarios {
		names[spec.Name] = true
	}
	if !names["mine"] {
		t.Fatal("custom scenario missing")
	}
	if !names["billing"] {
		t.Fatal("built-in scenario should remain available")
	}
}

func TestReplaceBuiltinScenarios(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	writeFile(t, path, `{
	  "replace_builtin_scenarios": true,
	  "scenarios": [{"name":"only","respond":{"type":"text","text":"custom"}}]
	}`)
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(cfg.Scenarios) != 1 || cfg.Scenarios[0].Name != "only" {
		t.Fatalf("scenarios = %+v", cfg.Scenarios)
	}
}

func TestReplaceBuiltinScenariosAloneClears(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	writeFile(t, path, `{"replace_builtin_scenarios": true}`)
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(cfg.Scenarios) != 0 {
		t.Fatalf("expected no scenarios, got %d", len(cfg.Scenarios))
	}
}

func TestMultipleJSONValuesRejected(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	writeFile(t, path, `{"server":{"port":9000}} {"server":{"port":9001}}`)
	if _, err := config.Load(path); err == nil {
		t.Fatal("expected multiple-value error")
	}
}

func TestRedactedMasksMCPSecrets(t *testing.T) {
	cfg := config.Default()
	cfg.Providers.ACP.MCP.Servers = []config.MCPServer{{
		Name:    "remote",
		Type:    "http",
		URL:     "https://mcp.example.com/mcp",
		Headers: map[string]string{"Authorization": "Bearer supersecret-token"},
		Env:     map[string]string{"API_KEY": "abcdefghijkl"},
	}}
	redacted := cfg.Redacted().Providers.ACP.MCP.Servers[0]
	if !strings.Contains(redacted.Headers["Authorization"], "***") {
		t.Fatalf("header was not redacted: %q", redacted.Headers["Authorization"])
	}
	if !strings.Contains(redacted.Env["API_KEY"], "***") {
		t.Fatalf("env value was not redacted: %q", redacted.Env["API_KEY"])
	}
	if cfg.Providers.ACP.MCP.Servers[0].Headers["Authorization"] != "Bearer supersecret-token" {
		t.Fatal("redaction mutated the original config")
	}
}

func TestMCPDefaults(t *testing.T) {
	cfg := config.Default()
	acp := cfg.Providers.ACP
	if !acp.MCPEnabled() {
		t.Fatal("MCP must be enabled by default")
	}
	if got := acp.MCPStartupTimeout(); got != 15*time.Second {
		t.Fatalf("startup timeout = %s", got)
	}
	if got := acp.MCPCallTimeout(); got != 60*time.Second {
		t.Fatalf("call timeout = %s", got)
	}
	if got := acp.MCPMaxTools(); got != 64 {
		t.Fatalf("max tools = %d", got)
	}
}

func TestMCPConfigValidation(t *testing.T) {
	for _, tc := range []struct {
		name    string
		json    string
		wantErr string
	}{
		{
			name:    "stdio needs a command",
			json:    `{"providers":{"acp":{"mcp":{"servers":[{"name":"docs"}]}}}}`,
			wantErr: "command is required",
		},
		{
			name:    "http needs a url",
			json:    `{"providers":{"acp":{"mcp":{"servers":[{"name":"docs","type":"http"}]}}}}`,
			wantErr: "url is required",
		},
		{
			name:    "unknown transport",
			json:    `{"providers":{"acp":{"mcp":{"servers":[{"name":"docs","type":"acp"}]}}}}`,
			wantErr: "type must be stdio, http, or sse",
		},
		{
			name:    "duplicate names",
			json:    `{"providers":{"acp":{"mcp":{"servers":[{"name":"docs","command":"x"},{"name":"docs","command":"y"}]}}}}`,
			wantErr: "duplicates",
		},
		{
			name:    "missing name",
			json:    `{"providers":{"acp":{"mcp":{"servers":[{"command":"x"}]}}}}`,
			wantErr: "name must not be empty",
		},
		{
			name:    "negative cap",
			json:    `{"providers":{"acp":{"mcp":{"max_tools":-1}}}}`,
			wantErr: "max_tools",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.json")
			writeFile(t, path, tc.json)
			_, err := config.Load(path)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected %q, got %v", tc.wantErr, err)
			}
		})
	}
}

func TestMCPConfigAcceptsDefaultAndConfigured(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	writeFile(t, path, `{"providers":{"acp":{"mcp":{"enabled":false,"servers":[{"name":"docs","command":"mcp-docs","args":["--stdio"],"env":{"TOKEN":"x"}}]}}}}`)
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Providers.ACP.MCPEnabled() {
		t.Fatal("enabled:false was ignored")
	}
	servers := cfg.Providers.ACP.MCP.Servers
	if len(servers) != 1 || servers[0].Transport() != "stdio" || servers[0].Env["TOKEN"] != "x" {
		t.Fatalf("servers = %+v", servers)
	}
}

func TestModelModalityDefaults(t *testing.T) {
	cfg, err := config.LoadReader(strings.NewReader(`{
		"models": [
			{"id":"plain"},
			{"id":"vision","capabilities":["vision"]},
			{"id":"image-cap","capabilities":["image"]},
			{"id":"embed-cap","capabilities":["embeddings"]}
		]
	}`), "json")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	models := map[string]config.Model{}
	for _, model := range cfg.Models {
		models[model.ID] = model
	}

	plain := models["plain"]
	if !slices.Equal(plain.InputModalities, []string{"text"}) || !slices.Equal(plain.OutputModalities, []string{"text"}) {
		t.Fatalf("plain modalities = %v -> %v", plain.InputModalities, plain.OutputModalities)
	}
	if !slices.Equal(plain.Endpoints, []string{scenario.EndpointChat, scenario.EndpointResponses, scenario.EndpointMessages}) {
		t.Fatalf("plain endpoints = %v", plain.Endpoints)
	}

	vision := models["vision"]
	if !slices.Equal(vision.InputModalities, []string{"text", "image"}) || !slices.Equal(vision.OutputModalities, []string{"text"}) {
		t.Fatalf("vision modalities = %v -> %v", vision.InputModalities, vision.OutputModalities)
	}

	image := models["image-cap"]
	if !slices.Equal(image.OutputModalities, []string{"image"}) || !slices.Equal(image.Endpoints, []string{scenario.EndpointImages}) {
		t.Fatalf("image modality/endpoints = %v %v", image.OutputModalities, image.Endpoints)
	}

	embed := models["embed-cap"]
	if !slices.Equal(embed.OutputModalities, []string{"embeddings"}) || !slices.Equal(embed.Endpoints, []string{scenario.EndpointEmbeddings}) || embed.Dimensions != 8 {
		t.Fatalf("embed metadata = %v %v dimensions %d", embed.OutputModalities, embed.Endpoints, embed.Dimensions)
	}
}

func TestModelExplicitModalityConfigWins(t *testing.T) {
	cfg, err := config.LoadReader(strings.NewReader(`{
		"models": [{
			"id":"explicit",
			"capabilities":["chat","vision"],
			"input_modalities":["audio"],
			"output_modalities":["video"],
			"endpoints":["videos"],
			"dimensions":12
		},{
			"id":"embed-explicit",
			"output_modalities":["embeddings"],
			"dimensions":20
		}]
	}`), "json")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	explicit := cfg.Models[0]
	if !slices.Equal(explicit.InputModalities, []string{"audio"}) || !slices.Equal(explicit.OutputModalities, []string{"video"}) ||
		!slices.Equal(explicit.Endpoints, []string{scenario.EndpointVideos}) || explicit.Dimensions != 12 {
		t.Fatalf("explicit model was overwritten: %+v", explicit)
	}
	if cfg.Models[1].Dimensions != 20 {
		t.Fatalf("explicit dimensions = %d", cfg.Models[1].Dimensions)
	}
	if !slices.Equal(cfg.Models[1].Endpoints, []string{scenario.EndpointEmbeddings}) {
		t.Fatalf("endpoints were not derived from explicit outputs: %v", cfg.Models[1].Endpoints)
	}
}

func TestModelModalityValidation(t *testing.T) {
	for _, tc := range []struct {
		name    string
		model   string
		wantErr string
	}{
		{"unknown input modality", `{"id":"x","input_modalities":["foo"]}`, `models[0].input_modalities contains unknown modality "foo"`},
		{"unknown output modality", `{"id":"x","output_modalities":["foo"]}`, `models[0].output_modalities contains unknown modality "foo"`},
		{"unknown endpoint", `{"id":"x","endpoints":["images.job"]}`, `models[0].endpoints contains unknown endpoint "images.job"`},
		{"negative dimensions", `{"id":"x","dimensions":-1}`, `models[0].dimensions must be >= 0`},
		{"embedding dimensions too large", `{"id":"x","output_modalities":["embeddings"],"dimensions":3073}`, `models[0].dimensions must be between 1 and 3072`},
		{"unknown provider", `{"id":"x","provider":"azure"}`, `models[0].provider must be openai, anthropic, both, all, or openrouter`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := config.LoadReader(strings.NewReader(`{"models":[`+tc.model+`]}`), "json")
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected %q, got %v", tc.wantErr, err)
			}
		})
	}
}

func TestOpenRouterProviderIsAcceptedButNotNative(t *testing.T) {
	cfg, err := config.LoadReader(strings.NewReader(`{"models":[{"id":"or-model","provider":"openrouter"}]}`), "json")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	model := cfg.Models[0]
	if model.AppliesTo("openai") || model.AppliesTo("anthropic") || model.AppliesTo("openrouter") {
		t.Fatalf("openrouter-only model must not apply to a native provider: %+v", model)
	}
}

func TestDefaultFixtureModelModalities(t *testing.T) {
	cfg, err := config.Load("")
	if err != nil {
		t.Fatalf("load defaults: %v", err)
	}
	if len(cfg.Models) != 17 {
		t.Fatalf("default model count = %d", len(cfg.Models))
	}
	models := map[string]config.Model{}
	for _, model := range cfg.Models {
		models[model.ID] = model
	}
	for id, want := range map[string]struct {
		input  []string
		output []string
	}{
		"fake-image":             {[]string{"text", "image"}, []string{"image"}},
		"fake-video":             {[]string{"text", "image"}, []string{"video"}},
		"fake-tts":               {[]string{"text"}, []string{"speech"}},
		"fish-audio/s3-pro:free": {[]string{"text"}, []string{"speech"}},
		"fake-stt":               {[]string{"audio"}, []string{"transcription"}},
		"fake-embed":             {[]string{"text"}, []string{"embeddings"}},
		"fake-embed-concept":     {[]string{"text"}, []string{"embeddings"}},
		"fake-rerank":            {[]string{"text"}, []string{"rerank"}},
		"fake-decide":            {[]string{"text", "image"}, []string{"decisions"}},
		"fake-extract":           {[]string{"text", "image"}, []string{"extraction"}},
		"fake-audio-chat":        {[]string{"text", "audio"}, []string{"text", "audio"}},
		"fake-music":             {[]string{"text", "image"}, []string{"text", "audio"}},
	} {
		model, ok := models[id]
		if !ok {
			t.Fatalf("fixture model %s missing", id)
		}
		if model.Provider != "openrouter" || model.OwnedBy != "fakeagents" || model.Created != 1700000000 {
			t.Fatalf("%s metadata = %+v", id, model)
		}
		if !slices.Equal(model.InputModalities, want.input) || !slices.Equal(model.OutputModalities, want.output) {
			t.Fatalf("%s modalities = %v -> %v", id, model.InputModalities, model.OutputModalities)
		}
	}
	if models["fake-embed"].Dimensions != 8 {
		t.Fatalf("fake-embed dimensions = %d", models["fake-embed"].Dimensions)
	}
	if models["fish-audio/s3-pro:free"].DefaultVoice != "fish-default" {
		t.Fatalf("fish default voice = %q", models["fish-audio/s3-pro:free"].DefaultVoice)
	}
	if models["fake-tts"].DefaultVoice != "" {
		t.Fatalf("fake-tts unexpectedly has a default voice: %q", models["fake-tts"].DefaultVoice)
	}
	if !slices.Equal(models["fake-decide"].Endpoints, []string{scenario.EndpointDecisions, scenario.EndpointSystemOne}) {
		t.Fatalf("fake-decide endpoints = %v", models["fake-decide"].Endpoints)
	}
	if !slices.Equal(models["fake-audio-chat"].Endpoints, []string{scenario.EndpointChat}) {
		t.Fatalf("fake-audio-chat endpoints = %v", models["fake-audio-chat"].Endpoints)
	}
	if !models["fake-music"].GeneratesMusic() || models["fake-music"].Pricing["request"] != "0.05" {
		t.Fatalf("fake-music must bill per request with no token price: %+v", models["fake-music"])
	}
	if models["fake-audio-chat"].GeneratesMusic() {
		t.Fatal("fake-audio-chat is token-priced chat audio, not music")
	}
	if !slices.Equal(models["fake-gpt-4o"].InputModalities, []string{"text", "image"}) ||
		!slices.Equal(models["fake-gpt-4o"].OutputModalities, []string{"text"}) {
		t.Fatalf("existing model was not normalized as text chat: %+v", models["fake-gpt-4o"])
	}
}

func TestScenarioEndpointValidationUsesCanonicalVocabulary(t *testing.T) {
	_, err := config.LoadReader(strings.NewReader(`{
		"scenarios":[{"name":"bad","match":{"endpoints":["images.job"]},"respond":{"type":"text","text":"x"}}]
	}`), "json")
	if err == nil || !strings.Contains(err.Error(), `unknown endpoint "images.job"`) {
		t.Fatalf("expected unknown endpoint error, got %v", err)
	}

	cfg, err := config.LoadReader(strings.NewReader(`{
		"scenarios":[{"name":"good","match":{"endpoints":["embeddings"]},"respond":{"type":"text","text":"x"}}]
	}`), "json")
	if err != nil {
		t.Fatalf("canonical OpenRouter endpoint must validate: %v", err)
	}
	if len(cfg.Scenarios) == 0 {
		t.Fatal("scenario missing")
	}
}

func TestEndpointPath(t *testing.T) {
	for endpoint, want := range map[string]string{
		scenario.EndpointChat:          "/api/v1/chat/completions",
		scenario.EndpointResponses:     "/api/v1/responses",
		scenario.EndpointMessages:      "/api/v1/messages",
		scenario.EndpointImages:        "/api/v1/images",
		scenario.EndpointVideos:        "/api/v1/videos",
		scenario.EndpointSpeech:        "/api/v1/audio/speech",
		scenario.EndpointTranscription: "/api/v1/audio/transcriptions",
		scenario.EndpointEmbeddings:    "/api/v1/embeddings",
		scenario.EndpointRerank:        "/api/v1/rerank",
		scenario.EndpointDecisions:     "/api/alpha/decisions",
		scenario.EndpointSystemOne:     "/api/v1/systemone",
		scenario.EndpointExtractions:   "/api/alpha/extractions",
	} {
		if got := config.EndpointPath(endpoint); got != want {
			t.Errorf("EndpointPath(%s) = %q, want %q", endpoint, got, want)
		}
	}
	for _, endpoint := range []string{scenario.EndpointModels, scenario.EndpointImagesContent, scenario.EndpointSpeechContent} {
		if got := config.EndpointPath(endpoint); got != "" {
			t.Fatalf("%s endpoint path = %q", endpoint, got)
		}
	}
}

func TestJobsConfigDefaultsAndValidation(t *testing.T) {
	cfg := config.Default()
	if cfg.Jobs.StepDelay.D() != 0 || cfg.Jobs.ExpiresAfter.D() != 24*time.Hour || cfg.Jobs.MaxEntries != 200 {
		t.Fatalf("default jobs config = %+v", cfg.Jobs)
	}

	loaded, err := config.LoadReader(strings.NewReader(`{
		"jobs":{"step_delay":"25ms","expires_after":"1h","max_entries":3},
		"media":{"video_file":"fixture.mp4"}
	}`), "json")
	if err != nil {
		t.Fatalf("load jobs config: %v", err)
	}
	if loaded.Jobs.StepDelay.D() != 25*time.Millisecond || loaded.Jobs.ExpiresAfter.D() != time.Hour || loaded.Jobs.MaxEntries != 3 {
		t.Fatalf("loaded jobs config = %+v", loaded.Jobs)
	}
	if loaded.Media.VideoFile != "fixture.mp4" {
		t.Fatalf("video file = %q", loaded.Media.VideoFile)
	}

	for name, document := range map[string]string{
		"negative step delay": `{"jobs":{"step_delay":"-1s"}}`,
		"negative expiry":     `{"jobs":{"expires_after":"-1s"}}`,
		"zero max entries":    `{"jobs":{"max_entries":0}}`,
	} {
		_, err := config.LoadReader(strings.NewReader(document), "json")
		if err == nil || !strings.Contains(err.Error(), "jobs.") {
			t.Fatalf("%s: expected jobs validation error, got %v", name, err)
		}
	}
}

func TestModalityServedTreatsJobRoutesAsBaseModalitySurfaces(t *testing.T) {
	model := config.Model{Endpoints: []string{scenario.EndpointImages}}
	for _, endpoint := range []string{scenario.EndpointImages, scenario.EndpointImagesJobs, scenario.EndpointImagesJob, scenario.EndpointImagesContent} {
		if !model.ModalityServed(endpoint) {
			t.Fatalf("images model does not serve %s", endpoint)
		}
	}
	if model.ModalityServed(scenario.EndpointVideos) {
		t.Fatal("images model unexpectedly serves videos")
	}
}

// kind_overrides keys may carry a * pattern for a server whose name changes
// per session: an exact key wins over a pattern, and among patterns the
// first in sorted key order does.
func TestACPKIndOverridePatterns(t *testing.T) {
	acp := config.ACP{KindOverrides: map[string]string{
		"browser_*__browser_navigate": "fetch",
		"browser_a*__browser_click":   "other",
		"srv_*__tool":                 "read",
		"srv_b*__tool":                "edit",
		"exact__tool":                 "think",
		"browser_ab12__navigate":      "search",
	}}
	for name, want := range map[string]string{
		// An exact key wins over a matching pattern.
		"browser_ab12__navigate": "search",
		// Among patterns the first in sorted key order wins:
		// "browser_*__browser_navigate" sorts before "browser_a*__browser_click".
		"browser_ax__browser_navigate": "fetch",
		"browser_ax__browser_click":    "other",
		// "srv_*__tool" sorts before "srv_b*__tool".
		"srv_b1__tool": "read",
		"srv_c1__tool": "read",
		"exact__tool":  "think",
		// No key or pattern matches.
		"other__tool": "",
	} {
		if got := acp.KindOverride(name); got != want {
			t.Fatalf("KindOverride(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestACPSessionsConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "c.yaml")
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte("providers:\n  acp:\n    sessions: "+body+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("{dir: kept, read: true, list: false}")
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	sessions := cfg.Providers.ACP.Sessions
	if sessions.Dir != filepath.Join(dir, "kept") || !sessions.On() || sessions.Offers("list") || !sessions.Offers("load") || !sessions.Offers("read") || sessions.Page() != 50 {
		t.Errorf("sessions = %+v", sessions)
	}
	if config.Default().Providers.ACP.Sessions.On() {
		t.Error("sessions are kept by default")
	}
	for body, want := range map[string]string{
		"{order: random}":        "sessions.order must be one of",
		"{cwd_filter: some}":     "sessions.cwd_filter must be one of",
		"{replay: never}":        "sessions.replay must be one of",
		"{generated: -1}":        "sessions.generated must be >= 0",
		"{list_delay: -1s}":      "sessions.list_delay must be >= 0",
		"{errors: {delete: no}}": "sessions.errors[delete]",
		"{enabled: true, finish_after_disconnect: true}": "finish_after_disconnect needs a dir",
	} {
		write(body)
		cfg, err := config.Load(path)
		if err == nil {
			err = cfg.Validate()
		}
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", body, err, want)
		}
	}
}
