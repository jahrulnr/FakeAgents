---
name: fakeagents
description: Run and drive FakeAgents, a fake OpenAI, Anthropic, OpenRouter, and ACP upstream that answers deterministically and never calls a real model. Use when a test, demo, or live proof needs an AI provider without spending tokens, or when you must reproduce a provider failure such as a 429, a billing error, an overload, a dropped stream, a refusal, or a malformed tool call.
---

# FakeAgents

FakeAgents speaks the real provider wire formats on a local port. Point the app under test at it instead of the real provider, choose what it should answer, then read back what the app sent.

## Test loop

1. `start` an instance. It picks a free port and returns `url`, `openai_base_url`, `anthropic_base_url`, `openrouter_base_url`, and `log`.
2. Put the matching base URL in the app under test. Any API key works unless the config turns `auth` on.
3. Send traffic through the app. Choose the answer with a scenario (below).
4. `inspect` with `what: "requests"` to see what the app sent and which scenario answered.
5. `stop` the instance. This also deletes the log that `start` made, so read `log` first if you need it.

An instance lives only as long as this MCP server. When the app must keep its upstream after your session, run `fakeagents serve -c <file> --port <port>` as a normal process and pass its `url` to the tools.

Always pass `url` when other agents may use the same MCP server. Never stop or reset an instance you did not start.

## Choosing the answer

Any one of these selects a scenario, strongest first:

| Way | How |
|---|---|
| Request header | `X-FakeAgents-Scenario: billing` |
| Prompt text | `[[fakeagents:billing]]` anywhere in the last user message. It is removed before the answer is rendered. |
| Whole instance | `start` with `scenario: "billing"` |
| Automatic | a scenario in the config file whose `match` fits the request |

An unknown name answers `400 scenario_not_found`. Get the real list from `inspect` with `what: "scenarios"`.

Built in: `thinking`, `tool-call`, `agentic`, `tool-error`, `steering`, `billing`, `rate-limit`, `overloaded`, `server-error`, `auth-error`, `context-length`, `slow`, `fast`, `empty`, `truncated`, `refusal`, `mid-stream-error`, `mid-stream-abort`, `unicode`, `json`, `long`.

## Scripting your own

Write a JSON or YAML file, check it with `validate`, then pass its absolute path to `start` as `config`. It is merged over the defaults and adds to the built-in scenarios.

```json
{
  "scenarios": [
    {
      "name": "read-then-answer",
      "match": {"user_regex": "(?i)read the file"},
      "respond": {
        "steps": [
          {"tool_calls": [{"name": "read_file", "arguments": {"path": "README.md"}}]},
          {"text": "Done: {{ .LastToolResult }}"}
        ]
      }
    }
  ]
}
```

- A scenario with no `match` runs only when it is named. It never takes over normal traffic.
- `steps` advance with the number of assistant tool-call turns in the request, so each tool result moves to the next step.
- Tool names must be the names the app really declares. Set `debug.record_tools: true` in the config and read `inspect` `requests` to see them.

## Traps

- A real agent harness executes the tool calls FakeAgents returns. Use harmless commands and a disposable folder.
- `/v1/models` serves both providers. It answers in Anthropic format when the request has `x-api-key` or `anthropic-version`.
- Simulated latency is off in instances made by `start`. Set `latency: true` to test timing, or use the `slow` scenario.
- Turn counters belong to a session. Send a stable `x-fakeagents-session` header per conversation, and `reset` between test cases.

## ACP agent

`fakeagents acp -c <file>` is a fake ACP agent on stdio. Register that command as the agent in the app under test. The same scenarios work through `[[fakeagents:<name>]]` in the prompt. The MCP tools do not start or inspect it.

To test a client that lists, imports, or resumes old sessions, set `providers.acp.sessions.dir`. Every session then becomes a file there that the next agent process can list and load, and you can write such files yourself. `finish_after_disconnect: true` lets a turn finish after the client was killed. Other keys copy the habits of real agents: a replay that arrives late, empty pages, a refused load, a slow or unsorted list. See "Kept sessions" in `providers.md`.

## When the tools are missing

The plugin needs the `fakeagents` program on `PATH`:

```sh
go install github.com/jahrulnr/fakeagents/cmd/fakeagents@latest
```

Then restart the plugin. Without the tools, run `fakeagents serve` and use the same routes with `curl`, for example `GET /_fakeagents/requests`.

## Full contract

Read the file you need from `${CLAUDE_PLUGIN_ROOT}/docs/` (`../../docs/` from this file). Do not clone the repository.

| File | Read it for |
|---|---|
| `scenarios.md` | every `match` and `respond` field, error presets, stream faults, steps |
| `configuration.md` | every config key, environment variables, flags |
| `providers.md` | wire details for OpenAI, Anthropic, OpenRouter media, and ACP |
| `dialects.md` | Venice, xAI, DeepInfra, MiniMax, and the other providers under `/dialects/{name}` |
| `templates.md` | template data and functions for answer text |
| `testing-recipes.md` | complete examples, including Codex, Claude Code, and OpenCode |
