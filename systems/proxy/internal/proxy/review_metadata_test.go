package proxy

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/elazarl/goproxy"
	"github.com/q15co/q15/libs/proxy-contract/policy"
)

func TestReviewMetadataValidation(t *testing.T) {
	const url = "https://service.example.test/upload"
	target := destination{host: "service.example.test", port: 443}
	rules, err := compileRules([]Rule{{
		MatchHosts: []string{target.host},
		ReplacePlaceholder: []PlaceholderReplacement{{
			Placeholder: "fixture-placeholder", Secret: "api", In: []string{"header"},
			Header: &policy.ProxyCredentialHeader{Name: "Cookie", Value: "session={placeholder}"},
		}},
	}}, map[string]string{"api": "fixture-value"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, method, host, header, value, problem string
	}{
		{name: "ordinary JSON", header: "Content-Type", value: "application/json; charset=utf-8"},
		{name: "bound credential", header: "Cookie", value: "session=fixture-placeholder"},
		{name: "credential shape", header: "Cookie", value: "session=fixture-placeholder; theme=dark", problem: "unsupported_header"},
		{name: "authority mismatch", host: "other.example.test", problem: "invalid_authority"},
		{name: "extension method", method: "PROPFIND", problem: "unsupported_method"},
		{name: "unknown metadata", header: "X-Client-Tag", value: "sample", problem: "unsupported_header"},
		{name: "client timezone", header: "Time-Zone", value: "Etc/UTC"},
		{name: "unrecognized media preference", header: "Accept", value: "application/x-example", problem: "unsupported_header"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, url, nil)
			if tt.method != "" {
				req.Method = tt.method
			}
			if tt.host != "" {
				req.Host = tt.host
			}
			if tt.header != "" {
				req.Header.Set(tt.header, tt.value)
			}
			if got := reviewMetadataProblem(req, target, rules); got != tt.problem {
				t.Fatalf("metadata validation = %q, want %q", got, tt.problem)
			}
		})
	}
}

func TestReviewedRequestDropsUnmanagedTimeZone(t *testing.T) {
	const service = "https://service.example.test/resource"
	const placeholder = "fixture-placeholder"
	const secret = "fixture-secret"
	rules, err := compileRules([]Rule{{
		MatchHosts: []string{"service.example.test"},
		ReplacePlaceholder: []PlaceholderReplacement{{
			Placeholder: placeholder, Secret: "api", In: []string{"header"},
		}},
	}}, map[string]string{"api": secret})
	if err != nil {
		t.Fatal(err)
	}
	var reviewed bool
	server := &Server{
		egress: policy.Egress{
			Decision: &policy.Decision{Mode: policy.DecisionEnforce, Model: "review-test"},
		},
		compiledRules: rules,
		secretValues:  map[string]string{"api": secret},
		reviewer: reviewerFunc(func(_ context.Context, input ReviewInput) (ReviewResult, error) {
			reviewed = input.Host == "service.example.test" && input.Path == "/resource"
			return ReviewResult{Recommendation: ReviewAllow}, nil
		}),
	}
	req := httptest.NewRequest(http.MethodGet, service, nil)
	req.Header.Set("Time-Zone", "Etc/UTC")
	req.Header.Set("Authorization", "token "+placeholder)
	_, resp := server.handleRequest(req, &goproxy.ProxyCtx{Req: req})
	if resp != nil {
		_ = resp.Body.Close()
		t.Fatalf("request refused: %s", resp.Status)
	}
	if !reviewed || req.Header.Get("Time-Zone") != "" ||
		req.Header.Get("Authorization") != "token "+secret {
		t.Fatal("expected a reviewed request with the managed credential and no client timezone")
	}
}
