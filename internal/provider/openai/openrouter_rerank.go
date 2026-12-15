package openai

import (
	"crypto/sha256"
	"encoding/binary"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/jahrulnr/fakeagents/internal/httpx"
	"github.com/jahrulnr/fakeagents/internal/scenario"
)

type rerankDocument struct {
	Text     string
	Image    string
	HasText  bool
	HasImage bool
}

func (d rerankDocument) echo() map[string]any {
	out := map[string]any{}
	if d.HasText {
		out["text"] = d.Text
	}
	if d.HasImage {
		out["image"] = d.Image
	}
	return out
}

func (d rerankDocument) hashText() string {
	if d.Text != "" && d.Image != "" {
		return d.Text + "\x00" + d.Image
	}
	if d.Text != "" {
		return d.Text
	}
	return d.Image
}

// OpenRouterRerank handles POST /api/v1/rerank.
func (h *Handler) OpenRouterRerank(w http.ResponseWriter, r *http.Request) {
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
	query, ok := raw["query"].(string)
	if !ok || utf8.RuneCountInString(query) < 1 || utf8.RuneCountInString(query) > 32000 {
		h.mediaError(w, r, "query", "query must contain 1 to 32000 characters.")
		return
	}
	documentValues, ok := raw["documents"].([]any)
	if !ok || len(documentValues) < 1 || len(documentValues) > 1024 {
		h.mediaError(w, r, "documents", "documents must contain 1 to 1024 entries.")
		return
	}
	documents := make([]rerankDocument, 0, len(documentValues))
	for _, value := range documentValues {
		document, ok := normalizeRerankDocument(value)
		if !ok {
			h.mediaError(w, r, "documents", "documents entries must be non-empty strings or objects with text and/or image.")
			return
		}
		documents = append(documents, document)
	}

	topN := len(documents)
	if value, exists := raw["top_n"]; exists && value != nil {
		number, ok := value.(float64)
		if !ok || number != math.Trunc(number) {
			h.mediaError(w, r, "top_n", "top_n must be an integer between 1 and the number of documents.")
			return
		}
		topN = int(number)
	}
	if topN < 1 || topN > len(documents) {
		h.mediaError(w, r, "top_n", "top_n must be an integer between 1 and the number of documents.")
		return
	}

	promptParts := make([]string, 0, len(documents)+1)
	promptParts = append(promptParts, query)
	for _, document := range documents {
		promptParts = append(promptParts, document.hashText())
	}
	plan := h.openRouterPlan(w, r, scenario.EndpointRerank, model, strings.Join(promptParts, "\n"), raw)
	if plan == nil {
		return
	}
	if h.clock.Sleep(r.Context(), plan.Latency.Total) != nil {
		return
	}

	type result struct {
		index    int
		score    float64
		document rerankDocument
	}
	results := make([]result, 0, len(documents))
	for i, document := range documents {
		score := rerankScore(query, document.hashText())
		if plan.Rerank != nil {
			if override, ok := plan.Rerank.Scores[strconv.Itoa(i)]; ok {
				score = override
			} else if override, ok := plan.Rerank.Scores["*"]; ok {
				score = override
			}
		}
		results = append(results, result{index: i, score: score, document: document})
	}
	sort.SliceStable(results, func(i, j int) bool {
		if results[i].score == results[j].score {
			return results[i].index < results[j].index
		}
		return results[i].score > results[j].score
	})
	if plan.Rerank != nil && len(plan.Rerank.Order) > 0 {
		byIndex := make(map[int]result, len(results))
		for _, item := range results {
			byIndex[item.index] = item
		}
		used := make(map[int]bool, len(plan.Rerank.Order))
		ordered := make([]result, 0, len(results))
		for _, index := range plan.Rerank.Order {
			item, ok := byIndex[index]
			if !ok || used[index] {
				continue
			}
			used[index] = true
			ordered = append(ordered, item)
		}
		for _, item := range results {
			if !used[item.index] {
				ordered = append(ordered, item)
			}
		}
		results = ordered
	}
	results = results[:topN]

	payloadResults := make([]map[string]any, 0, len(results))
	for _, item := range results {
		payloadResults = append(payloadResults, map[string]any{
			"index": item.index, "relevance_score": item.score, "document": item.document.echo(),
		})
	}
	usageTokens := plan.Usage.InputTokens + plan.Usage.CachedTokens + plan.Usage.CacheWriteTokens
	response := map[string]any{
		"id": h.ids.New("gen-rr-"), "model": plan.Model, "provider": "FakeAgents", "results": payloadResults,
		"usage": map[string]any{"search_units": 1, "total_tokens": usageTokens, "cost": 0},
	}
	if err := httpx.WriteJSON(w, http.StatusOK, response); err != nil {
		h.logger.Error("write rerank response", "error", err, "request_id", plan.Meta.RequestID)
	}
}

func normalizeRerankDocument(value any) (rerankDocument, bool) {
	if text, ok := value.(string); ok {
		return rerankDocument{Text: text, HasText: true}, text != ""
	}
	object, ok := value.(map[string]any)
	if !ok {
		return rerankDocument{}, false
	}
	var document rerankDocument
	if value, exists := object["text"]; exists {
		text, ok := value.(string)
		if !ok {
			return rerankDocument{}, false
		}
		document.Text = text
		document.HasText = true
	}
	if value, exists := object["image"]; exists {
		image, ok := value.(string)
		if !ok {
			return rerankDocument{}, false
		}
		document.Image = image
		document.HasImage = true
	}
	return document, document.Text != "" || document.Image != ""
}

func rerankScore(query, documentText string) float64 {
	sum := sha256.Sum256([]byte(query + "\x00" + documentText))
	value := binary.BigEndian.Uint32(sum[:4])
	score := 0.5 + 0.5*(float64(value)/4294967296.0)
	return math.Round(score*1e6) / 1e6
}
