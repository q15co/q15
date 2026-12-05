package stack

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"
)

const networkFixtureImage = "docker.io/library/golang:1.27-bookworm"

const networkFixtureServer = `
import http.server, os, socket, socketserver, sys, threading

service = sys.argv[1]
bridge = "/run/q15/bridge.sock"

class Bridge(socketserver.BaseRequestHandler):
    def handle(self):
        self.request.sendall(b"agent")

if service == "agent":
    unix = socketserver.UnixStreamServer(bridge, Bridge)
    os.chmod(bridge, 0o660)
    os.chown(bridge, -1, 1000)
    threading.Thread(target=unix.serve_forever, daemon=True).start()

class HTTP(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        body = service.encode()
        if service == "web":
            with socket.socket(socket.AF_UNIX) as conn:
                conn.connect(bridge)
                body = conn.recv(32)
        self.send_response(200)
        self.end_headers()
        self.wfile.write(body)

servers = [http.server.ThreadingHTTPServer(("0.0.0.0", int(p)), HTTP) for p in sys.argv[2:]]
for server in servers[1:]:
    threading.Thread(target=server.serve_forever, daemon=True).start()
servers[0].serve_forever()
`

const webEgressProbe = `
import errno, socket

interfaces = [name for _, name in socket.if_nameindex()]
if interfaces != ["lo"]:
    raise RuntimeError(f"expected only loopback, got {interfaces}")

for address in ("169.254.1.2", "192.0.2.1", "2001:db8::1"):
    try:
        with socket.create_connection((address, 443), timeout=1):
            raise RuntimeError(f"unexpected connection to {address}")
    except OSError as err:
        if err.errno != errno.ENETUNREACH:
            raise RuntimeError(f"expected no route to {address}, got {err}") from err
`

const execEgressProbe = `
import errno, socket

with open("/proc/net/route") as fh:
    for line in fh.readlines()[1:]:
        fields = line.split()
        if len(fields) >= 2 and fields[1] == "00000000":
            raise RuntimeError(f"unexpected IPv4 default route: {line.strip()}")

with open("/proc/sys/net/ipv6/conf/all/disable_ipv6") as fh:
    if fh.read().strip() != "1":
        raise RuntimeError("expected IPv6 to be disabled in exec")

for address, port in (("169.254.1.2", 443), ("192.0.2.1", 443)):
    try:
        with socket.create_connection((address, port), timeout=1):
            raise RuntimeError(f"unexpected TCP connection to {address}:{port}")
    except OSError as err:
        if err.errno != errno.ENETUNREACH:
            raise RuntimeError(f"expected no route to {address}:{port}, got {err}") from err

try:
    with socket.create_connection(("2001:db8::1", 443), timeout=1):
        raise RuntimeError("unexpected IPv6 connection to 2001:db8::1:443")
except OSError as err:
    if err.errno not in (errno.ENETUNREACH, errno.EADDRNOTAVAIL, errno.EAFNOSUPPORT):
        raise RuntimeError(f"expected IPv6 unreachable for 2001:db8::1:443, got {err}") from err

try:
    with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as sock:
        sock.connect(("8.8.8.8", 53))
        sock.send(b"ping")
        raise RuntimeError("unexpected UDP connect to 8.8.8.8:53")
except OSError as err:
    if err.errno != errno.ENETUNREACH:
        raise RuntimeError(f"expected no route for UDP 8.8.8.8:53, got {err}") from err

try:
    socket.getaddrinfo("example.com", 443)
    raise RuntimeError("unexpected external DNS resolution for example.com")
except socket.gaierror:
    pass
`

func TestQuadletRootlessNetworking(t *testing.T) {
	if os.Getenv("Q15_TEST_QUADLET_NETWORK") != "1" {
		t.Skip("set Q15_TEST_QUADLET_NETWORK=1 to run rootless Podman fixtures")
	}
	profile := testProfile()
	profile.AgentName = "q15-net-test-" + strings.ToLower(rand.Text())
	units := generateQuadletServices(t, profile)
	podman := func(args ...string) string {
		t.Helper()
		return fixtureCommand(t, "podman", args...)
	}
	t.Log(podman("version", "--format", "{{.Client.Version}}"))
	info := podman(
		"info",
		"--format",
		"{{.Host.Security.Rootless}} {{.Host.NetworkBackendInfo.Version}}",
	)
	if !strings.HasPrefix(info, "true netavark ") {
		t.Fatalf("want rootless Podman with Netavark, got %q", info)
	}
	t.Log(info)
	podman("pull", "--policy=missing", networkFixtureImage)

	// Exercise the generated create command against an incompatible network
	// first. Quadlet's --ignore leaves it in place, so the guard must fail it.
	backend := profile.resource("backend")
	removeNetwork := func(name string) {
		t.Cleanup(func() { podman("network", "rm", "--ignore", name) })
	}
	runNetworkCommand := func(name, directive string) string {
		return single(t, units[name+"-network.service"], directive)
	}
	podman("network", "create", "--opt", "isolate=false", backend)
	removeNetwork(backend)
	fixtureCommand(t, "/bin/sh", "-ec", runNetworkCommand(backend, "ExecStart"))
	wrongOptions, err := fixtureOutput(
		"/bin/sh", "-ec", strings.TrimPrefix(runNetworkCommand(backend, "ExecStartPost"), ":"),
	)
	if err == nil || !strings.Contains(wrongOptions, "has incompatible settings") {
		t.Fatalf("network guard accepted incompatible settings: %q, %v", wrongOptions, err)
	}
	podman("network", "rm", backend)
	for _, network := range bridgeNetworks {
		name := profile.resource(string(network))
		fixtureCommand(t, "/bin/sh", "-ec", runNetworkCommand(name, "ExecStart"))
		removeNetwork(name)
		fixtureCommand(
			t,
			"/bin/sh",
			"-ec",
			strings.TrimPrefix(runNetworkCommand(name, "ExecStartPost"), ":"),
		)
	}
	unrelated := profile.resource("unrelated")
	podman("network", "create", "--opt", "isolate=false", unrelated)
	removeNetwork(unrelated)
	bridge := profile.volumeName("bridge")
	podman("volume", "create", bridge)
	t.Cleanup(func() { podman("volume", "rm", bridge) })

	ports := map[string][]string{
		"agent": {"8080"}, "exec": {"50051"}, "proxy": {"18080", "50052"},
		"postgres": {"5432"}, "qdrant": {"6334"}, "ollama": {"11434"},
		"web": {"8080"}, "unrelated": {"8080"},
	}
	renderedUnits := rendered(t, profile)
	testCurl := func(service string, args ...string) (string, error) {
		cmd := []string{
			"exec", profile.resource(service), "env",
			"-u", "HTTP_PROXY", "-u", "HTTPS_PROXY", "-u", "ALL_PROXY",
			"-u", "http_proxy", "-u", "https_proxy", "-u", "all_proxy",
			"curl", "--silent", "--show-error", "--fail", "--connect-timeout", "1", "--max-time", "8",
		}
		return fixtureOutput("podman", append(cmd, args...)...)
	}
	for _, service := range []string{"agent", "exec", "proxy", "postgres", "qdrant", "ollama", "web", "unrelated"} {
		name := profile.resource(service)
		args := []string{
			"run",
			"--pull=never",
			"--detach",
			"--init",
			"--stop-timeout",
			"1",
			"--name",
			name,
		}
		if service == "unrelated" {
			args = append(args, "--network", unrelated)
		} else {
			start := single(t, units[name+".service"], "ExecStart")
			for _, network := range commandOptions(start, "--network") {
				args = append(args, "--network", network)
			}
			for _, alias := range commandOptions(start, "--network-alias") {
				args = append(args, "--network-alias", alias)
			}
			for _, sysctl := range commandOptions(start, "--sysctl") {
				args = append(args, "--sysctl", sysctl)
			}
		}
		if service == "agent" || service == "web" {
			args = append(args, "-v", volumeMount(t, renderedUnits[name+".container"], bridge))
		}
		if service == "web" {
			args = append(args, "--publish", "127.0.0.1::8080", "--user", "65532:1000")
		}
		args = append(
			args,
			networkFixtureImage,
			"python3",
			"-u",
			"-c",
			networkFixtureServer,
			service,
		)
		podman(append(args, ports[service]...)...)
		t.Cleanup(func() { podman("rm", "--force", "--ignore", name) })
		want := service
		if service == "web" {
			want = "agent"
		}
		deadline := time.Now().Add(5 * time.Second)
		for {
			output, err := testCurl(service, "http://127.0.0.1:"+ports[service][0])
			if err == nil && output == want {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf(
					"%s fixture did not start: %q, %v\n%s",
					service,
					output,
					err,
					podman("logs", name),
				)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}

	for _, path := range []struct{ from, host, service string }{
		{"agent", profile.resource("exec"), "exec"},
		{"agent", "q15-exec", "exec"},
		{"agent", profile.resource("postgres"), "postgres"},
		{"agent", profile.resource("qdrant"), "qdrant"},
		{"agent", profile.resource("ollama"), "ollama"},
		{"exec", profile.resource("proxy"), "proxy"},
		{"exec", "q15-proxy", "proxy"},
	} {
		for _, port := range ports[path.service] {
			if got, err := testCurl(path.from, "http://"+path.host+":"+port); err != nil ||
				got != path.service {
				t.Errorf("%s to %s:%s = %q, %v", path.from, path.host, port, got, err)
			}
		}
	}

	for _, path := range []struct{ from, to, network string }{
		{"exec", "postgres", "backend"}, {"exec", "qdrant", "backend"}, {"exec", "ollama", "backend"},
		{"exec", "proxy", "egress"},
		{"proxy", "postgres", "backend"}, {"proxy", "qdrant", "backend"}, {"proxy", "ollama", "backend"},
		{"agent", "proxy", "execution"}, {"agent", "proxy", "egress"},
		{"web", "agent", "backend"}, {"web", "exec", "execution"}, {"web", "proxy", "execution"},
		{"web", "postgres", "backend"}, {"web", "qdrant", "backend"}, {"web", "ollama", "backend"},
		{"unrelated", "postgres", "backend"}, {"postgres", "unrelated", "unrelated"},
	} {
		host := profile.resource(path.to)
		format := fmt.Sprintf(
			`{{(index .NetworkSettings.Networks %q).IPAddress}}`,
			profile.resource(path.network),
		)
		ip := podman("inspect", "--format", format, host)
		if ip == "" {
			t.Fatalf("no IP for %s on %s", path.to, path.network)
		}
		port := ports[path.to][0]
		if path.from != "exec" || path.to != "proxy" {
			out, err := testCurl(path.from, "http://"+host+":"+port)
			if fixtureExitCode(err) != 6 {
				t.Errorf("%s resolving %s = %q, %v, want DNS failure", path.from, host, out, err)
			}
		}
		out, err := testCurl(path.from, "http://"+ip+":"+port)
		if code := fixtureExitCode(err); code != 7 && code != 28 {
			t.Errorf(
				"%s connecting to %s (%s) = %q, %v, want connection failure",
				path.from,
				host,
				ip,
				out,
				err,
			)
		}
	}

	for _, service := range []string{"agent", "proxy", "ollama"} {
		if out, err := testCurl(service, "--noproxy", "*", "https://example.com/"); err != nil {
			t.Errorf("direct Internet from %s: %v\n%s", service, err, out)
		}
	}
	podman("exec", profile.resource("web"), "python3", "-c", webEgressProbe)
	podman("exec", profile.resource("exec"), "python3", "-c", execEgressProbe)

	for _, service := range []string{"agent", "proxy", "exec"} {
		if got := podman("exec", profile.resource(service), "cat", "/proc/sys/net/ipv4/ip_forward"); got != "0" {
			t.Errorf("%s net.ipv4.ip_forward = %q, want 0", service, got)
		}
	}

	for service, network := range map[string]string{"agent": "backend", "proxy": "egress"} {
		name := profile.resource(service)
		format := fmt.Sprintf(
			`{{(index .NetworkSettings.Networks %q).Gateway}}`,
			profile.resource(network),
		)
		gateway := net.ParseIP(podman("inspect", "--format", format, name)).To4()
		if gateway == nil {
			t.Fatalf("%s has no IPv4 gateway on %s", service, network)
		}
		var defaults []string
		for _, line := range strings.Split(podman("exec", name, "cat", "/proc/net/route"), "\n") {
			fields := strings.Fields(line)
			if len(fields) >= 3 && fields[1] == "00000000" {
				defaults = append(defaults, fields[2])
			}
		}
		want := fmt.Sprintf("%08X", binary.LittleEndian.Uint32(gateway))
		if !slices.Equal(defaults, []string{want}) {
			t.Errorf(
				"%s default gateways = %v, want only %v via %s",
				service,
				defaults,
				gateway,
				network,
			)
		}
	}
	published := podman("port", profile.resource("web"), "8080")
	if !strings.HasPrefix(published, "127.0.0.1:") {
		t.Fatalf("web publication = %q, want loopback", published)
	}
	out := fixtureCommand(t, "curl", "--noproxy", "*", "--fail", "--silent", "http://"+published)
	if out != "agent" {
		t.Fatalf("web through the published port and Unix socket = %q, want agent", out)
	}
}

func fixtureOutput(program string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, program, args...).CombinedOutput()
	return strings.TrimSpace(string(output)), err
}

func fixtureCommand(t *testing.T, program string, args ...string) string {
	t.Helper()
	output, err := fixtureOutput(program, args...)
	if err != nil {
		t.Fatalf("%s %v: %v\n%s", program, args, err, output)
	}
	return output
}

func fixtureExitCode(err error) int {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode()
	}
	return 0
}
