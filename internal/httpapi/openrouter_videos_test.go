package httpapi_test

import (
	"bytes"
	"encoding/base64"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jahrulnr/fakeagents/internal/config"
	"github.com/jahrulnr/fakeagents/internal/duration"
	"github.com/jahrulnr/fakeagents/internal/scenario"
)

func TestOpenRouterVideoLifecycleAndValidation(t *testing.T) {
	server := newServer(t, func(cfg *config.Config) {
		cfg.Jobs.StepDelay = duration.Duration(50 * time.Millisecond)
	})
	reference := "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte("frame"))
	res, raw := server.post(t, "/api/v1/videos", map[string]any{
		"model": "fake-video", "prompt": "a deterministic clip", "duration": 4, "resolution": "720p", "aspect_ratio": "16:9",
		"frame_images": []any{map[string]any{"frame_type": "first_frame", "url": reference}},
	}, nil)
	if res.StatusCode != http.StatusAccepted {
		t.Fatalf("submit status = %d: %s", res.StatusCode, raw)
	}
	accepted := decodeMap(t, raw)
	if accepted["status"] != "pending" || accepted["status_detail"] != "queued_at_provider" || !strings.HasPrefix(accepted["id"].(string), "gen-vid-") {
		t.Fatalf("unexpected accepted video job: %v", accepted)
	}
	polling, err := url.Parse(accepted["polling_url"].(string))
	if err != nil {
		t.Fatalf("parse polling url: %v", err)
	}
	id := accepted["id"].(string)
	res, conflict := server.get(t, "/api/v1/videos/"+id+"/content", nil)
	if res.StatusCode != http.StatusConflict || !strings.Contains(string(conflict), "Video is not ready yet.") {
		t.Fatalf("pending content status/body = %d/%s", res.StatusCode, conflict)
	}

	var completed map[string]any
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		res, raw = server.get(t, polling.Path, nil)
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
		t.Fatalf("video did not complete: %v", completed)
	}
	unsigned := completed["unsigned_urls"].([]any)
	urls := completed["urls"].([]any)
	if len(unsigned) != 1 || len(urls) != 1 || completed["expires_at"] == nil || completed["usage"].(map[string]any)["cost"] != float64(0) {
		t.Fatalf("completed video missing urls/usage: %v", completed)
	}
	res, content := server.get(t, "/api/v1/videos/"+id+"/content", nil)
	if res.StatusCode != http.StatusOK || res.Header.Get("Content-Type") != "video/mp4" {
		t.Fatalf("content status/type = %d/%q", res.StatusCode, res.Header.Get("Content-Type"))
	}
	if !bytes.HasPrefix(content, []byte("\x00\x00\x00\x18ftypisom")) {
		t.Fatalf("content does not start with ftyp isom: %x", content[:min(len(content), 32)])
	}

	res, raw = server.post(t, "/api/v1/videos", map[string]any{
		"model": "fake-video", "input_references": []any{"https://example.com/reference.mp4"}, "task": "edit",
	}, nil)
	if res.StatusCode != http.StatusAccepted {
		t.Fatalf("reference-only submit status = %d: %s", res.StatusCode, raw)
	}

	for name, mutate := range map[string]func(map[string]any){
		"missing prompt": func(b map[string]any) { delete(b, "prompt") },
		"bad task":       func(b map[string]any) { b["task"] = "upscale" },
		"duration zero":  func(b map[string]any) { b["duration"] = 0 },
		"bad resolution": func(b map[string]any) { b["resolution"] = "2K" },
		"bad aspect":     func(b map[string]any) { b["aspect_ratio"] = "auto" },
		"size conflict":  func(b map[string]any) { b["size"] = "1280x720"; b["resolution"] = "720p" },
		"duplicate frame type": func(b map[string]any) {
			b["frame_images"] = []any{map[string]any{"frame_type": "first_frame", "url": reference}, map[string]any{"frame_type": "first_frame", "url": reference}}
		},
		"bad callback":     func(b map[string]any) { b["callback_url"] = "http://example.com/callback" },
		"unknown previous": func(b map[string]any) { b["previous_job_id"] = "gen-vid-missing" },
	} {
		request := map[string]any{"model": "fake-video", "prompt": "validate"}
		mutate(request)
		res, raw = server.post(t, "/api/v1/videos", request, nil)
		if res.StatusCode != http.StatusBadRequest {
			t.Fatalf("%s status = %d, want 400: %s", name, res.StatusCode, raw)
		}
	}
}

func TestOpenRouterVideoExpiryAndScenarioFailure(t *testing.T) {
	server := newServer(t, func(cfg *config.Config) {
		cfg.Jobs.ExpiresAfter = duration.Duration(time.Millisecond)
		cfg.Scenarios = append(cfg.Scenarios, scenario.Spec{
			Name:  "video-job-fails",
			Match: scenario.Match{Endpoints: []string{scenario.EndpointVideos}, JSONEquals: map[string]any{"prompt": "fail"}},
			Respond: scenario.Respond{Job: &scenario.JobSpec{
				States: []string{"pending", "failed"}, Error: "video provider failed", Progress: []float64{0, 30},
			}},
		})
	})
	res, raw := server.post(t, "/api/v1/videos", map[string]any{"model": "fake-video", "prompt": "expire"}, nil)
	if res.StatusCode != http.StatusAccepted {
		t.Fatalf("submit status = %d: %s", res.StatusCode, raw)
	}
	id := decodeMap(t, raw)["id"].(string)
	res, raw = server.get(t, "/api/v1/videos/"+id, nil)
	if res.StatusCode != http.StatusOK || decodeMap(t, raw)["status"] != "completed" {
		t.Fatalf("first poll = %d/%s", res.StatusCode, raw)
	}
	time.Sleep(5 * time.Millisecond)
	res, expired := server.get(t, "/api/v1/videos/"+id+"/content", nil)
	if res.StatusCode != http.StatusGone || !strings.Contains(string(expired), "Video has expired.") {
		t.Fatalf("expired content status/body = %d/%s", res.StatusCode, expired)
	}

	res, raw = server.post(t, "/api/v1/videos", map[string]any{"model": "fake-video", "prompt": "fail"}, nil)
	if res.StatusCode != http.StatusAccepted {
		t.Fatalf("failure submit status = %d: %s", res.StatusCode, raw)
	}
	id = decodeMap(t, raw)["id"].(string)
	res, raw = server.get(t, "/api/v1/videos/"+id, nil)
	failed := decodeMap(t, raw)
	if res.StatusCode != http.StatusOK || failed["status"] != "failed" || failed["error"] != "video provider failed" {
		t.Fatalf("failure poll = %d/%v", res.StatusCode, failed)
	}
}

func TestFakeAgentsResetClearsMediaJobs(t *testing.T) {
	server := newServer(t, nil)
	res, raw := server.post(t, "/api/v1/videos", map[string]any{"model": "fake-video", "prompt": "reset"}, nil)
	if res.StatusCode != http.StatusAccepted {
		t.Fatalf("submit status = %d: %s", res.StatusCode, raw)
	}
	id := decodeMap(t, raw)["id"].(string)
	res, raw = server.post(t, "/_fakeagents/reset", map[string]any{}, nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("reset status = %d: %s", res.StatusCode, raw)
	}
	res, raw = server.get(t, "/api/v1/videos/"+id, nil)
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("job survived reset: status=%d body=%s", res.StatusCode, raw)
	}
}

func TestOpenRouterVideoFixtureOverride(t *testing.T) {
	fixture := []byte("custom video fixture")
	path := filepath.Join(t.TempDir(), "fixture.mp4")
	if err := os.WriteFile(path, fixture, 0o600); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	server := newServer(t, func(cfg *config.Config) {
		cfg.Media.VideoFile = path
	})
	res, raw := server.post(t, "/api/v1/videos", map[string]any{"model": "fake-video", "prompt": "fixture"}, nil)
	if res.StatusCode != http.StatusAccepted {
		t.Fatalf("submit status = %d: %s", res.StatusCode, raw)
	}
	id := decodeMap(t, raw)["id"].(string)
	res, content := server.get(t, "/api/v1/videos/"+id+"/content", nil)
	// The first content read completes the zero-delay job and serves the override.
	if res.StatusCode != http.StatusOK || !bytes.Equal(content, fixture) {
		t.Fatalf("fixture content status/bytes = %d/%q", res.StatusCode, content)
	}
}

func TestOpenRouterJobURLsIncludeConfiguredBasePath(t *testing.T) {
	server := newServer(t, func(cfg *config.Config) {
		cfg.Server.BasePath = "/fake"
	})
	res, raw := server.post(t, "/fake/api/v1/videos", map[string]any{"model": "fake-video", "prompt": "base path"}, nil)
	if res.StatusCode != http.StatusAccepted {
		t.Fatalf("submit status = %d: %s", res.StatusCode, raw)
	}
	accepted := decodeMap(t, raw)
	if !strings.Contains(accepted["polling_url"].(string), "/fake/api/v1/videos/") {
		t.Fatalf("polling_url missing base path: %v", accepted)
	}
}
