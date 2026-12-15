package stack

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/q15co/q15/libs/proxy-contract/policy"
	"go.yaml.in/yaml/v3"
)

// ProxyPolicy provides the stack's bypass list without granting any credentials.
func (p Profile) ProxyPolicy() (policy.Config, error) {
	if err := validateResourceName(p.ResourceName()); err != nil {
		return policy.Config{}, err
	}

	cfg := policy.Config{
		SchemaVersion: policy.SchemaVersion,
		Egress:        &policy.Egress{},
		Proxy: policy.Proxy{
			NoProxy: []string{
				"localhost",
				"127.0.0.1",
				"::1",
				p.resource("proxy"),
				p.resource("exec"),
			},
			SetLowercaseProxyEnv: true,
		},
	}

	if err := cfg.Validate(); err != nil {
		return policy.Config{}, fmt.Errorf("stack: %w", err)
	}
	return cfg, nil
}

// ProxyPolicyYAML renders a starter policy for the operator to customize.
func (p Profile) ProxyPolicyYAML() ([]byte, error) {
	cfg, err := p.ProxyPolicy()
	if err != nil {
		return nil, err
	}
	return yaml.Marshal(cfg)
}

// proxySecrets reads only the policy. Podman supplies the values at startup.
func (p Profile) proxySecrets() ([]string, error) {
	data, err := os.ReadFile(filepath.Join(p.StateDir, proxyPolicyFile))
	if errors.Is(err, os.ErrNotExist) {
		// The starter policy has no credentials.
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	cfg, err := policy.Decode(data)
	if err != nil {
		return nil, err
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	aliases, err := cfg.Proxy.NormalizedSecrets()
	if err != nil {
		return nil, err
	}
	if cfg.Egress.Decision != nil && !slices.Contains(aliases, "ollama_api_key") {
		aliases = append(aliases, "ollama_api_key")
	}

	// The proxy reads NAME before NAME_FILE. A mount path must never be
	// interpreted as another alias's credential.
	used := make(map[string]string)
	for _, alias := range aliases {
		name := policy.SecretEnvName(alias)
		for _, key := range []string{name, name + "_FILE"} {
			if prev, ok := used[key]; ok {
				return nil, fmt.Errorf("secret aliases %q and %q both use %s", prev, alias, key)
			}
			used[key] = alias
		}
	}
	return aliases, nil
}
