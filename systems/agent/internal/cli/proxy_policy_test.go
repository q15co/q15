package cli

import (
	"bytes"
	"slices"
	"testing"

	"github.com/q15co/q15/libs/proxy-contract/policy"
	"github.com/q15co/q15/systems/agent/internal/command"
)

func TestProxyPolicyCommandRendersFromDevelopmentBuild(t *testing.T) {
	var output bytes.Buffer
	env := command.Env{Stdout: &output, Release: "dev"}
	if err := Run(t.Context(), env, []string{"proxy-policy", "--stack", "Demo Stack"}); err != nil {
		t.Fatal(err)
	}
	cfg, err := policy.Decode(output.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	if cfg.SchemaVersion != policy.SchemaVersion ||
		!slices.Contains(cfg.Proxy.NoProxy, "demo-stack-exec") {
		t.Fatalf("unexpected rendered policy: %s", output.String())
	}
	if got := cfg.Egress.MarkersFile; got != "/etc/q15/proxy/markers.txt" {
		t.Fatalf("markers_file = %q, want /etc/q15/proxy/markers.txt", got)
	}
}
