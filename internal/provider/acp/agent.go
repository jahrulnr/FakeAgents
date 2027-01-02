package acp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jahrulnr/fakeagents/internal/clock"
	"github.com/jahrulnr/fakeagents/internal/config"
	"github.com/jahrulnr/fakeagents/internal/engine"
	"github.com/jahrulnr/fakeagents/internal/id"
)

// Deps are the agent's explicit dependencies, mirroring the provider adapters.
type Deps struct {
	Config  *config.Config
	Engine  *engine.Engine
	Clock   clock.Clock
	IDs     id.Generator
	Logger  *slog.Logger
	Version string
}

// Agent is a simulated ACP agent. It speaks JSON-RPC over NDJSON and drives
// the simulation engine inside prompt turns.
type Agent struct {
	cfg     *config.Config
	engine  *engine.Engine
	clock   clock.Clock
	ids     id.Generator
	logger  *slog.Logger
	version string
	// authFile is the FAKEAGENTS_ACP_AUTH_FILE sign-in simulation: empty
	// means no authentication, a path makes the file the whole sign-in
	// state shared by every agent process pointed at it.
	authFile string
	// models is the FAKEAGENTS_ACP_MODELS list the agent reports through
	// the session's "model" config option; empty means no config options.
	models []string
	// effort is set when FAKEAGENTS_ACP_EFFORT is non-empty: the session
	// then also offers a thought_level reasoning_effort option.
	effort bool
	// dump is the FAKEAGENTS_ACP_DUMP path: every session/prompt's raw
	// params append to it as one JSON line, for wire-level inspection.
	dump string
	// The auth* fields extend the FAKEAGENTS_ACP_AUTH_FILE simulation; all
	// are inert without it.
	authStatus  bool          // FAKEAGENTS_ACP_AUTH_STATUS=1: auth/status answers the file state, sessions open signed out
	authDevice  bool          // FAKEAGENTS_ACP_AUTH_DEVICE=1: chat-gpt-device-code runs the elicitation sign-in
	authEmpty   bool          // FAKEAGENTS_ACP_AUTH_EMPTY=1: no auth.status, sessions open signed out with no models
	deviceDelay time.Duration // FAKEAGENTS_ACP_AUTH_DEVICE_DELAY, default 3s
	// authPromptDelay is FAKEAGENTS_ACP_AUTH_PROMPT_DELAY: session/prompt
	// waits this long before the sign-in refusal check, so a test can flip
	// the auth file while a turn is in flight.
	authPromptDelay time.Duration
	// elicitForm is FAKEAGENTS_ACP_ELICIT_FORM=1: every session/prompt runs
	// one in-session form elicitation and reports the client's answer as
	// the turn's text — the fixture a client-driven question flow
	// exercises end to end.
	elicitForm bool

	// store keeps what providers.acp.sessions asks for: nil when it is off.
	store *sessionStore

	conn   *conn
	runCtx context.Context // what Run was given; outlives the connection

	mu       sync.Mutex
	inited   bool
	client   clientCaps
	rooms    map[string]*acpSession
	cancels  map[string]context.CancelFunc // sessionID -> in-flight turn cancel
	requests map[string]context.CancelFunc // JSON-RPC request id -> cancel ($/cancel_request)
}

// acpSession is one ACP conversation. The turn gate serialises prompt turns
// inside the session; parallel prompts in different sessions stay concurrent.
type acpSession struct {
	id      string
	cwd     string
	history []engine.Message
	// dirs accepts additionalDirectories per the advertised capability; the
	// simulator does not interpret them beyond announcing them as MCP roots.
	dirs []string
	// mode is the session's ACP mode (session/set_mode); empty means the
	// agent default, which follows providers.acp.permission.
	mode string
	// model is the session's current model config option value; reported
	// only — the simulated turns do not change with it.
	model string
	// effort is the session's reasoning_effort; default medium.
	effort string
	// titled is set once the client heard the session's title.
	titled     bool
	allowRules map[string]bool // permission kind -> remembered always/never decisions
	turn       chan struct{}   // one-slot turn gate
	mcp        *mcpSession     // nil when the session has no MCP servers
}

// New builds an ACP agent.
func New(deps Deps) *Agent {
	clk := deps.Clock
	if clk == nil {
		clk = clock.Real{}
	}
	ids := deps.IDs
	if ids == nil {
		ids = id.New()
	}
	logger := deps.Logger
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	var models []string
	if raw := os.Getenv("FAKEAGENTS_ACP_MODELS"); raw != "" {
		seen := map[string]bool{}
		for m := range strings.SplitSeq(raw, ",") {
			m = strings.TrimSpace(m)
			if m == "" || seen[m] {
				continue
			}
			seen[m] = true
			models = append(models, m)
		}
	}
	authFile := os.Getenv("FAKEAGENTS_ACP_AUTH_FILE")
	sim := authFile != ""
	deviceDelay := 3 * time.Second
	if raw := strings.TrimSpace(os.Getenv("FAKEAGENTS_ACP_AUTH_DEVICE_DELAY")); raw != "" {
		if d, err := time.ParseDuration(raw); err == nil && d > 0 {
			deviceDelay = d
		}
	}
	var promptDelay time.Duration
	if raw := strings.TrimSpace(os.Getenv("FAKEAGENTS_ACP_AUTH_PROMPT_DELAY")); raw != "" {
		if d, err := time.ParseDuration(raw); err == nil && d > 0 {
			promptDelay = d
		}
	}
	return &Agent{
		cfg:      deps.Config,
		engine:   deps.Engine,
		clock:    clk,
		ids:      ids,
		logger:   logger,
		version:  deps.Version,
		authFile: authFile,
		models:   models,
		effort:   strings.TrimSpace(os.Getenv("FAKEAGENTS_ACP_EFFORT")) != "",
		dump:     strings.TrimSpace(os.Getenv("FAKEAGENTS_ACP_DUMP")),

		authStatus:  sim && os.Getenv("FAKEAGENTS_ACP_AUTH_STATUS") == "1",
		authDevice:  sim && os.Getenv("FAKEAGENTS_ACP_AUTH_DEVICE") == "1",
		authEmpty:   sim && os.Getenv("FAKEAGENTS_ACP_AUTH_EMPTY") == "1",
		deviceDelay: deviceDelay,

		authPromptDelay: promptDelay,

		elicitForm: os.Getenv("FAKEAGENTS_ACP_ELICIT_FORM") == "1",

		store: newSessionStore(deps.Config, clk),

		rooms:    make(map[string]*acpSession),
		cancels:  make(map[string]context.CancelFunc),
		requests: make(map[string]context.CancelFunc),
	}
}

// Run serves the protocol over in/out until the client disconnects, ctx ends,
// or a simulated transport abort closes the connection. Closable streams are
// closed on return so the peer observes EOF.
func (a *Agent) Run(ctx context.Context, in io.Reader, out io.Writer) error {
	a.runCtx = ctx
	a.conn = newConn(ctx, out, a.handle, a.logger)
	defer func() {
		a.conn.Close()
		a.closeAllMCP()
	}()
	read := make(chan error, 1)
	go func() { read <- a.conn.run(in) }()
	select {
	case err := <-read:
		return err
	case <-a.conn.ctx.Done():
		// A closed connection ends the agent even while a blocking stdin
		// keeps the read loop waiting for a client that hung up.
		a.conn.handlers.Wait()
		return nil
	}
}

// closeAllMCP ends every session's MCP connections when the agent stops, so a
// harness that kills the agent does not leak server processes.
func (a *Agent) closeAllMCP() {
	a.mu.Lock()
	sessions := make([]*acpSession, 0, len(a.rooms))
	for _, sess := range a.rooms {
		sessions = append(sessions, sess)
	}
	a.rooms = make(map[string]*acpSession)
	a.mu.Unlock()
	for _, sess := range sessions {
		sess.closeMCP()
	}
}

// handle is the conn dispatch callback. Requests get responses; notifications
// never do.
func (a *Agent) handle(ctx context.Context, msg *rpcMessage) {
	if msg.isRequest() {
		result, rpcErr := a.dispatch(ctx, msg)
		late, ok := result.(answerFirst)
		if ok {
			result = late.result
		}
		a.conn.write(response(msg.ID, result, rpcErr))
		if ok {
			late.then()
		}
		return
	}
	a.notify(ctx, msg)
}

// dispatch routes inbound requests. Anything the agent does not implement —
// including capability-gated methods it never advertised — gets -32601.
func (a *Agent) dispatch(ctx context.Context, msg *rpcMessage) (any, *rpcError) {
	if !a.initialized() && msg.Method != methodInitialize {
		return nil, rpcErr(codeInvalidRequest, "initialize must be the first request", nil)
	}
	switch msg.Method {
	case methodInitialize:
		return a.onInitialize(msg.Params)
	case methodAuthenticate:
		if a.authFile == "" {
			// No authentication is configured; probing clients get a no-op success.
			return nil, nil
		}
		return a.onAuthenticate(ctx, msg)
	case methodAuthStatus:
		if !a.authStatus {
			return nil, rpcErr(codeMethodNotFound, "method not implemented: "+msg.Method, nil)
		}
		return a.onAuthStatus()
	case methodLogout:
		if a.authFile == "" {
			return nil, nil
		}
		return a.onLogout()
	case methodSessionNew:
		return a.onSessionNew(ctx, msg.Params)
	case methodSessionList, methodSessionLoad, methodSessionResume, methodSessionRead:
		if !a.offers(msg.Method) {
			return nil, rpcErr(codeMethodNotFound, "method not implemented: "+msg.Method, nil)
		}
		return a.onKeptSessions(ctx, msg)
	case methodSessionPrompt:
		return a.onPrompt(ctx, msg)
	case methodSessionSetMode:
		return a.onSessionSetMode(msg.Params)
	case methodSessionSetConfigOption:
		if len(a.models) == 0 && !a.effort {
			return nil, rpcErr(codeMethodNotFound, "method not implemented: "+msg.Method, nil)
		}
		return a.onSessionSetConfigOption(msg.Params)
	case methodSessionClose:
		return a.onSessionClose(msg.Params)
	case methodSessionDelete:
		return a.onSessionDelete(msg.Params)
	default:
		return nil, rpcErr(codeMethodNotFound, "method not implemented: "+msg.Method, nil)
	}
}

// notify routes inbound notifications.
func (a *Agent) notify(_ context.Context, msg *rpcMessage) {
	switch msg.Method {
	case methodSessionCancel:
		var params sessionIDParams
		if err := json.Unmarshal(msg.Params, &params); err == nil {
			a.cancelSession(params.SessionID, a.cfg.Providers.ACP.CancelDelay.D())
		}
	case methodCancelRequest:
		var params cancelRequestParams
		if err := json.Unmarshal(msg.Params, &params); err == nil {
			// The spec sends requestId; "id" stays for older clients.
			keys := []json.RawMessage{params.RequestID, params.ID}
			var cancel context.CancelFunc
			a.mu.Lock()
			for _, key := range keys {
				if len(key) == 0 {
					continue
				}
				if c := a.requests[string(key)]; c != nil {
					cancel = c
					break
				}
			}
			a.mu.Unlock()
			if cancel != nil {
				cancel()
			}
		}
	default:
		a.logger.Debug("acp: ignoring notification", "method", msg.Method)
	}
}

func (a *Agent) initialized() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.inited
}

// capabilities returns the negotiated client capabilities.
func (a *Agent) capabilities() clientCaps {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.client
}

func (a *Agent) onInitialize(params json.RawMessage) (any, *rpcError) {
	var p initializeParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, rpcErr(codeInvalidParams, "invalid initialize params: "+err.Error(), nil)
	}
	a.mu.Lock()
	a.inited = true
	elicitURL := false
	if raw, ok := p.ClientCapabilities.Elicitation["url"]; ok && string(raw) != "null" {
		elicitURL = true
	}
	a.client = clientCaps{
		fsRead:    p.ClientCapabilities.FS.ReadTextFile,
		fsWrite:   p.ClientCapabilities.FS.WriteTextFile,
		term:      p.ClientCapabilities.Terminal,
		elicitURL: elicitURL,
		cursors:   takesCursors(p.ClientCapabilities.Session),
	}
	a.mu.Unlock()
	title := a.cfg.Providers.ACP.Title
	if title == "" {
		title = "FakeAgents"
	}
	version := a.version
	if version == "" {
		version = "dev"
	}
	mcpEnabled := a.cfg.Providers.ACP.MCPEnabled()
	authCaps := map[string]any{}
	authMethods := []any{}
	if a.authFile != "" {
		authCaps = map[string]any{"logout": map[string]any{}}
		authMethods = []any{
			map[string]any{
				"id":          "fake-login",
				"name":        "Fake login",
				"description": "Signs in at once by writing the FakeAgents auth file.",
			},
			map[string]any{
				"id":          "fake-terminal",
				"name":        "Fake terminal login",
				"description": "A sign-in that runs in a terminal; FakeAgents only advertises it.",
				"type":        "terminal",
				"args":        []string{"--fake-terminal-login"},
			},
		}
		if a.authStatus {
			authCaps["status"] = map[string]any{}
		}
		if a.authDevice && elicitURL {
			authMethods = append(authMethods, map[string]any{
				"id":   "chat-gpt-device-code",
				"name": "Fake device code",
			})
		}
	}
	sessionCaps := map[string]any{
		"additionalDirectories": map[string]any{},
		"close":                 map[string]any{},
		"delete":                map[string]any{},
	}
	if a.offers(methodSessionList) {
		sessionCaps["list"] = map[string]any{}
	}
	if a.offers(methodSessionResume) {
		sessionCaps["resume"] = map[string]any{}
	}
	result := map[string]any{
		"protocolVersion": protocolVersion,
		"agentInfo":       implementation{Name: "fakeagents", Title: title, Version: version},
		"agentCapabilities": map[string]any{
			"loadSession": a.offers(methodSessionLoad),
			"promptCapabilities": map[string]any{
				"image":           false,
				"audio":           false,
				"embeddedContext": true,
			},
			"mcpCapabilities":     map[string]any{"http": mcpEnabled, "sse": mcpEnabled},
			"sessionCapabilities": sessionCaps,
			"auth":                authCaps,
		},
		"authMethods": authMethods,
	}
	if a.offers(methodSessionRead) {
		// The Claude and Codex adapters advertise the extension here.
		result["_meta"] = map[string]any{"sessionRead": map[string]any{"supported": true}}
	}
	return result, nil
}

// onAuthenticate answers the simulated sign-in. Only reachable when
// FAKEAGENTS_ACP_AUTH_FILE configured the agent; fake-login writes the auth
// file and fake-terminal is advertised but refused, as a real terminal
// method would be to a non-interactive caller. chat-gpt-device-code runs
// the FAKEAGENTS_ACP_AUTH_DEVICE elicitation flow instead.
func (a *Agent) onAuthenticate(ctx context.Context, msg *rpcMessage) (any, *rpcError) {
	var p struct {
		MethodID string `json:"methodId"`
	}
	if err := json.Unmarshal(msg.Params, &p); err != nil {
		return nil, rpcErr(codeInvalidParams, "invalid authenticate params: "+err.Error(), nil)
	}
	if p.MethodID == "chat-gpt-device-code" && a.authDevice && a.capabilities().elicitURL {
		return a.onDeviceSignIn(ctx, msg)
	}
	switch p.MethodID {
	case "fake-login":
		if err := os.WriteFile(a.authFile, []byte("signed-in\n"), 0o600); err != nil {
			return nil, rpcErr(codeInternalError, "could not write the auth file: "+err.Error(), nil)
		}
		return nil, nil
	case "fake-terminal":
		return nil, rpcErr(codeInvalidParams, "fake-terminal runs in a terminal", nil)
	default:
		return nil, rpcErr(codeInvalidParams, `unknown auth method "`+p.MethodID+`"`, nil)
	}
}

// onAuthStatus answers auth/status with the file's current state; only
// reachable when FAKEAGENTS_ACP_AUTH_STATUS advertised the capability.
func (a *Agent) onAuthStatus() (any, *rpcError) {
	if a.signedOut() {
		return map[string]any{"state": "unauthenticated"}, nil
	}
	return map[string]any{"state": "authenticated"}, nil
}

// signedOut reports the simulated sign-in state: the auth file is the
// whole state shared by every agent process, so a missing file means
// signed out.
func (a *Agent) signedOut() bool {
	if a.authFile == "" {
		return false
	}
	_, err := os.Stat(a.authFile)
	return err != nil
}

// onDeviceSignIn runs the FAKEAGENTS_ACP_AUTH_DEVICE sign-in: a sessionless
// url elicitation tied to this authenticate request hands the owner the
// device page, the accept is awaited, then deviceDelay passes before the
// auth file is written — a $/cancel_request during either wait ends it
// unsigned.
func (a *Agent) onDeviceSignIn(ctx context.Context, msg *rpcMessage) (any, *rpcError) {
	callCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	reqKey := string(msg.ID)
	a.mu.Lock()
	a.requests[reqKey] = cancel
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		delete(a.requests, reqKey)
		a.mu.Unlock()
	}()

	var answer struct {
		Action string `json:"action"`
	}
	if err := a.conn.call(callCtx, methodElicitationCreate, map[string]any{
		"mode":          "url",
		"requestId":     msg.ID,
		"elicitationId": "fake-device",
		"url":           "https://example.test/device",
		"message":       "Enter code FAKE-1234",
	}, &answer); err != nil {
		return nil, err
	}
	if answer.Action != "accept" {
		return nil, rpcErr(codeCancelled, "device sign-in was not accepted", nil)
	}
	timer := time.NewTimer(a.deviceDelay)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-callCtx.Done():
		return nil, rpcErr(codeCancelled, "request cancelled", nil)
	}
	if err := os.WriteFile(a.authFile, []byte("signed-in\n"), 0o600); err != nil {
		return nil, rpcErr(codeInternalError, "could not write the auth file: "+err.Error(), nil)
	}
	return nil, nil
}

// onLogout ends the simulated sign-in by removing the auth file; a missing
// file is already signed out.
func (a *Agent) onLogout() (any, *rpcError) {
	if err := os.Remove(a.authFile); err != nil && !os.IsNotExist(err) {
		return nil, rpcErr(codeInternalError, "could not remove the auth file: "+err.Error(), nil)
	}
	return nil, nil
}

func (a *Agent) onSessionNew(ctx context.Context, params json.RawMessage) (any, *rpcError) {
	var p sessionNewParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, rpcErr(codeInvalidParams, "invalid session/new params: "+err.Error(), nil)
	}
	if p.Cwd == "" {
		return nil, rpcErr(codeInvalidParams, "session/new requires cwd", nil)
	}
	if err := a.refuseSignedOut(); err != nil {
		return nil, err
	}
	model := ""
	if len(a.models) > 0 {
		model = a.models[0]
	}
	sess := &acpSession{
		id:         a.ids.New("acp-"),
		cwd:        p.Cwd,
		dirs:       append([]string(nil), p.AdditionalDirectories...),
		model:      model,
		effort:     "medium",
		allowRules: make(map[string]bool),
		turn:       make(chan struct{}, 1),
	}
	result := a.openSession(ctx, sess, p.MCPServers)
	result["sessionId"] = sess.id
	a.logger.Info("acp: session created", "session", sess.id, "cwd", sess.cwd)
	return result, nil
}

// refuseSignedOut is the sign-in check of the methods that open a session.
func (a *Agent) refuseSignedOut() *rpcError {
	// The file is checked every time, so a sign-in or sign-out by another
	// process is seen without an agent restart. The AUTH_STATUS and AUTH_EMPTY
	// simulations instead let the session open signed out — the refusal then
	// moves to session/prompt.
	if !a.authStatus && !a.authEmpty && a.signedOut() {
		return rpcErr(codeAuthRequired, "authentication required", nil)
	}
	return nil
}

// openSession connects a session's MCP servers, makes it active, and returns
// the state that session/new, session/load, and session/resume answer with.
func (a *Agent) openSession(ctx context.Context, sess *acpSession, servers []json.RawMessage) map[string]any {
	mode := sess.mode
	if mode == "" {
		mode = modeDefault
	}
	result := map[string]any{
		"modes": sessionModes{CurrentModeID: mode, AvailableModes: availableModes()},
	}
	if opts := a.configOptions(sess); len(opts) > 0 {
		result["configOptions"] = opts
	}
	if a.cfg.Providers.ACP.MCPEnabled() {
		reports := a.connectFromSession(ctx, sess, servers)
		if len(reports) > 0 {
			result["_meta"] = map[string]any{"fakeagents": map[string]any{"mcp": reports}}
		}
	}
	a.mu.Lock()
	a.rooms[sess.id] = sess
	a.mu.Unlock()
	return result
}

// lookup returns an active session or the ACP not-found error.
func (a *Agent) lookup(sessionID string) (*acpSession, *rpcError) {
	a.mu.Lock()
	sess, ok := a.rooms[sessionID]
	a.mu.Unlock()
	if !ok {
		return nil, sessionNotFound(sessionID)
	}
	return sess, nil
}

// cancelSession cancels the in-flight prompt turn of a session, if any. after
// holds the cancel back so the turn keeps streaming meanwhile, as a slow agent
// does before it stops.
func (a *Agent) cancelSession(sessionID string, after time.Duration) {
	a.mu.Lock()
	cancel := a.cancels[sessionID]
	a.mu.Unlock()
	if cancel == nil {
		return
	}
	if after > 0 {
		time.AfterFunc(after, cancel)
		return
	}
	cancel()
}

// onSessionSetMode switches one session's ACP mode. The choice is
// per-session state: it changes which tool calls ask permission, never what
// the simulated tools do.
func (a *Agent) onSessionSetMode(params json.RawMessage) (any, *rpcError) {
	var p setModeParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, rpcErr(codeInvalidParams, "invalid session/set_mode params: "+err.Error(), nil)
	}
	if !validMode(p.ModeID) {
		return nil, rpcErr(codeInvalidParams, "unknown session mode: "+p.ModeID, nil)
	}
	sess, notFound := a.lookup(p.SessionID)
	if notFound != nil {
		return nil, notFound
	}
	a.mu.Lock()
	sess.mode = p.ModeID
	a.mu.Unlock()
	a.keepState(sess)
	a.logger.Info("acp: session mode set", "session", sess.id, "mode", p.ModeID)
	a.conn.notify(methodSessionUpdate, sessionUpdate{
		SessionID: sess.id,
		Update: map[string]any{
			"sessionUpdate": updateCurrentMode,
			"currentModeId": p.ModeID,
		},
	})
	return map[string]any{}, nil
}

// configOptions renders the session config options: the "model" select
// FAKEAGENTS_ACP_MODELS populated, and reasoning_effort when
// FAKEAGENTS_ACP_EFFORT is set.
func (a *Agent) configOptions(sess *acpSession) []any {
	var out []any
	if len(a.models) > 0 && !(a.authEmpty && a.signedOut()) {
		opts := make([]any, 0, len(a.models))
		for _, m := range a.models {
			opts = append(opts, map[string]any{"value": m, "name": m})
		}
		out = append(out, map[string]any{
			"id":           "model",
			"name":         "Model",
			"category":     "model",
			"type":         "select",
			"currentValue": sess.model,
			"options":      opts,
		})
	}
	if a.effort {
		out = append(out, map[string]any{
			"id":           "reasoning_effort",
			"name":         "Reasoning effort",
			"category":     "thought_level",
			"type":         "select",
			"currentValue": sess.effort,
			"options": []any{
				map[string]any{"value": "medium", "name": "Medium"},
				map[string]any{"value": "xhigh", "name": "Extra High"},
			},
		})
	}
	return out
}

// onSessionSetConfigOption switches a session's model config option. Only
// "model" exists and only the advertised ids are accepted; the choice is
// reported back, never applied to the simulated turns.
func (a *Agent) onSessionSetConfigOption(params json.RawMessage) (any, *rpcError) {
	var p struct {
		SessionID string `json:"sessionId"`
		ConfigID  string `json:"configId"`
		Value     any    `json:"value"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, rpcErr(codeInvalidParams, "invalid session/set_config_option params: "+err.Error(), nil)
	}
	sess, notFound := a.lookup(p.SessionID)
	if notFound != nil {
		return nil, notFound
	}
	value, ok := p.Value.(string)
	if !ok {
		return nil, rpcErr(codeInvalidParams, "unknown model \""+fmt.Sprintf("%v", p.Value)+"\"", nil)
	}
	switch p.ConfigID {
	case "model":
		if !slices.Contains(a.models, value) {
			return nil, rpcErr(codeInvalidParams, "unknown model \""+value+"\"", nil)
		}
		a.mu.Lock()
		sess.model = value
		a.mu.Unlock()
		a.logger.Info("acp: session model set", "session", sess.id, "model", value)
	case "reasoning_effort":
		if !a.effort {
			return nil, rpcErr(codeInvalidParams, `unknown config option "`+p.ConfigID+`"`, nil)
		}
		if value != "medium" && value != "xhigh" {
			return nil, rpcErr(codeInvalidParams, "unknown reasoning_effort \""+value+"\"", nil)
		}
		a.mu.Lock()
		sess.effort = value
		a.mu.Unlock()
		a.logger.Info("acp: session effort set", "session", sess.id, "effort", value)
	default:
		return nil, rpcErr(codeInvalidParams, `unknown config option "`+p.ConfigID+`"`, nil)
	}
	a.keepState(sess)
	return map[string]any{"configOptions": a.configOptions(sess)}, nil
}

func (a *Agent) onSessionClose(params json.RawMessage) (any, *rpcError) {
	var p sessionIDParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, rpcErr(codeInvalidParams, "invalid session/close params: "+err.Error(), nil)
	}
	sess, notFound := a.lookup(p.SessionID)
	if notFound != nil {
		return nil, notFound
	}
	a.cancelSession(p.SessionID, 0)
	a.mu.Lock()
	delete(a.rooms, p.SessionID)
	a.mu.Unlock()
	// MCP connections belong to the session; closing it ends them too.
	sess.closeMCP()
	return nil, nil
}

func (a *Agent) onSessionDelete(params json.RawMessage) (any, *rpcError) {
	// Without kept sessions, delete is close by another name.
	if a.store == nil {
		return a.onSessionClose(params)
	}
	var p sessionIDParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, rpcErr(codeInvalidParams, "invalid session/delete params: "+err.Error(), nil)
	}
	_, notOpen := a.onSessionClose(params)
	kept, err := a.store.remove(p.SessionID)
	if err != nil {
		return nil, rpcErrInternal("could not delete the session: " + err.Error())
	}
	if notOpen != nil && !kept {
		return nil, notOpen
	}
	return nil, nil
}
