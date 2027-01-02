package acp

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jahrulnr/fakeagents/internal/engine"
)

// waysIn names the providers.acp.sessions switch of each method.
var waysIn = map[string]string{
	methodSessionList:   "list",
	methodSessionLoad:   "load",
	methodSessionResume: "resume",
	methodSessionRead:   "read",
}

// offers reports whether the agent advertises and answers one of the methods
// that give kept sessions back.
func (a *Agent) offers(method string) bool {
	return a.store != nil && a.cfg.Providers.ACP.Sessions.Offers(waysIn[method])
}

// finishesAlone reports whether a turn outlives the client that started it.
func (a *Agent) finishesAlone() bool {
	return a.store != nil && a.cfg.Providers.ACP.Sessions.FinishAfterDisconnect
}

// answerFirst is a result whose handler goes on after the response went out.
type answerFirst struct {
	result any
	then   func()
}

func (a *Agent) onKeptSessions(ctx context.Context, msg *rpcMessage) (any, *rpcError) {
	if refusal := a.cfg.Providers.ACP.Sessions.Errors[waysIn[msg.Method]]; refusal != "" {
		return nil, rpcErrInternal(refusal)
	}
	switch msg.Method {
	case methodSessionList:
		return a.onSessionList(ctx, msg.Params)
	case methodSessionRead:
		return a.onSessionRead(ctx, msg.Params)
	default:
		return a.onSessionRestore(ctx, msg)
	}
}

// sessionInfo is one entry of a session/list answer.
type sessionInfo struct {
	SessionID             string   `json:"sessionId"`
	Cwd                   string   `json:"cwd"`
	AdditionalDirectories []string `json:"additionalDirectories,omitempty"`
	Title                 string   `json:"title,omitempty"`
	UpdatedAt             string   `json:"updatedAt"`
}

func (a *Agent) onSessionList(ctx context.Context, params json.RawMessage) (any, *rpcError) {
	var p struct {
		Cwd    string `json:"cwd"`
		Cursor string `json:"cursor"`
	}
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, rpcErr(codeInvalidParams, "invalid session/list params: "+err.Error(), nil)
		}
	}
	opts := a.cfg.Providers.ACP.Sessions
	// A cursor counts the pages that came back empty, then the sessions.
	empty, from := 0, 0
	if p.Cursor != "" {
		raw, err := base64.RawURLEncoding.DecodeString(p.Cursor)
		if n, scanErr := fmt.Sscanf(string(raw), "page:%d:%d", &empty, &from); err != nil || scanErr != nil || n != 2 || empty < 0 || from < 0 {
			return nil, rpcErr(codeInvalidParams, "invalid cursor", nil)
		}
	}
	cursor := func(empty, from int) string {
		return base64.RawURLEncoding.EncodeToString(fmt.Appendf(nil, "page:%d:%d", empty, from))
	}
	if opts.ListDelay > 0 && a.clock.Sleep(ctx, opts.ListDelay.D()) != nil {
		return nil, rpcErr(codeCancelled, "request cancelled", nil)
	}
	if empty < opts.EmptyPages {
		return map[string]any{"sessions": []sessionInfo{}, "nextCursor": cursor(empty+1, 0)}, nil
	}

	kept, err := a.store.all(opts.Order)
	if err != nil {
		return nil, rpcErrInternal("could not list the sessions: " + err.Error())
	}
	matches := func(s *keptSession) bool {
		switch opts.CwdFilter {
		case "ignore":
			return true
		case "required":
			return s.cwd == p.Cwd
		default:
			return p.Cwd == "" || s.cwd == p.Cwd
		}
	}
	if opts.CwdFilter != "late" {
		n := 0
		for _, s := range kept {
			if matches(s) {
				kept[n] = s
				n++
			}
		}
		kept = kept[:n]
	}
	from = min(from, len(kept))
	to := min(from+opts.Page(), len(kept))
	result := map[string]any{}
	if to < len(kept) {
		result["nextCursor"] = cursor(empty, to)
	}
	sessions := []sessionInfo{}
	for _, s := range kept[from:to] {
		// With a late filter the page is cut first, so it may end up empty.
		if matches(s) {
			sessions = append(sessions, sessionInfo{
				SessionID: s.id, Cwd: s.cwd, AdditionalDirectories: s.dirs,
				Title: s.title, UpdatedAt: s.updatedAt.UTC().Format(time.RFC3339),
			})
		}
	}
	result["sessions"] = sessions
	return result, nil
}

// kept loads a session for a client, with the error it gets when it cannot.
func (a *Agent) kept(sessionID, cwd string) (*keptSession, *rpcError) {
	s, err := a.store.load(sessionID)
	switch {
	case errors.Is(err, errNotKept):
		return nil, sessionNotFound(sessionID)
	case err == nil && s.damaged != nil:
		err = s.damaged
	}
	if err != nil {
		return nil, rpcErr(codeInternalError, "could not read the session's history: "+err.Error(),
			map[string]any{"reason": "history_read_failed", "sessionId": sessionID})
	}
	if a.cfg.Providers.ACP.Sessions.StrictCwd && cwd != "" && cwd != s.cwd {
		return nil, sessionNotFound(sessionID)
	}
	return s, nil
}

// onSessionRestore answers session/load and session/resume. Both open the
// session again with the folders and MCP servers of this request; only load
// replays what was said.
func (a *Agent) onSessionRestore(ctx context.Context, msg *rpcMessage) (any, *rpcError) {
	var p struct {
		sessionIDParams
		sessionNewParams
	}
	if err := json.Unmarshal(msg.Params, &p); err != nil {
		return nil, rpcErr(codeInvalidParams, "invalid "+msg.Method+" params: "+err.Error(), nil)
	}
	if p.SessionID == "" || p.Cwd == "" {
		return nil, rpcErr(codeInvalidParams, msg.Method+" requires sessionId and cwd", nil)
	}
	if err := a.refuseSignedOut(); err != nil {
		return nil, err
	}
	a.mu.Lock()
	open, working := a.rooms[p.SessionID], a.cancels[p.SessionID] != nil
	a.mu.Unlock()
	if working {
		return nil, rpcErr(codeInvalidRequest, "the session has a turn in progress", map[string]any{"sessionId": p.SessionID})
	}
	s, rpcError := a.kept(p.SessionID, p.Cwd)
	if rpcError != nil {
		return nil, rpcError
	}
	if err := a.store.repair(s.id); err != nil {
		a.logger.Warn("acp: session file not repaired", "session", s.id, "error", err)
	}
	if open != nil {
		open.closeMCP()
	}
	sess := &acpSession{
		id:         s.id,
		cwd:        p.Cwd,
		dirs:       append([]string(nil), p.AdditionalDirectories...),
		history:    conversationOf(s.updates),
		mode:       s.state.Mode,
		model:      s.state.Model,
		effort:     s.state.Effort,
		titled:     true,
		allowRules: make(map[string]bool),
		turn:       make(chan struct{}, 1),
	}
	if sess.model == "" && len(a.models) > 0 {
		sess.model = a.models[0]
	}
	if sess.effort == "" {
		sess.effort = "medium"
	}
	// Every answer of the engine was one turn of its counter.
	turns := 0
	for _, m := range sess.history {
		if m.Role == engine.RoleAssistant {
			turns++
		}
	}
	a.engine.Continue(sessionKey(sess.id), turns)
	result := a.openSession(ctx, sess, p.MCPServers)
	a.logger.Info("acp: session restored", "session", sess.id, "method", msg.Method, "updates", len(s.updates))
	if msg.Method == methodSessionResume {
		return result, nil
	}
	if a.cfg.Providers.ACP.Sessions.Replay == "after" {
		return answerFirst{result: result, then: func() { a.replay(ctx, s.id, s.updates) }}, nil
	}
	a.replay(ctx, s.id, s.updates)
	return result, nil
}

// sessionKey is the engine's name for an ACP session.
func sessionKey(id string) string { return "acp:" + id }

// replay sends stored updates to the client, the way the configuration says a
// real agent would.
func (a *Agent) replay(ctx context.Context, sessionID string, updates []map[string]any) {
	opts := a.cfg.Providers.ACP.Sessions
	if opts.ReplayLimit > 0 && len(updates) > opts.ReplayLimit {
		updates = updates[:opts.ReplayLimit]
	}
	for i, update := range updates {
		if opts.ReplayDisconnect > 0 && i == opts.ReplayDisconnect {
			a.conn.Close()
			return
		}
		if opts.ReplayDelay > 0 && a.clock.Sleep(ctx, opts.ReplayDelay.D()) != nil {
			return
		}
		if !a.conn.notify(methodSessionUpdate, sessionUpdate{SessionID: sessionID, Update: update}) {
			return
		}
	}
}

// onSessionRead answers _session/read, the extension of the Claude and Codex
// adapters: a replay that opens nothing, so it works while another process
// goes on with the session. FakeAgents has no subagents, so it takes no filters.
func (a *Agent) onSessionRead(ctx context.Context, params json.RawMessage) (any, *rpcError) {
	var p struct {
		SessionID         string         `json:"sessionId"`
		SubagentSessionID string         `json:"subagentSessionId"`
		Cwd               string         `json:"cwd"`
		Filters           map[string]any `json:"filters"`
		ReplayFrom        *struct {
			Type     string `json:"type"`
			CursorID string `json:"cursorId"`
		} `json:"replayFrom"`
	}
	if err := json.Unmarshal(params, &p); err != nil || p.SessionID == "" {
		return nil, rpcErr(codeInvalidParams, "_session/read requires a sessionId", nil)
	}
	if p.SubagentSessionID != "" {
		return nil, rpcErr(codeInvalidParams, "FakeAgents has no subagent sessions",
			map[string]any{"reason": "subagent_read_unsupported", "subagentSessionId": p.SubagentSessionID})
	}
	if len(p.Filters) > 0 {
		var names []string
		for name := range maps.Keys(p.Filters) {
			names = append(names, name)
		}
		return nil, rpcErr(codeInvalidParams, "FakeAgents supports no read filters",
			map[string]any{"reason": "unsupported_filter", "filters": names})
	}
	if _, notOpen := a.lookup(p.SessionID); notOpen == nil {
		return nil, rpcErr(codeInvalidRequest, "the session is open on this connection",
			map[string]any{"reason": "session_already_open", "sessionId": p.SessionID})
	}
	s, rpcError := a.kept(p.SessionID, p.Cwd)
	if rpcError != nil {
		return nil, rpcError
	}
	updates := s.updates
	if p.ReplayFrom != nil {
		switch p.ReplayFrom.Type {
		case "start":
		case "cursor":
			n, ok := readPosition(s, p.ReplayFrom.CursorID)
			if !ok {
				return nil, rpcErr(codeInvalidParams, "the history changed before this cursor: read from the start",
					map[string]any{"reason": "invalid_cursor"})
			}
			updates = updates[n:]
		default:
			return nil, rpcErr(codeInvalidParams, `replayFrom.type must be "start" or "cursor"`, nil)
		}
	}
	a.replay(ctx, s.id, updates)
	anchor := anchorOf(s.updates)
	if p.ReplayFrom == nil || !a.capabilities().cursors || anchor == nil {
		return map[string]any{}, nil
	}
	cursor := readCursor(s, len(s.updates))
	a.conn.notify(methodSessionUpdate, sessionUpdate{SessionID: s.id, Update: map[string]any{
		"sessionUpdate": updateCursor,
		"cursorId":      cursor,
		"capabilities":  map[string]any{"read": map[string]any{}},
		"anchor":        anchor,
	}})
	return map[string]any{"cursorId": cursor}, nil
}

// readCursor names a position in a session's history by how many updates
// stand before it and what they say, so a rewritten history refuses it.
func readCursor(s *keptSession, n int) string {
	sum := sha256.New()
	enc := json.NewEncoder(sum)
	_ = enc.Encode(s.id)
	for _, update := range s.updates[:n] {
		_ = enc.Encode(update)
	}
	return fmt.Sprintf("read:v1:%d:%s", n, hex.EncodeToString(sum.Sum(nil))[:24])
}

func readPosition(s *keptSession, cursor string) (int, bool) {
	var n int
	if _, err := fmt.Sscanf(cursor, "read:v1:%d:", &n); err != nil || n < 0 || n > len(s.updates) {
		return 0, false
	}
	return n, readCursor(s, n) == cursor
}

// anchorOf names the last thing in the history a cursor can stand after.
func anchorOf(updates []map[string]any) map[string]any {
	for _, update := range slices.Backward(updates) {
		kind, _ := update["sessionUpdate"].(string)
		name, key := map[string]string{
			updateUserChunk:      "user_message",
			updateMessageChunk:   "agent_message",
			updateThoughtChunk:   "agent_thought",
			updateToolCall:       "tool_call",
			updateToolCallUpdate: "tool_call",
		}[kind], "messageId"
		if name == "tool_call" {
			key = "toolCallId"
		}
		if id, _ := update[key].(string); name != "" && id != "" {
			return map[string]any{"type": name, key: id, "position": "after"}
		}
	}
	return nil
}

// keep appends to a session's record. A session is first written with its
// first prompt, so one that was only opened is never listed. A failure costs
// the record, not the turn.
func (a *Agent) keep(sess *acpSession, records ...record) {
	if a.store == nil {
		return
	}
	a.mu.Lock()
	state := record{Type: recordState, Mode: sess.mode, Model: sess.model, Effort: sess.effort}
	a.mu.Unlock()
	if !a.store.has(sess.id) {
		records = append([]record{state}, records...)
	}
	head := record{Type: recordSession, SessionID: sess.id, Cwd: sess.cwd, AdditionalDirectories: sess.dirs}
	if err := a.store.append(head, records...); err != nil {
		a.logger.Error("acp: session not kept", "session", sess.id, "error", err)
	}
}

// keepState records a changed mode or option of a session that has a record.
func (a *Agent) keepState(sess *acpSession) {
	if a.store == nil || !a.store.has(sess.id) {
		return
	}
	a.mu.Lock()
	state := record{Type: recordState, Mode: sess.mode, Model: sess.model, Effort: sess.effort}
	a.mu.Unlock()
	a.keep(sess, state)
}

// keepPrompt records what the client sent, block by block as it came.
func (a *Agent) keepPrompt(sess *acpSession, params json.RawMessage) {
	if a.store == nil {
		return
	}
	var p struct {
		Prompt []map[string]any `json:"prompt"`
	}
	_ = json.Unmarshal(params, &p)
	messageID := a.ids.New("msg-")
	records := make([]record, 0, len(p.Prompt))
	for _, block := range p.Prompt {
		records = append(records, record{Type: recordUpdate, Update: map[string]any{
			"sessionUpdate": updateUserChunk, "messageId": messageID, "content": block,
		}})
	}
	a.keep(sess, records...)
}

// keepText records a whole message or thought, as far as it was said.
func (a *Agent) keepText(sess *acpSession, kind, messageID, text string) {
	if text != "" {
		a.keep(sess, record{Type: recordUpdate, Update: textUpdate(kind, messageID, text)})
	}
}

// keepToolUpdate records the start and the end of a tool call. What happens
// between is for a client that watches.
func (a *Agent) keepToolUpdate(sess *acpSession, update map[string]any) {
	status := update["status"]
	if update["sessionUpdate"] == updateToolCall ||
		(update["sessionUpdate"] == updateToolCallUpdate && (status == toolCompleted || status == toolFailed)) {
		a.keep(sess, record{Type: recordUpdate, Update: update})
	}
}

// announceTitle tells the client the title a session got from its first
// prompt, once.
func (a *Agent) announceTitle(sess *acpSession) {
	if a.store == nil || sess.titled {
		return
	}
	sess.titled = true
	s, err := a.store.load(sess.id)
	if err != nil || s.title == "" {
		return
	}
	a.conn.notify(methodSessionUpdate, sessionUpdate{SessionID: sess.id, Update: map[string]any{
		"sessionUpdate": updateSessionInfo,
		"title":         s.title,
		"updatedAt":     s.updatedAt.UTC().Format(time.RFC3339),
	}})
}

// conversationOf rebuilds the engine's view of a session from its updates, so
// a restored session goes on where it stood.
func conversationOf(updates []map[string]any) []engine.Message {
	var out []engine.Message
	names := map[string]string{}
	userID := ""
	last := func(role engine.Role) *engine.Message {
		if len(out) == 0 || out[len(out)-1].Role != role {
			out = append(out, engine.Message{Role: role})
		}
		return &out[len(out)-1]
	}
	for _, update := range updates {
		kind, _ := update["sessionUpdate"].(string)
		switch kind {
		case updateUserChunk:
			id, _ := update["messageId"].(string)
			if id == "" || id != userID {
				out = append(out, engine.Message{Role: engine.RoleUser})
			}
			userID = id
			var block contentBlock
			if raw, err := json.Marshal(update["content"]); err == nil && json.Unmarshal(raw, &block) == nil {
				m := last(engine.RoleUser)
				m.Content = strings.TrimSpace(m.Content + "\n" + flattenPrompt([]contentBlock{block}))
			}
		case updateMessageChunk:
			last(engine.RoleAssistant).Content += updateText(update)
		case updateToolCall:
			call := engine.ToolCall{}
			call.ID, _ = update["toolCallId"].(string)
			call.Name, _ = update["name"].(string)
			if call.Name == "" {
				call.Name, _ = update["title"].(string)
			}
			call.Name = strings.TrimPrefix(call.Name, "mcp__")
			if raw, err := json.Marshal(update["rawInput"]); err == nil && string(raw) != "null" {
				call.Arguments = string(raw)
			}
			names[call.ID] = call.Name
			m := last(engine.RoleAssistant)
			m.ToolCalls = append(m.ToolCalls, call)
		case updateToolCallUpdate:
			id, _ := update["toolCallId"].(string)
			if status := update["status"]; status != toolCompleted && status != toolFailed {
				continue
			}
			out = append(out, engine.Message{
				Role: engine.RoleTool, ToolResult: true, ToolCallID: id, ToolName: names[id], Content: resultText(update),
			})
		}
	}
	return out
}

// resultText is the text of a finished tool call.
func resultText(update map[string]any) string {
	var parts []string
	entries, _ := update["content"].([]any)
	for _, entry := range entries {
		if item, ok := entry.(map[string]any); ok {
			if text := updateText(item); text != "" {
				parts = append(parts, text)
			}
		}
	}
	return strings.Join(parts, "\n")
}
