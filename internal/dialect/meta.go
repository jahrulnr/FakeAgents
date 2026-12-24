package dialect

import (
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"time"

	"github.com/jahrulnr/fakeagents/internal/apierr"
	"github.com/jahrulnr/fakeagents/internal/config"
	"github.com/jahrulnr/fakeagents/internal/job"
	"github.com/jahrulnr/fakeagents/internal/scenario"
)

var metaSizes = map[string]string{
	"16:9": "1280x720", "9:16": "720x1280", "4:3": "960x720", "3:4": "720x960", "1:1": "720x720", "21:9": "1680x720", "auto": "1280x720",
}

// meta serves the Muse models. The paths are OpenAI's, but images default to
// WebP, never come back as a URL, and video creation refuses multipart.
var meta = &Dialect{
	Name: "meta", Title: "Meta Model API (Muse)", Hosts: []string{"api.meta.ai"},
	BillingStatus: http.StatusPaymentRequired,
	Error:         metaError,
	Sources: []string{
		"https://dev.meta.ai/docs/muse-image.md",
		"https://dev.meta.ai/docs/api-reference/images/schemas",
		"https://dev.meta.ai/docs/muse-video.md",
		"https://dev.meta.ai/docs/api-reference/videos/schemas",
		"https://dev.meta.ai/docs/api-reference/models/list-models",
		"https://dev.meta.ai/docs/error-handling",
	},
	Unverified: []string{
		"model list entries (the schema page could not be read, so they are OpenAI's four fields)",
		"which unlisted fields are refused: the docs show seed on images and seconds on videos",
		"HTTP 415 for a multipart video request (the docs only say it is rejected)",
	},
	Routes: []Route{
		modelsRoute("/v1/models", listOf(func(model config.Model) map[string]any {
			if !slices.Contains([]string{"text", "image", "video"}, kind(model)) {
				return nil
			}
			return base(model)
		})),
		chatRoute("/v1/chat/completions"),
		{
			Kind: KindImage, Method: "POST", Path: "/v1/images/generations", Endpoint: scenario.EndpointImages,
			Schema: metaImageFields(), Image: metaImage, ImageReply: metaImageReply,
		},
		{
			Kind: KindImage, Method: "POST", Path: "/v1/images/edits", Endpoint: scenario.EndpointImages, Form: FormAllowed,
			// images is the JSON form; the OpenAI SDK uploads image or image[].
			Schema: metaImageFields(
				between("images", Array, 1, 10), str("image"), str("image[]"), between("partial_images", Integer, 0, 3),
			),
			Check: func(body map[string]any) *Problem {
				images, _ := body["images"].([]any)
				for _, item := range images {
					if entry, _ := item.(map[string]any); (entry["image_url"] == nil) == (entry["file_id"] == nil) {
						return &Problem{Param: "images", Code: CodeValue, Message: "each image needs exactly one of image_url or file_id"}
					}
				}
				if len(images) == 0 && body["image"] == nil && body["image[]"] == nil {
					return &Problem{Param: "images", Code: CodeMissing, Message: "images is required"}
				}
				return nil
			},
			Image: metaImage, ImageReply: metaImageReply,
		},
		{
			Kind: KindVideoSubmit, Method: "POST", Path: "/v1/videos", Endpoint: scenario.EndpointVideos, AssetTTL: 30 * 24 * time.Hour,
			Schema: &Schema{Closed: true, Fields: []Field{
				required(str("model")), required(between("prompt", String, 1, 32000)),
				between("reference_images", Array, 0, 20), between("reference_videos", Array, 0, 5), between("reference_audios", Array, 0, 5),
				{Name: "previous_video", Type: Object},
				{Name: "duration", Type: Integer | String, Check: func(value any) string {
					if seconds, ok := value.(float64); value != "auto" && (!ok || seconds < 4 || seconds > 30) {
						return "duration must be auto or between 4 and 30"
					}
					return ""
				}},
				enum("resolution", "720p"), enum("ratio", "16:9", "4:3", "1:1", "3:4", "9:16", "21:9", "auto"),
				enum("moderation", "low", "auto"), between("safety_identifier", String, 0, 64),
			}},
			Check:    metaReferences,
			NewID:    func(random string) string { return "video_" + random },
			Accepted: metaVideo,
		},
		{
			Kind: KindVideoPoll, Method: "GET", Path: "/v1/videos/{video_id}", Endpoint: scenario.EndpointVideo,
			JobID: func(r *http.Request, _ map[string]any) string { return r.PathValue("video_id") }, Poll: metaVideo,
		},
		{
			Kind: KindVideoContent, Method: "GET", Path: "/v1/videos/{video_id}/content", Endpoint: scenario.EndpointVideoContent,
			JobID: func(r *http.Request, _ map[string]any) string { return r.PathValue("video_id") },
		},
	},
}

// metaImageFields joins the Muse Image 1 and 2 fields. The values follow
// Muse Image 2, which returns base64 only and takes size as exact pixels.
func metaImageFields(extra ...Field) *Schema {
	return &Schema{Closed: true, Fields: slices.Concat([]Field{
		required(str("model")), required(str("prompt")), between("n", Integer, 1, 10),
		{Name: "size", Type: String, Check: metaSize},
		enum("output_format", "webp", "png", "jpeg"), enum("response_format", "b64_json"),
		str("user"), between("safety_identifier", String, 0, 64), boolean("stream"), enum("moderation", "auto", "low"),
		enum("reasoning_strength", "low", "high"), between("temperature", Number, 0, 2), {Name: "tool_enablement", Type: Object},
	}, extra)}
}

func metaSize(value any) string {
	size := value.(string)
	if size == "auto" {
		return ""
	}
	width, height, ok := parsePixels(size)
	if !ok {
		return "size must be auto or WIDTHxHEIGHT"
	}
	area := (width + 15) / 16 * 16 * ((height + 15) / 16 * 16)
	if area < 262144 || area > 4608000 || width > 4*height || height > 4*width {
		return "size must have between 262144 and 4608000 pixels and an aspect ratio between 1:4 and 4:1"
	}
	return ""
}

func metaImage(body map[string]any) (ImageOrder, *Problem) {
	if body["stream"] == true {
		return ImageOrder{}, &Problem{Param: "stream", Message: "stream is not simulated by FakeAgents"}
	}
	order := ImageOrder{Count: number(body, "n", 1), Width: 1600, Height: 1600, Format: text(body, "output_format", "webp")}
	if width, height, ok := parsePixels(text(body, "size", "auto")); ok {
		order.Width, order.Height = width, height
	}
	return order, nil
}

func metaImageReply(order ImageOrder, result ImageResult) Reply {
	return OK(map[string]any{
		"created": result.Created.Unix(), "data": imageData(order, result, nil),
		"output_format": order.Format, "size": pixelText(order.Width, order.Height),
	})
}

var metaTag = regexp.MustCompile(`@(Image|Video|Audio)(\d+)`)

// metaReferences refuses a prompt tag that points past the media sent.
func metaReferences(body map[string]any) *Problem {
	fields := map[string]string{"Image": "reference_images", "Video": "reference_videos", "Audio": "reference_audios"}
	for _, tag := range metaTag.FindAllStringSubmatch(text(body, "prompt", ""), -1) {
		media, _ := body[fields[tag[1]]].([]any)
		if index, err := strconv.Atoi(tag[2]); err != nil || index < 1 || index > len(media) {
			return &Problem{Param: "prompt", Code: CodeValue, Message: fmt.Sprintf("prompt uses %s but %s has %d items", tag[0], fields[tag[1]], len(media))}
		}
	}
	return nil
}

func metaVideo(j Job) Reply {
	body := map[string]any{
		"type": "video", "id": j.ID, "object": "video", "model": j.Model, "status": "completed", "progress": 100,
		"created_at": j.Created.Unix(), "size": metaSizes[text(j.Body, "ratio", "16:9")], "seconds": strconv.Itoa(videoSeconds(j.Body, 10)),
	}
	switch j.Status {
	case job.StatusPending:
		body["status"], body["progress"] = "queued", 0
	case job.StatusInProgress:
		body["status"], body["progress"] = "in_progress", 0
	case job.StatusFailed, job.StatusCancelled:
		body["status"], body["progress"] = "failed", 0
		body["error"] = map[string]any{"code": "service_overloaded", "message": failure(j, "Video generation failed."), "retryable": true}
	default:
		body["prompt"], body["completed_at"] = text(j.Body, "prompt", ""), j.Created.Add(j.Elapsed).Unix()
	}
	return OK(body)
}

func metaError(_ ErrorAt, err *apierr.Error) any {
	typ, code := "invalid_request_error", ""
	switch err.Status {
	case http.StatusUnauthorized:
		typ, code = "authentication_error", "invalid_api_key"
	case http.StatusPaymentRequired:
		typ, code = "billing_error", "billing_not_configured"
	case http.StatusTooManyRequests:
		typ, code = "rate_limit_error", "rate_limit_exceeded"
	case http.StatusRequestEntityTooLarge:
		code = "payload_too_large"
	case http.StatusServiceUnavailable:
		typ, code = "server_error", "service_overloaded"
	case http.StatusGatewayTimeout:
		typ, code = "server_error", "gateway_timeout"
	default:
		if err.Status >= 500 {
			typ = "server_error"
		} else if err.Code == "model_not_found" || err.Code == "content_policy_violation" {
			code = err.Code
		}
	}
	return map[string]any{"error": map[string]any{"message": err.Message, "type": typ, "param": orNil(err.Param), "code": orNil(code)}}
}
