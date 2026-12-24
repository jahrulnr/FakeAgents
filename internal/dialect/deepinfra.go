package dialect

import (
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/jahrulnr/fakeagents/internal/apierr"
	"github.com/jahrulnr/fakeagents/internal/config"
	"github.com/jahrulnr/fakeagents/internal/job"
	"github.com/jahrulnr/fakeagents/internal/scenario"
)

var deepinfraTags = map[string]string{
	"text": "chat", "image": "image-gen", "video": "video-gen", "speech": "tts", "transcription": "stt", "embeddings": "embed",
}

var deepinfraTypes = map[string]string{
	"text": "text-generation", "image": "text-to-image", "video": "text-to-video", "speech": "text-to-speech",
	"transcription": "automatic-speech-recognition", "embeddings": "embeddings", "rerank": "reranker", "decisions": "decision",
}

// deepinfra states the kind in metadata.tags of the OpenAI list and in type of
// a second list, and reports invalid bodies as FastAPI 422 details.
var deepinfra = &Dialect{
	Name: "deepinfra", Title: "DeepInfra", Hosts: []string{"api.deepinfra.com"},
	InvalidStatus: http.StatusUnprocessableEntity,
	Error: func(_ ErrorAt, err *apierr.Error) any {
		if err.Status != http.StatusUnprocessableEntity {
			return map[string]any{"detail": map[string]any{"error": err.Message}}
		}
		loc, typ := []string{"body"}, "value_error"
		if err.Param != "" {
			loc = append(loc, err.Param)
		}
		if err.Code == CodeMissing {
			typ = "missing"
		}
		return map[string]any{"detail": []any{map[string]any{"loc": loc, "msg": err.Message, "type": typ}}}
	},
	Sources: []string{
		"https://api.deepinfra.com/openapi.json",
		"https://api.deepinfra.com/models/list",
		"https://api.deepinfra.com/v1/openai/models",
		"https://docs.deepinfra.com/api-reference/image-generation/openai-images-generations",
		"https://docs.deepinfra.com/api-reference/videos/create-video-generation",
		"https://docs.deepinfra.com/api-reference/videos/get-video-generation-1",
	},
	Unverified: []string{
		"video status words (the schema says only string; OpenAI's queued, in_progress, completed, failed are used)",
		"the shape of data[] in a finished video ({url} here)",
		"error bodies other than 422",
	},
	Routes: slices.Concat(deepinfraRoutes("/v1/openai"), deepinfraRoutes("/v1"), []Route{
		modelsRoute("/models/list", func(_ url.Values, models []config.Model) (any, *Problem) {
			return collect(models, func(model config.Model) map[string]any {
				typ := deepinfraTypes[kind(model)]
				if typ == "" {
					return nil
				}
				return map[string]any{
					"model_name": model.ID, "type": typ, "description": "Simulated model served by FakeAgents.",
					"max_tokens": model.ContextWindow, "tags": []string{}, "private": 0, "deprecated": nil,
				}
			}), nil
		}),
	}),
}

func deepinfraRoutes(prefix string) []Route {
	return []Route{
		modelsRoute(prefix+"/models", listOf(func(model config.Model) map[string]any {
			tag := deepinfraTags[kind(model)]
			if tag == "" {
				return nil
			}
			tags := []string{tag}
			if tag == "chat" && model.HasCapability("vision") {
				tags = append(tags, "vlm", "vision")
			}
			if tag == "chat" && model.HasCapability("reasoning") {
				tags = append(tags, "reasoning")
			}
			entry := base(model)
			entry["metadata"] = map[string]any{
				"description": "Simulated model served by FakeAgents.", "tags": tags,
				"context_length": model.ContextWindow, "max_tokens": model.MaxOutputTokens,
				"pricing": map[string]float64{"input_tokens": price(model, "prompt") * 1e6, "output_tokens": price(model, "completion") * 1e6},
			}
			return entry
		})),
		chatRoute(prefix + "/chat/completions"),
		{
			Kind: KindImage, Method: "POST", Path: prefix + "/images/generations", Endpoint: scenario.EndpointImages,
			AssetTTL: 24 * time.Hour,
			Schema: &Schema{Fields: []Field{
				required(str("model")), required(str("prompt")),
				between("n", Integer, 1, 4),
				nullable(enum("response_format", "b64_json", "url")),
				{Name: "size", Type: String, Check: checkPixels("size")},
				nullable(str("user")), nullable(str("quality")), nullable(str("style")),
			}},
			Image: func(body map[string]any) (ImageOrder, *Problem) {
				order := ImageOrder{Count: number(body, "n", 1), Format: "png"}
				order.Width, order.Height = pixels(text(body, "size", ""))
				if text(body, "response_format", "") == "url" {
					order.Delivery = DeliverURL
				}
				return order, nil
			},
			ImageReply: func(order ImageOrder, result ImageResult) Reply {
				return OK(map[string]any{"created": result.Created.Unix(), "data": imageData(order, result, func(item map[string]any) {
					item["revised_prompt"] = nil
					for _, name := range []string{"url", "b64_json"} {
						if _, ok := item[name]; !ok {
							item[name] = nil
						}
					}
				})})
			},
		},
		{
			Kind: KindVideoSubmit, Method: "POST", Path: prefix + "/videos", Endpoint: scenario.EndpointVideos, Form: FormAllowed,
			AssetTTL: 24 * time.Hour,
			Schema: &Schema{Fields: []Field{
				required(str("model")), required(str("prompt")),
				nullable(str("negative_prompt")), nullable(str("aspect_ratio")), nullable(str("size")), nullable(str("style")),
				nullable(integer("seconds")), nullable(integer("seed")), nullable(str("image_url")), str("input_reference"),
			}},
			NewID:    func(random string) string { return "video_" + random },
			Accepted: deepinfraVideo,
		},
		{
			Kind: KindVideoPoll, Method: "GET", Path: prefix + "/videos/{video_id}", Endpoint: scenario.EndpointVideo,
			JobID: func(r *http.Request, _ map[string]any) string { return r.PathValue("video_id") }, Poll: deepinfraVideo,
		},
		{
			Kind: KindVideoContent, Method: "GET", Path: prefix + "/videos/{video_id}/content", Endpoint: scenario.EndpointVideoContent,
			JobID: func(r *http.Request, _ map[string]any) string { return r.PathValue("video_id") },
		},
	}
}

func deepinfraVideo(j Job) Reply {
	status := map[string]string{
		job.StatusPending: "queued", job.StatusInProgress: "in_progress", job.StatusExpired: "completed",
		job.StatusCompleted: "completed", job.StatusFailed: "failed", job.StatusCancelled: "failed",
	}[j.Status]
	body := map[string]any{
		"id": j.ID, "object": "video.generation.job", "created_at": j.Created.Unix(), "status": status, "model": j.Model,
		"data": nil, "error": nil,
	}
	switch status {
	case "completed":
		body["data"] = []any{map[string]any{"url": j.URL}}
	case "failed":
		body["error"] = failure(j, "Video generation failed.")
	}
	return OK(body)
}
