package acp_test

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jahrulnr/fakeagents/internal/config"
	"github.com/jahrulnr/fakeagents/internal/duration"
)

func keepIn(dir string, mutate func(*config.ACPSessions)) func(*config.Config) {
	return func(cfg *config.Config) {
		read := true
		cfg.Providers.ACP.Permission = "never"
		cfg.Providers.ACP.Sessions.Dir = dir
		cfg.Providers.ACP.Sessions.Read = &read
		if mutate != nil {
			mutate(&cfg.Providers.ACP.Sessions)
		}
	}
}

// keeper is a fresh agent process over the same folder.
func keeper(t *testing.T, dir string, mutate func(*config.ACPSessions)) *harness {
	t.Helper()
	h := newHarness(t, keepIn(dir, mutate))
	h.initialize(t, map[string]any{"session": map[string]any{"cursors": map[string]any{}}})
	return h
}

func (h *harness) must(t *testing.T, method string, params any) (map[string]any, []*rpc) {
	t.Helper()
	res, notes := h.client.call(t, method, params)
	if res.Error != nil {
		t.Fatalf("%s: %+v", method, res.Error)
	}
	var out map[string]any
	_ = json.Unmarshal(res.Result, &out)
	return out, notes
}

func (h *harness) refused(t *testing.T, method string, params any, code int, says string) {
	t.Helper()
	res, notes := h.client.call(t, method, params)
	if res.Error == nil || res.Error.Code != code || !strings.Contains(res.Error.Message+string(res.Error.Data), says) {
		t.Fatalf("%s = %+v %s, want %d %q", method, res.Error, res.Result, code, says)
	}
	if n := len(updatesOf(notes)); n != 0 {
		t.Fatalf("%s was refused but replayed %d updates", method, n)
	}
}

func (h *harness) listed(t *testing.T, params map[string]any) (ids []string, pages int) {
	t.Helper()
	for {
		page, _ := h.must(t, "session/list", params)
		pages++
		for _, s := range page["sessions"].([]any) {
			ids = append(ids, s.(map[string]any)["sessionId"].(string))
		}
		next, _ := page["nextCursor"].(string)
		if next == "" {
			return ids, pages
		}
		if pages > 100 {
			t.Fatal("the list does not end")
		}
		params = map[string]any{"cursor": next, "cwd": params["cwd"]}
	}
}

func said(updates []map[string]any, kind string) string {
	var b strings.Builder
	for _, u := range updates {
		if u["sessionUpdate"] == kind {
			b.WriteString(u["content"].(map[string]any)["text"].(string))
		}
	}
	return b.String()
}

func opens(id string) map[string]any {
	return map[string]any{"sessionId": id, "cwd": "/tmp/work", "mcpServers": []any{}}
}

func writeSession(t *testing.T, dir, id string, lines ...string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, id+".jsonl"), []byte(strings.Join(lines, "\n")), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestSessionsAreOffByDefault(t *testing.T) {
	h := newHarness(t, nil)
	init, _ := h.must(t, "initialize", map[string]any{"protocolVersion": 1})
	caps := init["agentCapabilities"].(map[string]any)
	ways := caps["sessionCapabilities"].(map[string]any)
	if caps["loadSession"] != false || ways["list"] != nil || ways["resume"] != nil || init["_meta"] != nil {
		t.Fatalf("the default agent offers kept sessions: %v", init)
	}
	for _, method := range []string{"session/list", "session/load", "session/resume", "_session/read"} {
		h.refused(t, method, opens("acp-x"), -32601, "not implemented")
	}
	id := h.newSession(t)
	if _, notes := h.prompt(t, id, "hi", nil); slices.Contains(kindsOf(updatesOf(notes)), "session_info_update") {
		t.Fatal("the default agent announces a title")
	}
}

// What one process did, the next one lists, replays, and goes on with.
func TestSessionSurvivesItsProcess(t *testing.T) {
	dir := t.TempDir()
	first := keeper(t, dir, nil)
	first.newSession(t) // never prompted, so never listed
	id := first.newSession(t)
	first.must(t, "session/set_mode", map[string]any{"sessionId": id, "modeId": "bypass"})
	res, notes := first.prompt(t, id, "Fix the\n  rounding", map[string]any{"fakeagents": map[string]any{"scenario": "agentic"}})
	if res.Error != nil {
		t.Fatal(res.Error)
	}
	live := updatesOf(notes)
	if info := live[len(live)-1]; info["sessionUpdate"] != "session_info_update" || info["title"] != "Fix the rounding" {
		t.Fatalf("no title after the first turn: %v", info)
	}
	_ = first.stdin.Close()
	<-first.done

	next := keeper(t, dir, nil)
	page, _ := next.must(t, "session/list", map[string]any{})
	list := page["sessions"].([]any)
	if len(list) != 1 {
		t.Fatalf("sessions = %v", list)
	}
	entry := list[0].(map[string]any)
	if entry["sessionId"] != id || entry["cwd"] != "/tmp/work" || entry["title"] != "Fix the rounding" || entry["updatedAt"] != "2026-01-01T00:00:00Z" {
		t.Fatalf("entry = %v", entry)
	}

	loaded, notes := next.must(t, "session/load", opens(id))
	if mode := loaded["modes"].(map[string]any)["currentModeId"]; mode != "bypass" {
		t.Errorf("mode = %v", mode)
	}
	replay := updatesOf(notes)
	if got := said(replay, "user_message_chunk"); got != "Fix the\n  rounding" {
		t.Errorf("user said %q", got)
	}
	if got, want := said(replay, "agent_message_chunk"), said(live, "agent_message_chunk"); got != want || got == "" {
		t.Errorf("agent said %q, live %q", got, want)
	}
	calls := func(updates []map[string]any) (ids []string, last map[string]any) {
		for _, u := range updates {
			if u["sessionUpdate"] == "tool_call" {
				ids = append(ids, u["toolCallId"].(string))
			}
			if u["sessionUpdate"] == "tool_call_update" {
				last = u
			}
		}
		return ids, last
	}
	ids, result := calls(replay)
	liveIDs, liveResult := calls(live)
	a, _ := json.Marshal(result)
	b, _ := json.Marshal(liveResult)
	if len(ids) == 0 || !slices.Equal(ids, liveIDs) || string(a) != string(b) {
		t.Errorf("calls %v with %s, live %v with %s", ids, a, liveIDs, b)
	}

	if res, _ := next.prompt(t, id, "and the tests", nil); res.Error != nil {
		t.Fatal(res.Error)
	}
	third := keeper(t, dir, nil)
	_, notes = third.must(t, "session/resume", opens(id))
	if n := len(updatesOf(notes)); n != 0 {
		t.Errorf("resume replayed %d updates", n)
	}
	_, notes = third.must(t, "session/load", opens(id))
	if got := said(updatesOf(notes), "user_message_chunk"); got != "Fix the\n  roundingand the tests" {
		t.Errorf("after the second turn the user said %q", got)
	}

	third.must(t, "session/delete", map[string]any{"sessionId": id})
	if ids, _ := third.listed(t, map[string]any{}); len(ids) != 0 {
		t.Errorf("still listed: %v", ids)
	}
	third.refused(t, "session/load", opens(id), -32002, "not found")
}

// A restored session answers the next prompt as the one that never ended does:
// the engine counts the same turn and the same history.
func TestRestoredSessionRemembers(t *testing.T) {
	dir := t.TempDir()
	h := keeper(t, dir, nil)
	id := h.newSession(t)
	h.prompt(t, id, "one", map[string]any{"fakeagents": map[string]any{"scenario": "agentic"}})
	kept, err := os.ReadFile(filepath.Join(dir, id+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	stayed, _ := h.prompt(t, id, "two", nil)
	if err := os.WriteFile(filepath.Join(dir, id+".jsonl"), kept, 0o600); err != nil {
		t.Fatal(err)
	}
	next := keeper(t, dir, nil)
	next.must(t, "session/resume", opens(id))
	restored, _ := next.prompt(t, id, "two", nil)
	if string(stayed.Result) != string(restored.Result) || !strings.Contains(string(stayed.Result), `"turn":`) || strings.Contains(string(stayed.Result), `"turn":0`) {
		t.Errorf("the restored session answers %s, the one that stayed %s", restored.Result, stayed.Result)
	}
}

func TestSessionListHabits(t *testing.T) {
	dir := t.TempDir()
	for _, s := range [][3]string{{"a", "/one", "2026-01-03"}, {"b", "/two", "2026-01-05"}, {"c", "/one", "2026-01-04"}, {"d", "/two", "2026-01-01"}, {"e", "/two", "2026-01-02"}} {
		writeSession(t, dir, s[0], `{"type":"session","sessionId":"`+s[0]+`","cwd":"`+s[1]+`","updatedAt":"`+s[2]+`T00:00:00Z"}`)
	}
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name   string
		mutate func(*config.ACPSessions)
		cwd    string
		want   string
		pages  int
	}{
		{"newest first", nil, "", "bcaed", 1},
		{"pages", func(s *config.ACPSessions) { s.PageSize = 2 }, "", "bcaed", 3},
		{"oldest first", func(s *config.ACPSessions) { s.Order = "oldest" }, "", "deacb", 1},
		{"by folder", func(s *config.ACPSessions) { s.PageSize = 1 }, "/one", "ca", 2},
		{"filter after paging", func(s *config.ACPSessions) { s.PageSize, s.CwdFilter = 1, "late" }, "/one", "ca", 5},
		{"filter ignored", func(s *config.ACPSessions) { s.CwdFilter = "ignore" }, "/one", "bcaed", 1},
		{"filter required", func(s *config.ACPSessions) { s.CwdFilter = "required" }, "", "", 1},
		{"empty pages first", func(s *config.ACPSessions) { s.EmptyPages = 2 }, "", "bcaed", 3},
	} {
		t.Run(test.name, func(t *testing.T) {
			ids, pages := keeper(t, dir, test.mutate).listed(t, map[string]any{"cwd": test.cwd})
			if got := strings.Join(ids, ""); got != test.want || pages != test.pages {
				t.Errorf("listed %q in %d pages, want %q in %d", got, pages, test.want, test.pages)
			}
		})
	}
	ids, _ := keeper(t, dir, func(s *config.ACPSessions) { s.Order = "shuffled" }).listed(t, map[string]any{})
	got := strings.Join(ids, "")
	slices.Sort(ids)
	if strings.Join(ids, "") != "abcde" || got == "bcaed" || got == "deacb" {
		t.Errorf("shuffled = %q", got)
	}
	keeper(t, dir, nil).refused(t, "session/list", map[string]any{"cursor": "nonsense"}, -32602, "cursor")
}

func TestGeneratedSessions(t *testing.T) {
	h := keeper(t, t.TempDir(), func(s *config.ACPSessions) { s.Generated, s.ListDelay = 120, duration.Duration(time.Hour) })
	ids, pages := h.listed(t, map[string]any{})
	if len(ids) != 120 || pages != 3 || ids[0] != "acp-generated-000001" {
		t.Fatalf("%d sessions in %d pages from %s", len(ids), pages, ids[0])
	}
	_, notes := h.must(t, "session/load", opens(ids[7]))
	if got := said(updatesOf(notes), "agent_message_chunk"); got != "Generated answer 8" {
		t.Errorf("replay = %q", got)
	}
	// Going on with one writes it down whole.
	if res, _ := h.prompt(t, ids[7], "more", nil); res.Error != nil {
		t.Fatal(res.Error)
	}
	_, notes = h.must(t, "session/load", opens(ids[7]))
	if got := said(updatesOf(notes), "user_message_chunk"); got != "Generated question 8more" {
		t.Errorf("after a prompt the user said %q", got)
	}
}

func TestReplayHabits(t *testing.T) {
	dir := t.TempDir()
	writeSession(t, dir, "old",
		`{"type":"session","sessionId":"old","cwd":"/tmp/work"}`,
		`{"type":"update","update":{"sessionUpdate":"user_message_chunk","messageId":"1","content":{"type":"text","text":"one"}}}`,
		`{"type":"update","update":{"sessionUpdate":"plan","entries":[{"content":"look","priority":"high","status":"completed"}]}}`,
		`{"type":"update","update":{"sessionUpdate":"agent_message_chunk","messageId":"2","content":{"type":"text","text":"first"}}}`)

	t.Run("whole before the answer", func(t *testing.T) {
		_, notes := keeper(t, dir, nil).must(t, "session/load", opens("old"))
		if got := strings.Join(kindsOf(updatesOf(notes)), " "); got != "user_message_chunk plan agent_message_chunk" {
			t.Errorf("replay = %s", got)
		}
	})
	t.Run("after the answer", func(t *testing.T) {
		h := keeper(t, dir, func(s *config.ACPSessions) { s.Replay = "after" })
		h.raw(t, "session/load", opens("old"), func(answered bool, n int) bool {
			if n > 0 && !answered {
				t.Error("an update came before the answer")
			}
			return answered && n == 3
		})
	})
	t.Run("cut short", func(t *testing.T) {
		_, notes := keeper(t, dir, func(s *config.ACPSessions) { s.ReplayLimit = 2 }).must(t, "session/load", opens("old"))
		if n := len(updatesOf(notes)); n != 2 {
			t.Errorf("replayed %d updates", n)
		}
	})
	t.Run("connection lost", func(t *testing.T) {
		h := keeper(t, dir, func(s *config.ACPSessions) { s.ReplayDisconnect = 1 })
		res, notes := h.client.call(t, "session/load", opens("old"))
		if res != eofSentinel || len(updatesOf(notes)) != 1 {
			t.Errorf("load = %+v after %d updates", res.Error, len(updatesOf(notes)))
		}
		<-h.done
	})
	t.Run("refused", func(t *testing.T) {
		h := keeper(t, dir, func(s *config.ACPSessions) { s.Errors = map[string]string{"load": "the session is locked"} })
		h.refused(t, "session/load", opens("old"), -32603, "locked")
		h.must(t, "session/resume", opens("old"))
	})
	t.Run("another folder", func(t *testing.T) {
		elsewhere := opens("old")
		elsewhere["cwd"] = "/elsewhere"
		keeper(t, dir, nil).must(t, "session/load", elsewhere)
		keeper(t, dir, func(s *config.ACPSessions) { s.StrictCwd = true }).refused(t, "session/load", elsewhere, -32002, "not found")
	})
	t.Run("switched off", func(t *testing.T) {
		off := false
		h := newHarness(t, keepIn(dir, func(s *config.ACPSessions) { s.List, s.Load, s.Resume, s.Read = &off, &off, &off, &off }))
		init, _ := h.must(t, "initialize", map[string]any{"protocolVersion": 1})
		caps := init["agentCapabilities"].(map[string]any)
		if caps["loadSession"] != false || len(caps["sessionCapabilities"].(map[string]any)) != 3 {
			t.Errorf("caps = %v", caps)
		}
		h.refused(t, "session/list", map[string]any{}, -32601, "not implemented")
	})
	t.Run("outside the folder", func(t *testing.T) {
		keeper(t, filepath.Join(dir, "sub"), nil).refused(t, "session/load", opens("../old"), -32002, "not found")
	})
}

// raw sends one request and shows each frame's effect to until, in the order
// the agent wrote them.
func (h *harness) raw(t *testing.T, method string, params any, until func(answered bool, updates int) bool) {
	t.Helper()
	answered := make(chan struct{})
	h.client.mu.Lock()
	base := len(h.client.notes)
	h.client.pending[`"raw"`] = make(chan *rpc, 1)
	got := h.client.pending[`"raw"`]
	h.client.mu.Unlock()
	_ = h.client.send(map[string]any{"jsonrpc": "2.0", "id": "raw", "method": method, "params": params})
	done := false
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		h.client.mu.Lock()
		n := len(h.client.notes) - base
		if !done && len(got) > 0 {
			done = true
			close(answered)
		}
		h.client.mu.Unlock()
		if until(done, n) {
			return
		}
	}
	t.Fatalf("%s never got there", method)
}

func TestBrokenHistory(t *testing.T) {
	dir := t.TempDir()
	head := `{"type":"session","sessionId":"x","cwd":"/tmp/work","title":"kept"}`
	user := `{"type":"update","update":{"sessionUpdate":"user_message_chunk","messageId":"1","content":{"type":"text","text":"one"}}}`
	writeSession(t, dir, "cut", head, user, `{"type":"update","upd`)
	writeSession(t, dir, "broken", head, `{"type":`, user)
	h := keeper(t, dir, nil)
	if ids, _ := h.listed(t, map[string]any{}); len(ids) != 2 {
		t.Errorf("listed %v", ids)
	}
	for _, method := range []string{"session/load", "session/resume", "_session/read"} {
		h.refused(t, method, opens("broken"), -32603, "history_read_failed")
	}
	// A writer killed in its last line leaves a session that goes on.
	_, notes := h.must(t, "session/load", opens("cut"))
	if n := len(updatesOf(notes)); n != 1 {
		t.Errorf("replayed %d updates", n)
	}
	if res, _ := h.prompt(t, "cut", "two", nil); res.Error != nil {
		t.Fatal(res.Error)
	}
	_, notes = keeper(t, dir, nil).must(t, "session/load", opens("cut"))
	if got := said(updatesOf(notes), "user_message_chunk"); got != "onetwo" {
		t.Errorf("the user said %q", got)
	}
}

func TestSessionRead(t *testing.T) {
	dir := t.TempDir()
	writer := keeper(t, dir, nil)
	id := writer.newSession(t)
	writer.prompt(t, id, "one", nil)
	from := func(kind, cursor string) map[string]any {
		return map[string]any{"sessionId": id, "replayFrom": map[string]any{"type": kind, "cursorId": cursor}}
	}
	writer.refused(t, "_session/read", from("start", ""), -32600, "session_already_open")

	reader := keeper(t, dir, nil)
	res, notes := reader.must(t, "_session/read", from("start", ""))
	updates := updatesOf(notes)
	cursor, _ := res["cursorId"].(string)
	last := updates[len(updates)-1]
	if cursor == "" || last["cursorId"] != cursor || last["anchor"].(map[string]any)["type"] != "agent_message" {
		t.Fatalf("result %v, last update %v", res, last)
	}
	again, notes := reader.must(t, "_session/read", from("cursor", cursor))
	if again["cursorId"] != cursor || len(updatesOf(notes)) != 1 {
		t.Errorf("an unchanged session read %v with %d updates", again, len(updatesOf(notes)))
	}
	writer.prompt(t, id, "two", nil)
	res, notes = reader.must(t, "_session/read", from("cursor", cursor))
	if got := said(updatesOf(notes), "user_message_chunk"); got != "two" || res["cursorId"] == cursor {
		t.Errorf("the cursor read gave %q and %v", got, res)
	}
	reader.refused(t, "_session/read", from("cursor", strings.Replace(cursor, "read:v1:", "read:v1:9", 1)), -32602, "invalid_cursor")
	reader.refused(t, "_session/read", map[string]any{"sessionId": "acp-none"}, -32002, "not found")
	reader.refused(t, "_session/read", map[string]any{"sessionId": id, "filters": map[string]any{"subagents": "status"}}, -32602, "unsupported_filter")

	// A client that takes no cursors gets the replay alone.
	plain := newHarness(t, keepIn(dir, nil))
	plain.initialize(t, map[string]any{})
	res, notes = plain.must(t, "_session/read", from("start", ""))
	if len(res) != 0 || slices.Contains(kindsOf(updatesOf(notes)), "cursor_update") {
		t.Errorf("result %v, updates %v", res, kindsOf(updatesOf(notes)))
	}
}

// The client goes away in the middle of a turn, one way or the other, and the
// next process finds the whole turn.
func TestTurnFinishesAfterDisconnect(t *testing.T) {
	for _, way := range []string{"the client dies", "the connection drops"} {
		t.Run(way, func(t *testing.T) {
			dir := t.TempDir()
			h := keeper(t, dir, func(s *config.ACPSessions) { s.FinishAfterDisconnect = true })
			id := h.newSession(t)
			name := "agentic"
			if way == "the connection drops" {
				name = "mid-stream-abort"
			} else {
				// The first tool call waits for a client that is gone.
				h.must(t, "session/set_mode", map[string]any{"sessionId": id, "modeId": "ask"})
				h.client.onInvoke = func(*client, *rpc) { _ = h.out.Close(); _ = h.stdin.Close() }
			}
			h.client.call(t, "session/prompt", map[string]any{
				"sessionId": id,
				"prompt":    []any{map[string]any{"type": "text", "text": "go"}},
				"_meta":     map[string]any{"fakeagents": map[string]any{"scenario": name}},
			})
			select {
			case <-h.done:
			case <-time.After(5 * time.Second):
				t.Fatal("the agent did not end after its turn")
			}
			_, notes := keeper(t, dir, nil).must(t, "session/load", opens(id))
			updates := updatesOf(notes)
			last := updates[len(updates)-1]
			if last["sessionUpdate"] != "agent_message_chunk" || said(updates, "agent_message_chunk") == "" {
				t.Errorf("the turn is not finished: %v", kindsOf(updates))
			}
			if way == "the client dies" && !strings.Contains(mustJSON(updates), "permission request failed") {
				t.Errorf("no call was refused: %s", mustJSON(updates))
			}
		})
	}
}

// Without finish_after_disconnect, a lost client ends the turn, and the record
// stops where the turn did.
func TestTurnEndsWithItsClient(t *testing.T) {
	dir := t.TempDir()
	h := keeper(t, dir, nil)
	id := h.newSession(t)
	h.prompt(t, id, "go", map[string]any{"fakeagents": map[string]any{"scenario": "mid-stream-abort"}})
	<-h.done
	_, notes := keeper(t, dir, nil).must(t, "session/load", opens(id))
	full := newHarness(t, nil)
	full.initialize(t, map[string]any{})
	_, whole := full.prompt(t, full.newSession(t), "go", nil)
	got, want := said(updatesOf(notes), "agent_message_chunk"), said(updatesOf(whole), "agent_message_chunk")
	if got == "" || got == want || !strings.HasPrefix(want, got) {
		t.Errorf("kept %q of %q", got, want)
	}
}

func mustJSON(v any) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}

// Closing a real stdin does not interrupt a read of it, so an aborted agent
// must not wait for its input: its client would see the connection stay open.
func TestAbortEndsAgentOnBlockingInput(t *testing.T) {
	h := newHarnessOn(t, nil, func(in io.ReadCloser) io.Reader { return struct{ io.Reader }{in} })
	h.initialize(t, map[string]any{})
	id := h.newSession(t)
	if res, _ := h.prompt(t, id, "go", map[string]any{"fakeagents": map[string]any{"scenario": "mid-stream-abort"}}); res != eofSentinel {
		t.Fatalf("prompt = %+v", res)
	}
	select {
	case <-h.done:
	case <-time.After(5 * time.Second):
		t.Fatal("the agent waits for its input")
	}
}
