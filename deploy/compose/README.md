# q15 Compose Examples

This directory is the developer path, and it is also the deployment example that runs today. For
installing q15 on a server, see the [install guide](https://q15.co/install/): it covers the
supported path, and the `q15` binary that removes the checkout from the reader's way is in
development. Everything here assumes a clone of this repository.

This directory contains the checked-in Compose-facing config, policy, and secret templates for q15.

- [docker-compose.image-first.yml](docker-compose.image-first.yml) is the canonical downstream
  deployment example. It uses published `ghcr.io/q15co/q15-*` images only, applies one synchronized
  release tag to all services, and mounts persistent storage for `/workspace`, `/memory`, `/skills`,
  `/nix`, `/var/lib/q15/agent`, and `/var/lib/q15/proxy`, plus persistent Qdrant storage for
  embedding collections.
- [release.env.example](release.env.example) selects the moving `stable` release or one immutable
  DateVer for updates and rollbacks.
- [compose.yaml](../../compose.yaml) in the repo root builds the local-development stack under
  Podman and uses a named `q15_workspace` volume for `/workspace`.
- [exec-gpu.compose.yaml](exec-gpu.compose.yaml) opts `q15-exec` into NVIDIA GPU access on a CDI
  host.
- [agent-config.yaml](agent-config.yaml) selects the local TEI embeddings backend (the `q15-tei`
  service present in both Compose stacks); see the migration runbook below.
- [agent-config.discovery.example.yaml](agent-config.discovery.example.yaml),
  [proxy-policy.yaml](proxy-policy.yaml), and [secrets/\*.example](secrets) are generic templates
  that downstream repos can copy or adapt.
- [auth/auth.json.example](auth/auth.json.example) is the OpenAI OAuth credential template. Mount
  the auth directory, not the `auth.json` file, so atomic credential refreshes and re-authentication
  updates remain visible to a running container.

For a long-running image-first deployment:

```bash
make compose-secrets-init
cp deploy/compose/release.env.example deploy/compose/release.env
export Q15_WEB_ORIGIN=https://chat.example.com
docker compose --env-file deploy/compose/release.env \
  -f deploy/compose/docker-compose.image-first.yml up -d --wait
```

Notes:

- `stable` is updated on `q15-agent`, `q15-exec`, `q15-proxy`, and `q15-web` only after the same
  immutable DateVer has been published and verified on all four packages.
- Pull `stable` only after the publish workflow succeeds, so all four moving tags have advanced.
- Set `Q15_IMAGE_TAG` to an immutable `YYYY.MM.DD.<run-number>` DateVer when pinning or rolling back
  a deployment. The same tag always selects one compatible four-image release.
- `/workspace` is expected to persist long-term for one stack. It may be empty on first startup.
- `/memory` should also persist across updates. `q15-agent` eagerly upgrades stored turn history to
  the latest transcript schema on startup.
- `/var/lib/q15/agent` is agent-owned durable runtime state. Scheduled-job definitions and run
  provenance live under `/var/lib/q15/agent/schedule/` and must persist across updates.
- Sub-agent lifecycle records live under `/var/lib/q15/agent/subagent/`, with one atomic JSON record
  per session. Startup reconciles unfinished records to `interrupted` with reason `lost to restart`;
  sessions are not resumed. Records retain the parent turn, final answer, error, event cursor, and a
  bounded diagnostic tail saved at tool completion and model-attempt checkpoints. Retention keeps up
  to 128 finished records plus active sessions. Only one agent process may own the directory at a
  time; preserve this volume across container updates. New session IDs use short given and family
  names with a durable numeric suffix, for example `amina-hassan-42`. The `.sequence` file reserves
  numbers before work starts and survives record eviction; preserve it with the records. Name pairs
  cycle through a multilingual catalog without reuse until the catalog is exhausted. Existing
  UUID-based session IDs remain readable.
- Scheduled-job tool access is stored per job: the main agent selects the job's `allowed_tools` at
  creation or update time. It is not configured as a deployment-wide allow-list.
- Compose health checks gate the executor on the proxy and the agent on the executor and Qdrant.
  Keep `--wait` in deployment commands so a successful update means the whole stack is ready.
- `/etc/q15/auth` must be a writable directory mount containing `auth.json`. A single-file
  `auth.json` bind mount can keep pointing at an old inode after `q15 auth login` atomically
  replaces the host file.
- In `agent-config.yaml`, provider discovery is mandatory: provider rosters are the source of truth
  for available models and capabilities. `agent.provider` + `agent.model` seed the current
  interactive provider/model pair; q15 can list and switch live models at runtime, and otherwise
  tries the current model first each turn before falling through to other eligible roster models.
  Conversation summaries use the explicit `agent.history.summary_provider` and `summary_model`.
- The checked-in Compose agent config enables Brave Search with
  `agent.tools.web_search.brave_api_key_env: BRAVE_API_KEY`, and the Compose file mounts that
  optional secret as `BRAVE_API_KEY_FILE=/run/q15-secrets/brave_api_key`.
- The checked-in Compose agent config enables typed embedding tools with Qdrant and Gemini. Source
  registry and JSONL sync state live under `/workspace/.q15/embed/`; library books remain opt-in via
  `embed_sources add` with `source_type: chunked_markdown_tree`.
- The checked-in Compose config reads the Telegram allow-list from `Q15_TELEGRAM_ALLOWED_USER_IDS`
  or `Q15_TELEGRAM_ALLOWED_USER_IDS_FILE`, so local user IDs stay out of tracked YAML.
- `TZ` is the stack's timezone and defaults to UTC. Set it in `release.env` (or in the environment)
  to match the local time of the deployment: it reaches prompt-visible timestamps and shell tools
  inside the containers.
- Update by pulling `stable`, or roll back by selecting an earlier DateVer, while preserving the
  persistent volumes.
- GHCR runtime images are intended to be publicly pullable without registry auth for normal
  self-hosted consumption. Maintain the package visibility for these GHCR packages as public outside
  this repo.

## Self-managed model discovery

Provider discovery is **mandatory**: the provider roster IS the model config. There is no hand-typed
`models:` list. The agent queries each provider's roster endpoint at startup (Ollama `/api/tags` +
`/api/show`, OpenAI-compatible `{base_url}/models`), enriches models from
[models.dev](https://models.dev), and refreshes periodically so roster changes are picked up without
restart. A provider that ends up with no models is reported with the reason (the discovery attempt
failed, with its error, or it succeeded and the provider listed no models) and when the attempt ran,
so an unreachable provider is diagnosable from `list_providers` alone. The agent re-reads its config
on the same ten-minute tick, so an edited provider list (a corrected `base_url`, say) is applied
without a restart. An edit is applied whole or not at all: if it cannot load, if a key will not
resolve, or if it discovers no models at all, the previous providers keep running and
`list_providers` reports why under `config_reload`.

For DeepInfra, mount `deploy/compose/secrets/deepinfra_api_key` and configure a provider with
`type: openai-compatible`, `base_url: https://api.deepinfra.com/v1/openai`, and
`key_env: DEEPINFRA_API_KEY`. The local Compose stack mounts that key as `DEEPINFRA_API_KEY_FILE`.
Enable `discovery.models_dev: true` to enrich chat models with capabilities, context limits, and
pricing. Provider matching uses models.dev's `api` and `doc` URLs;
`discovery.models_dev_provider: deepinfra` can override it for a proxy. Entries tagged for non-chat
tasks are excluded. Models without capability metadata report `capabilities_known: false`, and
unknown structured-output support is `null`.

`agent.history` configures Postgres conversation context. The old cognition jobs and flat `memory_*`
settings are removed. Interactive and decision selections remain runtime state; `list_providers`,
`list_models` and `switch_model` manage those slots. Summaries use an explicit Ollama binding. See
[the cutover runbook](../../docs/postgres-history-cutover.md).

```yaml
providers:
  - name: ollama-cloud
    type: ollama
    base_url: https://ollama.com
    key_env: OLLAMA_API_KEY
    discovery:
      models_dev: true
      exclude: ["*-embed"]
agent:
  name: Q15
  history:
    summary_provider: ollama-cloud
    summary_model: minimax-m3.1-flash
  ...
```

A provider that is unreachable at startup contributes nothing to the roster (the agent starts with
the remaining providers). If the total roster is empty, startup fails. A model that leaves the
roster (deprecated) stops being selected.

See [agent-config.discovery.example.yaml](agent-config.discovery.example.yaml) for a working example
with include/exclude glob filters.

## Embeddings backend (TEI)

Both Compose stacks run a local TEI (Hugging Face Text Embeddings Inference) container, `q15-tei`,
and [agent-config.yaml](agent-config.yaml) selects the `openai` embedding provider with
`base_url_env: Q15_EMBEDDINGS_BASE_URL`. TEI serves no request authentication by default, so the
agent runs keyless against it. Default model: `Qwen/Qwen3-Embedding-0.6B` served as
`qwen3-embedding-0.6b` at 1024 dimensions.

```bash
make compose-up   # local development stack (builds q15 images, pulls the TEI image)
make compose-logs SERVICE=q15-tei
```

Notes:

- `q15-tei` is deprecated: the install profile runs ollama for chat and for embeddings, so this
  service is not part of it (see the install spec, issue #215), and it is removed one release after
  that profile ships. It stays for existing deployments and for GPU hosts, where it is still the
  better embeddings backend.
- The default image is the CPU build, so a host without a GPU needs no extra setup. On a GPU host,
  set `TEI_IMAGE` to a GPU build (`:turing-1.9` for T4 and RTX 2000-class, `:1.9` for Ampere and
  newer), configure NVIDIA CDI on the host, and add `devices: [nvidia.com/gpu=all]` to `q15-tei` in
  a local override. Pass the overlay to the Make targets with
  `COMPOSE_FILE='compose.yaml -f compose.local.yaml'`.
- If Qwen warm-up is slow on CPU, set `MAX_BATCH_TOKENS: "4096"` under `q15-tei.environment` in the
  local override. This also caps each input at 4096 tokens.
- `TEI_MODEL`, `TEI_SERVED_MODEL_NAME`, and `TEI_MAX_CLIENT_BATCH_SIZE` override the served model;
  the served name must match `model` in agent-config.yaml, and `TEI_MAX_CLIENT_BATCH_SIZE` must stay
  \>= the config's `batch_size`.
- Model weights (~1.2 GB for the default model) download into the `q15_tei_hf_cache` volume on first
  start. Gated or private models need `HF_TOKEN` on the `q15-tei` container.
- TEI is reachable only on the Compose network. If you expose it, run TEI with `--api-key` and set
  `api_key_env: Q15_EMBEDDINGS_API_KEY` in agent-config.yaml (plus the matching environment entry)
  so the agent sends the Bearer token.
- The hosted alternative stays two lines away: set `provider: gemini` with `gemini_api_key_env`,
  model `gemini-embedding-2`, dimensions 768, and wire the `gemini_api_key` secret back into the
  Compose file (see [secrets/gemini_api_key.example](secrets)).

## NVIDIA GPU access for exec sessions

`q15-exec` has GPU access only when its container requests a device. Configure the NVIDIA driver and
[NVIDIA CDI on the host](https://docs.nvidia.com/datacenter/cloud-native/container-toolkit/latest/cdi-support.html)
first. On NixOS, generate the [exec-specific CDI device](#nixos-cdi-setup) below before enabling the
overlay or Quadlet drop-in.

For local Podman development, append the overlay to the list of Compose files you already use.

```bash
make compose-up COMPOSE_FILE='compose.yaml -f deploy/compose/exec-gpu.compose.yaml'
```

For image-first deployment with a CDI-enabled Docker Engine, append
`-f deploy/compose/exec-gpu.compose.yaml` after the image-first file in the deployment command
above. The overlay requests all NVIDIA devices. To select a single GPU, use its qualified CDI name
in `Q15_EXEC_GPU_DEVICE`.

For a rootless Podman Quadlet stack, add `q15-exec.container.d/10-gpu.conf` in the Quadlet search
path. If your exec Quadlet has a different name, use that filename followed by `.d`.

```ini
[Container]
AddDevice=nvidia.com/gpu=all
```

Run `systemctl --user daemon-reload` and restart the generated exec service to apply the drop-in.
Restart the agent so it refreshes the executor capabilities it reads at startup.

CDI puts the host's `nvidia-smi` on the exec container's PATH at startup. Run `nvidia-smi -L` in an
exec session with `packages` omitted to check device access. `GetRuntimeInfo` reports an inventory
at startup with CPU count and model, system RAM, visible cgroup v2 limits, and each detected NVIDIA
GPU's model and total VRAM. The `exec` tool description includes those capacities. Use `nvidia-smi`
during a session to check current GPU memory usage.

Use a CUDA-enabled application build that supports your driver and card. The RTX 2060 and 2060 SUPER
are Turing GPUs with [CUDA compute capability 7.5](https://developer.nvidia.com/cuda/gpus). For
Blender, use a build with Cycles CUDA support and select CUDA as the render device. GPU workloads in
exec sessions share VRAM and compute time with services such as TEI.

### NixOS CDI setup

Enable `hardware.nvidia-container-toolkit.enable` and keep
`hardware.nvidia-container-toolkit.mount-nvidia-executables` enabled. The stock spec bind-mounts
host glibc under `/nix/store`. If an exec session needs to install that same glibc store path, the
mount blocks Nix from completing the install. The helper below creates a separate CDI device for
exec with read-only driver mounts outside the writable Nix store. The original CDI device remains
available to other containers such as TEI.

Run the helper on the GPU host with `jq` and `readelf` (from binutils) on its PATH.

```bash
bash scripts/nixos-exec-gpu-cdi.sh "$HOME/.config/q15/cdi"
```

Register that absolute path in Podman's `cdi_spec_dirs`, keeping the existing directories. For
rootless Podman, a file such as `~/.config/containers/containers.conf.d/90-q15-cdi.conf` can contain
the following, with your home directory substituted.

```toml
[engine]
cdi_spec_dirs = ["/etc/cdi", "/var/run/cdi", "/home/USER/.config/q15/cdi"]
```

Use `Q15_EXEC_GPU_DEVICE=q15.co/nvidia-gpu=all` with the Compose overlay or
`AddDevice=q15.co/nvidia-gpu=all` in the Quadlet drop-in. The device sets `LD_LIBRARY_PATH` to make
the driver discoverable. If a workload sets its own library path, append to the inherited value.
Regenerate the exec CDI spec after a host NVIDIA driver, toolkit, or glibc update, then recreate the
exec container so it picks up the new mounts.

## Migrating from Gemini to TEI Qwen

Any provider, model, or dimensions change invalidates the embedding sync state: the vector-version
stamp changes from the pre-provider `dense:gemini-embedding-2:768` to
`dense:openai:qwen3-embedding-0.6b:1024`, marking every stored record dirty. Collections also
recreate automatically: on the next sync the service detects the incompatible 768-dimension
collections and recreates them at 1024 dimensions.

1. Deploy the updated stack: `agent-config.yaml` and the Compose files change together (the
   `q15-tei` service and the `Q15_EMBEDDINGS_BASE_URL` entry are required by the config).
1. First start: TEI downloads the model weights into `q15_tei_hf_cache` (~1.2 GB for the default
   model), then reports ready.
1. Run `embed_sync` with `full: true`. Collections recreate at 1024 dimensions automatically and
   every chunk re-embeds locally at no API cost.
1. Spot-check `embed_search` results before relying on them.

Optional: prune duplicate ingestion sources first (for example overlapping `library-chunks`
sources); the re-embed cost is roughly proportional to the unique chunk count.

Gemini stays available as a provider: switching back is the same two-line config change, and the
same stamp invalidation plus automatic collection recreation applies in reverse.

## Browser chat and the bridge socket

Both Compose files include `q15-web`, with owner WebAuthn authentication and individually revocable
credentials. No shared password is needed. For local development:

```bash
make compose-up
```

Open `http://localhost:8080`. To start local passkey enrollment, run:

```bash
podman-compose -p q15-local -f compose.yaml exec q15-web \
  /usr/local/bin/q15-web auth enroll "Local browser"
```

Follow the prompts and the
[web enrollment instructions](../../systems/web/README.md#enroll-sign-in-and-revoke). Set
`Q15_WEB_ORIGIN` to your exact HTTPS origin before enrolling production credentials. The local
default is `http://localhost:8080`; remote HTTP origins fail startup. Credentials and sessions are
bound to the configured origin. A session cookie alone grants no access: each HTTP request and
socket upgrade requires a fresh proof from a separate, non-exportable browser session key. Reloads
reuse that key without a passkey gesture. See
[session policy](../../systems/web/README.md#sessions-and-http-policy) for proof binding, freshness,
replay limits and the IndexedDB exception. Upgrading a version 1 auth store preserves devices but
invalidates old bearer sessions; users sign in again.

The `q15_web_state` named volume mounts at `/var/lib/q15-web` in **q15-web only**. The image seeds
it with UID 65532, GID 1000 and mode 0700. It holds the 0600 auth state and admin socket. Preserve
it across updates; deleting it forces host enrollment again. Never share this volume with the agent,
executor or cloudflared. For a bind mount or Podman volume that masks image permissions, provision
the directory with the mapped container UID/GID and mode 0700 before starting; incorrect permissions
fail startup. Do not use `down -v` on a persistent deployment.

Only `127.0.0.1:8080` is published. Put an SSH forward in front of it for private use, or a TLS
terminator with an identity layer for a public hostname; see the
[install guide](https://q15.co/install/) and the web tier's own README for the shape. A cloudflared
tunnel works the same way: one ingress entry pointing at `http://127.0.0.1:8080`, the tunnel's
default 404 fallback kept, and no other port forwarded. The tunnel is transport, not owner identity;
Cloudflare Access is optional additional protection. Cloudflare terminates TLS and sees cookies and
routing metadata; browser-agent sealing hides chat content from passive carriers. It does not defend
against an active origin or relay replacing JavaScript or key exchange messages; chat is not
end-to-end encrypted from the edge. Do not enable edge caching of authenticated data.

**Kubernetes does not implement this browser deployment**: its TCP model does not implement the
Unix-socket bridge or the browser auth-state volume.

The new `q15_bridge` named volume mounts at `/run/q15` in exactly the agent and the web tier. The
agent's `bridge.listen_target`, the web's `Q15_WEB_BRIDGE` and the agent's documented default all
use `unix:///run/q15/bridge.sock`. The agent adds GID 1000; the socket is owned by that group with
mode 0660. The web runs as UID 65532, GID 1000 with a read-only directory mount. Neither the
executor nor any other service mounts the bridge volume. The memory volume is writable in the agent
and read-only in the executor. Use agent file tools for authored memory mutations.

A named volume is used because it is shared between containers and easy to inspect. The agent's bind
path unlinks stale sockets after a restart. Definitions stay explicit in each standalone Compose
file, without requiring an additional overlay. `q15-web --healthcheck` probes the gated process's
public health endpoint; HTTP starts only after the startup bridge handshake succeeds.

```bash
make compose-check
podman-compose -f compose.yaml config
podman-compose -f deploy/compose/docker-compose.image-first.yml config
```

The contract check also runs in `make test` and asserts the shared path, group policy, loopback port
and volume boundary without starting containers.

## Browser review policy

`.github/CODEOWNERS` assigns `systems/web/**` and `docker/web.Dockerfile` to `@avanderbergh`. This
covers app/build configuration, the manifest and worker, package pins and lockfile, serving/CSP, and
future authentication changes. The main branch's GitHub ruleset must require code-owner review and
the `Browser Verify` check alongside `Pull Request Verify`. Browser Verify is skipped successfully
on Go-only edits; fixture-copy validation runs on every PR.
