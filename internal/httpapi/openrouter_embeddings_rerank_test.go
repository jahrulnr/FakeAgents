package httpapi_test

import (
	"encoding/base64"
	"encoding/binary"
	"math"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jahrulnr/fakeagents/internal/config"
	"github.com/jahrulnr/fakeagents/internal/scenario"
)

func TestOpenRouterEmbeddings(t *testing.T) {
	server := newServer(t, func(cfg *config.Config) {
		cfg.Defaults.StrictModels = true
	})
	postEmbeddings := func(body map[string]any) (int, map[string]any) {
		res, raw := server.post(t, "/api/v1/embeddings", body, nil)
		return res.StatusCode, decodeMap(t, raw)
	}
	vector := func(payload map[string]any, item int) []float64 {
		t.Helper()
		data, ok := payload["data"].([]any)
		if !ok || item >= len(data) {
			t.Fatalf("missing embedding data item %d: %v", item, payload)
		}
		entry, ok := data[item].(map[string]any)
		if !ok {
			t.Fatalf("embedding item %d is malformed: %v", item, data[item])
		}
		values, ok := entry["embedding"].([]any)
		if !ok {
			t.Fatalf("embedding item %d is not a float array: %v", item, entry["embedding"])
		}
		out := make([]float64, 0, len(values))
		for _, value := range values {
			number, ok := value.(float64)
			if !ok {
				t.Fatalf("embedding value is not numeric: %v", value)
			}
			out = append(out, number)
		}
		return out
	}

	status, payload := postEmbeddings(map[string]any{"model": "fake-embed", "input": "hello embeddings"})
	if status != http.StatusOK {
		t.Fatalf("status = %d: %v", status, payload)
	}
	if payload["object"] != "list" || !strings.HasPrefix(payload["id"].(string), "gen-emb-") || payload["model"] != "fake-embed" {
		t.Fatalf("unexpected envelope: %v", payload)
	}
	first := vector(payload, 0)
	if len(first) != 8 {
		t.Fatalf("len(first) = %d, want 8", len(first))
	}
	norm := 0.0
	for _, value := range first {
		norm = math.Hypot(norm, value)
	}
	if math.Abs(norm-1) > 1e-12 {
		t.Fatalf("embedding norm = %.15f, want unit length", norm)
	}
	usage := payload["usage"].(map[string]any)
	if usage["prompt_tokens"] != usage["total_tokens"] || usage["cost"] != float64(0) {
		t.Fatalf("unexpected usage: %v", usage)
	}

	status, repeatPayload := postEmbeddings(map[string]any{"model": "fake-embed", "input": "hello embeddings"})
	if status != http.StatusOK || !slices.Equal(first, vector(repeatPayload, 0)) {
		t.Fatalf("repeat embedding differed: first=%v repeat=%v", first, vector(repeatPayload, 0))
	}
	status, differentPayload := postEmbeddings(map[string]any{"model": "fake-embed", "input": "another input"})
	if status != http.StatusOK || slices.Equal(first, vector(differentPayload, 0)) {
		t.Fatalf("distinct inputs produced the same vector: %v", first)
	}

	status, batchPayload := postEmbeddings(map[string]any{"model": "fake-embed", "input": []any{"first", "second"}})
	if status != http.StatusOK {
		t.Fatalf("batch status = %d: %v", status, batchPayload)
	}
	data := batchPayload["data"].([]any)
	if len(data) != 2 || data[0].(map[string]any)["index"] != float64(0) || data[1].(map[string]any)["index"] != float64(1) {
		t.Fatalf("batch indexes out of order: %v", data)
	}

	for name, tc := range map[string]struct {
		input any
		items int
	}{
		"token array":       {[]any{1, 2, 3}, 1},
		"token array batch": {[]any{[]any{1, 2}, []any{3}}, 2},
		"contextual chunks": {[]any{[]any{"a", "b"}, []any{"c"}}, 3},
		"multimodal parts": {[]any{map[string]any{"content": []any{
			map[string]any{"type": "text", "text": "a plate"},
			map[string]any{"type": "image_url", "image_url": map[string]any{"url": "https://example.com/plate.jpg"}},
		}}}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			status, payload := postEmbeddings(map[string]any{"model": "fake-embed", "input": tc.input})
			if status != http.StatusOK {
				t.Fatalf("status = %d: %v", status, payload)
			}
			if got := len(payload["data"].([]any)); got != tc.items {
				t.Fatalf("items = %d, want %d: %v", got, tc.items, payload["data"])
			}
		})
	}
	status, objectPayload := postEmbeddings(map[string]any{"model": "fake-embed", "input": []any{map[string]any{"text": "missing content"}}})
	if status != http.StatusBadRequest {
		t.Fatalf("object without content status = %d, want 400: %v", status, objectPayload)
	}

	status, reducedPayload := postEmbeddings(map[string]any{"model": "fake-embed", "input": "hello embeddings", "dimensions": 4})
	if status != http.StatusOK {
		t.Fatalf("dimensions status = %d: %v", status, reducedPayload)
	}
	reduced := vector(reducedPayload, 0)
	if len(reduced) != 4 {
		t.Fatalf("len(reduced) = %d, want 4", len(reduced))
	}
	status, base64Payload := postEmbeddings(map[string]any{
		"model": "fake-embed", "input": "hello embeddings", "dimensions": 4, "encoding_format": "base64",
	})
	if status != http.StatusOK {
		t.Fatalf("base64 status = %d: %v", status, base64Payload)
	}
	encoded := base64Payload["data"].([]any)[0].(map[string]any)["embedding"].(string)
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatalf("decode base64 embedding: %v", err)
	}
	if len(decoded) != 16 {
		t.Fatalf("len(decoded) = %d, want 16", len(decoded))
	}
	for i, want := range reduced {
		got := float64(math.Float32frombits(binary.LittleEndian.Uint32(decoded[i*4:])))
		if got != float64(float32(want)) {
			t.Fatalf("base64 value %d = %v, want float32(%v)", i, got, want)
		}
	}

	for name, body := range map[string]map[string]any{
		"empty input":         {"model": "fake-embed", "input": ""},
		"empty input array":   {"model": "fake-embed", "input": []any{}},
		"zero dimensions":     {"model": "fake-embed", "input": "x", "dimensions": 0},
		"model dimensions":    {"model": "fake-embed", "input": "x", "dimensions": 9},
		"bad encoding format": {"model": "fake-embed", "input": "x", "encoding_format": "hex"},
	} {
		status, payload := postEmbeddings(body)
		if status != http.StatusBadRequest {
			t.Fatalf("%s status = %d, want 400: %v", name, status, payload)
		}
	}

	status, unknownPayload := postEmbeddings(map[string]any{"model": "missing-embed", "input": "x"})
	if status != http.StatusNotFound || openRouterErrorType(t, unknownPayload) != "not_found" {
		t.Fatalf("unknown model status/type = %d/%q: %v", status, openRouterErrorType(t, unknownPayload), unknownPayload)
	}
	status, wrongModelPayload := postEmbeddings(map[string]any{"model": "fake-gpt-4o", "input": "x"})
	if status != http.StatusBadRequest || !strings.Contains(wrongModelPayload["error"].(map[string]any)["message"].(string), "does not serve embeddings") {
		t.Fatalf("wrong model status/error = %d/%v", status, wrongModelPayload)
	}
}

func TestOpenRouterEmbeddingsScenarioOverride(t *testing.T) {
	server := newServer(t, func(cfg *config.Config) {
		cfg.Scenarios = []scenario.Spec{{
			Name: "vec",
			Match: scenario.Match{
				Endpoints:  []string{"embeddings"},
				JSONEquals: map[string]any{"model": "fake-embed"},
			},
			Respond: scenario.Respond{Embedding: &scenario.EmbeddingSpec{Vectors: map[string][]float64{
				"*": {0.5, 0.5, 0.5, 0.5, 0.5, 0.5, 0.5, 0.5},
			}}},
		}}
	})
	res, raw := server.post(t, "/api/v1/embeddings", map[string]any{"model": "fake-embed", "input": "override"}, nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d: %s", res.StatusCode, raw)
	}
	payload := decodeMap(t, raw)
	values := payload["data"].([]any)[0].(map[string]any)["embedding"].([]any)
	if len(values) != 8 {
		t.Fatalf("len(values) = %d, want 8", len(values))
	}
	for _, value := range values {
		if value != 0.5 {
			t.Fatalf("override value = %v, want 0.5 in %v", value, values)
		}
	}

	res, raw = server.get(t, "/_fakeagents/requests?limit=1", nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("requests status = %d: %s", res.StatusCode, raw)
	}
	entry := decodeMap(t, raw)["data"].([]any)[0].(map[string]any)
	if entry["endpoint"] != "embeddings" || entry["model"] != "fake-embed" || entry["scenario"] != "vec" {
		t.Fatalf("unexpected recorded request: %v", entry)
	}
}

func TestOpenRouterRerank(t *testing.T) {
	server := newServer(t, nil)
	documents := []any{
		"Billing starts on the first.",
		"Reset your password from account settings.",
		"Password resets require email verification.",
	}
	postRerank := func(body map[string]any) (int, map[string]any) {
		res, raw := server.post(t, "/api/v1/rerank", body, nil)
		return res.StatusCode, decodeMap(t, raw)
	}
	baseBody := func() map[string]any {
		return map[string]any{"model": "fake-rerank", "query": "reset password", "documents": documents}
	}
	resultRows := func(payload map[string]any) []any {
		t.Helper()
		rows, ok := payload["results"].([]any)
		if !ok {
			t.Fatalf("missing results: %v", payload)
		}
		return rows
	}

	status, payload := postRerank(baseBody())
	if status != http.StatusOK {
		t.Fatalf("status = %d: %v", status, payload)
	}
	if !strings.HasPrefix(payload["id"].(string), "gen-rr-") || payload["model"] != "fake-rerank" || payload["provider"] != "FakeAgents" {
		t.Fatalf("unexpected envelope: %v", payload)
	}
	rows := resultRows(payload)
	if len(rows) != 3 {
		t.Fatalf("len(rows) = %d, want 3", len(rows))
	}
	previous := math.Inf(1)
	seenScores := map[float64]bool{}
	seenIndexes := []int{}
	for _, rowValue := range rows {
		row := rowValue.(map[string]any)
		score := row["relevance_score"].(float64)
		if score > previous {
			t.Fatalf("scores are not descending: %v", rows)
		}
		if score < 0.5 || score > 1 || seenScores[score] {
			t.Fatalf("score %v is outside (0.5,1] or duplicated in %v", score, rows)
		}
		seenScores[score] = true
		previous = score
		seenIndexes = append(seenIndexes, int(row["index"].(float64)))
		document := row["document"].(map[string]any)
		if len(document) != 1 || document["text"] == "" {
			t.Fatalf("string document did not echo normalized text: %v", document)
		}
	}
	if slices.Equal(seenIndexes, []int{0, 1, 2}) {
		t.Fatalf("test fixture did not exercise deterministic reordering: %v", rows)
	}

	status, repeatPayload := postRerank(baseBody())
	if status != http.StatusOK {
		t.Fatalf("repeat status = %d: %v", status, repeatPayload)
	}
	for i := range rows {
		if rows[i].(map[string]any)["index"] != resultRows(repeatPayload)[i].(map[string]any)["index"] ||
			rows[i].(map[string]any)["relevance_score"] != resultRows(repeatPayload)[i].(map[string]any)["relevance_score"] {
			t.Fatalf("repeat rerank differed: %v vs %v", rows, resultRows(repeatPayload))
		}
	}

	topBody := baseBody()
	topBody["top_n"] = 2
	status, topPayload := postRerank(topBody)
	if status != http.StatusOK {
		t.Fatalf("top_n status = %d: %v", status, topPayload)
	}
	topRows := resultRows(topPayload)
	if len(topRows) != 2 {
		t.Fatalf("len(topRows) = %d, want 2", len(topRows))
	}
	for i := range topRows {
		if topRows[i].(map[string]any)["index"] != rows[i].(map[string]any)["index"] {
			t.Fatalf("top_n changed relative order: full=%v top=%v", rows, topRows)
		}
	}

	structuredBody := baseBody()
	structuredBody["documents"] = []any{map[string]any{"text": "red shoe", "image": "https://example.com/shoe.jpg"}}
	status, structuredPayload := postRerank(structuredBody)
	if status != http.StatusOK {
		t.Fatalf("structured status = %d: %v", status, structuredPayload)
	}
	document := resultRows(structuredPayload)[0].(map[string]any)["document"].(map[string]any)
	if document["text"] != "red shoe" || document["image"] != "https://example.com/shoe.jpg" {
		t.Fatalf("structured document did not echo: %v", document)
	}

	for name, mutate := range map[string]func(map[string]any){
		"empty documents": func(body map[string]any) { body["documents"] = []any{} },
		"large top_n":     func(body map[string]any) { body["top_n"] = 4 },
		"empty query":     func(body map[string]any) { body["query"] = "" },
	} {
		body := baseBody()
		mutate(body)
		status, payload := postRerank(body)
		if status != http.StatusBadRequest {
			t.Fatalf("%s status = %d, want 400: %v", name, status, payload)
		}
	}

	wrongBody := baseBody()
	wrongBody["model"] = "fake-gpt-4o"
	status, wrongPayload := postRerank(wrongBody)
	if status != http.StatusBadRequest || !strings.Contains(wrongPayload["error"].(map[string]any)["message"].(string), "does not serve rerank") {
		t.Fatalf("wrong model status/error = %d/%v", status, wrongPayload)
	}
}

func TestOpenRouterRerankScenarioOverride(t *testing.T) {
	server := newServer(t, func(cfg *config.Config) {
		cfg.Scenarios = []scenario.Spec{{
			Name:  "rank",
			Match: scenario.Match{Endpoints: []string{"rerank"}},
			Respond: scenario.Respond{Rerank: &scenario.RerankSpec{Scores: map[string]float64{
				"0": 0.9,
				"1": 0.1,
				"2": 0.8,
			}}},
		}}
	})
	res, raw := server.post(t, "/api/v1/rerank", map[string]any{
		"model": "fake-rerank", "query": "q", "documents": []any{"zero", "one", "two"},
	}, nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d: %s", res.StatusCode, raw)
	}
	rows := decodeMap(t, raw)["results"].([]any)
	gotIndexes := []int{}
	for _, rowValue := range rows {
		gotIndexes = append(gotIndexes, int(rowValue.(map[string]any)["index"].(float64)))
	}
	if !slices.Equal(gotIndexes, []int{0, 2, 1}) {
		t.Fatalf("override indexes = %v, want [0 2 1]", gotIndexes)
	}

	res, raw = server.get(t, "/_fakeagents/requests?limit=1", nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("requests status = %d: %s", res.StatusCode, raw)
	}
	entry := decodeMap(t, raw)["data"].([]any)[0].(map[string]any)
	if entry["endpoint"] != "rerank" || entry["model"] != "fake-rerank" || entry["scenario"] != "rank" {
		t.Fatalf("unexpected recorded request: %v", entry)
	}
}

func TestOpenRouterRerankScenarioOrder(t *testing.T) {
	server := newServer(t, func(cfg *config.Config) {
		cfg.Scenarios = []scenario.Spec{{
			Name:  "rank-order",
			Match: scenario.Match{Endpoints: []string{"rerank"}},
			Respond: scenario.Respond{Rerank: &scenario.RerankSpec{
				Scores: map[string]float64{"0": 0.9, "1": 0.8, "2": 0.7},
				Order:  []int{2, 99},
			}},
		}}
	})
	res, raw := server.post(t, "/api/v1/rerank", map[string]any{
		"model": "fake-rerank", "query": "q", "documents": []any{"zero", "one", "two"}, "top_n": 2,
	}, nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d: %s", res.StatusCode, raw)
	}
	rows := decodeMap(t, raw)["results"].([]any)
	gotIndexes := []int{}
	for _, rowValue := range rows {
		gotIndexes = append(gotIndexes, int(rowValue.(map[string]any)["index"].(float64)))
	}
	if !slices.Equal(gotIndexes, []int{2, 0}) {
		t.Fatalf("ordered indexes = %v, want [2 0]", gotIndexes)
	}
}

func TestOpenRouterEmbeddingsMiddlewareApplies(t *testing.T) {
	body := map[string]any{"model": "fake-embed", "input": "middleware"}

	t.Run("auth", func(t *testing.T) {
		server := newServer(t, func(cfg *config.Config) {
			cfg.Auth.Mode = "required"
			cfg.Auth.AcceptAny = true
		})
		res, raw := server.post(t, "/api/v1/embeddings", body, nil)
		if res.StatusCode != http.StatusUnauthorized {
			t.Fatalf("unauthenticated status = %d, want 401: %s", res.StatusCode, raw)
		}
		res, raw = server.post(t, "/api/v1/embeddings", body, map[string]string{"Authorization": "Bearer any-key"})
		if res.StatusCode != http.StatusOK {
			t.Fatalf("authenticated status = %d, want 200: %s", res.StatusCode, raw)
		}
	})

	t.Run("required header", func(t *testing.T) {
		server := newServer(t, func(cfg *config.Config) {
			cfg.RequiredHeaders = []config.HeaderRule{{Name: "X-Client", Endpoints: []string{"embeddings"}}}
		})
		res, raw := server.post(t, "/api/v1/embeddings", body, nil)
		if res.StatusCode != http.StatusBadRequest {
			t.Fatalf("missing header status = %d, want 400: %s", res.StatusCode, raw)
		}
		res, raw = server.post(t, "/api/v1/embeddings", body, map[string]string{"X-Client": "test"})
		if res.StatusCode != http.StatusOK {
			t.Fatalf("with header status = %d, want 200: %s", res.StatusCode, raw)
		}
	})

	t.Run("rate limit", func(t *testing.T) {
		server := newServer(t, func(cfg *config.Config) {
			cfg.RateLimit.Enabled = true
			cfg.RateLimit.RequestsPerMinute = 1
			cfg.RateLimit.TokensPerMinute = 0
		})
		res, raw := server.post(t, "/api/v1/embeddings", body, nil)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("first status = %d, want 200: %s", res.StatusCode, raw)
		}
		res, raw = server.post(t, "/api/v1/embeddings", body, nil)
		if res.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("second status = %d, want 429: %s", res.StatusCode, raw)
		}
	})
}
