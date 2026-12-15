package openai

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jahrulnr/fakeagents/internal/apierr"
	"github.com/jahrulnr/fakeagents/internal/httpx"
	"github.com/jahrulnr/fakeagents/internal/scenario"
)

type extractionRequest struct {
	Model         string                     `json:"model"`
	State         string                     `json:"state"`
	Fields        map[string]json.RawMessage `json:"fields"`
	Assets        map[string]json.RawMessage `json:"assets"`
	ReferenceDate string                     `json:"reference_date"`
}

type extractionField struct {
	Type          string          `json:"type"`
	Instructions  string          `json:"instructions,omitempty"`
	Unit          string          `json:"unit,omitempty"`
	Integer       *bool           `json:"integer,omitempty"`
	Decimals      *int            `json:"decimals,omitempty"`
	Items         string          `json:"items,omitempty"`
	Min           json.RawMessage `json:"min,omitempty"`
	Max           json.RawMessage `json:"max,omitempty"`
	Step          json.RawMessage `json:"step,omitempty"`
	Scale         string          `json:"scale,omitempty"`
	Horizon       *int            `json:"horizon,omitempty"`
	Interval      string          `json:"interval,omitempty"`
	NullThreshold *float64        `json:"null_threshold,omitempty"`
}

// extractionTopLevelKeys are the request keys the Extractions schema accepts.
var extractionTopLevelKeys = map[string]bool{
	"model": true, "state": true, "fields": true, "assets": true, "reference_date": true,
	"provider": true, "session_id": true, "user": true, "trace": true,
}

// extractionFieldKeys are the per-field keysthat the Extractions schema accepts.
var extractionFieldKeys = map[string]bool{
	"type": true, "instructions": true, "unit": true, "integer": true, "decimals": true,
	"items": true, "min": true, "max": true, "step": true, "scale": true, "horizon": true,
	"interval": true, "null_threshold": true,
}

// extractionTypes lists the supported field types.
var extractionTypes = map[string]bool{
	"text": true, "number": true, "date": true, "datetime": true, "time": true,
	"list": true, "duration": true, "estimate": true, "forecast": true,
}

// OpenRouterExtractions handles POST /api/alpha/extractions.
func (h *Handler) OpenRouterExtractions(w http.ResponseWriter, r *http.Request) {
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
	var request extractionRequest
	encoded, err := json.Marshal(raw)
	if err != nil {
		h.fail(w, r, h.options(r), serverError("encode extraction request"))
		return
	}
	if err := json.Unmarshal(encoded, &request); err != nil {
		h.fail(w, r, h.options(r), serverError("decode extraction request"))
		return
	}

	keys := make([]string, 0, len(raw))
	for key := range raw {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if !extractionTopLevelKeys[key] {
			h.mediaError(w, r, key, "unknown request field \""+key+"\".")
			return
		}
	}
	if strings.TrimSpace(request.Model) == "" {
		h.mediaError(w, r, "model", "model must be a non-empty string.")
		return
	}
	if strings.TrimSpace(request.State) == "" {
		h.mediaError(w, r, "state", "state must be a non-empty string.")
		return
	}
	if len(request.State) > 200000 {
		h.mediaError(w, r, "state", "state must be at most 200000 characters.")
		return
	}
	if len(request.Fields) == 0 {
		h.mediaError(w, r, "fields", "fields must be a non-empty map of field names to field specs.")
		return
	}
	fieldIDs := make([]string, 0, len(request.Fields))
	for id := range request.Fields {
		fieldIDs = append(fieldIDs, id)
	}
	sort.Strings(fieldIDs)
	fields := make(map[string]extractionField, len(fieldIDs))
	for _, id := range fieldIDs {
		if strings.TrimSpace(id) == "" {
			h.mediaError(w, r, "fields", "field names must not be empty.")
			return
		}
		field, problem := extractionSpec(id, request.Fields[id])
		if problem != "" {
			h.mediaError(w, r, "", problem)
			return
		}
		fields[id] = field
	}
	referenceDate := strings.TrimSpace(request.ReferenceDate)
	if referenceDate != "" {
		if _, err := time.Parse(time.DateOnly, referenceDate); err != nil {
			h.mediaError(w, r, "reference_date", "reference_date must be a YYYY-MM-DD date.")
			return
		}
	}
	if problem := validateExtractionAssets(raw["assets"], request.State); problem != "" {
		h.mediaError(w, r, "", problem)
		return
	}

	plan := h.openRouterPlan(w, r, scenario.EndpointExtractions, request.Model, request.State, raw)
	if plan == nil {
		return
	}
	if h.clock.Sleep(r.Context(), plan.Latency.Total) != nil {
		return
	}

	answers := make(map[string]any, len(fields))
	for _, id := range fieldIDs {
		answer, apiErr := extractionAnswer(id, fields[id], referenceDate, plan.Extraction)
		if apiErr != nil {
			h.fail(w, r, h.options(r), apiErr)
			return
		}
		answers[id] = answer
	}
	usageTokens := plan.Usage.InputTokens + plan.Usage.CachedTokens + plan.Usage.CacheWriteTokens
	_ = httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"id": h.ids.New("gen-ext-"), "model": plan.Model, "provider": "FakeAgents",
		"answers": answers,
		"usage":   map[string]any{"input_tokens": usageTokens, "output_tokens": 4 * len(answers)},
	})
}

// extractionSpec validates one field spec and decodes it.
func extractionSpec(id string, raw json.RawMessage) (extractionField, string) {
	field := "fields." + id
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil || len(object) == 0 {
		return extractionField{}, field + " must be an object."
	}
	keys := make([]string, 0, len(object))
	for key := range object {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if !extractionFieldKeys[key] {
			return extractionField{}, field + "." + key + " is not a field property."
		}
	}
	var spec extractionField
	if err := json.Unmarshal(raw, &spec); err != nil {
		return extractionField{}, field + " must be an object."
	}
	kind := strings.ToLower(strings.TrimSpace(spec.Type))
	if !extractionTypes[kind] {
		return extractionField{}, field + ".type must be text, number, date, datetime, time, list, duration, estimate, or forecast."
	}
	spec.Type = kind
	switch kind {
	case "list":
		items := strings.ToLower(strings.TrimSpace(spec.Items))
		if items != "text" && items != "number" && items != "date" {
			return extractionField{}, field + ".items must be text, number, or date."
		}
		spec.Items = items
	case "estimate", "forecast":
		if _, ok := numericOrString(spec.Min); !ok {
			return extractionField{}, field + ".min is required for an " + kind + " field."
		}
		if _, ok := numericOrString(spec.Max); !ok {
			return extractionField{}, field + ".max is required for an " + kind + " field."
		}
	}
	if kind == "forecast" {
		if spec.Horizon == nil || *spec.Horizon < 1 || *spec.Horizon > 64 {
			return extractionField{}, field + ".horizon must be an integer between 1 and 64."
		}
		switch strings.ToLower(strings.TrimSpace(spec.Interval)) {
		case "step", "minute", "hour", "day", "week", "month", "quarter", "year":
		default:
			return extractionField{}, field + ".interval must be step, minute, hour, day, week, month, quarter, or year."
		}
	}
	if spec.NullThreshold != nil && (*spec.NullThreshold < 0 || *spec.NullThreshold > 1) {
		return extractionField{}, field + ".null_threshold must be between 0 and 1."
	}
	if spec.Decimals != nil && (*spec.Decimals < 0 || *spec.Decimals > 6) {
		return extractionField{}, field + ".decimals must be between 0 and 6."
	}
	return spec, ""
}

// extractionAnswer builds the deterministic typed answer for one field, with
// scenario overrides applied.
func extractionAnswer(id string, field extractionField, referenceDate string, spec *scenario.ExtractionSpec) (map[string]any, *apierr.Error) {
	override := extractionOverride(id, spec)
	answer := defaultExtractionAnswer(field, referenceDate)
	if override == nil {
		return answer, nil
	}
	if override.Unit != "" {
		answer["unit"] = override.Unit
	}
	if override.Value != nil {
		value, ok := coerceExtractionValue(field.Type, field.Items, override.Value)
		if !ok {
			return nil, serverError(fmt.Sprintf("scenario extraction override for field %q does not match type %q", id, field.Type))
		}
		answer["value"] = value
	}
	if override.Confidence != nil {
		answer["confidence"] = round4(*override.Confidence)
	}
	if override.PNull != nil {
		answer["p_null"] = round4(*override.PNull)
	}
	if len(override.Span) == 2 {
		answer["span"] = []int{override.Span[0], override.Span[1]}
	}
	return answer, nil
}

func extractionOverride(id string, spec *scenario.ExtractionSpec) *scenario.ExtractionAnswer {
	if spec == nil {
		return nil
	}
	if answer, ok := spec.Fields[id]; ok {
		return &answer
	}
	if answer, ok := spec.Fields["*"]; ok {
		return &answer
	}
	return nil
}

func defaultExtractionAnswer(field extractionField, referenceDate string) map[string]any {
	answer := extractionAnswerForType(field, referenceDate)
	if field.Unit != "" {
		if _, ok := answer["unit"]; !ok {
			answer["unit"] = field.Unit
		}
	}
	return answer
}

// extractionAnswerForType returns the fixture answer for a field type.
func extractionAnswerForType(field extractionField, referenceDate string) map[string]any {
	date := referenceDate
	if date == "" {
		date = "2026-12-10"
	}
	switch field.Type {
	case "number":
		value := 42.0
		if field.Decimals != nil {
			value = roundTo(42.5, *field.Decimals)
		}
		if field.Integer != nil && *field.Integer {
			value = 42
		}
		return map[string]any{"type": "number", "value": value, "confidence": 0.9, "p_null": 0.05}
	case "date":
		return map[string]any{"type": "date", "value": date, "confidence": 0.9, "p_null": 0.05}
	case "datetime":
		return map[string]any{"type": "datetime", "value": date + "T12:00:00Z", "confidence": 0.9, "p_null": 0.05}
	case "time":
		return map[string]any{"type": "time", "value": "12:00:00", "confidence": 0.9, "p_null": 0.05}
	case "list":
		values := []any{"simulated-1", "simulated-2"}
		confidences := []any{0.9, 0.9}
		switch field.Items {
		case "number":
			values = []any{1.0, 2.0}
		case "date":
			values = []any{"2026-01-01", "2026-01-02"}
		}
		return map[string]any{"type": "list", "value": values, "confidences": confidences, "p_null": 0.05}
	case "duration":
		unit := field.Unit
		if unit == "" {
			unit = "minutes"
		}
		return map[string]any{"type": "duration", "value": 5.0, "unit": unit, "confidence": 0.9, "p_null": 0.05}
	case "estimate":
		return estimateAnswer(field, "estimate")
	case "forecast":
		return estimateAnswer(field, "forecast")
	default:
		return map[string]any{"type": "text", "value": "simulated", "confidence": 0.9, "p_null": 0.05, "span": []int{0, 1}}
	}
}

// estimateAnswer builds a distribution answer for estimate and forecast fields.
func estimateAnswer(field extractionField, kind string) map[string]any {
	minimum, minOK := rawNumber(field.Min)
	maximum, maxOK := rawNumber(field.Max)
	answer := map[string]any{"type": kind, "confidence": 0.9, "p_null": 0.05}
	if minOK && maxOK {
		midpoint := round4((minimum + maximum) / 2)
		answer["value"] = midpoint
		answer["mean"] = midpoint
		answer["median"] = midpoint
		answer["p10"] = round4(minimum + 0.25*(maximum-minimum))
		answer["p90"] = round4(minimum + 0.75*(maximum-minimum))
		if kind == "forecast" {
			horizon := 1
			if field.Horizon != nil {
				horizon = *field.Horizon
			}
			steps := make([]any, 0, horizon)
			values := make([]any, 0, horizon)
			for i := 0; i < horizon; i++ {
				step := round4(minimum + (maximum-minimum)*float64(i+1)/float64(horizon+1))
				steps = append(steps, map[string]any{"value": step})
				values = append(values, step)
			}
			answer["steps"] = steps
			answer["value"] = values
		}
		return answer
	}
	value, _ := rawString(field.Min)
	answer["value"] = value
	answer["guess"] = value
	return answer
}

// coerceExtractionValue forces a scenario override onto the field's type.
func coerceExtractionValue(kind, items string, value any) (any, bool) {
	switch kind {
	case "number":
		if number, ok := toFloat(value); ok {
			return number, true
		}
	case "date", "datetime", "time", "text":
		if text, ok := value.(string); ok {
			return text, true
		}
	case "duration":
		if number, ok := toFloat(value); ok {
			return number, true
		}
	case "estimate", "forecast":
		if number, ok := toFloat(value); ok {
			return number, true
		}
		if text, ok := value.(string); ok {
			return text, true
		}
	case "list":
		values, ok := value.([]any)
		if !ok {
			return nil, false
		}
		out := make([]any, 0, len(values))
		for _, item := range values {
			switch items {
			case "number":
				number, ok := toFloat(item)
				if !ok {
					return nil, false
				}
				out = append(out, number)
			default:
				text, ok := item.(string)
				if !ok {
					return nil, false
				}
				out = append(out, text)
			}
		}
		return out, true
	}
	return nil, false
}

func toFloat(value any) (float64, bool) {
	switch typed := value.(type) {
	case float64:
		return typed, true
	case int:
		return float64(typed), true
	case string:
		number, err := strconv.ParseFloat(typed, 64)
		if err != nil {
			return 0, false
		}
		return number, true
	default:
		return 0, false
	}
}

func numericOrString(raw json.RawMessage) (string, bool) {
	if len(raw) == 0 {
		return "", false
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", false
	}
	switch typed := value.(type) {
	case float64:
		return strconv.FormatFloat(typed, 'f', -1, 64), true
	case string:
		return typed, strings.TrimSpace(typed) != ""
	default:
		return "", false
	}
}

func rawNumber(raw json.RawMessage) (float64, bool) {
	text, ok := numericOrString(raw)
	if !ok {
		return 0, false
	}
	number, err := strconv.ParseFloat(text, 64)
	if err != nil || math.IsNaN(number) || math.IsInf(number, 0) {
		return 0, false
	}
	return number, true
}

func rawString(raw json.RawMessage) (string, bool) {
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", false
	}
	text, ok := value.(string)
	return text, ok
}

func roundTo(value float64, decimals int) float64 {
	factor := math.Pow(10, float64(decimals))
	return math.Round(value*factor) / factor
}

// serverError renders an internal simulator error.
func serverError(message string) *apierr.Error {
	return apierr.New(http.StatusInternalServerError, "server_error", "server_error", message)
}

// validateExtractionAssets rejects malformed assets and asset keys that the
// state text does not reference.
func validateExtractionAssets(value any, state string) string {
	if value == nil {
		return ""
	}
	entries, ok := value.(map[string]any)
	if !ok {
		return "assets must be an object keyed by asset name."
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
			return field + " must be an asset object."
		}
		var asset decisionsAsset
		if err := json.Unmarshal(encoded, &asset); err != nil {
			return field + " must be an asset object."
		}
		switch asset.Type {
		case "", "image":
		case "document":
		default:
			return field + ".type must be image or document."
		}
		switch strings.ToLower(asset.Format) {
		case "png", "jpg", "jpeg":
		case "pdf":
			if asset.Type != "document" {
				return field + ".format pdf requires type document."
			}
		default:
			return field + ".format must be png, jpg, jpeg, or pdf."
		}
		if _, err := base64.StdEncoding.DecodeString(asset.DataBase64); err != nil || asset.DataBase64 == "" {
			return field + ".data_base64 must be non-empty standard base64."
		}
		if !strings.Contains(state, key) {
			return field + " is not referenced by the state text."
		}
	}
	return ""
}
