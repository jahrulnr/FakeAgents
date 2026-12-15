package openai

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"slices"
	"sort"
	"strings"

	"github.com/jahrulnr/fakeagents/internal/httpx"
	"github.com/jahrulnr/fakeagents/internal/scenario"
)

type decisionsQuestion struct {
	Type         string          `json:"type"`
	Instructions json.RawMessage `json:"instructions,omitempty"`
	Criteria     json.RawMessage `json:"criteria,omitempty"`
}

type decisionsAsset struct {
	Type       string `json:"type"`
	Format     string `json:"format"`
	DataBase64 string `json:"data_base64"`
}

// OpenRouterDecisions handles POST /api/alpha/decisions.
func (h *Handler) OpenRouterDecisions(w http.ResponseWriter, r *http.Request) {
	h.openRouterDecide(w, r, scenario.EndpointDecisions)
}

// OpenRouterSystemOne handles POST /api/v1/systemone, the TypeSafe-compatible
// route with the same request and answer envelope as Decisions.
func (h *Handler) OpenRouterSystemOne(w http.ResponseWriter, r *http.Request) {
	h.openRouterDecide(w, r, scenario.EndpointSystemOne)
}

func (h *Handler) openRouterDecide(w http.ResponseWriter, r *http.Request, endpoint string) {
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

	model, ok := raw["model"].(string)
	if !ok || strings.TrimSpace(model) == "" {
		h.mediaError(w, r, "model", "model must be a non-empty string.")
		return
	}
	stateText, ok := decisionState(raw["state"])
	if !ok {
		h.mediaError(w, r, "state", "state must be a non-empty string, object, or array.")
		return
	}
	questions, ok := decisionQuestions(raw["questions"])
	if !ok {
		h.mediaError(w, r, "questions", "questions must be a non-empty map of question ids to question specs.")
		return
	}
	if problem := validateDecisionQuestions(questions); problem != "" {
		h.mediaError(w, r, "", problem)
		return
	}
	if problem := validateDecisionAssets(raw["assets"], stateText, questions); problem != "" {
		h.mediaError(w, r, "", problem)
		return
	}

	plan := h.openRouterPlan(w, r, endpoint, typeSafeModel(model), stateText, raw)
	if plan == nil {
		return
	}
	if h.clock.Sleep(r.Context(), plan.Latency.Total) != nil {
		return
	}

	ids := make([]string, 0, len(questions))
	for id := range questions {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	answers := make(map[string]any, len(ids))
	for _, id := range ids {
		answers[id] = decisionAnswer(id, questions[id], plan.Decision)
	}
	usageTokens := plan.Usage.InputTokens + plan.Usage.CachedTokens + plan.Usage.CacheWriteTokens
	_ = httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"id": h.ids.New("gen-dec-"), "model": plan.Model, "provider": "FakeAgents",
		"answers": answers,
		"usage":   map[string]any{"input_tokens": usageTokens, "output_tokens": 8 * len(answers), "cost": 0},
	})
}

// decisionState returns the state as text for tokens, prompt context and asset
// reference checks.
func decisionState(value any) (string, bool) {
	switch typed := value.(type) {
	case string:
		text := strings.TrimSpace(typed)
		return typed, text != ""
	case map[string]any:
		if len(typed) == 0 {
			return "", false
		}
		encoded, err := json.Marshal(typed)
		if err != nil {
			return "", false
		}
		return string(encoded), true
	case []any:
		if len(typed) == 0 {
			return "", false
		}
		encoded, err := json.Marshal(typed)
		if err != nil {
			return "", false
		}
		return string(encoded), true
	default:
		return "", false
	}
}

func decisionQuestions(value any) (map[string]decisionsQuestion, bool) {
	entries, ok := value.(map[string]any)
	if !ok || len(entries) == 0 {
		return nil, false
	}
	out := make(map[string]decisionsQuestion, len(entries))
	for id, entry := range entries {
		if strings.TrimSpace(id) == "" {
			return nil, false
		}
		encoded, err := json.Marshal(entry)
		if err != nil {
			return nil, false
		}
		var question decisionsQuestion
		if err := json.Unmarshal(encoded, &question); err != nil {
			return nil, false
		}
		out[id] = question
	}
	return out, true
}

// validateDecisionQuestions checks each question's discriminator and required
// per-type fields, returning a validation message for the first problem.
func validateDecisionQuestions(questions map[string]decisionsQuestion) string {
	ids := make([]string, 0, len(questions))
	for id := range questions {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		question := questions[id]
		kind := strings.ToLower(strings.TrimSpace(question.Type))
		field := "questions." + id
		switch kind {
		case "noul":
			if raw := question.Criteria; len(raw) > 0 && !isJSONNull(raw) {
				if _, ok := decisionCriteriaObject(raw); !ok {
					return field + ".criteria must be an object with true and false guidance."
				}
			}
		case "choice":
			keys, ok := decisionCriteriaObject(question.Criteria)
			if !ok || len(keys) < 2 {
				return field + ".criteria must be an object with at least two options."
			}
		case "score":
			criteria, ok := decisionCriteriaArray(question.Criteria)
			if !ok || len(criteria) < 1 {
				return field + ".criteria must be a non-empty array of ordered levels."
			}
		case "box":
			if !nonEmptyJSONValue(question.Instructions) {
				return field + ".instructions is required for a box question."
			}
		case "":
			return field + ".type is required (noul, choice, score, or box)."
		default:
			return field + ".type must be noul, choice, score, or box."
		}
	}
	return ""
}

func decisionCriteriaObject(raw json.RawMessage) ([]string, bool) {
	if len(raw) == 0 {
		return nil, false
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil || len(object) == 0 {
		return nil, false
	}
	keys := make([]string, 0, len(object))
	for key, value := range object {
		if strings.TrimSpace(key) == "" || isJSONNull(value) {
			return nil, false
		}
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys, true
}

func decisionCriteriaArray(raw json.RawMessage) ([]json.RawMessage, bool) {
	if len(raw) == 0 {
		return nil, false
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil || len(items) == 0 {
		return nil, false
	}
	if slices.ContainsFunc(items, isJSONNull) {
		return nil, false
	}
	return items, true
}

// validateDecisionAssets rejects malformed assets and asset keys that no state
// or question references.
func validateDecisionAssets(value any, stateText string, questions map[string]decisionsQuestion) string {
	if value == nil {
		return ""
	}
	entries, ok := value.(map[string]any)
	if !ok {
		return "assets must be an object keyed by asset name."
	}
	var references strings.Builder
	references.WriteString(stateText)
	for id, question := range questions {
		references.WriteString(" " + id + " " + string(question.Instructions) + " " + string(question.Criteria))
	}
	keys := make([]string, 0, len(entries))
	for key := range entries {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		field := "assets." + key
		encoded, err := json.Marshal(entries[key])
		if err != nil {
			return field + " must be an image asset object."
		}
		var asset decisionsAsset
		if err := json.Unmarshal(encoded, &asset); err != nil {
			return field + " must be an image asset object."
		}
		if asset.Type != "" && asset.Type != "image" {
			return field + ".type must be image."
		}
		switch strings.ToLower(asset.Format) {
		case "png", "jpg", "jpeg":
		default:
			return field + ".format must be png, jpg, or jpeg."
		}
		decoded, err := base64.StdEncoding.DecodeString(asset.DataBase64)
		if err != nil || len(decoded) == 0 {
			return field + ".data_base64 must be non-empty standard base64."
		}
		if !strings.Contains(references.String(), key) {
			return field + " is not referenced by state or questions."
		}
	}
	return ""
}

// typeSafeModel maps a bare TypeSafe id onto the typesafe/ namespace.
func typeSafeModel(model string) string {
	model = strings.TrimSpace(model)
	if !strings.HasPrefix(model, "jev-") {
		return model
	}
	if model == "jev-latest" {
		return "typesafe/jev-1.13"
	}
	return "typesafe/" + model
}

// decisionAnswer builds the typed answer for one question, applying scenario
// overrides and refusals.
func decisionAnswer(id string, question decisionsQuestion, spec *scenario.DecisionSpec) map[string]any {
	kind := strings.ToLower(strings.TrimSpace(question.Type))
	override := decisionOverride(id, kind, spec)
	if override != nil && override.Refuse {
		return map[string]any{"type": "refusal"}
	}
	switch kind {
	case "noul":
		value, confidence := 0.82, 0.82
		if override != nil && override.Noul != nil {
			value = *override.Noul
			confidence = value
		}
		if override != nil && override.Confidence != nil {
			confidence = *override.Confidence
		}
		return map[string]any{"type": "noul", "noul": round4(value), "confidence": round4(confidence)}
	case "choice":
		keys, _ := decisionCriteriaObject(question.Criteria)
		if len(keys) == 0 {
			keys = []string{"true", "false"}
		}
		chosen := keys[0]
		if override != nil && override.Choice != nil {
			chosen = *override.Choice
		}
		probabilities := choiceProbabilities(keys, chosen)
		if override != nil && len(override.Probabilities) > 0 {
			probabilities = round4Map(override.Probabilities)
		}
		confidence := probabilities[chosen]
		if override != nil && override.Confidence != nil {
			confidence = *override.Confidence
		}
		return map[string]any{
			"type": "choice", "choice": chosen,
			"probabilities": probabilities, "confidence": round4(confidence),
		}
	case "score":
		items, _ := decisionCriteriaArray(question.Criteria)
		levels := len(items)
		if levels == 0 {
			levels = 1
		}
		index := levels / 2
		probabilities := scoreProbabilities(levels, index)
		score := float64(index)
		if override != nil && override.Score != nil {
			score = *override.Score
		}
		if override != nil && len(override.Probabilities) > 0 {
			probabilities = round4Map(override.Probabilities)
		}
		confidence := probabilities[fmt.Sprintf("%d", index)]
		if override != nil && override.Confidence != nil {
			confidence = *override.Confidence
		}
		return map[string]any{
			"type": "score", "score": round4(score), "probabilities": probabilities,
			"legend": scoreLegend(items), "confidence": round4(confidence),
		}
	case "box":
		box := scenario.BoxSpec{Top: 0.125, Bottom: 0.625, Left: 0.125, Right: 0.625}
		if override != nil && override.Box != nil {
			box = *override.Box
		}
		confidence := 0.8
		if override != nil && override.Confidence != nil {
			confidence = *override.Confidence
		}
		return map[string]any{
			"type": "box", "confidence": round4(confidence),
			"box": map[string]any{"top": box.Top, "bottom": box.Bottom, "left": box.Left, "right": box.Right},
		}
	}
	return map[string]any{"type": "refusal"}
}

// decisionOverride returns the scenario override that applies to a question of
// the given type: the question id wins over "*", and an override with fields
// that do not belong to the question type is ignored.
func decisionOverride(id, kind string, spec *scenario.DecisionSpec) *decisionOverrideFields {
	if spec == nil {
		return nil
	}
	for _, name := range spec.Refuse {
		if name == "*" || name == id {
			return &decisionOverrideFields{Refuse: true}
		}
	}
	answer, ok := spec.Answers[id]
	if !ok {
		answer, ok = spec.Answers["*"]
	}
	if !ok {
		return nil
	}
	out := &decisionOverrideFields{
		Noul: answer.Noul, Choice: answer.Choice, Probabilities: answer.Probabilities,
		Confidence: answer.Confidence, Score: answer.Score, Box: answer.Box,
	}
	switch kind {
	case "noul":
		out.Choice, out.Score, out.Box, out.Probabilities = nil, nil, nil, nil
	case "choice":
		out.Noul, out.Score, out.Box = nil, nil, nil
	case "score":
		out.Noul, out.Choice, out.Box = nil, nil, nil
	case "box":
		out.Noul, out.Choice, out.Score, out.Probabilities = nil, nil, nil, nil
	}
	return out
}

type decisionOverrideFields struct {
	Refuse        bool
	Noul          *float64
	Choice        *string
	Probabilities map[string]float64
	Confidence    *float64
	Score         *float64
	Box           *scenario.BoxSpec
}

func choiceProbabilities(keys []string, chosen string) map[string]float64 {
	probabilities := make(map[string]float64, len(keys))
	if len(keys) == 1 {
		probabilities[keys[0]] = 1
		return probabilities
	}
	remaining := 0.3 / float64(len(keys)-1)
	sum := 0.0
	for _, key := range keys {
		if key == chosen {
			continue
		}
		probabilities[key] = round4(remaining)
		sum += probabilities[key]
	}
	probabilities[chosen] = round4(1 - sum)
	return probabilities
}

func scoreProbabilities(levels, index int) map[string]float64 {
	probabilities := make(map[string]float64, levels)
	if levels == 1 {
		probabilities["0"] = 1
		return probabilities
	}
	remaining := 0.2 / float64(levels-1)
	sum := 0.0
	for i := range levels {
		if i == index {
			continue
		}
		probabilities[fmt.Sprintf("%d", i)] = round4(remaining)
		sum += probabilities[fmt.Sprintf("%d", i)]
	}
	probabilities[fmt.Sprintf("%d", index)] = round4(1 - sum)
	return probabilities
}

func scoreLegend(items []json.RawMessage) map[string]any {
	legend := map[string]any{}
	for i, item := range items {
		legend[fmt.Sprintf("%d", i)] = jsonValueOrString(item)
	}
	return legend
}

func jsonValueOrString(raw json.RawMessage) any {
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return string(raw)
	}
	if text, ok := value.(string); ok {
		return text
	}
	return value
}

func round4(value float64) float64 {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return 0
	}
	return math.Round(value*10000) / 10000
}

func round4Map(values map[string]float64) map[string]float64 {
	out := make(map[string]float64, len(values))
	for key, value := range values {
		out[key] = round4(value)
	}
	return out
}

func isJSONNull(raw json.RawMessage) bool {
	return len(raw) == 0 || strings.TrimSpace(string(raw)) == "null"
}

func nonEmptyJSONValue(raw json.RawMessage) bool {
	if isJSONNull(raw) {
		return false
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return false
	}
	switch typed := value.(type) {
	case string:
		return strings.TrimSpace(typed) != ""
	case map[string]any:
		return len(typed) > 0
	case []any:
		return len(typed) > 0
	default:
		return value != nil
	}
}
