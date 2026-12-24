package dialect

import (
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/jahrulnr/fakeagents/internal/apierr"
	"github.com/jahrulnr/fakeagents/internal/config"
)

// The dialects in this file model the catalog only. Each has a list shape that
// breaks a client which decodes every provider into one struct. Chat requests
// use the OpenAI Chat simulator so an imported model can also be called.

// vercel states the kind in type, with "language" for chat.
var vercel = &Dialect{
	Name: "vercel", Title: "Vercel AI Gateway", Hosts: []string{"ai-gateway.vercel.sh"},
	Error: func(_ ErrorAt, err *apierr.Error) any {
		return map[string]any{"error": map[string]any{"message": err.Message, "type": err.Type}}
	},
	Sources: []string{"https://vercel.com/docs/ai-gateway/sdks-and-apis/rest-api"},
	Routes: []Route{
		modelsRoute("/v1/models", listOf(func(model config.Model) map[string]any {
			typ := map[string]string{
				"text": "language", "image": "image", "video": "video", "speech": "speech",
				"transcription": "transcription", "embeddings": "embedding", "rerank": "reranking",
			}[kind(model)]
			if typ == "" {
				return nil
			}
			entry := base(model)
			entry["name"], entry["type"], entry["released"] = displayName(model), typ, model.Created
			entry["description"] = "Simulated model served by FakeAgents."
			entry["context_window"], entry["max_tokens"] = model.ContextWindow, model.MaxOutputTokens
			tags := []string{}
			for _, tag := range [][2]string{{"tools", "tool-use"}, {"reasoning", "reasoning"}, {"vision", "vision"}} {
				if model.HasCapability(tag[0]) {
					tags = append(tags, tag[1])
				}
			}
			entry["tags"] = tags
			entry["modalities"] = map[string]any{"input": vercelModalities(model.InputModalities), "output": vercelModalities(model.OutputModalities)}
			entry["pricing"] = map[string]string{"input": priceText(model, "prompt"), "output": priceText(model, "completion")}
			if typ == "image" {
				entry["pricing"] = map[string]string{"image": priceText(model, "image")}
			}
			return entry
		})),
		chatRoute("/v1/chat/completions"),
	},
}

// vercelModalities folds the canonical names into the five Vercel documents.
func vercelModalities(names []string) []string {
	out := []string{}
	for _, name := range names {
		switch name {
		case "speech":
			name = "audio"
		case "transcription":
			name = "text"
		}
		if slices.Contains([]string{"text", "image", "pdf", "audio", "video"}, name) && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out
}

// kilo adds alias entries whose alias_target is a plain string.
var kilo = &Dialect{
	Name: "kilo", Title: "Kilo Gateway", Hosts: []string{"ai-gateway.kilo.ai", "api.kilo.ai"},
	Sources:    []string{"https://kilo.ai/docs/gateway/api-reference", "https://ai-gateway.kilo.ai/api/v1/models"},
	Unverified: []string{"alias_target is absent from the docs; the string form was read from the live list"},
	Routes: []Route{
		modelsRoute("/api/v1/models", kiloModels), modelsRoute("/api/gateway/models", kiloModels),
		chatRoute("/api/v1/chat/completions"), chatRoute("/api/gateway/chat/completions"),
	},
}

func kiloModels(_ url.Values, models []config.Model) (any, *Problem) {
	entry := func(model config.Model) map[string]any {
		architecture := modalities(model)
		architecture["modality"] = strings.Join(model.InputModalities, "+") + "->" + strings.Join(model.OutputModalities, "+")
		return map[string]any{
			"id": model.ID, "object": "model", "owned_by": model.OwnedBy, "name": displayName(model), "created": model.Created,
			"description": "Simulated model served by FakeAgents.", "context_length": model.ContextWindow, "architecture": architecture,
			"pricing":      map[string]string{"prompt": priceText(model, "prompt"), "completion": priceText(model, "completion")},
			"top_provider": map[string]any{"context_length": model.ContextWindow, "max_completion_tokens": model.MaxOutputTokens, "is_moderated": false},
			"isFree":       price(model, "prompt") == 0 && price(model, "completion") == 0,
		}
	}
	data := collect(models, entry)
	for _, model := range models {
		if kind(model) == "text" {
			alias := entry(model)
			alias["id"], alias["name"], alias["alias_target"] = "~"+model.ID+"-latest", displayName(model)+" Latest", model.ID
			data = append(data, alias)
			break
		}
	}
	return map[string]any{"data": data}, nil
}

// pollinations sends capabilities as an array, where others send an object.
var pollinations = &Dialect{
	Name: "pollinations", Title: "Pollinations", Hosts: []string{"gen.pollinations.ai"},
	Sources:    []string{"https://enter.pollinations.ai/api/docs/llm.txt"},
	Unverified: []string{"every entry field beyond id: the docs do not describe entries, and capabilities as an array comes from a third-party reading of the live list"},
	Routes: []Route{
		modelsRoute("/v1/models", listOf(func(model config.Model) map[string]any {
			entry := base(model)
			entry["capabilities"] = append([]string{}, model.Capabilities...)
			entry["input_modalities"] = append([]string{}, model.InputModalities...)
			entry["output_modalities"] = append([]string{}, model.OutputModalities...)
			return entry
		})),
		chatRoute("/v1/chat/completions"),
	},
}

// requesty sends pricing as an array of context tiers.
var requesty = &Dialect{
	Name: "requesty", Title: "Requesty", Hosts: []string{"router.requesty.ai"},
	Sources: []string{"https://docs.requesty.ai/api-reference/endpoint/models-list.md", "https://router.requesty.ai/v1/models"},
	Routes: []Route{
		modelsRoute("/v1/models", listOf(func(model config.Model) map[string]any {
			modality := kind(model)
			if modality != "text" && modality != "image" {
				return nil
			}
			in, out := price(model, "prompt"), price(model, "completion")
			entry := base(model)
			entry["api"], entry["updated"] = "chat", model.Created
			entry["description"] = "Simulated model served by FakeAgents."
			entry["input_price"], entry["output_price"] = in, out
			entry["pricing"] = []any{map[string]any{
				"prompt_tokens_threshold": 0, "input_price": in, "output_price": out, "caching_price": 0, "cached_price": 0,
			}}
			entry["context_window"], entry["max_output_tokens"] = model.ContextWindow, model.MaxOutputTokens
			entry["supports_vision"] = model.HasCapability("vision")
			entry["supports_reasoning"] = model.HasCapability("reasoning")
			entry["supports_tool_calling"] = model.HasCapability("tools")
			entry["supports_image_generation"] = modality == "image"
			return entry
		})),
		chatRoute("/v1/chat/completions"),
	},
}

// electronhub states the kind only as the endpoint paths a model answers.
var electronhub = &Dialect{
	Name: "electronhub", Title: "Electron Hub", Hosts: []string{"api.electronhub.ai"},
	Sources:    []string{"https://docs.electronhub.ai/api-reference/models.md", "https://docs.electronhub.ai/api-reference/videos/generations.md"},
	Unverified: []string{"endpoint paths for speech, transcription, and embeddings models"},
	Routes: []Route{
		modelsRoute("/v1/models", listOf(func(model config.Model) map[string]any {
			endpoints := map[string][]string{
				"text":  {"/v1/chat/completions", "/v1/responses", "/v1/messages"},
				"image": {"/v1/images/generations"}, "video": {"/v1/videos/generations"}, "speech": {"/v1/audio/speech"},
				"transcription": {"/v1/audio/transcriptions"}, "embeddings": {"/v1/embeddings"},
			}[kind(model)]
			if endpoints == nil {
				return nil
			}
			entry := base(model)
			entry["name"], entry["description"] = displayName(model), "Simulated model served by FakeAgents."
			entry["tokens"], entry["premium_model"], entry["endpoints"] = model.ContextWindow, false, endpoints
			entry["pricing"] = map[string]float64{"input": price(model, "prompt") * 1e6, "output": price(model, "completion") * 1e6}
			return entry
		})),
		chatRoute("/v1/chat/completions"),
	},
}

// aihubmix keeps the kind in a second list, as comma-separated strings under
// different field names.
var aihubmix = &Dialect{
	Name: "aihubmix", Title: "AIHubMix", Hosts: []string{"aihubmix.com"},
	Sources:    []string{"https://docs.aihubmix.com/en/api/Models-API", "https://aihubmix.com/api/v1/models"},
	Unverified: []string{"speech and transcription models are left out: their types words were not found"},
	Routes: []Route{
		modelsRoute("/v1/models", listOf(base)),
		modelsRoute("/api/v1/models", func(query url.Values, models []config.Model) (any, *Problem) {
			types := map[string]string{"text": "llm", "image": "image_generation", "video": "video", "embeddings": "embedding", "rerank": "rerank"}
			return map[string]any{"data": collect(models, func(model config.Model) map[string]any {
				typ := types[kind(model)]
				if typ == "" || query.Get("type") != "" && query.Get("type") != typ {
					return nil
				}
				endpoints := ""
				if typ == "llm" {
					endpoints = "chat_completions,responses"
				}
				var features []string
				for _, feature := range [][2]string{{"reasoning", "thinking"}, {"tools", "tools"}} {
					if model.HasCapability(feature[0]) {
						features = append(features, feature[1])
					}
				}
				return map[string]any{
					"model_id": model.ID, "model_name": displayName(model), "developer_id": 1, "desc": "Simulated model served by FakeAgents.",
					"types": typ, "features": strings.Join(features, ","), "input_modalities": strings.Join(model.InputModalities, ","),
					"endpoints": endpoints, "max_output": model.MaxOutputTokens, "context_length": model.ContextWindow,
					"pricing": map[string]float64{"input": price(model, "prompt") * 1e6, "output": price(model, "completion") * 1e6},
				}
			})}, nil
		}),
		chatRoute("/v1/chat/completions"),
	},
}

// deepseek describes each chat model, including the reasoning efforts it takes.
// It has no media output.
var deepseek = &Dialect{
	Name: "deepseek", Title: "DeepSeek", Hosts: []string{"api.deepseek.com"},
	BillingStatus: http.StatusPaymentRequired,
	Sources: []string{
		"https://api-docs.deepseek.com/api/list-models.md",
		"https://api-docs.deepseek.com/api/create-chat-completion.md",
		"https://api-docs.deepseek.com/quick_start/error_codes",
	},
	Unverified: []string{"the error body (the docs list statuses only, so it is OpenAI's)"},
	Routes: []Route{
		modelsRoute("/models", listOf(func(model config.Model) map[string]any {
			if kind(model) != "text" {
				return nil
			}
			input := []string{"text"}
			if model.HasCapability("vision") {
				input = append(input, "image")
			}
			// created is absent from the documented entry.
			entry := map[string]any{
				"id": model.ID, "object": "model", "owned_by": model.OwnedBy, "name": displayName(model),
				"context_window": model.ContextWindow, "max_output_tokens": model.MaxOutputTokens,
				"input_modalities": input, "output_modalities": []string{"text"},
				"api_capabilities": map[string]any{"anthropic_messages": map[string]any{
					"system_prompt_update": "leading-only", "tool_update": "leading-only",
				}},
			}
			if model.HasCapability("reasoning") {
				entry["effort"] = map[string]any{"supported_levels": []string{"low", "high", "max"}, "default_level": "high"}
			}
			return entry
		})),
		chatRoute("/chat/completions"),
	},
}

// moonshot states capabilities as supports_ flags.
var moonshot = &Dialect{
	Name: "moonshot", Title: "Moonshot AI (Kimi)", Hosts: []string{"api.moonshot.ai", "api.moonshot.cn"},
	Error: func(_ ErrorAt, err *apierr.Error) any {
		typ := err.Type
		if err.Status == http.StatusNotFound {
			typ = "resource_not_found_error"
		}
		return map[string]any{"error": map[string]any{"message": err.Message, "type": typ, "code": err.Code}}
	},
	Sources:    []string{"https://platform.kimi.ai/docs/api/list-models.md"},
	Unverified: []string{"error type and code words other than resource_not_found_error"},
	Routes: []Route{
		modelsRoute("/v1/models", listOf(func(model config.Model) map[string]any {
			if kind(model) != "text" {
				return nil
			}
			entry := base(model)
			entry["context_length"] = model.ContextWindow
			entry["supports_image_in"] = model.HasCapability("vision")
			entry["supports_video_in"] = slices.Contains(model.InputModalities, "video")
			entry["supports_reasoning"] = model.HasCapability("reasoning")
			return entry
		})),
		chatRoute("/v1/chat/completions"),
	},
}
