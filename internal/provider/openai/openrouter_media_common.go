package openai

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jahrulnr/fakeagents/internal/apierr"
	"github.com/jahrulnr/fakeagents/internal/engine"
	"github.com/jahrulnr/fakeagents/internal/httpx"
	"github.com/jahrulnr/fakeagents/internal/job"
	"github.com/jahrulnr/fakeagents/internal/provider/shared"
)

func openRouterString(raw map[string]any, key, fallback string) (string, bool) {
	value, exists := raw[key]
	if !exists {
		return fallback, true
	}
	text, ok := value.(string)
	return text, ok
}

func openRouterInt(raw map[string]any, key string, fallback int) (int, bool) {
	value, exists := raw[key]
	if !exists {
		return fallback, true
	}
	number, ok := value.(float64)
	if !ok || number != float64(int(number)) {
		return 0, false
	}
	return int(number), true
}

func openRouterFloat(raw map[string]any, key string, fallback float64) (float64, bool) {
	value, exists := raw[key]
	if !exists {
		return fallback, true
	}
	number, ok := value.(float64)
	return number, ok
}

func openRouterBool(raw map[string]any, key string, fallback bool) (bool, bool) {
	value, exists := raw[key]
	if !exists {
		return fallback, true
	}
	flag, ok := value.(bool)
	return flag, ok
}

func (h *Handler) openRouterBaseURL(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	base := strings.TrimSuffix(h.cfg.Server.BasePath, "/")
	if base == "/" {
		base = ""
	}
	return scheme + "://" + r.Host + base
}

func openRouterJobLifecycle(plan *engine.Plan) ([]string, string, []float64, time.Duration) {
	states := []string{job.StatusPending, job.StatusInProgress, job.StatusCompleted}
	var failure string
	var progress []float64
	var expiresIn time.Duration
	if plan.Job != nil {
		states = append([]string(nil), plan.Job.States...)
		failure = plan.Job.Error
		progress = append([]float64(nil), plan.Job.Progress...)
		expiresIn = plan.Job.ExpiresIn
	}
	return states, failure, progress, expiresIn
}

func writeOpenRouterJobAccepted(w http.ResponseWriter, entry job.Entry, pollingURL string) {
	_ = httpx.WriteJSON(w, http.StatusAccepted, map[string]any{
		"id":            entry.ID,
		"generation_id": entry.ID,
		"polling_url":   pollingURL,
		"status":        job.StatusPending,
		"status_detail": "queued_at_provider",
	})
}

func (h *Handler) openRouterJobContent(w http.ResponseWriter, r *http.Request, endpoint string, entry job.Entry, expiredMessage, notReadyMessage string) {
	if entry.Status == job.StatusExpired {
		h.fail(w, r, h.options(r), apierr.New(http.StatusGone, "invalid_request_error", "gone", expiredMessage))
		return
	}
	if entry.Status != job.StatusCompleted {
		h.fail(w, r, h.options(r), apierr.New(http.StatusConflict, "invalid_request_error", "conflict", notReadyMessage))
		return
	}
	shared.Record(r, apierr.ProviderOpenAI, endpoint, entry.Model, "", "", 0, false)
	contentType := entry.ContentType
	if contentType == "" {
		contentType = entry.MediaType
	}
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Length", strconv.Itoa(len(entry.Content)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(entry.Content)
}

func openRouterJobNotFound(w http.ResponseWriter, r *http.Request, h *Handler, label string) {
	h.fail(w, r, h.options(r), apierr.New(http.StatusNotFound, "invalid_request_error", "not_found", fmt.Sprintf("%s job not found.", label)))
}
