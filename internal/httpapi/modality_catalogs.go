package httpapi

import (
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/jahrulnr/fakeagents/internal/config"
	"github.com/jahrulnr/fakeagents/internal/httpx"
	"github.com/jahrulnr/fakeagents/internal/scenario"
)

func (s *Server) openRouterImageModels(w http.ResponseWriter, r *http.Request) {
	models := modalityCatalogModels(s, scenario.EndpointImages)
	data := make([]map[string]any, 0, len(models))
	for _, model := range models {
		entry := modalityCatalogBase(model)
		entry["architecture"] = modalityArchitecture(model)
		entry["supported_parameters"] = map[string]any{
			"resolution": map[string]any{"type": "enum", "values": []string{"512", "768", "1K", "1.5K", "2K", "2.5K", "3.5K", "4K", "8K"}},
			"aspect_ratio": map[string]any{"type": "enum", "values": []string{
				"1:1", "1:2", "1:3", "1:4", "1:8", "2:1", "2:3", "3:1", "2.35:1", "3:2", "3:4", "4:1", "4:3", "4:5", "5:2", "5:4", "5:7", "7:5", "8:1", "9:16", "16:9", "9:19.5", "19.5:9", "9:20", "20:9", "9:21", "21:9", "auto",
			}},
			"n":                map[string]any{"type": "range", "min": 1, "max": 10},
			"input_references": map[string]any{"type": "range", "min": 0, "max": 16},
			"seed":             map[string]any{"type": "boolean"},
		}
		entry["supports_streaming"] = true
		data = append(data, entry)
	}
	writeModalityCatalog(w, data)
}

func (s *Server) openRouterVideoModels(w http.ResponseWriter, r *http.Request) {
	models := modalityCatalogModels(s, scenario.EndpointVideos)
	data := make([]map[string]any, 0, len(models))
	durations := videoDurations()
	for _, model := range models {
		entry := modalityCatalogBase(model)
		entry["architecture"] = modalityArchitecture(model)
		entry["supported_durations"] = durations
		entry["supported_resolutions"] = []string{"480p", "720p", "1080p", "4K"}
		entry["supported_aspect_ratios"] = []string{"16:9", "9:16", "1:1", "4:3", "3:4", "3:2", "2:3", "21:9"}
		entry["supported_sizes"] = nil
		entry["supported_frame_images"] = []string{"first_frame", "last_frame"}
		entry["supported_tasks"] = []string{"generate", "edit", "extend"}
		entry["generate_audio"] = false
		entry["seed"] = true
		entry["pricing_skus"] = nil
		data = append(data, entry)
	}
	writeModalityCatalog(w, data)
}

func (s *Server) openRouterSpeechModels(w http.ResponseWriter, r *http.Request) {
	models := modalityCatalogModels(s, scenario.EndpointSpeech)
	data := make([]map[string]any, 0, len(models))
	for _, model := range models {
		parameters := map[string]any{
			"response_format": map[string]any{"type": "enum", "values": []string{"mp3", "pcm", "wav"}},
			"voice":           map[string]any{"type": "enum", "values": []string{"alloy", "en_paul_neutral"}},
			"speed":           map[string]any{"type": "range", "min": 0.25, "max": 4},
			"output_delivery": map[string]any{"type": "enum", "values": []string{"stream"}},
		}
		entry := modalityCatalogBase(model)
		entry["input_modalities"] = typedModalities(model.InputModalities, nil, "")
		entry["output_modalities"] = typedModalities(model.OutputModalities, parameters, "speech")
		entry["supported_parameters"] = parameters
		data = append(data, entry)
	}
	writeModalityCatalog(w, data)
}

func (s *Server) openRouterTranscriptionModels(w http.ResponseWriter, r *http.Request) {
	models := modalityCatalogModels(s, scenario.EndpointTranscription)
	data := make([]map[string]any, 0, len(models))
	for _, model := range models {
		parameters := map[string]any{
			"response_format":         map[string]any{"type": "enum", "values": []string{"json", "verbose_json"}},
			"timestamp_granularities": map[string]any{"type": "enum", "values": []string{"word", "segment"}},
			"language":                map[string]any{"type": "string"},
			"prompt":                  map[string]any{"type": "string"},
		}
		entry := modalityCatalogBase(model)
		entry["input_modalities"] = typedModalities(model.InputModalities, nil, "")
		entry["output_modalities"] = typedModalities(model.OutputModalities, parameters, "transcription")
		entry["supported_parameters"] = parameters
		data = append(data, entry)
	}
	writeModalityCatalog(w, data)
}

func (s *Server) openRouterEmbeddingModels(w http.ResponseWriter, r *http.Request) {
	models := modalityCatalogModels(s, scenario.EndpointEmbeddings)
	data := make([]map[string]any, 0, len(models))
	for _, model := range models {
		maxDimensions := model.Dimensions
		if maxDimensions <= 0 {
			maxDimensions = 3072
		}
		entry := modalityCatalogBase(model)
		entry["dimensions"] = model.Dimensions
		entry["pricing"] = catalogPricing(model)
		entry["architecture"] = modalityArchitecture(model)
		entry["supported_parameters"] = map[string]any{
			"dimensions":      map[string]any{"type": "range", "min": 1, "max": maxDimensions},
			"encoding_format": map[string]any{"type": "enum", "values": []string{"float", "base64"}},
		}
		data = append(data, entry)
	}
	writeModalityCatalog(w, data)
}

func (s *Server) openRouterRerankModels(w http.ResponseWriter, r *http.Request) {
	models := modalityCatalogModels(s, scenario.EndpointRerank)
	data := make([]map[string]any, 0, len(models))
	for _, model := range models {
		entry := modalityCatalogBase(model)
		entry["context_length"] = model.ContextWindow
		entry["max_documents"] = 1024
		entry["pricing"] = catalogPricing(model)
		entry["architecture"] = modalityArchitecture(model)
		entry["supported_parameters"] = map[string]any{
			"top_n":     map[string]any{"type": "range", "min": 1, "max": 1024},
			"documents": map[string]any{"type": "range", "min": 1, "max": 1024},
		}
		data = append(data, entry)
	}
	writeModalityCatalog(w, data)
}

func modalityCatalogModels(s *Server, endpoint string) []config.Model {
	models := s.engine.ModelsFor(endpoint, "")
	slices.SortFunc(models, func(a, b config.Model) int { return strings.Compare(a.ID, b.ID) })
	return models
}

func modalityCatalogBase(model config.Model) map[string]any {
	name := model.DisplayName
	if name == "" {
		name = model.ID
	}
	return map[string]any{
		"id": model.ID, "canonical_slug": model.ID, "name": name,
		"description": "Simulated model served by FakeAgents.", "created": model.Created,
		"endpoints": openRouterEndpointPaths(model),
	}
}

func modalityArchitecture(model config.Model) map[string]any {
	return map[string]any{
		"input_modalities":  append([]string(nil), model.InputModalities...),
		"output_modalities": append([]string(nil), model.OutputModalities...),
	}
}

func typedModalities(modalities []string, parameters map[string]any, parameterModality string) []map[string]any {
	out := make([]map[string]any, 0, len(modalities))
	for _, modality := range modalities {
		entry := map[string]any{"type": modality}
		if parameters != nil && modality == parameterModality {
			entry["supported_parameters"] = parameters
		}
		out = append(out, entry)
	}
	return out
}

func videoDurations() []int {
	durations := make([]int, 0, 61)
	durations = append(durations, -1)
	for duration := 1; duration <= 60; duration++ {
		durations = append(durations, duration)
	}
	return durations
}

func catalogPricing(model config.Model) map[string]string {
	pricing := map[string]string{"prompt": "0", "completion": "0"}
	maps.Copy(pricing, model.Pricing)
	return pricing
}

func writeModalityCatalog(w http.ResponseWriter, data []map[string]any) {
	_ = httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": data})
}
