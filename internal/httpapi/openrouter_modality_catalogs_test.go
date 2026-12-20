package httpapi_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"
)

func TestOpenRouterOutputModalityFilters(t *testing.T) {
	server := newServer(t, nil)
	for _, tc := range []struct {
		name  string
		query string
		want  []string
		count int
	}{
		{"default is text", "", nil, 7},
		{"decisions", "decisions", []string{"fake-decide"}, 1},
		{"audio", "audio", []string{"fake-audio-chat", "fake-music"}, 2},
		{"extraction", "extraction", []string{"fake-extract"}, 1},
		{"union", "image,video", []string{"fake-image", "fake-video"}, 2},
		{"all", "all", nil, 17},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := "/api/v1/models"
			if tc.query != "" {
				path += "?output_modalities=" + tc.query
			}
			res, body := server.get(t, path, nil)
			if res.StatusCode != http.StatusOK {
				t.Fatalf("status = %d: %s", res.StatusCode, body)
			}
			page := decodeMap(t, body)
			data := page["data"].([]any)
			if len(data) != tc.count || page["total_count"] != float64(tc.count) {
				t.Fatalf("unexpected entries: %v", page)
			}
			if tc.want != nil {
				got := catalogIDs(data)
				if !slices.Equal(got, tc.want) {
					t.Fatalf("ids = %v, want %v", got, tc.want)
				}
			}
		})
	}

	res, body := server.get(t, "/api/v1/models?output_modalities=all&limit=10", nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("paginated status = %d: %s", res.StatusCode, body)
	}
	page := decodeMap(t, body)
	if len(page["data"].([]any)) != 10 || page["total_count"] != float64(17) || page["links"].(map[string]any)["next"] == nil {
		t.Fatalf("unexpected paginated modality page: %v", page)
	}

	res, body = server.get(t, "/api/v1/models?output_modalities=unknown", nil)
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("unknown modality status = %d: %s", res.StatusCode, body)
	}
	err := decodeMap(t, body)["error"].(map[string]any)
	if err["code"] != float64(400) || !strings.Contains(err["message"].(string), `unknown modality "unknown"`) {
		t.Fatalf("unknown modality error = %v", err)
	}
}

func TestOpenRouterCatalogEntryModalitiesAndEndpoints(t *testing.T) {
	server := newServer(t, nil)
	res, body := server.get(t, "/api/v1/models?output_modalities=all", nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d: %s", res.StatusCode, body)
	}
	entries := map[string]map[string]any{}
	for _, item := range decodeMap(t, body)["data"].([]any) {
		entry := item.(map[string]any)
		entries[entry["id"].(string)] = entry
	}

	decide := entries["fake-decide"]
	architecture := decide["architecture"].(map[string]any)
	if architecture["modality"] != "text+image->decisions" ||
		!slices.Equal(anyStrings(architecture["input_modalities"]), []string{"text", "image"}) ||
		!slices.Equal(anyStrings(architecture["output_modalities"]), []string{"decisions"}) {
		t.Fatalf("fake-decide architecture = %v", architecture)
	}
	if !slices.Equal(anyStrings(decide["endpoints"]), []string{"/api/alpha/decisions", "/api/v1/systemone"}) {
		t.Fatalf("fake-decide endpoints = %v", decide["endpoints"])
	}

	audio := entries["fake-audio-chat"]
	architecture = audio["architecture"].(map[string]any)
	if architecture["modality"] != "text+audio->text+audio" ||
		!slices.Equal(anyStrings(audio["endpoints"]), []string{"/api/v1/chat/completions"}) {
		t.Fatalf("fake-audio-chat entry = %v", audio)
	}

	text := entries["fake-gpt-4o"]
	if !slices.Equal(anyStrings(text["endpoints"]), []string{"/api/v1/chat/completions", "/api/v1/responses", "/api/v1/messages"}) {
		t.Fatalf("fake-gpt-4o endpoints = %v", text["endpoints"])
	}
}

func TestOpenRouterModelLookupAndModelsDevAgree(t *testing.T) {
	server := newServer(t, nil)
	res, body := server.get(t, "/api/v1/model/fake-decide", nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d: %s", res.StatusCode, body)
	}
	openRouter := decodeMap(t, body)["data"].(map[string]any)
	architecture := openRouter["architecture"].(map[string]any)

	res, body = server.get(t, "/api.json", nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("api.json status = %d: %s", res.StatusCode, body)
	}
	provider := decodeMap(t, body)["fakeagents"].(map[string]any)
	modelsDev := provider["models"].(map[string]any)["fake-decide"].(map[string]any)
	modalities := modelsDev["modalities"].(map[string]any)
	if !slices.Equal(anyStrings(modalities["input"]), anyStrings(architecture["input_modalities"])) ||
		!slices.Equal(anyStrings(modalities["output"]), anyStrings(architecture["output_modalities"])) {
		t.Fatalf("models.dev modalities %v disagree with OpenRouter %v", modalities, architecture)
	}

	res, body = server.get(t, "/api/v1/model/fake-missing", nil)
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("missing model status = %d: %s", res.StatusCode, body)
	}
}

func TestDedicatedModalityCatalogs(t *testing.T) {
	server := newServer(t, nil)
	for _, tc := range []struct {
		path string
		ids  []string
	}{
		{"/api/v1/images/models", []string{"fake-image"}},
		{"/api/v1/videos/models", []string{"fake-video"}},
		{"/api/v1/audio/speech/models", []string{"fake-tts", "fish-audio/s3-pro:free"}},
		{"/api/v1/audio/transcriptions/models", []string{"fake-stt"}},
		{"/api/v1/embeddings/models", []string{"fake-embed", "fake-embed-concept"}},
		{"/api/v1/rerank/models", []string{"fake-rerank"}},
	} {
		t.Run(tc.path, func(t *testing.T) {
			res, body := server.get(t, tc.path, nil)
			if res.StatusCode != http.StatusOK {
				t.Fatalf("status = %d: %s", res.StatusCode, body)
			}
			data := decodeMap(t, body)["data"].([]any)
			if got := catalogIDs(data); !slices.Equal(got, tc.ids) {
				t.Fatalf("catalog entries = %v", data)
			}
		})
	}
}

func TestDedicatedCatalogFieldSets(t *testing.T) {
	server := newServer(t, nil)
	entry := getOnlyCatalogEntry(t, server, "/api/v1/images/models")
	architecture := entry["architecture"].(map[string]any)
	if !slices.Equal(anyStrings(architecture["output_modalities"]), []string{"image"}) || entry["supports_streaming"] != true {
		t.Fatalf("image entry = %v", entry)
	}
	parameters := entry["supported_parameters"].(map[string]any)
	if parameters["n"].(map[string]any)["max"] != float64(10) || parameters["input_references"].(map[string]any)["max"] != float64(16) || parameters["seed"].(map[string]any)["type"] != "boolean" {
		t.Fatalf("image parameters = %v", parameters)
	}
	if !slices.Equal(anyStrings(entry["endpoints"]), []string{"/api/v1/images"}) {
		t.Fatalf("image endpoints = %v", entry["endpoints"])
	}

	entry = getOnlyCatalogEntry(t, server, "/api/v1/videos/models")
	if !slices.Contains(anyStrings(entry["supported_resolutions"]), "4K") ||
		!slices.Contains(anyStrings(entry["supported_tasks"]), "extend") ||
		!slices.Contains(anyStrings(entry["supported_frame_images"]), "first_frame") ||
		len(entry["supported_durations"].([]any)) != 61 {
		t.Fatalf("video entry = %v", entry)
	}

	res, speechCatalog := server.get(t, "/api/v1/audio/speech/models", nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("speech catalog status = %d: %s", res.StatusCode, speechCatalog)
	}
	entry = map[string]any{}
	for _, item := range decodeMap(t, speechCatalog)["data"].([]any) {
		candidate := item.(map[string]any)
		if candidate["id"] == "fake-tts" {
			entry = candidate
			break
		}
	}
	if len(entry) == 0 {
		t.Fatalf("fake-tts missing from speech catalog: %s", speechCatalog)
	}
	parameters = entry["supported_parameters"].(map[string]any)
	if !slices.Contains(anyStrings(parameters["voice"].(map[string]any)["values"]), "en_paul_neutral") ||
		!slices.Contains(anyStrings(parameters["output_delivery"].(map[string]any)["values"]), "stream") {
		t.Fatalf("speech parameters = %v", parameters)
	}
	if entry["input_modalities"].([]any)[0].(map[string]any)["type"] != "text" ||
		entry["output_modalities"].([]any)[0].(map[string]any)["type"] != "speech" {
		t.Fatalf("speech modalities = %v", entry)
	}

	entry = getOnlyCatalogEntry(t, server, "/api/v1/audio/transcriptions/models")
	parameters = entry["supported_parameters"].(map[string]any)
	if !slices.Contains(anyStrings(parameters["response_format"].(map[string]any)["values"]), "verbose_json") ||
		parameters["language"].(map[string]any)["type"] != "string" {
		t.Fatalf("transcription parameters = %v", parameters)
	}
	if entry["input_modalities"].([]any)[0].(map[string]any)["type"] != "audio" ||
		entry["output_modalities"].([]any)[0].(map[string]any)["type"] != "transcription" {
		t.Fatalf("transcription modalities = %v", entry)
	}

	res, embeddingCatalog := server.get(t, "/api/v1/embeddings/models", nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("embeddings catalog status = %d: %s", res.StatusCode, embeddingCatalog)
	}
	embeddingEntries := decodeMap(t, embeddingCatalog)["data"].([]any)
	if len(embeddingEntries) != 2 {
		t.Fatalf("embedding entries = %v", embeddingEntries)
	}
	for _, item := range embeddingEntries {
		entry := item.(map[string]any)
		parameters := entry["supported_parameters"].(map[string]any)
		if entry["dimensions"] != float64(8) || parameters["dimensions"].(map[string]any)["max"] != float64(8) ||
			!slices.Contains(anyStrings(parameters["encoding_format"].(map[string]any)["values"]), "base64") {
			t.Fatalf("embedding entry = %v", entry)
		}
	}

	entry = getOnlyCatalogEntry(t, server, "/api/v1/rerank/models")
	if entry["context_length"] != float64(8192) || entry["max_documents"] != float64(1024) {
		t.Fatalf("rerank entry = %v", entry)
	}
}

func getOnlyCatalogEntry(t *testing.T, server *testServer, path string) map[string]any {
	t.Helper()
	res, body := server.get(t, path, nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("%s status = %d: %s", path, res.StatusCode, body)
	}
	data := decodeMap(t, body)["data"].([]any)
	if len(data) != 1 {
		t.Fatalf("%s entries = %v", path, data)
	}
	return data[0].(map[string]any)
}

func catalogIDs(data []any) []string {
	ids := make([]string, 0, len(data))
	for _, item := range data {
		ids = append(ids, item.(map[string]any)["id"].(string))
	}
	return ids
}

func anyStrings(value any) []string {
	items, ok := value.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		out = append(out, item.(string))
	}
	return out
}
