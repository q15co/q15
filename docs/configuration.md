# Configuring q15

The config surface, the canonical storage contract, and the two policy files a stack mounts: agent
config and proxy policy.

## Config Strategy

q15 uses a narrow container-first runtime contract:

- agent config is a mounted YAML file at `/etc/q15/agent/config.yaml`
- proxy policy is a mounted YAML file at `/etc/q15/proxy/policy.yaml`
- auth credentials are a JSON file at `/etc/q15/auth/auth.json` within a mounted auth directory
- provider, Brave, Gemini, Telegram, and proxy secrets come from env vars or `_FILE`
- service topology, ports, and runtime directories are hard-coded

The fixed runtime contract is:

- `q15-agent`
  - reads `/etc/q15/agent/config.yaml`
  - reads `/etc/q15/auth/auth.json`
  - uses `/workspace`, `/memory`, and `/skills`
  - connects to `q15-exec:50051`
  - connects to Qdrant only when embedding tools are configured
- `q15-exec`
  - listens on `:50051`
  - talks to `q15-proxy:50052`
  - uses `/workspace`, `/memory`, and `/skills`
- `q15-proxy`
  - reads `/etc/q15/proxy/policy.yaml`
  - listens on `:50052` and `:18080`
  - advertises `http://q15-proxy:18080`
  - uses `/var/lib/q15/proxy`
- `q15-qdrant`
  - stores dense and sparse embedding collections for `library`, `zettelkasten`, `semantic`, and
    `core`
  - uses persistent Qdrant storage

`q15-exec` intentionally passes `--option build-users-group ""` to `nix shell`. That keeps Nix
builds on the current container user, which is expected to be `root` in the current runtime images,
because common container seccomp defaults can block `execve` after Nix drops to `nixbld` users. The
container provides the process and filesystem isolation for those builds.

The built-in `browser` skill uses `agent-browser`, Chromium, and NSS tools through `exec`'s
on-demand Nix packages. `q15-exec` supplies the egress proxy and its CA to `agent-browser`, which
uses a separate browser trust store and keeps normal HTTPS certificate verification enabled.

This repo no longer treats runtime wiring as a user-facing config surface.

`/workspace` is the durable working state for a q15 stack. It is expected to preserve project files
and in-progress work across restarts and redeployments, and a new deployment may start with an empty
`/workspace`. Pre-populating `/workspace` before first startup is optional, not required.

## Storage Contract (Canonical)

These paths and inputs apply to the rootless Podman Quadlet and local Compose stacks.

| Runtime path or input                | Owning service  | Storage and configuration                                                                                                        |
| ------------------------------------ | --------------- | -------------------------------------------------------------------------------------------------------------------------------- |
| `/workspace`                         | Agent and exec  | Persistent project files and working state. It may start empty.                                                                  |
| `/workspace/.q15/embed/sources.json` | Agent           | Typed source registry created by `embed_sources`. A source declares its collection, type, and path.                              |
| `/workspace/.q15/embed/state.jsonl`  | Agent           | Incremental embedding and pruning state created by `embed_sync`.                                                                 |
| `/memory`                            | Agent and exec  | Persistent authored identity and notes. Writable in agent and read-only in exec.                                                 |
| `/skills`                            | Agent and exec  | Persistent installed skills and their runtime data.                                                                              |
| `/nix`                               | Exec            | Persistent package store. Podman seeds a fresh named volume from the image. Keep the bootstrap runtime available on first mount. |
| `/var/lib/q15/agent`                 | Agent           | Persistent scheduled-job definitions, run records, and agent state.                                                              |
| `/var/lib/q15/proxy`                 | Proxy           | Persistent proxy state.                                                                                                          |
| `/var/lib/q15-web`                   | Web             | Private volume for passkey credentials, sessions, and the admin socket. Preserve the image's UID 65532, GID 1000, and mode 0700. |
| `/run/q15`                           | Agent and web   | Shared bridge socket directory. The agent writes the socket and web mounts the directory read-only.                              |
| Qdrant storage                       | Qdrant          | Persistent dense and sparse vector collections.                                                                                  |
| `/etc/q15/agent/config.yaml`         | Agent           | Read-only bind mount for providers and agent policy.                                                                             |
| `/etc/q15/proxy/policy.yaml`         | Proxy           | Read-only bind mount for credential aliases and request rules.                                                                   |
| `/etc/q15/proxy/markers.txt`         | Proxy           | Read-only bind mount for outbound request markers when configured.                                                               |
| `/etc/q15/auth/auth.json`            | Agent           | OAuth credentials inside a writable directory mount so atomic refreshes are visible.                                             |
| Provider and API keys                | Agent and proxy | Podman secrets or environment values for enabled integrations. Use `_FILE` variables with mounted secrets.                       |

The authored-memory mount is writable in `q15-agent` and read-only in `q15-exec`. File tools
serialize mutations through the repository lease. Postgres is separately persistent and required:
configure `Q15_DATABASE_URL` / `Q15_DATABASE_URL_FILE`, or `PGHOST`, `PGUSER`, `PGDATABASE`,
`PGPASSWORD` / `PGPASSWORD_FILE` and `PGSSLMODE`. The stack uses one shared database password
secret. Connection strings must not be included in logs or command arguments.

### Ephemeral/Scratch Paths

There are currently no contract-required explicit ephemeral mounts.

Transient data naturally lives on each container's writable filesystem layer by default. Do not
downgrade any contract-required persistent paths (`/workspace`, `/memory`, `/skills`, `/nix`,
`/var/lib/q15/agent`, `/var/lib/q15/proxy`) to ephemeral mounts (anonymous volumes or temporary bind
locations) in long-running deployments.

### Agent Config

Keep the agent file focused on identity, providers, the current model refs, optional tools, and
Telegram policy. Provider discovery is mandatory: there is no hand-written `models:` list.

Example:

```yaml
providers:
  - name: openai
    type: openai-codex

  - name: moonshot
    type: openai-compatible
    base_url: https://api.moonshot.ai/v1
    key_env: MOONSHOT_API_KEY
    discovery:
      models_dev: true

  - name: ollama-local
    type: ollama
    discovery:
      models_dev: true

  - name: ollama-cloud
    type: ollama
    base_url: https://ollama.com
    key_env: OLLAMA_API_KEY
    discovery:
      models_dev: true

agent:
  name: Q15
  history:
    database_url_env: Q15_DATABASE_URL
    embedding_provider: ollama
    embedding_base_url: http://q15-ollama:11434
    embedding_model: embeddinggemma-2:740m
    embedding_dimensions: 768
    embedding_batch_size: 8
    embedding_batch_tokens: 8192
    summary_provider: ollama-cloud
    summary_model: minimax-m3.1-flash
    initial_context_max_tokens: 100000
    initial_context_max_fraction: 0.25
    recent_turns: 4
  tools:
    web_search:
      brave_api_key_env: BRAVE_API_KEY
      ollama_api_key_env: OLLAMA_API_KEY
    embeddings:
      qdrant_url_env: Q15_QDRANT_URL
      provider: openai
      base_url_env: Q15_EMBEDDINGS_BASE_URL
      model: qwen3-embedding:0.6b
      dimensions: 1024
      batch_size: 128
      # hosted alternative: provider: gemini + gemini_api_key_env,
      # model gemini-embedding-2, dimensions 768
    schedule:
      max_jobs: 64
      max_run_turns: 16
  telegram:
    token_env: Q15_TELEGRAM_TOKEN
    allowed_user_ids_env: Q15_TELEGRAM_ALLOWED_USER_IDS
```

Notes:

- provider keys, Brave API keys, Telegram tokens, and Telegram allowed-user lists can come from
  `NAME` or `NAME_FILE`

- `openai-codex` uses `/etc/q15/auth/auth.json` from `q15 auth login`; `openai-compatible` providers
  use `key_env`

- `openai-compatible` `base_url` must be the provider's documented HTTP(S) API root. Include the
  versioned path when required, such as `https://api.deepinfra.com/v1/openai`. Providers such as
  DeepSeek serve the API at a pathless root. Chat and discovery join relative paths onto this value
  (`chat/completions` and `models`); startup discovery reports an unroutable endpoint through
  `list_providers`.

- `ollama` defaults to local `http://localhost:11434` when `base_url` is omitted; set
  `base_url: https://ollama.com` plus `key_env: OLLAMA_API_KEY` for direct Ollama Cloud API access

- TEI embedding servers continue to serve `agent.tools.embeddings` with `provider: openai`, their
  service root in `base_url_env` (for example, `http://q15-tei:80`), and their exact served model ID
  in `model`. The embedding tool owns this fixed model and transport together; provider discovery
  and chat/decision switches do not change them. Existing TEI deployments need no new provider
  declaration or collection re-embedding for this change.

- For `openai-compatible` providers, omit `key_env` for a local unauthenticated endpoint (loopback,
  private or link-local address, or single-label service name). Public hosts require `key_env`. A
  named secret must resolve even for a local service.

- Interactive and decision model selections are runtime state in
  `/workspace/.q15/agent/selection.json`, with no YAML model assignments. At startup a persisted,
  roster-valid selection is restored; an empty or stale slot auto-selects an eligible live model and
  persists the choice. Interactive selection prefers text plus tool calling. `list_providers`
  exposes both slots under `role_selections`.

- Each operation checks its effective capability at dispatch: chat requires `chat` and decisions
  require `decision`. Text or image input does not imply chat generation. A decision-only model
  cannot become an interactive model or chat fallback. A provider model genuinely supporting both
  operations may be selected for both; selecting it for one operation does not disable the other.
  Chat falls back through chat-capable models in live roster order, current model first.

- `decision_check` uses the decision selection. Without one, it reports "role decision: no model
  selected; use switch_model with slot decision". Incoming `type: decision` metadata normalizes into
  the capability with provenance.

- `switch_model` accepts `slot: interactive` (default) or `slot: decision`, validates the required
  capability, and persists the selection before publishing the change. Embedding model changes
  require an explicit collection re-embedding migration; there is no general `embed` switching slot.
  Until the provider-registry migration in #376, embedding model and transport settings stay in
  `agent.tools.embeddings`. Do not change these settings against existing vectors without rebuilding
  the affected collections.

- A dedicated [System One compatible provider](https://docs.typesafe.ai/models) can use
  `type: systemone-compatible`, `base_url: https://api.typesafe.ai/v1`, and
  `key_env: TYPESAFE_API_KEY`. Its `models` array or OpenAI-style `data` array supplies the live
  decision roster. The key is optional for local unauthenticated servers. As with
  `openai-compatible`, the documented API root supplies the path: q15 appends `models` or
  `systemone` without inventing a version segment. `decision_path`, alongside `base_url` and
  `key_env`, overrides the decision endpoint per provider. Compatible roots default to the relative
  `systemone`; Ollama defaults to its native `/v1/systemone`. Relative overrides extend the API
  root; a leading slash replaces its path at the same origin. Full URLs, queries, and fragments are
  refused. For example, `base_url: https://api.solar.example/v2` with `decision_path: /systemone`
  calls `https://api.solar.example/systemone`. Discovery still uses the API root's `models`
  endpoint.

- `decision_check` takes `state` (text, object, or array), `question` (text), and `options` (2-26
  unique strings in preference order). It returns `choice`, `probabilities`, and `confidence`. Ties
  follow option order; confidence measures concentration, not correctness. See the
  [Ollama decision API](https://docs.ollama.com/capabilities/decision).

- With `discovery.models_dev: true`, Providers are matched against the catalog's `api` URL first,
  then a unique provider domain from `api` or `doc`. Ambiguous matches leave metadata unknown. Set
  `discovery.models_dev_provider` to a models.dev provider ID (for example `deepinfra`) when using a
  proxy or an ambiguous endpoint.

- Enrichment requests `https://models.dev/api.json?type=all`: the default models.dev response
  excludes decision models. The catalog only enriches models returned by the configured provider; it
  does not add unavailable models or other providers. Missing metadata remains unknown.

- Provider `capability_overrides` maps native model IDs to capability names and booleans, for
  example `capability_overrides: {model-id: {decision: true, chat: false}}`. Overrides win over
  provider-derived and models.dev-declared evidence, including explicit `false` values.
  `list_models` reports the effective capabilities and their `capability_provenance`.

- `list_models` reports `capabilities_known: false` when capability metadata is unavailable; an
  empty capability list then makes no claim about tool support. `structured_output: null` means that
  support is unknown. Capability filters include confirmed matches only.

- DeepInfra's roster tags identify chat models. Entries tagged only for embeddings, images, audio,
  or video are excluded from the chat roster, even when enrichment is disabled.

- This file is re-read on every roster tick, every 10 minutes. An edited provider list is applied
  without a restart once it loads, its keys resolve, and it discovers at least one model. An edit
  that fails any of those is refused whole: the previous providers keep running, and
  `list_providers` reports why under `config_reload`. A rotated secret file on its own is not a
  change to this file, so it still needs a restart.

- Only the `providers` section reloads; changes to `agent` settings require a restart. Model
  selections are runtime state, so they survive a provider reload and are re-checked against the
  live roster at dispatch.

- For Ollama Cloud, create an API key from the Ollama account settings, expose it as
  `OLLAMA_API_KEY` or `OLLAMA_API_KEY_FILE`, and use native Ollama model names such as
  `gpt-oss:120b`; browse the current cloud model catalog at `https://ollama.com/search`

- `agent.tools.web_search` is optional. Set `brave_api_key_env` and/or `ollama_api_key_env` to
  enable `web_search`; any single provider key is enough. Each name resolves through `NAME` or
  `NAME_FILE`. Requests rotate across the configured providers and are throttled per provider (Brave
  1.1s to respect the free tier's ~1 request/second, Ollama 250ms). A provider that fails three
  consecutive times is skipped for 60s so a dead backend does not cost every other call a full
  client timeout.

- `agent.tools.embeddings` is optional; omit it to disable `embed_sources`, `embed_sync`,
  `embed_search`, and `embed_status`

- `agent.tools.embeddings.provider` selects the embedding backend: `openai` for any
  OpenAI-compatible `/embeddings` endpoint such as TEI, OpenAI, Jina, or Ollama `/v1/embeddings`, or
  `gemini` for hosted Gemini. Omitting `provider` defaults to `gemini`; the checked-in Compose
  stacks set `openai` against the local TEI service

- `provider: openai` resolves `api_key_env` through `NAME` or `NAME_FILE`; setting only
  `base_url_env` targets that base URL without an API key (local unauthenticated endpoints such as
  TEI). `model` and `dimensions` are required for the openai provider

- `batch_size` bounds per-request embedding batches; omit it or set `0` to use the provider default
  (gemini 32, openai 128)

- changing the embeddings provider, model, or dimensions invalidates existing sync state and
  triggers a full dense re-embed; collections recreate automatically at the configured dimensions on
  the next sync. Run `embed_sync` with `full: true` after switching, and see the Gemini-to-TEI
  migration runbook in [deploy/compose/README.md](../deploy/compose/README.md)

- `agent.tools.schedule` controls agent-created scheduled jobs. When omitted it allows up to 64 jobs
  and caps each run at 16 model/tool turns

- each scheduled model attempt fails after 60 seconds without streamed text or reasoning. Each
  nonempty text or reasoning fragment starts a fresh interval. Context preparation has a five-minute
  deadline, and each tool call has a six-minute deadline. The job has no overall wall-clock cap.

- each job declares its own `allowed_tools` when it is created or updated. The main agent selects
  only the capabilities required by that job; an empty list runs without tools

- create/update rejects tool names outside the current scheduled-run catalog. If a persisted tool
  later becomes unavailable, the job remains intact but its run fails closed until the tool is
  restored or the job policy is updated; q15 never substitutes another tool

- each job also chooses a context profile: `minimal` (the default) receives trusted run
  identity/timing plus the isolated scheduled task, while `agent` adds the main agent's system
  envelope, core memory, skill catalog, and bounded conversation context. Context selection does not
  add tool capabilities beyond the job's `allowed_tools`

- `schedule_runs` queries owner-scoped archived run records and exact status aggregates. It is the
  source of truth for execution counts; transcript messages and notification text are not

- each scheduled job pins an exact provider/model pair. If that target leaves the live roster, q15
  never falls back to another model: recurring jobs record the unavailable occurrence and continue
  their normal cadence, while one-shot jobs remain active and retry. Unavailable notifications are
  suppressed only after the transport acknowledges delivery; a failed delivery leaves the transition
  open for the next occurrence

- embedding search stores provider dense vectors (Gemini by default) and Qdrant-generated BM25
  sparse vectors, then uses hybrid dense+sparse search by default

- `embed_sources` action `delete_collection` deliberately drops one Qdrant collection and clears
  matching sync state; the next `embed_sync` recreates it from configured sources

- embedding sources are typed records under `/workspace/.q15/embed/sources.json`; use
  `source_type: chunked_markdown_tree` for pre-chunked Markdown libraries such as
  `/workspace/library/<author>/<work>/chunks`

- `chunked_markdown_tree` treats each Markdown file as one embedding unit and loads sibling
  `meta.yml`; EPUB/PDF ingestion is not part of this path

- provider discovery is mandatory; provider rosters are the source of truth for available models and
  capabilities

- interactive model switches are explicit provider/model selections persisted under
  `/workspace/.q15/agent/selection.json`. Use `list_providers`, `list_models`, `switch_model`
  (including `slot: decision`); switches are checked before persistence. The chat fallback chain is
  the live roster in discovery order with the current model first, filtered to chat-capable models.

- conversation context is configured under `agent.history`, independently of library search and
  interactive/decision selection. See
  [Postgres history configuration and cutover](postgres-history-cutover.md). The old cognition jobs,
  per-job model overrides and flat `memory_*` configuration keys are removed.

- current inference is intentionally text-first; image-input and tool-calling requirement inference
  land when canonical request signals for those modes are available

- conversation memory lives in Postgres; authored identity and notes live under `/memory`

- `BRAVE_API_KEY` / `BRAVE_API_KEY_FILE` is the default Brave web-search secret name used by the
  checked-in deployment examples

- `Q15_GEMINI_API_KEY` / `Q15_GEMINI_API_KEY_FILE` is the default Gemini embedding secret name used
  by the checked-in Compose examples

#### Asynchronous sync

`embed_sync` runs as a managed background job and takes `wait_seconds` (default 30, capped at 300).
The call blocks until the sync finishes or the window elapses, and returns the job plus the final
result when completed; otherwise it returns the still-running job snapshot with a note.
`wait_seconds: 0` returns immediately. Jobs run on a context detached from the conversation, so
interrupting a waiting turn (for example with Telegram Stop) never kills the in-flight sync: the
tool call reports the still-running job with a note and the sync continues in the background. Poll
`embed_job` to completion before reporting a sync as done.

`embed_job` inspects or cancels those jobs: `action: status` (optional `job_id`; omit it for the
active job) and `action: cancel` (required `job_id`). It registers alongside the other embedding
tools whenever `agent.tools.embeddings` is configured. Only one sync runs at a time; starting
another fails with an error naming the running job. Progress counters are cumulative across the
whole sync run.

Job tracking is in-memory: only the ten most recent finished jobs are kept, and everything is
forgotten on restart. Durable progress lives in `/workspace/.q15/embed/state.jsonl`: syncs
checkpoint in batches (embed, upsert, record state), so a cancelled or interrupted sync keeps all
completed batches and the next `embed_sync` re-embeds only the remainder.

## Proxy Policy

Proxy policy controls destination rules, outbound request scanning, and secret-backed request
mutations. Use `q15 proxy-policy` to print a starter policy and `q15 proxy-policy --check PATH` to
validate edits. Recreate `q15-proxy` to load changes to the policy or marker file, then restart
`q15-exec` to refresh its proxy profile.

Schema version 3 requires `egress`. Update `schema_version` from `2` to `3` before loading an
existing version 2 policy. Set `egress: {}` to allow all destinations. Add rules under `egress.deny`
with a name, `match_hosts`, and optional `ports`. Rules apply to HTTP and CONNECT. Ports default to
80 and 443. A host such as `*.example.com` matches one subdomain label.

Each `egress.tunnel` entry names one exact `host`, one `port`, and a `reason`. A matching CONNECT
opens a raw TCP tunnel and logs its duration and byte counts. A matching deny rule takes precedence.
The proxy inspects other CONNECT traffic as HTTP over TLS. Raw tunnels are trusted exceptions to
request scanning. Destination policy refusals return `403` with
`X-Q15-Proxy-Error: destination_denied` and identify the matching rule.

The example Compose policy sets `egress.markers_file` to `/etc/q15/proxy/markers.txt`. Compose
mounts the comment-only `deploy/compose/markers.txt` there, read-only and only in `q15-proxy`.

For a new Quadlet stack, save the output of `q15 proxy-policy` to `StateDir/proxy-policy.yaml`. The
starter policy sets the stack's proxy bypass list and declares no credentials or request rules. Add
the secrets, rules and environment mappings you need to that file.

The Quadlet renderer reads that YAML and mounts each `proxy.secrets` alias as a private Podman
secret in the proxy. Use lowercase Podman secret names. For example, `example-key` sets
`EXAMPLE_KEY_FILE=/run/secrets/example-key`. Provision the named secrets before starting the proxy.
`q15 up` starts installed units. If you manage the units yourself, keep their `Secret=` and
`Environment=` entries in sync with the aliases and reload the systemd user manager after edits.

The starter policy leaves `egress.markers_file` unset. To opt in to marker matching, place a marker
file in the stack's state directory and set `egress.markers_file` to `/etc/q15/proxy/markers.txt` in
that policy. Add this drop-in at `<stack>-proxy.container.d/10-markers.conf` in your Quadlet
directory, using the actual absolute host path to the marker file.

```ini
[Container]
Mount=type=bind,source=/absolute/path/to/state/markers.txt,destination=/etc/q15/proxy/markers.txt,ro
```

Reload the systemd user manager before recreating the proxy with the new drop-in.

Put one marker per line and keep populated files outside version control. To use a populated file
with Compose, override the host source of the marker bind. Blank lines and lines whose first
non-whitespace character is `#` are ignored. Matching is exact and case-sensitive, including any
leading or trailing spaces on marker lines. At startup the proxy logs the path and the number of
markers loaded, which is zero for the comment-only file. If the configured file cannot be read, the
proxy fails to start and reports the path. If `egress.markers_file` is omitted, the proxy logs that
no egress marker file is configured and uses an empty marker set.

After applying request rules, the proxy scans request methods, bodies, URL paths and query strings,
headers, and trailers for markers, including rule-injected values. Leave values injected by request
rules out of the marker list, since a match blocks legitimate requests that use those values. The
scanner recognizes gzip, deflate, Brotli, percent encoding, base64, hex, and multipart headers and
payloads. Upgrade handshakes go through the same scan before forwarding, and post-upgrade traffic is
relayed outside the scan.

The scan has a fixed limit of three layers along each chain of nested encodings. Each decoding step
and each multipart envelope consumes one layer. A gzipped multipart upload uses two layers before
the proxy scans the parts, leaving one layer per part. Workflows that need more layers must reduce
the nesting in the request.

Response bodies stream through the proxy. `egress.max_body_bytes` defaults to 32 MiB (33,554,432
bytes). It bounds the incoming body, cumulative output from declared codecs, and combined decoded
multipart payload. An upload larger than the cap fails, and the operator can raise the cap if a
workflow needs it. The scan limits parsed request metadata to 1 MiB across the method, URL path,
query, host, headers, and trailers.

Scan refusals return `403` with the same class in the response body and `X-Q15-Egress-Block`.
`marker` means the request matched a configured marker, and `oversize` means the request body,
decoded output, or request metadata exceeded its cap. `unreadable` means the proxy could not read
the incoming body or, with markers loaded, could not complete inspection. That includes malformed
multipart bodies and unsupported or invalid declared encodings. Reaching the depth limit with
another recognizable encoding also causes a refusal, including percent escapes and base64 or hex
tokens. At that depth, a long identifier that resembles an encoded token can trigger the same
refusal. Invalid UTF-8, multipart content-type mismatches, and upgrade requests (`protocol_upgrade`)
are logged as advisory anomalies.

The egress decision log includes the `reason` and `location` of a block. An `inspection_failure`
identifies the cause, and `content_coding` identifies the codec when available. A marker match adds
`marker_line`, the one-based line number in the loaded marker file.

The proxy builds the System One review input before injecting credentials. It includes the
destination, method, decoded path and query, normalized content type, eligible headers and body
evidence. The input excludes URL userinfo. Matched path and query placeholders and managed headers
appear as `[managed credential]`. Paths and encoded queries have a 2 KiB limit each. Headers have an
8 KiB review limit. The proxy verifies upstream HTTPS certificates against its system trust store.

Both modes check for configured secret values, placeholders, compact tokens, private keys and common
credential fields locally before sampling text. If a credential is detected, the proxy withholds the
request from the decision provider. Enforce mode holds it for local approval when eligible. Shadow
mode continues normal forwarding. The proxy checks for managed values and compact tokens in any
field. For pasted logs it also uses the same credential field names as for structured data. It
cannot identify every opaque value, disguised secret or credential visible in image pixels.

The proxy checks for recognizable token formats and credential assignments locally in Go. It uses
the field name and the shape of the value together to distinguish potential credentials from
ordinary identifiers. The checks require no external scanner, downloads or rule files.

In enforce mode, the proxy automatically protects
[temporary response tokens](#temporary-response-tokens) from supported APIs. A raw JWT in a later
request still goes through the local credential check.

The proxy decodes declared encodings, recognizable whole-body Base64 and gzip wrappers, and up to
128 multipart parts within the three-layer limit. Configured marker checks cover the full body
before any model call. The proxy includes up to 32 KiB of text, including multipart filenames and
fields. For longer text it samples the beginning, middle and end. For opaque binary data with a
non-text media type, such as a Git pack or video attachment, it includes the type, size and any
readable prefix. The model cannot inspect the binary contents or listen to audio.

The proxy recognizes PNG, JPEG and WebP images in raw bodies, multipart attachments, Base64 bodies,
image data URLs and Base64 strings in JSON. It replaces recognized image strings in the review text
and attaches up to four previews to the same decision. Each preview preserves the aspect ratio and
fits within 1,000,000 pixels, 1,600 pixels per side and 2 MiB. The proxy never upscales. It
re-encodes the pixels without the original metadata and flags detected EXIF location metadata.
Unreadable supported images and sources over 16,000,000 pixels or 16,384 pixels per side cause an
incomplete review. The proxy forwards the original bytes, including any metadata, on approval.

The review log records `body_bytes`, `review_images` and any `partial_review` reasons. Sampled text,
opaque content and excess images count as partial and can still be allowed. The model can miss
private details in omitted content or small text in a resized screenshot. Hard failures such as
unreadable encodings appear under `input_omissions`. Raw review text and images stay out of logs.

To enable review for traffic authorized to go to Ollama Cloud, configure a model and a mode:

```yaml
egress:
  decision:
    model: clef
    mode: shadow
```

Review requires `OLLAMA_API_KEY` or `OLLAMA_API_KEY_FILE` in the proxy. The Quadlet renderer mounts
`ollama_api_key` for review when `egress.decision` is set. This does not grant commands access to
that key. An absent `egress.decision` leaves review disabled. Both modes send eligible, sanitized
evidence and image previews directly to Ollama Cloud. Enable review only for traffic authorized to
share that information with Ollama. Marker scan failures, incomplete inputs, trailers and protocol
upgrades skip the model call. CONNECT handshakes and explicit raw tunnels keep their existing
destination policy.

The reviewer asks four questions and applies the Clef calibration cutoffs for sensitive disclosure
(0.4781), credential exposure (0.5703), hateful content (0.2286), and concrete reputational risk
(0.3159). A score at or above any cutoff holds the request. These cutoffs were fitted to synthetic
examples. Shadow results on your own traffic are useful for assessing the rate of false holds.

The proxy has built-in read rules for `nix-cache-info`, hash-named `.narinfo` metadata, and
hash-named NARs on `cache.nixos.org`, the public flake registry, and the `nixpkgs-unstable` channel
tarball and its versioned `releases.nixos.org` destination. Additional `egress.allow_reads` rules
name an exact host and a regular expression matching the full escaped URL path. These rules apply to
bodyless HTTPS `GET` and `HEAD` on port 443. The proxy drops `If-None-Match` and uses a fixed user
agent for bypassed reads. Query strings, other unsupported headers, authentication, and matching
request mutation rules keep the request on the normal review path. Destination and marker checks
still apply. The proxy logs the matched rule name as `review_bypass`.

In `enforce` mode the proxy requires the HTTP `Host` to match the reviewed destination and accepts
GET, HEAD, POST, PUT, PATCH, DELETE, and OPTIONS. It validates HTTP framing, removes
connection-local headers, and sends eligible end-to-end headers to Ollama Cloud for review,
including custom headers. Approved requests preserve the reviewed values. Header values such as
`Referer` can contain private data. `Authorization`, recognized API-key headers, and names
configured to carry proxy credentials require a matching credential rule. Managed header values
appear as `[managed credential]` in the review input. The proxy injects real credentials after
review. Unsupported or incomplete metadata returns HTTP 403 with `decision_incomplete` and a reason.
In `shadow` mode the proxy logs these decisions and uses the existing deterministic forwarding
policy.

Clients can replay ordinary session and preference cookies without a credential rule. The proxy
checks the original `Cookie` header against the header size limit and configured markers. It checks
cookie names and values locally for secrets, placeholders and recognizable tokens. In both modes the
reviewer sees `cookies_withheld` in `partial_review` and assesses the rest of the request. Cookie
contents stay out of the model input and approval preview. The proxy forwards the original header
when the request is allowed.

Configuring `set_header` or a placeholder binding for `Cookie` reserves that header across the
policy. In enforce mode a request carrying it must match the configured host, path and header
binding. Adding another cookie to a bound placeholder value still fails with `unsupported_header`.

A matched credential rule can supply an entire header through `set_header` or `set_basic_auth`. For
`proxy.env` and `replace_placeholder`, use an optional `header` binding to match the full header
value before substituting the credential. For example, an API-key provider might use
`header: {name: X-Api-Key, value: '{placeholder}'}` and a cookie might use
`header: {name: Cookie, value: 'session={placeholder}'}`. Existing header mappings without a binding
accept an exact `Authorization` bearer or token placeholder in enforce mode. Custom credential
headers use a binding. The proxy still applies destination and path rules before substitution.

When the proxy injects a credential, it masks exact copies of the injected secret in the streamed
response body, including copies split across reads. It drops response trailers. A reflected secret
in the response status or headers, or a remaining unsupported response encoding, returns HTTP 502
after the upstream request has already been sent. This check runs locally even when model review is
disabled. Transformed copies and traffic after a protocol upgrade are outside its scope.

Each proxy allows four concurrent cloud reviews and starts up to two per second with an eight-call
burst. In enforce mode, overload returns HTTP 503 with `decision_overloaded` and `Retry-After`.
Provider failure or timeout also returns HTTP 503. The decision timeout is ten seconds. The
`proxy egress review` log records the recommendation, flagged risks, duration, and provider token
usage. Cloud review discloses the supplied state to Ollama. The reviewer assumes it has no
independently verified consent to share private information.

In the q15-web sidebar, **Approvals** shows a badge for new requests. Opening or refreshing the
queue clears the badge for the requests shown. Open a request to inspect its method, destination,
redacted URL, headers, body preview and any reviewed images. A warning identifies partial reviews.
The original client waits up to 90 seconds and can time out sooner. **Approve and send once**
resumes that request with normal credential injection, marker checks and response protection. The
client receives the upstream response so a multi-step command can continue. **Discard request**
declines it. Expiry, client disconnect while waiting or proxy restart ends the hold. There is no
independent replay. If delivery cannot be confirmed after approval, check the destination before
retrying.

The proxy retains up to 64 pending requests with a combined 64 MiB budget for request data and
previews. A hold that cannot fit stays blocked without an approval action. Only new credential uses,
local credential holds and model holds associated with an exec trace are eligible. Deterministic
denies, scan failures and provider failures have no approval action. The approval channel uses the
authenticated, sealed browser connection and a Unix socket shared by the agent and proxy.

When the proxy queues or resolves a hold, `exec` and `exec_read` can return early. The agent sees
the destination, approval state and upstream HTTP status when available. These notices stay separate
from command output and omit approval IDs, request contents and response bodies. Use `exec_read` on
the same session with the last event cursor and `wait_seconds` to wait for another change or command
exit. A receipt describes one request. The command can still be running. The proxy retains the
latest 256 outcomes in memory.

The opt-in `TestOllamaEgressEvaluation` runs the production reviewer against labeled synthetic
requests. It reports missed disclosures and other missed holds, false holds, latency, and token
usage for each data split. The four-risk sets also report per-risk disagreements. Only the fixture
request evidence goes to Ollama Cloud. Reference labels and rationales stay local, and the test does
not forward any request to the destinations named in the fixtures. Cloud scores can change over
time. The evaluation reports disagreements so operators can compare runs.

```bash
Q15_RUN_OLLAMA_REVIEW=1 \
  OLLAMA_API_KEY_FILE="$PWD/deploy/compose/secrets/ollama_api_key" \
  go test -C systems/proxy -v -count=1 ./internal/proxy -run '^TestOllamaEgressEvaluation$'
```

### GitHub CLI example

The example in `deploy/compose/proxy-policy.yaml` configures access for `gh`.

```yaml
schema_version: 3

egress:
  markers_file: /etc/q15/proxy/markers.txt

proxy:
  no_proxy:
    - localhost
    - 127.0.0.1
    - ::1
    - q15-proxy
    - q15-exec
  set_lowercase_proxy_env: true
  secrets:
    - github_token
  rules:
    - name: github-api
      match_hosts:
        - api.github.com
        - uploads.github.com
  env:
    - name: GH_TOKEN
      secret: github_token
      rules:
        - github-api
      in:
        - header
```

This example gives `gh` a `GH_TOKEN` placeholder for GitHub REST, GraphQL and release uploads. If
your GitHub rule already covers `api.github.com`, add `uploads.github.com` for asset uploads.
Compose mounts `deploy/compose/secrets/github_token` in the proxy. The token must have the
repository permissions needed by the command. Git over HTTPS uses separate authentication. For a
private repository, scope a `set_basic_auth` rule on `github.com` to the repository's
`/OWNER/REPO.git/` path with username `x-access-token` and secret `github_token`.

In enforce mode, signed HTTPS download redirects pass through with the original `Location`. Treat
these URLs as sensitive. The proxy remembers a digest of up to 256 redirects per exec command for
one minute. For a bodyless GET or HEAD to the same HTTPS destination, escaped path and exact query,
it masks the upstream signature and token fields during review. The destination, remaining query
fields, headers and marker checks still apply. Changed URLs and URLs copied into another command go
through normal credential checks. The download host needs no GitHub token.

### Temporary response tokens

In enforce mode, a command that authenticates using a managed HTTPS header can receive a JWT from
the API. The proxy keeps the original in memory and signs a substitute with a fresh local key. The
client can read **all original claims**, including any private values in them. Clients that verify
the issuer signature or rely on the exact token bytes are incompatible. The proxy relies on verified
HTTPS for provenance and checks the JWT time claims without verifying the issuer signature.

Keep the existing `proxy.env` and `proxy.rules` mappings for the underlying credentials. Upgrade
exec, proxy, agent and web together. New token uses require no host policy edits or restarts.

1. When a command first tries to use a substitute, open **Approvals**. Check the issuing endpoint,
   destination and field, along with the rest of the request. **Allow once** resumes that single
   request. **Allow and remember** also authorizes future matching uses. **Deny** discards it.
1. Exact paths are the default. For a final UUID or 16–128 hexadecimal characters, you can choose
   the displayed pattern instead. For example, `/files/{hex:32}` accepts a final 32-digit hex
   segment. Verify that every ID covered by the pattern is appropriate. Earlier segments stay fixed.
1. Open **Rules** to revoke a saved rule immediately. If the client disconnects or the 90-second
   window closes, the proxy can show a suggestion there for up to 24 hours. **Save for future
   requests** never replays the expired request. Restarting clears these in-memory suggestions.

Each rule binds both HTTPS hosts and ports, methods, paths, response field, destination placement
and the managed credential mapping. A different host requires explicit approval and must share the
same registrable domain and port. The proxy uses the public suffix list, including private suffixes.
Check that you trust both hosts. There are no wildcard hosts. Queries remain subject to normal
review and do not select a token rule. A rule only permits credential use. The normal destination,
marker, credential and decision checks still apply to every request.

The proxy stores up to 128 saved rules in `credential-rules.json` in its existing state directory
(`/var/lib/q15/proxy` by default). Keep this volume private and persistent. It includes route and
field names and an identifier for the configured credential mapping. It excludes tokens, claims,
query strings, header values and request bodies. Rules apply across commands on this proxy until
revoked. Each command must still obtain its own token.

#### Supported exchanges

- Discovery covers verified HTTPS JSON responses to managed header requests and approved temporary
  credential uses. Use canonical paths and header-only credential mappings. The proxy buffers up to
  4 MiB of JSON. It replaces up to 16 JWT strings in successful responses. A malformed, oversized or
  ambiguous protected response can return HTTP 502 after the upstream operation has run. Tunnels,
  non-JSON bodies and unmanaged responses are outside discovery.
- Send one literal substitute as an Authorization bearer token, a JSON string field, or a JSON field
  inside a named multipart form part. Use uncompressed requests. A batch upload can return a second
  token for a publish request. Each distinct handoff has its own approval.
- The proxy redacts substitutes in decision requests and approval previews. It restores the original
  after approval and checks validity again before sending. Treat the substitute and exec proxy URL
  as sensitive. Together they can authorize a matching operation while the command runs.
- The proxy retains at most 256 JWTs of up to 8 KiB each. They expire at the earlier of the upstream
  expiry and one hour. Closing the exec command stream or restarting the proxy discards them.
  Missing sessions, invalid uses and exhausted token storage fail closed.
