package openai

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jahrulnr/fakeagents/internal/httpx"
	"github.com/jahrulnr/fakeagents/internal/scenario"
	"github.com/jahrulnr/fakeagents/internal/token"
)

// OpenRouterEmbeddings handles POST /api/v1/embeddings.
func (h *Handler) OpenRouterEmbeddings(w http.ResponseWriter, r *http.Request) {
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
	items, ok := embeddingInputItems(raw["input"])
	if !ok {
		h.mediaError(w, r, "input", "input must be a non-empty string, string array, token array, chunk list, or content-part list.")
		return
	}

	dimensions := 0
	if value, exists := raw["dimensions"]; exists && value != nil {
		number, ok := value.(float64)
		if !ok || number != math.Trunc(number) {
			h.mediaError(w, r, "dimensions", "dimensions must be an integer between 1 and 3072.")
			return
		}
		dimensions = int(number)
	}
	if dimensions < 0 || dimensions > 3072 || (dimensions == 0 && raw["dimensions"] != nil) {
		h.mediaError(w, r, "dimensions", "dimensions must be an integer between 1 and 3072.")
		return
	}

	encodingFormat := "float"
	if value, exists := raw["encoding_format"]; exists && value != nil {
		encodingFormat, ok = value.(string)
		if !ok || (encodingFormat != "float" && encodingFormat != "base64") {
			h.mediaError(w, r, "encoding_format", "encoding_format must be float or base64.")
			return
		}
	}
	if value, exists := raw["input_type"]; exists && value != nil {
		inputType, ok := value.(string)
		if !ok || utf8.RuneCountInString(inputType) > 64 {
			h.mediaError(w, r, "input_type", "input_type must be a string of at most 64 characters.")
			return
		}
	}

	resolved, resolveErr := h.engine.ResolveAnyModel(model)
	if resolveErr != nil {
		h.fail(w, r, h.options(r), resolveErr)
		return
	}
	entry := h.engine.Lookup(resolved)
	concept := entry != nil && entry.ID == "fake-embed-concept"
	if entry != nil {
		if dimensions == 0 {
			dimensions = entry.Dimensions
		}
		if entry.Dimensions > 0 && dimensions > entry.Dimensions {
			h.mediaError(w, r, "dimensions", "dimensions must not exceed the model dimensions.")
			return
		}
	}
	if dimensions == 0 {
		dimensions = 8
	}

	plan := h.openRouterPlan(w, r, scenario.EndpointEmbeddings, resolved, strings.Join(items, "\n"), raw)
	if plan == nil {
		return
	}
	if h.clock.Sleep(r.Context(), plan.Latency.Total) != nil {
		return
	}

	data := make([]map[string]any, 0, len(items))
	for i, text := range items {
		var vector []float64
		if concept {
			vector = conceptEmbedding(text, dimensions)
		} else {
			vector = deterministicEmbedding(plan.Model, text, dimensions, i)
		}
		if plan.Embedding != nil {
			override, ok := plan.Embedding.Vectors[strconv.Itoa(i)]
			if !ok {
				override = plan.Embedding.Vectors["*"]
			}
			if len(override) > 0 {
				vector = make([]float64, dimensions)
				copy(vector, override)
			}
		}
		var encoded any = vector
		if encodingFormat == "base64" {
			encoded = embeddingBase64(vector)
		}
		data = append(data, map[string]any{"object": "embedding", "index": i, "embedding": encoded})
	}
	usageTokens := 0
	tokenCounter := token.New()
	for _, item := range items {
		usageTokens += tokenCounter.Count(item)
	}
	response := map[string]any{
		"object": "list", "id": h.ids.New("gen-emb-"), "data": data, "model": plan.Model,
		"usage": map[string]any{"prompt_tokens": usageTokens, "total_tokens": usageTokens, "cost": 0},
	}
	if err := httpx.WriteJSON(w, http.StatusOK, response); err != nil {
		h.logger.Error("write embeddings response", "error", err, "request_id", plan.Meta.RequestID)
	}
}

func embeddingInputItems(value any) ([]string, bool) {
	if text, ok := value.(string); ok {
		if text == "" {
			return nil, false
		}
		return []string{text}, true
	}
	values, ok := value.([]any)
	if !ok || len(values) == 0 {
		return nil, false
	}

	allStrings, allNumbers, allArrays, allObjects := true, true, true, true
	for _, item := range values {
		if _, ok := item.(string); !ok {
			allStrings = false
		}
		if _, ok := item.(float64); !ok {
			allNumbers = false
		}
		if _, ok := item.([]any); !ok {
			allArrays = false
		}
		if _, ok := item.(map[string]any); !ok {
			allObjects = false
		}
	}

	switch {
	case allStrings:
		items := make([]string, 0, len(values))
		for _, item := range values {
			text := item.(string)
			if text == "" {
				return nil, false
			}
			items = append(items, text)
		}
		return items, true
	case allNumbers:
		return []string{tokenArrayText(values)}, true
	case allArrays:
		numeric := true
		textual := true
		for _, item := range values {
			nested := item.([]any)
			if len(nested) == 0 {
				return nil, false
			}
			for _, element := range nested {
				if _, ok := element.(float64); !ok {
					numeric = false
				}
				if _, ok := element.(string); !ok {
					textual = false
				}
			}
		}
		if numeric {
			items := make([]string, 0, len(values))
			for _, item := range values {
				items = append(items, tokenArrayText(item.([]any)))
			}
			return items, true
		}
		if textual {
			items := []string{}
			for _, item := range values {
				for _, element := range item.([]any) {
					text := element.(string)
					if text == "" {
						return nil, false
					}
					items = append(items, text)
				}
			}
			if len(items) == 0 {
				return nil, false
			}
			return items, true
		}
	case allObjects:
		items := make([]string, 0, len(values))
		for _, item := range values {
			object := item.(map[string]any)
			content, ok := object["content"].([]any)
			if !ok || len(content) == 0 {
				return nil, false
			}
			parts := []string{}
			for _, partValue := range content {
				part, ok := partValue.(map[string]any)
				if !ok {
					continue
				}
				switch part["type"] {
				case "text":
					if text, ok := part["text"].(string); ok && text != "" {
						parts = append(parts, text)
					}
				case "image_url":
					if image, ok := part["image_url"].(map[string]any); ok {
						if url, ok := image["url"].(string); ok && url != "" {
							parts = append(parts, url)
						}
					}
				}
			}
			if len(parts) == 0 {
				return nil, false
			}
			items = append(items, strings.Join(parts, "\n"))
		}
		return items, true
	}
	return nil, false
}

func tokenArrayText(values []any) string {
	parts := make([]string, 0, len(values))
	for _, value := range values {
		parts = append(parts, fmt.Sprint(value))
	}
	return strings.Join(parts, " ")
}

func deterministicEmbedding(model, text string, dimensions, index int) []float64 {
	seed := sha256.Sum256([]byte(model + "\x00" + text + "\x00" + strconv.Itoa(dimensions) + "\x00" + strconv.Itoa(index)))
	values := make([]float64, dimensions)
	counter := uint32(0)
	for i := 0; i < dimensions; {
		input := make([]byte, 0, len(seed)+4)
		input = append(input, seed[:]...)
		input = binary.BigEndian.AppendUint32(input, counter)
		block := sha256.Sum256(input)
		for offset := 0; offset < len(block) && i < dimensions; offset += 4 {
			value := binary.BigEndian.Uint32(block[offset : offset+4])
			values[i] = (float64(value)/4294967296.0)*2 - 1
			i++
		}
		counter++
	}
	norm := 0.0
	for _, value := range values {
		norm = math.Hypot(norm, value)
	}
	if norm != 0 {
		for i := range values {
			values[i] /= norm
		}
	}
	return values
}

// conceptGroups gives fake-embed-concept its meaning: a text matching a
// group's words contributes that group's basis vector, so texts sharing a
// concept land close in cosine space while unrelated texts get the zero
// vector and cannot score above a similarity threshold by chance.
var conceptGroups = []struct {
	name  string
	words []string
}{
	{"credential", []string{"password", "sandi", "passwd", "login", "lupa"}},
	{"deploy", []string{"deploy", "rilis", "release"}},
}

func conceptEmbedding(text string, dimensions int) []float64 {
	matched := make([]bool, len(conceptGroups))
	for _, token := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r)
	}) {
		for i, group := range conceptGroups {
			if matched[i] {
				continue
			}
			for _, word := range group.words {
				if token == word {
					matched[i] = true
					break
				}
			}
		}
	}
	vector := make([]float64, dimensions)
	norm := 0.0
	for i, ok := range matched {
		if ok && i < dimensions {
			vector[i] = 1
			norm++
		}
	}
	if norm == 0 {
		return vector
	}
	inv := 1 / math.Sqrt(norm)
	for i := range vector {
		vector[i] *= inv
	}
	return vector
}

func embeddingBase64(vector []float64) string {
	buf := make([]byte, len(vector)*4)
	for i, value := range vector {
		binary.LittleEndian.PutUint32(buf[i*4:], math.Float32bits(float32(value)))
	}
	return base64.StdEncoding.EncodeToString(buf)
}
