package scenario_test

import (
	"testing"

	"github.com/jahrulnr/fakeagents/internal/scenario"
)

func TestEndpointVocabulary(t *testing.T) {
	want := []string{
		"chat.completions", "responses", "messages", "count_tokens", "models",
		"images.generations", "images.edits", "audio.speech", "audio.transcriptions", "acp.prompt",
		"images", "images.jobs", "images.jobs.get", "images.jobs.content", "videos", "videos.get", "videos.content",
		"audio.speech.jobs", "audio.speech.jobs.get", "audio.speech.jobs.content", "embeddings", "rerank", "decisions", "systemone", "extractions",
	}
	endpoints := scenario.Endpoints()
	if len(endpoints) != len(want) {
		t.Fatalf("endpoint count = %d: %v", len(endpoints), endpoints)
	}
	for i, endpoint := range want {
		if endpoints[i] != endpoint {
			t.Errorf("endpoints[%d] = %q, want %q", i, endpoints[i], endpoint)
		}
		if !scenario.ValidEndpoint(endpoint) {
			t.Errorf("%s is not a valid endpoint", endpoint)
		}
	}
	if scenario.ValidEndpoint("images.job") || scenario.ValidEndpoint("") {
		t.Fatal("invalid endpoint accepted")
	}
}
