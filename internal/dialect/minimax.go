package dialect

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jahrulnr/fakeagents/internal/apierr"
	"github.com/jahrulnr/fakeagents/internal/config"
	"github.com/jahrulnr/fakeagents/internal/job"
	"github.com/jahrulnr/fakeagents/internal/scenario"
)

// minimax runs two generations of its API side by side. The older routes put
// errors in base_resp of a 200 and hand a finished video over as a file id;
// the newer ones use HTTP statuses and a URL.
var minimax = &Dialect{
	Name: "minimax", Title: "MiniMax", Hosts: []string{"api.minimax.io"},
	BillingStatus: http.StatusPaymentRequired,
	Error:         minimaxError,
	Sources: []string{
		"https://platform.minimax.io/docs/api-reference/models/openai/list-models.md",
		"https://platform.minimax.io/docs/api-reference/image-generation-t2i.md",
		"https://platform.minimax.io/docs/api-reference/image-generation-h3-generations",
		"https://platform.minimax.io/docs/api-reference/image-generation-h3-edits.md",
		"https://platform.minimax.io/docs/api-reference/video-generation-t2v.md",
		"https://platform.minimax.io/docs/api-reference/video-generation-i2v.md",
		"https://platform.minimax.io/docs/api-reference/video-generation-fl2v.md",
		"https://platform.minimax.io/docs/api-reference/video-generation-query.md",
		"https://platform.minimax.io/docs/api-reference/video-generation-download.md",
		"https://platform.minimax.io/docs/api-reference/video-generation-v2-create.md",
		"https://platform.minimax.io/docs/api-reference/video-generation-v2-query.md",
		"https://platform.minimax.io/docs/api-reference/errorcode.md",
	},
	Unverified: []string{
		"HTTP 200 for a failed base_resp request: the docs list the error codes under the 200 response and name no other status",
		"that the model list holds chat models only, as its example does",
		"the pixels of each v1 video resolution other than 1080P",
		"HTTP 400 for an unknown v2 task id",
		"the exact pixels behind the area tiers, except 2K at 16:9",
	},
	Routes: []Route{
		modelsRoute("/v1/models", listOf(func(model config.Model) map[string]any {
			if kind(model) != "text" {
				return nil
			}
			return base(model)
		})),
		chatRoute("/v1/chat/completions"),
		{
			Kind: KindImage, Method: "POST", Path: "/v1/image_generation", Endpoint: scenario.EndpointImages, AssetTTL: 24 * time.Hour,
			Schema: &Schema{Fields: []Field{
				required(str("model")), required(between("prompt", String, 1, 1500)),
				enum("aspect_ratio", "1:1", "16:9", "4:3", "3:2", "2:3", "3:4", "9:16", "21:9"),
				{Name: "width", Type: Integer, Check: minimaxEdge("width")}, {Name: "height", Type: Integer, Check: minimaxEdge("height")},
				enum("response_format", "url", "base64"), integer("seed"), between("n", Integer, 1, 9), boolean("prompt_optimizer"),
				array("subject_reference"),
			}},
			Check: func(body map[string]any) *Problem {
				if (body["width"] == nil) != (body["height"] == nil) {
					return &Problem{Param: "width", Code: CodeValue, Message: "width and height must be set together"}
				}
				return nil
			},
			Image: func(body map[string]any) (ImageOrder, *Problem) {
				order := ImageOrder{Count: number(body, "n", 1), Format: "jpeg", Delivery: DeliverURL}
				if text(body, "response_format", "") == "base64" {
					order.Delivery = DeliverBase64
				}
				if ratio := text(body, "aspect_ratio", ""); ratio == "" && body["width"] != nil {
					order.Width, order.Height = number(body, "width", 0), number(body, "height", 0)
				} else {
					order.Width, order.Height = pixels(map[string]string{
						"16:9": "1280x720", "4:3": "1152x864", "3:2": "1248x832", "2:3": "832x1248", "3:4": "864x1152", "9:16": "720x1280", "21:9": "1344x576",
					}[ratio])
				}
				return order, nil
			},
			ImageReply: func(order ImageOrder, result ImageResult) Reply {
				data := map[string]any{"image_urls": result.URLs}
				if order.Delivery == DeliverBase64 {
					data = map[string]any{"image_base64": slices.Repeat([]string{result.Base64}, order.Count)}
				}
				return OK(map[string]any{
					"id": result.ID, "data": data, "metadata": map[string]int{"success_count": order.Count, "failed_count": 0}, "base_resp": minimaxOK,
				})
			},
		},
		{
			Kind: KindImage, Method: "POST", Path: "/v1/images/generations", Endpoint: scenario.EndpointImages,
			Schema: minimaxH3Fields(boolean("disable_prompt_enhanced")), Check: minimaxLayout, Image: minimaxH3Image, ImageReply: minimaxH3Reply,
		},
		{
			Kind: KindImage, Method: "POST", Path: "/v1/images/edits", Endpoint: scenario.EndpointImages, Form: FormAllowed,
			// images is the JSON form; multipart uploads image or image[].
			Schema: minimaxH3Fields(between("images", Array, 1, 16), str("image"), str("image[]"), Field{
				Name: "mask", Type: String | Array | Object, Check: func(any) string { return "mask is not supported" },
			}),
			Check: func(body map[string]any) *Problem {
				images, _ := body["images"].([]any)
				for _, item := range images {
					if entry, _ := item.(map[string]any); text(entry, "image_url", "") == "" {
						return &Problem{Param: "images", Code: CodeValue, Message: "each image needs an image_url"}
					}
				}
				if len(images) == 0 && body["image"] == nil && body["image[]"] == nil {
					return &Problem{Param: "images", Code: CodeMissing, Message: "images is required"}
				}
				return minimaxLayout(body)
			},
			Image: minimaxH3Image, ImageReply: minimaxH3Reply,
		},
		{
			Kind: KindVideoSubmit, Method: "POST", Path: "/v1/video_generation", Endpoint: scenario.EndpointVideos, AssetTTL: time.Hour,
			Schema: &Schema{Fields: []Field{
				required(str("model")), between("prompt", String, 0, 2000), boolean("prompt_optimizer"), boolean("fast_pretreatment"),
				oneOf("duration", 6, 10), enum("resolution", "512P", "720P", "768P", "1080P"), str("callback_url"),
				str("first_frame_image"), str("last_frame_image"), array("subject_reference"),
			}},
			Check: func(body map[string]any) *Problem {
				if text(body, "prompt", "") == "" && body["first_frame_image"] == nil && body["last_frame_image"] == nil {
					return &Problem{Param: "prompt", Code: CodeMissing, Message: "prompt is required"}
				}
				if number(body, "duration", 6) == 10 && text(body, "resolution", "") == "1080P" {
					return &Problem{Param: "duration", Code: CodeValue, Message: "1080P videos last 6 seconds"}
				}
				return nil
			},
			NewID:    minimaxTaskID,
			Accepted: func(j Job) Reply { return OK(map[string]any{"task_id": j.ID, "base_resp": minimaxOK}) },
		},
		{
			Kind: KindVideoPoll, Method: "GET", Path: "/v1/query/video_generation", Endpoint: scenario.EndpointVideo,
			JobID: func(r *http.Request, _ map[string]any) string { return r.URL.Query().Get("task_id") }, Missing: minimaxMissing("task_id"),
			Poll: func(j Job) Reply {
				body := map[string]any{"task_id": j.ID, "status": "Success", "base_resp": minimaxOK}
				switch j.Status {
				case job.StatusPending:
					body["status"] = "Queueing"
				case job.StatusInProgress:
					body["status"] = "Processing"
				case job.StatusFailed, job.StatusCancelled:
					body["status"], body["base_resp"] = "Fail", minimaxStatus(1027, failure(j, "Video generation failed."))
				default:
					width, height := pixels(map[string]string{
						"512P": "912x512", "720P": "1280x720", "768P": "1366x768", "1080P": "1920x1080",
					}[text(j.Body, "resolution", "768P")])
					body["file_id"], body["video_width"], body["video_height"] = minimaxFilePrefix+j.ID, width, height
				}
				return OK(body)
			},
		},
		{
			Kind: KindVideoPoll, Method: "GET", Path: "/v1/files/retrieve", Endpoint: scenario.EndpointVideo, Missing: minimaxMissing("file_id"),
			JobID: func(r *http.Request, _ map[string]any) string {
				// The task id is not a file id, so passing it on must fail.
				id, ok := strings.CutPrefix(r.URL.Query().Get("file_id"), minimaxFilePrefix)
				if !ok {
					return ""
				}
				return id
			},
			Poll: func(j Job) Reply {
				if j.Status != job.StatusCompleted && j.Status != job.StatusExpired {
					return Reply{Err: minimaxMissing("file_id")}
				}
				id, _ := strconv.ParseInt(minimaxFilePrefix+j.ID, 10, 64)
				return OK(map[string]any{
					"file": map[string]any{
						"file_id": id, "bytes": len(j.Content), "created_at": j.Created.Unix(), "filename": "output.mp4",
						"purpose": "video_generation", "download_url": j.URL,
					},
					"base_resp": minimaxOK,
				})
			},
		},
		{
			Kind: KindVideoSubmit, Method: "POST", Path: "/v2/video_generation", Endpoint: scenario.EndpointVideos,
			Schema: &Schema{Fields: []Field{
				required(str("model")), required(Field{Name: "content", Type: Array, Check: minimaxContent}),
				required(enum("resolution", "480P", "768P", "1080P", "2K")), required(between("duration", Integer, 4, 15)),
				enum("ratio", "adaptive", "21:9", "16:9", "4:3", "1:1", "3:4", "9:16"),
				{Name: "extra", Type: Object}, boolean("generate_audio"), str("callback_url"), enum("response_format", "task", "flat"),
			}},
			Check: func(body map[string]any) *Problem {
				content, _ := body["content"].([]any)
				onlyText := !slices.ContainsFunc(content, func(item any) bool { return item.(map[string]any)["type"] != "text" })
				if onlyText && text(body, "ratio", "adaptive") == "adaptive" {
					return &Problem{Param: "ratio", Code: CodeValue, Message: "ratio is required for text-to-video and cannot be adaptive"}
				}
				return nil
			},
			Prompt:   func(body map[string]any) string { return contentText(body["content"]) },
			NewID:    minimaxTaskID,
			Accepted: func(j Job) Reply { return OK(map[string]any{"task_id": j.ID}) },
		},
		{
			Kind: KindVideoPoll, Method: "GET", Path: "/v2/query/video_generation/{task_id}", Endpoint: scenario.EndpointVideo,
			JobID: func(r *http.Request, _ map[string]any) string { return r.PathValue("task_id") }, Missing: minimaxMissing("task_id"),
			Poll: minimaxTask,
		},
	},
}

var minimaxOK = minimaxStatus(0, "success")

// minimaxFilePrefix turns a task id into the id of its file.
const minimaxFilePrefix = "2"

func minimaxStatus(code int, message string) map[string]any {
	return map[string]any{"status_code": code, "status_msg": message}
}

func minimaxMissing(name string) *apierr.Error {
	return apierr.New(http.StatusBadRequest, "invalid_request_error", CodeValue, "invalid "+name).WithParam(name)
}

// minimaxTaskID is numeric, because the file id derived from it is an int64.
func minimaxTaskID(random string) string {
	sum := sha256.Sum256([]byte(random))
	return strconv.FormatUint(1e14+binary.BigEndian.Uint64(sum[:])%9e14, 10)
}

func minimaxEdge(name string) func(any) string {
	return func(value any) string {
		if edge := int(value.(float64)); edge < 512 || edge > 2048 || edge%8 != 0 {
			return name + " must be between 512 and 2048 and divide by 8"
		}
		return ""
	}
}

func minimaxSize(value any) string {
	size := value.(string)
	if size == "auto" {
		return ""
	}
	width, height, ok := parsePixels(size)
	if !ok || width > 3*height || height > 3*width || width*height < 655360 || width*height > 20000000 {
		return "size must be auto or WIDTHxHEIGHT with 655360 to 20000000 pixels and a ratio between 1:3 and 3:1"
	}
	return ""
}

func minimaxRatio(value any) string {
	ratio := value.(string)
	if ratio == "auto" {
		return ""
	}
	w, h, _ := strings.Cut(ratio, ":")
	width, errW := strconv.Atoi(w)
	height, errH := strconv.Atoi(h)
	if errW != nil || errH != nil || min(width, height) < 1 || max(width, height) > 300 || width > 3*height || height > 3*width {
		return "aspect_ratio must be auto or X:Y between 1:3 and 3:1"
	}
	return ""
}

func minimaxH3Fields(extra ...Field) *Schema {
	return &Schema{Fields: slices.Concat([]Field{
		required(str("model")), required(between("prompt", String, 1, 32000)),
		between("n", Integer, 1, 10), {Name: "size", Type: String, Check: minimaxSize},
		{Name: "aspect_ratio", Type: String, Check: minimaxRatio}, enum("area", "1K", "2K", "4K"),
		enum("output_format", "png", "jpeg", "jpg", "webp"), enum("response_format", "url", "b64_json"),
		boolean("stream"), between("output_compression", Integer, 0, 100),
	}, extra)}
}

// minimaxArea turns an area tier into pixels: 2K at 16:9 is 2720x1536.
func minimaxArea(tier, ratio string) (int, int) {
	w, h, _ := strings.Cut(ratio, ":")
	width, errW := strconv.ParseFloat(w, 64)
	height, errH := strconv.ParseFloat(h, 64)
	if errW != nil || errH != nil {
		width, height = 1, 1
	}
	edge, _ := frame(tier, "1:1")
	side := func(scale float64) int { return int(math.Round(float64(edge)*math.Sqrt(scale)/32)) * 32 }
	return side(width / height), side(height / width)
}

func minimaxLayout(body map[string]any) *Problem {
	size, ratio := text(body, "size", "auto"), text(body, "aspect_ratio", "auto")
	if size != "auto" && (body["aspect_ratio"] != nil || body["area"] != nil) {
		return &Problem{Param: "size", Code: CodeValue, Message: "size cannot be combined with aspect_ratio or area"}
	}
	if body["disable_prompt_enhanced"] == true && size == "auto" && ratio == "auto" {
		return &Problem{Param: "size", Code: CodeMissing, Message: "size or aspect_ratio is required when prompt enhancement is off"}
	}
	return nil
}

func minimaxH3Image(body map[string]any) (ImageOrder, *Problem) {
	if body["stream"] == true {
		return ImageOrder{}, &Problem{Param: "stream", Message: "stream is not simulated by FakeAgents"}
	}
	order := ImageOrder{Count: number(body, "n", 1), Format: strings.Replace(text(body, "output_format", "jpeg"), "jpg", "jpeg", 1), Delivery: DeliverURL}
	if text(body, "response_format", "") == "b64_json" {
		order.Delivery = DeliverBase64
	}
	if width, height, ok := parsePixels(text(body, "size", "auto")); ok {
		order.Width, order.Height = width, height
	} else {
		order.Width, order.Height = minimaxArea(text(body, "area", "4K"), text(body, "aspect_ratio", "auto"))
	}
	limit := 80000000
	if order.Format == "png" {
		limit = 20000000
	}
	if order.Delivery == DeliverBase64 && order.Count*order.Width*order.Height > limit {
		return ImageOrder{}, &Problem{Param: "response_format", Code: CodeValue, Message: fmt.Sprintf("b64_json output is limited to %d pixels in total", limit)}
	}
	return order, nil
}

func minimaxH3Reply(order ImageOrder, result ImageResult) Reply {
	size, tokens := pixelText(order.Width, order.Height), order.Count*order.Width*order.Height/1024
	return OK(map[string]any{
		"created": result.Created.Unix(), "output_format": order.Format, "request_id": result.ID,
		"data": imageData(order, result, func(item map[string]any) { item["size"], item["revised_prompt"] = size, order.Prompt }),
		"usage": map[string]any{
			"generated_images": order.Count, "input_tokens": 0, "output_tokens": tokens, "total_tokens": tokens,
			"input_tokens_details":  map[string]int{"text_tokens": 0, "image_tokens": 0},
			"output_tokens_details": map[string]int{"image_tokens": tokens},
		},
	})
}

func minimaxContent(value any) string {
	for _, item := range value.([]any) {
		part, _ := item.(map[string]any)
		if !slices.Contains([]any{"text", "image_url", "video_url", "audio_url"}, part["type"]) {
			return "content items need a type of text, image_url, video_url, or audio_url"
		}
	}
	if contentText(value) == "" {
		return "content must include one non-empty text item"
	}
	return ""
}

func minimaxTask(j Job) Reply {
	seconds := number(j.Body, "duration", 5)
	task := map[string]any{
		"id": j.ID, "model": j.Model, "status": "succeeded", "created_at": j.Created.Unix(), "updated_at": j.Created.Add(j.Elapsed).Unix(),
		"resolution": text(j.Body, "resolution", ""), "duration": seconds, "ratio": text(j.Body, "ratio", "adaptive"),
		"task_type": "generation", "modality": "video",
	}
	switch j.Status {
	case job.StatusPending:
		task["status"] = "queued"
	case job.StatusInProgress:
		task["status"] = "running"
	case job.StatusCancelled:
		task["status"] = "cancelled"
	case job.StatusFailed:
		task["status"], task["error"] = "failed", map[string]any{"code": "1000", "message": failure(j, "Video generation failed.")}
	default:
		task["content"] = map[string]any{"url": j.URL}
		task["usage"] = map[string]int{"total_seconds": seconds, "input_seconds": 0, "output_seconds": seconds, "input_image_count": 0}
	}
	if text(j.Body, "response_format", "") == "flat" {
		return OK(task)
	}
	return OK(map[string]any{"task": task})
}

func minimaxError(at ErrorAt, err *apierr.Error) any {
	typ, code := "bad_request_error", 2013
	switch {
	case err.Status == http.StatusUnauthorized:
		typ, code = "authorized_error", 1004
	case err.Status == http.StatusPaymentRequired:
		typ, code = "insufficient_balance_error", 1008
	case err.Status == http.StatusTooManyRequests:
		typ, code = "rate_limit_error", 1002
	case err.Status == http.StatusGatewayTimeout:
		typ, code = "server_error", 1001
	case err.Status >= 500:
		typ, code = "server_error", 1000
	case err.Code == "content_policy_violation":
		err.Status, typ, code = http.StatusUnprocessableEntity, "unprocessable_entity_error", 1026
	case err.Code == "model_not_found":
		err.Status, code = http.StatusBadRequest, 2022
	}
	if slices.Contains([]string{"/v1/image_generation", "/v1/video_generation", "/v1/query/video_generation", "/v1/files/retrieve"}, at.Path) {
		err.Status = http.StatusOK
		return map[string]any{"base_resp": minimaxStatus(code, err.Message)}
	}
	return map[string]any{
		"type": "error", "request_id": at.RequestID,
		"error": map[string]any{"type": typ, "message": fmt.Sprintf("%s (%d)", err.Message, code), "http_code": strconv.Itoa(err.Status)},
	}
}
