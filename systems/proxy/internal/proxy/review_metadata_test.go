package proxy

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/elazarl/goproxy"
	"github.com/q15co/q15/libs/proxy-contract/policy"
)

func TestReviewMetadataValidation(t *testing.T) {
	const url = "https://service.example.test/upload"
	target := destination{host: "service.example.test", port: 443}
	rules, err := compileRules([]Rule{{
		MatchHosts:        []string{target.host},
		MatchPathPrefixes: []string{"/upload"},
		ReplacePlaceholder: []PlaceholderReplacement{{
			Placeholder: "fixture-placeholder", Secret: "api", In: []string{"header"},
			Header: &policy.ProxyCredentialHeader{Name: "Cookie", Value: "session={placeholder}"},
		}, {
			Placeholder: "fixture-placeholder", Secret: "api", In: []string{"header"},
			Header: &policy.ProxyCredentialHeader{
				Name:  "X-Service-Credential",
				Value: "{placeholder}",
			},
		}},
	}}, map[string]string{"api": "fixture-value"})
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{compiledRules: rules}
	for _, tt := range []struct {
		name, method, host, path, header, value, problem string
	}{
		{name: "ordinary JSON", header: "Content-Type", value: "application/json; charset=utf-8"},
		{name: "malformed content type", header: "Content-Type", value: "not a media type", problem: "unsupported_header"},
		{name: "protocol upgrade", header: "Upgrade", value: "websocket", problem: "unsupported_transport"},
		{name: "bound credential", header: "Cookie", value: "session=fixture-placeholder"},
		{name: "credential shape", header: "Cookie", value: "session=fixture-placeholder; theme=dark", problem: "unsupported_header"},
		{name: "cookie outside rule path", path: "/other", header: "Cookie", value: "session=fixture-placeholder", problem: "unsupported_header"},
		{name: "cookie mismatches binding", header: "Cookie", value: "session=client", problem: "unsupported_header"},
		{name: "bound custom credential", header: "X-Service-Credential", value: "fixture-placeholder"},
		{name: "unmanaged custom credential", header: "X-Service-Credential", value: "client-token", problem: "unsupported_header"},
		{name: "credential outside rule path", path: "/other", header: "X-Service-Credential", value: "fixture-placeholder", problem: "unsupported_header"},
		{name: "unmanaged authorization", header: "Authorization", value: "Bearer example", problem: "unsupported_header"},
		{name: "unmanaged API key", header: "X-Api-Key", value: "example", problem: "unsupported_header"},
		{name: "authority mismatch", host: "other.example.test", problem: "invalid_authority"},
		{name: "extension method", method: "PROPFIND", problem: "unsupported_method"},
		{name: "custom metadata", header: "X-Client-Tag", value: "sample"},
		{name: "connection names request framing", header: "Connection", value: "content-length", problem: "unsupported_transport"},
		{name: "client timezone", header: "Time-Zone", value: "Etc/UTC"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, url, nil)
			if tt.method != "" {
				req.Method = tt.method
			}
			if tt.host != "" {
				req.Host = tt.host
			}
			if tt.path != "" {
				req.URL.Path = tt.path
			}
			if tt.header != "" {
				req.Header.Set(tt.header, tt.value)
			}
			if got := s.reviewMetadataProblem(req, target, s.matchingRules(req)); got != tt.problem {
				t.Fatalf("metadata validation = %q, want %q", got, tt.problem)
			}
		})
	}
}

func TestReviewPreservesClientHeaders(t *testing.T) {
	browser := http.Header{
		"Accept-Encoding":    {"gzip, deflate, br, zstd"},
		"Accept-Language":    {"en-US,en;q=0.9"},
		"Connection":         {"keep-alive"},
		"Sec-Ch-Ua":          {`"Chromium";v="158", "Not=A?Brand";v="99"`},
		"Sec-Ch-Ua-Mobile":   {"?0"},
		"Sec-Ch-Ua-Platform": {`"Linux"`},
		"Sec-Fetch-Site":     {"same-origin"},
		"User-Agent":         {"Chromium/158.0.0.0"},
	}
	subresource := func(accept, destination, mode string) http.Header {
		headers := browser.Clone()
		headers.Set("Accept", accept)
		headers.Set("Referer", "https://service.example.test/")
		headers.Set("Sec-Fetch-Dest", destination)
		headers.Set("Sec-Fetch-Mode", mode)
		return headers
	}
	document := browser.Clone()
	document.Set(
		"Accept",
		"text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp,image/apng,*/*;q=0.8,application/signed-exchange;v=b3;q=0.7",
	)
	document.Set("Sec-Fetch-Dest", "document")
	document.Set("Sec-Fetch-Mode", "navigate")
	document.Set("Sec-Fetch-Site", "none")
	document.Set("Sec-Fetch-User", "?1")
	document.Set("Upgrade-Insecure-Requests", "1")
	reload := document.Clone()
	reload.Set("Cache-Control", "no-cache")
	reload.Set("Pragma", "no-cache")
	reload.Set("Priority", "u=0, i")

	for _, tt := range []struct {
		name, method string
		headers      http.Header
	}{
		{name: "Chromium document", headers: document},
		{name: "Chromium reload", headers: reload},
		{name: "Chromium CSS", headers: subresource("text/css,*/*;q=0.1", "style", "no-cors")},
		{name: "Chromium JavaScript", headers: subresource("*/*", "script", "no-cors")},
		{name: "Chromium image", headers: subresource("image/avif,image/webp,image/apng,image/svg+xml,image/*,*/*;q=0.8", "image", "no-cors")},
		{name: "Wrangler token verification", headers: http.Header{
			"Accept": {"*/*"}, "Accept-Language": {"*"}, "Sec-Fetch-Mode": {"cors"}, "User-Agent": {"wrangler/4.112.0"},
		}},
		{name: "GitHub CLI GraphQL", method: http.MethodPost, headers: http.Header{
			"Accept":               {"application/vnd.github.merge-info-preview+json, application/vnd.github.nebula-preview"},
			"Content-Type":         {"application/json"},
			"Graphql-Features":     {"merge_queue"},
			"User-Agent":           {"GitHub CLI 2.106.0"},
			"X-Github-Api-Version": {"2022-11-28"},
		}},
		{name: "Git media type", headers: http.Header{"Accept": {"application/x-git-upload-pack-result"}}},
		{name: "multiple client values", headers: http.Header{
			"Accept": {"application/json", "fixture-data"}, "Graphql-Features": {"merge_queue", "fixture-data"},
		}},
		{name: "connection metadata", headers: http.Header{
			"X-Client-Tag": {"sample"}, "X-Connection-Note": {"local"}, "Connection": {"keep-alive, x-connection-note"},
			"Keep-Alive": {"timeout=5"}, "Te": {"trailers"}, "Proxy-Authorization": {"Basic YTpi"},
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(tt.method, "https://service.example.test/", nil)
			req.Header = tt.headers.Clone()
			target := destination{host: "service.example.test", port: 443}
			s := &Server{}
			if problem := s.reviewMetadataProblem(req, target, nil); problem != "" {
				t.Fatalf("metadata refused: %s", problem)
			}
			want := tt.headers.Clone()
			want.Del("Accept-Encoding")
			want.Del("Connection")
			want.Del("X-Connection-Note")
			want.Del("Keep-Alive")
			want.Del("Te")
			want.Del("Proxy-Authorization")
			input := (reviewBuilder{scanner: bodyScanner{maxBodyBytes: defaultMaxBodyBytes}}).buildDecisionInput(
				req,
				target,
				nil,
				nil,
			)
			prepareReviewedMetadata(req, target)
			if !maps.EqualFunc(req.Header, want, slices.Equal) {
				t.Fatalf("upstream headers = %v, want %v", req.Header, want)
			}
			if input.ContentType != want.Get("Content-Type") {
				t.Fatalf("review content type = %q", input.ContentType)
			}
			want.Del("Content-Type")
			if len(input.Omissions) != 0 || !maps.EqualFunc(input.Headers, want, slices.Equal) {
				t.Fatalf(
					"review headers = %v, want %v, omissions = %v",
					input.Headers,
					want,
					input.Omissions,
				)
			}
		})
	}
}

func TestReviewedRequestMasksManagedHeaders(t *testing.T) {
	const service = "https://service.example.test/resource"
	const placeholder = "fixture-placeholder"
	const secret = "fixture-secret"
	rules, err := compileRules([]Rule{{
		MatchHosts: []string{"service.example.test"},
		SetHeader:  map[string]string{"Cookie": "session=managed-cookie"},
		ReplacePlaceholder: []PlaceholderReplacement{{
			Placeholder: placeholder, Secret: "api", In: []string{"header"},
		}, {
			Placeholder: placeholder, Secret: "api", In: []string{"header"},
			Header: &policy.ProxyCredentialHeader{
				Name:  "Accept",
				Value: "application/{placeholder}",
			},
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
		reviewer: reviewerFunc(func(_ context.Context, input ReviewInput) (ReviewResult, error) {
			reviewed = input.Host == "service.example.test" && input.Path == "/resource"
			if input.Headers.Get("Cookie") != managedCredential ||
				input.Headers.Get("Authorization") != managedCredential ||
				input.Headers.Get(
					"Accept",
				) != managedCredential || input.Headers.Get("Time-Zone") != "Etc/UTC" {
				t.Error(
					"reviewer did not receive masked credentials and the original client timezone",
				)
			}
			return ReviewResult{Recommendation: ReviewAllow}, nil
		}),
	}
	req := httptest.NewRequest(http.MethodGet, service, nil)
	req.Header.Set("Time-Zone", "Etc/UTC")
	req.Header.Set("Cookie", "theme=dark")
	req.Header.Set("Authorization", "token "+placeholder)
	req.Header.Set("Accept", "application/"+placeholder)
	_, resp := server.handleRequest(req, &goproxy.ProxyCtx{Req: req})
	if resp != nil {
		_ = resp.Body.Close()
		t.Fatalf("request refused: %s", resp.Status)
	}
	if !reviewed || req.Header.Get("Time-Zone") != "Etc/UTC" ||
		req.Header.Get("Cookie") != "session=managed-cookie" ||
		req.Header.Get("Authorization") != "token "+secret ||
		req.Header.Get("Accept") != "application/"+secret {
		t.Fatal(
			"expected a reviewed request with the managed credentials and original client timezone",
		)
	}
}

func TestReviewRejectsIncompleteHeaderEvidence(t *testing.T) {
	for _, tc := range []struct{ value, problem string }{
		{strings.Repeat("a", maxDecisionHeaderBytes), "headers_too_large"},
		{"\xff", "headers_invalid_utf8"},
	} {
		t.Run(tc.problem, func(t *testing.T) {
			headers, problem := decisionHeaders(http.Header{"Referer": {tc.value}}, nil)
			if headers != nil || problem != tc.problem {
				t.Fatalf("problem = %q, want %q", problem, tc.problem)
			}
		})
	}
}
