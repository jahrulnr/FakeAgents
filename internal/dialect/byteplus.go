package dialect

import (
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jahrulnr/fakeagents/internal/apierr"
	"github.com/jahrulnr/fakeagents/internal/scenario"
)

// byteplus has neither n nor aspect_ratio: size is a tier or pixels, several
// images come from sequential generation, and references ride on the
// generation route.
var byteplus = &Dialect{
	Name: "byteplus", Title: "BytePlus ModelArk", Hosts: []string{"ark.ap-southeast.bytepluses.com"},
	Error: func(_ ErrorAt, err *apierr.Error) any {
		code := map[int]string{
			http.StatusBadRequest: "InvalidParameter", http.StatusUnauthorized: "AuthenticationError",
			http.StatusNotFound: "NotFound", http.StatusTooManyRequests: "RateLimitExceeded",
		}[err.Status]
		if code == "" {
			code = "InternalServiceError"
		}
		return map[string]any{"error": map[string]any{"code": code, "message": err.Message}}
	},
	Sources: []string{"https://docs.byteplus.com/docs/en/modelark/image-generation-api.md"},
	Unverified: []string{
		"error code words (the docs give the shape only)",
		"the model list (no public contract was found, so GET /api/v3/models is not served)",
	},
	Routes: []Route{
		chatRoute("/api/v3/chat/completions"),
		{
			Kind: KindImage, Method: "POST", Path: "/api/v3/images/generations", Endpoint: scenario.EndpointImages, AssetTTL: 24 * time.Hour,
			Schema: &Schema{Fields: []Field{
				required(str("model")), required(str("prompt")),
				{Name: "image", Type: String | Array, Check: func(value any) string {
					if images, ok := value.([]any); ok && (len(images) == 0 || len(images) > 14) {
						return "image accepts 1 to 14 reference images"
					}
					return ""
				}},
				{Name: "size", Type: String, Check: byteplusSize},
				enum("sequential_image_generation", "auto", "disabled"),
				{Name: "sequential_image_generation_options", Type: Object, Check: func(value any) string {
					options := value.(map[string]any)
					if count := number(options, "max_images", 15); count < 1 || count > 15 {
						return "sequential_image_generation_options.max_images must be between 1 and 15"
					}
					return ""
				}},
				enum("response_format", "url", "b64_json"), enum("output_format", "png", "jpeg"),
				enum("background", "auto", "transparent", "opaque"),
				boolean("stream"), boolean("watermark"), between("safety_identifier", String, 0, 64),
				{Name: "optimize_prompt_options", Type: Object},
				boolean("layer_decomposition"), {Name: "layer_decomposition_options", Type: Object},
			}},
			Image: func(body map[string]any) (ImageOrder, *Problem) {
				for _, name := range []string{"stream", "layer_decomposition"} {
					if body[name] == true {
						return ImageOrder{}, &Problem{Param: name, Message: name + " is not simulated by FakeAgents"}
					}
				}
				order := ImageOrder{Count: 1, Format: text(body, "output_format", "jpeg"), Delivery: DeliverURL}
				if text(body, "response_format", "") == "b64_json" {
					order.Delivery = DeliverBase64
				}
				size := text(body, "size", "2K")
				if width, height, ok := parsePixels(size); ok {
					order.Width, order.Height = width, height
				} else {
					order.Width, order.Height = frame(size, "1:1")
				}
				if text(body, "sequential_image_generation", "") == "auto" {
					options, _ := body["sequential_image_generation_options"].(map[string]any)
					// References and results share a budget of 15 images.
					order.Count = max(1, min(number(options, "max_images", 15), 15-byteplusInputs(body)))
				}
				return order, nil
			},
			ImageReply: func(order ImageOrder, result ImageResult) Reply {
				size := pixelText(order.Width, order.Height)
				tokens := order.Count * order.Width * order.Height / 256
				return OK(map[string]any{
					"created": result.Created.Unix(), "model": order.Model,
					"data": imageData(order, result, func(item map[string]any) { item["size"], item["output_format"] = size, order.Format }),
					"usage": map[string]int{
						"generated_images": order.Count, "input_images": byteplusInputs(order.Body), "output_tokens": tokens, "total_tokens": tokens,
					},
				})
			},
		},
	},
}

func byteplusInputs(body map[string]any) int {
	switch typed := body["image"].(type) {
	case string:
		return 1
	case []any:
		return len(typed)
	}
	return 0
}

// byteplusSize applies the Seedream 4.0 limits, the widest documented range.
func byteplusSize(value any) string {
	size := value.(string)
	if slices.Contains([]string{"1K", "1.5K", "2K", "3K", "4K"}, strings.ToUpper(size)) {
		return ""
	}
	width, height, ok := parsePixels(size)
	if !ok {
		return "size must be a tier such as 2K or WIDTHxHEIGHT"
	}
	if total := width * height; total < 921600 || total > 16777216 {
		return "size must have between 921600 and 16777216 pixels"
	}
	if width > 16*height || height > 16*width {
		return "size must have an aspect ratio between 1/16 and 16"
	}
	return ""
}
