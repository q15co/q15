package proxy

import (
	"net/http"
	"net/http/httptest"
	"testing"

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
