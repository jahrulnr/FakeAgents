# Provider fidelity

FakeAgents implements the wire formats, not the models. This page describes exactly what each surface accepts and returns so adapter code can be written against realistic fixtures.

For how other gateways and model labs reshape model lists, images, and video, see [provider dialects](dialects.md).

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

## OpenRouter surfaces

All `/api/v1` routes use Bearer authentication when auth is enabled. OpenRouter modality routes, `/api/v1/messages`, and the conversational-audio chat path resolve models across provider affinities. Except for `/api/v1/messages`, validation errors use OpenRouter's envelope:

```json
{"error":{"code":400,"message":"model must be a non-empty string.","metadata":{"error_type":"invalid_request","param":"model"}}}
```

The default fixture catalog contains `fake-image`, `fake-video`, `fake-tts`, `fake-stt`, `fake-embed`, `fake-embed-concept`, `fake-rerank`, `fake-decide`, `fake-extract`, and `fake-audio-chat`. The modality-specific catalog endpoints are `/api/v1/images/models`, `/api/v1/videos/models`, `/api/v1/audio/speech/models`, `/api/v1/audio/transcriptions/models`, `/api/v1/embeddings/models`, and `/api/v1/rerank/models`.

### OpenRouter Messages

`POST /api/v1/messages` speaks Anthropic's Messages wire format rather than OpenRouter's numeric error envelope. It requires only `model` and `messages`; unlike native `/v1/messages`, it does not require `anthropic-version` or `max_tokens`.

```bash
curl http://127.0.0.1:11110/api/v1/messages \
  -H 'Content-Type: application/json' \
  -H 'Authorization: Bearer sk-fake' \
  -d '{"model":"fake-claude-sonnet","messages":[{"role":"user","content":"hello"}]}'
```

Response excerpt:

```json
{
  "id": "msg_…",
  "type": "message",
  "role": "assistant",
  "model": "fake-claude-sonnet",
  "content": [{"type": "text", "text": "…"}],
  "stop_reason": "end_turn",
  "usage": {"input_tokens": 12, "output_tokens": 20}
}
```

Tools use Anthropic `{name, description, input_schema}` declarations and `tool_use` blocks. With `stream: true`, the route emits named SSE events (`message_start`, `content_block_start`, `content_block_delta`, `content_block_stop`, `message_delta`, `message_stop`) and does not use `[DONE]`. Errors keep the Anthropic shape `{"type":"error","error":{"type":"…","message":"…"}}`.

### OpenRouter images

`POST /api/v1/images` generates deterministic PNG or JPEG bytes. `POST /api/v1/images/generations` is the same operation except that it accepts only base64 delivery.

```bash
curl http://127.0.0.1:11110/api/v1/images \
  -H 'Content-Type: application/json' \
  -d '{"model":"fake-image","prompt":"a small blue square","size":"16x16","output_format":"png","response_format":"b64_json"}'
```

Response excerpt:

```json
{
  "created": 1700000000,
  "data": [{"b64_json": "…base64 png…", "media_type": "image/png"}],
  "usage": {"prompt_tokens": 8, "completion_tokens": 0, "total_tokens": 8, "cost": 0}
}
```

`response_format: "url"` on the canonical route creates an already-completed local job artifact and returns its local content URL; the alias rejects URL delivery. With `stream: true`, the response is SSE whose data frames are raw JSON objects:

```text
data: {"type":"image_generation.partial_image","partial_image_index":0,"b64_json":"…"}

data: {"type":"image_generation.completed","b64_json":"…","media_type":"image/png","usage":{…}}

data: [DONE]
```

Async generation uses `POST /api/v1/images/jobs` with the same prompt fields but no `stream`:

```bash
curl http://127.0.0.1:11110/api/v1/images/jobs \
  -H 'Content-Type: application/json' \
  -d '{"model":"fake-image","prompt":"a small blue square","size":"16x16"}'

curl http://127.0.0.1:11110/api/v1/images/jobs/gen-img-…
curl -o image.png http://127.0.0.1:11110/api/v1/images/jobs/gen-img-…/content
```

Submission returns 202 with `status: "pending"`, `status_detail: "queued_at_provider"`, and a `polling_url`. Polls progress through the configured job script; completion adds `progress: 100`, `urls`, `expires_at`, and `usage`. The content route is a FakeAgents convenience route and returns the image bytes with the image content type. Incomplete content is 409 and expired content is 410.

### OpenRouter videos

`POST /api/v1/videos` is asynchronous only.

```bash
curl http://127.0.0.1:11110/api/v1/videos \
  -H 'Content-Type: application/json' \
  -d '{"model":"fake-video","prompt":"a deterministic clip","duration":4,"resolution":"720p","aspect_ratio":"16:9"}'

curl http://127.0.0.1:11110/api/v1/videos/gen-vid-…
curl -o video.mp4 http://127.0.0.1:11110/api/v1/videos/gen-vid-…/content
```

The 202 submission has the same pending job envelope as images. A completed poll includes `urls` and `unsigned_urls` (both local content URLs; FakeAgents does not sign URLs), `expires_at`, and zero-cost usage:

```json
{
  "id": "gen-vid-…",
  "generation_id": "gen-vid-…",
  "status": "completed",
  "urls": ["http://127.0.0.1:11110/api/v1/videos/gen-vid-…/content"],
  "unsigned_urls": ["http://127.0.0.1:11110/api/v1/videos/gen-vid-…/content"],
  "usage": {"cost": 0}
}
```

The content bytes are a deterministic valid MP4 beginning with an `ftypisom` box and are served as `video/mp4`. Promptless edit-style requests can use validated `input_references`; `callback_url` is rejected; callback delivery is not simulated.

### OpenRouter speech

The exact path is `POST /api/v1/audio/speech`.

```bash
curl -o speech.pcm http://127.0.0.1:11110/api/v1/audio/speech \
  -H 'Content-Type: application/json' \
  -d '{"model":"fake-tts","input":"hello speech","voice":"alloy","response_format":"pcm"}'
```

Formats are `pcm` (the default), `mp3`, and `wav`, served as `audio/pcm`, `audio/mpeg`, and `audio/wav`. `voice` may be a string or an object with `id`. `input` may be a string or text turns. The bytes come from the embedded or configured fixture; no speech synthesis occurs.

`output_delivery: "url"` returns JSON instead of binary audio:

```json
{
  "media_type": "audio/mpeg",
  "url": "http://127.0.0.1:11110/api/v1/audio/speech/jobs/gen-tts-…/content",
  "expires_at": 1700000000
}
```

`POST /api/v1/audio/speech/jobs` creates an asynchronous speech job using the same input fields. Poll `GET /api/v1/audio/speech/jobs/{jobId}` until completion, then fetch the returned local `url` or `/content`. The jobs route accepts stream/default delivery only; `output_delivery: "url"` is redundant there and is rejected. `stream_format: "sse"`, input references, timestamps, voice cloning, and separate tracks are not simulated.

### OpenRouter transcription

`POST /api/v1/audio/transcriptions` accepts three input shapes. Inline JSON base64:

```bash
curl http://127.0.0.1:11110/api/v1/audio/transcriptions \
  -H 'Content-Type: application/json' \
  -d '{"model":"fake-stt","input_audio":{"data":"cHJvYmUgYXVkaW8=","format":"wav"}}'
```

JSON URL shape:

```json
{"model":"fake-stt","input_audio":{"url":"https://example.com/call.mp3"}}
```

Multipart shape:

```bash
curl http://127.0.0.1:11110/api/v1/audio/transcriptions \
  -F model=fake-stt \
  -F file=@sample.wav
```

A multipart `source_url` field is also accepted. URLs are validated but never fetched. The default JSON response is:

```json
{
  "text": "This is a simulated transcription.",
  "usage": {"cost": 0, "input_tokens": 4, "output_tokens": 25, "seconds": 0.5, "total_tokens": 29}
}
```

`response_format: "verbose_json"` adds language, duration, segments, and word entries. `timestamp_granularities: ["word"]` populates fixed word timings. A scenario's text or `media.transcription` controls the transcript; the audio bytes are not transcribed.

### OpenRouter embeddings

`POST /api/v1/embeddings` accepts a string, string array, token array, batch token arrays, contextual chunks, or content-part input.

```bash
curl http://127.0.0.1:11110/api/v1/embeddings \
  -H 'Content-Type: application/json' \
  -d '{"model":"fake-embed","input":"hello embeddings","dimensions":4}'
```

Float response excerpt:

```json
{
  "object": "list",
  "id": "gen-emb-…",
  "model": "fake-embed",
  "data": [{"object": "embedding", "index": 0, "embedding": [0.1, -0.2, 0.3, 0.4]}],
  "usage": {"prompt_tokens": 3, "total_tokens": 3, "cost": 0}
}
```

Vectors are deterministic and unit-length. `dimensions` may reduce the model dimension but cannot exceed it. `encoding_format: "base64"` encodes little-endian float32 values as one base64 string per item. Scenario overrides are documented in [scenarios.md](scenarios.md#embeddings-and-rerank).

### OpenRouter rerank

`POST /api/v1/rerank` ranks 1–1024 text or text/image documents for a query.

```bash
curl http://127.0.0.1:11110/api/v1/rerank \
  -H 'Content-Type: application/json' \
  -d '{"model":"fake-rerank","query":"reset password","documents":["Billing starts on the first.","Reset your password from account settings."],"top_n":1}'
```

Response excerpt:

```json
{
  "id": "gen-rr-…",
  "model": "fake-rerank",
  "provider": "FakeAgents",
  "results": [
    {"index": 1, "relevance_score": 0.9, "document": {"text": "Reset your password from account settings."}}
  ],
  "usage": {"search_units": 1, "total_tokens": 10, "cost": 0}
}
```

Results are sorted by descending score and truncated to `top_n`. Document objects echo normalized `text` and/or `image` fields. Scenario score and order overrides are documented in [scenarios.md](scenarios.md#embeddings-and-rerank).

### Decisions and System One (alpha)

`POST /api/alpha/decisions` and `POST /api/v1/systemone` share the same alpha request/answer contract. Questions support `noul`, `choice`, `score`, and `box` types.

```bash
curl http://127.0.0.1:11110/api/alpha/decisions \
  -H 'Content-Type: application/json' \
  -d '{"model":"fake-decide","state":"checkout shows a blank page","questions":{"team":{"type":"choice","instructions":"Which team owns this?","criteria":{"payments":"Checkout, billing, or payments.","frontend":"Rendering or browser issues."}}}}'
```

Response excerpt:

```json
{
  "model": "fake-decide",
  "provider": "FakeAgents",
  "answers": {
    "team": {
      "type": "choice",
      "choice": "frontend",
      "probabilities": {"payments": 0.3, "frontend": 0.7},
      "confidence": 0.7
    }
  },
  "usage": {"input_tokens": 20, "output_tokens": 8, "cost": 0}
}
```

`state` may be a string, object, or array; image assets are validated base64 PNG/JPEG inputs but are not interpreted. System One maps bare `jev-*` ids onto the `typesafe/` namespace. These are alpha shapes.

### Extractions (alpha)

`POST /api/alpha/extractions` extracts typed fields from `state`. Field types include text, number, date, time, datetime, duration, list, estimate, and forecast.

```bash
curl http://127.0.0.1:11110/api/alpha/extractions \
  -H 'Content-Type: application/json' \
  -d '{"model":"fake-extract","state":"Invoice INV-2291 total $1080.","reference_date":"2026-10-28","fields":{"invoice_number":{"type":"text"},"total":{"type":"number","unit":"USD","decimals":2}}}'
```

Response excerpt:

```json
{
  "model": "fake-extract",
  "provider": "FakeAgents",
  "answers": {
    "invoice_number": {"type": "text", "value": "simulated", "confidence": 0.9},
    "total": {"type": "number", "value": 42.5, "unit": "USD", "confidence": 0.9}
  },
  "usage": {"input_tokens": 20, "output_tokens": 8}
}
```

Unknown top-level or per-field keys are rejected. Assets are validated but not interpreted. This is an alpha shape.

### Conversational audio

`POST /api/v1/chat/completions` emits audio only on the OpenRouter path when `modalities` contains `audio`, the resolved model outputs audio, `stream` is true, and `audio.voice` is present. Formats are `pcm16` (default), `pcm`, `mp3`, and `wav`.

```bash
curl -N http://127.0.0.1:11110/api/v1/chat/completions \
  -H 'Content-Type: application/json' \
  -d '{"model":"fake-audio-chat","stream":true,"modalities":["text","audio"],"audio":{"voice":"alloy","format":"pcm16"},"messages":[{"role":"user","content":"speak a short greeting"}]}'
```

Frame order is deterministic: role frame, text deltas when `text` is requested, exactly four `delta.audio.data` frames, exactly four `delta.audio.transcript` frames, one final frame carrying `finish_reason` and usage, then `[DONE]`:

```text
data: {"id":"chatcmpl-…","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"role":"assistant","content":""},"finish_reason":null}]}

data: {"id":"chatcmpl-…","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"audio":{"data":"…base64 quarter…"}},"finish_reason":null}]}

data: {"id":"chatcmpl-…","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"audio":{"transcript":"…"}},"finish_reason":null}]}

data: {"id":"chatcmpl-…","object":"chat.completion.chunk","choices":[{"index":0,"delta":{},"finish_reason":"stop","native_finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":8,"total_tokens":18,"cost":0}}

data: [DONE]
```

Concatenating the four base64 data fragments and decoding once yields exactly the speech fixture bytes (`pcm16` and `pcm` both use the PCM fixture). Concatenating transcript fragments yields the spoken text. Audio output is a validation error for non-streaming requests and for models that do not advertise audio output.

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
- `tool_result` (`tool_use_id`, `content`, `is_error`); `content` may be a string or blocks of `text`, `image`, `document`, or `tool_reference` (`tool_name`)
- `thinking` (`thinking`, `signature`)
- `redacted_thinking` (`data`)
- `search_result`, `container_upload` (accepted/ignored)

`tools` use `{name, description, input_schema}` and may carry `defer_loading`. `tool_choice` supports `auto`, `any`, `tool`, and `none`. `thinking` supports `enabled` (with `budget_tokens`), `adaptive`, and `disabled`, plus `display: summarized|omitted`. `output_config` supports `effort` and `format: {type: "json_schema", schema}`. `metadata.user_id`, `stop_sequences`, `cache_control`, and `stream` are honored.

FakeAgents accepts and reports the deferred-tool-loading shapes without implementing the API-side loading behavior: it does not reject direct calls to deferred tools, synthesize a `ToolSearch` tool, or model client re-send behavior. With `debug.record_tools`, `/_fakeagents/requests` reports `tools[].defer_loading` and a top-level `tool_references` list with the referenced tool names in request order.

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

Implemented methods: `initialize`, `authenticate`, `auth/status` (with `FAKEAGENTS_ACP_AUTH_STATUS`), `logout`, `session/new`, `session/prompt`, `session/set_mode`, `session/close`, `session/delete`, and with [kept sessions](#kept-sessions) `session/list`, `session/load`, `session/resume`, and `_session/read`, plus the `session/cancel` and `$/cancel_request` notifications. Unknown methods return `-32601`; unknown sessions return `-32002`; prompts before `initialize` are rejected. `sessionCapabilities` advertises `close`, `delete`, and `additionalDirectories`.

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

### Kept sessions

[`providers.acp.sessions`](configuration.md#providersacpsessions-kept-sessions) makes the agent keep its sessions and give them back. It is off by default.

| Method | Advertised as | Answer |
|---|---|---|
| `session/list` | `sessionCapabilities.list` | One page of `sessions` with `sessionId`, `cwd`, `title`, `updatedAt`, and `additionalDirectories`, and a `nextCursor` when there are more. Takes `cwd` and `cursor`; a cursor the agent did not make is `-32602`. |
| `session/load` | `loadSession` | Replays the history as `session/update` notifications, then answers like `session/new` without a `sessionId`. |
| `session/resume` | `sessionCapabilities.resume` | The same without the replay. |
| `_session/read` | `_meta.sessionRead.supported` on the `initialize` result | Replays the history without opening the session, as the Claude and Codex ACP adapters do. |

A session is written down with its first prompt, so one that was only opened is never listed. Its title is the start of that prompt, and the agent announces it once with `session_info_update` after the first turn. `session/load` and `session/resume` take `cwd`, `mcpServers`, and `additionalDirectories` from the request, and restore the mode, the config options, and the turn counter. They refuse a session with a turn in progress with `-32600`. `session/delete` removes the record; `session/close` keeps it.

The replay has what the user sent, block by block, whole agent messages and thoughts, and each tool call with its final status and content. Usage and mode changes are not replayed. Updates are written as they happen: a turn that is cut leaves a tool call without a result, and a message that never ended is missing when the agent was killed.

`_session/read` takes `replayFrom: {"type": "start"}` or `{"type": "cursor", "cursorId": "…"}` and an optional `cwd`. A client that declared `clientCapabilities.session.cursors` gets a `cursor_update` after the replay and the same `cursorId` in the response; reading from it sends only what is new. A history that was rewritten before the cursor is `-32602` with `data.reason: "invalid_cursor"`, and a session that is open on the same connection `-32600` with `session_already_open`. FakeAgents has no subagents, so it refuses `filters` and `subagentSessionId`.

Each session is a JSON Lines file, `<dir>/<sessionId>.jsonl`. Write one yourself to start from any history, including updates FakeAgents never sends on its own, such as a `plan`:

```json
{"type":"session","sessionId":"old-1","cwd":"/work/shop","title":"Fix the rounding","updatedAt":"2026-12-30T09:00:00Z"}
{"type":"update","update":{"sessionUpdate":"user_message_chunk","messageId":"u1","content":{"type":"text","text":"Why does the total round wrong?"}}}
{"type":"update","update":{"sessionUpdate":"plan","entries":[{"content":"Read the cart","priority":"high","status":"completed"}]}}
{"type":"update","update":{"sessionUpdate":"agent_message_chunk","messageId":"a1","content":{"type":"text","text":"Prices are added as floats."}}}
```

Only `sessionId` and `cwd` are required. The id is the file name. `updatedAt` counts until a dated update (`"at"`) follows, and a file with neither shows when it was last changed. A last line that was cut is ignored, as after a killed agent. Any other line that cannot be read makes the session fail to open with `-32603` and `data.reason: "history_read_failed"`, while it stays in the list.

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

Tools are exposed to the scenario engine and to `tool_index`/`tool_plan` as `<server>__<tool>`, with names sanitized to `[A-Za-z0-9._-]` and de-duplicated by a numeric suffix. The built-in catalog (`read_file`, `write_file`, `run_command`) stays first, so its indices never move; MCP tools follow in server declaration order, each server's catalog sorted by tool name. `providers.acp.mcp.max_tools` caps how many MCP tools one session exposes (default `64`). A scripted name may carry a `*` pattern — `path.Match` syntax — when the client renames servers per session; it must match exactly one exposed tool or the call fails.

A tool call on an MCP tool:

1. Emits `tool_call` with `name` = `mcp__` + the exposed name (the form harnesses give their own tools; `session/request_permission` reports the same name), `title` = `<server>/<tool>`, and `kind` = `read` when the server set `annotations.readOnlyHint`, otherwise `other` (so the `mutating` permission policy asks first).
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

### Sign-in simulation

Set `FAKEAGENTS_ACP_AUTH_FILE` to a file path in the agent's environment to make the ACP agent require a sign-in. `initialize` then advertises two auth methods — `fake-login`, which signs in at once, and `fake-terminal`, a `type: "terminal"` method that is only advertised — and the `auth.logout` capability. `session/new` answers `-32000` (`authentication required`) while the file does not exist. `authenticate` with `fake-login` writes the file, and `logout` removes it. The file is the whole sign-in state, so it survives an agent restart and is shared by every agent process pointed at the same path. Without the variable, the agent needs no sign-in, as before.

Three opt-in variations extend the simulation; all require `FAKEAGENTS_ACP_AUTH_FILE`:

- `FAKEAGENTS_ACP_AUTH_STATUS=1` advertises `agentCapabilities.auth.status`, answers `auth/status` with `{"state": "authenticated"|"unauthenticated"}` from the file, and moves the `-32000` refusal from `session/new` to `session/prompt` — sessions open while signed out.
- `FAKEAGENTS_ACP_AUTH_EMPTY=1` is the signed-out-Devin shape: no `auth.status` capability, `session/new` succeeds while signed out and lists no models, and `session/prompt` answers `-32000`.
- `FAKEAGENTS_ACP_AUTH_DEVICE=1` adds a `chat-gpt-device-code` auth method when the client advertised elicitation `url` support. `authenticate` with it sends a sessionless `elicitation/create` — `mode: "url"`, `requestId` naming the authenticate request, url `https://example.test/device`, message `Enter code FAKE-1234` — waits for the client's accept, then holds `FAKEAGENTS_ACP_AUTH_DEVICE_DELAY` (a Go duration, default `3s`) before writing the auth file. A `$/cancel_request` during either wait ends the sign-in without writing.
- `FAKEAGENTS_ACP_AUTH_PROMPT_DELAY` (a Go duration, unset by default) makes `session/prompt` wait that long before the sign-in refusal check, so a test can flip the auth file while a turn is in flight.

### Model list

Set `FAKEAGENTS_ACP_MODELS` to a comma-separated list of model ids to make the ACP agent report them. `session/new` then returns one `configOptions` entry with `category: "model"` whose `currentValue` starts as the first id, and `session/set_config_option` with `configId: "model"` switches the session to another listed id. The choice is reported back only; the simulated turns do not change with it. Without the variable, the agent reports no models and no config options, as before.

Set `FAKEAGENTS_ACP_EFFORT` to a non-empty value to also advertise a `reasoning_effort` option (`category: thought_level`) whose default is `medium` and which also offers `xhigh` named Extra High. `session/set_config_option` with `configId: "reasoning_effort"` switches it. Each prompt logs the session model and effort.

### Form elicitation fixture

Set `FAKEAGENTS_ACP_ELICIT_FORM=1` to make every `session/prompt` run one in-session form elicitation before answering — the fixture a client-driven question flow exercises end to end. After the user message joins the session history the agent sends `elicitation/create` with exactly:

```json
{
  "sessionId": "<the session's id>",
  "mode": "form",
  "message": "Choose a value.",
  "requestedSchema": {
    "type": "object",
    "properties": {"value": {"type": "string"}},
    "required": ["value"]
  }
}
```

The agent awaits the client's real answer without blocking the JSON-RPC reader — `accept`, `decline`, and `cancel` results all complete — then emits one `agent_message_chunk` whose text is `elicitation answer: ` followed by the serialized answer JSON, records it as the assistant reply, and finishes the turn with `stopReason: "end_turn"`. The elicitation runs once per prompt, so a second `session/prompt` elicits again. `session/cancel` and `$/cancel_request` during the wait end the turn with `stopReason: "cancelled"`. A client that answers `elicitation/create` with a JSON-RPC error fails the prompt with that error. Without the variable the engine path runs unchanged and no elicitation is sent.

## Known limitations

- No real inference; templates decide the content.
- Media output is simulated using deterministic fixtures. Batches, fine-tuning, realtime, files, generation history, analytics, and management APIs are out of scope.
- Async jobs are in memory only; there is no webhook/callback delivery, and job content URLs are local simulator URLs rather than provider-hosted media URLs.
- Decisions/System One and Extractions implement the alpha shapes described above.
- Responses `item_reference`, background responses, and `n > 1` are rejected.
- Encrypted blobs and signatures are FakeAgents-specific.
- Cache hit/miss behaviour is simulated, not a real prefix cache.
- Model catalogs are generated from local configuration. See [model discovery](#model-discovery) for supported catalog queries.
