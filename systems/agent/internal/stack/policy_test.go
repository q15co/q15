package stack

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/q15co/q15/libs/proxy-contract/policy"
)

func TestProxyPolicyYAMLNamesTheStacksOwnServices(t *testing.T) {
	profile := DefaultProfile("1.2.3", "/state")
	profile.AgentName = "Demo Two"

	data, err := profile.ProxyPolicyYAML()
	if err != nil {
		t.Fatalf("ProxyPolicyYAML() error = %v", err)
	}

	cfg, err := policy.Decode(data)
	if err != nil {
		t.Fatalf("decode rendered policy: %v", err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("validate rendered policy: %v", err)
	}

	if cfg.SchemaVersion != policy.SchemaVersion {
		t.Fatalf("SchemaVersion = %d, want %d", cfg.SchemaVersion, policy.SchemaVersion)
	}
	if len(cfg.Egress.Deny) != 0 || len(cfg.Egress.Tunnel) != 0 {
		t.Fatalf("expected open egress, got %#v", cfg.Egress)
	}
	if got := cfg.Egress.MarkersFile; got != "" {
		t.Fatalf("Quadlet starter policy configures a marker file: %q", got)
	}
	wantNoProxy := []string{"localhost", "127.0.0.1", "::1", "demo-two-proxy", "demo-two-exec"}
	if !slices.Equal(cfg.Proxy.NoProxy, wantNoProxy) {
		t.Fatalf("no_proxy = %v, want %v", cfg.Proxy.NoProxy, wantNoProxy)
	}
	if len(cfg.Proxy.Secrets) != 0 || len(cfg.Proxy.Rules) != 0 || len(cfg.Proxy.Env) != 0 {
		t.Fatalf("starter policy grants credentials or sets rules: %#v", cfg.Proxy)
	}
	if !cfg.Proxy.SetLowercaseProxyEnv {
		t.Fatal("starter policy must also prepare lowercase proxy variables")
	}
}

func TestComposeExamplePolicy(t *testing.T) {
	path := filepath.Join("..", "..", "..", "..", "deploy", "compose", "proxy-policy.yaml")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := policy.Decode(data)
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := cfg.Egress.MarkersFile; got != "/etc/q15/proxy/markers.txt" {
		t.Fatalf("Compose policy markers_file = %q, want /etc/q15/proxy/markers.txt", got)
	}
}

func writeProxyPolicy(t *testing.T, profile Profile, data string) {
	t.Helper()
	path := filepath.Join(profile.StateDir, proxyPolicyFile)
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestProxyMountsOnlySecretsFromItsPolicy(t *testing.T) {
	profile := testProfile()
	profile.StateDir = t.TempDir()
	writeProxyPolicy(t, profile, `
egress: {}
proxy:
  secrets: [Example-Key, other_token, example-key]
  rules:
    - name: example
      match_hosts: [api.example.test]
  env:
    - name: CLIENT_TOKEN
      secret: example-key
      rules: [example]
`)
	units := rendered(t, profile)
	proxy := units["q15-proxy.container"]
	want := []string{
		"example-key,type=mount,uid=0,gid=0,mode=0400",
		"other_token,type=mount,uid=0,gid=0,mode=0400",
	}
	if !slices.Equal(proxy["Secret"], want) {
		t.Fatalf("proxy secrets = %v, want %v", proxy["Secret"], want)
	}
	if got := environment(t, proxy, "EXAMPLE_KEY_FILE"); got != "/run/secrets/example-key" {
		t.Fatalf("EXAMPLE_KEY_FILE = %q", got)
	}
	if got := environment(t, proxy, "OTHER_TOKEN_FILE"); got != "/run/secrets/other_token" {
		t.Fatalf("OTHER_TOKEN_FILE = %q", got)
	}
	if hasEnvironment(proxy, "CLIENT_TOKEN") || len(units["q15-exec.container"]["Secret"]) > 0 {
		t.Fatal("proxy secrets must stay separate from the command environment")
	}

	writeProxyPolicy(t, profile, "egress: {}\nproxy: {}\n")
	proxy = rendered(t, profile)["q15-proxy.container"]
	if len(proxy["Secret"]) > 0 || len(proxy["Environment"]) > 0 {
		t.Fatalf("removed credentials remain on the proxy: %v", proxy)
	}
}

func TestProxyDecisionMountsItsKeyOnce(t *testing.T) {
	profile := testProfile()
	profile.StateDir = t.TempDir()
	for _, aliases := range []string{"[]", "[ollama_api_key]"} {
		writeProxyPolicy(t, profile, `
egress:
  decision: {model: clef, mode: enforce}
proxy:
  secrets: `+aliases)
		proxy := rendered(t, profile)["q15-proxy.container"]
		if got := single(t, proxy, "Secret"); got != "ollama_api_key,type=mount,uid=0,gid=0,mode=0400" {
			t.Fatalf("decision secret = %q", got)
		}
		if got := environment(t, proxy, "OLLAMA_API_KEY_FILE"); got != "/run/secrets/ollama_api_key" {
			t.Fatalf("decision key path = %q", got)
		}
	}
}

func TestUnitsRefuseInvalidProxyPolicy(t *testing.T) {
	profile := testProfile()
	profile.StateDir = t.TempDir()
	for _, proxy := range []string{
		"unknown: true",
		"secrets: [../invalid]",
		"secrets: [example-key, example_key]",
		"secrets: [example_file, example]",
	} {
		writeProxyPolicy(t, profile, "egress: {}\nproxy:\n  "+proxy)
		if _, err := profile.Units(); err == nil {
			t.Fatalf("accepted invalid proxy settings: %s", proxy)
		}
	}
}
