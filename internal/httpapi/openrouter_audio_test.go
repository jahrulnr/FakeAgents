package httpapi_test

import (
	"bytes"
	"encoding/base64"
	"net/http"
	"strings"
	"testing"

	"github.com/jahrulnr/fakeagents/internal/config"
)

func conversationalAudioBody(modalities []string, format string) map[string]any {
	return map[string]any{
		"model":      "fake-audio-chat",
		"stream":     true,
		"modalities": modalities,
		"audio":      map[string]any{"voice": "alloy", "format": format},
		"messages":   []map[string]any{{"role": "user", "content": "speak a short greeting"}},
	}
}

func TestOpenRouterConversationalAudioMatchesSpeechFixture(t *testing.T) {
	server := newServer(t, func(cfg *config.Config) { cfg.Defaults.StrictModels = true })

	speechResponse, speechBytes := server.post(t, "/api/v1/audio/speech", map[string]any{
		"model": "fake-tts", "input": "speak a short greeting", "voice": "alloy", "response_format": "pcm",
	}, nil)
	if speechResponse.StatusCode != http.StatusOK {
		t.Fatalf("speech status = %d: %s", speechResponse.StatusCode, speechBytes)
	}

	response := server.postStream(t, "/api/v1/chat/completions", conversationalAudioBody([]string{"text", "audio"}, "pcm16"), nil)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("chat status = %d", response.StatusCode)
	}
	events := readSSE(t, response)
	if len(events) == 0 || events[len(events)-1].Data != "[DONE]" {
		t.Fatalf("stream does not end in DONE: %+v", events)
	}

	var text, encoded, transcript strings.Builder
	audioDataFrames, transcriptFrames := 0, 0
	var finalFrame map[string]any
	for index, event := range events {
		if event.Data == "[DONE]" {
			continue
		}
		payload := decodeMap(t, []byte(event.Data))
		choice := payload["choices"].([]any)[0].(map[string]any)
		delta := choice["delta"].(map[string]any)
		if index == 0 && delta["role"] != "assistant" {
			t.Fatalf("first frame is not the role frame: %v", delta)
		}
		if content, ok := delta["content"].(string); ok && delta["role"] == nil {
			text.WriteString(content)
		}
		if audio, ok := delta["audio"].(map[string]any); ok {
			if fragment, ok := audio["data"].(string); ok {
				audioDataFrames++
				encoded.WriteString(fragment)
			}
			if fragment, ok := audio["transcript"].(string); ok {
				transcriptFrames++
				transcript.WriteString(fragment)
			}
		}
		if choice["finish_reason"] != nil {
			finalFrame = payload
		}
	}
	if audioDataFrames != 4 || transcriptFrames != 4 {
		t.Fatalf("audio frame counts data=%d transcript=%d", audioDataFrames, transcriptFrames)
	}
	decoded, err := base64.StdEncoding.DecodeString(encoded.String())
	if err != nil {
		t.Fatalf("joined audio base64 does not decode: %v", err)
	}
	if !bytes.Equal(decoded, speechBytes) {
		t.Fatalf("decoded audio bytes = %d sha mismatch speech bytes = %d", len(decoded), len(speechBytes))
	}
	if len(decoded) != len(speechBytes) {
		t.Fatalf("decoded length = %d, speech length = %d", len(decoded), len(speechBytes))
	}
	if text.Len() == 0 || transcript.String() != text.String() {
		t.Fatalf("text/transcript mismatch text=%q transcript=%q", text.String(), transcript.String())
	}
	if finalFrame == nil {
		t.Fatal("missing final finish frame")
	}
	if finalFrame["usage"] == nil {
		t.Fatalf("final frame lacks usage: %v", finalFrame)
	}
}

func TestOpenRouterConversationalAudioOnlyOmitsTextDeltas(t *testing.T) {
	server := newServer(t, nil)
	response := server.postStream(t, "/api/v1/chat/completions", conversationalAudioBody([]string{"audio"}, "pcm"), nil)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", response.StatusCode)
	}
	events := readSSE(t, response)
	textDeltas, transcriptFragments := 0, 0
	for _, event := range events {
		if event.Data == "[DONE]" {
			continue
		}
		payload := decodeMap(t, []byte(event.Data))
		delta := payload["choices"].([]any)[0].(map[string]any)["delta"].(map[string]any)
		if _, ok := delta["content"]; ok && delta["role"] == nil {
			textDeltas++
		}
		if audio, ok := delta["audio"].(map[string]any); ok {
			if fragment, ok := audio["transcript"].(string); ok && fragment != "" {
				transcriptFragments++
			}
		}
	}
	if textDeltas != 0 {
		t.Fatalf("audio-only stream emitted %d text deltas", textDeltas)
	}
	if transcriptFragments == 0 {
		t.Fatal("audio-only stream missing transcript fragments")
	}
}

func TestOpenRouterConversationalAudioValidationOrder(t *testing.T) {
	server := newServer(t, nil)
	tests := []struct {
		name        string
		body        map[string]any
		wantParam   string
		wantMessage string
	}{
		{
			name: "audio object without modalities",
			body: map[string]any{
				"model": "fake-audio-chat", "stream": true,
				"audio":    map[string]any{"voice": "alloy"},
				"messages": []map[string]any{{"role": "user", "content": "hello"}},
			},
			wantParam:   "modalities",
			wantMessage: "modalities must include audio",
		},
		{
			name: "model does not output audio",
			body: map[string]any{
				"model": "fake-gpt-4o", "stream": true, "modalities": []string{"text", "audio"},
				"audio":    map[string]any{"voice": "alloy"},
				"messages": []map[string]any{{"role": "user", "content": "hello"}},
			},
			wantParam:   "model",
			wantMessage: "does not serve audio output",
		},
		{
			name: "unregistered model does not output audio",
			body: map[string]any{
				"model": "unregistered-audio-model", "stream": true, "modalities": []string{"audio"},
				"audio":    map[string]any{"voice": "alloy"},
				"messages": []map[string]any{{"role": "user", "content": "hello"}},
			},
			wantParam:   "model",
			wantMessage: "does not serve audio output",
		},
		{
			name: "non streaming audio",
			body: map[string]any{
				"model": "fake-audio-chat", "modalities": []string{"audio"},
				"audio":    map[string]any{"voice": "alloy"},
				"messages": []map[string]any{{"role": "user", "content": "hello"}},
			},
			wantParam:   "stream",
			wantMessage: "Audio output requires stream: true.",
		},
		{
			name: "missing voice",
			body: map[string]any{
				"model": "fake-audio-chat", "stream": true, "modalities": []string{"audio"},
				"audio":    map[string]any{"voice": ""},
				"messages": []map[string]any{{"role": "user", "content": "hello"}},
			},
			wantParam:   "audio.voice",
			wantMessage: "audio.voice is required.",
		},
		{
			name: "invalid format",
			body: map[string]any{
				"model": "fake-audio-chat", "stream": true, "modalities": []string{"audio"},
				"audio":    map[string]any{"voice": "alloy", "format": "flac"},
				"messages": []map[string]any{{"role": "user", "content": "hello"}},
			},
			wantParam:   "audio.format",
			wantMessage: "audio.format must be pcm16, pcm, mp3, or wav.",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			response, body := server.post(t, "/api/v1/chat/completions", test.body, nil)
			if response.StatusCode != http.StatusBadRequest {
				t.Fatalf("status = %d: %s", response.StatusCode, body)
			}
			payload := decodeMap(t, body)
			detail := payload["error"].(map[string]any)
			metadata := detail["metadata"].(map[string]any)
			if metadata["param"] != test.wantParam || !strings.Contains(detail["message"].(string), test.wantMessage) {
				t.Fatalf("error = %v", detail)
			}
		})
	}
}

// A music model answers the cookbook's shape — modalities with audio,
// stream true, and no audio parameter — with the encoded-file fixture,
// and its catalog entry bills per request so clients classify it as
// music, not chat audio.
func TestOpenRouterMusicNeedsNoAudioParameter(t *testing.T) {
	server := newServer(t, nil)

	res, body := server.get(t, "/api/v1/model/fake-music", nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("model status = %d: %s", res.StatusCode, body)
	}
	pricing := decodeMap(t, body)["data"].(map[string]any)["pricing"].(map[string]any)
	if pricing["request"] != "0.05" || pricing["prompt"] != "0" || pricing["completion"] != "0" {
		t.Fatalf("fake-music pricing = %v", pricing)
	}

	response := server.postStream(t, "/api/v1/chat/completions", map[string]any{
		"model":      "fake-music",
		"stream":     true,
		"modalities": []string{"audio", "text"},
		"messages":   []map[string]any{{"role": "user", "content": "a chiptune loop"}},
	}, nil)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", response.StatusCode)
	}
	events := readSSE(t, response)
	var encoded strings.Builder
	audioFrames := 0
	for _, event := range events {
		if event.Data == "[DONE]" {
			continue
		}
		delta := decodeMap(t, []byte(event.Data))["choices"].([]any)[0].(map[string]any)["delta"].(map[string]any)
		if audio, ok := delta["audio"].(map[string]any); ok {
			if fragment, ok := audio["data"].(string); ok {
				audioFrames++
				encoded.WriteString(fragment)
			}
		}
	}
	decoded, err := base64.StdEncoding.DecodeString(encoded.String())
	if err != nil || audioFrames == 0 {
		t.Fatalf("audio frames = %d decode err = %v", audioFrames, err)
	}
	if !bytes.HasPrefix(decoded, []byte("RIFF")) {
		t.Fatalf("music fixture is not an encoded file: % x", decoded[:8])
	}
}

func TestOpenRouterMalformedAudioInputPartsDoNotPanic(t *testing.T) {
	server := newServer(t, nil)
	response, body := server.post(t, "/api/v1/chat/completions", map[string]any{
		"model": "fake-audio-chat",
		"messages": []map[string]any{{"role": "user", "content": []map[string]any{
			{"type": "input_audio", "input_audio": "malformed"},
			{"type": "text", "text": "hello"},
		}}},
	}, nil)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d: %s", response.StatusCode, body)
	}
}
