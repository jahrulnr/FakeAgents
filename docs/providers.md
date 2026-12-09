# Provider fidelity

FakeAgents implements the wire formats, not the models. This page describes exactly what each surface accepts and returns so adapter code can be written against realistic fixtures.

## Model discovery

All views use the configured model IDs, limits, and capabilities. Start the sample catalog with `make build`, then run:

```bash
./bin/fakeagents serve -c configs/model-catalog.json
```

| View | Request | Behavior |
|---|---|---|
| OpenAI | `GET /v1/models` | Basic ID, owner, and creation time |
| Anthropic | `GET /v1/models` with `anthropic-version` | Newest first, with `limit`, `after_id`, and `before_id` |
| OpenRouter-style | `GET /api/v1/models` | Prices, context and output limits, modalities, and supported parameters for OpenAI-compatible models. Supports `offset`, `limit`, `supported_parameters`, and `output_modalities`. |
| Models.dev | `GET /api.json` | The `fakeagents` provider and its OpenAI-compatible model metadata for OpenCode |

```bash
curl 'http://127.0.0.1:11110/api/v1/models?limit=1&supported_parameters=tools'
curl -H 'anthropic-version: 2023-06-01' 'http://127.0.0.1:11110/v1/models?limit=1'
OPENCODE_MODELS_URL=http://127.0.0.1:11110 FAKEAGENTS_API_KEY=fake-dev \
  opencode models fakeagents --refresh --verbose
```

Use `GET /api/v1/model/fake-lab/pro` for OpenRouter-style lookup. `POST /api/v1/chat/completions` uses the OpenAI Chat simulator. The OpenRouter-style catalog covers discovery and the listed filters. The fixture enables `strict_models` so the text-only model can exercise context overflow, excessive output limits, and unsupported tools.

OpenRouter-compatible streaming is also available at `/api/v1/chat/completions`
and `/api/v1/responses`. For Chat, the stream sends the finish chunk, a final
usage chunk with a choice repeating `finish_reason` and `native_finish_reason`,
then `[DONE]`. This usage chunk is sent even when `include_usage` is omitted.
The Responses stream includes usage in `response.completed` or
`response.incomplete`, followed by `[DONE]`. The `/v1` endpoints use the
OpenAI-style terminal events documented below.

OpenRouter-style usage reports simulated cache reads, cache writes, and cost.
Cost is calculated using the configured model `pricing` per-token values and
the simulated token counts. Missing prices default to zero. Fault scenarios
that suppress the terminal event also suppress `[DONE]`.

## OpenAI Chat Completions

`POST /v1/chat/completions`

Accepted request fields include:

- `model`, `messages`, `stream`, `stream_options.include_usage`
- `tools`, `tool_choice` (`auto`, `none`, `required`, named function)
- `max_tokens` or `max_completion_tokens` (not both)
- `temperature`, `top_p`, `response_format`, `stop`
- `reasoning_effort`, `reasoning.effort`, `reasoning.summary`
- compatible thinking flags: `thinking.type`, `enable_thinking`
- `prompt_cache_key`, `user`, `metadata`, `n`, `store`

Content may be a string or parts: `text`, `input_text`, `output_text`, `refusal`, `image_url`, `input_image`, `input_audio`, `audio`, `file`. Image/audio/file parts are counted as placeholders; FakeAgents does not process media.

`n > 1` and sending both token-limit fields return 400.

Reasoning is returned according to `providers.openai.chat_reasoning_field`:

```json
{
  "role": "assistant",
  "content": "…",
  "reasoning_content": "…",
  "tool_calls": []
}
```

`reasoning_content` is the DeepSeek/OpenRouter convention; `reasoning` is the normalized field used by several gateways. Set `both` to emit both, or `none` to hide reasoning while still billing reasoning tokens.

Streaming chunk order:

```mermaid
sequenceDiagram
    participant C as Client
    participant F as FakeAgents
    C->>F: POST /v1/chat/completions (stream=true)
    F-->>C: role chunk
    opt Reasoning requested
        F-->>C: reasoning chunks
    end
    opt Text response
        F-->>C: text chunks
    end
    opt Tool call
        F-->>C: tool call name chunk and argument fragments
    end
    F-->>C: finish_reason chunk
    opt Usage requested
        F-->>C: usage chunk
    end
    F-->>C: [DONE]
```

`finish_reason`: `stop`, `length`, `tool_calls`, or `content_filter`. `content` is `null` when the response contains only tool calls. A refusal is returned through `message.refusal` with `finish_reason: "stop"`.

## OpenAI Responses

`POST /v1/responses`

`input` may be a string, or an array of:

- message items (`type: "message"`, or role-only items)
- `function_call` items
- `function_call_output` items
- `reasoning` items with `summary` and `encrypted_content`
- built-in tool activity items (ignored)

Other supported fields: `instructions`, `tools`, `tool_choice`, `max_output_tokens`, `reasoning.effort`, `reasoning.summary`, `text.format`, `include`, `stream`, `store`, `previous_response_id`, `prompt_cache_key`, `parallel_tool_calls`, `temperature`, `top_p`, `metadata`, `user`, `truncation`. `background: true` and `item_reference` return explicit 400 errors.

### Output items

```json
{
  "output": [
    {
      "type": "reasoning",
      "id": "rs_…",
      "summary": [{"type": "summary_text", "text": "…"}],
      "encrypted_content": "fa1.…",
      "status": "completed"
    },
    {
      "type": "message",
      "id": "msg_…",
      "role": "assistant",
      "status": "completed",
      "content": [
        {"type": "output_text", "text": "…", "annotations": [], "logprobs": []}
      ]
    },
    {
      "type": "function_call",
      "id": "fc_…",
      "call_id": "call_…",
      "name": "get_weather",
      "arguments": "{\"city\":\"example\"}",
      "status": "completed"
    }
  ]
}
```

Never assume `output[0]` is the message: reasoning items appear first, and a response can contain multiple message/function-call items.

`status` is `completed` or `incomplete`. The latter sets `incomplete_details.reason` to `max_output_tokens`.

### Streaming

```mermaid
sequenceDiagram
    participant C as Client
    participant F as FakeAgents
    C->>F: POST /v1/responses (stream=true)
    F-->>C: response.created
    F-->>C: response.in_progress
    loop For each output item in response order
        F-->>C: response.output_item.added
        alt Reasoning item
            F-->>C: response.reasoning_summary_part.added
            F-->>C: response.reasoning_summary_text.delta (0 or more)
            F-->>C: response.reasoning_summary_text.done
            F-->>C: response.reasoning_summary_part.done
        else Message item
            F-->>C: response.content_part.added
            alt Text
                F-->>C: response.output_text.delta (0 or more)
                F-->>C: response.output_text.done
            else Refusal
                F-->>C: response.refusal.delta (0 or more)
                F-->>C: response.refusal.done
            end
            F-->>C: response.content_part.done
        else Function call item
            F-->>C: response.function_call_arguments.delta (0 or more)
            F-->>C: response.function_call_arguments.done
        end
        F-->>C: response.output_item.done
    end
    alt Successful response
        F-->>C: response.completed or response.incomplete
    else Mid-stream failure
        F-->>C: response.failed with response.error
        Note over F,C: No response.completed follows
    end
```

Function calls stream through `response.function_call_arguments.delta` / `.done`. Refusals use `response.refusal.delta` / `.done`.

Every event carries `type` and an increasing `sequence_number`. A deliberate mid-stream failure ends with `response.failed` and a `response.error` object; no `response.completed` follows.

### Encrypted reasoning

Requesting `include: ["reasoning.encrypted_content"]` adds an opaque `encrypted_content` blob to the reasoning item. Send it back on the next request to simulate stateless/ZDR reasoning replay. FakeAgents authenticates the blob with AES-GCM and rejects tampered values with `400 invalid_encrypted_content`.

`previous_response_id` prepends the stored input and output items before parsing the new request. `instructions` are not carried over — send them every turn, exactly like the real API.

### Store endpoints

- `GET /v1/responses/{id}`
- `DELETE /v1/responses/{id}`

Storage is in memory, bounded by `responses.max_entries`, and expires after `responses.ttl`.

## Anthropic Messages

`POST /v1/messages`

Headers:

- `x-api-key` (or `Authorization: Bearer`)
- `anthropic-version` — required by default; configurable via `providers.anthropic.require_version`

The body requires `max_tokens`. `system` may be a string or an array of text blocks. Messages accept string content or blocks:

- `text`, `image`, `document`
- `tool_use` (`id`, `name`, `input`)
- `tool_result` (`tool_use_id`, `content`, `is_error`)
- `thinking` (`thinking`, `signature`)
- `redacted_thinking` (`data`)
- `search_result`, `container_upload` (accepted/ignored)

`tools` use `{name, description, input_schema}`. `tool_choice` supports `auto`, `any`, `tool`, and `none`. `thinking` supports `enabled` (with `budget_tokens`), `adaptive`, and `disabled`, plus `display: summarized|omitted`. `output_config` supports `effort` and `format: {type: "json_schema", schema}`. `metadata.user_id`, `stop_sequences`, `cache_control`, and `stream` are honored.

Validation errors that matter for tests:

- missing `max_tokens` → 400 `max_tokens: Field required`
- missing `anthropic-version` → 400
- `thinking.budget_tokens < 1024` → 400
- `budget_tokens >= max_tokens` → 400
- modified thinking signature → 400 “thinking blocks cannot be modified”

### Response blocks

```json
{
  "id": "msg_…",
  "type": "message",
  "role": "assistant",
  "model": "fake-claude-sonnet",
  "content": [
    {"type": "thinking", "thinking": "…", "signature": "fa1.…"},
    {"type": "text", "text": "…"},
    {"type": "tool_use", "id": "toolu_…", "name": "get_weather", "input": {"city": "example"}}
  ],
  "stop_reason": "end_turn",
  "stop_sequence": null,
  "usage": {
    "input_tokens": 10,
    "output_tokens": 40,
    "cache_creation_input_tokens": 0,
    "cache_read_input_tokens": 0,
    "cache_creation": {"ephemeral_5m_input_tokens": 0, "ephemeral_1h_input_tokens": 0},
    "output_tokens_details": {"thinking_tokens": 20}
  }
}
```

`stop_reason`: `end_turn`, `max_tokens`, `tool_use`, `stop_sequence`, or `refusal`.

When `thinking.display` is `omitted`, the thinking block has empty `thinking` text but still carries a full signature, matching the current Anthropic contract.

### Streaming

```mermaid
sequenceDiagram
    participant C as Client
    participant F as FakeAgents
    C->>F: POST /v1/messages (stream=true)
    F-->>C: message_start
    opt Ping enabled
        F-->>C: ping
    end
    loop For each content block
        F-->>C: content_block_start
        alt Thinking block
            F-->>C: thinking_delta (0 or more)
            F-->>C: signature_delta
        else Text block
            F-->>C: text_delta (0 or more)
        else Tool use block
            F-->>C: input_json_delta (0 or more)
        end
        F-->>C: content_block_stop
    end
    alt Normal completion with terminal events enabled
        F-->>C: message_delta (stop_reason and cumulative usage)
        F-->>C: message_stop
    else Normal completion with send_done disabled
        F-->>C: message_delta (stop_reason and cumulative usage)
        Note over F,C: Stream closes without message_stop
    else Mid-stream failure
        F-->>C: error event
        Note over F,C: No message_stop follows
    end
```

`message_delta.usage` is cumulative. `signature_delta` is a single event immediately before the thinking block closes. Mock signatures are authenticated with the same key as OpenAI encrypted content; replay them unmodified.

`defaults.stream.send_done: false` suppresses `message_stop`, `[DONE]`, and `response.completed` to simulate a stream that closes without a terminal event.

A mid-stream failure arrives as an `error` event after HTTP 200. No `message_stop` follows.

### Token counting

`POST /v1/messages/count_tokens` accepts the same body shape (without requiring `max_tokens`) and returns:

```json
{"input_tokens": 123}
```

## Image and audio fixtures

`POST /v1/images/generations` accepts JSON with `model`, `prompt`, `n`,
`size`, `quality`, `background`, `output_format`, `stream`, and
`partial_images`. It returns valid base64 PNG or JPEG images. The deterministic
image color derives from the prompt. Set `media.image_file` to a local PNG or JPEG fixture to return that image scaled to the requested size. Relative paths resolve from the config file. `POST /v1/images/edits` accepts multipart
`image` or `image[]` uploads and `prompt`. The result is a generated fixture,
so the pixels do not reproduce an edit of the source. Streaming emits
`image_generation.partial_image` / `image_generation.completed` or their
`image_edit` equivalents. URL results, WebP output and JSON image references
are not implemented. The accepted size range is a simulator constraint, not model-specific OpenAI validation.

`POST /v1/audio/speech` accepts JSON `model`, `voice`, `input`, and
`response_format`. The embedded audio says “Hello. This is simulated speech
from Fake Agents.” regardless of the input. Formats are MP3, WAV, PCM, AAC,
Opus and FLAC. To replace a fixture, set `media.speech_files` to a map from
format to a file path; relative paths are resolved relative to the config file.
The fixture must already be encoded in the selected format. `stream_format: "sse"` is not implemented.

```json
{
  "media": {
    "image_file": "./fixtures/result.png",
    "speech_files": {
      "mp3": "./fixtures/voice.mp3",
      "wav": "./fixtures/voice.wav"
    },
    "transcription": "Transkrip untuk pengujian."
  }
}
```

`POST /v1/audio/transcriptions` accepts a multipart `file` and `model`.
It returns the configured `media.transcription`, defaulting to
“This is a simulated transcription.” Text, JSON, SRT, VTT and verbose JSON are
available, along with JSON transcription SSE. A matching scenario's text can
override the transcript. Audio is checked for a recognizable container header;
it is not transcribed. Timestamps in subtitle fixtures are fixed at 0–1 second.

The four endpoints participate in scenario selection using
`images.generations`, `images.edits`, `audio.speech`, and
`audio.transcriptions`. The default strict model catalog contains chat models,
so configure media model IDs when `strict_models` is enabled.

## Usage accounting

FakeAgents estimates tokens deterministically from characters, words, CJK runes, message overhead, and tool schemas. It is stable, not byte-identical to a provider tokenizer.

- OpenAI `prompt_tokens` includes cached and cache-write tokens.
- Anthropic `input_tokens` excludes cache tokens, which are reported separately.
- Reasoning tokens are always billed, even when hidden.
- `defaults.usage` and per-scenario overrides can force exact numbers.

Prompt-cache simulation: when a request carries `prompt_cache_key`, `cache_control`, or `previous_response_id`, turn 0 reports cache writes and later turns report cache reads. Disable with `usage.simulate_cache: false`.

## Errors and rate limits

OpenAI errors:

```json
{"error": {"message": "…", "type": "…", "param": null, "code": "…"}}
```

Anthropic errors:

```json
{"type": "error", "error": {"type": "…", "message": "…"}, "request_id": "req_…"}
```

Headers on every response:

- OpenAI: `x-request-id`, `openai-version`, `x-ratelimit-*`
- Anthropic: `request-id`, `anthropic-version`, `anthropic-ratelimit-*`
- Both: `X-FakeAgents-Step`, `X-FakeAgents-Turn`, `X-FakeAgents-Scenario`, `X-FakeAgents-Session` (when debug headers are enabled)

## Client notes

### Codex CLI

Codex requires the Responses API:

```toml
model = "gpt-5.4"
model_provider = "fakeagents"

[model_providers.fakeagents]
base_url = "http://127.0.0.1:11110/v1"
env_key = "OPENAI_API_KEY"
wire_api = "responses"
```

### Claude Code

```bash
export ANTHROPIC_BASE_URL=http://127.0.0.1:11110
export ANTHROPIC_AUTH_TOKEN=sk-ant-fake
export ANTHROPIC_API_KEY=sk-ant-fake
export ANTHROPIC_MODEL=claude-sonnet-4-5
claude -p "Hello" --model claude-sonnet-4-5 --output-format text
```

### OpenCode 1.x

```json
{
  "provider": {
    "fakeagents": {
      "npm": "@ai-sdk/openai-compatible",
      "options": {
        "baseURL": "http://127.0.0.1:11110/v1",
        "apiKey": "sk-fake",
        "headers": {"x-opencode-session": "local"}
      },
      "models": {"fake-gpt-4o": {}}
    }
  }
}
```

Combine with a required-header rule scoped to `chat.completions` to prove the client sends `x-opencode-session`.

## Agent Client Protocol (ACP)

`fakeagents acp` runs a simulated [ACP](https://agentclientprotocol.com) agent over stdio (newline-delimited JSON-RPC 2.0, protocol version 1). Unlike the HTTP surfaces there is no model endpoint: the client drives `session/prompt` turns and the agent streams `session/update` notifications generated by the same deterministic engine.

```bash
fakeagents acp -c config.yaml
```

Implemented methods: `initialize`, `authenticate`, `logout`, `session/new`, `session/prompt`, `session/set_mode`, `session/close`, `session/delete`, plus the `session/cancel` and `$/cancel_request` notifications. Unknown methods return `-32601`; unknown sessions return `-32002`; prompts before `initialize` are rejected. `sessionCapabilities` advertises `close`, `delete`, and `additionalDirectories`.

The client **must answer** agent→client requests (`session/request_permission`, `fs/*`, `terminal/*`) when it advertises the matching capabilities — the agent waits for each reply inside the turn, and a client that abandons them stalls the turn until it disconnects.

### Session modes

`session/new` advertises three modes under `modes: {currentModeId, availableModes}` — `default`, `ask`, and `bypass` — and `session/set_mode` (`{sessionId, modeId}`) switches one session and emits a `session/update` `current_mode_update`. A mode is per-session state; it changes **who asks**, never what the tools do:

| Mode | Permission behavior |
|---|---|
| `default` | `providers.acp.permission` decides (`never`, `mutating`, `always`) |
| `ask` | every tool call asks, whatever the configured policy says |
| `bypass` | no tool call asks |

An unknown `modeId` is `-32602` and an unknown session `-32002`. A permission answer of **reject always** is remembered for that session's tool kind and refuses later calls of the kind without asking again — including after a mode switch that would otherwise stop asking.

Turn lifecycle inside one `session/prompt`:

1. Reasoning blocks stream as `agent_thought_chunk`; answer text as `agent_message_chunk` (one `messageId` per emission).
2. Engine tool calls surface as `tool_call` (`pending`) → `session/request_permission` when policy requires → `tool_call_update` (`in_progress` → `completed`/`failed`). The agent owns the tool loop: each call is resolved — delegated to `fs/*`/`terminal/*` when the client advertises those capabilities and `use_client_tools` allows — and the fabricated result feeds the next engine iteration, up to `max_turns` (`max_turn_requests` on exhaustion).
3. The turn ends with `usage_update` and a `stopReason` mapped from the engine finish (`end_turn`, `max_tokens`, `refusal`, `cancelled`, `max_turn_requests`).

Scenario selection mirrors the HTTP controls: `_meta.fakeagents.scenario` and `.step` on `session/prompt` map to the `X-FakeAgents-Scenario`/`X-FakeAgents-Step` override headers, and `_meta.fakeagents.turn` pins the engine turn counter. `fail_after_chunks` returns the scenario error as a JSON-RPC error; `abort_after_chunks` closes the connection, simulating a transport abort. Prompt responses carry simulation metadata under `_meta.fakeagents` (scenario, model, turn, step, token usage).

Errors map HTTP-style failures into the JSON-RPC envelope with the original status preserved in `error.data` (e.g. a `billing` scenario surfaces as `-32602` with `data.status: 429`).

### MCP servers

`initialize` advertises `mcpCapabilities: {http, sse}` (both `false` when `providers.acp.mcp.enabled` is false). The session connects to every server in `session/new`'s `mcpServers` array and to the entries of [`providers.acp.mcp.servers`](configuration.md#providersacp-stdio-agent) that the client did not declare itself — a client definition always wins on a name collision.

Accepted variants, matching the ACP `McpServer` union:

| Variant | Fields | Transport |
|---|---|---|
| stdio (default, no `type`) | `command`, `args`, `env` | the server is spawned as a child process, cwd = session `cwd` |
| `"type": "http"` | `url`, `headers` | MCP streamable HTTP (JSON or SSE responses, `Mcp-Session-Id`, `DELETE` on close) |
| `"type": "sse"` | `url`, `headers` | the older HTTP+SSE transport (`endpoint` event, then POSTs) |

`env` and `headers` are accepted both as the ACP `[{ "name", "value" }]` array and as a plain object. Any other variant (for example `type: "acp"`) and any entry that fails validation (missing `command`/`url`/`name`) is reported as `skipped` and does not fail `session/new`.

Each connection completes the MCP handshake (`initialize` + `notifications/initialized`), follows `tools/list` pagination, and answers server-to-client requests: `roots/list` returns the session `cwd` plus the additional directories, `ping` is acknowledged, and sampling/elicitation are refused with `-32601`. A `notifications/tools/list_changed` signal makes the agent re-read that catalog before the next turn, so a tool that appeared mid-session becomes callable.

Tools are exposed to the scenario engine and to `tool_index`/`tool_plan` as `<server>__<tool>`, with names sanitized to `[A-Za-z0-9._-]` and de-duplicated by a numeric suffix. The built-in catalog (`read_file`, `write_file`, `run_command`) stays first, so its indices never move; MCP tools follow in server declaration order, each server's catalog sorted by tool name. `providers.acp.mcp.max_tools` caps how many MCP tools one session exposes (default `64`).

A tool call on an MCP tool:

1. Emits `tool_call` with `name` = the exposed name, `title` = `<server>/<tool>`, and `kind` = `read` when the server set `annotations.readOnlyHint`, otherwise `other` (so the `mutating` permission policy asks first).
2. Sends a real `tools/call` to the server with the arguments the scenario produced, inside `providers.acp.mcp.call_timeout` and the turn's context; cancelling the turn sends `notifications/cancelled`.
3. Reports the result as `tool_call_update`: text/image/audio/resource blocks become ACP `content` blocks, `rawOutput` carries `{text, server, tool, isError, structured}`, and `isError: true` ends the call as `failed`.

`session/new` reports what happened under `_meta.fakeagents.mcp` — one entry per server with `name`, `transport`, `status` (`ready`, `failed`, `skipped`), `tools`, and `error`. A server that cannot start is a report, never a session failure. Connections end with `session/close`, `session/delete`, or when the agent process exits, so no MCP child survives the harness.

```json
{
  "sessionId": "acp-…",
  "_meta": {
    "fakeagents": {
      "mcp": [
        {"name": "docs", "transport": "stdio", "status": "ready", "tools": 12},
        {"name": "remote", "transport": "http", "status": "failed", "error": "MCP server answered 503: unavailable"}
      ]
    }
  }
}
```

## Known limitations

- No real inference; templates decide the content.
- Media output is simulated using deterministic fixtures. Video, embeddings, batches, fine-tuning, and realtime APIs are out of scope.
- Responses `item_reference`, background responses, and `n > 1` are rejected.
- Encrypted blobs and signatures are FakeAgents-specific.
- Cache hit/miss behaviour is simulated, not a real prefix cache.
- Model catalogs are generated from local configuration. See [model discovery](#model-discovery) for supported catalog queries.
