package openai

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/jahrulnr/fakeagents/internal/apierr"
	"github.com/jahrulnr/fakeagents/internal/httpx"
	"github.com/jahrulnr/fakeagents/internal/job"
	"github.com/jahrulnr/fakeagents/internal/provider/shared"
	"github.com/jahrulnr/fakeagents/internal/scenario"
)

// OpenRouterVideos handles POST /api/v1/videos.
func (h *Handler) OpenRouterVideos(w http.ResponseWriter, r *http.Request) {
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
	req, ok := h.parseOpenRouterVideoRequest(w, r, raw)
	if !ok {
		return
	}
	plan := h.openRouterPlan(w, r, scenario.EndpointVideos, req["model"].(string), req["prompt"].(string), raw)
	if plan == nil {
		return
	}
	if h.clock.Sleep(r.Context(), plan.Latency.Total) != nil {
		return
	}

	videoBytes, err := h.videoFixture(req["prompt"].(string))
	if err != nil {
		h.fixtureError(w, r, err.Error())
		return
	}

	id := fmt.Sprintf("gen-vid-%d-%s", h.clock.Now().Unix(), h.ids.Raw(20))
	base := h.openRouterBaseURL(r)
	contentURL := base + "/api/v1/videos/" + id + "/content"
	usage := map[string]any{"cost": 0}
	states, failure, progress, expiresIn := openRouterJobLifecycle(plan)
	entry := h.jobs.Create(id, job.Spec{
		Kind: job.KindVideo, Model: plan.Model, States: states, Error: failure, Progress: progress,
		URLs: []string{contentURL}, MediaType: "video/mp4", Usage: usage, Content: videoBytes,
		ContentType: "video/mp4", ExpiresIn: expiresIn,
	})
	writeOpenRouterJobAccepted(w, entry, base+"/api/v1/videos/"+id)
}

// videoFixture returns media.video_file, or a small MP4 derived from prompt.
func (h *Handler) videoFixture(prompt string) ([]byte, error) {
	path := h.cfg.Media.VideoFile
	if path == "" {
		return deterministicMP4(prompt), nil
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(h.cfg.Dir, path)
	}
	fixture, err := os.ReadFile(path)
	if err != nil || len(fixture) == 0 {
		return nil, errors.New("Unable to read video fixture.") //nolint:staticcheck // shown to the client as is
	}
	return fixture, nil
}

// OpenRouterVideo handles GET /api/v1/videos/{jobId}.
func (h *Handler) OpenRouterVideo(w http.ResponseWriter, r *http.Request) {
	entry, exists := h.jobs.Get(r.PathValue("jobId"))
	if !exists || entry.Kind != string(job.KindVideo) {
		openRouterJobNotFound(w, r, h, "Video generation")
		return
	}
	shared.Record(r, apierr.ProviderOpenAI, scenario.EndpointVideo, entry.Model, "", "", 0, false)
	payload := map[string]any{
		"id": entry.ID, "generation_id": entry.ID,
		"polling_url": h.openRouterBaseURL(r) + "/api/v1/videos/" + entry.ID,
		"status":      entry.Status,
	}
	if entry.StatusDetail != "" {
		payload["status_detail"] = entry.StatusDetail
	}
	if entry.Status == job.StatusInProgress {
		payload["progress"] = entry.Progress
	}
	switch entry.Status {
	case job.StatusCompleted:
		payload["unsigned_urls"] = entry.URLs
		payload["urls"] = entry.URLs
		payload["expires_at"] = entry.ExpiresAt.Unix()
		payload["usage"] = entry.Usage
	case job.StatusFailed:
		payload["error"] = entry.Error
	}
	_ = httpx.WriteJSON(w, http.StatusOK, payload)
}

// OpenRouterVideoContent handles GET /api/v1/videos/{jobId}/content.
func (h *Handler) OpenRouterVideoContent(w http.ResponseWriter, r *http.Request) {
	entry, exists := h.jobs.Get(r.PathValue("jobId"))
	if !exists || entry.Kind != string(job.KindVideo) {
		openRouterJobNotFound(w, r, h, "Video generation")
		return
	}
	h.openRouterJobContent(w, r, scenario.EndpointVideoContent, entry, "Video has expired.", "Video is not ready yet.")
}

func (h *Handler) parseOpenRouterVideoRequest(w http.ResponseWriter, r *http.Request, raw map[string]any) (map[string]any, bool) {
	out := map[string]any{}
	fail := func(field, message string) (map[string]any, bool) {
		h.mediaError(w, r, field, message)
		return nil, false
	}
	var valid bool
	var model string
	if model, valid = openRouterString(raw, "model", ""); !valid || strings.TrimSpace(model) == "" {
		return fail("model", "model must be a non-empty string.")
	}
	out["model"] = model
	prompt, valid := openRouterString(raw, "prompt", "")
	if !valid {
		return fail("prompt", "prompt must be a string.")
	}
	references, problem := openRouterVideoReferences(raw["input_references"])
	if problem != "" {
		return fail("input_references", problem)
	}
	if len(references) > 8 {
		return fail("input_references", "input_references accepts at most 8 items.")
	}
	if strings.TrimSpace(prompt) == "" && len(references) == 0 {
		return fail("prompt", "prompt is required unless input_references is non-empty.")
	}
	out["prompt"] = prompt
	out["input_references"] = references

	task, valid := openRouterString(raw, "task", "generate")
	if !valid || (task != "generate" && task != "edit" && task != "extend") {
		return fail("task", "task must be generate, edit, or extend.")
	}
	duration, valid := openRouterInt(raw, "duration", 0)
	_, durationPresent := raw["duration"]
	if !valid || durationPresent && duration != -1 && (duration < 1 || duration > 60) {
		return fail("duration", "duration must be an integer from 1 to 60, or -1.")
	}
	resolution, valid := openRouterString(raw, "resolution", "")
	if !valid {
		return fail("resolution", "resolution must be a string.")
	}
	if resolution != "" {
		switch resolution {
		case "480p", "720p", "1080p", "4K":
		default:
			return fail("resolution", "resolution must be 480p, 720p, 1080p, or 4K.")
		}
	}
	aspect, valid := openRouterString(raw, "aspect_ratio", "")
	if !valid {
		return fail("aspect_ratio", "aspect_ratio must be a string.")
	}
	if aspect != "" {
		switch aspect {
		case "16:9", "9:16", "1:1", "4:3", "3:4", "3:2", "2:3", "21:9":
		default:
			return fail("aspect_ratio", "aspect_ratio must be one of 16:9, 9:16, 1:1, 4:3, 3:4, 3:2, 2:3, or 21:9.")
		}
	}
	size, valid := openRouterString(raw, "size", "")
	if !valid {
		return fail("size", "size must be a string.")
	}
	if size != "" {
		if resolution != "" || aspect != "" {
			return fail("size", "size is mutually exclusive with resolution and aspect_ratio.")
		}
		parts := strings.Split(size, "x")
		if len(parts) != 2 {
			return fail("size", "size must be WIDTHxHEIGHT.")
		}
		width, errWidth := strconv.Atoi(parts[0])
		height, errHeight := strconv.Atoi(parts[1])
		if errWidth != nil || errHeight != nil || fmt.Sprintf("%dx%d", width, height) != size || width < 1 || height < 1 || width > 4096 || height > 4096 {
			return fail("size", "size must be WIDTHxHEIGHT within 1..4096.")
		}
	}
	if problem := validateOpenRouterFrameImages(raw["frame_images"]); problem != "" {
		return fail("frame_images", problem)
	}
	if _, valid = openRouterBool(raw, "generate_audio", false); !valid {
		return fail("generate_audio", "generate_audio must be a boolean.")
	}
	if _, valid = openRouterInt(raw, "seed", 0); !valid {
		return fail("seed", "seed must be an integer.")
	}
	callback, valid := openRouterString(raw, "callback_url", "")
	if !valid {
		return fail("callback_url", "callback_url must be a string.")
	}
	if callback != "" {
		parsed, err := url.Parse(callback)
		if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
			return fail("callback_url", "callback_url must be an https URL.")
		}
	}
	quality, valid := openRouterString(raw, "quality", "")
	if !valid || quality != "" && quality != "low" && quality != "high" {
		return fail("quality", "quality must be low or high.")
	}
	previous, valid := openRouterString(raw, "previous_job_id", "")
	if !valid {
		return fail("previous_job_id", "previous_job_id must be a string.")
	}
	if previous != "" {
		entry, exists := h.jobs.Get(previous)
		if !exists || entry.Kind != string(job.KindVideo) || entry.Status != job.StatusCompleted {
			return fail("previous_job_id", "previous_job_id must reference a completed video job on this server.")
		}
	}
	return out, true
}

func validateOpenRouterFrameImages(value any) string {
	if value == nil {
		return ""
	}
	items, ok := value.([]any)
	if !ok {
		return "frame_images must be an array."
	}
	seen := map[string]bool{}
	for _, item := range items {
		entry, ok := item.(map[string]any)
		if !ok {
			return "frame_images entries must be objects."
		}
		frameType, ok := entry["frame_type"].(string)
		if !ok || frameType != "first_frame" && frameType != "last_frame" {
			return "frame_type must be first_frame or last_frame."
		}
		if seen[frameType] {
			return "frame_images may contain at most one image per frame_type."
		}
		seen[frameType] = true
		ref, ok := entry["url"].(string)
		if !ok {
			if nested, nestedOK := entry["image_url"].(map[string]any); nestedOK {
				ref, ok = nested["url"].(string)
			}
		}
		if !ok || !validOpenRouterReferenceURL(ref, true) {
			return "frame_images url must be an http(s) or image data URL."
		}
	}
	return ""
}

func openRouterVideoReferences(value any) ([]string, string) {
	if value == nil {
		return nil, ""
	}
	items, ok := value.([]any)
	if !ok {
		return nil, "input_references must be an array."
	}
	refs := make([]string, 0, len(items))
	for _, item := range items {
		var ref string
		switch typed := item.(type) {
		case string:
			ref = typed
		case map[string]any:
			partType, _ := typed["type"].(string)
			key := partType
			if partType == "input_audio" {
				key = "audio_url"
			}
			if partType != "image_url" && partType != "video_url" && partType != "input_audio" && partType != "audio_url" {
				return nil, "input_references entries must be image_url, video_url, or audio references."
			}
			nested, ok := typed[key].(map[string]any)
			if !ok && partType == "input_audio" {
				nested, ok = typed["input_audio"].(map[string]any)
			}
			if !ok {
				return nil, "input_references entries must contain a url object."
			}
			ref, ok = nested["url"].(string)
			if !ok {
				return nil, "input_references url must be a string."
			}
		default:
			return nil, "input_references entries must be content parts or URLs."
		}
		if !validOpenRouterReferenceURL(ref, false) {
			return nil, "input_references contains a malformed URL."
		}
		refs = append(refs, ref)
	}
	return refs, ""
}

// deterministicMP4 is a minimal valid-looking MP4 byte sequence whose payload
// is stable for a prompt. It is intentionally small but starts with a real ftyp box.
func deterministicMP4(prompt string) []byte {
	box := func(kind string, payload []byte) []byte {
		out := make([]byte, 8+len(payload))
		binary.BigEndian.PutUint32(out[:4], uint32(len(out)))
		copy(out[4:8], kind)
		copy(out[8:], payload)
		return out
	}
	ftypPayload := append([]byte("isom"), 0, 0, 0, 0)
	ftypPayload = append(ftypPayload, []byte("isommp41")...)
	hash := sha256.Sum256([]byte(prompt))
	media := make([]byte, 0, 128)
	for counter := uint32(0); len(media) < 256; counter++ {
		var seed [36]byte
		copy(seed[:32], hash[:])
		binary.BigEndian.PutUint32(seed[32:], counter)
		chunk := sha256.Sum256(seed[:])
		media = append(media, chunk[:]...)
	}
	out := append(box("ftyp", ftypPayload), box("free", hash[:])...)
	out = append(out, box("mdat", media[:256])...)
	return out
}
