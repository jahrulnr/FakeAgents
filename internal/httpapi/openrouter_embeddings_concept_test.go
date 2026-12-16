package httpapi_test

import (
	"math"
	"net/http"
	"slices"
	"testing"

	"github.com/jahrulnr/fakeagents/internal/config"
)

func TestOpenRouterEmbeddingsConceptMode(t *testing.T) {
	server := newServer(t, func(cfg *config.Config) {
		cfg.Defaults.StrictModels = true
	})
	post := func(body map[string]any) map[string]any {
		t.Helper()
		res, raw := server.post(t, "/api/v1/embeddings", body, nil)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("status = %d: %s", res.StatusCode, raw)
		}
		return decodeMap(t, raw)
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
	cosine := func(a, b []float64) float64 {
		t.Helper()
		var dot, na, nb float64
		for i := range a {
			dot += a[i] * b[i]
			na += a[i] * a[i]
			nb += b[i] * b[i]
		}
		if na == 0 || nb == 0 {
			return 0
		}
		return dot / (math.Sqrt(na) * math.Sqrt(nb))
	}
	concept := func(input any) map[string]any {
		return post(map[string]any{"model": "fake-embed-concept", "input": input})
	}

	t.Run("same concept group shares a vector", func(t *testing.T) {
		payload := concept([]any{"forgot the password", "kata sandi"})
		a, b := vector(payload, 0), vector(payload, 1)
		if !slices.Equal(a, b) {
			t.Fatalf("vectors differ: %v vs %v", a, b)
		}
		if got := cosine(a, b); math.Abs(got-1) > 1e-9 {
			t.Fatalf("cosine = %v, want 1", got)
		}
	})

	t.Run("different concept groups are orthogonal", func(t *testing.T) {
		payload := concept([]any{"reset the password", "deploy the release"})
		a, b := vector(payload, 0), vector(payload, 1)
		if got := cosine(a, b); math.Abs(got) > 1e-9 {
			t.Fatalf("cosine = %v, want 0", got)
		}
	})

	t.Run("no concept group returns the zero vector", func(t *testing.T) {
		payload := concept("the quick brown fox")
		v := vector(payload, 0)
		if len(v) != 8 {
			t.Fatalf("dimensions = %d, want 8", len(v))
		}
		for i, value := range v {
			if value != 0 {
				t.Fatalf("dimension %d = %v, want zero vector %v", i, value, v)
			}
		}
	})

	t.Run("fake-embed output is unchanged", func(t *testing.T) {
		payload := post(map[string]any{"model": "fake-embed", "input": "hello embeddings"})
		want := []float64{
			-0.30435520547576844, 0.00762967491125389, 0.22726882383157684, 0.26404878612015004,
			-0.48224620677675695, 0.09001780964971766, -0.2933549096635947, -0.6776541184076128,
		}
		if got := vector(payload, 0); !slices.Equal(got, want) {
			t.Fatalf("fake-embed vector = %v, want %v", got, want)
		}
	})
}
