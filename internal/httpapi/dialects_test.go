package httpapi_test

import (
	"bytes"
	"cmp"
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
		{"mistral/v1/models", "data", "id", "capabilities.completion_chat", true, nil, nil},
		{"deepseek/models", "data", "id", "output_modalities.0", "text", nil, nil},
		{"meta/v1/models", "data", "id", "object", "model", "model", "model"},
		{"minimax/v1/models", "data", "id", "object", "model", nil, nil},
		{"moonshot/v1/models", "data", "id", "supports_image_in", true, nil, nil},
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
		{"zai", "zai/api/paas/v4/images/generations", map[string]any{"size": "1568x1056", "quality": "standard"}, "data.0.url", "data", 1, "png", 1568, 1056},
		{"meta", "meta/v1/images/generations", map[string]any{"size": "1000x600", "n": 2, "output_format": "png"}, "data.0.b64_json", "data", 2, "png", 1000, 600},
		{"meta edit", "meta/v1/images/edits", map[string]any{"images": []any{map[string]any{"file_id": "file-1"}}, "output_format": "jpeg"}, "data.0.b64_json", "data", 1, "jpeg", 1600, 1600},
		{"minimax", "minimax/v1/image_generation", map[string]any{"aspect_ratio": "16:9", "n": 3, "width": 512, "height": 512}, "data.image_urls.0", "data.image_urls", 3, "jpeg", 1280, 720},
		{"minimax pixels", "minimax/v1/image_generation", map[string]any{"width": 512, "height": 768, "response_format": "base64"}, "data.image_base64.0", "data.image_base64", 1, "jpeg", 512, 768},
		{"minimax h3", "minimax/v1/images/generations", map[string]any{"area": "1K", "aspect_ratio": "2:1", "output_format": "jpg"}, "data.0.url", "data", 1, "jpeg", 1440, 736},
		{"minimax h3 documented area", "minimax/v1/images/generations", map[string]any{"area": "2K", "aspect_ratio": "16:9", "output_format": "png"}, "data.0.url", "data", 1, "png", 2720, 1536},
		{"minimax edit", "minimax/v1/images/edits", map[string]any{"images": []any{map[string]any{"image_url": "https://example.com/a.png"}}, "size": "1024x1024", "response_format": "b64_json", "n": 2}, "data.0.b64_json", "data", 2, "jpeg", 1024, 1024},
		{"venice hint", "venice/api/v1/image/generate", map[string]any{"format": "png", "width": 3000, "height": 1700}, "images.0", "images", 1, "png", 2048, 1152},
		{"venice largest", "venice/api/v1/image/generate", map[string]any{"format": "jpeg", "width": 2300, "height": 4096}, "images.0", "images", 1, "jpeg", 2304, 4096},
		{"zai wide", "zai/api/paas/v4/images/generations", map[string]any{"size": "1728x960"}, "data.0.url", "data", 1, "png", 1728, 960},
		{"zai tall", "zai/api/paas/v4/images/generations", map[string]any{"size": "960x1728"}, "data.0.url", "data", 1, "png", 960, 1728},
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
		{"venice width", "venice/api/v1/image/generate", with(map[string]any{"width": 4097}), 400, "details.width._errors.0", "width must be between 1 and 4096"},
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
		{"mistral missing", "mistral/v1/conversations", map[string]any{"model": "fake-image"}, 422, "detail.0.loc.1", "inputs"},
		{"mistral without tool", "mistral/v1/conversations", map[string]any{"inputs": "x"}, 422, "detail.0.loc.1", "tools"},
		{"zai missing", "zai/api/paas/v4/images/generations", map[string]any{"model": "fake-image"}, 400, "error.code", "1213"},
		{"zai size", "zai/api/paas/v4/images/generations", with(map[string]any{"size": "1000x1000"}), 400, "error.code", "1214"},
		{"zai fps", "zai/api/paas/v4/videos/generations", with(map[string]any{"fps": 24}), 400, "error.code", "1214"},
		{"zai last frame", "zai/api/paas/v4/videos/generations", with(map[string]any{"image_url": []any{"a", "b"}, "quality": "quality"}), 400, "error.code", "1214"},
		{"zai task", "zai/api/paas/v4/async/images/generations", with(map[string]any{"quality": "standard"}), 400, "error.code", "1214"},
		{"meta unlisted", "meta/v1/images/generations", with(map[string]any{"seed": 1}), 400, "error.param", "seed"},
		{"meta url", "meta/v1/images/generations", with(map[string]any{"response_format": "url"}), 400, "error.param", "response_format"},
		{"meta ratio as size", "meta/v1/images/generations", with(map[string]any{"size": "16x9"}), 400, "error.param", "size"},
		{"meta edit", "meta/v1/images/edits", with(nil), 400, "error.param", "images"},
		{"meta seconds", "meta/v1/videos", with(map[string]any{"seconds": "10"}), 400, "error.param", "seconds"},
		{"meta tag", "meta/v1/videos", map[string]any{"model": "fake-video", "prompt": "move @Image2", "reference_images": []any{map[string]any{"file_id": "a"}}}, 400, "error.param", "prompt"},
		{"minimax in a 200", "minimax/v1/image_generation", with(map[string]any{"n": 10}), 200, "base_resp.status_code", 2013.0},
		{"minimax lone width", "minimax/v1/image_generation", with(map[string]any{"width": 512}), 200, "base_resp.status_code", 2013.0},
		{"minimax h3", "minimax/v1/images/generations", with(map[string]any{"size": "1024x1024", "area": "1K"}), 400, "error.http_code", "400"},
		{"minimax edit without image", "minimax/v1/images/edits", with(nil), 400, "error.message", "images is required (2013)"},
		{"minimax mask", "minimax/v1/images/edits", with(map[string]any{"mask": "a"}), 400, "error.message", "mask is not supported (2013)"},
		{"minimax base64 area", "minimax/v1/images/generations", with(map[string]any{"response_format": "b64_json", "n": 5}), 400, "error.type", "bad_request_error"},
		{"mistral voice", "mistral/v1/audio/speech", map[string]any{"input": "hi"}, 400, "message", "Either ref_audio or voice must be provided."},
		{"mistral language", "mistral/v1/audio/speech", map[string]any{"input": "hi", "voice_id": "v", "language": "en-GB"}, 400, "param", "language"},
		{"mistral input", "mistral/v1/audio/speech", map[string]any{"voice_id": "v"}, 422, "detail.0.loc.1", "input"},
		{"minimax long 1080P", "minimax/v1/video_generation", with(map[string]any{"duration": 10, "resolution": "1080P"}), 200, "base_resp.status_code", 2013.0},
		{"minimax adaptive text", "minimax/v2/video_generation", map[string]any{"model": "fake-video", "content": []any{map[string]any{"type": "text", "text": "x"}}, "resolution": "768P", "duration": 5}, 400, "error.type", "bad_request_error"},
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
	url, failure     string // failure is empty where the provider gives no reason
	missing          int    // status for an unknown job; zero means 404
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
	{name: "zai", submit: "/api/paas/v4/videos/generations", id: "id", accepted: 200, poll: getPoll("/api/paas/v4/async-result/%s"), missing: 400,
		body: map[string]any{"duration": 5}, status: "task_status", pending: "PROCESSING", running: "PROCESSING", done: "SUCCESS", failed: "FAIL", runningCode: 200, url: "video_result.0.url"},
	{name: "minimax", submit: "/v2/video_generation", id: "task_id", accepted: 200, poll: getPoll("/v2/query/video_generation/%s"), missing: 400,
		body:   map[string]any{"content": []any{map[string]any{"type": "text", "text": "a quiet harbour"}}, "resolution": "768P", "duration": 6, "ratio": "16:9"},
		status: "task.status", pending: "queued", running: "running", done: "succeeded", failed: "failed", runningCode: 200, url: "task.content.url", failure: "task.error.message"},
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
			if code != http.StatusOK || lookup(t, reply, tc.status) != tc.failed || tc.failure != "" && lookup(t, reply, tc.failure) != "simulated provider failure" {
				t.Errorf("failed = %d %v", code, reply)
			}
			if code, _ = tc.read(t, server, "nope"); code != cmp.Or(tc.missing, http.StatusNotFound) {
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
	if res, raw := send("meta/v1/images/edits"); res.StatusCode != http.StatusOK || lookup(t, decodeMap(t, raw), "output_format") != "webp" {
		t.Errorf("meta = %d: %s", res.StatusCode, raw)
	}
	if res, raw := send("minimax/v1/images/edits"); res.StatusCode != http.StatusOK || lookup(t, decodeMap(t, raw), "output_format") != "jpeg" {
		t.Errorf("minimax = %d: %s", res.StatusCode, raw)
	}
	if res, raw := send("meta/v1/videos"); res.StatusCode != http.StatusUnsupportedMediaType {
		t.Errorf("meta video = %d: %s", res.StatusCode, raw)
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

// Mistral returns a file id from a conversation, and the file needs the key.
func TestDialectMistralImage(t *testing.T) {
	server := newServer(t, func(cfg *config.Config) {
		cfg.Auth.Mode = "required"
		cfg.Auth.Keys = []config.APIKey{{Key: "good-key"}}
	})
	key := map[string]string{"Authorization": "Bearer good-key"}
	for _, body := range []map[string]any{
		{"model": "fake-image", "inputs": "an orange cat", "tools": []any{map[string]any{"type": "image_generation"}}},
		{"agent_id": "ag_1", "stream": false, "inputs": []any{map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": "an orange cat"}}}}},
	} {
		res, raw := server.post(t, "/dialects/mistral/v1/conversations", body, key)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("conversation = %d: %s", res.StatusCode, raw)
		}
		path := "/dialects/mistral/v1/files/" + lookup(t, decodeMap(t, raw), "outputs.1.content.1.file_id").(string) + "/content"
		if res, raw = server.get(t, path, key); res.StatusCode != http.StatusOK {
			t.Fatalf("file = %d: %s", res.StatusCode, raw)
		}
		if format, width, height := decodeImage(t, raw); format != "png" || width != 1024 || height != 1024 {
			t.Errorf("file = %s %dx%d", format, width, height)
		}
		if res, raw = server.get(t, path, nil); res.StatusCode != http.StatusUnauthorized || decodeMap(t, raw)["detail"] == nil {
			t.Errorf("file without a key = %d: %s", res.StatusCode, raw)
		}
	}
}

// Z.ai polls images and videos at one path and tells them apart by field name.
func TestDialectZaiAsyncImageAndCover(t *testing.T) {
	server := newServer(t, nil)
	poll := func(submit string, body map[string]any) map[string]any {
		t.Helper()
		res, raw := server.post(t, "/dialects/zai/api/paas/v4/"+submit, body, nil)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("%s = %d: %s", submit, res.StatusCode, raw)
		}
		_, raw = server.get(t, "/dialects/zai/api/paas/v4/async-result/"+decodeMap(t, raw)["id"].(string), nil)
		return decodeMap(t, raw)
	}
	asset := func(value any) []byte {
		t.Helper()
		path, _ := strings.CutPrefix(value.(string), server.http.URL)
		res, raw := server.get(t, path, nil)
		if res.StatusCode != http.StatusOK || res.Header.Get("Content-Type") != "image/png" {
			t.Fatalf("asset = %d %s", res.StatusCode, res.Header.Get("Content-Type"))
		}
		return raw
	}
	reply := poll("async/images/generations", map[string]any{"model": "fake-image", "prompt": "x", "size": "1024x1056"})
	if _, width, height := decodeImage(t, asset(lookup(t, reply, "image_result.0.url"))); width != 1024 || height != 1056 || reply["video_result"] != nil {
		t.Errorf("image task = %v", reply)
	}
	reply = poll("videos/generations", map[string]any{"model": "fake-video", "prompt": "x", "request_id": "request-1"})
	decodeImage(t, asset(lookup(t, reply, "video_result.0.cover_image_url")))
	if reply["request_id"] != "request-1" || reply["image_result"] != nil {
		t.Errorf("video task = %v", reply)
	}
	// A synchronous image is a file, not a task.
	_, raw := server.post(t, "/dialects/zai/api/paas/v4/images/generations", map[string]any{"model": "fake-image", "prompt": "x"}, nil)
	url := lookup(t, decodeMap(t, raw), "data.0.url").(string)
	id := strings.TrimSuffix(url[strings.LastIndex(url, "/")+1:], ".png?index=0")
	if res, _ := server.get(t, "/dialects/zai/api/paas/v4/async-result/"+id, nil); res.StatusCode != http.StatusBadRequest {
		t.Errorf("polling a synchronous image = %d", res.StatusCode)
	}
}

func TestDialectMetaVideo(t *testing.T) {
	server := newServer(t, nil)
	body := map[string]any{"model": "fake-video", "prompt": "move @Image1", "reference_images": []any{map[string]any{"file_id": "a"}}, "ratio": "9:16", "duration": 12}
	res, raw := server.post(t, "/dialects/meta/v1/videos", body, nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("submit = %d: %s", res.StatusCode, raw)
	}
	path := "/dialects/meta/v1/videos/" + decodeMap(t, raw)["id"].(string)
	_, raw = server.get(t, path, nil)
	if reply := decodeMap(t, raw); reply["status"] != "completed" || reply["size"] != "720x1280" || reply["seconds"] != "12" || reply["progress"] != 100.0 {
		t.Errorf("poll = %s", raw)
	}
	if res, raw = server.get(t, path+"/content", nil); res.Header.Get("Content-Type") != "video/mp4" || !bytes.Contains(raw[:16], []byte("ftyp")) {
		t.Errorf("content = %d %s", res.StatusCode, res.Header.Get("Content-Type"))
	}
	server = newServer(t, jobScript(scenario.JobSpec{States: []string{"failed"}, Error: "boom"}))
	_, raw = server.post(t, "/dialects/meta/v1/videos", body, nil)
	_, raw = server.get(t, "/dialects/meta/v1/videos/"+decodeMap(t, raw)["id"].(string), nil)
	if reply := decodeMap(t, raw); reply["status"] != "failed" || lookup(t, reply, "error.message") != "boom" {
		t.Errorf("failed = %s", raw)
	}
}

// The older MiniMax flow takes three requests and never leaves HTTP 200.
func TestDialectMinimaxFileVideo(t *testing.T) {
	server := newServer(t, func(cfg *config.Config) {
		cfg.Scenarios = append(cfg.Scenarios, scenario.Spec{
			Name: "broke", Match: scenario.Match{Dialects: []string{"minimax"}, UserRegex: "no credit"},
			Respond: scenario.Respond{Type: scenario.TypeError, Error: &scenario.ErrorSpec{Preset: "billing"}},
		})
	})
	const base = "/dialects/minimax/v1/"
	get := func(path string) map[string]any {
		t.Helper()
		res, raw := server.get(t, base+path, nil)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("%s = %d: %s", path, res.StatusCode, raw)
		}
		return decodeMap(t, raw)
	}
	_, raw := server.post(t, base+"video_generation", map[string]any{"model": "fake-video", "prompt": "x", "resolution": "1080P"}, nil)
	task := decodeMap(t, raw)["task_id"].(string)
	reply := get("query/video_generation?task_id=" + task)
	if reply["status"] != "Success" || reply["video_width"] != 1920.0 {
		t.Fatalf("query = %v", reply)
	}
	file := reply["file_id"].(string)
	reply = get("files/retrieve?file_id=" + file)
	if id := int64(lookup(t, reply, "file.file_id").(float64)); fmt.Sprint(id) != file {
		t.Errorf("file_id = %d, want %s", id, file)
	}
	path, _ := strings.CutPrefix(lookup(t, reply, "file.download_url").(string), server.http.URL)
	if res, _ := server.get(t, path, nil); res.Header.Get("Content-Type") != "video/mp4" {
		t.Errorf("download = %d", res.StatusCode)
	}
	for _, path := range []string{"files/retrieve?file_id=" + task, "query/video_generation?task_id=1"} {
		if code := lookup(t, get(path), "base_resp.status_code"); code != 2013.0 {
			t.Errorf("%s = %v", path, code)
		}
	}
	res, raw := server.post(t, base+"image_generation", map[string]any{"model": "fake-image", "prompt": "no credit"}, nil)
	if res.StatusCode != http.StatusOK || lookup(t, decodeMap(t, raw), "base_resp.status_code") != 1008.0 {
		t.Errorf("billing v1 = %d: %s", res.StatusCode, raw)
	}
	res, raw = server.post(t, base+"images/generations", map[string]any{"model": "fake-image", "prompt": "no credit"}, nil)
	if res.StatusCode != http.StatusPaymentRequired || lookup(t, decodeMap(t, raw), "error.type") != "insufficient_balance_error" {
		t.Errorf("billing h3 = %d: %s", res.StatusCode, raw)
	}
}

func TestDialectLabErrors(t *testing.T) {
	server := newServer(t, func(cfg *config.Config) {
		for _, preset := range []string{"billing", "rate_limit", "overloaded", "server_error", "model_not_found"} {
			cfg.Scenarios = append(cfg.Scenarios, scenario.Spec{
				Name: "lab-" + preset, Match: scenario.Match{UserRegex: "^" + preset + "$"},
				Respond: scenario.Respond{Type: scenario.TypeError, Error: &scenario.ErrorSpec{Preset: preset}},
			})
		}
	})
	for _, tc := range []struct {
		path, preset string
		status       int
		field        string
		want         any
	}{
		{"mistral/v1", "billing", 402, "code", "2308"}, {"mistral/v1", "rate_limit", 429, "type", "rate_limited"},
		{"mistral/v1", "model_not_found", 400, "code", "1500"}, {"mistral/v1", "server_error", 500, "raw_status_code", 500.0},
		{"deepseek", "billing", 402, "error.code", "insufficient_quota"},
		{"zai/api/paas/v4", "billing", 429, "error.code", "1113"}, {"zai/api/paas/v4", "rate_limit", 429, "error.code", "1302"},
		{"zai/api/paas/v4", "overloaded", 429, "error.code", "1305"}, {"zai/api/paas/v4", "model_not_found", 400, "error.code", "1211"},
		{"meta/v1", "billing", 402, "error.type", "billing_error"}, {"meta/v1", "overloaded", 503, "error.code", "service_overloaded"},
		{"meta/v1", "model_not_found", 404, "error.code", "model_not_found"},
		{"minimax/v1", "rate_limit", 429, "error.http_code", "429"},
		{"moonshot/v1", "model_not_found", 404, "error.type", "resource_not_found_error"},
	} {
		res, raw := server.post(t, "/dialects/"+tc.path+"/chat/completions", map[string]any{
			"model": "fake-gpt-4o", "messages": []any{map[string]any{"role": "user", "content": tc.preset}},
		}, nil)
		if res.StatusCode != tc.status || lookup(t, decodeMap(t, raw), tc.field) != tc.want {
			t.Errorf("%s %s = %d: %s", tc.path, tc.preset, res.StatusCode, raw)
		}
	}
}

// An importer reads every NanoGPT list, so each must answer and hold its kind.
func TestDialectNanoGPTLists(t *testing.T) {
	server := newServer(t, func(cfg *config.Config) {
		cfg.Models = append(cfg.Models, config.Model{ID: "lab/image/plain", InputModalities: []string{"text"}, OutputModalities: []string{"image"}})
	})
	for path, id := range map[string]string{
		"models": "fake-gpt-4o", "image-models": "fake-image", "video-models": "fake-video", "audio-models": "fake-tts",
		"embedding-models": "fake-embed", "rerank-models": "fake-rerank", "images/models": "fake-image",
	} {
		if models := server.dialectList(t, "nanogpt/api/v1/"+path, "data", "id"); models[id] == nil {
			t.Errorf("%s misses %s", path, id)
		}
	}
	if entry := server.dialectList(t, "nanogpt/api/v1/embedding-models", "data", "id")["fake-embed"]; entry["dimensions"] != 8.0 || entry["max_tokens"] != 8192.0 {
		t.Errorf("embedding entry = %v", entry)
	}
	if _, detailed := server.dialectList(t, "nanogpt/api/v1/models", "data", "id")["fake-gpt-4o"]["capabilities"]; detailed {
		t.Error("models must be compact without detailed=true")
	}
	entry := server.dialectList(t, "nanogpt/api/v1/models?detailed=true", "data", "id")["fake-gpt-4o"]
	if lookup(t, entry, "capabilities.vision") != true || entry["context_length"] != 128000.0 {
		t.Errorf("detailed entry = %v", entry)
	}

	// The list names the path to follow, slashes in the id included.
	for id, references := range map[string]bool{"fake-image": true, "lab/image/plain": false} {
		path := server.dialectList(t, "nanogpt/api/v1/images/models", "data", "id")[id]["endpoints"].(string)
		res, raw := server.get(t, "/dialects/nanogpt"+path, nil)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("%s = %d: %s", path, res.StatusCode, raw)
		}
		reply := decodeMap(t, raw)
		_, constrained := lookup(t, reply, "endpoints.0").(map[string]any)["input_reference_constraints"]
		if reply["id"] != id || lookup(t, reply, "endpoints.0.pricing.0.unit") != "image" || constrained != references {
			t.Errorf("%s = %s", path, raw)
		}
	}
	for _, path := range []string{"nope/endpoints", "fake-gpt-4o/endpoints", "fake-image"} {
		if res, raw := server.get(t, "/dialects/nanogpt/api/v1/images/models/"+path, nil); res.StatusCode != http.StatusNotFound {
			t.Errorf("%s = %d: %s", path, res.StatusCode, raw)
		}
	}
}

func TestDialectMistralSpeech(t *testing.T) {
	server := newServer(t, nil)
	body := map[string]any{"model": "fake-tts", "input": "hello", "voice_id": "gb_jane_neutral", "response_format": "wav"}
	res, raw := server.post(t, "/dialects/mistral/v1/audio/speech", body, nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("speech = %d: %s", res.StatusCode, raw)
	}
	whole, err := base64.StdEncoding.DecodeString(decodeMap(t, raw)["audio_data"].(string))
	if err != nil || !bytes.HasPrefix(whole, []byte("RIFF")) {
		t.Fatalf("audio = %x, %v", whole[:min(4, len(whole))], err)
	}

	body["stream"] = true
	res, raw = server.post(t, "/dialects/mistral/v1/audio/speech", body, nil)
	if res.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("stream = %d %s", res.StatusCode, res.Header.Get("Content-Type"))
	}
	var joined []byte
	events := strings.Split(strings.TrimSpace(string(raw)), "\n\n")
	for i, event := range events {
		name, data, _ := strings.Cut(event, "\ndata: ")
		payload := decodeMap(t, []byte(data))
		if i == len(events)-1 {
			if name != "event: speech.audio.done" || payload["usage"] == nil {
				t.Errorf("last event = %s", event)
			}
			break
		}
		chunk, _ := base64.StdEncoding.DecodeString(payload["audio_data"].(string))
		joined = append(joined, chunk...)
	}
	if !bytes.Equal(joined, whole) {
		t.Errorf("chunks join to %d bytes, want %d", len(joined), len(whole))
	}
	entry := server.dialectList(t, "mistral/v1/models", "data", "id")["fake-tts"]
	if lookup(t, entry, "capabilities.audio_speech") != true || entry["audio_speech_capabilities"] == nil {
		t.Errorf("list entry = %v", entry)
	}
}
