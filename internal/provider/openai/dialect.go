package openai

import (
	"encoding/base64"
	"encoding/binary"
	"errors"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jahrulnr/fakeagents/internal/apierr"
	"github.com/jahrulnr/fakeagents/internal/dialect"
	"github.com/jahrulnr/fakeagents/internal/httpx"
	"github.com/jahrulnr/fakeagents/internal/job"
	"github.com/jahrulnr/fakeagents/internal/provider/shared"
	"github.com/jahrulnr/fakeagents/internal/scenario"
)

const metaDialect, metaBody, metaInvalid = "dialect", "body", "invalid"

// DialectRoute drives one provider dialect route.
func (h *Handler) DialectRoute(provider *dialect.Dialect, route *dialect.Route) http.HandlerFunc {
	switch route.Kind {
	case dialect.KindModels:
		return func(w http.ResponseWriter, r *http.Request) { h.dialectModels(w, r, provider, route) }
	case dialect.KindModel:
		return func(w http.ResponseWriter, r *http.Request) {
			body := route.Model(r, h.engine.AllModels())
			if body == nil {
				h.fail(w, r, h.options(r), apierr.MustPreset(apierr.ProviderOpenAI, "model_not_found"))
				return
			}
			_ = httpx.WriteJSON(w, http.StatusOK, body)
		}
	case dialect.KindSpeech:
		return func(w http.ResponseWriter, r *http.Request) { h.dialectSpeech(w, r, provider, route) }
	case dialect.KindChat:
		return h.ChatCompletions
	case dialect.KindImage:
		return func(w http.ResponseWriter, r *http.Request) { h.dialectImage(w, r, provider, route) }
	case dialect.KindVideoSubmit:
		return func(w http.ResponseWriter, r *http.Request) { h.dialectVideoSubmit(w, r, provider, route) }
	default:
		return func(w http.ResponseWriter, r *http.Request) { h.dialectVideo(w, r, provider, route) }
	}
}

func (h *Handler) dialectModels(w http.ResponseWriter, r *http.Request, provider *dialect.Dialect, route *dialect.Route) {
	body, problem := route.Models(r.URL.Query(), h.engine.AllModels())
	if problem != nil {
		h.fail(w, r, h.options(r), provider.Reject(problem))
		return
	}
	_ = httpx.WriteJSON(w, http.StatusOK, body)
}

// dialectBody reads and validates a request. The problem is returned rather
// than written, because some providers accept the request and fail the job.
func (h *Handler) dialectBody(w http.ResponseWriter, r *http.Request, route *dialect.Route) (map[string]any, *dialect.Problem, *apierr.Error) {
	mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	multipart := mediaType == "multipart/form-data"
	if multipart && route.Form == dialect.FormRejected {
		return nil, nil, apierr.New(http.StatusUnsupportedMediaType, "invalid_request_error", "invalid_content_type", "This endpoint accepts application/json requests only.")
	}
	if !multipart && route.Form == dialect.FormRequired {
		return nil, nil, apierr.New(http.StatusUnsupportedMediaType, "invalid_request_error", "invalid_content_type", "This endpoint accepts multipart/form-data requests only.")
	}
	body := map[string]any{}
	if multipart {
		if h.cfg.Server.MaxBodyBytes > 0 {
			r.Body = http.MaxBytesReader(w, r.Body, h.cfg.Server.MaxBodyBytes)
		}
		if err := r.ParseMultipartForm(4 << 20); err != nil {
			if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
				return nil, nil, apierr.MustPreset(apierr.ProviderOpenAI, "request_too_large")
			}
			return nil, nil, apierr.New(http.StatusBadRequest, "invalid_request_error", "invalid_body", "Invalid multipart request.")
		}
		defer r.MultipartForm.RemoveAll()
		for name, values := range r.MultipartForm.Value {
			body[name] = route.Schema.FormValue(name, values[0])
		}
		for name, files := range r.MultipartForm.File {
			body[name] = files[0].Filename
		}
	} else {
		raw, apiErr := httpx.ReadBody(w, r, h.cfg.Server.MaxBodyBytes)
		if apiErr != nil {
			return nil, nil, apiErr
		}
		if apiErr := httpx.DecodeBytes(raw, &body); apiErr != nil {
			return nil, nil, apiErr
		}
	}
	ignored, problem := route.Schema.Validate(body, h.cfg.Providers.Dialects.UnknownFields)
	if len(ignored) > 0 && h.cfg.Debug.HeadersEnabled() {
		w.Header().Set("X-FakeAgents-Ignored-Fields", url.QueryEscape(strings.Join(ignored, ",")))
	}
	if problem == nil && route.Check != nil {
		problem = route.Check(body)
	}
	return body, problem, nil
}

func (h *Handler) dialectImage(w http.ResponseWriter, r *http.Request, provider *dialect.Dialect, route *dialect.Route) {
	body, problem, apiErr := h.dialectBody(w, r, route)
	var order dialect.ImageOrder
	if apiErr == nil && problem == nil {
		order, problem = route.Image(body)
	}
	if problem != nil {
		apiErr = provider.Reject(problem)
	}
	if apiErr != nil {
		h.fail(w, r, h.options(r), apiErr)
		return
	}
	order.Body = body
	order.Prompt = dialectPrompt(route, body)
	if model, _ := body["model"].(string); model != "" {
		order.Model = model
	}
	if order.Model == "" {
		order.Model = "fake-image"
	}
	plan := h.openRouterPlan(w, r, route.Endpoint, order.Model, order.Prompt, body)
	if plan == nil || h.clock.Sleep(r.Context(), plan.Latency.Total) != nil {
		return
	}
	order.Model = plan.Model

	content, err := h.dialectImageBytes(order)
	if err != nil {
		h.fixtureError(w, r, "Unable to read image fixture.")
		return
	}
	mediaType := "image/" + order.Format
	if order.Delivery == dialect.DeliverBinary {
		h.dialectReply(w, r, dialect.Reply{Status: http.StatusOK, Raw: content, ContentType: mediaType})
		return
	}
	result := dialect.ImageResult{ID: h.ids.Raw(16), Created: plan.CreatedAt, Bytes: content}
	if order.Delivery == dialect.DeliverBase64 {
		result.Base64 = base64.StdEncoding.EncodeToString(content)
	} else {
		id := "img-" + result.ID
		if route.NewID != nil {
			id = route.NewID(result.ID)
		}
		result.FileID = id
		_, _, _, expiresIn := openRouterJobLifecycle(plan)
		if expiresIn == 0 {
			expiresIn = route.AssetTTL
		}
		h.jobs.Create(id, job.Spec{
			Kind: job.KindImage, Model: plan.Model, States: []string{job.StatusCompleted}, Content: content, ContentType: mediaType,
			ExpiresIn: expiresIn, Meta: map[string]any{metaDialect: provider.Name},
		})
		h.jobs.Get(id) // starts the URL's lifetime
		for i := range order.Count {
			result.URLs = append(result.URLs, h.dialectAssetURL(r, provider, id, order.Format)+"?index="+strconv.Itoa(i))
		}
	}
	h.dialectReply(w, r, route.ImageReply(order, result))
}

func dialectPrompt(route *dialect.Route, body map[string]any) string {
	if route.Prompt != nil {
		return route.Prompt(body)
	}
	prompt, _ := body["prompt"].(string)
	return prompt
}

func (h *Handler) dialectImageBytes(order dialect.ImageOrder) ([]byte, error) {
	if order.Format == "webp" {
		return solidWebP(order.Prompt, order.Width, order.Height), nil
	}
	return h.encodeGeneratedImage(order.Prompt, order.Width, order.Height, "opaque", order.Format, -1)
}

func (h *Handler) dialectSpeech(w http.ResponseWriter, r *http.Request, provider *dialect.Dialect, route *dialect.Route) {
	body, problem, apiErr := h.dialectBody(w, r, route)
	if problem != nil {
		apiErr = provider.Reject(problem)
	}
	if apiErr != nil {
		h.fail(w, r, h.options(r), apiErr)
		return
	}
	model, _ := body["model"].(string)
	if model == "" {
		model = "fake-tts"
	}
	format, _ := body["response_format"].(string)
	if format == "" {
		format = "mp3"
	}
	plan := h.openRouterPlan(w, r, route.Endpoint, model, dialectPrompt(route, body), body, body["stream"] == true)
	if plan == nil || h.clock.Sleep(r.Context(), plan.Latency.Total) != nil {
		return
	}
	audio, err := h.speechFixtureBytes(format)
	if err != nil {
		h.fixtureError(w, r, "Unable to read speech fixture.")
		return
	}
	h.dialectReply(w, r, route.Speech(body, audio))
}

func (h *Handler) dialectVideoSubmit(w http.ResponseWriter, r *http.Request, provider *dialect.Dialect, route *dialect.Route) {
	body, problem, apiErr := h.dialectBody(w, r, route)
	var order dialect.ImageOrder
	if apiErr == nil && problem == nil && route.Image != nil {
		order, problem = route.Image(body)
	}
	queued := problem != nil && route.InvalidAsJob && problem.Code != dialect.CodeType && problem.Code != dialect.CodeUnknown
	if problem != nil && !queued {
		apiErr = provider.Reject(problem)
	}
	if apiErr != nil {
		h.fail(w, r, h.options(r), apiErr)
		return
	}
	model, _ := body["model"].(string)
	if model == "" {
		model = "fake-video"
		if route.Image != nil {
			model = "fake-image"
		}
	}
	prompt := dialectPrompt(route, body)
	plan := h.openRouterPlan(w, r, route.Endpoint, model, prompt, body)
	if plan == nil || h.clock.Sleep(r.Context(), plan.Latency.Total) != nil {
		return
	}
	kind, mediaType, extension := job.KindVideo, "video/mp4", "mp4"
	var content []byte
	var err error
	if route.Image != nil {
		order.Prompt = prompt
		kind, mediaType, extension = job.KindImage, "image/"+order.Format, order.Format
		content, err = h.dialectImageBytes(order)
	} else {
		content, err = h.videoFixture(prompt)
	}
	if err != nil {
		h.fixtureError(w, r, "Unable to read media fixture.")
		return
	}
	states, failure, progress, expiresIn := openRouterJobLifecycle(plan)
	if queued {
		states, failure, progress = []string{job.StatusPending, job.StatusFailed}, problem.Message, nil
	}
	if expiresIn == 0 {
		expiresIn = route.AssetTTL
	}
	id := h.ids.Raw(20)
	if route.NewID != nil {
		id = route.NewID(id)
	}
	entry := h.jobs.Create(id, job.Spec{
		Kind: kind, Model: plan.Model, States: states, Error: failure, Progress: progress,
		URLs:    []string{h.dialectAssetURL(r, provider, id, extension), h.dialectAssetURL(r, provider, id, "png")},
		Content: content, ContentType: mediaType, ExpiresIn: expiresIn,
		Meta: map[string]any{metaDialect: provider.Name, metaBody: body, metaInvalid: queued},
	})
	h.dialectReply(w, r, route.Accepted(h.dialectJob(entry)))
}

func (h *Handler) dialectVideo(w http.ResponseWriter, r *http.Request, provider *dialect.Dialect, route *dialect.Route) {
	var body map[string]any
	if route.Schema != nil {
		var problem *dialect.Problem
		var apiErr *apierr.Error
		body, problem, apiErr = h.dialectBody(w, r, route)
		if problem != nil {
			apiErr = provider.Reject(problem)
		}
		if apiErr != nil {
			h.fail(w, r, h.options(r), apiErr)
			return
		}
	}
	id := route.JobID(r, body)
	entry, exists := h.jobs.Get(id)
	// Images returned by URL are stored too, but are not jobs a client can poll.
	stored := entry.Meta[metaBody] == nil && route.Endpoint != scenario.EndpointImagesContent
	if !exists || stored || entry.Meta[metaDialect] != provider.Name {
		if route.Missing != nil {
			h.fail(w, r, h.options(r), route.Missing.Clone())
			return
		}
		openRouterJobNotFound(w, r, h, "Video generation")
		return
	}
	switch route.Kind {
	case dialect.KindVideoContent:
		h.openRouterJobContent(w, r, route.Endpoint, entry, "Media has expired.", "Media is not ready yet.")
		return
	case dialect.KindVideoComplete:
		h.jobs.Expire(id)
	}
	shared.Record(r, apierr.ProviderOpenAI, route.Endpoint, entry.Model, "", "", 0, false)
	h.dialectReply(w, r, route.Poll(h.dialectJob(entry)))
	if body["delete_media_on_completion"] == true {
		h.jobs.Expire(id)
	}
}

func (h *Handler) dialectJob(entry job.Entry) dialect.Job {
	body, _ := entry.Meta[metaBody].(map[string]any)
	invalid, _ := entry.Meta[metaInvalid].(bool)
	return dialect.Job{
		ID: entry.ID, Model: entry.Model, Status: entry.Status, Progress: entry.Progress, Error: entry.Error, Invalid: invalid,
		Image: entry.Kind == string(job.KindImage), URL: entry.URLs[0], CoverURL: entry.URLs[1], Created: entry.CreatedAt, Elapsed: max(0, h.clock.Now().Sub(entry.CreatedAt).Truncate(time.Millisecond)),
		Content: entry.Content, Body: body,
	}
}

// DialectAsset serves a generated file. Provider storage URLs carry their own
// signature, so this route needs no key.
func (h *Handler) DialectAsset(w http.ResponseWriter, r *http.Request) {
	id, extension, _ := strings.Cut(r.PathValue("file"), ".")
	entry, exists := h.jobs.Get(id)
	if !exists || entry.Meta[metaDialect] != dialect.NameFromPath(r.URL.Path) {
		openRouterJobNotFound(w, r, h, "Media")
		return
	}
	if extension == "png" && entry.Kind == string(job.KindVideo) {
		cover, err := h.encodeGeneratedImage(id, 320, 180, "opaque", "png", -1)
		if err != nil {
			h.fixtureError(w, r, "Unable to read image fixture.")
			return
		}
		entry.Content, entry.ContentType = cover, "image/png"
	}
	h.openRouterJobContent(w, r, "", entry, "Media has expired.", "Media is not ready yet.")
}

func (h *Handler) dialectAssetURL(r *http.Request, provider *dialect.Dialect, id, extension string) string {
	path := dialect.AssetPath + id + "." + extension
	if !h.cfg.Providers.Dialects.RouteByHost || dialect.ForHost(r.Host) != provider {
		path = provider.Mount(path)
	}
	return h.openRouterBaseURL(r) + path
}

func (h *Handler) dialectReply(w http.ResponseWriter, r *http.Request, reply dialect.Reply) {
	if reply.Err != nil {
		h.fail(w, r, h.options(r), reply.Err)
		return
	}
	if reply.Raw == nil {
		_ = httpx.WriteJSON(w, reply.Status, reply.Body)
		return
	}
	w.Header().Set("Content-Type", reply.ContentType)
	w.Header().Set("Content-Length", strconv.Itoa(len(reply.Raw)))
	w.WriteHeader(reply.Status)
	_, _ = w.Write(reply.Raw)
}

// solidWebP writes a lossless single-colour WebP. The standard library cannot
// encode WebP, which is the default output of at least one provider. Every
// Huffman code has one symbol, so the pixels themselves take no bits.
func solidWebP(prompt string, width, height int) []byte {
	fill := promptColor(prompt)
	var bits uint64
	var used uint
	var data []byte
	put := func(value uint64, count uint) {
		bits |= value << used
		for used += count; used >= 8; used -= 8 {
			data = append(data, byte(bits))
			bits >>= 8
		}
	}
	put(0x2f, 8)
	put(uint64(width-1), 14)
	put(uint64(height-1), 14)
	put(0, 1+3) // no alpha hint, version 0
	put(0, 1)   // no transform
	put(0, 1)   // no colour cache
	put(0, 1)   // one Huffman group
	for _, symbol := range []uint8{fill.G, fill.R, fill.B, 255} {
		put(0b101, 3) // simple code, one symbol, eight bits wide
		put(uint64(symbol), 8)
	}
	put(0b001, 3) // distance code: one symbol, one bit wide
	put(0, 1)
	put(0, 7) // flush
	if len(data)%2 == 1 {
		data = append(data, 0)
	}
	out := append([]byte("RIFF"), 0, 0, 0, 0)
	binary.LittleEndian.PutUint32(out[4:], uint32(12+len(data)))
	out = append(out, "WEBPVP8L"...)
	out = binary.LittleEndian.AppendUint32(out, uint32(len(data)))
	return append(out, data...)
}
