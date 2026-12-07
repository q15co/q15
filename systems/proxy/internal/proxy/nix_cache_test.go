package proxy

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/elazarl/goproxy"
	"github.com/q15co/q15/libs/proxy-contract/policy"
)

func TestNixCacheBypassKeepsReviewForOtherRequests(t *testing.T) {
	const base = "https://cache.nixos.org"
	const info = "/nix-cache-info"
	for _, tt := range []struct {
		name, method, url, key, value, body string
		bypass, deny, absent, unsupported   bool
	}{
		{name: "cache info", method: "GET", url: base + info, key: "User-Agent", value: "curl/8.14.1 Nix/2.30.0", bypass: true},
		{name: "no allow rule", method: "GET", url: base + info, absent: true},
		{name: "narinfo", method: "HEAD", url: base + "/" + strings.Repeat("a", 32) + ".narinfo", bypass: true},
		{name: "nar", method: "GET", url: base + "/nar/" + strings.Repeat("1", 52) + ".nar.xz", bypass: true},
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
		{name: "custom header", method: "GET", url: base + info, key: "X-Extra", value: "notes", unsupported: true},
		{name: "destination deny", method: "GET", url: base + info, deny: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var calls int
			cfg := policy.Egress{
				Decision: &policy.Decision{Mode: policy.DecisionEnforce, Model: "review-test"},
			}
			if !tt.absent {
				cfg.AllowReads = []policy.ReadAllowRule{policy.NixCacheReadRule()}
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
				reviewer: reviewerFunc(func(context.Context, ReviewInput) (ReviewResult, error) {
					calls++
					return ReviewResult{Recommendation: ReviewHold}, nil
				}),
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
