package dialect

import (
	"net/url"
	"strconv"

	"github.com/jahrulnr/fakeagents/internal/config"
	"github.com/jahrulnr/fakeagents/internal/scenario"
)

// kinds returns the modality that decides where a model is listed. Models that
// answer chat are "text" even when they also output images or audio.
func kind(model config.Model) string {
	if model.GeneratesMusic() {
		return "music"
	}
	for _, modality := range []string{"text", "image", "video", "speech", "transcription", "embeddings", "rerank", "decisions", "extraction", "audio"} {
		if model.OutputsModality(modality) {
			return modality
		}
	}
	return "text"
}

func displayName(model config.Model) string {
	if model.DisplayName != "" {
		return model.DisplayName
	}
	return model.ID
}

func modalities(model config.Model) map[string]any {
	return map[string]any{
		"input_modalities":  append([]string{}, model.InputModalities...),
		"output_modalities": append([]string{}, model.OutputModalities...),
	}
}

// base is the OpenAI list entry every OpenAI-shaped catalog starts from.
func base(model config.Model) map[string]any {
	return map[string]any{"id": model.ID, "object": "model", "created": model.Created, "owned_by": model.OwnedBy}
}

func price(model config.Model, unit string) float64 {
	value, _ := strconv.ParseFloat(model.Pricing[unit], 64)
	return value
}

func priceText(model config.Model, unit string) string {
	if value := model.Pricing[unit]; value != "" {
		return value
	}
	return "0"
}

func list(data []map[string]any) map[string]any {
	return map[string]any{"object": "list", "data": data}
}

// listOf builds an OpenAI-shaped list from the models entry keeps.
func listOf(entry func(config.Model) map[string]any) func(url.Values, []config.Model) (any, *Problem) {
	return func(_ url.Values, models []config.Model) (any, *Problem) {
		return list(collect(models, entry)), nil
	}
}

func collect(models []config.Model, entry func(config.Model) map[string]any) []map[string]any {
	data := make([]map[string]any, 0, len(models))
	for _, model := range models {
		if item := entry(model); item != nil {
			data = append(data, item)
		}
	}
	return data
}

func modelsRoute(path string, render func(url.Values, []config.Model) (any, *Problem)) Route {
	return Route{Kind: KindModels, Method: "GET", Path: path, Endpoint: scenario.EndpointModels, Models: render}
}

func chatRoute(path string) Route {
	return Route{Kind: KindChat, Method: "POST", Path: path, Endpoint: scenario.EndpointChat}
}
