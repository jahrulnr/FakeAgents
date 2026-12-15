package openai

import (
	"encoding/base64"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/jahrulnr/fakeagents/internal/httpx"
	"github.com/jahrulnr/fakeagents/internal/scenario"
)

type openRouterTranscriptionRequest struct {
	Model          string
	Language       string
	Prompt         string
	ResponseFormat string
	Granularities  []string
	Diarize        bool
}

var openRouterTranscriptionFormats = map[string]bool{
	"wav": true, "mp3": true, "flac": true, "m4a": true, "ogg": true,
	"webm": true, "aac": true, "pcm": true,
}

var openRouterTranscriptionJSONKeys = map[string]bool{
	"model": true, "input_audio": true, "language": true, "response_format": true,
	"timestamp_granularities": true, "diarize": true, "keyterms": true, "prompt": true,
	"temperature": true, "provider": true, "user": true, "session_id": true, "trace": true,
}

// OpenRouterTranscription handles POST /api/v1/audio/transcriptions.
func (h *Handler) OpenRouterTranscription(w http.ResponseWriter, r *http.Request) {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	var req openRouterTranscriptionRequest
	var raw map[string]any
	if err == nil && mediaType == "multipart/form-data" {
		req, raw, err = h.parseOpenRouterMultipartTranscription(w, r)
	} else {
		req, raw, err = h.parseOpenRouterJSONTranscription(w, r)
	}
	if err != nil {
		return
	}
	plan := h.openRouterPlan(w, r, scenario.EndpointTranscription, req.Model, req.Prompt, raw)
	if plan == nil {
		return
	}
	if h.clock.Sleep(r.Context(), plan.Latency.Total) != nil {
		return
	}
	text := h.cfg.Media.Transcription
	if text == "" {
		text = "This is a simulated transcription."
	}
	if plan.Meta.Scenario != "" && plan.Meta.Scenario != "default" {
		text = plan.Text
	}
	inputTokens := plan.Usage.InputTokens + plan.Usage.CachedTokens + plan.Usage.CacheWriteTokens
	outputTokens := plan.Usage.OutputTokens
	usage := map[string]any{
		"input_tokens": inputTokens, "output_tokens": outputTokens,
		"total_tokens": inputTokens + outputTokens, "seconds": 0.5, "cost": 0,
	}
	response := map[string]any{"text": text, "usage": usage}
	if req.ResponseFormat == "verbose_json" {
		language := req.Language
		if language == "" {
			language = "en"
		}
		duration := 1.0
		response["task"] = "transcribe"
		response["language"] = language
		response["duration"] = duration
		response["segments"] = []any{map[string]any{"id": 0, "start": 0.0, "end": duration, "text": text}}
		if containsString(req.Granularities, "word") || req.Diarize {
			words := strings.Fields(text)
			items := make([]any, 0, len(words))
			for i, word := range words {
				start := duration * float64(i) / float64(len(words))
				end := duration * float64(i+1) / float64(len(words))
				entry := map[string]any{"word": word, "start": start, "end": end}
				if req.Diarize {
					entry["speaker"] = "speaker_0"
				}
				items = append(items, entry)
			}
			response["words"] = items
		}
	}
	_ = httpx.WriteJSON(w, http.StatusOK, response)
}

func (h *Handler) parseOpenRouterJSONTranscription(w http.ResponseWriter, r *http.Request) (openRouterTranscriptionRequest, map[string]any, error) {
	var req openRouterTranscriptionRequest
	body, apiErr := httpx.ReadBody(w, r, h.cfg.Server.MaxBodyBytes)
	if apiErr != nil {
		h.fail(w, r, h.options(r), apiErr)
		return req, nil, apiErr
	}
	var raw map[string]any
	if apiErr := httpx.DecodeBytes(body, &raw); apiErr != nil {
		h.fail(w, r, h.options(r), apiErr)
		return req, nil, apiErr
	}
	fail := func(field, message string) (openRouterTranscriptionRequest, map[string]any, error) {
		h.mediaError(w, r, field, message)
		return req, nil, errOpenRouterTranscriptionInvalid
	}
	for key := range raw {
		if !openRouterTranscriptionJSONKeys[key] {
			return fail(key, "unknown request field \""+key+"\".")
		}
	}
	var valid bool
	if req.Model, valid = openRouterString(raw, "model", ""); !valid || strings.TrimSpace(req.Model) == "" {
		return fail("model", "model must be a non-empty string.")
	}
	inputAudio, ok := raw["input_audio"].(map[string]any)
	if !ok {
		return fail("input_audio", "input_audio is required.")
	}
	dataValue, hasData := inputAudio["data"]
	urlValue, hasURL := inputAudio["url"]
	if hasData == hasURL {
		return fail("input_audio", "input_audio must contain exactly one of data or url.")
	}
	format, valid := openRouterString(inputAudio, "format", "")
	if !valid {
		return fail("input_audio.format", "input_audio.format must be a string.")
	}
	if hasData {
		encoded, ok := dataValue.(string)
		if !ok || encoded == "" || strings.HasPrefix(encoded, "data:") {
			return fail("input_audio.data", "input_audio.data must be raw base64 without a data URI prefix.")
		}
		decoded, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return fail("input_audio.data", "input_audio.data must be valid base64.")
		}
		if len(decoded) > 25*1024*1024 {
			return fail("input_audio.data", "inline audio must be at most 25 MiB.")
		}
		if format == "" {
			return fail("input_audio.format", "input_audio.format is required with inline data.")
		}
	} else {
		audioURL, ok := urlValue.(string)
		if !ok || !validHTTPURL(audioURL) {
			return fail("input_audio.url", "input_audio.url must be an http(s) URL.")
		}
		if format == "" {
			parsed, _ := url.Parse(audioURL)
			format = strings.TrimPrefix(strings.ToLower(path.Ext(parsed.Path)), ".")
		}
		if format == "" {
			return fail("input_audio.format", "input_audio.format is required when the URL has no audio extension.")
		}
	}
	format = strings.TrimPrefix(strings.ToLower(format), ".")
	if !openRouterTranscriptionFormats[format] {
		return fail("input_audio.format", "input_audio.format is unsupported.")
	}
	if problem := parseOpenRouterTranscriptionOptions(raw, &req); problem.field != "" {
		return fail(problem.field, problem.message)
	}
	return req, raw, nil
}

type transcriptionProblem struct {
	field   string
	message string
}

var errOpenRouterTranscriptionInvalid = errors.New("invalid OpenRouter transcription request")

func parseOpenRouterTranscriptionOptions(raw map[string]any, req *openRouterTranscriptionRequest) transcriptionProblem {
	var valid bool
	if req.Language, valid = openRouterString(raw, "language", ""); !valid {
		return transcriptionProblem{"language", "language must be a string."}
	}
	if req.Prompt, valid = openRouterString(raw, "prompt", ""); !valid {
		return transcriptionProblem{"prompt", "prompt must be a string."}
	}
	if req.ResponseFormat, valid = openRouterString(raw, "response_format", "json"); !valid || req.ResponseFormat != "json" && req.ResponseFormat != "verbose_json" {
		return transcriptionProblem{"response_format", "response_format must be json or verbose_json."}
	}
	if req.Diarize, valid = openRouterBool(raw, "diarize", false); !valid {
		return transcriptionProblem{"diarize", "diarize must be a boolean."}
	}
	if req.Diarize && req.ResponseFormat == "json" {
		return transcriptionProblem{"diarize", "diarize requires response_format \"verbose_json\"."}
	}
	granularities, problem := openRouterTranscriptionGranularities(raw["timestamp_granularities"])
	if problem != "" {
		return transcriptionProblem{"timestamp_granularities", problem}
	}
	req.Granularities = granularities
	if value, exists := raw["keyterms"]; exists {
		items, ok := value.([]any)
		if !ok || len(items) > 1000 {
			return transcriptionProblem{"keyterms", "keyterms must be an array of at most 1000 terms."}
		}
		for _, item := range items {
			if _, ok := item.(string); !ok {
				return transcriptionProblem{"keyterms", "keyterms entries must be strings."}
			}
		}
	}
	if value, exists := raw["temperature"]; exists {
		temperature, ok := value.(float64)
		if !ok || temperature < 0 || temperature > 1 {
			return transcriptionProblem{"temperature", "temperature must be between 0 and 1."}
		}
	}
	return transcriptionProblem{}
}

func openRouterTranscriptionGranularities(value any) ([]string, string) {
	if value == nil {
		return nil, ""
	}
	items, ok := value.([]any)
	if !ok {
		return nil, "timestamp_granularities must be an array."
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		granularity, ok := item.(string)
		if !ok || granularity != "segment" && granularity != "word" {
			return nil, "timestamp_granularities entries must be segment or word."
		}
		out = append(out, granularity)
	}
	return out, ""
}

func (h *Handler) parseOpenRouterMultipartTranscription(w http.ResponseWriter, r *http.Request) (openRouterTranscriptionRequest, map[string]any, error) {
	var req openRouterTranscriptionRequest
	if h.cfg.Server.MaxBodyBytes > 0 {
		r.Body = http.MaxBytesReader(w, r.Body, h.cfg.Server.MaxBodyBytes)
	}
	if err := r.ParseMultipartForm(4 << 20); err != nil {
		h.multipartError(w, r, "file", err)
		return req, nil, err
	}
	defer r.MultipartForm.RemoveAll()
	fail := func(field, message string) (openRouterTranscriptionRequest, map[string]any, error) {
		h.mediaError(w, r, field, message)
		return req, nil, errOpenRouterTranscriptionInvalid
	}
	if r.FormValue("input_audio") != "" {
		return fail("input_audio", "multipart input must use file or source_url, not input_audio.")
	}
	files := r.MultipartForm.File["file"]
	sourceURL := strings.TrimSpace(r.FormValue("source_url"))
	if len(files) > 0 && sourceURL != "" {
		return fail("file", "file and source_url are mutually exclusive.")
	}
	if len(files) == 0 && sourceURL == "" {
		return fail("file", "file or source_url is required.")
	}
	if len(files) > 1 {
		return fail("file", "provide exactly one audio file.")
	}
	if len(files) == 1 {
		header := files[0]
		file, err := header.Open()
		if err != nil {
			return fail("file", "The audio file is unreadable.")
		}
		data, err := io.ReadAll(file)
		_ = file.Close()
		if err != nil || len(data) == 0 {
			return fail("file", "The audio file is empty or unreadable.")
		}
		if len(data) > 25*1024*1024 {
			return fail("file", "audio file must be at most 25 MiB.")
		}
		allowed := map[string]bool{".wav": true, ".mp3": true, ".mp4": true, ".mpeg": true, ".mpga": true, ".m4a": true, ".ogg": true, ".flac": true, ".webm": true}
		if !allowed[strings.ToLower(filepath.Ext(header.Filename))] {
			return fail("file", "Unsupported audio file extension.")
		}
		if !recognizeAudio(data) {
			return fail("file", "Invalid or unsupported audio data.")
		}
	} else {
		if !validHTTPURL(sourceURL) {
			return fail("source_url", "source_url must be an http(s) URL.")
		}
		parsed, _ := url.Parse(sourceURL)
		format := strings.TrimPrefix(strings.ToLower(path.Ext(parsed.Path)), ".")
		if !openRouterTranscriptionFormats[format] {
			return fail("source_url", "source_url must end in a supported audio extension.")
		}
	}

	raw := map[string]any{}
	for key := range r.MultipartForm.Value {
		raw[key] = r.FormValue(key)
	}
	raw["timestamp_granularities"] = multipartRepeatedValues(r, "timestamp_granularities")
	raw["keyterms"] = multipartRepeatedValues(r, "keyterms")
	var valid bool
	if req.Model, valid = openRouterString(raw, "model", ""); !valid || strings.TrimSpace(req.Model) == "" {
		return fail("model", "model must be a non-empty string.")
	}
	if req.Language, valid = openRouterString(raw, "language", ""); !valid {
		return fail("language", "language must be a string.")
	}
	if req.Prompt, valid = openRouterString(raw, "prompt", ""); !valid {
		return fail("prompt", "prompt must be a string.")
	}
	if req.ResponseFormat, valid = openRouterString(raw, "response_format", "json"); !valid || req.ResponseFormat != "json" && req.ResponseFormat != "verbose_json" {
		return fail("response_format", "response_format must be json or verbose_json.")
	}
	if value := r.FormValue("diarize"); value != "" {
		parsed, err := strconv.ParseBool(value)
		if err != nil {
			return fail("diarize", "diarize must be a boolean.")
		}
		req.Diarize = parsed
	}
	if req.Diarize && req.ResponseFormat == "json" {
		return fail("diarize", "diarize requires response_format \"verbose_json\".")
	}
	granularityValues := multipartRepeatedValues(r, "timestamp_granularities")
	for _, granularity := range granularityValues {
		if granularity != "segment" && granularity != "word" {
			return fail("timestamp_granularities", "timestamp_granularities entries must be segment or word.")
		}
	}
	req.Granularities = granularityValues
	if terms := multipartRepeatedValues(r, "keyterms"); len(terms) > 1000 {
		return fail("keyterms", "keyterms accepts at most 1000 terms.")
	}
	return req, raw, nil
}

func multipartRepeatedValues(r *http.Request, key string) []string {
	if r.MultipartForm == nil {
		return nil
	}
	values := append([]string(nil), r.MultipartForm.Value[key]...)
	values = append(values, r.MultipartForm.Value[key+"[]"]...)
	return values
}

func validHTTPURL(value string) bool {
	parsed, err := url.Parse(value)
	return err == nil && (parsed.Scheme == "http" || parsed.Scheme == "https") && parsed.Host != ""
}
