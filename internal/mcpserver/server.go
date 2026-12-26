package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/jahrulnr/fakeagents/internal/app"
	"github.com/jahrulnr/fakeagents/internal/config"
	"github.com/jahrulnr/fakeagents/internal/duration"
	"github.com/jahrulnr/fakeagents/internal/httpapi"
	"github.com/jahrulnr/fakeagents/internal/scenario"
)

const inspectTimeout = 10 * time.Second

var inspectViews = []string{"requests", "scenarios", "sessions", "active", "config", "dialects"}

// Run serves the MCP tools on stdio until the client disconnects or ctx ends,
// then stops every instance. A normal disconnect returns nil.
func Run(ctx context.Context, build httpapi.BuildInfo) error {
	return serve(ctx, &mcp.StdioTransport{}, build)
}

func serve(ctx context.Context, transport mcp.Transport, build httpapi.BuildInfo) error {
	server, held := newServer(build)
	defer held.stopAll()
	err := server.Run(ctx, transport)
	if err == nil || ctx.Err() != nil {
		return nil
	}
	return err
}

func newServer(build httpapi.BuildInfo) (*mcp.Server, *instances) {
	held := &instances{
		build:  build,
		byURL:  make(map[string]*instance),
		client: &http.Client{Timeout: inspectTimeout},
	}
	server := mcp.NewServer(&mcp.Implementation{Name: serverName, Version: build.Version}, nil)
	readOnly := &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(false)}
	mutating := &mcp.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: new(false), OpenWorldHint: new(false)}

	mcp.AddTool(server, &mcp.Tool{Name: "start", Description: startDescription, Annotations: mutating}, held.start)
	mcp.AddTool(server, &mcp.Tool{Name: "stop", Description: stopDescription, Annotations: mutating}, held.stop)
	mcp.AddTool(server, &mcp.Tool{Name: "list", Description: listDescription, Annotations: readOnly}, held.list)
	mcp.AddTool(server, &mcp.Tool{Name: "inspect", Description: inspectDescription, Annotations: readOnly}, held.inspect)
	mcp.AddTool(server, &mcp.Tool{Name: "reset", Description: resetDescription, Annotations: mutating}, held.reset)
	mcp.AddTool(server, &mcp.Tool{Name: "validate", Description: validateDescription, Annotations: readOnly}, held.validate)
	return server, held
}

type instances struct {
	build  httpapi.BuildInfo
	client *http.Client

	mu    sync.Mutex
	byURL map[string]*instance
}

type instance struct {
	url        string
	configPath string
	logPath    string
	tempLog    bool // created by start, so removed with the instance
	app        *app.App
	cancel     context.CancelFunc
	done       chan struct{}
	stopOnce   sync.Once
}

func (held *instances) start(_ context.Context, _ *mcp.CallToolRequest, in startInput) (*mcp.CallToolResult, startOutput, error) {
	cfg, logPath, tempLog, err := held.loadStartConfig(in)
	if err != nil {
		return nil, startOutput{}, err
	}
	cleanupTemp := func() {
		if tempLog {
			_ = os.Remove(logPath)
		}
	}

	application, err := app.New(cfg, held.build)
	if err != nil {
		cleanupTemp()
		return nil, startOutput{}, err
	}

	listener, err := net.Listen("tcp", net.JoinHostPort(cfg.Server.Host, strconv.Itoa(cfg.Server.Port)))
	if err != nil {
		_ = application.Close()
		cleanupTemp()
		return nil, startOutput{}, err
	}

	instURL := instanceURL(listener, cfg.Server.BasePath)
	serveCtx, cancel := context.WithCancel(context.Background())
	inst := &instance{
		url:        instURL,
		configPath: in.Config,
		logPath:    cfg.Logging.Output,
		tempLog:    tempLog,
		app:        application,
		cancel:     cancel,
		done:       make(chan struct{}),
	}

	held.mu.Lock()
	held.byURL[instURL] = inst
	held.mu.Unlock()

	go func() {
		_ = application.Serve(serveCtx, listener)
		close(inst.done)
		held.forget(inst)
		inst.shutdown()
	}()

	names, err := scenarioNames(cfg)
	if err != nil {
		held.forget(inst)
		inst.shutdown()
		cleanupTemp()
		return nil, startOutput{}, err
	}

	return nil, startOutput{
		URL:               instURL,
		OpenAIBaseURL:     instURL + "/v1",
		AnthropicBaseURL:  instURL,
		OpenRouterBaseURL: instURL + "/api/v1",
		Log:               cfg.Logging.Output,
		Scenarios:         names,
	}, nil
}

func (held *instances) loadStartConfig(in startInput) (*config.Config, string, bool, error) {
	if in.Config != "" && !filepath.IsAbs(in.Config) {
		return nil, "", false, errors.New("config must be an absolute path")
	}
	cfg, err := config.Load(in.Config)
	if err != nil {
		return nil, "", false, err
	}
	if cfg.Server.TLS.Enabled() {
		return nil, "", false, errors.New("start does not support TLS; run fakeagents serve instead")
	}
	if in.Port == 0 {
		cfg.Server.Port = 0
	} else {
		cfg.Server.Port = in.Port
	}
	if in.Scenario != "" {
		cfg.Defaults.Scenario = in.Scenario
	}
	if !in.Latency {
		disabled := false
		cfg.Defaults.Latency.Enabled = &disabled
	}
	cfg.Server.ShutdownTimeout = duration.Duration(time.Second)

	tempLog := false
	switch strings.ToLower(strings.TrimSpace(cfg.Logging.Output)) {
	case "", "stdout", "stderr":
		file, err := os.CreateTemp(os.TempDir(), "fakeagents-*.log")
		if err != nil {
			return nil, "", false, err
		}
		path := file.Name()
		_ = file.Close()
		cfg.Logging.Output = path
		tempLog = true
	}
	return cfg, cfg.Logging.Output, tempLog, nil
}

func (held *instances) stop(_ context.Context, _ *mcp.CallToolRequest, in instanceInput) (*mcp.CallToolResult, stopOutput, error) {
	inst, err := held.lookupStarted(in.URL)
	if err != nil {
		return nil, stopOutput{}, err
	}
	held.forget(inst)
	inst.shutdown()
	return nil, stopOutput{Stopped: inst.url}, nil
}

func (held *instances) list(_ context.Context, _ *mcp.CallToolRequest, _ listInput) (*mcp.CallToolResult, listOutput, error) {
	held.mu.Lock()
	defer held.mu.Unlock()
	out := listOutput{Instances: make([]instanceView, 0, len(held.byURL))}
	for _, inst := range held.byURL {
		out.Instances = append(out.Instances, instanceView{
			URL:    inst.url,
			Config: inst.configPath,
			Log:    inst.logPath,
		})
	}
	slices.SortFunc(out.Instances, func(a, b instanceView) int { return strings.Compare(a.URL, b.URL) })
	return nil, out, nil
}

func (held *instances) inspect(ctx context.Context, _ *mcp.CallToolRequest, in inspectInput) (*mcp.CallToolResult, any, error) {
	if !allowedInspect(in.What) {
		return nil, nil, fmt.Errorf("what must be one of: %s", strings.Join(inspectViews, ", "))
	}
	target, err := held.resolveInspectURL(in.URL)
	if err != nil {
		return nil, nil, err
	}
	path := "/_fakeagents/" + in.What
	if in.What == "requests" {
		limit := in.Limit
		if limit == 0 {
			limit = 20
		}
		path += "?limit=" + strconv.Itoa(limit)
	}
	body, err := held.call(ctx, http.MethodGet, target+path)
	if err != nil {
		return nil, nil, err
	}
	return textResult(body), nil, nil
}

func (held *instances) reset(ctx context.Context, _ *mcp.CallToolRequest, in resetInput) (*mcp.CallToolResult, any, error) {
	target, err := held.resolveInspectURL(in.URL)
	if err != nil {
		return nil, nil, err
	}
	body, err := held.call(ctx, http.MethodPost, target+"/_fakeagents/reset")
	if err != nil {
		return nil, nil, err
	}
	return textResult(body), nil, nil
}

func (held *instances) validate(_ context.Context, _ *mcp.CallToolRequest, in validateInput) (*mcp.CallToolResult, validateOutput, error) {
	if !filepath.IsAbs(in.Config) {
		return nil, validateOutput{}, errors.New("config must be an absolute path")
	}
	cfg, err := config.Load(in.Config)
	if err != nil {
		return nil, validateOutput{}, err
	}
	if err := app.Check(cfg, held.build); err != nil {
		return nil, validateOutput{}, err
	}
	names, err := scenarioNames(cfg)
	if err != nil {
		return nil, validateOutput{}, err
	}
	return nil, validateOutput{Scenarios: names}, nil
}

func (held *instances) lookupStarted(rawURL string) (*instance, error) {
	held.mu.Lock()
	defer held.mu.Unlock()
	if rawURL != "" {
		inst, ok := held.byURL[normalizeURL(rawURL)]
		if !ok {
			return nil, fmt.Errorf("no instance at %s; list shows the running ones", rawURL)
		}
		return inst, nil
	}
	switch len(held.byURL) {
	case 0:
		return nil, errors.New("no instance is running; call start first")
	case 1:
		for _, inst := range held.byURL {
			return inst, nil
		}
	}
	return nil, errors.New("several instances are running; pass url")
}

func (held *instances) resolveInspectURL(rawURL string) (string, error) {
	if rawURL != "" {
		parsed, err := url.Parse(rawURL)
		if err != nil {
			return "", err
		}
		if parsed.Scheme != "http" && parsed.Scheme != "https" {
			return "", fmt.Errorf("url must be http or https")
		}
		return normalizeURL(rawURL), nil
	}
	inst, err := held.lookupStarted("")
	if err != nil {
		return "", err
	}
	return inst.url, nil
}

func (held *instances) call(ctx context.Context, method, rawURL string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, rawURL, nil)
	if err != nil {
		return nil, err
	}
	res, err := held.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, err
	}
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return nil, fmt.Errorf("HTTP %d: %s", res.StatusCode, strings.TrimSpace(string(body)))
	}
	return body, nil
}

func (held *instances) forget(inst *instance) {
	held.mu.Lock()
	defer held.mu.Unlock()
	if current, ok := held.byURL[inst.url]; ok && current == inst {
		delete(held.byURL, inst.url)
	}
}

func (held *instances) stopAll() {
	held.mu.Lock()
	running := make([]*instance, 0, len(held.byURL))
	for _, inst := range held.byURL {
		running = append(running, inst)
	}
	held.byURL = make(map[string]*instance)
	held.mu.Unlock()
	for _, inst := range running {
		inst.shutdown()
	}
}

func (inst *instance) shutdown() {
	inst.stopOnce.Do(func() {
		inst.cancel()
		<-inst.done
		_ = inst.app.Close()
		if inst.tempLog {
			_ = os.Remove(inst.logPath)
		}
	})
}

func instanceURL(listener net.Listener, basePath string) string {
	host, port, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		host = listener.Addr().String()
		port = "0"
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsUnspecified() {
		host = "127.0.0.1"
	}
	base := strings.TrimSuffix(basePath, "/")
	if base == "/" {
		base = ""
	}
	return "http://" + net.JoinHostPort(host, port) + base
}

func normalizeURL(raw string) string {
	return strings.TrimSuffix(raw, "/")
}

func allowedInspect(what string) bool {
	return slices.Contains(inspectViews, what)
}

func scenarioNames(cfg *config.Config) ([]string, error) {
	set, err := scenario.Compile(cfg.Scenarios)
	if err != nil {
		return nil, err
	}
	all := set.All()
	names := make([]string, 0, len(all))
	for _, compiled := range all {
		names = append(names, compiled.Name())
	}
	return names, nil
}

func textResult(body []byte) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: string(body)}},
	}
}
