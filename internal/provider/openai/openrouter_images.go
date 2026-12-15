package openai

import (
	"encoding/base64"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/jahrulnr/fakeagents/internal/apierr"
	"github.com/jahrulnr/fakeagents/internal/engine"
	"github.com/jahrulnr/fakeagents/internal/httpx"
	"github.com/jahrulnr/fakeagents/internal/job"
	"github.com/jahrulnr/fakeagents/internal/provider/shared"
	"github.com/jahrulnr/fakeagents/internal/scenario"
	"github.com/jahrulnr/fakeagents/internal/sse"
)

type openRouterImageRequest struct {
	Model          string
	Prompt         string
	References     []string
	N              int
	ResponseFormat string
	Size           string
	Width          int
	Height         int
	Quality        string
	OutputFormat   string
	Background     string
	Compression    int
	Stream         bool
}

var openRouterImageAspectRatios = map[string]bool{
	"auto": true, "1:1": true, "1:2": true, "1:3": true, "1:4": true, "1:8": true,
	"2:1": true, "2:3": true, "3:1": true, "2.35:1": true, "3:2": true, "3:4": true,
	"4:1": true, "4:3": true, "4:5": true, "5:2": true, "5:4": true, "5:7": true,
	"7:5": true, "8:1": true, "9:16": true, "16:9": true, "9:19.5": true, "19.5:9": true,
	"9:20": true, "20:9": true, "9:21": true, "21:9": true,
}

// OpenRouterImages handles POST /api/v1/images and its OpenAI-compatible alias.
func (h *Handler) OpenRouterImages(w http.ResponseWriter, r *http.Request) {
	body, apiErr := httpx.ReadBody(w, r, h.cfg.Server.MaxBodyBytes)
	if apiErr != nil {
		h.fail(w, r, h.options(r), apiErr)
		return
	}
	var raw map[string]any
	if apiErr := httpx.DecodeBytes(body, &raw); apiErr != nil {
		h.fail(w, r, h.options(r), apiErr)
		return
	}
	req, ok := h.parseOpenRouterImageRequest(w, r, raw, true)
	if !ok {
		return
	}
	if r.URL.Path == "/api/v1/images/generations" && req.ResponseFormat == "url" {
		h.mediaError(w, r, "response_format", "The generations alias accepts response_format b64_json only.")
		return
	}

	plan := h.openRouterPlan(w, r, scenario.EndpointImages, req.Model, req.Prompt, raw, req.Stream)
	if plan == nil {
		return
	}
	imageBytes, err := h.encodeGeneratedImage(req.Prompt, req.Width, req.Height, req.Background, req.OutputFormat, req.Compression)
	if err != nil {
		h.fixtureError(w, r, "Unable to read image fixture.")
		return
	}
	mediaType := "image/" + req.OutputFormat
	inputTokens := plan.Usage.InputTokens + plan.Usage.CachedTokens + plan.Usage.CacheWriteTokens
	usage := map[string]any{"prompt_tokens": inputTokens, "completion_tokens": 0, "total_tokens": inputTokens, "cost": 0}
	encoded := base64.StdEncoding.EncodeToString(imageBytes)

	if req.Stream {
		h.streamOpenRouterImage(w, r, plan, encoded, mediaType, usage)
		return
	}
	if h.clock.Sleep(r.Context(), plan.Latency.Total) != nil {
		return
	}

	data := make([]map[string]any, req.N)
	if req.ResponseFormat == "url" {
		id := fmt.Sprintf("gen-img-%d-%s", h.clock.Now().Unix(), h.ids.Raw(20))
		contentURL := h.openRouterBaseURL(r) + "/api/v1/images/jobs/" + id + "/content"
		urls := make([]string, req.N)
		for i := range urls {
			urls[i] = contentURL
			if i > 0 {
				urls[i] += "?index=" + strconv.Itoa(i)
			}
		}
		_, failure, progress, expiresIn := openRouterJobLifecycle(plan)
		h.jobs.Create(id, job.Spec{
			Kind: job.KindImage, Model: plan.Model, States: []string{job.StatusCompleted}, Error: failure,
			Progress: progress, URLs: urls, MediaType: mediaType, Usage: usage, Content: imageBytes,
			ContentType: mediaType, ExpiresIn: expiresIn,
		})
		entry, _ := h.jobs.Get(id)
		for i := range data {
			data[i] = map[string]any{"url": urls[i], "media_type": mediaType}
		}
		response := map[string]any{"created": plan.CreatedAt.Unix(), "data": data, "usage": usage}
		if !entry.ExpiresAt.IsZero() {
			response["expires_at"] = entry.ExpiresAt.Unix()
		}
		_ = httpx.WriteJSON(w, http.StatusOK, response)
		return
	}
	for i := range data {
		data[i] = map[string]any{"b64_json": encoded, "media_type": mediaType}
	}
	_ = httpx.WriteJSON(w, http.StatusOK, map[string]any{"created": plan.CreatedAt.Unix(), "data": data, "usage": usage})
}

func (h *Handler) streamOpenRouterImage(w http.ResponseWriter, r *http.Request, plan *engine.Plan, encoded, mediaType string, usage map[string]any) {
	if h.clock.Sleep(r.Context(), plan.Latency.FirstToken) != nil {
		return
	}
	writer := sse.New(w)
	writer.Start()
	writeEvent := func(payload any) bool {
		if r.Context().Err() != nil || plan.Stream.AbortAfterChunks > 0 && writer.Count() >= plan.Stream.AbortAfterChunks {
			return false
		}
		if writer.Data(payload) != nil {
			return false
		}
		if plan.Stream.Error != nil && plan.Stream.ErrorAfterChunks > 0 && writer.Count() >= plan.Stream.ErrorAfterChunks {
			_ = writer.Data(map[string]any{"type": "error", "error": map[string]any{"message": plan.Stream.Error.Message}})
			return false
		}
		return h.clock.Sleep(r.Context(), plan.Latency.Chunk) == nil
	}
	partial := map[string]any{"type": "image_generation.partial_image", "partial_image_index": 0, "b64_json": encoded}
	if !writeEvent(partial) {
		return
	}
	completed := map[string]any{"type": "image_generation.completed", "b64_json": encoded, "created": plan.CreatedAt.Unix(), "media_type": mediaType, "usage": usage}
	if !writeEvent(completed) {
		return
	}
	if plan.Stream.OmitDone || !h.cfg.Defaults.Stream.SendDoneEnabled() {
		return
	}
	_ = writer.RawData([]byte("[DONE]"))
}

// OpenRouterImageJobs handles POST /api/v1/images/jobs.
func (h *Handler) OpenRouterImageJobs(w http.ResponseWriter, r *http.Request) {
	body, apiErr := httpx.ReadBody(w, r, h.cfg.Server.MaxBodyBytes)
	if apiErr != nil {
		h.fail(w, r, h.options(r), apiErr)
		return
	}
	var raw map[string]any
	if apiErr := httpx.DecodeBytes(body, &raw); apiErr != nil {
		h.fail(w, r, h.options(r), apiErr)
		return
	}
	req, ok := h.parseOpenRouterImageRequest(w, r, raw, false)
	if !ok {
		return
	}
	plan := h.openRouterPlan(w, r, scenario.EndpointImagesJobs, req.Model, req.Prompt, raw)
	if plan == nil {
		return
	}
	if h.clock.Sleep(r.Context(), plan.Latency.Total) != nil {
		return
	}
	imageBytes, err := h.encodeGeneratedImage(req.Prompt, req.Width, req.Height, req.Background, req.OutputFormat, req.Compression)
	if err != nil {
		h.fixtureError(w, r, "Unable to read image fixture.")
		return
	}
	mediaType := "image/" + req.OutputFormat
	inputTokens := plan.Usage.InputTokens + plan.Usage.CachedTokens + plan.Usage.CacheWriteTokens
	usage := map[string]any{"prompt_tokens": inputTokens, "completion_tokens": 0, "total_tokens": inputTokens, "cost": 0}
	id := fmt.Sprintf("gen-img-%d-%s", h.clock.Now().Unix(), h.ids.Raw(20))
	base := h.openRouterBaseURL(r)
	contentURL := base + "/api/v1/images/jobs/" + id + "/content"
	urls := make([]string, req.N)
	for i := range urls {
		urls[i] = contentURL
		if i > 0 {
			urls[i] += "?index=" + strconv.Itoa(i)
		}
	}
	states, failure, progress, expiresIn := openRouterJobLifecycle(plan)
	entry := h.jobs.Create(id, job.Spec{
		Kind: job.KindImage, Model: plan.Model, States: states, Error: failure, Progress: progress,
		URLs: urls, MediaType: mediaType, Usage: usage, Content: imageBytes, ContentType: mediaType,
		ExpiresIn: expiresIn,
	})
	writeOpenRouterJobAccepted(w, entry, base+"/api/v1/images/jobs/"+id)
}

// OpenRouterImageJob handles GET /api/v1/images/jobs/{jobId}.
func (h *Handler) OpenRouterImageJob(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("jobId")
	entry, exists := h.jobs.Get(id)
	if !exists || entry.Kind != string(job.KindImage) {
		openRouterJobNotFound(w, r, h, "Image generation")
		return
	}
	shared.Record(r, apierr.ProviderOpenAI, scenario.EndpointImagesJob, entry.Model, "", "", 0, false)
	payload := map[string]any{
		"id": entry.ID, "generation_id": entry.ID,
		"polling_url": h.openRouterBaseURL(r) + "/api/v1/images/jobs/" + entry.ID,
		"status":      entry.Status, "progress": entry.Progress,
	}
	if entry.StatusDetail != "" {
		payload["status_detail"] = entry.StatusDetail
	}
	switch entry.Status {
	case job.StatusCompleted:
		payload["urls"] = entry.URLs
		payload["expires_at"] = entry.ExpiresAt.Unix()
		payload["usage"] = entry.Usage
	case job.StatusFailed:
		payload["error"] = entry.Error
	}
	_ = httpx.WriteJSON(w, http.StatusOK, payload)
}

// OpenRouterImageJobContent handles GET /api/v1/images/jobs/{jobId}/content.
func (h *Handler) OpenRouterImageJobContent(w http.ResponseWriter, r *http.Request) {
	entry, exists := h.jobs.Get(r.PathValue("jobId"))
	if !exists || entry.Kind != string(job.KindImage) {
		openRouterJobNotFound(w, r, h, "Image generation")
		return
	}
	h.openRouterJobContent(w, r, scenario.EndpointImagesContent, entry, "Image generation job content expired.", "Image generation job is not completed.")
}

func (h *Handler) parseOpenRouterImageRequest(w http.ResponseWriter, r *http.Request, raw map[string]any, allowStream bool) (openRouterImageRequest, bool) {
	var req openRouterImageRequest
	var valid bool
	fail := func(field, message string) (openRouterImageRequest, bool) {
		h.mediaError(w, r, field, message)
		return req, false
	}
	if req.Model, valid = openRouterString(raw, "model", ""); !valid || strings.TrimSpace(req.Model) == "" {
		return fail("model", "model must be a non-empty string.")
	}
	if req.Prompt, valid = openRouterString(raw, "prompt", ""); !valid || strings.TrimSpace(req.Prompt) == "" {
		return fail("prompt", "prompt is required.")
	}
	if utf8.RuneCountInString(req.Prompt) > 32000 {
		return fail("prompt", "prompt must be at most 32000 characters.")
	}
	references, problem := openRouterImageReferenceURLs(raw["input_references"])
	if problem != "" {
		return fail("input_references", problem)
	}
	if len(references) > 16 {
		return fail("input_references", "input_references accepts at most 16 items.")
	}
	req.References = references
	if req.N, valid = openRouterInt(raw, "n", 1); !valid {
		return fail("n", "n must be an integer.")
	}
	if req.N < 1 || req.N > 10 {
		return fail("n", "n must be between 1 and 10.")
	}
	if req.ResponseFormat, valid = openRouterString(raw, "response_format", "b64_json"); !valid || (req.ResponseFormat != "b64_json" && req.ResponseFormat != "url") {
		return fail("response_format", "response_format must be b64_json or url.")
	}
	if req.Stream, valid = openRouterBool(raw, "stream", false); !valid {
		return fail("stream", "stream must be a boolean.")
	}
	if req.Stream && !allowStream {
		return fail("stream", "stream is not supported on the jobs route.")
	}
	if req.Stream && req.N > 1 {
		return fail("n", "Streaming supports n=1.")
	}
	if req.Stream && req.ResponseFormat == "url" {
		return fail("response_format", "response_format url is not supported with stream.")
	}
	for _, field := range []string{"size", "resolution", "aspect_ratio", "quality", "output_format", "background"} {
		if _, valid = openRouterString(raw, field, ""); !valid {
			return fail(field, field+" must be a string.")
		}
	}
	size, _ := openRouterString(raw, "size", "")
	resolution, _ := openRouterString(raw, "resolution", "")
	aspect, _ := openRouterString(raw, "aspect_ratio", "auto")
	if aspect == "" {
		aspect = "auto"
	}
	if !openRouterImageAspectRatios[aspect] {
		return fail("aspect_ratio", "aspect_ratio is not in the documented set.")
	}
	width, height, normalized, problem, field := openRouterImageDimensions(size, resolution, aspect)
	if problem != "" {
		return fail(field, problem)
	}
	req.Size, req.Width, req.Height = normalized, width, height
	if req.Quality, _ = openRouterString(raw, "quality", "auto"); req.Quality == "" {
		req.Quality = "auto"
	}
	switch req.Quality {
	case "auto", "low", "medium", "high", "xhigh", "max":
	default:
		return fail("quality", "quality must be auto, low, medium, high, xhigh, or max.")
	}
	if req.OutputFormat, _ = openRouterString(raw, "output_format", "png"); req.OutputFormat == "" {
		req.OutputFormat = "png"
	}
	if req.OutputFormat != "png" && req.OutputFormat != "jpeg" {
		return fail("output_format", "output_format \""+req.OutputFormat+"\" is not simulated.")
	}
	if req.Background, _ = openRouterString(raw, "background", "auto"); req.Background == "" {
		req.Background = "auto"
	}
	if req.Background != "auto" && req.Background != "transparent" && req.Background != "opaque" {
		return fail("background", "background must be auto, transparent, or opaque.")
	}
	compression, valid := openRouterInt(raw, "output_compression", -1)
	_, compressionPresent := raw["output_compression"]
	if !valid || compressionPresent && (compression < 0 || compression > 100) {
		return fail("output_compression", "output_compression must be an integer from 0 to 100.")
	}
	req.Compression = compression
	if req.Background == "transparent" && req.OutputFormat == "jpeg" {
		return fail("background", "Transparent JPEG is not supported.")
	}
	return req, true
}

func openRouterImageReferenceURLs(value any) ([]string, string) {
	if value == nil {
		return nil, ""
	}
	items, ok := value.([]any)
	if !ok {
		return nil, "input_references must be an array."
	}
	urls := make([]string, 0, len(items))
	for _, item := range items {
		var ref string
		switch typed := item.(type) {
		case string:
			ref = typed
		case map[string]any:
			if typed["type"] != "image_url" {
				return nil, "input_references entries must be image_url content parts or URLs."
			}
			imageValue, ok := typed["image_url"].(map[string]any)
			if !ok {
				return nil, "input_references image_url must be an object."
			}
			ref, ok = imageValue["url"].(string)
			if !ok {
				return nil, "input_references image_url.url must be a string."
			}
		default:
			return nil, "input_references entries must be image_url content parts or URLs."
		}
		if !validOpenRouterReferenceURL(ref, true) {
			return nil, "input_references contains a malformed URL."
		}
		urls = append(urls, ref)
	}
	return urls, ""
}

func validOpenRouterReferenceURL(ref string, imageOnly bool) bool {
	if strings.HasPrefix(ref, "http://") || strings.HasPrefix(ref, "https://") {
		parsed, err := url.Parse(ref)
		return err == nil && parsed.Host != ""
	}
	prefix := "data:"
	if imageOnly {
		prefix = "data:image/"
	}
	if !strings.HasPrefix(ref, prefix) || !strings.Contains(ref, ";base64,") {
		return false
	}
	encoded := ref[strings.Index(ref, ";base64,")+len(";base64,"):]
	if encoded == "" {
		return false
	}
	_, err := base64.StdEncoding.DecodeString(encoded)
	return err == nil
}

func openRouterImageDimensions(size, resolution, aspect string) (int, int, string, string, string) {
	tiers := map[string]int{"512": 512, "768": 768, "1K": 1024, "1.5K": 1536, "2K": 2048, "2.5K": 2560, "3.5K": 3584, "4K": 4096, "8K": 4096}
	if resolution != "" {
		if _, ok := tiers[resolution]; !ok {
			return 0, 0, "", "resolution must be one of 512, 768, 1K, 1.5K, 2K, 2.5K, 3.5K, 4K, or 8K.", "resolution"
		}
	}
	width, height := 1024, 1024
	longEdge := 1024
	explicitPixels := false
	if resolution != "" {
		longEdge = tiers[resolution]
		width, height = longEdge, longEdge
	}
	if size != "" {
		if tier, ok := tiers[size]; ok {
			longEdge = tier
			width, height = tier, tier
		} else {
			parts := strings.Split(size, "x")
			if len(parts) != 2 {
				return 0, 0, "", "size must be WIDTHxHEIGHT or a supported tier.", "size"
			}
			parsedWidth, errWidth := strconv.Atoi(parts[0])
			parsedHeight, errHeight := strconv.Atoi(parts[1])
			if errWidth != nil || errHeight != nil || fmt.Sprintf("%dx%d", parsedWidth, parsedHeight) != size ||
				parsedWidth < 1 || parsedWidth > 4096 || parsedHeight < 1 || parsedHeight > 4096 {
				return 0, 0, "", "size must be WIDTHxHEIGHT within 1..4096 or a supported tier.", "size"
			}
			width, height, explicitPixels = parsedWidth, parsedHeight, true
		}
	}
	if !explicitPixels && aspect != "" && aspect != "auto" && aspect != "1:1" {
		parts := strings.Split(aspect, ":")
		ratioWidth, _ := strconv.ParseFloat(parts[0], 64)
		ratioHeight, _ := strconv.ParseFloat(parts[1], 64)
		ratio := ratioWidth / ratioHeight
		if ratio >= 1 {
			width = longEdge
			height = int(math.Round(float64(longEdge) / ratio))
		} else {
			height = longEdge
			width = int(math.Round(float64(longEdge) * ratio))
		}
		if width < 1 {
			width = 1
		}
		if height < 1 {
			height = 1
		}
	}
	return width, height, fmt.Sprintf("%dx%d", width, height), "", ""
}
