package acp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jahrulnr/fakeagents/internal/config"
	"github.com/jahrulnr/fakeagents/internal/engine"
	"github.com/jahrulnr/fakeagents/internal/mcp"
)

// mcpServerSpec is one MCP server a session must connect to. It is the
// normalized form of an ACP session/new mcpServers entry or of a
// providers.acp.mcp.servers item.
type mcpServerSpec struct {
	Name    string
	Type    string // stdio | http | sse
	Command string
	Args    []string
	Env     map[string]string
	URL     string
	Headers map[string]string
}

// nameValueList decodes the two shapes clients use for env and headers: the
// ACP array of {name, value} objects, and a plain object map.
type nameValueList map[string]string

func (l *nameValueList) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return nil
	}
	if trimmed[0] == '{' {
		var object map[string]string
		if err := json.Unmarshal(trimmed, &object); err != nil {
			return err
		}
		*l = object
		return nil
	}
	var list []struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	}
	if err := json.Unmarshal(trimmed, &list); err != nil {
		return err
	}
	out := make(nameValueList, len(list))
	for _, item := range list {
		if item.Name != "" {
			out[item.Name] = item.Value
		}
	}
	*l = out
	return nil
}

// acpMCPServer is one session/new mcpServers entry. The ACP union is
// discriminated by type: a missing or "stdio" type carries command/args/env,
// "http" and "sse" carry url/headers.
type acpMCPServer struct {
	Type    string        `json:"type"`
	Name    string        `json:"name"`
	Command string        `json:"command"`
	Args    []string      `json:"args"`
	Env     nameValueList `json:"env"`
	URL     string        `json:"url"`
	Headers nameValueList `json:"headers"`
}

// spec validates the entry and normalizes it into a launch spec.
func (s acpMCPServer) spec() (mcpServerSpec, error) {
	name := strings.TrimSpace(s.Name)
	if name == "" {
		return mcpServerSpec{}, errors.New("mcpServers entry without a name")
	}
	kind := strings.ToLower(strings.TrimSpace(s.Type))
	if kind == "" {
		kind = "stdio"
	}
	spec := mcpServerSpec{
		Name:    name,
		Type:    kind,
		Command: s.Command,
		Args:    s.Args,
		Env:     s.Env,
		URL:     s.URL,
		Headers: s.Headers,
	}
	switch kind {
	case "stdio":
		if strings.TrimSpace(spec.Command) == "" {
			return mcpServerSpec{}, fmt.Errorf("stdio server %q has no command", name)
		}
	case "http", "sse":
		if strings.TrimSpace(spec.URL) == "" {
			return mcpServerSpec{}, fmt.Errorf("%s server %q has no url", kind, name)
		}
	default:
		return mcpServerSpec{}, fmt.Errorf("mcp server %q uses unsupported type %q", name, kind)
	}
	return spec, nil
}

// mcpReport is what the session/new response reports about one server under
// _meta.fakeagents.mcp.
type mcpReport struct {
	Name      string `json:"name,omitempty"`
	Transport string `json:"transport,omitempty"`
	Status    string `json:"status"` // ready | failed | skipped
	Tools     int    `json:"tools,omitempty"`
	Error     string `json:"error,omitempty"`
}

// mcpTool is one MCP tool exposed to the engine, namespaced by its server.
type mcpTool struct {
	server   string
	name     string
	exposed  string
	desc     string
	schema   any
	readOnly bool
	client   *mcp.Client
}

// title renders the tool call title shown by the client.
func (t *mcpTool) title() string { return t.server + "/" + t.name }

// mcpServer is one connected server and its current catalog.
type mcpServer struct {
	name      string
	transport string
	client    *mcp.Client
	toolDefs  []mcp.Tool
	err       error
}

// mcpSession owns the MCP connections of one ACP session.
type mcpSession struct {
	mu      sync.Mutex
	servers []*mcpServer
	tools   []mcpTool
	limit   int
}

// mcpConnectOptions carries the resolved configuration a connection needs.
type mcpConnectOptions struct {
	clientName string
	version    string
	protocol   string
	roots      []string
	dir        string
	startup    time.Duration
	call       time.Duration
	maxTools   int
}

// connectMCP starts every spec concurrently, lists its tools, and returns the
// catalog plus one report per server. A failing server is reported and
// skipped: a broken entry must never cost the harness its session.
func connectMCP(ctx context.Context, specs []mcpServerSpec, opts mcpConnectOptions) (*mcpSession, []mcpReport) {
	session := &mcpSession{limit: opts.maxTools}
	if len(specs) == 0 {
		return session, nil
	}
	servers := make([]*mcpServer, len(specs))
	var wg sync.WaitGroup
	for index, spec := range specs {
		wg.Go(func() {
			servers[index] = connectOneMCP(ctx, spec, opts)
		})
	}
	wg.Wait()

	reports := make([]mcpReport, 0, len(servers))
	for _, server := range servers {
		report := mcpReport{Name: server.name, Transport: server.transport, Status: "ready", Tools: len(server.toolDefs)}
		if server.err != nil {
			report.Status = "failed"
			report.Tools = 0
			report.Error = server.err.Error()
		}
		reports = append(reports, report)
		if server.client == nil {
			continue
		}
		session.servers = append(session.servers, server)
	}
	session.tools = session.buildCatalog()
	return session, reports
}

// connectOneMCP launches one server, completes the handshake, and reads its
// catalog within the startup timeout.
func connectOneMCP(ctx context.Context, spec mcpServerSpec, opts mcpConnectOptions) *mcpServer {
	entry := &mcpServer{name: spec.Name, transport: spec.Type}
	startCtx, cancel := context.WithTimeout(ctx, opts.startup)
	defer cancel()

	var transport io.ReadWriteCloser
	var err error
	if spec.Type == "stdio" {
		transport, err = mcp.Spawn(spec.Command, spec.Args, spec.Env, executableDir(opts.dir))
	} else {
		transport, err = mcp.Dial(startCtx, spec.URL, spec.Headers, spec.Type == "sse")
	}
	if err != nil {
		entry.err = err
		return entry
	}
	client := mcp.New(transport, mcp.Options{
		Name:            opts.clientName,
		Version:         opts.version,
		ProtocolVersion: opts.protocol,
		Roots:           opts.roots,
		CallTimeout:     opts.call,
	})
	if err := client.Initialize(startCtx); err != nil {
		_ = client.Close()
		entry.err = err
		return entry
	}
	tools, err := client.ListTools(startCtx)
	if err != nil {
		_ = client.Close()
		entry.err = err
		return entry
	}
	entry.client = client
	entry.toolDefs = tools
	return entry
}

// executableDir keeps a session cwd as the server's working directory only
// when it exists; clients may open a session on a path this process cannot
// enter.
func executableDir(dir string) string {
	if dir == "" {
		return ""
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return ""
	}
	return dir
}

// buildCatalog namespaces every MCP tool, drops duplicates, and enforces the
// configured cap. The result is deterministic: servers in declaration order,
// each server's tools sorted by name.
func (m *mcpSession) buildCatalog() []mcpTool {
	taken := make(map[string]bool, len(m.servers)*4)
	for _, tool := range defaultACPTools() {
		taken[tool.Name] = true
	}
	var out []mcpTool
	for _, server := range m.servers {
		defs := append([]mcp.Tool(nil), server.toolDefs...)
		sort.SliceStable(defs, func(i, j int) bool { return defs[i].Name < defs[j].Name })
		for _, def := range defs {
			if m.limit > 0 && len(out) >= m.limit {
				return out
			}
			name := uniqueToolName(exposedToolName(server.name, def.Name), taken)
			taken[name] = true
			out = append(out, mcpTool{
				server:   server.name,
				name:     def.Name,
				exposed:  name,
				desc:     def.Description,
				schema:   decodeSchema(def.InputSchema),
				readOnly: readOnlyTool(def),
				client:   server.client,
			})
		}
	}
	return out
}

// readOnlyTool reports whether a server marked the tool as side-effect free.
func readOnlyTool(def mcp.Tool) bool {
	return def.Annotations != nil && def.Annotations.ReadOnlyHint != nil && *def.Annotations.ReadOnlyHint
}

// exposedToolName joins a server and a tool name into the identifier the
// engine, scenarios, and ACP clients see.
func exposedToolName(server, tool string) string {
	return identifier(server) + "__" + identifier(tool)
}

// identifier keeps the characters a tool name may use and replaces the rest.
func identifier(value string) string {
	var out strings.Builder
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '-', r == '_':
			out.WriteRune(r)
		default:
			out.WriteRune('_')
		}
	}
	name := strings.Trim(out.String(), "_")
	if name == "" {
		return "tool"
	}
	return name
}

// uniqueToolName suffixes a name that is already taken so every exposed tool
// stays addressable.
func uniqueToolName(name string, taken map[string]bool) string {
	if !taken[name] {
		return name
	}
	for suffix := 2; ; suffix++ {
		candidate := fmt.Sprintf("%s_%d", name, suffix)
		if !taken[candidate] {
			return candidate
		}
	}
}

// decodeSchema turns a tool input schema into the generic value the engine
// samples arguments from. An unreadable schema still exposes the tool.
func decodeSchema(raw json.RawMessage) any {
	if len(bytes.TrimSpace(raw)) == 0 {
		return map[string]any{"type": "object", "properties": map[string]any{}}
	}
	var schema any
	if err := json.Unmarshal(raw, &schema); err != nil {
		return map[string]any{"type": "object", "properties": map[string]any{}}
	}
	return schema
}

// engineTools renders the catalog for the engine: the built-in tool set first
// so its indices never move, then the MCP tools.
func (m *mcpSession) engineTools() []engine.Tool {
	m.mu.Lock()
	tools := append([]mcpTool(nil), m.tools...)
	m.mu.Unlock()
	out := defaultACPTools()
	for _, tool := range tools {
		out = append(out, engine.Tool{
			Name:        tool.exposed,
			Description: tool.desc,
			Schema:      tool.schema,
		})
	}
	return out
}

// tool resolves an exposed name to its server binding.
func (m *mcpSession) tool(exposed string) (*mcpTool, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for index := range m.tools {
		if m.tools[index].exposed == exposed {
			found := m.tools[index]
			return &found, true
		}
	}
	return nil, false
}

// refresh re-reads catalogs whose server announced a change, so a tool that
// appeared mid-session becomes callable on the next turn.
func (m *mcpSession) refresh(ctx context.Context) {
	m.mu.Lock()
	servers := append([]*mcpServer(nil), m.servers...)
	m.mu.Unlock()
	changed := false
	for _, server := range servers {
		if server.client == nil {
			continue
		}
		select {
		case <-server.client.ToolsChanged():
		default:
			continue
		}
		callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		tools, err := server.client.ListTools(callCtx)
		cancel()
		if err != nil {
			continue
		}
		server.toolDefs = tools
		changed = true
	}
	if !changed {
		return
	}
	m.mu.Lock()
	m.tools = m.buildCatalog()
	m.mu.Unlock()
}

// close ends every connection. It is safe to call more than once.
func (m *mcpSession) close() {
	m.mu.Lock()
	servers := m.servers
	m.servers = nil
	m.tools = nil
	m.mu.Unlock()
	var wg sync.WaitGroup
	for _, server := range servers {
		if server.client == nil {
			continue
		}
		wg.Go(func() {
			_ = server.client.Close()
		})
	}
	wg.Wait()
}

// mcpTool returns the MCP tool bound to an exposed name, if the session has
// MCP servers.
func (s *acpSession) mcpTool(name string) (*mcpTool, bool) {
	if s.mcp == nil {
		return nil, false
	}
	return s.mcp.tool(name)
}

// matchToolName resolves a scripted * pattern against the session's exposed
// MCP tool names; a session without MCP servers matches nothing.
func (s *acpSession) matchToolName(pattern string) (string, error) {
	if s.mcp == nil {
		return "", fmt.Errorf("tool pattern %q matches 0 MCP tools", pattern)
	}
	return s.mcp.matchToolName(pattern)
}

// matchToolName resolves a * pattern against the exposed names this session
// offers. Exactly one match returns that name; zero or several is an error,
// so an ambiguous pattern never picks a winner.
func (m *mcpSession) matchToolName(pattern string) (string, error) {
	m.mu.Lock()
	names := make([]string, 0, len(m.tools))
	for _, tool := range m.tools {
		names = append(names, tool.exposed)
	}
	m.mu.Unlock()
	match := ""
	count := 0
	for _, name := range names {
		if ok, err := path.Match(pattern, name); err == nil && ok {
			match = name
			count++
		}
	}
	if count != 1 {
		return "", fmt.Errorf("tool pattern %q matches %d MCP tools", pattern, count)
	}
	return match, nil
}

// sessionTools is the tool list handed to the engine for one iteration.
func (a *Agent) sessionTools(ctx context.Context, sess *acpSession) []engine.Tool {
	if sess.mcp == nil {
		return defaultACPTools()
	}
	sess.mcp.refresh(ctx)
	return sess.mcp.engineTools()
}

// closeMCP ends the session's MCP connections.
func (s *acpSession) closeMCP() {
	if s.mcp != nil {
		s.mcp.close()
	}
}

// connectFromSession resolves the client's mcpServers entries, merges the
// configured servers a client did not declare itself, and connects.
func (a *Agent) connectFromSession(ctx context.Context, sess *acpSession, entries []json.RawMessage) []mcpReport {
	specs, reports := a.clientMCPServers(entries)
	specs = append(specs, configuredMCPServers(a.cfg.Providers.ACP.MCP.Servers, specs)...)
	if len(specs) == 0 {
		return reports
	}
	opts := mcpConnectOptions{
		clientName: "fakeagents",
		version:    a.version,
		protocol:   a.cfg.Providers.ACP.MCPProtocolVersion(),
		roots:      append([]string{sess.cwd}, sess.dirs...),
		dir:        sess.cwd,
		startup:    a.cfg.Providers.ACP.MCPStartupTimeout(),
		call:       a.cfg.Providers.ACP.MCPCallTimeout(),
		maxTools:   a.cfg.Providers.ACP.MCPMaxTools(),
	}
	session, connected := connectMCP(ctx, specs, opts)
	sess.mcp = session
	for _, report := range connected {
		if report.Status == "ready" {
			a.logger.Info("acp: mcp server ready", "server", report.Name, "transport", report.Transport, "tools", report.Tools)
		} else {
			a.logger.Warn("acp: mcp server failed", "server", report.Name, "error", report.Error)
		}
	}
	return append(reports, connected...)
}

// clientMCPServers decodes the client's entries into specs, reporting the
// ones FakeAgents cannot use instead of failing the session.
func (a *Agent) clientMCPServers(entries []json.RawMessage) ([]mcpServerSpec, []mcpReport) {
	specs := make([]mcpServerSpec, 0, len(entries))
	var reports []mcpReport
	for _, raw := range entries {
		var entry acpMCPServer
		if err := json.Unmarshal(raw, &entry); err != nil {
			reports = append(reports, mcpReport{Status: "failed", Error: "invalid mcpServers entry: " + err.Error()})
			continue
		}
		spec, err := entry.spec()
		if err != nil {
			reports = append(reports, mcpReport{Name: strings.TrimSpace(entry.Name), Transport: entry.Type, Status: "skipped", Error: err.Error()})
			continue
		}
		specs = append(specs, spec)
	}
	return specs, reports
}

// configuredMCPServers converts providers.acp.mcp.servers, skipping a name the
// client declared itself: the client's own definition wins.
func configuredMCPServers(servers []config.MCPServer, declared []mcpServerSpec) []mcpServerSpec {
	out := make([]mcpServerSpec, 0, len(servers))
	for _, server := range servers {
		name := strings.TrimSpace(server.Name)
		if name == "" || containsServer(declared, name) || containsServer(out, name) {
			continue
		}
		out = append(out, mcpServerSpec{
			Name:    name,
			Type:    server.Transport(),
			Command: server.Command,
			Args:    server.Args,
			Env:     server.Env,
			URL:     server.URL,
			Headers: server.Headers,
		})
	}
	return out
}

func containsServer(specs []mcpServerSpec, name string) bool {
	for _, spec := range specs {
		if spec.Name == name {
			return true
		}
	}
	return false
}

// executeMCP runs one MCP tool against its server and renders the result as
// ACP tool-call content. The returned text feeds the simulated conversation.
func (a *Agent) executeMCP(ctx context.Context, emit *emitter, call engine.ToolCall, tool *mcpTool, arguments map[string]any) (string, toolOutcome) {
	raw, err := json.Marshal(arguments)
	if err != nil {
		return fmt.Sprintf("mcp %s arguments: %s", tool.exposed, err), toolRan
	}
	callCtx, cancel := context.WithTimeout(ctx, a.cfg.Providers.ACP.MCPCallTimeout())
	defer cancel()
	result, err := tool.client.CallTool(callCtx, tool.name, raw)
	if err != nil {
		return fmt.Sprintf("mcp %s failed: %s", tool.exposed, err), toolRan
	}
	text := mcpText(result)
	rawOutput := map[string]any{
		"text":      text,
		"server":    tool.server,
		"tool":      tool.name,
		"isError":   result.IsError,
		"simulated": false,
	}
	if len(bytes.TrimSpace(result.StructuredContent)) > 0 {
		rawOutput["structured"] = json.RawMessage(result.StructuredContent)
	}
	return a.finishToolContent(emit, call, text, result.IsError, toolContent(result), rawOutput)
}

// mcpText joins the result's text blocks; a structured-only result keeps its
// JSON so the next engine iteration still sees something.
func mcpText(result mcp.CallResult) string {
	var parts []string
	for _, block := range result.Content {
		if block.Type == "text" && block.Text != "" {
			parts = append(parts, block.Text)
		}
	}
	if len(parts) > 0 {
		return strings.Join(parts, "\n")
	}
	if len(bytes.TrimSpace(result.StructuredContent)) > 0 {
		return string(result.StructuredContent)
	}
	return "(no content)"
}

// toolContent renders an MCP result as ACP content blocks: text and media map
// directly, embedded resources become text or a link.
func toolContent(result mcp.CallResult) []any {
	out := make([]any, 0, len(result.Content))
	for _, block := range result.Content {
		switch block.Type {
		case "text":
			out = append(out, contentBlockOf(map[string]any{"type": "text", "text": block.Text}))
		case "image":
			out = append(out, contentBlockOf(map[string]any{"type": "image", "data": block.Data, "mimeType": block.MimeType}))
		case "audio":
			out = append(out, contentBlockOf(map[string]any{"type": "audio", "data": block.Data, "mimeType": block.MimeType}))
		case "resource_link":
			out = append(out, contentBlockOf(map[string]any{"type": "resource_link", "uri": block.URI, "name": block.Name, "mimeType": block.MimeType}))
		case "resource":
			var resource struct {
				URI  string `json:"uri"`
				Text string `json:"text"`
			}
			if len(block.Resource) > 0 {
				_ = json.Unmarshal(block.Resource, &resource)
			}
			if resource.Text != "" {
				out = append(out, contentBlockOf(map[string]any{"type": "text", "text": resource.Text}))
				continue
			}
			if resource.URI != "" {
				out = append(out, contentBlockOf(map[string]any{"type": "resource_link", "uri": resource.URI, "name": resource.URI}))
			}
		}
	}
	if len(out) == 0 {
		out = append(out, contentBlockOf(map[string]any{"type": "text", "text": "(no content)"}))
	}
	return out
}

func contentBlockOf(block map[string]any) map[string]any {
	return map[string]any{"type": "content", "content": block}
}
