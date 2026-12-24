package openai

import (
	"net/http"

	"github.com/jahrulnr/fakeagents/internal/apierr"
	"github.com/jahrulnr/fakeagents/internal/dialect"
	"github.com/jahrulnr/fakeagents/internal/engine"
	"github.com/jahrulnr/fakeagents/internal/provider/shared"
	"github.com/jahrulnr/fakeagents/internal/ratelimit"
	"github.com/jahrulnr/fakeagents/internal/wire"
)

// openRouterPlan resolves the model across every configured model, enforces that
// the resolved model serves endpoint, applies token rate limiting, runs the engine,
// records observability and applies scenario headers. Returns nil after writing an error.
func (h *Handler) openRouterPlan(w http.ResponseWriter, r *http.Request, endpoint, model, prompt string, raw map[string]any, streamOverride ...bool) *engine.Plan {
	opts := h.options(r)
	stream := false
	if len(streamOverride) > 0 {
		stream = streamOverride[0]
	}
	resolved, apiErr := h.engine.ResolveAnyModel(model)
	if apiErr != nil {
		h.fail(w, r, opts, apiErr)
		return nil
	}
	if entry := h.engine.Lookup(resolved); entry != nil && !entry.ModalityServed(endpoint) {
		h.fail(w, r, opts, apierr.New(http.StatusBadRequest, "invalid_request_error", "invalid_parameter",
			"Model \""+resolved+"\" does not serve "+endpoint+".").WithParam("model"))
		return nil
	}
	sessionKey, turn, turnSet := shared.Session(h.cfg, r, h.sessions, "")
	req := &engine.Request{
		Provider: apierr.ProviderOpenAI, Endpoint: endpoint, Dialect: dialect.NameFromPath(r.URL.Path), Model: resolved, Stream: stream,
		Messages: []engine.Message{{Role: engine.RoleUser, Content: prompt}},
		Raw:      raw, Headers: r.Header, RequestID: shared.RequestID(r),
		SessionKey: sessionKey, Turn: turn, TurnSet: turnSet,
	}
	decision := h.limiter.AdmitTokens(sessionKey, h.engine.CountInputTokens(req))
	if !decision.Allowed {
		apiErr := apierr.MustPreset(apierr.ProviderOpenAI, "rate_limit")
		apiErr.RetryAfter = decision.RetryAfter
		h.fail(w, r, opts, apiErr)
		return nil
	}
	if h.cfg.RateLimit.HeadersEnabled() {
		wire.SetRateLimitHeaders(w, apierr.ProviderOpenAI, ratelimit.DecisionFrom(r.Context()), decision)
	}
	plan, err := h.engine.Generate(r.Context(), req)
	if err != nil {
		h.failGenerate(w, r, opts, err)
		return nil
	}
	shared.Record(r, apierr.ProviderOpenAI, endpoint, plan.Model, plan.Meta.Scenario, sessionKey, plan.Meta.Turn, stream)
	shared.RecordUsage(r, plan.Usage.InputTokens+plan.Usage.CachedTokens+plan.Usage.CacheWriteTokens, 0)
	h.prepareHeaders(w, plan)
	if plan.RawJSON != nil {
		h.writeRaw(w, plan)
		return nil
	}
	return plan
}
