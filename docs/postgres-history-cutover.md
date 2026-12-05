# Postgres conversation history cutover

This is one cutover. The new runtime reads and writes conversation history only in Postgres. Qdrant
library search keeps its existing collections and embedding model bindings. Authored identity and
skills remain files. All old cognition jobs, including verification review, are removed.

## Database and models

Use a dedicated database for each stack. PostgreSQL 17 with pgvector 0.8.7 is covered by the
integration tests. The existing AGE-enabled container can be used: migrations create only the
`memory` schema, pgvector when absent, and `public.q15_memory_schema_version`. Other schemas and
extensions are left alone. Native full-text search needs no additional extension. Runtime startup
applies versioned, embedded Goose migrations under a Postgres advisory lock; sqlc generates the
typed queries.

Provide `Q15_DATABASE_URL` or `Q15_DATABASE_URL_FILE`. Alternatively, configure `PGHOST`, `PGUSER`,
`PGDATABASE`, `PGPASSWORD` or `PGPASSWORD_FILE`, and `PGSSLMODE`; the shipped container network uses
`disable`, while a remote connection should set its appropriate TLS mode. Compose and Quadlet share
one password secret between Postgres and the agent. Database credentials belong only to the agent
and Postgres, not to exec or web. Back up the database independently of authored files.

The generic local installer profile pins summaries to its initial local Ollama model. Changing the
interactive selection does not change that summary binding. Hosted profiles without a native Ollama
chat provider add an explicit Ollama Cloud summary provider and require its `OLLAMA_API_KEY` secret.
For Hermes and the history backfill, use the existing Cloud subscription and MiniMax binding below.

Example agent settings, alongside an existing `ollama-cloud` provider and its credential:

```yaml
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
    retrieval_limit: 6
    min_similarity: 0.35
```

`embedding_batch_size` limits the number of texts sent in each embedding request.
`embedding_batch_tokens` sets both native Ollama's `num_batch` processing capacity and `num_ctx`
context, defaulting to 8192 tokens (configurable from 1 to 65,536). Non-causal embedding models need
each complete input, including the retrieval prefix, to fit both limits even when the model supports
a larger context window. Increase this setting if Ollama rejects an input because either limit is
too small; larger values can use more GPU memory. Inputs are never silently truncated.
OpenAI-compatible embedding providers ignore this setting.

Both initial-context settings cap the same starting request, in different units:

- `initial_context_max_tokens` caps its estimated token count (default 100,000).
- `initial_context_max_fraction` caps its share of the selected model's discovered context window
  (default 0.25).

The starting target is the smallest of those two caps and the model's usable input capacity. With
these defaults, a 1,048,576-token model starts with at most 100,000 estimated tokens, a
128,000-token model with at most 32,000, and an 8,192-token model with at most 2,048. These are
ceilings: relevant history can use less space. Counts include instructions, tool definitions, the
user message and request metadata.

History is selected for the first model attempt and stays fixed throughout that user turn. A new
user message starts a new assembly. Mandatory instructions, tool definitions and user input are
preserved even when they exceed the assembly target, provided they fit the model window; optional
history is left out in that case.

When upgrading, rename `working_budget_tokens` to `initial_context_max_tokens` and
`context_window_fraction` to `initial_context_max_fraction`. Remove `model_budget_tokens`,
`recent_history_fraction` and `max_request_bytes`. Retired keys are rejected by configuration
loading. Omit the two new settings to use the defaults above, or set both explicitly to tune
starting context.

Every provider request can use the selected model's full context window minus an output reserve of
up to 8,192 tokens and a five-percent safety reserve. A model's smaller output limit reduces the
output reserve. These reserves also bound assembly for small models. The assembly target does not
limit subsequent model/tool steps, and current-turn tool results and reasoning text remain intact
while they fit. Unknown model capacity uses the smaller of the assembly ceiling and 16,000 tokens as
a conservative fallback.

Token estimates use the bundled o200k_base tokenizer over message text, tool schemas and framing,
with a 25 percent margin and a separate media allowance. They are estimates for other model
families, not exact provider tokenizer counts. Logs compare estimates with provider-reported input
usage when available. Encoded request bytes are measured for diagnostics; request fitting is
controlled by the model's token capacity. No additional model calls or cloud recall benchmark are
used for calibration. If tokenizer initialization or counting fails, UTF-8 byte counts replace text
token counts, with the same margin, framing and media allowances. The fallback continues to enforce
the token ceiling rather than failing a turn because its tokenizer is unavailable.

Automatic context retains up to four recent turns and searches only generated summaries for relevant
older work. There is no fixed wall of preceding summaries. Recent history receives one third of the
remaining history allowance and relevance receives two thirds; unused space can be borrowed. Weak
matches do not fill otherwise empty space. Whole recent turns can be represented by their summaries,
and copied tool evidence is shortened before dispatch. Original stored messages remain intact.
Keyword-only fallback matches are labelled and evicted before semantic matches and continuity. The
assembled history is reused for each model attempt and tool step. Only actual model-window pressure
triggers further history trimming or shortening of current-turn evidence. If the request still
cannot fit, it fails before dispatch. There is no active-run summarization.

Each request includes an `agent_build` tag identifying the running executable's Git commit and
whether its source contained local changes. `make build-agent` embeds these values automatically;
the image publishing workflow supplies them to the container image build. Custom builds can set
`Q15_BUILD_COMMIT` and `Q15_BUILD_MODIFIED` as build arguments. Unavailable provenance is shown as
`unknown`; the runtime never infers its version from the workspace checkout or conversation history.

A `context_window` tag reports the actual attempt's model reference, estimated input tokens, working
input capacity, remaining capacity, discovered model capacity, output reserve and safety reserve.
The usable input capacity is the window-derived request ceiling, rather than the assembly target. It
is also labelled with the running executable's commit, source modification state and build
provenance. The note explicitly distinguishes this current state from version claims in conversation
history. It is rebuilt after each tool step and model change. The full request, including tool
definitions and an allowance for these counters, remains inside the configured limits. The tag is a
request-only user-role note at the tail, preserving the stable system instructions and preceding
conversation for provider prefix caching. It does not become part of the stored conversation. The
fitter counts each candidate request once and reserves space for the note; no self-referential
counter loop is needed. History labels also report token estimates for the shown turn content.
Provider-reported usage may differ. Unknown model capacity and reserves are labelled explicitly.

Delegated subagents use their own model's full usable context window. Their context contains the
delegated task, skills and their own work; parent history is not loaded automatically. Full tool
results remain in the session transcript, while the provider copy is shortened only under actual
capacity pressure.

Each delegated request also receives a request-only `turn_budget` note. One turn is one model
response and any tools it requests; remaining turns include the current request. The note also
explains in natural language how many further turns will be available after the response. On the
last turn it explicitly says to make no tool calls, give the final answer and stop. `max_turns`
defaults to 96 and is shared across queued follow-up messages. The last turn is reserved for a final
answer: the provider receives no tool definitions, and the engine refuses any returned tool calls
without executing them. Each refused call receives an error result stating that it was not executed,
so the recorded conversation retains matched calls and results. The turn-budget instruction follows
the token metadata at the end of the request; both notes are included in fitting. Exhausted sessions
report `turn_budget_exhausted` with their actual session limit. A limit of one permits only a final
answer. An empty final response stops without a retry. Near the limit the note asks the subagent to
finish essential work and report what remains unfinished. Provider errors or output truncation can
still prevent a normal completion; removing tools cannot force a remote provider to return a
particular finish reason.

`history_search` still searches original messages and summaries by meaning and matching words.
`history_read` starts with the user's message, the final assistant answer and a paginated list of
supporting tool results. Start with `turn_id`; copy returned `read`, `next` or `next_evidence`
arguments rather than guessing part IDs. `view: evidence` pages the supporting results;
`view: source` walks every stored part, including reasoning and provider replay. A supplied
`part_id` reads that source directly from SQL. Text offsets count UTF-8 characters; base64 payload
offsets count original bytes. `limit` is 1–4,096 units. Reasoning replay has a separate field and
follows portable text automatically. There is no whole-turn JSON marshal. JSONB payloads preserve
structured values and opaque signature/encrypted strings; JSON whitespace and object-key order are
not preserved. The supported adapters consume JSON values or opaque string fields, rather than a
signature over serialized JSON formatting.

`q15 memory status` reports summaries, chunks, both vector counts, failures and the prepared space.
An identical repeat import preserves readiness; an expanded frozen source requires preparation
again. Summaries are rebuildable by prompt version; automated digest auditing remains outside this
reset.

For existing TEI deployments, `embedding_provider: openai` with an explicit TEI endpoint, model and
dimensions is supported independently of the library binding. A different embedding model, dimension
or input prefix is a different space; backfill and prepare it before switching runtime
configuration. The 768- and 1024-dimensional spaces have partial HNSW indexes. Other supported
widths use exact vector distance. Lexical indexes remain available while embeddings are offline.

Ollama must support the chosen model. EmbeddingGemma 2 requires Ollama 0.40.4 or newer; shipped
Ollama container definitions use 0.40.7. Pull the model explicitly before preparation. Confirm GPU
execution and measure warm query/batch latency on the deployment host before choosing it for
production. A version refusal is not CUDA evidence. Do not change the library's embedding collection
to test conversation embeddings.

## Import and prepare

Build the matching management binary with `make project-setup` and `make build-q15`. Run it where
the frozen source snapshot, database network and required provider credentials are accessible. With
a container deployment this can be a separate management container or an operator shell with
equivalent network access. Do not start a second agent runtime for migration.

To reduce downtime, the bulk import and backfill can first run against a frozen, consistent copy
while the old agent continues serving. Postgres remains a preparation database at that point. At the
final cutover, stop the old agent, take a fresh frozen snapshot, repeat import and verification, and
backfill the remaining turns before preparation. There is still only one serving cutover and no dual
write path. Never import a directory that the old agent is actively changing.

1. Stop the old agent so neither conversations nor old cognition jobs can write. Preserve a backup
   of its complete memory root and database. Take a frozen filesystem snapshot of the legacy root,
   including `history/state/head.json` and every file under `history/turns/`. Keep private snapshots
   outside the source repository. A committed Git archive is also suitable if it includes every
   completed turn and the corresponding head state.

1. Provide the target database credential through the environment or a secret file. Import the
   snapshot with the exact configured agent name:

   ```bash
   q15 memory import --agent Q15 --memory-root /private/frozen-memory
   q15 memory import --agent Q15 --memory-root /private/frozen-memory --verify
   ```

   Import accepts the current legacy schema 5, maps its numeric sequence to the database identity,
   and discards the redundant padded ID. Positions preserve message/part order. It imports each turn
   atomically, verifies every stored turn against the source, rejects conflicting rows or unexpected
   extra completed turns, and checks that the source fingerprint stayed unchanged. Repeating it
   skips identical records; it never overwrites a mismatch. Reserved gaps are retained in the
   identity high-water mark. JSONB values are compared semantically without losing numeric
   precision; timestamps are compared at Postgres microsecond precision, including the original
   local offset. Unsupported text/JSON payloads are retained as bytes. Any mismatch blocks
   preparation.

1. Configure summaries to use the existing Ollama Cloud provider and subscription credential, with
   the explicit `minimax-m3.1-flash` model. It does not inherit or fall back to an interactive
   model. Backfill a small batch first, then finish all history:

   ```bash
   q15 memory backfill --agent Q15 --config /private/new-agent-config.yaml --batches 1
   q15 memory backfill --agent Q15 --config /private/new-agent-config.yaml --prepare
   q15 memory status --agent Q15
   ```

   Backfill defaults to one summary request at a time. Add `--summary-workers 4` to run up to four
   independent requests concurrently; the accepted range is 1–8. This changes throughput, not the
   selected model or number of summaries. The ordinary runtime indexer remains sequential. Reduce
   concurrency if the Cloud subscription reports rate limits.

   Each batch saves completed work. Errors and interruptions can be retried with the same command. A
   digest receives only its target turn and up to two earlier turns. Its source excerpts are
   explicitly bounded, and the model has a 2,048-token output cap. Original messages remain
   searchable when summaries omit details. Provider-reported token usage is stored with each digest.
   Subscription usage is governed by [Ollama's current pricing](https://ollama.com/pricing); no free
   introductory period is assumed. Preparation requires all original text chunked, every turn
   summarized with the current prompt version, and all digest/chunk vectors present in the selected
   embedding space.

1. Remove old `memory_recent_turns`, `memory_working_budget_bytes` and
   `memory_open_loops_budget_bytes` configuration keys. Archive the old `working`, `cognition`,
   `history` and extracted semantic layers outside the active authored root after their backup and
   import have been verified. Retain desired authored identity, skills and ordinary notes. The new
   runtime neither loads nor maintains the archived layers.

1. Start the new agent with the prepared database and matching history settings. It refuses an
   unprepared cutover, including an empty database beside an existing legacy head file. Only a
   genuinely fresh stack with no legacy history and no database turns can bootstrap empty. Confirm
   chat history, a new saved reply, an old-history search, and a short follow-up such as “yes”.

The operator owns Hermes deployment. The PR does not restart services or import into its live
Postgres. A downgrade to the file-store runtime cannot consume new Postgres turns; retain the
Postgres database and resolve an application problem forward.

## Temporary migration code

`history/import.go`, `history/json.go`, their source-format tests and the `q15 memory import`
command are temporary migration tooling. Normal runtime persistence, context assembly and search do
not call that path. Remove the importer after the production import is confirmed and the Postgres
runtime is stable. Keep ordinary schema migrations, index maintenance and database backups.

## Validation

`make memory-generate` regenerates typed queries; `make memory-check` checks generated files for
staleness and is included in `make verify`. `make test-history-postgres` starts and removes its own
isolated pgvector container. CI supplies the same Postgres version to `make verify`, so relational
constraints, importer behavior, deletion and indexing tests run against a real database.

For a private full-history verification, set `Q15_IMPORT_SNAPSHOT_ROOT` to a frozen snapshot and
run:

```bash
make test-history-postgres TEST_FLAGS='-run TestImportFrozenSnapshot -v -timeout 20m'
```

The fixture prints counts and timing, never transcript content. Keep that environment variable out
of ordinary shared CI and never commit the snapshot.
