package dialect

import (
	"net/http"
	"slices"
	"time"

	"github.com/jahrulnr/fakeagents/internal/apierr"
	"github.com/jahrulnr/fakeagents/internal/job"
	"github.com/jahrulnr/fakeagents/internal/scenario"
)

const zaiMediaTTL = 30 * 24 * time.Hour

// zai returns images directly or as a job, and polls images and videos at one
// path. There is no 402 or 404: numeric string codes carry the reason.
var zai = &Dialect{
	Name: "zai", Title: "Z.ai", Hosts: []string{"api.z.ai"},
	Error: zaiError,
	Sources: []string{
		"https://docs.z.ai/guides/image/glm-image.md",
		"https://docs.z.ai/api-reference/image/generate-image.md",
		"https://docs.z.ai/api-reference/image/generate-image-async.md",
		"https://docs.z.ai/api-reference/video/generate-video.md",
		"https://docs.z.ai/api-reference/video/get-video-status.md",
		"https://docs.z.ai/api-reference/api-code.md",
	},
	Unverified: []string{
		"the model list (the API reference has none, so GET /api/paas/v4/models is not served)",
		"the nested error object follows the error page; the endpoint schemas show code and message at the top level",
		"the smallest side: 512 follows the model guide; the endpoint page says 1024, yet recommends 1728x960",
		"the code for an unknown task id (1214 here), and that a failed task carries only its status",
	},
	Routes: []Route{
		chatRoute("/api/paas/v4/chat/completions"),
		{
			Kind: KindImage, Method: "POST", Path: "/api/paas/v4/images/generations", Endpoint: scenario.EndpointImages, AssetTTL: zaiMediaTTL,
			Schema: zaiImageFields("hd", "standard"), Image: zaiImage,
			ImageReply: func(order ImageOrder, result ImageResult) Reply {
				return OK(map[string]any{
					"created": result.Created.Unix(), "data": imageData(order, result, nil),
					"content_filter": []any{map[string]any{"role": "assistant", "level": 3}},
				})
			},
		},
		{
			Kind: KindVideoSubmit, Method: "POST", Path: "/api/paas/v4/async/images/generations", Endpoint: scenario.EndpointImages, AssetTTL: zaiMediaTTL,
			Schema: zaiImageFields("hd"), Image: zaiImage, Accepted: zaiAccepted,
		},
		{
			Kind: KindVideoSubmit, Method: "POST", Path: "/api/paas/v4/videos/generations", Endpoint: scenario.EndpointVideos,
			Schema: &Schema{Fields: []Field{
				required(str("model")), between("prompt", String, 0, 512), between("image_url", Array, 1, 2),
				enum("quality", "speed", "quality"), boolean("with_audio"),
				enum("size", "1280x720", "720x1280", "1024x1024", "1920x1080", "1080x1920", "2048x1080", "3840x2160"),
				oneOf("fps", 30, 60), oneOf("duration", 5, 10),
				between("request_id", String, 6, 64), between("user_id", String, 6, 128),
			}},
			Check: func(body map[string]any) *Problem {
				images, _ := body["image_url"].([]any)
				if text(body, "prompt", "") == "" && len(images) == 0 {
					return &Problem{Param: "prompt", Code: CodeMissing, Message: "prompt or image_url is required"}
				}
				if len(images) == 2 && text(body, "quality", "speed") != "speed" {
					return &Problem{Param: "quality", Code: CodeValue, Message: "first and last frames need quality speed"}
				}
				return nil
			},
			Accepted: zaiAccepted,
		},
		{
			Kind: KindVideoPoll, Method: "GET", Path: "/api/paas/v4/async-result/{id}", Endpoint: scenario.EndpointVideo,
			JobID:   func(r *http.Request, _ map[string]any) string { return r.PathValue("id") },
			Missing: apierr.New(http.StatusBadRequest, "invalid_request_error", CodeValue, "Parameter `id` is invalid. Please check the documentation."),
			Poll: func(j Job) Reply {
				body := zaiTask(j)
				if body["task_status"] == "SUCCESS" {
					if j.Image {
						body["image_result"] = []any{map[string]any{"url": j.URL}}
					} else {
						body["video_result"] = []any{map[string]any{"url": j.URL, "cover_image_url": j.CoverURL}}
					}
				}
				return OK(body)
			},
		},
	},
}

func zaiImageFields(qualities ...string) *Schema {
	return &Schema{Fields: []Field{
		required(str("model")), required(str("prompt")), enum("quality", qualities...),
		{Name: "size", Type: String, Check: func(value any) string {
			width, height, ok := parsePixels(value.(string))
			if !ok || width%32 != 0 || height%32 != 0 || min(width, height) < 512 || max(width, height) > 2048 {
				return "size must be WIDTHxHEIGHT with sides between 512 and 2048 that divide by 32"
			}
			return ""
		}},
		between("user_id", String, 6, 128),
	}}
}

func zaiImage(body map[string]any) (ImageOrder, *Problem) {
	order := ImageOrder{Count: 1, Format: "png", Delivery: DeliverURL}
	order.Width, order.Height = pixels(text(body, "size", "1280x1280"))
	return order, nil
}

func zaiAccepted(j Job) Reply {
	body := zaiTask(j)
	body["id"] = j.ID
	return OK(body)
}

func zaiTask(j Job) map[string]any {
	status := "SUCCESS"
	switch j.Status {
	case job.StatusPending, job.StatusInProgress:
		status = "PROCESSING"
	case job.StatusFailed, job.StatusCancelled:
		status = "FAIL"
	}
	return map[string]any{"model": j.Model, "task_status": status, "request_id": text(j.Body, "request_id", j.ID)}
}

func zaiError(_ ErrorAt, err *apierr.Error) any {
	code := "1214"
	switch {
	case err.Status == http.StatusUnauthorized:
		code = "1000"
	case err.Status == http.StatusForbidden:
		code = "1220"
	case err.Code == "insufficient_quota":
		code = "1113"
	case err.Status == http.StatusTooManyRequests:
		code = "1302"
	case err.Status == http.StatusServiceUnavailable:
		err.Status, code = http.StatusTooManyRequests, "1305"
	case err.Status >= 500:
		err.Status, code = http.StatusInternalServerError, "1200"
	default:
		switch {
		case err.Code == "model_not_found":
			code = "1211"
		case err.Code == "context_length_exceeded":
			code = "1261"
		case err.Status == http.StatusNotFound:
			code = "1222"
		case err.Code == CodeMissing:
			code = "1213"
		}
		err.Status = http.StatusBadRequest
	}
	return map[string]any{"error": map[string]any{"code": code, "message": err.Message}}
}

func oneOf(name string, values ...float64) Field {
	return Field{Name: name, Type: Integer, Check: func(value any) string {
		if number, _ := value.(float64); !slices.Contains(values, number) {
			return name + " has an unsupported value"
		}
		return ""
	}}
}
