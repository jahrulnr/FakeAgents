package dialect

import (
	"crypto/sha256"
	"encoding/hex"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/jahrulnr/fakeagents/internal/apierr"
	"github.com/jahrulnr/fakeagents/internal/config"
	"github.com/jahrulnr/fakeagents/internal/job"
	"github.com/jahrulnr/fakeagents/internal/scenario"
)

var veniceTypes = map[string]string{
	"text": "text", "image": "image", "video": "video", "speech": "tts", "transcription": "asr",
	"embeddings": "embedding", "decisions": "decision", "music": "music",
}

// venice hides media models behind ?type=, rejects unlisted fields on its image
// routes, and answers a finished video poll with the MP4 itself.
var venice = &Dialect{
	Name: "venice", Title: "Venice", Hosts: []string{"api.venice.ai"},
	BillingStatus: http.StatusPaymentRequired,
	Error: func(_ ErrorAt, err *apierr.Error) any {
		if strings.HasPrefix(err.Code, "content_policy") {
			err.Status = http.StatusUnprocessableEntity
		}
		body := map[string]any{"error": err.Message}
		if err.Status == http.StatusBadRequest {
			details := map[string]any{"_errors": []string{}}
			if err.Param == "" || err.Code == CodeUnknown {
				details["_errors"] = []string{err.Message}
			} else {
				details[err.Param] = map[string]any{"_errors": []string{err.Message}}
			}
			body["details"] = details
		}
		return body
	},
	Sources: []string{
		"https://docs.venice.ai/swagger.yaml",
		"https://docs.venice.ai/guides/media/image-generation.md",
		"https://docs.venice.ai/guides/media/video-generation",
	},
	Unverified: []string{
		"the exact wording of error messages",
		"the list returned without ?type= (text models here)",
		"which model type a simulated image model is: a size up to 1280 a side is exact, a larger one picks the nearest ratio and tier",
	},
	Routes: []Route{
		modelsRoute("/api/v1/models", veniceModels),
		chatRoute("/api/v1/chat/completions"),
		{
			Kind: KindImage, Method: "POST", Path: "/api/v1/image/generate", Endpoint: scenario.EndpointImages,
			Schema: &Schema{Closed: true, Fields: slices.Concat([]Field{
				required(str("model")),
				{Name: "prompt", Type: String, Required: true, Min: 1, Max: 7500},
				between("negative_prompt", String, 0, 7500),
				between("anon_user_id", String, 1, 128),
				{Name: "cfg_scale", Type: Number, Max: 20, Check: func(value any) string {
					if value == 0.0 {
						return "cfg_scale must be greater than 0"
					}
					return ""
				}},
				enum("format", "jpeg", "png", "webp"),
				between("width", Integer, 1, 4096),
				between("height", Integer, 1, 4096),
				{Name: "inpaint", Type: Object, Nullable: true},
				between("lora_strength", Integer, 0, 100),
				between("variants", Integer, 1, 4),
				between("seed", Integer, -999999999, 999999999),
				integer("steps"),
				enum("quality", "low", "medium", "high"),
				boolean("embed_exif_metadata"), boolean("hide_watermark"), boolean("return_binary"),
				boolean("safe_mode"), boolean("transparent_background"), boolean("enable_web_search"),
				boolean("disable_prompt_optimization_thinking"), boolean("enhance_prompt"),
				array("style_references"),
				{Name: "aspect_ratio", Type: String, Check: checkRatio("aspect_ratio")},
			}, strs("style_preset", "resolution"))},
			Image: func(body map[string]any) (ImageOrder, *Problem) {
				order := ImageOrder{
					Count: number(body, "variants", 1), Format: text(body, "format", "webp"),
					Width: number(body, "width", 1024), Height: number(body, "height", 1024),
				}
				// Up to 1280 a side is an exact canvas. Beyond that only models
				// that list ratios accept it, as a hint for ratio and tier.
				if max(order.Width, order.Height) > 1280 {
					order.Width, order.Height = veniceHint(order.Width, order.Height)
				}
				if text(body, "aspect_ratio", "") != "" || text(body, "resolution", "") != "" {
					order.Width, order.Height = frame(text(body, "resolution", "1K"), text(body, "aspect_ratio", "1:1"))
				}
				if body["return_binary"] == true {
					order.Delivery = DeliverBinary
				}
				return order, nil
			},
			ImageReply: func(order ImageOrder, result ImageResult) Reply {
				images := slices.Repeat([]string{result.Base64}, order.Count)
				return OK(map[string]any{
					"id": "generate-image-" + result.ID, "images": images, "request": nil,
					"timing": map[string]int{"inferenceDuration": 0, "inferencePreprocessingTime": 0, "inferenceQueueTime": 0, "total": 0},
				})
			},
		},
		{
			Kind: KindImage, Method: "POST", Path: "/api/v1/images/generations", Endpoint: scenario.EndpointImages,
			Schema: &Schema{Closed: true, Fields: []Field{
				{Name: "prompt", Type: String, Required: true, Min: 1, Max: 1500},
				str("model"), str("user"), between("anon_user_id", String, 1, 128),
				nullable(enum("background", "transparent", "opaque", "auto")),
				nullable(enum("moderation", "low", "auto")),
				nullable(between("n", Integer, 1, 1)),
				nullable(between("output_compression", Integer, 0, 100)),
				enum("output_format", "jpeg", "png", "webp"),
				nullable(enum("quality", "auto", "high", "medium", "low", "hd", "standard")),
				nullable(enum("response_format", "b64_json", "url")),
				nullable(enum("size", "auto", "256x256", "512x512", "1024x1024", "1536x1024", "1024x1536", "1792x1024", "1024x1792")),
				nullable(enum("style", "vivid", "natural")),
			}},
			Image: func(body map[string]any) (ImageOrder, *Problem) {
				order := ImageOrder{Count: 1, Format: text(body, "output_format", "png")}
				order.Width, order.Height = pixels(text(body, "size", ""))
				return order, nil
			},
			ImageReply: func(order ImageOrder, result ImageResult) Reply {
				item := map[string]any{"b64_json": result.Base64}
				if text(order.Body, "response_format", "") == "url" {
					// Documented as a data URL, not a link.
					item = map[string]any{"url": "data:image/" + order.Format + ";base64," + result.Base64}
				}
				return OK(map[string]any{"created": result.Created.Unix(), "data": []any{item}})
			},
		},
		{
			Kind: KindImage, Method: "POST", Path: "/api/v1/image/edit", Endpoint: scenario.EndpointImages, Form: FormAllowed,
			Schema: &Schema{Closed: true, Fields: []Field{
				required(str("image")),
				{Name: "prompt", Type: String, Required: true, Min: 1, Max: 32768},
				str("model"), str("modelId"), between("anon_user_id", String, 1, 128),
				enum("aspect_ratio", "auto", "1:1", "3:2", "16:9", "21:9", "9:16", "2:3", "3:4", "4:3", "4:5"),
				between("resolution", String, 1, 10),
				enum("output_format", "jpeg", "png", "webp"),
				boolean("disable_prompt_optimization_thinking"), boolean("enhance_prompt"),
				boolean("safe_mode"), boolean("transparent_background"),
			}},
			Image: func(body map[string]any) (ImageOrder, *Problem) {
				order := ImageOrder{Model: text(body, "modelId", ""), Count: 1, Format: text(body, "output_format", "png"), Delivery: DeliverBinary}
				order.Width, order.Height = frame(text(body, "resolution", "1K"), text(body, "aspect_ratio", "1:1"))
				return order, nil
			},
		},
		{
			// The top-level schema does not state additionalProperties, unlike
			// the image routes and video/retrieve.
			Kind: KindVideoSubmit, Method: "POST", Path: "/api/v1/video/queue", Endpoint: scenario.EndpointVideos,
			Schema: &Schema{Fields: slices.Concat([]Field{
				required(str("model")),
				required(enum("duration", veniceDurations()...)),
				between("prompt", String, 1, 32000),
				between("negative_prompt", String, 0, 32000),
				enum("aspect_ratio", "1:1", "2:1", "2:3", "3:2", "3:4", "4:3", "4:5", "5:4", "9:16", "9:21", "16:9", "21:9", "adaptive", "auto"),
				enum("resolution", "256p", "360p", "480p", "540p", "580p", "720p", "768p", "1080p", "1440p", "2160p", "2k", "4k", "1x", "2x", "4x", "2K", "480P", "768P", "1080P", "true_1080p"),
				enum("omni_reference_task_type", "auto", "reference", "edit", "extend"),
				enum("output_format", "mp4", "prores"),
				boolean("audio"), boolean("h264_output"),
				integer("upscale_factor"), integer("target_fps"), integer("slowdown_factor"),
				between("softness", Number, 1, 5), between("creativity", Number, 0, 1), between("realism", Number, 0, 1),
				between("sharp", Number, 0, 1), between("compression", Number, 0, 1), between("noise", Number, 0, 1),
				between("halo", Number, 0, 1), between("grain", Number, 0, 0.1), between("recover_detail", Number, 0, 1),
				between("image_strength", Number, 0, 1),
				between("camera_trajectory", Array, 2, 12), between("elements", Array, 0, 4), between("keyframes", Array, 0, 10),
				between("reference_image_urls", Array, 0, 30), between("reference_video_urls", Array, 0, 10),
				between("reference_audio_urls", Array, 0, 10), between("reference_document_urls", Array, 0, 1),
				between("scene_image_urls", Array, 0, 4),
				{Name: "consents", Type: Object},
			}, strs("enhancement_model", "image_url", "end_image_url", "audio_url", "video_url"))},
			NewID: uuidFrom,
			Accepted: func(job Job) Reply {
				return OK(map[string]any{"model": job.Model, "queue_id": job.ID})
			},
		},
		{
			Kind: KindVideoPoll, Method: "POST", Path: "/api/v1/video/retrieve", Endpoint: scenario.EndpointVideo,
			Schema: &Schema{Closed: true, Fields: []Field{
				required(str("model")), required(str("queue_id")), boolean("delete_media_on_completion"),
			}},
			JobID:   func(_ *http.Request, body map[string]any) string { return text(body, "queue_id", "") },
			Missing: apierr.New(http.StatusBadRequest, "invalid_request_error", "invalid_parameter", "Invalid queue_id").WithParam("queue_id"),
			Poll: func(j Job) Reply {
				switch j.Status {
				case job.StatusCompleted:
					return Reply{Status: http.StatusOK, Raw: j.Content, ContentType: "video/mp4"}
				case job.StatusExpired:
					return Reply{Err: apierr.New(http.StatusNotFound, "invalid_request_error", "not_found", "Media could not be found. It may have expired or been deleted.")}
				case job.StatusFailed, job.StatusCancelled:
					return Reply{Err: apierr.New(http.StatusInternalServerError, "server_error", "inference_failed", failure(j, "Inference processing failed"))}
				}
				return OK(map[string]any{"status": "PROCESSING", "average_execution_time": 145000, "execution_duration": j.Elapsed.Milliseconds()})
			},
		},
		{
			Kind: KindVideoComplete, Method: "POST", Path: "/api/v1/video/complete", Endpoint: scenario.EndpointVideo,
			Schema: &Schema{Fields: []Field{required(str("model")), required(str("queue_id"))}},
			JobID:  func(_ *http.Request, body map[string]any) string { return text(body, "queue_id", "") },
			Missing: apierr.New(http.StatusBadRequest, "invalid_request_error", "invalid_parameter", "Invalid queue_id").
				WithParam("queue_id"),
			Poll: func(Job) Reply { return OK(map[string]any{"success": true}) },
		},
	},
}

func failure(j Job, fallback string) string {
	if j.Error != "" {
		return j.Error
	}
	return fallback
}

// pixels parses an already validated size, defaulting to 1024x1024.
func pixels(size string) (int, int) {
	if width, height, ok := parsePixels(size); ok {
		return width, height
	}
	return 1024, 1024
}

var veniceRatios = []string{"1:1", "16:9", "9:16"}

// veniceHint picks the listed ratio nearest to a size, and the tier by its
// long edge.
func veniceHint(width, height int) (int, int) {
	want, best, nearest := float64(width)/float64(height), "", math.Inf(1)
	for _, ratio := range veniceRatios {
		w, h := frame("1K", ratio)
		if distance := math.Abs(math.Log(want * float64(h) / float64(w))); distance < nearest {
			best, nearest = ratio, distance
		}
	}
	tier := "1K"
	if edge := max(width, height); edge > 3072 {
		tier = "4K"
	} else if edge > 1536 {
		tier = "2K"
	}
	return frame(tier, best)
}

func veniceDurations() []string {
	durations := []string{"-1", "1 gen", "auto", "Auto"}
	for seconds := 1; seconds <= 30; seconds++ {
		durations = append(durations, strconv.Itoa(seconds)+"s")
	}
	return durations
}

// uuidFrom formats the random part as a UUID, the documented example form.
func uuidFrom(random string) string {
	sum := sha256.Sum256([]byte(random))
	id := hex.EncodeToString(sum[:16])
	return id[:8] + "-" + id[8:12] + "-" + id[12:16] + "-" + id[16:20] + "-" + id[20:]
}

func veniceModels(query url.Values, models []config.Model) (any, *Problem) {
	want := query.Get("type")
	if want == "" || want == "code" {
		want = "text"
	}
	known := []string{"asr", "decision", "embedding", "image", "music", "text", "tts", "upscale", "inpaint", "video", "all"}
	if !slices.Contains(known, want) {
		return nil, &Problem{Param: "type", Message: "type must be one of " + strings.Join(known, ", ") + ", code"}
	}
	data := collect(models, func(model config.Model) map[string]any {
		typ := veniceTypes[kind(model)]
		if typ == "" || want != "all" && want != typ {
			return nil
		}
		spec := map[string]any{"name": displayName(model), "privacy": "private", "offline": false, "traits": []string{}}
		switch typ {
		case "image":
			spec["constraints"] = map[string]any{
				"promptCharacterLimit": 7500, "widthHeightDivisor": 8,
				"steps":        map[string]int{"default": 25, "max": 50},
				"aspectRatios": veniceRatios, "defaultAspectRatio": "1:1",
				"resolutions": []string{"1K", "2K", "4K"}, "defaultResolution": "1K",
			}
		case "video":
			spec["constraints"] = map[string]any{
				"model_type": "text-to-video", "aspect_ratios": []string{"16:9", "9:16"}, "audio": true, "audio_configurable": true,
				"resolutions": []string{"1080p", "720p", "480p"}, "durations": []string{"5s", "10s"},
			}
		case "text":
			spec["availableContextTokens"] = model.ContextWindow
			spec["maxCompletionTokens"] = model.MaxOutputTokens
			spec["capabilities"] = map[string]bool{
				"supportsFunctionCalling": model.HasCapability("tools"), "supportsVision": model.HasCapability("vision"),
				"supportsReasoning": model.HasCapability("reasoning"), "supportsResponseSchema": model.HasCapability("structured_output"),
			}
		}
		return map[string]any{
			"id": model.ID, "type": typ, "object": "model", "created": model.Created, "owned_by": "venice.ai", "model_spec": spec,
		}
	})
	return map[string]any{"object": "list", "type": want, "data": data}, nil
}
