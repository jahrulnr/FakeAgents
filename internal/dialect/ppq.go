package dialect

import (
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/jahrulnr/fakeagents/internal/apierr"
	"github.com/jahrulnr/fakeagents/internal/config"
	"github.com/jahrulnr/fakeagents/internal/job"
	"github.com/jahrulnr/fakeagents/internal/scenario"
)

func ppqImage(body map[string]any) (ImageOrder, *Problem) {
	order := ImageOrder{Count: number(body, "n", number(body, "num_images", 1)), Format: text(body, "output_format", "png"), Delivery: DeliverURL}
	if text(body, "response_format", "") == "b64_json" {
		order.Delivery = DeliverBase64
	}
	ratio := text(body, "size", text(body, "aspect_ratio", "1:1"))
	if width, height, ok := parsePixels(ratio); ok {
		order.Width, order.Height = min(width, maxEdge), min(height, maxEdge)
	} else {
		order.Width, order.Height = frame(text(body, "resolution", "1K"), ratio)
	}
	return order, nil
}

func ppqImageReply(order ImageOrder, result ImageResult) Reply {
	return OK(map[string]any{
		"created": result.Created.Unix(), "model": order.Model, "cost": 0,
		"data": imageData(order, result, func(item map[string]any) { item["content_type"] = "image/" + order.Format }),
	})
}

// ppq lists chat only unless ?type= asks for more, reads size as a ratio, drops
// unsupported fields, and signals a running job with HTTP 202.
var ppq = &Dialect{
	Name: "ppq", Title: "PPQ", Hosts: []string{"api.ppq.ai"},
	BillingStatus: http.StatusPaymentRequired,
	Error: func(_ ErrorAt, err *apierr.Error) any {
		if err.Status == http.StatusUnauthorized {
			return map[string]any{"error": "Unauthorized", "message": err.Message}
		}
		return map[string]any{"error": map[string]any{"message": err.Message, "type": err.Type, "code": err.Code}}
	},
	Sources: []string{"https://www.ppq.ai/llms.txt"},
	Unverified: []string{
		"the body of a running or failed video (only the completed one is shown)",
		"type and architecture on image and video list entries (shown for chat)",
	},
	Routes: []Route{
		modelsRoute("/v1/models", ppqModels),
		chatRoute("/v1/chat/completions"),
		{
			Kind: KindImage, Method: "POST", Path: "/v1/images/generations", Endpoint: scenario.EndpointImages,
			Schema: &Schema{Fields: []Field{
				required(str("model")), str("prompt"), str("image_url"), between("n", Integer, 1, 4), between("num_images", Integer, 1, 4),
				str("size"), str("aspect_ratio"), str("resolution"), str("quality"), str("negative_prompt"),
				enum("output_format", "png", "jpeg", "webp"), enum("response_format", "url", "b64_json"), str("client_request_id"),
			}},
			Check: func(body map[string]any) *Problem {
				if text(body, "prompt", "") == "" && text(body, "image_url", "") == "" {
					return &Problem{Param: "prompt", Code: CodeMissing, Message: "prompt is required"}
				}
				return nil
			},
			Image: ppqImage, ImageReply: ppqImageReply,
		},
		{
			Kind: KindImage, Method: "POST", Path: "/v1/images/edits", Endpoint: scenario.EndpointImages, Form: FormRequired,
			Schema: &Schema{Fields: []Field{
				required(str("image")), required(str("prompt")), required(str("model")), between("n", Integer, 1, 4),
				str("size"), str("resolution"), enum("output_format", "png", "jpeg", "webp"), enum("response_format", "url", "b64_json"),
			}},
			Image: func(body map[string]any) (ImageOrder, *Problem) {
				order, problem := ppqImage(body)
				if text(body, "response_format", "") != "url" {
					order.Delivery = DeliverBase64
				}
				return order, problem
			},
			ImageReply: ppqImageReply,
		},
		{
			Kind: KindVideoSubmit, Method: "POST", Path: "/v1/videos", Endpoint: scenario.EndpointVideos,
			Schema: &Schema{Fields: []Field{
				required(str("model")), required(str("prompt")), str("aspect_ratio"), {Name: "duration", Type: Integer | String},
				str("resolution"), str("quality"), str("image_url"), array("image_urls"), array("reference_video_urls"),
				array("reference_audio_urls"), str("file_url"), str("web_url"), str("video_url"),
			}},
			NewID: func(random string) string { return "gen_" + random },
			Accepted: func(job Job) Reply {
				return Reply{Status: http.StatusAccepted, Body: map[string]any{
					"id": job.ID, "model": job.Model, "status": "pending", "created": job.Created.Unix(), "estimated_cost": 0,
				}}
			},
		},
		{
			Kind: KindVideoPoll, Method: "GET", Path: "/v1/videos/{id}", Endpoint: scenario.EndpointVideo,
			JobID: func(r *http.Request, _ map[string]any) string { return r.PathValue("id") },
			Poll: func(j Job) Reply {
				switch j.Status {
				case job.StatusPending, job.StatusInProgress:
					status := map[string]string{job.StatusPending: "pending", job.StatusInProgress: "processing"}[j.Status]
					return Reply{Status: http.StatusAccepted, Body: map[string]any{"id": j.ID, "status": status}}
				case job.StatusFailed, job.StatusCancelled:
					return OK(map[string]any{"id": j.ID, "status": "failed", "error": map[string]any{"message": failure(j, "Video generation failed.")}})
				}
				return OK(map[string]any{
					"id": j.ID, "status": "completed", "cost": 0, "data": map[string]any{"url": j.URL, "content_type": "video/mp4"},
				})
			},
		},
	},
}

func ppqModels(query url.Values, models []config.Model) (any, *Problem) {
	types := map[string]string{
		"text": "chat", "image": "image", "video": "video", "speech": "audio", "transcription": "audio",
		"embeddings": "embedding", "decisions": "decision",
	}
	want := strings.Split(query.Get("type"), ",")
	if query.Get("type") == "" {
		want = []string{"chat"}
	}
	return list(collect(models, func(model config.Model) map[string]any {
		typ := types[kind(model)]
		if typ == "" || !slices.Contains(want, "all") && !slices.Contains(want, typ) {
			return nil
		}
		pricing := map[string]any{"min_price": 0, "max_price": 0}
		if typ == "chat" {
			pricing = map[string]any{
				"input_per_1M_tokens": price(model, "prompt") * 1e6, "output_per_1M_tokens": price(model, "completion") * 1e6,
				"cache_read_per_1M_tokens": nil, "cache_write_per_1M_tokens": nil,
			}
		}
		return map[string]any{
			"id": model.ID, "object": "model", "type": typ, "owned_by": model.OwnedBy, "name": displayName(model), "created_at": model.Created,
			"context_length": model.ContextWindow, "architecture": modalities(model), "supported_parameters": []string{},
			"popular": false, "privacyLevel": "anon", "aliases": append([]string{}, model.Aliases...), "pricing": pricing,
		}
	})), nil
}
