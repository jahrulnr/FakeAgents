package httpapi_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"io"
	"maps"
	"mime/multipart"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jahrulnr/fakeagents/internal/config"
	"github.com/jahrulnr/fakeagents/internal/dialect"
	"github.com/jahrulnr/fakeagents/internal/duration"
	"github.com/jahrulnr/fakeagents/internal/jsonpath"
	"github.com/jahrulnr/fakeagents/internal/scenario"
)

func (s *testServer) dialectList(t *testing.T, path, wrapper, key string) map[string]map[string]any {
	t.Helper()
	res, raw := s.get(t, "/dialects/"+path, nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("%s = %d: %s", path, res.StatusCode, raw)
	}
	var items []any
	if wrapper == "" {
		if err := json.Unmarshal(raw, &items); err != nil {
			t.Fatal(err)
		}
	} else {
		items, _ = decodeMap(t, raw)[wrapper].([]any)
	}
	out := map[string]map[string]any{}
	for _, item := range items {
		entry := item.(map[string]any)
		out[entry[key].(string)] = entry
	}
	return out
}

func lookup(t *testing.T, value any, path string) any {
	t.Helper()
	got, ok := jsonpath.Lookup(value.(map[string]any), path)
	if !ok {
		t.Fatalf("%s is missing in %v", path, value)
	}
	return got
}

// Each provider states the kind of a model somewhere else, or nowhere.
func TestDialectModelKinds(t *testing.T) {
	server := newServer(t, nil)
	for _, tc := range []struct {
		path, wrapper, key, field string
		chat, image, video        any // nil means the model must be absent
	}{
		{"vercel/v1/models", "data", "id", "type", "language", "image", "video"},
		{"aimlapi/v1/models", "data", "id", "type", "openai/chat-completions", "openai/image-generations", "internal/video-generations/submit"},
		{"deepinfra/v1/openai/models", "data", "id", "metadata.tags.0", "chat", "image-gen", "video-gen"},
		{"deepinfra/models/list", "", "model_name", "type", "text-generation", "text-to-image", "text-to-video"},
		{"electronhub/v1/models", "data", "id", "endpoints.0", "/v1/chat/completions", "/v1/images/generations", "/v1/videos/generations"},
		{"aihubmix/api/v1/models", "data", "model_id", "types", "llm", "image_generation", "video"},
		{"aihubmix/v1/models", "data", "id", "object", "model", "model", "model"},
		{"pollinations/v1/models", "data", "id", "output_modalities.0", "text", "image", "video"},
		{"kilo/api/v1/models", "data", "id", "architecture.output_modalities.0", "text", "image", "video"},
		{"requesty/v1/models", "data", "id", "supports_image_generation", false, true, nil},
		{"venice/api/v1/models", "data", "id", "type", "text", nil, nil},
		{"venice/api/v1/models?type=all", "data", "id", "type", "text", "image", "video"},
		{"venice/api/v1/models?type=video", "data", "id", "type", nil, nil, "video"},
		{"ppq/v1/models", "data", "id", "type", "chat", nil, nil},
		{"ppq/v1/models?type=image,video", "data", "id", "type", nil, "image", "video"},
		{"ppq/v1/models?type=all", "data", "id", "type", "chat", "image", "video"},
		{"nanogpt/api/v1/models", "data", "id", "object", "model", nil, nil},
		{"nanogpt/api/v1/image-models", "data", "id", "capabilities.image_generation", nil, true, nil},
		{"nanogpt/api/v1/video-models", "data", "id", "capabilities.video_generation", nil, nil, true},
		{"nanogpt/api/v1/images/models", "data", "id", "category", nil, "image", nil},
		{"xai/v1/models", "data", "id", "object", "model", "model", "model"},
		{"xai/v1/language-models", "models", "id", "output_modalities.0", "text", nil, nil},
		{"xai/v1/image-generation-models", "models", "id", "object", nil, "model", nil},
		{"xai/v1/video-generation-models", "models", "id", "output_modalities.0", nil, nil, "video"},
		{"siliconflow/v1/models", "data", "id", "object", "model", "model", "model"},
		{"siliconflow/v1/models?type=image", "data", "id", "object", nil, "model", nil},
		{"siliconflow/v1/models?sub_type=text-to-video", "data", "id", "object", nil, nil, "model"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			models := server.dialectList(t, tc.path, tc.wrapper, tc.key)
			for id, want := range map[string]any{"fake-gpt-4o": tc.chat, "fake-image": tc.image, "fake-video": tc.video} {
				entry, listed := models[id]
				if listed != (want != nil) {
					t.Errorf("%s listed = %v", id, listed)
				} else if listed && lookup(t, entry, tc.field) != want {
					t.Errorf("%s %s = %v, want %v", id, tc.field, lookup(t, entry, tc.field), want)
				}
			}
		})
	}
	if res, raw := server.get(t, "/dialects/venice/api/v1/models?type=nope", nil); res.StatusCode != http.StatusBadRequest {
		t.Errorf("unknown type = %d: %s", res.StatusCode, raw)
	}
	for _, entry := range server.dialectList(t, "siliconflow/v1/models", "data", "id") {
		if len(entry) != 4 {
			t.Errorf("siliconflow entry should not describe itself: %v", entry)
		}
	}
}

// These types break a client that decodes every list into one struct.
func TestDialectModelOddTypes(t *testing.T) {
	server := newServer(t, nil)
	models := server.dialectList(t, "kilo/api/gateway/models", "data", "id")
	if target := models["~fake-gpt-4o-latest"]["alias_target"]; target != "fake-gpt-4o" {
		t.Errorf("kilo alias_target = %#v", target)
	}
	if _, ok := models["fake-gpt-4o"]["alias_target"]; ok {
		t.Error("kilo ordinary entries carry no alias_target")
	}
	if value, ok := server.dialectList(t, "pollinations/v1/models", "data", "id")["fake-gpt-4o"]["capabilities"].([]any); !ok || len(value) == 0 {
		t.Error("pollinations capabilities must be an array")
	}
	if value, ok := server.dialectList(t, "requesty/v1/models", "data", "id")["fake-gpt-4o"]["pricing"].([]any); !ok || len(value) == 0 {
		t.Error("requesty pricing must be an array")
	}
	if value, ok := server.dialectList(t, "aihubmix/api/v1/models", "data", "model_id")["fake-gpt-4o"]["input_modalities"].(string); !ok || value != "text,image" {
		t.Errorf("aihubmix input_modalities = %#v", value)
	}
}

func decodeImage(t *testing.T, data []byte) (string, int, int) {
	t.Helper()
	info, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("decode image: %v", err)
	}
	return format, info.Width, info.Height
}

func TestDialectImages(t *testing.T) {
	server := newServer(t, nil)
	reference := map[string]any{"type": "image_url", "url": "https://example.com/a.png"}
	for _, tc := range []struct {
		name, path string
		body       map[string]any
		at         string // where the first image is
		count      string // path to the image array
		images     int
		format     string
		width      int
		height     int
	}{
		{"venice native", "venice/api/v1/image/generate", map[string]any{"format": "png", "width": 640, "height": 320, "variants": 2}, "images.0", "images", 2, "png", 640, 320},
		{"venice ratio", "venice/api/v1/image/generate", map[string]any{"format": "jpeg", "aspect_ratio": "16:9", "resolution": "1K"}, "images.0", "images", 1, "jpeg", 1024, 576},
		{"venice openai", "venice/api/v1/images/generations", map[string]any{"size": "512x512"}, "data.0.b64_json", "data", 1, "png", 512, 512},
		{"venice data url", "venice/api/v1/images/generations", map[string]any{"size": "512x512", "response_format": "url"}, "data.0.url", "data", 1, "png", 512, 512},
		{"xai", "xai/v1/images/generations", map[string]any{"aspect_ratio": "16:9", "n": 3}, "data.0.url", "data", 3, "jpeg", 1024, 576},
		{"xai edit", "xai/v1/images/edits", map[string]any{"image": reference, "response_format": "b64_json"}, "data.0.b64_json", "data", 1, "jpeg", 1024, 1024},
		{"xai multi edit", "xai/v1/images/edits", map[string]any{"images": []any{reference, reference}}, "data.0.url", "data", 1, "jpeg", 1024, 1024},
		{"deepinfra", "deepinfra/v1/openai/images/generations", map[string]any{"size": "256x128", "n": 2}, "data.0.b64_json", "data", 2, "png", 256, 128},
		{"deepinfra url", "deepinfra/v1/images/generations", map[string]any{"size": "256x128", "response_format": "url"}, "data.0.url", "data", 1, "png", 256, 128},
		{"nanogpt images", "nanogpt/api/v1/images", map[string]any{"resolution": "1k", "aspect_ratio": "3:2", "n": 1, "nImages": 2, "input_references": []any{"https://example.com/a.png"}}, "data.0.b64_json", "data", 2, "png", 1024, 683},
		{"nanogpt openai", "nanogpt/v1/images/generations", map[string]any{"size": "512x256", "response_format": "url"}, "data.0.url", "data", 1, "png", 512, 256},
		{"siliconflow", "siliconflow/v1/images/generations", map[string]any{"image_size": "512x1024", "batch_size": 2}, "images.0.url", "images", 2, "png", 512, 1024},
		{"byteplus tier", "byteplus/api/v3/images/generations", map[string]any{"size": "1K", "image": []any{"https://example.com/a.png"}}, "data.0.url", "data", 1, "jpeg", 1024, 1024},
		{"byteplus sequence", "byteplus/api/v3/images/generations", map[string]any{"size": "1280x720", "output_format": "png", "sequential_image_generation": "auto", "sequential_image_generation_options": map[string]any{"max_images": 3}}, "data.0.url", "data", 3, "png", 1280, 720},
		{"aimlapi", "aimlapi/v1/images/generations", map[string]any{"image_size": map[string]any{"width": 1440, "height": 1600}}, "data.0.url", "data", 1, "png", 1440, 1600},
		{"ppq", "ppq/v1/images/generations", map[string]any{"size": "16:9", "num_images": 2}, "data.0.url", "data", 2, "png", 1024, 576},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := map[string]any{"model": "fake-image", "prompt": "a small blue square"}
			maps.Copy(body, tc.body)
			res, raw := server.post(t, "/dialects/"+tc.path, body, nil)
			if res.StatusCode != http.StatusOK {
				t.Fatalf("status = %d: %s", res.StatusCode, raw)
			}
			if ignored := res.Header.Get("X-FakeAgents-Ignored-Fields"); ignored != "" {
				t.Errorf("documented fields reported as ignored: %s", ignored)
			}
			reply := decodeMap(t, raw)
			if images := lookup(t, reply, tc.count).([]any); len(images) != tc.images {
				t.Errorf("images = %d, want %d", len(images), tc.images)
			}
			value := lookup(t, reply, tc.at).(string)
			var data []byte
			if path, ok := strings.CutPrefix(value, server.http.URL); ok {
				res, data = server.get(t, path, nil)
				if res.StatusCode != http.StatusOK || res.Header.Get("Content-Type") != "image/"+tc.format {
					t.Fatalf("asset = %d %s", res.StatusCode, res.Header.Get("Content-Type"))
				}
			} else {
				_, encoded, found := strings.Cut(value, ";base64,")
				if !found {
					encoded = value
				}
				var err error
				if data, err = base64.StdEncoding.DecodeString(encoded); err != nil {
					t.Fatal(err)
				}
			}
			if format, width, height := decodeImage(t, data); format != tc.format || width != tc.width || height != tc.height {
				t.Errorf("image = %s %dx%d", format, width, height)
			}
		})
	}
}

func TestDialectVeniceBinaryAndWebP(t *testing.T) {
	server := newServer(t, nil)
	res, raw := server.post(t, "/dialects/venice/api/v1/image/edit", map[string]any{"image": "https://example.com/a.png", "prompt": "add a hat"}, nil)
	if format, _, _ := decodeImage(t, raw); res.Header.Get("Content-Type") != "image/png" || format != "png" {
		t.Fatalf("edit = %s %s", res.Header.Get("Content-Type"), format)
	}
	res, raw = server.post(t, "/dialects/venice/api/v1/image/generate", map[string]any{"model": "fake-image", "prompt": "x", "width": 300, "height": 200, "return_binary": true}, nil)
	if res.Header.Get("Content-Type") != "image/webp" || !bytes.HasPrefix(raw, []byte("RIFF")) || !bytes.Equal(raw[8:16], []byte("WEBPVP8L")) {
		t.Fatalf("webp = %s %x", res.Header.Get("Content-Type"), raw)
	}
	size := uint32(raw[21]) | uint32(raw[22])<<8 | uint32(raw[23])<<16 | uint32(raw[24])<<24
	if width, height := size&0x3fff+1, size>>14&0x3fff+1; width != 300 || height != 200 {
		t.Fatalf("webp size = %dx%d", width, height)
	}
}

func TestDialectRejections(t *testing.T) {
	server := newServer(t, nil)
	prompt := map[string]any{"model": "fake-image", "prompt": "x"}
	with := func(extra map[string]any) map[string]any {
		body := map[string]any{}
		for _, part := range []map[string]any{prompt, extra} {
			maps.Copy(body, part)
		}
		return body
	}
	for _, tc := range []struct {
		name, path string
		body       map[string]any
		status     int
		field      string
		want       any
	}{
		{"venice rejects unlisted", "venice/api/v1/images/generations", with(map[string]any{"aspect_ratio": "16:9"}), 400, "details._errors.0", "Unrecognized key(s) in object: 'aspect_ratio'"},
		{"venice native rejects size", "venice/api/v1/image/generate", with(map[string]any{"size": "1024x1024"}), 400, "error", "Unrecognized key(s) in object: 'size'"},
		{"venice one image", "venice/api/v1/images/generations", with(map[string]any{"n": 2}), 400, "details.n._errors.0", "n must be between 1 and 1"},
		{"venice width", "venice/api/v1/image/generate", with(map[string]any{"width": 2048}), 400, "details.width._errors.0", "width must be between 1 and 1280"},
		{"venice duration", "venice/api/v1/video/queue", with(nil), 400, "error", "duration is required"},
		{"xai type", "xai/v1/images/generations", with(map[string]any{"n": "2"}), 422, "code", "invalid_argument"},
		{"xai value", "xai/v1/images/generations", with(map[string]any{"resolution": "4k"}), 400, "error", "resolution must be one of 1k, 2k"},
		{"xai edit without image", "xai/v1/images/edits", with(nil), 400, "error", "image or images is required"},
		{"deepinfra", "deepinfra/v1/images/generations", with(map[string]any{"n": 9}), 422, "detail.0.loc.1", "n"},
		{"deepinfra missing", "deepinfra/v1/videos", map[string]any{"model": "fake-video"}, 422, "detail.0.type", "missing"},
		{"nanogpt model", "nanogpt/api/v1/images", map[string]any{"prompt": "x"}, 400, "code", "missing_model"},
		{"nanogpt conflict", "nanogpt/api/v1/images", with(map[string]any{"input_references": []any{"https://example.com/a.png"}, "imageDataUrl": "data:"}), 400, "error.code", "conflicting_image_inputs"},
		{"nanogpt references", "nanogpt/api/v1/images", with(map[string]any{"input_references": "https://example.com/a.png"}), 400, "error.code", "invalid_input_references"},
		{"nanogpt stream", "nanogpt/api/v1/images", with(map[string]any{"stream": true}), 400, "error.code", "unsupported_stream"},
		{"nanogpt numeric duration", "nanogpt/api/generate-video", with(map[string]any{"duration": 5}), 400, "error", 400.0},
		{"siliconflow", "siliconflow/v1/video/submit", with(map[string]any{"size": "1280x720"}), 400, "code", 20012.0},
		{"byteplus pixels", "byteplus/api/v3/images/generations", with(map[string]any{"size": "512x512"}), 400, "error.code", "InvalidParameter"},
		{"aimlapi", "aimlapi/v1/images/generations", with(map[string]any{"image_size": "1024x1024"}), 400, "statusCode", "400"},
		{"ppq", "ppq/v1/images/generations", with(map[string]any{"n": 5}), 400, "error.code", "invalid_parameter_value"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, raw := server.post(t, "/dialects/"+tc.path, tc.body, nil)
			if res.StatusCode != tc.status {
				t.Fatalf("status = %d: %s", res.StatusCode, raw)
			}
			if got := lookup(t, decodeMap(t, raw), tc.field); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("%s = %#v, want %#v", tc.field, got, tc.want)
			}
		})
	}
}

func TestDialectUnknownFieldPolicy(t *testing.T) {
	// SiliconFlow does not say what it does with size, so the request passes
	// with the default size and a header names the field that had no effect.
	body := map[string]any{"model": "fake-image", "prompt": "x", "size": "512x512", "n": 2}
	server := newServer(t, nil)
	res, raw := server.post(t, "/dialects/siliconflow/v1/images/generations", body, nil)
	if res.StatusCode != http.StatusOK || res.Header.Get("X-FakeAgents-Ignored-Fields") != "n%2Csize" {
		t.Fatalf("lenient = %d %q: %s", res.StatusCode, res.Header.Get("X-FakeAgents-Ignored-Fields"), raw)
	}
	if images := decodeMap(t, raw)["images"].([]any); len(images) != 1 {
		t.Fatalf("ignored n still produced %d images", len(images))
	}
	strict := newServer(t, func(cfg *config.Config) { cfg.Providers.Dialects.UnknownFields = "reject" })
	if res, raw = strict.post(t, "/dialects/siliconflow/v1/images/generations", body, nil); res.StatusCode != http.StatusBadRequest {
		t.Fatalf("strict = %d: %s", res.StatusCode, raw)
	}
	lenient := newServer(t, func(cfg *config.Config) { cfg.Providers.Dialects.UnknownFields = "ignore" })
	venice := map[string]any{"prompt": "x", "aspect_ratio": "16:9"}
	if res, raw = lenient.post(t, "/dialects/venice/api/v1/images/generations", venice, nil); res.StatusCode != http.StatusOK {
		t.Fatalf("ignore = %d: %s", res.StatusCode, raw)
	}
}

type videoDialect struct {
	name, submit, id string
	body             map[string]any
	accepted         int
	poll             func(id string) (string, string, map[string]any) // method, path, body
	status           string
	pending, running string
	done, failed     string
	runningCode      int
	url, failure     string
}

func getPoll(format string) func(string) (string, string, map[string]any) {
	return func(id string) (string, string, map[string]any) { return "GET", fmt.Sprintf(format, id), nil }
}

var videoDialects = []videoDialect{
	{name: "xai", submit: "/v1/videos/generations", id: "request_id", accepted: 200, poll: getPoll("/v1/videos/%s"),
		body: map[string]any{"duration": 6}, status: "status", pending: "pending", running: "pending", done: "done", failed: "failed", runningCode: 202, url: "video.url", failure: "error.message"},
	{name: "deepinfra", submit: "/v1/openai/videos", id: "id", accepted: 200, poll: getPoll("/v1/openai/videos/%s"),
		body: map[string]any{"seconds": 5}, status: "status", pending: "queued", running: "in_progress", done: "completed", failed: "failed", runningCode: 200, url: "data.0.url", failure: "error"},
	{name: "nanogpt", submit: "/api/generate-video", id: "runId", accepted: 202, poll: getPoll("/api/video/status?requestId=%s"),
		body: map[string]any{"duration": "5"}, status: "data.status", pending: "IN_QUEUE", running: "IN_PROGRESS", done: "COMPLETED", failed: "FAILED", runningCode: 200, url: "data.output.video.url", failure: "data.error"},
	{name: "siliconflow", submit: "/v1/video/submit", id: "requestId", accepted: 200,
		poll: func(id string) (string, string, map[string]any) {
			return "POST", "/v1/video/status", map[string]any{"requestId": id}
		},
		body:   map[string]any{"image_size": "1280x720"},
		status: "status", pending: "InQueue", running: "InProgress", done: "Succeed", failed: "Failed", runningCode: 200, url: "results.videos.0.url", failure: "reason"},
	{name: "aimlapi", submit: "/v2/video/generations", id: "id", accepted: 200, poll: getPoll("/v2/video/generations?generation_id=%s"),
		body: map[string]any{"duration": 5}, status: "status", pending: "queued", running: "generating", done: "completed", failed: "error", runningCode: 200, url: "video.url", failure: "error.message"},
	{name: "ppq", submit: "/v1/videos", id: "id", accepted: 202, poll: getPoll("/v1/videos/%s"),
		body: map[string]any{"duration": 5}, status: "status", pending: "pending", running: "processing", done: "completed", failed: "failed", runningCode: 202, url: "data.url", failure: "error.message"},
}

func (v videoDialect) start(t *testing.T, server *testServer) string {
	t.Helper()
	body := map[string]any{"model": "fake-video", "prompt": "a quiet harbour"}
	maps.Copy(body, v.body)
	res, raw := server.post(t, "/dialects/"+v.name+v.submit, body, nil)
	if res.StatusCode != v.accepted {
		t.Fatalf("submit = %d: %s", res.StatusCode, raw)
	}
	return lookup(t, decodeMap(t, raw), v.id).(string)
}

func (v videoDialect) read(t *testing.T, server *testServer, id string) (int, map[string]any) {
	t.Helper()
	method, path, body := v.poll(id)
	var res *http.Response
	var raw []byte
	if method == "GET" {
		res, raw = server.get(t, "/dialects/"+v.name+path, nil)
	} else {
		res, raw = server.post(t, "/dialects/"+v.name+path, body, nil)
	}
	var reply map[string]any
	_ = json.Unmarshal(raw, &reply)
	return res.StatusCode, reply
}

func TestDialectVideoLifecycle(t *testing.T) {
	for _, tc := range videoDialects {
		t.Run(tc.name, func(t *testing.T) {
			for _, step := range []struct {
				state, want string
				code        int
			}{{"pending", tc.pending, tc.runningCode}, {"in_progress", tc.running, tc.runningCode}} {
				server := newServer(t, jobScript(scenario.JobSpec{States: []string{step.state}}))
				if code, reply := tc.read(t, server, tc.start(t, server)); code != step.code || lookup(t, reply, tc.status) != step.want {
					t.Errorf("%s = %d %v", step.state, code, reply)
				}
			}
			server := newServer(t, nil)
			code, reply := tc.read(t, server, tc.start(t, server))
			if code != http.StatusOK || lookup(t, reply, tc.status) != tc.done {
				t.Fatalf("done = %d %v", code, reply)
			}
			path, ok := strings.CutPrefix(lookup(t, reply, tc.url).(string), server.http.URL)
			if !ok {
				t.Fatalf("url = %v", reply)
			}
			res, video := server.get(t, path, nil)
			if res.StatusCode != http.StatusOK || res.Header.Get("Content-Type") != "video/mp4" || !bytes.Contains(video[:16], []byte("ftyp")) {
				t.Errorf("asset = %d %s", res.StatusCode, res.Header.Get("Content-Type"))
			}

			server = newServer(t, jobScript(scenario.JobSpec{States: []string{"failed"}, Error: "simulated provider failure"}))
			code, reply = tc.read(t, server, tc.start(t, server))
			if code != http.StatusOK || lookup(t, reply, tc.status) != tc.failed || lookup(t, reply, tc.failure) != "simulated provider failure" {
				t.Errorf("failed = %d %v", code, reply)
			}
			if code, _ = tc.read(t, server, "nope"); code != http.StatusNotFound {
				t.Errorf("unknown job = %d", code)
			}

			expires := duration.Duration(time.Millisecond)
			server = newServer(t, jobScript(scenario.JobSpec{States: []string{"completed"}, ExpiresIn: &expires}))
			id := tc.start(t, server)
			_, reply = tc.read(t, server, id)
			time.Sleep(5 * time.Millisecond)
			path, _ = strings.CutPrefix(lookup(t, reply, tc.url).(string), server.http.URL)
			if res, _ = server.get(t, path, nil); res.StatusCode != http.StatusGone {
				t.Errorf("expired asset = %d", res.StatusCode)
			}
		})
	}
}

func jobScript(spec scenario.JobSpec) func(*config.Config) {
	return func(cfg *config.Config) {
		cfg.Scenarios = append(cfg.Scenarios, scenario.Spec{
			Name: "scripted-job", Match: scenario.Match{Endpoints: []string{scenario.EndpointVideos}},
			Respond: scenario.Respond{Job: &spec},
		})
	}
}

// Venice answers a finished poll with the file, so the client must branch on
// Content-Type before it decodes JSON.
func TestDialectVeniceVideo(t *testing.T) {
	queue := func(t *testing.T, server *testServer) map[string]any {
		t.Helper()
		res, raw := server.post(t, "/dialects/venice/api/v1/video/queue", map[string]any{"model": "fake-video", "prompt": "x", "duration": "5s"}, nil)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("queue = %d: %s", res.StatusCode, raw)
		}
		return decodeMap(t, raw)
	}
	server := newServer(t, func(cfg *config.Config) { cfg.Jobs.StepDelay = duration.Duration(40 * time.Millisecond) })
	job := queue(t, server)
	res, raw := server.post(t, "/dialects/venice/api/v1/video/retrieve", job, nil)
	if res.StatusCode != http.StatusOK || decodeMap(t, raw)["status"] != "PROCESSING" {
		t.Fatalf("processing = %d: %s", res.StatusCode, raw)
	}
	deadline := time.Now().Add(5 * time.Second)
	for res.Header.Get("Content-Type") != "video/mp4" {
		if time.Now().After(deadline) {
			t.Fatal("video never finished")
		}
		time.Sleep(10 * time.Millisecond)
		res, raw = server.post(t, "/dialects/venice/api/v1/video/retrieve", job, nil)
	}
	if !bytes.Contains(raw[:16], []byte("ftyp")) {
		t.Fatalf("not an mp4: %x", raw[:16])
	}
	if res, raw = server.post(t, "/dialects/venice/api/v1/video/complete", job, nil); decodeMap(t, raw)["success"] != true {
		t.Fatalf("complete = %d: %s", res.StatusCode, raw)
	}
	if res, raw = server.post(t, "/dialects/venice/api/v1/video/retrieve", job, nil); res.StatusCode != http.StatusNotFound {
		t.Fatalf("after complete = %d: %s", res.StatusCode, raw)
	}
	job["queue_id"] = "00000000-0000-0000-0000-000000000000"
	if res, raw = server.post(t, "/dialects/venice/api/v1/video/retrieve", job, nil); res.StatusCode != http.StatusBadRequest {
		t.Fatalf("foreign queue_id = %d: %s", res.StatusCode, raw)
	}

	server = newServer(t, nil)
	job = queue(t, server)
	job["delete_media_on_completion"] = true
	if res, _ = server.post(t, "/dialects/venice/api/v1/video/retrieve", job, nil); res.Header.Get("Content-Type") != "video/mp4" {
		t.Fatalf("delete on completion = %d", res.StatusCode)
	}
	if res, _ = server.post(t, "/dialects/venice/api/v1/video/retrieve", job, nil); res.StatusCode != http.StatusNotFound {
		t.Fatalf("second read = %d", res.StatusCode)
	}

	server = newServer(t, jobScript(scenario.JobSpec{States: []string{"failed"}, Error: "boom"}))
	if res, raw = server.post(t, "/dialects/venice/api/v1/video/retrieve", queue(t, server), nil); res.StatusCode != http.StatusInternalServerError || decodeMap(t, raw)["error"] != "boom" {
		t.Fatalf("failed = %d: %s", res.StatusCode, raw)
	}
}

// xAI accepts an invalid value and reports it when the job is polled.
func TestDialectXAIInvalidVideoFailsLater(t *testing.T) {
	server := newServer(t, nil)
	for _, body := range []map[string]any{{"model": "fake-video"}, {"model": "fake-video", "prompt": "x", "duration": 60}} {
		res, raw := server.post(t, "/dialects/xai/v1/videos/generations", body, nil)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("submit = %d: %s", res.StatusCode, raw)
		}
		_, raw = server.get(t, "/dialects/xai/v1/videos/"+decodeMap(t, raw)["request_id"].(string), nil)
		if reply := decodeMap(t, raw); reply["status"] != "failed" || lookup(t, reply, "error.code") != "invalid_argument" {
			t.Fatalf("poll = %s", raw)
		}
	}
	if res, raw := server.post(t, "/dialects/xai/v1/videos/generations", map[string]any{"prompt": 3}, nil); res.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("wrong type = %d: %s", res.StatusCode, raw)
	}
}

func TestDialectMultipart(t *testing.T) {
	server := newServer(t, nil)
	send := func(path string) (*http.Response, []byte) {
		var body bytes.Buffer
		form := multipart.NewWriter(&body)
		file, _ := form.CreateFormFile("image", "a.png")
		_, _ = file.Write([]byte("png"))
		_ = form.WriteField("prompt", "add a hat")
		_ = form.WriteField("model", "fake-image")
		_ = form.Close()
		res, err := server.http.Client().Post(server.http.URL+"/dialects/"+path, form.FormDataContentType(), &body)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		raw, _ := io.ReadAll(res.Body)
		return res, raw
	}
	if res, raw := send("venice/api/v1/image/edit"); res.StatusCode != http.StatusOK {
		t.Errorf("venice = %d: %s", res.StatusCode, raw)
	}
	if res, raw := send("ppq/v1/images/edits"); res.StatusCode != http.StatusOK || lookup(t, decodeMap(t, raw), "data.0.b64_json") == "" {
		t.Errorf("ppq = %d", res.StatusCode)
	}
	if res, raw := send("xai/v1/images/edits"); res.StatusCode != http.StatusUnsupportedMediaType {
		t.Errorf("xai = %d: %s", res.StatusCode, raw)
	}
}

func TestDialectScenariosAndMiddleware(t *testing.T) {
	server := newServer(t, func(cfg *config.Config) {
		cfg.Auth.Mode = "required"
		cfg.Auth.Keys = []config.APIKey{{Key: "good-key"}}
		cfg.Scenarios = append(cfg.Scenarios, scenario.Spec{
			Name: "venice-only", Match: scenario.Match{Dialects: []string{"venice"}, Endpoints: []string{scenario.EndpointImages}},
			Respond: scenario.Respond{Type: scenario.TypeError, Error: &scenario.ErrorSpec{Preset: "billing"}},
		})
	})
	key := map[string]string{"Authorization": "Bearer good-key"}
	body := map[string]any{"model": "fake-image", "prompt": "x"}

	res, raw := server.post(t, "/dialects/venice/api/v1/images/generations", body, key)
	if _, ok := decodeMap(t, raw)["error"].(string); res.StatusCode != http.StatusPaymentRequired || !ok {
		t.Errorf("venice billing = %d: %s", res.StatusCode, raw)
	}
	if res, raw = server.post(t, "/dialects/deepinfra/v1/images/generations", body, key); res.StatusCode != http.StatusOK {
		t.Errorf("deepinfra = %d: %s", res.StatusCode, raw)
	}
	// Authentication failures use the provider's body, not OpenAI's.
	res, raw = server.post(t, "/dialects/siliconflow/v1/images/generations", body, nil)
	if res.StatusCode != http.StatusUnauthorized || strings.TrimSpace(string(raw)) != `"Invalid token"` {
		t.Errorf("siliconflow auth = %d: %s", res.StatusCode, raw)
	}
	// NanoGPT accepts x-api-key; it must not turn the request into Anthropic's.
	if res, raw = server.get(t, "/dialects/nanogpt/api/v1/image-models", map[string]string{"x-api-key": "good-key"}); res.StatusCode != http.StatusOK {
		t.Errorf("nanogpt x-api-key = %d: %s", res.StatusCode, raw)
	}
	// Result URLs are self-contained.
	_, raw = server.post(t, "/dialects/siliconflow/v1/images/generations", body, key)
	path, _ := strings.CutPrefix(lookup(t, decodeMap(t, raw), "images.0.url").(string), server.http.URL)
	if res, _ = server.get(t, path, nil); res.StatusCode != http.StatusOK {
		t.Errorf("asset without a key = %d", res.StatusCode)
	}
	if res, _ = server.get(t, strings.Replace(path, "siliconflow", "venice", 1), nil); res.StatusCode != http.StatusNotFound {
		t.Errorf("asset through another dialect = %d", res.StatusCode)
	}
	if res, raw = server.post(t, "/dialects/venice/api/v1/chat/completions", map[string]any{
		"model": "fake-gpt-4o", "messages": []any{map[string]any{"role": "user", "content": "hi"}},
	}, key); res.StatusCode != http.StatusOK {
		t.Errorf("chat = %d: %s", res.StatusCode, raw)
	}
}

func TestDialectHostRouting(t *testing.T) {
	ask := func(server *testServer, method, path string, body io.Reader) (*http.Response, map[string]any) {
		request, err := http.NewRequest(method, server.http.URL+path, body)
		if err != nil {
			t.Fatal(err)
		}
		request.Host = "api.venice.ai"
		res, err := server.http.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		raw, _ := io.ReadAll(res.Body)
		return res, decodeMap(t, raw)
	}
	server := newServer(t, func(cfg *config.Config) { cfg.Providers.Dialects.RouteByHost = true })
	if _, reply := ask(server, "GET", "/api/v1/models?type=image", nil); reply["type"] != "image" {
		t.Errorf("venice list = %v", reply)
	}
	if res, reply := ask(server, "POST", "/api/v1/images/generations", strings.NewReader(`{"prompt":"x","aspect_ratio":"1:1"}`)); res.StatusCode != 400 || reply["details"] == nil {
		t.Errorf("venice image = %d %v", res.StatusCode, reply)
	}
	// Off by default: the same request keeps reaching the OpenRouter catalog.
	if _, reply := ask(newServer(t, nil), "GET", "/api/v1/models", nil); reply["total_count"] == nil {
		t.Errorf("default routing changed: %v", reply)
	}
}

func TestDialectsDebugEndpoint(t *testing.T) {
	server := newServer(t, nil)
	_, raw := server.get(t, "/_fakeagents/dialects", nil)
	var names []string
	for _, item := range decodeMap(t, raw)["data"].([]any) {
		names = append(names, item.(map[string]any)["name"].(string))
	}
	if !slices.Equal(names, scenario.Dialects()) || len(names) != len(dialect.All()) {
		t.Fatalf("dialects = %v", names)
	}
}
