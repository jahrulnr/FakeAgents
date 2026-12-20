package openai

import (
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/jahrulnr/fakeagents/internal/apierr"
	"github.com/jahrulnr/fakeagents/internal/httpx"
	"github.com/jahrulnr/fakeagents/internal/job"
	"github.com/jahrulnr/fakeagents/internal/provider/shared"
	"github.com/jahrulnr/fakeagents/internal/scenario"
)

type openRouterSpeechRequest struct {
	Model          string
	Input          string
	Format         string
	ContentType    string
	OutputDelivery string
}

func (h *Handler) defaultSpeechVoice(modelID string) string {
	if model := h.engine.Lookup(modelID); model != nil {
		return model.DefaultVoice
	}
	return ""
}

var openRouterSpeechContentTypes = map[string]string{
	"mp3": "audio/mpeg",
	"pcm": "audio/pcm",
	"wav": "audio/wav",
}

// OpenRouterSpeech handles POST /api/v1/audio/speech.
func (h *Handler) OpenRouterSpeech(w http.ResponseWriter, r *http.Request) {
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
	req, ok := h.parseOpenRouterSpeechRequest(w, r, raw)
	if !ok {
		return
	}
	plan := h.openRouterPlan(w, r, scenario.EndpointSpeech, req.Model, req.Input, raw)
	if plan == nil {
		return
	}
	data, err := h.speechFixtureBytes(req.Format)
	if err != nil {
		h.fixtureError(w, r, "Unable to read speech fixture.")
		return
	}
	if req.OutputDelivery == "url" {
		if h.clock.Sleep(r.Context(), plan.Latency.Total) != nil {
			return
		}
		id := fmt.Sprintf("gen-tts-%d-%s", h.clock.Now().Unix(), h.ids.Raw(20))
		contentURL := h.openRouterBaseURL(r) + "/api/v1/audio/speech/jobs/" + id + "/content"
		usage := map[string]any{"input_characters": utf8.RuneCountInString(req.Input), "cost": 0}
		_, failure, progress, expiresIn := openRouterJobLifecycle(plan)
		h.jobs.Create(id, job.Spec{
			Kind: job.KindSpeech, Model: plan.Model, States: []string{job.StatusCompleted}, Error: failure,
			Progress: progress, URLs: []string{contentURL}, MediaType: req.ContentType, Usage: usage,
			Content: data, ContentType: req.ContentType, ExpiresIn: expiresIn,
		})
		entry, _ := h.jobs.Get(id)
		response := map[string]any{"url": contentURL, "media_type": req.ContentType}
		if !entry.ExpiresAt.IsZero() {
			response["expires_at"] = entry.ExpiresAt.Unix()
		}
		_ = httpx.WriteJSON(w, http.StatusOK, response)
		return
	}
	if h.clock.Sleep(r.Context(), plan.Latency.FirstToken) != nil {
		return
	}
	w.Header().Set("Content-Type", req.ContentType)
	w.Header().Set("Content-Length", fmt.Sprint(len(data)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

// OpenRouterSpeechJobs handles POST /api/v1/audio/speech/jobs.
func (h *Handler) OpenRouterSpeechJobs(w http.ResponseWriter, r *http.Request) {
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
	req, ok := h.parseOpenRouterSpeechRequest(w, r, raw)
	if !ok {
		return
	}
	if req.OutputDelivery != "stream" {
		h.mediaError(w, r, "output_delivery", "output_delivery must be stream or absent on the jobs route.")
		return
	}
	plan := h.openRouterPlan(w, r, scenario.EndpointSpeechJobs, req.Model, req.Input, raw)
	if plan == nil {
		return
	}
	if h.clock.Sleep(r.Context(), plan.Latency.Total) != nil {
		return
	}
	data, err := h.speechFixtureBytes(req.Format)
	if err != nil {
		h.fixtureError(w, r, "Unable to read speech fixture.")
		return
	}
	id := fmt.Sprintf("gen-tts-%d-%s", h.clock.Now().Unix(), h.ids.Raw(20))
	base := h.openRouterBaseURL(r)
	contentURL := base + "/api/v1/audio/speech/jobs/" + id + "/content"
	usage := map[string]any{"input_characters": utf8.RuneCountInString(req.Input), "cost": 0}
	states, failure, progress, expiresIn := openRouterJobLifecycle(plan)
	entry := h.jobs.Create(id, job.Spec{
		Kind: job.KindSpeech, Model: plan.Model, States: states, Error: failure, Progress: progress,
		URLs: []string{contentURL}, MediaType: req.ContentType, Usage: usage, Content: data,
		ContentType: req.ContentType, ExpiresIn: expiresIn,
	})
	writeOpenRouterJobAccepted(w, entry, base+"/api/v1/audio/speech/jobs/"+id)
}

// OpenRouterSpeechJob handles GET /api/v1/audio/speech/jobs/{jobId}.
func (h *Handler) OpenRouterSpeechJob(w http.ResponseWriter, r *http.Request) {
	entry, exists := h.jobs.Get(r.PathValue("jobId"))
	if !exists || entry.Kind != string(job.KindSpeech) {
		openRouterJobNotFound(w, r, h, "Speech generation")
		return
	}
	shared.Record(r, apierr.ProviderOpenAI, scenario.EndpointSpeechJob, entry.Model, "", "", 0, false)
	payload := map[string]any{
		"id": entry.ID, "generation_id": entry.ID,
		"polling_url": h.openRouterBaseURL(r) + "/api/v1/audio/speech/jobs/" + entry.ID,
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
		payload["media_type"] = entry.MediaType
		if len(entry.URLs) > 0 {
			payload["url"] = entry.URLs[0]
		}
		payload["expires_at"] = entry.ExpiresAt.Unix()
		payload["usage"] = entry.Usage
	case job.StatusFailed:
		payload["error"] = entry.Error
	}
	_ = httpx.WriteJSON(w, http.StatusOK, payload)
}

// OpenRouterSpeechJobContent handles GET /api/v1/audio/speech/jobs/{jobId}/content.
func (h *Handler) OpenRouterSpeechJobContent(w http.ResponseWriter, r *http.Request) {
	entry, exists := h.jobs.Get(r.PathValue("jobId"))
	if !exists || entry.Kind != string(job.KindSpeech) {
		openRouterJobNotFound(w, r, h, "Speech generation")
		return
	}
	h.openRouterJobContent(w, r, scenario.EndpointSpeechContent, entry, "Speech generation job content expired.", "Speech generation job is not completed.")
}

func (h *Handler) parseOpenRouterSpeechRequest(w http.ResponseWriter, r *http.Request, raw map[string]any) (openRouterSpeechRequest, bool) {
	var req openRouterSpeechRequest
	fail := func(field, message string) (openRouterSpeechRequest, bool) {
		h.mediaError(w, r, field, message)
		return req, false
	}
	var valid bool
	if req.Model, valid = openRouterString(raw, "model", ""); !valid || strings.TrimSpace(req.Model) == "" {
		return fail("model", "model must be a non-empty string.")
	}
	switch input := raw["input"].(type) {
	case string:
		req.Input = input
	case []any:
		parts := make([]string, 0, len(input))
		for _, item := range input {
			turn, ok := item.(map[string]any)
			if !ok {
				return fail("input", "input turns must be objects with text.")
			}
			text, ok := turn["text"].(string)
			if !ok {
				return fail("input", "input turns must contain text strings.")
			}
			parts = append(parts, text)
		}
		req.Input = strings.Join(parts, "\n")
	default:
		return fail("input", "input must be a string or an array of text turns.")
	}
	if strings.TrimSpace(req.Input) == "" || utf8.RuneCountInString(req.Input) > 4096 {
		return fail("input", "input must contain 1 to 4096 characters.")
	}
	voiceName := ""
	switch voice := raw["voice"].(type) {
	case string:
		voiceName = voice
	case map[string]any:
		voiceName, _ = voice["id"].(string)
	}
	if strings.TrimSpace(voiceName) == "" {
		voiceName = h.defaultSpeechVoice(req.Model)
	}
	if strings.TrimSpace(voiceName) == "" {
		return fail("voice", "voice is required.")
	}
	if req.Format, valid = openRouterString(raw, "response_format", "pcm"); !valid {
		return fail("response_format", "response_format must be a string.")
	}
	if req.Format == "" {
		req.Format = "pcm"
	}
	contentType, exists := openRouterSpeechContentTypes[req.Format]
	if !exists {
		return fail("response_format", "response_format must be mp3, pcm, or wav.")
	}
	req.ContentType = contentType
	speed, valid := openRouterFloat(raw, "speed", 1)
	if !valid || speed < 0.25 || speed > 4 {
		return fail("speed", "speed must be between 0.25 and 4.")
	}
	if req.OutputDelivery, valid = openRouterString(raw, "output_delivery", "stream"); !valid || req.OutputDelivery != "stream" && req.OutputDelivery != "url" {
		return fail("output_delivery", "output_delivery must be stream or url.")
	}
	streamFormat, valid := openRouterString(raw, "stream_format", "audio")
	if !valid || streamFormat != "audio" {
		return fail("stream_format", "stream_format \""+streamFormat+"\" is not simulated.")
	}
	for _, field := range []string{"input_references", "timestamp_granularities", "separate_tracks"} {
		if _, present := raw[field]; present {
			return fail(field, field+" is not simulated.")
		}
	}
	return req, true
}
