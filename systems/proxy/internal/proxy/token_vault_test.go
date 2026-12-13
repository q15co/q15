package proxy

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/q15co/q15/libs/proxy-contract/policy"
)

const sessionTrace = "ad3f6400ad3f6400ad3f6400ad3f6400"

func newTestSession(t *testing.T, s *Server) *tokenSession {
	t.Helper()
	revoke := s.OpenTokenSession(sessionTrace)
	if revoke == nil {
		t.Fatal("failed to register command")
	}
	t.Cleanup(revoke)
	return s.tokens.session(sessionTrace)
}

func TestTokenSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var s Server
		session := newTestSession(t, &s)
		if s.OpenTokenSession(sessionTrace) != nil || s.OpenTokenSession("") != nil {
			t.Fatal("duplicate or invalid registration")
		}
		binding := tokenBinding{
			issuer: &policy.ResponseToken{Claims: []string{"parallel", "limit"}},
		}
		claims := jwt.MapClaims{
			"exp":      time.Now().Add(2 * time.Hour).Unix(),
			"parallel": true,
			"limit":    5,
			"email":    "private@example.test",
			"secret":   "sensitive",
			"iss":      "issuer",
		}
		token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).
			SignedString([]byte("synthetic signing key"))
		if err != nil {
			t.Fatal(err)
		}
		alias, ok := session.issue(binding, token)
		if !ok {
			t.Fatal("failed to issue token")
		}
		parsed, err := jwt.Parse(
			alias,
			func(*jwt.Token) (any, error) { return session.key[:], nil },
			jwt.WithValidMethods([]string{"HS256"}),
			jwt.WithIssuer("q15-proxy"),
			jwt.WithExpirationRequired(),
		)
		if err != nil || !parsed.Valid || parsed.Header["typ"] != "q15+jwt" {
			t.Fatal("invalid local signature")
		}
		out := parsed.Claims.(jwt.MapClaims)
		if len(out) != 5 || out["parallel"] != true || out["limit"] != float64(5) ||
			out["jti"] == nil ||
			out["exp"] != float64(time.Now().Add(time.Hour).Unix()) {
			t.Fatal("unexpected exposed claims")
		}
		if _, ok := session.lookup(alias + "x"); ok {
			t.Fatal("modified alias redeemed")
		}
		for range 2 {
			if entry, ok := session.lookup(alias); !ok || entry.value != token {
				t.Fatal("lookup failed")
			}
		}
		time.Sleep(time.Hour)
		synctest.Wait()
		if _, ok := session.lookup(alias); ok || s.tokens.count != 0 {
			t.Fatal("expired token retained")
		}
		if _, ok := session.issue(binding, syntheticJWT(time.Now().Add(-time.Hour+time.Second))); !ok {
			t.Fatal("short-lived token rejected")
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if s.tokens.count != 0 {
			t.Fatal("issuer expiry ignored")
		}
	})
}

func TestTokenSessionRevocation(t *testing.T) {
	var s Server
	revoke := s.OpenTokenSession(sessionTrace)
	session := s.tokens.session(sessionTrace)
	binding := tokenBinding{issuer: &policy.ResponseToken{}}
	token := syntheticJWT(time.Now())
	for _, value := range []string{"", token + ".extra", token + "\n", strings.Repeat("x", maxTokenSize+1), syntheticJWT(time.Now().Add(-2 * time.Hour)), syntheticJWT(time.Now().Add(time.Minute)), "x.y.z"} {
		if _, ok := session.issue(binding, value); ok {
			t.Fatal("malformed or invalid JWT accepted")
		}
	}
	for _, raw := range []string{`{"alg":"none"}`, `{"alg":"unknown"}`} {
		_, tail, _ := strings.Cut(token, ".")
		if _, ok := session.issue(binding, base64.RawURLEncoding.EncodeToString([]byte(raw))+"."+tail); ok {
			t.Fatal("unsupported algorithm accepted")
		}
	}
	var alias string
	for range tokenLimit {
		var ok bool
		alias, ok = session.issue(binding, token)
		if !ok {
			t.Fatal("premature exhaustion")
		}
	}
	if _, ok := session.issue(binding, token); ok {
		t.Fatal("overfilled vault")
	}
	revoke()
	if _, ok := session.lookup(alias); ok || s.tokens.count != 0 {
		t.Fatal("revocation failed")
	}
	if _, ok := session.issue(binding, token); ok {
		t.Fatal("late response recreated a closed command")
	}
	reopened := newTestSession(t, &s)
	if _, ok := reopened.lookup(alias); ok {
		t.Fatal("reused trace restored a token")
	}
	s.tokens.close()
	if s.OpenTokenSession(sessionTrace) != nil {
		t.Fatal("registration after shutdown")
	}
}

func TestProtectedResponseFailsClosed(t *testing.T) {
	var s Server
	x := &tokenExchange{
		session: newTestSession(t, &s),
		binding: tokenBinding{issuer: &policy.ResponseToken{Field: "result.jwt"}},
	}
	token := syntheticJWT(time.Now())
	data := `{"result":{"jwt":"` + token + `"}}`
	req := httptest.NewRequest("GET", "https://files.test/session", nil)
	for _, tc := range []struct {
		name, body string
		status     int
		length     int64
		header     string
	}{
		{"truncated", data, 200, int64(len(data) + 1), ""},
		{"declared oversized", data, 200, tokenResponseLimit + 1, ""},
		{"unknown length oversized", data + strings.Repeat(" ", tokenResponseLimit), 200, -1, ""},
		{"malformed", data + "{", 200, -1, ""},
		{"malformed token", strings.Replace(data, token, "invalid", 1), 200, -1, ""},
		{"partial", data, 206, -1, ""},
		{"error", data, 403, -1, ""},
		{"header", data, 200, -1, token},
		{"duplicate", `{"result":{"jwt":"` + token + `","j\u0077t":null}}`, 200, -1, ""},
		{"duplicate parent", `{"result":{},"result":{"jwt":"` + token + `"}}`, 200, -1, ""},
		{"other field", `{"extra":"` + strings.ReplaceAll(token, ".", `\u002e`) + `"}`, 200, -1, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp := &http.Response{
				Header: http.Header{"Content-Type": {"application/json"}, "X-Note": {tc.header}},
				TLS:    &tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{}}},
				Body: io.NopCloser(
					strings.NewReader(tc.body),
				), ContentLength: tc.length, StatusCode: tc.status,
			}
			got := x.rewriteResponse(req, resp)
			defer got.Body.Close()
			body, err := io.ReadAll(got.Body)
			if err != nil || got.StatusCode != 502 || bytes.Contains(body, []byte(token)) ||
				got.Header.Get("X-Note") != "" {
				t.Fatal("unsafe response released")
			}
		})
	}
}

func TestScopedJSONTokenUse(t *testing.T) {
	source := policy.ResponseToken{
		Method: "POST",
		Path:   "/init",
		Field:  "ticket",
		Use:    []policy.TokenUse{{Method: "PUT", Path: "/finish", Field: "record.ticket"}},
	}
	rules, err := compileRules(
		[]Rule{
			{
				MatchHosts:     []string{"files.test", "other.test"},
				ResponseTokens: []policy.ResponseToken{source},
				ReplacePlaceholder: []PlaceholderReplacement{
					{Placeholder: "alias-a", Secret: "primary", In: []string{"header"}},
					{Placeholder: "alias-b", Secret: "other", In: []string{"header"}},
				},
			},
		},
		map[string]string{"primary": "secret-a", "other": "secret-b"},
	)
	if err != nil {
		t.Fatal(err)
	}
	s := Server{compiledRules: rules}
	session := newTestSession(t, &s)
	target := destination{"files.test", 443}
	r := httptest.NewRequest("POST", "https://files.test/init", nil)
	r.Header.Set("Authorization", "Bearer alias-a")
	start, ok := s.tokenExchange(r, target, sessionTrace, nil, s.matchingRules(r))
	if !ok || start == nil {
		t.Fatal("managed exchange failed")
	}
	raw := syntheticJWT(time.Now())
	alias, ok := session.issue(start.binding, raw)
	if !ok {
		t.Fatal("issue failed")
	}
	body := []byte(`{ "record": {"ticket": "` + alias + `"}, "size":9007199254740993 }`)
	req := httptest.NewRequest("PUT", "https://files.test/finish", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer alias-a")
	check := func(req *http.Request, target destination, body []byte) *tokenExchange {
		x, ok := s.tokenExchange(req, target, sessionTrace, body, s.matchingRules(req))
		if !ok {
			return nil
		}
		return x
	}
	x := check(req, target, body)
	if x == nil {
		t.Fatal("expected JSON token use")
	}
	if check(req, destination{"files.test", 8443}, body) != nil ||
		check(req, destination{"other.test", 443}, body) != nil {
		t.Fatal("origin changed")
	}
	req.Header.Set("Authorization", "Bearer alias-b")
	if check(req, target, body) != nil {
		t.Fatal("changed managed identity accepted")
	}
	req.Header.Set("Authorization", "Bearer alias-a")
	req.Method = "POST"
	if check(req, target, body) != nil {
		t.Fatal("wrong method accepted")
	}
	req.Method = "PUT"
	req.URL.Scheme = "http"
	if check(req, target, body) != nil {
		t.Fatal("plaintext accepted")
	}
	req.URL.Scheme = "https"
	input := reviewBuilder{
		guard:   credentialGuard{alias: alias},
		scanner: bodyScanner{maxBodyBytes: defaultMaxBodyBytes},
	}.buildDecisionInput(
		req,
		target,
		body,
		rules,
	)
	evidence, _ := json.Marshal(input)
	if input.localCredential || input.ReturnedTokens != 1 ||
		bytes.Contains(evidence, []byte(alias)) {
		t.Fatal("unsafe review evidence")
	}
	result, ok := x.restore(req, &egressRequest{}, body, defaultMaxBodyBytes)
	if !ok || !bytes.Equal(result, bytes.Replace(body, []byte(alias), []byte(raw), 1)) ||
		int64(len(result)) != req.ContentLength {
		t.Fatal("changed unrelated bytes")
	}
	s.tokens.close()
	if _, ok := x.restore(req, &egressRequest{}, body, defaultMaxBodyBytes); ok {
		t.Fatal("revoked credential restored after review")
	}
}
