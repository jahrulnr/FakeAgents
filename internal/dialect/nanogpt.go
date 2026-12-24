package dialect

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/jahrulnr/fakeagents/internal/apierr"
	"github.com/jahrulnr/fakeagents/internal/config"
	"github.com/jahrulnr/fakeagents/internal/job"
	"github.com/jahrulnr/fakeagents/internal/scenario"
)

var nanoLegacyImages = []string{"imageDataUrl", "imageDataUrls", "image_url", "images"}

// nanogpt keeps media out of /models entirely: each kind has its own list. Its
// video API lives outside /v1 and answers a poll in a nested envelope.
var nanogpt = &Dialect{
	Name: "nanogpt", Title: "NanoGPT", Hosts: []string{"api.nano-gpt.com", "nano-gpt.com"},
	BillingStatus: http.StatusPaymentRequired,
	Error: func(at ErrorAt, err *apierr.Error) any {
		if !strings.Contains(at.Path, "/v1/") {
			return map[string]any{"error": err.Status, "message": err.Message}
		}
		detail := map[string]any{"message": err.Message, "type": err.Type, "code": err.Code}
		body := map[string]any{"error": detail}
		if err.Param != "" {
			detail["param"] = err.Param
		}
		if at.Path == "/api/v1/images" {
			delete(detail, "param")
			if err.Param != "" {
				detail["parameter"] = err.Param
			}
			body["code"] = err.Code
		}
		return body
	},
	Sources: []string{
		"https://docs.nano-gpt.com/api-reference/endpoint/models.md",
		"https://docs.nano-gpt.com/api-reference/endpoint/image-models.md",
		"https://docs.nano-gpt.com/api-reference/endpoint/video-models.md",
		"https://docs.nano-gpt.com/api-reference/endpoint/audio-models.md",
		"https://docs.nano-gpt.com/api-reference/endpoint/embedding-models.md",
		"https://docs.nano-gpt.com/api-reference/endpoint/rerank.md",
		"https://docs.nano-gpt.com/api-reference/endpoint/image-api-models.md",
		"https://docs.nano-gpt.com/api-reference/endpoint/image-api-model-endpoints.md",
		"https://docs.nano-gpt.com/api-reference/endpoint/image-api-generate.md",
		"https://docs.nano-gpt.com/api-reference/endpoint/image-generation-openai.md",
		"https://docs.nano-gpt.com/api-reference/endpoint/video-generation.md",
		"https://docs.nano-gpt.com/api-reference/endpoint/video-status-unified.md",
		"https://docs.nano-gpt.com/api-reference/video-generation.md",
		"https://docs.nano-gpt.com/api-reference/miscellaneous/error-handling.md",
	},
	Unverified: []string{
		"the entries of /api/v1/rerank-models (the docs give the path only)",
		"the error for an unknown image model",
		"the success body of POST /api/v1/images (the /v1/images/generations body is used)",
		"the poll body: the examples show the nested form used here, the OpenAPI schema a flat one",
	},
	Routes: slices.Concat([]Route{
		modelsRoute("/api/v1/models", nanoTextModels),
		modelsRoute("/api/v1/image-models", nanoModels(false, "image")),
		modelsRoute("/api/v1/video-models", nanoModels(false, "video")),
		modelsRoute("/api/v1/audio-models", nanoModels(false, "speech", "transcription")),
		modelsRoute("/api/v1/embedding-models", listOf(nanoEmbedding)),
		modelsRoute("/api/v1/rerank-models", listOf(nanoRerank)),
		modelsRoute("/api/v1/images/models", nanoModels(true, "image")),
		{
			// Model ids contain slashes, so the pattern cannot end in /endpoints.
			Kind: KindModel, Method: "GET", Path: "/api/v1/images/models/{path...}", Endpoint: scenario.EndpointModels, Model: nanoImageEndpoints,
		},
		chatRoute("/api/v1/chat/completions"),
		{
			Kind: KindImage, Method: "POST", Path: "/api/v1/images", Endpoint: scenario.EndpointImages, AssetTTL: 24 * time.Hour,
			Schema: &Schema{Fields: slices.Concat([]Field{
				between("n", Integer, 1, 10), between("nImages", Integer, 1, 10), integer("seed"),
				{Name: "aspect_ratio", Type: String, Check: checkRatio("aspect_ratio")},
				boolean("stream"), {Name: "provider", Type: Object}, array("imageDataUrls"), array("images"),
				{Name: "input_references", Type: Array | String | Object},
				{Name: "image_url", Type: String | Object},
			}, strs("model", "prompt", "resolution", "quality", "output_format", "imageDataUrl"))},
			Image: nanoImage,
			ImageReply: func(order ImageOrder, result ImageResult) Reply {
				return nanoImageReply(order, result)
			},
		},
		{
			Kind: KindVideoSubmit, Method: "POST", Path: "/api/generate-video", Endpoint: scenario.EndpointVideos, AssetTTL: 24 * time.Hour,
			Schema: &Schema{Fields: slices.Concat([]Field{
				required(str("model")),
				// The docs type duration as a string, unlike most providers.
				str("duration"), enum("seconds", "4", "8", "12"),
				{Name: "aspect_ratio", Type: String, Check: checkRatio("aspect_ratio")},
				{Name: "seed", Type: Number | String}, boolean("generateAudio"),
				boolean("camera_fix"), boolean("pro_mode"), integer("num_frames"),
			}, strs("prompt", "script", "negative_prompt", "resolution", "mode", "callback_url", "voice_id",
				"imageUrl", "imageDataUrl", "videoUrl", "videoDataUrl", "audioUrl", "audioDataUrl"))},
			Check: func(body map[string]any) *Problem {
				for _, name := range []string{"prompt", "script", "imageUrl", "imageDataUrl", "videoUrl", "videoDataUrl"} {
					if text(body, name, "") != "" {
						return nil
					}
				}
				return &Problem{Param: "prompt", Code: CodeMissing, Message: "prompt is required"}
			},
			NewID: func(random string) string { return "vid_" + random },
			Accepted: func(job Job) Reply {
				return Reply{Status: http.StatusAccepted, Body: map[string]any{
					"runId": job.ID, "id": job.ID, "model": job.Model, "status": "pending", "cost": 0,
					"paymentSource": "USD", "remainingBalance": 100,
				}}
			},
		},
		{
			Kind: KindVideoPoll, Method: "GET", Path: "/api/video/status", Endpoint: scenario.EndpointVideo,
			JobID: func(r *http.Request, _ map[string]any) string {
				query := r.URL.Query()
				if id := query.Get("requestId"); id != "" {
					return id
				}
				return query.Get("runId")
			},
			Poll: func(j Job) Reply {
				data := map[string]any{"requestId": j.ID}
				switch j.Status {
				case job.StatusPending:
					data["status"] = "IN_QUEUE"
				case job.StatusInProgress:
					data["status"], data["details"] = "IN_PROGRESS", "Video is being generated"
				case job.StatusFailed:
					data["status"], data["error"] = "FAILED", failure(j, "Video generation failed")
					data["isNSFWError"], data["userFriendlyError"] = false, failure(j, "Video generation failed")
				case job.StatusCancelled:
					data["status"] = "CANCELED"
				default:
					data["status"], data["cost"] = "COMPLETED", 0
					data["output"] = map[string]any{"video": map[string]any{"url": j.URL}}
				}
				return OK(map[string]any{"requestId": j.ID, "model": j.Model, "data": data})
			},
		},
	}, nanoOpenAIImages("/v1/images/generations"), nanoOpenAIImages("/api/v1/images/generations")),
}

func nanoOpenAIImages(path string) []Route {
	return []Route{{
		Kind: KindImage, Method: "POST", Path: path, Endpoint: scenario.EndpointImages, AssetTTL: 24 * time.Hour,
		Schema: &Schema{Fields: slices.Concat([]Field{
			required(str("prompt")), between("n", Integer, 1, 10),
			{Name: "size", Type: String, Check: checkNanoSize},
			enum("response_format", "b64_json", "url"),
			enum("output_format", "png", "jpeg", "webp", "gif"),
			between("output_compression", Integer, 0, 100), integer("seed"),
			{Name: "strength", Type: Number}, {Name: "guidance_scale", Type: Number}, integer("num_inference_steps"),
			boolean("kontext_max_mode"), array("imageDataUrls"), array("image_edit_details"),
		}, strs("model", "user", "imageDataUrl", "maskDataUrl", "quality", "background"))},
		Image: func(body map[string]any) (ImageOrder, *Problem) {
			order := ImageOrder{Count: number(body, "n", 1), Format: "png"}
			if edge, ok := tiers[strings.ToLower(text(body, "size", ""))]; ok {
				order.Width, order.Height = edge, edge
			} else {
				order.Width, order.Height = pixels(text(body, "size", ""))
			}
			if format := text(body, "output_format", ""); format == "jpeg" || format == "webp" {
				order.Format = format
			}
			if text(body, "response_format", "") == "url" {
				order.Delivery = DeliverURL
			}
			return order, nil
		},
		ImageReply: nanoImageReply,
	}}
}

// checkNanoSize accepts pixels, a tier, or auto: size may be any
// model-specific resolution.
func checkNanoSize(value any) string {
	size := value.(string)
	if _, ok := tiers[strings.ToLower(size)]; ok || size == "auto" {
		return ""
	}
	return checkPixels("size")(value)
}

func nanoImage(body map[string]any) (ImageOrder, *Problem) {
	if text(body, "model", "") == "" {
		return ImageOrder{}, &Problem{Param: "model", Code: "missing_model", Message: "model is required."}
	}
	if body["stream"] == true {
		return ImageOrder{}, &Problem{Param: "stream", Code: "unsupported_stream", Message: "stream: true is not supported yet."}
	}
	if provider, _ := body["provider"].(map[string]any); len(provider) > 0 {
		return ImageOrder{}, &Problem{Param: "provider", Code: "unsupported_provider_options", Message: "Provider selection and passthrough options are not supported yet."}
	}
	if references, present := body["input_references"]; present {
		if !nanoReferences(references) {
			return ImageOrder{}, &Problem{Param: "input_references", Code: "invalid_input_references",
				Message: "input_references must be an array of image URL strings, data URLs, or image_url objects."}
		}
		for _, name := range nanoLegacyImages {
			if body[name] != nil {
				return ImageOrder{}, &Problem{Param: "input_references", Code: "conflicting_image_inputs",
					Message: "Use input_references or image input aliases, not both."}
			}
		}
	}
	if text(body, "prompt", "") == "" {
		return ImageOrder{}, &Problem{Param: "prompt", Code: CodeMissing, Message: "prompt is required."}
	}
	order := ImageOrder{Count: number(body, "nImages", number(body, "n", 1)), Format: "png"}
	if format := text(body, "output_format", ""); format == "jpeg" || format == "webp" {
		order.Format = format
	}
	resolution := text(body, "resolution", "1k")
	if width, height, ok := parsePixels(resolution); ok {
		order.Width, order.Height = min(width, maxEdge), min(height, maxEdge)
	} else {
		order.Width, order.Height = frame(resolution, text(body, "aspect_ratio", "1:1"))
	}
	return order, nil
}

func nanoReferences(value any) bool {
	items, ok := value.([]any)
	if !ok {
		return false
	}
	for _, item := range items {
		switch typed := item.(type) {
		case string:
			ok = typed != ""
		case map[string]any:
			nested, _ := typed["image_url"].(map[string]any)
			ok = typed["type"] == "image_url" && text(nested, "url", "") != ""
		default:
			ok = false
		}
		if !ok {
			return false
		}
	}
	return true
}

func nanoImageReply(order ImageOrder, result ImageResult) Reply {
	return OK(map[string]any{
		"created": result.Created.Unix(), "data": imageData(order, result, nil),
		"cost": 0, "paymentSource": "USD", "remainingBalance": 100,
	})
}

func nanoModels(imageAPI bool, kinds ...string) func(url.Values, []config.Model) (any, *Problem) {
	return func(query url.Values, models []config.Model) (any, *Problem) {
		detailed := query.Get("detailed") != "false"
		wanted := kinds
		if audio := query.Get("type"); audio != "" && slices.Contains(wanted, "speech") {
			switch audio {
			case "tts":
				wanted = []string{"speech"}
			case "stt":
				wanted = []string{"transcription"}
			case "all":
			default:
				return nil, &Problem{Param: "type", Code: CodeValue, Message: "type must be all, tts, or stt"}
			}
		}
		data := collect(models, func(model config.Model) map[string]any {
			modality := kind(model)
			if !slices.Contains(wanted, modality) {
				return nil
			}
			entry := base(model)
			if !detailed {
				return entry
			}
			entry["name"] = displayName(model)
			entry["description"] = "Simulated model served by FakeAgents."
			architecture := modalities(model)
			entry["architecture"] = architecture
			switch {
			case imageAPI:
				delete(entry, "object")
				entry["capabilities"] = nanoImageCapabilities(model)
				entry["supports_streaming"], entry["category"] = false, "image"
				entry["endpoints"] = "/api/v1/images/models/" + model.ID + "/endpoints"
				entry["supported_parameters"] = nanoImageParameters()
			case modality == "image":
				architecture["modality"] = "text->image"
				entry["capabilities"] = nanoImageCapabilities(model)
				entry["pricing"] = map[string]any{"per_image": map[string]float64{"1024*1024": 0}, "currency": "USD"}
				entry["supported_parameters"] = map[string]any{"resolutions": []string{"1024x1024", "1536x1024"}, "max_images": 10}
			case modality == "video":
				architecture["modality"] = "text->video"
				entry["capabilities"] = map[string]bool{
					"video_generation": true, "text_to_video": true,
					"image_to_video": slices.Contains(model.InputModalities, "image"), "audio_generation": false,
				}
				entry["pricing"] = map[string]any{"currency": "USD"}
				entry["supported_parameters"] = map[string]any{"durations": []string{"5", "10"}, "resolutions": []string{"720p", "1080p"}}
			default:
				architecture["modality"] = map[string]string{"speech": "text->audio", "transcription": "audio->text"}[modality]
				entry["capabilities"] = map[string]bool{"text_to_speech": modality == "speech", "speech_to_text": modality == "transcription"}
				entry["pricing"] = map[string]any{"currency": "USD"}
				entry["supported_parameters"] = map[string]any{}
			}
			return entry
		})
		body := list(data)
		body["meta"] = map[string]any{"count": len(data), "generated_at": time.Unix(1700000000, 0).UTC().Format(time.RFC3339)}
		return body, nil
	}
}

func nanoTextModels(query url.Values, models []config.Model) (any, *Problem) {
	return list(collect(models, func(model config.Model) map[string]any {
		if kind(model) != "text" {
			return nil
		}
		entry := base(model)
		if query.Get("detailed") != "true" {
			return entry
		}
		entry["name"], entry["description"] = displayName(model), "Simulated model served by FakeAgents."
		entry["context_length"], entry["max_output_tokens"] = model.ContextWindow, model.MaxOutputTokens
		entry["supported_service_tiers"] = []string{}
		entry["capabilities"] = map[string]bool{
			"vision": model.HasCapability("vision"), "video_input": slices.Contains(model.InputModalities, "video"),
			"audio_input": slices.Contains(model.InputModalities, "audio"), "reasoning": model.HasCapability("reasoning"),
			"tool_calling": model.HasCapability("tools"), "parallel_tool_calls": model.HasCapability("tools"),
			"structured_output": model.HasCapability("structured_output"), "pdf_upload": false, "batch_api": false,
		}
		entry["pricing"] = map[string]any{
			"prompt": price(model, "prompt") * 1e6, "completion": price(model, "completion") * 1e6, "currency": "USD", "unit": "per_million_tokens",
		}
		return entry
	})), nil
}

func nanoEmbedding(model config.Model) map[string]any {
	if kind(model) != "embeddings" {
		return nil
	}
	entry := base(model)
	entry["name"], entry["description"] = displayName(model), "Simulated model served by FakeAgents."
	entry["dimensions"], entry["max_dimensions"], entry["supports_dimensions"] = model.Dimensions, model.Dimensions, true
	entry["max_tokens"], entry["zero_data_retention"] = model.ContextWindow, false
	entry["pricing"] = map[string]any{"per_million_tokens": price(model, "prompt") * 1e6, "currency": "USD"}
	return entry
}

// nanoRerank borrows the embedding entry: the docs name the path only.
func nanoRerank(model config.Model) map[string]any {
	if kind(model) != "rerank" {
		return nil
	}
	entry := base(model)
	entry["name"], entry["description"] = displayName(model), "Simulated model served by FakeAgents."
	entry["max_tokens"] = model.ContextWindow
	entry["pricing"] = map[string]any{"per_million_tokens": price(model, "prompt") * 1e6, "currency": "USD"}
	return entry
}

func nanoImageEndpoints(r *http.Request, models []config.Model) any {
	id, ok := strings.CutSuffix(r.PathValue("path"), "/endpoints")
	index := slices.IndexFunc(models, func(model config.Model) bool { return model.ID == id && kind(model) == "image" })
	if !ok || index < 0 {
		return nil
	}
	endpoint := map[string]any{
		"provider_name": "FakeAgents", "provider_slug": "fakeagents", "provider_tag": nil,
		"supported_parameters": nanoImageParameters(), "allowed_passthrough_parameters": []string{}, "supports_streaming": false,
		"pricing": []any{
			map[string]any{"billable": "output_image", "unit": "image", "cost_usd": 0, "resolution": "1k"},
			map[string]any{"billable": "output_image", "unit": "image", "cost_usd": 0, "resolution": "2k"},
		},
	}
	if slices.Contains(models[index].InputModalities, "image") {
		endpoint["input_reference_constraints"] = map[string]any{
			"max_items": 16,
			"route": map[string]any{
				"min_width": 8, "min_height": 8, "max_bytes": 31457280, "formats": []string{"png", "jpeg", "webp"}, "source": "route-preflight",
			},
		}
	}
	return map[string]any{"id": id, "endpoints": []any{endpoint}}
}

func nanoImageParameters() map[string]any {
	return map[string]any{
		"resolution": map[string]any{"type": "enum", "values": []string{"1k", "2k"}, "default": "1k"},
		"n":          map[string]any{"type": "range", "min": 1, "max": 10, "default": 1},
	}
}

func nanoImageCapabilities(model config.Model) map[string]bool {
	return map[string]bool{
		"image_generation": true, "image_to_image": slices.Contains(model.InputModalities, "image"), "inpainting": false, "nsfw": false,
	}
}
