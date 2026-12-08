package policy

import (
	"slices"
	"strings"
	"testing"
)

func TestEgressNormalizesRules(t *testing.T) {
	cfg := Egress{
		Deny: []DenyRule{
			{Name: "blocked", MatchHosts: []string{"*.Example.com.", "*.example.com"}},
		},
		Tunnel: []TunnelRule{
			{Name: "raw", Host: "::ffff:192.0.2.1", Port: 9000, Reason: " test service "},
		},
	}
	got, err := cfg.Normalize()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Deny[0].MatchHosts, []string{"*.example.com"}) ||
		!slices.Equal(got.Deny[0].Ports, []uint16{80, 443}) {
		t.Fatalf("deny rule = %#v", got.Deny[0])
	}
	if got.Tunnel[0].Host != "192.0.2.1" || got.Tunnel[0].Reason != "test service" {
		t.Fatalf("tunnel rule = %#v", got.Tunnel[0])
	}
}

func TestEgressRejectsIncompleteOrBroadTunnel(t *testing.T) {
	for _, tt := range []struct {
		rule TunnelRule
		want string
	}{
		{TunnelRule{Name: "raw", Host: "*.example.com", Port: 9000, Reason: "test"}, "DNS name or IP literal"},
		{TunnelRule{Name: "raw", Host: "example.com", Reason: "test"}, "port is required"},
		{TunnelRule{Name: "raw", Host: "example.com", Port: 9000}, "reason is required"},
	} {
		_, err := (Egress{Tunnel: []TunnelRule{tt.rule}}).Normalize()
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("tunnel %#v: error = %v, want %q", tt.rule, err, tt.want)
		}
	}
}

func TestReadAllowRuleRequiresExactHostAndFullPath(t *testing.T) {
	egress := Egress{
		AllowReads: []ReadAllowRule{
			{Name: "catalog", Host: "PACKAGES.EXAMPLE.", MatchPath: `/catalog|/catalog/index`},
		},
	}
	normalized, err := egress.Normalize()
	if err != nil {
		t.Fatal(err)
	}
	rule := normalized.AllowReads[0]
	if rule.Host != "packages.example" || !rule.MatchesPath("/catalog/index") ||
		!rule.MatchesPath("/catalog") ||
		rule.MatchesPath("/catalog/other") ||
		rule.MatchesPath("/ignored/catalog") {
		t.Fatalf("unexpected read allow rule: %+v", rule)
	}
	for _, broken := range []ReadAllowRule{
		{Name: "wildcard", Host: "*.example", MatchPath: `/catalog`},
		{Name: "unbounded", Host: "packages.example", MatchPath: `.*`},
		{Name: "broken", Host: "packages.example", MatchPath: `/(`},
	} {
		if _, err := (Egress{AllowReads: []ReadAllowRule{broken}}).Normalize(); err == nil {
			t.Fatalf("accepted invalid allow rule: %+v", broken)
		}
	}
}
