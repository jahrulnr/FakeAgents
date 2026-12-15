package httpapi_test

import (
	"encoding/base64"
	"net/http"
	"testing"

	"github.com/jahrulnr/fakeagents/internal/config"
)

func TestOpenRouterMediaMiddlewareApplies(t *testing.T) {
	audio := base64.StdEncoding.EncodeToString([]byte("audio"))
	families := []struct {
		name           string
		path           string
		body           map[string]any
		success        int
		endpoint       string
		middlewarePath string
	}{
		{"images", "/api/v1/images/jobs", map[string]any{"model": "fake-image", "prompt": "middleware"}, http.StatusAccepted, "images.jobs.get", "/api/v1/images/jobs/missing"},
		{"videos", "/api/v1/videos", map[string]any{"model": "fake-video", "prompt": "middleware"}, http.StatusAccepted, "videos.get", "/api/v1/videos/missing"},
		{"speech", "/api/v1/audio/speech/jobs", map[string]any{"model": "fake-tts", "input": "middleware", "voice": "alloy"}, http.StatusAccepted, "audio.speech.jobs.get", "/api/v1/audio/speech/jobs/missing"},
		{"transcription", "/api/v1/audio/transcriptions", map[string]any{"model": "fake-stt", "input_audio": map[string]any{"data": audio, "format": "wav"}}, http.StatusOK, "audio.transcriptions", "/api/v1/audio/transcriptions"},
	}
	for _, family := range families {
		t.Run(family.name+" auth", func(t *testing.T) {
			server := newServer(t, func(cfg *config.Config) {
				cfg.Auth.Mode = "required"
				cfg.Auth.AcceptAny = true
			})
			res, raw := server.post(t, family.path, family.body, nil)
			if res.StatusCode != http.StatusUnauthorized {
				t.Fatalf("unauthenticated status = %d, want 401: %s", res.StatusCode, raw)
			}
			res, raw = server.post(t, family.path, family.body, map[string]string{"Authorization": "Bearer any-key"})
			if res.StatusCode != family.success {
				t.Fatalf("authenticated status = %d, want %d: %s", res.StatusCode, family.success, raw)
			}
		})
		t.Run(family.name+" required header", func(t *testing.T) {
			server := newServer(t, func(cfg *config.Config) {
				cfg.RequiredHeaders = []config.HeaderRule{{Name: "X-Client", Endpoints: []string{family.endpoint}}}
			})
			var res *http.Response
			var raw []byte
			if family.middlewarePath == family.path {
				res, raw = server.post(t, family.middlewarePath, family.body, nil)
			} else {
				res, raw = server.get(t, family.middlewarePath, nil)
			}
			if res.StatusCode != http.StatusBadRequest {
				t.Fatalf("missing header status = %d, want 400: %s", res.StatusCode, raw)
			}
			if family.middlewarePath == family.path {
				res, raw = server.post(t, family.middlewarePath, family.body, map[string]string{"X-Client": "test"})
				if res.StatusCode != family.success {
					t.Fatalf("with header status = %d, want %d: %s", res.StatusCode, family.success, raw)
				}
			} else {
				res, raw = server.get(t, family.middlewarePath, map[string]string{"X-Client": "test"})
				if res.StatusCode != http.StatusNotFound {
					t.Fatalf("with header status = %d, want 404 after middleware passes: %s", res.StatusCode, raw)
				}
			}
		})
		t.Run(family.name+" rate limit", func(t *testing.T) {
			server := newServer(t, func(cfg *config.Config) {
				cfg.RateLimit.Enabled = true
				cfg.RateLimit.RequestsPerMinute = 1
				cfg.RateLimit.TokensPerMinute = 0
			})
			res, raw := server.post(t, family.path, family.body, nil)
			if res.StatusCode != family.success {
				t.Fatalf("first status = %d, want %d: %s", res.StatusCode, family.success, raw)
			}
			res, raw = server.post(t, family.path, family.body, nil)
			if res.StatusCode != http.StatusTooManyRequests {
				t.Fatalf("second status = %d, want 429: %s", res.StatusCode, raw)
			}
		})
	}
}
