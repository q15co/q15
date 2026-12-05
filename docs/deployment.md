# Deploying q15

q15 uses rootless Podman Quadlet on a server and Podman Compose for local development.

## Release Artifacts

Runtime services are published as OCI images to GHCR on verified pushes to `main`:

- `ghcr.io/q15co/q15-agent`
- `ghcr.io/q15co/q15-exec`
- `ghcr.io/q15co/q15-proxy`
- `ghcr.io/q15co/q15-web`

Published runtime tags:

- `main` tracks the latest successful component build.
- `stable` tracks the latest verified four-image release.
- `YYYY.MM.DD.<run-number>` identifies one immutable release, for example `2026.09.05.164`.

The release job publishes the same DateVer on `q15-agent`, `q15-exec`, `q15-proxy`, and `q15-web`,
verifies all four multi-platform indexes, and then moves each package's `stable` tag to that
release. Unchanged services reuse their existing image index and are retagged without rebuilding.
Deployments pull `stable` only after the publish workflow succeeds. Every verified push to `main`
mints a DateVer, including one that rebuilds nothing, so any commit on `main` can be released.

The build dependency graph is:

- `libs/exec-contract/**` rebuilds `q15-agent` and `q15-exec`.
- `libs/proxy-contract/**` rebuilds `q15-exec` and `q15-proxy`.
- Service implementation and Containerfile changes rebuild only that service.
- Workspace-level Go dependency changes rebuild all four services.
- Changes to `.containerignore` rebuild all four services.

This separates component build identity from stack compatibility: `main` is a moving integration
tag, while a synchronized DateVer identifies one compatible four-image deployment.

Log in to GHCR with Podman before pulling packages that require authentication.

The `q15` management binary is published as GitHub Release archives on pushed tags that match `v*`,
after the tagged commit passes verification and is confirmed reachable from `main`. The tag is the
version the binary reports, for example `v2026.10.14-d84f422`. The assets are:

- `q15_<version>_linux_amd64.tar.gz`
- `q15_<version>_linux_arm64.tar.gz`
- `checksums.txt`

That same tag names the runtime images. A released CLI renders Quadlet units whose `Image=` lines
pin all four images at the release tag, because a restarted service must not silently change version
under the operator. The release job therefore aliases the immutable images the tagged commit
published under the release tag, and verifies all four before the binary is published; a release
whose images cannot be resolved fails instead of shipping a binary that renders references nobody
can pull. Cut a `v*` tag from a `main` commit whose publish run succeeded, so the images it names
exist. Both halves of a release are then named the same way: `q15 version` reports the tag, and the
rendered units pull the images at it.

## q15

`q15` is the single operator binary: the management verbs, the configuration truth and the
provider-credential verbs. It is Linux only, because it drives a rootless podman stack through the
user's systemd, and it runs on the operator machine, not inside the runtime containers.

Its `auth` verbs generate and inspect `auth.json`:

```bash
q15 auth login --auth-path ./auth.json
q15 auth status --auth-path ./auth.json
q15 auth logout --auth-path ./auth.json
```

For Compose, put the resulting `auth.json` in the directory mounted at `/etc/q15/auth`; do not
single-file bind-mount `auth.json`, because `q15 auth login` and q15-agent write credentials
atomically by replacing the file.

## Rootless Podman Quadlet Stack

The Quadlet stack requires Linux with a systemd user manager, Podman 6.0 or later, Netavark 2.x, and
a pasta build that supports `--splice-only`. Use `podman version` and `podman info` to check the
installed versions and backend.

| Network             | Services                                                  | Routing                                                  |
| ------------------- | --------------------------------------------------------- | -------------------------------------------------------- |
| `<stack>-backend`   | Agent, Postgres, and any local Qdrant and Ollama services | Default route for agent and its data services            |
| `<stack>-egress`    | Proxy                                                     | Default route for proxy outbound traffic                 |
| `<stack>-execution` | Exec and proxy                                            | Internal bridge (`Internal=true`); container DNS only    |
| `<stack>-control`   | Agent and exec                                            | Internal bridge (`Internal=true`) for agent-to-exec gRPC |
| pasta splice-only   | Web                                                       | HTTP published on `127.0.0.1` with no outbound IP route  |

Each bridge uses Netavark's
[strict isolation mode](https://docs.podman.io/en/v6.0.2/markdown/podman-network-create.1.html#opt-o-option).
Because both `<stack>-execution` and `<stack>-control` are internal bridges, `q15-exec` has no
default route and no external DNS forwarding; outbound requests from `q15-exec` traverse
`q15-proxy`, which exits through `<stack>-egress`. `q15-exec` verifies at startup that its network
namespace has no default route and refuses to start otherwise. Dual-homed containers (`q15-proxy`,
`q15-agent`) disable IP forwarding (`net.ipv4.ip_forward=0`, `net.ipv6.conf.all.forwarding=0`), and
`q15-exec` disables IPv6 (`net.ipv6.conf.all.disable_ipv6=1`). Web uses
`Network=pasta:--splice-only` for its loopback HTTP publication and connects to the agent over the
Unix socket in the read-only bridge volume. Splice-only mode leaves web with only a loopback
interface. See the [pasta manual](https://passt.top/builds/latest/web/passt.1.html).

To migrate a one-network installation, stop the stack with its current units before installing the
new ones. The renderer removes the old `<stack>-net.network` source file when it carries the stack's
generated header and reports any unmanaged file at that path for review. Review network and
container drop-ins for references to the old network, then reload the user manager and start the
stack. The renderer operates on unit files and preserves the existing Podman volumes and network
objects.

Quadlet reuses network objects with matching names. The generated services check the effective
bridge driver, DNS, isolation and default-route settings before dependents start. If an existing
network differs, inspect it with `podman network inspect <name>` and check its container attachments
before reconciling the unit and the Podman network. Remove a Podman network object only after
confirming it belongs to this stack and has no attached containers.

To validate the renderer and network behavior on a rootless Podman host:

```bash
Q15_TEST_QUADLET_GENERATOR=/path/to/podman-user-generator Q15_TEST_QUADLET_NETWORK=1 \
  make test-agent TEST_FLAGS='-run TestQuadlet -count=1 -v'
```

The networking test uses temporary Podman networks, containers, and a bridge volume, along with an
Internet HTTPS endpoint for direct egress checks.

## First Startup Inputs

Before first startup, every long-running q15 stack must provide:

- agent config at `/etc/q15/agent/config.yaml`
- proxy policy at `/etc/q15/proxy/policy.yaml`
- `auth.json` at `/etc/q15/auth/auth.json`
- provider or API secrets required by the chosen agent config
- proxy secret aliases required by the chosen proxy policy
- persistent storage for `/workspace`, `/memory`, `/skills`, `/nix`, `/var/lib/q15/agent`, and
  `/var/lib/q15/proxy`

`/workspace` may begin empty, but it is expected to remain attached to the same stack over time.

## Local Podman Compose Stack

Local testing uses the default [compose.yaml](../compose.yaml) with the same Podman, Netavark, and
pasta requirements as Quadlet, plus `podman-compose` 1.6 or later. Compose builds the four q15
images from [Containerfiles](../containers) and mirrors the Quadlet network layout. The local TEI
service joins the backend bridge alongside Postgres, Qdrant, and Ollama.

```bash
make compose-secrets-init
make compose-up
```

Edit the ignored credential files under `deploy/compose/secrets` and `deploy/compose/auth` for the
providers and integrations you use. `make compose-up` recreates the containers with their existing
named volumes and waits for configured health checks. The browser is available at
`http://localhost:8080`. TEI can still be warming its model when the browser becomes available.

Use `make compose-ps`, `make compose-logs SERVICE=q15-agent`, and `make compose-down` to manage the
local stack. See the [Compose guide](../deploy/compose/README.md) for network membership, local
settings, and GPU access.

## Quadlet Updates and Rollbacks

Use the same release tag for all four q15 images. To roll back, restore the previous release's
Quadlet units and image tags together. Keep the existing named volumes attached across updates,
including Postgres and the executor's `/nix` store.

### Memory Write Ownership

Mount authored `/memory` writable in `q15-agent` and read-only in `q15-exec`. Agent file tools
serialize authored changes. Postgres owns conversation state and requires durable storage and
backups independently of that filesystem. Existing deployments must follow the
[one-time cutover runbook](postgres-history-cutover.md) before starting the new agent.
