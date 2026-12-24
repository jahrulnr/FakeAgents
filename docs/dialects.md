# Provider dialects

Chat is close to one contract across providers. Media is not: gateways disagree on where the model list lives, how a model says it makes images, what the size field is called, and how a finished video comes back. A dialect reproduces one provider's version of that, so a client can meet the differences without an account or a bill.

Every dialect is on by default under `/dialects/{name}`, followed by the provider's real path. Swap the host, keep the rest:

```text
https://api.venice.ai/api/v1            ->  http://127.0.0.1:11110/dialects/venice/api/v1
https://api.nano-gpt.com/api/v1         ->  http://127.0.0.1:11110/dialects/nanogpt/api/v1
https://ai-gateway.vercel.sh/v1         ->  http://127.0.0.1:11110/dialects/vercel/v1
```

```bash
B=http://127.0.0.1:11110/dialects/venice/api/v1

# Chat models only: media is hidden until you ask for it.
curl -s "$B/models" | jq -r '.data[].id'
curl -s "$B/models?type=all" | jq -r '.data[] | "\(.type) \(.id)"'

# Venice documents additionalProperties: false, so aspect_ratio is a 400 here.
curl -s "$B/images/generations" -H 'Content-Type: application/json' \
  -d '{"model":"fake-image","prompt":"a small blue square","aspect_ratio":"16:9"}'
```

```json
{"details":{"_errors":["Unrecognized key(s) in object: 'aspect_ratio'"]},"error":"Unrecognized key(s) in object: 'aspect_ratio'"}
```

`GET /_fakeagents/dialects` lists every dialect with its routes, real hosts, the official pages it was written from, and what those pages leave open.

## Dialects

Models come from the same [`models`](configuration.md#models) catalog as every other surface, so `fake-image` and `fake-video` work everywhere. Chat completions are served too, and use the OpenAI Chat simulator.

| Dialect | Where the list states the kind | Media requests |
|---|---|---|
| `venice` | `type`, only with `?type=image`, `video`, or `all` | `/image/generate`, `/images/generations`, `/image/edit`, `/video/queue`, `/video/retrieve`, `/video/complete` |
| `xai` | One path per kind (`/image-generation-models`, …), array named `models` | `/images/generations`, JSON `/images/edits`, `/videos/generations`, `/videos/{id}` |
| `deepinfra` | `metadata.tags`, or `type` in `/models/list` (a bare array) | `/images/generations`, `/videos`, `/videos/{id}`, `/videos/{id}/content` |
| `nanogpt` | One path per kind (`/image-models`, `/video-models`, `/audio-models`, `/images/models`) | `/api/v1/images`, `/v1/images/generations`, `/api/generate-video`, `/api/video/status` |
| `siliconflow` | Nowhere; only the `type` and `sub_type` filters tell | `/images/generations`, `/video/submit`, `POST /video/status` |
| `byteplus` | No list | `/api/v3/images/generations` |
| `aimlapi` | `type`, holding an endpoint name | `/v1/images/generations`, `/v2/video/generations` (submit and poll) |
| `ppq` | `type`, only with `?type=` | `/images/generations`, multipart `/images/edits`, `/videos`, `/videos/{id}` |
| `vercel` | `type`, with `language` for chat | — |
| `kilo` | `architecture`; alias entries carry `alias_target` as a string | — |
| `pollinations` | `output_modalities`; `capabilities` is an array | — |
| `requesty` | `supports_image_generation`; `pricing` is an array | — |
| `electronhub` | `endpoints`, a list of paths | — |
| `aihubmix` | `types` in `/api/v1/models`, a comma-separated string; `/v1/models` says nothing | — |

### Image requests

| Dialect | Size | Count | References | Result |
|---|---|---|---|---|
| `venice` native | `width` and `height`, or `aspect_ratio` and `resolution` | `variants` 1–4 | `/image/edit` | `images[]` of base64, or the file with `return_binary`; WebP by default |
| `venice` OpenAI | `size`, eight values | `n` must be 1 | — | `data[]`; `url` is a data URL |
| `xai` | `aspect_ratio`, `resolution` `1k`/`2k` | `n` 1–10 | `image` or `images` objects on `/images/edits` | `data[]`, `url` by default |
| `deepinfra` | `size` in pixels | `n` 1–4 | — | `data[]`, base64 by default |
| `nanogpt` `/api/v1/images` | `resolution`, `aspect_ratio` | `n`, or `nImages`, which wins | `input_references` | `data[]` |
| `siliconflow` | `image_size` | `batch_size` 1–4 | `image` | `images[]`, always `url` |
| `byteplus` | `size`, a tier such as `2K` or pixels | `sequential_image_generation` | `image` on the same route | `data[]`, `url` by default |
| `aimlapi` | `image_size`, `2K`/`4K` or an object | — | `image_urls` on the same route | `data[]`, `url` by default |
| `ppq` | `size` as a ratio | `n` or `num_images` 1–4 | `image_url`, or multipart `/images/edits` | `data[]`, `url` by default |

### Video jobs

| Dialect | Poll | Status words | Finished |
|---|---|---|---|
| `venice` | `POST /video/retrieve` with `queue_id` | `PROCESSING` | The MP4 itself. Branch on `Content-Type` |
| `xai` | `GET /videos/{request_id}` | `pending`, `done`, `failed` | `video.url` |
| `deepinfra` | `GET /videos/{id}` | `queued`, `in_progress`, `completed`, `failed` | `data[0].url`, or `/content` |
| `nanogpt` | `GET /api/video/status?requestId=` | `IN_QUEUE`, `IN_PROGRESS`, `COMPLETED`, `FAILED`, `CANCELED` | `data.output.video.url` |
| `siliconflow` | `POST /video/status` with `requestId` | `InQueue`, `InProgress`, `Succeed`, `Failed` | `results.videos[0].url` |
| `aimlapi` | `GET /v2/video/generations?generation_id=` | `queued`, `generating`, `completed`, `error` | `video.url` |
| `ppq` | `GET /videos/{id}`, HTTP 202 until done | `pending`, `processing`, `completed`, `failed` | `data.url` |

xAI queues a job whose values are invalid and reports `failed` with `invalid_argument` on the poll; only a field of the wrong JSON type is refused at once.

## Unlisted request fields

Most providers do not say what they do with a field they do not list, and silence is the harder bug: the request succeeds and the size or count is quietly wrong. FakeAgents follows the documentation and tells you:

- Where the provider documents that unlisted fields are rejected (Venice's image routes and `/video/retrieve`), the request fails.
- Elsewhere the field has no effect, and `X-FakeAgents-Ignored-Fields` names it (comma-separated, URL-encoded). The header needs `debug.headers`, on by default.

```bash
curl -si http://127.0.0.1:11110/dialects/siliconflow/v1/images/generations \
  -H 'Content-Type: application/json' \
  -d '{"model":"fake-image","prompt":"x","size":"512x512"}' | grep -i ignored
# X-Fakeagents-Ignored-Fields: size
```

For CI, make every dialect strict with `providers.dialects.unknown_fields: "reject"`. `"ignore"` turns rejection off everywhere.

## Errors, polling, and expiry

Scenarios apply as on any other surface. `match.dialects` limits one to some providers; the endpoints are `images`, `videos`, and `chat.completions`. Presets keep their meaning and take the provider's body, and its status where that is documented: `billing` is 402 from Venice, NanoGPT, and PPQ.

```yaml
jobs:
  step_delay: 2s          # time in each state; 0s finishes on the first poll
scenarios:
  - name: venice-out-of-credit
    match: {dialects: [venice], endpoints: [images]}
    respond: {type: error, error: {preset: billing}}
  - name: video-fails
    match: {endpoints: [videos], user_regex: "please fail"}
    respond: {job: {states: [pending, in_progress, failed], error: "simulated provider failure"}}
  - name: link-dies-quickly
    match: {dialects: [siliconflow], endpoints: [videos]}
    respond: {job: {states: [completed], expires_in: 5s}}
```

Result URLs need no key and expire: after 1 hour for SiliconFlow, 24 hours for NanoGPT, BytePlus, and DeepInfra, and after `jobs.expires_after` for the others. An expired URL returns 410.

## Clients that choose a format by hostname

Some clients pick the wire format from the API host, so a local base URL never selects it. Set `providers.dialects.route_by_host: true` and send requests to FakeAgents with the provider's `Host` header, through a hosts entry, a proxy, or a custom dialer. `Host: api.venice.ai` then serves the `venice` dialect at its real paths. It is off by default because those requests otherwise reach the native routes.

```go
client := &http.Client{Transport: &http.Transport{
	DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, "127.0.0.1:11110")
	},
}}
res, err := client.Get("http://api.venice.ai/api/v1/models?type=all")
```

## What is confirmed and what is not

The shapes come from official documentation and public model lists read on 2026-12-24. No paid generation was made, so none of them is proven against a live result. These parts are not stated by the provider and are assumptions here:

| Dialect | Assumed |
|---|---|
| `venice` | Error wording; that the list without `?type=` holds text models |
| `xai` | The body of synchronous errors; HTTP 202 for a pending video (documented for deferred images); HTTP 415 for a multipart edit |
| `deepinfra` | Video status words and the `data[]` item, which the schema leaves open; error bodies other than 422 |
| `nanogpt` | The success body of `/api/v1/images`; the poll body follows the nested examples, while the OpenAPI schema on the same page is flat |
| `siliconflow` | One schema (Qwen-Image) stands in for all image models; 404 for an unknown `requestId` |
| `byteplus` | Error code words |
| `aimlapi` | One schema per kind (Seedream 4.5, Seedance 2.0 Fast) stands in for all models |
| `ppq` | The body of a running or failed video; `type` and `architecture` on media entries |
| `kilo` | `alias_target`, read from the live list and absent from the docs |
| `pollinations` | Every entry field except `id`; the array form of `capabilities` comes from a third-party reading |
| `electronhub` | Endpoint paths of speech, transcription, and embeddings models |

Not simulated: Venice's `download_url` variant and quotes, xAI deferred images and video edits, NanoGPT and DeepInfra image edits, BytePlus streaming, layers, and video, webhooks, and prices. Image content is a solid colour, as elsewhere. WebP output ignores `media.image_file`.

fal, Replicate, and WaveSpeed publish a schema per model rather than one dialect, and image generation through chat (Poe, Vercel) is a chat feature; neither is covered. Together is left out because its docs no longer offer serverless image or video models.
