package proxy

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/elazarl/goproxy"
	"github.com/q15co/q15/libs/proxy-contract/policy"
)

func TestNixReadBypassKeepsReviewForOtherRequests(t *testing.T) {
	const base = "https://cache.nixos.org"
	const info = "/nix-cache-info"
	const registry = "https://channels.nixos.org/flake-registry.json"
	const channel = "https://channels.nixos.org/nixpkgs-unstable/nixexprs.tar.zst"
	const release = "https://releases.nixos.org/nixpkgs/nixpkgs-27.05pre1234567.012345abcdef/nixexprs.tar.zst"
	for _, tt := range []struct {
		name, method, url, key, value, body   string
		bypass, deny, configured, unsupported bool
	}{
		{name: "cache info", method: "GET", url: base + info, key: "User-Agent", value: "curl/8.14.1 Nix/2.30.0", bypass: true},
		{name: "configured read", method: "GET", url: "https://mirror.example/public.json", configured: true, bypass: true},
		{name: "narinfo", method: "HEAD", url: base + "/" + strings.Repeat("a", 32) + ".narinfo", bypass: true},
		{name: "nar", method: "GET", url: base + "/nar/" + strings.Repeat("1", 52) + ".nar.xz", bypass: true},
		{name: "public registry", method: "GET", url: registry, bypass: true},
		{name: "cached registry", method: "GET", url: registry, key: "If-None-Match", value: `"fixture-etag"`, bypass: true},
		{name: "channel tarball", method: "GET", url: channel, bypass: true},
		{name: "cached channel tarball", method: "GET", url: channel, key: "If-None-Match", value: `"fixture-etag"`, bypass: true},
		{name: "release tarball", method: "GET", url: release, bypass: true},
		{name: "cached release tarball", method: "GET", url: release, key: "If-None-Match", value: `"fixture-etag"`, bypass: true},
		{name: "release with query", method: "GET", url: release + "?source=example"},
		{name: "another release artifact", method: "GET", url: strings.TrimSuffix(release, "nixexprs.tar.zst") + "other.tar.zst"},
		{name: "authenticated channel tarball", method: "GET", url: channel, key: "Authorization", value: "Bearer example", unsupported: true},
		{name: "registry with query", method: "GET", url: registry + "?source=example"},
		{name: "another channels resource", method: "GET", url: "https://channels.nixos.org/help.json", key: "If-None-Match", value: `"fixture-etag"`},
		{name: "authenticated registry", method: "GET", url: registry, key: "Authorization", value: "Bearer example", unsupported: true},
		{name: "query", method: "GET", url: base + info + "?data=notes"},
		{name: "explicit empty query", method: "GET", url: base + info + "?"},
		{name: "other path", method: "GET", url: base + "/notes.narinfo"},
		{name: "escaped path", method: "GET", url: base + "/%6eix-cache-info"},
		{name: "other host", method: "GET", url: "https://mirror.example" + info},
		{name: "other port", method: "GET", url: base + ":8443" + info},
		{name: "write", method: "POST", url: base + info},
		{name: "body", method: "GET", url: base + info, body: "notes"},
		{name: "authorization", method: "GET", url: base + info, key: "Authorization", value: "Bearer example", unsupported: true},
		{name: "cookie", method: "GET", url: base + info, key: "Cookie", value: "session=example", unsupported: true},
		{name: "custom header", method: "GET", url: base + info, key: "X-Extra", value: "notes"},
		{name: "destination deny", method: "GET", url: base + info, deny: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var calls int
			cfg := policy.Egress{
				Decision: &policy.Decision{Mode: policy.DecisionEnforce, Model: "review-test"},
			}
			if tt.configured {
				cfg.AllowReads = []policy.ReadAllowRule{
					{Name: "public_read", Host: "mirror.example", MatchPath: `/public\.json`},
				}
			}
			if tt.deny {
				cfg.Deny = []policy.DenyRule{
					{
						Name:       "local-test",
						MatchHosts: []string{"cache.nixos.org"},
						Ports:      []uint16{443},
					},
				}
			}
			egress, err := cfg.Normalize()
			if err != nil {
				t.Fatal(err)
			}
			s := &Server{
				bodyScanner: bodyScanner{maxBodyBytes: defaultMaxBodyBytes},
				egress:      egress,
				reviewer: reviewerFunc(
					func(_ context.Context, input ReviewInput) (ReviewResult, error) {
						calls++
						if (tt.key == "If-None-Match" || tt.key == "X-Extra") &&
							input.Headers.Get(tt.key) != tt.value {
							t.Errorf("review did not receive %s", tt.key)
						}
						return ReviewResult{Recommendation: ReviewHold}, nil
					},
				),
			}
			req := httptest.NewRequest(tt.method, tt.url, strings.NewReader(tt.body))
			if tt.key != "" {
				req.Header.Set(tt.key, tt.value)
			}
			_, resp := s.handleRequest(req, &goproxy.ProxyCtx{Req: req})
			if resp != nil {
				_ = resp.Body.Close()
			}
			switch {
			case tt.bypass:
				if calls != 0 || resp != nil || req.UserAgent() != "q15-proxy" {
					t.Fatalf("cache read did not bypass safely: calls=%d, response=%v", calls, resp)
				}
				if len(req.Header.Values("If-None-Match")) != 0 {
					t.Fatal("bypassed request retained a client-supplied cache validator")
				}
			case tt.deny:
				if calls != 0 || resp == nil || resp.Header.Get(refusalHeader) == "" {
					t.Fatalf(
						"destination deny did not precede bypass: calls=%d, response=%v",
						calls,
						resp,
					)
				}
			case tt.unsupported:
				if calls != 0 || resp == nil ||
					resp.Header.Get(egressBlockHeader) != "decision_incomplete" {
					t.Fatalf(
						"unsupported metadata reached review or the Nix bypass: calls=%d, response=%v",
						calls,
						resp,
					)
				}
			default:
				if calls != 1 || resp == nil ||
					resp.Header.Get(egressBlockHeader) != "decision_hold" {
					t.Fatalf("request fell outside review: calls=%d, response=%v", calls, resp)
				}
			}
		})
	}
}
