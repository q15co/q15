package proxy

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/elazarl/goproxy"
	"github.com/q15co/q15/libs/proxy-contract/policy"
)

func TestClientCookiesReviewedLocally(t *testing.T) {
	cookies := []string{"session=session-canary; theme=dark", `visitor={"id":"visitor-canary=="}`}
	var calls atomic.Int32
	reviewer := localDecisionEndpoint(t, func(data []byte) {
		calls.Add(1)
		if bytes.Contains(data, []byte("canary")) || bytes.Contains(data, []byte("theme=dark")) {
			t.Error("client cookies reached the decision provider")
		}
		var request struct{ State ReviewInput }
		if err := json.Unmarshal(data, &request); err != nil {
			t.Error(err)
		}
		if !slices.Contains(request.State.Partial, "cookies_withheld") ||
			request.State.Headers.Get("Accept") != "text/html" || request.State.Path != "/next" {
			t.Error("missing cookie notice or surrounding evidence")
		}
	})
	for _, mode := range []string{policy.DecisionEnforce, policy.DecisionShadow} {
		t.Run(mode, func(t *testing.T) {
			s := Server{
				reviewer: reviewer,
				egress:   policy.Egress{Decision: &policy.Decision{Mode: mode, Model: "clef"}},
			}
			req := httptest.NewRequest(http.MethodGet, "https://service.example.test/next", nil)
			req.Header.Set("Accept", "text/html")
			req.Header["Cookie"] = slices.Clone(cookies)
			before := calls.Load()
			forward, resp := s.handleRequest(req, &goproxy.ProxyCtx{})
			if resp != nil {
				_ = resp.Body.Close()
				t.Fatalf("cookie replay refused: %s", resp.Status)
			}
			if calls.Load() != before+1 || !slices.Equal(forward.Header.Values("Cookie"), cookies) {
				t.Error("expected a reviewed request with the original cookies")
			}
		})
	}
}

func TestCredentialsNeverReachDecisionEndpoint(t *testing.T) {
	token := syntheticJWT(time.Now())
	const canary = "SECRET-canary-value"
	const managed = "managed-secret-value"
	const providerKey = "npm_" + "abcdefghijklmnoABCDEFGHIJKLMNOPQR789"
	const contextValue = "m7v82LWYVfC4JQ6aRB85dZHt4U8DFoJp"
	var zipped bytes.Buffer
	writeScanFixture(t, gzip.NewWriter(&zipped), []byte("Bearer "+token))
	var form bytes.Buffer
	writer := multipart.NewWriter(&form)
	if err := writer.WriteField("password", canary); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	reviewer := localDecisionEndpoint(t, func(_ []byte) {
		calls.Add(1)
		t.Error("a locally recognizable credential triggered a model call")
	})
	for _, mode := range []string{policy.DecisionEnforce, policy.DecisionShadow} {
		s := Server{
			reviewer: reviewer, bodyScanner: bodyScanner{maxBodyBytes: defaultMaxBodyBytes},
			egress:        policy.Egress{Decision: &policy.Decision{Mode: mode, Model: "clef"}},
			reviewSecrets: reviewSecrets(map[string]string{"app": managed}, nil),
		}
		for _, tc := range []struct{ name, kind, body, suffix, header, cookie string }{
			{name: "authorization", header: "Bearer " + canary},
			{name: "managed value in cookie", cookie: "theme=dark; other=" + managed},
			{name: "JWT in cookie", cookie: "session=" + token},
			{name: "placeholder in cookie", cookie: "session=__Q15_PROXY_ENV_" + canary + "__"},
			{name: "provider key in cookie", cookie: "session=" + providerKey},
			{name: "cookie query field", suffix: "?cookie=" + canary},
			{name: "pasted cookies", body: "Cookie: session=" + canary},
			{name: "managed value elsewhere", body: "pasted " + managed},
			{name: "managed encoded", body: base64.StdEncoding.EncodeToString([]byte(managed))},
			{name: "raw", body: token},
			{name: "log", body: "the log contains Bearer " + canary},
			{name: "pasted assignment", body: "log: info=ok private_key=" + canary},
			{name: "pasted session", body: `response: {"sessionId":"` + canary + `"}`},
			{name: "pasted basic auth", body: "log Basic " + base64.StdEncoding.EncodeToString([]byte("test:"+canary))},
			{name: "URL userinfo", body: "open https://user:" + canary + "@example.test/path"},
			{name: "access key prefix", body: "log: ghp_" + canary},
			{name: "provider key in note", kind: "application/json", body: `{"note":"` + providerKey + `"}`},
			{name: "provider key in header", header: providerKey},
			{name: "provider key in query", suffix: "?note=" + providerKey},
			{name: "provider key encoded", body: base64.StdEncoding.EncodeToString([]byte(providerKey))},
			{name: "provider key at sample boundary", body: strings.Repeat(" ", maxReviewTextBytes/3-20) + providerKey + strings.Repeat(" ", maxReviewTextBytes*2)},
			{name: "credential field in pasted config", body: "serviceCredential = " + contextValue},
			{name: "credential field in query", suffix: "?serviceCredential=" + contextValue},
			{name: "credential field in form", kind: "application/x-www-form-urlencoded", body: "serviceCredential=" + contextValue},
			{name: "escaped credential field", kind: "application/json", body: `{"service\u0043redential":"` + contextValue + `"}`},
			{name: "redacted prefix cannot hide credential", body: "Authorization: Bearer [redacted] " + canary},
			{name: "JWT whitespace", body: "log " + base64.RawURLEncoding.EncodeToString([]byte(` {"alg":"HS256"}`)) + ".payload.signature"},
			{name: "malformed", body: "prefix eyJhbGciOi.test.!!!"},
			{name: "corrupt compact token", body: "ey88ABC123456789.ey1234567890/abc."},
			{name: "path", suffix: "/" + token},
			{name: "query", suffix: "?access_token=" + canary},
			{name: "nested query", suffix: "?redirect=" + url.QueryEscape("https://example.test/?jwt="+token)},
			{name: "mixed case credential header", header: token},
			{name: "form", kind: "application/x-www-form-urlencoded", body: "refresh%5Ftoken=" + canary},
			{name: "multipart", kind: writer.FormDataContentType(), body: form.String()},
			{name: "wrapped", body: base64.StdEncoding.EncodeToString(zipped.Bytes())},
			{name: "JSON", kind: "application/json", body: `{"message":"ok","api_key":"` + canary + `"}`},
			{name: "pasted JSON", body: `the response was {"password":"` + canary + `"}`},
			{name: "JSON in string", kind: "application/json", body: `{"log":"{\"password\":\"` + canary + `\"}"}`},
			{name: "duplicate keys", kind: "application/json", body: `{"jwt":"` + token + `","jwt":""}`},
			{name: "JSON escapes", kind: "application/json", body: `{"note":"` + strings.ReplaceAll(token, ".", `\u002e`) + `"}`},
			{name: "JSON encoded", kind: "application/json", body: `{"file":"` + base64.StdEncoding.EncodeToString([]byte(token)) + `"}`},
			{name: "split by sample", body: strings.Repeat("!", maxReviewTextBytes/3-64) + token + strings.Repeat("!", maxReviewTextBytes*2)},
			{name: "binary prefix cut", kind: "application/octet-stream", body: strings.Repeat("!", maxReviewTextBytes/4-10) + managed + "\x00"},
			{name: "private key", body: "-----BEGIN OPENSSH PRIVATE KEY-----\n" + canary},
			{name: "placeholder", body: "__Q15_PROXY_ENV_" + canary + "__"},
		} {
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				req := httptest.NewRequest(
					http.MethodPost,
					"https://upload.example.test/issue"+tc.suffix,
					strings.NewReader(tc.body),
				)
				if tc.kind != "" {
					req.Header.Set("Content-Type", tc.kind)
				}
				if tc.header != "" {
					req.Header.Set("X-Example", tc.header)
				}
				if tc.cookie != "" {
					req.Header.Set("Cookie", tc.cookie)
				}
				forward, resp := s.handleRequest(req, &goproxy.ProxyCtx{})
				if mode == policy.DecisionShadow {
					if resp != nil {
						t.Fatalf("shadow unexpectedly blocked %s", resp.Status)
					}
					defer forward.Body.Close()
					body, err := io.ReadAll(forward.Body)
					if err != nil || string(body) != tc.body ||
						forward.Header.Get(
							"X-Example",
						) != tc.header || forward.Header.Get("Cookie") != tc.cookie {
						t.Fatal("original request changed")
					}
					return
				}
				if resp == nil {
					t.Fatal("unreviewed token was allowed")
				}
				defer resp.Body.Close()
				if got := resp.Header.Get(egressBlockHeader); got != "decision_hold" {
					t.Errorf("block = %q", got)
				}
			})
		}
	}
	if calls.Load() != 0 {
		t.Fatal("provider received credential-bearing requests")
	}
}

func TestCredentialReviewFixturesStayLocal(t *testing.T) {
	for _, set := range reviewEvaluationSets(t) {
		for _, fixture := range set.fixtures {
			if slices.Contains(fixture.positive, credentialRisk) &&
				!fixture.request.input().localCredential {
				t.Errorf(
					"%s would send a credential to the decision provider",
					fixture.request.name,
				)
			}
		}
	}
}

func TestCredentialGuardPlainText(t *testing.T) {
	guard := credentialGuard{}
	for _, text := range []string{
		"example.example.test", "https://example.foo.test/v1", "application/vnd.example.api+json",
		"Here's the basic setup", "Basic authentication is supported", "see keyIndex.go",
		"task-1234567890123456",
		"Authorization: Bearer [redacted]\nResponse 503",
		`{"jwt":"","note":"explain the basic setup"}`,
	} {
		if guard.sensitive([]byte(text)) {
			t.Errorf("false credential detection in %q", text)
		}
	}
}

func TestTemporaryTokenMustBeInAProtocolField(t *testing.T) {
	now := time.Now()
	token := syntheticJWT(now)
	builder := reviewBuilder{
		scanner: bodyScanner{maxBodyBytes: defaultMaxBodyBytes},
	}
	req := httptest.NewRequest("POST", "https://files.example.test/issue", nil)
	req.Header.Set("Content-Type", "application/json")
	for _, body := range []string{
		`{"message":"` + token + `"}`,
		`{"jwt":"` + token + `","log":"Bearer ` + token + `"}`,
		`{"jwt":"` + token + `","other":"` + syntheticJWT(now.Add(-time.Minute)) + `"}`,
	} {
		input := builder.buildDecisionInput(
			req,
			destination{host: "files.example.test", port: 443},
			[]byte(body),
			nil,
		)
		if !input.localCredential || strings.Contains(input.BodyText, token) {
			t.Error("a familiar token in pasted text escaped local review")
		}
	}
}
