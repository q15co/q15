package stack

import (
	"fmt"
	"sort"
	"strings"
)

// Unit is one rendered Quadlet file and its contents.
type Unit struct {
	Name     string
	Contents []byte
}

// mount is one filesystem a container sees.
type mount struct {
	// source is either a podman volume the stack owns or a path on the host.
	source string
	// target is the path inside the container.
	target string
	// readOnly mounts the source read-only.
	readOnly bool
}

// readOnlyMount returns the mount marked read-only.
func (m mount) readOnlyMount() mount {
	m.readOnly = true
	return m
}

// container is one service of the stack.
type container struct {
	// service is the name's last element: q15-<service> is the unit, the
	// container and the DNS name other containers use.
	service string
	// description is what systemd shows for the unit.
	description string
	// image is the reference written literally into the unit.
	image        string
	networks     []serviceNetwork
	networkAlias string
	sysctls      [][2]string
	// user is the container user, when the image does not pick one itself.
	user string
	// groupAdd are the supplementary groups the container's process gets.
	groupAdd []string
	// environment is written in this order, so two renders are comparable.
	environment [][2]string
	// volumes and hostMounts are what the container sees, in this order.
	volumes    []mount
	hostMounts []mount
	secrets    []string
	// publishPorts are host bindings; all of them are loopback.
	publishPorts []string
	// requires are the services this one needs running first.
	requires []string
	health   healthcheck
	// enabled is true for the one unit the stack hangs off at boot: enabling it
	// is what makes the whole stack come back after a reboot, because the rest
	// are pulled in as its requirements.
	enabled bool
}

type healthcheck struct {
	command     string
	interval    string
	retries     int
	startPeriod string
}

type serviceNetwork string

const (
	backendNetwork   serviceNetwork = "backend"
	egressNetwork    serviceNetwork = "egress"
	executionNetwork serviceNetwork = "execution"
	controlNetwork   serviceNetwork = "control"
	webNetwork       serviceNetwork = "pasta:--splice-only"
)

var bridgeNetworks = [...]serviceNetwork{
	backendNetwork,
	egressNetwork,
	executionNetwork,
	controlNetwork,
}

// Units renders the profile's container and network units, sorted by name.
func (p Profile) Units() ([]Unit, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}

	containers := p.containers()
	units := make([]Unit, 0, len(containers)+len(bridgeNetworks))
	for _, c := range containers {
		units = append(units, Unit{
			Name:     p.unitName(c.service),
			Contents: p.renderContainer(c),
		})
	}
	for _, network := range bridgeNetworks {
		units = append(units, Unit{
			Name:     p.networkUnitName(network),
			Contents: p.renderNetwork(network),
		})
	}

	sort.Slice(units, func(i, j int) bool { return units[i].Name < units[j].Name })
	return units, nil
}

// UnitNames returns the names Units renders, sorted, without rendering them.
func (p Profile) UnitNames() []string {
	containers := p.containers()
	names := make([]string, 0, len(containers)+len(bridgeNetworks))
	for _, c := range containers {
		names = append(names, p.unitName(c.service))
	}
	for _, network := range bridgeNetworks {
		names = append(names, p.networkUnitName(network))
	}
	sort.Strings(names)
	return names
}

// ServiceNames returns the systemd services generated from the Quadlet files.
func (p Profile) ServiceNames() []string {
	containers := p.containers()
	names := make([]string, 0, len(containers)+len(bridgeNetworks))
	for _, c := range containers {
		names = append(names, p.resource(c.service)+".service")
	}
	// Quadlet adds a type suffix to generated network services.
	for _, network := range bridgeNetworks {
		names = append(names, p.resource(string(network))+"-network.service")
	}
	sort.Strings(names)
	return names
}

// unitName is the Quadlet file name of one container.
func (p Profile) unitName(service string) string {
	return p.resource(service) + ".container"
}

// networkUnitName is the file name of the network unit.
func (p Profile) networkUnitName(network serviceNetwork) string {
	return p.resource(string(network)) + ".network"
}

// image is the reference for one of the four q15 images: their tag is the
// release this CLI was built from, and nothing else.
func (p Profile) image(service string) string {
	return releaseImageRepository + "/q15-" + service + ":" + p.Release
}

// volume is a mount of a volume the stack owns.
func (p Profile) volume(suffix, target string) mount {
	return mount{source: p.volumeName(suffix), target: target}
}

// hostPath is a mount of a file or directory the CLI rendered into the state
// directory. Bind mounts rather than volumes on purpose: a volume would create
// an empty directory where a file is missing, and a stack whose configuration
// was never written should fail loudly instead.
func (p Profile) hostPath(path, target string) mount {
	return mount{source: p.StateDir + "/" + path, target: target}
}

// containers is the profile's container set, in start order.
//
// The two model servers belong to the set only when this profile runs them. An
// external source is a server somebody else runs, and a stack that rendered one
// anyway would start a container nothing talks to.
func (p Profile) containers() []container {
	proxySecrets := []string{githubTokenFile}
	proxyEnvironment := [][2]string{{"GITHUB_TOKEN_FILE", secretsDirTarget + "/" + githubTokenFile}}
	for _, pointer := range p.credentialPointers() {
		if pointer[0] == "OLLAMA_API_KEY_FILE" {
			proxyEnvironment = append(proxyEnvironment, pointer)
			proxySecrets = append(proxySecrets, secretFileName("OLLAMA_API_KEY"))
		}
	}
	containers := []container{
		{service: "postgres", description: "q15 conversation database", image: PostgresImage,
			networks: []serviceNetwork{backendNetwork},
			health:   healthcheck{command: "pg_isready -U q15 -d q15", interval: "5s", retries: 20},
			environment: [][2]string{
				{"POSTGRES_USER", "q15"},
				{"POSTGRES_DB", "q15"},
				{"POSTGRES_PASSWORD_FILE", secretsDirTarget + "/q15_postgres_password"},
			},
			secrets: []string{
				"q15_postgres_password",
			}, volumes: []mount{p.volume("postgres_data", "/var/lib/postgresql/data")}},
		{
			service:      "proxy",
			description:  "q15 egress proxy",
			image:        p.image("proxy"),
			networks:     []serviceNetwork{executionNetwork, egressNetwork},
			networkAlias: "q15-proxy",
			sysctls: [][2]string{
				{"net.ipv4.ip_forward", "0"},
				{"net.ipv6.conf.all.forwarding", "0"},
			},
			health: healthcheck{
				command:  "bash -ec ': >/dev/tcp/127.0.0.1/50052; : >/dev/tcp/127.0.0.1/18080'",
				interval: "10s", retries: 5, startPeriod: "10s",
			},
			environment: proxyEnvironment,
			volumes: []mount{
				p.volume("proxy_state", "/var/lib/q15/proxy"),
				p.volume("egress_approval", "/run/q15-egress"),
			},
			hostMounts: []mount{
				p.hostPath("proxy-policy.yaml", proxyPolicyTarget).readOnlyMount(),
			},
			secrets: proxySecrets,
		},
		{
			service:      "exec",
			description:  "q15 command execution",
			image:        p.image("exec"),
			networks:     []serviceNetwork{executionNetwork, controlNetwork},
			networkAlias: "q15-exec",
			sysctls: [][2]string{
				{"net.ipv4.ip_forward", "0"},
				{"net.ipv6.conf.all.disable_ipv6", "1"},
			},
			health: healthcheck{
				command:  "bash -ec ': >/dev/tcp/127.0.0.1/50051'",
				interval: "10s", retries: 5, startPeriod: "60s",
			},
			environment: [][2]string{
				{"TZ", "UTC"},
			},
			volumes: []mount{
				p.volume("workspace", "/workspace"),
				p.volume("memory", "/memory").readOnlyMount(),
				p.volume("media", "/media"),
				p.volume("skills", "/skills"),
				p.volume("exec_nix_store", "/nix"),
			},
			requires: []string{"proxy"},
		},
	}

	if p.runsVectorStore() {
		containers = append(containers, container{
			service:     "qdrant",
			description: "q15 vector store",
			image:       p.VectorStoreImage,
			networks:    []serviceNetwork{backendNetwork},
			health: healthcheck{
				command:  "bash -ec ': >/dev/tcp/127.0.0.1/6334'",
				interval: "10s", retries: 5, startPeriod: "20s",
			},
			volumes: []mount{
				p.volume("qdrant_storage", "/qdrant/storage"),
			},
		})
	}
	if p.runsOllama() {
		containers = append(containers, container{
			service:     "ollama",
			description: "q15 model server",
			image:       p.OllamaImage,
			networks:    []serviceNetwork{backendNetwork},
			volumes: []mount{
				p.volume("ollama_models", "/root/.ollama"),
			},
		})
	}

	// The agent waits only for what is there: a requirement on a unit the
	// renderer did not write is a stack that will not start.
	agentRequires := []string{"exec", "postgres"}
	if p.runsVectorStore() {
		agentRequires = append(agentRequires, "qdrant")
	}
	if p.runsOllama() {
		agentRequires = append(agentRequires, "ollama")
	}

	containers = append(containers, container{
		service:     "agent",
		description: "q15 agent",
		image:       p.image("agent"),
		networks:    []serviceNetwork{backendNetwork, controlNetwork},
		sysctls: [][2]string{
			{"net.ipv4.ip_forward", "0"},
			{"net.ipv6.conf.all.forwarding", "0"},
		},
		health: healthcheck{
			command:  "test -s /tmp/q15-agent-ready && kill -0 1",
			interval: "10s", retries: 5, startPeriod: "60s",
		},
		// The bridge socket is owned by the host user's group, and the agent
		// writes into it, so it needs that group inside the container.
		groupAdd: []string{"1000"},
		// The endpoints are named once, here, and the agent's configuration reads
		// them from the environment rather than repeating the URLs. A credential
		// gets the same treatment: the profile declares the variable, the unit
		// points <NAME>_FILE at its Podman secret mount. A profile that declares
		// no credential prepares none.
		environment: append(
			[][2]string{
				{"HOME", "/root"},
				{
					"PGHOST",
					p.resource("postgres"),
				}, {"PGUSER", "q15"}, {"PGDATABASE", "q15"}, {"PGSSLMODE", "disable"}, {"PGPASSWORD_FILE", secretsDirTarget + "/q15_postgres_password"},
				{"GODEBUG", "updatemaxprocs=0"},
				{"GOMAXPROCS", "1"},
				{"TZ", "UTC"},
				{qdrantURLEnv, p.QdrantURL()},
				{embeddingsURLEnv, p.EmbeddingsBaseURL()},
			},
			p.credentialPointers()...,
		),
		volumes: []mount{
			p.volume("workspace", "/workspace"),
			p.volume("memory", "/memory"),
			p.volume("media", "/media"),
			p.volume("skills", "/skills"),
			p.volume("agent_state", "/var/lib/q15/agent"),
			p.volume("bridge", "/run/q15"),
			p.volume("egress_approval", "/run/q15-egress").readOnlyMount(),
		},
		hostMounts: []mount{
			p.hostPath("agent-config.yaml", agentConfigTarget).readOnlyMount(),
			p.hostPath("auth", authDirTarget),
		},
		secrets:  append(p.credentialSecrets(), "q15_postgres_password"),
		requires: agentRequires,
	})

	containers = append(containers, container{
		service:     "web",
		description: "q15 browser client",
		image:       p.image("web"),
		networks:    []serviceNetwork{webNetwork},
		health: healthcheck{
			command:  `["CMD", "/usr/local/bin/q15-web", "--healthcheck"]`,
			interval: "10s", retries: 5, startPeriod: "20s",
		},
		// The web tier holds no credential and owns no writable data outside
		// its own state, so it runs as the unprivileged image user in the
		// host user's group, which is what lets it use the bridge socket.
		user: "65532:1000",
		environment: [][2]string{
			{"Q15_WEB_LISTEN", "0.0.0.0:8080"},
			{"Q15_WEB_BRIDGE", p.BridgeListenTarget},
			{"Q15_WEB_ORIGIN", fmt.Sprintf("http://localhost:%d", p.HostPort)},
			{"Q15_WEB_STATE_DIR", "/var/lib/q15-web"},
		},
		volumes: []mount{
			p.volume("web_state", "/var/lib/q15-web"),
			// Read-only: the bridge socket is the agent's, and the browser
			// client only speaks over it.
			p.volume("bridge", "/run/q15").readOnlyMount(),
		},
		publishPorts: []string{fmt.Sprintf("127.0.0.1:%d:8080", p.HostPort)},
		requires:     []string{"agent"},
		enabled:      true,
	})
	return containers
}

func (p Profile) credentialSecrets() []string {
	pointers := p.credentialPointers()
	names := make([]string, 0, len(pointers))
	for _, pointer := range pointers {
		names = append(names, strings.TrimPrefix(pointer[1], secretsDirTarget+"/"))
	}
	return names
}

// renderContainer writes one container unit. The header says where the file came
// from, because it is a rendered file that a later render will overwrite.
func (p Profile) renderContainer(c container) []byte {
	var b strings.Builder
	b.WriteString(p.unitHeader())

	b.WriteString("[Unit]\n")
	fmt.Fprintf(&b, "Description=%s (%s)\n", c.description, p.ResourceName())
	for _, service := range c.requires {
		fmt.Fprintf(&b, "After=%s\n", p.unitName(service))
		fmt.Fprintf(&b, "Requires=%s\n", p.unitName(service))
	}

	b.WriteString("\n[Container]\n")
	// Named explicitly: without this, podman would call the container
	// systemd-<unit>, and the other containers reach it by name.
	fmt.Fprintf(&b, "ContainerName=%s\n", p.resource(c.service))
	fmt.Fprintf(&b, "Image=%s\n", c.image)
	for _, network := range c.networks {
		if network == webNetwork {
			fmt.Fprintf(&b, "Network=%s\n", network)
		} else {
			fmt.Fprintf(&b, "Network=%s\n", p.networkUnitName(network))
		}
	}
	// The runtime images use fixed exec and proxy addresses. Named stacks
	// resolve them through aliases scoped to their own bridges.
	if c.networkAlias != "" && c.networkAlias != p.resource(c.service) {
		fmt.Fprintf(&b, "NetworkAlias=%s\n", c.networkAlias)
	}
	for _, sysctl := range c.sysctls {
		fmt.Fprintf(&b, "Sysctl=%s=%s\n", sysctl[0], sysctl[1])
	}
	if c.health.command != "" {
		fmt.Fprintf(&b, "HealthCmd=%s\n", c.health.command)
		fmt.Fprintf(
			&b,
			"HealthInterval=%s\nHealthTimeout=3s\nHealthRetries=%d\n",
			c.health.interval,
			c.health.retries,
		)
		if c.health.startPeriod != "" {
			fmt.Fprintf(&b, "HealthStartPeriod=%s\n", c.health.startPeriod)
		}
		b.WriteString("Notify=healthy\n")
	}
	for _, m := range c.volumes {
		fmt.Fprintf(&b, "Volume=%s\n", formatMount(m))
	}
	for _, m := range c.hostMounts {
		fmt.Fprintf(&b, "Mount=type=bind,source=%s,destination=%s", m.source, m.target)
		if m.readOnly {
			b.WriteString(",ro")
		}
		b.WriteByte('\n')
	}
	for _, name := range c.secrets {
		fmt.Fprintf(&b, "Secret=%s,type=mount,uid=0,gid=0,mode=0400\n", name)
	}
	for _, port := range c.publishPorts {
		fmt.Fprintf(&b, "PublishPort=%s\n", port)
	}
	if c.user != "" {
		fmt.Fprintf(&b, "User=%s\n", c.user)
	}
	for _, group := range c.groupAdd {
		fmt.Fprintf(&b, "GroupAdd=%s\n", group)
	}
	for _, env := range c.environment {
		fmt.Fprintf(&b, "Environment=%s=%s\n", env[0], env[1])
	}

	// systemd owns the restart policy; podman's own --restart is deliberately not
	// used, because two restarters would fight over the same container.
	b.WriteString("\n[Service]\nRestart=always\nRestartSec=10s\nTimeoutStartSec=15min\n")
	if c.health.command != "" {
		// NotifyAccess=all also accepts notifications from secret helpers. A
		// health probe in start-post keeps After= dependencies waiting even if
		// a helper sends READY=1 before Podman creates the container.
		fmt.Fprintf(
			&b,
			"ExecStartPost=/bin/sh -ec 'until podman healthcheck run %s >/dev/null 2>&1; do sleep 1; done'\n",
			p.resource(c.service),
		)
	}

	if c.enabled {
		b.WriteString("\n[Install]\nWantedBy=default.target\n")
	}
	return []byte(b.String())
}

func (p Profile) unitHeader() string {
	return fmt.Sprintf("# Rendered by q15 %s%s\n\n", p.Release, p.unitHeaderSuffix())
}

func (p Profile) unitHeaderSuffix() string {
	return fmt.Sprintf(
		" from the %s stack's profile. Edit the profile, not this file.",
		p.ResourceName(),
	)
}

func (p Profile) renderNetwork(network serviceNetwork) []byte {
	var b strings.Builder
	name := p.resource(string(network))
	internal := network == executionNetwork || network == controlNetwork
	b.WriteString(p.unitHeader())
	b.WriteString("[Unit]\n")
	fmt.Fprintf(&b, "Description=q15 %s network (%s)\n", network, p.ResourceName())
	b.WriteString("\n[Network]\n")
	fmt.Fprintf(&b, "NetworkName=%s\nDriver=bridge\n", name)
	if internal {
		b.WriteString("Internal=true\n")
	}
	b.WriteString("Options=isolate=strict\n")

	// Quadlet uses network create --ignore, so a pre-existing network can
	// satisfy creation with different settings. Fail before starting peers.
	b.WriteString("\n[Service]\n")
	fmt.Fprintf(
		&b,
		`ExecStartPost=:/bin/sh -ec 'actual=$(podman network inspect --format "$1" "$0"); if [ "$actual" != "$2" ]; then echo "q15: network $0 has incompatible settings ($actual, expected $2). Inspect and reconcile the network before starting the stack." >&2; exit 1; fi' %s '{{.Driver}}/{{.DNSEnabled}}/{{.Internal}}/{{index .Options "isolate"}}/{{eq (index .Options "no_default_route") "true"}}' bridge/true/%t/strict/false`+"\n",
		name,
		internal,
	)
	return []byte(b.String())
}

// formatMount renders a volume mount as podman's -v form.
func formatMount(m mount) string {
	return m.source + ":" + m.target + readOnlySuffix(m)
}

// readOnlySuffix marks a mount read-only.
func readOnlySuffix(m mount) string {
	if m.readOnly {
		return ":ro"
	}
	return ""
}

// credentialPointers renders every credential the profile declares as the
// <NAME>_FILE variable the agent resolves it from, pointing into the secrets
// directory Podman mounts them under. The secret name is the variable name in
// lower case, matching the name supplied to q15 secret set.
func (p Profile) credentialPointers() [][2]string {
	declared := []string{p.Chat.KeyEnv, p.Embeddings.KeyEnv, p.Vectors.KeyEnv}
	if p.Chat.Kind == SourceOpenAICompatible {
		declared = append(declared, "OLLAMA_API_KEY")
	}
	pointers := make([][2]string, 0, len(declared))
	seen := make(map[string]bool, len(declared))
	for _, keyEnv := range declared {
		keyEnv = strings.TrimSpace(keyEnv)
		if keyEnv == "" {
			continue
		}
		// One variable named twice is one pointer, not two identical ones.
		if seen[keyEnv] {
			continue
		}
		seen[keyEnv] = true
		pointers = append(pointers, [2]string{
			keyEnv + "_FILE",
			secretsDirTarget + "/" + secretFileName(keyEnv),
		})
	}
	return pointers
}

// secretFileName is the file one credential's value is read from: the variable
// name in lower case, with anything that is not a letter or a digit turned into
// an underscore, so the name is safe as a file name wherever it lands.
func secretFileName(keyEnv string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(keyEnv)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	return b.String()
}
