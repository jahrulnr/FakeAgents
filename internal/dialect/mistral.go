package dialect

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jahrulnr/fakeagents/internal/apierr"
	"github.com/jahrulnr/fakeagents/internal/config"
	"github.com/jahrulnr/fakeagents/internal/scenario"
)

// mistral has no image endpoint: a conversation runs the image_generation tool
// and answers with a file id. Its errors come in three shapes.
var mistral = &Dialect{
	Name: "mistral", Title: "Mistral", Hosts: []string{"api.mistral.ai"},
	InvalidStatus: http.StatusUnprocessableEntity,
	BillingStatus: http.StatusPaymentRequired,
	Error:         mistralError,
	Sources: []string{
		"https://docs.mistral.ai/api/endpoint/models",
		"https://docs.mistral.ai/api/endpoint/beta/conversations",
		"https://docs.mistral.ai/studio/agents/agent-tools/image-generation",
		"https://docs.mistral.ai/api/endpoint/audio/speech",
		"https://docs.mistral.ai/studio/audio/text-to-speech/generate-speech",
		"https://docs.mistral.ai/resources/error-glossary.md",
	},
	Unverified: []string{
		"model with an image_generation tool and no agent: both fields exist, but the only example uses an agent",
		"the raw event and data lines of streamed speech (the docs name the events and their fields)",
		"loc as [\"body\", field] in a 422",
		"the model list leaves out rerank, decision, extraction, video, and image models, which have no capability flag",
	},
	Routes: []Route{
		modelsRoute("/v1/models", listOf(mistralModel)),
		chatRoute("/v1/chat/completions"),
		{
			Kind: KindImage, Method: "POST", Path: "/v1/conversations", Endpoint: scenario.EndpointImages, AssetTTL: 24 * time.Hour,
			Schema: &Schema{Fields: []Field{
				required(Field{Name: "inputs", Type: String | Array, Check: func(value any) string {
					if mistralPrompt(map[string]any{"inputs": value}) == "" {
						return "inputs must contain text"
					}
					return ""
				}}),
				nullable(str("model")), nullable(str("agent_id")), {Name: "agent_version", Type: String | Integer, Nullable: true},
				nullable(array("tools")), {Name: "completion_args", Type: Object}, nullable(array("guardrails")),
				enum("handoff_execution", "client", "server"), nullable(str("description")), nullable(str("instructions")),
				{Name: "metadata", Type: Object, Nullable: true}, nullable(str("name")), nullable(boolean("store")), boolean("stream"),
			}},
			Prompt: mistralPrompt,
			Image: func(body map[string]any) (ImageOrder, *Problem) {
				if body["stream"] == true {
					return ImageOrder{}, &Problem{Param: "stream", Message: "stream is not simulated by FakeAgents"}
				}
				tools, _ := body["tools"].([]any)
				if text(body, "agent_id", "") == "" && !slices.ContainsFunc(tools, func(tool any) bool {
					entry, _ := tool.(map[string]any)
					return entry["type"] == "image_generation"
				}) {
					return ImageOrder{}, &Problem{Param: "tools", Message: "FakeAgents simulates conversations only with an image_generation tool or an agent_id"}
				}
				return ImageOrder{Count: 1, Width: 1024, Height: 1024, Format: "png", Delivery: DeliverURL}, nil
			},
			NewID:      uuidFrom,
			ImageReply: mistralConversation,
		},
		{
			Kind: KindSpeech, Method: "POST", Path: "/v1/audio/speech", Endpoint: scenario.EndpointSpeech,
			Schema: &Schema{Fields: []Field{
				required(str("input")), nullable(str("model")), nullable(str("voice_id")), nullable(str("ref_audio")),
				nullable(str("voice_locale")), nullable(str("language")), enum("response_format", "pcm", "wav", "mp3", "flac", "opus"),
				boolean("stream"), nullable(between("expressiveness", Number, 1, 4)), {Name: "phoneme_hints", Type: Object, Nullable: true},
				nullable(boolean("watermarking")), nullable(array("conversation_history")),
				{Name: "metadata", Type: Object, Nullable: true}, nullable(str("prompt_cache_key")),
			}},
			Check: func(body map[string]any) *Problem {
				if text(body, "voice_id", "") == "" && text(body, "ref_audio", "") == "" {
					return &Problem{Param: "voice_id", Status: http.StatusBadRequest, Message: "Either ref_audio or voice must be provided."}
				}
				if strings.ContainsAny(text(body, "language", ""), "-_") {
					return &Problem{Param: "language", Status: http.StatusBadRequest, Message: "language must be a base language code"}
				}
				return nil
			},
			Prompt: func(body map[string]any) string { return text(body, "input", "") },
			Speech: mistralSpeech,
		},
		{
			Kind: KindVideoContent, Method: "GET", Path: "/v1/files/{file_id}/content", Endpoint: scenario.EndpointImagesContent,
			JobID: func(r *http.Request, _ map[string]any) string { return r.PathValue("file_id") },
		},
	},
}

// mistralSpeech wraps the audio in JSON, or in server-sent events whose
// chunks join into the same file.
func mistralSpeech(body map[string]any, audio []byte) Reply {
	if body["stream"] != true {
		return OK(map[string]any{"audio_data": base64.StdEncoding.EncodeToString(audio)})
	}
	var out bytes.Buffer
	send := func(event string, data map[string]any) {
		data["type"] = event
		encoded, _ := json.Marshal(data)
		fmt.Fprintf(&out, "event: %s\ndata: %s\n\n", event, encoded)
	}
	for chunk := range slices.Chunk(audio, 8192) {
		send("speech.audio.delta", map[string]any{"audio_data": base64.StdEncoding.EncodeToString(chunk)})
	}
	send("speech.audio.done", map[string]any{"usage": map[string]int{"prompt_tokens": 0, "completion_tokens": 0, "total_tokens": 0}})
	return Reply{Status: http.StatusOK, Raw: out.Bytes(), ContentType: "text/event-stream"}
}

func mistralModel(model config.Model) map[string]any {
	flags := map[string]string{
		"text": "completion_chat", "embeddings": "embedding", "speech": "audio_speech", "transcription": "audio_transcription",
	}
	flag := flags[kind(model)]
	if flag == "" {
		return nil
	}
	capabilities := map[string]bool{
		"audio": slices.Contains(model.InputModalities, "audio"), "audio_speech": false, "audio_transcription": false,
		"audio_transcription_realtime": false, "classification": false, "completion_chat": false, "completion_fim": false,
		"embedding": false, "fine_tuning": false, "function_calling": model.HasCapability("tools"), "moderation": false, "ocr": false,
		"reasoning": model.HasCapability("reasoning"), "unified_resources": false, "vision": model.HasCapability("vision"),
	}
	capabilities[flag] = true
	entry := base(model)
	entry["type"], entry["name"], entry["capabilities"] = "base", displayName(model), capabilities
	entry["description"], entry["max_context_length"] = "Simulated model served by FakeAgents.", model.ContextWindow
	entry["aliases"], entry["internal"] = append([]string{}, model.Aliases...), false
	for _, name := range []string{"deprecation", "deprecation_replacement_model", "default_model_temperature", "billing_model_name", "released_at",
		"audio_speech_capabilities", "audio_transcription_capabilities"} {
		entry[name] = nil
	}
	if flag == "audio_speech" {
		entry["audio_speech_capabilities"] = map[string]any{
			"expressiveness": true, "instruction": false, "modes": []string{"offline"}, "phoneme_hints": true,
			"response_formats": []string{"mp3", "wav", "pcm", "flac", "opus"},
		}
	}
	return entry
}

// mistralPrompt reads the last text of inputs: a string, or a list of entries
// whose content is a string or a list of chunks.
func mistralPrompt(body map[string]any) string {
	if inputs, ok := body["inputs"].(string); ok {
		return strings.TrimSpace(inputs)
	}
	entries, _ := body["inputs"].([]any)
	for _, item := range slices.Backward(entries) {
		entry, _ := item.(map[string]any)
		if content := contentText(entry["content"]); content != "" {
			return content
		}
	}
	return ""
}

// contentText joins the text of a string or of a list of typed parts.
func contentText(content any) string {
	if value, ok := content.(string); ok {
		return strings.TrimSpace(value)
	}
	parts, _ := content.([]any)
	var out []string
	for _, item := range parts {
		if part, _ := item.(map[string]any); part["type"] == "text" {
			if value := strings.TrimSpace(text(part, "text", "")); value != "" {
				out = append(out, value)
			}
		}
	}
	return strings.Join(out, "\n")
}

func mistralConversation(order ImageOrder, result ImageResult) Reply {
	at := result.Created.UTC().Format("2006-01-02T15:04:05.000000Z")
	message := map[string]any{
		"type": "message.output", "object": "entry", "id": "msg_" + result.ID, "role": "assistant", "model": order.Model,
		"created_at": at, "completed_at": at,
		"content": []any{
			map[string]any{"type": "text", "text": "Here is your image:\n\n"},
			map[string]any{
				"type": "tool_file", "tool": "image_generation", "file_id": result.FileID,
				"file_name": "image_generated_0", "file_type": order.Format,
			},
		},
	}
	if agent := text(order.Body, "agent_id", ""); agent != "" {
		message["agent_id"] = agent
	}
	return OK(map[string]any{
		"object": "conversation.response", "conversation_id": "conv_" + result.ID,
		"outputs": []any{
			map[string]any{
				"type": "tool.execution", "object": "entry", "id": "tool.exec_" + result.ID, "name": "image_generation",
				"created_at": at, "completed_at": at,
			},
			message,
		},
		"usage": map[string]any{
			"prompt_tokens": 0, "completion_tokens": 0, "total_tokens": 0, "connector_tokens": 0,
			"connectors": map[string]int{"image_generation": 1},
		},
	})
}

func mistralError(_ ErrorAt, err *apierr.Error) any {
	typ, code := "invalid_request_invalid_args", any("3051")
	switch {
	case err.Status == http.StatusUnauthorized:
		return map[string]any{"detail": err.Message}
	case err.Status == http.StatusUnprocessableEntity:
		return map[string]any{"detail": []any{map[string]any{"type": err.Code, "loc": []string{"body", err.Param}, "msg": err.Message}}}
	case err.Code == "model_not_found":
		err.Status, typ, code = http.StatusBadRequest, "invalid_model", "1500"
	case err.Code == "context_length_exceeded":
		typ, code = "invalid_request_prompt_too_long", "3059"
	case err.Status == http.StatusPaymentRequired:
		typ, code = "billing_wallet_depleted", "2308"
	case err.Status == http.StatusTooManyRequests:
		typ, code = "rate_limited", "1300"
	case err.Status == http.StatusServiceUnavailable:
		typ, code = "unreachable_backend", "1100"
	case err.Status >= 500:
		typ, code = "internal_server_error", "1000"
	case err.Status != http.StatusBadRequest:
		typ, code = err.Type, nil // the glossary gives no code
	}
	return map[string]any{
		"object": "error", "message": err.Message, "type": typ, "param": orNil(err.Param), "code": code, "raw_status_code": err.Status,
	}
}

func orNil(value string) any {
	if value == "" {
		return nil
	}
	return value
}
