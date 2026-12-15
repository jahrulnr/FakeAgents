package httpapi_test

import (
	"encoding/base64"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/jahrulnr/fakeagents/internal/config"
	"github.com/jahrulnr/fakeagents/internal/scenario"
)

func TestOpenRouterTranscriptionJSONShapes(t *testing.T) {
	server := newServer(t, func(cfg *config.Config) {
		cfg.Media.Transcription = "fixture transcript words"
	})
	audio := base64.StdEncoding.EncodeToString([]byte("not decoded as audio by the JSON shape"))
	res, raw := server.post(t, "/api/v1/audio/transcriptions", map[string]any{
		"model": "fake-stt", "input_audio": map[string]any{"data": audio, "format": "wav"}, "language": "en",
	}, nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("base64 transcription status = %d: %s", res.StatusCode, raw)
	}
	payload := decodeMap(t, raw)
	if payload["text"] != "fixture transcript words" {
		t.Fatalf("text = %v", payload["text"])
	}
	usage := payload["usage"].(map[string]any)
	if usage["seconds"] != 0.5 || usage["cost"] != float64(0) || usage["total_tokens"] != usage["input_tokens"].(float64)+usage["output_tokens"].(float64) {
		t.Fatalf("unexpected usage: %v", usage)
	}

	res, raw = server.post(t, "/api/v1/audio/transcriptions", map[string]any{
		"model": "fake-stt", "input_audio": map[string]any{"url": "https://example.com/call.mp3"},
		"response_format": "verbose_json", "timestamp_granularities": []any{"word"}, "language": "id",
	}, nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("url transcription status = %d: %s", res.StatusCode, raw)
	}
	verbose := decodeMap(t, raw)
	if verbose["task"] != "transcribe" || verbose["language"] != "id" || verbose["duration"] != 1.0 {
		t.Fatalf("bad verbose metadata: %v", verbose)
	}
	segments := verbose["segments"].([]any)
	if len(segments) != 1 || segments[0].(map[string]any)["text"] != "fixture transcript words" {
		t.Fatalf("bad verbose segments: %v", segments)
	}
	words := verbose["words"].([]any)
	if len(words) != 3 || words[0].(map[string]any)["word"] != "fixture" || words[2].(map[string]any)["end"] != 1.0 {
		t.Fatalf("bad verbose words: %v", words)
	}

	res, raw = server.post(t, "/api/v1/audio/transcriptions", map[string]any{
		"model": "fake-stt", "input_audio": map[string]any{"data": audio, "format": "wav"},
		"response_format": "verbose_json", "diarize": true,
	}, nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("diarize transcription status = %d: %s", res.StatusCode, raw)
	}
	if word := decodeMap(t, raw)["words"].([]any)[0].(map[string]any); word["speaker"] != "speaker_0" {
		t.Fatalf("diarized word missing speaker: %v", word)
	}
}

func TestOpenRouterTranscriptionMultipartShapes(t *testing.T) {
	server := newServer(t, nil)
	wav, err := os.ReadFile("../provider/openai/fixtures/speech.wav")
	if err != nil {
		t.Fatalf("read wav fixture: %v", err)
	}
	res, raw := postMultipart(t, server, "/api/v1/audio/transcriptions", map[string]string{
		"model": "fake-stt", "response_format": "verbose_json", "timestamp_granularities[]": "word",
	}, "file", "sample.wav", wav, nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("multipart transcription status = %d: %s", res.StatusCode, raw)
	}
	payload := decodeMap(t, raw)
	if payload["text"] == "" || len(payload["words"].([]any)) == 0 || payload["usage"] == nil {
		t.Fatalf("bad multipart verbose response: %v", payload)
	}

	res, raw = postMultipart(t, server, "/api/v1/audio/transcriptions", map[string]string{
		"model": "fake-stt", "source_url": "https://example.com/meeting.mp3",
	}, "", "", nil, nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("multipart source_url status = %d: %s", res.StatusCode, raw)
	}
	if decodeMap(t, raw)["text"] == "" {
		t.Fatalf("source_url response missing text: %s", raw)
	}
}

func TestOpenRouterTranscriptionValidationAndScenarioText(t *testing.T) {
	server := newServer(t, func(cfg *config.Config) {
		cfg.Scenarios = append(cfg.Scenarios, scenario.Spec{
			Name:  "transcription-text",
			Match: scenario.Match{Endpoints: []string{scenario.EndpointTranscription}, JSONEquals: map[string]any{"prompt": "scenario context"}},
			Respond: scenario.Respond{
				Type: scenario.TypeText, Text: "scenario controlled transcript",
			},
		})
	})
	audio := base64.StdEncoding.EncodeToString([]byte("audio"))
	valid := func() map[string]any {
		return map[string]any{"model": "fake-stt", "input_audio": map[string]any{"data": audio, "format": "wav"}}
	}
	res, raw := server.post(t, "/api/v1/audio/transcriptions", map[string]any{
		"model": "fake-stt", "prompt": "scenario context", "input_audio": map[string]any{"data": audio, "format": "wav"},
	}, nil)
	if res.StatusCode != http.StatusOK || decodeMap(t, raw)["text"] != "scenario controlled transcript" {
		t.Fatalf("scenario transcription = %d/%s", res.StatusCode, raw)
	}

	for name, mutate := range map[string]func(map[string]any){
		"missing input audio": func(b map[string]any) { delete(b, "input_audio") },
		"both data and url": func(b map[string]any) {
			b["input_audio"] = map[string]any{"data": audio, "url": "https://example.com/a.mp3", "format": "wav"}
		},
		"malformed base64": func(b map[string]any) { b["input_audio"] = map[string]any{"data": "%%%", "format": "wav"} },
		"data uri prefix": func(b map[string]any) {
			b["input_audio"] = map[string]any{"data": "data:audio/wav;base64," + audio, "format": "wav"}
		},
		"unsupported format": func(b map[string]any) { b["input_audio"] = map[string]any{"data": audio, "format": "txt"} },
		"diarize json": func(b map[string]any) {
			b["diarize"] = true
		},
		"bad granularity": func(b map[string]any) { b["timestamp_granularities"] = []any{"phoneme"} },
		"unknown key":     func(b map[string]any) { b["stream"] = true },
		"bad temperature": func(b map[string]any) { b["temperature"] = 1.5 },
	} {
		body := valid()
		mutate(body)
		res, raw = server.post(t, "/api/v1/audio/transcriptions", body, nil)
		if res.StatusCode != http.StatusBadRequest {
			t.Fatalf("%s status = %d, want 400: %s", name, res.StatusCode, raw)
		}
		payload := decodeMap(t, raw)
		if openRouterErrorType(t, payload) == "" {
			t.Fatalf("%s did not use OpenRouter error envelope: %v", name, payload)
		}
	}

	wav, err := os.ReadFile("../provider/openai/fixtures/speech.wav")
	if err != nil {
		t.Fatalf("read wav fixture: %v", err)
	}
	res, raw = postMultipart(t, server, "/api/v1/audio/transcriptions", map[string]string{
		"model": "fake-stt", "source_url": "https://example.com/a.mp3",
	}, "file", "sample.wav", wav, nil)
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("conflicting multipart status = %d, want 400: %s", res.StatusCode, raw)
	}
	res, raw = postMultipart(t, server, "/api/v1/audio/transcriptions", map[string]string{"model": "fake-stt"}, "", "", nil, nil)
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("empty multipart status = %d, want 400: %s", res.StatusCode, raw)
	}
	res, raw = postMultipart(t, server, "/api/v1/audio/transcriptions", map[string]string{"model": "fake-stt"}, "file", "sample.wav", []byte("not audio"), nil)
	if res.StatusCode != http.StatusBadRequest || !strings.Contains(string(raw), "Invalid or unsupported audio") {
		t.Fatalf("invalid multipart audio status/body = %d/%s", res.StatusCode, raw)
	}
}
