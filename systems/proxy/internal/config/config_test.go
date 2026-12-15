package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadRuntimeWithoutCredentials(t *testing.T) {
	path := filepath.Join(t.TempDir(), "proxy.yaml")
	if err := os.WriteFile(path, []byte("egress: {}\nproxy: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runtime, err := LoadRuntime(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(runtime.SecretValues) != 0 || len(runtime.EnvValues) != 0 || len(runtime.Rules) != 0 {
		t.Fatal("proxy added credentials or rules to an empty policy")
	}
}

func TestLoadRuntimeResolvesProxyEnvAndPolicyRevision(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "ghp_test_123")

	path := filepath.Join(t.TempDir(), "proxy.yaml")
	if err := os.WriteFile(path, []byte(`
egress: {}
proxy:
  no_proxy:
    - localhost
    - 127.0.0.1
  set_lowercase_proxy_env: true
  secrets:
    - github_token
  rules:
    - name: github-api
      match_hosts:
        - api.github.com
  env:
    - name: GH_TOKEN
      secret: github_token
      rules:
        - github-api
      header:
        name: authorization
        value: 'Bearer {placeholder}'
`), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}

	runtime, err := LoadRuntime(path)
	if err != nil {
		t.Fatalf("LoadRuntime() error = %v", err)
	}
	if runtime.ServiceVersion != "dev" {
		t.Fatalf("ServiceVersion = %q, want %q", runtime.ServiceVersion, "dev")
	}
	if runtime.AdminListen != ":50052" {
		t.Fatalf("AdminListen = %q, want %q", runtime.AdminListen, ":50052")
	}
	if runtime.ProxyListen != ":18080" {
		t.Fatalf("ProxyListen = %q, want %q", runtime.ProxyListen, ":18080")
	}
	if runtime.AdvertiseProxyURL != "http://q15-proxy:18080" {
		t.Fatalf(
			"AdvertiseProxyURL = %q, want %q",
			runtime.AdvertiseProxyURL,
			"http://q15-proxy:18080",
		)
	}
	if runtime.StateDir != "/var/lib/q15/proxy" {
		t.Fatalf("StateDir = %q, want %q", runtime.StateDir, "/var/lib/q15/proxy")
	}
	if runtime.NoProxy != "localhost,127.0.0.1" {
		t.Fatalf("NoProxy = %q, want %q", runtime.NoProxy, "localhost,127.0.0.1")
	}
	if got := runtime.SecretValues["github_token"]; got != "ghp_test_123" {
		t.Fatalf("SecretValues[github_token] = %q, want %q", got, "ghp_test_123")
	}
	placeholder := runtime.EnvValues["GH_TOKEN"]
	if !strings.HasPrefix(placeholder, "__Q15_PROXY_ENV_") {
		t.Fatalf("unexpected placeholder: %q", placeholder)
	}
	if placeholder == "ghp_test_123" {
		t.Fatalf("placeholder should not equal the real secret")
	}
	if len(runtime.Rules) != 1 || len(runtime.Rules[0].ReplacePlaceholder) != 1 {
		t.Fatalf("expected expanded placeholder replacement, got %#v", runtime.Rules)
	}
	if header := runtime.Rules[0].ReplacePlaceholder[0].Header; header == nil ||
		header.Name != "Authorization" || header.Value != "Bearer {placeholder}" {
		t.Fatalf("credential header binding was lost: %#v", header)
	}
	if runtime.PolicyRevision == "" {
		t.Fatal("expected policy revision")
	}
}

func TestLoadRuntimeFindsSeparateReviewCredential(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "fixture-github")
	t.Setenv("OLLAMA_API_KEY", "")
	t.Setenv("OLLAMA_API_KEY_FILE", "")
	path := filepath.Join(t.TempDir(), "proxy.yaml")
	if err := os.WriteFile(path, []byte(`egress:
  decision:
    model: clef
    mode: shadow
proxy:
  secrets: [github_token]
`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadRuntime(path); err == nil || !strings.Contains(err.Error(), "OLLAMA_API_KEY") {
		t.Fatalf("missing review credential yielded %v", err)
	}
	keyPath := filepath.Join(t.TempDir(), "ollama-key")
	if err := os.WriteFile(keyPath, []byte("fixture-ollama\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OLLAMA_API_KEY_FILE", keyPath)
	runtime, err := LoadRuntime(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.DecisionAPIKey != "fixture-ollama" || len(runtime.SecretValues) != 1 ||
		len(runtime.EnvValues) != 0 {
		t.Fatal("review credential was not isolated from proxy request substitutions")
	}
}

func TestLoadRuntimeRequiresSecretEnv(t *testing.T) {
	t.Setenv("GH_TOKEN", "")

	path := filepath.Join(t.TempDir(), "proxy.yaml")
	if err := os.WriteFile(path, []byte(`
egress: {}
proxy:
  secrets:
    - gh_token
  rules:
    - name: github-api
      match_hosts:
        - api.github.com
`), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}

	if _, err := LoadRuntime(path); err == nil {
		t.Fatal("expected missing secret env error")
	}
}

func TestLoadRuntimeReadsSecretFromFileEnv(t *testing.T) {
	secretPath := filepath.Join(t.TempDir(), "gh-token.txt")
	if err := os.WriteFile(secretPath, []byte("ghp_file_123\n"), 0o600); err != nil {
		t.Fatalf("write secret file: %v", err)
	}
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GITHUB_TOKEN_FILE", secretPath)

	path := filepath.Join(t.TempDir(), "proxy.yaml")
	if err := os.WriteFile(path, []byte(`
egress: {}
proxy:
  secrets:
    - github_token
  rules:
    - name: github-api
      match_hosts:
        - api.github.com
`), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}

	runtime, err := LoadRuntime(path)
	if err != nil {
		t.Fatalf("LoadRuntime() error = %v", err)
	}
	if runtime.SecretValues["github_token"] != "ghp_file_123" {
		t.Fatalf(
			"SecretValues[github_token] = %q, want %q",
			runtime.SecretValues["github_token"],
			"ghp_file_123",
		)
	}
}

func TestLoadRejectsUnknownField(t *testing.T) {
	path := filepath.Join(t.TempDir(), "proxy.yaml")
	if err := os.WriteFile(path, []byte(`
proxy:
  unknown_field: true
`), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}

	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "unknown_field") {
		t.Fatalf("Load() error = %v, want unknown field error", err)
	}
}
