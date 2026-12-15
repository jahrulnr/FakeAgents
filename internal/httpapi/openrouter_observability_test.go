package httpapi_test

import (
	"encoding/base64"
	"net/http"
	"testing"
)

func TestOpenRouterMediaObservability(t *testing.T) {
	server := newServer(t, nil)
	requests := []struct {
		endpoint string
		path     string
		body     map[string]any
		model    string
		status   int
	}{
		{"images", "/api/v1/images", map[string]any{"model": "fake-image", "prompt": "trace image"}, "fake-image", http.StatusOK},
		{"videos", "/api/v1/videos", map[string]any{"model": "fake-video", "prompt": "trace video"}, "fake-video", http.StatusAccepted},
		{"audio.speech", "/api/v1/audio/speech", map[string]any{"model": "fake-tts", "input": "trace speech", "voice": "alloy"}, "fake-tts", http.StatusOK},
		{"audio.transcriptions", "/api/v1/audio/transcriptions", map[string]any{"model": "fake-stt", "input_audio": map[string]any{"data": base64.StdEncoding.EncodeToString([]byte("audio")), "format": "wav"}}, "fake-stt", http.StatusOK},
	}
	for _, request := range requests {
		res, raw := server.post(t, request.path, request.body, nil)
		if res.StatusCode != request.status {
			t.Fatalf("%s status = %d, want %d: %s", request.endpoint, res.StatusCode, request.status, raw)
		}
	}
	res, raw := server.get(t, "/_fakeagents/requests?limit=100", nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("requests status = %d: %s", res.StatusCode, raw)
	}
	entries := decodeMap(t, raw)["data"].([]any)
	seen := map[string]bool{}
	for _, value := range entries {
		entry := value.(map[string]any)
		for _, request := range requests {
			if entry["endpoint"] == request.endpoint && entry["model"] == request.model && entry["status"] == float64(request.status) {
				seen[request.endpoint] = true
			}
		}
	}
	for _, request := range requests {
		if !seen[request.endpoint] {
			t.Fatalf("recorded request for %s/%s status %d missing from %v", request.endpoint, request.model, request.status, entries)
		}
	}
}
