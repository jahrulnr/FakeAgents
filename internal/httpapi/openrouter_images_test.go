package httpapi_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jahrulnr/fakeagents/internal/config"
	"github.com/jahrulnr/fakeagents/internal/duration"
	"github.com/jahrulnr/fakeagents/internal/scenario"
)

func TestOpenRouterImagesSyncAliasAndValidation(t *testing.T) {
	server := newServer(t, nil)
	body := map[string]any{"model": "fake-image", "prompt": "a deterministic square", "size": "512x512", "output_format": "png"}
	post := func(path string, request map[string]any) (int, []byte, map[string]any) {
		res, raw := server.post(t, path, request, nil)
		return res.StatusCode, raw, decodeMap(t, raw)
	}
	status, _, payload := post("/api/v1/images", body)
	if status != http.StatusOK {
		t.Fatalf("status = %d: %v", status, payload)
	}
	items := payload["data"].([]any)
	if len(items) != 1 {
		t.Fatalf("len(data) = %d: %v", len(items), payload)
	}
	encoded := items[0].(map[string]any)["b64_json"].(string)
	pixels, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatalf("decode image payload: %v", err)
	}
	info, format, err := image.DecodeConfig(bytes.NewReader(pixels))
	if err != nil || format != "png" || info.Width != 512 || info.Height != 512 {
		t.Fatalf("decoded image = %dx%d %s, err=%v", info.Width, info.Height, format, err)
	}
	if items[0].(map[string]any)["media_type"] != "image/png" {
		t.Fatalf("media type missing: %v", items[0])
	}
	usage := payload["usage"].(map[string]any)
	if usage["prompt_tokens"] != usage["total_tokens"] || usage["completion_tokens"] != float64(0) || usage["cost"] != float64(0) {
		t.Fatalf("unexpected usage: %v", usage)
	}

	status, _, tiered := post("/api/v1/images", map[string]any{
		"model": "fake-image", "prompt": "wide", "size": "2K", "aspect_ratio": "16:9",
	})
	if status != http.StatusOK {
		t.Fatalf("tiered size status = %d: %v", status, tiered)
	}
	tieredPixels, err := base64.StdEncoding.DecodeString(tiered["data"].([]any)[0].(map[string]any)["b64_json"].(string))
	if err != nil {
		t.Fatalf("decode tiered image: %v", err)
	}
	info, _, err = image.DecodeConfig(bytes.NewReader(tieredPixels))
	if err != nil || info.Width != 2048 || info.Height != 1152 {
		t.Fatalf("2K 16:9 image = %dx%d, err=%v", info.Width, info.Height, err)
	}

	status, _, repeat := post("/api/v1/images", body)
	if status != http.StatusOK || repeat["data"].([]any)[0].(map[string]any)["b64_json"] != encoded {
		t.Fatal("repeated image generation was not deterministic")
	}
	batch := map[string]any{"model": "fake-image", "prompt": "batch", "n": 2}
	status, _, batchPayload := post("/api/v1/images", batch)
	if status != http.StatusOK || len(batchPayload["data"].([]any)) != 2 {
		t.Fatalf("batch status/len = %d/%v", status, batchPayload)
	}
	aliasURL := map[string]any{"model": "fake-image", "prompt": "alias url", "response_format": "url"}
	status, aliasRaw, aliasError := post("/api/v1/images/generations", aliasURL)
	if status != http.StatusBadRequest || openRouterErrorType(t, aliasError) != "invalid_request" {
		t.Fatalf("alias url delivery status/body = %d/%s", status, aliasRaw)
	}
	status, _, aliasPayload := post("/api/v1/images/generations", batch)
	if status != http.StatusOK || len(aliasPayload["data"].([]any)) != 2 || aliasPayload["data"].([]any)[0].(map[string]any)["b64_json"] != batchPayload["data"].([]any)[0].(map[string]any)["b64_json"] {
		t.Fatalf("alias parity failed: status=%d payload=%v", status, aliasPayload)
	}
	jpegBody := map[string]any{"model": "fake-image", "prompt": "jpeg", "output_format": "jpeg"}
	status, _, jpegPayload := post("/api/v1/images", jpegBody)
	if status != http.StatusOK {
		t.Fatalf("jpeg status = %d: %v", status, jpegPayload)
	}
	jpegBytes, err := base64.StdEncoding.DecodeString(jpegPayload["data"].([]any)[0].(map[string]any)["b64_json"].(string))
	if err != nil {
		t.Fatalf("decode jpeg payload: %v", err)
	}
	_, jpegFormat, err := image.DecodeConfig(bytes.NewReader(jpegBytes))
	if err != nil || jpegFormat != "jpeg" {
		t.Fatalf("output format = %q, err=%v", jpegFormat, err)
	}

	reference := "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte("reference"))
	status, _, payload = post("/api/v1/images", map[string]any{
		"model": "fake-image", "prompt": "with reference", "input_references": []any{
			reference,
			map[string]any{"type": "image_url", "image_url": map[string]any{"url": "https://example.com/reference.png"}},
		},
	})
	if status != http.StatusOK {
		t.Fatalf("reference input status = %d: %v", status, payload)
	}

	for name, mutate := range map[string]func(map[string]any){
		"missing prompt":       func(b map[string]any) { delete(b, "prompt") },
		"n zero":               func(b map[string]any) { b["n"] = 0 },
		"n eleven":             func(b map[string]any) { b["n"] = 11 },
		"too many references":  func(b map[string]any) { b["input_references"] = make([]any, 17) },
		"bad data url":         func(b map[string]any) { b["input_references"] = []any{"data:image/png;base64,%%%"} },
		"bad response format":  func(b map[string]any) { b["response_format"] = "signed_url" },
		"bad output format":    func(b map[string]any) { b["output_format"] = "webp" },
		"bad compression":      func(b map[string]any) { b["output_compression"] = 101 },
		"negative compression": func(b map[string]any) { b["output_compression"] = -1 },
		"bad size":             func(b map[string]any) { b["size"] = "4097x10" },
		"bad resolution":       func(b map[string]any) { b["resolution"] = "3K" },
		"stream url":           func(b map[string]any) { b["stream"] = true; b["response_format"] = "url" },
	} {
		request := map[string]any{"model": "fake-image", "prompt": "validate"}
		mutate(request)
		status, raw, payload := post("/api/v1/images", request)
		if status != http.StatusBadRequest || openRouterErrorType(t, payload) != "invalid_request" {
			t.Fatalf("%s status/type = %d/%q body=%s", name, status, openRouterErrorType(t, payload), raw)
		}
	}
}

func TestOpenRouterImagesStreaming(t *testing.T) {
	server := newServer(t, nil)
	response := server.postStream(t, "/api/v1/images", map[string]any{
		"model": "fake-image", "prompt": "stream pixels", "stream": true,
	}, nil)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("stream status = %d", response.StatusCode)
	}
	events := readSSE(t, response)
	if len(events) != 3 {
		t.Fatalf("len(events) = %d, want partial+completed+[DONE]: %v", len(events), events)
	}
	for i, wantType := range []string{"image_generation.partial_image", "image_generation.completed"} {
		if events[i].Name != "" {
			t.Fatalf("event %d unexpectedly named %q", i, events[i].Name)
		}
		var payload map[string]any
		if err := json.Unmarshal([]byte(events[i].Data), &payload); err != nil {
			t.Fatalf("event %d is not event JSON: %q: %v", i, events[i].Data, err)
		}
		if payload["type"] != wantType {
			t.Fatalf("event %d type = %v, want %s", i, payload["type"], wantType)
		}
		if _, ok := payload["b64_json"].(string); !ok {
			t.Fatalf("event %d missing b64_json: %v", i, payload)
		}
	}
	if events[2].Data != "[DONE]" {
		t.Fatalf("last event = %q, want [DONE]", events[2].Data)
	}
}

func TestOpenRouterImageURLDeliveryAndJobLifecycle(t *testing.T) {
	server := newServer(t, func(cfg *config.Config) {
		cfg.Jobs.StepDelay = duration.Duration(60 * time.Millisecond)
	})
	// URL delivery is already complete even when normal jobs progress over time.
	res, raw := server.post(t, "/api/v1/images", map[string]any{
		"model": "fake-image", "prompt": "url delivery", "response_format": "url",
	}, nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("url delivery status = %d: %s", res.StatusCode, raw)
	}
	payload := decodeMap(t, raw)
	item := payload["data"].([]any)[0].(map[string]any)
	contentURL, ok := item["url"].(string)
	if !ok || !strings.HasPrefix(contentURL, server.http.URL+"/api/v1/images/jobs/") || payload["expires_at"] == nil {
		t.Fatalf("bad url delivery response: %v", payload)
	}
	parsed, err := url.Parse(contentURL)
	if err != nil {
		t.Fatalf("parse content url: %v", err)
	}
	res, delivered := server.get(t, parsed.EscapedPath(), nil)
	if res.StatusCode != http.StatusOK || res.Header.Get("Content-Type") != "image/png" || len(delivered) == 0 {
		t.Fatalf("url content status/type/len = %d/%q/%d", res.StatusCode, res.Header.Get("Content-Type"), len(delivered))
	}

	res, raw = server.post(t, "/api/v1/images/jobs", map[string]any{
		"model": "fake-image", "prompt": "job pixels", "n": 2,
	}, nil)
	if res.StatusCode != http.StatusAccepted {
		t.Fatalf("job submit status = %d: %s", res.StatusCode, raw)
	}
	accepted := decodeMap(t, raw)
	if accepted["status"] != "pending" || accepted["status_detail"] != "queued_at_provider" || accepted["id"] != accepted["generation_id"] {
		t.Fatalf("unexpected accepted job: %v", accepted)
	}
	pollingURL := accepted["polling_url"].(string)
	parsed, err = url.Parse(pollingURL)
	if err != nil {
		t.Fatalf("parse polling url: %v", err)
	}
	jobContentPath := "/api/v1/images/jobs/" + accepted["id"].(string) + "/content"
	res, conflict := server.get(t, jobContentPath, nil)
	if res.StatusCode != http.StatusConflict || openRouterErrorType(t, decodeMap(t, conflict)) != "precondition_failed" {
		t.Fatalf("pending content status/body = %d/%s", res.StatusCode, conflict)
	}

	var completed map[string]any
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		res, raw = server.get(t, parsed.Path, nil)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("poll status = %d: %s", res.StatusCode, raw)
		}
		completed = decodeMap(t, raw)
		if completed["status"] == "completed" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if completed == nil || completed["status"] != "completed" {
		t.Fatalf("job did not complete before deadline: %v", completed)
	}
	urls := completed["urls"].([]any)
	if len(urls) != 2 || completed["expires_at"] == nil || completed["usage"] == nil {
		t.Fatalf("completed job missing urls/expires/usage: %v", completed)
	}
	res, content := server.get(t, jobContentPath, nil)
	if res.StatusCode != http.StatusOK || res.Header.Get("Content-Type") != "image/png" || len(content) == 0 {
		t.Fatalf("completed content status/type/len = %d/%q/%d", res.StatusCode, res.Header.Get("Content-Type"), len(content))
	}

	res, missing := server.get(t, "/api/v1/images/jobs/gen-img-missing", nil)
	if res.StatusCode != http.StatusNotFound || openRouterErrorType(t, decodeMap(t, missing)) != "not_found" || !strings.Contains(string(missing), "Image generation job not found.") {
		t.Fatalf("unknown job status/type/body = %d/%s", res.StatusCode, missing)
	}
}

func TestOpenRouterImageJobExpiryAndScenarioFailure(t *testing.T) {
	server := newServer(t, func(cfg *config.Config) {
		cfg.Jobs.ExpiresAfter = duration.Duration(time.Millisecond)
		cfg.Scenarios = append(cfg.Scenarios, scenario.Spec{
			Name:  "image-job-fails",
			Match: scenario.Match{Endpoints: []string{scenario.EndpointImagesJobs}, JSONEquals: map[string]any{"prompt": "fail"}},
			Respond: scenario.Respond{Job: &scenario.JobSpec{
				States: []string{"pending", "failed"}, Error: "provider rejected the prompt", Progress: []float64{0, 25},
			}},
		})
	})
	res, raw := server.post(t, "/api/v1/images/jobs", map[string]any{"model": "fake-image", "prompt": "expire"}, nil)
	if res.StatusCode != http.StatusAccepted {
		t.Fatalf("submit status = %d: %s", res.StatusCode, raw)
	}
	id := decodeMap(t, raw)["id"].(string)
	res, raw = server.get(t, "/api/v1/images/jobs/"+id, nil)
	if res.StatusCode != http.StatusOK || decodeMap(t, raw)["status"] != "completed" {
		t.Fatalf("first poll = %d/%s", res.StatusCode, raw)
	}
	time.Sleep(5 * time.Millisecond)
	res, expired := server.get(t, "/api/v1/images/jobs/"+id+"/content", nil)
	if res.StatusCode != http.StatusGone || openRouterErrorType(t, decodeMap(t, expired)) != "invalid_request" {
		t.Fatalf("expired content status/body = %d/%s", res.StatusCode, expired)
	}

	res, raw = server.post(t, "/api/v1/images/jobs", map[string]any{"model": "fake-image", "prompt": "fail"}, map[string]string{"X-FakeAgents-Scenario": "image-job-fails"})
	if res.StatusCode != http.StatusAccepted {
		t.Fatalf("failure submit status = %d: %s", res.StatusCode, raw)
	}
	id = decodeMap(t, raw)["id"].(string)
	res, raw = server.get(t, "/api/v1/images/jobs/"+id, nil)
	failed := decodeMap(t, raw)
	if res.StatusCode != http.StatusOK || failed["status"] != "failed" || failed["error"] != "provider rejected the prompt" {
		t.Fatalf("scenario failure poll = %d/%v", res.StatusCode, failed)
	}
}
