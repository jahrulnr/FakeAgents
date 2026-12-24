package dialect

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jahrulnr/fakeagents/internal/config"
	"github.com/jahrulnr/fakeagents/internal/scenario"
)

func TestRegistryMatchesScenarioNames(t *testing.T) {
	var names []string
	for _, provider := range All() {
		names = append(names, provider.Name)
		if len(provider.Hosts) == 0 || len(provider.Sources) == 0 {
			t.Errorf("%s needs hosts and sources", provider.Name)
		}
		for _, route := range provider.Routes {
			if !scenario.ValidEndpoint(route.Endpoint) {
				t.Errorf("%s %s has unknown endpoint %q", provider.Name, route.Path, route.Endpoint)
			}
		}
	}
	if !slices.Equal(names, scenario.Dialects()) {
		t.Fatalf("scenario.Dialects() = %v, registry = %v", scenario.Dialects(), names)
	}
}

func TestConfigSchemaListsEveryDialect(t *testing.T) {
	raw, err := os.ReadFile("../../docs/config.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Defs struct {
			Match struct {
				Properties struct {
					Dialects struct {
						Items struct{ Enum []string }
					}
				}
			}
		} `json:"$defs"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	if got := schema.Defs.Match.Properties.Dialects.Items.Enum; !slices.Equal(got, scenario.Dialects()) {
		t.Fatalf("schema enum = %v", got)
	}
}

func TestPathsAndHosts(t *testing.T) {
	provider, path := FromPath("/dialects/venice/api/v1/video/queue")
	if provider != venice || path != "/api/v1/video/queue" || provider.Endpoint(path) != scenario.EndpointVideos {
		t.Fatalf("FromPath = %v %q", provider, path)
	}
	if got := xai.Endpoint("/v1/videos/abc"); got != scenario.EndpointVideo {
		t.Fatalf("wildcard endpoint = %q", got)
	}
	if venice.Endpoint(AssetPath+"x.mp4") != "" || venice.Endpoint("/api/v1/nope") != "" {
		t.Fatal("assets and unknown paths must have no endpoint")
	}
	if other, _ := FromPath("/dialects/unknown/v1/models"); other != nil {
		t.Fatal("unknown dialect resolved")
	}
	if NameFromPath("/v1/models") != "" {
		t.Fatal("native path resolved to a dialect")
	}
	if ForHost("API.venice.ai:443") != venice || ForHost("127.0.0.1:11110") != nil {
		t.Fatal("ForHost mismatch")
	}
}

func TestSchemaValidate(t *testing.T) {
	schema := &Schema{Fields: []Field{
		required(str("prompt")), between("n", Integer, 1, 4), enum("format", "png", "jpeg"),
		nullable(str("user")), {Name: "size", Type: String | Object}, boolean("flag"),
	}}
	closed := &Schema{Fields: schema.Fields, Closed: true}
	cases := []struct {
		name    string
		schema  *Schema
		policy  string
		body    map[string]any
		param   string
		code    string
		ignored []string
	}{
		{name: "valid", schema: schema, body: map[string]any{"prompt": "x", "n": 2.0, "user": nil, "size": map[string]any{}, "flag": true}},
		{name: "missing", schema: schema, body: map[string]any{}, param: "prompt", code: CodeMissing},
		{name: "blank", schema: schema, body: map[string]any{"prompt": "  "}, param: "prompt", code: CodeValue},
		{name: "null", schema: schema, body: map[string]any{"prompt": "x", "format": nil}, param: "format", code: CodeType},
		{name: "fraction", schema: schema, body: map[string]any{"prompt": "x", "n": 1.5}, param: "n", code: CodeType},
		{name: "range", schema: schema, body: map[string]any{"prompt": "x", "n": 5.0}, param: "n", code: CodeValue},
		{name: "enum", schema: schema, body: map[string]any{"prompt": "x", "format": "gif"}, param: "format", code: CodeValue},
		{name: "type", schema: schema, body: map[string]any{"prompt": "x", "size": 3.0}, param: "size", code: CodeType},
		{name: "open lists unknown", schema: schema, body: map[string]any{"prompt": "x", "b": 1.0, "a": 1.0}, ignored: []string{"a", "b"}},
		{name: "closed rejects unknown", schema: closed, body: map[string]any{"prompt": "x", "a": 1.0}, param: "a", code: CodeUnknown},
		{name: "policy reject", schema: schema, policy: UnknownReject, body: map[string]any{"prompt": "x", "a": 1.0}, param: "a", code: CodeUnknown},
		{name: "policy ignore", schema: closed, policy: UnknownIgnore, body: map[string]any{"prompt": "x", "a": 1.0}, ignored: []string{"a"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ignored, problem := tc.schema.Validate(tc.body, tc.policy)
			if problem == nil {
				if tc.code != "" {
					t.Fatal("expected a problem")
				}
			} else if problem.Param != tc.param || problem.Code != tc.code {
				t.Fatalf("problem = %+v", problem)
			}
			if !slices.Equal(ignored, tc.ignored) {
				t.Fatalf("ignored = %v", ignored)
			}
		})
	}
	if schema.FormValue("n", "3") != 3.0 || schema.FormValue("flag", "true") != true || schema.FormValue("prompt", "3") != "3" {
		t.Fatal("form values not converted")
	}
}

func TestFrame(t *testing.T) {
	for _, tc := range []struct {
		tier, ratio   string
		width, height int
	}{
		{"1k", "16:9", 1024, 576}, {"2K", "9:16", 1152, 2048}, {"1K", "auto", 1024, 1024}, {"", "19.5:9", 1024, 473},
	} {
		if width, height := frame(tc.tier, tc.ratio); width != tc.width || height != tc.height {
			t.Errorf("frame(%q, %q) = %dx%d", tc.tier, tc.ratio, width, height)
		}
	}
}

// The filters keep request state out of the shared registry.
func TestModelListsDoNotKeepState(t *testing.T) {
	models := config.Default().Models
	for i := range models {
		models[i] = models[i].WithDefaults()
	}
	route := func(path string) *Route {
		for i := range nanogpt.Routes {
			if nanogpt.Routes[i].Path == path {
				return &nanogpt.Routes[i]
			}
		}
		t.Fatal("missing route " + path)
		return nil
	}("/api/v1/audio-models")
	count := func(query map[string][]string) int {
		body, problem := route.Models(query, models)
		if problem != nil {
			t.Fatal(problem)
		}
		return len(body.(map[string]any)["data"].([]map[string]any))
	}
	all := count(nil)
	if stt := count(map[string][]string{"type": {"stt"}}); stt == 0 || stt >= all {
		t.Fatalf("stt = %d of %d", stt, all)
	}
	if again := count(nil); again != all {
		t.Fatalf("list shrank from %d to %d after a filtered request", all, again)
	}
}

func TestRejectStatus(t *testing.T) {
	for _, tc := range []struct {
		provider *Dialect
		code     string
		status   int
	}{{venice, CodeType, 400}, {xai, CodeType, 422}, {xai, CodeValue, 400}, {deepinfra, CodeValue, 422}} {
		if err := tc.provider.Reject(&Problem{Param: "n", Code: tc.code, Message: "bad"}); err.Status != tc.status || !strings.Contains(err.Message, "bad") {
			t.Errorf("%s %s = %+v", tc.provider.Name, tc.code, err)
		}
	}
}
