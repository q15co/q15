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
	"github.com/q15co/q15/libs/proxy-contract/approval"
	"github.com/q15co/q15/libs/proxy-contract/policy"
)

const sessionTrace = "ad3f6400ad3f6400ad3f6400ad3f6400"

func newTestSession(t *testing.T, s *Server) *tokenSession {
	t.Helper()
	revoke := s.OpenTokenSession(sessionTrace, nil)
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
		if s.OpenTokenSession(sessionTrace, nil) != nil || s.OpenTokenSession("", nil) != nil {
			t.Fatal("duplicate or invalid registration")
		}
		binding := tokenBinding{}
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
		alias, problem := session.issue(binding, token)
		if problem != "" {
			t.Fatal("failed to issue token")
		}
		parsed, parts, err := jwt.NewParser().ParseUnverified(alias, jwt.MapClaims{})
		if err != nil || parsed.Header["typ"] != "q15+jwt" ||
			parts[1] != strings.Split(token, ".")[1] ||
			parts[2] == strings.Split(token, ".")[2] {
			t.Fatal("original payload was changed or original signature exposed")
		}
		second, problem := session.issue(binding, token)
		if problem != "" || second == alias {
			t.Fatal("identical claims must receive distinct aliases")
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
		if _, problem := session.issue(binding, syntheticJWT(time.Now().Add(-time.Hour+time.Second))); problem != "" {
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
	revoke := s.OpenTokenSession(sessionTrace, nil)
	session := s.tokens.session(sessionTrace)
	binding := tokenBinding{}
	token := syntheticJWT(time.Now())
	for _, value := range []string{"", token + ".extra", token + "\n", strings.Repeat("x", maxTokenSize+1), syntheticJWT(time.Now().Add(-2 * time.Hour)), syntheticJWT(time.Now().Add(time.Minute)), "x.y.z"} {
		if _, problem := session.issue(binding, value); problem == "" {
			t.Fatal("malformed or invalid JWT accepted")
		}
	}
	for _, raw := range []string{`{"alg":"none"}`, `{"alg":"unknown"}`} {
		_, tail, _ := strings.Cut(token, ".")
		if _, problem := session.issue(binding, base64.RawURLEncoding.EncodeToString([]byte(raw))+"."+tail); problem == "" {
			t.Fatal("unsupported algorithm accepted")
		}
	}
	var alias string
	for range tokenLimit {
		var problem tokenRejection
		alias, problem = session.issue(binding, token)
		if problem != "" {
			t.Fatal("premature exhaustion")
		}
	}
	if _, problem := session.issue(binding, token); problem != "vault_full" {
		t.Fatalf("full vault rejection = %q", problem)
	}
	revoke()
	if _, ok := session.lookup(alias); ok || s.tokens.count != 0 {
		t.Fatal("revocation failed")
	}
	if _, problem := session.issue(binding, token); problem != "session_closed" {
		t.Fatalf("closed session rejection = %q", problem)
	}
	reopened := newTestSession(t, &s)
	if _, ok := reopened.lookup(alias); ok {
		t.Fatal("reused trace restored a token")
	}
	s.tokens.close()
	if s.OpenTokenSession(sessionTrace, nil) != nil {
		t.Fatal("registration after shutdown")
	}
}

// {"alg":"HS256" } ends in fQ when encoded canonically. fR sets an unused bit.
const noncanonicalHeader = "eyJhbGciOiJIUzI1NiIgfR"

func TestResponseHeaderPadBits(t *testing.T) {
	_, tail, _ := strings.Cut(syntheticJWT(time.Now()), ".")
	// Cover four and two unused bits. The second header canonically ends in IH0.
	for _, header := range []string{noncanonicalHeader, "eyJhbGciOiJIUzI1NiIgIH1"} {
		value := header + "." + tail
		if _, err := base64.RawURLEncoding.Strict().DecodeString(header); err == nil {
			t.Fatal("expected a noncanonical header fixture")
		}
		alias, _, problem := tokenAlias(value, time.Now())
		if problem != "" {
			t.Fatalf("rejected header with unused bits set: %s", problem)
		}
		if _, _, err := jwt.NewParser(jwt.WithStrictDecoding()).ParseUnverified(alias, jwt.MapClaims{}); err != nil {
			t.Fatal("alias must be canonical")
		}
	}
}

func TestLabeledResponseJWT(t *testing.T) {
	var s Server
	session := newTestSession(t, &s)
	const label = "demo1_"
	const header = "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9"
	// A short payload cannot match the two long segments in compactParts.
	const value = label + header + ".e30.c2ln"
	if !containsCompactToken([]byte(value)) {
		t.Fatal("missed labeled JWT with empty claims")
	}
	alias, problem := session.issue(tokenBinding{}, value)
	if problem != "" || !strings.HasPrefix(alias, aliasPrefix+"e30.") {
		t.Fatalf("labeled token alias failed: %s", problem)
	}
	if entry, ok := session.lookup(alias); !ok || entry.value != value {
		t.Fatal("original labeled bearer not retained")
	}
	for _, invalid := range []string{
		"see " + value, "more_" + value, "a-1_" + value,
		label + noncanonicalHeader + ".e30.c2ln",
		label + header + ".e31.c2ln", value + ".extra",
		label + syntheticJWT(time.Now().Add(-2*time.Hour)),
	} {
		if _, problem := session.issue(tokenBinding{}, invalid); problem == "" {
			t.Fatal("invalid labeled token accepted")
		}
	}
}

func TestProtectedResponseFailsClosed(t *testing.T) {
	log := captureScanLog(t)
	var s Server
	x := &tokenExchange{
		session: newTestSession(t, &s),
		binding: tokenBinding{
			source: approval.TokenEndpoint{Host: "files.test:443", Method: "GET", Path: "/session"},
		},
	}
	token := syntheticJWT(time.Now())
	data := `{"result":{"jwt":"` + token + `"}}`
	req := httptest.NewRequest("GET", "https://files.test/session?private=canary", nil)
	req.Header.Set("Authorization", "Bearer private-canary")
	later, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"nbf": time.Now().Add(time.Hour).Unix(),
	}).SignedString([]byte("synthetic signing key"))
	if err != nil {
		t.Fatal(err)
	}
	withToken := func(value string) string { return strings.Replace(data, token, value, 1) }
	parts := strings.Split(token, ".")
	header, payload, signature := parts[0], parts[1], parts[2]
	badJSON := base64.RawURLEncoding.EncodeToString([]byte(`{"private":`))
	withSignature := func(sig string) string { return withToken(header + "." + payload + "." + sig) }
	withHeader := func(h string) string { return withToken(h + "." + payload + "." + signature) }
	_, expired, _ := strings.Cut(syntheticJWT(time.Now().Add(-2*time.Hour)), ".")
	const withheld = "q15-proxy withheld the upstream token response. The request was sent.\n"
	for _, tc := range []struct {
		name, body string
		status     int
		length     int64
		header     string
		reason     string
	}{
		{"truncated", data, 200, int64(len(data) + 1), "", "length_mismatch"},
		{"declared oversized", data, 200, tokenResponseLimit + 1, "", "response_too_large"},
		{"unknown length oversized", data + strings.Repeat(" ", tokenResponseLimit), 200, -1, "", "response_too_large"},
		{"malformed", data + "{", 200, -1, "", "invalid_json"},
		{"missing signature", withToken(header + "." + payload), 200, -1, "", "jwt_missing_segments"},
		{"extra segment", withToken(token + ".extra"), 200, -1, "", "jwt_extra_segments"},
		{"five segments", withToken(token + ".more.parts"), 200, -1, "", "jwt_five_segments"},
		{"line break", withToken(token + `\n`), 200, -1, "", "jwt_line_break"},
		{"bad header", withHeader(badJSON), 200, -1, "", "jwt_header_json"},
		{"padded header", withHeader(header + "="), 200, -1, "", "jwt_header_padding"},
		{"invalid header after normalization", withHeader("eyJhbGciOiJIUzI1NiIgIR"), 200, -1, "", "jwt_header_json"},
		{"unsigned after normalization", withHeader("eyJhbGciOiJub25lIn1"), 200, -1, "", "jwt_unsigned"},
		{"expired after normalization", withToken(noncanonicalHeader + "." + expired), 200, -1, "", "jwt_expired"},
		{"payload pad bits", withToken(noncanonicalHeader + ".e31." + signature), 200, -1, "", "jwt_payload_nonzero_pad_bits"},
		{"signature pad bits", withToken(noncanonicalHeader + "." + payload + ".AB"), 200, -1, "", "jwt_signature_nonzero_pad_bits"},
		{"bad payload", withToken(header + "." + badJSON + "." + signature), 200, -1, "", "jwt_payload_json"},
		{"bad encoding", withToken(header + ".!." + signature), 200, -1, "", "jwt_payload_encoding"},
		{"padded signature", withSignature(signature + "=="), 200, -1, "", "jwt_signature_padding"},
		{"standard base64", withSignature("+/8"), 200, -1, "", "jwt_signature_non_url_alphabet"},
		{"nonzero pad bits", withSignature("AB"), 200, -1, "", "jwt_signature_nonzero_pad_bits"},
		{"expired", withToken(syntheticJWT(time.Now().Add(-2 * time.Hour))), 200, -1, "", "jwt_expired"},
		{"issued in future", withToken(syntheticJWT(time.Now().Add(time.Hour))), 200, -1, "", "jwt_issued_in_future"},
		{"not valid yet", withToken(later), 200, -1, "", "jwt_not_yet_valid"},
		{"partial", data, 206, -1, "", "partial_response"},
		{"error", data, 403, -1, "", "upstream_error"},
		{"header", data, 200, -1, token, "token_in_header"},
		{"duplicate", `{"result":{"jwt":"` + token + `","j\u0077t":null}}`, 200, -1, "", "unsafe_token_shape"},
		{"duplicate parent", `{"result":{},"result":{"jwt":"` + token + `"}}`, 200, -1, "", "unsafe_token_shape"},
		{"embedded token", `{"extra":"see ` + strings.ReplaceAll(token, ".", `\u002e`) + `"}`, 200, -1, "", "jwt_header_whitespace"},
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
			if err != nil || got.StatusCode != 502 || string(body) != withheld ||
				got.Header.Get("X-Note") != "" {
				t.Fatal("unsafe response released")
			}
			var event map[string]any
			if err := json.Unmarshal([]byte(log.take()), &event); err != nil {
				t.Fatal("expected exactly one diagnostic")
			}
			if len(event) != 6 || event["time"] == nil || event["level"] != "WARN" ||
				event["msg"] != "proxy withheld upstream token response" ||
				event["reason"] != tc.reason || event["method"] != "GET" ||
				event["upstream_status"] != float64(tc.status) {
				t.Fatalf("expected only safe diagnostic fields with reason %q", tc.reason)
			}
		})
	}
}

func TestScopedJSONTokenUse(t *testing.T) {
	rules, err := compileRules(
		[]Rule{
			{
				MatchHosts: []string{"files.test", "other.test"},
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
	s := Server{
		compiledRules: rules,
		tokenRules:    &tokenRules{},
		egress:        policy.Egress{Decision: &policy.Decision{Mode: policy.DecisionEnforce}},
	}
	session := newTestSession(t, &s)
	target := destination{"files.test", 443}
	r := httptest.NewRequest("POST", "https://files.test/init", nil)
	r.Header.Set("Authorization", "Bearer alias-a")
	start, ok := s.tokenExchange(r, target, sessionTrace, nil, s.matchingRules(r))
	if !ok || start == nil {
		t.Fatal("managed exchange failed")
	}
	start.binding.source.Field = "ticket"
	raw := syntheticJWT(time.Now())
	alias, problem := session.issue(start.binding, raw)
	if problem != "" {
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
	if other := check(req, target, body); other == nil || *other.flow == *x.flow {
		t.Fatal("wrong method matched")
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
	if _, ok := x.restore(req, &egressRequest{}, body, defaultMaxBodyBytes); ok {
		t.Fatal("restored before approval")
	}
	x.approved = true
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
