package cli_test

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jahrulnr/fakeagents/internal/cli"
)

// TestMain lets a test run this binary as the fakeagents program.
func TestMain(m *testing.M) {
	if os.Getenv("FAKEAGENTS_TEST_RUN") == "1" {
		os.Exit(cli.Run(os.Args[1:]))
	}
	os.Exit(m.Run())
}

// A client that is killed takes both pipes with it. The agent process has to
// live through writing to them, finish its turn, and only then end. Without
// the switch it ends at once, and the record stops in the middle.
func TestACPTurnAfterItsClientIsKilled(t *testing.T) {
	for _, finishes := range []bool{true, false} {
		t.Run(fmt.Sprintf("finish_after_disconnect=%v", finishes), func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "config.json")
			doc, _ := json.Marshal(map[string]any{
				"logging": map[string]any{"level": "debug"},
				"providers": map[string]any{"acp": map[string]any{
					"permission": "never",
					"sessions":   map[string]any{"dir": "kept", "finish_after_disconnect": finishes},
				}},
				"defaults": map[string]any{"latency": map[string]any{"enabled": true}},
				"scenarios": []any{map[string]any{"name": "work", "respond": map[string]any{
					"stream": map[string]any{"chunk_delay": "100ms", "chunk_size": 4},
					"steps": []any{
						map[string]any{"text": "Looking at it now.", "tool_calls": []any{map[string]any{"name": "run_command", "arguments": map[string]any{"command": "true"}}}},
						map[string]any{"text": "All done."},
					},
				}}},
			})
			if err := os.WriteFile(path, doc, 0o600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(os.Args[0], "acp", "-c", path)
			cmd.Env = append(os.Environ(), "FAKEAGENTS_TEST_RUN=1")
			in, _ := cmd.StdinPipe()
			out, _ := cmd.StdoutPipe()
			logs, _ := cmd.StderrPipe()
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			ended := make(chan struct{})
			t.Cleanup(func() { _ = cmd.Process.Kill() })

			lines := bufio.NewReader(out)
			send := func(id int, method, params string) {
				fmt.Fprintf(in, `{"jsonrpc":"2.0","id":%d,"method":%q,"params":%s}`+"\n", id, method, params)
			}
			send(1, "initialize", `{"protocolVersion":1}`)
			_, _ = lines.ReadString('\n')
			send(2, "session/new", `{"cwd":"/tmp/work","mcpServers":[]}`)
			line, _ := lines.ReadString('\n')
			var opened struct {
				Result struct {
					SessionID string `json:"sessionId"`
				} `json:"result"`
			}
			if err := json.Unmarshal([]byte(line), &opened); err != nil || opened.Result.SessionID == "" {
				t.Fatalf("session/new = %s", line)
			}
			send(3, "session/prompt", fmt.Sprintf(`{"sessionId":%q,"prompt":[{"type":"text","text":"go"}],"_meta":{"fakeagents":{"scenario":"work"}}}`, opened.Result.SessionID))
			if line, _ = lines.ReadString('\n'); !strings.Contains(line, "agent_message_chunk") {
				t.Fatalf("first update = %s", line)
			}
			_ = in.Close()
			_ = out.Close()
			_ = logs.Close()
			go func() { _, _ = cmd.Process.Wait(); close(ended) }()
			select {
			case <-ended:
			case <-time.After(20 * time.Second):
				t.Fatal("the agent still runs")
			}
			raw, err := os.ReadFile(filepath.Join(dir, "kept", opened.Result.SessionID+".jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(string(raw), "All done."); got != finishes {
				t.Errorf("finished = %v; record:\n%s", got, raw)
			}
		})
	}
}
