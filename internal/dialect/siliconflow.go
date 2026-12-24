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

// siliconflow never states a kind in its list, only through filters, renames
// size and n, returns "images" instead of "data", and polls video with POST.
var siliconflow = &Dialect{
	Name: "siliconflow", Title: "SiliconFlow", Hosts: []string{"api.siliconflow.com", "api.siliconflow.cn"},
	Error: func(_ ErrorAt, err *apierr.Error) any {
		switch err.Status {
		case http.StatusUnauthorized:
			return "Invalid token"
		case http.StatusNotFound:
			return "404 page not found"
		case http.StatusTooManyRequests:
			return map[string]any{"message": err.Message, "data": ""}
		case http.StatusServiceUnavailable:
			return map[string]any{"code": 50505, "message": err.Message, "data": ""}
		case http.StatusGatewayTimeout:
			return "Gateway Timeout"
		}
		return map[string]any{"code": 20012, "message": err.Message, "data": ""}
	},
	Sources: []string{
		"https://docs.siliconflow.com/en/api-reference/models/get-model-list",
		"https://docs.siliconflow.com/en/api-reference/images/images-generations",
		"https://docs.siliconflow.com/en/api-reference/videos/videos_submit",
		"https://docs.siliconflow.com/en/api-reference/videos/get_videos_status",
	},
	Unverified: []string{
		"one schema (Qwen-Image) stands in for every image model; the real fields differ per model",
		"the error for an unknown requestId (404 here)",
	},
	Routes: []Route{
		modelsRoute("/v1/models", siliconflowModels),
		chatRoute("/v1/chat/completions"),
		{
			Kind: KindImage, Method: "POST", Path: "/v1/images/generations", Endpoint: scenario.EndpointImages, AssetTTL: time.Hour,
			Schema: &Schema{Fields: []Field{
				required(str("model")), required(str("prompt")), str("negative_prompt"),
				{Name: "image_size", Type: String, Check: checkPixels("image_size")},
				between("batch_size", Integer, 1, 4), between("seed", Integer, 0, 9999999999),
				between("num_inference_steps", Integer, 1, 100), between("guidance_scale", Number, 0, 20), between("cfg", Number, 0.1, 20),
				str("image"), enum("output_format", "png", "jpeg"),
			}},
			Image: func(body map[string]any) (ImageOrder, *Problem) {
				order := ImageOrder{Count: number(body, "batch_size", 1), Format: text(body, "output_format", "png"), Delivery: DeliverURL}
				order.Width, order.Height = pixels(text(body, "image_size", ""))
				return order, nil
			},
			ImageReply: func(order ImageOrder, result ImageResult) Reply {
				return OK(map[string]any{
					"images": imageData(order, result, nil), "timings": map[string]float64{"inference": 0}, "seed": number(order.Body, "seed", 0),
				})
			},
		},
		{
			Kind: KindVideoSubmit, Method: "POST", Path: "/v1/video/submit", Endpoint: scenario.EndpointVideos, AssetTTL: time.Hour,
			Schema: &Schema{Fields: []Field{
				required(str("model")), required(str("prompt")), required(enum("image_size", "1280x720", "720x1280", "960x960")),
				str("negative_prompt"), str("image"), integer("seed"),
			}},
			Accepted: func(job Job) Reply { return OK(map[string]any{"requestId": job.ID}) },
		},
		{
			Kind: KindVideoPoll, Method: "POST", Path: "/v1/video/status", Endpoint: scenario.EndpointVideo,
			Schema: &Schema{Fields: []Field{required(str("requestId"))}},
			JobID:  func(_ *http.Request, body map[string]any) string { return text(body, "requestId", "") },
			Poll: func(j Job) Reply {
				body := map[string]any{"status": "Succeed", "reason": "", "results": nil}
				switch j.Status {
				case job.StatusPending:
					body["status"] = "InQueue"
				case job.StatusInProgress:
					body["status"] = "InProgress"
				case job.StatusFailed, job.StatusCancelled:
					body["status"], body["reason"] = "Failed", failure(j, "Video generation failed.")
				default:
					body["results"] = map[string]any{
						"videos": []any{map[string]any{"url": j.URL}}, "timings": map[string]float64{"inference": 0}, "seed": number(j.Body, "seed", 0),
					}
				}
				return OK(body)
			},
		},
	},
}

func siliconflowModels(query url.Values, models []config.Model) (any, *Problem) {
	types := map[string]string{"text": "text", "image": "image", "video": "video", "speech": "audio", "transcription": "audio", "embeddings": "text", "rerank": "text"}
	subTypes := map[string][]string{
		"text": {"chat"}, "image": {"text-to-image"}, "video": {"text-to-video"}, "transcription": {"speech-to-text"},
		"embeddings": {"embedding"}, "rerank": {"reranker"},
	}
	want, wantSub := query.Get("type"), query.Get("sub_type")
	return list(collect(models, func(model config.Model) map[string]any {
		modality := kind(model)
		sub := subTypes[modality]
		if modality == "image" && slices.Contains(model.InputModalities, "image") {
			sub = append(slices.Clone(sub), "image-to-image")
		}
		if types[modality] == "" || want != "" && want != types[modality] || wantSub != "" && !slices.Contains(sub, wantSub) {
			return nil
		}
		// The kind is deliberately absent: the documented entry has only
		// these four fields, and the examples leave two of them empty.
		return map[string]any{"id": model.ID, "object": "model", "created": 0, "owned_by": ""}
	})), nil
}
