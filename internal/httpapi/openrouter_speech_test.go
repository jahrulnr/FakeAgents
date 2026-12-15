package httpapi_test

import (
	"bytes"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jahrulnr/fakeagents/internal/config"
	"github.com/jahrulnr/fakeagents/internal/duration"
)

func TestOpenRouterSpeechFormatsDeliveryAndValidation(t *testing.T) {
	server := newServer(t, nil)
	request := func(format string) map[string]any {
		body := map[string]any{"model": "fake-tts", "input": "hello speech", "voice": "alloy"}
		if format != "" {
			body["response_format"] = format
		}
		return body
	}
	wantTypes := map[string]string{"": "audio/pcm", "pcm": "audio/pcm", "mp3": "audio/mpeg", "wav": "audio/wav"}
	fixtures := map[string][]byte{}
	for format, contentType := range wantTypes {
		res, data := server.post(t, "/api/v1/audio/speech", request(format), nil)
		if res.StatusCode != http.StatusOK || res.Header.Get("Content-Type") != contentType || len(data) == 0 {
			t.Fatalf("format %q status/type/len = %d/%q/%d body=%s", format, res.StatusCode, res.Header.Get("Content-Type"), len(data), data)
		}
		key := format
		if key == "" {
			key = "pcm"
		}
		fixtures[key] = data
	}

	res, data := server.post(t, "/api/v1/audio/speech", map[string]any{
		"model": "fake-tts", "voice": map[string]any{"id": "alloy"},
		"input": []any{map[string]any{"text": "first"}, map[string]any{"text": "second"}},
	}, nil)
	if res.StatusCode != http.StatusOK || !bytes.Equal(data, fixtures["pcm"]) {
		t.Fatalf("turn input status/bytes = %d/%d", res.StatusCode, len(data))
	}

	res, raw := server.post(t, "/api/v1/audio/speech", map[string]any{
		"model": "fake-tts", "input": "url delivery", "voice": "alloy", "response_format": "mp3", "output_delivery": "url",
	}, nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("url delivery status = %d: %s", res.StatusCode, raw)
	}
	payload := decodeMap(t, raw)
	contentURL := payload["url"].(string)
	if payload["media_type"] != "audio/mpeg" || payload["expires_at"] == nil || !strings.Contains(contentURL, "/api/v1/audio/speech/jobs/") {
		t.Fatalf("bad url delivery response: %v", payload)
	}
	parsed, err := url.Parse(contentURL)
	if err != nil {
		t.Fatalf("parse speech url: %v", err)
	}
	res, delivered := server.get(t, parsed.EscapedPath(), nil)
	if res.StatusCode != http.StatusOK || res.Header.Get("Content-Type") != "audio/mpeg" || !bytes.Equal(delivered, fixtures["mp3"]) {
		t.Fatalf("url content status/type/len = %d/%q/%d", res.StatusCode, res.Header.Get("Content-Type"), len(delivered))
	}

	for name, mutate := range map[string]func(map[string]any){
		"missing input":       func(b map[string]any) { delete(b, "input") },
		"missing voice":       func(b map[string]any) { delete(b, "voice") },
		"bad format":          func(b map[string]any) { b["response_format"] = "opus" },
		"bad speed":           func(b map[string]any) { b["speed"] = 0.1 },
		"sse stream":          func(b map[string]any) { b["stream_format"] = "sse" },
		"timestamps":          func(b map[string]any) { b["timestamp_granularities"] = []any{"word"} },
		"empty timestamps":    func(b map[string]any) { b["timestamp_granularities"] = []any{} },
		"separate tracks":     func(b map[string]any) { b["separate_tracks"] = true },
		"false tracks":        func(b map[string]any) { b["separate_tracks"] = false },
		"input references":    func(b map[string]any) { b["input_references"] = []any{"https://example.com/ref.wav"} },
		"bad output delivery": func(b map[string]any) { b["output_delivery"] = "download" },
	} {
		body := request("")
		mutate(body)
		res, raw = server.post(t, "/api/v1/audio/speech", body, nil)
		if res.StatusCode != http.StatusBadRequest {
			t.Fatalf("%s status = %d, want 400: %s", name, res.StatusCode, raw)
		}
	}
}

func TestOpenRouterSpeechJobLifecycle(t *testing.T) {
	server := newServer(t, func(cfg *config.Config) {
		cfg.Jobs.StepDelay = duration.Duration(50 * time.Millisecond)
	})
	res, raw := server.post(t, "/api/v1/audio/speech/jobs", map[string]any{
		"model": "fake-tts", "input": "bad delivery", "voice": "alloy", "output_delivery": "url",
	}, nil)
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("jobs url delivery status = %d: %s", res.StatusCode, raw)
	}
	res, raw = server.post(t, "/api/v1/audio/speech/jobs", map[string]any{
		"model": "fake-tts", "input": "job speech", "voice": "alloy", "response_format": "wav",
	}, nil)
	if res.StatusCode != http.StatusAccepted {
		t.Fatalf("submit status = %d: %s", res.StatusCode, raw)
	}
	accepted := decodeMap(t, raw)
	if accepted["status"] != "pending" || !strings.HasPrefix(accepted["id"].(string), "gen-tts-") {
		t.Fatalf("unexpected speech job accept: %v", accepted)
	}
	id := accepted["id"].(string)
	res, conflict := server.get(t, "/api/v1/audio/speech/jobs/"+id+"/content", nil)
	if res.StatusCode != http.StatusConflict {
		t.Fatalf("pending speech content status = %d: %s", res.StatusCode, conflict)
	}
	var completed map[string]any
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		res, raw = server.get(t, "/api/v1/audio/speech/jobs/"+id, nil)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("speech poll status = %d: %s", res.StatusCode, raw)
		}
		completed = decodeMap(t, raw)
		if completed["status"] == "completed" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if completed == nil || completed["status"] != "completed" {
		t.Fatalf("speech job did not complete: %v", completed)
	}
	if completed["media_type"] != "audio/wav" || completed["url"] == nil || completed["expires_at"] == nil {
		t.Fatalf("completed speech job missing url metadata: %v", completed)
	}
	usage := completed["usage"].(map[string]any)
	if usage["input_characters"] != float64(len("job speech")) || usage["cost"] != float64(0) {
		t.Fatalf("unexpected speech usage: %v", usage)
	}
	res, content := server.get(t, "/api/v1/audio/speech/jobs/"+id+"/content", nil)
	if res.StatusCode != http.StatusOK || res.Header.Get("Content-Type") != "audio/wav" || len(content) == 0 {
		t.Fatalf("speech content status/type/len = %d/%q/%d", res.StatusCode, res.Header.Get("Content-Type"), len(content))
	}
}
