package dialect

import (
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/jahrulnr/fakeagents/internal/apierr"
	"github.com/jahrulnr/fakeagents/internal/config"
	"github.com/jahrulnr/fakeagents/internal/job"
	"github.com/jahrulnr/fakeagents/internal/scenario"
)

// aimlapi states the kind as the name of the endpoint that serves the model,
// and submits and polls video on one /v2 path, told apart by method.
var aimlapi = &Dialect{
	Name: "aimlapi", Title: "AIMLAPI", Hosts: []string{"api.aimlapi.com"},
	Error: func(at ErrorAt, err *apierr.Error) any {
		return map[string]any{
			"message": err.Message, "path": at.Path, "requestId": at.RequestID,
			"statusCode": strconv.Itoa(err.Status), "timestamp": time.Now().UTC().Format(time.RFC3339),
		}
	},
	Sources: []string{
		"https://docs.aimlapi.com/api-references/service-endpoints/complete-model-list",
		"https://api.aimlapi.com/v1/models",
		"https://docs.aimlapi.com/api-references/image-models/bytedance/seedream-4-5",
		"https://docs.aimlapi.com/api-references/video-models/bytedance/seedance-2.0-fast",
		"https://docs.aimlapi.com/errors-and-messages/general-info",
	},
	Unverified: []string{
		"one schema per kind (Seedream 4.5, Seedance 2.0 Fast) stands in for every model; the real fields differ per model",
	},
	Routes: []Route{
		modelsRoute("/v1/models", func(query url.Values, models []config.Model) (any, *Problem) {
			types := map[string]string{
				"text": "openai/chat-completions", "image": "openai/image-generations",
				"video": "internal/video-generations/submit", "music": "internal/audio-generations/submit", "decisions": "internal/decisions",
			}
			return list(collect(models, func(model config.Model) map[string]any {
				typ := types[kind(model)]
				if typ == "" || query.Get("type") != "" && query.Get("type") != typ {
					return nil
				}
				info := map[string]any{"name": displayName(model), "developer": "FakeAgents"}
				if kind(model) == "text" {
					info["contextLength"], info["outputMax"] = model.ContextWindow, model.MaxOutputTokens
				}
				return map[string]any{"id": model.ID, "type": typ, "info": info, "aliases": append([]string{}, model.Aliases...), "tags": []string{}}
			})), nil
		}),
		chatRoute("/v1/chat/completions"),
		{
			Kind: KindImage, Method: "POST", Path: "/v1/images/generations", Endpoint: scenario.EndpointImages,
			Schema: &Schema{Fields: []Field{
				required(str("model")), required(str("prompt")), between("image_urls", Array, 1, 14),
				{Name: "image_size", Type: String | Object, Check: aimlapiSize},
				enum("response_format", "url", "b64_json"), integer("seed"), boolean("watermark"),
			}},
			Image: func(body map[string]any) (ImageOrder, *Problem) {
				order := ImageOrder{Count: 1, Width: 2048, Height: 2048, Format: "png", Delivery: DeliverURL}
				if text(body, "response_format", "") == "b64_json" {
					order.Delivery = DeliverBase64
				}
				switch size := body["image_size"].(type) {
				case string:
					order.Width, order.Height = frame(size, "1:1")
				case map[string]any:
					order.Width, order.Height = number(size, "width", 2048), number(size, "height", 2048)
				}
				return order, nil
			},
			ImageReply: func(order ImageOrder, result ImageResult) Reply {
				return OK(map[string]any{
					"data": imageData(order, result, func(item map[string]any) { item["size"] = pixelText(order.Width, order.Height) }),
					"meta": map[string]any{"usage": map[string]int{"credits_used": 0}},
				})
			},
		},
		{
			Kind: KindVideoSubmit, Method: "POST", Path: "/v2/video/generations", Endpoint: scenario.EndpointVideos,
			Schema: &Schema{Fields: []Field{
				required(str("model")), required(str("prompt")), str("image_url"), str("last_image_url"),
				between("image_urls", Array, 1, 9), between("audio_urls", Array, 1, 3), between("video_urls", Array, 1, 3),
				enum("aspect_ratio", "21:9", "16:9", "4:3", "1:1", "3:4", "9:16"), enum("resolution", "480p", "720p"),
				between("duration", Integer, 4, 15), boolean("generate_audio"), integer("seed"), str("provider"),
			}},
			Accepted: func(job Job) Reply {
				return OK(map[string]any{
					"id": job.ID, "status": "queued", "meta": map[string]any{"usage": map[string]int{"credits_used": 0, "usd_spent": 0}},
				})
			},
		},
		{
			Kind: KindVideoPoll, Method: "GET", Path: "/v2/video/generations", Endpoint: scenario.EndpointVideo,
			JobID: func(r *http.Request, _ map[string]any) string { return r.URL.Query().Get("generation_id") },
			Poll: func(j Job) Reply {
				body := map[string]any{"id": j.ID, "status": "completed"}
				switch j.Status {
				case job.StatusPending:
					body["status"] = "queued"
				case job.StatusInProgress:
					body["status"] = "generating"
				case job.StatusFailed, job.StatusCancelled:
					body["status"] = "error"
					body["error"] = map[string]any{"name": "GenerationError", "message": failure(j, "Video generation failed.")}
				default:
					body["video"] = map[string]any{"url": j.URL}
				}
				return OK(body)
			},
		},
	},
}

func aimlapiSize(value any) string {
	if size, ok := value.(string); ok {
		if size != "2K" && size != "4K" {
			return "image_size must be 2K, 4K, or an object with width and height"
		}
		return ""
	}
	size := value.(map[string]any)
	for _, name := range []string{"width", "height"} {
		if edge := number(size, name, 2048); edge < 1440 || edge > 4096 {
			return "image_size." + name + " must be between 1440 and 4096"
		}
	}
	return ""
}
