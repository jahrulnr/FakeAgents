// Package dialect describes how third-party providers reshape the OpenAI-style
// surface for media: where the model list lives, what the image and video
// request bodies look like, and how results and errors come back.
//
// The package is pure data and formatting. It owns no handlers, no engine, and
// no job state: internal/provider/openai drives a route, and internal/httpapi
// mounts it. Adding a provider means adding one file here.
package dialect

import (
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jahrulnr/fakeagents/internal/apierr"
	"github.com/jahrulnr/fakeagents/internal/config"
)

// Prefix is where every dialect is mounted. The provider's real path follows
// the dialect name unchanged: https://api.venice.ai/api/v1/models becomes
// /dialects/venice/api/v1/models.
const Prefix = "/dialects/"

// AssetPath serves generated files below a dialect, standing in for the
// signed storage URLs providers return.
const AssetPath = "/_media/"

// Kind selects the generic handler that drives a route.
type Kind int

// Route kinds.
const (
	KindModels Kind = iota
	KindChat
	KindImage
	KindVideoSubmit
	KindVideoPoll
	KindVideoContent
	KindVideoComplete
	// KindModel describes one catalog entry.
	KindModel
	KindSpeech
)

// Dialect is one provider's wire format.
type Dialect struct {
	Name  string
	Title string
	// Hosts are the provider's API hosts, used by host routing.
	Hosts  []string
	Routes []Route
	// InvalidStatus is the status for a rejected request body. Zero means 400.
	InvalidStatus int
	// TypeStatus is the status for a field of the wrong JSON type, where the
	// provider separates it from an invalid value. Zero means InvalidStatus.
	TypeStatus int
	// BillingStatus replaces the 429 of the OpenAI billing preset. Zero keeps it.
	BillingStatus int
	// Error renders an error body. Nil keeps the OpenAI envelope.
	Error func(at ErrorAt, err *apierr.Error) any
	// Sources are the official pages the dialect was written from.
	Sources []string
	// Unverified lists behavior the official docs do not state, so a test that
	// depends on it is testing an assumption.
	Unverified []string
}

// ErrorAt locates an error for dialects that echo it back.
type ErrorAt struct {
	Path      string
	RequestID string
}

// Route is one provider endpoint.
type Route struct {
	Kind   Kind
	Method string
	// Path is the provider's own path. It may contain net/http wildcards.
	Path string
	// Endpoint is the canonical FakeAgents endpoint used by scenarios.
	Endpoint string

	// Schema validates the JSON (or multipart) body.
	Schema *Schema
	// Form states whether multipart bodies are accepted.
	Form Form

	// Models renders a model list.
	Models func(query url.Values, models []config.Model) (any, *Problem)
	// Model renders one entry of a KindModel route, or nil when it is unknown.
	Model func(r *http.Request, models []config.Model) any
	// Speech renders generated audio.
	Speech func(body map[string]any, audio []byte) Reply
	// Check validates fields that depend on each other.
	Check func(body map[string]any) *Problem
	// InvalidAsJob accepts an invalid value and reports it as a failed job, for
	// providers that validate after queueing.
	InvalidAsJob bool
	// Prompt finds the prompt when it is not the body's prompt field.
	Prompt func(body map[string]any) string
	// Image turns a validated body into an image order. On a KindVideoSubmit
	// route it makes the job produce an image.
	Image func(body map[string]any) (ImageOrder, *Problem)
	// ImageReply renders a finished image order.
	ImageReply func(order ImageOrder, result ImageResult) Reply
	// Accepted renders a submitted video job.
	Accepted func(job Job) Reply
	// JobID finds the job a poll refers to. body is nil for GET routes.
	JobID func(r *http.Request, body map[string]any) string
	// Poll renders a video job.
	Poll func(job Job) Reply
	// Missing overrides the error for an unknown job.
	Missing *apierr.Error
	// AssetTTL is the documented lifetime of result URLs. Zero uses
	// jobs.expires_after.
	AssetTTL time.Duration
	// NewID builds the provider's job or file id from random characters.
	NewID func(random string) string
}

// Form is a route's multipart policy.
type Form int

// Multipart policies.
const (
	FormRejected Form = iota
	FormAllowed
	FormRequired
)

// Delivery is how an image reaches the client.
type Delivery int

// Image deliveries.
const (
	DeliverBase64 Delivery = iota
	DeliverURL
	DeliverBinary
)

// ImageOrder is a provider-neutral image request.
type ImageOrder struct {
	Model    string
	Prompt   string
	Count    int
	Width    int
	Height   int
	Format   string // png | jpeg | webp
	Delivery Delivery
	Body     map[string]any
}

// ImageResult is what the generic handler produced for an order.
type ImageResult struct {
	ID      string
	Created time.Time
	Bytes   []byte
	Base64  string
	// FileID names the stored file when the order is delivered by URL.
	FileID string
	URLs   []string
}

// Job is a provider-neutral view of an asynchronous video or image job. Status uses the
// internal/job vocabulary.
type Job struct {
	ID       string
	Model    string
	Status   string
	Progress float64
	Error    string
	// Invalid marks a job that failed validation after it was accepted.
	Invalid bool
	// Image marks an asynchronous image instead of a video.
	Image bool
	URL   string
	// CoverURL is a still for a video job.
	CoverURL string
	Created  time.Time
	Elapsed  time.Duration
	Content  []byte
	Body     map[string]any
}

// Reply is a rendered response. Raw wins over Body.
type Reply struct {
	Status      int
	Body        any
	Raw         []byte
	ContentType string
	Headers     map[string]string
	Err         *apierr.Error
}

// Problem is a rejected request field.
type Problem struct {
	Param   string
	Code    string
	Message string
	// Status overrides the dialect's status for rejected bodies.
	Status int
}

// OK is a 200 JSON reply.
func OK(body any) Reply { return Reply{Status: http.StatusOK, Body: body} }

// All returns every dialect in a stable order.
func All() []*Dialect { return registry }

var registry = []*Dialect{
	venice, xai, deepinfra, nanogpt, siliconflow, byteplus, aimlapi, ppq,
	vercel, kilo, pollinations, requesty, electronhub, aihubmix,
	mistral, deepseek, zai, meta, minimax, moonshot,
}

// Lookup finds a dialect by name.
func Lookup(name string) *Dialect {
	for _, dialect := range registry {
		if dialect.Name == name {
			return dialect
		}
	}
	return nil
}

// FromPath splits a mounted path into its dialect and the provider's own path.
func FromPath(path string) (*Dialect, string) {
	rest, ok := strings.CutPrefix(path, Prefix)
	if !ok {
		return nil, ""
	}
	name, tail, _ := strings.Cut(rest, "/")
	dialect := Lookup(name)
	if dialect == nil {
		return nil, ""
	}
	return dialect, "/" + tail
}

// NameFromPath returns the dialect name of a mounted path, or "".
func NameFromPath(path string) string {
	if dialect, _ := FromPath(path); dialect != nil {
		return dialect.Name
	}
	return ""
}

// ForHost finds the dialect whose real API host is host, ignoring a port.
func ForHost(host string) *Dialect {
	if name, _, err := net.SplitHostPort(host); err == nil {
		host = name
	}
	for _, dialect := range registry {
		for _, candidate := range dialect.Hosts {
			if strings.EqualFold(candidate, host) {
				return dialect
			}
		}
	}
	return nil
}

// Mount returns the path a provider path is served from.
func (d *Dialect) Mount(path string) string { return Prefix + d.Name + path }

// Endpoint returns the canonical endpoint of a provider path, or "" when the
// dialect does not serve it (including asset downloads, which providers serve
// from unauthenticated storage).
func (d *Dialect) Endpoint(path string) string {
	for _, route := range d.Routes {
		if matchPattern(route.Path, path) {
			return route.Endpoint
		}
	}
	return ""
}

func matchPattern(pattern, path string) bool {
	if prefix, _, ok := strings.Cut(pattern, "{path...}"); ok {
		return strings.HasPrefix(path, prefix)
	}
	want, got := strings.Split(pattern, "/"), strings.Split(path, "/")
	if len(want) != len(got) {
		return false
	}
	for i := range want {
		if strings.HasPrefix(want[i], "{") && got[i] != "" {
			continue
		}
		if want[i] != got[i] {
			return false
		}
	}
	return true
}

// Reject converts a problem to the dialect's validation error.
func (d *Dialect) Reject(problem *Problem) *apierr.Error {
	status := d.InvalidStatus
	if status == 0 {
		status = http.StatusBadRequest
	}
	if problem.Code == CodeType && d.TypeStatus != 0 {
		status = d.TypeStatus
	}
	if problem.Status != 0 {
		status = problem.Status
	}
	code := problem.Code
	if code == "" {
		code = "invalid_parameter"
	}
	return apierr.New(status, "invalid_request_error", code, problem.Message).WithParam(problem.Param)
}

// ErrorBody renders err, or returns nil when the dialect
// uses the OpenAI envelope. It adjusts err.Status where the provider's status
// differs from the OpenAI preset.
func (d *Dialect) ErrorBody(at ErrorAt, err *apierr.Error) any {
	if strings.HasPrefix(at.Path, AssetPath) {
		return nil // storage, not the provider's API
	}
	if d.BillingStatus != 0 && err.Code == "insufficient_quota" {
		err.Status = d.BillingStatus
	}
	if d.Error == nil {
		return nil
	}
	return d.Error(at, err)
}
