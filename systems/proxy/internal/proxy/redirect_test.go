package proxy

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/q15co/q15/libs/proxy-contract/policy"
)

func TestManagedDownloadRedirect(t *testing.T) {
	const secret = "managed-canary"
	token := syntheticJWT(time.Now())
	const base = "https://downloads.test/asset?sig=example&jwt="
	location := base + token
	x := tokenExchange{guard: credentialGuard{known: [][]byte{[]byte(secret)}}}
	req := httptest.NewRequest(http.MethodGet, "https://api.test/files", nil)
	for _, tc := range []struct {
		name            string
		status          int
		location, other string
		want            int
	}{
		{"signed", 302, location, "unusual; but safe", 302},
		{"empty body", 307, location, "", 307},
		{"reflected header", 302, location, "prefix " + secret, 502},
		{"reflected query", 302, location + "&x=" + secret, "", 502},
		{"escaped reflection", 302, location + "&x=managed%2Dcanary", "", 502},
		{"additional token", 302, location, token, 502},
		{"not a redirect", 200, location, "", 502},
		{"plaintext", 302, "http://downloads.test/?jwt=" + token, "", 502},
		{"OAuth token", 302, "https://downloads.test/?access_token=" + token, "", 502},
		{"path token", 302, "https://downloads.test/" + token + "?sig=x", "", 502},
		{"fragment token", 302, "https://downloads.test/?sig=x#" + token, "", 502},
		{"ambiguous destination", 302, location, "", 502},
		{"unverified", 302, location, "", 502},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp := &http.Response{
				StatusCode: tc.status,
				Header:     http.Header{"Location": {tc.location}, "X-Note": {tc.other}},
				Body:       http.NoBody,
				TLS:        &tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{}}},
			}
			if tc.name == "ambiguous destination" {
				resp.Header.Add("Location", "https://other.test/")
			}
			if tc.name == "unverified" {
				resp.TLS = nil
			}
			got := x.rewriteResponse(req, resp)
			defer got.Body.Close()
			if got.StatusCode != tc.want {
				t.Fatalf("status %d, want %d", got.StatusCode, tc.want)
			}
			if tc.want == 502 {
				if got.Header.Get("Location") != "" || got.Header.Get("X-Note") != "" {
					t.Fatal("withheld headers reached the client")
				}
			} else if got.Header.Get("Location") != location || got.Header.Get("X-Note") != tc.other {
				t.Fatal("redirect changed")
			}
		})
	}
}

func TestSignedDownloadThroughProxy(t *testing.T) {
	const secret = "managed-canary"
	const placeholder = "__Q15_PROXY_ENV_0123456789abcdef0123456789abcdef__"
	query := "sig=signature%2Bcanary&jwt=" + syntheticJWT(time.Now()) + "&filename=artifact"
	location := "https://downloads.test/asset?" + query
	var downloads, reviews atomic.Int32
	upstream := httptest.NewTLSServer(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/public", "/private":
				if (r.URL.Path == "/private") != (r.Header.Get("Authorization") == "Bearer "+secret) {
					t.Error("unexpected authorization on initial request")
				}
				w.Header().Set("Location", location)
				w.WriteHeader(http.StatusFound)
			case "/asset":
				if r.Host != "downloads.test" || r.URL.RawQuery != query ||
					r.Header.Get("Authorization") != "" {
					t.Error("changed download URL or forwarded credentials")
				}
				downloads.Add(1)
				_, _ = io.WriteString(w, "artifact contents")
			default:
				t.Error("unexpected request")
			}
		}),
	)
	t.Cleanup(upstream.Close)
	reviewer := localDecisionEndpoint(t, func(data []byte) {
		var payload struct{ State ReviewInput }
		if json.Unmarshal(data, &payload) != nil || bytes.Contains(data, []byte("canary")) ||
			bytes.Contains(data, []byte(placeholder)) || containsCompactToken(data) {
			t.Error("sensitive review evidence")
		}
		in := payload.State
		if in.Host == "downloads.test" {
			reviews.Add(1)
			if in.Path != "/asset" || in.Query.Get("filename") != "artifact" ||
				in.Query.Get("jwt") != managedCredential ||
				in.Query.Get("sig") != managedCredential ||
				in.Headers.Get("X-Client") != "example" {
				t.Error("incorrect redirect review evidence")
			}
		}
	})
	cfg := Config{
		StateDir: t.TempDir(), Reviewer: reviewer,
		Egress: policy.Egress{
			Decision: &policy.Decision{Mode: policy.DecisionEnforce, Model: "clef"},
		},
		SecretValues: map[string]string{"auth": secret},
		Rules: []Rule{
			{MatchHosts: []string{"api.test"}, ReplacePlaceholder: []PlaceholderReplacement{{
				Placeholder: placeholder, Secret: "auth", In: []string{"header"},
			}}},
		},
	}
	s, err := start(
		t.Context(),
		cfg,
		upstream.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs,
	)
	if err != nil {
		t.Fatal(err)
	}
	tr := s.forwardProxy.Tr
	tr.TLSClientConfig.ServerName = "127.0.0.1"
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr != "api.test:443" && addr != "downloads.test:443" {
			t.Error("unexpected upstream destination")
			return nil, net.ErrClosed
		}
		return dialUpstream(ctx, network, upstream.Listener.Addr().String())
	}
	for _, path := range []string{"/public", "/private"} {
		t.Run(path, func(t *testing.T) {
			newTestSession(t, s)
			client := tracedClient(t, s, sessionTrace)
			client.Timeout = 5 * time.Second
			req, err := http.NewRequestWithContext(
				t.Context(),
				http.MethodGet,
				"https://api.test"+path,
				nil,
			)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("X-Client", "example")
			if path == "/private" {
				req.Header.Set("Authorization", "Bearer "+placeholder)
			}
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil || resp.StatusCode != 200 || string(body) != "artifact contents" {
				t.Fatalf("download failed with status %d", resp.StatusCode)
			}
		})
	}
	if reviews.Load() != 2 || downloads.Load() != 2 {
		t.Fatal("each download must be reviewed and sent once")
	}
}

func TestSignedDownloadScope(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var s Server
		session := newTestSession(t, &s)
		const otherTrace = "aabbccddaabbccddaabbccddaabbccdd"
		t.Cleanup(s.OpenTokenSession(otherTrace, nil))
		const raw = "https://files.test/path?sig=original&x=1"
		target := destination{"files.test", 443}
		req := httptest.NewRequest("GET", raw, nil)
		session.rememberRedirect(req.URL)
		if !session.matchesRedirect(req, target) ||
			s.tokens.session(otherTrace).matchesRedirect(req, target) {
			t.Fatal("wrong session binding")
		}
		for _, other := range []string{raw + "&more=data", strings.Replace(raw, "path", "other", 1),
			"http://files.test/path?sig=original&x=1", "https://files.test/path?x=1&sig=original"} {
			if session.matchesRedirect(httptest.NewRequest("GET", other, nil), target) {
				t.Error("changed URL matched")
			}
		}
		if session.matchesRedirect(req, destination{"other.test", 443}) ||
			session.matchesRedirect(req, destination{"files.test", 8443}) ||
			session.matchesRedirect(httptest.NewRequest("POST", raw, nil), target) {
			t.Error("changed destination or method matched")
		}
		req.Header.Set("X-Note", "token=client-secret")
		input := (reviewBuilder{redirect: true}).buildDecisionInput(req, target, nil, nil)
		if !input.localCredential ||
			slices.Contains(input.Headers.Values("X-Note"), "token=client-secret") {
			t.Fatal("client credential escaped review")
		}
		time.Sleep(time.Minute)
		if session.matchesRedirect(req, target) {
			t.Fatal("expired redirect matched")
		}
	})
}
