package dialect

import (
	"net/http"
	"net/url"
	"slices"
	"strconv"

	"github.com/jahrulnr/fakeagents/internal/apierr"
	"github.com/jahrulnr/fakeagents/internal/config"
	"github.com/jahrulnr/fakeagents/internal/job"
	"github.com/jahrulnr/fakeagents/internal/scenario"
)

var xaiRatios = []string{"1:1", "16:9", "9:16", "4:3", "3:4", "3:2", "2:3", "2:1", "1:2", "19.5:9", "9:19.5", "20:9", "9:20", "21:9", "5:2", "auto"}

func xaiImageFields(extra ...Field) *Schema {
	return &Schema{Fields: slices.Concat([]Field{
		str("model"), required(str("prompt")),
		between("n", Integer, 1, 10),
		enum("aspect_ratio", xaiRatios...),
		enum("resolution", "1k", "2k"),
		enum("quality", "low", "medium", "auto"),
		enum("response_format", "url", "b64_json"),
		boolean("deferred"), str("user"), {Name: "storage_options", Type: Object},
	}, extra)}
}

func xaiImage(body map[string]any) (ImageOrder, *Problem) {
	if body["deferred"] == true {
		return ImageOrder{}, &Problem{Param: "deferred", Message: "deferred image requests are not simulated by FakeAgents"}
	}
	order := ImageOrder{Count: number(body, "n", 1), Format: "jpeg", Delivery: DeliverURL}
	if text(body, "response_format", "url") == "b64_json" {
		order.Delivery = DeliverBase64
	}
	order.Width, order.Height = frame(text(body, "resolution", "1k"), text(body, "aspect_ratio", "1:1"))
	return order, nil
}

func xaiImageReply(order ImageOrder, result ImageResult) Reply {
	return OK(map[string]any{"data": imageData(order, result, func(item map[string]any) { item["mime_type"] = "image/jpeg" })})
}

// imageData builds the OpenAI data array: url or b64_json per image.
func imageData(order ImageOrder, result ImageResult, decorate func(map[string]any)) []map[string]any {
	data := make([]map[string]any, order.Count)
	for i := range data {
		data[i] = map[string]any{}
		if order.Delivery == DeliverURL {
			data[i]["url"] = result.URLs[i]
		} else {
			data[i]["b64_json"] = result.Base64
		}
		if decorate != nil {
			decorate(data[i])
		}
	}
	return data
}

// xai splits its catalog by path and names the array "models", sizes images by
// ratio and tier, and takes edits as JSON instead of multipart.
var xai = &Dialect{
	Name: "xai", Title: "xAI", Hosts: []string{"api.x.ai", "api.grok.com"},
	TypeStatus: http.StatusUnprocessableEntity,
	Error: func(_ ErrorAt, err *apierr.Error) any {
		return map[string]any{"code": xaiCode(err), "error": err.Message}
	},
	Sources: []string{
		"https://docs.grok.com/developers/rest-api-reference/inference/models",
		"https://docs.grok.com/developers/model-capabilities/images/generation",
		"https://docs.grok.com/developers/model-capabilities/images/editing",
		"https://docs.grok.com/developers/model-capabilities/video/generation",
		"https://docs.grok.com/developers/debugging",
	},
	Unverified: []string{
		"the JSON body of synchronous errors",
		"HTTP 202 for a pending video (documented for deferred images)",
		"HTTP 415 for a multipart edit (the docs only say it is not supported)",
	},
	Routes: []Route{
		modelsRoute("/v1/models", listOf(func(model config.Model) map[string]any {
			if !slices.Contains([]string{"text", "image", "video"}, kind(model)) {
				return nil
			}
			entry := base(model)
			entry["aliases"] = append([]string{}, model.Aliases...)
			return entry
		})),
		modelsRoute("/v1/language-models", xaiModels("text")),
		modelsRoute("/v1/image-generation-models", xaiModels("image")),
		modelsRoute("/v1/video-generation-models", xaiModels("video")),
		chatRoute("/v1/chat/completions"),
		{
			Kind: KindImage, Method: "POST", Path: "/v1/images/generations", Endpoint: scenario.EndpointImages,
			Schema: xaiImageFields(), Image: xaiImage, ImageReply: xaiImageReply,
		},
		{
			Kind: KindImage, Method: "POST", Path: "/v1/images/edits", Endpoint: scenario.EndpointImages,
			Schema: xaiImageFields(
				Field{Name: "image", Type: Object, Check: xaiReference},
				Field{Name: "images", Type: Array, Min: 1, Max: 5, Check: func(value any) string {
					for _, item := range value.([]any) {
						if message := xaiReference(item); message != "" {
							return message
						}
					}
					return ""
				}},
			),
			Image: func(body map[string]any) (ImageOrder, *Problem) {
				if body["image"] == nil && body["images"] == nil {
					return ImageOrder{}, &Problem{Param: "image", Code: CodeMissing, Message: "image or images is required"}
				}
				return xaiImage(body)
			},
			ImageReply: xaiImageReply,
		},
		{
			Kind: KindVideoSubmit, Method: "POST", Path: "/v1/videos/generations", Endpoint: scenario.EndpointVideos,
			Schema: &Schema{Fields: []Field{
				nullable(str("model")), str("prompt"), nullable(str("user")),
				nullable(Field{Name: "duration", Type: Integer | String, Check: xaiDuration}),
				nullable(Field{Name: "seconds", Type: Integer | String, Check: xaiDuration}),
				nullable(enum("aspect_ratio", "1:1", "16:9", "9:16", "4:3", "3:4", "3:2", "2:3", "21:9", "5:2")),
				nullable(enum("resolution", "1080p", "720p", "480p")),
				{Name: "image", Type: Object, Nullable: true, Check: xaiReference},
				{Name: "last_frame", Type: Object, Nullable: true},
				between("keyframes", Array, 0, 4), array("reference_images"), between("reference_audios", Array, 0, 3),
				{Name: "output", Type: Object, Nullable: true}, {Name: "storage_options", Type: Object, Nullable: true},
			}},
			// The docs show an empty prompt as a failed job, and list only
			// authentication, model, and rate-limit errors as synchronous.
			InvalidAsJob: true,
			Check: func(body map[string]any) *Problem {
				if text(body, "prompt", "") == "" && body["image"] == nil {
					return &Problem{Param: "prompt", Message: "Prompt cannot be empty. Please provide a prompt."}
				}
				return nil
			},
			NewID:    uuidFrom,
			Accepted: func(job Job) Reply { return OK(map[string]any{"request_id": job.ID}) },
		},
		{
			Kind: KindVideoPoll, Method: "GET", Path: "/v1/videos/{request_id}", Endpoint: scenario.EndpointVideo,
			JobID: func(r *http.Request, _ map[string]any) string { return r.PathValue("request_id") },
			Poll: func(j Job) Reply {
				switch j.Status {
				case job.StatusCompleted, job.StatusExpired:
					return OK(map[string]any{
						"status": "done", "progress": 100, "model": j.Model, "usage": map[string]int{"cost_in_usd_ticks": 0},
						"video": map[string]any{"url": j.URL, "duration": videoSeconds(j.Body, 8), "respect_moderation": true},
					})
				case job.StatusFailed, job.StatusCancelled:
					code := "internal_error"
					if j.Invalid {
						code = "invalid_argument"
					}
					return OK(map[string]any{"status": "failed", "error": map[string]any{
						"code": code, "message": failure(j, "Video generation failed."),
					}})
				}
				return Reply{Status: http.StatusAccepted, Body: map[string]any{"status": "pending", "progress": j.Progress}}
			},
		},
	},
}

func xaiCode(err *apierr.Error) string {
	switch {
	case err.Status == http.StatusForbidden:
		return "permission_denied"
	case err.Status == http.StatusServiceUnavailable:
		return "service_unavailable"
	case err.Status >= 500:
		return "internal_error"
	default:
		return "invalid_argument"
	}
}

func xaiReference(value any) string {
	reference, ok := value.(map[string]any)
	if !ok || text(reference, "url", "") == "" && text(reference, "file_id", "") == "" {
		return "image references must be objects with a url or file_id"
	}
	return ""
}

func xaiDuration(value any) string {
	if seconds := asSeconds(value); seconds < 1 || seconds > 15 {
		return "duration must be between 1 and 15"
	}
	return ""
}

func asSeconds(value any) int {
	switch typed := value.(type) {
	case float64:
		return int(typed)
	case string:
		seconds, _ := strconv.Atoi(typed)
		return seconds
	}
	return 0
}

func videoSeconds(body map[string]any, fallback int) int {
	for _, name := range []string{"duration", "seconds"} {
		if seconds := asSeconds(body[name]); seconds > 0 {
			return seconds
		}
	}
	return fallback
}

func xaiModels(want string) func(url.Values, []config.Model) (any, *Problem) {
	return func(_ url.Values, models []config.Model) (any, *Problem) {
		return map[string]any{"models": collect(models, func(model config.Model) map[string]any {
			if kind(model) != want {
				return nil
			}
			entry := base(model)
			entry["fingerprint"] = "fp_fakeagents"
			entry["version"] = "1.0"
			entry["aliases"] = append([]string{}, model.Aliases...)
			if want == "image" {
				entry["max_prompt_length"] = 8000
				entry["prompt_text_token_price"], entry["prompt_image_token_price"], entry["generated_image_token_price"] = 0, 0, 0
				return entry
			}
			entry["input_modalities"] = append([]string{}, model.InputModalities...)
			entry["output_modalities"] = append([]string{}, model.OutputModalities...)
			return entry
		})}, nil
	}
}
