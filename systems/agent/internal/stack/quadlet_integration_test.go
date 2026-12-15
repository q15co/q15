package stack

import (
	"context"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestQuadletGenerator(t *testing.T) {
	named := testProfile()
	named.AgentName = "Startup Check"
	hosted := hostedProfile()
	hosted.AgentName = "Hosted Check"
	for _, profile := range []Profile{testProfile(), named, hosted} {
		t.Run(profile.AgentName, func(t *testing.T) {
			generated := generateQuadletServices(t, profile)
			for _, c := range profile.containers() {
				if c.health.command == "" {
					continue
				}
				service := c.service
				unit := generated[profile.resource(service)+".service"]
				if start := single(t, unit, "ExecStart"); !strings.Contains(
					start,
					"--sdnotify=healthy",
				) ||
					!strings.Contains(start, "--health-cmd") {
					t.Fatalf("%s has no health notification: %s", service, start)
				}
				single(t, unit, "ExecStartPost")
				if service == "web" &&
					!strings.Contains(
						strings.Join(unit["After"], " "),
						profile.resource("agent")+".service",
					) {
					t.Fatalf("web does not wait for agent startup: %v", unit["After"])
				}
			}
			for _, c := range profile.containers() {
				unit := generated[profile.resource(c.service)+".service"]
				var want []string
				for _, network := range c.networks {
					if network == webNetwork {
						want = append(want, "pasta:--splice-only")
						continue
					}
					name := profile.resource(string(network))
					want = append(want, name)
					for _, directive := range []string{"After", "Requires"} {
						if !slices.Contains(unit[directive], name+"-network.service") {
							t.Errorf(
								"%s %s misses %s: %v",
								c.service,
								directive,
								name,
								unit[directive],
							)
						}
					}
				}
				if got := commandOptions(single(t, unit, "ExecStart"), "--network"); !slices.Equal(
					got,
					want,
				) {
					t.Errorf("%s networks = %v, want %v", c.service, got, want)
				}
				var wantSysctls []string
				for _, sysctl := range c.sysctls {
					wantSysctls = append(wantSysctls, sysctl[0]+"="+sysctl[1])
				}
				if got := commandOptions(single(t, unit, "ExecStart"), "--sysctl"); !slices.Equal(
					got,
					wantSysctls,
				) {
					t.Errorf("%s sysctls = %v, want %v", c.service, got, wantSysctls)
				}
			}
			for _, network := range bridgeNetworks {
				unit := generated[profile.resource(string(network))+"-network.service"]
				start := single(t, unit, "ExecStart")
				wantInternal := network == executionNetwork || network == controlNetwork
				gotInternal := slices.Contains(strings.Fields(start), "--internal")
				if gotInternal != wantInternal {
					t.Errorf(
						"%s --internal = %t, want %t (%s)",
						network,
						gotInternal,
						wantInternal,
						start,
					)
				}
			}
		})
	}
}

func TestQuadletGeneratorProxySecrets(t *testing.T) {
	profile := testProfile()
	profile.StateDir = t.TempDir()
	writeProxyPolicy(t, profile, "egress: {}\nproxy: {secrets: [example-key]}\n")
	units := generateQuadletServices(t, profile)
	start := single(t, units["q15-proxy.service"], "ExecStart")
	if got := commandOptions(start, "--secret"); !slices.Equal(got, []string{
		"example-key,type=mount,uid=0,gid=0,mode=0400",
	}) {
		t.Fatalf("proxy secret mounts = %v", got)
	}
	if !strings.Contains(start, "EXAMPLE_KEY_FILE=/run/secrets/example-key") {
		t.Fatalf("missing proxy secret path in %s", start)
	}
}

func generateQuadletServices(t *testing.T, profile Profile) map[string]map[string][]string {
	t.Helper()
	generator := os.Getenv("Q15_TEST_QUADLET_GENERATOR")
	if generator == "" {
		t.Skip("set Q15_TEST_QUADLET_GENERATOR to validate with Podman's generator")
	}
	dir := t.TempDir()
	if _, err := profile.Render(dir); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, generator, "--user", "--dryrun")
	cmd.Env = append(os.Environ(), "QUADLET_UNIT_DIRS="+dir)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("Quadlet generator: %v\n%s", err, output)
	}
	units := make(map[string]map[string][]string)
	for _, name := range profile.ServiceNames() {
		_, unit, ok := strings.Cut(string(output), "---"+name+"---\n")
		if !ok {
			t.Fatalf("no generated %s service in:\n%s", name, output)
		}
		unit, _, _ = strings.Cut(unit, "\n---")
		units[name] = directives(t, []byte(unit))
	}
	return units
}

func commandOptions(command, option string) []string {
	fields := strings.Fields(command)
	var values []string
	for i, field := range fields {
		if field == option && i+1 < len(fields) {
			values = append(values, fields[i+1])
		}
	}
	return values
}
